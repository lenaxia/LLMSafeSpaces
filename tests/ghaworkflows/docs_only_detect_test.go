// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package ghaworkflows

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The docs-only fast path (ci.yml job `changes`) decides whether every
// test job, and with them the coverage gate, runs on a PR. The old form
// `git diff | grep -qv …` under `set -o pipefail` reported docs_only=true
// for any diff large enough that git diff was still writing when grep -q
// exited (SIGPIPE → pipeline failure → the else arm). The coverage audit
// S7 fixture #2604 (841 deleted test files) skipped every test job that
// way. These cases run the real step script from ci.yml.

func detectScript(t *testing.T) string {
	t.Helper()
	job, ok := loadCI(t).Jobs["changes"]
	if !ok {
		t.Fatal("ci.yml has no `changes` job")
	}
	for _, s := range job.Steps {
		if strings.Contains(s.Run, "docs_only=") {
			return s.Run
		}
	}
	t.Fatal("the `changes` job has no step writing docs_only")
	return ""
}

// runDetect runs the step in dir and returns the docs_only value it wrote.
func runDetect(t *testing.T, dir, script string) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "github_output")
	cmd := exec.Command("bash", "-e", "-c", script) // GitHub's default `bash -e {0}`
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GITHUB_OUTPUT="+out, "GIT_CONFIG_GLOBAL=/dev/null")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("detect step failed: %v\n%s", err, b)
	}
	got := readFile(t, out)
	if !strings.HasPrefix(got, "docs_only=") || strings.Count(got, "\n") != 1 {
		t.Fatalf("GITHUB_OUTPUT = %q, want exactly one docs_only line", got)
	}
	return strings.TrimSpace(strings.TrimPrefix(got, "docs_only="))
}

// detectRepo makes a repo whose origin/main is the root commit and whose
// HEAD adds the given files.
func detectRepo(t *testing.T, files []string) string {
	t.Helper()
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	root := commitFile(t, dir, "README", "x")
	git(t, dir, "update-ref", "refs/remotes/origin/main", root)
	for _, f := range files {
		p := filepath.Join(dir, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "change")
	return dir
}

func TestDocsOnlyDetect(t *testing.T) {
	requireTools(t, "bash", "git")
	script := detectScript(t)

	t.Run("large code diff runs the suite", func(t *testing.T) {
		// ~10k names (~300 KB), far beyond a pipe buffer. A docs file
		// sorts first so the first diff line is a code path either way.
		files := []string{"README.md"}
		for i := range 10000 {
			files = append(files, fmt.Sprintf("pkg/board/deleted_%05d_test.go", i))
		}
		if got := runDetect(t, detectRepo(t, files), script); got != "false" {
			t.Errorf("docs_only=%s for a 10k-file code diff, want false", got)
		}
	})

	t.Run("docs-only diff takes the fast path", func(t *testing.T) {
		files := []string{"README.md", "docs/a.md", "design/b.txt", "worklogs/c.md"}
		if got := runDetect(t, detectRepo(t, files), script); got != "true" {
			t.Errorf("docs_only=%s for a docs-only diff, want true", got)
		}
	})

	t.Run("one code file among docs runs the suite", func(t *testing.T) {
		files := []string{"docs/a.md", "pkg/x/x.go", "worklogs/c.md"}
		if got := runDetect(t, detectRepo(t, files), script); got != "false" {
			t.Errorf("docs_only=%s with a code file in the diff, want false", got)
		}
	})

	t.Run("a failed diff runs the suite", func(t *testing.T) {
		dir := detectRepo(t, []string{"docs/a.md"})
		git(t, dir, "update-ref", "-d", "refs/remotes/origin/main")
		if got := runDetect(t, dir, script); got != "false" {
			t.Errorf("docs_only=%s with no origin/main, want false (fail safe)", got)
		}
	})
}
