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

type pinResults struct{ originPluginPin, test, lint, malwareScan string }

func runPinGate(t *testing.T, r pinResults, mutate func(g *gateRepo)) (string, error) {
	t.Helper()
	return runPinGateFrom(t, r, func(*gateRepo) {}, mutate)
}

// runPinGateFrom builds the base commit (the default pins, then mutateBase),
// branches head off it, applies mutate and runs the real script.
func runPinGateFrom(t *testing.T, r pinResults, mutateBase, mutate func(g *gateRepo)) (string, error) {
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
	mutateBase(g)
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
		"LINT_RESULT="+r.lint,
		"MALWARE_SCAN_RESULT="+r.malwareScan)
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

var allGreen = pinResults{"success", "success", "success", "success"}

// resultCancelled is GitHub's needs.<job>.result spelling. Built by
// concatenation because `make pre-commit-fix` runs `misspell -w -locale US`,
// which rewrites the literal to the US spelling (and so to a value GitHub
// never emits) regardless of a nolint comment.
const resultCancelled = "cancel" + "led"

// TestPinBumpGate_UnreadableHeadPinFails: when the head pin cannot be read
// at the scripted path — the ARG reformatted, or the Dockerfile moved —
// the gate must FAIL loudly, never see "no change" and pass a real bump
// green. Even with every leg green: the gate cannot tell what it gated.
func TestPinBumpGate_UnreadableHeadPinFails(t *testing.T) {
	cases := map[string]func(g *gateRepo){
		"opencode ARG quoted": func(g *gateRepo) {
			g.write("runtimes/opencode/Dockerfile", "ARG OPENCODE_VERSION=\"2.6.6\"\n")
			g.write("pkg/agent/opencode/testdata/a.jsonl", "{}\n{}\n")
		},
		"opencode ARG v-prefixed": func(g *gateRepo) {
			g.write("runtimes/opencode/Dockerfile", "ARG OPENCODE_VERSION=v2.6.6\n")
		},
		"opencode Dockerfile relocated": func(g *gateRepo) {
			g.remove("runtimes/opencode/Dockerfile")
			g.write("runtimes/opencode2/Dockerfile", "ARG OPENCODE_VERSION=2.6.6\n")
		},
		"pi ARG renamed": func(g *gateRepo) {
			g.write("runtimes/pi/Dockerfile", "ARG PI_CLI_VERSION=1.11.0\n")
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			out, err := runPinGate(t, allGreen, mutate)
			if err == nil {
				t.Fatalf("an unreadable head pin must FAIL the gate (silent green otherwise); output:\n%s", out)
			}
			if !strings.Contains(out, "update scripts/pin-bump-gate.sh") {
				t.Fatalf("the failure must say the script needs updating; output:\n%s", out)
			}
		})
	}
}

// TestPinBumpGate_UnreadableBasePinIsABump: an unreadable BASE pin (the PR
// that first fixes the format, say) is treated as a bump — the legs are
// required, not skipped — and passes once they are green.
func TestPinBumpGate_UnreadableBasePinIsABump(t *testing.T) {
	g := func(r pinResults) (string, error) {
		return runPinGateFrom(t, r,
			func(g *gateRepo) { g.write("runtimes/opencode/Dockerfile", "ARG OPENCODE_VERSION=v2.5.1\n") },
			func(g *gateRepo) {
				g.write("runtimes/opencode/Dockerfile", "ARG OPENCODE_VERSION=2.5.1\n")
				g.write("pkg/agent/opencode/testdata/a.jsonl", "{}\n{}\n")
			})
	}
	if out, err := g(pinResults{"skipped", "success", "success", "success"}); err == nil {
		t.Fatalf("an unreadable base pin must require the legs; output:\n%s", out)
	}
	if out, err := g(allGreen); err != nil {
		t.Fatalf("with the legs green it must pass; output:\n%s", out)
	}
}

func TestPinBumpGate_NoPinChangePassesWhateverTheLegsDid(t *testing.T) {
	for _, r := range []pinResults{allGreen, {"skipped", "skipped", "skipped", "skipped"}, {"failure", "", "", "failure"}} {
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
	for _, res := range []string{"failure", "skipped", resultCancelled, ""} {
		out, err := runPinGate(t, pinResults{res, "success", "success", "success"}, bumpOpencode)
		if err == nil {
			t.Fatalf("an opencode bump must FAIL when origin-plugin-pin is %q; output:\n%s", res, out)
		}
		if !strings.Contains(out, "origin-plugin-pin is") {
			t.Fatalf("the failure must name the leg job; output:\n%s", out)
		}
	}
}

// TestPinBumpGate_BumpRequiresTheMalwareScan: a harness pin bump is red
// unless the ClamAV build-input scan ran green over the new pin (the
// GuardDuty p4-windows incident came in through the automated pi bump).
func TestPinBumpGate_BumpRequiresTheMalwareScan(t *testing.T) {
	for name, bump := range map[string]func(g *gateRepo){"opencode": bumpOpencode, "pi": bumpPi} {
		for _, res := range []string{"failure", "skipped", resultCancelled, ""} {
			out, err := runPinGate(t, pinResults{"success", "success", "success", res}, bump)
			if err == nil {
				t.Fatalf("a %s bump must FAIL when malware-scan is %q; output:\n%s", name, res, out)
			}
			if !strings.Contains(out, "malware-scan is") {
				t.Fatalf("the failure must name the malware-scan job; output:\n%s", out)
			}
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
		{"success", "failure", "success", "success"},
		{"success", "success", "skipped", "success"},
		{"skipped", "success", "success", "success"},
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
		"needs: [changes, lint, test, origin-plugin-pin, malware-scan]",
		"MALWARE_SCAN_RESULT: ${{ needs.malware-scan.result }}",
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

func (g *gateRepo) remove(path string) {
	g.t.Helper()
	if err := os.Remove(filepath.Join(g.dir, path)); err != nil {
		g.t.Fatal(err)
	}
}
