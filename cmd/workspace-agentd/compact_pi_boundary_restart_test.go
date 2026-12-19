// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// compact_pi_boundary_restart_test.go — the pi boundary queue's
// restart-mid-compaction pins (the B5 §2 restart clause's production
// seam): "a restart mid-compaction resumes-or-fails TYPED (never a
// half-compaction silently presented as history)".
//
// VERIFIED PRODUCTION BEHAVIOR (this file pins it, gap included):
//
//   - The boundary queue is PROCESS-LOCAL. piBoundaryCompacts.pending
//     is a package var (compact_pi_boundary.go: "package-level because
//     the queue outlives the tool invocation" — but not the PROCESS),
//     the watcher is a bare goroutine, and NOTHING in the boot path
//     re-arms a queued compaction (the structural pin below holds the
//     boot files to that absence). A restart between the "scheduled"
//     answer and the boundary fire loses the compact SILENTLY: the
//     loss is neither resumed nor failed typed — no record lands, no
//     verdict is written anywhere. On the never-a-half-compaction
//     clause the behavior is honest (nothing was presented as
//     history), but on the resumes-or-fails-TYPED clause it is a GAP:
//     the arm's typed disposition does not hold for pi's pre-fire
//     window (up to piBoundaryCompactTimeout, 10 minutes). The
//     scripted harness models the honest version of this exit — the
//     machinery CAN speak, and its typed exit is pinned by
//     tests/harness/compaction/restart_test.go; the defect is that on
//     a real process death nothing is left alive to speak.
//
//   - The opencode leg does NOT have this gap: the summarize/compact
//     queues SERVER-SIDE (V1 POST /session/{id}/summarize; 2.x POST
//     /api/session/{id}/compact enqueue + await — loopback_v2.go), so
//     the promise keeps itself across the agentd process death and the
//     compaction completes with the typed record on re-attach. That
//     resume disposition is pinned by the suite's restart arm
//     (TestScriptedHarness_ServerSideQueue_RestartMidCompactionResumes).
//
//   - What DOES hold today, and is pinned here: the slot lifecycle is
//     finite (every watcher exit frees the registry slot), so a
//     post-restart compact RE-SCHEDULES cleanly and completes at the
//     boundary — the operator's resume path, and the one arm the B5
//     restart clause can already rely on for pi.
//
// If a durable pending-compaction record + boot re-arm/typed-fail ever
// lands, the gap pin below flips red BY DESIGN and is rewritten as the
// resume-or-typed-failure pin.

// waitFor polls a condition until it holds or the bound expires (the
// watcher's exit paths are asynchronous; the pins read their aftermath
// through the registry).
func waitFor(bound time.Duration, cond func() bool) {
	deadline := time.Now().Add(bound)
	for !cond() {
		if time.Now().After(deadline) {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// TestPiBoundaryCompact_ProcessDeathLosesTheQueueSilently pins the
// CURRENT production behavior across the machinery's death: the queue
// dies with the process (the bounded watcher exit is the in-process
// death stand-in — the exit path that at least gets to speak), the
// later idle transition fires NOTHING, and the loss surfaces nowhere.
// The second half pins the arm that DOES hold: the freed slot
// re-schedules, and the fresh compact completes at the boundary.
func TestPiBoundaryCompact_ProcessDeathLosesTheQueueSilently(t *testing.T) {
	st := &staticStatus{m: map[string]string{"s1": "busy"}}
	// atomic: the fire closures run on the watcher goroutine (the
	// schedule spawns one; the pins read the count from the test
	// goroutine) — a plain int is a data race under -race (CI caught
	// exactly that on r1: write in pollOnce's fire, read in waitFor).
	var fired atomic.Int32
	// The death stand-in: a watcher whose whole life is bounded — it
	// exits on its own timeout and releases the slot. On a REAL process
	// death not even the exit happens (the goroutine dies mid-poll,
	// never logging) — that is the gap this pin documents.
	w := piBoundaryWatcher{
		status:  st.read,
		fresh:   (&staticStatus{m: map[string]string{"s1": "idle"}}).read,
		fire:    func(context.Context) error { fired.Add(1); return nil },
		poll:    5 * time.Millisecond,
		timeout: 30 * time.Millisecond,
	}

	require.True(t, schedulePiBoundaryCompact(context.Background(), "s1", w),
		"the boundary queue arms for a fresh session")
	require.True(t, piBoundaryCompactQueued("s1"), "the registry slot is held while the watcher waits")

	// The machinery dies: the watcher exits (bounded) and the slot
	// frees. The queue's promise died with it.
	waitFor(500*time.Millisecond, func() bool { return !piBoundaryCompactQueued("s1") })
	require.False(t, piBoundaryCompactQueued("s1"), "the slot frees on the machinery's exit — the registry holds no durable record of the lost queue")

	// The post-restart world: the session settles idle. NOTHING re-drives
	// the lost queue — no boot re-arm, no watchdog sweep, no typed
	// verdict anywhere. The compaction silently never happens.
	st.set(map[string]string{"s1": "idle"})
	time.Sleep(150 * time.Millisecond) // many polls' worth of a watcher that no longer exists
	require.Equal(t, int32(0), fired.Load(),
		"THE GAP: the idle transition the queue was armed for arrived after the machinery's death — and nothing fired, nothing failed typed, nothing recorded. The scheduled compact was lost silently (the B5 restart clause's resumes-or-fails-TYPED arm does not hold for pi's pre-fire window; never-a-half-compaction-as-history does hold — nothing was presented)")

	// The arm that DOES hold: a fresh compact re-schedules cleanly (the
	// slot lifecycle is finite) and completes at the boundary — the
	// operator's post-restart resume path.
	w2 := piBoundaryWatcher{
		status:  st.read,
		fresh:   (&staticStatus{m: map[string]string{"s1": "idle"}}).read,
		fire:    func(context.Context) error { fired.Add(1); return nil },
		poll:    5 * time.Millisecond,
		timeout: 2 * time.Second,
	}
	require.True(t, schedulePiBoundaryCompact(context.Background(), "s1", w2),
		"the freed slot re-schedules — a post-restart compact queues fresh (the dedup registry's process-local truth)")
	waitFor(2*time.Second, func() bool { return fired.Load() == 1 })
	require.Equal(t, int32(1), fired.Load(), "the post-restart compact fires exactly once at the fresh-confirmed idle (the dead watcher's queue never fired — this fire is the re-schedule's)")
	waitFor(500*time.Millisecond, func() bool { return !piBoundaryCompactQueued("s1") })
	require.False(t, piBoundaryCompactQueued("s1"), "the re-queue's slot frees after the fire — no slot leaks into the next test")
}

// TestPiBoundaryCompact_NoBootReArm_PinsTheGap is the structural half
// of the gap pin: the registry is armed ONLY by the compact verb's
// busy branch, and NO boot path touches it — a restart re-arms nothing
// and writes no typed verdict for the queues the dead process held.
// The contains-absence assertions force any future durable-queue work
// to change this pin consciously (and with it the behavioral gap pin
// above).
func TestPiBoundaryCompact_NoBootReArm_PinsTheGap(t *testing.T) {
	bootFiles := []string{"bootstrap.go", "boot_harness.go", "main.go"}
	for _, f := range bootFiles {
		src, err := os.ReadFile(f)
		require.NoError(t, err)
		require.NotContains(t, string(src), "schedulePiBoundaryCompact",
			"%s: the boot path must not re-arm boundary compactions while the queue is process-local — a re-arm without a durable record + typed disposition would re-fire compactions the restarted session may no longer want, silently", f)
		require.NotContains(t, string(src), "piBoundaryCompacts",
			"%s: the boot path must not touch the boundary registry (nothing durable backs it — a boot read would be reading nothing)", f)
	}

	// The registry's own file states the process-local lifetime
	// plainly; the honest exit paths (typed logs) and the deletion
	// drop (the restart-emptied snapshot's in-process analog) are the
	// machinery contract the scripted restart arm pins.
	bndSrc, err := os.ReadFile("compact_pi_boundary.go")
	require.NoError(t, err)
	require.Contains(t, string(bndSrc), "package-level because the queue\n// outlives the tool invocation that armed it",
		"the registry's lifetime comment must keep naming the real bound (the tool invocation, not the process) — the doc is where the next reader learns the queue is process-local")
	require.Contains(t, string(bndSrc), "a restart-emptied snapshot",
		"the deletion arm must keep naming the restart-emptied snapshot — the in-process analog of the restart the scripted arm pins")
}
