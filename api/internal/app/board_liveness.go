// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_liveness.go — the seamless lease's opencode adapter (design
// reports/specs/seamless-lease-design.md; owner rulings 2026-10-27/28):
// the production AssigneeLivenessSource + NudgeSender at the app
// integration point, read-only over sessionstate.
//
// The engine (pkg/board) stays harness-agnostic: it asks four POOR
// questions per assignee — moved? exists? anything after the sentinel?
// busy? — and this file is the only place that knows how opencode
// answers them. Three evidence legs, deliberately composed:
//
//   - The 0069 frame stream (FINE-grained): the usagestream singleton
//     holds one subscription per active pod, and EVERY applied frame —
//     PART_START tool-part events included, which no other leg sees —
//     stamps the in-process activity index. THIS is the leg that makes
//     "a worker mid-command longer than the lease window" observable:
//     a tool-call START is movement evidence the moment it happens, not
//     when the command completes.
//   - session_index (DURABLE): message_count/updated_at deltas survive
//     stream drops and serve cross-replica; message boundaries only.
//   - the usagestream gate's derived-busy truth (2026-10-29 busy-gate):
//     the consult-maintained #1574 answer for "is the turn still
//     running" — mid-tool-call silence is ALIVE, never a wedge.
//
// Both legs are SAME-SOURCE deltas (this process's previous answer) or
// SAME-ROW counters (the index's own message_count then vs now) — no
// cross-process timestamp is ever compared. The ordinal wedge query is
// answered in-frame-order (#2130: by the REACTION class only — a TOOL
// part after the sentinel's send-mark; the stream is seq-ordered and
// live, and a stamp's position in the global counter is the transcript
// position). Turn-start/message-only frames and the message_count
// delta do NOT answer it: a delivered nudge auto-starts the claimant's
// turn, so those events are the platform's and the harness's own echo
// of the sentinel — message-only non-response reaches the quiet arms
// on the first sentinel (probe B: park→wedge 1h50m20s pre-fix; one
// measure window post-fix). The DB count leg keeps its MOVEMENT role
// for rows with no live sentinel, where a delta is honest renewal
// evidence and no sentinel echo exists to poison it.
//
// Honesty mapping (liveness.go's contract):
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
	"encoding/json"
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

// nudgeMarkTTL bounds how long a sentinel's send-mark stays answerable:
// lease windows are 45m; a mark older than 2h can anchor no live episode
// and is evictable state (the hub's maps are process-local and otherwise
// unbounded).
const nudgeMarkTTL = 2 * time.Hour

// boardLivenessMaxEntries caps the frame/cursor maps (small entries, but
// never-growing over process lifetime); over the cap the entries not
// touched by the current sweep are pruned oldest-first.
const boardLivenessMaxEntries = 8192

// boardLivenessHub is the shared state of the two adapter halves: the
// frame-activity index (fed by the usagestream observer), the nudge
// send-marks (fed by the NudgeSender), and the per-ref observation
// cursors (the same-source delta baselines). One hub per process; the
// Service and the Reconciler MUST share it so a nudge sent by either is
// ordinal-anchored for both.
type boardLivenessHub struct {
	pool *pgxpool.Pool

	mu      sync.Mutex
	counter uint64 // monotonic frame stamp; also the send-mark clock
	// frames stamps the last frame-arrival stamp per key (the RAW
	// harness id AND the wire phrase both get stamped — #1817: frames
	// carry the phrase on emission, the raw id internally).
	// Two-class movement index over ONE global counter (a single clock
	// domain for every ordinal comparison). framesWorker holds
	// worker-activity stamps (MESSAGE_*/PART_* — renewal evidence);
	// framesOpaque holds every other class's stamps (management
	// publishes, unknown types) — ZERO renewal authority engine-side
	// (quiet arms arm on the first settle-only evidence; #2042 round-1
	// review), never invisible, never uncounted (#2040 incident:
	// synthesized settles stamped movement for silent sessions).
	framesWorker map[string]uint64
	framesOpaque map[string]uint64
	// framesTool is the #2130 REACTION class: stamps of PART events
	// carrying a TOOL part — the seam-level observable of the worker
	// actually ACTING (board_heartbeat, a board write, any MCP tool
	// call). One clock domain with the movement classes (the same
	// global counter). The ordinal wedge question and the movement
	// delta of an episode row read THIS map only: a delivered nudge
	// auto-starts the claimant's turn, and that turn's own events
	// (message shells, the model's reasoning/text streaming) are the
	// harness answering itself — message-only non-response that must
	// reach the quiet arms on the first sentinel (owner ruling
	// 2026-12-03, probe B on deployed v0.44.20: park→wedge 1h50m20s).
	framesTool map[string]uint64
	// framesWorkerAt is the WORKER-class wall-clock companion
	// (#2047): the ordinal stamps above are sequence numbers over one
	// global counter — they order activity but cannot say how LONG ago
	// it happened. This map stamps the wall time of each key's last
	// worker-activity frame so QuietFor can answer "how long silent"
	// (the worker_silent arm's evidence clock). Written under the same
	// mutex, in the same stroke as framesWorker; pruned in lockstep.
	framesWorkerAt map[string]time.Time
	// nudges holds the send-mark per nudge id: the frame stamp at send.
	nudges map[string]boardNudgeMark
	// cursors holds the previous observation per assignee ref.
	cursors map[string]boardLiveCursor

	// busyFn is the derived-busy leg (the 2026-10-29 busy-gate): the
	// usagestream consumer's consult-maintained #1574 truth, read per
	// sweep for the wedge verdict's candidates. nil (unwired) is INERT
	// — Busy stays false and the ladder runs today's semantics. Read
	// under mu (set once at wiring, before the first sweep).
	busyFn boardBusySource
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

// boardNudgeMark anchors one sentinel's ordinal position.
type boardNudgeMark struct {
	frameStamp uint64
	markedAt   time.Time // eviction clock (nudgeMarkTTL)
}

// boardLiveCursor is the same-source delta baseline for one ref.
type boardLiveCursor struct {
	frameStamp  uint64 // worker-activity stamp at the previous observation
	toolStamp   uint64 // reaction-class (TOOL-part) stamp at the previous observation (#2130)
	opaqueStamp uint64 // opaque-class stamp at the previous observation
	dbCount     int64  // message_count at the previous observation; -1 absent
}

func newBoardLivenessHub(pool *pgxpool.Pool) *boardLivenessHub {
	return &boardLivenessHub{
		pool:           pool,
		framesWorker:   map[string]uint64{},
		framesOpaque:   map[string]uint64{},
		framesTool:     map[string]uint64{},
		framesWorkerAt: map[string]time.Time{},
		nudges:         map[string]boardNudgeMark{},
		cursors:        map[string]boardLiveCursor{},
	}
}

// workerActivityStampsEvidence is the #2040 movement allowlist — the
// single definition of "worker activity" on this surface: message and
// part activity are what a productive worker emits. Everything else
// (session-status settles, reseed publications, lease-state
// transitions, input materializations, errors, and any unknown future
// type) is the opaque class. One clock domain: both classes stamp the
// same global counter; the ordinal wedge comparison reads the worker
// map only (a reaction must be worker activity — a settle after a
// sentinel is not an answer).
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

// reactionStampsEvidence is the #2130 reaction allowlist — the single
// definition of "the worker ANSWERED" on this surface: a PART event
// carrying a TOOL part. A real tool call is the seam-level observable
// of every genuine response the board can name — the nudge contract's
// own first move (board_heartbeat), a board write (board_move_stage /
// verdict / criteria), a reply to another session (send_message), or
// any productive MCP tool. Message shells (MESSAGE_START/END — the
// delivered prompt landing, the assistant message opening) and the
// model's own non-tool streaming (reasoning/text parts) are
// message-only: a delivered nudge auto-starts the claimant's turn, so
// those events are the harness answering itself, not the worker —
// message-only non-response reaches the quiet arms on the first
// sentinel. PART_DELTA frames carry no Part payload (the type rides
// the START/END of the same part), so they stamp nothing here: every
// tool call emits a typed START.
func reactionStampsEvidence(evt *abiv1.Event) bool {
	switch evt.GetType() {
	case abiv1.EventType_EVENT_TYPE_PART_START,
		abiv1.EventType_EVENT_TYPE_PART_DELTA,
		abiv1.EventType_EVENT_TYPE_PART_END:
		return evt.GetPart().GetType() == abiv1.PartType_PART_TYPE_TOOL
	default:
		return false
	}
}

// ObserveFrame is the usagestream OnFrame observer: one stamp per
// applied frame, under both identity keys the frame carries, routed to
// the frame's evidence class. Cheap by contract (a map write under one
// mutex); it must never block or panic the fold goroutine.
func (h *boardLivenessHub) ObserveFrame(_ string, evt *abiv1.Event) {
	if evt == nil {
		return
	}
	h.mu.Lock()
	h.counter++
	stamp := h.counter
	now := time.Now()
	var into map[string]uint64
	worker := workerActivityStampsEvidence(evt)
	if worker {
		into = h.framesWorker
	} else {
		into = h.framesOpaque
	}
	// The reaction class is a refinement of the worker class (a TOOL
	// part is worker activity): the same frame stamps both maps.
	tool := reactionStampsEvidence(evt)
	for _, key := range [...]string{evt.GetInternalSessionId(), evt.GetSessionId()} {
		if key != "" {
			into[key] = stamp
			if worker {
				h.framesWorkerAt[key] = now
			}
			if tool {
				h.framesTool[key] = stamp
			}
		}
	}
	h.mu.Unlock()
}

// pruneLocked evicts expired nudge send-marks (nudgeMarkTTL) and, over
// boardLivenessMaxEntries, prunes the oldest frame/cursor entries — the
// hub's maps are process-local and otherwise unbounded (the review's
// slow-leak finding). Caller holds h.mu.
func (h *boardLivenessHub) pruneLocked() {
	if len(h.nudges) > 0 {
		for id, m := range h.nudges {
			if time.Since(m.markedAt) > nudgeMarkTTL {
				delete(h.nudges, id)
			}
		}
	}
	if len(h.framesWorker) <= boardLivenessMaxEntries && len(h.framesOpaque) <= boardLivenessMaxEntries &&
		len(h.framesTool) <= boardLivenessMaxEntries && len(h.cursors) <= boardLivenessMaxEntries {
		return
	}
	// Over the cap: drop the quarter of each map with the smallest
	// stamps (the least-recently-answered refs). A dropped frame stamp
	// can only cost one gratuitous renewal (the safe direction); a
	// dropped cursor re-baselines on the next observation.
	type kv struct {
		k string
		v uint64
	}
	pruneUint := func(m map[string]uint64) []string {
		if len(m) <= boardLivenessMaxEntries {
			return nil
		}
		entries := make([]kv, 0, len(m))
		for k, v := range m {
			entries = append(entries, kv{k, v})
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].v < entries[j].v })
		var deleted []string
		for _, e := range entries[:len(entries)/4] {
			delete(m, e.k)
			deleted = append(deleted, e.k)
		}
		return deleted
	}
	// Lockstep: an ordinal stamp evicted from the worker index takes
	// its wall-clock companion (#2047) with it — the quiet answer must
	// never outlive its movement evidence, and eviction is the only
	// path that removes one without the other.
	for _, k := range pruneUint(h.framesWorker) {
		delete(h.framesWorkerAt, k)
	}
	pruneUint(h.framesOpaque)
	pruneUint(h.framesTool)
	if len(h.cursors) > boardLivenessMaxEntries {
		entries := make([]kv, 0, len(h.cursors))
		for k, c := range h.cursors {
			entries = append(entries, kv{k, c.frameStamp})
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].v < entries[j].v })
		for _, e := range entries[:len(entries)/4] {
			delete(h.cursors, e.k)
		}
	}
}

// frameStampLocked-ish helpers keep the observe path under one lock
// hold (see ObserveAssignees).

// markNudge records a sentinel's send-mark: the current frame stamp.
// Called BEFORE delivery — a mark that precedes its sentinel can only
// err false-alive. #2130: the session_index message_count snapshot is
// RETIRED from the ordinal question — the platform's own delivery
// lands the sentinel as a user message and bumps that count (and the
// silent turn's assistant message bumps it again), so the count delta
// could never distinguish an answer from the echo; message_count
// remains the MOVEMENT delta's durable leg for rows with no live
// sentinel, where a delta is honest renewal evidence.
func (h *boardLivenessHub) markNudge(nudgeID, ref string) {
	h.mu.Lock()
	h.counter++
	h.nudges[nudgeID] = boardNudgeMark{frameStamp: h.counter, markedAt: time.Now()}
	h.mu.Unlock()
}

// Rebaseline re-bases the observation cursors for the given refs at
// the CURRENT evidence stamps (#2100-B, lease-evidence-core design
// §1.1): the due-mark's masking fix. The parking turn's own frames are
// pre-mark movement, so a due-mark landing before the first sweep is
// erased one sweep later by ladderRenew — the frames it already
// stamped read as movement against a baseline that predates them.
// (#2100-R2 note: the first-observation posture used to baseline the
// frame legs at ZERO — the "busy-worker protection" — and that WAS the
// gratuitous renewal, not a protection; it now baselines every leg at
// its current stamp, so a ref never observed before is already based
// here. What stays uniquely needed is the move of an EXISTING cursor
// to "now".) Calling this AT the due-mark moves the baseline to
// "now": the next observation measures from the mark, and the quiet
// arms — not a gratuitous renewal — own the row.
//
// Idempotent and safe to call repeatedly (it writes the same cursor a
// sweep would). Failure logs loud and is retried by nothing — the next
// due-mark re-runs it; the cost of a missed rebaseline is one window
// (today's behavior).
func (h *boardLivenessHub) Rebaseline(ctx context.Context, refs []string) {
	if h == nil || len(refs) == 0 {
		return
	}
	arefs := make([]board.AssigneeRef, 0, len(refs))
	for _, r := range refs {
		if r != "" {
			arefs = append(arefs, board.AssigneeRef{SessionID: r})
		}
	}
	if len(arefs) == 0 {
		return
	}
	rows, err := h.resolveRefs(ctx, arefs)
	if err != nil {
		// Loud, not silent (#2100's defect class): a missed
		// rebaseline costs one window — the sweep backstop owns the
		// row — but it must be VISIBLE.
		slog.WarnContext(ctx, "board: due-mark rebaseline could not resolve refs (cursor unchanged; one-window cost)",
			"refs", len(arefs), "err", err.Error())
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, row := range rows {
		// The stamps as the sweep itself would read them: per class,
		// whichever identity key moved latest (the observe path's own
		// arithmetic, mirrored so the rebaselined cursor and the next
		// observation agree by construction). The #2130 reaction leg
		// baselines with the others — a due-marked row's next
		// observation measures the reaction class from the mark.
		stamp := h.framesWorker[row.rawID]
		if p := h.framesWorker[row.phrase]; p > stamp {
			stamp = p
		}
		tool := h.framesTool[row.rawID]
		if p := h.framesTool[row.phrase]; p > tool {
			tool = p
		}
		opaque := h.framesOpaque[row.rawID]
		if p := h.framesOpaque[row.phrase]; p > opaque {
			opaque = p
		}
		cur := boardLiveCursor{frameStamp: stamp, toolStamp: tool, opaqueStamp: opaque, dbCount: row.messageCount}
		// Every ref form the cursors key on: the engine's ref as
		// passed AND the resolved raw/phrase keys (cursors key on the
		// ref as passed, board_liveness.go's own note).
		for _, key := range [...]string{row.ref, row.rawID, row.phrase} {
			if key != "" {
				h.cursors[key] = cur
			}
		}
	}
}

// sessionIndexRow is one resolved assignee's durable evidence.
type sessionIndexRow struct {
	ref          string // the engine's ref (as passed)
	nudgeID      string // the engine's live nudge anchor ("" = skip)
	rawID        string // session_index.session_id
	phrase       string // session_index.short_id ("" when unset)
	workspaceID  string // session_index.workspace_id (the busy leg's gate scope)
	messageCount int64
	deleted      bool
	present      bool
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
			if err := rows.Scan(&r.rawID, &r.workspaceID, &r.phrase, &r.messageCount, &deleted); err != nil {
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
			`SELECT session_id, workspace_id, coalesce(short_id,''), message_count, deleted_at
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
			`SELECT session_id, workspace_id, coalesce(short_id,''), message_count, deleted_at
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
			out = append(out, sessionIndexRow{ref: ref.SessionID, nudgeID: ref.NudgeID})
			continue
		}
		row.ref = ref.SessionID
		row.nudgeID = ref.NudgeID
		out = append(out, row)
	}
	return out, nil
}

// ObserveAssignees implements board.AssigneeLivenessSource: one batched
// session_index read + the in-process frame index, composed into the
// three facts per ref. Failure of the DB leg answers EVERY ref
// no-evidence (never death) and logs loud — the per-sweep degradation
// is exactly the Nil contract, and the next sweep retries one cheap
// query (no circuit-breaker state to strand).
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
			out[ref.SessionID] = board.AssigneeObservation{Observed: false}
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
			// death). The cursor stays untouched — a later indexing
			// starts a clean baseline.
			out[ref] = board.AssigneeObservation{Observed: false}
			continue
		}
		obs := board.AssigneeObservation{Observed: true, Exists: !row.deleted}

		// The frame stamps: per class, whichever identity key moved
		// latest. Worker-activity delta is renewal evidence; opaque
		// delta is telemetry with zero renewal authority (quiet arms
		// arm on first settle-only evidence) — the 2026-11-15 incident
		// rode a settle stamped as movement for a session that had
		// emitted nothing.
		stamp := h.framesWorker[row.rawID]
		if p := h.framesWorker[row.phrase]; p > stamp {
			stamp = p
		}
		opaque := h.framesOpaque[row.rawID]
		if p := h.framesOpaque[row.phrase]; p > opaque {
			opaque = p
		}
		// The reaction-class stamp (#2130): TOOL-part activity — the
		// only evidence that answers "did the worker act", which is
		// the only renewal authority while the ordinal question is
		// live.
		tool := h.framesTool[row.rawID]
		if p := h.framesTool[row.phrase]; p > tool {
			tool = p
		}
		// episode: the row carries a live sentinel — the ordinal
		// question ("did the worker answer it") governs the renewal
		// facts. The engine passes the row's nudge id per ref whether
		// or not THIS process holds the mark, so the scoping holds on
		// every replica.
		episode := row.nudgeID != ""
		cur := h.cursors[ref]
		if _, hadCursor := h.cursors[ref]; !hadCursor {
			// First observation of this ref: EVERY leg baselines at its
			// current stamp NOW — a frame stamp or message_count this
			// process picked up before this claim existed is not THIS
			// episode's movement; it asserts itself from the next sweep
			// on. (#2100 R2, the parked-probe proof: the frame legs
			// baselined at ZERO, so any stamp this process ever saw for
			// the session read as MovedSinceLastSweep and bought a
			// gratuitous renewal at the claim's FIRST expiry — the
			// park+45m nudge window was eaten and the nudge landed at
			// park+90.87m. The cursors are process-local, so a restart
			// or a replica handoff re-arms the free renewal for a
			// motionless claimant, forever.)
			//
			// The old rationale — "one possibly-gratuitous renewal for a
			// long-quiet session is the safe direction, a busy worker
			// renews on first sight instead of eating a nudge" — was
			// exactly the wrong bet: the gratuitous renewal is not
			// free. It costs a full lease window of wedge detection per
			// sweep, unbounded, and it is invisible on every external
			// surface (no audit event, no counter exposure) — the
			// 2.5-day zombie. A genuinely busy first-observed claimant
			// pays one nudge (a live session answers it, and its own
			// heartbeat response renews), and the very next sweep's
			// delta renews it on real evidence.
			cur = boardLiveCursor{frameStamp: stamp, toolStamp: tool, opaqueStamp: opaque, dbCount: row.messageCount}
		}
		if row.deleted {
			// dead-evidence: no renewal facts at all (the engine's
			// dead-evidence arm owns the row).
		} else if episode {
			// #2130: while the sentinel is live, the movement fact is
			// the REACTION class only — a delivered nudge auto-starts
			// the claimant's turn, and that turn's message-only frames
			// (the delivered prompt's shell, the model's reasoning and
			// text streaming, its assistant message landing in
			// message_count) are the harness's own echo, not the
			// worker: they renewed probe B for +45m per cycle and held
			// the wedge off until the 90m lapse arm (1h50m20s total).
			// A real tool call still moves the row (the working worker
			// is never blinded), and the busy gate still protects a
			// genuinely mid-turn session at its own rung.
			if tool > cur.toolStamp {
				obs.MovedSinceLastSweep = true
			} else if opaque > cur.opaqueStamp {
				obs.MovedOpaque = true
			}
		} else if stamp > cur.frameStamp || row.messageCount > cur.dbCount {
			obs.MovedSinceLastSweep = true
		} else if opaque > cur.opaqueStamp {
			obs.MovedOpaque = true
		}
		// The ordinal wedge arm: only the engine knows the live nudge
		// id; answer positionally when we hold its send-mark. NO mark
		// (another replica sent the sentinel; a restart; an eviction)
		// is NOT silence — NudgeMarkKnown stays false and the engine
		// re-nudges instead of wedging on an unmeasured answer.
		if row.nudgeID != "" {
			if mark, ok := h.nudges[row.nudgeID]; ok {
				obs.NudgeMarkKnown = true
				// Reaction map ONLY (#2130): turn-start message shells,
				// non-tool part streaming, and the message_count delta
				// (the delivered sentinel bumps it itself) are
				// message-only non-response — never an answer. A TOOL
				// part after the send-mark is the reaction. One clock
				// domain: the reaction stamps share the global counter
				// the mark snapped.
				obs.EventsAfterNudge = tool > mark.frameStamp
			}
		}
		// The busy-gate leg (2026-10-29 live-fire): the consumer's
		// derived-busy truth says the turn is still RUNNING — the
		// worker is inside a tool call (however silent) and the engine
		// must not wedge it. Honored only when this process has SEEN a
		// frame for the session (stamp>0): the event that flips a
		// session busy (a PART_START consult) also stamps this index,
		// so busy-with-no-frame-ever is an answer about a session this
		// replica never observed — distrust it (the safe direction is
		// today's semantics, never a wrong verdict). Residual
		// staleness (a stream dropped mid-turn, gate map holding a
		// stale-true) is bounded by the gate's own lifecycle: reconnect
		// re-seeds derived from the authority snapshot, and a dropped
		// gate takes the map with it.
		// stamp here is the worker stamp — the event that flips a
		// session busy (a PART_START consult) is worker activity by the
		// allowlist, so busy-with-no-worker-frame-ever stays distrusted.
		if !row.deleted && h.busyFn != nil && stamp > 0 {
			if busy, known := h.busyFn(row.workspaceID, row.rawID); known && busy {
				obs.Busy = true
			}
		}
		h.cursors[ref] = boardLiveCursor{frameStamp: stamp, toolStamp: tool, opaqueStamp: opaque, dbCount: row.messageCount}
		out[ref] = obs
	}
	return out
}

// leaseNudgeSentinel is the additive agentmessage-v1 payload the
// sentinel carries (the grammar's unknown-key forward-compatibility
// makes this a legal v1 extension; parsers that don't know the keys
// read the message as plain text — exactly the prose fallback the
// design wants for grammar-ignorant workers).
type leaseNudgeSentinel struct {
	Mode    string `json:"mode"`
	TaskID  string `json:"taskId"`
	NudgeID string `json:"nudgeId"`
	Expects string `json:"expects"`
}

// agentMessageSentinelLine renders the lsp:agent-message-v1 marker line
// carrying payload — THE one sentinel composer (#2046: single-owned
// message format; leaseNudgeText and the directive texts are its two
// callers). Byte shape: prefix + one-line JSON + suffix + newline; the
// JSON encoding keeps any payload single-line. These payloads are plain
// structs — marshal cannot fail, and on impossible failure the line
// degrades to an empty prefix (prose stays deliverable, parsers see
// plain text — the format's documented fallback).
func agentMessageSentinelLine(payload any) string {
	b, err := json.Marshal(payload)
	if err != nil {
		return ""
	}
	return "<!-- lsp:agent-message-v1 " + string(b) + " -->\n"
}

// leaseNudgeText composes the sentinel message: the v1 marker line
// carrying the ordinal anchor, then the surgical prose — the FULL
// nudge contract (item 6 amendment, owner ruling 2026-10-28: respond
// via board_heartbeat FIRST, then continue / advance / declare
// failure; NEVER a restart).
func leaseNudgeText(shortID string, p board.NudgePayload) string {
	text := agentMessageSentinelLine(leaseNudgeSentinel{
		Mode:    "lease-nudge",
		TaskID:  shortID,
		NudgeID: p.NudgeID,
		Expects: "respond|advance|fail",
	})
	var b strings.Builder
	b.WriteString(text)
	fmt.Fprintf(&b, "BOARD LEASE NUDGE: your claim on task %s has gone quiet. "+
		"First RESPOND (call board_heartbeat once, with your claimToken) to confirm you are active — "+
		"respond before running any long command so the wedge clock clears. "+
		"Then: continue working if there is more work to do; otherwise move your task to its next stage "+
		"(board_move_stage with your claimToken), or declare it failed with a reason if you cannot complete it. "+
		"Do NOT restart — assess your current state.", shortID)
	return b.String()
}

// newBoardNudger builds the production NudgeSender: resolve the task's
// scope, mark the sentinel's ordinal anchor (BEFORE delivery — a mark
// racing its sentinel can only err false-alive), then deliver — over
// the WORKSPACE EVENT BUS first when armed (design 0072 S4 §9.3:
// agentd's lease consumer group is the delivery leg; a failed or
// unarmed bus falls back to the V1 route verbatim), and over the V1
// route with the bounce seam's fast-fail window so a DEAD session's
// 4xx returns synchronously (the engine falls to the wall-clock arm
// this sweep instead of waiting out a nudge no one will ever see).
func newBoardNudger(scope boardScopeResolver, sender boardV1Sender, hub *boardLivenessHub, bus *boardLeaseEventbus) board.NudgeSender {
	return func(ctx context.Context, sessionID string, p board.NudgePayload) error {
		userID, workspaceID, err := scope(ctx, p.TaskID)
		if err != nil {
			return fmt.Errorf("board: lease nudge scope: %w", err)
		}
		hub.markNudge(p.NudgeID, sessionID)
		// The bus leg: publish nudged onto the workspace stream — the
		// consumer group composes and delivers the sentinel (at-least-
		// once; a redelivered sentinel is a benign duplicate, the
		// ordinal anchor latest-only). A publish failure falls back to
		// the v1 direct send BELOW, never a phantom nudge: the engine's
		// undecidable-delivery contract keys on this return.
		if bus != nil {
			if pubErr := bus.publish(ctx, workspaceID, eventbus.LeaseNudgeTopic(p.TaskID),
				eventbus.LeaseNudgePayload(p.TaskID, p.TaskShortID, p.NudgeID, sessionID)); pubErr == nil {
				return nil // in the group's hands
			}
		}
		return deliverBoardTextV1(ctx, sender, "lease nudge", userID, workspaceID, sessionID,
			leaseNudgeText(p.TaskShortID, p), boardV1FastFail)
	}
}
