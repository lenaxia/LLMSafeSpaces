// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	apitypes "github.com/lenaxia/llmsafespaces/api/internal/types"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// #1821 pieces 2-4 — the busy-snapshot handshake on the user-stream
// connect path. Busy was delta-only: a subscriber joining after a busy
// flip received nothing until the next transition (class 1), and a page
// refresh re-seeded from the REST list overlay whose accuracy rests on
// the statusz join (class 2). This file adds the snapshot-on-subscribe
// the message path already had (contract-stream snapshot-first), with
// the same D9/D10 discipline the pending-input store enforces:
//
//	session.status.snapshot_begin    {workspace_id, snapshot_id}
//	session.status.snapshot          {workspace_id, snapshot_id,
//	                                  data: {cursor, sessions: [...rows]}}
//	session.status.snapshot_complete {workspace_id, snapshot_id, snapshot_ok}
//
// The authority is the pod's statusz — the same surface
// GetAuthoritativeActiveSessions consults (proxy_connections.go). An
// authority failure reads ok=false ("keep your state"), NEVER an
// authoritative empty set: a statusz blip mid-busy must hold unknown,
// not flip the indicator to idle.

// busySnapshotRow is one session's derived truth on the snapshot frame.
// SessionID is the PHRASE (the id space the frontend joins on since the
// #1756/#1775/#1806 re-keys — the #1821 piece-1 discipline); the
// harness id rides additively. A row the index cannot resolve keeps the
// harness id, flagged deprecated (never worse than the pre-fix wire).
type busySnapshotRow struct {
	SessionID           string `json:"session_id"`
	InternalSessionID   string `json:"internal_session_id,omitempty"`
	Status              string `json:"status"`
	DerivedBusy         bool   `json:"derived_busy"`
	SessionIDDeprecated bool   `json:"session_id_deprecated,omitempty"`
}

// statuszSessionRow is the raw statusz answer for one session.
type statuszSessionRow struct {
	ID     string
	Status string
}

// busySnapshotPayload is the session.status.snapshot frame's typed
// payload: the broker cursor (EventID the rows were read at) and the
// authority's per-session rows.
type busySnapshotPayload struct {
	Cursor   uint64            `json:"cursor"`
	Sessions []busySnapshotRow `json:"sessions"`
}

// fetchStatuszSessions reads the workspace pod's statusz and returns
// its per-session rows. ok=false means the authority could not be
// consulted (workspace not Active, resolve failure, transport failure,
// non-200, decode failure) — callers must treat the busy set as
// UNKNOWN, never empty. This is the ok-typed twin of
// GetAuthoritativeActiveSessions' set collapse (which correctly fails
// open for send-gating; an indicator must not).
func (h *ProxyHandler) fetchStatuszSessions(ctx context.Context, workspaceID string) ([]statuszSessionRow, bool) {
	if h.k8sClient == nil {
		return nil, false
	}
	v1Client, v1Err := h.k8sClient.LlmsafespacesV1()
	if v1Err != nil || v1Client == nil {
		return nil, false
	}
	ws, wsErr := v1Client.Workspaces(h.namespace).Get(ctx, workspaceID, metav1.GetOptions{})
	if wsErr != nil || ws == nil || ws.Status.Phase != phaseActive || ws.Status.PodIP == "" {
		return nil, false
	}

	password, pwErr := h.getPassword(ctx, workspaceID)
	if pwErr != nil {
		return nil, false
	}

	statuszCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	url := fmt.Sprintf("http://%s:%d/v1/statusz", ws.Status.PodIP, agentd.AgentdAdminPort) //nolint:gosec // G107: internal pod
	bearers := h.adminBearerCandidates(statuszCtx, workspaceID, password)
	resp, err := GetWithBearers(statuszCtx, h.httpClient, url, bearers)
	if err != nil {
		h.logger.Debug("busy snapshot: statusz unavailable",
			"workspaceID", workspaceID, "error", err)
		return nil, false
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, false
	}

	var statusz agentd.StatuszResponse
	// 1 MB cap — same bound as GetAuthoritativeActiveSessions (a
	// many-session statusz body exceeds the old 16 KB cap).
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&statusz); err != nil {
		h.logger.Debug("busy snapshot: failed to decode statusz",
			"workspaceID", workspaceID, "error", err)
		return nil, false
	}

	// #1848 r0 finding 4: a 200 whose session listing FAILED is not an
	// authoritative empty set — agentd swallows ListSessions errors and
	// caches the empty slice (session_tracker cachedState). The
	// sessions_ok signal carries the verdict; absent (older pods)
	// reads ok — never worse than the pre-signal behavior.
	if statusz.SessionsOK != nil && !*statusz.SessionsOK {
		h.logger.Debug("busy snapshot: statusz session list not authoritative",
			"workspaceID", workspaceID)
		return nil, false
	}

	rows := make([]statuszSessionRow, 0, len(statusz.Sessions))
	for _, sess := range statusz.Sessions {
		rows = append(rows, statuszSessionRow{ID: sess.ID, Status: sess.Status})
	}
	return rows, true
}

// busyFlightsInFlight coalesces concurrent ON-DEMAND busy-snapshot
// flights per workspace (#1848 r0 robustness, rescoped r2 finding 2):
// a second POST while one POST-triggered flight is running is a no-op
// — that flight's markers are still in flight and will answer the
// second caller on the shared user stream. The CONNECT path is
// deliberately EXEMPT: snapshotUserWorkspaces runs it per subscriber
// connect, a mid-flight joiner has no backlog (replay needs
// Last-Event-ID), and coalescing there would leave the new subscriber
// with no authoritative seed — the class-1/class-2 window this flight
// exists to close.
var busyFlightsInFlight sync.Map // workspaceID → struct{}

// presenceFlightVerdict is the re-sourced flight's authority answer
// (design 0073 lane 4b — issue #2151 Option 5's read leg, phase-1
// audit finding D5): the statusz compose (k8s GET + password fetch +
// pod HTTP into agentd's 3-way render — the 15s-TTL cachedState cache
// over tracker latches, the idle-biased ListSessions join, the
// stale-grace floors) is REPLACED by one indexed session_presence
// read. The verdict names the failure direction:
//
//   - rows: the channel beats fresh — the rows ARE the answer.
//   - unknown: the channel row is STALE (agentd stopped beating — the
//     §8.1 signal). Honest unknown: the flight reports ok=false
//     ("keep your state"), NEVER rows — a dead agentd must not
//     stale-true the indicator off decayed rows, and must not
//     false-idle it either.
//   - fallback: the store read failed (postgres down — the §3.6
//     no-regression rule: flights fall back to today's statusz path,
//     loudly) or the workspace never published (no channel row — the
//     feature-off shape, honest by data: a pod that predates the flip
//     serves today's path verbatim).
type presenceFlightVerdict int

const (
	presenceFlightRows presenceFlightVerdict = iota
	presenceFlightUnknown
	presenceFlightFallback
)

// presenceBusy maps a presence state onto the busy-snapshot row's
// answer — the lane-6 ruling applied at the flight (issue #2151: ONE
// busy vocabulary): only idle (and dead, the terminal settle) declares
// the turn ended. mid_turn and suspended_ask are live turns (suspended
// wins over mid_turn in the state machine — the ask suspends a LIVE
// turn). unknown is the boot-window hold: the row is a measurement
// gap, never a verdict, and the flight must not answer idle for it —
// it rides as a busy-HOLD row (derived_busy=true, status "unknown") so
// the commit's removal path cannot clear a latched badge on it; the
// hold converges when re-derivation completes and the watcher emits
// the true state.
func presenceBusy(state string) (status string, busy bool) {
	switch state {
	case board.PresenceStateMidTurn:
		return board.PresenceStateMidTurn, true
	case board.PresenceStateSuspendedAsk:
		return board.PresenceStateSuspendedAsk, true
	case board.PresenceStateUnknown:
		return board.PresenceStateUnknown, true
	case board.PresenceStateIdle:
		return board.PresenceStateIdle, false
	case board.PresenceStateDead:
		return board.PresenceStateDead, false
	default:
		// wire drift: not busy evidence, not idle evidence either —
		// the conservative hold (the lane-6 unknown-value posture).
		return board.PresenceStateUnknown, true
	}
}

// fetchPresenceFlight reads the workspace's session truth from
// session_presence — ONE indexed read (rows + channel + phrase join;
// the ≤5s k8s+HTTP budget collapses to milliseconds). The v3 flag OFF
// never reaches here (emitSessionStatusSnapshot consults statusz
// verbatim — the parity pin).
func (h *ProxyHandler) fetchPresenceFlight(ctx context.Context, workspaceID string) ([]busySnapshotRow, presenceFlightVerdict) {
	if h.presence == nil {
		return nil, presenceFlightFallback
	}
	snap, err := h.presence.Snapshot(ctx, workspaceID,
		board.PresenceFreshnessDefault, board.PresenceChannelStaleAfterDef,
		board.ChannelDownEscalationDefault, time.Now())
	if err != nil {
		// postgres down: the fallback must be VISIBLE, never silent
		// (the failure-mode matrix row) — and the statusz leg below
		// still owns the answer.
		if h.logger != nil {
			h.logger.Warn("busy snapshot: presence read failed — falling back to the statusz compose",
				"workspaceID", workspaceID, "error", err.Error())
		}
		return nil, presenceFlightFallback
	}
	if snap.Channel.LastBeatAt.IsZero() {
		// No channel row: the pod never published (pre-flip pod or
		// kill-switch) — the feature-off shape is honest BY DATA. The
		// flight serves today's statusz path verbatim for it.
		return nil, presenceFlightFallback
	}
	if snap.Channel.Stale {
		// agentd down (≥ ~2 missed beats): the honest unknown — the
		// D10 marker owns it (ok=false, keep your state). Never rows:
		// a decaying row is a measurement gap, and stale-true is the
		// exact failure the channel bound exists to refuse.
		if h.logger != nil {
			h.logger.Debug("busy snapshot: presence channel stale — the unknown hold (ok=false)",
				"workspaceID", workspaceID, "lastBeatAt", snap.Channel.LastBeatAt.Format(time.RFC3339))
		}
		return nil, presenceFlightUnknown
	}
	rows := make([]busySnapshotRow, 0, len(snap.Rows))
	for _, r := range snap.Rows {
		status, busy := presenceBusy(r.EffectiveState)
		row := busySnapshotRow{
			Status:      status,
			DerivedBusy: busy,
		}
		// The phrase join IS the id-resolution seam (issue #2151:
		// "phrase join via session_index"); a row it cannot resolve
		// (index row absent or deleted) is the DEGRADE shape — the
		// harness id on the wire, flagged deprecated, the #1848
		// degraded-row discipline at the frontend. NO Register/mint
		// here: the flight is a read surface over rows the publisher
		// already owns; minting index rows for a session the index
		// never listed (or already deleted) is the phantom-row class
		// the #1817 piece-3 no-mint ruling closed.
		if r.Phrase != "" {
			row.SessionID = r.Phrase
			row.InternalSessionID = r.SessionID
		} else {
			row.SessionID = r.SessionID
			row.SessionIDDeprecated = true
		}
		rows = append(rows, row)
	}
	return rows, presenceFlightRows
}

// emitSessionStatusSnapshot runs one busy-snapshot flight for the
// workspace on the user stream — the D9/D10 template from
// emitPendingInputRequests (proxy_input.go): announce the flight, fetch
// the authority, publish the rows, and close the flight with
// snapshot_ok unconditionally (a failed fetch is a non-authoritative
// marker; clients keep their state).
//
// The cursor (the broker's last event id, read BEFORE the authority
// fetch) orders the snapshot against concurrent session.status deltas:
// a delta published after the cursor read has id > cursor and reflects
// state at least as fresh as the fetch, so the client lets it survive
// the commit (#1821 piece 3).
func (h *ProxyHandler) emitSessionStatusSnapshot(ctx context.Context, workspaceID string) {
	ok := false

	flightID := fmt.Sprintf("%s-%d", workspaceID, time.Now().UnixNano())

	defer func() {
		if h.userBroker == nil {
			return
		}
		if userID := h.userBroker.WorkspaceOwner(workspaceID); userID != "" {
			h.userBroker.PublishToUser(userID, apitypes.WorkspaceSSEEvent{
				Type:        "session.status.snapshot_complete",
				WorkspaceID: workspaceID,
				SnapshotOK:  &ok,
				SnapshotID:  flightID,
			})
		}
	}()

	if h.userBroker == nil {
		return
	}
	userID := h.userBroker.WorkspaceOwner(workspaceID)
	if userID == "" {
		return
	}

	// Read the cursor before consulting the authority: any delta
	// published from here on carries id > cursor and outranks the
	// snapshot at commit time (the client keeps entries confirmed by a
	// newer delta; the snapshot governs only what it supersedes).
	cursor := h.userBroker.LastEventID(userID)

	h.userBroker.PublishToUser(userID, apitypes.WorkspaceSSEEvent{
		Type:        "session.status.snapshot_begin",
		WorkspaceID: workspaceID,
		SnapshotID:  flightID,
	})

	flightCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	// Design 0073 lane 4b (issue #2151 Option 5): the flight's
	// authority is session_presence — one indexed SQL read — behind
	// the v3 flip. v3-off (flag off, or the store unwired): today's
	// statusz path VERBATIM (the parity pin — the 3-way compose, the
	// Register row loop, everything byte-for-byte). v3-on fallback
	// shapes (postgres down, never-published pod): also today's path —
	// the §3.6 no-regression rule. v3-on unknown (agentd down, channel
	// stale): ok=false, the D10 hold.
	var rows []busySnapshotRow
	fetched := false
	if h.ladderV3.Load() && h.presence != nil {
		pRows, verdict := h.fetchPresenceFlight(flightCtx, workspaceID)
		switch verdict {
		case presenceFlightRows:
			rows, fetched = pRows, true
		case presenceFlightUnknown:
			// fetched stays false — the deferred snapshot_complete
			// carries ok=false ("keep your state").
		case presenceFlightFallback:
			rawRows, statuszOK := h.fetchStatuszSessions(flightCtx, workspaceID)
			fetched = statuszOK
			if statuszOK {
				rows = h.statuszSnapshotRows(flightCtx, workspaceID, rawRows)
			}
		}
	} else {
		rawRows, statuszOK := h.fetchStatuszSessions(flightCtx, workspaceID)
		fetched = statuszOK
		if statuszOK {
			rows = h.statuszSnapshotRows(flightCtx, workspaceID, rawRows)
		}
	}
	ok = fetched
	if !fetched {
		return
	}

	h.userBroker.PublishToUser(userID, apitypes.WorkspaceSSEEvent{
		Type:        "session.status.snapshot",
		WorkspaceID: workspaceID,
		SnapshotID:  flightID,
		Data: busySnapshotPayload{
			Cursor:   cursor,
			Sessions: rows,
		},
	})
}

// statuszSnapshotRows is today's row construction (the statusz leg —
// v3-off parity AND the v3-on fallback): translate every statusz row
// onto the phrase key through the Register seam (the emission-surface
// discipline, unchanged).
func (h *ProxyHandler) statuszSnapshotRows(flightCtx context.Context, workspaceID string, rawRows []statuszSessionRow) []busySnapshotRow {
	rows := make([]busySnapshotRow, 0, len(rawRows))
	for _, raw := range rawRows {
		row := busySnapshotRow{
			SessionID:   raw.ID,
			Status:      raw.Status,
			DerivedBusy: raw.Status != "idle",
		}
		// The #1821 piece-1 ID discipline on the statusz surface: key
		// EVERY row — busy and idle alike — by the phrase, harness id
		// additive. Observe is the emission-surface seam (update-only,
		// ID1: it never mints a row — an unknown id is queued for the
		// adopter and the row degrades flagged; LRU-cached after first
		// sight). #1848 r3 finding 3: idle rows
		// must join the same id space too — the client keys its
		// per-session ordering and removal-decisions on the phrase, and
		// a harness-keyed idle row neither advances the phrase-keyed
		// watermark nor matches the phrase-keyed latched entry. The
		// cold-replica budget worry (Observe's DB read on LRU miss)
		// is bounded by the flight's 2s-per-observe timeout and the
		// per-workspace session scale; rows that DO time out degrade
		// flagged, exactly as before.
		regCtx, regCancel := context.WithTimeout(flightCtx, 2*time.Second)
		phrase := ""
		if h.sessionIndex != nil {
			phrase = h.sessionIndex.Observe(regCtx, workspaceID, raw.ID)
		}
		regCancel()
		if phrase != "" && phrase != raw.ID {
			row.SessionID = phrase
			row.InternalSessionID = raw.ID
		} else {
			row.SessionIDDeprecated = true
		}
		rows = append(rows, row)
	}
	return rows
}

// triggerBusySnapshotFlight runs one coalesced, detached
// busy-snapshot flight for the workspace — the seam every SERVER-side
// resync cue shares (#1884: the pod→api usage stream's reconnect; the
// POST surface below). Coalescing: one flight per workspace while one
// is running — later cues ride the in-flight markers on the shared
// user stream. Detached: callers are consumer goroutines (the usage
// stream's fold) and HTTP handlers alike; neither may stall on the
// ≤5s authority fetch.
func (h *ProxyHandler) triggerBusySnapshotFlight(workspaceID string) {
	if _, loaded := busyFlightsInFlight.LoadOrStore(workspaceID, struct{}{}); loaded {
		return
	}
	go func() {
		defer busyFlightsInFlight.Delete(workspaceID)
		h.emitSessionStatusSnapshot(context.Background(), workspaceID)
	}()
}

// RequestSessionStatusSnapshot triggers a busy-snapshot flight for the
// workspace — the RequestInputSnapshot pattern (proxy_input.go): the
// request returns 202 immediately and the flight's events reach the
// caller on the user-event stream. #1821 piece 4: this is the frontend
// lease's authoritative recheck surface — a client whose busy lease
// expired (no confirming delta for L) re-requests the snapshot instead
// of guessing, and the D10 marker decides keep-vs-clear.
func (h *ProxyHandler) RequestSessionStatusSnapshot(c *gin.Context) {
	workspaceID := c.Param("id")
	if workspaceID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "workspace ID required"})
		return
	}
	// Detached context: the flight (≤5s) must outlive this request,
	// which returns immediately. The flight's events reach the caller
	// via the user-event stream, not this response. The coalescing
	// guard lives in the trigger (as it did here before), not in the
	// emitter — the connect path must always emit its own
	// per-subscriber flight.
	h.triggerBusySnapshotFlight(workspaceID)
	c.Status(http.StatusAccepted)
}

// requestSessionStatusSnapshotSync drives the on-demand trigger
// synchronously (the POST handler's coalescing guard, minus the HTTP
// ceremony) — the seam the coalescing and orphan-subscriber tests use.
// Test-only caller; unexported so it cannot ride the production surface.
func (h *ProxyHandler) requestSessionStatusSnapshotSync(workspaceID string) {
	if _, loaded := busyFlightsInFlight.LoadOrStore(workspaceID, struct{}{}); !loaded {
		defer busyFlightsInFlight.Delete(workspaceID)
		h.emitSessionStatusSnapshot(context.Background(), workspaceID)
	}
}
