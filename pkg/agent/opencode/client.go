// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/secrets"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// Client communicates with a running opencode instance's HTTP API.
// It implements credential injection via PUT /auth/:providerID (Control API)
// and instance disposal via POST /instance/dispose.
//
// Every opencode endpoint — including /auth/* and /instance/* — is gated
// by HTTP Basic auth with username `agentd.AuthUsername` and the
// per-pod password mounted at /sandbox-cfg/password
// (= OPENCODE_SERVER_PASSWORD env var). Calling these endpoints without
// auth produces 401 + WWW-Authenticate: Basic realm="Secure Area",
// which is what broke the live credential flow in worklog 0125.
type Client struct {
	baseURL    string
	password   string
	httpClient *http.Client
	logger     *zap.Logger

	// Server generation (the 2.4.5 port, #2234): construction-time
	// truth, NOT wire discovery. The pod's supervisor knows the binary
	// pin it verified (sha256 + version) and agentd constructs the
	// client accordingly — withServerGeneration. Unknown (zero value)
	// means the V1 route set: the V1 wire path stays byte-identical
	// (LEG 3 — no probe traffic, no extra round-trips; the strict
	// single-wire-call seam tests pin exactly that). Runtime discovery
	// stays available via Capabilities() (the /api/info body-read
	// probe) for callers that genuinely cannot know. ATOMIC: the
	// supervisor's one-shot boot resolution may land (PinServerGeneration)
	// while consumer goroutines are mid-flight — arms read the pin
	// through isV2Server and converge on the next call.
	v2Server      atomic.Bool
	v2ServerKnown atomic.Bool

	// Capability detection (#1119): probed lazily once per client; see
	// capabilities.go. Upstream changes wire shapes across patch releases,
	// so the adapter detects instead of assuming.
	capsOnce sync.Once
	cached   Capabilities
	// capsSource, when set (by the adapter at send time), consults the
	// adapter-scoped positive-only cache instead of this per-client
	// probe — clients are constructed per resolve, so a per-client cache
	// would re-probe every message.
	capsSource func(ctx context.Context, sessionID string) (Capabilities, error)
}

// withServerGeneration pins the server generation on the client: true
// = the opencode 2.x HttpApi (the seam methods dispatch to their V2
// arms); false = the 1.x line. Once pinned, no generation probing
// happens — the caller owns the truth (the supervisor's binary pin).
func (c *Client) withServerGeneration(v2 bool) *Client {
	c.v2Server.Store(v2)
	c.v2ServerKnown.Store(true)
	return c
}

// PinServerGeneration re-pins the server generation AFTER construction
// — the supervisor wiring's boot-window form (#2238): the process's
// clients exist before the harness answers, and the ONE bounded
// /api/info body-read lands the verdict once it does (never a probe:
// the caller owns the truth). Idempotent; safe while arms run (the pin
// is an atomic read on every dispatch — in-flight V1 calls complete,
// the next call converges).
func (c *Client) PinServerGeneration(v2 bool) {
	c.withServerGeneration(v2)
}

// WithServerGeneration is the Option form of withServerGeneration.
func WithServerGeneration(v2 bool) Option {
	return func(c *Client) {
		c.withServerGeneration(v2)
	}
}

// setCapabilitySource injects the adapter-scoped capability source.
func (c *Client) setCapabilitySource(fn func(ctx context.Context, sessionID string) (Capabilities, error)) {
	c.capsSource = fn
}

type nonRetryableError struct {
	provider   string
	statusCode int
	attempt    int
	// cause, when set, is the underlying failure: the error text
	// delegates to it (the 2.x arms' verdicts are their own
	// diagnosable text — the V1 wording below never fires for them)
	// and Unwrap exposes it for errors.Is/As chains.
	cause error
}

func (e *nonRetryableError) Error() string {
	if e.cause != nil {
		return e.cause.Error()
	}
	return fmt.Sprintf("PUT /auth/%s (attempt %d): client error: HTTP %d", e.provider, e.attempt, e.statusCode)
}

func (e *nonRetryableError) Unwrap() error { return e.cause }

// Option configures a Client at construction.
type Option func(*Client)

// WithHTTPClient injects a pre-configured *http.Client (e.g. one shared
// across many workspaces for connection pooling — M11-a). When unset,
// NewClient allocates a default client with a 10s timeout.
func WithHTTPClient(hc *http.Client) Option {
	return func(c *Client) {
		if hc != nil {
			c.httpClient = hc
		}
	}
}

// NewClient creates a Client targeting the given opencode base URL.
//
// password is the value mounted at /sandbox-cfg/password inside the
// sandbox pod and exported to opencode as OPENCODE_SERVER_PASSWORD. It
// is the SAME secret used by every other agentd → opencode call (see
// cmd/workspace-agentd/main.go OpenCodeClient). Passing the empty
// string is allowed (so unit tests that don't need auth-gated paths
// still work) but will fail against a real opencode server with 401.
func NewClient(baseURL, password string, logger *zap.Logger, opts ...Option) *Client {
	if logger == nil {
		logger = zap.NewNop()
	}
	c := &Client{
		baseURL:  baseURL,
		password: password,
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
		},
		logger: logger,
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// PushCredentials writes each provider's API key to opencode's auth store
// via PUT /auth/:providerID (V1) or POST /api/credential (V2). This writes
// to the live auth store but does NOT trigger provider state refresh —
// call DisposeInstance or (future) RefreshProviders afterward to pick up
// the new credentials.
//
// IRSA-backed providers (p.IsIRSABacked), and any provider with an empty
// p.APIKey, are SKIPPED here — never PUT/POSTed to the auth store at all —
// and instead have any EXISTING stored credential for their slug actively
// REMOVED (best-effort DeleteCredentialV2; a 404 counts as success, a
// delete failure on a provider that was never pushed to this path is
// not fatal to the batch).
//
// This guard exists because setAuth/setAuthV2 (below) had no such check:
// an IRSA-backed secrets.LLMProviderData structurally carries APIKey=""
// (secrets.LLMProviderData.Validate rejects a non-empty one), and pushing
// that verbatim creates a {"type":"key","key":""} credential in opencode's
// auth store that PRE-EMPTS the SigV4/IRSA credential path on every later
// request (model-resolver.ts's credential-to-settings mapping checks
// credential.type=="key" before the Bedrock-specific sigv4-forcing branch) —
// surfacing as "Missing auth credential: value" on real, fresh generation
// requests. The boot-time file writer (secrets.go's
// writeStagedProvidersToAuthStoreW) already had the equivalent
// p.APIKey=="" skip; this runtime HTTP path did not, so a workspace that
// booted clean could still break on its first post-boot secrets reload
// that staged the IRSA provider. Guarded here, in the client, so every
// caller (not just the one call site in applySecretsBatch) is covered.
//
// Returns nil if providers is empty (no-op).
// Returns the first PUSH error encountered; subsequent providers are not
// attempted. A cleanup-delete failure for a skipped provider is logged
// (if a logger is configured) but never returned — the push loop's own
// error contract is unchanged, and a best-effort cleanup must not turn
// into a reason to abort staging every OTHER provider in the batch.
func (c *Client) PushCredentials(ctx context.Context, providers []secrets.LLMProviderData) error {
	if len(providers) == 0 {
		return nil
	}

	for _, p := range providers {
		if p.IsIRSABacked || p.APIKey == "" {
			c.cleanupIRSACredential(ctx, p)
			continue
		}
		if err := c.setAuth(ctx, p); err != nil {
			return err
		}
	}
	return nil
}

// cleanupIRSACredential best-effort removes any existing stored
// credential for p.Slug — the fix for an already-damaged pod: a prior
// (pre-fix) push may have already written a {"type":"key","key":""}
// credential for an IRSA-backed provider, and simply skipping future
// pushes does not remove what is already there. Only meaningful on the
// 2.x credential-store arm (DeleteCredentialV2); the V1 auth store has
// no separate delete verb — setAuth's PUT is the only V1 write shape,
// and a V1 pod never reaches this skip with a pre-existing bad entry
// from THIS code path (the old V1 setAuth also pushed APIKey
// unconditionally, so a V1 pod could carry the same damage, but no V1
// delete endpoint exists to clean it up; the PUT-based store has no
// verb for "remove this key" — an empty-body PUT is not inspected
// upstream and this package does not invent one here). A delete failure
// is logged, never fatal to the caller's batch.
func (c *Client) cleanupIRSACredential(ctx context.Context, p secrets.LLMProviderData) {
	if !c.isV2Server(ctx) {
		return
	}
	if err := c.DeleteCredentialV2(ctx, p.Slug); err != nil {
		if c.logger != nil {
			c.logger.Warn("PushCredentials: cleanup delete of a stale IRSA/empty-key credential failed",
				zap.String("slug", p.Slug),
				zap.Bool("isIRSABacked", p.IsIRSABacked),
				zap.Error(err))
		}
	}
}

// DisposeInstance triggers POST /instance/dispose, which invalidates all
// InstanceState caches for the current instance. The opencode process stays
// alive; the next request triggers a fresh instance load with updated auth.
//
// In-flight LLM calls are aborted. Sessions persist in SQLite.
//
// Dual-stack (#2269): on a 2.x pod the V1 route group is deleted (the
// POST 405s); the 2.x arm rides the location reload
// (POST /api/location/reload — ReloadLocationV2, the port decision
// documented on the portRoutes row). The V1 body below is the
// rollback state's wire, byte-identical.
func (c *Client) DisposeInstance(ctx context.Context) error {
	if c.isV2Server(ctx) {
		return c.ReloadLocationV2(ctx)
	}
	url := c.baseURL + "/instance/dispose"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, http.NoBody)
	if err != nil {
		return fmt.Errorf("POST /instance/dispose: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth(agentd.AuthUsername, c.password)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("POST /instance/dispose: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck // best-effort drain
	_, _ = io.Copy(io.Discard, resp.Body)

	if resp.StatusCode >= 400 {
		return fmt.Errorf("POST /instance/dispose returned %d", resp.StatusCode)
	}
	return nil
}

// Abort stops a session's current turn. V1 (1.18.10+): POST
// /session/:id/abort — the only interrupt endpoint that generation
// has (the 1.18-era "v2" group's interrupt was a no-op catch-all,
// live-verified: a long V1 turn kept running after it; the V1
// /abort path actually stops the in-flight turn). 2.x: POST
// /api/session/:id/interrupt — the rewrite RESTORED the interrupt
// surface as a real route (operationId session.interrupt, the pinned
// openapi-2.4.5.json); the V1 route group is deleted (405). The ONE
// abort method for every consumer (adapter/proxy interrupt path,
// agentd tools); the sessionID is validated before URL interpolation
// — this method is reachable with caller-supplied IDs from the API
// proxy path.
func (c *Client) Abort(ctx context.Context, sessionID string) error {
	if err := validateSessionID(sessionID); err != nil {
		return err
	}
	if c.isV2Server(ctx) {
		return c.AbortV2(ctx, sessionID)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.baseURL+"/session/"+sessionID+"/abort", bytes.NewReader([]byte("{}")))
	if err != nil {
		return fmt.Errorf("POST /session/%s/abort: build request: %w", sessionID, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth(agentd.AuthUsername, c.password)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("POST /session/%s/abort: %w", sessionID, err)
	}
	defer func() { _, _ = io.Copy(io.Discard, resp.Body); _ = resp.Body.Close() }()

	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		err := fmt.Errorf("POST /session/%s/abort returned %d: %s", sessionID, resp.StatusCode, strings.TrimSpace(string(body)))
		if resp.StatusCode == http.StatusNotFound {
			// #2190: aborting an absent session is the typed not-found
			// verdict (agentd's abort tool classifies it to append the
			// #1663 near-miss clause). The carrier delegates Error(), so
			// the caller-visible text stays byte-identical to the
			// pre-typed shape.
			return &agent.SessionNotFoundError{Err: err}
		}
		return err
	}
	return nil
}

// StageCredentials writes provider credentials to opencode's auth.json
// (via PUT /auth/:providerID) but does NOT trigger provider-state refresh.
// The credentials are "staged" — they exist on disk but opencode's
// in-memory provider state is unchanged until DisposeInstance is called
// separately by the caller (typically via POST /api/v1/workspaces/:id/agent/reload).
//
// Returns nil if providers is empty (no-op).
func (c *Client) StageCredentials(ctx context.Context, providers []secrets.LLMProviderData) error {
	return c.PushCredentials(ctx, providers)
}

// GetSessionStatuses calls the live-turn registry and returns the current
// status of all known sessions. The map key is the session ID; the value
// is the status type string: "idle", "busy", "retry", "error",
// or "compacting" — the raw vocabulary agentd classifies through ONE
// table (cmd/workspace-agentd/session_status_vocab.go, issue #2151 lane
// 6: everything but idle is live turn activity).
//
// Dual-stack (the 2.4.5 port, #2234): the method's generation is the
// CONSTRUCTION-time pin (isV2Server — no wire probe on this path). The
// 2.x arm (getSessionStatusesV2) reads GET /api/session/active —
// presence-only, absence = idle, the portRoutes mapping for this route;
// the V1 arm below is byte-identical to the pre-port wire (LEG 3).
func (c *Client) GetSessionStatuses(ctx context.Context) (map[string]string, error) {
	if c.isV2Server(ctx) {
		return c.getSessionStatusesV2(ctx)
	}
	url := c.baseURL + "/session/status"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("build session/status request: %w", err)
	}
	req.SetBasicAuth(agentd.AuthUsername, c.password)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GET /session/status: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("GET /session/status returned %d: %s", resp.StatusCode, string(errBody))
	}

	var raw map[string]struct {
		Type string `json:"type"`
	}
	if err := decodeStrict(io.LimitReader(resp.Body, 64*1024), &raw); err != nil {
		return nil, fmt.Errorf("decode session/status: %w", err)
	}
	result := make(map[string]string, len(raw))
	for id, info := range raw {
		result[id] = info.Type
	}
	return result, nil
}

// retryWithBackoff invokes fn up to maxAttempts times with exponential
// backoff (plus jitter), returning nil on success or the last error.
func (c *Client) retryWithBackoff(ctx context.Context, maxAttempts int, initialDelay time.Duration, fn func(attempt int) error) error {
	var lastErr error
	for i := 1; i <= maxAttempts; i++ {
		lastErr = fn(i)
		if lastErr == nil {
			return nil
		}
		var nre *nonRetryableError
		if errors.As(lastErr, &nre) {
			return lastErr
		}
		if i < maxAttempts {
			delay := initialDelay*time.Duration(1<<(i-1)) + time.Duration(rand.Intn(500))*time.Millisecond //nolint:gosec // intentional jitter, not crypto
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(delay):
			}
		}
	}
	return lastErr
}

// setAuth sends PUT /auth/:providerID with the credential payload.
// :providerID in the URL is the credential's slug — that is the literal
// key in agent-config.json's provider map and what opencode persists as
// `providerID` on session records (Epic 55).
//
// Dual-stack (#2269): on a 2.x pod the V1 PUT answered the web-app
// HTML catch-all 200 — the credential "landed" without landing (the
// issue's exact risk: "credential reload reports success without
// landing"). The 2.x arm rides the credential CRUD
// (POST /api/credential, setAuthV2); the V1 body below is the
// rollback state's wire, byte-identical.
func (c *Client) setAuth(ctx context.Context, p secrets.LLMProviderData) error {
	if c.isV2Server(ctx) {
		return c.setAuthV2(ctx, p)
	}
	payload := authPayload{
		Type: "api",
		Key:  p.APIKey,
	}
	if p.BaseURL != "" {
		payload.Metadata = map[string]string{"baseURL": p.BaseURL}
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal auth payload for %s: %w", p.Slug, err)
	}

	return c.retryWithBackoff(ctx, 3, 1*time.Second, func(attempt int) error {
		reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()

		url := c.baseURL + "/auth/" + p.Slug
		req, err := http.NewRequestWithContext(reqCtx, http.MethodPut, url, bytes.NewReader(body))
		if err != nil {
			return fmt.Errorf("create PUT request for %s: %w", p.Slug, err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.SetBasicAuth(agentd.AuthUsername, c.password)

		resp, err := c.httpClient.Do(req)
		if err != nil {
			c.logger.Warn("PUT /auth failed, will retry",
				zap.String("slug", p.Slug),
				zap.String("kind", p.Kind),
				zap.Int("attempt", attempt),
				zap.Error(err),
			)
			return fmt.Errorf("PUT /auth/%s (attempt %d): %w", p.Slug, attempt, err)
		}
		defer resp.Body.Close() //nolint:errcheck
		_, _ = io.Copy(io.Discard, resp.Body)

		if resp.StatusCode >= 400 && resp.StatusCode < 500 {
			return &nonRetryableError{
				provider:   p.Slug,
				statusCode: resp.StatusCode,
				attempt:    attempt,
			}
		}
		if resp.StatusCode >= 500 {
			c.logger.Warn("PUT /auth server error, will retry",
				zap.String("slug", p.Slug),
				zap.String("kind", p.Kind),
				zap.Int("attempt", attempt),
				zap.Int("status", resp.StatusCode),
			)
			return fmt.Errorf("PUT /auth/%s (attempt %d): server error: HTTP %d", p.Slug, attempt, resp.StatusCode)
		}
		return nil
	})
}

// authPayload matches opencode's Auth.Info schema for type:"api".
type authPayload struct {
	Type     string            `json:"type"`
	Key      string            `json:"key"`
	Metadata map[string]string `json:"metadata,omitempty"`
}

// providerCatalogReadLimit bounds the /provider response read. opencode
// returns every provider from models.dev (139+ providers × many models),
// which is ~5 MB in practice. 32 MiB leaves headroom for growth without
// allowing an unbounded read. Worklog 0372 (C2): the limit was regressed
// to 1 MiB during the US-29.5 extraction and silently truncated the catalog.
const providerCatalogReadLimit = 32 << 20

// ListModels calls GET /provider on opencode and returns the raw JSON body.
// The caller is responsible for parsing the response shape (it varies by
// opencode version). The body is size-limited to providerCatalogReadLimit.
func (c *Client) ListModels(ctx context.Context) ([]byte, error) {
	url := c.baseURL + "/provider"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("build GET /provider: %w", err)
	}
	req.SetBasicAuth(agentd.AuthUsername, c.password)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GET /provider: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("GET /provider returned %d: %s", resp.StatusCode, string(errBody))
	}
	return io.ReadAll(io.LimitReader(resp.Body, providerCatalogReadLimit))
}

// AvailableModels returns the parsed model catalog — GET /provider,
// connected providers only — as the platform's session.ModelInfo
// shape. This is the seam-level entry point for callers outside the
// package (the workspace MCP tools): raw bytes stay here, parsed
// models cross the boundary. An unparseable body is an error; an
// EMPTY catalog is a valid answer (no connected providers).
//
// Dual-stack (#2269): on a 2.x pod the V1 GET /provider answered the
// HTML catch-all and the catalog parse failed; the 2.x arm reads GET
// /api/model (Model.Info entries) through the 2.x contract parser.
func (c *Client) AvailableModels(ctx context.Context) ([]session.ModelInfo, error) {
	if c.isV2Server(ctx) {
		raw, err := c.ListModelsV2(ctx)
		if err != nil {
			return nil, err
		}
		return parseModelCatalogContractV2(raw)
	}
	raw, err := c.ListModels(ctx)
	if err != nil {
		return nil, err
	}
	return parseProviderCatalogForContract(raw)
}

// PatchConfig calls PATCH /global/config on opencode with the given config
// map. Used by SetModel to change the active model.
//
// Dual-stack (#2269): on a 2.x pod the V1 PATCH answered the HTML
// catch-all 200 — a silent never-landed config write. The 2.x arm
// rides PATCH /api/experimental/config (PatchConfigV2 — the narrow
// Config.Patch document with the model-key translation); the V1 body
// below is the rollback state's wire, byte-identical.
func (c *Client) PatchConfig(ctx context.Context, config map[string]any) error {
	if c.isV2Server(ctx) {
		return c.PatchConfigV2(ctx, config)
	}
	body, err := json.Marshal(config)
	if err != nil {
		return fmt.Errorf("marshal config patch: %w", err)
	}
	url := c.baseURL + "/global/config"
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build PATCH /global/config: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth(agentd.AuthUsername, c.password)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("PATCH /global/config: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode >= 400 {
		return fmt.Errorf("PATCH /global/config returned %d", resp.StatusCode)
	}
	return nil
}
