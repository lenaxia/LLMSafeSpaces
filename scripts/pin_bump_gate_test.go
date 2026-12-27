// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package scripts_test

// pin_bump_gate_test.go — coverage audit S3: scripts/pin-bump-gate.sh
// must FAIL a harness pin bump whose real-binary legs did not run green
// (failure, skip, cancel, missing), and PASS a change that leaves both
// pins alone whatever the legs did. Executes the REAL script against
// synthetic repos (the pi_bump_gate_test.go stance). The workflow
// wiring — the gate job, its needs, the bump workflows dispatching CI —
// is pinned at the bottom.

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

type pinResults struct{ originPluginPin, test, lint string }

func runPinGate(t *testing.T, r pinResults, mutate func(g *gateRepo)) (string, error) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	script, err := filepath.Abs("pin-bump-gate.sh")
	if err != nil {
		t.Fatal(err)
	}
	g := newGateRepo(t)
	g.write("runtimes/opencode/Dockerfile", "ARG OPENCODE_VERSION=2.5.1\n")
	g.write("runtimes/pi/Dockerfile", "ARG PI_VERSION=1.10.0\n")
	g.write("pkg/agent/opencode/testdata/a.jsonl", "{}\n")
	g.write("pkg/agent/pi/testdata/a.jsonl", "{}\n")
	g.git("add", "-A")
	g.git("commit", "-qm", "base")
	g.git("checkout", "-qb", "head")
	mutate(g)
	g.git("add", "-A")
	g.git("commit", "-qm", "head", "--allow-empty")
	cmd := exec.Command(bash, script, "main", "head")
	cmd.Dir = g.dir
	cmd.Env = append(os.Environ(),
		"ORIGIN_PLUGIN_PIN_RESULT="+r.originPluginPin,
		"TEST_RESULT="+r.test,
		"LINT_RESULT="+r.lint)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func bumpOpencode(g *gateRepo) {
	g.write("runtimes/opencode/Dockerfile", "ARG OPENCODE_VERSION=2.6.6\n")
	g.write("pkg/agent/opencode/testdata/a.jsonl", "{}\n{}\n")
}

func bumpPi(g *gateRepo) {
	g.write("runtimes/pi/Dockerfile", "ARG PI_VERSION=1.11.0\n")
	g.write("pkg/agent/pi/testdata/a.jsonl", "{}\n{}\n")
}

var allGreen = pinResults{"success", "success", "success"}

func TestPinBumpGate_NoPinChangePassesWhateverTheLegsDid(t *testing.T) {
	for _, r := range []pinResults{allGreen, {"skipped", "skipped", "skipped"}, {"failure", "", ""}} {
		out, err := runPinGate(t, r, func(g *gateRepo) { g.write("README.md", "x\n") })
		if err != nil {
			t.Fatalf("a change that leaves both pins alone must pass (results %+v); output:\n%s", r, out)
		}
	}
}

func TestPinBumpGate_OpencodeBumpRequiresTheRealBinaryLegs(t *testing.T) {
	if out, err := runPinGate(t, allGreen, bumpOpencode); err != nil {
		t.Fatalf("an opencode bump with green legs and refreshed fixtures must pass; output:\n%s", out)
	}
	for _, res := range []string{"failure", "skipped", "cancelled", ""} { //nolint:misspell // GitHub's needs.<job>.result spelling
		out, err := runPinGate(t, pinResults{res, "success", "success"}, bumpOpencode)
		if err == nil {
			t.Fatalf("an opencode bump must FAIL when origin-plugin-pin is %q; output:\n%s", res, out)
		}
		if !strings.Contains(out, "origin-plugin-pin is") {
			t.Fatalf("the failure must name the leg job; output:\n%s", out)
		}
	}
}

func TestPinBumpGate_OpencodeBumpRequiresFixtures(t *testing.T) {
	out, err := runPinGate(t, allGreen, func(g *gateRepo) {
		g.write("runtimes/opencode/Dockerfile", "ARG OPENCODE_VERSION=2.6.6\n")
	})
	if err == nil || !strings.Contains(out, "without a fixture refresh") {
		t.Fatalf("an opencode bump without fixtures must FAIL naming the refresh; err=%v output:\n%s", err, out)
	}
}

func TestPinBumpGate_PiBumpRequiresItsGatesAndTheAgentdLegs(t *testing.T) {
	if out, err := runPinGate(t, allGreen, bumpPi); err != nil {
		t.Fatalf("a pi bump with everything green must pass; output:\n%s", out)
	}
	for _, r := range []pinResults{
		{"success", "failure", "success"},
		{"success", "success", "skipped"},
		{"skipped", "success", "success"},
	} {
		if out, err := runPinGate(t, r, bumpPi); err == nil {
			t.Fatalf("a pi bump must FAIL with results %+v; output:\n%s", r, out)
		}
	}
	out, err := runPinGate(t, allGreen, func(g *gateRepo) { g.write("runtimes/pi/Dockerfile", "ARG PI_VERSION=1.11.0\n") })
	if err == nil || !strings.Contains(out, "PI_VERSION bumped without a fixture refresh") {
		t.Fatalf("a pi bump without fixtures must FAIL; err=%v output:\n%s", err, out)
	}
}

// TestPinBumpGate_Wiring pins the workflow side: ci.yml carries the gate
// job, always-run, needing the legs it inspects and feeding their results
// to the script; both bump workflows dispatch ci.yml on the bump branch
// (a GITHUB_TOKEN-opened PR triggers no pull_request run — #2350/#2351
// merged with zero CI) and hold the actions:write that dispatch needs.
func TestPinBumpGate_Wiring(t *testing.T) {
	raw, err := os.ReadFile("../.github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	ci := string(raw)
	i := strings.Index(ci, "\n  pin-bump-gate:\n")
	if i < 0 {
		t.Fatal("ci.yml: the pin-bump-gate job is missing")
	}
	job := ci[i+1:]
	if j := regexp.MustCompile(`\n  [a-z0-9-]+:\n`).FindStringIndex(job[1:]); j != nil {
		job = job[:j[0]+1]
	}
	for _, want := range []string{
		"needs: [changes, lint, test, origin-plugin-pin]",
		"if: always()",
		"ORIGIN_PLUGIN_PIN_RESULT: ${{ needs.origin-plugin-pin.result }}",
		"TEST_RESULT: ${{ needs.test.result }}",
		"LINT_RESULT: ${{ needs.lint.result }}",
		"bash scripts/pin-bump-gate.sh origin/main HEAD",
		"fetch-depth: 0",
	} {
		if !strings.Contains(job, want) {
			t.Errorf("ci.yml pin-bump-gate job: missing %q", want)
		}
	}
	for _, wf := range []string{"../.github/workflows/opencode-version-bump.yml", "../.github/workflows/pi-version-bump.yml"} {
		raw, err := os.ReadFile(wf)
		if err != nil {
			t.Fatal(err)
		}
		src := string(raw)
		if !strings.Contains(src, `gh workflow run ci.yml --ref "$BRANCH"`) {
			t.Errorf("%s: must dispatch ci.yml on the bump branch (GITHUB_TOKEN-opened PRs run no pull_request CI)", wf)
		}
		if !strings.Contains(src, "actions: write") {
			t.Errorf("%s: dispatching a workflow needs permissions actions: write", wf)
		}
		if !strings.Contains(src, "Pin-bump gate") {
			t.Errorf("%s: the PR body must name the Pin-bump gate check", wf)
		}
	}
}
