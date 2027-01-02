// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// pressure_state_unit_test.go — the 2026-12-27 board backpressure pins
// (hermetic): the guard's truthful reason text in both latch states,
// the one-verdict factoring, the debounce (start dwell, clear dwell,
// minimum episode — no flapping), the board-level state's render, the
// admission fold, the hold set, and the progress-clock freeze (a lease
// under active backpressure is not lapsed; normal aging resumes after
// the clear).

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const tGiB = uint64(1) << 30

func gibU(v float64) uint64 { return uint64(v * float64(tGiB)) }

// --- (5a) the reason text: truthful in BOTH latch states --------------

func TestSpawnAdmissionReason_BelowFloor(t *testing.T) {
	p := PressureSample{SpawnDefer: true, MemAvailBytes: gibU(0.18), MemFloorBytes: gibU(2.4),
		MemLimitBytes: 16 * tGiB, MemReopenBytes: gibU(6.4)}
	got := p.SpawnAdmissionReason()
	assert.Equal(t, "memory guard: available 184.3 MiB below the spawn-admission floor 2.4 GiB (limit 16.0 GiB)", got)
	assert.False(t, p.SpawnRecovering())
}

// The orchestrator's 07:45 finding: available 4.5 GiB, floor 2.4 GiB,
// still deferring (the hysteresis band releases at 6.4 GiB). The text
// must NOT say "below the floor".
func TestSpawnAdmissionReason_RecoveringBand(t *testing.T) {
	p := PressureSample{SpawnDefer: true, MemAvailBytes: gibU(4.5), MemFloorBytes: gibU(2.4),
		MemLimitBytes: 16 * tGiB, MemReopenBytes: gibU(6.4)}
	got := p.SpawnAdmissionReason()
	assert.NotContains(t, got, "below", "available is ABOVE the floor — the pre-fix text said the opposite")
	assert.Equal(t, "memory guard: recovering — available 4.5 GiB, admission reopens above 6.4 GiB (floor 2.4 GiB + 25% of limit 16.0 GiB; hysteresis)", got)
	assert.True(t, p.SpawnRecovering())

	// A pre-fix reporter (no release mark on the wire): still truthful,
	// no fabricated number.
	p.MemReopenBytes = 0
	got = p.SpawnAdmissionReason()
	assert.NotContains(t, got, "below")
	assert.Contains(t, got, "available 4.5 GiB is above the spawn-admission floor 2.4 GiB")
	assert.Contains(t, got, "hysteresis band")
}

func TestSpawnAdmissionReason_OpenIsEmpty(t *testing.T) {
	assert.Empty(t, PressureSample{MemAvailBytes: gibU(12.1), MemFloorBytes: gibU(2.4)}.SpawnAdmissionReason())
}

// --- the one verdict ------------------------------------------------------------

func TestSampleAdmissionVerdict_SharedWithMintSites(t *testing.T) {
	d, reason, reasons := sampleAdmissionVerdict(&PressureSample{CPU: true, CPURate: 1, Memory: true, MemRate: 0.99,
		SpawnDefer: true, MemAvailBytes: gibU(0.18), MemFloorBytes: gibU(2.4), MemLimitBytes: 16 * tGiB})
	require.True(t, d)
	assert.Equal(t, "pod under resource pressure (backpressure: cpu 100%, memory 99%)", reason,
		"the mint site's reason string is unchanged")
	require.Len(t, reasons, 2)
	assert.Equal(t, "backpressure: cpu 100%, memory 99%", reasons[0])
	assert.Contains(t, reasons[1], "below the spawn-admission floor")

	d, _, reasons = sampleAdmissionVerdict(&PressureSample{CPURate: 0.5})
	assert.False(t, d)
	assert.Empty(t, reasons)
	d, _, _ = sampleAdmissionVerdict(nil)
	assert.False(t, d)
}

// --- the debounce ---------------------------------------------------------------

var testDebounce = pressureDebounce{startDwell: time.Minute, clearDwell: 2 * time.Minute, minActive: 5 * time.Minute}

func TestPressureTracker_StartNeedsTheDwell(t *testing.T) {
	tr := newPressureTracker()
	t0 := time.Date(2026, 12, 27, 7, 0, 0, 0, time.UTC)
	assert.Nil(t, tr.observe("ws", false, nil, t0, testDebounce), "a clean pod is not tracked")
	assert.Nil(t, tr.observe("ws", true, []string{"r"}, t0, testDebounce), "one deferring sample never announces")
	assert.Nil(t, tr.observe("ws", true, []string{"r"}, t0.Add(30*time.Second), testDebounce))
	// A blip: open before the dwell elapsed — the dwell restarts.
	assert.Nil(t, tr.observe("ws", false, nil, t0.Add(45*time.Second), testDebounce))
	assert.Nil(t, tr.observe("ws", true, []string{"r"}, t0.Add(60*time.Second), testDebounce))
	assert.Nil(t, tr.observe("ws", true, []string{"r"}, t0.Add(90*time.Second), testDebounce), "the dwell restarted at 60s")
	got := tr.observe("ws", true, []string{"cpu 100%"}, t0.Add(120*time.Second), testDebounce)
	require.NotNil(t, got, "continuous deferral for the start dwell → started")
	assert.True(t, got.started)
	assert.Equal(t, ActionBackpressureStarted, got.action())
	assert.Equal(t, t0.Add(60*time.Second), got.since, "since = the moment the guard began deferring continuously")
	assert.Equal(t, []string{"cpu 100%"}, got.reasons)
	snap := tr.snapshot("ws")
	assert.True(t, snap.active)
}

// Hysteresis in time: a pod oscillating on the boundary produces ONE
// started/cleared pair — never a flap per sample.
func TestPressureTracker_NoFlapping(t *testing.T) {
	tr := newPressureTracker()
	t0 := time.Date(2026, 12, 27, 7, 0, 0, 0, time.UTC)
	var transitions []pressureTransition
	obs := func(raw bool, at time.Duration) {
		if got := tr.observe("ws", raw, []string{"r"}, t0.Add(at), testDebounce); got != nil {
			transitions = append(transitions, *got)
		}
	}
	// 0..90s deferring → started at 60s.
	for at := time.Duration(0); at <= 90*time.Second; at += 30 * time.Second {
		obs(true, at)
	}
	require.Len(t, transitions, 1)
	// Oscillate every 30s for 10 minutes: open never lasts the clear dwell.
	for at := 120 * time.Second; at <= 720*time.Second; at += 30 * time.Second {
		obs((at/(30*time.Second))%2 == 0, at)
	}
	assert.Len(t, transitions, 1, "oscillation inside the clear dwell never clears")
	// Open continuously: the clear lands only after the clear dwell.
	obs(false, 750*time.Second)
	obs(false, 810*time.Second)
	assert.Len(t, transitions, 1, "60s open < 2m clear dwell")
	obs(false, 870*time.Second)
	require.Len(t, transitions, 2, "2m continuously open → cleared")
	assert.False(t, transitions[1].started)
	assert.Equal(t, ActionBackpressureCleared, transitions[1].action())
	assert.Equal(t, transitions[0].since, transitions[1].since, "the cleared event names its episode")
}

func TestPressureTracker_MinimumEpisodeLength(t *testing.T) {
	tr := newPressureTracker()
	t0 := time.Date(2026, 12, 27, 7, 0, 0, 0, time.UTC)
	d := pressureDebounce{startDwell: time.Minute, clearDwell: 30 * time.Second, minActive: 5 * time.Minute}
	tr.observe("ws", true, nil, t0, d)
	require.NotNil(t, tr.observe("ws", true, nil, t0.Add(time.Minute), d))
	tr.observe("ws", false, nil, t0.Add(90*time.Second), d)
	assert.Nil(t, tr.observe("ws", false, nil, t0.Add(3*time.Minute), d), "clear dwell met but the episode is younger than minActive")
	assert.NotNil(t, tr.observe("ws", false, nil, t0.Add(5*time.Minute), d), "episode 5m old → cleared")
}

func TestPressureTracker_CreditCoversClosedAndOpenEpisodes(t *testing.T) {
	tr := newPressureTracker()
	t0 := time.Date(2026, 12, 27, 5, 0, 0, 0, time.UTC)
	// Episode 1: deferring 05:00 → active 05:01 → cleared 05:30 (since 05:00).
	tr.observe("ws", true, nil, t0, testDebounce)
	tr.observe("ws", true, nil, t0.Add(time.Minute), testDebounce)
	tr.observe("ws", false, nil, t0.Add(28*time.Minute), testDebounce)
	require.NotNil(t, tr.observe("ws", false, nil, t0.Add(30*time.Minute), testDebounce))
	// Episode 2: open from 06:00.
	tr.observe("ws", true, nil, t0.Add(60*time.Minute), testDebounce)
	tr.observe("ws", true, nil, t0.Add(61*time.Minute), testDebounce)

	now := t0.Add(80 * time.Minute)
	assert.Equal(t, 30*time.Minute+20*time.Minute, tr.credit("ws", t0, now))
	assert.Equal(t, 20*time.Minute+20*time.Minute, tr.credit("ws", t0.Add(10*time.Minute), now), "clipped to the window")
	assert.Zero(t, tr.credit("other", t0, now))
	assert.Zero(t, tr.credit("ws", now, t0), "an inverted window credits nothing")
}

// --- the Service surface: one state, every surface --------------------

func pressureTestService() *Service {
	cfg := DefaultEngineConfig()
	cfg.PressureStartDwell = time.Minute
	cfg.PressureClearDwell = 2 * time.Minute
	cfg.PressureMinActive = 5 * time.Minute
	return &Service{cfg: cfg}
}

// incidentSample is the 2026-12-27 shape the task read carried:
// "backpressure: cpu 100%, memory 99%; memory guard: available
// 187.8 MiB below the spawn-admission floor 2.4 GiB (limit 16.0 GiB)".
func incidentSample() PressureSample {
	return PressureSample{CPU: true, CPURate: 1, Memory: true, MemRate: 0.99, SpawnDefer: true,
		MemAvailBytes: gibU(0.1834), MemFloorBytes: gibU(2.4), MemLimitBytes: 16 * tGiB, MemReopenBytes: gibU(6.4)}
}

func TestBoardPressureFor_StartDwellThenActive(t *testing.T) {
	s := pressureTestService()
	ctx := context.Background()
	assert.Nil(t, s.BoardPressureFor("ws"), "nothing to say about an unreported workspace")

	t0 := time.Now().Add(-90 * time.Second)
	s.setPressureSampleForTest("ws", PressureSample{At: time.Now()})
	sample := incidentSample()
	raw, _, reasons := sampleAdmissionVerdict(&sample)
	s.observePressure(ctx, "ws", raw, reasons, t0)
	live := incidentSample()
	live.At = time.Now()
	s.setPressureSampleForTest("ws", live)

	st := s.BoardPressureFor("ws")
	require.NotNil(t, st)
	assert.False(t, st.Active, "the start dwell: deferring, not yet announced")
	assert.True(t, st.Deferring)

	before := testutil.ToFloat64(backpressureTransitions.WithLabelValues("started"))
	s.observePressure(ctx, "ws", raw, reasons, t0.Add(time.Minute))
	assert.Equal(t, before+1, testutil.ToFloat64(backpressureTransitions.WithLabelValues("started")), "the transitions counter")
	assert.Equal(t, float64(1), testutil.ToFloat64(backpressureActive), "the active gauge")

	st = s.BoardPressureFor("ws")
	require.NotNil(t, st)
	assert.True(t, st.Active)
	require.NotNil(t, st.Since)
	assert.WithinDuration(t, t0, *st.Since, time.Second)
	assert.Equal(t, PressureGated, st.Gated)
	require.NotNil(t, st.CPU)
	assert.InDelta(t, 1.0, *st.CPU, 1e-9)
	assert.InDelta(t, 0.99, *st.Memory, 1e-9)
	assert.Equal(t, gibU(0.1834), *st.Available)
	assert.Equal(t, gibU(2.4), *st.Floor)
	assert.Equal(t, gibU(6.4), *st.ReopenAbove)
	assert.Equal(t, 16*tGiB, *st.Limit)
	require.Len(t, st.Reasons, 2)
	assert.Equal(t, "backpressure: cpu 100%, memory 99%", st.Reasons[0])
	assert.True(t, strings.HasPrefix(st.Reasons[1], "memory guard: available"))
	assert.Contains(t, st.Summary(), "backpressure active since")

	// The health line folds the same state.
	h := healthBackpressureOf([]*BoardPressure{nil, st})
	assert.True(t, h.Active)
	require.Len(t, h.Workspaces, 1)
	assert.Equal(t, "ws", h.Workspaces[0].WorkspaceID)

	// Admission: the mint sites' gate agrees.
	d, _ := s.admissionDeferred(ctx, "ws")
	assert.True(t, d)

	// Clean up the gauge for the other tests (process-global metric).
	s.observePressure(ctx, "ws", false, nil, t0.Add(time.Hour))
	s.observePressure(ctx, "ws", false, nil, t0.Add(time.Hour+3*time.Minute))
	assert.False(t, s.BoardPressureFor("ws").Active)
}

// While the debounced state is active, admission stays deferred through
// the clear dwell even when the guard already reads open — "claims are
// gated" is true for the whole announced episode (NoMintUnderPressure).
func TestAdmissionDeferred_FoldsTheDebouncedState(t *testing.T) {
	s := pressureTestService()
	ctx := context.Background()
	now := time.Now()
	s.observePressure(ctx, "ws", true, []string{"r"}, now.Add(-10*time.Minute))
	s.observePressure(ctx, "ws", true, []string{"r"}, now.Add(-8*time.Minute))
	require.True(t, s.pressureState().snapshot("ws").active)

	s.setPressureSampleForTest("ws", PressureSample{At: time.Now()}) // the guard reads open
	s.observePressure(ctx, "ws", false, nil, now.Add(-time.Minute))
	d, reason := s.admissionDeferred(ctx, "ws")
	assert.True(t, d, "inside the clear dwell the state still gates")
	assert.Contains(t, reason, "board backpressure clearing")
	st := s.BoardPressureFor("ws")
	assert.True(t, st.Active)
	assert.False(t, st.Deferring, "the raw guard reads open — the clear dwell is visible")

	s.observePressure(ctx, "ws", false, nil, now.Add(2*time.Minute))
	d, _ = s.admissionDeferred(ctx, "ws")
	assert.False(t, d, "cleared → admission open")
}

// Silence heals: a reporter that stops pushing reads open at the sweep
// (the stale sample is gone), so the state clears without a push.
func TestSweepPressure_StaleSampleClears(t *testing.T) {
	s := pressureTestService()
	ctx := context.Background()
	t0 := time.Now().Add(-time.Hour)
	s.observePressure(ctx, "ws", true, []string{"r"}, t0)
	s.observePressure(ctx, "ws", true, []string{"r"}, t0.Add(2*time.Minute))
	require.True(t, s.pressureState().snapshot("ws").active)
	// No sample at all (TTL'd) and no CRD probe: the sweep reads open.
	s.sweepPressureAt(ctx, t0.Add(20*time.Minute))
	s.sweepPressureAt(ctx, t0.Add(23*time.Minute))
	assert.False(t, s.pressureState().snapshot("ws").active)
}

// --- (4) the liveness interplay: the hold set and the clock freeze -----

func TestPressureHoldSnapshot_BoundedByHoldMax(t *testing.T) {
	s := pressureTestService()
	s.cfg.PressureHoldMax = time.Hour
	ctx := context.Background()
	t0 := time.Now().Add(-30 * time.Minute)
	s.observePressure(ctx, "ws", true, nil, t0)
	s.observePressure(ctx, "ws", true, nil, t0.Add(time.Minute))
	held := s.pressureHoldSnapshot(time.Now())
	require.Contains(t, held, "ws")
	assert.WithinDuration(t, t0, held["ws"], time.Second)
	assert.NotContains(t, s.pressureHoldSnapshot(t0.Add(2*time.Hour)), "ws",
		"past PressureHoldMax the ladder ages the lease normally again")
	assert.Empty(t, s.pressureHoldSnapshot(time.Now())["other"])
}

// The ladder test (hermetic half; the PG half rides rc1Reclaims in
// pressure_integration_test.go (BP-B)): a lease whose progress clock went
// stale ONLY because its pod was starved is not lapsed; once the
// pressure clears, the clock resumes aging from where it froze and the
// lapse arm fires on genuine silence.
func TestPressureProgressCredit_FreezeThenResumeAging(t *testing.T) {
	s := pressureTestService()
	s.cfg.HeartbeatLapseThreshold = 90 * time.Minute
	ctx := context.Background()
	claim := time.Date(2026, 12, 27, 4, 14, 28, 0, time.UTC) // the incident's claim mint
	progress := claim
	// Pressure from 04:30, debounced active at 04:31, cleared 06:00.
	s.observePressure(ctx, "ws", true, nil, claim.Add(16*time.Minute))
	s.observePressure(ctx, "ws", true, nil, claim.Add(17*time.Minute))
	v := victim{id: "t", ws: "ws", lastProgress: &progress, progressLapsed: true}

	// 05:55:28 — the incident's wedge moment (progress 101m stale on
	// wall time): 85m of it pressured → age 16m → NOT lapsed.
	lapsed, credited := s.pressureProgressCredit(v, claim.Add(101*time.Minute))
	assert.False(t, lapsed, "starvation is not silence: the credited age is far below the threshold")
	assert.True(t, credited)

	// The clear: open from 06:00, cleared 06:02.
	s.observePressure(ctx, "ws", false, nil, claim.Add(106*time.Minute))
	require.NotNil(t, s.pressureState().observe("ws", false, nil, claim.Add(108*time.Minute), s.cfg.pressureDebounce()))
	episode := 108*time.Minute - 16*time.Minute // 92m pressured

	// Normal aging resumes: lapsed once the UNPRESSURED age passes 90m.
	justBefore := claim.Add(episode + 89*time.Minute)
	lapsed, _ = s.pressureProgressCredit(v, justBefore)
	assert.False(t, lapsed, "89m of unpressured age — not yet")
	lapsed, credited = s.pressureProgressCredit(v, claim.Add(episode+91*time.Minute))
	assert.True(t, lapsed, "91m of unpressured age — the lapse arm fires as before")
	assert.False(t, credited)

	// A workspace with no pressure history: wall-clock aging, untouched.
	other := v
	other.ws = "calm"
	lapsed, credited = s.pressureProgressCredit(other, claim.Add(101*time.Minute))
	assert.True(t, lapsed)
	assert.False(t, credited)
	// No progress clock: lapsed by default (no evidence is no veto).
	nilClock := v
	nilClock.lastProgress = nil
	lapsed, _ = s.pressureProgressCredit(nilClock, claim.Add(101*time.Minute))
	assert.True(t, lapsed)
}

// Review bp-clearing-note-truth: the debounced state's task-read arm
// must follow the LIVE verdict. Sample TTL'd (reporter dead) while the
// raw verdict stays TRUE (the CRD stale-sample backstop) is the guard
// actively deferring — the note must not say "clearing". The raw-open
// clear dwell still says "clearing" (TestPin_BPD2's text).
func TestDecorateTaskPressure_StaleSampleRawTrueIsNotClearing(t *testing.T) {
	s := pressureTestService()
	ctx := context.Background()
	t0 := time.Now().Add(-time.Hour)
	// A sample reported, then aged past the TTL: ActivePressure is nil.
	stale := incidentSample()
	stale.At = t0
	s.pressureHub().samples["ws"] = stale
	require.Nil(t, s.ActivePressure("ws"), "precondition: the sample TTL'd")
	backstop := "memory guard: stale sample; CRD backstop deferring"
	s.observePressure(ctx, "ws", true, []string{backstop}, t0)
	s.observePressure(ctx, "ws", true, []string{backstop}, t0.Add(2*time.Minute))
	snap := s.pressureState().snapshot("ws")
	require.True(t, snap.active, "precondition: the debounced state is active")
	require.True(t, snap.raw, "precondition: the raw verdict is still deferring")

	row := &Task{Stage: StageBacklog}
	s.decorateTaskPressure(row, "ws", true)
	assert.Equal(t, "backpressure", row.WaitingOn)
	assert.NotContains(t, row.Backpressure, "clearing", "the guard is deferring, not clearing")
	assert.Contains(t, row.Backpressure, "backpressure active (guard deferring, sample stale; active since ")
	assert.Contains(t, row.Backpressure, backstop, "the backstop's reason is carried")

	// The guard reopens (raw=false, inside the clear dwell): now it IS clearing.
	s.observePressure(ctx, "ws", false, nil, t0.Add(3*time.Minute))
	require.True(t, s.pressureState().snapshot("ws").active, "inside the clear dwell")
	row = &Task{Stage: StageBacklog}
	s.decorateTaskPressure(row, "ws", true)
	assert.Equal(t, "backpressure", row.WaitingOn)
	assert.Contains(t, row.Backpressure, "backpressure clearing (active since ")
}

// --- 2026-12-28: the blind memory source (sidecar cgroup fix) -------------------

// blindSample is a reporter that cannot read the workspace's memory.
// SpawnDefer is deliberately FALSE: the engine's conservative verdict
// must not depend on the reporter also setting it (defense in depth —
// the agentd reporter does set it, for engines predating the field).
func blindSample() PressureSample {
	return PressureSample{MemSourceUnavailable: true, MemSource: "control_socket",
		MemSourceReason: "memory source unavailable: control socket metrics: connection refused", At: time.Now()}
}

func TestSpawnAdmissionReason_BlindSource(t *testing.T) {
	p := blindSample()
	assert.True(t, p.MemoryBlind())
	assert.True(t, p.MemoryDeferred())
	assert.False(t, p.SpawnRecovering(), "blind is not the hysteresis band")
	got := p.SpawnAdmissionReason()
	assert.Contains(t, got, "memory guard: memory source unavailable (control_socket: ")
	assert.Contains(t, got, "never read as no pressure")
}

// The NEG the TLA+ model pins (NEG_BlindSourceAdmits): a blind reporter
// must DEFER admission — pre-fix, a sample without memory fields read
// as an open guard and the board admitted unbounded spawns.
func TestAdmissionDeferred_BlindSourceDefers(t *testing.T) {
	s := pressureTestService()
	ctx := context.Background()
	before := testutil.ToFloat64(pressureMemoryBlindSamples)
	require.NoError(t, s.ReportResourcePressure(ctx, "ws-blind", blindSample()))
	assert.Equal(t, before+1, testutil.ToFloat64(pressureMemoryBlindSamples),
		"board_pressure_memory_source_unavailable_samples_total counts the blind sample")

	d, reason := s.admissionDeferred(ctx, "ws-blind")
	require.True(t, d, "a blind memory source defers — never 'no pressure'")
	assert.Contains(t, reason, "memory source unavailable")

	st := s.BoardPressureFor("ws-blind")
	require.NotNil(t, st)
	assert.True(t, st.Deferring)
	assert.True(t, st.MemorySourceUnavailable, "the board state names the blind source")
	assert.Nil(t, st.Available, "no fabricated memory figures")

	row := &Task{Stage: StageBacklog}
	s.decorateTaskPressure(row, "ws-blind", true)
	assert.Equal(t, "memory_guard", row.WaitingOn)
	assert.Contains(t, row.Backpressure, "memory source unavailable")

	// The source returns with ample headroom: admission reopens.
	require.NoError(t, s.ReportResourcePressure(ctx, "ws-blind", PressureSample{MemSource: "control_socket",
		MemAvailBytes: 12 * tGiB, MemLimitBytes: 16 * tGiB, MemFloorBytes: gibU(2.4)}))
	d, _ = s.admissionDeferred(ctx, "ws-blind")
	assert.False(t, d, "a seeing reporter with headroom admits again")
	assert.False(t, s.BoardPressureFor("ws-blind").MemorySourceUnavailable)
}
