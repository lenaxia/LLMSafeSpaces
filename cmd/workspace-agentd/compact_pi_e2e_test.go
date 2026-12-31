// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/stretchr/testify/require"
)

// compact_pi_e2e_test.go — #2222's compact-verb closure, the pi arm.
// The parity audit recorded pi's missing manual compaction as a
// "declared divergence" (seamclient.go's §1.5 citation); the pinned
// binary (v1.5.2, re-verified identical on the now-pinned v1.8.0)
// actually serves the compact RPC command
// (rpc-commands.md #compact) — synchronous, model-free (the session's
// current model summarizes), ABORTING any running turn first (pi's
// own AgentSession.compact: "Manual compaction never retries or
// continues the interrupted agent turn"). The born-red pins hold the
// three behaviors the story's ACs name:
//
//   - an idle target TRIGGERS compaction: the compact command reaches
//     the pinned child and the tool answers "compacted";
//   - a BUSY target answers "scheduled" — the opencode response shape
//     (the parity the mid-turn self-compact demands: the worker
//     calling llmsafespaces_compact on ITSELF is the busy session) —
//     and the boundary watcher (compact_pi_boundary.go) fires the
//     compact command at the observed idle transition: the turn ends,
//     the compaction runs, exactly ONCE (dedup), never while busy
//     (the fire would abort the running turn — the claret-persimmon
//     lesson at the new layer: the promise is real because the wait
//     is real);
//   - a model override is refused (pi has no per-compaction model).
//
// plus the ACTION arm: the pi actor's Compact routes the ONE
// mechanism (compactSession) — the frontend /compact works on a pi
// pod exactly as on an opencode pod, busy verdict included (both arms
// answer the frozen empty CompactResult and schedule the boundary
// fire). The opencode legs of every behavior stay pinned by
// compact_action_e2e_test.go (byte-identical mechanics — the parity
// pin).

// seamPiBusyMap is the FLIPPABLE busy truth: the tests hold the handle
// and swap the map mid-wait (busy → idle = the turn ended; the entry
// gone = the session was deleted). The boundary watcher polls this
// same source through the seam client, so a flip is exactly what the
// harness-attested idle transition looks like from agentd. A STATIC
// busy map is the zero-flip degenerate case (set once, never swapped).
type seamPiBusyMap struct {
	mu sync.Mutex
	m  map[string]string
}

func (b *seamPiBusyMap) set(statuses map[string]string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.m = statuses
}

func (b *seamPiBusyMap) snapshot() map[string]string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.m
}

// withSeamPiBusyFn injects a live busy-truth source (the closure the
// seam client's GetSessionStatuses re-reads per poll — the watcher's
// status channel). The source rides the caller's context (the
// bounded-read posture — a dialing read honors the cancellation).
func withSeamPiBusyFn(t *testing.T, fn func(ctx context.Context) map[string]string) {
	t.Helper()
	setSeamPiBusyStatuses(fn)
	t.Cleanup(func() { setSeamPiBusyStatuses(nil) })
}

// withSeamPiFreshStatuses swaps the boundary watcher's FRESH probe
// (the fire gate's live busy check — compact_pi_boundary.go) for a
// test source. The production default is one control-socket round
// trip (the supervisor's live aggregator); the fixture runs no
// control socket, so every fire-expecting pin installs a flippable
// stub here — the veto pins (fresh stays busy, or the probe fails)
// exercise the fail-closed arm the production default would take on a
// socket miss.
func withSeamPiFreshStatuses(t *testing.T, fn func(context.Context) (map[string]string, error)) {
	t.Helper()
	old := piFreshSessionStatuses
	piFreshSessionStatuses = fn
	t.Cleanup(func() { piFreshSessionStatuses = old })
}

// piFakeCompactCount counts the compact commands the pinned child
// recorded for one session (the cmdlog's evidence — one line per
// received command).
func piFakeCompactCount(fixture, sid string) int {
	n := 0
	for _, l := range piFakeLines(filepath.Join(fixture, "cmds", sid+".cmds")) {
		if l == "compact" {
			n++
		}
	}
	return n
}

// TestMCPCompact_PiHarness_Compacts pins the tool's core promise on
// a pi pod: an idle session's compact RUNS. The compact command must
// reach the pinned child (the fake records one "compact" line per
// command) and the tool must answer the synchronous verdict.
// Born-red on the declared-divergence posture: the capability probe
// refused at compactSession entry ("this harness has no compaction
// verb") — the bare error the live report carried.
func TestMCPCompact_PiHarness_Compacts(t *testing.T) {
	srv, fixture := piSeamFixture(t)
	piSeamWriteSessionFile(t, fixture, "pincompact1", "Pin Compact Title", "hello from compact pin", "the compact pin reply")

	out, err := mcpCompact(context.Background(), "seam-pin-pw", "pincompact1", "")
	require.NoError(t, err, "compact must drive pi's compact command (was: the bare no-verb refusal)")
	require.Contains(t, out, `"status":"compacted"`, "an idle pi target compacts synchronously — the response envelope arrives after the summarization")

	// The compact command reached the pinned child.
	require.Eventually(t, func() bool {
		return piFakeCompactCount(fixture, "pincompact1") == 1
	}, 10*time.Second, 50*time.Millisecond, "the compact command must reach the pinned child")
	_ = srv
}

// TestMCPCompact_PiHarness_BusySchedulesAndFiresAtBoundary is the
// born-red pin the task names: a busy pi session receives
// llmsafespaces_compact, answers "scheduled" (the opencode response
// shape — never the call-time refusal this closure used to give, the
// refusal that always failed the mid-turn self-compact because the
// worker IS the busy session), the turn ends (the busy truth flips to
// idle), and the compaction fires and succeeds. The omitted-session_id
// form (the worker compacting ITSELF) resolves the single busy
// session and answers the same shape. A second compact while one is
// queued returns the same "scheduled" WITHOUT double-firing (dedup),
// and no compact command may hit the wire while the target is busy —
// pi's compact aborts the running turn, so the fire waits for the
// harness-attested idle.
func TestMCPCompact_PiHarness_BusySchedulesAndFiresAtBoundary(t *testing.T) {
	srv, fixture := piSeamFixture(t)
	piSeamWriteSessionFile(t, fixture, "pincompact2", "Pin Busy Title", "hello from busy pin", "the busy pin reply")
	busy := &seamPiBusyMap{m: map[string]string{"pincompact2": "busy"}}
	withSeamPiBusyFn(t, func(_ context.Context) map[string]string { return busy.snapshot() })
	// The fire gate's fresh probe, stubbed flippable (the fixture runs
	// no control socket — the production default would fail-closed and
	// hold the fire forever, which is the SAFE posture the veto pins
	// exercise).
	withPhrases(t, "pincompact2")
	fresh := &seamPiBusyMap{m: map[string]string{"pincompact2": "busy"}}
	withSeamPiFreshStatuses(t, func(context.Context) (map[string]string, error) {
		return fresh.snapshot(), nil
	})

	// The self-compact shape first: no session_id, exactly one busy
	// session (this caller's own) — resolves to the busy target.
	out, err := mcpCompact(context.Background(), "seam-pin-pw", "", "")
	require.NoError(t, err, "a busy pi target must answer scheduled (the worker compacting ITSELF is the busy session)")
	require.Contains(t, out, `"status":"scheduled"`, "the busy branch answers the opencode response shape")
	require.Contains(t, out, `"detail":"session is busy (likely your current turn); compaction runs when the current turn ends"`,
		"the scheduled detail is the opencode shape — same envelope, same promise")
	require.Contains(t, out, `"session_id":"`+testPhrase("pincompact2")+`"`, "the omitted-session_id form resolved the single busy session (the self-compact), rendered as its phrase")

	// Dedup: a second compact while one is queued answers the same
	// "scheduled" and arms nothing.
	out, err = mcpCompact(context.Background(), "seam-pin-pw", "pincompact2", "")
	require.NoError(t, err, "a second compact while one is queued answers the same scheduled shape")
	require.Contains(t, out, `"status":"scheduled"`, "the dedup verdict is the same answer — only the fire is deduped")

	// While the target stays busy, NOTHING hits the wire (pi's compact
	// aborts the running turn; the watcher must not fire at it).
	require.Never(t, func() bool {
		return piFakeCompactCount(fixture, "pincompact2") > 0
	}, 500*time.Millisecond, 50*time.Millisecond, "no compact command may be issued against a busy pi target")

	// The turn ends: the status bridge flips to idle — snapshot AND
	// fresh authority (the queued compaction's fire gate reads the
	// fresh one) — and the queued compaction fires and succeeds.
	busy.set(map[string]string{"pincompact2": "idle"})
	fresh.set(map[string]string{"pincompact2": "idle"})
	require.Eventually(t, func() bool {
		return piFakeCompactCount(fixture, "pincompact2") == 1
	}, 10*time.Second, 100*time.Millisecond, "the queued compaction must fire when the session transitions to idle")
	require.Never(t, func() bool {
		return piFakeCompactCount(fixture, "pincompact2") > 1
	}, 500*time.Millisecond, 50*time.Millisecond, "the deduped queue fires exactly once")
	require.Eventually(t, func() bool { return !piBoundaryCompactQueued("pincompact2") },
		5*time.Second, 100*time.Millisecond, "the registry slot frees once the boundary compaction fired")
	_ = srv
}

// TestMCPCompact_PiHarness_BusyDeletedDropsQueue pins the deletion
// edge on the real seam binding: the queued watcher must clean itself
// up (no fire, registry slot freed) when the session leaves the busy
// authority's map — the session was deleted; a fire against it has no
// target and the queue is void.
func TestMCPCompact_PiHarness_BusyDeletedDropsQueue(t *testing.T) {
	srv, fixture := piSeamFixture(t)
	piSeamWriteSessionFile(t, fixture, "pincompact4", "Pin Gone Title", "hello from gone pin", "the gone pin reply")
	busy := &seamPiBusyMap{m: map[string]string{"pincompact4": "busy"}}
	withSeamPiBusyFn(t, func(_ context.Context) map[string]string { return busy.snapshot() })

	_, err := mcpCompact(context.Background(), "seam-pin-pw", "pincompact4", "")
	require.NoError(t, err, "the busy branch schedules")
	require.True(t, piBoundaryCompactQueued("pincompact4"), "the watcher is queued")

	// The session is deleted: its entry leaves the status map.
	busy.set(map[string]string{})
	require.Eventually(t, func() bool { return !piBoundaryCompactQueued("pincompact4") },
		5*time.Second, 100*time.Millisecond, "the watcher must clean up when the session leaves the status bridge")
	require.Never(t, func() bool {
		return piFakeCompactCount(fixture, "pincompact4") > 0
	}, 500*time.Millisecond, 50*time.Millisecond, "no compact may fire for a deleted session")
	_ = srv
}

// TestMCPCompact_PiHarness_ModelOverrideRefused pins the tool's model
// parameter on pi: pi's compact takes no model (the session's current
// model summarizes), and a set_model+compact dance would move the
// WHOLE session to the override model and keep it there — a side
// effect the caller never asked for. The override is refused with the
// actionable verdict, never silently dropped, never approximated.
func TestMCPCompact_PiHarness_ModelOverrideRefused(t *testing.T) {
	srv, fixture := piSeamFixture(t)
	piSeamWriteSessionFile(t, fixture, "pincompact3", "Pin Model Title", "hello from model pin", "the model pin reply")

	_, err := mcpCompact(context.Background(), "seam-pin-pw", "pincompact3", "p/vision")
	require.Error(t, err, "a model override must be refused on pi (pi has no per-compaction model)")
	require.Contains(t, err.Error(), "session's current model", "the refusal names pi's real behavior")
	require.Contains(t, err.Error(), "omit model", "the refusal is actionable")

	require.Never(t, func() bool {
		for _, l := range piFakeLines(filepath.Join(fixture, "cmds", "pincompact3.cmds")) {
			if l == "compact" || l == "set_model" {
				return true
			}
		}
		return false
	}, 500*time.Millisecond, 50*time.Millisecond, "neither compact nor set_model may hit the wire under a refused override")
	_ = srv
}

// TestPiActionSurface_DeclaresCompact pins the boot capability
// report: the pi authority declares action.compact (the gate at
// Authority.Act answers notSupported for undeclared verbs — the
// frontend /compact would 501 without this row).
func TestPiActionSurface_DeclaresCompact(t *testing.T) {
	require.Contains(t, piActionSurface(), abiv1.ActionType_ACTION_TYPE_COMPACT,
		"the pi authority must declare action.compact (the #2222 compact-verb closure)")
}

// TestPiActorAct_Compact_RoutesTheOneMechanism pins the ACTION arm's
// full chain on the production wiring: Authority.Act (the capability
// gate that 501'd before the surface carried COMPACT) → the pi
// actor's Compact arm → compactSession's pi path → the bridge → the
// pinned child's compact command. The same ONE mechanism the MCP tool
// rides — the #2145 rule, now both harnesses.
func TestPiActorAct_Compact_RoutesTheOneMechanism(t *testing.T) {
	authority, _, fixture, _ := piAuthorityFixture(t)
	sid := "pinactcompact1"
	piAuthSessionFile(t, fixture, sid)
	piAuthEntriesFor(t, fixture, sid, "Hi", "compact reply")

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res, err := authority.Act(ctx, connect.NewRequest(&abiv1.ActionRequest{
		SessionId: sid,
		Action:    &abiv1.ActionRequest_Compact{Compact: &abiv1.CompactAction{}},
	}))
	require.NoError(t, err, "the compact action must execute on pi (was: notSupported at the capability gate)")
	require.NotNil(t, res.Msg.GetCompact())

	// The ONE mechanism drove the child: compact landed on the wire
	// under the addressed session id.
	require.Eventually(t, func() bool {
		cmds := strings.Join(piFakeLines(filepath.Join(fixture, "cmds", sid+".cmds")), "\n")
		return strings.Contains(cmds, "compact")
	}, 10*time.Second, 50*time.Millisecond, "the compact command must reach the pinned child through the actor's route")
}

// TestPiActorAct_Compact_BusyMatchesOpenCodeRoute pins the ACT
// route's busy verdict (review r1 finding, re-pinned at the scheduled
// parity): the actor arm answers the frozen empty CompactResult —
// exactly the opencode act arm's shape for a busy target (both arms
// discard the "scheduled" status; the frontend /compact succeeds and
// the compaction runs at the boundary) — never an Act error, never a
// fire at the busy target. The turn ends (the busy truth flips) and
// the compact command lands exactly once.
func TestPiActorAct_Compact_BusyMatchesOpenCodeRoute(t *testing.T) {
	authority, _, fixture, _ := piAuthorityFixture(t)
	require.NotNil(t, authority)

	sid := "pinactbusy1"
	piAuthSessionFile(t, fixture, sid)
	piAuthEntriesFor(t, fixture, sid, "Hi", "busy refusal reply")

	// The busy truth the seam client reads (the injected
	// harness-status snapshot — the design-0055 busy authority), held
	// flippable: the turn ends when the test swaps it to idle. The
	// fire gate's fresh probe is stubbed the same way (the fixture
	// runs no control socket).
	busy := &seamPiBusyMap{m: map[string]string{sid: "busy"}}
	withSeamPiBusyFn(t, func(_ context.Context) map[string]string { return busy.snapshot() })
	fresh := &seamPiBusyMap{m: map[string]string{sid: "busy"}}
	withSeamPiFreshStatuses(t, func(context.Context) (map[string]string, error) {
		return fresh.snapshot(), nil
	})

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res, err := authority.Act(ctx, connect.NewRequest(&abiv1.ActionRequest{
		SessionId: sid,
		Action:    &abiv1.ActionRequest_Compact{Compact: &abiv1.CompactAction{}},
	}))
	require.NoError(t, err, "a busy target answers the frozen empty CompactResult — the opencode act arm's exact shape")
	require.NotNil(t, res.Msg.GetCompact(), "the ABI's compact result is the frozen empty member (the observable compaction is the boundary fire)")

	// Nothing fires at the busy target.
	require.Never(t, func() bool {
		return piFakeCompactCount(fixture, sid) > 0
	}, 500*time.Millisecond, 50*time.Millisecond, "no compact may reach the child while the target is busy")

	// The turn ends: both channels flip to idle and the queued boundary
	// compaction fires.
	busy.set(map[string]string{sid: "idle"})
	fresh.set(map[string]string{sid: "idle"})
	require.Eventually(t, func() bool {
		return piFakeCompactCount(fixture, sid) == 1
	}, 10*time.Second, 100*time.Millisecond, "the boundary compaction must fire when the actor-scheduled wait sees idle")
	require.Eventually(t, func() bool { return !piBoundaryCompactQueued(sid) },
		5*time.Second, 100*time.Millisecond, "the registry slot frees once the boundary compaction fired")
}

// TestMCPCompact_PiHarness_FreshProbeVetoesStaleSnapshotIdle pins the
// r1 review finding (pi-boundary-stale-snapshot-fire) at the real seam:
// the snapshot channel flips to idle (the settle landed in the ~5s-stale
// cache) while a NEW prompt is already running (the fresh authority —
// the supervisor's live aggregator — still says busy). The fire gate
// must VETO the fire: the stale snapshot's idle is not evidence enough
// to abort a live turn. When the fresh authority goes idle too, the
// queue fires exactly once.
func TestMCPCompact_PiHarness_FreshProbeVetoesStaleSnapshotIdle(t *testing.T) {
	srv, fixture := piSeamFixture(t)
	piSeamWriteSessionFile(t, fixture, "pincompact5", "Pin Stale Title", "hello from stale pin", "the stale pin reply")
	busy := &seamPiBusyMap{m: map[string]string{"pincompact5": "busy"}}
	withSeamPiBusyFn(t, func(_ context.Context) map[string]string { return busy.snapshot() })
	fresh := &seamPiBusyMap{m: map[string]string{"pincompact5": "busy"}}
	withSeamPiFreshStatuses(t, func(context.Context) (map[string]string, error) {
		return fresh.snapshot(), nil
	})

	_, err := mcpCompact(context.Background(), "seam-pin-pw", "pincompact5", "")
	require.NoError(t, err, "the busy branch schedules")
	require.True(t, piBoundaryCompactQueued("pincompact5"), "the watcher is queued")

	// The stale snapshot says idle; a new turn is ALREADY running (the
	// fresh authority says busy). No fire: the veto holds.
	busy.set(map[string]string{"pincompact5": "idle"})
	require.Never(t, func() bool {
		return piFakeCompactCount(fixture, "pincompact5") > 0
	}, 500*time.Millisecond, 50*time.Millisecond,
		"a stale-snapshot idle must NOT green-light the fire while the fresh authority says busy — pi's compact would abort the just-started turn")

	// The fresh authority goes idle (the new turn ends): NOW the queue
	// fires, exactly once.
	fresh.set(map[string]string{"pincompact5": "idle"})
	require.Eventually(t, func() bool {
		return piFakeCompactCount(fixture, "pincompact5") == 1
	}, 10*time.Second, 100*time.Millisecond, "the fire lands once the FRESH authority confirms idle")
	require.Eventually(t, func() bool { return !piBoundaryCompactQueued("pincompact5") },
		5*time.Second, 100*time.Millisecond, "the registry slot frees once the boundary compaction fired")
	_ = srv
}

// withPiCallBudgets tightens both child-side RPC budgets for one test
// (restoring the production values after): the piStdinWriteTimeout
// precedent — vars so the budget pins run at test scale instead of the
// production 30s/10m windows.
func withPiCallBudgets(t *testing.T, fast, compact time.Duration) {
	t.Helper()
	oldFast, oldCompact := piCallTimeout, piCompactCallTimeout
	piCallTimeout, piCompactCallTimeout = fast, compact
	t.Cleanup(func() {
		piCallTimeout, piCompactCallTimeout = oldFast, oldCompact
	})
}

// TestMCPCompact_PiHarness_SlowCompactionSurvivesTheCall pins the
// 2026-12-11 live incident's mechanism at test scale: pi's compact
// response envelope arrives only after the summarization LLM turn
// completes (57s measured live on a full-context session), so the
// child-side default RPC budget — sized for state probes — killed the
// call at 30s while pi finished the compaction three seconds later.
// The compact command must run on the compaction-sized budget: a
// response slower than the fast budget (400ms here vs the tightened
// 80ms probe budget) still answers "compacted".
func TestMCPCompact_PiHarness_SlowCompactionSurvivesTheCall(t *testing.T) {
	srv, fixture := piSeamFixture(t, "PI_FAKE_DELAY_CMD=compact", "PI_FAKE_DELAY_MS=400")
	piSeamWriteSessionFile(t, fixture, "pinslowcompact", "Pin Slow Compact", "hello from slow pin", "the slow pin reply")
	withPiCallBudgets(t, 80*time.Millisecond, 3*time.Second)

	out, err := mcpCompact(context.Background(), "seam-pin-pw", "pinslowcompact", "")
	require.NoError(t, err,
		"a compaction slower than the probe budget must survive — the compact envelope is a full LLM turn, not a state probe (live: 57s vs the 30s default)")
	require.Contains(t, out, `"status":"compacted"`,
		"the synchronous verdict answers after the summarization completes")
	require.Equal(t, 1, piFakeCompactCount(fixture, "pinslowcompact"),
		"exactly one compact command reached the child")
	_ = srv
}

// TestMCPCompact_PiHarness_FastCommandsKeepProbeBudget pins the
// contrast arm: only compact is promoted. A fast-verdict command
// (set_session_name — the rename surface's verb) whose answer is
// slower than the tightened probe budget still fails AT that budget;
// the probe-class default is unchanged for every non-compact command.
func TestMCPCompact_PiHarness_FastCommandsKeepProbeBudget(t *testing.T) {
	srv, fixture := piSeamFixture(t, "PI_FAKE_DELAY_CMD=set_session_name", "PI_FAKE_DELAY_MS=400")
	piSeamWriteSessionFile(t, fixture, "pinfastbudget", "Pin Fast Budget", "hello from fast pin", "the fast pin reply")
	withPiCallBudgets(t, 80*time.Millisecond, 3*time.Second)

	err := seamClientWithPassword("seam-pin-pw").SessionRename(context.Background(), "pinfastbudget", "Renamed Too Slow")
	require.Error(t, err,
		"a slow non-compact answer still fails at the probe budget — the promotion is compact-only")
	require.Contains(t, err.Error(), "deadline exceeded",
		"the failure is the child-side probe budget (the same verdict class the live incident's compact carried pre-fix)")
	_ = srv
	_ = fixture
}

// TestMCPCompact_PiHarness_BenignVerdictsAnswerCompacted pins the
// incident's second act: after the (silently) completed compaction, a
// retry gets pi's success:false "Already compacted" — which must
// answer the goal-state verdict ("compacted"), never the 502-class
// error the pre-fix seam surfaced. Same for "Nothing to compact
// (session too small)".
func TestMCPCompact_PiHarness_BenignVerdictsAnswerCompacted(t *testing.T) {
	for _, verdict := range []string{"Already compacted", "Nothing to compact (session too small)"} {
		t.Run(verdict, func(t *testing.T) {
			srv, fixture := piSeamFixture(t, "PI_FAKE_COMPACT_VERDICT="+verdict)
			piSeamWriteSessionFile(t, fixture, "pinbenign", "Pin Benign Compact", "hello from benign pin", "the benign pin reply")

			out, err := mcpCompact(context.Background(), "seam-pin-pw", "pinbenign", "")
			require.NoError(t, err,
				"pi's %q verdict means the compaction postcondition already holds — a retry must succeed, not 502", verdict)
			require.Contains(t, out, `"status":"compacted"`,
				"the goal-state verdict is the answer (the session IS compacted)")
			require.Equal(t, 1, piFakeCompactCount(fixture, "pinbenign"),
				"the compact command reached the child — the verdict is pi's answer")
			_ = srv
		})
	}
}

// TestMCPCompact_PiHarness_NoModelSelectedStaysError pins the
// refusal family that stays a failure: "No model selected" names a
// real defect (no current model to summarize with) — the caller must
// see it.
func TestMCPCompact_PiHarness_NoModelSelectedStaysError(t *testing.T) {
	srv, fixture := piSeamFixture(t, "PI_FAKE_COMPACT_VERDICT=No model selected")
	piSeamWriteSessionFile(t, fixture, "pinnomodel", "Pin No Model", "hello from no-model pin", "the no-model pin reply")

	_, err := mcpCompact(context.Background(), "seam-pin-pw", "pinnomodel", "")
	require.Error(t, err, "an actionable refusal stays an error")
	require.Contains(t, err.Error(), "No model selected", "pi's own text surfaces verbatim")
	_ = srv
}
