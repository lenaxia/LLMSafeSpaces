// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

// podtransport.go — the PRODUCTION Transport (S5 harness-selection
// plumbing): the API-server-side client of the in-pod agentd bridge
// (cmd/workspace-agentd/pi_bridge.go, served on the harness port by
// supervise-pi). A dumb pipe by contract: it resolves the workspace's
// pod + password (the same resolvers the opencode adapter uses),
// speaks the bridge's HTTP surface, and injects the session id into
// raw event records (the S4 transport contract) — every byte of pi
// wire knowledge stays in this package either way.
//
// Session/attach semantics map onto the bridge's spawn-or-resume rpc
// endpoint: Session() returns a client whose first Call attaches; a
// session whose file is absent surfaces the bridge's 404 as
// agent.ErrSessionNotFound (errPiSessionGone) exactly where the
// adapter classifies it.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// PodTransport drives one cluster's pi pods over the bridge.
type PodTransport struct {
	pw     func(ctx context.Context, workspaceID string) (string, error)
	ip     agent.WorkspacePodResolver
	client *http.Client
	// pwMemo is the walk-level workspace-password memo (the
	// b7e9c337 release-blocking fix): one resolution per walk/TTL
	// window instead of one per transport call. See pwMemoTTL.
	pwMemo *pwMemo
	// slowClient carries the compact RPC (the summarization-turn
	// command): the compact-budget doer, not the bounded 120s client —
	// the 2026-12-11 incident class (a 57s live compaction truncated
	// mid-turn). See bridgeSessionClient.slow.
	slowClient *http.Client
	// streamClient carries the SSE subscriptions (Events). It has NO
	// client-wide Timeout: a live event stream is unbounded by design
	// — the shared 120s client would kill every stream mid-turn at
	// exactly 120s. Per-subscription lifetime is the caller's context
	// (the adapter cancels on stream close), and the bridge's SSE
	// heartbeat keeps half-open connections honest.
	streamClient *http.Client
	// port is the bridge port (agentd.AgentPort in production; the
	// same-package tests point it at an httptest listener).
	port   int
	logger *zap.Logger
}

// NewPodTransport constructs the transport from the platform wiring
// inputs (the AdapterFactoryDeps resolvers).
func NewPodTransport(
	pw func(ctx context.Context, workspaceID string) (string, error),
	ip agent.WorkspacePodResolver,
	logger *zap.Logger,
) *PodTransport {
	if logger == nil {
		logger = zap.NewNop()
	}
	return &PodTransport{
		pw:     pw,
		ip:     ip,
		pwMemo: newPwMemo(),
		client: &http.Client{Timeout: 120 * time.Second},
		slowClient: &http.Client{
			Timeout: CompactCallBudget,
		},
		streamClient: &http.Client{
			// No Timeout: governed per-request by the caller's context.
			Transport: &http.Transport{
				// SSE-appropriate keep-alive defaults; the bridge fans
				// out server-side, so subscriptions are long-lived.
				MaxIdleConnsPerHost: 8,
			},
		},
		port:   agentd.AgentPort,
		logger: logger,
	}
}

var _ Transport = (*PodTransport)(nil)

// --- The walk-level workspace-password memo -------------------------------

// pwMemoTTL bounds the in-process workspace-password memo (the
// b7e9c337 release-blocking fix, 2026-12-19). The session-state
// reconcile's phantom-busy heal enumerates the pod's sessions through
// the pi adapter's file walk (adapter.ListSessions → ListSessionFiles
// once + OpenSessionFile per session), and every per-session transport
// call used to re-resolve the password through the wired resolver
// (ResolverHost.GetPassword → wsstate GetCachedPassword → Redis GET,
// K8s Secret GET as the fail-through): 789 sessions × 2 reads under
// ONE shared walk deadline. Under load the Redis GETs
// deadline-exceeded, each failure fell through to a K8s Secret GET,
// the client-go rate limiter saturated, and the walk skipped rows —
// the phantom-busy rows the heal exists to clear persisted, and the
// UI pinned every session busy.
//
// The memo is keyed by workspaceID and makes the resolution
// walk-level: the password is per-workspace constant in the steady
// state, so one resolution per walk — or per TTL window — is correct.
//
// Rotation semantics: the controller deletes and regenerates the
// password secret under the SAME workspaceID (the Failed recycle and
// the lost-secret heal), and the API's phase-change path
// (ProxyHandler.invalidateCaches → wsstate InvalidateAll →
// InvalidatePassword, US-45.4) clears the shared cache so per-replica
// staleness cannot survive a transition. The memo rides the SAME hook:
// InvalidatePassword (wired through HarnessRouter.InvalidatePassword)
// drops the workspace's entry alongside the wsstate DEL, so a rotated
// credential is served on the FIRST post-invalidation resolution — no
// ≤TTL window of stale-credential 401s, and the operator's phase-change
// lever reaches this layer too. The TTL is the FAILURE-SAFE backstop
// for paths that never see an invalidation event, not the rotation
// mechanism.
//
// Deadline discipline (the (b) leg of the cascade): with the memo, the
// fall-through happens ONCE per walk — a cache-miss/failure path is
// walked a single time per enumeration, never per session. The wsstate
// Redis GET keeps the go-redis client's default 3s ReadTimeout
// (independent of the caller's context), so one worst-case Redis stall
// fits inside the reconcile walk's 15s budget with room for the K8s
// Secret fail-through and the walk itself.
//
// §D1: no credential bytes ride any log line in this layer (the
// resolver's own warnings mask them upstream; this layer logs nothing).
const pwMemoTTL = 5 * time.Minute

// pwMemo is the per-workspace in-process password memo. Only
// SUCCESSFUL resolutions memoize — a failure retries on the next walk
// (the same posture as the seam client's catalog memo), which keeps
// the fail-through-to-K8s path honest: a broken credential surfaces on
// every walk until it heals, once per walk.
type pwMemo struct {
	mu   sync.Mutex
	ttl  time.Duration
	byWS map[string]pwEntry
}

type pwEntry struct {
	pw      string
	expires time.Time
}

func newPwMemo() *pwMemo {
	return &pwMemo{ttl: pwMemoTTL, byWS: map[string]pwEntry{}}
}

func (m *pwMemo) get(workspaceID string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.byWS[workspaceID]
	if !ok {
		return "", false
	}
	if time.Now().After(e.expires) {
		// Evict on sight: expired credential bytes leave process
		// memory (the wsstate layer beneath removes expired bytes via
		// the Redis TTL; this layer never lets them outlive their
		// window).
		delete(m.byWS, workspaceID)
		return "", false
	}
	return e.pw, true
}

func (m *pwMemo) put(workspaceID, pw string) {
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.byWS[workspaceID] = pwEntry{pw: pw, expires: now.Add(m.ttl)}
	// Opportunistic eviction sweep: expired entries (and their
	// credential bytes) leave memory here rather than persisting until
	// the same workspace happens to be touched again — the map stays
	// bounded by the live workspace set across the API process
	// lifetime. O(n) over the workspace set, paid once per successful
	// resolution (once per TTL window per workspace).
	for id, e := range m.byWS {
		if id != workspaceID && now.After(e.expires) {
			delete(m.byWS, id)
		}
	}
}

// invalidate drops the workspace's memoized password regardless of
// freshness — the rotation/phase-change invalidation hook (the
// PodTransport.InvalidatePassword leg of ProxyHandler.invalidateCaches).
func (m *pwMemo) invalidate(workspaceID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.byWS, workspaceID)
}

// workspacePassword resolves the workspace password through the memo:
// a hit answers from the memo (zero Redis/K8s reads); a miss consults
// the wired resolver once and memoizes the answer. Concurrent walkers
// may race two resolutions on a cold memo — both succeed and land the
// same value, which is harmless (no negative caching).
func (t *PodTransport) workspacePassword(ctx context.Context, workspaceID string) (string, error) {
	if t.pwMemo != nil {
		if pw, ok := t.pwMemo.get(workspaceID); ok {
			return pw, nil
		}
	}
	pw, err := t.pw(ctx, workspaceID)
	if err != nil {
		return "", err
	}
	if t.pwMemo != nil {
		t.pwMemo.put(workspaceID, pw)
	}
	return pw, nil
}

// InvalidatePassword drops the workspace's memoized password — the
// rotation/phase-change invalidation hook. The controller deletes and
// regenerates the password secret under the SAME workspaceID
// (controller/internal/workspace/secrets.go — the Failed recycle and
// the lost-secret heal), and the API's phase-change path
// (ProxyHandler.invalidateCaches → wsstate InvalidateAll →
// InvalidatePassword) clears the shared cache exactly so per-replica
// staleness cannot survive a transition (US-45.4). The memo rides the
// same hook: a memoized OLD credential dies here instead of serving
// ≤pwMemoTTL of 401s against a pod holding the rotated one — where the
// pre-memo per-call resolution picked the fresh credential up on its
// next call. Wired through ProxyHandler.invalidateCaches (structural
// assertion) → HarnessRouter.InvalidatePassword (all constructed
// adapters) → this.
func (t *PodTransport) InvalidatePassword(workspaceID string) {
	if t.pwMemo != nil {
		t.pwMemo.invalidate(workspaceID)
	}
}

// target is one resolved bridge endpoint: base URL + basic-auth
// password.
type target struct {
	baseURL  string
	password string
}

// resolve returns the workspace's bridge base URL + password. An
// empty pod IP is the canonical no-running-pod verdict (the opencode
// adapter's contract, mirrored). userID rides through to the pod
// resolver so an ownership-checking resolver (the API wiring's
// secretsPodIPResolver — the opencode WorkspaceClient's exact
// posture) enforces the same contract on this path; the resolverHost
// the router wiring uses ignores it (namespace-scoped), so production
// routing is unchanged.
//
// The password leg is memoized (workspacePassword — one resolution per
// walk/TTL window, the b7e9c337 N+1 fix); the pod-IP leg stays
// per-call BY DESIGN: an IP dies with its pod, and a memoized one
// would route a restarted workspace's traffic at a corpse for the TTL
// window. Its per-session cost is a single indexed CRD status read,
// which is not the failing leg of the cascade.
func (t *PodTransport) resolve(ctx context.Context, userID, workspaceID string) (target, error) {
	pw, err := t.workspacePassword(ctx, workspaceID)
	if err != nil {
		return target{}, fmt.Errorf("pi transport: workspace password: %w", err)
	}
	ip, err := t.ip.GetWorkspacePodIP(ctx, userID, workspaceID)
	if err != nil {
		return target{}, fmt.Errorf("pi transport: workspace pod: %w", err)
	}
	if ip == "" {
		return target{}, fmt.Errorf("workspace %s: %w", workspaceID, agent.ErrNoRunningPod)
	}
	return target{
		baseURL:  fmt.Sprintf("http://%s:%d", ip, t.port),
		password: pw,
	}, nil
}

// do issues one bridge request with basic auth; non-2xx returns the
// body's error field as an error.
func (tgt target) do(ctx context.Context, client *http.Client, method, path string, body io.Reader, contentType string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, tgt.baseURL+path, body)
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(agentd.AuthUsername, tgt.password)
	if contentType != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	return resp, nil
}

func (tgt target) call(ctx context.Context, client *http.Client, method, path string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = strings.NewReader(string(payload))
	}
	resp, err := tgt.do(ctx, client, method, path, rd, "application/json")
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&e)
		if resp.StatusCode == http.StatusNotFound {
			return fmt.Errorf("%s: %w", e.Error, errPiSessionGone)
		}
		if e.Error == "" {
			e.Error = resp.Status
		}
		return errors.New(e.Error)
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

// --- Transport ------------------------------------------------------------

func (t *PodTransport) Session(ctx context.Context, userID, workspaceID, sessionID string) (SessionClient, error) {
	if err := validateSessionID(sessionID); err != nil {
		return nil, err
	}
	tgt, err := t.resolve(ctx, userID, workspaceID)
	if err != nil {
		return nil, err
	}
	return t.sessionClient(tgt, sessionID), nil
}

// sessionClient builds the bridge RPC client for one session over a
// resolved target (shared with the loopback transport — the seam
// client's in-pod construction).
func (t *PodTransport) sessionClient(tgt target, sessionID string) *bridgeSessionClient {
	return &bridgeSessionClient{
		doer:      t.client,
		slow:      t.slowClient,
		streamer:  t.streamClient,
		tgt:       tgt,
		sessionID: sessionID,
	}
}

func (t *PodTransport) CreateSession(ctx context.Context, userID, workspaceID, sessionID string) (SessionClient, error) {
	if err := validateSessionID(sessionID); err != nil {
		return nil, err
	}
	tgt, err := t.resolve(ctx, userID, workspaceID)
	if err != nil {
		return nil, err
	}
	if err := tgt.call(ctx, t.client, http.MethodPost, "/v1/pi/sessions/"+sessionID, map[string]any{}, nil); err != nil {
		return nil, err
	}
	return t.sessionClient(tgt, sessionID), nil
}

func (t *PodTransport) Control(ctx context.Context, userID, workspaceID string) (SessionClient, error) {
	tgt, err := t.resolve(ctx, userID, workspaceID)
	if err != nil {
		return nil, err
	}
	sc := t.sessionClient(tgt, "")
	sc.control = true
	return sc, nil
}

func (t *PodTransport) ListSessionFiles(ctx context.Context, userID, workspaceID string) ([]SessionFileMeta, error) {
	tgt, err := t.resolve(ctx, userID, workspaceID)
	if err != nil {
		return nil, err
	}
	var out struct {
		Sessions []struct {
			ID         string `json:"id"`
			Name       string `json:"name"`
			ModifiedAt string `json:"modifiedAt"`
			SizeBytes  int64  `json:"sizeBytes"`
		} `json:"sessions"`
	}
	if err := tgt.call(ctx, t.client, http.MethodGet, "/v1/pi/sessions", nil, &out); err != nil {
		return nil, err
	}
	metas := make([]SessionFileMeta, 0, len(out.Sessions))
	for _, s := range out.Sessions {
		mod := time.Time{}
		if s.ModifiedAt != "" {
			if ts, err := time.Parse(time.RFC3339Nano, s.ModifiedAt); err == nil {
				mod = ts
			}
		}
		metas = append(metas, SessionFileMeta{ID: s.ID, Name: s.Name, ModifiedAt: mod, SizeBytes: s.SizeBytes})
	}
	return metas, nil
}

func (t *PodTransport) OpenSessionFile(ctx context.Context, userID, workspaceID, sessionID string) (io.ReadCloser, error) {
	tgt, err := t.resolve(ctx, userID, workspaceID)
	if err != nil {
		return nil, err
	}
	resp, err := tgt.do(ctx, t.client, http.MethodGet, "/v1/pi/sessions/"+sessionID+"/file", nil, "")
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNotFound {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("pi session %s file: %w", sessionID, errPiSessionGone)
	}
	if resp.StatusCode >= 400 {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("pi session file fetch: %s", resp.Status)
	}
	return resp.Body, nil
}

func (t *PodTransport) RemoveSessionFile(ctx context.Context, userID, workspaceID, sessionID string) error {
	tgt, err := t.resolve(ctx, userID, workspaceID)
	if err != nil {
		return err
	}
	return tgt.call(ctx, t.client, http.MethodDelete, "/v1/pi/sessions/"+sessionID, nil, nil)
}

// Release stops the session's live child and keeps the persisted file
// (#2265 M1, design 0076 §3.5): POST /v1/pi/sessions/{id}/release on the
// pi bridge — the DELETE-shaped-but-PERSISTING sibling of
// RemoveSessionFile (nothing unlinks; the bridge's policy.Release runs
// the graceful stop ladder). Idempotent bridge-side.
func (t *PodTransport) Release(ctx context.Context, userID, workspaceID, sessionID string) error {
	tgt, err := t.resolve(ctx, userID, workspaceID)
	if err != nil {
		return err
	}
	return tgt.call(ctx, t.client, http.MethodPost, "/v1/pi/sessions/"+sessionID+"/release", nil, nil)
}

// KillSession kills the session's live child at once and keeps the
// persisted file: POST /v1/pi/sessions/{id}/kill on the pi bridge (the
// stop escalation, abort_escalate.go). Idempotent bridge-side.
func (t *PodTransport) KillSession(ctx context.Context, userID, workspaceID, sessionID string) error {
	if err := validateSessionID(sessionID); err != nil {
		return err
	}
	tgt, err := t.resolve(ctx, userID, workspaceID)
	if err != nil {
		return err
	}
	return tgt.call(ctx, t.client, http.MethodPost, "/v1/pi/sessions/"+sessionID+"/kill", nil, nil)
}

var _ ChildKiller = (*PodTransport)(nil)

// SessionBusy is the bridge aggregator's busy verdict for the session
// (the stop escalation's idle check — no child RPC).
func (t *PodTransport) SessionBusy(ctx context.Context, userID, workspaceID, sessionID string) (bool, error) {
	tgt, err := t.resolve(ctx, userID, workspaceID)
	if err != nil {
		return false, err
	}
	return sessionBusyFromStatus(ctx, tgt, t.client, sessionID)
}

var _ SessionBusyReader = (*PodTransport)(nil)

// --- SessionClient ---------------------------------------------------------

// bridgeSessionClient is the bridge RPC client over one resolved
// target. doer carries the bounded-timeout calls; streamer carries
// the SSE subscriptions (no client-wide Timeout — see PodTransport);
// slow carries compact (the one command whose response envelope is a
// full LLM summarization turn — the 2026-12-11 incident class: the
// 120s-class doer and the probe-sized child default both truncated a
// 57s live compaction). Shared by PodTransport (API-server side) and
// the loopback transport (in-pod seam client side): one wire
// implementation.
type bridgeSessionClient struct {
	doer      *http.Client
	slow      *http.Client
	streamer  *http.Client
	tgt       target
	sessionID string
	control   bool
}

func (c *bridgeSessionClient) Call(ctx context.Context, command map[string]any) (json.RawMessage, error) {
	payload, err := json.Marshal(command)
	if err != nil {
		return nil, fmt.Errorf("pi command encode: %w", err)
	}
	path := "/v1/pi/sessions/" + c.sessionID + "/rpc"
	if c.control {
		path = "/v1/pi/control/rpc"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.tgt.baseURL+path, strings.NewReader(string(payload)))
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(agentd.AuthUsername, c.tgt.password)
	req.Header.Set("Content-Type", "application/json")
	// The compact turn rides the compact-budget doer (nil-inert: a
	// construction without one keeps the bounded doer — the seam's
	// documented unknown posture); every other command stays bounded.
	doer := c.doer
	if t, _ := command["type"].(string); t == "compact" && c.slow != nil {
		doer = c.slow
	}
	resp, err := doer.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(body, &e)
		if resp.StatusCode == http.StatusNotFound {
			// SessionClient contract (transport.go): session-gone
			// phrasings wrap errPiSessionGone so the adapter surfaces
			// agent.ErrSessionNotFound.
			if e.Error == "" {
				e.Error = resp.Status
			}
			return nil, fmt.Errorf("%s: %w", e.Error, errPiSessionGone)
		}
		if e.Error == "" {
			e.Error = resp.Status
		}
		return nil, errors.New(e.Error)
	}
	return json.RawMessage(body), nil
}

// Events subscribes to the session's live records over SSE. Each
// subscription opens its own bridge stream (the bridge fans out
// server-side; N subscribers = N streams, the HTTP analog of the
// in-process fan-out). Records carry the injected sessionId (the S4
// transport contract — ContextUsageFromEvent's non-empty-sessionID
// guarantee). The bridge's attaching default rides this open: the
// default attach is the PROMPTED caller's contract (Send's
// subscribe-before-prompt settle gate).
func (c *bridgeSessionClient) Events(ctx context.Context) (<-chan EventRecord, error) {
	return c.events(ctx, true)
}

// EventsNoAttach is the MONITORING open (tsk-early-podium-feels): the
// identical subscription opened with `?attach=0` — the bridge never
// spawns or attaches a child for it. The API's SSE machinery holds
// per-session event streams for the sessions it monitors and
// RECONNECTS them on its own cadence; a default-attach on that
// reconnect was the incident's inflow leak (batches of
// `pi rpc child started` every ~15s, ~70 children steady-state).
// A monitoring open spawns no child — the aggregator's fan-out (the
// hub) needs no child, and every prompt path attaches its own.
func (c *bridgeSessionClient) EventsNoAttach(ctx context.Context) (<-chan EventRecord, error) {
	return c.events(ctx, false)
}

// events is the shared SSE pump behind Events and EventsNoAttach; the
// attach flag is the ONLY divergence — it selects the bridge's
// default-attach open versus the `?attach=0` opt-out (#2165).
func (c *bridgeSessionClient) events(ctx context.Context, attach bool) (<-chan EventRecord, error) {
	if c.control {
		return nil, errors.New("pi control client carries no event stream")
	}
	url := c.tgt.baseURL + "/v1/pi/sessions/" + c.sessionID + "/events"
	if !attach {
		url += "?attach=0"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(agentd.AuthUsername, c.tgt.password)
	req.Header.Set("Accept", "text/event-stream")
	//nolint:bodyclose // resp.Body ownership passes to the pump
	// goroutine below, which closes it on every exit path (the >=400
	// early return closes it inline above); bodyclose cannot trace the
	// goroutine hand-off.
	resp, err := c.streamer.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("pi events subscribe: %s", resp.Status)
	}
	ch := make(chan EventRecord, 64)
	go func() {
		defer close(ch)
		defer func() { _ = resp.Body.Close() }()
		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
		for scanner.Scan() {
			line := scanner.Bytes()
			if len(line) == 0 || line[0] == ':' {
				continue // SSE comment/keepalive
			}
			if !strings.HasPrefix(string(line), "data: ") {
				continue
			}
			raw := strings.TrimPrefix(string(line), "data: ")
			select {
			case ch <- EventRecord{Raw: injectSessionID([]byte(raw), c.sessionID)}:
			case <-ctx.Done():
				return
			}
		}
		if err := scanner.Err(); err != nil && ctx.Err() == nil {
			select {
			case ch <- EventRecord{Err: fmt.Errorf("pi event stream: %w", err)}:
			default:
			}
		}
	}()
	return ch, nil
}
