// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_liveness.go — the seamless lease's opencode adapter (design
// reports/specs/seamless-lease-design.md; owner rulings 2026-10-27/28):
// the production AssigneeLivenessSource + NudgeSender at the app
// integration point, read-only over sessionstate.
//
// POST-0073 LANE 3 (design §2/§11 lane 3, "sensor demotions"): the
// hub is the ADVISORY-ONLY residue of the three-exhaust-legs source.
// The engine (pkg/board) stays harness-agnostic — it asks its poor
// questions per assignee — but the production answers shrank to the
// ABSOLUTE facts only:
//
//   - Observed / Exists: the session_index membership read (row
//     present? deleted_at set?) — absolute state, not a delta; this is
//     the dead-evidence leg the v3 graph keeps verbatim (§4's
//     dead-evidence reclaim row) and the honest no-evidence floor for
//     unindexed sessions.
//   - Busy: the usagestream gate's derived-busy truth — the busy BELT
//     input during the soak (the demoted 2026-10-29 busy-gate: the
//     R4-shaped, loudly-marked, cap-bounded deferral; the post-soak
//     owner review in lane 4 removes it and the map goes badge+#2047
//     only). Outside the belt this leg feeds the busy badge and the
//     #2047 quiet context — advisory surfaces, never a renewal.
//
// DELETED by this lane (§4's deletion rows — absolute presence
// replaces deltas, and process-local state is deleted, not
// suppressed):
//
//   - the same-source observation CURSORS and the first-observation
//     baselines (#2100-R2): MovedSinceLastSweep is never answered by
//     the production source again — the movement delta class (the
//     #2132 renewal arm) is structurally gone;
//   - the NUDGE SEND-MARKS (`hub.nudges`, markNudge) and with them the
//     ordinal answer (EventsAfterNudge / NudgeMarkKnown): the ordinal
//     question is the v3 store-native anchor (tasks.nudge_reaction_
//     seq, migration 000063) — every replica and every restart answers
//     it from the store, and the v2 silence verdict is re-keyed to the
//     heartbeat floor (reconciler.go decideVictimV2);
//   - the REBASELINE machinery (#2100-B): there is no baseline to
//     re-base — the #2128 masking class died with movement-renewal,
//     and the applyRenewTx fresh-due-mark WHERE-guard stays as the
//     belt (§4's demote-to-belt row);
//   - the reaction-class stamp index (framesTool) and the opaque-class
//     index (framesOpaque): both had the deltas as their only readers.
//
// What SURVIVES is the advisory duty (§2): the WORKER-activity
// wall-clock index (framesWorkerAt) — the #2047 QuietFor clock and the
// busy-badge distrust guard — and the busyFn leg above. The
// AssigneeLivenessSource seam itself is unchanged: fake sources may
// still answer the delta/ordinal fields (the interface contract), and
// the engine's seam arms stay for them — the PRODUCTION source simply
// never does (the fake-source pins are the seam's regression suite;
// the production posture is pinned here).
//
// Honesty mapping (liveness.go's contract, unchanged):
//
//   - row present, deleted_at NULL    → Observed, Exists
//   - row present, deleted_at NOT NULL → Observed, dead-evidence (the
//     soft delete is a deliberate write — provably gone)
//   - row absent                       → Observed=false (the index is
//     event-fed and can lag; an unindexed session is NO-evidence,
//     never death — the engine falls to the honest wall-clock path)
//   - query failure                    → all refs no-evidence + a loud
//     warn (per-sweep degradation IS the Nil contract; a cheap batched
//     SELECT needs no circuit-breaker to converge next sweep)

import (
	"context"
	"errors"
	"expvar"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/lenaxia/llmsafespaces/pkg/board"
	"github.com/lenaxia/llmsafespaces/pkg/eventbus"
	"github.com/lenaxia/llmsafespaces/pkg/session/agentmessage"
	"github.com/lenaxia/llmsafespaces/pkg/shortid"
)

// boardObserveBudget bounds one ObserveAssignees call (the seam's ~2s
// hygiene: the reconciler sweeps on a cadence and stalling here stalls
// reclaims globally).
const boardObserveBudget = 2 * time.Second

// boardLivenessDegraded counts ObserveAssignees calls that degraded to
// no-evidence (the design's loud-gauge requirement: a fleet-wide
// regression to wall-clock semantics must be VISIBLE — expvar, exported
// on /debug/vars as board_liveness_degraded).
var boardLivenessDegraded expvar.Int

func init() { expvar.Publish("board_liveness_degraded", &boardLivenessDegraded) }

// boardLivenessMaxEntries caps the wall-clock worker index (small
// entries, but never-growing over process lifetime); over the cap the
// entries not touched by the current sweep are pruned oldest-first.
const boardLivenessMaxEntries = 8192

// boardLivenessHub is the shared state of the adapter's two surviving
// surfaces: the worker-activity wall-clock index (fed by the
// usagestream observer — the #2047 QuietFor clock and the busy-badge
// distrust guard) and the derived-busy leg (the belt/badge input). One
// hub per process; the Service and the Reconciler MUST share it so
// every busy/badge read agrees with every other.
type boardLivenessHub struct {
	pool *pgxpool.Pool

	mu sync.Mutex
	// framesWorkerAt is the WORKER-class wall-clock index (#2047): the
	// time of each key's last worker-activity frame (message/part
	// activity — workerActivityStampsEvidence's allowlist), stamped
	// under the RAW harness id AND the wire phrase alike (#1817: frames
	// carry the phrase on emission, the raw id internally). Post-lane-3
	// this is the hub's ONLY index: the ordinal stamps (the movement
	// and reaction classes over the global counter) died with the
	// cursors and nudge marks — their only readers were the delta
	// comparisons and the ordinal answer, both deleted (§4). QuietFor
	// answers "how long silent" from here; the busy leg's distrust
	// guard (busy-with-no-worker-frame-ever is an answer about a
	// session this replica never observed) reads its membership.
	framesWorkerAt map[string]time.Time

	// busyFn is the derived-busy leg (the 2026-10-29 busy-gate): the
	// usagestream consumer's consult-maintained #1574 truth, read per
	// sweep for the belt and per poll for the badge. nil (unwired) is
	// INERT — Busy stays false and the ladder runs today's semantics.
	// Read under mu (set once at wiring, before the first sweep).
	busyFn boardBusySource

	// livePhases / liveActive are the live-vs-restored truth legs
	// (board_live_source.go — the 2026-12-16 dead-session-claim-holder
	// leg): the watcher's phase cache (Suspending/Suspended ⇒ the
	// restored class) and the wsstate ACTIVE set (live evidence).
	// nil (unwired) is honest absence — suspends nothing, attests
	// nothing live. Read under mu (set once at wiring, before the
	// first read).
	livePhases boardWorkspacePhases
	liveActive boardActiveSessions
}

// boardBusySource answers "is this session mid-turn (derived busy)?" —
// the consumer's gate map; ok=false is unknown (no gate, no answer),
// never busy.
type boardBusySource func(workspaceID, harnessSessionID string) (busy, ok bool)

// SetBusySource wires the derived-busy leg (app.go, once, before the
// first sweep; late-bound like the frame observer so construction order
// stays free).
func (h *boardLivenessHub) SetBusySource(fn boardBusySource) {
	h.mu.Lock()
	h.busyFn = fn
	h.mu.Unlock()
}

func newBoardLivenessHub(pool *pgxpool.Pool) *boardLivenessHub {
	return &boardLivenessHub{
		pool:           pool,
		framesWorkerAt: map[string]time.Time{},
	}
}

// workerActivityStampsEvidence is the #2040 movement allowlist — the
// single definition of "worker activity" on this surface: message and
// part activity are what a productive worker emits. Everything else
// (session-status settles, reseed publications, lease-state
// transitions, input materializations, errors, and any unknown future
// type) stamps nothing post-lane-3 — the opaque ordinal class died
// with the movement delta (its only readers), and QuietFor's clock is
// worker-activity-only by its own definition (#2047: "how long has
// this worker been silent", never "how long since a settle").
func workerActivityStampsEvidence(evt *abiv1.Event) bool {
	switch evt.GetType() {
	case abiv1.EventType_EVENT_TYPE_MESSAGE_START,
		abiv1.EventType_EVENT_TYPE_MESSAGE_END,
		abiv1.EventType_EVENT_TYPE_PART_START,
		abiv1.EventType_EVENT_TYPE_PART_DELTA,
		abiv1.EventType_EVENT_TYPE_PART_END:
		return true
	default:
		return false
	}
}

// ObserveFrame is the usagestream OnFrame observer: one wall-clock
// stamp per applied WORKER-activity frame, under both identity keys
// the frame carries. Cheap by contract (a map write under one mutex);
// it must never block or panic the fold goroutine.
func (h *boardLivenessHub) ObserveFrame(_ string, evt *abiv1.Event) {
	if evt == nil || !workerActivityStampsEvidence(evt) {
		return
	}
	h.mu.Lock()
	now := time.Now()
	for _, key := range [...]string{evt.GetInternalSessionId(), evt.GetSessionId()} {
		if key != "" {
			h.framesWorkerAt[key] = now
		}
	}
	h.mu.Unlock()
}

// pruneLocked evicts, over boardLivenessMaxEntries, the oldest
// worker-index entries — the hub's map is process-local and otherwise
// unbounded. Caller holds h.mu.
func (h *boardLivenessHub) pruneLocked() {
	if len(h.framesWorkerAt) <= boardLivenessMaxEntries {
		return
	}
	type kv struct {
		k string
		v time.Time
	}
	entries := make([]kv, 0, len(h.framesWorkerAt))
	for k, v := range h.framesWorkerAt {
		entries = append(entries, kv{k, v})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].v.Before(entries[j].v) })
	for _, e := range entries[:len(entries)/4] {
		delete(h.framesWorkerAt, e.k)
	}
}

// sessionIndexRow is one resolved assignee's durable evidence.
type sessionIndexRow struct {
	ref         string // the engine's ref (as passed)
	rawID       string // session_index.session_id
	phrase      string // session_index.short_id ("" when unset)
	workspaceID string // session_index.workspace_id (the busy leg's gate scope)
	deleted     bool
	present     bool
}

// resolveRefs batch-resolves the sweep's refs against session_index.
// RAW refs (the spawner's ses_-form mint) resolve by session_id — a
// session id is a globally unique platform key (the boardTurnEvidence
// assumption); PHRASE-form refs resolve by short_id, where a
// cross-workspace phrase collision merges at most two sessions'
// evidence (bounded: the answer feeds a boolean; the wrong direction is
// a wasted nudge, never a wrong reclaim of a provably-moving worker).
func (h *boardLivenessHub) resolveRefs(ctx context.Context, refs []board.AssigneeRef) ([]sessionIndexRow, error) {
	if h == nil || h.pool == nil {
		return nil, errors.New("board: liveness hub has no pool")
	}
	var raw, phrases []string
	for _, r := range refs {
		if shortid.IsShortIDForm(r.SessionID) {
			phrases = append(phrases, shortid.Normalize(r.SessionID))
		} else {
			raw = append(raw, r.SessionID)
		}
	}
	byRaw := map[string]sessionIndexRow{}
	byPhrase := map[string]sessionIndexRow{}
	scan := func(rows pgx.Rows, refKey func(sessionIndexRow) string, into map[string]sessionIndexRow) error {
		defer rows.Close()
		for rows.Next() {
			var r sessionIndexRow
			var deleted *time.Time
			if err := rows.Scan(&r.rawID, &r.workspaceID, &r.phrase, &deleted); err != nil {
				return err
			}
			r.present = true
			r.deleted = deleted != nil
			into[refKey(r)] = r
		}
		return rows.Err()
	}
	if len(raw) > 0 {
		rows, err := h.pool.Query(ctx,
			`SELECT session_id, workspace_id, coalesce(short_id,''), deleted_at
			 FROM session_index WHERE session_id = ANY($1)`, raw)
		if err != nil {
			return nil, err
		}
		if err := scan(rows, func(r sessionIndexRow) string { return r.rawID }, byRaw); err != nil {
			return nil, err
		}
	}
	if len(phrases) > 0 {
		rows, err := h.pool.Query(ctx,
			`SELECT session_id, workspace_id, coalesce(short_id,''), deleted_at
			 FROM session_index WHERE lower(short_id) = ANY($1)`, phrases)
		if err != nil {
			return nil, err
		}
		if err := scan(rows, func(r sessionIndexRow) string { return r.phrase }, byPhrase); err != nil {
			return nil, err
		}
	}
	out := make([]sessionIndexRow, 0, len(refs))
	for _, ref := range refs {
		row, ok := byRaw[ref.SessionID]
		if !ok && shortid.IsShortIDForm(ref.SessionID) {
			row, ok = byPhrase[shortid.Normalize(ref.SessionID)]
		}
		if !ok {
			out = append(out, sessionIndexRow{ref: ref.SessionID})
			continue
		}
		row.ref = ref.SessionID
		out = append(out, row)
	}
	return out, nil
}

// ObserveAssignees implements board.AssigneeLivenessSource: one batched
// session_index read composed into the ABSOLUTE facts per ref —
// Observed/Exists (membership + dead-evidence) and Busy (the demoted
// 2026-10-29 busy-gate, the soak belt's input; the badge's otherwise).
// The DELTA facts (MovedSinceLastSweep, MovedOpaque) and the ORDINAL
// facts (EventsAfterNudge, NudgeMarkKnown) are NEVER answered by this
// production source — 0073 lane 3's demotion (§2/§4): no advisory
// sensor may move lease_expires_at, arm a sentinel, or defer a wedge
// alone, so the source stopped producing renewal-shaped answers
// entirely (the movement-delta class — the #2132 renewal arm — and
// the process-local ordinal marks are deleted, not suppressed; the
// seam fields stay for sources that answer them honestly, and the
// engine's seam arms are pinned by the fake-source suite). Failure of
// the DB leg answers EVERY ref no-evidence (never death) and logs
// loud — the per-sweep degradation is exactly the Nil contract, and
// the next sweep retries one cheap query (no circuit-breaker state to
// strand).
func (h *boardLivenessHub) ObserveAssignees(sweepCtx context.Context, sess board.SessionObservations) board.SessionObservationResults {
	ctx, cancel := context.WithTimeout(sweepCtx, boardObserveBudget)
	defer cancel()
	// The degraded-sweep gauge (the design's "loud" requirement): an
	// expvar counter, exported on /debug/vars — a silently dead source
	// regresses the fleet to wall-clock semantics; this makes the
	// regression observable.
	boardLivenessDegraded.Add(0) // publish the var on first use

	out := make(board.SessionObservationResults, len(sess.Refs))
	if len(sess.Refs) == 0 {
		return out
	}
	rows, err := h.resolveRefs(ctx, sess.Refs)
	if err != nil {
		boardLivenessDegraded.Add(1)
		slog.WarnContext(ctx, "board: assignee liveness degraded this sweep (no-evidence; wall-clock semantics)",
			"refs", len(sess.Refs), "err", err.Error(), "degraded_total", boardLivenessDegraded.String())
		for _, ref := range sess.Refs {
			// #2420 class 2: the failure is TYPED, not silent — a
			// transport fault is a Degraded answer, never an honest
			// unknown-session absence. Pre-fix this arm answered
			// plain no-evidence, so the engine's ladder read the
			// fault as evidence-absence and routed healthy mid-turn
			// workers to the quiet arms (the nudge-a-mid-turn-worker
			// shape, #2043/#2128's transport plane); the typed
			// Degraded fact routes the victim to the consult_degraded
			// defer posture engine-side instead.
			out[ref.SessionID] = board.AssigneeObservation{Observed: false, Degraded: true}
		}
		return out
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked()
	for _, row := range rows {
		ref := row.ref
		if !row.present {
			// Unindexed: no-evidence (the index lags; absence is not
			// death).
			out[ref] = board.AssigneeObservation{Observed: false}
			continue
		}
		obs := board.AssigneeObservation{Observed: true, Exists: !row.deleted}
		// The busy leg (the demoted 2026-10-29 busy-gate — the BELT
		// input during the soak, the badge's truth otherwise): the
		// consumer's derived-busy truth says the turn is still RUNNING.
		// Honored only when this process has SEEN a worker frame for
		// the session (framesWorkerAt membership): the event that flips
		// a session busy (a PART_START consult) is worker activity, so
		// busy-with-no-frame-ever is an answer about a session this
		// replica never observed — distrust it (the safe direction is
		// today's semantics, never a wrong verdict). The belt's own
		// bounds (the busy cap, the published-row veto, the loud
		// busy_belt audit) are engine-side; this leg only answers.
		if !row.deleted && h.busyFn != nil {
			if _, seen := h.framesWorkerAt[row.rawID]; seen {
				if busy, known := h.busyFn(row.workspaceID, row.rawID); known && busy {
					obs.Busy = true
				}
			} else if _, seenPhrase := h.framesWorkerAt[row.phrase]; seenPhrase {
				if busy, known := h.busyFn(row.workspaceID, row.rawID); known && busy {
					obs.Busy = true
				}
			}
		}
		out[ref] = obs
	}
	return out
}

// leaseNudgeSentinel is the writer-specific payload the envelope
// carries after its known keys (mode rides the envelope's own mode key,
// the nudge id its eventId; parsers that don't know these keys read the
// message as plain text — exactly the prose fallback the design wants
// for grammar-ignorant workers).
type leaseNudgeSentinel struct {
	TaskID  string `json:"taskId"`
	NudgeID string `json:"nudgeId"`
	Expects string `json:"expects"`
}

// agentMessageSentinelLine renders the lsp:agent-message-v2 envelope
// line for env carrying payload after the known keys — THE one API-side
// sentinel composer (#2046: single-owned message format; leaseNudgeText,
// the directive texts and composeBoardWake are its callers), a thin
// wrapper over agentmessage.SentinelLine (tsk-outland-yoke-covers: the
// origin is structured and REQUIRED). Byte shape: prefix + one-line JSON
// + suffix + newline. On an impossible failure (an unregistered origin,
// an unencodable payload — the callers pass constants and plain structs)
// the line degrades to empty: the prose stays deliverable, parsers see
// plain text — the format's documented fallback — and the failure logs.
//
//lsp:prompt-composer
func agentMessageSentinelLine(env agentmessage.Envelope, payload any) string {
	env.Extra = payload
	line, err := agentmessage.SentinelLine(env)
	if err != nil {
		slog.Error("board: agent-message envelope compose failed (prose delivered without it)",
			"origin", env.Origin, "component", env.Component, "err", err.Error())
		return ""
	}
	return line
}

// leaseNudgeText composes the sentinel message: the v1 marker line
// carrying the ordinal anchor, then the surgical prose — the FULL
// nudge contract (item 6 amendment, owner ruling 2026-10-28: respond
// via board_heartbeat FIRST, then continue / advance / declare
// failure; NEVER a restart).
//
//lsp:prompt-composer
func leaseNudgeText(shortID string, p board.NudgePayload) string {
	text := agentMessageSentinelLine(agentmessage.Envelope{
		Origin:    agentmessage.OriginBoardNudge,
		Component: componentLeaseNudge,
		EventID:   p.NudgeID,
		Mode:      leaseNudgeMode,
	}, leaseNudgeSentinel{
		TaskID:  shortID,
		NudgeID: p.NudgeID,
		Expects: "respond|advance|fail",
	})
	var b strings.Builder
	b.WriteString(text)
	if p.Reason == board.NudgeReasonQuietWake {
		// The quiet-threshold wake (the 2026-12-16 starvation leg): a
		// turn-idle holder between turns — the wake IS the continue
		// instruction (the session's own transcript carries its
		// context; there is no restart, no re-claim, no heartbeat
		// choreography to satisfy first — an idle session receives
		// this message as its next turn's opening).
		fmt.Fprintf(&b, "BOARD QUIET WAKE: your claim on task %s has gone quiet — your last turn ended and the claim is still yours. "+
			"CONTINUE: resume your task now (your own transcript carries your context — assess your current state, never restart). "+
			"If there is more work, keep working; if the work is done, move the stage (board_move_stage with your claimToken); "+
			"if you cannot complete it, declare it failed with a reason; if you are waiting on an external event or a user decision, say so (board_wait) "+
			"so the board parks the row instead of waking it again.", shortID)
		return b.String()
	}
	fmt.Fprintf(&b, "BOARD LEASE NUDGE: your claim on task %s has gone quiet. "+
		"First RESPOND (call board_heartbeat once, with your claimToken) to confirm you are active — "+
		"respond before running any long command so the wedge clock clears. "+
		"Then: continue working if there is more work to do; otherwise move your task to its next stage "+
		"(board_move_stage with your claimToken), or declare it failed with a reason if you cannot complete it. "+
		"Do NOT restart — assess your current state.", shortID)
	return b.String()
}

// The lease nudge's envelope constants: the v1-era mode value (kept —
// worker-side parsers key on it) and the component naming the writer.
const (
	leaseNudgeMode      = "lease-nudge"
	componentLeaseNudge = "api.board_liveness.lease_nudge"
)

// newBoardNudger builds the production NudgeSender: resolve the task's
// scope, then deliver — over the WORKSPACE EVENT BUS first when armed
// (design 0072 S4 §9.3: agentd's lease consumer group is the delivery
// leg; a failed or unarmed bus falls back to the V1 route verbatim),
// and over the V1 route with the bounce seam's fast-fail window so a
// DEAD session's 4xx returns synchronously (the engine falls to the
// wall-clock arm this sweep instead of waiting out a nudge no one will
// ever see). Post-0073-lane-3 there is NO process-local send-mark: the
// ordinal anchor is the STORE-NATIVE stamp (stampLadderNudgeTx reads
// the assignee's presence reaction_seq in the stamp's own short
// transaction — before the slot write, long before delivery; the
// markNudge doctrine survives at the store, where every replica and
// every restart can answer it).
func newBoardNudger(scope boardScopeResolver, sender boardV1Sender, bus *boardLeaseEventbus, restore *boardWakeRestorer) board.NudgeSender {
	return func(ctx context.Context, sessionID string, p board.NudgePayload) error {
		userID, workspaceID, err := scope(ctx, p.TaskID)
		if err != nil {
			return fmt.Errorf("board: lease nudge scope: %w", err)
		}
		text := leaseNudgeText(p.TaskShortID, p)
		// The bus leg: publish nudged onto the workspace stream — the
		// consumer group composes and delivers the sentinel (at-least-
		// once; a redelivered sentinel is a benign duplicate, the
		// store-native ordinal anchor latest-only). A publish failure
		// falls back to the v1 direct send BELOW, never a phantom
		// nudge: the engine's undecidable-delivery contract keys on
		// this return.
		if bus != nil {
			if pubErr := bus.publish(ctx, workspaceID, eventbus.LeaseNudgeTopic(p.TaskID),
				eventbus.LeaseNudgePayload(p.TaskID, p.TaskShortID, p.NudgeID, sessionID, p.Reason)); pubErr == nil {
				return nil // in the group's hands
			}
		}
		err = deliverBoardTextV1(ctx, sender, "lease nudge", userID, workspaceID, sessionID, text, boardV1FastFail)
		if err == nil {
			return nil
		}
		// The wake-to-restored contract (board_wake_restore.go): a
		// failed delivery either resumes the target (restore-from-PVC,
		// then deliver) or fails LOUDLY with the remediation — never
		// the bare not-found that stranded the 2026-12-16 claim rows.
		return restore.recoverNudge(ctx, "lease nudge", sender, userID, workspaceID, sessionID, text, err)
	}
}
