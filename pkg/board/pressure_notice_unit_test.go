// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// pressure_notice_unit_test.go — the 2027-01-02 loud-gate pins
// (hermetic; cluster thread 149: a 96% disk gate refused every claim
// mint for ~5h and the only surface was a board_list field):
//
//   - the gate deferring → board_health's top-level pressure block
//     shows it (active, deferring, since, each resource's percentage,
//     reasons, what is gated, the reopen threshold, top consumers);
//   - the manager-lane notice fires EXACTLY once at the episode's
//     start, at most once per repeat window while it lasts (never
//     closer than the window), and once at the lift; a new episode is
//     a new started notice;
//   - the top-consumers list is bounded and present (sample → state →
//     notice detail);
//   - the gate-deferring gauge carries the deferral age and drops the
//     series at the lift.

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// diskIncidentSample is the 2027-01-02 shape: disk 95.6% latched, the
// reporter's exit marks, and eight reported consumers (over the bound).
func diskIncidentSample() PressureSample {
	measured := time.Now().UTC()
	var consumers []DiskConsumer
	for i := 0; i < 8; i++ {
		consumers = append(consumers, DiskConsumer{Path: fmt.Sprintf("/workspace/wt-%d", i), Bytes: uint64(i+1) << 30})
	}
	return PressureSample{Disk: true, DiskRate: 0.956, CPURate: 0.31, MemRate: 0.42,
		CPUReopenBelow: 0.75, MemReopenBelow: 0.80, DiskReopenBelow: 0.85,
		DiskTopConsumers: consumers, DiskTopAt: &measured, At: time.Now()}
}

func TestHealthPressure_GateDeferringIsTopLevel(t *testing.T) {
	s := pressureTestService()
	ctx := context.Background()
	ws := "ws-health-091fa3f6"

	// Healthy shape: present, inactive, empty.
	h := healthPressureOf(nil, time.Now())
	require.NotNil(t, h)
	assert.False(t, h.Active)
	assert.False(t, h.Deferring)
	assert.Empty(t, h.Reasons)
	assert.Empty(t, h.DeferringWorkspaces)

	t0 := time.Now().Add(-10 * time.Minute)
	require.NoError(t, s.ReportResourcePressure(ctx, ws, diskIncidentSample()))
	sample := diskIncidentSample()
	raw, _, reasons := sampleAdmissionVerdict(&sample)
	require.True(t, raw)

	// Inside the start dwell: the gate already defers (raw verdict) —
	// health says so before the debounced state announces.
	s.pressureState().ws[ws].rawSince = t0 // rewind the episode's start for the age assertions
	s.pressureState().ws[ws].raw = true
	st := s.BoardPressureFor(ws)
	h = healthPressureOf([]*BoardPressure{st}, time.Now())
	assert.True(t, h.Deferring, "the start dwell is still a deferring gate")
	assert.False(t, h.Active)
	require.NotNil(t, h.Since)

	s.observePressure(ctx, ws, raw, reasons, time.Now())
	st = s.BoardPressureFor(ws)
	require.True(t, st.Active)
	other := &BoardPressure{WorkspaceID: "ws-calm", Reasons: []string{}}
	h = healthPressureOf([]*BoardPressure{other, st}, time.Now())

	assert.True(t, h.Active)
	assert.True(t, h.Deferring)
	assert.Equal(t, ws, h.WorkspaceID, "the gated workspace headlines, not the first listed")
	assert.Equal(t, []string{ws}, h.DeferringWorkspaces)
	require.NotNil(t, h.Since)
	assert.WithinDuration(t, t0, *h.Since, time.Second)
	require.NotNil(t, h.DeferringSeconds)
	assert.InDelta(t, 600, *h.DeferringSeconds, 5)
	require.NotNil(t, h.DiskPct)
	assert.InDelta(t, 95.6, *h.DiskPct, 1e-9, "each resource's percentage")
	require.NotNil(t, h.CPUPct)
	assert.InDelta(t, 31.0, *h.CPUPct, 1e-9)
	require.NotNil(t, h.MemoryPct)
	assert.InDelta(t, 42.0, *h.MemoryPct, 1e-9)
	assert.Equal(t, []string{"backpressure: disk 96%"}, h.Reasons)
	assert.Equal(t, PressureGated, h.Gated)
	assert.Equal(t, []string{"disk below 85% (now 96%)"}, h.ReopenWhen, "the reopen threshold")
	require.Len(t, h.TopConsumers, PressureTopConsumersMax, "bounded")
	assert.Equal(t, "/workspace/wt-7", h.TopConsumers[0].Path, "largest first")

	// Clean up the process-global gauge.
	s.setPressureSampleForTest(ws, PressureSample{At: time.Now()})
	s.observePressure(ctx, ws, false, nil, time.Now().Add(time.Hour))
	s.observePressure(ctx, ws, false, nil, time.Now().Add(time.Hour+3*time.Minute))
}

// One started, continuing at most once per window (never closer than
// the window), one lifted; a second episode is a new started.
func TestPressureNotice_OncePerEpisodePlusRepeatPlusLift(t *testing.T) {
	s := pressureTestService()
	ctx := context.Background()
	ws := "ws-notice-091fa3f6"
	var got []pressureNotice
	s.pressureNoticeHook = func(n pressureNotice) { got = append(got, n) }
	count := func(phase string) int {
		n := 0
		for _, g := range got {
			if g.phase == phase {
				n++
			}
		}
		return n
	}
	startedBefore := testutil.ToFloat64(pressureNotices.WithLabelValues(PressureNoticeStarted))

	// The sample's At is real time (the TTL reads the real clock); the
	// sweep's clock is virtual.
	s.setPressureSampleForTest(ws, diskIncidentSample())
	t0 := time.Now()
	sweep := func(at time.Duration) {
		s.setPressureSampleForTest(ws, diskIncidentSample())
		s.observePressure(ctx, ws, true, []string{"backpressure: disk 96%"}, t0.Add(at))
		s.maybeContinuingNotice(ctx, ws, t0.Add(at))
	}
	// 2h15m of deferral at a 30s sweep cadence.
	for at := time.Duration(0); at <= 2*time.Hour+15*time.Minute; at += 30 * time.Second {
		sweep(at)
	}
	assert.Equal(t, 1, count(PressureNoticeStarted), "exactly one started notice per episode")
	assert.Equal(t, startedBefore+1, testutil.ToFloat64(pressureNotices.WithLabelValues(PressureNoticeStarted)))
	assert.Equal(t, 4, count(PressureNoticeContinuing), "activated at ~1m: repeats at 31m, 61m, 91m, 121m")
	assert.Zero(t, count(PressureNoticeLifted))
	require.GreaterOrEqual(t, len(got), 2)
	assert.LessOrEqual(t, got[0].at.Sub(t0), 2*time.Minute, "the started notice lands within minutes of the gate deferring")
	for i := 1; i < len(got); i++ {
		assert.GreaterOrEqual(t, got[i].at.Sub(got[i-1].at), pressureNoticeRepeat, "never closer than the repeat window")
		assert.LessOrEqual(t, got[i].at.Sub(got[i-1].at), pressureNoticeRepeat+30*time.Second, "and no longer than one sweep past it")
		assert.Equal(t, i, got[i].repeat)
	}
	// Every notice of the episode shares the episode's since (the event
	// id's dedup key) and carries the top consumers + reopen threshold.
	ids := map[string]bool{}
	for _, n := range got {
		assert.Equal(t, got[0].since, n.since)
		ids[n.eventID()] = true
		d := pressureNoticeDetail(n)
		assert.Contains(t, d, "Reopens when: disk below 85% (now 96%)")
		assert.Contains(t, d, "Top space consumers on the workspace volume: /workspace/wt-7 8.0 GiB")
		assert.Equal(t, PressureTopConsumersMax, strings.Count(d, "/workspace/wt-"), "the list is bounded in the prose too")
		assert.Contains(t, d, PressureGated)
	}
	assert.Len(t, ids, len(got), "distinct deterministic ids per notice")

	// The lift: the guard reads open; after the clear dwell, ONE lifted.
	s.setPressureSampleForTest(ws, PressureSample{At: time.Now(), DiskRate: 0.70})
	end := 2*time.Hour + 15*time.Minute
	for at := end; at <= end+10*time.Minute; at += 30 * time.Second {
		s.observePressure(ctx, ws, false, nil, t0.Add(at))
		s.maybeContinuingNotice(ctx, ws, t0.Add(at))
	}
	assert.Equal(t, 1, count(PressureNoticeLifted), "exactly one lift notice")
	assert.Equal(t, 4, count(PressureNoticeContinuing), "no repeat after the lift")
	last := got[len(got)-1]
	assert.Equal(t, PressureNoticeLifted, last.phase)
	assert.Contains(t, pressureNoticeDetail(last), "LIFTED")
	assert.Contains(t, pressureNoticeDetail(last), "admission reopened")
	assert.False(t, pressureGateDeferring.DeleteLabelValues(ws), "the gauge series is gone after the lift")

	// A second episode is a NEW started notice (a new since).
	s.setPressureSampleForTest(ws, diskIncidentSample())
	base := end + 20*time.Minute
	for at := base; at <= base+3*time.Minute; at += 30 * time.Second {
		s.observePressure(ctx, ws, true, []string{"backpressure: disk 96%"}, t0.Add(at))
		s.maybeContinuingNotice(ctx, ws, t0.Add(at))
	}
	assert.Equal(t, 2, count(PressureNoticeStarted))
	assert.NotEqual(t, got[0].eventID(), got[len(got)-1].eventID())

	s.setPressureSampleForTest(ws, PressureSample{At: time.Now()})
	s.observePressure(ctx, ws, false, nil, t0.Add(base+time.Hour))
	s.observePressure(ctx, ws, false, nil, t0.Add(base+time.Hour+3*time.Minute))
}

// The sweep is the production caller: the continuing notice fires from
// SweepPressure's pass, and the gauge carries the deferral age.
func TestSweepPressure_EmitsContinuingAndGauge(t *testing.T) {
	s := pressureTestService()
	ctx := context.Background()
	ws := "ws-sweep-091fa3f6"
	var phases []string
	s.pressureNoticeHook = func(n pressureNotice) { phases = append(phases, n.phase) }
	t0 := time.Now()
	s.setPressureSampleForTest(ws, diskIncidentSample())
	s.observePressure(ctx, ws, true, []string{"backpressure: disk 96%"}, t0)
	s.sweepPressureAt(ctx, t0.Add(2*time.Minute))
	assert.Equal(t, []string{PressureNoticeStarted}, phases)
	assert.InDelta(t, 120, testutil.ToFloat64(pressureGateDeferring.WithLabelValues(ws)), 1e-6, "the deferral age")
	s.setPressureSampleForTest(ws, diskIncidentSample())
	s.sweepPressureAt(ctx, t0.Add(12*time.Minute))
	assert.InDelta(t, 720, testutil.ToFloat64(pressureGateDeferring.WithLabelValues(ws)), 1e-6, "past the 10-minute alert bound")
	s.setPressureSampleForTest(ws, diskIncidentSample())
	s.sweepPressureAt(ctx, t0.Add(2*time.Minute+pressureNoticeRepeat))
	assert.Equal(t, []string{PressureNoticeStarted, PressureNoticeContinuing}, phases)

	// Lift via silence (no sample): the sweep clears and drops the series.
	s.setPressureSampleForTest(ws, PressureSample{At: time.Now()})
	s.sweepPressureAt(ctx, t0.Add(time.Hour))
	s.sweepPressureAt(ctx, t0.Add(time.Hour+3*time.Minute))
	assert.Equal(t, PressureNoticeLifted, phases[len(phases)-1])
	assert.False(t, pressureGateDeferring.DeleteLabelValues(ws))
}

func TestClampTopConsumers_Bounded(t *testing.T) {
	assert.Nil(t, clampTopConsumers(nil))
	long := "/workspace/" + strings.Repeat("a", 600)
	in := []DiskConsumer{{Path: "", Bytes: 99}, {Path: "/tmp/a", Bytes: 1}, {Path: long, Bytes: 50}}
	for i := 0; i < 10; i++ {
		in = append(in, DiskConsumer{Path: fmt.Sprintf("/workspace/x%d", i), Bytes: uint64(i + 2)})
	}
	out := clampTopConsumers(in)
	require.Len(t, out, PressureTopConsumersMax)
	assert.True(t, strings.HasPrefix(out[0].Path, "/workspace/aaa"), "largest first")
	assert.LessOrEqual(t, len(out[0].Path), pressureTopConsumerPathMax+len("…"), "each path is capped")
	for _, c := range out {
		assert.NotEmpty(t, c.Path, "an empty path is dropped")
	}

	// The push path clamps the pod's list before any surface sees it.
	s := pressureTestService()
	sample := diskIncidentSample()
	require.NoError(t, s.ReportResourcePressure(context.Background(), "ws-clamp", sample))
	assert.Len(t, s.ActivePressure("ws-clamp").DiskTopConsumers, PressureTopConsumersMax)
	st := s.BoardPressureFor("ws-clamp")
	assert.Len(t, st.TopConsumers, PressureTopConsumersMax)
	assert.False(t, st.TopConsumersPartial)
	require.NotNil(t, st.TopConsumersAt)
	s.setPressureSampleForTest("ws-clamp", PressureSample{At: time.Now()})
	s.observePressure(context.Background(), "ws-clamp", false, nil, time.Now().Add(time.Hour))
}

func TestPressureReopenWhen_EachDimension(t *testing.T) {
	assert.Equal(t, []string{"disk below 85% (now 96%)", "cpu below 75% (now 100%)"},
		pressureReopenWhen(&PressureSample{Disk: true, DiskRate: 0.956, DiskReopenBelow: 0.85, CPU: true, CPURate: 1, CPUReopenBelow: 0.75}))
	assert.Equal(t, []string{"disk below the reporter's exit mark (now 96%)"},
		pressureReopenWhen(&PressureSample{Disk: true, DiskRate: 0.956}), "an older reporter: no fabricated number")
	got := pressureReopenWhen(&PressureSample{SpawnDefer: true, MemAvailBytes: gibU(4.5), MemFloorBytes: gibU(2.4), MemReopenBytes: gibU(6.4)})
	assert.Equal(t, []string{"available memory above 6.4 GiB (now 4.5 GiB)"}, got)
	assert.Equal(t, []string{"the memory source becomes readable again"},
		pressureReopenWhen(&PressureSample{MemSourceUnavailable: true, SpawnDefer: true}))
	assert.Nil(t, pressureReopenWhen(nil))
}
