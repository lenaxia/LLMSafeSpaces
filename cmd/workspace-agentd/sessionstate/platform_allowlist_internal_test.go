// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstate

import (
	"testing"

	"github.com/lenaxia/llmsafespaces/pkg/agentd/sharedmode"
)

// TestPlatformFilesOnSharedModeAllowlist is the drift guard for the
// legacy-PVC repair's allowlist (pkg/agentd/sharedmode.PlatformState):
// every file this package writes on the platform/ subPath must be on it,
// or the boot repair refuses the file and it never crosses a sidecar
// flip (#2672 review: #2563's pending-asks.json landed after the
// allowlist and was silently refused on every boot).
func TestPlatformFilesOnSharedModeAllowlist(t *testing.T) {
	listed := map[string]bool{}
	for _, f := range sharedmode.PlatformState.Files {
		listed[f] = true
	}
	for _, f := range []string{
		"seq-cursor", "seq-cursor.tmp", // cursor.go
		"ledger.wal", "ledger.wal.compact", // ledger.go
		durableAsksFile, durableAsksFile + ".tmp", // asks.go
		turnCutFile, turnCutFile + ".tmp", // turncut.go
	} {
		if !listed[f] {
			t.Errorf("%s is written on platform/ but missing from sharedmode.PlatformState.Files", f)
		}
	}
}
