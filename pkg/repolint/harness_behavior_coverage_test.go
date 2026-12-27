// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package repolint

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// harness_behavior_coverage_test.go — the G4 gate's own pins (#2480):
// every detection arm demonstrated born-red against a fixture tree, per
// docs/testing/bug-to-pin-procedure.md. The arms are the gate's failure
// classes; a gate that has never been red pins nothing.

// coverageFixture builds a minimal repo carrying: a contract that
// enumerates B0 (the bold statement) + B1 + B2 (the headings), a
// manifest with one pin per behavior, a Makefile battery whose leg
// runs the B1 pin's package with a selector, and a ci.yml carrying the
// frontend lanes.
func coverageFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write := func(rel, body string) {
		path := filepath.Join(dir, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(body), 0o644))
	}

	write("docs/harness-behavior-contract.md", `# The harness-behavior contract

### 0.2 The meta-rule (behavior 0)

> **B0 — Never silence.** every death is observable.

### B1 — Send/settle totality

**Statement.** every Send settles or fails typed.

### B2 — Typed-failure fidelity

**Statement.** every failure is diagnosable.
`)

	write("docs/harness-behavior-pins.json", func() string {
		m := behaviorPinsManifest{
			Contract: "docs/harness-behavior-contract.md",
			Behaviors: []behaviorRow{
				{ID: "B0", Meta: true, Note: "the meta-rule — restated by every suite"},
				{ID: "B1", Pins: []behaviorPin{
					{Path: "pkg/agent/provider429_test.go", Lane: "battery-tier1", Selector: "TestProvider429"},
				}},
				{ID: "B2", Pins: []behaviorPin{
					{Path: "frontend/src/api/messages.test.ts", Lane: "vitest"},
				}},
			},
		}
		raw, err := json.MarshalIndent(m, "", "  ")
		require.NoError(t, err)
		return string(raw)
	}())

	write("Makefile", `GOTEST := go test

harness-behavior-tier1:
	@echo "== tier 1 =="
	$(GOTEST) -count=1 ./pkg/agent/ -run 'TestProvider429$$|TestSend'
`)

	write(".github/workflows/ci.yml", `jobs:
  frontend-test:
    steps:
      - name: Frontend unit tests
        run: npx vitest run
      - name: Frontend e2e
        run: npx playwright test
`)

	write("pkg/agent/provider429_test.go", `package agent_test

import "testing"

func TestProvider429(t *testing.T) {}
`)

	write("frontend/src/api/messages.test.ts", `import { test, expect } from "vitest";
test("keeps a zero-part assistant turn", () => {});
`)

	write("frontend/tests/e2e/live-render.spec.ts", `import { test, expect } from "@playwright/test";
test("tokens render live", async () => {});
`)
	return dir
}

func TestHarnessBehaviorCoverage_CleanTree(t *testing.T) {
	dir := coverageFixture(t)
	rep, err := HarnessBehaviorCoverageCheck(dir)
	require.NoError(t, err)
	assert.True(t, rep.OK(), "clean fixture passes: %s", rep)
	assert.Equal(t, 3, rep.BehaviorsChecked, "B0 (meta) + B1 + B2")
	assert.Equal(t, 2, rep.PinsChecked, "one pin per non-meta behavior")
	assert.Equal(t, []string{"B0", "B1", "B2"}, rep.EnumBehaviors, "the enumeration parses headings AND the bold statement")
	assert.Contains(t, rep.String(), "#2480", "the report cites the originating issue")
}

func TestHarnessBehaviorCoverage_MissingRowReddens(t *testing.T) {
	dir := coverageFixture(t)
	// THE missing-pins arm (#2480 G4): the contract enumerates a new
	// behavior, the manifest never gains the row — the exact shape the
	// #2469 render class lived in.
	manifestPath := filepath.Join(dir, "docs/harness-behavior-pins.json")
	var m behaviorPinsManifest
	raw, err := os.ReadFile(manifestPath)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &m))
	m.Behaviors = append(m.Behaviors, behaviorRow{ID: "B9", Pins: []behaviorPin{
		{Path: "cmd/x/pin_test.go", Lane: "battery-tier1", Selector: "TestX"},
	}})
	// Drop B9's pin file AND its battery leg: the row is the only
	// honest declaration, and here even the row is absent for B3.
	out, err := json.MarshalIndent(m, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(manifestPath, out, 0o644))

	// Add an enumerated behavior with NO row at all.
	contractPath := filepath.Join(dir, "docs/harness-behavior-contract.md")
	contract, err := os.ReadFile(contractPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(contractPath, append(contract, []byte("\n### B3 — Status truth\n\n**Statement.** status truth holds.\n")...), 0o644))

	rep, err := HarnessBehaviorCoverageCheck(dir)
	require.NoError(t, err)
	assert.False(t, rep.OK(), "an enumerated behavior without a manifest row must redden")
	joined := strings.Join(rep.Violations, "\n")
	assert.Contains(t, joined, "behavior B3", "the violation names the uncovered behavior")
	assert.Contains(t, joined, "MISSING from", "the violation names the manifest")
}

func TestHarnessBehaviorCoverage_MissingPinFileReddens(t *testing.T) {
	dir := coverageFixture(t)
	require.NoError(t, os.Remove(filepath.Join(dir, "pkg/agent/provider429_test.go")))
	rep, err := HarnessBehaviorCoverageCheck(dir)
	require.NoError(t, err)
	assert.False(t, rep.OK())
	joined := strings.Join(rep.Violations, "\n")
	assert.Contains(t, joined, "pkg/agent/provider429_test.go does not exist", "the violation names the vanished pin")
	assert.Contains(t, joined, "behavior B1", "the violation names the behavior")
}

func TestHarnessBehaviorCoverage_HalfDeadSelectorReddens(t *testing.T) {
	dir := coverageFixture(t)
	// The r0 review's half-dead-leg class: the battery leg's -run
	// selector no longer names any test the pin file declares (the leg
	// stays green on its other alternatives while the pin runs nowhere).
	makefile := filepath.Join(dir, "Makefile")
	body, err := os.ReadFile(makefile)
	require.NoError(t, err)
	str := strings.ReplaceAll(string(body), "TestProvider429$$|TestSend", "TestSendOnly")
	require.NoError(t, os.WriteFile(makefile, []byte(str), 0o644))

	rep, err := HarnessBehaviorCoverageCheck(dir)
	require.NoError(t, err)
	assert.False(t, rep.OK(), "a battery leg that names none of the pin's tests must redden")
	joined := strings.Join(rep.Violations, "\n")
	assert.Contains(t, joined, "selection names none of the pin's test funcs", "the violation names the half-dead selection")
	assert.Contains(t, joined, "pkg/agent", "the violation names the pin's package")
}

func TestHarnessBehaviorCoverage_SelectorDisagreementReddens(t *testing.T) {
	dir := coverageFixture(t)
	// The manifest's selector must agree with the line's regex: a
	// silently-broadened/narrowed leg is a conscious manifest change.
	manifestPath := filepath.Join(dir, "docs/harness-behavior-pins.json")
	var m behaviorPinsManifest
	raw, err := os.ReadFile(manifestPath)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &m))
	m.Behaviors[1].Pins[0].Selector = "TestNoLongerDeclared"
	out, err := json.MarshalIndent(m, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(manifestPath, out, 0o644))

	rep, err := HarnessBehaviorCoverageCheck(dir)
	require.NoError(t, err)
	assert.False(t, rep.OK(), "a manifest selector the leg's regex no longer carries must redden")
}

func TestHarnessBehaviorCoverage_MakeDollarEscaping(t *testing.T) {
	dir := coverageFixture(t)
	// `$$` in a Make recipe is a literal `$` (the end-anchor): the gate
	// unescapes before matching, so TestProvider429$$ matches only the
	// exact name — rename the pin's func and the gate reddens.
	pinPath := filepath.Join(dir, "pkg/agent/provider429_test.go")
	body, err := os.ReadFile(pinPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(pinPath, []byte(strings.ReplaceAll(string(body), "func TestProvider429(", "func TestProvider429_Renamed(")), 0o644))

	rep, err := HarnessBehaviorCoverageCheck(dir)
	require.NoError(t, err)
	assert.False(t, rep.OK(), "the $$ end-anchor must be honored: the renamed test no longer matches TestProvider429$$")
}

func TestHarnessBehaviorCoverage_StaleRowReddens(t *testing.T) {
	dir := coverageFixture(t)
	manifestPath := filepath.Join(dir, "docs/harness-behavior-pins.json")
	var m behaviorPinsManifest
	raw, err := os.ReadFile(manifestPath)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &m))
	m.Behaviors[1].ID = "B77"
	out, err := json.MarshalIndent(m, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(manifestPath, out, 0o644))

	rep, err := HarnessBehaviorCoverageCheck(dir)
	require.NoError(t, err)
	assert.False(t, rep.OK(), "a manifest row the contract no longer enumerates must redden")
	joined := strings.Join(rep.Violations, "\n")
	assert.Contains(t, joined, "behavior B77 is NOT enumerated", "the violation names the stale row")
}

func TestHarnessBehaviorCoverage_MetaRowNeedsItsReason(t *testing.T) {
	dir := coverageFixture(t)
	manifestPath := filepath.Join(dir, "docs/harness-behavior-pins.json")
	var m behaviorPinsManifest
	raw, err := os.ReadFile(manifestPath)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &m))
	m.Behaviors[0].Note = ""
	out, err := json.MarshalIndent(m, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(manifestPath, out, 0o644))

	rep, err := HarnessBehaviorCoverageCheck(dir)
	require.NoError(t, err)
	assert.False(t, rep.OK(), "a ledgered absence without the ledger is a violation")
	joined := strings.Join(rep.Violations, "\n")
	assert.Contains(t, joined, "carries no ledgered reason", "the violation names the missing reason")
}

func TestHarnessBehaviorCoverage_MetaRowWithoutPinsIsFine(t *testing.T) {
	dir := coverageFixture(t)
	manifestPath := filepath.Join(dir, "docs/harness-behavior-pins.json")
	var m behaviorPinsManifest
	raw, err := os.ReadFile(manifestPath)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &m))
	// B0 declared meta with its reason and zero pins: the one honest
	// absence — no violation.
	out, err := json.MarshalIndent(m, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(manifestPath, out, 0o644))
	// Re-check clean: B0 contributes BehaviorsChecked but no pins.
	rep, err := HarnessBehaviorCoverageCheck(dir)
	require.NoError(t, err)
	assert.True(t, rep.OK(), "the ledgered meta absence passes: %s", rep)
}

func TestHarnessBehaviorCoverage_EmptyEnumerationIsAnError(t *testing.T) {
	dir := coverageFixture(t)
	// A restructure that breaks the heading shape must NOT turn the
	// gate into a silent no-op (every row would be "stale" — but the
	// honest verdict is that the GATE is broken).
	contractPath := filepath.Join(dir, "docs/harness-behavior-contract.md")
	body, err := os.ReadFile(contractPath)
	require.NoError(t, err)
	str := strings.ReplaceAll(string(body), "### B1 — Send/settle totality", "## B1: Send/settle totality")
	require.NoError(t, os.WriteFile(contractPath, []byte(str), 0o644))

	_, err = HarnessBehaviorCoverageCheck(dir)
	// B0's bold statement still parses, so the gate stays alive —
	// rename that (and B2's heading) too and the gate must error loudly.
	require.NoError(t, err)
	str = strings.ReplaceAll(str, "**B0 — Never silence.**", "**B0: Never silence.**")
	str = strings.ReplaceAll(str, "### B2 — Typed-failure fidelity", "## B2: Typed-failure fidelity")
	require.NoError(t, os.WriteFile(contractPath, []byte(str), 0o644))
	_, err = HarnessBehaviorCoverageCheck(dir)
	require.Error(t, err, "zero enumerated behaviors = the gate's own breakage, an error not a green")
	assert.Contains(t, err.Error(), "ZERO enumerated behaviors")
}

func TestHarnessBehaviorCoverage_VitestPinShapeAndSurface(t *testing.T) {
	dir := coverageFixture(t)
	manifestPath := filepath.Join(dir, "docs/harness-behavior-pins.json")
	var m behaviorPinsManifest
	raw, err := os.ReadFile(manifestPath)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &m))
	// Arm 1: a vitest pin under tests/e2e (excluded from vitest's tree)
	// — the file EXISTS, so the shape check (not the stat) fires.
	m.Behaviors[2].Pins[0].Path = "frontend/tests/e2e/live-render.spec.ts"
	out, err := json.MarshalIndent(m, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(manifestPath, out, 0o644))
	rep, err := HarnessBehaviorCoverageCheck(dir)
	require.NoError(t, err)
	assert.False(t, rep.OK())
	assert.Contains(t, strings.Join(rep.Violations, "\n"), "outside frontend/src")

	// Arm 2: the vitest surface gone from ci.yml (the pin path restored).
	m.Behaviors[2].Pins[0].Path = "frontend/src/api/messages.test.ts"
	out, err = json.MarshalIndent(m, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(manifestPath, out, 0o644))
	ciPath := filepath.Join(dir, ".github/workflows/ci.yml")
	ci, err := os.ReadFile(ciPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(ciPath, []byte(strings.ReplaceAll(string(ci), "npx vitest run", "npx vitest watch")), 0o644))
	rep, err = HarnessBehaviorCoverageCheck(dir)
	require.NoError(t, err)
	assert.False(t, rep.OK())
	assert.Contains(t, strings.Join(rep.Violations, "\n"), "lane surface is gone")
}

func TestHarnessBehaviorCoverage_PlaywrightPinShape(t *testing.T) {
	dir := coverageFixture(t)
	// The misdeclared file must EXIST so the shape check (not the stat)
	// fires, and B3 must be enumerated so the row is not stale-first.
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "frontend/src"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "frontend/src/misplaced.spec.ts"), []byte("import { test } from \"@playwright/test\";\n"), 0o644))
	contractPath := filepath.Join(dir, "docs/harness-behavior-contract.md")
	contract, err := os.ReadFile(contractPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(contractPath, append(contract, []byte("\n### B3 — Status truth\n\n**Statement.** status truth holds.\n")...), 0o644))
	manifestPath := filepath.Join(dir, "docs/harness-behavior-pins.json")
	var m behaviorPinsManifest
	raw, err := os.ReadFile(manifestPath)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &m))
	m.Behaviors = append(m.Behaviors, behaviorRow{ID: "B3", Pins: []behaviorPin{
		{Path: "frontend/src/misplaced.spec.ts", Lane: "playwright"},
	}})
	out, err := json.MarshalIndent(m, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(manifestPath, out, 0o644))

	rep, err := HarnessBehaviorCoverageCheck(dir)
	require.NoError(t, err)
	assert.False(t, rep.OK(), "a playwright pin outside testDir must redden")
	joined := strings.Join(rep.Violations, "\n")
	assert.Contains(t, joined, "outside frontend/tests/e2e")
}

func TestHarnessBehaviorCoverage_CILaneSelectorInclusion(t *testing.T) {
	dir := coverageCIFixture(t)
	// Arm 1: the filter carries the selector → green.
	writeCIFilter(t, dir, "TestBoardSuite/(TestGenerationUnhealthy|TestSlotGate_)")
	rep, err := HarnessBehaviorCoverageCheck(dir)
	require.NoError(t, err)
	assert.True(t, rep.OK(), "the filter-extension convention satisfies the lane: %s", rep)

	// Arm 2: the filter drops the selector → red.
	writeCIFilter(t, dir, "TestBoardSuite/(TestGenerationUnhealthy|TestPin_RP_)")
	rep, err = HarnessBehaviorCoverageCheck(dir)
	require.NoError(t, err)
	assert.False(t, rep.OK(), "a run-filter that drops the pin's selector must redden")
	joined := strings.Join(rep.Violations, "\n")
	assert.Contains(t, joined, "run-filter carrying the selector")
}

// coverageCIFixture is coverageFixture plus: an enumerated B3 whose pin
// is a PG-gated BoardSuite-method file executing ONLY through the CI
// board lane (the ci-pg-board shape — the pins whose only execution is
// a CI lane are exactly the ones the half-dead rule must cover
// hardest).
func coverageCIFixture(t *testing.T) string {
	t.Helper()
	dir := coverageFixture(t)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "pkg/board"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "pkg/board/slotgate_live_pins_test.go"), []byte("//go:build integration\n\npackage board_test\n\nfunc (s *BoardSuite) TestSlotGate_LapsedLeaseNeverResurrects() {}\n"), 0o644))
	// The suite runner: a `TestBoardSuite/(...)` filter's FIRST
	// component addresses this top-level func — the runner arm of the
	// r1 fix requires it present in the pin's package.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "pkg/board/board_suite_test.go"), []byte("package board_test\n\nimport \"testing\"\n\nfunc TestBoardSuite(t *testing.T) {}\n"), 0o644))
	contractPath := filepath.Join(dir, "docs/harness-behavior-contract.md")
	contract, err := os.ReadFile(contractPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(contractPath, append(contract, []byte("\n### B3 — Status truth\n\n**Statement.** status truth holds.\n")...), 0o644))
	manifestPath := filepath.Join(dir, "docs/harness-behavior-pins.json")
	var m behaviorPinsManifest
	raw, err := os.ReadFile(manifestPath)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &m))
	m.Behaviors = append(m.Behaviors, behaviorRow{ID: "B3", Pins: []behaviorPin{
		{Path: "pkg/board/slotgate_live_pins_test.go", Lane: "ci-pg-board", Selector: "TestSlotGate_"},
	}})
	out, err := json.MarshalIndent(m, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(manifestPath, out, 0o644))
	return dir
}

func TestHarnessBehaviorCoverage_CILaneHalfDeadSelectorReddens(t *testing.T) {
	// Review r0's finding (#2484): the CI lanes verified inclusion by
	// selector CONTAINMENT alone — renaming the pin's test left the
	// gate green while the lane ran none of the pin. The selector must
	// ALSO address ≥1 test the pin's eligible files declare.
	dir := coverageCIFixture(t)
	writeCIFilter(t, dir, "TestBoardSuite/(TestGenerationUnhealthy|TestSlotGate_)")
	pinPath := filepath.Join(dir, "pkg/board/slotgate_live_pins_test.go")
	body, err := os.ReadFile(pinPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(pinPath, []byte(strings.ReplaceAll(string(body), "TestSlotGate_LapsedLeaseNeverResurrects", "TestUnrelated_RenamedAway")), 0o644))

	rep, err := HarnessBehaviorCoverageCheck(dir)
	require.NoError(t, err)
	assert.False(t, rep.OK(), "a CI filter whose selector addresses no declared pin test must redden")
	joined := strings.Join(rep.Violations, "\n")
	assert.Contains(t, joined, "run-filter carrying the selector")
	assert.Contains(t, joined, "does not address ≥1 test the pin's eligible files declare")
}

func TestHarnessBehaviorCoverage_PackageScopeSelectorReddens(t *testing.T) {
	// Review r1's still-open r0 arm (#2484): the name check must be
	// PIN-FILE-scoped, not package-scoped. A sibling TOP-LEVEL func
	// whose name satisfies the selector must NOT rescue the pin: the
	// TestBoardSuite/(...) filter structurally cannot run a top-level
	// func (its first component selects suite subtests only).
	dir := coverageCIFixture(t)
	writeCIFilter(t, dir, "TestBoardSuite/(TestGenerationUnhealthy|TestSlotGate_)")
	pinPath := filepath.Join(dir, "pkg/board/slotgate_live_pins_test.go")
	body, err := os.ReadFile(pinPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(pinPath, []byte(strings.ReplaceAll(string(body), "TestSlotGate_LapsedLeaseNeverResurrects", "TestUnrelated_RenamedAway")), 0o644))
	// The package-scope escape: a top-level func in a SIBLING file
	// whose name contains the selector fragment.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "pkg/board/internal_pins_test.go"), []byte("package board_test\n\nimport \"testing\"\n\nfunc TestSlotGate_BounceTxRefusesTerminalRowMint(t *testing.T) {}\n"), 0o644))

	rep, err := HarnessBehaviorCoverageCheck(dir)
	require.NoError(t, err)
	assert.False(t, rep.OK(), "a same-package top-level func must not satisfy a suite filter's name check")
	joined := strings.Join(rep.Violations, "\n")
	assert.Contains(t, joined, "run-filter carrying the selector")

	// And the runner arm: rename the suite RUNNER away (the filter's
	// first component addresses nothing) → RED even with the method
	// present.
	require.NoError(t, os.WriteFile(pinPath, body, 0o644)) // restore the pin's method
	runnerPath := filepath.Join(dir, "pkg/board/board_suite_test.go")
	runnerBody, err := os.ReadFile(runnerPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(runnerPath, []byte(strings.ReplaceAll(string(runnerBody), "func TestBoardSuite(", "func TestRenamedSuite(")), 0o644))
	rep, err = HarnessBehaviorCoverageCheck(dir)
	require.NoError(t, err)
	assert.False(t, rep.OK(), "a suite filter whose runner is gone must redden")
	assert.Contains(t, strings.Join(rep.Violations, "\n"), "run-filter carrying the selector")
}

func TestHarnessBehaviorCoverage_CommentedRunLineReddens(t *testing.T) {
	// Review r1's new finding (#2484): a commented-out lane line
	// (ci.yml `# run: …` / a tab-prefixed Make recipe comment) must
	// never count as execution.
	dir := coverageCIFixture(t)
	writeCIFilter(t, dir, "TestBoardSuite/(TestGenerationUnhealthy|TestSlotGate_)")
	ciPath := filepath.Join(dir, ".github/workflows/ci.yml")
	ci, err := os.ReadFile(ciPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(ciPath, []byte(strings.Replace(string(ci), "        run: go test -tags integration -run 'TestBoardSuite/(TestGenerationUnhealthy|TestSlotGate_)' ./pkg/board/", "        # run: go test -tags integration -run 'TestBoardSuite/(TestGenerationUnhealthy|TestSlotGate_)' ./pkg/board/  (disabled)", 1)), 0o644))
	rep, err := HarnessBehaviorCoverageCheck(dir)
	require.NoError(t, err)
	assert.False(t, rep.OK(), "a commented-out CI run line is not an executing lane")
	assert.Contains(t, strings.Join(rep.Violations, "\n"), "run-filter carrying the selector")

	// The Makefile arm: a tab-prefixed recipe comment is the shell's
	// own no-op — not an executing leg (the fakesuite battery pin of
	// the GreenEmptyLeg fixture demonstrates it).
}

func TestHarnessBehaviorCoverage_CommentedMakeRecipeReddens(t *testing.T) {
	dir := greenEmptyLegFixture(t)
	writeMakefileLegs(t, dir, []string{
		`$(GOTEST) -count=1 ./pkg/agent/ -run 'TestProvider429$$|TestSend'`,
		`# $(GOTEST) -tags integration -count=1 ./tests/harness/fakesuite/`,
	})
	rep, err := HarnessBehaviorCoverageCheck(dir)
	require.NoError(t, err)
	assert.False(t, rep.OK(), "a commented-out Make recipe is not an executing leg")
	assert.Contains(t, strings.Join(rep.Violations, "\n"), "NO harness-behavior-tier1 recipe line")
}

// greenEmptyLegFixture is coverageFixture plus: an enumerated B3 whose
// battery pin is a tag-gated suite dir (the no-selector battery shape).
func greenEmptyLegFixture(t *testing.T) string {
	t.Helper()
	dir := coverageFixture(t)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "tests/harness/fakesuite"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "tests/harness/fakesuite/suite_test.go"), []byte("//go:build integration\n\npackage fakesuite\n\nimport \"testing\"\n\nfunc TestFakeSuite_Totality(t *testing.T) {}\n"), 0o644))
	contractPath := filepath.Join(dir, "docs/harness-behavior-contract.md")
	contract, err := os.ReadFile(contractPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(contractPath, append(contract, []byte("\n### B3 — Status truth\n\n**Statement.** status truth holds.\n")...), 0o644))
	manifestPath := filepath.Join(dir, "docs/harness-behavior-pins.json")
	var m behaviorPinsManifest
	raw, err := os.ReadFile(manifestPath)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &m))
	m.Behaviors = append(m.Behaviors, behaviorRow{ID: "B3", Pins: []behaviorPin{
		{Path: "tests/harness/fakesuite", Lane: "battery-tier1", Selector: ""},
	}})
	out, err := json.MarshalIndent(m, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(manifestPath, out, 0o644))
	return dir
}

func TestHarnessBehaviorCoverage_GreenEmptyLegReddens(t *testing.T) {
	// Review r0's no-selector escape (#2484): a battery leg running a
	// package whose tests are ALL integration-tagged, WITHOUT -tags —
	// the leg compiles to no test files and stays green. The tag
	// eligibility rule reddens it.
	dir := greenEmptyLegFixture(t)
	writeMakefileLegs(t, dir, []string{
		`$(GOTEST) -count=1 ./pkg/agent/ -run 'TestProvider429$$|TestSend'`,
		`$(GOTEST) -count=1 ./tests/harness/fakesuite/`,
	})

	// Arm 1: the untagged leg over the tagged package → RED.
	rep, err := HarnessBehaviorCoverageCheck(dir)
	require.NoError(t, err)
	assert.False(t, rep.OK(), "a green-empty leg (tagged package, untagged line) must redden")
	joined := strings.Join(rep.Violations, "\n")
	assert.Contains(t, joined, "green-empty leg", "the violation names the shape and the lever")

	// Arm 2: the leg carries -tags integration → GREEN.
	writeMakefileLegs(t, dir, []string{
		`$(GOTEST) -count=1 ./pkg/agent/ -run 'TestProvider429$$|TestSend'`,
		`$(GOTEST) -tags integration -count=1 ./tests/harness/fakesuite/`,
	})
	rep, err = HarnessBehaviorCoverageCheck(dir)
	require.NoError(t, err)
	assert.True(t, rep.OK(), "the tagged leg runs the tagged package: %s", rep)

	// Arm 3: the package EMPTIED of tests (tag or no tag) → RED.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "tests/harness/fakesuite/suite_test.go"), []byte("//go:build integration\n\npackage fakesuite\n"), 0o644))
	rep, err = HarnessBehaviorCoverageCheck(dir)
	require.NoError(t, err)
	assert.False(t, rep.OK(), "a pin package with no test functions must redden")
	joined = strings.Join(rep.Violations, "\n")
	assert.Contains(t, joined, "declares NO test functions")
}

// writeMakefileLegs rewrites the fixture's tier-1 target with the given
// recipe lines (so per-test mutations stay scoped to one leg).
func writeMakefileLegs(t *testing.T, dir string, legs []string) {
	t.Helper()
	var b strings.Builder
	b.WriteString("GOTEST := go test\n\nharness-behavior-tier1:\n\t@echo \"== tier 1 ==\"\n")
	for _, leg := range legs {
		b.WriteString("\t" + leg + "\n")
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "Makefile"), []byte(b.String()), 0o644))
}

func writeCIFilter(t *testing.T, dir, filter string) {
	t.Helper()
	ciPath := filepath.Join(dir, ".github/workflows/ci.yml")
	body, err := os.ReadFile(ciPath)
	require.NoError(t, err)
	str := string(body)
	if idx := strings.Index(str, "go test -tags integration"); idx >= 0 {
		// Replace any prior filter line.
		start := strings.LastIndex(str[:idx], "\n") + 1
		end := strings.IndexByte(str[idx:], '\n')
		if end < 0 {
			end = len(str[idx:])
		}
		str = str[:start] + "        run: go test -tags integration -run '" + filter + "' ./pkg/board/\n" + str[idx+end+1:]
	} else {
		str += "      - name: Board suite (PG)\n        run: go test -tags integration -run '" + filter + "' ./pkg/board/\n"
	}
	require.NoError(t, os.WriteFile(ciPath, []byte(str), 0o644))
}

func TestHarnessBehaviorCoverage_RenderClassEnumerationReddens(t *testing.T) {
	// The §2.10 render-class inventory (contract rev 4's G1 lane) is
	// the contract's OTHER enumerated inventory — the #2469 mist's
	// layer-5 class is exactly a render behavior entering late with no
	// pin. The gate parses the `**RC-n —` statements and reddens when
	// a render class has no manifest row.
	dir := coverageFixture(t)
	contractPath := filepath.Join(dir, "docs/harness-behavior-contract.md")
	contract, err := os.ReadFile(contractPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(contractPath, append(contract, []byte("\n**RC-1 — the message appearance: a sent message renders immediately.**\n")...), 0o644))
	rep, err := HarnessBehaviorCoverageCheck(dir)
	require.NoError(t, err)
	assert.False(t, rep.OK(), "a render class enumerated without a manifest row must redden")
	assert.Contains(t, strings.Join(rep.Violations, "\n"), "behavior RC-1")
}

func TestHarnessBehaviorCoverage_MetaActionClassEnumerationReddens(t *testing.T) {
	// The §2.11 meta-action class inventory (contract rev 7's #2503
	// lane) is the contract's THIRD enumerated inventory — the same
	// enumeration-late mist in its own domain: the edit-execution /
	// undo / archive-delete / clear classes lived enumerated-nowhere
	// while their sibling classes (compact, model switch, restart)
	// were covered. The gate parses the `**MA-n —` statements and
	// reddens when a meta-action class has no manifest row — an MA
	// class enters the contract ONLY with its pins, in the same PR.
	dir := coverageFixture(t)
	contractPath := filepath.Join(dir, "docs/harness-behavior-contract.md")
	contract, err := os.ReadFile(contractPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(contractPath, append(contract, []byte("\n**MA-1 — the edit-execution class: an edit tool call applies, renders the diff, and surfaces the failure typed.**\n")...), 0o644))
	rep, err := HarnessBehaviorCoverageCheck(dir)
	require.NoError(t, err)
	assert.False(t, rep.OK(), "a meta-action class enumerated without a manifest row must redden")
	assert.Contains(t, strings.Join(rep.Violations, "\n"), "behavior MA-1")
	assert.Contains(t, rep.EnumBehaviors, "MA-1", "the gate's parsed enumeration carries the MA class")
}

func TestHarnessBehaviorCoverage_UnknownLaneReddens(t *testing.T) {
	dir := coverageFixture(t)
	manifestPath := filepath.Join(dir, "docs/harness-behavior-pins.json")
	var m behaviorPinsManifest
	raw, err := os.ReadFile(manifestPath)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &m))
	m.Behaviors[1].Pins[0].Lane = "hope"
	out, err := json.MarshalIndent(m, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(manifestPath, out, 0o644))

	rep, err := HarnessBehaviorCoverageCheck(dir)
	require.NoError(t, err)
	assert.False(t, rep.OK())
	assert.Contains(t, strings.Join(rep.Violations, "\n"), `UNKNOWN lane "hope"`)
}

func TestHarnessBehaviorCoverage_DuplicateRowReddens(t *testing.T) {
	dir := coverageFixture(t)
	manifestPath := filepath.Join(dir, "docs/harness-behavior-pins.json")
	var m behaviorPinsManifest
	raw, err := os.ReadFile(manifestPath)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &m))
	m.Behaviors = append(m.Behaviors, m.Behaviors[1])
	out, err := json.MarshalIndent(m, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(manifestPath, out, 0o644))

	rep, err := HarnessBehaviorCoverageCheck(dir)
	require.NoError(t, err)
	assert.False(t, rep.OK())
	assert.Contains(t, strings.Join(rep.Violations, "\n"), "declared more than once")
}

func TestHarnessBehaviorCoverage_PinPathEscapeReddens(t *testing.T) {
	dir := coverageFixture(t)
	manifestPath := filepath.Join(dir, "docs/harness-behavior-pins.json")
	var m behaviorPinsManifest
	raw, err := os.ReadFile(manifestPath)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &m))
	m.Behaviors[1].Pins[0].Path = "../../etc/passwd_test.go"
	out, err := json.MarshalIndent(m, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(manifestPath, out, 0o644))

	rep, err := HarnessBehaviorCoverageCheck(dir)
	require.NoError(t, err)
	assert.False(t, rep.OK())
	assert.Contains(t, strings.Join(rep.Violations, "\n"), "escapes the repo root")
}

func TestHarnessBehaviorCoverage_MissingManifestIsAnError(t *testing.T) {
	dir := coverageFixture(t)
	require.NoError(t, os.Remove(filepath.Join(dir, "docs/harness-behavior-pins.json")))
	_, err := HarnessBehaviorCoverageCheck(dir)
	require.Error(t, err, "the manifest is load-bearing once the contract is landed")
	assert.Contains(t, err.Error(), "load-bearing")
}

func TestHarnessBehaviorCoverage_SubtreePackageTokenMatches(t *testing.T) {
	// packageMatches: `./pkg/abi/...` runs the pin's subtree; a bare
	// `./...` matches nothing (lane inclusion must never be vacuous).
	assert.True(t, packageMatches([]string{"./pkg/abi/..."}, "pkg/abi/abiclient"))
	assert.True(t, packageMatches([]string{"./pkg/agent/pi/"}, "pkg/agent/pi"))
	assert.False(t, packageMatches([]string{"./pkg/abi/..."}, "pkg/board"))
	assert.False(t, packageMatches([]string{"./..."}, "pkg/agent"))
}
