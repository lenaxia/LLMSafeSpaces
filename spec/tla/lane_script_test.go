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
//
// A run whose -config is a NEG_*.cfg (an expected-violation config) plays
// STUB_NEG_MODE instead: violate (default: report STUB_NEG_PROPERTY, exit
// 12), pass (a clean run: the counterexample regression is lost), other
// (violate a different property), configerr (rc 151, no violation line).
// The module argument is recorded in $TLA_OUT_DIR/modules.log so the
// models.tsv module column can be pinned, and the -workers argument in
// $TLA_OUT_DIR/workers.log ("<cfg> <workers>").
const stubJava = `#!/usr/bin/env bash
cfg=""; workers=""; prev=""
for a in "$@"; do
  [ "$prev" = "-config" ] && cfg="$a"
  [ "$prev" = "-workers" ] && workers="$a"
  prev="$a"
done
echo "${cfg} ${@: -1}" >> "${TLA_OUT_DIR}/modules.log"
echo "${cfg} ${workers}" >> "${TLA_OUT_DIR}/workers.log"
case "$cfg" in
  NEG_*)
    case "${STUB_NEG_MODE:-violate}" in
      violate)
        echo "Error: Invariant ${STUB_NEG_PROPERTY:-Pinned} is violated."
        echo "Error: The behavior up to this point is:"
        exit 12 ;;
      other)
        echo "Error: Temporal property SomethingElse was violated."
        exit 13 ;;
      configerr)
        echo "Error: config parse error"
        exit 151 ;;
      pass)
        echo "100 states generated, 100 distinct states found, 0 states left on queue."
        echo "Model checking completed. No error has been found."
        exit 0 ;;
    esac ;;
esac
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

// stubTimeout — the fake coreutils `timeout`: records the budget the lane
// passed ("<budget> <cfg>", in $TLA_OUT_DIR/budgets.log) and runs the
// command unguarded, so the per-config budget map can be pinned without
// waiting out a real wall clock.
const stubTimeout = `#!/usr/bin/env bash
budget="$1"; shift
cfg=""; prev=""
for a in "$@"; do [ "$prev" = "-config" ] && cfg="$a"; prev="$a"; done
echo "${budget} ${cfg}" >> "${TLA_OUT_DIR}/budgets.log"
exec "$@"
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
	if err := os.WriteFile(filepath.Join(bin, "timeout"), []byte(stubTimeout), 0o755); err != nil {
		t.Fatalf("write stub timeout: %v", err)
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
	filters, err := os.ReadFile(filepath.Join("..", "..", ".github", "ci-filters.txt"))
	if err != nil {
		t.Fatalf("read ci-filters.txt: %v", err)
	}
	wf, mk := string(workflow), string(makefile)
	for _, want := range []string{"spec/tla/run-tlc-lane.sh", "sed -n 's/^tla=//p'", "schedule:", "workflow_dispatch:"} {
		if !strings.Contains(wf, want) {
			t.Fatalf("tla-model-checking.yml must contain %q — the lane script, the per-PR `tla` path gate, the nightly schedule, the manual trigger", want)
		}
	}
	// The per-PR path filter lives in .github/ci-filters.txt (a job-level
	// gate, so the required aggregator still reports on every PR).
	if !strings.Contains(string(filters), "\ntla spec/tla/**\n") {
		t.Fatal("ci-filters.txt must define `tla spec/tla/**` — the per-PR path filter of the TLA lane")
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

// ── module column + counterexample regressions (NEG_*.cfg, negatives.tsv) ──

const negCfg = "CONSTRAINT\nStateConstraint\nINVARIANT\nTypeOK\nPinned\n"

// addNegative writes NEG_<name>.cfg and the negatives.tsv table into the tree.
func addNegative(t *testing.T, root, name, cfg, table string) {
	t.Helper()
	if name != "" {
		if err := os.WriteFile(filepath.Join(root, "NEG_"+name+".cfg"), []byte(cfg), 0o644); err != nil {
			t.Fatalf("write NEG cfg: %v", err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "negatives.tsv"), []byte(table), 0o644); err != nil {
		t.Fatalf("write negatives.tsv: %v", err)
	}
}

// TestLane_ModuleColumnSelectsModule — several configs may check ONE module
// (ImageBuildLifecycle: Poll/Push × safety/liveness): the optional 5th
// models.tsv column names it, TLC is run against it, and a row naming a
// module that does not exist dies before any check runs.
func TestLane_ModuleColumnSelectsModule(t *testing.T) {
	root := buildFakeTree(t, "MC_X\t100\t400\t1000\tShared\n", boundedCfg)
	if err := os.WriteFile(filepath.Join(root, "Shared.tla"), []byte("---- MODULE Shared ----\n====\n"), 0o644); err != nil {
		t.Fatalf("write Shared.tla: %v", err)
	}
	code, out := runLane(t, root)
	if code != 0 {
		t.Fatalf("a row with a module column must run and pass (exit 0), got %d:\n%s", code, out)
	}
	mods, err := os.ReadFile(filepath.Join(root, "out", "modules.log"))
	if err != nil || !strings.Contains(string(mods), "MC_X.cfg Shared") {
		t.Fatalf("TLC must be run with -config MC_X.cfg against module Shared, got %q (%v)", mods, err)
	}

	t.Run("missing_module_dies", func(t *testing.T) {
		root := buildFakeTree(t, "MC_X\t100\t400\t1000\tNoSuch\n", boundedCfg)
		code, out := runLane(t, root)
		if code != 1 || !strings.Contains(out, "has no matching module NoSuch.tla") {
			t.Fatalf("a module column naming no module must die loudly (exit 1), got %d:\n%s", code, out)
		}
	})
	t.Run("extra_column_dies", func(t *testing.T) {
		root := buildFakeTree(t, "MC_X\t100\t400\t1000\tX\tjunk\n", boundedCfg)
		code, out := runLane(t, root)
		if code != 1 || !strings.Contains(out, "too many columns") {
			t.Fatalf("a row with a 6th column must die loudly (exit 1), got %d:\n%s", code, out)
		}
	})
}

// TestLane_NegativeViolatingPinnedPropertyPasses — the counterexample
// regression's happy path: the NEG config fails, with exactly the pinned
// property, so the lane passes.
func TestLane_NegativeViolatingPinnedPropertyPasses(t *testing.T) {
	root := buildFakeTree(t, "MC_X\t100\t400\t1000\n", boundedCfg)
	addNegative(t, root, "Gate", negCfg, "NEG_Gate\tX\tPinned\n")
	code, out := runLane(t, root)
	if code != 0 {
		t.Fatalf("a NEG config violating its pinned property must pass the lane (exit 0), got %d:\n%s", code, out)
	}
	for _, want := range []string{"1 counterexample regression(s)", "PASS (expected violation of Pinned)", "LANE PASS"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output must contain %q:\n%s", want, out)
		}
	}
}

// TestLane_NegativeFailureModes — failure mode 7: a NEG config that passes
// (the removed defense is no longer load-bearing), that fails on ANOTHER
// property, or that errors out (rc 151, no violation) reddens the lane.
func TestLane_NegativeFailureModes(t *testing.T) {
	for mode, want := range map[string]string{
		"pass":      "COUNTEREXAMPLE REGRESSION LOST: NEG_Gate no longer violates Pinned",
		"other":     "wrong violation: NEG_Gate must fail with exactly Pinned",
		"configerr": "TLC exited rc=151",
	} {
		t.Run(mode, func(t *testing.T) {
			root := buildFakeTree(t, "MC_X\t100\t400\t1000\n", boundedCfg)
			addNegative(t, root, "Gate", negCfg, "NEG_Gate\tX\tPinned\n")
			t.Setenv("STUB_NEG_MODE", mode)
			code, out := runLane(t, root)
			if code != 1 {
				t.Fatalf("NEG mode %q must fail the lane (exit 1), got %d:\n%s", mode, code, out)
			}
			if !strings.Contains(out, want) || strings.Contains(out, "LANE PASS") {
				t.Fatalf("NEG mode %q output must contain %q and no LANE PASS:\n%s", mode, want, out)
			}
		})
	}
	t.Run("pinned_name_is_exact", func(t *testing.T) {
		// "Pinned" must not match a violation of "PinnedToo" (substring).
		root := buildFakeTree(t, "MC_X\t100\t400\t1000\n", boundedCfg)
		addNegative(t, root, "Gate", negCfg, "NEG_Gate\tX\tPinned\n")
		t.Setenv("STUB_NEG_PROPERTY", "XPinned")
		code, out := runLane(t, root)
		if code != 1 || !strings.Contains(out, "wrong violation") {
			t.Fatalf("a violation of another property whose name contains the pinned one must fail (exit 1), got %d:\n%s", code, out)
		}
	})
}

// TestNegativesTSV_ClosedSetDies — the expected-violation set is closed like
// models.tsv: an unpinned NEG cfg, a stale row, a row whose cfg does not
// check the pinned property, an unbounded NEG cfg, and a malformed row all
// die before any check runs.
func TestNegativesTSV_ClosedSetDies(t *testing.T) {
	cases := map[string]struct {
		name, cfg, table, want string
	}{
		"cfg_without_row":     {"Gate", negCfg, "# empty\n", "NEG_Gate.cfg has no negatives.tsv row"},
		"stale_row":           {"", "", "NEG_Gone\tX\tPinned\n", "negatives.tsv row 'NEG_Gone' has no NEG_Gone.cfg"},
		"property_not_listed": {"Gate", "CONSTRAINT\nStateConstraint\nINVARIANT\nTypeOK\n", "NEG_Gate\tX\tPinned\n", "pins Pinned, but NEG_Gate.cfg does not check it"},
		"unbounded":           {"Gate", "INVARIANT\nTypeOK\nPinned\n", "NEG_Gate\tX\tPinned\n", "NEG_Gate.cfg declares no CONSTRAINT"},
		"missing_module":      {"Gate", negCfg, "NEG_Gate\tNoSuch\tPinned\n", "has no module NoSuch.tla"},
		"two_columns":         {"Gate", negCfg, "NEG_Gate\tX\n", "expected exactly 3 columns"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			root := buildFakeTree(t, "MC_X\t100\t400\t1000\n", boundedCfg)
			addNegative(t, root, c.name, c.cfg, c.table)
			code, out := runLane(t, root)
			if code != 1 || !strings.Contains(out, c.want) {
				t.Fatalf("%s must die loudly with %q (exit 1), got %d:\n%s", name, c.want, code, out)
			}
		})
	}
}

// TestNegativesTSV_RealTablePinsDocumentedProperties — static pin on the
// committed table: every row's cfg exists and checks its pinned property,
// and README.md documents each NEG config next to the property it pins.
func TestNegativesTSV_RealTablePinsDocumentedProperties(t *testing.T) {
	raw, err := os.ReadFile("negatives.tsv")
	if err != nil {
		t.Fatalf("read negatives.tsv: %v", err)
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
		f := strings.Fields(line)
		if len(f) != 3 {
			t.Fatalf("negatives.tsv row must be config module property: %q", line)
		}
		rows++
		cfg, err := os.ReadFile(f[0] + ".cfg")
		if err != nil {
			t.Fatalf("negatives.tsv row %s: %v", f[0], err)
		}
		listed := false
		for _, l := range strings.Split(string(cfg), "\n") {
			if strings.TrimSpace(l) == f[2] {
				listed = true
			}
		}
		if !listed {
			t.Fatalf("%s.cfg must check the property it pins (%s)", f[0], f[2])
		}
		if !strings.Contains(string(readme), "`"+f[0]+"` | `"+f[2]+"`") {
			t.Fatalf("README.md must document %s next to its pinned property %s (table row \"`%s` | `%s`\")", f[0], f[2], f[0], f[2])
		}
	}
	if rows == 0 {
		t.Fatal("negatives.tsv must pin at least one counterexample regression")
	}
}

// TestNegativesTSV_EveryModelHasANegative — every module the lane proves
// (models.tsv, the optional module column or the MC_<Model> convention)
// has at least one counterexample regression in negatives.tsv: a proof with
// no removed-defense config beside it could pass vacuously (a guard nothing
// exercises) and the lane would never notice.
func TestNegativesTSV_EveryModelHasANegative(t *testing.T) {
	rowsOf := func(name string) [][]string {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		var rows [][]string
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			rows = append(rows, strings.Fields(line))
		}
		return rows
	}
	negated := map[string]bool{}
	for _, f := range rowsOf("negatives.tsv") {
		if len(f) == 3 {
			negated[f[1]] = true
		}
	}
	models := rowsOf(laneTSV)
	if len(models) == 0 {
		t.Fatal("models.tsv must list at least one model")
	}
	for _, f := range models {
		module := strings.TrimPrefix(f[0], "MC_")
		if len(f) >= 5 {
			module = f[4]
		}
		if !negated[module] {
			t.Errorf("module %s (models.tsv row %s) has no negatives.tsv row — add a NEG_*.cfg that removes one of its defenses and pins the property it must violate", module, f[0])
		}
	}
}

// TestImageBuildLifecycle_ProofsAssumeAFaultyProvider — design §7.1 / S0's
// criterion: every lane config of ImageBuildLifecycle (the proofs, not the
// counterexamples) runs with FaultyProvider = TRUE, the core's defenses on,
// and checks every §7.2 property between its safety and liveness runs.
func TestImageBuildLifecycle_ProofsAssumeAFaultyProvider(t *testing.T) {
	safety := []string{"NoWorkspaceOnUnsucceeded", "PublishedIsMultiArch", "PublishAtMostOnce",
		"PublishOnlyOnSuccess", "CancelledNeverPublishes", "StrictOneRun", "TerminalAbsorbing"}
	liveness := []string{"EveryBuildTerminates", "BackendRunsEnd"}
	for cfgName, props := range map[string][]string{
		"MC_ImageBuildLifecycle_Poll":     safety,
		"MC_ImageBuildLifecycle_Push":     safety,
		"MC_ImageBuildLifecycleLive_Poll": append(append([]string{}, safety...), liveness...),
		"MC_ImageBuildLifecycleLive_Push": append(append([]string{}, safety...), liveness...),
	} {
		raw, err := os.ReadFile(cfgName + ".cfg")
		if err != nil {
			t.Fatalf("read %s.cfg: %v", cfgName, err)
		}
		lines := map[string]bool{}
		for _, l := range strings.Split(string(raw), "\n") {
			lines[strings.Join(strings.Fields(l), " ")] = true
		}
		for _, want := range []string{"FaultyProvider = TRUE", "VerifyGate = TRUE", "Guarded = TRUE", "Deadline = TRUE"} {
			if !lines[want] {
				t.Fatalf("%s.cfg must set %q — the proofs must not assume an honest provider or a missing defense", cfgName, want)
			}
		}
		for _, p := range props {
			if !lines[p] {
				t.Fatalf("%s.cfg must check %s (design §7.2)", cfgName, p)
			}
		}
	}
}

// ── per-config wall-clock budgets (timeouts.tsv) + TLC workers ──

const laneTimeouts = "timeouts.tsv"

// readLog returns $TLA_OUT_DIR/<name> of a fake-tree run as lines.
func readLog(t *testing.T, root, name string) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root, "out", name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return strings.Split(strings.TrimSpace(string(raw)), "\n")
}

// TestLane_PerConfigBudget — a config with a timeouts.tsv row runs under
// that row's budget; every other config runs under the default (600 s, or
// TLA_MODEL_TIMEOUT_SECS). NEG configs take a row the same way.
func TestLane_PerConfigBudget(t *testing.T) {
	setup := func(t *testing.T, timeouts string) string {
		root := buildFakeTree(t, "MC_X\t100\t400\t1000\nMC_Y\t100\t400\t1000\tX\n", boundedCfg)
		if err := os.WriteFile(filepath.Join(root, "MC_Y.cfg"), []byte(boundedCfg), 0o644); err != nil {
			t.Fatalf("write MC_Y.cfg: %v", err)
		}
		addNegative(t, root, "Gate", negCfg, "NEG_Gate\tX\tPinned\n")
		if timeouts != "" {
			if err := os.WriteFile(filepath.Join(root, laneTimeouts), []byte(timeouts), 0o644); err != nil {
				t.Fatalf("write timeouts.tsv: %v", err)
			}
		}
		return root
	}
	t.Run("row_overrides_default", func(t *testing.T) {
		root := setup(t, "# config timeout_secs\nMC_X\t1800\nNEG_Gate\t45\n")
		code, out := runLane(t, root)
		if code != 0 {
			t.Fatalf("a lane with a budget map must pass (exit 0), got %d:\n%s", code, out)
		}
		got := strings.Join(readLog(t, root, "budgets.log"), "|")
		if got != "1800 MC_X.cfg|600 MC_Y.cfg|45 NEG_Gate.cfg" {
			t.Fatalf("budgets: MC_X its row (1800), MC_Y the default (600), NEG_Gate its row (45); got %q", got)
		}
		for _, want := range []string{"budget 1800 s", "budget 600 s", "2 per-config budget(s) in timeouts.tsv (default 600 s)"} {
			if !strings.Contains(out, want) {
				t.Fatalf("output must contain %q:\n%s", want, out)
			}
		}
	})
	t.Run("env_sets_default_only", func(t *testing.T) {
		root := setup(t, "MC_X\t1800\n")
		t.Setenv("TLA_MODEL_TIMEOUT_SECS", "90")
		if code, out := runLane(t, root); code != 0 {
			t.Fatalf("exit %d:\n%s", code, out)
		}
		got := strings.Join(readLog(t, root, "budgets.log"), "|")
		if got != "1800 MC_X.cfg|90 MC_Y.cfg|90 NEG_Gate.cfg" {
			t.Fatalf("TLA_MODEL_TIMEOUT_SECS sets the default; a row still wins; got %q", got)
		}
	})
	t.Run("no_table_all_default", func(t *testing.T) {
		root := setup(t, "")
		if code, out := runLane(t, root); code != 0 {
			t.Fatalf("exit %d:\n%s", code, out)
		}
		got := strings.Join(readLog(t, root, "budgets.log"), "|")
		if got != "600 MC_X.cfg|600 MC_Y.cfg|600 NEG_Gate.cfg" {
			t.Fatalf("without timeouts.tsv every config runs at the 600 s default; got %q", got)
		}
	})
}

// TestLane_BudgetExceededNamesTheBudget — rc 124 (the guard fired) fails the
// model and names the budget it ran past and where to raise it.
func TestLane_BudgetExceededNamesTheBudget(t *testing.T) {
	root := buildFakeTree(t, "MC_X\t100\t400\t1000\n", boundedCfg)
	if err := os.WriteFile(filepath.Join(root, laneTimeouts), []byte("MC_X\t1800\n"), 0o644); err != nil {
		t.Fatalf("write timeouts.tsv: %v", err)
	}
	t.Setenv("STUB_EXIT", "124")
	t.Setenv("STUB_CLEAN", "0")
	code, out := runLane(t, root)
	if code != 1 {
		t.Fatalf("a run past its budget must fail the lane (exit 1), got %d:\n%s", code, out)
	}
	if !strings.Contains(out, "WALL-CLOCK BUDGET EXCEEDED: MC_X ran past its 1800 s budget") {
		t.Fatalf("output must name the exceeded budget:\n%s", out)
	}
}

// TestTimeoutsTSV_MalformedDies — the budget map is validated before any
// model runs: a malformed or zero budget, a stale row, a non-config name, a
// wrong column count, a duplicate row, and a malformed default all die.
func TestTimeoutsTSV_MalformedDies(t *testing.T) {
	cases := map[string]struct{ table, env, want string }{
		"non_integer":   {"MC_X\t18O0\n", "", "timeout_secs must be a positive integer, got '18O0'"},
		"zero":          {"MC_X\t0\n", "", "timeout_secs must be a positive integer, got '0'"},
		"stale_row":     {"MC_GONE\t1800\n", "", "timeouts.tsv row 'MC_GONE' has no MC_GONE.cfg"},
		"not_a_config":  {"X\t1800\n", "", "budgets apply to MC_*.cfg / NEG_*.cfg configs"},
		"one_column":    {"MC_X\n", "", "expected exactly 2 columns"},
		"three_columns": {"MC_X\t1800\tjunk\n", "", "expected exactly 2 columns"},
		"duplicate":     {"MC_X\t1800\nMC_X\t900\n", "", "duplicate rows for 'MC_X'"},
		"bad_default":   {"", "6OO", "TLA_MODEL_TIMEOUT_SECS must be a positive integer"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			root := buildFakeTree(t, "MC_X\t100\t400\t1000\n", boundedCfg)
			if c.table != "" {
				if err := os.WriteFile(filepath.Join(root, laneTimeouts), []byte(c.table), 0o644); err != nil {
					t.Fatalf("write timeouts.tsv: %v", err)
				}
			}
			if c.env != "" {
				t.Setenv("TLA_MODEL_TIMEOUT_SECS", c.env)
			}
			code, out := runLane(t, root)
			if code != 1 || !strings.Contains(out, c.want) || strings.Contains(out, "--- MC_X") {
				t.Fatalf("%s must die loudly with %q before any model runs (exit 1), got %d:\n%s", name, c.want, code, out)
			}
		})
	}
}

// TestLane_WorkersMCAutoNEGOne — MC_*.cfg proofs run with TLA_WORKERS
// (default auto); NEG_*.cfg counterexamples always run with 1 worker (TLC
// stops at the first violation found, and with N workers which one is first
// is a race — the "exactly the pinned property" check must not flip).
func TestLane_WorkersMCAutoNEGOne(t *testing.T) {
	for env, want := range map[string]string{"": "auto", "4": "4"} {
		t.Run("TLA_WORKERS="+env, func(t *testing.T) {
			root := buildFakeTree(t, "MC_X\t100\t400\t1000\n", boundedCfg)
			addNegative(t, root, "Gate", negCfg, "NEG_Gate\tX\tPinned\n")
			if env != "" {
				t.Setenv("TLA_WORKERS", env)
			}
			if code, out := runLane(t, root); code != 0 {
				t.Fatalf("exit %d:\n%s", code, out)
			}
			got := strings.Join(readLog(t, root, "workers.log"), "|")
			if got != "MC_X.cfg "+want+"|NEG_Gate.cfg 1" {
				t.Fatalf("MC_X must run with -workers %s and NEG_Gate with -workers 1; got %q", want, got)
			}
		})
	}
	t.Run("malformed_dies", func(t *testing.T) {
		root := buildFakeTree(t, "MC_X\t100\t400\t1000\n", boundedCfg)
		t.Setenv("TLA_WORKERS", "many")
		code, out := runLane(t, root)
		if code != 1 || !strings.Contains(out, "TLA_WORKERS must be 'auto' or a positive integer") {
			t.Fatalf("a malformed TLA_WORKERS must die loudly (exit 1), got %d:\n%s", code, out)
		}
	})
}

// TestTimeoutsTSV_JobTimeoutCoversLargestBudget — static pin on the committed
// budgets: every row names a live config, SprintBoard carries its 1800 s
// budget, README documents every row, and the CI job's timeout-minutes covers
// the largest budget plus a default budget's worth of the rest of the lane (a
// config allowed to run for its whole budget must never be killed by the job
// timeout instead, which would drop the lane's loud per-model failure).
func TestTimeoutsTSV_JobTimeoutCoversLargestBudget(t *testing.T) {
	raw, err := os.ReadFile(laneTimeouts)
	if err != nil {
		t.Fatalf("read timeouts.tsv: %v", err)
	}
	readme, err := os.ReadFile(laneReadme)
	if err != nil {
		t.Fatalf("read README.md: %v", err)
	}
	const defaultBudget = 600
	largest := defaultBudget
	budgets := map[string]int{}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 2 {
			t.Fatalf("timeouts.tsv row must be config timeout_secs: %q", line)
		}
		secs, err := strconv.Atoi(f[1])
		if err != nil || secs <= 0 {
			t.Fatalf("timeouts.tsv %s budget %q must be a positive integer", f[0], f[1])
		}
		if _, err := os.Stat(f[0] + ".cfg"); err != nil {
			t.Fatalf("timeouts.tsv row %s: %v", f[0], err)
		}
		if !strings.Contains(string(readme), "`"+f[0]+"` | "+f[1]+" s") {
			t.Fatalf("README.md must document %s's budget (table row \"`%s` | %s s\")", f[0], f[0], f[1])
		}
		budgets[f[0]] = secs
		largest = max(largest, secs)
	}
	if budgets["MC_SprintBoard"] != 1800 {
		t.Fatalf("MC_SprintBoard must run under an 1800 s budget, got %d", budgets["MC_SprintBoard"])
	}

	script, err := os.ReadFile(laneScript)
	if err != nil {
		t.Fatalf("read lane script: %v", err)
	}
	if !strings.Contains(string(script), `MODEL_TIMEOUT_SECS="${TLA_MODEL_TIMEOUT_SECS:-600}"`) {
		t.Fatal("the lane's default per-config budget must stay 600 s")
	}

	workflow, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "tla-model-checking.yml"))
	if err != nil {
		t.Fatalf("read workflow: %v", err)
	}
	minutes := -1
	for _, l := range strings.Split(string(workflow), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "timeout-minutes:"); ok {
			if minutes, err = strconv.Atoi(strings.TrimSpace(v)); err != nil {
				t.Fatalf("timeout-minutes %q: %v", v, err)
			}
		}
	}
	if minutes < 0 {
		t.Fatal("tla-model-checking.yml must set the job's timeout-minutes")
	}
	if minutes*60 < largest+defaultBudget {
		t.Fatalf("job timeout-minutes %d (%d s) must cover the largest per-config budget (%d s) plus the rest of the lane (%d s)", minutes, minutes*60, largest, defaultBudget)
	}
}

// duplicateFirstColumns returns every first-column name (model or NEG
// config) that appears on more than one data row of a ledger TSV.
func duplicateFirstColumns(raw string) []string {
	seen := map[string]int{}
	var dups []string
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name := strings.Fields(line)[0]
		seen[name]++
		if seen[name] == 2 {
			dups = append(dups, name)
		}
	}
	return dups
}

// TestLedgerTSVs_OneRowPerName — models.tsv, negatives.tsv and (#2737)
// timeouts.tsv carry at most one row per model / NEG config, keyed on the
// first column (models.tsv's optional fifth column is the module; budgets
// live in timeouts.tsv, not in a models.tsv column). The lane runs a model once per row, so a
// merge that leaves a stale row beside the current one (the #2714 merge of
// main left MC_SessionIndexReconcile at both 369044 and 357732) makes one
// of the two runs fail the drift check on every lane run.
func TestLedgerTSVs_OneRowPerName(t *testing.T) {
	t.Run("the detector catches the stale-duplicate merge shape", func(t *testing.T) {
		corrupt := "# model distinct max_distinct max_prunes\n" +
			"MC_SessionIndexReconcile    357732    480000        100\n" +
			"MC_HarnessOffer             241       320           100\n" +
			"MC_SessionIndexReconcile    369044    480000        100\n"
		if got := duplicateFirstColumns(corrupt); len(got) != 1 || got[0] != "MC_SessionIndexReconcile" {
			t.Fatalf("duplicateFirstColumns must report MC_SessionIndexReconcile once, got %v", got)
		}
	})
	for _, name := range []string{laneTSV, "negatives.tsv", laneTimeouts} {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if dups := duplicateFirstColumns(string(raw)); len(dups) > 0 {
			t.Errorf("%s has more than one row for %v: one row per name (a merge left a stale duplicate?)", name, dups)
		}
	}
}
