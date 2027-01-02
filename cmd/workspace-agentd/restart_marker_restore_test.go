// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zapcore"
)

// tsk-dawning-oregano-reprints: sidecar boot restores the tmpfs marker
// from the PVC twin; every marker write logs its outcome.

func withSidecarMode(t *testing.T, on bool) {
	t.Helper()
	orig := agentdRunsAsSidecar
	t.Cleanup(func() { agentdRunsAsSidecar = orig })
	agentdRunsAsSidecar = on
}

func seedPVCTwin(t *testing.T, platformDir string, m restartReason) []byte {
	t.Helper()
	data, err := json.Marshal(m)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(platformDir, 0o750))
	require.NoError(t, os.WriteFile(platformRestartMarkerPath(platformDir), data, 0o660))
	return data
}

func TestSidecarBoot_RestoresRestartMarkerFromPVCTwin(t *testing.T) {
	withSidecarMode(t, true)
	platformDir := filepath.Join(t.TempDir(), "platform")
	markerPath := filepath.Join(t.TempDir(), "sandbox-runtime", "last-restart-reason.json")
	t.Setenv("LLMSAFESPACES_PLATFORM_DIR", platformDir)
	t.Setenv("LLMSAFESPACES_RESTART_MARKER_PATH", markerPath)

	ts := time.Now().UTC().Format(time.RFC3339)
	want := seedPVCTwin(t, platformDir, restartReason{
		Reason: RestartReasonAgentRefresh, Timestamp: ts, AgentReason: "pod wedged, refreshing",
		PendingTurn: &PendingTurnHint{SessionID: "ses_1", InstructionID: "msg_1"},
	})
	pvcFi, err := os.Stat(platformRestartMarkerPath(platformDir))
	require.NoError(t, err)

	recorded, core := testObserver(t)
	restoreRestartMarkerAtSidecarBoot(core)

	got, err := os.ReadFile(markerPath)
	require.NoError(t, err, "the /sandbox-runtime copy must exist")
	assert.Equal(t, want, got, "byte-identical content")
	fi, err := os.Stat(markerPath)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o640), fi.Mode().Perm(), "the pod-local plane's cross-uid mode")
	assert.True(t, fi.ModTime().Equal(pvcFi.ModTime()), "the twin's mtime carries over")
	assert.FileExists(t, platformRestartMarkerPath(platformDir), "the PVC twin is copied, never consumed")

	entries := recorded.FilterMessage("restart-reason marker restored from PVC twin").All()
	require.Len(t, entries, 1, "exactly one info line")
	assert.Equal(t, zapcore.InfoLevel, entries[0].Level)
	fields := entries[0].ContextMap()
	assert.Equal(t, RestartReasonAgentRefresh, fields["reason"])
	assert.Equal(t, ts, fields["timestamp"])
	assert.Equal(t, 1, recorded.Len(), "no other log lines on the happy path")

	// The restored marker is what the boot reader resolves.
	m, ok := readRestartReasonMarker(markerPath, nopCore())
	require.True(t, ok)
	assert.Equal(t, "pod wedged, refreshing", m.AgentReason)
}

func TestSidecarBoot_NoPVCTwin_NoFileNoError(t *testing.T) {
	withSidecarMode(t, true)
	platformDir := filepath.Join(t.TempDir(), "platform")
	markerPath := filepath.Join(t.TempDir(), "sandbox-runtime", "last-restart-reason.json")
	t.Setenv("LLMSAFESPACES_PLATFORM_DIR", platformDir)
	t.Setenv("LLMSAFESPACES_RESTART_MARKER_PATH", markerPath)

	recorded, core := testObserver(t)
	restoreRestartMarkerAtSidecarBoot(core)

	assert.NoFileExists(t, markerPath)
	assert.Equal(t, 0, recorded.Len(), "a clean boot is silent")
}

// In-pod (single-container) mode is untouched: the restore never runs,
// even with a PVC twin present and the env pointing at a writable path.
func TestInPodBoot_DoesNotRestoreRestartMarker(t *testing.T) {
	withSidecarMode(t, false)
	platformDir := filepath.Join(t.TempDir(), "platform")
	markerPath := filepath.Join(t.TempDir(), "restart-reason")
	t.Setenv("LLMSAFESPACES_PLATFORM_DIR", platformDir)
	t.Setenv("LLMSAFESPACES_RESTART_MARKER_PATH", markerPath)
	seedPVCTwin(t, platformDir, restartReason{Reason: RestartReasonAgentRefresh, Timestamp: time.Now().UTC().Format(time.RFC3339)})

	recorded, core := testObserver(t)
	restoreRestartMarkerAtSidecarBoot(core)

	assert.NoFileExists(t, markerPath, "in-pod mode must not gain a restored marker")
	assert.Equal(t, 0, recorded.Len())
}

// A sidecar-only container restart inside a live pod must not clobber a
// newer marker the supervisor wrote since the twin.
func TestRestoreRestartMarker_KeepsNewerPodLocalMarker(t *testing.T) {
	platformDir := filepath.Join(t.TempDir(), "platform")
	markerPath := filepath.Join(t.TempDir(), "last-restart-reason.json")
	seedPVCTwin(t, platformDir, restartReason{Reason: RestartReasonAgentRefresh, Timestamp: "t0"})
	past := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(platformRestartMarkerPath(platformDir), past, past))
	require.NoError(t, os.WriteFile(markerPath+".uid1000", []byte(`{"reason":"crash","timestamp":"t1"}`), 0o640))

	assert.False(t, restoreRestartMarkerFromPVC(platformRestartMarkerPath(platformDir), markerPath, nopCore()))
	assert.NoFileExists(t, markerPath)
	m, ok := readRestartReasonMarker(markerPath, nopCore())
	require.True(t, ok)
	assert.Equal(t, "crash", m.Reason)
}

func TestRestoreRestartMarker_CorruptTwinWarnsAndSkips(t *testing.T) {
	platformDir := filepath.Join(t.TempDir(), "platform")
	markerPath := filepath.Join(t.TempDir(), "last-restart-reason.json")
	require.NoError(t, os.MkdirAll(platformDir, 0o750))
	require.NoError(t, os.WriteFile(platformRestartMarkerPath(platformDir), []byte("{nope"), 0o660))

	recorded, core := testObserver(t)
	assert.False(t, restoreRestartMarkerFromPVC(platformRestartMarkerPath(platformDir), markerPath, core))
	assert.NoFileExists(t, markerPath)
	require.Equal(t, 1, recorded.FilterLevelExact(zapcore.WarnLevel).Len())
}

func TestRestoreRestartMarker_WriteFailureWarns(t *testing.T) {
	platformDir := filepath.Join(t.TempDir(), "platform")
	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	require.NoError(t, os.WriteFile(blocker, nil, 0o600))
	seedPVCTwin(t, platformDir, restartReason{Reason: "crash", Timestamp: "t"})

	recorded, core := testObserver(t)
	assert.False(t, restoreRestartMarkerFromPVC(platformRestartMarkerPath(platformDir), filepath.Join(blocker, "m.json"), core))
	warns := recorded.FilterMessage("restart-reason marker write failed").All()
	require.Len(t, warns, 1)
	assert.Equal(t, zapcore.WarnLevel, warns[0].Level)
}

func TestRestartMarkerWrites_LogSuccess(t *testing.T) {
	recorded := withObservedGlobalLog(t)
	dir := t.TempDir()

	require.NoError(t, writeRestartReasonMarker(filepath.Join(dir, "local.json"), "crash", nil))
	require.NoError(t, writePlatformRestartReason(filepath.Join(dir, "platform", "last-restart-reason.json"),
		restartReason{Reason: RestartReasonAgentRefresh, Timestamp: "ts"}))

	entries := recorded.FilterMessage("restart-reason marker written").All()
	require.Len(t, entries, 2)
	planes := map[string]string{}
	for _, e := range entries {
		assert.Equal(t, zapcore.InfoLevel, e.Level)
		f := e.ContextMap()
		planes[f["plane"].(string)] = f["reason"].(string)
	}
	assert.Equal(t, map[string]string{"pod-local": "crash", "pvc": RestartReasonAgentRefresh}, planes)
}

func TestRestartMarkerWrites_LogFailure(t *testing.T) {
	recorded := withObservedGlobalLog(t)
	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	require.NoError(t, os.WriteFile(blocker, nil, 0o600))

	require.Error(t, writeRestartReasonMarker(filepath.Join(blocker, "local.json"), "oom", nil))
	require.Error(t, writePlatformRestartReason(filepath.Join(blocker, "last-restart-reason.json"),
		restartReason{Reason: RestartReasonAgentRefresh}))

	warns := recorded.FilterMessage("restart-reason marker write failed").All()
	require.Len(t, warns, 2)
	for _, w := range warns {
		assert.Equal(t, zapcore.WarnLevel, w.Level)
		assert.NotEmpty(t, w.ContextMap()["error"])
	}
	assert.Equal(t, 0, recorded.FilterMessage("restart-reason marker written").Len())
}

// refresh_workspace's two-plane write logs both outcomes.
func TestAgentRefreshMarkers_LogBothPlanes(t *testing.T) {
	recorded := withObservedGlobalLog(t)
	t.Setenv("LLMSAFESPACES_RESTART_MARKER_PATH", filepath.Join(t.TempDir(), "last-restart-reason.json"))
	t.Setenv("LLMSAFESPACES_PLATFORM_DIR", filepath.Join(t.TempDir(), "platform"))

	writeAgentRefreshRestartMarkers("refreshing because reasons", nil)

	entries := recorded.FilterMessage("restart-reason marker written").All()
	require.Len(t, entries, 2)
	seen := map[string]bool{}
	for _, e := range entries {
		seen[e.ContextMap()["plane"].(string)] = true
	}
	assert.True(t, seen["pod-local"] && seen["pvc"])
}

func TestRestartMarkerLogger_FallsBackWhenGlobalUnset(t *testing.T) {
	prev := log
	log = nil
	t.Cleanup(func() { log = prev })
	require.NotNil(t, restartMarkerLogger(), "supervise-* processes never assign the global logger")
}
