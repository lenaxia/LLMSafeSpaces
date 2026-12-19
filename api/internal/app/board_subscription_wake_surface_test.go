// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_subscription_wake_surface_test.go — the subscription/fan-out
// surface's BEHAVIORAL suite (tsk-able-mosaic-pearls, the owner
// directive 2026-12-16 "what about notifications?"): the #2311 surface
// shipped, and its guarantees are pinned here AT the suite level —
//
//	(1) THE FAN-OUT: a story transition wakes the containing epic's
//	    AND project's subscribers, each wake carrying the STORY's
//	    identity — born-red against the flat-only class (the #2311
//	    incident: four stories failed under epic/project edges and the
//	    subscriber received ZERO wakes, because the pre-fix consult
//	    resolved per-story edges only). The born-red control reproduces
//	    that exact consult shape and shows the containing watcher
//	    STARVE in it.
//	(2) THE DEDUPE: a subscriber holding a direct story edge AND
//	    containing-entity edges wakes EXACTLY ONCE per event, not N —
//	    born-red against the duplicate class (the control keys the
//	    record per-edge, the naive shape, and shows the N-fold).
//	(3) THE IDENTITY: every wake carries enough to act — the story
//	    (kind/id/short id), the event (vocabulary name + stable event
//	    id), the transition (from/to), the attribution (actor
//	    kind/session), the addressing (workspace/project/owner), and
//	    the dedup key — asserted FIELD-BY-FIELD on every record of
//	    every matrix cell and on the delivered body's typed payload
//	    (born-red against the identity-less class: the 2026-12-14 D6
//	    incident's wakes carried no session identity or hang facts).
//	(4) THE FAILURE MODES, asserted against the documented semantics
//	    (design 0076 §3/§7/§8 and the matcher/worker doc comments):
//	      - the missed wake: the matcher's bounded hand-off overflows
//	        → the drop is LOUD (warn + expvar), the wrapped SSE/bus
//	        leg never starves (byte-first in time), the dropped
//	        event's wake is truly lost, and the NEXT event on the
//	        entity re-arms the wake; the consult failure wedges ONE
//	        event's wake, never the drainer; the TTL expiry ages a
//	        pending record out LOUDLY and the edge survives;
//	      - the duplicate storm: a redelivered event id (N redeliveries)
//	        mints ONE record (the {subscriber}:{eventID} single-insert
//	        dedup across ALL statuses), and the worker's last-mile
//	        retry storm (N mid-record crash resets) lands EXACTLY ONE
//	        message (the #2257 boundary key);
//	      - the subscriber-side slow consumption: a busy subscriber
//	        queues server-side at its turn boundary — the queue-wait
//	        IS the wake-up (no timeout layered on it, no attempt
//	        burned while waiting, no double-POST by a second pass),
//	        and the per-subscriber 60/h rate bound skips WITHOUT
//	        burning an attempt (the record stays due).
//	(5) THE CLASS MATRIX: the ONE wake set's classes (the question
//	    exception / done the LOCAL terminal / failed the terminus
//	    exception / the D6 session_hung / the PROGRESS rows that never
//	    wake — the non-terminus stage move and the pending_input
//	    literal) × the edge topologies (direct / containing /
//	    overlapping) × the subscriber counts (zero / one / many) —
//	    every cell asserts the wake set, the identity completeness,
//	    and the edge-survival contract (exceptions propagate to every
//	    containing edge; done wakes only the story's OWN subscribers;
//	    the terminal sweeps the STORY's edges only; containing edges
//	    survive; progress sweeps and wakes NOTHING; the D6 hang's edge
//	    survives so a persistent hang re-wakes next window).
//
// ONE implementation, harness-agnostic: the subscription surface is
// harness-independent — the subscriber sits behind the boardV1Sender
// seam (the V1 session-message POST with the stable event id as the
// client dedup key), and NOTHING in this suite forks per harness
// (no pi/opencode imports; the adapters own that translation, the
// ONE-implementation rule). Tier 1: miniredis + the REAL matcher, the
// REAL boardsubwake outbox, the REAL flip latches, the REAL wake
// worker — only the registry (fakeMatcherDB) and the delivery seam
// (wakeFakeSender) are fakes, the established board_subscription_
// matcher_test.go posture. pending_input per 000050: the flag is NOT
// a stage — the engine publishes pending_input_flag rows (acked
// unread: the closed story vocabulary carries no pending_input event
// name) and the EPISODE's subscriber-facing wake lands on the exit's
// move_stage; the matcher's classification contract for a move_stage
// row whose resulting_stage is the pending_input literal is pinned
// separately.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/services/boardsubwake"
	"github.com/lenaxia/llmsafespaces/pkg/board"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// --- suite fixtures ---------------------------------------------------------

// wakeIdentityExpect is the FULL identity block one wake must carry
// (the "enough to act" contract, asserted field-by-field — the
// born-red identity pin: any field the mint drops turns every matrix
// cell red).
type wakeIdentityExpect struct {
	subscriber   string
	eventID      string
	event        string
	entityKind   string
	entityID     string
	entityShort  string
	from, to     string
	actorKind    string
	actorSession string
	detail       string // "" asserts the record carries no detail
}

// requireWakeIdentity asserts every identity field on one record —
// the story, the event, the transition, the attribution, the
// addressing, the dedup key, the pending status.
func requireWakeIdentity(t *testing.T, rec boardsubwake.Record, exp wakeIdentityExpect) {
	t.Helper()
	assert.Equal(t, boardsubwake.RecordKey(exp.subscriber, exp.eventID), rec.Key,
		"the dedup key is {subscriber}:{eventID} — the one-wake-per-event key end to end")
	assert.Equal(t, exp.subscriber, rec.Subscriber, "the wake addresses its subscriber")
	assert.Equal(t, exp.eventID, rec.EventID, "the wake carries the stable event id (the dedup key end to end)")
	assert.Equal(t, exp.event, rec.Event, "the wake carries the vocabulary event name")
	assert.Equal(t, exp.entityKind, rec.EntityKind, "the wake carries the story's entity kind")
	assert.Equal(t, exp.entityID, rec.EntityID, "the wake carries the story's canonical id")
	assert.Equal(t, exp.entityShort, rec.EntityShortID, "the wake carries the story's agent-facing short id")
	assert.Equal(t, exp.from, rec.From, "the wake carries the transition's from")
	assert.Equal(t, exp.to, rec.To, "the wake carries the transition's to")
	assert.Equal(t, exp.actorKind, rec.ActorKind, "the wake carries the actor attribution (kind)")
	assert.Equal(t, exp.actorSession, rec.ActorSession, "the wake carries the actor attribution (session)")
	assert.Equal(t, exp.detail, rec.Detail, "the wake carries the writer's detail line verbatim (empty when none)")
	assert.Equal(t, "ws-1", rec.WorkspaceID, "the wake is addressable into the workspace")
	assert.Equal(t, "prj-1", rec.ProjectID, "the wake names the containing project")
	assert.Equal(t, "user-1", rec.OwnerUserID, "the wake carries the delivery addressing (the owner)")
	assert.Equal(t, boardsubwake.StatusPending, rec.Status, "a minted wake enters pending")
}

// matrixKind enumerates the class matrix's event kinds.
type matrixKind int

const (
	kindQuestion     matrixKind = iota // the user-wait exception (propagates to every containing edge)
	kindPendingInput                   // progress: the pending_input literal (never wakes)
	kindStageMove                      // progress: a non-terminus stage move (never wakes)
	kindDone                           // terminal: LOCAL to the subscribed entity
	kindFailed                         // the terminus exception (propagates AND sweeps the story's edges)
	kindSessionHung                    // the D6 manager wake (propagates)
)

// matrixKindEvent publishes the kind's committed row for task-1 (id
// evt-1 — the dedup key every cell pins).
func matrixKindEvent(k matrixKind) board.Event {
	return matrixKindEventFor("evt-1", k)
}

// matrixKindEventFor publishes the kind's committed row for task-1
// under an explicit event id (the storm arms re-id the same class).
func matrixKindEventFor(eventID string, k matrixKind) board.Event {
	switch k {
	case kindQuestion:
		// The user-wait exception: the worker's question parks the row
		// with wait_on='user' — the pending_input_flag flag-set audit
		// row (the 000050 shape) classifies as the question exception
		// (propagating, non-terminal).
		return board.Event{
			ID: eventID, ProjectID: "prj-1", ItemKind: "task", ItemID: "task-1",
			Action:    "pending_input_flag",
			Actor:     []byte(`{"kind":"system","session_id":"ses-actor"}`),
			Payload:   []byte(`{"task_id":"task-1","flag":true,"origin":"worker"}`),
			CreatedAt: time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC),
		}
	case kindPendingInput:
		// The matcher's classification contract for a move_stage row
		// whose resulting_stage is the pending_input literal (000050:
		// the wire alias — the engine maps the literal to the flag
		// pre-commit, but the classification table must still classify
		// such a row honestly if it ever crosses the seam). PROGRESS:
		// under the ONE wake set this row wakes NOBODY (the review-r0
		// wake-set rule — only the two termini wake on a stage move).
		return stageEvent(eventID, "in_progress", "pending_input")
	case kindStageMove:
		// PROGRESS: the ordinary stage move (in_review entry class) —
		// never a wake (progress is never a turn; the recorded
		// rationale: in_review entries are the auto-reviewer's, the
		// worker handoff arrives as a message).
		return stageEvent(eventID, "in_progress", "in_review")
	case kindDone:
		return stageEvent(eventID, "in_review", "done")
	case kindFailed:
		return stageEvent(eventID, "in_progress", "failed")
	case kindSessionHung:
		return sessionHungEvent(eventID)
	}
	panic("unreachable")
}

// matrixKindIsTerminal reports the kind's terminality (the edge-
// survival contract's input).
func matrixKindIsTerminal(k matrixKind) bool {
	return k == kindDone || k == kindFailed
}

// matrixKindWakes reports whether the kind's row wakes AT ALL under
// the ONE wake set (the merged contract): the exceptions
// (question/failed/session_hung) and the done terminus wake; the
// progress rows (non-terminus stage moves, the pending_input literal)
// never wake — progress is never a turn.
func matrixKindWakes(k matrixKind) bool {
	return k == kindQuestion || k == kindDone || k == kindFailed || k == kindSessionHung
}

// matrixExpectedWakes renders one matrix cell's expected wake set and
// mint-dup count: the exceptions propagate to EVERY subscriber edge in
// the arm (the fan-out — the multi-edge subscriber's collapsed mints
// are the counted dups); the done terminal is LOCAL to the story's own
// edges (the containing-only subscribers do NOT wake — "done wakes you
// only on the thing you subscribed to" — and only the direct slice is
// minted, so no collapsed dups); progress wakes nobody.
func matrixExpectedWakes(k matrixKind, arm matrixArm) (subs []string, dups int64) {
	if !matrixKindWakes(k) {
		return nil, 0
	}
	if k == kindDone {
		return append([]string(nil), arm.direct...), 0
	}
	return arm.subscribers, int64(arm.extraMintDups)
}

// wakeExpectFor builds the identity expectation for one matrix kind's
// event on task-1 (every subscriber's wake carries THE SAME story
// identity — the fan-out's key property, asserted for every
// subscriber of every cell).
func wakeExpectFor(k matrixKind, subscriber string) wakeIdentityExpect {
	base := wakeIdentityExpect{
		subscriber:   subscriber,
		eventID:      "evt-1",
		entityKind:   board.SubEntityTask,
		entityID:     "task-1",
		entityShort:  "tsk-crimson-finch-blooms",
		actorKind:    "user",
		actorSession: "ses-actor",
	}
	switch k {
	case kindQuestion:
		// The question exception's wake: the flag-set row classifies
		// as the question — the story's identity, no transition (the
		// ask is not a stage move), the system actor attribution.
		base.event, base.to = board.SubEventQuestion, "question"
		base.actorKind, base.actorSession = "system", "ses-actor"
	case kindDone:
		base.event, base.from, base.to = board.SubEventDone, "in_review", "done"
	case kindFailed:
		base.event, base.from, base.to = board.SubEventFailed, "in_progress", "failed"
	case kindSessionHung:
		// The D6 manager wake: a state alert, not a transition — no
		// from/to; the identity is the story + the hung session's
		// facts on the detail line (the 2026-12-14 incident's missing
		// half).
		base.event = board.SubEventSessionHung
		base.actorKind, base.actorSession = "system", ""
		base.detail = "hung worker session ses-hung-worker: busy 7354s, no message progress 7388s (notify-only)"
	}
	return base
}

// matrixTopology enumerates the edge topologies.
type matrixTopology int

const (
	topoDirect matrixTopology = iota
	topoContaining
	topoOverlapping
)

// matrixArm is one (topology, count) arm's edge setup + expected wake
// set (the subscribers that must wake, each exactly once). The
// nesting is story task-1 in epic-1 in project prj-1 throughout.
type matrixArm struct {
	subscribers []string
	// direct is the subscribers holding the STORY's own edge (the
	// done terminal's LOCAL wake set — the containing-only watchers
	// do not wake on done, the merged contract's locality rule).
	direct []string
	setup  func(h *matcherHarness)
	// extraMintDups is the expected Δ of the mint-dup expvar: the
	// overlapping topologies consult N edges per subscriber and the
	// {subscriber}:{eventID} dedup collapses them (each collapsed
	// mint is a counted dup — the dedupe's own observability).
	extraMintDups int
}

func matrixArms(topo matrixTopology, count string) matrixArm {
	containment := func(h *matcherHarness) {
		h.db.mu.Lock()
		h.db.taskEpic["task-1"] = "epic-1"
		h.db.taskProject["task-1"] = "prj-1"
		h.db.epics["epic-1"] = board.EpicFlipState{EpicID: "epic-1", Status: "active"}
		h.db.shorts["task:task-1"] = "tsk-crimson-finch-blooms"
		h.db.mu.Unlock()
	}
	switch topo {
	case topoDirect:
		switch count {
		case "zero":
			return matrixArm{subscribers: nil, setup: containment}
		case "one":
			return matrixArm{subscribers: []string{"ses-direct"}, direct: []string{"ses-direct"}, setup: func(h *matcherHarness) {
				containment(h)
				h.db.addEdge("task", "task-1", "ses-direct", nil)
			}}
		case "many":
			return matrixArm{subscribers: []string{"ses-a", "ses-b"}, direct: []string{"ses-a", "ses-b"}, setup: func(h *matcherHarness) {
				containment(h)
				h.db.addEdge("task", "task-1", "ses-a", nil)
				h.db.addEdge("task", "task-1", "ses-b", nil)
			}}
		}
	case topoContaining:
		switch count {
		case "zero":
			return matrixArm{subscribers: nil, setup: containment}
		case "one":
			return matrixArm{subscribers: []string{"ses-epic"}, setup: func(h *matcherHarness) {
				containment(h)
				h.db.addEdge("epic", "epic-1", "ses-epic", nil)
			}}
		case "many":
			return matrixArm{subscribers: []string{"ses-epic", "ses-epic2", "ses-project"}, setup: func(h *matcherHarness) {
				containment(h)
				h.db.addEdge("epic", "epic-1", "ses-epic", nil)
				h.db.addEdge("epic", "epic-1", "ses-epic2", nil)
				h.db.addEdge("project", "prj-1", "ses-project", nil)
			}}
		}
	case topoOverlapping:
		switch count {
		case "zero":
			return matrixArm{subscribers: nil, setup: containment}
		case "one":
			// THE dedupe cell: ONE subscriber holding ALL THREE edges
			// (story + epic + project) must wake exactly once.
			return matrixArm{subscribers: []string{"ses-multi"}, direct: []string{"ses-multi"}, extraMintDups: 2, setup: func(h *matcherHarness) {
				containment(h)
				h.db.addEdge("task", "task-1", "ses-multi", nil)
				h.db.addEdge("epic", "epic-1", "ses-multi", nil)
				h.db.addEdge("project", "prj-1", "ses-multi", nil)
			}}
		case "many":
			// The mixed crowd: the overlapping subscriber beside a
			// project-only and an epic-only watcher.
			return matrixArm{subscribers: []string{"ses-multi", "ses-lone", "ses-epic"}, direct: []string{"ses-multi"}, extraMintDups: 2, setup: func(h *matcherHarness) {
				containment(h)
				h.db.addEdge("task", "task-1", "ses-multi", nil)
				h.db.addEdge("epic", "epic-1", "ses-multi", nil)
				h.db.addEdge("project", "prj-1", "ses-multi", nil)
				h.db.addEdge("project", "prj-1", "ses-lone", nil)
				h.db.addEdge("epic", "epic-1", "ses-epic", nil)
			}}
		}
	}
	panic("unreachable arm")
}

// --- registry/counter readers (the fake is same-package) --------------------

func fakeEdgeCount(d *fakeMatcherDB, entity string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.edges[entity])
}

func fakeDeleteCount(d *fakeMatcherDB, entity string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.entityDeletes[entity]
}

func fakeTotalDeletes(d *fakeMatcherDB) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	total := 0
	for _, n := range d.entityDeletes {
		total += n
	}
	return total
}

func fakeConsultCount(d *fakeMatcherDB) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.consults
}

// awaitConsults waits until the fake registry has served at least n
// consults — the deterministic anchor that the drainer processed the
// event (a 0-record assert is trivially true before the drainer even
// picks the event up).
func awaitConsults(t *testing.T, d *fakeMatcherDB, n int) {
	t.Helper()
	require.Eventually(t, func() bool { return fakeConsultCount(d) >= n },
		3*time.Second, 5*time.Millisecond, "the drainer consulted the registry")
}

// recordsOf counts one subscriber's wake records.
func recordsOf(h *matcherHarness, subscriber string) int {
	t := &testing.T{} //nolint:staticcheck // a read-only helper; the caller's t guards failures
	n := 0
	for _, rec := range h.records(t) {
		if rec.Subscriber == subscriber {
			n++
		}
	}
	return n
}

// recordByID returns the record with the named event id (List is
// CreatedAt-sorted; same-instant mints tie on Key — never index).
func recordByID(t *testing.T, h *matcherHarness, eventID string) (boardsubwake.Record, bool) {
	t.Helper()
	for _, rec := range h.records(t) {
		if rec.EventID == eventID {
			return rec, true
		}
	}
	return boardsubwake.Record{}, false
}

// requireWakeSet asserts the cell's wake set: exactly the expected
// subscribers, each exactly once, every record carrying the story's
// full identity.
func requireWakeSet(t *testing.T, h *matcherHarness, k matrixKind, want []string, msg string) {
	t.Helper()
	h.requireRecordCount(t, len(want), msg)
	seen := map[string]int{}
	for _, rec := range h.records(t) {
		seen[rec.Subscriber]++
		requireWakeIdentity(t, rec, wakeExpectFor(k, rec.Subscriber))
	}
	for _, sub := range want {
		assert.Equal(t, 1, seen[sub], "subscriber %s woke exactly once", sub)
	}
	assert.Len(t, seen, len(want), "no stranger woke — the wake set is exactly the subscribed set")
}

// requireEdgeSurvival asserts the edge-survival contract for one
// matrix cell against the arm's PRE-EVENT edge snapshot: terminal
// transitions sweep the STORY's edges only (the containing entities'
// edges survive untouched); non-terminal transitions sweep nothing.
func requireEdgeSurvival(t *testing.T, h *matcherHarness, k matrixKind, arm matrixArm, preEpic, preProject int) {
	t.Helper()
	if matrixKindIsTerminal(k) {
		require.Eventually(t, func() bool { return fakeDeleteCount(h.db, "task-1") >= 1 },
			3*time.Second, 5*time.Millisecond, "the terminal sweep ran for the story")
		assert.Equal(t, 0, fakeEdgeCount(h.db, "task-1"),
			"the story's own edges are swept (a redelivered terminal event finds no edges)")
		assert.Equal(t, 0, fakeDeleteCount(h.db, "epic-1"), "the epic's edges are not the story's to delete")
		assert.Equal(t, 0, fakeDeleteCount(h.db, "prj-1"), "the project's edges are not the story's to delete")
	} else {
		assert.Equal(t, 0, fakeTotalDeletes(h.db),
			"non-terminal transitions sweep NOTHING — the subscriber's edge survives")
	}
	assert.Equal(t, preEpic, fakeEdgeCount(h.db, "epic-1"),
		"the containing epic's edges survive the story's transition")
	assert.Equal(t, preProject, fakeEdgeCount(h.db, "prj-1"),
		"the containing project's edges survive the story's transition")
	_ = arm
}

// --- (1)+(3)+(5) THE CLASS MATRIX -------------------------------------------

// TestBoardSubscriptionWakeSurface_ClassMatrix runs the FULL class
// matrix — the event kinds (stage_changed / pending_input / done /
// failed / the D6 session_hung) × the edge topologies (direct /
// containing / overlapping) × the subscriber counts (zero / one /
// many) — asserting per cell: the wake set (exactly the subscribed
// set, once each), the identity completeness on EVERY record (the
// story's identity, whatever edge woke the subscriber — the fan-out
// pin), the mint/dup expvar arithmetic (the dedupe's own
// observability), the edge-survival contract, and the delivery leg
// (one POST per woken subscriber).
func TestBoardSubscriptionWakeSurface_ClassMatrix(t *testing.T) {
	kinds := []struct {
		k     matrixKind
		users string
	}{
		{kindQuestion, "question (the user-wait exception — propagates)"},
		{kindPendingInput, "pending_input literal (progress — never wakes)"},
		{kindStageMove, "stage move to in_review (progress — never wakes)"},
		{kindDone, "done (terminal — LOCAL to the subscribed entity)"},
		{kindFailed, "failed (the terminus exception — propagates AND sweeps)"},
		{kindSessionHung, "session_hung (the D6 manager wake — propagates)"},
	}
	topos := []struct {
		t     matrixTopology
		users string
	}{
		{topoDirect, "direct"},
		{topoContaining, "containing (epic/project watchers — the fan-out)"},
		{topoOverlapping, "overlapping (direct + containing edges on one subscriber)"},
	}
	for _, kd := range kinds {
		for _, tp := range topos {
			for _, count := range []string{"zero", "one", "many"} {
				t.Run(fmt.Sprintf("%s/%s/%s", kd.users, tp.users, count), func(t *testing.T) {
					h := newMatcherHarness(t)
					arm := matrixArms(tp.t, count)
					arm.setup(h)
					preEpic, preProject := fakeEdgeCount(h.db, "epic-1"), fakeEdgeCount(h.db, "prj-1")
					expected, expDups := matrixExpectedWakes(kd.k, arm)

					dMinted0, dDups0 := boardSubWakeMinted.Value(), boardSubWakeMintDups.Value()
					h.pub(matrixKindEvent(kd.k))
					// The barrier: a classified event on an EDGE-LESS entity —
					// the serial drainer reaches its consult only after the
					// matrix event's FULL handle completed (all the per-edge
					// mints, the terminal sweep), so the record set and the
					// mint/dup arithmetic below are ORDERED:
					// requireRecordCount alone settles on the FIRST mint,
					// while the overlapping edges' collapsed mints (the
					// counted dups) may still be in flight.
					h.pub(stageEventFor("evt-barrier", "task-2", "in_progress", "in_review"))
					awaitConsults(t, h.db, 2)

					if len(expected) == 0 {
						// The zero arm AND the zero-wake classes: no
						// enqueued wake — the consult ran (ONE indexed
						// read) and minted nothing (a progress row wakes
						// nobody by contract; a done terminal with no
						// story-edge subscriber wakes nobody by the
						// locality rule; the barrier's consult mints
						// nothing either — task-2 is edge-less; the await
						// ordered both). The edges survive untouched.
						assert.Empty(t, h.records(t), "no expected wake ⇒ no wake record")
						assert.Equal(t, int64(0), boardSubWakeMinted.Value()-dMinted0, "nothing minted")
						assert.Equal(t, int64(0), boardSubWakeMintDups.Value()-dDups0, "nothing deduped")
						assert.Equal(t, preEpic, fakeEdgeCount(h.db, "epic-1"), "the epic's edges survive the zero-wake class")
						assert.Equal(t, preProject, fakeEdgeCount(h.db, "prj-1"), "the project's edges survive the zero-wake class")
						return
					}
					requireWakeSet(t, h, kd.k, expected,
						"every expected subscriber woke exactly once, with the story's identity")
					// The counters are the drainer's OWN bookkeeping — minted/dups
					// tick AFTER the record is visible (the add follows the Mint
					// return), so a settled record count does not imply settled
					// counters (CI caught exactly this window on the overlapping
					// arms). The arithmetic converges — one event per cell mints
					// exactly this set, never more — so the Eventually anchors it
					// without masking a real regression.
					require.Eventually(t, func() bool {
						return boardSubWakeMinted.Value()-dMinted0 == int64(len(expected)) &&
							boardSubWakeMintDups.Value()-dDups0 == expDups
					}, 3*time.Second, 5*time.Millisecond,
						"one CREATED mint per woken subscriber; the overlapping edges' collapsed mints are the counted dups")
					requireEdgeSurvival(t, h, kd.k, arm, preEpic, preProject)

					// The delivery leg: ONE POST per woken subscriber (the
					// wake actually reaches every woken session once).
					h.pass(t)
					require.Eventually(t, func() bool {
						for _, sub := range expected {
							if h.sender.inboxCount(sub) != 1 {
								return false
							}
						}
						return h.sender.postCount() == len(expected)
					}, 3*time.Second, 10*time.Millisecond, "one delivered message per woken subscriber")
				})
			}
		}
	}
}

// --- the pending_input EPISODE (000050: the flag is not a stage) ------------

// TestBoardSubscriptionWakeSurface_PendingInputEpisode pins the real
// pending-input notification path under the ONE wake set: the ENTRY —
// the worker's question, the flag-set audit row (pending_input_flag,
// flag=true, the 000050 shape) — IS the episode's subscriber-facing
// wake, the question exception ("a story parked on a user-wait wakes"),
// carrying the story identity with the system actor attribution; the
// EXIT's move_stage (the manager re-queue) is PROGRESS — never a wake
// — and the pending_input literal (the wire alias's vocabulary row) is
// progress too, classified honestly and silently. A story awaiting
// human input wakes at the ASK; the answer is the subscriber's own
// action, never a turn.
func TestBoardSubscriptionWakeSurface_PendingInputEpisode(t *testing.T) {
	h := newMatcherHarness(t)
	h.db.addEdge("task", "task-1", "ses-manager", nil)
	h.db.mu.Lock()
	h.db.shorts["task:task-1"] = "tsk-crimson-finch-blooms"
	h.db.mu.Unlock()

	// The ENTRY: the worker's question (the flag-set audit row — the
	// shape stage.go publishes for the 000050 flag set). The question
	// exception WAKES: the story's subscriber learns the row needs
	// them, wherever they watched from.
	flagSet := board.Event{
		ID: "evt-flag-set", ProjectID: "prj-1", ItemKind: "task", ItemID: "task-1",
		Action:    "pending_input_flag",
		Actor:     []byte(`{"kind":"system","session_id":"ses-worker"}`),
		Payload:   []byte(`{"task_id":"task-1","flag":true,"origin":"worker"}`),
		CreatedAt: time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC),
	}
	h.pub(flagSet)
	h.requireRecordCount(t, 1, "the question exception wakes the story's subscriber")
	rec, ok := recordByID(t, h, "evt-flag-set")
	require.True(t, ok, "the question wake minted")
	requireWakeIdentity(t, rec, wakeIdentityExpect{
		subscriber: "ses-manager", eventID: "evt-flag-set",
		event: board.SubEventQuestion, entityKind: board.SubEntityTask,
		entityID: "task-1", entityShort: "tsk-crimson-finch-blooms",
		to:        "question",
		actorKind: "system", actorSession: "ses-worker",
	})
	assert.Equal(t, 0, fakeTotalDeletes(h.db), "the question is non-terminal — the edge survives so the episode's end finds its subscriber")

	// The EXIT: the human answered, the manager re-queues the story —
	// a PROGRESS stage move (neither terminus) — silent BY CONTRACT
	// (progress is never a turn; the wake already landed at the ask).
	h.pub(stageEvent("evt-exit", "in_progress", "backlog"))
	h.requireRecordCount(t, 1, "the exit's move_stage is progress — no second wake")
	_, ok = recordByID(t, h, "evt-exit")
	require.False(t, ok, "the exit minted nothing")
	assert.Equal(t, 0, fakeTotalDeletes(h.db), "the exit is non-terminal — the edge survives")

	// And the matcher's classification CONTRACT for a move_stage row
	// whose resulting_stage is the pending_input literal (the wire
	// alias's vocabulary row — the engine maps the literal to the flag
	// pre-commit, but the classification table must still classify it
	// honestly if such a row ever crosses the seam): PROGRESS — zero
	// wakes, the edges survive (pinned once, direct topology).
	h.pub(stageEvent("evt-pending-literal", "in_progress", "pending_input"))
	h.requireRecordCount(t, 1, "the literal-classified row is progress — no wake")
	_, ok = recordByID(t, h, "evt-pending-literal")
	require.False(t, ok, "the literal minted nothing")
	assert.Equal(t, 0, fakeTotalDeletes(h.db), "the literal is non-terminal progress — the edge survives")
}

// --- (1) born-red: the flat-only class --------------------------------------

// flatOnlyConsultDB reproduces the #2311 incident's root cause: the
// pre-2026-12-13 consult resolved the DIRECT entity's edges only — a
// story event never saw the containing epic's or project's rows.
type flatOnlyConsultDB struct {
	boardSubMatcherDB
	mu         sync.Mutex
	lastDirect int // the direct-row count the last consult returned
}

func (d *flatOnlyConsultDB) EdgesForEntity(ctx context.Context, entityID, epicHint string) ([]board.SubscriptionEdge, error) {
	edges, err := d.boardSubMatcherDB.EdgesForEntity(ctx, entityID, epicHint)
	if err != nil {
		return nil, err
	}
	var direct []board.SubscriptionEdge
	for _, e := range edges {
		if e.EntityID == entityID {
			direct = append(direct, e)
		}
	}
	d.mu.Lock()
	d.lastDirect = len(direct)
	d.mu.Unlock()
	return direct, nil
}

func (d *flatOnlyConsultDB) lastDirectRows() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.lastDirect
}

// TestBoardSubscriptionWakeSurface_FlatOnlyBornRed is the fan-out
// pin's born-red control: in the flat-only consult world the
// containing-only subscriber STARVES (zero wakes while the direct
// subscriber wakes) — exactly the #2311 incident (four stories failed
// under epic/project edges, zero notifications). The sibling matrix
// cells (the containing/overlapping arms) go red in this world; this
// control proves the pins redden exactly the flat-only defect.
func TestBoardSubscriptionWakeSurface_FlatOnlyBornRed(t *testing.T) {
	setup := func(h *matcherHarness) {
		h.db.mu.Lock()
		h.db.taskEpic["task-1"] = "epic-1"
		h.db.taskProject["task-1"] = "prj-1"
		h.db.shorts["task:task-1"] = "tsk-crimson-finch-blooms"
		h.db.mu.Unlock()
		h.db.addEdge("task", "task-1", "ses-direct", nil)
		h.db.addEdge("project", "prj-1", "ses-project", nil)
	}
	evt := func() board.Event { return stageEvent("evt-1", "in_progress", "failed") }

	// The REAL world: both subscribers wake, each carrying the story's
	// identity (the fan-out).
	hA := newMatcherHarness(t)
	setup(hA)
	hA.pub(evt())
	requireWakeSet(t, hA, kindFailed, []string{"ses-direct", "ses-project"},
		"the real consult wakes the direct AND the containing-project subscriber")

	// The FLAT-ONLY world: the same event, the same edges — the
	// containing-project subscriber starves. (The harness's own
	// matcher stays idle; the flat world is driven through the
	// flat-consult matcher's Publisher.)
	hB := newMatcherHarness(t)
	setup(hB)
	flat := &flatOnlyConsultDB{boardSubMatcherDB: hB.db}
	m := newBoardSubscriptionMatcher(context.Background(), boardSubscriptionMatcherDeps{
		Next: hB.next.publisher, DB: flat, Outbox: hB.outbox,
		Latches: newBoardFlipLatches(hB.client), Logger: hB.lg,
	})
	require.NotNil(t, m)
	m.Publisher()(evt())
	// The wrapper sets lastDirect AFTER the inner consult returned —
	// reading it behind awaitConsults raced the two writes; the
	// wrapper's own observation is the anchor.
	require.Eventually(t, func() bool { return flat.lastDirectRows() == 1 },
		3*time.Second, 5*time.Millisecond, "the flat consult returned ONLY the direct rows")
	requireWakeSet(t, hB, kindFailed, []string{"ses-direct"},
		"the flat-only world wakes the direct subscriber")
	assert.Equal(t, 0, recordsOf(hB, "ses-project"),
		"the containing-project subscriber STARVES in the flat-only world — the defect the fan-out pin exists to catch")
}

// --- (2) born-red: the duplicate class --------------------------------------

// TestBoardSubscriptionWakeSurface_PerEdgeKeyingBornRed is the dedupe
// pin's born-red control: the naive per-edge record keying (each
// overlapping edge its own {subscriber}:{eventID}:{edge} record) is
// the N-fold shape the one-wake pin exists to catch. The REAL outbox
// rejects the naive key AT THE DOOR (the {subscriber}:{eventID} shape
// is validated, not merely conventional — the duplicate class cannot
// even mint), and a per-edge caller forced through the canonical key
// degenerates to the single-insert dedup: THREE mints for the three
// edges, created ONCE, dups twice, ONE record. (The matrix's
// overlapping cells pin the same collapse pipeline-side, end to end.)
func TestBoardSubscriptionWakeSurface_PerEdgeKeyingBornRed(t *testing.T) {
	h := newMatcherHarness(t)
	h.db.mu.Lock()
	h.db.shorts["task:task-1"] = "tsk-crimson-finch-blooms"
	h.db.mu.Unlock()
	naive := func(edge string) boardsubwake.Record {
		return boardsubwake.Record{
			Key:           "ses-multi:evt-1:" + edge, // the naive key: the edge rides it
			Subscriber:    "ses-multi",
			EventID:       "evt-1",
			Event:         board.SubEventFailed,
			EntityKind:    board.SubEntityTask,
			EntityID:      "task-1",
			EntityShortID: "tsk-crimson-finch-blooms",
			From:          "in_progress",
			To:            "failed",
			ActorKind:     "user",
			ActorSession:  "ses-actor",
			WorkspaceID:   "ws-1",
			ProjectID:     "prj-1",
			OwnerUserID:   "user-1",
			Status:        boardsubwake.StatusPending,
			CreatedAt:     time.Now().UTC(),
		}
	}
	// (a) the boundary: the outbox VALIDATES the key shape — the naive
	// per-edge key cannot mint at all (the duplicate class is rejected
	// before a record can exist).
	for _, edge := range []string{"direct", "epic", "project"} {
		_, err := h.outbox.Mint(context.Background(), "ws-1", naive(edge))
		require.Error(t, err, "the naive per-edge key is rejected at the boundary — the duplicate class cannot mint")
		assert.Contains(t, err.Error(), "not {subscriber}:{eventID}",
			"the rejection names the canonical key contract")
	}
	assert.Empty(t, h.records(t), "nothing minted through the naive keys")

	// (b) the degenerate caller: a per-edge keying caller forced
	// through the canonical key (one mint per overlapping edge) — the
	// single-insert dedup collapses the three mints to ONE record.
	// (The collapse's expvar observability is matcher-side — pinned in
	// the matrix's overlapping cells and the storm arm.)
	for i, edge := range []string{"direct", "epic", "project"} {
		rec := naive(edge)
		rec.Key = boardsubwake.RecordKey("ses-multi", "evt-1") // the boundary forces the canonical key
		created, err := h.outbox.Mint(context.Background(), "ws-1", rec)
		require.NoError(t, err)
		require.Equal(t, i == 0, created, "edge %s: minted created once, deduped after", edge)
	}
	recs := h.records(t)
	require.Len(t, recs, 1, "ONE record despite THREE per-edge mints — the N-fold cannot exist on the real surface")
	requireWakeIdentity(t, recs[0], wakeExpectFor(kindFailed, "ses-multi"))
}

// --- (2)+(4) the dedupe under storms ----------------------------------------

// TestBoardSubscriptionWakeSurface_DedupeStorms pins the dedupe under
// the storm arms: the mint-level redelivery storm (the SAME event id
// republished N times through the matcher over overlapping edges —
// ONE record, the collapsed mints counted), the terminal redelivery
// (a done event replayed AFTER the sweep — no edges left AND the mint
// dedup hold, still one record), and the worker's last-mile retry
// storm (N mid-record crash resets — N at-least-once re-POSTs, EXACTLY
// ONE landed message, the #2257 boundary key).
func TestBoardSubscriptionWakeSurface_DedupeStorms(t *testing.T) {
	t.Run("mint-level redelivery storm — N redeliveries, ONE record", func(t *testing.T) {
		h := newMatcherHarness(t)
		h.db.mu.Lock()
		h.db.taskEpic["task-1"] = "epic-1"
		h.db.taskProject["task-1"] = "prj-1"
		h.db.shorts["task:task-1"] = "tsk-crimson-finch-blooms"
		h.db.mu.Unlock()
		// ses-multi holds ALL THREE edges; ses-lone the project edge.
		h.db.addEdge("task", "task-1", "ses-multi", nil)
		h.db.addEdge("epic", "epic-1", "ses-multi", nil)
		h.db.addEdge("project", "prj-1", "ses-multi", nil)
		h.db.addEdge("project", "prj-1", "ses-lone", nil)

		dDups0 := boardSubWakeMintDups.Value()
		const redeliveries = 5
		for i := 0; i < redeliveries; i++ {
			h.pub(matrixKindEvent(kindQuestion)) // the SAME event id, N times — the question exception (non-terminal, so the edges survive every redelivery)
		}
		// The barrier: a classified event on an EDGE-LESS entity — the
		// serial drainer reaches it only after ALL five handles
		// completed, so the record/dup arithmetic below is ordered
		// (requireRecordCount alone can settle on publish 1's records).
		h.pub(stageEventFor("evt-barrier", "task-2", "in_progress", "in_review"))
		awaitConsults(t, h.db, redeliveries+1)
		// Per publish: ses-multi's 3 edges mint the same key (1 created
		// + 2 dups), ses-lone's single edge (1 created). Publish 1: 2
		// dups; publishes 2-5: 3+1 dups each ⇒ 2 + 4×4 = 18 total (the
		// barrier consults but mints nothing — task-2 has no edges).
		requireWakeSet(t, h, kindQuestion, []string{"ses-multi", "ses-lone"},
			"the redelivery storm minted ONE record per subscriber")
		assert.Equal(t, int64(18), boardSubWakeMintDups.Value()-dDups0,
			"every collapsed re-mint is a counted dup (the dedupe's observability)")

		h.pass(t)
		require.Eventually(t, func() bool {
			return h.sender.inboxCount("ses-multi") == 1 && h.sender.inboxCount("ses-lone") == 1
		}, 3*time.Second, 10*time.Millisecond, "ONE delivered message per subscriber despite the storm")
	})

	t.Run("terminal redelivery after the sweep — no edges AND the mint dedup hold", func(t *testing.T) {
		h := newMatcherHarness(t)
		h.db.mu.Lock()
		h.db.taskEpic["task-1"] = "epic-1"
		h.db.taskProject["task-1"] = "prj-1"
		h.db.shorts["task:task-1"] = "tsk-crimson-finch-blooms"
		h.db.mu.Unlock()
		h.db.addEdge("task", "task-1", "ses-multi", nil)
		h.db.addEdge("epic", "epic-1", "ses-multi", nil)
		h.db.addEdge("project", "prj-1", "ses-multi", nil)
		h.db.addEdge("project", "prj-1", "ses-lone", nil)

		h.pub(stageEvent("evt-1", "in_review", "done"))
		requireWakeSet(t, h, kindDone, []string{"ses-multi"}, "the terminal wake is LOCAL — only the story's own subscriber wakes")
		require.Eventually(t, func() bool { return fakeEdgeCount(h.db, "task-1") == 0 },
			3*time.Second, 5*time.Millisecond, "the story's edges swept")

		h.pub(stageEvent("evt-1", "in_review", "done")) // the redelivered terminal event
		awaitConsults(t, h.db, 2)
		requireWakeSet(t, h, kindDone, []string{"ses-multi"},
			"the replay minted NOTHING new — no edges AND the mint dedup hold")
	})

	t.Run("last-mile retry storm — N crash resets, ONE landed message", func(t *testing.T) {
		h := newMatcherHarness(t)
		h.db.addEdge("task", "task-1", "ses-alpha", nil)
		h.db.mu.Lock()
		h.db.shorts["task:task-1"] = "tsk-crimson-finch-blooms"
		h.db.mu.Unlock()

		h.pub(stageEvent("evt-1", "in_progress", "failed"))
		h.requireRecordCount(t, 1, "the wake minted")
		h.pass(t)
		require.Eventually(t, func() bool {
			if h.sender.inboxCount("ses-alpha") != 1 {
				return false
			}
			recs := h.records(t)
			return len(recs) == 1 && recs[0].Status == boardsubwake.StatusDelivered
		}, 3*time.Second, 10*time.Millisecond, "the first delivery landed and acked")

		// The storm: THREE mid-record crash resets (the worker died
		// between the POST and the ack, three times over). Every
		// recovery re-POSTs (at-least-once) and every re-POST no-ops at
		// the admission (the boundary key) — ONE message, ever.
		for i := 0; i < 3; i++ {
			resetToPendingPreAttempt(t, h, "ses-alpha:evt-1")
			require.Eventually(t, func() bool {
				h.pass(t)
				recs := h.records(t)
				return len(recs) == 1 && recs[0].Status == boardsubwake.StatusDelivered
			}, 3*time.Second, 50*time.Millisecond, "the retry pass re-acked the record")
		}
		assert.Equal(t, 1, h.sender.inboxCount("ses-alpha"),
			"the retry storm landed EXACTLY ONE message — the boundary key no-ops every re-POST")
		assert.Equal(t, 4, h.sender.postCount(),
			"the worker DID re-POST on every reset (at-least-once is honest) — the landing is what dedupes")
	})
}

// --- (4) the missed-wake arms ------------------------------------------------

// gatedMatcherDB is the consult seam with a gate (the drainer can be
// held INSIDE the consult — the overflow fixture) and an injectable
// consult failure.
type gatedMatcherDB struct {
	boardSubMatcherDB
	mu         sync.Mutex
	gate       chan struct{} // non-nil ⇒ consults block until closed
	blocked    int           // consults that entered the gate
	consultErr error
}

func (g *gatedMatcherDB) EdgesForEntity(ctx context.Context, entityID, epicHint string) ([]board.SubscriptionEdge, error) {
	g.mu.Lock()
	blocked := g.gate != nil
	if blocked {
		g.blocked++
	}
	err := g.consultErr
	g.mu.Unlock()
	if blocked {
		<-g.gate // the drainer is wedged INSIDE the consult
	}
	if err != nil {
		return nil, err
	}
	return g.boardSubMatcherDB.EdgesForEntity(ctx, entityID, epicHint)
}

func (g *gatedMatcherDB) blockedCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.blocked
}

// TestBoardSubscriptionWakeSurface_MissedWakeArms pins the missed-
// wake failure modes against the documented semantics:
//
//   - the bounded hand-off's overflow: the drop is LOUD (warn +
//     expvar), the wrapped SSE/bus leg never starves (it saw EVERY
//     event, byte-first in time), the dropped event's wake is truly
//     lost (not deferred), and the NEXT event on the entity re-arms
//     the wake (design 0076 §3: "a lost wake is recoverable, a
//     blocked board write is not");
//   - the consult failure: ONE event's wake drops LOUDLY, the
//     drainer never wedges (the next event wakes);
//   - the TTL expiry: a pending record the worker could not deliver
//     ages out LOUDLY (warn + expvar — never a silent drop, the
//     #1844 class) and the subscriber's EDGE survives (the next event
//     delivers fine).
func TestBoardSubscriptionWakeSurface_MissedWakeArms(t *testing.T) {
	t.Run("the bounded hand-off overflows — drop LOUD, plane unstarved, next event re-arms", func(t *testing.T) {
		h := newMatcherHarness(t)
		g := &gatedMatcherDB{boardSubMatcherDB: h.db, gate: make(chan struct{})}
		m := newBoardSubscriptionMatcher(context.Background(), boardSubscriptionMatcherDeps{
			Next: h.next.publisher, DB: g, Outbox: h.outbox,
			Latches: newBoardFlipLatches(h.client), Logger: h.lg,
		})
		require.NotNil(t, m)
		pub := m.Publisher()
		h.db.addEdge("task", "task-1", "ses-alpha", nil)
		h.db.mu.Lock()
		h.db.shorts["task:task-1"] = "tsk-crimson-finch-blooms"
		h.db.mu.Unlock()

		// Hold the drainer INSIDE its first consult, then flood the
		// bounded hand-off: capacity 256, so 257 queued events drop
		// exactly one.
		pub(matrixKindEventFor("evt-gate", kindQuestion))
		require.Eventually(t, func() bool { return g.blockedCount() > 0 },
			3*time.Second, 5*time.Millisecond, "the drainer is wedged in the consult")
		dropped0 := boardSubMatcherDropped.Value()
		const storm = 257
		for i := 1; i <= storm; i++ {
			pub(matrixKindEventFor(fmt.Sprintf("evt-storm-%03d", i), kindQuestion))
		}
		assert.Equal(t, int64(1), boardSubMatcherDropped.Value()-dropped0,
			"exactly ONE wake dropped: the channel held 256, the 257th dropped")
		assert.Equal(t, storm+1, h.next.count(),
			"the wrapped leg saw EVERY event — the SSE/bus plane never starves behind the matcher")
		assert.Greater(t, h.lg.warnsContaining("queue full"), 0, "the drop is LOUD (warn)")

		// Release: the drainer drains the channel — 257 records (the
		// gate event + the 256 queued); the dropped event's wake is
		// truly lost.
		close(g.gate)
		h.requireRecordCount(t, storm, "the gate event and the 256 queued events each woke")
		for _, rec := range h.records(t) {
			assert.NotEqual(t, "evt-storm-257", rec.EventID,
				"the overflowed event's wake is lost — the documented loud drop, not a deferral")
		}

		// The re-arm: the NEXT event on the entity wakes (the loss's
		// documented recovery).
		pub(stageEventFor("evt-rearm", "task-1", "in_review", "done"))
		h.requireRecordCount(t, storm+1, "the next event on the entity re-armed the wake")
	})

	t.Run("the consult failure drops ONE wake loudly — the drainer never wedges", func(t *testing.T) {
		h := newMatcherHarness(t)
		g := &gatedMatcherDB{boardSubMatcherDB: h.db}
		m := newBoardSubscriptionMatcher(context.Background(), boardSubscriptionMatcherDeps{
			Next: h.next.publisher, DB: g, Outbox: h.outbox,
			Latches: newBoardFlipLatches(h.client), Logger: h.lg,
		})
		require.NotNil(t, m)
		pub := m.Publisher()
		h.db.addEdge("task", "task-1", "ses-alpha", nil)

		g.mu.Lock()
		g.consultErr = errors.New("registry down")
		g.mu.Unlock()
		fails0 := boardSubHandleFailures.Value()
		pub(matrixKindEventFor("evt-fail", kindQuestion))
		// The warn lands AFTER the counter increments (adjacent lines on
		// the drainer goroutine) — the warn is the loud-drop pin's anchor;
		// the counter read behind it is then final.
		require.Eventually(t, func() bool { return h.lg.warnsContaining("consult failed") > 0 },
			3*time.Second, 5*time.Millisecond, "the missed wake is LOUD (warn)")
		assert.Greater(t, boardSubHandleFailures.Value(), fails0, "the failure is counted")
		assert.Empty(t, h.records(t), "the event's wake dropped — no record")

		g.mu.Lock()
		g.consultErr = nil
		g.mu.Unlock()
		pub(stageEventFor("evt-next", "task-1", "in_review", "done"))
		h.requireRecordCount(t, 1, "the recovered consult wakes — the drainer never wedged")
	})

	t.Run("the TTL expiry ages the wake out loudly — the edge survives", func(t *testing.T) {
		h := newMatcherHarness(t)
		h.db.addEdge("task", "task-1", "ses-alpha", nil)
		h.db.mu.Lock()
		h.db.shorts["task:task-1"] = "tsk-crimson-finch-blooms"
		h.db.mu.Unlock()

		// A pending wake the worker could not deliver for the whole
		// TTL window (minted directly, backdated — the starvation
		// shape the retry budget cannot escape).
		old := boardsubwake.Record{
			Key:           boardsubwake.RecordKey("ses-alpha", "evt-old"),
			Subscriber:    "ses-alpha",
			EventID:       "evt-old",
			Event:         board.SubEventQuestion,
			EntityKind:    board.SubEntityTask,
			EntityID:      "task-1",
			EntityShortID: "tsk-crimson-finch-blooms",
			From:          "",
			To:            "question",
			WorkspaceID:   "ws-1",
			ProjectID:     "prj-1",
			OwnerUserID:   "user-1",
			Status:        boardsubwake.StatusPending,
			CreatedAt:     time.Now().UTC().Add(-(boardsubwake.TTL + time.Hour)),
		}
		created, err := h.outbox.Mint(context.Background(), "ws-1", old)
		require.NoError(t, err)
		require.True(t, created)

		expired0 := boardWakeExpired.Value()
		h.pass(t)
		require.Eventually(t, func() bool {
			recs := h.records(t)
			return len(recs) == 1 && recs[0].Status == boardsubwake.StatusExpired &&
				recs[0].Drop == boardsubwake.DropTTL
		}, 3*time.Second, 10*time.Millisecond, "the past-TTL record terminalized expired")
		assert.Greater(t, boardWakeExpired.Value(), expired0, "the expiry ticks the counter")
		assert.Greater(t, h.lg.warnsContaining("expired undeliverable"), 0,
			"the lost advisory wake is LOUD (never silent — the #1844 class)")

		// The edge SURVIVES the expiry: the next event wakes fine.
		h.pub(stageEventFor("evt-next", "task-1", "in_progress", "failed"))
		require.Eventually(t, func() bool {
			rec, ok := recordByID(t, h, "evt-next")
			return ok && rec.Status == boardsubwake.StatusPending && len(h.records(t)) == 2
		}, 3*time.Second, 10*time.Millisecond,
			"the expired wake did NOT drop the subscriber's edge — the next event wakes")
		h.pass(t)
		require.Eventually(t, func() bool { return h.sender.inboxCount("ses-alpha") == 1 },
			3*time.Second, 10*time.Millisecond, "the next wake delivers to the living subscriber")
	})
}

// --- (4) the subscriber-side arms --------------------------------------------

// slowWakeSender is the delivery seam with a BLOCKING Send: the busy
// subscriber that queues server-side at its turn boundary (the
// queue-wait IS the wake-up — the worker's documented delivery
// posture).
type slowWakeSender struct {
	*wakeFakeSender
	gate    chan struct{}
	mu      sync.Mutex
	entered int
}

func (s *slowWakeSender) Send(ctx context.Context, userID, workspaceID, sessionID, text string, opts session.SendOpts) (*session.Message, error) {
	s.mu.Lock()
	s.entered++
	s.mu.Unlock()
	<-s.gate // the busy subscriber holds the POST at its turn boundary
	return s.wakeFakeSender.Send(ctx, userID, workspaceID, sessionID, text, opts)
}

func (s *slowWakeSender) enteredCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.entered
}

// TestBoardSubscriptionWakeSurface_SubscriberSideArms pins the
// subscriber-side failure modes:
//
//   - the slow subscriber: the busy session queues the wake server-
//     side — the queue-wait is NOT an attempt burn (nothing books
//     while the POST waits), a second pass NEVER double-POSTs (the
//     in-flight mark + the attempt lease), and the release lands
//     exactly one message;
//   - the rate bound: a subscriber past its 60/h whole-burst budget
//     is skipped WITHOUT burning an attempt (the record stays due),
//     and a fresh budget delivers;
//   - the D6 re-wake cadence: session_hung is NOT terminal — the
//     edge survives every hang wake, so a persistent hang re-wakes
//     next window (the SSE re-fire cadence mirrored; the 2026-12-14
//     incident's silent-after-the-first-notification shape).
func TestBoardSubscriptionWakeSurface_SubscriberSideArms(t *testing.T) {
	t.Run("the busy subscriber queues server-side — the queue-wait IS the wake-up", func(t *testing.T) {
		h := newMatcherHarness(t)
		slow := &slowWakeSender{wakeFakeSender: h.sender, gate: make(chan struct{})}
		w := newBoardWakeWorker(boardWakeWorkerDeps{
			Store: h.outbox, DB: h.db, Sender: slow, Logger: h.lg,
		})
		require.NotNil(t, w)
		h.db.addEdge("task", "task-1", "ses-alpha", nil)
		h.db.mu.Lock()
		h.db.shorts["task:task-1"] = "tsk-crimson-finch-blooms"
		h.db.mu.Unlock()

		h.pub(stageEventFor("evt-1", "task-1", "in_progress", "failed"))
		h.requireRecordCount(t, 1, "the wake minted")

		w.pass(context.Background()) // the delivery goroutine enters the POST and blocks at the subscriber's turn boundary
		require.Eventually(t, func() bool { return slow.enteredCount() == 1 },
			3*time.Second, 5*time.Millisecond, "the POST entered (the queue-wait began)")

		// While the POST waits: NOTHING books — no attempt burned, the
		// record stays pending (no timeout layered on the queue-wait).
		time.Sleep(150 * time.Millisecond)
		recs := h.records(t)
		require.Len(t, recs, 1)
		assert.Equal(t, boardsubwake.StatusPending, recs[0].Status, "the queue-wait books nothing")
		attempts := 0
		if recs[0].Channel != nil {
			attempts = recs[0].Channel.Attempts
		}
		assert.Equal(t, 0, attempts, "the queue-wait is NOT an attempt burn")

		// A second pass during the wait: NEVER a double-POST (the
		// in-flight mark + the attempt lease).
		w.pass(context.Background())
		time.Sleep(150 * time.Millisecond)
		assert.Equal(t, 1, slow.enteredCount(), "the second pass did not spawn a second POST")
		assert.Equal(t, 0, h.sender.postCount(), "nothing landed while the subscriber was busy")

		// The subscriber's turn arrives: the queued wake lands — once.
		close(slow.gate)
		require.Eventually(t, func() bool {
			recs := h.records(t)
			return len(recs) == 1 && recs[0].Status == boardsubwake.StatusDelivered
		}, 3*time.Second, 10*time.Millisecond, "the released POST acked the record")
		assert.Equal(t, 1, h.sender.inboxCount("ses-alpha"), "exactly ONE message landed")
		assert.Equal(t, 1, h.sender.postCount(), "exactly ONE POST was made")
	})

	t.Run("the rate bound skips without burning an attempt", func(t *testing.T) {
		h := newMatcherHarness(t)
		limiter := newBoardWakeRateLimiter()
		w := newBoardWakeWorker(boardWakeWorkerDeps{
			Store: h.outbox, DB: h.db, Sender: h.sender, Limiter: limiter, Logger: h.lg,
		})
		require.NotNil(t, w)
		h.db.addEdge("task", "task-1", "ses-alpha", nil)
		h.db.mu.Lock()
		h.db.shorts["task:task-1"] = "tsk-crimson-finch-blooms"
		h.db.mu.Unlock()

		h.pub(stageEventFor("evt-1", "task-1", "in_progress", "failed"))
		h.requireRecordCount(t, 1, "the wake minted")

		// Exhaust the subscriber's 60/h whole-burst budget.
		for i := 0; i < int(boardWakeRateBurst); i++ {
			require.True(t, limiter.allow("ses-alpha"), "the burst is free until the 60th")
		}
		limited0 := boardWakeRateLimited.Value()
		w.pass(context.Background())
		time.Sleep(150 * time.Millisecond)
		assert.Equal(t, 0, h.sender.postCount(), "the bound held: no POST")
		recs := h.records(t)
		require.Len(t, recs, 1)
		attempts := 0
		if recs[0].Channel != nil {
			attempts = recs[0].Channel.Attempts
		}
		assert.Equal(t, 0, attempts, "the bound skips WITHOUT burning an attempt — the record stays due")
		assert.Greater(t, boardWakeRateLimited.Value(), limited0, "the skip is counted")

		// A fresh budget delivers (the storm amortizes, it never drops).
		w2 := newBoardWakeWorker(boardWakeWorkerDeps{
			Store: h.outbox, DB: h.db, Sender: h.sender, Logger: h.lg,
		})
		require.NotNil(t, w2)
		w2.pass(context.Background())
		require.Eventually(t, func() bool {
			recs := h.records(t)
			return len(recs) == 1 && recs[0].Status == boardsubwake.StatusDelivered
		}, 3*time.Second, 10*time.Millisecond, "the wake delivers once the budget frees")
	})

	t.Run("the D6 hang is NOT terminal — a persistent hang re-wakes next window", func(t *testing.T) {
		h := newMatcherHarness(t)
		h.db.addEdge("task", "task-1", "ses-manager", nil)
		h.db.mu.Lock()
		h.db.shorts["task:task-1"] = "tsk-crimson-finch-blooms"
		h.db.mu.Unlock()

		h.pub(sessionHungEvent("evt-hang-w1"))
		h.requireRecordCount(t, 1, "the first hang window woke the manager")
		h.pub(sessionHungEvent("evt-hang-w2"))
		h.requireRecordCount(t, 2, "the next window woke AGAIN — never silent after the first")
		for _, rec := range h.records(t) {
			exp := wakeExpectFor(kindSessionHung, rec.Subscriber)
			exp.eventID = rec.EventID // each window's own event id
			requireWakeIdentity(t, rec, exp)
		}
		assert.Equal(t, 1, fakeEdgeCount(h.db, "task-1"),
			"the hang wake dropped NO edge — a persistent hang re-wakes next window")
	})
}

// --- (3) the identity the subscriber READS ----------------------------------

// parsedWakeSentinel is the typed payload the composed body's
// sentinel line carries (the grammar's additive v1 shape).
type parsedWakeSentinel struct {
	Mode     string `json:"mode"`
	Entity   string `json:"entity"`
	EntityID string `json:"entityId"`
	From     string `json:"from,omitempty"`
	To       string `json:"to,omitempty"`
	Actor    *struct {
		Kind    string `json:"kind,omitempty"`
		Session string `json:"session,omitempty"`
	} `json:"actor,omitempty"`
	EventID string `json:"eventId"`
}

// parseWakeBody splits one composed wake into the typed sentinel
// payload and the prose (never substring-matched: the payload is
// json.Unmarshal'd and field-asserted).
func parseWakeBody(t *testing.T, text string) (parsedWakeSentinel, string) {
	t.Helper()
	const marker = "<!-- lsp:agent-message-v1 "
	i := strings.Index(text, marker)
	require.GreaterOrEqual(t, i, 0, "the body carries the agentmessage-v1 sentinel line")
	j := strings.Index(text, " -->")
	require.Greater(t, j, i, "the sentinel line is terminated")
	var sent parsedWakeSentinel
	require.NoError(t, json.Unmarshal([]byte(text[i+len(marker):j]), &sent),
		"the sentinel payload parses as the typed shape")
	return sent, text[j+4:]
}

// TestBoardSubscriptionWakeSurface_BodyIdentity pins the identity the
// subscriber actually READS: for every matrix kind the delivered body
// carries the typed sentinel payload (mode board-wake, entity = the
// story's kind, entityId = the agent-facing short id, from/to, the
// actor attribution, the event id) and the prose states the
// transition, the advisory contract, and the redelivery rule — the
// identity-less class's last mile (a wake that lands but cannot be
// acted on is the 2026-12-14 D6 incident's other half).
func TestBoardSubscriptionWakeSurface_BodyIdentity(t *testing.T) {
	cases := []struct {
		k          matrixKind
		phrase     string // the prose's transition phrase
		by         string // the prose's actor phrase
		actorKind  string
		actorSess  string
		from, to   string
		withDetail bool
	}{
		// The waking kinds only — the progress rows (the pending_input
		// literal, the non-terminus stage move) mint nothing under the
		// ONE wake set and are pinned zero-wake in the class matrix and
		// the pending-input episode.
		{kindQuestion, "question", "ses-actor", "system", "ses-actor", "", "question", false},
		{kindDone, "moved in_review → done", "ses-actor", "user", "ses-actor", "in_review", "done", false},
		{kindFailed, "moved in_progress → failed", "ses-actor", "user", "ses-actor", "in_progress", "failed", false},
		{kindSessionHung, "session_hung", "system", "system", "", "", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.phrase, func(t *testing.T) {
			h := newMatcherHarness(t)
			h.db.addEdge("task", "task-1", "ses-alpha", nil)
			h.db.mu.Lock()
			h.db.shorts["task:task-1"] = "tsk-crimson-finch-blooms"
			h.db.mu.Unlock()
			h.pub(matrixKindEvent(tc.k))
			h.requireRecordCount(t, 1, "the wake minted")

			text := composeBoardWake(h.records(t)[0])
			sent, prose := parseWakeBody(t, text)

			// The typed payload: every field the subscriber's parser
			// needs to act without a board read.
			assert.Equal(t, "board-wake", sent.Mode, "the sentinel mode")
			assert.Equal(t, "task", sent.Entity, "the entity kind")
			assert.Equal(t, "tsk-crimson-finch-blooms", sent.EntityID,
				"the agent-facing short id (the address the subscriber acts on)")
			assert.Equal(t, "evt-1", sent.EventID, "the stable event id (the redelivery key)")
			assert.Equal(t, tc.from, sent.From, "the transition's from")
			assert.Equal(t, tc.to, sent.To, "the transition's to")
			require.NotNil(t, sent.Actor, "the actor block is present")
			assert.Equal(t, tc.actorKind, sent.Actor.Kind)
			assert.Equal(t, tc.actorSess, sent.Actor.Session)

			// The prose: the transition, the actor, the advisory
			// contract, the redelivery rule.
			assert.Contains(t, prose, "BOARD WAKE: task tsk-crimson-finch-blooms "+tc.phrase+" (by "+tc.by+").",
				"the prose names the story, the transition, and the actor")
			assert.Contains(t, prose, "Event id: evt-1 (a repeat of this id is a redelivery — ignore it).",
				"the prose states the consumer-side dedup belt")
			if tc.withDetail {
				assert.Contains(t, prose,
					"hung worker session ses-hung-worker: busy 7354s, no message progress 7388s (notify-only)",
					"the D6 wake's detail line rides verbatim — the session identity and the hang facts, no board read")
			} else {
				assert.NotContains(t, prose, "hung worker session", "no detail where the event carries none")
			}
		})
	}
}
