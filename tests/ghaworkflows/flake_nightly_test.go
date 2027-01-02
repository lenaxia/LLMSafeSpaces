// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package ghaworkflows

// flake_nightly_test.go — pins for the nightly flake lane (coverage audit
// 01-matrix.md S10 / gap 9). Three properties:
//
//  1. The lane covers every real-binary Go leg of ci.yml's
//     origin-plugin-pin job. A leg added there fails this test until it
//     is added to the flake matrix, so the lane cannot drift into
//     stress-testing a stale subset.
//  2. hack/flake-leg.sh really runs the binary -count=N under
//     GOMAXPROCS=1 and captures a test2json stream (executed against a
//     fake test binary).
//  3. hack/flake-issues.sh opens one issue per flaky test, comments on an
//     existing one instead of duplicating it, and writes nothing in dry
//     run (executed against the fake gh of nightly_red_tracker_test.go).

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type ghaWorkflow struct {
	On   map[string]any `yaml:"on"`
	Jobs map[string]struct {
		If          string            `yaml:"if"`
		Permissions map[string]string `yaml:"permissions"`
		Strategy    struct {
			Matrix struct {
				Profile []string            `yaml:"profile"`
				Leg     []map[string]string `yaml:"leg"`
			} `yaml:"matrix"`
		} `yaml:"strategy"`
		Steps []struct {
			Name string            `yaml:"name"`
			Run  string            `yaml:"run"`
			If   string            `yaml:"if"`
			Env  map[string]string `yaml:"env"`
		} `yaml:"steps"`
	} `yaml:"jobs"`
}

func loadWorkflow(t *testing.T, name string) ghaWorkflow {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repoRoot(t), ".github/workflows", name))
	if err != nil {
		t.Fatal(err)
	}
	var w ghaWorkflow
	if err := yaml.Unmarshal(b, &w); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return w
}

var goTestRunPkg = regexp.MustCompile(`go test -tags=integration\b.*?-run (?:'([^']+)'|(\S+)) (\./\S+)`)

func TestFlakeNightly_CoversEveryOriginPluginPinGoLeg(t *testing.T) {
	ci := loadWorkflow(t, "ci.yml")
	pin, ok := ci.Jobs["origin-plugin-pin"]
	if !ok {
		t.Fatal("ci.yml has no origin-plugin-pin job")
	}
	type leg struct{ run, pkg string }
	want := map[leg]bool{}
	for _, st := range pin.Steps {
		for _, m := range goTestRunPkg.FindAllStringSubmatch(st.Run, -1) {
			run := m[1]
			if run == "" {
				run = m[2]
			}
			want[leg{run, m[3]}] = true
		}
	}
	if len(want) < 7 {
		t.Fatalf("parsed only %d go-test legs from origin-plugin-pin; the parser is broken: %v", len(want), want)
	}
	fl := loadWorkflow(t, "flake-nightly.yml")
	have := map[leg]bool{}
	for _, l := range fl.Jobs["legs"].Strategy.Matrix.Leg {
		have[leg{l["run"], l["pkg"]}] = true
		if l["binary"] != "pin" && l["binary"] != "v1" {
			t.Errorf("leg %s: binary %q is neither pin nor v1", l["id"], l["binary"])
		}
	}
	for l := range want {
		if !have[l] {
			t.Errorf("origin-plugin-pin leg -run %q %s is not in flake-nightly.yml's matrix", l.run, l.pkg)
		}
	}
	// The #1722 leg must keep the frozen V1 binary (its repro speaks raw V1 routes).
	for _, l := range fl.Jobs["legs"].Strategy.Matrix.Leg {
		if l["run"] == "TestIntegration1722" && l["binary"] != "v1" {
			t.Errorf("the #1722 leg must run the V1 floor binary, got %q", l["binary"])
		}
	}
}

func TestFlakeNightly_Wiring(t *testing.T) {
	fl := loadWorkflow(t, "flake-nightly.yml")
	if _, ok := fl.On["schedule"]; !ok {
		t.Error("flake-nightly.yml has no schedule trigger")
	}
	prof := strings.Join(fl.Jobs["legs"].Strategy.Matrix.Profile, ",")
	if prof != "gomaxprocs1,cpuquota,netlag" {
		t.Errorf("profiles = %q, want gomaxprocs1,cpuquota,netlag", prof)
	}
	b, _ := os.ReadFile(filepath.Join(repoRoot(t), ".github/workflows/flake-nightly.yml"))
	if !strings.Contains(string(b), "COUNT: ${{ inputs.count || '5' }}") {
		t.Error("the default repetition count must be 5")
	}
	rep, ok := fl.Jobs["report"]
	if !ok {
		t.Fatal("no report job")
	}
	if rep.If != "always()" {
		t.Errorf("report job if = %q; it must run when legs fail (that is the point)", rep.If)
	}
	if rep.Permissions["issues"] != "write" || rep.Permissions["actions"] != "read" {
		t.Errorf("report job needs issues: write and actions: read, got %v", rep.Permissions)
	}
	var sawReport, sawIssues bool
	for _, st := range rep.Steps {
		if strings.Contains(st.Run, "go run ./cmd/flakereport") && strings.Contains(st.Run, "-threshold 0.01") {
			sawReport = true
		}
		if strings.Contains(st.Run, "hack/flake-issues.sh flake-out/flaky.tsv") {
			sawIssues = true
			if !strings.Contains(st.Env["DRY_RUN"], "github.event_name == 'schedule'") {
				t.Errorf("issue filing must be live only for scheduled/main runs, DRY_RUN = %q", st.Env["DRY_RUN"])
			}
		}
	}
	if !sawReport || !sawIssues {
		t.Errorf("report job: flakereport step %v, issues step %v", sawReport, sawIssues)
	}
	// S10 decision A: a PR run of the lane gates on harness integrity only;
	// scheduled and dispatched runs stay red on a failing test.
	var gate string
	for _, st := range fl.Jobs["legs"].Steps {
		if strings.Contains(st.Run, "bash hack/flake-leg.sh") {
			gate = st.Env["TEST_FAILURES_GATE"]
		}
	}
	if gate != "${{ github.event_name == 'pull_request' && '0' || '1' }}" {
		t.Errorf("the leg step's TEST_FAILURES_GATE must be 0 on pull_request only, got %q", gate)
	}
}

// fakeTestBinary stands in for a compiled `go test -c` binary: it records
// its env + args and prints standard -test.v output, failing the 2nd
// repetition so the stream carries both verdicts.
const fakeTestBinary = `#!/usr/bin/env bash
echo "GOMAXPROCS=${GOMAXPROCS} PWD=${PWD} ARGS=$*" >> "$FAKE_BIN_LOG"
n=0; prev=""
for a in "$@"; do [[ "$prev" == "-test.count" ]] && n="$a"; prev="$a"; done
for i in $(seq 1 "$n"); do
  echo "=== RUN   TestFake"
  if [[ $i -eq 2 ]]; then echo "    fake_test.go:1: boom"; echo "--- FAIL: TestFake (0.00s)"; else echo "--- PASS: TestFake (0.00s)"; fi
done
echo "FAIL"
exit 1
`

// runFlakeLeg runs hack/flake-leg.sh (profile gomaxprocs1, -count=3)
// against a fake test binary. gate "" leaves TEST_FAILURES_GATE unset.
func runFlakeLeg(t *testing.T, bin, out, logp, gate string) (string, int) {
	t.Helper()
	for _, tool := range []string{"bash", "jq", "go"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " not available")
		}
	}
	root := repoRoot(t)
	cmd := exec.Command("bash", filepath.Join(root, "hack/flake-leg.sh"))
	cmd.Dir = root
	cmd.Env = append(os.Environ(),
		"LEG_ID=fake", "LEG_PKG=./pkg/flakereport/", "LEG_RUN=TestFake",
		"LEG_TEST_BINARY="+bin, "PROFILE=gomaxprocs1", "COUNT=3",
		"FLAKE_OUT="+out, "FAKE_BIN_LOG="+logp, "GOMAXPROCS=", "TEST_FAILURES_GATE=",
	)
	if gate != "" {
		cmd.Env = append(cmd.Env, "TEST_FAILURES_GATE="+gate)
	}
	o, err := cmd.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("flake-leg.sh: %v\n%s", err, o)
	}
	return string(o), code
}

func writeFakeBinary(t *testing.T, dir, script string) string {
	t.Helper()
	bin := filepath.Join(dir, "leg.test")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

// TestFlakeLeg_ReportOnlyGateStillCapturesFailures — TEST_FAILURES_GATE=0
// (pull_request runs): a failing test exits 0 with a warning, and the
// stream still carries the fail verdict for the report job.
func TestFlakeLeg_ReportOnlyGateStillCapturesFailures(t *testing.T) {
	dir := t.TempDir()
	bin := writeFakeBinary(t, dir, fakeTestBinary)
	out := filepath.Join(dir, "out")
	o, code := runFlakeLeg(t, bin, out, filepath.Join(dir, "bin.log"), "0")
	if code != 0 {
		t.Fatalf("report-only: a test failure must not fail the step, got exit %d\n%s", code, o)
	}
	if !strings.Contains(o, "::warning") || !strings.Contains(o, "report-only") {
		t.Errorf("report-only: the test failure must be surfaced as a warning:\n%s", o)
	}
	res, _ := os.ReadFile(filepath.Join(out, "results.jsonl"))
	if !strings.Contains(string(res), `"Action":"fail","Package":"github.com/lenaxia/llmsafespaces/pkg/flakereport","Test":"TestFake"`) {
		t.Errorf("report-only: the fail verdict must still be in the stream:\n%s", res)
	}
	if _, err := os.Stat(filepath.Join(out, "harness-error")); err == nil {
		t.Error("a test failure is not a harness failure")
	}
}

// TestFlakeLeg_DeadLegIsAHarnessFailureUnderEitherGate — a leg that emits
// no test verdict (died at startup, or a -run that matches nothing) fails
// the step with exit 2 even in report-only mode.
func TestFlakeLeg_DeadLegIsAHarnessFailureUnderEitherGate(t *testing.T) {
	cases := map[string]string{
		"silent exit 0":  "#!/usr/bin/env bash\nexit 0\n",
		"crash exit 2":   "#!/usr/bin/env bash\necho 'fatal error: out of memory' >&2\nexit 2\n",
		"no tests match": "#!/usr/bin/env bash\necho 'testing: warning: no tests to run'\necho PASS\nexit 0\n",
	}
	for name, script := range cases {
		for _, gate := range []string{"0", "1"} {
			t.Run(name+"/gate="+gate, func(t *testing.T) {
				dir := t.TempDir()
				bin := writeFakeBinary(t, dir, script)
				out := filepath.Join(dir, "out")
				o, code := runFlakeLeg(t, bin, out, filepath.Join(dir, "bin.log"), gate)
				if code != 2 {
					t.Fatalf("a dead leg must exit 2 (harness), got %d\n%s", code, o)
				}
				herr, err := os.ReadFile(filepath.Join(out, "harness-error"))
				if err != nil || !strings.Contains(string(herr), "no test verdict") {
					t.Errorf("harness-error must name the dead stream, got %q (%v)", herr, err)
				}
			})
		}
	}
}

func TestFlakeLeg_RunsCountUnderGOMAXPROCS1AndCapturesStream(t *testing.T) {
	root := repoRoot(t)
	dir := t.TempDir()
	bin := writeFakeBinary(t, dir, fakeTestBinary)
	out := filepath.Join(dir, "out")
	logp := filepath.Join(dir, "bin.log")
	o, code := runFlakeLeg(t, bin, out, logp, "")
	if code != 1 {
		t.Fatalf("a failing leg must exit with the test binary's status (1) when gated, got %d\n%s", code, o)
	}
	calls, _ := os.ReadFile(logp)
	c := string(calls)
	for _, want := range []string{"GOMAXPROCS=1 ", "-test.run TestFake", "-test.count 3", "-test.v=test2json", "PWD=" + filepath.Join(root, "pkg/flakereport")} {
		if !strings.Contains(c, want) {
			t.Errorf("test binary invocation missing %q: %s", want, c)
		}
	}
	meta, _ := os.ReadFile(filepath.Join(out, "meta.json"))
	if strings.TrimSpace(string(meta)) != `{"leg":"fake","profile":"gomaxprocs1"}` {
		t.Errorf("meta.json = %s", meta)
	}
	res, _ := os.ReadFile(filepath.Join(out, "results.jsonl"))
	if n := strings.Count(string(res), `"Action":"pass","Package":"github.com/lenaxia/llmsafespaces/pkg/flakereport","Test":"TestFake"`); n != 2 {
		t.Errorf("want 2 pass verdicts in the stream, got %d:\n%s", n, res)
	}
	if !strings.Contains(string(res), `"Action":"fail","Package":"github.com/lenaxia/llmsafespaces/pkg/flakereport","Test":"TestFake"`) {
		t.Errorf("no fail verdict in the stream:\n%s", res)
	}
	if !strings.Contains(o, "fake_test.go:1: boom") {
		t.Errorf("the readable test output must reach the job log:\n%s", o)
	}
}

func runFlakeIssues(t *testing.T, tsv string, env map[string]string) (string, []string) {
	t.Helper()
	for _, tool := range []string{"bash", "jq"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " not available")
		}
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(fakeGh), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.MkdirAll(filepath.Join(dir, "issues"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "issues/1.md"), []byte("body one"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "issues/2.md"), []byte("body two"), 0o644)
	tsvPath := filepath.Join(dir, "flaky.tsv")
	_ = os.WriteFile(tsvPath, []byte(tsv), 0o644)
	logPath := filepath.Join(dir, "gh.log")
	cmd := exec.Command("bash", filepath.Join(repoRoot(t), "hack/flake-issues.sh"), tsvPath, dir)
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "FAKE_GH_LOG="+logPath, "GITHUB_REPOSITORY=o/r")
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("flake-issues.sh: %v\n%s", err, out)
	}
	b, _ := os.ReadFile(logPath)
	var calls []string
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if l != "" {
			calls = append(calls, l)
		}
	}
	return string(out), calls
}

func countPrefix(calls []string, p string) int {
	n := 0
	for _, c := range calls {
		if strings.HasPrefix(c, p) {
			n++
		}
	}
	return n
}

func TestFlakeIssues_OpenUpdateAndDryRun(t *testing.T) {
	tsv := "Flaky test: pkg.TestA\tissues/1.md\nFlaky test: pkg.TestB/sub\tissues/2.md\n"

	// No open issues: one create per flaky test, with the label and body.
	_, calls := runFlakeIssues(t, tsv, nil)
	if n := countPrefix(calls, "issue create"); n != 2 {
		t.Fatalf("want 2 issue creates, got %d: %q", n, calls)
	}
	for _, c := range calls {
		if strings.HasPrefix(c, "issue create") && (!strings.Contains(c, "--label flaky-test") || !strings.Contains(c, "--body-file")) {
			t.Errorf("create without label/body: %s", c)
		}
	}
	if !strings.Contains(strings.Join(calls, "\n"), "--title Flaky test: pkg.TestB/sub") {
		t.Errorf("issue title must be the test key: %q", calls)
	}

	// An open issue with the EXACT title gets a comment, not a duplicate.
	// A fuzzy search hit with a different title must not absorb TestA.
	_, calls = runFlakeIssues(t, tsv, map[string]string{
		"FAKE_ISSUES_JSON": `[{"number":12,"title":"Flaky test: pkg.TestB/sub"},{"number":9,"title":"Flaky test: pkg.TestA_other"}]`,
	})
	if n := countPrefix(calls, "issue create"); n != 2-1 {
		t.Errorf("want exactly 1 create (TestA), got %d: %q", n, calls)
	}
	var commented bool
	for _, c := range calls {
		if strings.HasPrefix(c, "issue comment 12 ") {
			commented = true
		}
		if strings.HasPrefix(c, "issue comment 9 ") {
			t.Errorf("commented on a fuzzy (non-exact) title match: %s", c)
		}
	}
	if !commented {
		t.Errorf("existing #12 not commented: %q", calls)
	}

	// Dry run: no gh call at all.
	out, calls := runFlakeIssues(t, tsv, map[string]string{"DRY_RUN": "1"})
	if len(calls) != 0 {
		t.Errorf("dry run made gh calls: %q", calls)
	}
	if strings.Count(out, "DRY_RUN would open or update") != 2 {
		t.Errorf("dry run output: %s", out)
	}

	// Empty tsv: no-op.
	_, calls = runFlakeIssues(t, "", nil)
	if len(calls) != 0 {
		t.Errorf("empty flaky.tsv made gh calls: %q", calls)
	}
}
