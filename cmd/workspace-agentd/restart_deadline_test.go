// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// restart_deadline_test.go — the armed-restart deadline (TDD: authored
// BEFORE the fix exists; born-red by charter — the pins below fail
// against the pre-fix code, exactly as the TLA+ mutation run fails
// against the pre-fix model: ArmBounded/ArmedResolves without the
// sweep's enforcement).
//
// The hole (spec/tla/SessionPropagation.tla, ArmedResolves): Arm raises
// the flag, nothing guarantees Execute fires — the 05:14 armed-but-not-
// executed marker. The deferral is UNBOUNDED while any busy session
// progresses (#1342's progress-keyed defer), so an armed restart can
// persist forever behind a churning session, and when the pod dies
// mid-arm the boot reader misattributes it ("opencode restarted" for a
// restart that never fired — restart_reason.go's M3 limitation).
//
// The fix under test:
//   - Arm sets a bounded, configurable TTL alongside the flag (the env
//     knob, clamped — no configuration reintroduces "forever").
//   - The supervisor's sweep (the deferred goroutine's poll loop)
//     enforces the TTL: EXECUTE the restart (the conservative default)
//     or CLEAR the arm (the operator's policy) — SILENT is not an
//     option: both legs are loud (marker outcome + Warn log + metric).
//   - The typed reason rides the restart marker: last-restart-reason.json
//     gains the deadline record {armedAt, ttlSeconds, policy, outcome}.
//   - Born-red pin: an armed restart without execution past the TTL
//     produces a LOUD marker at boot, not the silent misattribution.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// ---------------------------------------------------------------------------
// The TTL knob: configurable, bounded (AC1)
// ---------------------------------------------------------------------------

func TestRestartArmTTLFromEnv_DefaultAndBounds(t *testing.T) {
	t.Run("unset is the bounded default", func(t *testing.T) {
		require.Equal(t, defaultRestartArmTTL, restartArmTTLFromEnv(),
			"no knob configured → the default TTL (finite: the arm is born bounded)")
	})
	t.Run("garbage falls back to the default", func(t *testing.T) {
		t.Setenv(restartArmTTLEnv, "not-a-number")
		require.Equal(t, defaultRestartArmTTL, restartArmTTLFromEnv())
	})
	t.Run("zero and negative fall back to the default", func(t *testing.T) {
		t.Setenv(restartArmTTLEnv, "0")
		require.Equal(t, defaultRestartArmTTL, restartArmTTLFromEnv())
		t.Setenv(restartArmTTLEnv, "-60")
		require.Equal(t, defaultRestartArmTTL, restartArmTTLFromEnv())
	})
	t.Run("below the floor is clamped up", func(t *testing.T) {
		t.Setenv(restartArmTTLEnv, "1") // 1s < minRestartArmTTL
		require.Equal(t, minRestartArmTTL, restartArmTTLFromEnv(),
			"a too-tight TTL would churn turns; the floor keeps the maintenance window honest")
	})
	t.Run("above the ceiling is clamped down — no configured forever", func(t *testing.T) {
		t.Setenv(restartArmTTLEnv, "999999999")
		require.Equal(t, maxRestartArmTTL, restartArmTTLFromEnv(),
			"the ceiling is the bound: no operator knob can reintroduce the unbounded arm")
	})
	t.Run("a valid configuration is honored", func(t *testing.T) {
		t.Setenv(restartArmTTLEnv, "1800")
		require.Equal(t, 30*time.Minute, restartArmTTLFromEnv())
	})
}

func TestRestartDeadlinePolicyFromEnv(t *testing.T) {
	t.Run("unset defaults to execute (the conservative default)", func(t *testing.T) {
		require.Equal(t, RestartDeadlinePolicyExecute, restartDeadlinePolicyFromEnv())
	})
	t.Run("clear is the operator's choice", func(t *testing.T) {
		t.Setenv(restartDeadlinePolicyEnv, "clear")
		require.Equal(t, RestartDeadlinePolicyClear, restartDeadlinePolicyFromEnv())
	})
	t.Run("garbage refuses to a known policy, never invents one", func(t *testing.T) {
		t.Setenv(restartDeadlinePolicyEnv, "silent")
		require.Equal(t, RestartDeadlinePolicyExecute, restartDeadlinePolicyFromEnv(),
			"SILENT is not an option — an invalid policy falls back to the conservative default")
	})
}

// ---------------------------------------------------------------------------
// The marker shape: the typed reason rides it (AC3)
// ---------------------------------------------------------------------------

func TestArmRestartDeadline_StampsTheLiveArm(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "last-restart-reason.json")
	// The restart class wrote its marker at decision time (the house
	// rule: every class writes at its own decision site).
	require.NoError(t, writeRestartReasonMarker(path, "credential_reload", []string{"API_KEY"}))

	before := time.Now()
	key, err := armRestartDeadline(path, 30*time.Minute, RestartDeadlinePolicyExecute)
	require.NoError(t, err)

	r, ok := readRestartReasonMarker(path, nil)
	require.True(t, ok, "the armed marker must still read")
	require.Equal(t, "credential_reload", r.Reason, "the class's reason is preserved — the deadline rides, it does not replace")
	require.NotNil(t, r.Deadline, "the arm sets the deadline alongside the flag")
	require.WithinDuration(t, before, parseMarkerTime(t, r.Deadline.ArmedAt), 2*time.Second)
	require.Equal(t, key, r.Deadline.ArmedAt, "the arm's key is its identity on the marker — resolutions match on it")
	require.Equal(t, 1800, r.Deadline.TtlSeconds)
	require.Equal(t, RestartDeadlinePolicyExecute, r.Deadline.Policy)
	require.Empty(t, r.Deadline.Outcome, "the arm is live: no outcome yet (the 05:14 on-disk shape)")
}

func TestArmRestartDeadline_NoMarkerToRideIsLoudNotInvented(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "last-restart-reason.json")
	_, err := armRestartDeadline(path, time.Minute, RestartDeadlinePolicyExecute)
	require.Error(t, err,
		"the deadline rides the restart marker — with no class marker there is nothing to ride; the error is loud, never a fabricated reason")
}

// TestArmRestartDeadline_CorruptMarker_LoudErrorNeverWedge (rule 0:
// the unhappy path): a torn/partial marker write on a full PVC must
// surface as the returned error — never a panic, never a silent
// invent, never a gate on the enforcement.
func TestArmRestartDeadline_CorruptMarker_LoudErrorNeverWedge(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "last-restart-reason.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"reason":"credential_re`), 0o640)) // torn write

	_, err := armRestartDeadline(path, time.Minute, RestartDeadlinePolicyExecute)
	require.Error(t, err, "a corrupt marker is a loud error at arm time")
	require.Contains(t, err.Error(), "corrupt marker")

	// The file is left as-is (no partial rewrite), and the resolve leg
	// on the same corrupt marker errors too — never wedges, never
	// panics, never rewrites.
	rerr := resolveRestartDeadlineOutcome(path, "some-key", RestartDeadlineOutcomeExecuted)
	require.Error(t, rerr, "a corrupt marker is a loud error at resolve time")
	require.Contains(t, rerr.Error(), "corrupt marker")
	data, _ := os.ReadFile(path)
	require.Equal(t, `{"reason":"credential_re`, string(data), "the corrupt marker is never rewritten")
}

func TestResolveRestartDeadlineOutcome(t *testing.T) {
	t.Run("the outcome is stamped once, idempotently", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "last-restart-reason.json")
		require.NoError(t, writeRestartReasonMarker(path, "credential_reload", nil))
		key, err := armRestartDeadline(path, time.Hour, RestartDeadlinePolicyClear)
		require.NoError(t, err)

		require.NoError(t, resolveRestartDeadlineOutcome(path, key, RestartDeadlineOutcomeClearedOnDeadline))
		r, ok := readRestartReasonMarker(path, nil)
		require.True(t, ok)
		require.Equal(t, RestartDeadlineOutcomeClearedOnDeadline, r.Deadline.Outcome)
		require.NotEmpty(t, r.Deadline.OutcomeAt, "the outcome is timestamped")

		// A second resolution must not rewrite the first (the marker is
		// write-once per arm — the truthful attribution).
		require.NoError(t, resolveRestartDeadlineOutcome(path, key, RestartDeadlineOutcomeExecuted))
		r, _ = readRestartReasonMarker(path, nil)
		require.Equal(t, RestartDeadlineOutcomeClearedOnDeadline, r.Deadline.Outcome)
	})

	t.Run("a foreign key never stamps another arm's live record (the overlap guard)", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "last-restart-reason.json")
		require.NoError(t, writeRestartReasonMarker(path, "credential_reload", nil))
		_, err := armRestartDeadline(path, time.Hour, RestartDeadlinePolicyExecute)
		require.NoError(t, err)

		// A resolution keyed to a DIFFERENT arm (superseded, or racing)
		// must not touch this live record.
		require.NoError(t, resolveRestartDeadlineOutcome(path, "1970-01-01T00:00:00.000000001Z", RestartDeadlineOutcomeClearedOnDeadline))
		r, ok := readRestartReasonMarker(path, nil)
		require.True(t, ok)
		require.Empty(t, r.Deadline.Outcome, "a foreign arm's resolution must leave the live record unstamped")
	})

	t.Run("a marker that was never armed is untouched (crash/oom shapes)", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "last-restart-reason.json")
		require.NoError(t, writeRestartReasonMarker(path, "oom", nil))
		require.NoError(t, resolveRestartDeadlineOutcome(path, "any-key", RestartDeadlineOutcomeExecuted))
		r, ok := readRestartReasonMarker(path, nil)
		require.True(t, ok)
		require.Nil(t, r.Deadline, "immediate-restart classes never arm — no deadline record may appear")
	})

	t.Run("a missing marker is a no-op (the log is the loud channel)", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, resolveRestartDeadlineOutcome(filepath.Join(dir, "last-restart-reason.json"), "any-key", RestartDeadlineOutcomeExecuted))
	})
}

func TestRestartReasonMarkerJSONShape(t *testing.T) {
	// The wire shape: the deadline record is additive (omitempty) — old
	// readers and old markers are byte-compatible.
	dir := t.TempDir()
	path := filepath.Join(dir, "last-restart-reason.json")
	require.NoError(t, writeRestartReasonMarker(path, "credential_reload", nil))

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NotContains(t, string(data), "deadline", "an unarmed marker carries no deadline key — the old shape is unchanged")

	_, err = armRestartDeadline(path, 2*time.Hour, RestartDeadlinePolicyExecute)
	require.NoError(t, err)
	data, err = os.ReadFile(path)
	require.NoError(t, err)
	var raw map[string]any
	require.NoError(t, json.Unmarshal(data, &raw))
	d, ok := raw["deadline"].(map[string]any)
	require.True(t, ok, "the armed marker gains the deadline record")
	for _, key := range []string{"armedAt", "ttlSeconds", "policy"} {
		_, ok := d[key]
		require.True(t, ok, "deadline.%s must be present", key)
	}
}

// ---------------------------------------------------------------------------
// The born-red pin: armed past the TTL without execution is LOUD (AC4)
// ---------------------------------------------------------------------------

func TestLogRestartReason_ArmedNeverExecutedPastTTL_LoudNotSilent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "last-restart-reason.json")

	// The 05:14 shape, exactly: the class armed a restart two hours ago
	// (TTL one hour), the restart NEVER fired, and the marker still says
	// so — outcome empty. The pre-fix boot reader logged the misleading
	// "opencode restarted" (or Debug-stale silence, since the arm time
	// exceeds the 10-minute staleness threshold). The pin: the boot
	// sweep must be LOUD — a Warn with the typed deadline reason.
	armedAt := time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339)
	marker := fmt.Sprintf(`{"reason":"credential_reload","timestamp":%q,"deadline":{"armedAt":%q,"ttlSeconds":3600,"policy":"execute"}}`,
		armedAt, armedAt)
	require.NoError(t, os.WriteFile(path, []byte(marker), 0o640))

	core, logs := observer.New(zap.DebugLevel)
	logRestartReason(path, core)

	entries := logs.TakeAll()
	var loud *observer.LoggedEntry
	var misattributed bool
	for i := range entries {
		e := entries[i]
		if strings.Contains(e.Message, "armed restart never executed") && e.Level == zap.WarnLevel {
			loud = &entries[i]
		}
		if strings.Contains(e.Message, "opencode restarted") {
			misattributed = true
		}
	}
	require.NotNil(t, loud, "the expired-unresolved arm must WARN loudly (the born-red pin)")
	require.False(t, misattributed, "the boot reader must NOT misattribute an armed-but-never-executed restart as a restart that happened")
	require.NotEmpty(t, loud.Message)
	// The typed reason rides the log too: the class reason + the deadline.
	require.NotZero(t, loud.ContextMap()["reason"])
	require.NotZero(t, loud.ContextMap()["deadline"], "the deadline outcome must be named in the loud line")
	// One-shot: the marker is consumed either way.
	_, err := os.Stat(path)
	require.True(t, os.IsNotExist(err), "the marker is consumed on read (one-shot)")
}

func TestLogRestartReason_ArmedResolved_ExistingBehavior(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "last-restart-reason.json")

	// The resolved shape: the restart fired (idle window or deadline
	// execute) — the outcome is on the marker, so the boot attribution
	// is TRUE, and today's Info line stands. Freshness keys off the
	// outcome (the restart's execution time), not the arm time.
	armedAt := time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339)
	outcomeAt := time.Now().UTC().Add(-2 * time.Minute).Format(time.RFC3339)
	marker := fmt.Sprintf(`{"reason":"credential_reload","timestamp":%q,"deadline":{"armedAt":%q,"ttlSeconds":3600,"policy":"execute","outcome":"executed_on_deadline","outcomeAt":%q}}`,
		armedAt, armedAt, outcomeAt)
	require.NoError(t, os.WriteFile(path, []byte(marker), 0o640))

	core, logs := observer.New(zap.InfoLevel)
	logRestartReason(path, core)

	var info bool
	for _, e := range logs.TakeAll() {
		if e.Message == "opencode restarted" && e.Level == zap.InfoLevel {
			info = true
		}
	}
	require.True(t, info, "a resolved arm is a truthful restart attribution — the existing Info line")
}

// ---------------------------------------------------------------------------
// The supervisor sweep enforces the TTL (AC2)
// ---------------------------------------------------------------------------

// busyForeverSource is a deferBusySource whose one session is busy and
// PROGRESSING forever: #1342's progress-keyed defer holds the arm open
// indefinitely — the exact production shape the deadline must close.
type busyForeverSource struct{ calls int }

func (b *busyForeverSource) anyBusyOrUnknown() bool { return true }
func (b *busyForeverSource) listBusy() []string     { return []string{"ses_churn"} }
func (b *busyForeverSource) busyPartitions(time.Duration) (progressing, stalled []string) {
	return []string{"ses_churn"}, nil
}

func swapPackageLog(t *testing.T) *observer.ObservedLogs {
	t.Helper()
	core, logs := observer.New(zap.DebugLevel)
	old := log
	log = zap.New(core)
	t.Cleanup(func() { log = old })
	return logs
}

func TestMakeSessionAwareRestartDecision_DeadlineExecutePolicy(t *testing.T) {
	logs := swapPackageLog(t)
	proc := &seamProc{}
	src := &busyForeverSource{}
	pa := newPendingApplyTracker()

	dir := t.TempDir()
	markerPath := filepath.Join(dir, "last-restart-reason.json")
	require.NoError(t, writeRestartReasonMarker(markerPath, "credential_reload", nil))

	decided := makeSessionAwareRestartDecision(context.Background(), proc, src, restartDecisionConfig{
		PollInterval:       5 * time.Millisecond,
		StallBound:         restartStallBound,
		GraceWindow:        time.Millisecond,
		ArmTTL:             80 * time.Millisecond,
		DeadlinePolicy:     RestartDeadlinePolicyExecute,
		DeadlineMarkerPath: markerPath,
		PendingApply:       pa,
	})
	require.False(t, decided, "busy source → the restart armed (deferred)")

	require.Eventually(t, func() bool { return proc.restarts.Load() == 1 },
		5*time.Second, 5*time.Millisecond,
		"the conservative default: the deadline passes, the armed restart EXECUTES")

	r, ok := readRestartReasonMarker(markerPath, nil)
	require.True(t, ok)
	require.Equal(t, RestartDeadlineOutcomeExecutedOnDeadline, r.Deadline.Outcome,
		"the typed reason rides the marker: executed_on_deadline")

	var warned bool
	for _, e := range logs.TakeAll() {
		if e.Level == zap.WarnLevel && strings.Contains(e.Message, "deadline") {
			warned = true
		}
	}
	require.True(t, warned, "the execute leg is loud: a Warn names the deadline enforcement")
	require.Nil(t, pa.snapshot(), "the arm cleared → the pendingApply surface drops")
	require.InDelta(t, 1.0, testutil.ToFloat64(restartDeadlineEnforcements.WithLabelValues(RestartDeadlinePolicyExecute, RestartDeadlineOutcomeExecutedOnDeadline)), 0.001,
		"the enforcement is counted (policy + outcome labels)")
}

func TestMakeSessionAwareRestartDecision_DeadlineClearPolicy(t *testing.T) {
	logs := swapPackageLog(t)
	proc := &seamProc{}
	src := &busyForeverSource{}
	pa := newPendingApplyTracker()

	dir := t.TempDir()
	markerPath := filepath.Join(dir, "last-restart-reason.json")
	require.NoError(t, writeRestartReasonMarker(markerPath, "credential_reload", nil))

	decided := makeSessionAwareRestartDecision(context.Background(), proc, src, restartDecisionConfig{
		PollInterval:       5 * time.Millisecond,
		StallBound:         restartStallBound,
		GraceWindow:        time.Millisecond,
		ArmTTL:             80 * time.Millisecond,
		DeadlinePolicy:     RestartDeadlinePolicyClear,
		DeadlineMarkerPath: markerPath,
		PendingApply:       pa,
	})
	require.False(t, decided)

	require.Eventually(t, func() bool {
		r, ok := readRestartReasonMarker(markerPath, nil)
		return ok && r.Deadline != nil && r.Deadline.Outcome == RestartDeadlineOutcomeClearedOnDeadline
	}, 5*time.Second, 5*time.Millisecond,
		"the operator's clear policy: the deadline passes, the arm clears WITH the typed reason on the marker")

	require.Never(t, func() bool { return proc.restarts.Load() > 0 },
		150*time.Millisecond, 25*time.Millisecond,
		"the clear leg never restarts the process")

	var warned bool
	for _, e := range logs.TakeAll() {
		if e.Level == zap.WarnLevel && strings.Contains(e.Message, "deadline") {
			warned = true
		}
	}
	require.True(t, warned, "the clear leg is loud too — SILENT is not an option")
	require.Nil(t, pa.snapshot(), "the arm cleared → the pendingApply surface drops")
	require.InDelta(t, 1.0, testutil.ToFloat64(restartDeadlineEnforcements.WithLabelValues(RestartDeadlinePolicyClear, RestartDeadlineOutcomeClearedOnDeadline)), 0.001)
}

func TestMakeSessionAwareRestartDecision_ArmStampsDeadlineOnMarker(t *testing.T) {
	proc := &seamProc{}
	src := &busyForeverSource{}

	dir := t.TempDir()
	markerPath := filepath.Join(dir, "last-restart-reason.json")
	require.NoError(t, writeRestartReasonMarker(markerPath, "credential_reload", nil))

	decided := makeSessionAwareRestartDecision(context.Background(), proc, src, restartDecisionConfig{
		PollInterval:       10 * time.Second, // long: the tick never fires in this test
		ArmTTL:             90 * time.Minute,
		DeadlinePolicy:     RestartDeadlinePolicyClear,
		DeadlineMarkerPath: markerPath,
	})
	require.False(t, decided, "armed")

	r, ok := readRestartReasonMarker(markerPath, nil)
	require.True(t, ok)
	require.NotNil(t, r.Deadline, "the arm sets the deadline alongside the flag — synchronously, from arm time (the 05:14 on-disk shape)")
	require.Equal(t, RestartDeadlinePolicyClear, r.Deadline.Policy)
	require.Equal(t, 5400, r.Deadline.TtlSeconds)
	require.Empty(t, r.Deadline.Outcome)
}

func TestMakeSessionAwareRestartDecision_IdleWindowResolvesLoud(t *testing.T) {
	// The idle window is the arm's normal resolution: never silent
	// either — the outcome rides the marker (the model's NeverSilent:
	// EVERY resolution stamps it).
	proc := &seamProc{}
	src := &fakeDeferSource{script: []fakeSourceAnswer{{busy: []string{"ses_1"}}, {}}}
	startScriptAdvancer(t, src, 25*time.Millisecond)

	dir := t.TempDir()
	markerPath := filepath.Join(dir, "last-restart-reason.json")
	require.NoError(t, writeRestartReasonMarker(markerPath, "credential_reload", nil))

	decided := makeSessionAwareRestartDecision(context.Background(), proc, src, restartDecisionConfig{
		PollInterval:       5 * time.Millisecond,
		StallBound:         restartStallBound,
		GraceWindow:        time.Millisecond,
		ArmTTL:             time.Hour, // far away: the deadline is NOT what fires here
		DeadlineMarkerPath: markerPath,
	})
	require.False(t, decided)

	require.Eventually(t, func() bool { return proc.restarts.Load() == 1 },
		5*time.Second, 5*time.Millisecond,
		"the idle window fires the armed restart")

	r, ok := readRestartReasonMarker(markerPath, nil)
	require.True(t, ok)
	require.Equal(t, RestartDeadlineOutcomeExecuted, r.Deadline.Outcome,
		"the idle-window resolution stamps the marker too — no resolution is silent")
}

func TestMakeSessionAwareRestartDecision_NoMarkerPath_StillEnforces(t *testing.T) {
	// Tests and unwired topologies pass no marker path: the deadline
	// machinery still enforces (restart + logs + metric) — the marker is
	// observability, never a gate.
	proc := &seamProc{}
	src := &busyForeverSource{}

	decided := makeSessionAwareRestartDecision(context.Background(), proc, src, restartDecisionConfig{
		PollInterval:   5 * time.Millisecond,
		StallBound:     restartStallBound,
		GraceWindow:    time.Millisecond,
		ArmTTL:         80 * time.Millisecond,
		DeadlinePolicy: RestartDeadlinePolicyExecute,
	})
	require.False(t, decided)

	require.Eventually(t, func() bool { return proc.restarts.Load() == 1 },
		5*time.Second, 5*time.Millisecond,
		"the sweep enforces the TTL with or without the marker surface")
}

// parseMarkerTime parses a marker RFC3339 field, failing the test loudly
// on a bad value.
func parseMarkerTime(t *testing.T, s string) time.Time {
	t.Helper()
	ts, err := time.Parse(time.RFC3339, s)
	require.NoError(t, err, "marker timestamps are RFC3339")
	return ts
}

// ---------------------------------------------------------------------------
// Review round 1: the overlap and clear-attribution pins
// ---------------------------------------------------------------------------

// TestMakeSessionAwareRestartDecision_TwoOverlappingArms_OutcomeStaysWithItsArm
// pins the keyed-stamp contract end to end: two restart classes defer
// concurrently (overlapping arms — reachable: the restart decision runs
// outside applyMu; the wedge storm guard is fire-rate, not overlap).
// The shared marker is a single surface: the NEWEST decision owns it,
// and each arm's resolution stamps ONLY its own record — arm A's
// enforcement must never stamp arm B's live record (and the write-once
// guard must never block B's truthful stamp).
func TestMakeSessionAwareRestartDecision_TwoOverlappingArms_OutcomeStaysWithItsArm(t *testing.T) {
	proc := &seamProc{}
	src := &busyForeverSource{}
	pa := newPendingApplyTracker()

	dir := t.TempDir()
	markerPath := filepath.Join(dir, "last-restart-reason.json")

	// Class A arms first (credential class marker, clear policy, the
	// LATER deadline).
	require.NoError(t, writeRestartReasonMarker(markerPath, "credential_reload", nil))
	decidedA := makeSessionAwareRestartDecision(context.Background(), proc, src, restartDecisionConfig{
		PollInterval:       5 * time.Millisecond,
		StallBound:         restartStallBound,
		GraceWindow:        time.Millisecond,
		ArmTTL:             500 * time.Millisecond,
		DeadlinePolicy:     RestartDeadlinePolicyClear,
		DeadlineMarkerPath: markerPath,
		PendingApply:       pa,
	})
	require.False(t, decidedA, "arm A armed")

	// Class B arms 40ms later (wedge class marker at its decision site —
	// the full rewrite that supersedes A's record), the EARLIER deadline
	// and the execute policy.
	time.Sleep(40 * time.Millisecond)
	require.NoError(t, writeRestartReasonMarker(markerPath, "prompt_path_wedge", nil))
	decidedB := makeSessionAwareRestartDecision(context.Background(), proc, src, restartDecisionConfig{
		PollInterval:       5 * time.Millisecond,
		StallBound:         restartStallBound,
		GraceWindow:        time.Millisecond,
		ArmTTL:             40 * time.Millisecond,
		DeadlinePolicy:     RestartDeadlinePolicyExecute,
		DeadlineMarkerPath: markerPath,
		PendingApply:       pa,
	})
	require.False(t, decidedB, "arm B armed (overlapping)")

	// B resolves first: the marker must carry B's outcome on B's record.
	require.Eventually(t, func() bool {
		r, ok := readRestartReasonMarker(markerPath, nil)
		return ok && r.Deadline != nil && r.Deadline.Outcome == RestartDeadlineOutcomeExecutedOnDeadline
	}, 3*time.Second, 5*time.Millisecond, "arm B resolves at its deadline")
	require.Equal(t, 1, int(proc.restarts.Load()), "B executes (the conservative default); A clears (never restarts)")

	bKey := func() string {
		r, _ := readRestartReasonMarker(markerPath, nil)
		return r.Deadline.ArmedAt
	}()

	// A resolves later: keyed to ITS (superseded) record, A's stamp must
	// no-op — the marker keeps B's attribution, never A's.
	time.Sleep(600 * time.Millisecond)
	r, ok := readRestartReasonMarker(markerPath, nil)
	require.True(t, ok)
	require.Equal(t, "prompt_path_wedge", r.Reason, "the newest decision owns the marker")
	require.Equal(t, bKey, r.Deadline.ArmedAt, "A's resolution never stamps B's record — the outcome stays with its arm")
	require.Equal(t, RestartDeadlineOutcomeExecutedOnDeadline, r.Deadline.Outcome, "B's truthful stamp stands")
	require.Equal(t, 1, int(proc.restarts.Load()), "A's clear leg fired no restart")
	require.Nil(t, pa.snapshot(), "both arms cleared the pendingApply surface")
}

// TestLogRestartReason_ArmedCleared_NoFalseRestartAttribution pins the
// clear leg's cross-boot truth: the clear policy fires NO restart, so
// the boot reader must never log "opencode restarted" for a
// cleared_on_deadline arm — the outcome-aware line names the clear.
func TestLogRestartReason_ArmedCleared_NoFalseRestartAttribution(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "last-restart-reason.json")

	armedAt := time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339)
	outcomeAt := time.Now().UTC().Add(-2 * time.Minute).Format(time.RFC3339)
	marker := fmt.Sprintf(`{"reason":"credential_reload","timestamp":%q,"deadline":{"armedAt":%q,"ttlSeconds":3600,"policy":"clear","outcome":"cleared_on_deadline","outcomeAt":%q}}`,
		armedAt, armedAt, outcomeAt)
	require.NoError(t, os.WriteFile(path, []byte(marker), 0o640))

	core, logs := observer.New(zap.DebugLevel)
	logRestartReason(path, core)

	var cleared, falseRestart bool
	for _, e := range logs.TakeAll() {
		if strings.Contains(e.Message, "cleared at its deadline") {
			cleared = true
		}
		if e.Message == "opencode restarted" {
			falseRestart = true
		}
	}
	require.True(t, cleared, "a cleared arm logs the outcome-aware line (no restart was fired)")
	require.False(t, falseRestart, "the clear leg never restarts — the boot reader must not claim a restart")
}

// TestMakeSessionAwareRestartDecision_CorruptMarker_StillEnforces pins
// rule 0 end to end: a torn marker write (full PVC, partial flush) at
// ARM time fails loudly and the deadline still enforces — the marker is
// observability, never a gate on the sweep.
func TestMakeSessionAwareRestartDecision_CorruptMarker_StillEnforces(t *testing.T) {
	proc := &seamProc{}
	src := &busyForeverSource{}

	dir := t.TempDir()
	markerPath := filepath.Join(dir, "last-restart-reason.json")
	require.NoError(t, os.WriteFile(markerPath, []byte(`{"reason":"credential_re`), 0o640)) // torn write

	decided := makeSessionAwareRestartDecision(context.Background(), proc, src, restartDecisionConfig{
		PollInterval:       5 * time.Millisecond,
		StallBound:         restartStallBound,
		GraceWindow:        time.Millisecond,
		ArmTTL:             80 * time.Millisecond,
		DeadlinePolicy:     RestartDeadlinePolicyExecute,
		DeadlineMarkerPath: markerPath,
	})
	require.False(t, decided, "the arm still defers (the marker never gates)")

	require.Eventually(t, func() bool { return proc.restarts.Load() == 1 },
		5*time.Second, 5*time.Millisecond,
		"the sweep enforces the TTL even when the marker is corrupt")
}
