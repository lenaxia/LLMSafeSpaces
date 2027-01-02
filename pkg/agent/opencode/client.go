// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"net/http"
	"sync"
	"time"

	"go.uber.org/zap"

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
// via POST /api/credential. This writes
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
// pushes does not remove what is already there (DeleteCredentialV2).
// A delete failure is logged, never fatal to the caller's batch.
func (c *Client) cleanupIRSACredential(ctx context.Context, p secrets.LLMProviderData) {
	dctx, cancel := context.WithTimeout(ctx, credentialAttemptTimeout)
	defer cancel()
	if err := c.DeleteCredentialV2(dctx, p.Slug); err != nil {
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
// On 2.x this rides the location reload
// (POST /api/location/reload — ReloadLocationV2, the port decision
// documented on the portRoutes row).
func (c *Client) DisposeInstance(ctx context.Context) error {
	return c.ReloadLocationV2(ctx)
}

// Abort stops a session's current turn: POST
// /api/session/:id/interrupt (operationId session.interrupt, the pinned
// openapi-2.4.5.json). The ONE abort method for every consumer
// (adapter/proxy interrupt path, agentd tools); the sessionID is
// validated before URL interpolation — this method is reachable with
// caller-supplied IDs from the API proxy path.
func (c *Client) Abort(ctx context.Context, sessionID string) error {
	if err := validateSessionID(sessionID); err != nil {
		return err
	}
	return c.AbortV2(ctx, sessionID)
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
// Reads GET /api/session/active (getSessionStatusesV2) — presence-only,
// absence = idle, the portRoutes mapping for this route.
func (c *Client) GetSessionStatuses(ctx context.Context) (map[string]string, error) {
	return c.getSessionStatusesV2(ctx)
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

// setAuth writes one provider credential through the 2.x credential
// CRUD (POST /api/credential, setAuthV2). The credential's slug is the
// literal key in agent-config.json's provider map and what opencode
// persists as `providerID` on session records (Epic 55).
func (c *Client) setAuth(ctx context.Context, p secrets.LLMProviderData) error {
	return c.setAuthV2(ctx, p)
}

// providerCatalogReadLimit bounds the model catalog response read
// (GET /api/model, GET /api/provider). opencode returns every provider from models.dev (139+ providers × many models),
// which is ~5 MB in practice. 32 MiB leaves headroom for growth without
// allowing an unbounded read. Worklog 0372 (C2): the limit was regressed
// to 1 MiB during the US-29.5 extraction and silently truncated the catalog.
const providerCatalogReadLimit = 32 << 20

// AvailableModels returns the parsed model catalog — GET /api/model
// (Model.Info entries) through the 2.x contract parser — as the
// platform's session.ModelInfo shape. This is the seam-level entry
// point for callers outside the package (the workspace MCP tools): raw
// bytes stay here, parsed models cross the boundary. An unparseable
// body is an error; an EMPTY catalog is a valid answer (no connected
// providers).
func (c *Client) AvailableModels(ctx context.Context) ([]session.ModelInfo, error) {
	raw, err := c.ListModelsV2(ctx)
	if err != nil {
		return nil, err
	}
	return parseModelCatalogContractV2(raw)
}

// PatchConfig applies the given config map via PATCH
// /api/experimental/config (PatchConfigV2 — the narrow Config.Patch
// document with the model-key translation). Used by SetModel to change
// the active model.
func (c *Client) PatchConfig(ctx context.Context, config map[string]any) error {
	return c.PatchConfigV2(ctx, config)
}
