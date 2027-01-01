// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode/wire"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

type providerCache struct {
	mu            sync.Mutex
	connected     []string
	configured    int
	sessions      []agentd.SessionInfo
	lastFetchedAt time.Time
	// sessionsOK records whether the cached session list came from a
	// SUCCESSFUL ListSessions fetch (#1821 piece 2, #1848 r0 finding 4):
	// a failed fetch is logged and swallowed, and the empty slice it
	// leaves would otherwise render as an authoritative "no sessions"
	// in statusz — the D10 failure one layer above HTTP status. False
	// until a successful fetch populates the cache; carried across
	// cache hits so a failed refresh never launders into OK.
	sessionsOK bool
	// registry is the harness live-turn registry (/session/status,
	// #1672) fetched alongside the session list on TTL expiry — the
	// busy FLOOR input for cachedState's render composition. Nil when
	// never fetched or dropped past the staleness grace.
	registry map[string]string
	// registryFetchedAt stamps the last successful registry fetch —
	// the staleness-grace clock when refreshes start failing.
	registryFetchedAt time.Time
	// readySnapshot mirrors connected/configured behind an atomic
	// pointer so /v1/readyz never touches mu (design 0050 D4, review
	// round 4 on #895): cachedState holds mu across three synchronous
	// opencode HTTP calls on TTL expiry — up to ~15s under the exact
	// starvation this PR targets — and readyz blocking on that mutex
	// would defeat "probes detect death, never slowness". Written under
	// mu on every cache update; read atomically by lastKnown.
	readySnapshot atomic.Pointer[providerReadySnapshot]
}

// providerReadySnapshot is the lock-free readyz view of the cache.
type providerReadySnapshot struct {
	connected  []string
	configured int
}

// sessionStatusTracker subscribes to opencode's SSE stream and tracks busy/idle per session
// and per-session prompt tokens from step-finish events.
type sessionStatusTracker struct {
	mu       sync.RWMutex
	statuses map[string]string // session ID → "busy" | "idle"
	// busySince records when each session last transitioned to busy
	// (design 0050 D6 / #998): backs oldest_busy_seconds in statusz for
	// unattended-escalation detection. Cleared on idle.
	busySince map[string]time.Time
	// lastEventAt records when the stream last carried ANY event for the
	// session (#1342: the progress signal). Restart-worthiness keys on
	// progress, not wall-clock — a busy session with fresh part output
	// is never a force-restart candidate no matter how long the turn
	// runs. Maintained alongside statuses; prune() owns deletion.
	lastEventAt map[string]time.Time
	// lastMessageAt records when the stream last carried MESSAGE-LEVEL
	// progress for the session (#1685, owner ruling): an LLM-COMPLETED
	// message (final message.updated upsert carrying info.time.completed)
	// or a USER-SENT message. Deliberately coarser than lastEventAt —
	// stream chunks, tool execution, and heartbeats do NOT stamp it —
	// because the D6 hung-nudge's evidence window asks "has either side
	// said anything new?" not "is the harness alive?". Long tool runs
	// with a message 20 minutes ago are HEALTHY by this signal. prune()
	// owns deletion.
	lastMessageAt map[string]time.Time
	// lastWorkAt records when the stream last carried WORK for the
	// session (tsk-atomic-lantern-rushes): a part update (streaming
	// text, tool call/result), a message, or a step's usage — never a
	// session.status / session.execution.* lifecycle frame. A wedged
	// harness that keeps re-emitting status for a dead turn (the
	// d8bed486 class) stays alive by lastEventAt but makes no work, so
	// statusz activity_ages (the controller drain's no-progress clock)
	// reads this map only. prune() owns deletion.
	lastWorkAt   map[string]time.Time
	promptTokens map[string]int64 // session ID → current context size (input + cache.read + cache.write)
	// idleObservedAt stamps when session.status=idle was last OBSERVED
	// for the session (#1672 r2): strictly-newer observed-idle evidence
	// beats the cached harness registry in the busy-floor composition,
	// so a cleanly-observed turn end is never re-busied by a ≤TTL-stale
	// registry. Also stamped by the generation-change busy reset (its
	// own contract calls that state honest idle — a dead generation's
	// registry is exactly as fictional as its busy marks). A busy mark
	// clears it (the idle evidence is outdated). prune() owns deletion.
	idleObservedAt map[string]time.Time
	// onRawEvent, when non-nil, receives every raw SSE payload before
	// dialect parsing (Epic 69 US-69.2 — the sessionstate authority's
	// ingestion hook). Never blocks: the authority buffers internally.
	onRawEvent func([]byte)
	// onTurnEvent, when non-nil, receives every raw SSE payload's
	// (type, properties) for turn-level classification (#1732: the
	// turn-resume supervisor's feed — abort markers vs interrupted-turn
	// finishes). Called synchronously in processEvent; the supervisor's
	// own resume action is bounded (admit-and-schedule prompt).
	onTurnEvent func(eventType string, props []byte)

	// connected closes the FIRST time connectAndRead's SSE stream
	// opens successfully (HTTP 200, scanning about to start). 2026-12-
	// 24: closing this race is the whole point — subscribe() runs as
	// an independent background goroutine with its own 2s-30s backoff
	// on connection failure, started roughly concurrently with
	// opencode's own process launch; nothing previously let a caller
	// (startBootTurnReplay) know when the stream actually opened, so a
	// resumed turn's session.execution.failed event could be emitted
	// and lost before the SSE subscriber had reconnected past its
	// first connection-refused attempt. WaitConnected lets a caller
	// block on the real signal instead of guessing a delay.
	connectedOnce sync.Once
	connected     chan struct{}
}

func newSessionStatusTracker() *sessionStatusTracker {
	return &sessionStatusTracker{
		statuses:       make(map[string]string),
		busySince:      make(map[string]time.Time),
		lastEventAt:    make(map[string]time.Time),
		lastMessageAt:  make(map[string]time.Time),
		lastWorkAt:     make(map[string]time.Time),
		promptTokens:   make(map[string]int64),
		idleObservedAt: make(map[string]time.Time),
		connected:      make(chan struct{}),
	}
}

// WaitConnected blocks until the SSE stream has opened successfully
// at least once, or ctx is done, whichever comes first. Returns
// ctx.Err() on timeout/cancellation, nil once connected. Safe to call
// before subscribe() has started its goroutine (the channel exists
// from construction) and safe to call after connection has already
// happened (closed channels always select immediately).
func (t *sessionStatusTracker) WaitConnected(ctx context.Context) error {
	select {
	case <-t.connected:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (t *sessionStatusTracker) set(sessionID, status string) {
	t.mu.Lock()
	t.statuses[sessionID] = status
	if status == "busy" {
		if _, exists := t.busySince[sessionID]; !exists {
			t.busySince[sessionID] = time.Now()
		}
		delete(t.idleObservedAt, sessionID) // the idle evidence is outdated
	} else {
		delete(t.busySince, sessionID)
		if status == "idle" {
			t.idleObservedAt[sessionID] = time.Now()
		}
	}
	t.mu.Unlock()
}

// observedIdleAfter reports whether the tracker OBSERVED a
// session.status idle for the session strictly after the given instant
// (#1672 r2): observed-idle evidence newer than the registry's read
// wins over the cached registry floor — a turn end the SSE stream
// cleanly observed is authoritative over a registry snapshot that
// predates it.
func (t *sessionStatusTracker) observedIdleAfter(sessionID string, at time.Time) bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	obs, ok := t.idleObservedAt[sessionID]
	return ok && obs.After(at)
}

// noteActivity stamps the session's progress signal (#1342). Called for
// every SSE event that carries the session's ID — part updates, usage
// steps, and status transitions alike: any harness activity for the
// session proves the turn is alive.
func (t *sessionStatusTracker) noteActivity(sessionID string) {
	if sessionID == "" {
		return
	}
	t.mu.Lock()
	t.lastEventAt[sessionID] = time.Now()
	t.mu.Unlock()
	// #2470 user-session variant: the pod's FIRST observation of a
	// harness session is the registration opportunity for the sessions
	// no platform seam ever minted — the harness-native creations (the
	// owner's chat sessions driven on the harness directly, the
	// harness's own subagent spawns) whose creation moment the platform
	// never sees. A replica miss here enqueues the id for the warm
	// worker's #2469 register arm (pull → the idempotent mint → the
	// next pull resolves), so a harness-native session converges at its
	// first observed event instead of riding the emission translator
	// (which only fires on contract-stream frames) or the usage
	// bridge's accident path — the verified gap window the phrase-keyed
	// joins died in. One O(1) replica lookup per event; the pending set
	// dedups, the backoff bounds the retries, and a known session costs
	// the lookup alone.
	if currentSessionShortIDs().shortIDFor(sessionID) == "" {
		warmSessionShortIDsOnMiss(sessionID)
	}
}

// noteWork stamps WORK progress (part, tool, message, usage — never a
// lifecycle/status frame) and the any-event activity signal with it.
func (t *sessionStatusTracker) noteWork(sessionID string) {
	if sessionID == "" {
		return
	}
	t.mu.Lock()
	t.lastWorkAt[sessionID] = time.Now()
	t.mu.Unlock()
	t.noteActivity(sessionID)
}

// noteMessage stamps MESSAGE-LEVEL progress (#1685): only the classifier
// at the wire seam decides what counts (LLM-completed or user-sent);
// every other caller is wrong by construction.
func (t *sessionStatusTracker) noteMessage(sessionID string) {
	if sessionID == "" {
		return
	}
	t.mu.Lock()
	t.lastMessageAt[sessionID] = time.Now()
	t.mu.Unlock()
}

// lastMessageAges returns (session ID → time since the last
// message-level progress event) for every session with a stamp — an
// RLock'd copy in the busyDurations pattern (the SSE goroutine writes;
// statusz must never read the map unlocked).
func (t *sessionStatusTracker) lastMessageAges() map[string]time.Duration {
	t.mu.RLock()
	defer t.mu.RUnlock()
	now := time.Now()
	out := make(map[string]time.Duration, len(t.lastMessageAt))
	for id, at := range t.lastMessageAt {
		out[id] = now.Sub(at)
	}
	return out
}

// busyPartitions splits the currently-busy sessions into progressing
// (harness activity fresher than stallBound) and stalled (#1342: the
// force-path eligibility signal — a busy session silent past the bound
// has likely wedged, and the interrupt path is safe). A busy session
// with no recorded event falls back to its busy-mark: the mark is the
// earliest activity evidence, so a never-observed busy session stalls
// one bound after the mark, never instantly.
func (t *sessionStatusTracker) busyPartitions(stallBound time.Duration) (progressing, stalled []string) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	now := time.Now()
	for id, s := range t.statuses {
		if s != "busy" {
			continue
		}
		last, ok := t.lastEventAt[id]
		if !ok {
			last = t.busySince[id]
		}
		if now.Sub(last) > stallBound {
			stalled = append(stalled, id)
		} else {
			progressing = append(progressing, id)
		}
	}
	return progressing, stalled
}

// activityAges returns, for each given session ID, the seconds since the
// stream last carried WORK for it (lastWorkAt: a part, tool call/result,
// message, or step usage) or since the turn began (busySince) when that
// is newer, or -1 when neither was ever stamped. A turn that has just
// begun has had no chance to work yet; its start opens the work window,
// so a fresh turn is not read as silent against the previous turn's last
// work. Repeated status/execution lifecycle frames never count: busySince
// stamps only on the not-busy → busy transition, so a harness re-marking
// a wedged turn busy does not refresh it. Feeds statusz activity_ages,
// the controller drain's no-progress clock (tsk-atomic-lantern-rushes).
func (t *sessionStatusTracker) activityAges(ids []string) map[string]int {
	t.mu.RLock()
	defer t.mu.RUnlock()
	now := time.Now()
	out := make(map[string]int, len(ids))
	for _, id := range ids {
		last, ok := t.lastWorkAt[id]
		if since, busy := t.busySince[id]; busy && (!ok || since.After(last)) {
			last, ok = since, true
		}
		if !ok {
			out[id] = -1
			continue
		}
		secs := int(now.Sub(last).Seconds())
		if secs < 0 {
			secs = 0
		}
		out[id] = secs
	}
	return out
}

// busyDurations returns (session ID → time busy) for every session
// currently marked busy (#998). Callers derive oldest_busy_seconds.
func (t *sessionStatusTracker) busyDurations() map[string]time.Duration {
	t.mu.RLock()
	defer t.mu.RUnlock()
	now := time.Now()
	out := make(map[string]time.Duration, len(t.busySince))
	for id, since := range t.busySince {
		out[id] = now.Sub(since)
	}
	return out
}

func (t *sessionStatusTracker) get(sessionID string) string {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if s, ok := t.statuses[sessionID]; ok {
		return s
	}
	return "idle"
}

// hasAnyBusy returns true if any tracked session is currently "busy".
// Used by the session-aware restart mechanism (US-44.2) to decide
// whether to defer an opencode restart until sessions are idle.
func (t *sessionStatusTracker) hasAnyBusy() bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	for _, s := range t.statuses {
		if s == "busy" {
			return true
		}
	}
	return false
}

// listBusy returns the IDs of all sessions currently marked "busy".
// Used for logging which sessions are blocking a deferred restart.
func (t *sessionStatusTracker) listBusy() []string {
	t.mu.RLock()
	defer t.mu.RUnlock()
	var busy []string
	for id, s := range t.statuses {
		if s == "busy" {
			busy = append(busy, id)
		}
	}
	return busy
}

// hasAnyData returns true if the tracker has tracked at least one
// session. Used by the session-aware restart logic to detect the
// SSE-disconnect case: an empty tracker means no session.status events
// have been received, so we cannot safely defer a restart.
func (t *sessionStatusTracker) hasAnyData() bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return len(t.statuses) > 0
}

// snapshot returns the current busy session count and total prompt
// tokens across all sessions. Used by the ops metrics loop to update
// Prometheus gauges without holding the lock for multiple calls.
func (t *sessionStatusTracker) snapshot() (busyCount int, totalTokens int64) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	for _, s := range t.statuses {
		if s == "busy" {
			busyCount++
		}
	}
	for _, tok := range t.promptTokens {
		totalTokens += tok
	}
	return busyCount, totalTokens
}

// resetBusyFlags transitions every "busy" entry to "idle" and returns
// the cleared session IDs. Entries and promptTokens are preserved —
// prune() owns deletion and context meters are display state, not
// liveness state.
func (t *sessionStatusTracker) resetBusyFlags() []string {
	t.mu.Lock()
	var cleared []string
	for id, s := range t.statuses {
		if s == "busy" {
			t.statuses[id] = "idle"
			// D6 (#998): a generation change orphaned this busy flag —
			// its busy-age is fiction; clear the escalation clock too.
			delete(t.busySince, id)
			// #1672 r2: the reset is honest idle by this function's own
			// contract — stamp it so the dead generation's stale cached
			// registry cannot immediately re-busy the session.
			t.idleObservedAt[id] = time.Now()
			cleared = append(cleared, id)
		}
	}
	t.mu.Unlock()
	return cleared
}

// onOpencodeGenerationStart is the supervisor's generation-change hook
// (design 0050 D2). Busy state produced by a dead opencode generation is
// orphaned by definition — no idle event will ever arrive for it — so
// every new generation starts from honest idle. Validated by the
// 2026-08-15/16 incident: 8 tools stuck status:"running" across two
// workspaces, each starting seconds before a generation change, keeping
// sessions phantom-busy for 20-30+ minutes because /session returns DB
// records (which survive death), not busyness.
//
// Theoretical micro-race, accepted: an SSE event already buffered from
// the dying generation could be processed after this reset and re-mark a
// session busy. It is mutex-protected (no corruption), strictly no worse
// than pre-fix behavior, and self-heals on the next generation change.
func (t *sessionStatusTracker) onOpencodeGenerationStart() {
	cleared := t.resetBusyFlags()
	if len(cleared) == 0 {
		return
	}
	pkgOpsMetrics.RecordTrackerBusyReset(workspaceIDFromEnv(), len(cleared))
	log.Info("cleared orphaned busy flags for new opencode generation",
		zap.Strings("session_ids", cleared),
		zap.Int("count", len(cleared)))
}

// prune removes entries for sessions that no longer exist.
func (t *sessionStatusTracker) prune(activeIDs []string) {
	active := make(map[string]struct{}, len(activeIDs))
	for _, id := range activeIDs {
		active[id] = struct{}{}
	}
	t.mu.Lock()
	for id := range t.statuses {
		if _, exists := active[id]; !exists {
			delete(t.statuses, id)
			delete(t.promptTokens, id)
			delete(t.lastEventAt, id)
			delete(t.lastWorkAt, id)
			delete(t.lastMessageAt, id)
			delete(t.idleObservedAt, id)
		}
	}
	t.mu.Unlock()
}

func (t *sessionStatusTracker) setPromptTokens(sessionID string, tokens int64) {
	t.mu.Lock()
	t.promptTokens[sessionID] = tokens
	t.mu.Unlock()
}

func (t *sessionStatusTracker) getPromptTokens(sessionID string) int64 {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.promptTokens[sessionID]
}

func (t *sessionStatusTracker) hasPromptTokens(sessionID string) bool {
	t.mu.RLock()
	_, ok := t.promptTokens[sessionID]
	t.mu.RUnlock()
	return ok
}

func (t *sessionStatusTracker) subscribe(ctx context.Context, client *OpenCodeClient) {
	backoff := 2 * time.Second
	maxBackoff := 30 * time.Second

	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		err := t.connectAndRead(ctx, client)
		if err != nil && ctx.Err() == nil {
			log.Debug("SSE stream ended", zap.Error(err))
		}
		// If the parent context is done, exit
		if ctx.Err() != nil {
			return
		}
		// Reset backoff on successful read (timeout is expected, not an error)
		if err == nil || isTimeoutError(err) {
			backoff = 2 * time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff*2 > maxBackoff {
			backoff = maxBackoff
		} else {
			backoff = backoff * 2
		}
	}
}

func isTimeoutError(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
}

// sseConnectionTimeout is the maximum lifetime of a single SSE connection.
// After this duration, the connection is closed and reconnected to prevent
// goroutine leaks from half-open sockets.
var sseConnectionTimeout = 5 * time.Minute

// sseBootConnectTimeout bounds how long main.go's boot sequence waits
// for sseTracker.WaitConnected before firing the boot turn-replay
// regardless. Generous relative to the real observed connect latency
// (sub-second once opencode is actually listening) — this exists to
// close a real race, not to model steady-state timing.
var sseBootConnectTimeout = 10 * time.Second

func (t *sessionStatusTracker) connectAndRead(ctx context.Context, client *OpenCodeClient) error {
	connCtx, cancel := context.WithTimeout(ctx, sseConnectionTimeout)
	defer cancel()

	// The SSE subscribe route dispatches on the client's CONSTRUCTION-
	// time generation pin (#2238, the 2.4.5 port): the V1 wire stays
	// GET /event byte-identically (same headers, same auth, same
	// data:-only framing); a 2.x-pinned client subscribes GET
	// /api/event (spike §2 — frames are data: {json} only in BOTH
	// generations; only the payload's envelope field moves, which
	// processEvent normalizes). Route knowledge is the seam dialect's
	// (never a hand-rolled literal); no ?types= server-side filter —
	// the tracker never filtered on V1, so it filters on neither.
	streamPath := (&opencode.Dialect{}).EventStreamPath()
	if client.serverGenerationV2() {
		streamPath = (&opencode.DialectV2{}).EventStreamPath()
	}
	req, err := http.NewRequestWithContext(connCtx, "GET", getAgentAddr()+streamPath, nil)
	if err != nil {
		return err
	}
	req.SetBasicAuth(agentd.AuthUsername, client.password)
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Cache-Control", "no-cache")

	httpClient := &http.Client{Timeout: 0} // no timeout for SSE
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("SSE returned status %d", resp.StatusCode)
	}

	// The real "connected" moment: the stream is open, about to start
	// scanning. sync.Once makes this safe across every reconnect this
	// loop performs for the life of the process — only the FIRST
	// successful open fires WaitConnected's waiters; reconnects after
	// that are ordinary steady-state churn, not a boot race.
	t.connectedOnce.Do(func() { close(t.connected) })

	scanner := bufio.NewScanner(resp.Body)
	// 16 MB buffer per line (was 64 KB). SSE events like
	// message.part.updated carry full message metadata and can be very
	// large:
	//   - patch parts list every changed file path (observed: 2717 files
	//     = 370KB in a single event; a large monorepo could be 10MB+)
	//   - tool output is truncated to 50KB by opencode but the full
	//     Part envelope adds metadata
	//   - reasoning/text parts carry the model's full output
	// The old 64 KB cap caused the scanner to fail silently on large
	// events, dropping the SSE connection. The agentd tracker then
	// missed the session.status:idle transition and the session stayed
	// "busy" forever — the stuck-busy bug.
	// 16 MB is generous: it handles a 100K-file patch event (~10MB)
	// while still bounding a malicious or runaway upstream. The Go
	// scanner allocates lazily so the 16MB is a max, not a baseline.
	scanner.Buffer(make([]byte, 1024*1024), 16*1024*1024)

	var eventData strings.Builder
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "data: ") {
			eventData.WriteString(strings.TrimPrefix(line, "data: "))
			eventData.WriteString("\n")
		} else if line == "" && eventData.Len() > 0 {
			t.processEvent(eventData.String())
			eventData.Reset()
		}
	}
	return scanner.Err()
}

// sseEnvelope is the wire envelope BOTH opencode generations speak
// (spike §2, the 2.4.5 port): V1 carries the event payload in
// `properties`; 2.x carries it in `data`. payload() returns whichever
// the frame carried — the same normalization the ABI translator's
// Parse performs (translate_abi.go) — so every properties-based
// decoder below is generation-neutral: a V1 frame reads identically to
// pre-port, and a 2.x frame feeds the SAME decoders its data payload.
type sseEnvelope struct {
	Type       string          `json:"type"`
	Properties json.RawMessage `json:"properties"`
	Data       json.RawMessage `json:"data"`
}

// payload returns the frame's event payload: V1 `properties`, 2.x
// `data` (V1 wins when both are somehow present).
func (e sseEnvelope) payload() json.RawMessage {
	if len(e.Properties) == 0 && len(e.Data) > 0 {
		return e.Data
	}
	return e.Properties
}

func (t *sessionStatusTracker) processEvent(data string) {
	// Epic 69 US-69.2: forward the raw payload to the session-state
	// authority BEFORE any dialect parsing — the authority's recover wall
	// owns projection ingestion; this tracker remains the statusz/busy
	// derivation it always was.
	if t.onRawEvent != nil {
		t.onRawEvent([]byte(data))
	}
	// #1732: the turn-level classifier feed (abort markers, interrupted
	// finishes) — before the flat-envelope early-returns below, same as
	// onRawEvent. Payload normalized for the 2.x envelope so V2 frames
	// deliver their data payload (the classifier's V2 arms are the
	// turn-resume leg's own port).
	if t.onTurnEvent != nil {
		var head sseEnvelope
		if json.Unmarshal([]byte(data), &head) == nil {
			t.onTurnEvent(head.Type, head.payload())
		}
	}
	// Parse flat envelope first (cheap). Only try nested if flat fails.
	var evt sseEnvelope
	if json.Unmarshal([]byte(data), &evt) != nil {
		return
	}
	props := evt.payload()
	switch evt.Type {
	case "session.status":
		t.handleSessionStatus(props)
	case "session.execution.started", "session.execution.succeeded", "session.execution.failed", "session.execution.interrupted":
		// #2238: the 2.x turn lifecycle — V1's session.status busy/idle
		// pair. The event-type arms are generation-neutral (the V1 and
		// V2 taxonomies are disjoint, LEG 3: a V1 stream never carries
		// execution.*), mirroring the ABI translator's single-switch
		// shape. The ROUTE dispatch (generation pin) is above; this is
		// payload dispatch by type name.
		t.handleExecutionEvent(evt.Type, []byte(data))
	case "":
		// Nested format (legacy global SSE endpoint only): its events
		// have no top-level type. Gated on evt.Type == "" so flat
		// non-usage events (deltas — the hottest, largest class) never
		// pay the extra whole-payload re-parse.
		var nested struct {
			Payload struct {
				Type       string          `json:"type"`
				Properties json.RawMessage `json:"properties"`
			} `json:"payload"`
		}
		if json.Unmarshal([]byte(data), &nested) != nil {
			return
		}
		if sid := wire.SessionIDFromProps(nested.Payload.Properties); sid != "" {
			t.noteActivity(sid)
		}
		switch nested.Payload.Type {
		case "session.status":
			t.handleSessionStatus(nested.Payload.Properties)
		default:
			// Non-lifecycle nested frames are work (parts, messages,
			// usage) — the drain's progress clock. The single WORK stamp
			// for the nested shape; the arms below fold their own clocks.
			if sid := wire.SessionIDFromProps(nested.Payload.Properties); !sessionLifecycleFrame[nested.Payload.Type] {
				t.noteWork(sid)
			}
			// #1685: message-level progress stamps on the nested (legacy)
			// stream shape too — same classifier, same definition.
			if sid, ok := wire.ParseMessageLevelProgress(nested.Payload.Type, nested.Payload.Properties); ok {
				t.noteMessage(sid)
			}
			if u, ok, err := wire.ParseStepUsageProps(nested.Payload.Type, nested.Payload.Properties); err != nil {
				log.Warn("usage event claims tokens but fails to decode — wire drift?",
					zap.Error(err), zap.String("eventType", nested.Payload.Type))
			} else if ok {
				t.setPromptTokens(u.SessionID, u.Tokens.PromptTokens())
			}
		}
	default:
		// #1685 (owner ruling): MESSAGE-LEVEL progress — an LLM-completed
		// (final upsert carrying info.time.completed) or user-sent
		// message.updated stamps the D6 evidence clock. The classifier
		// owns the definition at the wire seam; part deltas/tools/
		// heartbeats never stamp. Independent of the any-event progress
		// signal (#1342) handled below — the two notions answer
		// different questions ("has either side said anything new?" vs
		// "is the harness alive?"). The 2.x stream has no message.updated
		// family; its frames leave this clock unstamped (honest
		// degradation — the sessionstate fold is the richer authority).
		// The message frame's WORK stamp is the sessionID arm at the end
		// of the usage chain below (message.updated carries no usage).
		if sid, ok := wire.ParseMessageLevelProgress(evt.Type, props); ok {
			t.noteMessage(sid)
		}
		// Per-step usage (statusz ContextUsed until the usage-authority
		// cutover), both generations through the wire seam: the 2.x
		// session.step.ended/failed events carry the step's tokens
		// directly in the data payload (ParseStepUsageV2 decodes the full
		// envelope), then the legacy standalone step-ended event (mixed
		// fleet) and 1.18.x step-finish parts, suffixed or not — the
		// Props variant reuses the envelope already parsed above (part
		// updates are the dominant event type on an active stream).
		if u, ok, err := wire.ParseStepUsageV2(evt.Type, []byte(data)); err != nil {
			log.Warn("usage event claims tokens but fails to decode — wire drift?",
				zap.Error(err), zap.String("eventType", evt.Type))
		} else if ok {
			t.noteWork(u.SessionID)
			t.setPromptTokens(u.SessionID, u.Tokens.PromptTokens())
		} else if u, ok, err := wire.ParseStepUsageProps(evt.Type, props); err != nil {
			log.Warn("usage event claims tokens but fails to decode — wire drift?",
				zap.Error(err), zap.String("eventType", evt.Type))
		} else if ok {
			t.noteWork(u.SessionID)
			t.setPromptTokens(u.SessionID, u.Tokens.PromptTokens())
		} else if sid := wire.SessionIDFromProps(props); sid != "" {
			// #1342: non-usage part updates (streaming text/tool output)
			// are the progress signal for long-running turns — the
			// 40-min build rule. Extracted through the wire seam, not
			// re-derived here. Generation-neutral: the 2.x streaming
			// family (session.text.*, session.tool.*, …) carries the
			// same sessionID field inside the normalized payload.
			// Session-lifecycle frames prove liveness, not work.
			if sessionLifecycleFrame[evt.Type] {
				t.noteActivity(sid)
			} else {
				t.noteWork(sid)
			}
		}
	}
}

// sessionLifecycleFrame lists the session-scoped frame types that carry
// no turn WORK (metadata/lifecycle churn a wedged harness can repeat
// indefinitely). They stamp liveness (lastEventAt) but never the drain's
// work clock (lastWorkAt). session.status and session.execution.* are
// dispatched to their own handlers, which also stamp liveness only.
var sessionLifecycleFrame = map[string]bool{
	"session.updated": true,
	"session.created": true,
	"session.deleted": true,
	"session.renamed": true,
	"session.idle":    true,
	"session.error":   true,
}

func (t *sessionStatusTracker) handleSessionStatus(props json.RawMessage) {
	var p struct {
		SessionID string `json:"sessionID"`
		Status    struct {
			Type string `json:"type"`
		} `json:"status"`
	}
	if json.Unmarshal(props, &p) != nil || p.SessionID == "" {
		return
	}
	t.noteActivity(p.SessionID)
	// The tracker's marks read the lane-6 table (session_status_vocab.go)
	// — structurally the same mapping the registry floor judges by, so
	// the SSE leg and the registry leg can never diverge again (D9).
	if p.Status.Type == "idle" {
		t.set(p.SessionID, "idle")
	} else if sessionStatusSaysBusy(p.Status.Type) {
		t.set(p.SessionID, "busy")
	}
}

// handleExecutionEvent marks the 2.x turn lifecycle (#2238): V1's
// session.status busy/idle pair is the session.execution.* family on
// 2.x — execution.started is the turn START (busy); succeeded/failed/
// interrupted are the turn ENDS (idle — every terminal outcome ends
// the live turn; the per-outcome vocabulary re-derives on the
// registry/floor planes, not here). Decoded by the wire seam's V2
// lifecycle decoder (ParseExecutionV2) — never re-parsed in place.
func (t *sessionStatusTracker) handleExecutionEvent(eventType string, raw []byte) {
	x, ok, err := wire.ParseExecutionV2(eventType, raw)
	if err != nil {
		log.Warn("execution event claims lifecycle but fails to decode — wire drift?",
			zap.Error(err), zap.String("eventType", eventType))
		return
	}
	if !ok || x.SessionID == "" {
		return
	}
	t.noteActivity(x.SessionID)
	if x.Outcome == "started" {
		t.set(x.SessionID, "busy")
	} else {
		t.set(x.SessionID, "idle")
	}
}

// fillGapsState prevents concurrent fillGaps iterations.
type fillGapsState struct {
	mu      sync.Mutex
	running bool
}

func runFill(ctx context.Context, client *OpenCodeClient, tracker *sessionStatusTracker, sessions func() []agentd.SessionInfo, state *fillGapsState) {
	state.mu.Lock()
	if state.running {
		state.mu.Unlock()
		return
	}
	state.running = true
	state.mu.Unlock()
	defer func() { state.running = false }()

	iterCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	activeSessions := sessions()

	// Pattern 2 Fix S8: prune stale session entries every fill cycle.
	// Without this, sessions that were deleted from opencode (but not
	// cleared from the tracker) stay in statuses/promptTokens forever,
	// causing phantom busy counts and incorrect restart gating.
	activeIDs := make([]string, 0, len(activeSessions))
	for _, s := range activeSessions {
		activeIDs = append(activeIDs, s.ID)
	}
	tracker.prune(activeIDs)

	for _, s := range activeSessions {
		if tracker.hasPromptTokens(s.ID) {
			continue
		}
		select {
		case <-iterCtx.Done():
			return
		default:
		}
		if tokens := client.fetchSessionPromptTokens(iterCtx, s.ID); tokens > 0 {
			tracker.setPromptTokens(s.ID, tokens)
		}
	}
}

func fillGaps(ctx context.Context, client *OpenCodeClient, tracker *sessionStatusTracker, sessions func() []agentd.SessionInfo, state *fillGapsState) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			runFill(ctx, client, tracker, sessions, state)
		}
	}
}

const connectedCacheTTL = 15 * time.Second

// lastKnown returns the provider cache's most recent connected/configured
// values without ever fetching and without taking providerCache.mu —
// it reads an atomic snapshot, so a concurrent cachedState fetch (which
// holds mu across synchronous opencode HTTP for up to its TTL-refresh
// window under starvation) cannot block it. Used by /v1/readyz (design
// 0050 D4): readiness must answer in microseconds under any load.
func (c *providerCache) lastKnown() (connected []string, configured int) {
	if snap := c.readySnapshot.Load(); snap != nil {
		return snap.connected, snap.configured
	}
	return nil, 0
}

// busyVerdict is one session's #1574 busy truth, carrying both fields
// the render composition needs: the derived busy (streaming ∥ in-flight
// parts ∥ queue depth — pending asks carved out) and whether a pending
// USER ask exists. The carve-out marker exists for #1672: a harness-busy
// floor must be able to distinguish "not busy because user-blocked"
// (#1574's ruled shape — stays idle) from "not busy because the
// projection missed the turn" (the initial-load incident — floors to
// busy).
type busyVerdict struct {
	Busy           bool
	PendingUserAsk bool
}

// busyTruthFn is the #1574 authority overlay: the projection's derived
// busy (one definition) for every session the projection knows, in ONE
// snapshot (fetched once per render — never per session). Sessions
// absent from the map keep the tracker's answer. The fn must be
// snapshot-backed (repeat calls return the same truth) — cachedState
// consults it from more than one overlay within a single render.
type busyTruthFn func() map[string]busyVerdict

// registryFetchBudget bounds how far the live-registry fetch may extend
// cachedState's lock window: cachedState already holds mu across
// synchronous opencode calls (documented up to ~15s under starvation),
// and the floor is the composition's least-critical input. The fetch
// itself is synchronous under mu, so it DOES extend that window —
// bounded to this budget (≤2s), never unbounded (session_tracker.go's
// readySnapshot exists because of exactly that window).
var registryFetchBudget = 2 * time.Second

// registryStalenessGrace bounds how long a previously-fetched registry
// may keep flooring renders after its refreshes start failing (#1672):
// a mid-turn session's floor is worth bounded staleness, but a registry
// that cannot be refreshed for longer than this goes inert so a session
// that finished its turn cannot stay phantom-busy indefinitely.
const registryStalenessGrace = 60 * time.Second

// fetchLiveTurnRegistry is the status bridge's fetch — the ONE
// generation dispatch on the client's CONSTRUCTION-time pin (#2238):
// the V1 wire stays GET /session/status byte-identically (the
// five-value registry); a 2.x-pinned client reads the ACTIVE MAP
// (GET /api/session/active, presence-only) rendered into the same
// map[string]string registry shape, so every registry consumer
// (the #1672 busy floor, the settle gates) judges one vocabulary.
// Never a wire probe: the pin was set at construction.
func fetchLiveTurnRegistry(ctx context.Context, client *OpenCodeClient) (map[string]string, error) {
	if client.serverGenerationV2() {
		return client.GetSessionActiveMap(ctx)
	}
	return client.GetSessionStatuses(ctx)
}

// refreshRegistryLocked fetches the harness live-turn registry with its
// own budget and stores it. On failure the previous registry survives
// only inside the staleness grace; beyond it the floor goes inert
// (never floors off unrefreshably-stale data). Caller holds cache.mu.
func refreshRegistryLocked(ctx context.Context, client *OpenCodeClient, cache *providerCache) {
	fetchCtx, cancel := context.WithTimeout(ctx, registryFetchBudget)
	defer cancel()
	registry, err := fetchLiveTurnRegistry(fetchCtx, client)
	if err != nil {
		log.Debug("harness session registry fetch failed; busy floor degrading",
			zap.Error(err),
			zap.Bool("staleRegistryKept", cache.registry != nil && time.Since(cache.registryFetchedAt) <= registryStalenessGrace))
		if cache.registry != nil && time.Since(cache.registryFetchedAt) > registryStalenessGrace {
			cache.registry = nil
		}
		return
	}
	cache.registry = registry
	cache.registryFetchedAt = time.Now()
}

// cachedState merges the client's session list with SSE-tracked
// statuses, overlays the authority's derived busy truth (#1574 ask 2:
// one definition feeding both views — the #1573 incident caught them
// holding opposite answers), then overlays the harness live-turn
// registry as a busy FLOOR (#1672: both event-fed legs miss turns that
// start inside SSE recycle/backoff gaps — the registry is the live
// truth the platform's own status consumers read). busyTruth may be nil
// (no authority wired: bare tracker behavior, preserved for
// constructions without one).
func cachedState(ctx context.Context, client *OpenCodeClient, cache *providerCache, tracker *sessionStatusTracker, busyTruth busyTruthFn) ([]string, int, []agentd.SessionInfo, bool) {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if time.Since(cache.lastFetchedAt) < connectedCacheTTL && cache.connected != nil {
		// Even on cache hit, refresh session statuses from SSE tracker
		for i := range cache.sessions {
			cache.sessions[i].Status = tracker.get(cache.sessions[i].ID)
		}
		applyBusyTruthLocked(cache.sessions, busyTruth)
		applyRegistryFloorLocked(cache.sessions, cache.registry, cache.registryFetchedAt, tracker, busyTruth)
		settleTrackerBusyLocked(tracker, cache.sessions, busyTruth)
		return cache.connected, cache.configured, cache.sessions, cache.sessionsOK
	}
	connected, connErr := client.ConnectedProviders(ctx)
	configured, cfgErr := client.ConfiguredProviderCount(ctx)
	sessions, sessErr := client.ListSessions(ctx)
	if connErr != nil {
		log.Warn("failed to fetch connected providers", zap.Error(connErr))
	}
	if cfgErr != nil {
		log.Warn("failed to fetch configured provider count", zap.Error(cfgErr))
	}
	if sessErr != nil {
		log.Debug("failed to fetch sessions", zap.Error(sessErr))
	}
	// #1848 r0 finding 4: only a successful ListSessions marks the
	// cached list authoritative — a failed fetch's empty slice must
	// not launder into one via the TTL cache.
	cache.sessionsOK = sessErr == nil
	// Merge SSE-tracked statuses into session list
	for i := range sessions {
		sessions[i].Status = tracker.get(sessions[i].ID)
	}
	// Prune tracker entries for sessions that no longer exist
	ids := make([]string, len(sessions))
	for i, s := range sessions {
		ids[i] = s.ID
	}
	tracker.prune(ids)
	applyBusyTruthLocked(sessions, busyTruth)
	// #1672: refresh the harness live-turn registry alongside the
	// session list (one fetch per TTL window — the floor composes with
	// fresh tracker/authority input on every render).
	refreshRegistryLocked(ctx, client, cache)
	applyRegistryFloorLocked(sessions, cache.registry, cache.registryFetchedAt, tracker, busyTruth)
	settleTrackerBusyLocked(tracker, sessions, busyTruth)
	cache.connected = connected
	cache.configured = configured
	cache.sessions = sessions
	cache.lastFetchedAt = time.Now()
	cache.readySnapshot.Store(&providerReadySnapshot{connected: connected, configured: configured})
	return connected, configured, sessions, cache.sessionsOK
}

// applyBusyTruthLocked overlays the authority's derived busy truth on
// the rendered session statuses (#1574). Both directions: an authority
// busy (tool in flight while the harness said idle) renders busy; an
// authority not-busy (the permission-wait carve-out) un-busies a stale
// tracker mark. Sessions the projection does not know keep the
// tracker's answer. ONE snapshot per render (never per session — the
// polled-endpoint contract).
func applyBusyTruthLocked(sessions []agentd.SessionInfo, busyTruth busyTruthFn) {
	if busyTruth == nil {
		return
	}
	truth := busyTruth()
	for i := range sessions {
		v, known := truth[sessions[i].ID]
		if !known {
			continue
		}
		if v.Busy {
			sessions[i].Status = "busy"
		} else if sessions[i].Status == "busy" {
			sessions[i].Status = "idle"
		}
	}
}

// applyRegistryFloorLocked overlays the harness live-turn registry on
// the rendered session statuses (#1672): registry-busy is a BUSY FLOOR
// — add-only, it can never clear busy (the idle leg belongs to the
// tracker/authority; a registry "idle" is deliberately ignored here).
// Observed-idle evidence strictly NEWER than the registry's read wins
// over the floor (r2, review finding 1): a turn end the SSE stream
// cleanly observed must not be re-busied by the ≤TTL-stale cached
// registry. The #1574 permission-wait carve-out survives the floor
// ONLY where the authority confirms a pending user ask with zero
// streaming, zero in-flight parts, and zero queue depth (Busy=false,
// PendingUserAsk=true): user-blocked stays idle even though the harness
// registry says busy. Sessions the registry does not know keep the
// tracker ∥ authority answer. registry may be nil/stale-grace-dropped
// (inert). The verdict fetch is lazy and snapshot-backed: it fires only
// when a session actually needs the carve-out check, and repeat calls
// within one render return the same truth.
func applyRegistryFloorLocked(sessions []agentd.SessionInfo, registry map[string]string, registryFetchedAt time.Time, tracker *sessionStatusTracker, busyTruth busyTruthFn) {
	if len(registry) == 0 {
		return
	}
	var verdicts map[string]busyVerdict
	for i := range sessions {
		sid := sessions[i].ID
		live, known := registry[sid]
		if !known || !sessionStatusSaysBusy(live) {
			continue
		}
		// r2: strictly-newer observed idle beats the cached registry —
		// no TTL busy-linger after a cleanly-observed turn end.
		if tracker.observedIdleAfter(sid, registryFetchedAt) {
			continue
		}
		if verdicts == nil && busyTruth != nil {
			verdicts = busyTruth()
		}
		if v, seen := verdicts[sid]; seen && !v.Busy && v.PendingUserAsk {
			continue // #1574 carve-out: user-blocked ≠ busy
		}
		sessions[i].Status = "busy"
	}
}

// settleTrackerBusyLocked converges the tracker's raw busy marks the
// authority's single busy definition proves idle (#1722). The abort
// case's clear burst (~30ms of session.error + session.status idle +
// session.idle) rides the tracker's replay-less /event subscription;
// lost to a recycle gap, the tracker's mark sticks FOREVER — no evidence
// settle existed on that path, keeping the pod phantom-busy for restart
// gating (trackerHasBusyOrUnknown defers credential applies and
// suspends), the ops busy gauge, and the #1685 evidence clock, even
// though the render already converged via the #1574 overlay. The
// settle is deliberately narrow, on the same truth the render composes:
//
//   - the authority KNOWS the session (a projection-unknown session
//     keeps the tracker's answer verbatim — the fallback contract);
//   - the derived busy is false AND there is no pending user ask (the
//     #1574 carve-out: user-blocked is not turn-end);
//   - the composed render is NOT busy (the #1672 registry floor re-busy
//     means the live registry still sees a turn — conservative, the
//     mark survives to the next render).
//
// Callers hold cache.mu; the tracker nests its own lock (the same
// ordering cachedState's tracker.get reads already use).
func settleTrackerBusyLocked(tracker *sessionStatusTracker, sessions []agentd.SessionInfo, busyTruth busyTruthFn) {
	if busyTruth == nil {
		return
	}
	truth := busyTruth()
	for i := range sessions {
		sid := sessions[i].ID
		if sessions[i].Status == "busy" {
			continue // floored or truth-busy — nothing to settle
		}
		v, known := truth[sid]
		if !known || v.Busy || v.PendingUserAsk {
			continue
		}
		if tracker.get(sid) == "busy" {
			// set("idle") stamps idleObservedAt too (#1672 r2): the
			// settle is honest idle evidence and outranks a stale
			// registry floor on later renders.
			tracker.set(sid, "idle")
		}
	}
}

// busyTruthFrom adapts the sessionstate authority to the #1574 statusz
// overlay: the projection's DERIVED busy (one definition — streaming ||
// in-flight parts || queue depth, permission-wait carved out) for every
// session the projection knows, in one snapshot per call. A nil
// authority yields nil (bare tracker behavior).
func busyTruthFrom(a *sessionstate.Authority) busyTruthFn {
	if a == nil {
		return nil
	}
	return func() map[string]busyVerdict {
		st := a.State().Sessions
		out := make(map[string]busyVerdict, len(st))
		for id, v := range st {
			// State() always enriches BusyComponents (enrichBusyLocked
			// runs on every view render) — no fallback leg exists here.
			out[id] = busyVerdict{
				Busy:           v.BusyComponents.GetBusy(),
				PendingUserAsk: v.BusyComponents.GetPendingUserInputs() > 0,
			}
		}
		return out
	}
}
