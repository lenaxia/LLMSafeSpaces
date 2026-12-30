// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// boot_harness.go — THE harness-selection point for the boot-time
// config chain (#2164 scope 3, issue #2167).
//
// The AgentConfigWriter ruling (pkg/agent/agentconfig.go): platform
// code holds the interface; the concrete writer is constructed at ONE
// harness-selection point, "analogous to registering a database
// driver". Before this file that point existed for exactly one seam
// (the sidecar's runtime writer, post-#2161) while the boot chain
// constructed opencode writers and wrote opencode-shaped files at
// every site — a pi pod materialized 33 relay models + providers into
// /agentd-config/agent-config.json while pi read /pi-agent: empty,
// get_state model:unknown.
//
// Everything keyed on the workspace's harness (AGENTD_HARNESS; absent
// = opencode, the mixed-fleet encoding) resolves HERE, in this one
// file — the boot-stage arms, the runtime writer, the relay
// injector's model-list source, and the live-agent credential
// stager. Callers (runMaterializeCommand, runSidecarCommand, main,
// maybeStartRelayInjector, wireHTTPServers) RECEIVE these objects
// and stay harness-blind; boot_harness_branch_pin_test.go pins that
// blindness by source inspection.
//
// The opencode arms are the pre-#2167 write sequence verbatim — the
// byte-parity pin (acceptance: "the opencode boot chain is
// byte-unchanged"). The pi arms route every source through the pi
// ConfigWriter, whose rendering lands provider/model/relay/MCP
// config in the files pi reads.
//
// Am. 3c note (per-catalog-read child spawn): this seam deliberately
// sources the relay catalog from the cluster-wide free-models FILE
// (the controller's ConfigMap copy), never from a spawned pi control
// child. The models-route catalog reads (scope 2, podtransport
// Control()) remain one-child-per-read with the API-side ~5s cache
// as the documented budget — out of this scope's write path.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	opencode "github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/agentd/secrets"
	sec "github.com/lenaxia/llmsafespaces/pkg/secrets"
)

// harnessPi names the non-default harness this file arms (compared via
// harnessFromEnv/harnessIsPi — the existing key resolvers).
const harnessPi = "pi"

// materializeBootChain is the harness-keyed materialize write stage:
// the sequence of boot-time config writes runMaterializeCommand
// performs after the batch is staged. Both arms implement the same
// contract with different mechanics — opencode keeps the pre-#2167
// direct-write sequence (byte parity), pi routes every source through
// the AgentConfigWriter so the bytes land in the files pi reads.
type materializeBootChain interface {
	// Harness reports the harness this chain serves (diagnostics).
	Harness() string
	// ApplyProviders lands the materialized provider set and its
	// credentials where the harness reads them. A returned error is a
	// hard failure (the caller exits 3, kubelet surfaces
	// CrashLoopBackOff with a reason — never a never-Ready zombie).
	ApplyProviders(m *secrets.Materializer, stderr io.Writer) error
	// ApplyMCPServers lands the staged MCP servers. No-op when none
	// are staged (byte-equivalent to the pre-Epic-53 output).
	ApplyMCPServers(m *secrets.Materializer, stderr io.Writer)
	// ApplyPreBootRelay runs pre-boot relay Phase C (the 2026-06-23
	// cold-start optimization): pre-render the relay block before the
	// harness starts. Returns false ONLY on a hard failure (catalog
	// decode or config write), which the caller turns into exit 3.
	ApplyPreBootRelay(stderr io.Writer, lg *zap.Logger) bool
	// ApplyWorkspaceModel resolves and lands the workspace default
	// model (workspace-config.json, sibling of the secrets batch).
	ApplyWorkspaceModel(secretsPath string)
}

// newMaterializeBootChain is the harness-selection point for the
// materialize write stage. The pi arm constructs the pi ConfigWriter
// over the shared agent dir (LLMSAFESPACES_PI_AGENT_DIR) with the
// admin-prompt side-car source and the platform MCP entry; the
// opencode arm needs no writer instance (its writes are the legacy
// direct-file sequence; the pre-boot relay step constructs the
// opencode writer itself, exactly as before). An unknown harness
// value fails CLOSED with the typed UnknownHarnessError (#2222 gap
// 1): the caller exits 3 (kubelet surfaces CrashLoopBackOff with the
// reason) — never the wrong-shape opencode write sequence against a
// harness this build does not know.
func newMaterializeBootChain(cfg materializeConfig, getenv func(string) string, stderr io.Writer) (materializeBootChain, error) {
	t, err := agentdHarnessType(getenv)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "materialize: %v\n", err)
		return nil, err
	}
	if t == agent.AgentTypePi {
		return newPiMaterializeChain(cfg, getenv, stderr), nil
	}
	return &opencodeMaterializeChain{cfg: cfg}, nil
}

// --- opencode arm (byte parity) -------------------------------------------

// opencodeMaterializeChain preserves the pre-#2167 materialize write
// sequence verbatim: FlushProviders → auth-store merge →
// applyMCPServersToConfig → applyPreBootRelay → applyWorkspaceConfig,
// each with its original failure semantics (flush hard-fails; the
// auth-store merge and MCP/model writes degrade loudly). The parity
// pin (acceptance #2) depends on this arm being a delegation, not a
// re-implementation.
type opencodeMaterializeChain struct {
	cfg materializeConfig
}

func (c *opencodeMaterializeChain) Harness() string { return "opencode" }

func (c *opencodeMaterializeChain) ApplyProviders(m *secrets.Materializer, stderr io.Writer) error {
	// Flush staged llm-provider secrets to AgentConfigPath so opencode
	// reads them at startup. Without this, the config file is empty and
	// opencode boots with no provider credentials.
	if flushErr := m.FlushProviders(opencode.FormatOpenCodeConfig); flushErr != nil {
		_, _ = fmt.Fprintf(stderr, "materialize: flush providers: %v\n", flushErr)
		return flushErr
	}

	// #1296: ALSO write the staged providers into opencode's auth store
	// (auth.json). The config file alone does not register providers with
	// opencode's session runner — availability comes from the auth store,
	// and nothing else writes non-relay credentials there at boot: the
	// reload path's StageCredentials PUTs to a LIVE opencode (never up at
	// bootstrap), and the relay injector writes only the relay entry. On
	// fresh pods every non-relay provider was "Model unavailable" forever.
	// The write is a MERGE (preserves existing entries — e.g. the relay
	// entry and opencode's own live writes) at the #1296 mode (0660,
	// shared-gid read+write across the uid split). Failure doctrine
	// matches the pre-boot relay's auth write: log, continue — a
	// CrashLoop over the auth store wedges harder than a degraded boot.
	// #2534 follow-up: called even when nothing is staged, so the
	// writer's drop-only pass can remove a stale empty-key entry (it
	// rewrites the store only when it dropped something).
	if authErr := writeStagedProvidersToAuthStoreW(stderr, preBootAuthJSONPath(c.cfg.home), m.StagedProviders()); authErr != nil {
		_, _ = fmt.Fprintf(stderr, "materialize: auth store merge: %v\n", authErr)
	}
	return nil
}

func (c *opencodeMaterializeChain) ApplyMCPServers(m *secrets.Materializer, _ io.Writer) {
	// The mcp section write is delegated with the staged list at
	// applyMCPServersToConfig's call shape (read-modify-write of the
	// FlushProviders output; no-op when empty).
	applyMCPServersToConfig(c.cfg.toPaths().AgentConfigPath, m.StagedMCPServers())
}

func (c *opencodeMaterializeChain) ApplyPreBootRelay(stderr io.Writer, lg *zap.Logger) bool {
	return applyPreBootRelay(stderr, c.cfg, lg)
}

func (c *opencodeMaterializeChain) ApplyWorkspaceModel(secretsPath string) {
	applyWorkspaceConfig(c.cfg.toPaths().AgentConfigPath, secretsPath)
}

// --- pi arm ---------------------------------------------------------------

// piMaterializeChain routes the materialize write stage through the pi
// ConfigWriter over the shared agent dir: Providers (with their
// credentials — models.json apiKey / auth.json rendering, the pi
// writer owns both), MCPServers, Relay, and the workspace Model all
// land via writer.Apply, so /pi-agent carries the full config surface
// pi reads at spawn. No opencode-shaped file is written on this arm
// (no agent-config.json, no opencode auth-store merge — Am. 3a's
// design note: pi credentials land via the writer).
type piMaterializeChain struct {
	cfg materializeConfig
	w   *pi.ConfigWriter
	// embeddedModel carries the provider-Default model ("first
	// provider with a Default wins" — the staged credentials'
	// declared default, resolved over the interchange view's entries)
	// from ApplyProviders to ApplyWorkspaceModel: on opencode the
	// embedded model rides FlushProviders' verbatim bytes into
	// agent-config.json; on pi the writer's Providers conversion
	// ignores it (the Model source is its own Apply field), so the
	// arm re-applies it as the Model source when no workspace default
	// exists (outcome parity).
	embeddedModel string
}

func newPiMaterializeChain(cfg materializeConfig, getenv func(string) string, stderr io.Writer) *piMaterializeChain {
	// The platform MCP entry (the llmsafespaces loopback this sidecar
	// serves) rides every mcp.json render. The password read gates it
	// exactly as the opencode arm's does (applyPreBootRelay's read): a
	// failed read stamps NO entry and warns — never an
	// enabled-but-unauthenticated one that would 401 every call
	// (#847). The read resolves through #2169's file-first,
	// env-fallback channel (resolveAgentPasswordFrom): the uid-2000
	// sidecar cannot read the 0600 uid-1000 /sandbox-cfg/password —
	// by design 0051 — and its credential channel is the
	// controller-projected AGENTD_SIDECAR_PASSWORD env. The pre-fix
	// file-only read left every pi sidecar pod's mcp.json without the
	// platform entry ("open /sandbox-cfg/password: permission
	// denied", 2026-12-27, fresh-PVC workspace 57d76dfa).
	pw, pwErr := resolveAgentPasswordFrom(effectivePasswordFilePath(), getenv)
	if pwErr != nil {
		_, _ = fmt.Fprintf(stderr, "materialize: password read failed, pi MCP entry not stamped: %v\n", pwErr)
	}
	var opts []pi.ConfigWriterOption
	if entry, ok := platformAgentMCPServerEntry(pw); ok {
		opts = append(opts, pi.WithPlatformMCPEntry(entry))
	}
	opts = append(opts, pi.WithAdminPromptPath(effectiveAdminPromptPath()))
	w := newPiConfigWriter(sidecarPiAgentDir(), opts...)
	return &piMaterializeChain{cfg: cfg, w: w}
}

func (c *piMaterializeChain) Harness() string { return harnessPi }

func (c *piMaterializeChain) ApplyProviders(m *secrets.Materializer, stderr io.Writer) error {
	// The FULL provider set — including the auth-store-delivered zen
	// credentials the opencode view skips — as agent-neutral entries
	// (#2193: the seam carries typed entries; each arm's writer renders
	// its own format — no arm parses a sibling arm's output). The zen
	// credential is a bare first-party entry, which the pi writer lands
	// in auth.json keyed by id: exactly the {"opencode": key} shape the
	// relay bypass keys on, so a paying user's boot behavior is
	// identical on either harness (review r1: the blanket no-bypass
	// premise was false — a pi pod CAN hold a personal opencode-zen
	// key).
	entries, viewErr := providerInterchangeEntries(m.StagedProviders(), os.Getenv)
	if viewErr != nil {
		// Fail-closed (#2222 gap 1): no provider write happens against
		// a harness whose interchange view is unknown — hard failure,
		// exit 3 (the chain's contract).
		_, _ = fmt.Fprintf(stderr, "materialize: %v\n", viewErr)
		return viewErr
	}
	if entries == nil {
		return nil // no staged providers: no-op (FlushProviders parity)
	}

	// Capture the provider-Default model for the model step (see the
	// field comment: outcome parity with the opencode arm, where the
	// embedded model rides the flushed bytes) — the formatter's
	// first-wins rule, over the entries the view kept.
	c.embeddedModel = firstDefaultModel(entries)

	// Credentials land HERE (Am. 3a): the pi writer's Providers
	// rendering writes custom-endpoint keys into models.json apiKey
	// and first-party keys into auth.json — both inside the agent dir
	// pi reads. No opencode auth-store merge runs on this arm.
	if _, err := c.w.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{Providers: entries},
	}); err != nil {
		_, _ = fmt.Fprintf(stderr, "materialize: pi provider apply: %v\n", err)
		return err
	}
	return nil
}

func (c *piMaterializeChain) ApplyMCPServers(m *secrets.Materializer, stderr io.Writer) {
	staged := m.StagedMCPServers()
	if len(staged) == 0 {
		return // byte-parity with applyMCPServersToConfig's empty no-op
	}
	entries := make([]agent.MCPServerEntry, len(staged))
	for i, s := range staged {
		entries[i] = agent.MCPServerEntry{
			Name: s.Name, Transport: s.Transport, URL: s.URL,
			Command: s.Command, Args: s.Args, TimeoutMs: s.TimeoutMs,
			Env: s.Env, Headers: s.Headers,
		}
	}
	if _, err := c.w.Apply(agent.AgentConfigInput{
		MCPServers: &agent.MCPServerChange{Servers: entries},
	}); err != nil {
		// Degrade loudly, keep boot: the opencode arm's mcp write
		// failures were swallowed (best-effort write); the next resync
		// re-applies the full source set.
		_, _ = fmt.Fprintf(stderr, "materialize: pi mcp apply: %v\n", err)
	}
}

func (c *piMaterializeChain) ApplyPreBootRelay(stderr io.Writer, lg *zap.Logger) bool {
	relayURL := os.Getenv("INFERENCE_RELAY_BASEURL")
	if relayURL == "" {
		return true // skipped_no_relay_url — the controller runs no relay
	}
	models, present, err := readFreeModelsFile(effectiveFreeModelsPath())
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "materialize: pre-boot relay (error_catalog_decode): %v\n", err)
		return false
	}
	if !present {
		return true // skipped_no_catalog — falls through to the runtime paths
	}
	if len(models) == 0 {
		return true // skipped_empty_catalog
	}
	// Personal-key bypass, pi edition (review r1): shouldSkipRelay's
	// predicate over the pi agent dir's auth.json — the writer renders
	// the staged kind=opencode (zen) credential there (first-party
	// first-party block → {"opencode": {"type":"api_key","key":…}}),
	// so a paying user skips the relay on EITHER harness. Absent file
	// (zero-credential user, or providers not yet applied on the early
	// path) = fresh pod = proceed, same as the opencode arm.
	if skip, reason := shouldSkipRelay(c.piAuthJSONPath()); skip {
		if lg != nil {
			lg.Info("pre-boot relay: skipping", zap.String("reason", reason), zap.String("path", c.piAuthJSONPath()))
		}
		_, _ = fmt.Fprintf(stderr, "materialize: pre-boot relay outcome=skipped_personal_key\n")
		return true
	}
	if _, err := c.w.Apply(agent.AgentConfigInput{
		Relay: &agent.RelayState{URL: relayURL, Models: relayModelsToAgent(models)},
	}); err != nil {
		_, _ = fmt.Fprintf(stderr, "materialize: pre-boot relay (error_config_write): %v\n", err)
		return false
	}
	// updateAuthJSONForRelay must NOT run here (the issue's design
	// note): the pi writer owns credentials — the relay's apiKey
	// renders into models.json, and pi's auth.json never carries an
	// opencode-relay entry.
	if lg != nil {
		lg.Info("pre-boot relay: wrote relay config",
			zap.Int("models", len(models)),
			zap.String("dir", sidecarPiAgentDir()),
			zap.String("relayHost", relayURLHost(relayURL)))
	}
	_, _ = fmt.Fprintf(stderr, "materialize: pre-boot relay outcome=applied\n")
	return true
}

// piAuthJSONPath is the auth.json the pi writer renders inside the
// agent dir — the bypass predicate's read location on a pi pod (the
// render target in farm mode: piAgentFilePath).
func (c *piMaterializeChain) piAuthJSONPath() string {
	return piAgentFilePath("auth.json")
}

func (c *piMaterializeChain) ApplyWorkspaceModel(secretsPath string) {
	// workspace-config.json lives alongside the secrets batch
	// (/sandbox-cfg), written by the API when the user picks a default.
	configPath := filepath.Join(filepath.Dir(secretsPath), "workspace-config.json")
	data, err := os.ReadFile(configPath)
	if err != nil {
		c.applyFallbackModel()
		return // absent = no workspace default
	}
	var wsCfg struct {
		DefaultModel string `json:"defaultModel"`
	}
	if json.Unmarshal(data, &wsCfg) != nil || wsCfg.DefaultModel == "" {
		c.applyFallbackModel()
		return
	}
	// The pi writer resolves the selection against ITS rendered provider
	// set (custom endpoints + first-party + the relay entry applied
	// above — the ordering note: providers → MCP → relay → model) and
	// writes pi's own model-resolution marker when unresolvable: the
	// writer-side twin of resolveModelWithProvider, so an unusable
	// default is OMITTED from settings.json instead of poisoning pi's
	// startup model (the 2026-08-16 incident class, pi parity).
	c.applyModel(wsCfg.DefaultModel)
}

// applyFallbackModel applies the formatter's embedded provider-Default
// when no workspace default exists — the outcome twin of the opencode
// arm, where the embedded model rides FlushProviders' verbatim bytes.
// No embedded default either: nothing is being substituted, so any
// model-resolution marker from an earlier boot is stale and must be
// removed (a cleared selection must not keep refusing spawns — the
// marker is the spawn gate's input, applyWorkspaceConfig parity).
func (c *piMaterializeChain) applyFallbackModel() {
	if c.embeddedModel != "" {
		c.applyModel(c.embeddedModel)
		return
	}
	_ = os.Remove(piModelWarnPathFromEnv())
}

func (c *piMaterializeChain) applyModel(model string) {
	sel := agent.ModelSelection(model)
	if _, err := c.w.Apply(agent.AgentConfigInput{
		Model: &sel,
	}); err != nil {
		// Degrade loudly, keep boot (applyWorkspaceConfig's writes were
		// best-effort): the next resync re-applies. The writer REFUSED
		// the selection (tsk-cloven-loggia-thirsts: an unresolvable claim
		// is a render error — agent.UnresolvedModelError naming the id
		// and the catalog); the boot records the failed selection in the
		// model-resolution marker so healthz relays it into the
		// AgentHealthy condition and the spawn pre-flight gate refuses
		// worker sessions until it heals — the pre-fix silent path (omit
		// + healthy-looking apply + harness-default fallback) is gone.
		if log != nil {
			log.Warn("materialize: pi model apply failed — the selection does not resolve against the rendered catalog; the harness default would take over", zap.String("model", model), zap.Error(err))
		}
		writeModelResolutionWarning(piModelWarnPathFromEnv(), model)
		return
	}
	// A landed selection clears any marker a previous failed apply left
	// (stale-marker hygiene, applyWorkspaceConfig parity).
	_ = os.Remove(piModelWarnPathFromEnv())
}

// --- runtime writer construction ------------------------------------------

// newRuntimeBootConfigWriter is the harness-selection point for the
// runtime AgentConfigWriter (the post-materialize construction every
// runtime path holds): the opencode writer + the unconditional boot
// stamp (ensureBootAgentConfig — the #857 stamp-before-read guarantee
// and the 2026-08-15 unconditional-write lesson), or the pi writer +
// its stamp over the shared agent dir (ensureBootPiConfig). The
// opencode arm replaces sidecar_mode/main's inline
// ensureBootAgentConfig call ONE-for-ONE (same options, same
// position); the pi arm replaces sidecar_mode's construct-then-swap —
// a pi boot no longer constructs (and stamps) the opencode writer at
// all, so agent-config.json is never written on a pi pod. An unknown
// harness value fails CLOSED with the typed UnknownHarnessError
// (#2222 gap 1): the process refuses to construct an opencode-shaped
// writer against a harness it does not know — the caller treats the
// error as a boot failure.
func newRuntimeBootConfigWriter(getenv func(string) string, password string) (agent.AgentConfigWriter, error) {
	t, err := agentdHarnessType(getenv)
	if err != nil {
		return nil, err
	}
	if t == agent.AgentTypePi {
		return ensureBootPiConfig(sidecarPiAgentDir(), adminPromptPathFromEnv(), password), nil
	}
	bootCfgPath, bootPromptPath, bootDirsPath, bootRolesPath := bootAgentConfigPathsWithEnv()
	return ensureBootAgentConfig(bootCfgPath, bootPromptPath, bootDirsPath, bootRolesPath, password), nil
}

// --- relay injector kit ----------------------------------------------------

// relayInjectorKit is the runtime relay injector's harness-keyed
// surface (#2167: "the relay injector's model-list source must be
// harness-aware: the relay fleet/router catalog, not the opencode
// HTTP probe"): how the free-model list is discovered, what the
// post-write auth step does, and whether the personal-key bypass
// applies. The opencode kit is the legacy trio verbatim; the pi kit
// reads the cluster-wide catalog file and owns no opencode auth
// surface.
type relayInjectorKit struct {
	FetchFreeModels func(ctx context.Context, baseURL, password string) ([]opencode.RelayModel, error)
	UpdateAuth      func(authJSONPath string) error
	SkipRelayReport func(authJSONPath string) (bool, string)
}

// newRelayInjectorKit resolves the kit at the harness-selection point.
// An unknown harness value fails CLOSED with the typed
// UnknownHarnessError (#2222 gap 1): the opencode kit's model-list
// source is the opencode HTTP probe — wiring it against an unknown
// harness is exactly the wrong-shape probe class. The caller skips
// the injector (fail-closed) and logs the refusal.
func newRelayInjectorKit(getenv func(string) string) (relayInjectorKit, error) {
	t, err := agentdHarnessType(getenv)
	if err != nil {
		return relayInjectorKit{}, err
	}
	if t == agent.AgentTypePi {
		return relayInjectorKit{
			FetchFreeModels: fetchFreeModelsFromCatalogFile,
			// pi: the writer owns credentials — the relay apiKey renders
			// into models.json at the injector's Apply; there is no
			// opencode auth.json to update (the issue's design note
			// against updateAuthJSONForRelay on pi).
			UpdateAuth: func(string) error { return nil },
			// pi: the personal-key bypass reads the pi agent dir's
			// auth.json (the writer renders the staged kind=opencode
			// zen credential there — review r1: the no-bypass premise
			// was false; a paying user skips the relay on either
			// harness). The injector's own path argument (opencode's
			// auth store) is ignored.
			SkipRelayReport: func(string) (bool, string) {
				return shouldSkipRelay(piAgentFilePath("auth.json"))
			},
		}, nil
	}
	return relayInjectorKit{
		FetchFreeModels: fetchFreeModels,
		UpdateAuth:      updateAuthJSONForRelay,
		SkipRelayReport: shouldSkipRelay,
	}, nil
}

// providerInterchangeEntries converts the staged provider data into
// the agent-neutral ProviderEntry values the AgentConfigWriter seam
// carries (#2193 — the ONE harness-selection point for the Providers
// source's interchange view, taking over from the harness-keyed
// formatter): the opencode view excludes the auth-store-delivered zen
// credentials (opencode.AuthStoreDelivered — their opencode delivery
// path is the auth-store merge, not the provider map); the pi view
// carries the FULL set — the pi writer delivers first-party keys
// through auth.json, so the zen credential (and the relay bypass that
// keys on it) must ride the entries or it would vanish from the
// writer's source on every re-apply.
//
// nil = nothing staged (the callers' no-op, FlushProviders parity).
// A non-nil empty slice = providers staged but every one filtered out
// by the arm's view (an all-zen set on opencode) — the clear payload,
// matching the formatter's "provider": {} render the writer dropped.
//
// #2222 gap 1: the view is positively keyed on the registry's
// resolved harness — an unknown value (or a registered harness with
// no view here yet) is the typed refusal, never the opencode
// auth-store-filtered view rendered against a harness this build
// does not know.
func providerInterchangeEntries(staged []sec.LLMProviderData, getenv func(string) string) ([]agent.ProviderEntry, error) {
	if len(staged) == 0 {
		return nil, nil
	}
	t, err := agentdHarnessType(getenv)
	if err != nil {
		return nil, err
	}
	switch t {
	case agent.AgentTypePi:
		return providerEntriesFromStaged(staged), nil
	case agent.AgentTypeOpenCode:
		kept := make([]sec.LLMProviderData, 0, len(staged))
		for _, p := range staged {
			if opencode.AuthStoreDelivered(p) {
				continue
			}
			kept = append(kept, p)
		}
		return providerEntriesFromStaged(kept), nil
	default:
		return nil, &agent.UnknownHarnessError{
			Harness: string(t),
			Site:    "provider interchange: no view (add it at cmd/workspace-agentd/boot_harness.go)",
		}
	}
}

// providerEntriesFromStaged performs the staged-data → seam-entry
// field mapping (the neutral vocabulary: Slug is the provider ID each
// harness keys its config by; Label is the model display name; the
// limit pair and the attachment tri-state ride per model; Default is
// the fully-qualified declared default model). Pure conversion — the
// arm's view (zen-skip) is decided by the caller.
func providerEntriesFromStaged(staged []sec.LLMProviderData) []agent.ProviderEntry {
	entries := make([]agent.ProviderEntry, 0, len(staged))
	for _, p := range staged {
		e := agent.ProviderEntry{
			ID:           p.Slug,
			APIKey:       p.APIKey,
			BaseURL:      p.BaseURL,
			Default:      p.Default,
			IsIRSABacked: p.IsIRSABacked,
			Region:       p.Region,
		}
		if len(p.Models) > 0 {
			e.Models = make([]agent.ProviderModelEntry, 0, len(p.Models))
			for _, m := range p.Models {
				if p.IsIRSABacked {
					// Credentials seeded before the platform table
					// existed carry bare IDs; fill the undeclared
					// name/limits here so the harness never falls back
					// to its own default window.
					m = sec.EnrichBedrockModel(m)
				}
				e.Models = append(e.Models, agent.ProviderModelEntry{
					ID:           m.ID,
					Name:         m.Label,
					ContextLimit: m.ContextLimit,
					OutputLimit:  m.OutputLimit,
					Attachment:   m.Attachment,
				})
			}
		}
		entries = append(entries, e)
	}
	return entries
}

// firstDefaultModel resolves the provider-Default model over the
// entries a view kept — the formatter's first-wins rule ("First
// provider with a Default wins", formatConfig). The pi materialize
// chain re-applies it as the Model source when no workspace default
// exists (the outcome twin of the opencode arm, where the model rides
// FlushProviders' verbatim bytes).
func firstDefaultModel(entries []agent.ProviderEntry) string {
	for _, e := range entries {
		if e.Default != "" {
			return e.Default
		}
	}
	return ""
}

// fetchFreeModelsFromCatalogFile is the pi arm of the injector's
// model-list source: the cluster-wide free-models catalog file (the
// relay fleet/router catalog the controller publishes as a ConfigMap
// and platform-init copies to /sandbox-cfg/free-models.json) — the
// SAME source the pre-boot relay reads. Never the opencode HTTP probe
// (GET /provider on :4096): a pi pod runs no opencode server, and
// :4096 is the pi bridge, which 404s opencode-shaped calls. An absent
// file returns (nil, nil) — the injector's bounded retry loop treats
// an empty catalog as "not yet available" and re-arms, exactly as the
// opencode probe treats a not-yet-connected provider.
func fetchFreeModelsFromCatalogFile(ctx context.Context, _, _ string) ([]opencode.RelayModel, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	models, present, err := readFreeModelsFile(effectiveFreeModelsPath())
	if err != nil {
		return nil, err
	}
	if !present {
		return nil, nil // catalog not published yet — retryable empty
	}
	return models, nil
}

// --- live-agent credential staging (Am. 3a) --------------------------------

// credentialStager is the runtime "make the LIVE agent process pick
// up new provider credentials" seam. The opencode arm PUTs to the
// live opencode auth store (StageCredentials); the pi arm is a no-op —
// pi children read config at spawn, so the writer's Providers Apply
// above IS the staging (credentials already landed in models.json /
// auth.json). Am. 3a: pi skips silently — never the recurring
// 404 warn-noise the opencode HTTP call produced on pi pods.
type credentialStager func(ctx context.Context, staged []sec.LLMProviderData) error

// newCredentialStager resolves the stager at the harness-selection
// point. The opencode client is constructed HERE (never at the apply
// call site — the "concrete at the call site" anti-pattern the
// #2164 ruling indicts). An unknown harness value fails CLOSED
// (#2222 gap 1): the returned stager answers every call with the
// typed UnknownHarnessError — the opencode auth-store PUT is a
// wrong-shape probe this seam refuses to run against an unknown
// harness. (The process-level entry validation makes this
// unreachable in production; the in-seam refusal is the
// defense-in-depth belt for tests and future call sites.)
func newCredentialStager(getenv func(string) string, password string, lg *zap.Logger) credentialStager {
	t, err := agentdHarnessType(getenv)
	if err != nil {
		return func(context.Context, []sec.LLMProviderData) error { return err }
	}
	if t == agent.AgentTypePi {
		return func(context.Context, []sec.LLMProviderData) error { return nil }
	}
	// getAgentAddr: localhost:AgentPort in production (set once at
	// boot); the seam tests point it at a real binary.
	oc := opencode.NewClient(getAgentAddr(), password, lg,
		// #2238 production wiring: the generation pin from the process
		// latch (resolved once at boot — server_generation.go): a
		// memory read at construction, never a wire probe. The stager is
		// constructed before the harness answers, so the closure re-pins
		// from the latch per apply (idempotent, one atomic store — the
		// boot-window convergence; credential applies land post-boot
		// when the latch is already resolved).
		opencode.WithServerGeneration(agentdServerGeneration.Load()))
	return func(ctx context.Context, staged []sec.LLMProviderData) error {
		oc.PinServerGeneration(agentdServerGeneration.Load())
		// Serialized against the boot credential sweep's list→delete
		// (boot_credential_sweep.go), so the sweep never deletes a key
		// this push just bound.
		opencodeCredentialWriteMu.Lock()
		defer opencodeCredentialWriteMu.Unlock()
		err := oc.StageCredentials(ctx, staged)
		// 2.x: the PUT above never reaches auth.json; re-merge the batch
		// into the file so a superseded boot-time key does not linger
		// (auth_store_resync.go).
		if syncErr := syncAuthStoreFileAfterStage(getenv("HOME"), staged, agentdServerGeneration.Load()); syncErr != nil && lg != nil {
			lg.Warn("credential stage: auth.json resync failed", zap.Error(syncErr))
		}
		return err
	}
}

// --- landed-where-read observability (Am. 3b) -------------------------------

// configLandedReport derives the statusz config:landed-where-read
// block from the runtime writer: a type-assert of
// agent.ConfigLandedReporter off the AgentConfigWriter the process
// already holds — never a concrete construction. A writer that does
// not implement the surface reports unknown (not unhealthy): the
// invariant is observability, not a readiness gate (a torn config
// self-heals on the next resync; failing readyz would block the
// resync path that heals it).
func configLandedReport(writer agent.AgentConfigWriter, harness string) *agentd.ConfigLandedReport {
	if reporter, ok := writer.(agent.ConfigLandedReporter); ok {
		s := reporter.ConfigLandedWhereRead()
		return &agentd.ConfigLandedReport{
			Landed:   s.Landed,
			Harness:  harness,
			Location: s.Location,
			Torn:     s.Torn,
			Reason:   s.Reason,
		}
	}
	return &agentd.ConfigLandedReport{Harness: harness, Reason: "writer reports no landed state"}
}

// platformAgentMCPServerEntry renders the built-in llmsafespaces MCP
// server (this sidecar's own /v1/mcp) as the agent-neutral
// MCPServerEntry — the source shape the pi writer's mcp.json
// consumes. opencode renders the same fields in its own shape via
// injectPlatformAgentConfig's pre-marshal hook (both sites share the
// platformMCPServerName key). enabled=false when password is empty
// (#847: an enabled-but-unauthenticated entry would 401 every
// JSON-RPC call — a missing credential stamps a DISABLED opencode
// entry and NO pi entry, never an enabled one).
//
// #2258: the pi entry carries the connection-scoped caller-identity
// header — "${LLMSAFESPACES_CALLER_SESSION}" — which pi expands from
// the spawning child's env (the supervisor seeds each per-session
// child with its session id, piChildCmd) onto EVERY JSON-RPC request
// of that child's MCP connection; agentd's dispatch choke point
// (mcp_server.go's tools/call arm) derives the calling session from
// it and stamps lsp_injected_session into the tool args — the same
// seam the opencode origin plugin feeds, with no plugin on the pi
// leg. The opencode entry (injectPlatformAgentConfig) deliberately
// carries NO such header: its identity path stays the plugin's,
// byte-identical.
func platformAgentMCPServerEntry(password string) (agent.MCPServerEntry, bool) {
	entry := agent.MCPServerEntry{
		Name:      platformMCPServerName,
		Transport: "http",
		URL:       fmt.Sprintf("http://127.0.0.1:%d/v1/mcp", agentd.AgentdPort),
		// The platform verbs are either fast or legitimately long: the
		// compact verb runs a full synchronous summarization turn (the
		// #2282 CompactCallBudget is 10m at the wire ends) and
		// call_with_model drives a real LLM turn (minutes on big
		// prompts). The MCP client default is 60s — without this, every
		// long-but-healthy verb times out at the CALLER while the
		// server-side budget keeps running (live-verified 2026-12-11: a
		// compact landed server-side at ~60s in, the caller had already
		// timed out). 660s = the compact budget + margin; the fast verbs
		// are unaffected (a timeout is a ceiling, not a wait).
		TimeoutMs: 660_000,
	}
	if password == "" {
		return entry, false
	}
	entry.Headers = map[string]string{
		"Authorization":        "Basic " + basicAuth(password),
		mcpCallerSessionHeader: "${" + piCallerSessionEnv + "}",
	}
	return entry, true
}
