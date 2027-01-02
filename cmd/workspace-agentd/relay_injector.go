// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// relay injector: relay config injection for the self-hosted
// InferenceRelay fleet (Epic 42), with bounded re-arm (#910 / US-72.0).
//
// After opencode boots with its default config (Phase 1), this module:
//   1. Checks whether the user has a personal opencode API key — if yes, skips
//      the relay entirely and lets opencode call opencode.ai/zen/v1 directly.
//   2. Calls GET /provider on the running opencode server to get the live
//      free model list (providerID in connected[], cost.input == 0).
//   3. MERGES a new provider block into the existing agent-config.json:
//        - disabled_providers: ["opencode"] — removes the built-in provider
//        - provider.opencode-relay — custom OpenAI-compatible provider pointing
//          at the relay fleet router with the free model list. Any other
//          providers already in the file (e.g. openai written by the init
//          container via the platform credential) are preserved unchanged.
//   4. Writes the opencode-relay auth entry to auth.json (preserving existing
//      paid provider entries from llm-provider secrets).
//   5. Kills the opencode process — the agentd supervisor restarts it and
//      opencode reads the merged config on boot.
//
// The injection runs once in the boot window; on a terminal fetch failure
// the SAME attempt re-arms on the generalized bounded-backoff loop
// (rearm_loop.go) for the rest of the pod's lifetime — the 2026-08-16
// incident class (workspace 946a442f: one dead boot window permanently
// stranded the relay-only default) now recovers without pod recreation.
// Once applied, HasRelay() short-circuits every later cycle.
//
// Bypass condition:
//   If auth.json contains an "opencode" entry with key != "public", the user
//   has a personal opencode Zen API key. In that case the relay is bypassed
//   and opencode routes to opencode.ai/zen/v1 using the personal key directly.
//   This is the correct behavior for paying Zen subscribers.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	opencode "github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
)

// relayModelsToAgent converts the opencode-layer RelayModel slice to
// the agent-layer type used by the AgentConfigWriter seam. The two are
// structurally identical; the conversion keeps the seam type-clean.
func relayModelsToAgent(in []opencode.RelayModel) []agent.RelayModel {
	if len(in) == 0 {
		return nil
	}
	out := make([]agent.RelayModel, len(in))
	for i, m := range in {
		out[i] = agent.RelayModel{
			ID:           m.ID,
			Name:         m.Name,
			ContextLimit: m.ContextLimit,
			OutputLimit:  m.OutputLimit,
		}
	}
	return out
}

// relayURLHost returns only the scheme+host of a relay URL so it can be
// safely logged without exposing any path-segment token
// (e.g. "https://relay.example.test/path" → "https://relay.example.test").
func relayURLHost(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "[invalid-url]"
	}
	return u.Scheme + "://" + u.Host
}

// relayFreeModelsState tracks the injector's terminal fetch state for
// this agent generation (#901 G8): 0 = not attempted/unknown, 1 = ok,
// 2 = degraded (terminal fetch failure — free-tier routing unavailable
// until a re-arm cycle applies, bounded by the 5m→30m backoff; #910).
// Surfaced in /v1/statusz.
var relayFreeModelsState atomic.Int32

// RelayFreeModelsState reports the injector state (0 unknown, 1 ok, 2 degraded).
func RelayFreeModelsState() int32 { return relayFreeModelsState.Load() }

// Injector outcome strings — the boot-window ticks of
// llmsafespaces_relay_injector_total AND the per-cycle ticks of the
// re-arm loop's llmsafespaces_rearm_outcome_total share this taxonomy so
// the two views of the same state machine stay comparable.
const (
	relayOutcomeUnhealthyTimeout   = "unhealthy_timeout"
	relayOutcomeSkippedPersonalKey = "skipped_personal_key"
	relayOutcomeFetchFailed        = "fetch_failed"
	relayOutcomeNoFreeModels       = "no_free_models"
	relayOutcomeConfigWriteFailed  = "config_write_failed"
	relayOutcomeAuthWriteFailed    = "auth_write_failed"
	relayOutcomeSuccess            = "success"
	relayOutcomeSuccessNoRestart   = "success_no_restart"
	// relayOutcomeWriterNil is the defensive nil-wiring guard (cannot
	// happen in production — ensureBootAgentConfig always constructs
	// the writer); non-retryable: a missing writer does not appear by
	// retrying.
	relayOutcomeWriterNil = "writer_nil"
)

var relayInjectorOutcomes = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "llmsafespaces_relay_injector_total",
	Help: "Phase-2 relay injector outcomes per agentd pod boot.",
}, []string{"outcome"})

// shouldSkipRelay reads auth.json at authPath and returns (true, reason) if
// relay injection should be skipped because the user has a personal opencode
// API key. Returns (false, "") if relay should proceed.
//
// The check: auth.json["opencode"]["key"] exists and is not "public".
// "public" is the default anonymous key used for free-tier access. Any other
// value indicates a personal paid key — in that case opencode routes directly.
func shouldSkipRelay(authJSONPath string) (bool, string) {
	data, err := os.ReadFile(authJSONPath)
	if err != nil {
		return false, "" // absent = fresh pod, proceed with relay
	}

	var auth map[string]json.RawMessage
	if err := json.Unmarshal(data, &auth); err != nil {
		return false, ""
	}

	ocRaw, ok := auth["opencode"]
	if !ok {
		return false, ""
	}

	var entry struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(ocRaw, &entry); err != nil {
		return false, ""
	}

	if entry.Key != "" && entry.Key != "public" {
		return true, "personal opencode API key configured — relay bypassed, using key directly"
	}
	return false, ""
}

// fetchFreeModels reads the opencode 2.x catalog at baseURL (Basic auth
// with password) and returns the models that are:
//   - providerID == "opencode" (the built-in opencode free-tier provider);
//   - served by a LOADED provider: "opencode" is in GET /api/provider's
//     data[] (the providers whose package is loaded — the 2.x successor of
//     the 1.x /provider connected[] list);
//   - free: every GET /api/model cost tier prices input at 0 (a model
//     with no cost entry reads free, as the 1.x zero-value cost did).
//
// GET /api/model lists every catalog model; the provider list is what
// separates reachable models from catalog noise.
func fetchFreeModels(ctx context.Context, baseURL, password string) ([]opencode.RelayModel, error) {
	client := &http.Client{Timeout: 10 * time.Second}
	dialect := &opencode.DialectV2{}

	var providers struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := getRelayCatalogJSON(ctx, client, baseURL+dialect.ProviderListPath(), password, &providers); err != nil {
		return nil, err
	}
	loaded := false
	for _, p := range providers.Data {
		if p.ID == "opencode" {
			loaded = true
			break
		}
	}
	// Only relay opencode free-tier models. If opencode is not loaded
	// (no public key yet), return empty — the caller will retry.
	if !loaded {
		return nil, nil
	}

	var models struct {
		Data []struct {
			ModelID    string `json:"modelID"`
			ProviderID string `json:"providerID"`
			Name       string `json:"name"`
			Cost       []struct {
				Input float64 `json:"input"`
			} `json:"cost"`
			Limit struct {
				Context int `json:"context"`
				Output  int `json:"output"`
			} `json:"limit"`
		} `json:"data"`
	}
	if err := getRelayCatalogJSON(ctx, client, baseURL+dialect.ModelCatalogPath(), password, &models); err != nil {
		return nil, err
	}

	var free []opencode.RelayModel
	for _, m := range models.Data {
		if m.ProviderID != "opencode" || m.ModelID == "" {
			continue
		}
		paid := false
		for _, c := range m.Cost {
			if c.Input != 0 {
				paid = true
				break
			}
		}
		if paid {
			continue
		}
		free = append(free, opencode.RelayModel{
			ID:           m.ModelID,
			Name:         m.Name,
			ContextLimit: m.Limit.Context,
			OutputLimit:  m.Limit.Output,
		})
	}
	return free, nil
}

// getRelayCatalogJSON GETs one catalog route and decodes its JSON body.
func getRelayCatalogJSON(ctx context.Context, client *http.Client, url, password string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil) //nolint:gosec // G107: internal pod URL
	if err != nil {
		return fmt.Errorf("build GET %s request: %w", url, err)
	}
	req.SetBasicAuth("opencode", password)
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("GET %s: %w", url, err)
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("GET %s returned %d: %s", url, resp.StatusCode, body)
	}
	if err := decodeStrict(io.LimitReader(resp.Body, 4*1024*1024), v); err != nil {
		return fmt.Errorf("decode %s: %w", url, err)
	}
	return nil
}

// updateAuthJSONForRelay reads auth.json at authPath, adds an "opencode-relay"
// entry with key="public", and writes it back. Existing entries (including paid
// provider keys) are preserved. If the file doesn't exist, it is created.
func updateAuthJSONForRelay(authJSONPath string) error {
	var auth map[string]json.RawMessage

	data, err := os.ReadFile(authJSONPath)
	if err == nil && len(data) > 0 {
		if jsonErr := json.Unmarshal(data, &auth); jsonErr != nil {
			auth = nil
		}
	}
	if auth == nil {
		auth = make(map[string]json.RawMessage)
	}

	entry, _ := json.Marshal(map[string]string{"type": "api", "key": "public"})
	auth["opencode-relay"] = entry

	updated, err := json.MarshalIndent(auth, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal auth.json: %w", err)
	}
	// auth.json is written across the uid split (uid-2000 sidecar boot
	// here, uid-1000 opencode the reader AND WRITER via the
	// ~/.local/opencode symlink) — the same T2 exception as
	// AgentConfigWriteMode (design 0051 §D1) PLUS the write bit: opencode
	// must WRITE this file (its auth subsystem persists credential
	// updates via PUT /auth at boot and on reload). 0640 (the #1119 fix)
	// made it readable — enough for the READ failure of 2026-08-29 — but
	// left it unwritable by uid 1000: every PUT /auth died with
	// PermissionDenied (500), provider registration failed at boot, and
	// the model registry came up empty — fleet-wide "Model unavailable"
	// for EVERY provider on pods whose auth.json the sidecar created
	// (#1296: live-proven on a fresh 0.27.3 workspace; the same class
	// wedged the 2026-08-29 pod permanently). 0660 via the pod's shared
	// gid 1000: both uids read AND write; the plaintext exposure set is
	// unchanged (exactly gid 1000).
	// #nosec G306 -- 0660 is the #1296 mode: opencode (uid 1000) must
	// WRITE the store through the uid-split symlink; 0640 left it
	// unwritable and every provider failed init fleet-wide.
	if err := os.WriteFile(authJSONPath, updated, 0o660); err != nil {
		return fmt.Errorf("write auth.json: %w", err)
	}
	// #nosec G302 -- repairs legacy 0640/0600-created files whose mode
	// WriteFile cannot change on rewrite (the #1119 and #1296 classes).
	if err := os.Chmod(authJSONPath, 0o660); err != nil {
		return fmt.Errorf("chmod auth.json: %w", err)
	}
	return nil
}

// relayInjectorConfig holds the parameters for startRelayInjector.
type relayInjectorConfig struct {
	// RelayURL is the self-hosted relay fleet URL the controller injected
	// via INFERENCE_RELAY_BASEURL (typically the in-cluster relay-router
	// FQDN). Empty → no-op (direct-to-Zen mode).
	RelayURL string
	// OpenCodeBaseURL is the http://localhost:PORT base for opencode API calls.
	OpenCodeBaseURL string
	// OpenCodePassword is the Basic auth password for opencode.
	OpenCodePassword string
	// AgentConfigPath is the path to write agent-config.json.
	AgentConfigPath string
	// AuthJSONPath is the path to opencode's auth.json.
	AuthJSONPath string
	// AgentConfigWriter is the seam platform code holds after
	// construction. It only knows the agent.AgentConfigWriter
	// interface — never the concrete opencode type. The opencode
	// adapter (pkg/agent/opencode/) owns every detail of the
	// underlying agent's config-merge semantics.
	AgentConfigWriter agent.AgentConfigWriter
	// KillOpenCode is called to trigger opencode process restart after config
	// is written. The supervisor restarts opencode, which reads the new config.
	KillOpenCode func()
	// HealthCheck returns true when opencode is healthy and ready to serve API calls.
	HealthCheck func() bool
	// FetchRetryDelay is how long to wait between free-model fetch attempts
	// (both errors and empty catalog). Zero → defaultFreeModelFetchRetryDelay.
	FetchRetryDelay time.Duration
	// FetchDeadline bounds the total time spent retrying the free-model
	// fetch (per attempt — boot window and each re-arm cycle alike).
	// Zero → defaultFreeModelFetchDeadline.
	FetchDeadline time.Duration
	// FetchFreeModels, when non-nil, overrides the free-model fetch
	// (test seam AND the harness-selection kit's mount point —
	// newRelayInjectorKit fills it with the opencode HTTP probe or the
	// pi catalog-file reader). The real HTTP transport aborts the round trip with
	// the ctx error the moment ctx dies, so a completed fetch against
	// an already-dead ctx — the exact shutdown-window shape the
	// post-fetch guard exists for — cannot be produced deterministically
	// through a real server (measured: the transport delivers the
	// response past a dead ctx only via a scheduling race). The seam
	// lets a test cancel mid-fetch and still return a healthy catalog.
	FetchFreeModels func(ctx context.Context, baseURL, password string) ([]opencode.RelayModel, error)
	// UpdateAuth, when non-nil, overrides the post-write auth step
	// (harness-keyed: opencode writes the opencode-relay entry to
	// opencode's auth.json; pi is a no-op — the pi writer owns
	// credentials, the relay apiKey riding models.json at the Apply
	// above). Nil = the opencode legacy (updateAuthJSONForRelay).
	UpdateAuth func(authJSONPath string) error
	// SkipRelayReport, when non-nil, overrides the personal-key bypass
	// check (harness-keyed: opencode reads its auth.json for a personal
	// zen key; pi has no such credential path). Nil = the opencode
	// legacy (shouldSkipRelay).
	SkipRelayReport func(authJSONPath string) (bool, string)
	// Busy, when non-nil, gates re-arm cycles on session busyness (the
	// tracker via trackerHasBusyOrUnknown): no attempt — no fetch, no
	// apply, no restart — while any session is busy (#910: no mid-turn
	// SSE drops).
	Busy func() bool
	// RestartDeferred, when non-nil, gates re-arm cycles on outstanding
	// deferred restarts (anyRestartDeferred): a re-arm attempt must not
	// stack a restart behind a deferred kill (#910's named constraint —
	// the ≤restartIdleCheckInterval window between the last busy→idle
	// transition and the deferred restart firing). Checked at TWO
	// checkpoints: cycle entry (the loop's gate) AND immediately before
	// the attempt's own restart trigger (a deferral can appear during
	// the attempt's ≤FetchDeadline window — the pre-kill check skips
	// the relay kill entirely; the outstanding deferred restart reads
	// the config the attempt just wrote).
	RestartDeferred func() bool
	// RearmMinDelay/RearmMaxDelay bound the re-arm backoff after a
	// terminal boot-window failure. Zero → 5m/30m (#910).
	RearmMinDelay time.Duration
	RearmMaxDelay time.Duration
}

const (
	defaultFreeModelFetchRetryDelay = 5 * time.Second
	defaultFreeModelFetchDeadline   = 30 * time.Second

	// relayBootHealthWait bounds the boot window's wait for opencode to
	// become healthy before the first attempt. Re-arm cycles pass 0 —
	// mid-pod-life they probe once and let an unhealthy opencode report
	// as a retryable outcome instead of blocking.
	relayBootHealthWait = 5 * time.Minute
)

// startRelayInjector starts a background goroutine that waits for opencode to
// be healthy, then applies the relay config (Phase 2 injection). The boot
// window runs once; on a terminal fetch failure the attempt re-arms on the
// generalized bounded-backoff loop (rearm_loop.go) instead of degrading for
// the rest of the pod's lifetime (#910).
//
// If INFERENCE_RELAY_BASEURL is not set or the user has a personal opencode
// API key, the goroutine exits without making any changes.
func startRelayInjector(ctx context.Context, cfg relayInjectorConfig) {
	if cfg.RelayURL == "" {
		return
	}
	// 2026-06-23 cold-start optimization (item #1a, Phase D):
	// short-circuit if the materialize subcommand has already
	// pre-injected the relay block via the cluster-wide free-models
	// ConfigMap. ConfigWriter.HasRelay() is true when
	// loadExisting found a populated `provider.opencode-relay`
	// block at agentd startup (i.e. Phases A+B+C all succeeded).
	//
	// In that case the legacy fetch+kill+restart path would be a
	// pure waste — opencode is already booting (or booted) with
	// the correct config. Save the ~6-8s cycle.
	//
	// If pre-boot injection skipped (no CM, empty catalog, refresher
	// disabled, etc.), hasRelay() is false and we fall through to
	// the legacy path, preserving correctness on every cluster
	// regardless of whether the optimization is wired up.
	if cfg.AgentConfigWriter != nil && cfg.AgentConfigWriter.HasRelay() {
		log.Info("relay injector: pre-boot relay already applied; skipping in-pod injection")
		relayInjectorOutcomes.WithLabelValues("skipped_pre_boot_applied").Inc()
		return
	}
	// Capture the logger at call-site so the goroutine does not race with
	// test code that reassigns the package-level log variable.
	lg := log
	go func() {
		res := cfg.attempt(ctx, lg, relayBootHealthWait)
		if res.outcome != rearmOutcomeCanceled {
			relayInjectorOutcomes.WithLabelValues(res.outcome).Inc()
		}
		if res.applied || !res.retryable || ctx.Err() != nil {
			return
		}
		lg.Warn("relay injector: terminal boot failure — entering bounded re-arm",
			zap.String("outcome", res.outcome),
			zap.Duration("firstRetryIn", cfg.rearmMinDelay()))
		startRearmLoop(ctx, rearmLoopConfig{
			Loop: rearmLoopRelayInjector,
			Applied: func() bool {
				return cfg.AgentConfigWriter != nil && cfg.AgentConfigWriter.HasRelay()
			},
			Busy:            cfg.Busy,
			RestartDeferred: cfg.RestartDeferred,
			Attempt: func(attemptCtx context.Context) rearmAttemptResult {
				return cfg.attempt(attemptCtx, lg, 0)
			},
			MinDelay: cfg.RearmMinDelay,
			MaxDelay: cfg.RearmMaxDelay,
		})
	}()
}

func (cfg relayInjectorConfig) rearmMinDelay() time.Duration {
	if cfg.RearmMinDelay > 0 {
		return cfg.RearmMinDelay
	}
	return defaultRearmMinDelay
}

// updateAuthForRelay resolves the post-write auth step: the
// harness-keyed UpdateAuth when the kit filled it (opencode:
// updateAuthJSONForRelay; pi: no-op), else the legacy opencode
// behavior (config constructed without a kit — tests and pre-kit
// call shapes).
func (cfg relayInjectorConfig) updateAuthForRelay(authJSONPath string) error {
	if cfg.UpdateAuth != nil {
		return cfg.UpdateAuth(authJSONPath)
	}
	return updateAuthJSONForRelay(authJSONPath)
}

// relayBypass resolves the personal-key bypass: the harness-keyed
// SkipRelayReport when the kit filled it, else the legacy opencode
// check.
func (cfg relayInjectorConfig) relayBypass(authJSONPath string) (bool, string) {
	if cfg.SkipRelayReport != nil {
		return cfg.SkipRelayReport(authJSONPath)
	}
	return shouldSkipRelay(authJSONPath)
}

// attempt runs ONE full injection attempt: health gate → personal-key
// bypass → bounded fetch loop → config apply → auth entry → restart
// trigger. It is the shared body of the boot window (healthWait = the
// 5-minute boot bound) and every re-arm cycle (healthWait = 0: probe
// once; mid-pod-life an unhealthy opencode is a retryable outcome, not a
// 5-minute block). The caller owns metric ticks and the re-arm decision —
// the attempt only reports.
func (cfg relayInjectorConfig) attempt(ctx context.Context, lg *zap.Logger, healthWait time.Duration) rearmAttemptResult {
	// Wait for opencode to be healthy (bounded by healthWait).
	deadline := time.Now().Add(healthWait)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return rearmAttemptResult{outcome: rearmOutcomeCanceled}
		default:
		}
		if cfg.HealthCheck() {
			break
		}
		select {
		case <-ctx.Done():
			return rearmAttemptResult{outcome: rearmOutcomeCanceled}
		case <-time.After(2 * time.Second):
		}
	}
	if !cfg.HealthCheck() {
		lg.Warn("relay injector: opencode not healthy, skipping relay config this attempt")
		relayFreeModelsState.Store(2)
		return rearmAttemptResult{outcome: relayOutcomeUnhealthyTimeout, retryable: true}
	}

	// Check whether to skip relay (harness-keyed: the opencode arm
	// reads opencode's auth.json for a personal zen key; the pi arm has
	// no such credential path — see newRelayInjectorKit).
	if skip, reason := cfg.relayBypass(cfg.AuthJSONPath); skip {
		lg.Info("relay injector: skipping relay injection", zap.String("reason", reason))
		return rearmAttemptResult{outcome: relayOutcomeSkippedPersonalKey}
	}
	if cfg.AgentConfigWriter == nil {
		lg.Warn("relay injector: ConfigWriter is nil, skipping relay injection")
		return rearmAttemptResult{outcome: relayOutcomeWriterNil}
	}

	// Fetch the live free model list from the running opencode. Retry for
	// up to FetchDeadline on BOTH empty catalogs and transient errors —
	// the catalog race (injector runs before opencode's provider catalog
	// is initialized, ~16s after startup) AND boot-time network
	// transients (e.g. "decode /provider: unexpected EOF" while
	// models.dev is unreachable). Each re-arm cycle runs this same
	// bounded loop once (#910).
	retryDelay := cfg.FetchRetryDelay
	if retryDelay <= 0 {
		retryDelay = defaultFreeModelFetchRetryDelay
	}
	fetchDeadline := time.Now().Add(cfg.FetchDeadline)
	if cfg.FetchDeadline <= 0 {
		fetchDeadline = time.Now().Add(defaultFreeModelFetchDeadline)
	}
	effectiveDeadline := time.Until(fetchDeadline)
	fetch := fetchFreeModels
	if cfg.FetchFreeModels != nil {
		fetch = cfg.FetchFreeModels
	}
	var models []opencode.RelayModel
	for {
		var fetchErr error
		models, fetchErr = fetch(ctx, cfg.OpenCodeBaseURL, cfg.OpenCodePassword)
		if fetchErr != nil {
			if time.Now().After(fetchDeadline) {
				// #901 G8: terminal for this attempt — loud Warn +
				// state surfaced in statusz + fetch_failed tick so the
				// degraded state is visible instead of silence. The
				// re-arm loop owns recovery from here (#910): bounded
				// backoff, not a pod-lifetime sentence.
				lg.Warn("relay injector: free models UNAVAILABLE this attempt - free-tier routing degraded, re-arm scheduled",
					zap.Error(fetchErr),
					zap.Duration("deadline", effectiveDeadline))
				relayFreeModelsState.Store(2)
				return rearmAttemptResult{outcome: relayOutcomeFetchFailed, retryable: true}
			}
			lg.Warn("relay injector: transient error fetching free models, retrying",
				zap.Error(fetchErr),
				zap.Duration("retryIn", retryDelay))
		} else if len(models) > 0 {
			break
		}
		// Catalog-empty terminal — ONLY for a clean fetch with an
		// empty catalog (#906 F3: fetch ERRORS are fetch_failed, fired
		// in the fetchErr branch above; without this guard a final-
		// iteration error could tick both outcomes and conflate the
		// two failure modes the counter exists to distinguish).
		if fetchErr == nil && time.Now().After(fetchDeadline) {
			lg.Warn("relay injector: no free opencode models found after deadline, skipping relay config this attempt")
			relayFreeModelsState.Store(2)
			return rearmAttemptResult{outcome: relayOutcomeNoFreeModels, retryable: true}
		}
		if fetchErr == nil {
			lg.Info("relay injector: no free models yet (catalog still initializing), retrying")
		}
		select {
		case <-ctx.Done():
			return rearmAttemptResult{outcome: rearmOutcomeCanceled}
		case <-time.After(retryDelay):
		}
	}
	lg.Info("relay injector: fetched free models", zap.Int("count", len(models)))

	// Shutdown-window guard: ctx may have died during the fetch (the
	// fetch loop only re-checks between retries). Do not write config
	// or trigger a restart while the pod is going down — the next
	// agentd generation re-runs the injector from scratch.
	if ctx.Err() != nil {
		return rearmAttemptResult{outcome: rearmOutcomeCanceled}
	}

	// Build and write the relay config via the AgentConfigWriter
	// seam. Apply merges the relay provider block into the
	// existing config (providers + model) and writes atomically
	// (temp + rename). The opencode adapter owns the deep-merge
	// semantics, the opencode-relay provider block shape, and the
	// disabled_providers entry — none of those leak through the
	// agent.AgentConfigWriter interface.
	restartRequired, err := cfg.AgentConfigWriter.Apply(agent.AgentConfigInput{
		Relay: &agent.RelayState{
			URL:    cfg.RelayURL,
			Models: relayModelsToAgent(models),
		},
	})
	if err != nil {
		lg.Warn("relay injector: failed to write agent config", zap.Error(err))
		relayFreeModelsState.Store(2)
		return rearmAttemptResult{outcome: relayOutcomeConfigWriteFailed, retryable: true}
	}
	// The relay provider just joined the harness's served catalog — the
	// model pre-flight's image-catalog probe must not serve a stale
	// cache to the very next spawn.
	invalidateModelCatalogCache()
	// restartRequired is always true for the opencode adapter
	// (no hot reload). The branch documents the seam contract —
	// a future agent that hot-reloads returns false and the
	// kill+restart is correctly skipped.
	if !restartRequired {
		lg.Info("relay injector: agent reports no restart required; skipping kill")
		relayFreeModelsState.Store(1)
		return rearmAttemptResult{outcome: relayOutcomeSuccessNoRestart, applied: true}
	}
	lg.Info("relay injector: wrote relay config",
		zap.String("path", cfg.AgentConfigPath),
		zap.Int("models", len(models)),
		zap.String("relayHost", relayURLHost(cfg.RelayURL)))

	// Update auth with the relay credential (harness-keyed: the opencode
	// arm writes the opencode-relay entry to opencode's auth.json; the
	// pi arm no-ops — the writer's relay Apply rendered the apiKey into
	// models.json where pi reads it). Non-retryable:
	// Apply already set the writer's relay state, so a re-arm cycle
	// would disarm via the HasRelay() short-circuit without ever
	// retrying the auth write — retryable would buy one guaranteed
	// wasted cycle and a misleading tick pair. Terminal for this
	// generation, same as the one-shot injector; loud via the warn +
	// degraded state.
	if err := cfg.updateAuthForRelay(cfg.AuthJSONPath); err != nil {
		lg.Warn("relay injector: failed to update auth.json", zap.Error(err))
		relayFreeModelsState.Store(2)
		return rearmAttemptResult{outcome: relayOutcomeAuthWriteFailed}
	}
	lg.Info("relay injector: updated auth.json with opencode-relay entry")

	// Second shutdown-window guard: the auth write is the last step
	// before the restart trigger.
	if ctx.Err() != nil {
		return rearmAttemptResult{outcome: rearmOutcomeCanceled}
	}

	// Kill opencode — the supervisor restarts it and reads the new config.
	// The relay state is already stored in the ConfigWriter (set above
	// via SetRelay), so the secrets apply pipeline's Rebuild() will preserve it.
	//
	// Stacking guard (re-checked HERE, not just at cycle entry): if a
	// session-aware deferred restart became outstanding while this
	// attempt was fetching/writing (up to FetchDeadline of exposure),
	// skip our own kill — the outstanding deferred restart will restart
	// opencode at the idle transition and read the config we just
	// wrote. Firing our kill anyway would stack a second deferred
	// restart behind it (both firing on the same idle transition).
	// Residual TOCTOU between this check and the kill decision's own
	// defer spawn is microscopic and bounded the same way.
	if cfg.RestartDeferred != nil && cfg.RestartDeferred() {
		lg.Info("relay injector: deferred restart outstanding — skipping relay kill; the deferred restart will apply the new config",
			zap.String("path", cfg.AgentConfigPath))
		relayFreeModelsState.Store(1)
		return rearmAttemptResult{outcome: relayOutcomeSuccess, applied: true}
	}
	//
	// Metric note: "success" counts config APPLICATIONS (relay block
	// written + auth.json updated). The actual process restart may be
	// deferred (unbounded while sessions progress; interrupt-first
	// force path once every busy session stalls) by the
	// session-aware kill decision
	// while sessions are busy — the config takes effect at that restart.
	cfg.KillOpenCode()
	relayFreeModelsState.Store(1)
	lg.Info("relay injector: triggered opencode restart to apply relay config")
	return rearmAttemptResult{outcome: relayOutcomeSuccess, applied: true}
}
