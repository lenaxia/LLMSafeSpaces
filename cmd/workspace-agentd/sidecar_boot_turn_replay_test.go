// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// sidecar_boot_turn_replay_test.go — the sidecar leg of the #2420 item-6
// boot turn replay (the GAP row #2694's loop inventory found): sidecar
// mode never ran startBootTurnReplay, so a pod restart dropped the
// replay of the turn it cut. The sidecar now reads the hint from the PVC
// restart marker and starts the replay through authorityLoopTable's
// boot_turn_replay row, on the runtime #1732 supervisor's own ledger.

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zapcore"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	"github.com/lenaxia/llmsafespaces/pkg/agentd/sharedmode"
)

type sidecarReplayFixture struct {
	harness  *replayFakeHarness
	client   *OpenCodeClient
	platform string // the PVC twin: platform/last-restart-reason.json
	pod      string // the pod-local tmpfs marker
}

func newSidecarReplayFixture(t *testing.T) *sidecarReplayFixture {
	t.Helper()
	harness := newReplayFakeHarness()
	srv := harness.serve(t)
	setAgentAddr(srv.URL)
	t.Cleanup(func() { setAgentAddr("http://127.0.0.1:4096") })
	origIDs := bootReplayWorkerIDs
	bootReplayWorkerIDs = func() []string { return nil }
	t.Cleanup(func() { bootReplayWorkerIDs = origIDs })
	dir := t.TempDir()
	return &sidecarReplayFixture{
		harness:  harness,
		client:   v2TestClient(srv),
		platform: filepath.Join(dir, "platform", "last-restart-reason.json"),
		pod:      filepath.Join(dir, "sandbox-runtime", "last-restart-reason.json"),
	}
}

func (f *sidecarReplayFixture) supervisor() *turnResumeSupervisor {
	sup := newTurnResumeSupervisor(f.client)
	sup.credResolver = &fakeCredentialResolver{failUntil: 0}
	return sup
}

// writeRefreshMarker writes the refresh's PVC marker exactly as
// writeAgentRefreshRestartMarkers does.
func (f *sidecarReplayFixture) writeRefreshMarker(t *testing.T, hint PendingTurnHint) {
	t.Helper()
	require.NoError(t, writePlatformRestartReason(f.platform, restartReason{
		Reason:      RestartReasonAgentRefresh,
		Timestamp:   time.Now().UTC().Format(time.RFC3339),
		AgentReason: "the harness wedged; refreshing the pod",
		PendingTurn: &hint,
	}))
}

func (f *sidecarReplayFixture) readHint() (PendingTurnHint, bool) {
	return readSidecarBootPendingTurnHint(f.platform, f.pod, zapcore.NewNopCore(), isStaleRestartReason)
}

// bootSidecar runs the sidecar's boot sequence for the replay: read the
// marker, then arm the table for sidecar-opencode with the production
// boot-replay starter (the other rows record only).
func (f *sidecarReplayFixture) bootSidecar(t *testing.T, sup *turnResumeSupervisor, ready func(context.Context)) {
	t.Helper()
	hint, ok := f.readHint()
	var order []string
	s := recordingStarters(&order)
	s.bootReplay = productionAuthorityLoopStarters.bootReplay
	startAuthorityLoops(context.Background(), &sessionstate.Authority{}, f.client, topologySidecarOpencode,
		bootTurnReplayInputs{supervisor: sup, hint: hint, hasHint: ok, ready: ready}, s)
}

func assertConsumed(t *testing.T, path string) {
	t.Helper()
	_, err := os.Stat(path)
	assert.True(t, os.IsNotExist(err), "%s must be consumed", path)
}

// Marker present → exactly one replay of the cut instruction, after the
// gate, with the idempotent id; the marker is consumed.
func TestSidecarBootReplay_MarkerPresent_ReplaysOnce(t *testing.T) {
	f := newSidecarReplayFixture(t)
	f.harness.addSession("ses_cut", fakeEvidenceRow{ID: "msg_0007", Role: "user"})
	f.writeRefreshMarker(t, PendingTurnHint{SessionID: "ses_cut", InstructionID: "msg_0007"})

	gate := make(chan struct{})
	f.bootSidecar(t, f.supervisor(), func(ctx context.Context) { <-gate })
	assertConsumed(t, f.platform)

	time.Sleep(100 * time.Millisecond)
	assert.Equal(t, 0, f.harness.fireCount("ses_cut"), "the replay waits for its gate (SSE connected + credential sweep)")
	close(gate)
	require.Eventually(t, func() bool { return f.harness.fireCount("ses_cut") == 1 }, 3*time.Second, 20*time.Millisecond)
	time.Sleep(100 * time.Millisecond)
	fires := f.harness.firesFor("ses_cut")
	require.Len(t, fires, 1, "exactly one replay")
	assert.Equal(t, "msg_resume_0007", fires[0].ResumeID)
	assert.Equal(t, TurnResumeText, fires[0].Text)
}

// Marker absent → no replay (the sweep arm has no dangling worker).
func TestSidecarBootReplay_MarkerAbsent_NoReplay(t *testing.T) {
	f := newSidecarReplayFixture(t)
	f.harness.addSession("ses_cut", fakeEvidenceRow{ID: "msg_0007", Role: "user"})

	_, ok := f.readHint()
	require.False(t, ok)
	require.NoError(t, runBootTurnReplay(context.Background(), f.client, PendingTurnHint{}, false, f.supervisor()))
	assert.Equal(t, 0, f.harness.fireCount("ses_cut"))
}

// A sidecar-container restart after the first boot finds the marker
// already consumed: the second boot replays nothing.
func TestSidecarBootReplay_SecondBoot_NoSecondReplay(t *testing.T) {
	f := newSidecarReplayFixture(t)
	f.harness.addSession("ses_cut", fakeEvidenceRow{ID: "msg_0007", Role: "user"})
	f.writeRefreshMarker(t, PendingTurnHint{SessionID: "ses_cut", InstructionID: "msg_0007"})

	hint, ok := f.readHint()
	require.True(t, ok)
	require.NoError(t, runBootTurnReplay(context.Background(), f.client, hint, ok, f.supervisor()))
	require.Equal(t, 1, f.harness.fireCount("ses_cut"))

	hint, ok = f.readHint()
	require.False(t, ok, "the hint is one-shot: the first boot consumed both marker copies")
	require.NoError(t, runBootTurnReplay(context.Background(), f.client, hint, ok, f.supervisor()))
	assert.Equal(t, 1, f.harness.fireCount("ses_cut"))
}

// The runtime #1732 supervisor and the boot replay share one ledger: a
// resume the runtime arm already fired for the session refuses the boot
// replay's fire (cooldown), and the boot fire refuses the runtime's.
func TestSidecarBootReplay_NoDoubleFireWithRuntimeSupervisor(t *testing.T) {
	t.Run("runtime first", func(t *testing.T) {
		f := newSidecarReplayFixture(t)
		f.harness.addSession("ses_cut", fakeEvidenceRow{ID: "msg_0007", Role: "user"})
		sup := f.supervisor()
		sup.resumeWithIDCtx(context.Background(), "ses_cut", "")
		require.Equal(t, 1, f.harness.fireCount("ses_cut"))

		f.writeRefreshMarker(t, PendingTurnHint{SessionID: "ses_cut", InstructionID: "msg_0007"})
		hint, ok := f.readHint()
		require.NoError(t, runBootTurnReplay(context.Background(), f.client, hint, ok, sup))
		assert.Equal(t, 1, f.harness.fireCount("ses_cut"))
	})
	t.Run("boot first", func(t *testing.T) {
		f := newSidecarReplayFixture(t)
		f.harness.addSession("ses_cut", fakeEvidenceRow{ID: "msg_0007", Role: "user"})
		f.writeRefreshMarker(t, PendingTurnHint{SessionID: "ses_cut", InstructionID: "msg_0007"})
		sup := f.supervisor()
		hint, ok := f.readHint()
		require.NoError(t, runBootTurnReplay(context.Background(), f.client, hint, ok, sup))
		require.Equal(t, 1, f.harness.fireCount("ses_cut"))

		sup.mu.Lock()
		eligible := sup.eligibleLocked(sup.stateFor("ses_cut"), sup.now())
		sup.mu.Unlock()
		assert.False(t, eligible, "the runtime classifier's next fire for the session is refused by the shared cooldown")
	})
}

// Sidecar mode: agentd can restart while the harness keeps running. A
// turn the harness is running has the same dangling-user tail as a cut
// one and must not be re-prompted (TurnLifecycle.tla InfraResume ~busy).
func TestSidecarBootReplay_LiveTurnNeverReplayed(t *testing.T) {
	f := newSidecarReplayFixture(t)
	f.harness.addSession("ses_live", fakeEvidenceRow{ID: "msg_0007", Role: "user"})
	f.harness.addSession("ses_worker", fakeEvidenceRow{ID: "msg_0009", Role: "user"})
	f.harness.active["ses_live"] = true
	f.harness.active["ses_worker"] = true
	bootReplayWorkerIDs = func() []string { return []string{"ses_worker"} }

	require.NoError(t, runBootTurnReplay(context.Background(), f.client,
		PendingTurnHint{SessionID: "ses_live", InstructionID: "msg_0007"}, true, f.supervisor()))
	assert.Equal(t, 0, f.harness.fireCount("ses_live"), "hint arm: a live turn is not a cut")
	assert.Equal(t, 0, f.harness.fireCount("ses_worker"), "sweep arm: a live turn is not a cut")
}

// The pod-local marker covers a sidecar-container restart in a live pod
// (the PVC copy write failed); stale and non-refresh markers carry no
// hint.
func TestReadSidecarBootPendingTurnHint(t *testing.T) {
	t.Run("pod-local fallback", func(t *testing.T) {
		f := newSidecarReplayFixture(t)
		require.NoError(t, writeRestartReasonMarkerValue(f.pod, restartReason{
			Reason: RestartReasonAgentRefresh, Timestamp: time.Now().UTC().Format(time.RFC3339),
			PendingTurn: &PendingTurnHint{SessionID: "ses_cut"},
		}))
		hint, ok := f.readHint()
		require.True(t, ok)
		assert.Equal(t, "ses_cut", hint.SessionID)
		assertConsumed(t, f.pod)
	})
	t.Run("stale", func(t *testing.T) {
		f := newSidecarReplayFixture(t)
		require.NoError(t, writePlatformRestartReason(f.platform, restartReason{
			Reason: RestartReasonAgentRefresh, Timestamp: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339),
			PendingTurn: &PendingTurnHint{SessionID: "ses_cut"},
		}))
		_, ok := f.readHint()
		assert.False(t, ok)
		assertConsumed(t, f.platform)
	})
	t.Run("not a refresh", func(t *testing.T) {
		f := newSidecarReplayFixture(t)
		require.NoError(t, writePlatformRestartReason(f.platform, restartReason{
			Reason: "crash", Timestamp: time.Now().UTC().Format(time.RFC3339),
		}))
		_, ok := f.readHint()
		assert.False(t, ok)
	})
}

// The sidecar (uid 2000) reads the PVC marker through the pod's shared
// gid 1000: the writer creates it group-readable, and it is on the
// sharedmode allowlist so a legacy uid-1000 copy is repaired on a flip
// (#2672). K15 exercises the real cross-uid read on kind.
func TestSidecarBootReplay_PVCMarkerIsGroupReadable(t *testing.T) {
	f := newSidecarReplayFixture(t)
	f.writeRefreshMarker(t, PendingTurnHint{SessionID: "ses_cut"})
	fi, err := os.Stat(f.platform)
	require.NoError(t, err)
	assert.NotZero(t, fi.Mode().Perm()&0o040, "group-read: the sidecar reads a marker the other uid wrote")
	assert.True(t, slices.Contains(sharedmode.PlatformState.Files, "last-restart-reason.json"))
	assert.True(t, slices.Contains(sharedmode.PlatformState.Files, "last-restart-reason.json.tmp"))
}
