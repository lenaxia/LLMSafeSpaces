// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package scripts_test

// model_stamp_order_mutation_matrix_script_test.go — pins the RED
// classification of scripts/model_stamp_order_mutation_matrix.sh
// (tsk-rugged-railroad-wounds, review round 0). The matrix is the
// born-red proof that the charter-after-verification pins guard the
// order; a run may count RED only when the pins ASSERTED. A mutant that
// fails to build (or any other non-assertion failure) must fail the
// matrix, never print "RED N/N".
//
// These tests execute the REAL script inside a synthetic repo carrying a
// copy of the REAL cmd/workspace-agentd/workflow_execute.go (so every
// row's textual mutation must still apply to today's source), with a
// stub `go` on PATH that plays the test outcome.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runMutationMatrix stages the repo, runs the matrix with COUNT=2 and
// the stub go in the given mode, and returns the output, the error, and
// the synthetic repo dir.
func runMutationMatrix(t *testing.T, mode string) (out, dir string, err error) {
	t.Helper()
	bash, lerr := exec.LookPath("bash")
	if lerr != nil {
		t.Skip("bash not available")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	script, rerr := os.ReadFile("model_stamp_order_mutation_matrix.sh")
	if rerr != nil {
		t.Fatal(rerr)
	}
	src, rerr := os.ReadFile(filepath.Join("..", "cmd", "workspace-agentd", "workflow_execute.go"))
	if rerr != nil {
		t.Fatal(rerr)
	}

	g := newGateRepo(t)
	g.write("scripts/model_stamp_order_mutation_matrix.sh", string(script))
	g.write("cmd/workspace-agentd/workflow_execute.go", string(src))
	g.git("add", "-A")
	g.git("commit", "-qm", "base")

	bin := t.TempDir()
	stub := `#!/usr/bin/env bash
case "$STUB_GO_MODE" in
  assert) echo "--- FAIL: TestPin_MS_V2Generation_FreshSpawnStampVerification (0.01s)"; echo FAIL; exit 1 ;;
  build)  echo "# github.com/x/cmd/workspace-agentd"; echo "./workflow_execute.go:1:1: undefined: spawnSeam"; echo "FAIL	github.com/x/cmd/workspace-agentd [build failed]"; exit 1 ;;
  pass)   echo ok; exit 0 ;;
esac
exit 2
`
	if werr := os.WriteFile(filepath.Join(bin, "go"), []byte(stub), 0o755); werr != nil { //nolint:gosec // the stub must be executable
		t.Fatal(werr)
	}

	logDir := t.TempDir()
	cmd := exec.Command(bash, filepath.Join(g.dir, "scripts", "model_stamp_order_mutation_matrix.sh"), "2")
	cmd.Dir = g.dir
	cmd.Env = append(os.Environ(),
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"STUB_GO_MODE="+mode,
		"MUT_LOG_DIR="+logDir)
	raw, err := cmd.CombinedOutput()
	return string(raw), g.dir, err
}

// matrixRows returns the rendered mutant rows (the "| M<n> |" lines).
func matrixRows(out string) []string {
	var rows []string
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "| M") {
			rows = append(rows, l)
		}
	}
	return rows
}

func requireSourceRestored(t *testing.T, dir string) {
	t.Helper()
	cmd := exec.Command("git", "diff", "--quiet")
	cmd.Dir = dir
	if err := cmd.Run(); err != nil {
		t.Fatalf("the matrix left the mutated source behind: %v", err)
	}
}

func TestMutationMatrix_AssertionFailuresCountRed(t *testing.T) {
	out, dir, err := runMutationMatrix(t, "assert")
	if err != nil {
		t.Fatalf("every mutant asserted red — the matrix must pass: %v\n%s", err, out)
	}
	rows := matrixRows(out)
	if len(rows) != 4 {
		t.Fatalf("want the four mutant rows M1-M4, got %d:\n%s", len(rows), out)
	}
	for _, r := range rows {
		if !strings.HasSuffix(r, "| RED 2/2 |") {
			t.Fatalf("every row should read RED 2/2: %q\n%s", r, out)
		}
	}
	if strings.Contains(out, "DID NOT APPLY") {
		t.Fatalf("a row's mutation no longer applies to today's workflow_execute.go:\n%s", out)
	}
	requireSourceRestored(t, dir)
}

func TestMutationMatrix_BuildFailureIsNotRed(t *testing.T) {
	out, dir, err := runMutationMatrix(t, "build")
	if err == nil {
		t.Fatalf("a mutant that fails to build is not evidence — the matrix must fail:\n%s", out)
	}
	for _, r := range matrixRows(out) {
		if strings.Contains(r, "| RED ") {
			t.Fatalf("a build failure was counted RED: %q\n%s", r, out)
		}
	}
	if !strings.Contains(out, "NO ASSERTION 2/2") || !strings.Contains(out, "failed without a pin assertion") {
		t.Fatalf("the build failure must be named as a non-assertion failure:\n%s", out)
	}
	requireSourceRestored(t, dir)
}

func TestMutationMatrix_GreenMutantIsAGuardHole(t *testing.T) {
	out, dir, err := runMutationMatrix(t, "pass")
	if err == nil {
		t.Fatalf("a green mutant means the pins do not guard the order — the matrix must fail:\n%s", out)
	}
	if !strings.Contains(out, "GUARD HOLE") {
		t.Fatalf("a green mutant must be named a guard hole:\n%s", out)
	}
	requireSourceRestored(t, dir)
}
