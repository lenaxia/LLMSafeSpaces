// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package ghaworkflows

// mutation_lane_test.go: pins for .github/workflows/mutation.yml, its
// thresholds file and hack/mutation-gate.py (coverage audit 01-matrix.md
// §2.4 / §6, story S9 / gap 8). Every recorded run of the lane failed:
// gremlins v0.6.0 rejected the `--output-format` flag, so no report was
// ever written, and the matrix named a package that does not exist
// (pkg/credentials). The gate script is EXECUTED below against fixture
// reports, so its decisions are observed behavior.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type mutationThresholds struct {
	Targets map[string]struct {
		Threshold *float64 `json:"threshold"`
		Measured  *float64 `json:"measured"`
		Run       *string  `json:"run"`
	} `json:"targets"`
}

func loadMutationThresholds(t *testing.T) mutationThresholds {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repoRoot(t), ".github/mutation-thresholds.json"))
	if err != nil {
		t.Fatal(err)
	}
	var th mutationThresholds
	if err := json.Unmarshal(b, &th); err != nil {
		t.Fatalf("parse thresholds: %v", err)
	}
	if len(th.Targets) == 0 {
		t.Fatal("no mutation targets")
	}
	return th
}

// Every target must be a real Go package dir (the pkg/credentials class),
// and every threshold must be recorded from a real run: measured - 5,
// with the run link that measured it.
func TestMutationThresholds_TargetsExistAndAreMeasured(t *testing.T) {
	root := repoRoot(t)
	for name, tg := range loadMutationThresholds(t).Targets {
		goFiles, _ := filepath.Glob(filepath.Join(root, name, "*.go"))
		src := 0
		for _, f := range goFiles {
			if !strings.HasSuffix(f, "_test.go") {
				src++
			}
		}
		if src == 0 {
			t.Errorf("mutation target %s is not a Go package dir in this repo", name)
		}
		if tg.Threshold == nil || tg.Measured == nil || tg.Run == nil || *tg.Run == "" {
			t.Errorf("%s: threshold, measured and run must all be recorded", name)
			continue
		}
		if *tg.Threshold <= 0 {
			t.Errorf("%s: threshold %g; a zero floor gates nothing", name, *tg.Threshold)
		}
		if *tg.Threshold > *tg.Measured-5+0.001 {
			t.Errorf("%s: threshold %g is above measured-5 (%g); the lane would flap", name, *tg.Threshold, *tg.Measured-5)
		}
	}
}

func TestMutationWorkflow_Wiring(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(repoRoot(t), ".github/workflows/mutation.yml"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if strings.Contains(s, "--output-format") {
		t.Error("gremlins v0.6.0 has no --output-format flag; unleash exits before mutating")
	}
	if !strings.Contains(s, "fromJSON(needs.targets.outputs.matrix)") {
		t.Error("the gremlins matrix must come from .github/mutation-thresholds.json")
	}
	if !strings.Contains(s, "jq -c '.targets | keys' .github/mutation-thresholds.json") {
		t.Error("the targets job does not read the thresholds file")
	}
	if !strings.Contains(s, `python3 hack/mutation-gate.py gate "${{ matrix.target }}" gremlins-report.json`) {
		t.Error("the score gate is not hack/mutation-gate.py")
	}
	if !strings.Contains(s, "python3 hack/mutation-gate.py ratchet") {
		t.Error("no PR-time ratchet job")
	}
	if strings.Contains(s, "name: gremlins-report-${{ matrix.target }}") {
		t.Error("upload-artifact rejects '/' in names; targets contain '/'")
	}
}

func runMutationGate(t *testing.T, args ...string) (string, int) {
	t.Helper()
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available")
	}
	cmd := exec.Command(py, append([]string{filepath.Join(repoRoot(t), "hack/mutation-gate.py")}, args...)...)
	cmd.Env = append(os.Environ(), "GITHUB_STEP_SUMMARY=")
	out, err := cmd.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return string(out), code
}

func writeJSON(t *testing.T, dir, name string, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func gremlinsReport(efficacy float64, killed, lived int) map[string]any {
	return map[string]any{
		"go_module":          "github.com/lenaxia/llmsafespaces",
		"test_efficacy":      efficacy,
		"mutations_coverage": 50.0,
		"mutants_killed":     killed,
		"mutants_lived":      lived,
		"files": []any{map[string]any{
			"file_name": "pkg/x/x.go",
			"mutations": []any{map[string]any{"type": "CONDITIONALS_NEGATION", "status": "LIVED", "line": 7, "column": 3}},
		}},
	}
}

func thresholdsFixture(m map[string]float64) map[string]any {
	tg := map[string]any{}
	for k, v := range m {
		tg[k] = map[string]any{"threshold": v}
	}
	return map[string]any{"targets": tg}
}

func TestMutationGate_Decisions(t *testing.T) {
	dir := t.TempDir()
	th := writeJSON(t, dir, "th.json", thresholdsFixture(map[string]float64{"pkg/x": 60}))
	cases := []struct {
		name     string
		report   any // nil: no report file
		target   string
		wantCode int
		wantOut  string
	}{
		{"above threshold", gremlinsReport(64, 64, 36), "pkg/x", 0, "OK: test efficacy 64.00%"},
		{"equal passes", gremlinsReport(60, 60, 40), "pkg/x", 0, "OK:"},
		{"below threshold", gremlinsReport(59.9, 599, 401), "pkg/x", 1, "below the 60.00% threshold"},
		{"no report", nil, "pkg/x", 1, "no gremlins report"},
		{"tested nothing", gremlinsReport(0, 0, 0), "pkg/x", 1, "tested nothing"},
		{"unknown target", gremlinsReport(99, 99, 1), "pkg/credentials", 1, "has no threshold"},
		{"ratchet warning", gremlinsReport(80, 80, 20), "pkg/x", 0, "raise its threshold in .github/mutation-thresholds.json to 75"},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rep := filepath.Join(dir, "missing.json")
			if tc.report != nil {
				rep = writeJSON(t, dir, "r"+string(rune('a'+i))+".json", tc.report)
			}
			out, code := runMutationGate(t, "gate", tc.target, rep, "--thresholds", th)
			if code != tc.wantCode || !strings.Contains(out, tc.wantOut) {
				t.Fatalf("exit %d (want %d), output:\n%s\nwant substring %q", code, tc.wantCode, out, tc.wantOut)
			}
		})
	}
	// Near the threshold there is no ratchet nag.
	out, _ := runMutationGate(t, "gate", "pkg/x", writeJSON(t, dir, "near.json", gremlinsReport(66, 66, 34)), "--thresholds", th)
	if strings.Contains(out, "ratchet") {
		t.Fatalf("ratchet warning within slack:\n%s", out)
	}
}

func TestMutationGate_RatchetOnlyUp(t *testing.T) {
	dir := t.TempDir()
	old := writeJSON(t, dir, "old.json", thresholdsFixture(map[string]float64{"a": 60, "b": 40}))
	cases := []struct {
		name     string
		new      map[string]float64
		wantCode int
	}{
		{"unchanged", map[string]float64{"a": 60, "b": 40}, 0},
		{"raised + new target", map[string]float64{"a": 65, "b": 40, "c": 10}, 0},
		{"lowered", map[string]float64{"a": 59, "b": 40}, 1},
		{"dropped", map[string]float64{"a": 60}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			nw := writeJSON(t, dir, strings.ReplaceAll(tc.name, " ", "_")+".json", thresholdsFixture(tc.new))
			out, code := runMutationGate(t, "ratchet", old, nw)
			if code != tc.wantCode {
				t.Fatalf("exit %d, want %d:\n%s", code, tc.wantCode, out)
			}
		})
	}
}
