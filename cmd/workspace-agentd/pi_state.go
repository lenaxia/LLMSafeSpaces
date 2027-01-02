// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// pi_state.go — the event pump: turn pi RPC session events into the
// agentd statusz parity state (pi second harness S2; scoping §1.2-1.3).
//
// THE SETTLE CONTRACT (upstream json.md, pinned v1.5.2 — and validated
// against the real binary, which emitted three agent_end records under
// auto-retry before ANY settle): `agent_end` closes ONE low-level run
// and explicitly does NOT mean idle — automatic retry, overflow
// recovery, compaction retry, steering, or follow-up work can follow.
// `agent_settled` is the ONLY idle transition: "Pi will not continue
// automatically through retries, compaction recovery, or queued
// messages." The pump therefore marks busy on agent_start and clears
// busy ONLY on agent_settled; agent_end counts runs (diagnostic), it
// never clears busy.
//
// #1685 message-level progress (owner ruling, mirrored from the
// opencode tracker's lastMessageAges): lastMessageAt stamps on a
// COMPLETED message from either side — message_end with role user
// (user-sent) or assistant (LLM-completed). Stream chunks
// (message_update), tool execution, and the system preamble do NOT
// stamp. LastProgressSeconds = age of lastMessageAt on the
// longest-quiet BUSY session; 0 when unknown (fails toward silence).
//
// D6 busy ages (#998): busySince stamps at agent_start; BusyAges maps
// session→seconds; OldestBusySeconds is the max. Sessions cleared by
// agent_settled stop contributing age in the same snapshot that
// renders them idle (one view, the #1574 status-and-age-from-one-truth
// rule — here by construction: both derive from the same state cell).

import (
	"encoding/json"
	"sort"
	"sync"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// piUsage is the cumulative provider usage object carried on
// message_update and message_end (json.md).
type piUsage struct {
	Input      int64 `json:"input"`
	Output     int64 `json:"output"`
	CacheRead  int64 `json:"cacheRead"`
	CacheWrite int64 `json:"cacheWrite"`
}

// piSessionState is the per-session derivation cell. One writer per
// source (the child's reader goroutine via applyEvent; the health loop
// via applyStatePoll) under the aggregator's mutex.
type piSessionState struct {
	ID string

	busy      bool
	busySince time.Time
	settledAt time.Time
	runsEnded int // agent_end count without settle (diagnostic)

	lastMessageAt time.Time
	lastEventAt   time.Time

	tokens       agentd.SessionTokens
	model        string
	title        string
	contextUsed  int64
	contextLimit int64

	// streaming/compacting mirror get_state's authoritative flags (the
	// corroboration input; the pump's event view stays primary).
	streaming  bool
	compacting bool

	// live is true while a child process is attached to this session.
	live bool

	// queued is the length of pi's in-memory steering + follow-up queue
	// (queue_update events; get_state's pendingMessageCount on the poll).
	// Those messages exist nowhere else until pi delivers them, so a
	// child holding any is never released (pi_reap.go, the fleet cap).
	queued int

	// generation-breaker observation scratch (the breaker fold, 2026-12-13
	// incident): applyEvent writes the LAST event's assistant-turn facts
	// here — parts >= 0 for a message_end assistant observation (the
	// content block count), -1 for an error-text-only observation (the
	// auto-retry events carry the provider error with no message), and
	// genErr the provider error VERBATIM. ApplyEvent reads them under
	// the lock and feeds the breaker; nothing else consumes them.
	genParts int
	genErr   string
}

// applyEvent folds one session event into the state. now is injected
// for deterministic tests. Unknown event types are a no-op (defensive
// decode; upstream's own consumer posture). raw is the record's full
// JSON — the few events that carry payload at the envelope top level
// (session_info_changed.name) decode from it.
func (s *piSessionState) applyEvent(rec *piRecord, raw []byte, now time.Time) {
	s.lastEventAt = now
	s.genParts, s.genErr = -2, "" // no breaker observation from this event
	switch rec.Type {
	case "agent_start":
		if !s.busy {
			s.busy = true
			s.busySince = now
		}
	case "agent_end":
		// NOT idle — see the settle contract above.
		s.runsEnded++
	case "agent_settled":
		s.busy = false
		s.settledAt = now
	case "message_end":
		s.applyMessageEnd(rec, now)
	case "auto_retry_start", "auto_retry_end":
		// The provider-failure clock: pi's auto-retry events carry the
		// provider error VERBATIM ("529 overloaded", the 429 capacity
		// text) with NO message boundary — an error-text-only breaker
		// observation (parts -1 refreshes the cause, never the streak).
		var ar struct {
			ErrorMessage string `json:"errorMessage"`
		}
		if json.Unmarshal(raw, &ar) == nil && ar.ErrorMessage != "" {
			s.genParts, s.genErr = -1, ar.ErrorMessage
		}
	case "queue_update":
		var q struct {
			Steering []string `json:"steering"`
			FollowUp []string `json:"followUp"`
		}
		if json.Unmarshal(raw, &q) == nil {
			s.queued = len(q.Steering) + len(q.FollowUp)
		}
	case "session_info_changed":
		var top struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(raw, &top) == nil && top.Name != "" {
			s.title = top.Name
		}
	}
}

// applyMessageEnd stamps the #1685 message clock and folds usage. The
// message object sits at the envelope top level (json.md), so it is
// decoded from the raw record, not from response-data.
func (s *piSessionState) applyMessageEnd(rec *piRecord, now time.Time) {
	var top struct {
		Message json.RawMessage `json:"message"`
	}
	if json.Unmarshal(rec.Raw, &top) != nil || len(top.Message) == 0 {
		return
	}
	var msg struct {
		Role         string          `json:"role"`
		Usage        *piUsage        `json:"usage"`
		Content      json.RawMessage `json:"content"`
		ErrorMessage string          `json:"errorMessage"`
	}
	if json.Unmarshal(top.Message, &msg) != nil {
		return
	}
	switch msg.Role {
	case "user", "assistant":
		s.lastMessageAt = now
	}
	if msg.Role == "assistant" {
		// The breaker's message-boundary observation: the persisted
		// content block count (0 = the incident's zero-part turn) plus
		// the provider error verbatim when pi recorded one.
		parts := 0
		var blocks []json.RawMessage
		if json.Unmarshal(msg.Content, &blocks) == nil {
			parts = len(blocks)
		}
		s.genParts, s.genErr = parts, msg.ErrorMessage
	}
	if msg.Role == "assistant" && msg.Usage != nil {
		s.tokens = agentd.SessionTokens{
			Input:      msg.Usage.Input,
			Output:     msg.Usage.Output,
			CacheRead:  msg.Usage.CacheRead,
			CacheWrite: msg.Usage.CacheWrite,
		}
	}
}

// applyStatePoll folds a successful get_state response (corroboration
// + the model/title/context facts the event stream does not carry).
// isStreaming is AUTHORITATIVE for busy when the two disagree (a
// restart gap can swallow agent_settled; a missed agent_start leaves
// the pump idle while pi streams) — the poll reconciles the cell.
func (s *piSessionState) applyStatePoll(data json.RawMessage, now time.Time) {
	var st struct {
		SessionID    string `json:"sessionId"`
		SessionName  string `json:"sessionName"`
		IsStreaming  bool   `json:"isStreaming"`
		IsCompacting bool   `json:"isCompacting"`
		Pending      *int   `json:"pendingMessageCount"`
		Model        *struct {
			ID            string `json:"id"`
			Provider      string `json:"provider"`
			ContextWindow int64  `json:"contextWindow"`
		} `json:"model"`
	}
	if json.Unmarshal(data, &st) != nil {
		return
	}
	s.streaming = st.IsStreaming
	s.compacting = st.IsCompacting
	if st.Pending != nil {
		s.queued = *st.Pending
	}
	if st.Model != nil {
		s.model = st.Model.Provider + "/" + st.Model.ID
		if st.Model.ContextWindow > 0 {
			s.contextLimit = st.Model.ContextWindow
		}
	}
	if st.SessionName != "" {
		s.title = st.SessionName
	}
	if st.IsStreaming != s.busy {
		if st.IsStreaming && !s.busy {
			s.busy = true
			s.busySince = now
		} else if !st.IsStreaming && s.busy {
			s.busy = false
			s.settledAt = now
		}
	}
}

// applyStatsPoll folds a successful get_session_stats response: the
// authoritative cumulative tokens + contextUsage (tokens/contextWindow
// may be null right after compaction — json null decodes to zero here,
// which we then ignore via the >0 guard on contextUsed only).
func (s *piSessionState) applyStatsPoll(data json.RawMessage) {
	var st struct {
		Tokens *struct {
			Input      int64 `json:"input"`
			Output     int64 `json:"output"`
			CacheRead  int64 `json:"cacheRead"`
			CacheWrite int64 `json:"cacheWrite"`
		} `json:"tokens"`
		ContextUsage *struct {
			Tokens        *int64 `json:"tokens"`
			ContextWindow *int64 `json:"contextWindow"`
		} `json:"contextUsage"`
	}
	if json.Unmarshal(data, &st) != nil {
		return
	}
	if st.Tokens != nil {
		s.tokens = agentd.SessionTokens{
			Input:      st.Tokens.Input,
			Output:     st.Tokens.Output,
			CacheRead:  st.Tokens.CacheRead,
			CacheWrite: st.Tokens.CacheWrite,
		}
	}
	if st.ContextUsage != nil {
		if st.ContextUsage.Tokens != nil {
			s.contextUsed = *st.ContextUsage.Tokens
		}
		if st.ContextUsage.ContextWindow != nil && *st.ContextUsage.ContextWindow > 0 {
			s.contextLimit = *st.ContextUsage.ContextWindow
		}
	}
}

// piStateAggregator is the per-pod parity surface: every live child's
// events fold into per-session cells, and Snapshot renders the exact
// shapes agentd's statusz consumes (`[]agentd.SessionInfo`,
// OldestBusySeconds/BusyAges/LastProgressSeconds — pkg/agentd/types.go
// #391-398 / #466-477).
type piStateAggregator struct {
	mu       sync.Mutex
	sessions map[string]*piSessionState
	// tap (S5 bridge): optional raw-event fan-out installed once at
	// boot. Read under mu (installed before the loops start), invoked
	// OUTSIDE the lock on a copied slice — subscribers never race the
	// fold and never alias the pump's buffer.
	tap func(sessionID string, raw []byte)
	// turnEndObserver (#2061/#2064 story 1): the board turn-end
	// emission hook — receives the harness-attested busy→settled
	// transitions folded by ApplyEvent (agent_settled, the one idle
	// transition per the settle contract). Read under mu, invoked
	// OUTSIDE the lock; the corroboration polls carry no hook and can
	// never emit (the emission-site rule, the anti-#2040 guard).
	turnEndObserver func(sessionID string, busySince, settledAt time.Time)
	// generationObserver (2026-12-13 incident): the empty-turn
	// breaker's hook — every message_end assistant observation and
	// provider-error event feeds it (parts count + verbatim cause).
	generationObserver func(sessionID string, parts int, providerErr string)
	// deleted tombstones the sessions the bridge deleted
	// (tsk-remote-marigold-triumphs): a late record or poll from the
	// released child must not bring the cell back, or statusz keeps
	// listing the deleted session as idle.
	deleted map[string]time.Time
}

// piDeletedSessionsCap bounds the aggregator's delete tombstones (ids
// are never reused; the oldest entry goes first).
const piDeletedSessionsCap = 4096

// setEventTap installs the raw-event tap (the bridge's SSE fan-out).
// Pre-loops only (construction time); a nil tap unsubscribes nothing.
func (a *piStateAggregator) setEventTap(tap func(sessionID string, raw []byte)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.tap = tap
}

func newPiStateAggregator() *piStateAggregator {
	return &piStateAggregator{sessions: make(map[string]*piSessionState)}
}

// cell returns (creating if needed) the session's state cell.
func (a *piStateAggregator) cell(id string) *piSessionState {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cellLocked(id)
}

// cellLocked is cell with the caller holding mu.
func (a *piStateAggregator) cellLocked(id string) *piSessionState {
	s, ok := a.sessions[id]
	if !ok && a.deletedLocked(id) {
		// A deleted session: folds land on a detached cell.
		return &piSessionState{ID: id}
	}
	if !ok {
		s = &piSessionState{ID: id}
		a.sessions[id] = s
	}
	return s
}

// ApplyEvent folds one event for one session. The whole mutation runs
// under the aggregator mutex — a bare cell() hand-out would race
// Snapshot's locked reads (pinned by -race).
//
// #2061/#2064 story 1: this is the pi leg's HARNESS-ATTESTED fold —
// transport truth from the child's own stdout — and therefore the pi
// emission site for the board turn-end publication. The hook fires on
// the busy→settled transition folded HERE only (agent_settled is the
// one idle transition per the settle contract above);
// ApplyStatePoll/ApplyStatsPoll (corroboration) carry no hook and can
// never emit — the same emission-site rule the sessionstate authority
// enforces for opencode (a synthesized/polled settle carries no
// due-marking authority, the anti-#2040 guard).
func (a *piStateAggregator) ApplyEvent(sessionID string, rec *piRecord, raw []byte, now time.Time) {
	a.mu.Lock()
	tap := a.tap
	obs := a.turnEndObserver
	genObs := a.generationObserver
	cell := a.cellLocked(sessionID)
	busySince, wasBusy := cell.busySince, cell.busy
	cell.applyEvent(rec, raw, now)
	turnEnded := wasBusy && !cell.busy
	genParts, genErr := cell.genParts, cell.genErr
	a.mu.Unlock()
	if tap != nil {
		cp := make([]byte, len(raw))
		copy(cp, raw)
		tap(sessionID, cp)
	}
	if turnEnded && obs != nil {
		obs(sessionID, busySince, now)
	}
	// The empty-turn breaker's observation (outside the lock — the
	// breaker has its own). genParts -2 = this event carried no
	// observation; the observer is nil when unwired (streaks untracked).
	if genParts != -2 && genObs != nil {
		genObs(sessionID, genParts, genErr)
	}
}

// setTurnEndObserver installs the board turn-end emission hook (the
// supervise-pi wiring; nil = feature unwired — degraded, sweep
// semantics, epic R5).
func (a *piStateAggregator) setTurnEndObserver(obs func(sessionID string, busySince, settledAt time.Time)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.turnEndObserver = obs
}

// setGenerationObserver installs the empty-turn breaker's hook (the
// supervise-pi wiring; nil = feature unwired — no streaks tracked).
func (a *piStateAggregator) setGenerationObserver(obs func(sessionID string, parts int, providerErr string)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.generationObserver = obs
}

// ApplyStatePoll folds one get_state data payload for one session.
func (a *piStateAggregator) ApplyStatePoll(sessionID string, data json.RawMessage, now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cellLocked(sessionID).applyStatePoll(data, now)
}

// ApplyStatsPoll folds one get_session_stats data payload.
func (a *piStateAggregator) ApplyStatsPoll(sessionID string, data json.RawMessage) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cellLocked(sessionID).applyStatsPoll(data)
}

// SetLive marks whether a child process is attached to the session.
func (a *piStateAggregator) SetLive(sessionID string, live bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cellLocked(sessionID).live = live
}

// busySessions snapshots which sessions are mid-turn (pi_reap.go's
// never-touch set: the settle contract's busy truth — an in-flight
// turn is never reaped).
func (a *piStateAggregator) busySessions() map[string]bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	busy := make(map[string]bool, len(a.sessions))
	for id, s := range a.sessions {
		if s.busy {
			busy[id] = true
		}
	}
	return busy
}

// unreleasableSessions is the reap's and the fleet cap's never-release
// set: sessions mid-turn (the settle contract) or holding queued input
// in pi's memory (tsk-level-seasoning-seizes: after an abort the child
// is idle with the re-queued messages, and releasing it would drop
// them).
func (a *piStateAggregator) unreleasableSessions() map[string]bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make(map[string]bool, len(a.sessions))
	for id, s := range a.sessions {
		if s.busy || s.queued > 0 {
			out[id] = true
		}
	}
	return out
}

// unreleasableSession is unreleasableSessions for one session (the
// reap's pre-release re-read).
func (a *piStateAggregator) unreleasableSession(sessionID string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	s, ok := a.sessions[sessionID]
	return ok && (s.busy || s.queued > 0)
}

// liveChildren counts the sessions with a live child attached (the
// fleet size — SetLive's truth, the process count the incident
// measured; distinct from the aggregator's session-row count, which
// includes persisted-but-unattached rows).
func (a *piStateAggregator) liveChildren() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := 0
	for _, s := range a.sessions {
		if s.live {
			n++
		}
	}
	return n
}

// GenerationStart applies the #1632 generation contract at a child
// respawn: the fresh process cannot be mid-turn, so any busy episode
// the dead generation left behind is void — busy/busySince/runsEnded
// reset (OldestBusySeconds must never keep growing across a restart;
// the wedge remedy would otherwise be invisible to the escalation
// inputs). Persisted facts (tokens/model/title/context — resumed from
// disk by the new child) and the #1685 lastMessageAt history stamp
// survive: they are records of past messages, not an unhealthy
// episode.
func (a *piStateAggregator) GenerationStart(sessionID string, _ uint64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.cellLocked(sessionID)
	s.busy = false
	s.busySince = time.Time{}
	s.runsEnded = 0
	s.streaming = false
	s.compacting = false
	s.queued = 0 // a fresh child starts with an empty queue
}

// Forget drops a session's cell entirely and tombstones the id
// (session deleted): nothing recreates the cell until Revive.
func (a *piStateAggregator) Forget(sessionID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.sessions, sessionID)
	if a.deleted == nil {
		a.deleted = make(map[string]time.Time)
	}
	if len(a.deleted) >= piDeletedSessionsCap {
		var oldestID string
		var oldestAt time.Time
		for id, at := range a.deleted {
			if oldestID == "" || at.Before(oldestAt) {
				oldestID, oldestAt = id, at
			}
		}
		delete(a.deleted, oldestID)
	}
	a.deleted[sessionID] = time.Now()
}

// Deleted reports whether the session was deleted (Forget) and not
// created again since (Revive).
func (a *piStateAggregator) Deleted(sessionID string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.deletedLocked(sessionID)
}

func (a *piStateAggregator) deletedLocked(sessionID string) bool {
	_, ok := a.deleted[sessionID]
	return ok
}

// Known reports whether the aggregator holds a cell for the session (a
// child attached to it, or the dir scan listed it).
func (a *piStateAggregator) Known(sessionID string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, ok := a.sessions[sessionID]
	return ok
}

// Revive lifts a delete tombstone: an explicit create of the id.
func (a *piStateAggregator) Revive(sessionID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.deleted, sessionID)
}

// harnessStatusSnapshot is the parity surface rendered by the pump — the
// fields statusz needs, in agentd's own types.
// The type is harness-neutral (the statusz parity shape, S5's
// harness-driver seam) and crosses the control socket as the
// harness_status result — hence the JSON tags (agentd.SessionInfo and
// agentd.ContextUsage already carry their own).
type harnessStatusSnapshot struct {
	Sessions            []agentd.SessionInfo `json:"sessions,omitempty"`
	SessionsActive      int                  `json:"sessionsActive,omitempty"`
	OldestBusySeconds   int                  `json:"oldestBusySeconds,omitempty"`
	BusyAges            map[string]int       `json:"busyAges,omitempty"`
	LastProgressSeconds int                  `json:"lastProgressSeconds,omitempty"`
	// AgentVersion surfaces the pinned binary's --version (probed at
	// supervisor boot; empty = unreported). statusz renders it as the
	// AgentVersion field the RC-A fleet-currency machinery reads.
	AgentVersion string `json:"agentVersion,omitempty"`
	// Context is the aggregate window shape statusz renders
	// (TotalTokens = the common model limit; UsedTokens stays 0 for
	// the same reason the opencode path sets it 0 — a sum over
	// heterogeneous sessions is not meaningful).
	Context *agentd.ContextUsage `json:"context,omitempty"`
	// ChildrenLive is the live `pi --mode rpc` child count — the
	// fleet size the idle reap bounds (pi_reap.go; the incident's 53
	// vs 6-active shape). Distinct from len(Sessions): the snapshot
	// also renders persisted-but-unattached session rows.
	ChildrenLive int `json:"childrenLive,omitempty"`
	// ChildCap is the declared child fleet budget
	// (LLMSAFESPACES_PI_CHILD_CAP; 0 = no budget declared). The
	// count-vs-cap line lands in statusz/healthz so the memory
	// guard's admission decisions are debuggable against the fleet
	// that drives them.
	ChildCap int `json:"childCap,omitempty"`
}

// Snapshot renders the parity fields at one instant. Deterministic
// order (sessions sorted by ID) so tests and consumers see stable
// output. Derivations mirror buildStatuszHandler's opencode logic:
// busy ages from busySince over BUSY sessions only; last progress =
// max lastMessageAt AGE over busy sessions; zero values mean "no
// evidence", never "alert".
func (a *piStateAggregator) Snapshot(now time.Time) harnessStatusSnapshot {
	a.mu.Lock()
	defer a.mu.Unlock()

	snap := harnessStatusSnapshot{BusyAges: make(map[string]int)}
	ids := make([]string, 0, len(a.sessions))
	for id := range a.sessions {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	var lastProgress int
	var contextLimit int64
	for _, id := range ids {
		s := a.sessions[id]
		status := "idle"
		if s.busy {
			status = "busy"
			snap.SessionsActive++
			secs := int(now.Sub(s.busySince).Seconds())
			if secs < 0 {
				secs = 0
			}
			snap.BusyAges[id] = secs
			if secs > snap.OldestBusySeconds {
				snap.OldestBusySeconds = secs
			}
			if !s.lastMessageAt.IsZero() {
				age := int(now.Sub(s.lastMessageAt).Seconds())
				if age < 0 {
					age = 0
				}
				if age > lastProgress {
					lastProgress = age
				}
			}
		}
		if s.contextLimit > contextLimit {
			contextLimit = s.contextLimit
		}
		tokens := s.tokens
		info := agentd.SessionInfo{
			ID:          s.ID,
			Title:       s.title,
			Status:      status,
			Tokens:      &tokens,
			Model:       s.model,
			ContextUsed: s.contextUsed,
		}
		snap.Sessions = append(snap.Sessions, info)
	}
	snap.LastProgressSeconds = lastProgress
	if contextLimit > 0 {
		snap.Context = &agentd.ContextUsage{UsedTokens: 0, TotalTokens: contextLimit}
	}
	return snap
}
