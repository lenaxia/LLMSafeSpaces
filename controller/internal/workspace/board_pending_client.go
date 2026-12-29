// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

// BoardPendingWork is the pending-work answer for one workspace as it
// crosses the controller seam (the wire shape of pkg/board's
// WorkspacePendingWork): the pending row counts across EVERY active,
// unpaused project targeting the workspace. The field breakdown is the deliverable's
// observable why-not-suspended surface — the controller logs/records these
// counts verbatim when they defer an idle-suspend.
//
// Seam context (tsk-fuzzy-whistle-recants; 2026-12-15 incident, workspace
// b7e9c337): the idle-suspend heuristic counted live sessions and live
// leases and suspended a workspace holding six pending board stories,
// because the rows sat between claim cycles — zero busy workers, zero live
// leases is the NORMAL inter-turn state, not idleness. The suspend deleted
// the pod and burned every worker's claim.
//
// The fix direction (owner-approved): the AUTOMATIC idle path must consult
// the board before it fires. A workspace with pending board work (claimable
// backlog, in_progress rows, live reviewer claims — settings audit S3
// narrowed failed, unclaimed in_review, paused and archived rows out) is
// NOT idle and its idle timer DEFERS, up to the deferral max-age. The
// manual path is untouched: an explicit owner suspend (Spec.Suspend=true)
// is honored before this consult ever runs — the owner decides; the veto
// only guards the automatic path.
//
// House shape is the CachedOrgStatusClient's (D20): an interface + a
// TTL-cached HTTP client against an internal, X-Internal-Token-gated API
// endpoint. The failure-mode mapping differs in ONE deliberate way, because
// the destructive outcome is inverted:
//
//   - org-status: unknown status ⇒ fail open (keep RUNNING) — an
//     unwarranted suspension deletes a working pod.
//   - board-pending: unknown counts ⇒ fail toward DEFER (do not suspend).
//     A suspension with pending work burns claims (the incident); an extra
//     reconcile cycle of a kept-alive idle pod costs one requeue. Absence
//     of evidence never decodes as "empty board" — the liveness rule.
//
// 404 is the one failure that DOES decode as empty: the endpoint is
// registered only when the board is wired in the API build, so a 404 means
// "this deployment has no board" (or a pre-endpoint API version during a
// rolling upgrade) — today's pre-fix semantics exactly, logged loudly.
type BoardPendingWork struct {
	Total        int `json:"total"`
	Backlog      int `json:"backlog"`
	InProgress   int `json:"inProgress"`
	ReviewClaims int `json:"reviewClaims"`
	PendingInput int `json:"pendingInput"`
	Projects     int `json:"projects"`
	// Activity is the agent-side idle answer (pkg/board/idle_activity.go);
	// nil from an API build that predates it (no agent activity known).
	Activity *BoardIdleActivity `json:"activity,omitempty"`
}

// BoardIdleActivity is the wire shape of pkg/board's
// WorkspaceIdleActivity: the newest agent activity the platform has seen
// on the workspace (agentd-published session frames — assistant output
// and tool calls of every session, the orchestrator's included — and
// live-claim heartbeats/progress), plus the claims and declared waits the
// board holds on it in any pause state (tsk-visioned-toybox-restricts).
type BoardIdleActivity struct {
	LastActivityAt      *time.Time `json:"lastActivityAt,omitempty"`
	LastSessionFrameAt  *time.Time `json:"lastSessionFrameAt,omitempty"`
	LastClaimActivityAt *time.Time `json:"lastClaimActivityAt,omitempty"`
	LiveClaims          int        `json:"liveClaims"`
	DeclaredWaits       int        `json:"declaredWaits"`
}

// IsZero reports "no pending board work" — the only answer that lets the
// automatic idle-suspend proceed.
func (w *BoardPendingWork) IsZero() bool { return w == nil || w.Total == 0 }

// BoardPendingClient reports a workspace's pending board work. ok is false
// when the answer could not be determined (API unreachable, endpoint
// erroring); callers MUST defer the suspend in that case (fail toward
// defer). ok is true only on an authoritative answer (fresh fetch, fresh
// cache hit, or the endpoint-absent 404 contract).
//
// The interface lets tests inject a fake without an HTTP server.
type BoardPendingClient interface {
	GetBoardPendingWork(ctx context.Context, workspaceID string) (*BoardPendingWork, bool)
}

// BoardPendingLogger is the minimal logging surface CachedBoardPendingClient
// uses. controller-runtime's logr.Logger satisfies it; nil disables logging.
type BoardPendingLogger interface {
	Info(msg string, keysAndValues ...any)
	Error(err error, msg string, keysAndValues ...any)
}

// CachedBoardPendingClient is a BoardPendingClient backed by the API
// service's internal board-pending endpoint with a per-workspace TTL cache.
//
// Cache semantics:
//   - Fresh cache hit (< TTL): return the cached counts, no fetch.
//   - Stale entry or miss: attempt a fetch.
//   - Fetch success: cache and return (ok=true).
//   - Fetch failure: return ok=false — NEVER a stale-empty answer. Serving
//     a stale "no pending work" would suspend a workspace whose rows were
//     granted inside the staleness window (the incident's exact shape);
//     serving a stale "pending" is safe but pointless (the next reconcile
//     re-fetches). No stale-serving here, unlike the org-status client.
//
// The production TTL is deliberately TIGHTER than the org-status 30s
// (5s): a stale-empty answer can kill claims granted inside the window,
// while a wrong defer costs one reconcile cycle.
type CachedBoardPendingClient struct {
	baseURL    string
	token      string
	httpClient *http.Client
	ttl        time.Duration
	logger     BoardPendingLogger
	entries    sync.Map // workspaceID -> *boardPendingEntry
}

type boardPendingEntry struct {
	mu        sync.Mutex
	counts    *BoardPendingWork
	fetchedAt time.Time
}

// NewCachedBoardPendingClient constructs the client. baseURL is the API
// service root (e.g. http://llmsafespaces-api.llmsafespaces.svc:8080); empty
// disables the veto (the reconciler then keeps today's pre-fix idle
// semantics — the inert seam contract). token, when non-empty, is sent as
// X-Internal-Token. ttl bounds answer staleness (production: 5s). logger
// may be nil.
func NewCachedBoardPendingClient(baseURL, token string, ttl time.Duration, logger BoardPendingLogger) *CachedBoardPendingClient {
	return &CachedBoardPendingClient{
		baseURL:    strings.TrimRight(baseURL, "/"),
		token:      token,
		httpClient: &http.Client{Timeout: 5 * time.Second},
		ttl:        ttl,
		logger:     logger,
	}
}

// GetBoardPendingWork implements BoardPendingClient. See the type docs for
// the cache + fail-toward-defer contract.
func (c *CachedBoardPendingClient) GetBoardPendingWork(ctx context.Context, workspaceID string) (*BoardPendingWork, bool) {
	if c == nil || c.baseURL == "" || workspaceID == "" {
		return nil, false
	}

	v, _ := c.entries.LoadOrStore(workspaceID, &boardPendingEntry{})
	e := v.(*boardPendingEntry)
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.counts != nil && time.Since(e.fetchedAt) < c.ttl {
		return e.counts, true
	}

	counts, err := c.fetch(ctx, workspaceID)
	if err != nil {
		if c.logger != nil {
			c.logger.Info("board pending-work lookup failed; the idle-suspend veto DEFERS (fail toward defer)",
				"workspaceID", workspaceID, "error", err.Error())
		}
		return nil, false
	}

	e.counts = counts
	e.fetchedAt = time.Now()
	return counts, true
}

func (c *CachedBoardPendingClient) fetch(ctx context.Context, workspaceID string) (*BoardPendingWork, error) {
	// Bounded fetch: the httpClient Timeout caps a single fetch's duration.
	// The context DERIVES from the caller's (not detached), so a canceled
	// reconcile DOES abort its own in-flight fetch — benign by contract: the
	// failure maps to ok=false and the veto DEFERS (fail toward defer).
	// Concurrent reconciles of the same workspace share the TTL cache entry,
	// not this fetch call.
	fetchCtx, cancel := context.WithTimeout(ctx, c.httpClient.Timeout)
	defer cancel()

	url := c.baseURL + "/api/v1/internal/workspaces/" + workspaceID + "/board-pending"
	req, err := http.NewRequestWithContext(fetchCtx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	if c.token != "" {
		req.Header.Set("X-Internal-Token", c.token)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("call api: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	switch resp.StatusCode {
	case http.StatusOK:
		var body BoardPendingWork
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			return nil, fmt.Errorf("decode response: %w", err)
		}
		return &body, nil
	case http.StatusNotFound:
		// The endpoint is registered only when the API build wires the
		// board. 404 ⇒ "no board in this deployment" ⇒ empty board, ok
		// (today's pre-fix semantics — logged loudly so the degradation is
		// visible, never silent).
		if c.logger != nil {
			c.logger.Info("board-pending endpoint absent (board not wired in this API build); treating as empty board",
				"workspaceID", workspaceID)
		}
		return &BoardPendingWork{}, nil
	default:
		return nil, fmt.Errorf("api returned status %d", resp.StatusCode)
	}
}
