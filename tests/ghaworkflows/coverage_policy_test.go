// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package ghaworkflows

import (
	"archive/zip"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// Coverage audit S7 pins: the coverage-policy jobs of ci.yml and the two
// hack scripts they run (hack/coverage-lane.sh, hack/coverage-base.sh).
// The floor/delta/ratchet arithmetic is unit-tested in pkg/covgate; this
// file pins the wiring and executes the scripts against fakes.

type ciWorkflow struct {
	Jobs map[string]struct {
		Name        string            `json:"name"`
		Needs       []string          `json:"needs"`
		If          string            `json:"if"`
		Permissions map[string]string `json:"permissions"`
		Steps       []struct {
			Name string         `json:"name"`
			Uses string         `json:"uses"`
			Run  string         `json:"run"`
			If   string         `json:"if"`
			With map[string]any `json:"with"`
		} `json:"steps"`
	} `json:"jobs"`
}

func loadCI(t *testing.T) ciWorkflow {
	t.Helper()
	var wf ciWorkflow
	if err := yaml.Unmarshal([]byte(readFile(t, filepath.Join(repoRoot(t), ".github/workflows/ci.yml"))), &wf); err != nil {
		t.Fatalf("parse ci.yml: %v", err)
	}
	return wf
}

// Every lane the gate merges must be uploaded under the artifact name the
// gate reads, and the gate must wait for (and survive the failure of)
// every lane job. A renamed artifact would silently drop a lane: the
// board-suite and real-binary lanes are not --require'd.
func TestCoverageGateWiring(t *testing.T) {
	wf := loadCI(t)
	lanes := map[string]string{ // artifact -> producing job
		"coverage-profile":          "test",
		"coverage-lane-pg":          "coverage-pg",
		"coverage-lane-envtest":     "coverage-envtest",
		"coverage-lane-board-suite": "board-generation-suite",
		"coverage-lane-real-binary": "origin-plugin-pin",
	}
	gate, ok := wf.Jobs["coverage-gate"]
	if !ok {
		t.Fatal("ci.yml has no coverage-gate job")
	}
	if !strings.Contains(gate.If, "!cancel"+"led()") { // the GitHub Actions function name
		t.Errorf("coverage-gate if = %q: it must run when a lane failed (a red lane must not hide a coverage drop)", gate.If)
	}
	var report string
	for _, st := range gate.Steps {
		if strings.Contains(st.Run, "covgate report") {
			report = st.Run
		}
	}
	for art, job := range lanes {
		needed := false
		for _, n := range gate.Needs {
			needed = needed || n == job
		}
		if !needed {
			t.Errorf("coverage-gate does not need %s (the producer of %s)", job, art)
		}
		uploaded := false
		for _, st := range wf.Jobs[job].Steps {
			if strings.HasPrefix(st.Uses, "actions/upload-artifact@") && st.With["name"] == art {
				uploaded = true
				if art != "coverage-profile" && st.If != "always()" {
					t.Errorf("%s uploads %s without if: always() — a failing test step would drop the lane's profile", job, art)
				}
			}
		}
		if !uploaded {
			t.Errorf("job %s does not upload artifact %s", job, art)
		}
		if art != "coverage-profile" && !strings.Contains(report, "cov/lanes/"+art) {
			t.Errorf("the coverage-gate report step does not merge %s", art)
		}
	}
	for _, req := range []string{"--require short,pg,envtest", "--summary-out coverage-summary.json"} {
		if !strings.Contains(report, req) {
			t.Errorf("coverage-gate report step lacks %q", req)
		}
	}
	enforced := false
	for _, st := range gate.Steps {
		enforced = enforced || strings.Contains(st.Run, "covgate gate --summary coverage-summary.json")
	}
	if !enforced {
		t.Error("coverage-gate never runs `covgate gate` — the floors would be printed, not enforced")
	}
	// The ci.yml go test steps of the in-workflow lanes all emit profiles.
	for _, job := range []string{"board-generation-suite", "origin-plugin-pin"} {
		for _, st := range wf.Jobs[job].Steps {
			for _, line := range strings.Split(st.Run, "\n") {
				if strings.Contains(line, "go test ") && !strings.Contains(line, `-coverprofile="${COVDIR}/`) {
					t.Errorf("%s step %q runs go test without a COVDIR profile: %s", job, st.Name, strings.TrimSpace(line))
				}
			}
		}
	}
	// Each in-workflow lane uploads its profile dir after the last step
	// that writes to it: a profile written after the upload is silently
	// dropped from the combined profile (those lanes are not --require'd).
	for job, art := range map[string]string{"board-generation-suite": "coverage-lane-board-suite", "origin-plugin-pin": "coverage-lane-real-binary"} {
		upload, lastWriter := -1, -1
		for i, st := range wf.Jobs[job].Steps {
			if strings.HasPrefix(st.Uses, "actions/upload-artifact@") && st.With["name"] == art {
				upload = i
			}
			if strings.Contains(st.Run, `-coverprofile="${COVDIR}/`) {
				lastWriter = i
			}
		}
		if upload < lastWriter {
			t.Errorf("%s uploads %s at step %d, before step %d (%q) writes a COVDIR profile — move the upload to the end of the job", job, art, upload, lastWriter, wf.Jobs[job].Steps[lastWriter].Name)
		}
	}
	// The old hard-coded 50% floor is gone from the -short job.
	for _, st := range wf.Jobs["test"].Steps {
		if strings.Contains(st.Name, "coverage floor") {
			t.Errorf("test job still carries %q — the floor lives in .github/coverage-policy.yaml", st.Name)
		}
	}
}

func TestCoverageDeltaWiring(t *testing.T) {
	wf := loadCI(t)
	d, ok := wf.Jobs["coverage-delta"]
	if !ok {
		t.Fatal("ci.yml has no coverage-delta job")
	}
	if d.Permissions["actions"] != "read" {
		t.Error("coverage-delta needs actions: read to list and download the base run's summary")
	}
	if len(d.Needs) != 1 || d.Needs[0] != "coverage-gate" {
		t.Errorf("coverage-delta needs = %v, want [coverage-gate]", d.Needs)
	}
	var sawBase, sawDelta, sawEnforce bool
	for _, st := range d.Steps {
		sawBase = sawBase || strings.Contains(st.Run, "hack/coverage-base.sh")
		sawDelta = sawDelta || strings.Contains(st.Run, "covgate delta")
		sawEnforce = sawEnforce || (strings.Contains(st.Run, "steps.delta.outputs.rc") && strings.Contains(st.Run, "exit 1"))
	}
	if !sawBase || !sawDelta || !sawEnforce {
		t.Errorf("coverage-delta steps: base lookup %v, delta %v, enforcement %v — all three are required (an unenforced delta is the pre-S7 informational comment)", sawBase, sawDelta, sawEnforce)
	}
}

// The delta step runs under GitHub's default `bash -e {0}`. On a blocking
// drop `covgate delta` exits 1; the step must still record rc, the step
// summary and the comment body, and "Enforce the delta" must then fail.
func TestCoverageDeltaStep_RcCapturedOnFailure(t *testing.T) {
	requireTools(t, "bash")
	var compute, enforce string
	for _, st := range loadCI(t).Jobs["coverage-delta"].Steps {
		if strings.Contains(st.Run, "covgate delta") {
			compute = st.Run
		}
		if strings.Contains(st.Run, "steps.delta.outputs.rc") {
			enforce = st.Run
		}
	}
	if compute == "" || enforce == "" {
		t.Fatal("coverage-delta lacks the delta or the enforce step")
	}
	for _, code := range []int{0, 1} {
		t.Run(fmt.Sprintf("covgate_exit_%d", code), func(t *testing.T) {
			dir := t.TempDir()
			for _, d := range []string{"bin", "cov/base", "cov/pr"} {
				if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			for _, f := range []string{"cov/base/note.txt", "cov/base/changed.txt", "cov/pr/coverage-summary.json"} {
				if err := os.WriteFile(filepath.Join(dir, f), []byte("x\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			writeExec(t, filepath.Join(dir, "bin/covgate"), fmt.Sprintf(`#!/usr/bin/env bash
while [ $# -gt 0 ]; do
  if [ "$1" = --markdown-out ]; then echo "delta comment" > "$2"; fi
  shift
done
exit %d
`, code))
			out := filepath.Join(dir, "github_output")
			summary := filepath.Join(dir, "step_summary")
			cmd := exec.Command("bash", "-e", "-c", compute) // GitHub's default `bash -e {0}`
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "GITHUB_OUTPUT="+out, "GITHUB_STEP_SUMMARY="+summary)
			if b, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("the delta step itself failed (covgate exit %d) — rc, the summary and the comment are lost: %v\n%s", code, err, b)
			}
			want := fmt.Sprintf("rc=%d", code)
			if got := strings.TrimSpace(readFile(t, out)); got != want {
				t.Fatalf("GITHUB_OUTPUT = %q, want %q", got, want)
			}
			if !strings.Contains(readFile(t, summary), "delta comment") {
				t.Error("the step summary lacks the delta comment")
			}
			enf := exec.Command("bash", "-e", "-c", strings.ReplaceAll(enforce, "${{ steps.delta.outputs.rc }}", fmt.Sprint(code)))
			b, err := enf.CombinedOutput()
			if (err != nil) != (code != 0) {
				t.Errorf("enforce step with rc=%d: err=%v, want failure=%v\n%s", code, err, code != 0, b)
			}
		})
	}
}

func requireTools(t *testing.T, tools ...string) {
	t.Helper()
	for _, tool := range tools {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not on PATH", tool)
		}
	}
}

func writeExec(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestCoverageLaneScript_RecordsFailuresAndContinues(t *testing.T) {
	requireTools(t, "bash")
	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	fake := filepath.Join(dir, "covgate")
	// The fake prints three "rewritten" commands; the middle one fails.
	writeExec(t, fake, fmt.Sprintf(`#!/usr/bin/env bash
[ "$1" = lanes ] || exit 9
echo "echo one > %[1]s/a.out"
echo "exit 3"
echo "echo three > %[1]s/c.out"
`, out))
	cmd := exec.Command("bash", filepath.Join(repoRoot(t), "hack/coverage-lane.sh"), "wf.yml", "job", out)
	cmd.Env = append(os.Environ(), "COVGATE="+fake)
	b, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("script failed (a failing lane command must not fail the lane): %v\n%s", err, b)
	}
	for _, f := range []string{"a.out", "c.out"} {
		if _, err := os.Stat(filepath.Join(out, f)); err != nil {
			t.Errorf("command after the failure did not run: %s missing", f)
		}
	}
	fails := readFile(t, filepath.Join(out, "failures.txt"))
	if strings.TrimSpace(fails) != "exit 3" {
		t.Errorf("failures.txt = %q, want the failing command", fails)
	}
	if !strings.Contains(string(b), "::warning title=Coverage lane job::command 2 failed") {
		t.Errorf("no warning annotation for the failure:\n%s", b)
	}

	// A covgate refusal (unsupported step shape) fails the lane loudly.
	writeExec(t, fake, "#!/usr/bin/env bash\necho refused >&2\nexit 2\n")
	cmd = exec.Command("bash", filepath.Join(repoRoot(t), "hack/coverage-lane.sh"), "wf.yml", "job", out)
	cmd.Env = append(os.Environ(), "COVGATE="+fake)
	if err := cmd.Run(); err == nil {
		t.Error("lane script passed although the command list could not be produced")
	}
}

// git runs git in dir with a fixed identity.
func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t", "GIT_CONFIG_GLOBAL=/dev/null")
	b, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, b)
	}
	return strings.TrimSpace(string(b))
}

func commitFile(t *testing.T, dir, file, content string) string {
	t.Helper()
	p := filepath.Join(dir, file)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", file)
	return git(t, dir, "rev-parse", "HEAD")
}

// baseFixture builds main c1 -> c2 (c2 touches pkg/board), a PR branch off
// c2 touching pkg/secrets, and checks out the merge commit (HEAD^1 = c2),
// the shape of a pull_request checkout.
func baseFixture(t *testing.T) (dir, c1, c2 string) {
	dir = t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	c1 = commitFile(t, dir, "README", "x")
	c2 = commitFile(t, dir, "pkg/board/engine.go", "package board")
	git(t, dir, "checkout", "-q", "-b", "pr")
	commitFile(t, dir, "pkg/secrets/s_test.go", "package secrets")
	git(t, dir, "checkout", "-q", "main")
	git(t, dir, "merge", "-q", "--no-ff", "-m", "merge", "pr")
	return dir, c1, c2
}

// fakeGH answers the three API calls coverage-base.sh makes from a
// sha -> artifact-id table, applying the script's --jq expressions with
// the real jq so the filters themselves are exercised.
func fakeGH(t *testing.T, dir string, arts map[string]int) string {
	t.Helper()
	zipPath := filepath.Join(dir, "art.zip")
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, _ := zw.Create("coverage-summary.json")
	_, _ = w.Write([]byte(`{"version":1}`))
	_ = zw.Close()
	_ = f.Close()
	var cases strings.Builder
	for sha, id := range arts {
		fmt.Fprintf(&cases, "    *head_sha=%s*) json='{\"workflow_runs\":[{\"id\":%d,\"head_branch\":\"other\"},{\"id\":%d,\"head_branch\":\"main\"}]}' ;;\n", sha, id+1000, id)
		fmt.Fprintf(&cases, "    */runs/%d/artifacts*) json='{\"artifacts\":[{\"id\":%d,\"expired\":true},{\"id\":%d,\"expired\":false}]}' ;;\n", id, id+5000, id)
	}
	gh := filepath.Join(dir, "gh")
	writeExec(t, gh, fmt.Sprintf(`#!/usr/bin/env bash
[ "$1" = api ] || exit 9
url=$2
if [[ "$url" == */zip ]]; then cat %q; exit 0; fi
json='{"workflow_runs":[],"artifacts":[]}'
case "$url" in
%s
esac
if [ "$3" = --jq ]; then printf '%%s' "$json" | jq -r "$4"; else printf '%%s' "$json"; fi
`, zipPath, cases.String()))
	return gh
}

func runBase(t *testing.T, dir, gh string) (string, string) {
	t.Helper()
	out := filepath.Join(dir, "cov")
	cmd := exec.Command("bash", filepath.Join(repoRoot(t), "hack/coverage-base.sh"), out)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GH="+gh, "REPO=o/r", "BASE_REF=main", "MAX_ANCESTORS=5")
	b, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("coverage-base.sh: %v\n%s", err, b)
	}
	return out, string(b)
}

func TestCoverageBaseScript(t *testing.T) {
	requireTools(t, "bash", "git", "jq", "unzip")

	t.Run("exact base", func(t *testing.T) {
		dir, _, c2 := baseFixture(t)
		out, _ := runBase(t, dir, fakeGH(t, dir, map[string]int{c2: 7}))
		if strings.TrimSpace(readFile(t, filepath.Join(out, "changed.txt"))) != "pkg/secrets/s_test.go" {
			t.Errorf("changed.txt = %q, want only the PR's file", readFile(t, filepath.Join(out, "changed.txt")))
		}
		if _, err := os.Stat(filepath.Join(out, "coverage-summary.json")); err != nil {
			t.Fatal("base summary not extracted")
		}
		if s := strings.TrimSpace(readFile(t, filepath.Join(out, "intervening.txt"))); s != "" {
			t.Errorf("intervening = %q, want empty for the exact base", s)
		}
		if !strings.Contains(readFile(t, filepath.Join(out, "note.txt")), "the PR's base commit") {
			t.Errorf("note = %q", readFile(t, filepath.Join(out, "note.txt")))
		}
	})

	t.Run("ancestor base marks intervening paths", func(t *testing.T) {
		dir, c1, _ := baseFixture(t)
		out, _ := runBase(t, dir, fakeGH(t, dir, map[string]int{c1: 8}))
		if s := strings.TrimSpace(readFile(t, filepath.Join(out, "intervening.txt"))); s != "pkg/board/engine.go" {
			t.Errorf("intervening = %q, want the base-side change between the summary and the PR base", s)
		}
		if !strings.Contains(readFile(t, filepath.Join(out, "note.txt")), "1 commit(s) before the PR base") {
			t.Errorf("note = %q", readFile(t, filepath.Join(out, "note.txt")))
		}
	})

	t.Run("no base degrades", func(t *testing.T) {
		dir, _, _ := baseFixture(t)
		out, _ := runBase(t, dir, fakeGH(t, dir, nil))
		if _, err := os.Stat(filepath.Join(out, "coverage-summary.json")); err == nil {
			t.Error("a summary appeared with no artifact")
		}
		if !strings.Contains(readFile(t, filepath.Join(out, "note.txt")), "no coverage-summary artifact") {
			t.Errorf("note = %q", readFile(t, filepath.Join(out, "note.txt")))
		}
	})
}
