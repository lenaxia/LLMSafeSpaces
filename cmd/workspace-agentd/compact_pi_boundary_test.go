// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// compact_pi_boundary_test.go — the boundary watcher's unit pins
// (compact_pi_boundary.go): the edge cases the busy branch's
// "scheduled" promise rests on, scripted straight against the waiter's
// three-func surface (snapshot status / fresh probe / fire) — the real
// seam binding is pinned end-to-end by compact_pi_e2e_test.go's
// fixture tests. Fast cadence (poll/timeout overrides) keeps every pin
// deterministic; the production constants are the package defaults the
// zero values fall back to.

// scriptedStatus feeds the waiter a fixed SEQUENCE of reads — one map
// popped per call — so the pins drive the snapshot channel's
// observation reads precisely.
type scriptedStatus struct {
	mu     sync.Mutex
	reads  []map[string]string
	calls  int
	onCall func(n int)
}

func (s *scriptedStatus) read(_ context.Context) (map[string]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if s.onCall != nil {
		s.onCall(s.calls)
	}
	if len(s.reads) == 0 {
		return nil, errors.New("scripted status exhausted")
	}
	next := s.reads[0]
	s.reads = s.reads[1:]
	return next, nil
}

// staticStatus answers one fixed map every read.
type staticStatus struct {
	m      map[string]string
	err    error
	mu     sync.Mutex
	served int
}

func (s *staticStatus) read(_ context.Context) (map[string]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.served++
	return s.m, s.err
}

func (s *staticStatus) set(m map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m = m
}

// TestPiBoundaryWaiter_FiresAtObservedIdle is the born-red core: busy,
// busy, idle (observed) → the fresh probe agrees (idle) → exactly ONE
// fire, logged, and the wait ENDS (no further polls).
func TestPiBoundaryWaiter_FiresAtObservedIdle(t *testing.T) {
	st := &scriptedStatus{reads: []map[string]string{
		{"s1": "busy"},
		{"s1": "busy"},
		{"s1": "idle"},
	}}
	fresh := &staticStatus{m: map[string]string{"s1": "idle"}}
	var fired int
	w := piBoundaryWatcher{
		status:  st.read,
		fresh:   fresh.read,
		fire:    func(context.Context) error { fired++; return nil },
		poll:    5 * time.Millisecond,
		timeout: 2 * time.Second,
	}
	w.wait(context.Background(), "s1")
	require.Equal(t, 1, fired, "the compact fires exactly once at the fresh-confirmed idle transition")
	// The wait ended: no further snapshot reads past the fire.
	st.mu.Lock()
	calls := st.calls
	st.mu.Unlock()
	require.Equal(t, 3, calls, "the waiter stops polling after the fire")
}

// TestPiBoundaryWaiter_RePromptBeforeFire pins the re-prompt edge: the
// session went idle (snapshot observation) but a NEW prompt landed
// before the compact fired — the FRESH probe says busy (the live
// authority already saw the turn start) — the waiter must NOT fire; it
// keeps watching, and a later idle observation (fresh-confirmed) fires
// exactly once, only AFTER the busy probe was read (the fire's
// read-count is the direct semantic: firing at the first observation —
// the mutation — reads 2, not 3).
func TestPiBoundaryWaiter_RePromptBeforeFire(t *testing.T) {
	st := &scriptedStatus{reads: []map[string]string{
		{"s1": "busy"},
		{"s1": "idle"}, // observation
		{"s1": "idle"}, // second observation
	}}
	fresh := &scriptedStatus{reads: []map[string]string{
		{"s1": "busy"}, // a new prompt landed — NO fire
		{"s1": "idle"}, // the later transition holds
	}}
	var fired, firedAtCalls int
	w := piBoundaryWatcher{
		status: st.read,
		fresh:  fresh.read,
		fire: func(context.Context) error {
			fired++
			st.mu.Lock()
			firedAtCalls = st.calls
			st.mu.Unlock()
			return nil
		},
		poll:    5 * time.Millisecond,
		timeout: 2 * time.Second,
	}
	w.wait(context.Background(), "s1")
	require.Equal(t, 1, fired, "the pre-fire fresh busy probe defers the fire — the new turn is never aborted")
	require.Equal(t, 3, firedAtCalls, "the fire happened only after the busy probe vetoed once and a fresh-confirmed idle followed — never at the first observation")
}

// TestPiBoundaryWaiter_FreshProbeVetoesStaleSnapshotIdle is the r1
// review's pinned scenario (finding pi-boundary-stale-snapshot-fire):
// the SNAPSHOT channel says idle (it lags — the readiness loop's ~5s
// cache has not yet folded the new turn), while the FRESH authority
// says busy. A confirm sourced from the same stale snapshot would
// green-light an abort of the just-started turn; the fire gate's
// fresh probe must veto it — no fire, ever, while the live authority
// says the session runs.
func TestPiBoundaryWaiter_FreshProbeVetoesStaleSnapshotIdle(t *testing.T) {
	stale := &staticStatus{m: map[string]string{"s1": "idle"}}
	fresh := &staticStatus{m: map[string]string{"s1": "busy"}}
	var fired int
	w := piBoundaryWatcher{
		status:  stale.read,
		fresh:   fresh.read,
		fire:    func(context.Context) error { fired++; return nil },
		poll:    5 * time.Millisecond,
		timeout: 60 * time.Millisecond,
	}
	w.wait(context.Background(), "s1")
	require.Zero(t, fired, "the fresh probe vetoes the fire — a stale snapshot's idle is not evidence enough to abort a just-started turn")
}

// TestPiBoundaryWaiter_FreshProbeFailureHoldsTheFire pins the
// fail-closed posture: a FAILED fresh probe is no evidence at all —
// the fire is held (the queue stays armed, the timeout still bounds
// the watch), never released on the stale snapshot's say-so alone.
func TestPiBoundaryWaiter_FreshProbeFailureHoldsTheFire(t *testing.T) {
	stale := &staticStatus{m: map[string]string{"s1": "idle"}}
	fresh := &staticStatus{m: map[string]string{"s1": "idle"}, err: errors.New("control socket unreachable")}
	var fired int
	w := piBoundaryWatcher{
		status:  stale.read,
		fresh:   fresh.read,
		fire:    func(context.Context) error { fired++; return nil },
		poll:    5 * time.Millisecond,
		timeout: 60 * time.Millisecond,
	}
	w.wait(context.Background(), "s1")
	require.Zero(t, fired, "a failed fresh probe holds the fire — no fresh evidence, no fire")
}

// TestPiBoundaryWaiter_DeletedWhileWaiting pins the deletion edge: the
// target's entry leaving the status map (the busy authority forgot the
// session — deleted, or a restart emptied the snapshot) voids the
// queue: no fire, and the wait ends promptly (the goroutine is cleaned
// up, not left polling a session it cannot see).
func TestPiBoundaryWaiter_DeletedWhileWaiting(t *testing.T) {
	st := &scriptedStatus{reads: []map[string]string{
		{"s1": "busy"},
		{"s1": "busy"},
		{}, // the session left the map
	}}
	fresh := &staticStatus{m: map[string]string{"s1": "idle"}}
	var fired int
	w := piBoundaryWatcher{
		status:  st.read,
		fresh:   fresh.read,
		fire:    func(context.Context) error { fired++; return nil },
		poll:    5 * time.Millisecond,
		timeout: 2 * time.Second,
	}
	done := make(chan struct{})
	go func() { w.wait(context.Background(), "s1"); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the wait must end when the session leaves the status map")
	}
	require.Zero(t, fired, "no compact may fire for a session the busy authority forgot")
}

// TestPiBoundaryWaiter_FreshProbeSessionGone pins the fire gate's
// deletion arm: a fresh probe that no longer lists the session (the
// live authority forgot it between the observation and the gate)
// voids the queue the same way the snapshot channel does.
func TestPiBoundaryWaiter_FreshProbeSessionGone(t *testing.T) {
	stale := &staticStatus{m: map[string]string{"s1": "idle"}}
	fresh := &staticStatus{m: map[string]string{}}
	var fired int
	w := piBoundaryWatcher{
		status:  stale.read,
		fresh:   fresh.read,
		fire:    func(context.Context) error { fired++; return nil },
		poll:    5 * time.Millisecond,
		timeout: 2 * time.Second,
	}
	done := make(chan struct{})
	go func() { w.wait(context.Background(), "s1"); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the wait must end when the fresh probe drops the session")
	}
	require.Zero(t, fired, "no compact may fire for a session the fresh authority forgot")
}

// TestPiBoundaryWaiter_TimeoutBoundsTheWatch pins the leak guard: a
// session that never goes idle drops its queue at the deadline — no
// fire, the wait returns.
func TestPiBoundaryWaiter_TimeoutBoundsTheWatch(t *testing.T) {
	st := &staticStatus{m: map[string]string{"s1": "busy"}}
	fresh := &staticStatus{m: map[string]string{"s1": "idle"}}
	var fired int
	w := piBoundaryWatcher{
		status:  st.read,
		fresh:   fresh.read,
		fire:    func(context.Context) error { fired++; return nil },
		poll:    2 * time.Millisecond,
		timeout: 30 * time.Millisecond,
	}
	start := time.Now()
	w.wait(context.Background(), "s1")
	require.Zero(t, fired, "a session that never goes idle never compacts")
	require.GreaterOrEqual(t, time.Since(start), 25*time.Millisecond, "the wait ran to its deadline")
	require.Less(t, time.Since(start), 2*time.Second, "the wait ended at the deadline, not sooner")
}

// TestPiBoundaryWaiter_TransientReadMissesKeepWatching pins the read
// miss: a failed status read is a transient miss (the pi seam's read
// cannot fail today; the interface allows it) — the watch keeps
// polling instead of dropping the queue silently.
func TestPiBoundaryWaiter_TransientReadMissesKeepWatching(t *testing.T) {
	st := &scriptedStatus{reads: []map[string]string{
		{"s1": "busy"},
		{"s1": "idle"},
	}}
	fresh := &staticStatus{m: map[string]string{"s1": "idle"}}
	var fired int
	var readErr int
	w := piBoundaryWatcher{
		// First read errors (transient), then the script runs: busy →
		// idle.
		status: func(ctx context.Context) (map[string]string, error) {
			if readErr == 0 {
				readErr++
				return nil, errors.New("transient bridge miss")
			}
			return st.read(ctx)
		},
		fresh:   fresh.read,
		fire:    func(context.Context) error { fired++; return nil },
		poll:    5 * time.Millisecond,
		timeout: 2 * time.Second,
	}
	w.wait(context.Background(), "s1")
	require.Equal(t, 1, fired, "a transient read miss keeps the queue armed — the fire still lands")
}

// TestPiBoundaryWaiter_FireFailureLogsAndEnds pins the failure
// outcome: the fire's error ends the wait (logged — the caller already
// holds its "scheduled" response; the WARN is the audit trail).
func TestPiBoundaryWaiter_FireFailureLogsAndEnds(t *testing.T) {
	st := &staticStatus{m: map[string]string{"s1": "idle"}}
	fresh := &staticStatus{m: map[string]string{"s1": "idle"}}
	var fired int
	w := piBoundaryWatcher{
		status: st.read,
		fresh:  fresh.read,
		fire: func(context.Context) error {
			fired++
			return errors.New("pi: Already compacted")
		},
		poll:    5 * time.Millisecond,
		timeout: 2 * time.Second,
	}
	w.wait(context.Background(), "s1")
	require.Equal(t, 1, fired, "the fire happened once — its error ends the watch (no retry storm)")
}

// TestPiBoundarySchedule_DedupOneFire pins the dedup edge through the
// real registry: two schedules while the queue is armed → the second
// arms NOTHING (both callers answered "scheduled", but the queue holds
// ONE watcher); when the session goes idle the compact fires exactly
// ONCE, the slot frees, and a LATER compact can queue fresh.
func TestPiBoundarySchedule_DedupOneFire(t *testing.T) {
	st := &staticStatus{m: map[string]string{"s1": "busy"}}
	fresh := &staticStatus{m: map[string]string{"s1": "busy"}}
	var fired int
	var fireMu sync.Mutex
	w := piBoundaryWatcher{
		status: st.read,
		fresh:  fresh.read,
		fire: func(context.Context) error {
			fireMu.Lock()
			defer fireMu.Unlock()
			fired++
			return nil
		},
		poll:    5 * time.Millisecond,
		timeout: 2 * time.Second,
	}

	first := schedulePiBoundaryCompact(context.Background(), "s1", w)
	require.True(t, first, "the first compact arms the watcher")
	require.True(t, piBoundaryCompactQueued("s1"), "the registry holds the queue")
	second := schedulePiBoundaryCompact(context.Background(), "s1", w)
	require.False(t, second, "a second compact while one is queued dedups — the same scheduled answer, no second fire")

	// The turn ends: BOTH channels flip to idle; the ONE queued
	// watcher fires.
	st.mu.Lock()
	st.m = map[string]string{"s1": "idle"}
	st.mu.Unlock()
	fresh.set(map[string]string{"s1": "idle"})

	require.Eventually(t, func() bool {
		fireMu.Lock()
		defer fireMu.Unlock()
		return fired == 1
	}, 2*time.Second, 5*time.Millisecond, "the queued compaction fires exactly once at the idle transition")
	require.Eventually(t, func() bool { return !piBoundaryCompactQueued("s1") },
		2*time.Second, 5*time.Millisecond, "the registry slot frees when the watcher exits")

	// A later compact queues fresh (dedup is per-queue, not forever).
	third := schedulePiBoundaryCompact(context.Background(), "s1", w)
	require.True(t, third, "a compact after the queue drained schedules fresh")
	// Both channels are idle now; the fresh queue fires. Wait for the
	// fire so the test leaves no live watcher behind.
	require.Eventually(t, func() bool {
		fireMu.Lock()
		defer fireMu.Unlock()
		return fired == 2
	}, 2*time.Second, 5*time.Millisecond, "the fresh queue fires at the already-idle target")
	require.Eventually(t, func() bool { return !piBoundaryCompactQueued("s1") },
		2*time.Second, 5*time.Millisecond, "the fresh queue's slot frees too")
	require.Equal(t, 2, fired, "two queue lifetimes, two fires — dedup collapses only CONCURRENT queues")
}
