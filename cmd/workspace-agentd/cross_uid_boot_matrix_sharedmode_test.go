// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// cross_uid_boot_matrix_sharedmode_test.go — the cross-uid boot matrix
// row for the legacy-PVC state migration (#2620, pkg/agentd/sharedmode):
// the shared-gid rule (dirs 0770 / files 0660) reaches ONLY agentd's
// allowlisted non-secret state. Every credential-plane path the boot
// path touches — the password and admin-token installs, the bootstrap
// secrets batch (rt/secrets.json), the sidecar-only /agentd-secrets
// stores, a mint-key-class file — keeps its exact mode through every
// init-fs leg, and none is group- or world-accessible afterwards. A
// credential-shaped file planted under platform/ is refused untouched.
//
// Legs (all four directions of a flip):
//   - single-container platform-init  (uid 1000, --platform-subpath=create)
//   - sidecar-mode platform-init      (uid 1000, skip/skip) — the flip ON
//   - sidecar-mode platform-dirs      (uid 2000, only/only)
//   - single-container platform-dirs  (uid 2000, only/only) — the ROLLBACK
//     leg: a sidecar-created PVC returning to single-container mode
//     (platform-dirs runs in both modes, pinned on the pod-spec side by
//     platform_subpath_test.go's assertPlatformDirsAfterPlatformInit).
//
// One uid runs the test, so "the other uid's files" are the same uid
// here; the cross-uid ownership split is pinned by sharedmode's
// foreign-uid test and exercised for real by kind K15.

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type credPath struct {
	path string
	mode os.FileMode
}

func TestCrossUIDBootMatrix_SharedModeNeverTouchesCredentialPlane(t *testing.T) {
	bin := buildAgentdBinary(t)

	legs := []struct {
		name string
		args func(tr initFSTree) []string
		full bool // the full init-fs (installs password/admin-token)
	}{
		{"single-container platform-init", func(tr initFSTree) []string { return tr.args() }, true},
		{"sidecar platform-init (flip on)", func(tr initFSTree) []string {
			return append(tr.args(), "--platform-subpath=skip", "--exchange-subpath=skip")
		}, true},
		{"sidecar platform-dirs", func(tr initFSTree) []string {
			return []string{"--pvc-root=" + tr.pvc, "--platform-subpath=only", "--exchange-subpath=only"}
		}, false},
		{"single-container platform-dirs (rollback of a sidecar-created PVC)", func(tr initFSTree) []string {
			return []string{"--pvc-root=" + tr.pvc, "--platform-subpath=only", "--exchange-subpath=only"}
		}, false},
	}

	for _, leg := range legs {
		t.Run(leg.name, func(t *testing.T) {
			tr := newInitFSTree(t)
			tr.writePasswordSource(t, "s3cret-pw\n", "adm-tok\n")
			plantLegacyAgentdState(t, tr.pvc)

			plant := func(p string, m os.FileMode) credPath {
				require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o700))
				require.NoError(t, os.WriteFile(p, []byte("credential"), m))
				require.NoError(t, os.Chmod(p, m))
				return credPath{p, m}
			}
			agentdSecrets := filepath.Join(filepath.Dir(tr.pvc), "agentd-secrets")
			creds := []credPath{
				// The bootstrap secrets batch (sidecar boot phase output).
				plant(filepath.Join(tr.rt, "rt", "secrets.json"), 0o600),
				// /agentd-secrets: staged secrets-env, reload cache.
				plant(filepath.Join(agentdSecrets, "secrets-env"), 0o600),
				plant(filepath.Join(agentdSecrets, "reload-cache.json"), 0o600),
				// mint-key class (relay key material, never on disk in a
				// pod today — planted to prove the rule could not reach it).
				plant(filepath.Join(agentdSecrets, "mint-key"), 0o600),
				// A credential-shaped file planted UNDER platform/: refused.
				plant(filepath.Join(tr.pvc, "platform", "secrets.json"), 0o600),
				plant(filepath.Join(tr.pvc, "platform", "pi-delivery", "token.jsonl"), 0o600),
			}

			for run := 0; run < 2; run++ { // repeated boots
				exit, stderr := runInitFSSubcommand(t, bin, leg.args(tr)...)
				require.Equal(t, 0, exit, "run %d stderr=%q", run, stderr)
			}

			if leg.full {
				// init-fs's own credential installs keep their contract.
				creds = append(creds,
					credPath{filepath.Join(tr.cfg, "password"), 0o600},
					credPath{filepath.Join(tr.cfg, "admin-token"), 0o400},
				)
			}
			for _, c := range creds {
				fi, err := os.Lstat(c.path)
				require.NoError(t, err, c.path)
				assert.Equal(t, c.mode, fi.Mode().Perm(), "%s: credential mode changed", c.path)
				assert.Zero(t, fi.Mode().Perm()&0o077, "%s: credential is group/world accessible", c.path)
			}

			// The allowlisted non-secret state converged (and the other
			// uid can therefore use it after the flip in this direction).
			assertLegacyStateMigrated(t, tr.pvc)
		})
	}
}
