// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// pi_agent_dir.go — the /pi-agent capacity fix (tsk-gilded-harvest-notices).
//
// In sidecar mode the pi agent dir is a 32Mi memory-medium emptyDir. pi
// installs the settings.json `packages` (pi-web-access and its
// dependencies) into <agent dir>/npm on first use; that alone filled the
// volume, and pi's in-place writeFileSync of models-store.json then
// truncated at 4096 bytes with no error surfaced anywhere. Two halves:
//
//   - relocate: the uid-1000 supervisor links <agent dir>/npm onto the PVC
//     home (pi realpaths a symlinked npm root before every npm --prefix
//     call — package-manager.ts getNpmInstallArgs), so installs never land
//     on the tmpfs. Only the reproducible package root moves; the
//     credential-bearing files (auth.json targets, mcp-auth.json) stay on
//     the memory medium.
//   - fail loud: statusz carries a warning line and /metrics a gauge when
//     the agent dir runs near full, instead of silent truncation.

// piAgentDirPVCEntries are the agent-dir entries relocated onto the PVC.
var piAgentDirPVCEntries = []string{"npm"}

// piAgentDirFullRatio is the used/total ratio at or above which the agent
// dir is reported as near full.
const piAgentDirFullRatio = 0.9

var piAgentDirUsedRatio = promauto.NewGauge(prometheus.GaugeOpts{
	Name: "agentd_pi_agent_dir_used_ratio",
	Help: "Used fraction (0..1) of the pi agent-dir volume; at 1 pi's own writes there truncate.",
})

// ensurePiAgentStateLinks links each relocated entry of agentDir to the
// same-named directory under stateDir, creating the target. Idempotent
// across container restarts (a correct link is left alone). A real
// directory at the link path — an install that landed before the link
// existed — is removed: it is a reproducible cache pi reinstalls, and
// leaving it would keep the tmpfs full. Empty stateDir = no relocation.
func ensurePiAgentStateLinks(agentDir, stateDir string) error {
	if agentDir == "" || stateDir == "" {
		return nil
	}
	var errs []error
	for _, name := range piAgentDirPVCEntries {
		target := filepath.Join(stateDir, name)
		link := filepath.Join(agentDir, name)
		//nolint:gosec // G703: controller-declared state dir + package-constant entry name
		if err := os.MkdirAll(target, 0o755); err != nil {
			errs = append(errs, fmt.Errorf("create %s: %w", target, err))
			continue
		}
		//nolint:gosec // G703: controller-declared agent dir + package-constant entry name; Lstat never follows
		fi, err := os.Lstat(link)
		switch {
		case err == nil && fi.Mode()&os.ModeSymlink != 0:
			if dest, rerr := os.Readlink(link); rerr == nil && dest == target {
				continue
			}
			//nolint:gosec // G703: Remove acts on the link inode, never its target
			if err := os.Remove(link); err != nil {
				errs = append(errs, fmt.Errorf("replace stale link %s: %w", link, err))
				continue
			}
		case err == nil:
			//nolint:gosec // G703: a real (non-link) dir at a package-constant entry of the agent dir
			if err := os.RemoveAll(link); err != nil {
				errs = append(errs, fmt.Errorf("remove tmpfs %s: %w", link, err))
				continue
			}
		case !errors.Is(err, os.ErrNotExist):
			errs = append(errs, fmt.Errorf("stat %s: %w", link, err))
			continue
		}
		if err := os.Symlink(target, link); err != nil {
			errs = append(errs, fmt.Errorf("link %s -> %s: %w", link, target, err))
		}
	}
	return errors.Join(errs...)
}

// ensurePiAgentStateLinksFromEnv is the supervise-pi boot step: it runs
// before any pi child spawns. A failure is logged loudly and does not
// block the boot (pi still works; installs then land on the tmpfs and the
// near-full warning below names the consequence).
func ensurePiAgentStateLinksFromEnv() {
	if err := ensurePiAgentStateLinks(sidecarPiAgentDir(), os.Getenv(agentd.EnvPiAgentStateDir)); err != nil && log != nil {
		log.Error("supervise-pi: relocating pi agent-dir entries onto the PVC failed; package installs will fill the agent-dir tmpfs",
			zap.Error(err))
	}
}

// piAgentDirUsage reports the used and total bytes of the filesystem
// holding dir.
func piAgentDirUsage(dir string) (used, total uint64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, 0, err
	}
	bsize := uint64(st.Bsize) //nolint:gosec // block size is positive
	total = st.Blocks * bsize
	free := st.Bfree * bsize
	if free > total {
		free = total
	}
	return total - free, total, nil
}

// piAgentDirWarning returns the statusz warning line for a near-full agent
// dir ("" when healthy or unmeasurable) and updates the gauge.
func piAgentDirWarning(dir string, usage func(string) (uint64, uint64, error)) string {
	if dir == "" {
		return ""
	}
	used, total, err := usage(dir)
	if err != nil || total == 0 {
		return ""
	}
	ratio := float64(used) / float64(total)
	piAgentDirUsedRatio.Set(ratio)
	if ratio < piAgentDirFullRatio {
		return ""
	}
	return fmt.Sprintf("pi agent dir %s is %.0f%% full (%s of %s): pi's writes there (models-store.json, mcp-auth.json, logs) truncate silently",
		dir, ratio*100, humanMiB(used), humanMiB(total))
}

func humanMiB(b uint64) string {
	return fmt.Sprintf("%.1fMiB", float64(b)/(1<<20))
}
