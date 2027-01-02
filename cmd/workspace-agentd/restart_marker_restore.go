// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"encoding/json"
	"os"
	"path/filepath"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// platformRestartMarkerName is the PVC twin's file name under the
// platform dir (sharedmode's platform/ table lists it).
const platformRestartMarkerName = "last-restart-reason.json"

func platformRestartMarkerPath(platformDir string) string {
	return filepath.Join(platformDir, platformRestartMarkerName)
}

// restoreRestartMarkerAtSidecarBoot (tsk-dawning-oregano-reprints): in
// sidecar mode the pod-local marker lives on the /sandbox-runtime tmpfs,
// which dies with the pod — so after every pod recreation (refresh_
// workspace, eviction) the workspace container sees no marker, while
// the surviving copy sits in platform/, mounted only in the sidecar.
// The sidecar re-materializes it at boot. Single-container mode is
// untouched: its marker is already PVC-backed and main.go consumes it.
func restoreRestartMarkerAtSidecarBoot(core zapcore.Core) {
	if !agentdRunsAsSidecar {
		return
	}
	restoreRestartMarkerFromPVC(platformRestartMarkerPath(platformDirFromEnv()), markerPathFromEnv(), core)
}

// restoreRestartMarkerFromPVC copies the PVC twin at pvcPath to the
// pod-local markerPath (byte-identical, the pod-local plane's 0640 +
// per-uid fallback discipline, the twin's mtime carried over so the
// newest-marker resolution and staleness stay truthful). A missing twin
// is a silent no-op; a pod-local marker at least as new as the twin
// (a sidecar-only restart inside a live pod) is never overwritten.
// Returns whether a marker was restored. Never fails the boot.
func restoreRestartMarkerFromPVC(pvcPath, markerPath string, core zapcore.Core) bool {
	logger := zap.New(core)
	fi, err := os.Stat(pvcPath)
	if err != nil {
		if !os.IsNotExist(err) {
			logger.Warn("restart-reason marker restore: PVC twin unreadable",
				zap.String("path", pvcPath), zap.Error(err))
		}
		return false
	}
	data, err := os.ReadFile(pvcPath) //nolint:gosec // G304: platform-owned path from env/const
	if err != nil {
		logger.Warn("restart-reason marker restore: PVC twin unreadable",
			zap.String("path", pvcPath), zap.Error(err))
		return false
	}
	var m restartReason
	if err := json.Unmarshal(data, &m); err != nil {
		logger.Warn("restart-reason marker restore: PVC twin is corrupt JSON, not restored",
			zap.String("path", pvcPath), zap.Error(err))
		return false
	}
	if local, ok := newestRestartMarker(restartMarkerCandidates(markerPath)); ok {
		if lfi, err := os.Stat(local); err == nil && !lfi.ModTime().Before(fi.ModTime()) {
			logger.Info("restart-reason marker restore: pod-local marker is current, PVC twin not copied",
				zap.String("path", local), zap.String("pvcPath", pvcPath))
			return false
		}
	}
	written, err := writeRestartMarkerBytes(markerPath, data)
	if err != nil {
		logRestartMarkerWrite(logger, "pod-local", markerPath, written, m, err)
		return false
	}
	_ = os.Chtimes(written, fi.ModTime(), fi.ModTime())
	logger.Info("restart-reason marker restored from PVC twin",
		zap.String("reason", m.Reason),
		zap.String("timestamp", m.Timestamp),
		zap.String("agentReason", m.AgentReason),
		zap.Bool("stale", isStaleRestartReason(m.Timestamp)),
		zap.String("from", pvcPath),
		zap.String("path", written))
	return true
}
