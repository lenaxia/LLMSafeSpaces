// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package tla_test

// lane_script_test.go — pin tests for spec/tla/run-tlc-lane.sh, the TLC
// model-checking lane (.github/workflows/tla-model-checking.yml runs the
// same script as `make tla`). The lane's whole purpose is its FAILURE
// semantics — rc handling, the clean-line parse, drift/bound/prune bounds,
// the closed-set cross-check — and a lane whose failures are untested rots
// exactly like the manual TLC run it replaced. Same philosophy as
// local/us70_harness_script_test.go: execute the real script against a
// stub (here: a fake `java` playing TLC on a synthetic spec tree) and pin
// the loud outcomes, so a regression like capturing the rc inside a
// negated `if` (always 0 — failure mode 1 dead) lands as red, not silently.
//
// The stub never touches a JVM: the jar path/sha are a
// temp dummy + its real digest (the lane's pin check passes), and `java`
// is resolved from a stub dir prepended to PATH.

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const (
	laneScript = "run-tlc-lane.sh"
	laneTSV    = "models.tsv"
	laneReadme = "README.md"
)

// stubJava — the fake TLC. STUB_DISTINCT feeds the summary line the lane
// parses; STUB_FIRES/STUB_EVALS feed the constraint-coverage line; STUB_EXIT
// is the process exit (12 violation / 124 wall-clock / 151 config); the
// clean line is emitted unless STUB_CLEAN=0; mode=garbage emits output the
// lane cannot parse at all.
const stubJava = `#!/usr/bin/env bash
mode="${STUB_JAVA_MODE:-clean}"
case "$mode" in
  violation)
    echo "Error: Invariant ClaimExclusivity was violated."
    echo "100 states generated, 100 distinct states found, 0 states left on queue."
    exit "${STUB_EXIT:-12}"
    ;;
  garbage)
    echo "The calibration run compiled but produced no summary."
    exit 0
    ;;
esac
echo "100 states generated, ${STUB_DISTINCT:-100} distinct states found, 0 states left on queue."
if [ "${STUB_COVERAGE:-1}" = "1" ]; then
  echo "  StateConstraint >: ${STUB_FIRES:-80}:${STUB_EVALS:-100}"
fi
if [ "${STUB_CLEAN:-1}" = "1" ]; then
  echo "Model checking completed. No error has been found."
fi
exit "${STUB_EXIT:-0}"
`

// The default cfg bounds its state space (the lane fails an unbounded cfg);
// the module content is irrelevant — java is stubbed.
const boundedCfg = "CONSTRAINT\nStateConstraint\nINVARIANT\nTypeOK\n"
const unboundedCfg = "INVARIANT\nTypeOK\n"

// buildFakeTree assembles a synthetic spec/tla: the REAL lane script (the
// pin must exercise the script CI runs, not a drifting copy), the given
// models.tsv and MC_X.cfg, a stub module, a stub `java` on PATH, and a
// dummy jar whose digest satisfies the sha256 pin without network. Returns
// the tree root.
func buildFakeTree(t *testing.T, tsv, cfg string) string {
	t.Helper()
	root := t.TempDir()

	script, err := os.ReadFile(laneScript)
	if err != nil {
		t.Fatalf("read lane script: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, laneScript), script, 0o755); err != nil {
		t.Fatalf("write lane script: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, laneTSV), []byte(tsv), 0o644); err != nil {
		t.Fatalf("write models.tsv: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "MC_X.cfg"), []byte(cfg), 0o644); err != nil {
		t.Fatalf("write MC_X.cfg: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "X.tla"), []byte("---- MODULE X ----\n====\n"), 0o644); err != nil {
		t.Fatalf("write X.tla: %v", err)
	}

	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	if err := os.WriteFile(filepath.Join(bin, "java"), []byte(stubJava), 0o755); err != nil {
		t.Fatalf("write stub java: %v", err)
	}

	jar := filepath.Join(root, "tla2tools.jar")
	digest := sha256.Sum256([]byte("a pinned dummy jar — never executed"))
	if err := os.WriteFile(jar, []byte("a pinned dummy jar — never executed"), 0o644); err != nil {
		t.Fatalf("write dummy jar: %v", err)
	}
	t.Setenv("TLA2TOOLS_SHA256", hex.EncodeToString(digest[:]))

	return root
}

// runLane executes the lane script in the fake tree with the stub java on
// PATH and returns (exit code, combined output).
func runLane(t *testing.T, root string) (int, string) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	cmd := exec.Command(bash, filepath.Join(root, laneScript))
	cmd.Dir = root
	cmd.Env = append(os.Environ(),
		"PATH="+filepath.Join(root, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"),
		"TLA_OUT_DIR="+filepath.Join(root, "out"),
		"TLA2TOOLS_JAR="+filepath.Join(root, "tla2tools.jar"),
	)
	var buf strings.Builder
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err = cmd.Run()
	exitCode := 0
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("run lane: %v\n%s", err, buf.String())
		}
		exitCode = exitErr.ExitCode()
	}
	return exitCode, buf.String()
}

// comma formats n with thousands separators, the form the README tables use.
func comma(n string) string {
	if len(n) <= 3 {
		return n
	}
	var out []byte
	for i, r := range []byte(n) {
		if i > 0 && (len(n)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, r)
	}
	return string(out)
}

func requireBash(t *testing.T) string {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	return bash
}

// TestLaneScript_BashSyntaxParses pins `bash -n` — a syntax error in the
// lane would fail every model with an opaque message instead of checking.
func TestLaneScript_BashSyntaxParses(t *testing.T) {
	bash := requireBash(t)
	out, err := exec.Command(bash, "-n", laneScript).CombinedOutput()
	if err != nil {
		t.Fatalf("run-tlc-lane.sh must parse as bash: %v\n%s", err, out)
	}
}

// TestLane_CleanRunPasses — the happy path: with the stub reporting the
// documented count inside the bounds and inside the prune allowance, the
// lane must exit 0 with LANE PASS.
func TestLane_CleanRunPasses(t *testing.T) {
	root := buildFakeTree(t, "MC_X\t100\t400\t1000\n", boundedCfg)
	code, out := runLane(t, root)
	if code != 0 {
		t.Fatalf("clean run must pass (exit 0), got %d:\n%s", code, out)
	}
	for _, want := range []string{"LANE PASS", "PASS (100 distinct states, within bounds)", "sha256 verified"} {
		if !strings.Contains(out, want) {
			t.Fatalf("clean run output must contain %q:\n%s", want, out)
		}
	}
}

// TestLane_NonzeroExitFails — failure mode 1: a TLC violation exit (12) must
// name the rc and its meaning, and fail the lane.
func TestLane_NonzeroExitFails(t *testing.T) {
	root := buildFakeTree(t, "MC_X\t100\t400\t1000\n", boundedCfg)
	t.Setenv("STUB_JAVA_MODE", "violation")
	code, out := runLane(t, root)
	if code != 1 {
		t.Fatalf("violation exit must fail the lane (exit 1), got %d:\n%s", code, out)
	}
	for _, want := range []string{"TLC exited rc=12", "invariant/property violation", "LANE FAILURE"} {
		if !strings.Contains(out, want) {
			t.Fatalf("violation output must contain %q:\n%s", want, out)
		}
	}
}

// TestLane_NonzeroExitAfterCleanSummaryFails — THE rc-negation regression
// pin. The lane originally captured `rc=$?` inside `if ! (…); then`, which
// is always 0 (the negated pipeline's status), so failure mode 1 was dead
// code: a TLC crash AFTER emitting the clean summary + clean line (the
// trailing-statistics crash shape, or timeout's 124) PASSED the lane. The
// stub reproduces exactly that: full clean output, exit 124.
func TestLane_NonzeroExitAfterCleanSummaryFails(t *testing.T) {
	root := buildFakeTree(t, "MC_X\t100\t400\t1000\n", boundedCfg)
	t.Setenv("STUB_EXIT", "124")
	code, out := runLane(t, root)
	if code != 1 {
		t.Fatalf("a nonzero exit after a clean summary MUST fail the lane — the rc must be captured from the pipeline, not the negated if (exit 1), got %d:\n%s", code, out)
	}
	if !strings.Contains(out, "TLC exited rc=124") {
		t.Fatalf("output must name the real rc (124, the wall-clock guard):\n%s", out)
	}
}

// TestLane_MissingCleanLineFails — failure mode 2: TLC 1.8.0 exits 0 on some
// config errors, so a run without "No error has been found." fails even at
// rc 0 (the parse-the-output rule the lane exists on).
func TestLane_MissingCleanLineFails(t *testing.T) {
	root := buildFakeTree(t, "MC_X\t100\t400\t1000\n", boundedCfg)
	t.Setenv("STUB_CLEAN", "0")
	code, out := runLane(t, root)
	if code != 1 {
		t.Fatalf("missing clean line must fail the lane at rc 0 (exit 1), got %d:\n%s", code, out)
	}
	if !strings.Contains(out, "did not report 'Model checking completed. No error has been found.'") {
		t.Fatalf("output must name the missing clean line:\n%s", out)
	}
}

// TestLane_UnparseableSummaryFails — failure mode 2's other arm: no summary
// line, no parse, no pass (the lane never trusts rc alone).
func TestLane_UnparseableSummaryFails(t *testing.T) {
	root := buildFakeTree(t, "MC_X\t100\t400\t1000\n", boundedCfg)
	t.Setenv("STUB_JAVA_MODE", "garbage")
	code, out := runLane(t, root)
	if code != 1 {
		t.Fatalf("unparseable output must fail the lane (exit 1), got %d:\n%s", code, out)
	}
	if !strings.Contains(out, "could not parse a TLC summary line") {
		t.Fatalf("output must name the unparseable summary:\n%s", out)
	}
}

// TestLane_DriftFails — the `distinct` column is exact: a run whose count
// differs from the documented count is stale docs (or a stale model) — red,
// with the update instruction in the message.
func TestLane_DriftFails(t *testing.T) {
	root := buildFakeTree(t, "MC_X\t120\t400\t1000\n", boundedCfg)
	code, out := runLane(t, root)
	if code != 1 {
		t.Fatalf("count drift must fail the lane (exit 1), got %d:\n%s", code, out)
	}
	if !strings.Contains(out, "state count drifted: run found 100 distinct states, models.tsv documents 120") {
		t.Fatalf("output must name the drift with both numbers:\n%s", out)
	}
}

// TestLane_BoundExceededFails — the hard `max_distinct` tripwire: the model
// outgrew its documented bound; the exploration is not what review approved.
func TestLane_BoundExceededFails(t *testing.T) {
	root := buildFakeTree(t, "MC_X\t100\t50\t1000\n", boundedCfg)
	code, out := runLane(t, root)
	if code != 1 {
		t.Fatalf("bound exceeded must fail the lane (exit 1), got %d:\n%s", code, out)
	}
	if !strings.Contains(out, "STATE-SPACE BOUND EXCEEDED: 100 distinct states > bound 50") {
		t.Fatalf("output must name the bound breach:\n%s", out)
	}
}

// TestLane_MassPruneFails — the `max_prunes` allowance: a CONSTRAINT that
// prunes more candidates than the allowance is MASKING the state space
// (silently incomplete exploration), the exact rot the lane exists to kill.
func TestLane_MassPruneFails(t *testing.T) {
	root := buildFakeTree(t, "MC_X\t100\t400\t1000\n", boundedCfg)
	t.Setenv("STUB_FIRES", "10")
	t.Setenv("STUB_EVALS", "5000")
	code, out := runLane(t, root)
	if code != 1 {
		t.Fatalf("mass-pruning must fail the lane (exit 1), got %d:\n%s", code, out)
	}
	if !strings.Contains(out, "silent mass-pruning: the CONSTRAINT pruned 4990 candidates > allowance 1000") {
		t.Fatalf("output must name the prune breach (5000-10=4990 > 1000):\n%s", out)
	}
}

// TestLane_NoConstraintCfgFails — an MC_*.cfg without a CONSTRAINT is an
// unbounded model: it fails even if the (stubbed) run itself is clean.
func TestLane_NoConstraintCfgFails(t *testing.T) {
	root := buildFakeTree(t, "MC_X\t100\t400\t1000\n", unboundedCfg)
	code, out := runLane(t, root)
	if code != 1 {
		t.Fatalf("unbounded cfg must fail the lane (exit 1), got %d:\n%s", code, out)
	}
	if !strings.Contains(out, "declares no CONSTRAINT") {
		t.Fatalf("output must name the missing CONSTRAINT:\n%s", out)
	}
}

// TestLane_NoCoverageLineFails — a CONSTRAINT that emits no coverage line
// cannot have its pruning audited: the lane refuses to pass a bound it
// cannot verify (broken -coverage output is not a pass).
func TestLane_NoCoverageLineFails(t *testing.T) {
	root := buildFakeTree(t, "MC_X\t100\t400\t1000\n", boundedCfg)
	t.Setenv("STUB_COVERAGE", "0")
	code, out := runLane(t, root)
	if code != 1 {
		t.Fatalf("missing coverage line must fail the lane (exit 1), got %d:\n%s", code, out)
	}
	if !strings.Contains(out, "cannot verify the prune bound") {
		t.Fatalf("output must name the unverifiable prune bound:\n%s", out)
	}
}

// TestModelsTSV_MalformedNumberDies — the bounds columns are load-bearing:
// a malformed number (`40O0`) made `[ "$x" -gt "$y" ]` error (rc 2) and the
// `if` silently SKIP the check — the lane printed PASS with the bounds
// enforcement off for that model. check_model_set must die loudly instead.
func TestModelsTSV_MalformedNumberDies(t *testing.T) {
	for name, tsv := range map[string]string{
		"max_distinct": "MC_X\t100\t4O0\t1000\n",
		"distinct":     "MC_X\t1O0\t400\t1000\n",
		"max_prunes":   "MC_X\t100\t400\t10O0\n",
		"empty":        "MC_X\t100\t\t1000\n",
	} {
		t.Run(name, func(t *testing.T) {
			root := buildFakeTree(t, tsv, boundedCfg)
			code, out := runLane(t, root)
			if code != 1 {
				t.Fatalf("malformed numeric column %q must fail the lane loudly (exit 1), got %d:\n%s", name, code, out)
			}
			if strings.Contains(out, "LANE PASS") {
				t.Fatalf("a malformed models.tsv number must never yield LANE PASS — the bounds checks were silently disabled:\n%s", out)
			}
			if !strings.Contains(out, "columns must be non-negative integers") {
				t.Fatalf("output must name the malformed column loudly:\n%s", out)
			}
		})
	}
}

// TestModelsTSV_ClosedSetDies — the model set is closed: a cfg without a
// bounds row, a row without a live cfg, and a row without a module all die
// BEFORE any check runs (a new unbounded model cannot sneak into CI).
func TestModelsTSV_ClosedSetDies(t *testing.T) {
	t.Run("cfg_without_row", func(t *testing.T) {
		root := buildFakeTree(t, "MC_X\t100\t400\t1000\n", boundedCfg)
		if err := os.WriteFile(filepath.Join(root, "Y.tla"), []byte("---- MODULE Y ----\n====\n"), 0o644); err != nil {
			t.Fatalf("write Y.tla: %v", err)
		}
		if err := os.WriteFile(filepath.Join(root, "MC_Y.cfg"), []byte(boundedCfg), 0o644); err != nil {
			t.Fatalf("write MC_Y.cfg: %v", err)
		}
		code, out := runLane(t, root)
		if code != 1 || !strings.Contains(out, "MC_Y.cfg has no models.tsv row") {
			t.Fatalf("a cfg without a bounds row must die loudly (exit 1), got %d:\n%s", code, out)
		}
	})
	t.Run("stale_row", func(t *testing.T) {
		root := buildFakeTree(t, "MC_X\t100\t400\t1000\nMC_ZOMBIE\t9\t9\t9\n", boundedCfg)
		code, out := runLane(t, root)
		if code != 1 || !strings.Contains(out, "models.tsv row 'MC_ZOMBIE' has no MC_ZOMBIE.cfg") {
			t.Fatalf("a row without a live cfg must die loudly (exit 1), got %d:\n%s", code, out)
		}
	})
	t.Run("row_without_module", func(t *testing.T) {
		root := buildFakeTree(t, "MC_X\t100\t400\t1000\n", boundedCfg)
		if err := os.WriteFile(filepath.Join(root, "MC_GHOST.cfg"), []byte(boundedCfg), 0o644); err != nil {
			t.Fatalf("write MC_GHOST.cfg: %v", err)
		}
		if err := os.Remove(filepath.Join(root, "X.tla")); err != nil {
			t.Fatalf("remove X.tla: %v", err)
		}
		code, out := runLane(t, root)
		if code != 1 || !strings.Contains(out, "models.tsv row 'MC_X' has no matching module X.tla") {
			t.Fatalf("a row without its module must die loudly (exit 1), got %d:\n%s", code, out)
		}
	})
}

// TestModelsTSV_MatchesReadmeStateCounts — the docs contract the lane
// enforces at run time, pinned statically: every live models.tsv row's
// distinct count and hard bound must appear in spec/tla/README.md (the
// state-count/bounds tables), comma-formatted or plain — and the model name
// must be documented. A model change that updates the TSV but not the README
// (or vice versa) is red in a unit test, not only on a TLC run.
func TestModelsTSV_MatchesReadmeStateCounts(t *testing.T) {
	raw, err := os.ReadFile(laneTSV)
	if err != nil {
		t.Fatalf("read models.tsv: %v", err)
	}
	readme, err := os.ReadFile(laneReadme)
	if err != nil {
		t.Fatalf("read README.md: %v", err)
	}
	rows := 0
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 {
			t.Fatalf("models.tsv row must have model + distinct + max_distinct (+ max_prunes): %q", line)
		}
		rows++
		model, distinct, maxDistinct := fields[0], fields[1], fields[2]
		if _, err := strconv.Atoi(distinct); err != nil {
			t.Fatalf("models.tsv %s distinct %q must be an integer", model, distinct)
		}
		if _, err := strconv.Atoi(maxDistinct); err != nil {
			t.Fatalf("models.tsv %s max_distinct %q must be an integer", model, maxDistinct)
		}
		if !strings.Contains(string(readme), model) {
			t.Fatalf("spec/tla/README.md must document %s (the bounds contract: TSV row ⇔ README table)", model)
		}
		for _, n := range []string{distinct, maxDistinct} {
			if !strings.Contains(string(readme), n) && !strings.Contains(string(readme), comma(n)) {
				t.Fatalf("spec/tla/README.md must document %s's count %s (plain or comma-formatted) — update the TSV row AND the README table in the same PR", model, n)
			}
		}
	}
	if rows == 0 {
		t.Fatal("models.tsv must document at least one model")
	}
}

// TestLane_EntryPointsAgree — CI, make, and the script must stay one entry
// point: the workflow and the `tla` make target both invoke
// spec/tla/run-tlc-lane.sh (so CI checks exactly what a developer checks),
// and the workflow's triggers include the spec/tla/** path filter and a
// nightly schedule — the deliverable's trigger contract, pinned.
func TestLane_EntryPointsAgree(t *testing.T) {
	workflow, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "tla-model-checking.yml"))
	if err != nil {
		t.Fatalf("read workflow: %v", err)
	}
	makefile, err := os.ReadFile(filepath.Join("..", "..", "Makefile"))
	if err != nil {
		t.Fatalf("read Makefile: %v", err)
	}
	wf, mk := string(workflow), string(makefile)
	for _, want := range []string{"spec/tla/run-tlc-lane.sh", "'spec/tla/**'", "schedule:", "workflow_dispatch:"} {
		if !strings.Contains(wf, want) {
			t.Fatalf("tla-model-checking.yml must contain %q — the lane script, the per-PR path filter, the nightly schedule, the manual trigger", want)
		}
	}
	if !strings.Contains(mk, "spec/tla/run-tlc-lane.sh") {
		t.Fatal("the Makefile `tla` target must invoke spec/tla/run-tlc-lane.sh — CI and the developer run the same script")
	}
	if !strings.Contains(mk, "tla:") {
		t.Fatal("the Makefile must have a `tla:` target")
	}
}

// TestLane_JarShaMismatchFails — the checker pin: a jar whose digest is not
// the pinned sha256 must kill the lane before any model runs. The lane has no
// network fallback, so a mismatch is never "repaired" by re-fetching a
// mutable release asset.
func TestLane_JarShaMismatchFails(t *testing.T) {
	root := buildFakeTree(t, "MC_X\t100\t400\t1000\n", boundedCfg)
	t.Setenv("TLA2TOOLS_SHA256", strings.Repeat("0", 64))
	code, out := runLane(t, root)
	if code == 0 {
		t.Fatalf("a jar failing its sha256 pin must fail the lane:\n%s", out)
	}
	for _, want := range []string{"failed its sha256 pin", "refusing to run an unpinned checker"} {
		if !strings.Contains(out, want) {
			t.Fatalf("pin-mismatch output must contain %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "--- MC_X") {
		t.Fatalf("no model may run under an unpinned checker:\n%s", out)
	}
}

// TestLane_MissingJarFails — a missing jar is a loud lane error naming the
// vendored location, not a download.
func TestLane_MissingJarFails(t *testing.T) {
	root := buildFakeTree(t, "MC_X\t100\t400\t1000\n", boundedCfg)
	if err := os.Remove(filepath.Join(root, "tla2tools.jar")); err != nil {
		t.Fatalf("remove dummy jar: %v", err)
	}
	code, out := runLane(t, root)
	if code == 0 {
		t.Fatalf("a missing jar must fail the lane:\n%s", out)
	}
	if !strings.Contains(out, "tla2tools.jar not found") || !strings.Contains(out, "never downloads it") {
		t.Fatalf("missing-jar output must name the vendored jar and say there is no download:\n%s", out)
	}
}

// TestVendoredJar_MatchesPin — the committed checker IS the pinned checker:
// the vendored jar's real sha256 equals the script's default TLA2TOOLS_SHA256,
// and the script contains no download path (the v1.8.0 GitHub release asset
// is mutable — "immutable": false — and was replaced on 2026-12-27, which is
// why the jar is vendored; see README "The checker jar").
func TestVendoredJar_MatchesPin(t *testing.T) {
	script, err := os.ReadFile(laneScript)
	if err != nil {
		t.Fatalf("read lane script: %v", err)
	}
	s := string(script)
	const key = `TLA2TOOLS_SHA256="${TLA2TOOLS_SHA256:-`
	i := strings.Index(s, key)
	if i < 0 {
		t.Fatalf("lane script must set a default TLA2TOOLS_SHA256 pin")
	}
	pin := s[i+len(key):]
	pin = pin[:strings.Index(pin, "}")]
	if len(pin) != 64 {
		t.Fatalf("default pin %q is not a sha256 hex digest", pin)
	}
	jar, err := os.ReadFile(filepath.Join("vendor", "tla2tools-v1.8.0.jar"))
	if err != nil {
		t.Fatalf("read vendored jar: %v", err)
	}
	sum := sha256.Sum256(jar)
	if got := hex.EncodeToString(sum[:]); got != pin {
		t.Fatalf("vendored jar sha256 %s != script pin %s — re-vendor and re-pin in the same PR", got, pin)
	}
	if !strings.Contains(s, `vendor/tla2tools-${TLA2TOOLS_VERSION}.jar`) {
		t.Fatal("the lane's default jar path must be the vendored spec/tla/vendor/tla2tools-<version>.jar")
	}
	for _, banned := range []string{"curl ", "wget ", "releases/download"} {
		if strings.Contains(s, banned) {
			t.Fatalf("lane script must not download the checker (found %q): the release asset is mutable", banned)
		}
	}
	if _, err := os.Stat(filepath.Join("vendor", "LICENSE-tla2tools")); err != nil {
		t.Fatalf("the vendored jar must ship with its MIT license: %v", err)
	}
}
