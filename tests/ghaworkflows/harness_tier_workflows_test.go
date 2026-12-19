// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package ghaworkflows

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestHarnessNightlyWorkflow_ArtifactsDirMatchesSuites is the tier lanes'
// workflow↔suite lockstep pin: the nightly (harness-behavior-nightly.yml)
// and release (release.yml's harness-tier3 gate) lanes upload
// tests/harness/**/artifacts/ on failure, and the only suite that writes
// dump files to disk is longchain — whose DefaultArtifactDir resolves the
// env LONGCHAIN_ARTIFACTS_DIR and otherwise falls back to os.TempDir(), a
// path the upload step never sees (the r1 review's artifact-upload-path
// finding: every red run would silently lose its diagnostic dumps). Both
// lanes must therefore export LONGCHAIN_ARTIFACTS_DIR INTO the upload
// glob's tree; a drift on either side of the seam — the workflow's env, the
// upload path, or the suite's env override — goes red here.
func TestHarnessNightlyWorkflow_ArtifactsDirMatchesSuites(t *testing.T) {
	root := repoRoot(t)

	// The suites' side of the seam: the dump writer must still honor the
	// env override the lanes export (a renamed/replaced env var dead-ends
	// the wiring — re-point this pin at the suites' real artifact seam).
	dumpSrc, err := os.ReadFile(filepath.Join(root, "tests", "harness", "longchain", "dump.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(dumpSrc), `os.Getenv("LONGCHAIN_ARTIFACTS_DIR")`) {
		t.Fatalf("tests/harness/longchain/dump.go no longer honors LONGCHAIN_ARTIFACTS_DIR — the tier lanes' export below is dead wiring; re-point this pin at the suites' real artifact seam")
	}

	const artifactsEnv = "LONGCHAIN_ARTIFACTS_DIR: ${{ github.workspace }}/tests/harness/longchain/artifacts"
	const uploadPath = "tests/harness/**/artifacts/"
	for _, wf := range []string{"harness-behavior-nightly.yml", "release.yml"} {
		blob, err := os.ReadFile(filepath.Join(root, ".github", "workflows", wf))
		if err != nil {
			t.Fatal(err)
		}
		src := string(blob)
		if !strings.Contains(src, artifactsEnv) {
			t.Fatalf("%s: the tier lane must export LONGCHAIN_ARTIFACTS_DIR into the upload glob's tree (%s) — longchain's DefaultArtifactDir otherwise lands the diagnostic dumps in os.TempDir() and every red run loses them", wf, artifactsEnv)
		}
		if !strings.Contains(src, uploadPath) {
			t.Fatalf("%s: the tier lane's dump upload must match the suites' artifacts tree (%s)", wf, uploadPath)
		}
	}
}
