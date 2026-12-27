// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// These tests drive the BUILT binary, because the CI jobs consume its exit
// codes: 1 = a floor or delta violation (the job goes red), 2 = a usage or
// input error, 0 = pass, including the degraded no-base delta.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lenaxia/llmsafespaces/pkg/covgate"
)

var bin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "covgate-bin-")
	if err != nil {
		panic(err)
	}
	bin = filepath.Join(dir, "covgate")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		panic("build covgate: " + err.Error() + "\n" + string(out))
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// run executes the binary in dir and returns its exit code and output.
func run(t *testing.T, dir string, args ...string) (int, string) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return 0, string(out)
	case errors.As(err, &ee):
		return ee.ExitCode(), string(out)
	}
	t.Fatalf("run covgate %v: %v", args, err)
	return -1, ""
}

func write(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

const policy = `total:
  stmt: 50
ratchetSlack: 2
deltaMaxDrop: 1
groups:
- name: a
  packages: [a]
  stmt: 50
  err: 0
`

// fixture is a module with one package a: a.go has 4 one-statement blocks,
// the first an error return.
func fixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, "go.mod", "module example.com/m\n\ngo 1.26\n")
	write(t, dir, "a/a.go", "package a\n\nfunc f() error {\n\treturn err\n}\nx\ny\nz\n")
	write(t, dir, "policy.yaml", policy)
	return dir
}

func profile(covered ...int) string {
	var b strings.Builder
	b.WriteString("mode: set\n")
	for i, line := range []int{4, 6, 7, 8} {
		c := 0
		for _, k := range covered {
			if k == i {
				c = 1
			}
		}
		fmt.Fprintf(&b, "example.com/m/a/a.go:%d.1,%d.9 1 %d\n", line, line, c)
	}
	return b.String()
}

func summaryFor(t *testing.T, dir, name string, covered ...int) string {
	t.Helper()
	prof := write(t, dir, name+".out", profile(covered...))
	sum := filepath.Join(dir, name+".json")
	if code, out := run(t, dir, "report", "--policy", "policy.yaml", "--lane", "short="+prof, "--summary-out", sum); code != 0 {
		t.Fatalf("report exit %d: %s", code, out)
	}
	return sum
}

func TestReport_RequireFailsOnAMissingLane(t *testing.T) {
	dir := fixture(t)
	prof := write(t, dir, "short.out", profile(0, 1, 2))
	if err := os.MkdirAll(filepath.Join(dir, "emptylane"), 0o755); err != nil {
		t.Fatal(err)
	}
	code, out := run(t, dir, "report", "--policy", "policy.yaml",
		"--lane", "short="+prof, "--lane", "pg=emptylane", "--lane", "envtest=absent",
		"--require", "short,pg", "--summary-out", "s.json")
	if code == 0 || !strings.Contains(out, `required lane "pg" contributed no profile`) {
		t.Fatalf("empty required lane: exit %d, want non-zero naming the lane:\n%s", code, out)
	}
	// An absent lane that is not required is fine (reported as 0 profiles).
	if code, out := run(t, dir, "report", "--policy", "policy.yaml",
		"--lane", "short="+prof, "--lane", "envtest=absent", "--require", "short", "--summary-out", "s.json"); code != 0 {
		t.Fatalf("optional absent lane: exit %d:\n%s", code, out)
	}
	var s covgate.Summary
	b, _ := os.ReadFile(filepath.Join(dir, "s.json"))
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	if s.Total.Stmts != 4 || s.Total.Covered != 3 || s.Total.ErrBlocks != 1 || s.Total.ErrCovered != 1 {
		t.Fatalf("summary total = %+v, want 3/4 stmts and 1/1 error branches", s.Total)
	}
}

func TestGate_ExitCodes(t *testing.T) {
	dir := fixture(t)
	if code, out := run(t, dir, "gate", "--policy", "policy.yaml", "--summary", summaryFor(t, dir, "ok", 0, 1)); code != 0 {
		t.Fatalf("at-floor gate: exit %d, want 0:\n%s", code, out)
	}
	code, out := run(t, dir, "gate", "--policy", "policy.yaml", "--summary", summaryFor(t, dir, "low", 0))
	if code != 1 || !strings.Contains(out, "::error title=Coverage floor::") {
		t.Fatalf("below-floor gate: exit %d, want 1 with an error annotation:\n%s", code, out)
	}
	// --total-only ignores the group floors (here the total fails too, so
	// lower the total by giving a policy whose total is met).
	write(t, dir, "p2.yaml", strings.Replace(policy, "stmt: 50\nratchetSlack", "stmt: 20\nratchetSlack", 1))
	if code, out := run(t, dir, "gate", "--policy", "p2.yaml", "--total-only", "--summary", filepath.Join(dir, "low.json")); code != 0 {
		t.Fatalf("--total-only with the total met: exit %d, want 0:\n%s", code, out)
	}
	if code, _ := run(t, dir, "gate", "--policy", "policy.yaml", "--summary", "nope.json"); code != 2 {
		t.Fatalf("missing summary: exit %d, want 2", code)
	}
}

func TestDelta_ExitCodes(t *testing.T) {
	dir := fixture(t)
	base := summaryFor(t, dir, "base", 0, 1, 2) // 75%
	pr := summaryFor(t, dir, "pr", 0, 1)        // 50%: -25 pts
	touched := write(t, dir, "changed.txt", "a/a.go\n")
	untouched := write(t, dir, "untouched.txt", "b/b.go\n")

	code, out := run(t, dir, "delta", "--policy", "policy.yaml", "--base", base, "--pr", pr, "--changed", touched, "--markdown-out", "c.md")
	if code != 1 || !strings.Contains(out, "::error title=Coverage delta::") {
		t.Fatalf("touched drop: exit %d, want 1:\n%s", code, out)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "c.md")); !strings.HasPrefix(string(b), covgate.CommentMarker) || !strings.Contains(string(b), "blocking") {
		t.Fatalf("the comment is written before the failure, and says blocking:\n%s", b)
	}
	if code, out := run(t, dir, "delta", "--policy", "policy.yaml", "--base", base, "--pr", pr, "--changed", untouched); code != 0 {
		t.Fatalf("untouched drop: exit %d, want 0:\n%s", code, out)
	}
	if code, out := run(t, dir, "delta", "--policy", "policy.yaml", "--pr", pr, "--changed", touched, "--note", "no artifact"); code != 0 || !strings.Contains(out, "not enforced") {
		t.Fatalf("no base: exit %d, want 0 with a not-enforced warning:\n%s", code, out)
	}
}

// The review finding: a downloaded base that fails to load (a future
// SummaryVersion bump, a corrupt artifact) must degrade like no base,
// not fail every PR for the artifact's retention window.
func TestDelta_DegradedOnUnreadableBase(t *testing.T) {
	dir := fixture(t)
	pr := summaryFor(t, dir, "pr", 0, 1)
	touched := write(t, dir, "changed.txt", "a/a.go\n")
	for name, body := range map[string]string{
		"version": `{"version": 999}`,
		"corrupt": `{not json`,
	} {
		base := write(t, dir, name+"-base.json", body)
		code, out := run(t, dir, "delta", "--policy", "policy.yaml", "--base", base, "--pr", pr, "--changed", touched, "--markdown-out", name+".md")
		if code != 0 || !strings.Contains(out, "not enforced") {
			t.Errorf("%s base: exit %d, want 0 with the degraded warning:\n%s", name, code, out)
		}
		if b, _ := os.ReadFile(filepath.Join(dir, name+".md")); !strings.Contains(string(b), "could not be read") {
			t.Errorf("%s base: the comment does not say why the delta is not enforced:\n%s", name, b)
		}
	}
}
