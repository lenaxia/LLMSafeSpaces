// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package repolint

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// harness_behavior_coverage.go — the G4 coverage-completeness gate
// (#2480). The drift gate (pkg/agent/pi/driftgate_test.go) pins a
// fixture manifest to the pinned binary so a surface decision cannot
// move silently; the review verifies diff correctness; NOTHING asked
// "does the contract enumerate every user-visible behavior, and does
// every enumerated behavior have an executed pin?" — which is exactly
// the mist that let #2469's render class live above every layer's
// ceiling: the vocabulary entered the contract late, and no gate
// reddened when a behavior's pins were absent or unexecuted.
//
// This check is the behavioral twin of the changelog duplicate-heading
// guards: it reads TWO declarative sources and holds them to each
// other, bidirectionally, at PR time:
//
//   - the contract (docs/harness-behavior-contract.md) — the enumerated
//     inventories (`### B<n> —` headings + the `**B<n> —` statement of
//     the meta-rule, the §2.10 render-class statements `**RC-n —`, and
//     the §2.11 meta-action class statements `**MA-n —`), the
//     vocabulary's single source of truth; and
//   - the pins manifest (docs/harness-behavior-pins.json) — one row per
//     enumerated item declaring the pin FILES that carry its
//     assertions and the LANE that executes them at PR time (the
//     tier-1/tier-2 battery in the Makefile, the CI frontend lanes,
//     the origin-pin job's real-binary step, the PG board lane).
//
// It reddens — the #2469-class prevention, machine-detected — when:
//
//  1. an enumerated behavior has NO manifest row (the missing-pins
//     detection: a behavior enters the contract without pins and the
//     PR fails, instead of the gap surfacing post-incident);
//  2. a row's pin file does not exist in the tree;
//  3. a row's lane does not actually include the pin: the battery
//     leg's package/-run selector no longer names the pin's tests
//     (the half-dead-leg rule the tier-1 r0 review caught), the CI
//     lane's run-filter no longer carries it, or the lane surface
//     itself is gone;
//  4. a manifest row names a behavior the contract no longer
//     enumerates (a stale row must be retired consciously).
//
// B0 (the never-silence meta-rule) is LEDGERED rather than pinned: it
// has no pins of its own — every other behavior's suite restates it —
// and its row carries the reason, the same convention as the parity
// gate's ledgered absences (§1.3 of the contract).

const (
	// BehaviorCoverageContractPath is the default contract document the
	// enumeration is parsed from (the manifest's `contract` field may
	// re-point it; the gate follows the manifest).
	BehaviorCoverageContractPath = "docs/harness-behavior-contract.md"
	// BehaviorPinsManifestPath is the per-behavior executed-pin manifest.
	BehaviorPinsManifestPath = "docs/harness-behavior-pins.json"
)

// The lanes a pin may declare. Each names a concrete execution surface
// verified in-tree; adding a lane means adding its surface check here.
const (
	laneBatteryTier1 = "battery-tier1"
	laneBatteryTier2 = "battery-tier2"
	laneVitest       = "vitest"
	lanePlaywright   = "playwright"
	laneCIOriginPin  = "ci-origin-pin"
	laneCIPGBoard    = "ci-pg-board"
)

// BehaviorCoverageReport carries the gate's verdict: the violations
// (each naming the behavior, the pin, and the fix lever) and the shape
// it checked, so a green run names its coverage rather than a bare ok.
type BehaviorCoverageReport struct {
	Violations       []string
	BehaviorsChecked int
	PinsChecked      int
	EnumBehaviors    []string
}

func (r BehaviorCoverageReport) OK() bool { return len(r.Violations) == 0 }

func (r BehaviorCoverageReport) String() string {
	if r.OK() {
		return fmt.Sprintf("ok: %d enumerated behaviors × %d executed pins all present and lane-included — the #2480 G4 coverage-completeness gate (contract %s)",
			r.BehaviorsChecked, r.PinsChecked, BehaviorCoverageContractPath)
	}
	var b strings.Builder
	b.WriteString("the harness-behavior contract's behavioral coverage is INCOMPLETE (#2480 G4 — the #2469 class: a behavior enumerated without executed pins is a coverage gap invisible to every tier until the incident):\n")
	for _, v := range r.Violations {
		fmt.Fprintf(&b, "  - %s\n", v)
	}
	b.WriteString("A behavior enters the contract ONLY with its pins in docs/harness-behavior-pins.json (same PR): the pin files must exist and the declared lane must actually execute them. B0 is the one ledgered absence (the meta-rule — its row carries the reason).\n")
	b.WriteString("Originating incident: #2480 — the opencode live-streaming defect (#2469) crossed every tier green because the render behavior entered the contract late and NO gate asked whether each enumerated behavior's pins existed and ran at PR time.\n")
	return b.String()
}

// --- the two declarative sources -----------------------------------------

// behaviorPinsManifest is the decoded shape of
// docs/harness-behavior-pins.json.
type behaviorPinsManifest struct {
	Contract  string        `json:"contract"`
	Behaviors []behaviorRow `json:"behaviors"`
}

type behaviorRow struct {
	ID   string        `json:"id"`
	Meta bool          `json:"meta"`
	Note string        `json:"note"`
	Pins []behaviorPin `json:"pins"`
}

type behaviorPin struct {
	Path     string `json:"path"`
	Lane     string `json:"lane"`
	Selector string `json:"selector"`
	Note     string `json:"note"`
}

// behaviorHeading matches the contract's enumeration: `### B1 —
// Send/settle totality…` (the behavior entries). The em dash is the
// heading's own punctuation; a `### ` heading without it is not a
// behavior entry.
var behaviorHeading = regexp.MustCompile(`(?m)^### (B[0-9]+) —`)

// behaviorStatement matches the meta-rule's in-prose statement
// (`> **B0 — Never silence.**`) — B0 is enumerated in the contract's
// vocabulary but carries no `###` heading of its own.
var behaviorStatement = regexp.MustCompile(`\*\*(B[0-9]+) —`)

// renderClassStatement matches the §2.10 render-class inventory's
// statement lines (`**RC-1 — the message appearance: …**`, contract
// rev 4's G1 lane) — the render classes are the contract's OTHER
// enumerated inventory, and the #2480 mist's layer-5 lesson is that
// BOTH lists must be machine-held (a render class is exactly the kind
// of item that entered the contract late in #2469 with no pin to
// violate).
var renderClassStatement = regexp.MustCompile(`\*\*(RC-[0-9]+) —`)

// metaActionStatement matches the §2.11 meta-action class inventory's
// statement lines (`**MA-1 — the edit-execution class: …**`, contract
// rev 7's #2503 lane) — the meta-action classes are the contract's
// THIRD enumerated inventory, and the same machine-holding rule
// applies: the compact/model-switch/restart classes were covered
// (B5, RC-5/B2, B7) while the edit-execution / undo / archive-delete
// / clear classes lived enumerated-nowhere — an MA class entering the
// contract must bring its manifest row in the same PR, or the gate
// reddens.
var metaActionStatement = regexp.MustCompile(`\*\*(MA-[0-9]+) —`)

// goTestFuncName matches a Go top-level test function
// (`func TestX(`) — the suite RUNNER class (a `Suite/(...)` filter's
// first component addresses exactly these).
var goTestFuncName = regexp.MustCompile(`(?m)^func (Test[A-Za-z0-9_]+)\(`)

// goTestMethodName matches a testify suite method
// (`func (s *BoardSuite) TestX(`) — the subtest class a
// `Suite/(...)` filter's second component addresses.
var goTestMethodName = regexp.MustCompile(`(?m)^func \([^)]*\) (Test[A-Za-z0-9_]+)\(`)

// makePackageToken matches a Go package argument in a recipe/run line
// (`./pkg/agent/pi/`, `./tests/harness/sendsettle/`, `./pkg/abi/...`).
var makePackageToken = regexp.MustCompile(`\./[A-Za-z0-9_][A-Za-z0-9_./-]*`)

// HarnessBehaviorCoverageCheck runs the G4 gate over the repo rooted
// at root. See the file comment for what it asserts and why.
func HarnessBehaviorCoverageCheck(root string) (BehaviorCoverageReport, error) {
	rep := BehaviorCoverageReport{}

	manifestPath := filepath.Join(root, BehaviorPinsManifestPath)
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return rep, fmt.Errorf("read the behavior-pins manifest %s: %w (the manifest is load-bearing once the contract is landed — restore it)", BehaviorPinsManifestPath, err)
	}
	var manifest behaviorPinsManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return rep, fmt.Errorf("decode %s: %w", BehaviorPinsManifestPath, err)
	}
	if len(manifest.Behaviors) == 0 {
		return rep, fmt.Errorf("%s declares no behaviors — the gate would be a silent no-op; restore the per-behavior rows", BehaviorPinsManifestPath)
	}
	contractRel := manifest.Contract
	if contractRel == "" {
		contractRel = BehaviorCoverageContractPath
	}
	contractPath := filepath.Join(root, contractRel)
	contractRaw, err := os.ReadFile(contractPath)
	if err != nil {
		return rep, fmt.Errorf("read the behavior contract %s: %w", contractRel, err)
	}

	// 1. The enumeration: the contract's behavior ids.
	enum := map[string]bool{}
	for _, m := range behaviorHeading.FindAllStringSubmatch(string(contractRaw), -1) {
		enum[m[1]] = true
	}
	for _, m := range behaviorStatement.FindAllStringSubmatch(string(contractRaw), -1) {
		enum[m[1]] = true
	}
	for _, m := range renderClassStatement.FindAllStringSubmatch(string(contractRaw), -1) {
		enum[m[1]] = true
	}
	for _, m := range metaActionStatement.FindAllStringSubmatch(string(contractRaw), -1) {
		enum[m[1]] = true
	}
	if len(enum) == 0 {
		return rep, fmt.Errorf("the contract %s parsed to ZERO enumerated behaviors — the heading shape changed and the gate went silent; update the enumeration patterns in harness_behavior_coverage.go", contractRel)
	}
	for id := range enum {
		rep.EnumBehaviors = append(rep.EnumBehaviors, id)
	}
	sort.Strings(rep.EnumBehaviors)

	// 2. The manifest's rows: bidirectional pinning against the
	// enumeration, then per-row pin verification.
	seenRows := map[string]bool{}
	for _, row := range manifest.Behaviors {
		if row.ID == "" {
			rep.Violations = append(rep.Violations, fmt.Sprintf("%s: a row without an id (every row names an enumerated behavior)", BehaviorPinsManifestPath))
			continue
		}
		if seenRows[row.ID] {
			rep.Violations = append(rep.Violations, fmt.Sprintf("%s: behavior %s declared more than once (one row per behavior)", BehaviorPinsManifestPath, row.ID))
			continue
		}
		seenRows[row.ID] = true
		rep.BehaviorsChecked++

		if !enum[row.ID] {
			rep.Violations = append(rep.Violations, fmt.Sprintf("%s: behavior %s is NOT enumerated in %s — a stale row (retire it consciously, or the contract heading was renamed)", BehaviorPinsManifestPath, row.ID, contractRel))
			continue
		}
		if row.Meta {
			if strings.TrimSpace(row.Note) == "" {
				rep.Violations = append(rep.Violations, fmt.Sprintf("%s: behavior %s is declared meta (no own pins) but carries no ledgered reason — a deliberate absence must state why (the parity gate's ledgered-absence convention)", BehaviorPinsManifestPath, row.ID))
			}
			continue
		}
		if len(row.Pins) == 0 {
			rep.Violations = append(rep.Violations, fmt.Sprintf("behavior %s: enumerated in %s but carries NO pins — the missing-pins class (#2480 G4): add the behavior's pin files + lanes to %s in the same PR", row.ID, contractRel, BehaviorPinsManifestPath))
			continue
		}
		seenPins := map[string]bool{}
		for _, pin := range row.Pins {
			rep.PinsChecked++
			key := pin.Lane + "\x00" + pin.Path
			if seenPins[key] {
				rep.Violations = append(rep.Violations, fmt.Sprintf("behavior %s: pin %s declared twice (one declaration per file+lane)", row.ID, pin.Path))
				continue
			}
			seenPins[key] = true
			rep.Violations = append(rep.Violations, verifyPin(root, row.ID, pin)...)
		}
	}

	// 3. Every enumerated behavior must have a row (the direction the
	// #2469 class actually failed in: the contract grew, the pins did
	// not, and nothing reddened).
	for _, id := range rep.EnumBehaviors {
		if !seenRows[id] {
			rep.Violations = append(rep.Violations,
				fmt.Sprintf("behavior %s: enumerated in %s but MISSING from %s — the missing-pins class (#2480 G4): the behavior's pin files + lanes must be declared in the same PR that enumerates it", id, contractRel, BehaviorPinsManifestPath))
		}
	}

	sort.Strings(rep.Violations)
	return rep, nil
}

// verifyPin asserts ONE pin declaration: the file exists, the lane is
// known, and the lane's surface actually includes the pin.
func verifyPin(root, behaviorID string, pin behaviorPin) []string {
	if pin.Path == "" {
		return []string{fmt.Sprintf("behavior %s: a pin without a path", behaviorID)}
	}
	if filepath.IsAbs(pin.Path) || strings.HasPrefix(filepath.Clean(pin.Path), "..") {
		return []string{fmt.Sprintf("behavior %s: pin path %q escapes the repo root", behaviorID, pin.Path)}
	}
	abs := filepath.Join(root, pin.Path)
	info, err := os.Stat(abs)
	if err != nil {
		return []string{fmt.Sprintf("behavior %s: pin %s does not exist in the tree (lane %s) — the behavior's pin was deleted or renamed without retiring the declaration consciously", behaviorID, pin.Path, pin.Lane)}
	}

	switch pin.Lane {
	case laneVitest:
		return verifyVitestPin(root, behaviorID, pin)
	case lanePlaywright:
		return verifyPlaywrightPin(root, behaviorID, pin)
	case laneBatteryTier1, laneBatteryTier2:
		target := "harness-behavior-tier1"
		if pin.Lane == laneBatteryTier2 {
			target = "harness-behavior-tier2"
		}
		lines, err := makeTargetRecipes(root, target)
		if err != nil {
			return []string{fmt.Sprintf("behavior %s: pin %s declares lane %s but the Makefile target could not be read: %v", behaviorID, pin.Path, pin.Lane, err)}
		}
		if len(lines) == 0 {
			return []string{fmt.Sprintf("behavior %s: pin %s declares lane %s but the Makefile carries no %s target — the battery is the contract's per-PR execution surface", behaviorID, pin.Path, pin.Lane, target)}
		}
		return verifyGoPinInLines(root, behaviorID, pin, pinDir(pin.Path, info.IsDir()), lines, true)
	case laneCIOriginPin, laneCIPGBoard:
		lines, err := ciRunLines(root)
		if err != nil {
			return []string{fmt.Sprintf("behavior %s: pin %s declares lane %s but %s could not be read: %v", behaviorID, pin.Path, pin.Lane, ciWorkflowPath, err)}
		}
		if strings.TrimSpace(pin.Selector) == "" {
			return []string{fmt.Sprintf("behavior %s: pin %s declares lane %s without a selector — the CI lanes verify inclusion by the run-filter carrying the pin's test selector", behaviorID, pin.Path, pin.Lane)}
		}
		return verifyGoPinInLines(root, behaviorID, pin, pinDir(pin.Path, info.IsDir()), lines, false)
	default:
		return []string{fmt.Sprintf("behavior %s: pin %s declares UNKNOWN lane %q — the known lanes are battery-tier1/battery-tier2/vitest/playwright/ci-origin-pin/ci-pg-board; a new lane needs its surface check in harness_behavior_coverage.go", behaviorID, pin.Path, pin.Lane)}
	}
}

// pinDir derives the Go package directory a pin's file lives in (a dir
// pin — a whole suite package — is its own dir).
func pinDir(pinPath string, isDir bool) string {
	if isDir {
		return strings.TrimSuffix(filepath.ToSlash(filepath.Clean(pinPath)), "/")
	}
	return filepath.ToSlash(filepath.Dir(pinPath))
}

// verifyGoPinInLines checks that ≥1 of the lane's lines runs the pin's
// package in a way that includes the pin's tests. Three requirements —
// requirements 1 and 2 in EVERY branch; requirement 3 on the
// -run-bearing battery legs (a package-wide leg executes every test in
// the package, so there is no selector to agree with there — review
// r2 of #2484's docstring note):
//
//  1. TAG ELIGIBILITY — a pin file carrying a `//go:build integration`
//     constraint runs ONLY under a line whose -tags carries
//     integration; an untagged line over a tagged package compiles to
//     "no test files" — the green-empty leg. Eligibility is per test
//     name (a dir pin may mix tagged and untagged files).
//  2. NAME EXISTENCE — the lane's selection must address ≥1 test the
//     pin's files actually declare: battery lines without -run need
//     the package non-empty of eligible tests; battery -run selectors
//     must MatchString ≥1 eligible name; ci filter lines must BOTH
//     contain the manifest selector (the filter-extension address
//     form, #2420/#2470) AND have that selector MatchString ≥1
//     eligible name.
//  3. SELECTOR AGREEMENT — when the manifest declares a selector for
//     battery lanes, the leg's regex must carry it (manifest ↔
//     Makefile agreement; a silently-broadened leg is a conscious
//     change).
func verifyGoPinInLines(root, behaviorID string, pin behaviorPin, dir string, lines []string, goTestSemantics bool) []string {
	// Review r1 (#2484): the pin's OWN declared path scopes the name
	// check — a file pin's tests are its FILE's tests, not the whole
	// package's (a same-package sibling must never satisfy the
	// selector). Dir pins walk their tree. The package-level decl set
	// is collected lazily for suite-addressed filters (the runner arm).
	decls := collectTestDecls(filepath.Join(root, pin.Path))
	var pkgDecls []goTestDecl
	matchedPackage := false
	matchedEligible := false
	for _, line := range lines {
		pkgs := packageTokens(line)
		if !packageMatches(pkgs, dir) {
			continue
		}
		matchedPackage = true
		lineTags := extractLineTags(line)
		eligible := eligibleDecls(decls, lineTags)
		if len(eligible) > 0 {
			matchedEligible = true
		}
		runRe := extractRunRegex(line)
		if runRe == "" {
			// The line runs the whole package: covered iff the
			// package carries ≥1 test eligible under the line's
			// tags (an empty or tag-mismatched package is the
			// green-empty leg, never coverage).
			if len(eligible) > 0 {
				return nil
			}
			continue
		}
		if goTestSemantics {
			matched := false
			for _, d := range eligible {
				if ok, _ := regexp.MatchString(runRe, d.Name); ok {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
			if strings.TrimSpace(pin.Selector) != "" && !strings.Contains(runRe, pin.Selector) {
				continue
			}
			return nil
		}
		// ci filter lanes: the filter carries the selector AND the
		// selector addresses a test the pin's eligible files declare.
		if strings.TrimSpace(pin.Selector) == "" || !strings.Contains(runRe, pin.Selector) {
			continue
		}
		if suiteAddressed(runRe) {
			// A `Suite/(...)` filter's LAST component addresses
			// testify suite METHODS only — a top-level func with a
			// colliding name is structurally unrunnable under it
			// (review r1's A/B) — and the filter's FIRST component
			// must name the suite runner, a top-level Test func in
			// the pin's PACKAGE.
			parts := strings.Split(runRe, "/")
			methodOK := false
			for _, d := range eligible {
				if d.IsMethod {
					if ok, _ := regexp.MatchString(parts[len(parts)-1], d.Name); ok {
						methodOK = true
						break
					}
				}
			}
			if !methodOK {
				continue
			}
			if len(pkgDecls) == 0 {
				pkgDecls = collectTestDecls(filepath.Join(root, dir))
			}
			runnerOK := false
			for _, d := range eligibleDecls(pkgDecls, lineTags) {
				if !d.IsMethod {
					if ok, _ := regexp.MatchString(parts[0], d.Name); ok {
						runnerOK = true
						break
					}
				}
			}
			if !runnerOK {
				continue
			}
			return nil
		}
		for _, d := range eligible {
			if ok, _ := regexp.MatchString(pin.Selector, d.Name); ok {
				return nil
			}
		}
	}
	// No line covered the pin: name WHY, so the fix lever is obvious.
	if !matchedPackage {
		// No line even ran the pin's package: the leg is absent —
		// or commented out (a disabled leg is not an executing leg,
		// review r1 of #2484).
		if goTestSemantics {
			return []string{fmt.Sprintf("behavior %s: pin %s declares lane %s but NO %s recipe line runs its package %s — the battery's inclusion is the contract's per-PR execution (declare the leg — an uncommented one — or move the pin to the lane that runs it)", behaviorID, pin.Path, pin.Lane, laneTargetName(pin.Lane), dir)}
		}
		return []string{fmt.Sprintf("behavior %s: pin %s declares lane %s but NO ci.yml run line runs its package %s with a run-filter carrying the selector %q AND addressing ≥1 test the pin's files declare — the CI lane's inclusion is the pin's only real execution (extend the filter — an uncommented one — the #2420/#2470 precedent; or restore the pin's test names)", behaviorID, pin.Path, pin.Lane, dir, pin.Selector)}
	}
	if len(decls) == 0 {
		return []string{fmt.Sprintf("behavior %s: pin %s declares NO test functions in the tree (lane %s, package %s) — the lane would run nothing even though the declaration is green; restore the pin's tests or retire the declaration consciously", behaviorID, pin.Path, pin.Lane, dir)}
	}
	if !matchedEligible {
		return []string{fmt.Sprintf("behavior %s: pin %s's tests are ALL ineligible under its lane's (%s) tags — the green-empty leg: the line compiles to no test files (add -tags integration to the lane, or retag the pin)", behaviorID, pin.Path, pin.Lane)}
	}
	if goTestSemantics {
		return []string{fmt.Sprintf("behavior %s: pin %s declares lane %s but its %s recipe line's selection names none of the pin's test funcs — the battery's inclusion is the contract's per-PR execution (fix the -run selector, or move the pin to the lane that runs it)", behaviorID, pin.Path, pin.Lane, laneTargetName(pin.Lane))}
	}
	return []string{fmt.Sprintf("behavior %s: pin %s declares lane %s but its ci.yml run line's run-filter carrying the selector %q does not address ≥1 test the pin's eligible files declare — the CI lane's inclusion is the pin's only real execution (extend the filter, the #2420/#2470 precedent; or restore the pin's test names)", behaviorID, pin.Path, pin.Lane, pin.Selector)}
}

// eligibleDecls filters the pin's test declarations by the lane line's
// -tags: a file whose //go:build constraint requires integration runs
// only under a line carrying it; one excluding it runs only without.
func eligibleDecls(decls []goTestDecl, lineTags []string) []goTestDecl {
	has := func(tag string) bool {
		for _, t := range lineTags {
			if t == tag {
				return true
			}
		}
		return false
	}
	var out []goTestDecl
	for _, d := range decls {
		if d.RequiresIntegration && !has("integration") {
			continue
		}
		if d.ExcludesIntegration && has("integration") {
			continue
		}
		out = append(out, d)
	}
	return out
}

func laneTargetName(lane string) string {
	if lane == laneBatteryTier2 {
		return "harness-behavior-tier2"
	}
	return "harness-behavior-tier1"
}

// verifyVitestPin: the CI unit lane runs vitest over frontend's tree
// with tests/e2e excluded — the pin must live under frontend/src and
// the lane surface must exist.
func verifyVitestPin(root, behaviorID string, pin behaviorPin) []string {
	if !strings.HasPrefix(filepath.ToSlash(filepath.Clean(pin.Path)), "frontend/src") {
		return []string{fmt.Sprintf("behavior %s: pin %s declares lane %s but lives outside frontend/src (vitest's tree excludes tests/e2e) — declare the lane that actually runs it", behaviorID, pin.Path, pin.Lane)}
	}
	return verifyLaneSurface(root, behaviorID, pin, "npx vitest run", "the frontend unit lane")
}

// verifyPlaywrightPin: the e2e lane runs playwright with testDir
// frontend/tests/e2e.
func verifyPlaywrightPin(root, behaviorID string, pin behaviorPin) []string {
	if !strings.HasPrefix(filepath.ToSlash(filepath.Clean(pin.Path)), "frontend/tests/e2e") {
		return []string{fmt.Sprintf("behavior %s: pin %s declares lane %s but lives outside frontend/tests/e2e (playwright's testDir) — declare the lane that actually runs it", behaviorID, pin.Path, pin.Lane)}
	}
	return verifyLaneSurface(root, behaviorID, pin, "npx playwright test", "the e2e lane")
}

func verifyLaneSurface(root, behaviorID string, pin behaviorPin, surface, laneDesc string) []string {
	data, err := os.ReadFile(filepath.Join(root, ciWorkflowPath))
	if err != nil {
		return []string{fmt.Sprintf("behavior %s: pin %s declares lane %s but %s could not be read: %v", behaviorID, pin.Path, pin.Lane, ciWorkflowPath, err)}
	}
	if !strings.Contains(string(data), surface) {
		return []string{fmt.Sprintf("behavior %s: pin %s declares lane %s but the CI workflow no longer carries %s (%s) — the lane surface is gone", behaviorID, pin.Path, pin.Lane, surface, laneDesc)}
	}
	return nil
}

// --- Makefile / ci.yml line extraction ------------------------------------

const ciWorkflowPath = ".github/workflows/ci.yml"

// makeTargetRecipes returns the recipe lines of a Makefile target
// (the tab-prefixed block following `target:`). Commented-out recipes
// (a tab-prefixed `#` — the shell's own comment, a no-op line) are
// skipped: a DISABLED leg is not an executing leg (review r1 of
// #2484: a commented-out lane line must never satisfy the gate).
func makeTargetRecipes(root, target string) ([]string, error) {
	data, err := os.ReadFile(filepath.Join(root, "Makefile"))
	if err != nil {
		return nil, err
	}
	lines := strings.Split(string(data), "\n")
	var out []string
	inTarget := false
	for _, line := range lines {
		if strings.HasPrefix(line, target+":") {
			inTarget = true
			continue
		}
		if inTarget {
			trimmed := strings.TrimRight(line, "\r")
			if trimmed == "" {
				continue
			}
			if !strings.HasPrefix(trimmed, "\t") {
				break // the recipe block ended
			}
			body := strings.TrimPrefix(trimmed, "\t")
			if strings.HasPrefix(strings.TrimSpace(body), "#") {
				continue // a commented-out recipe runs nothing
			}
			out = append(out, body)
		}
	}
	return out, nil
}

// ciRunLines returns the runnable command lines of the CI workflow.
// YAML comment lines (leading `#`) are skipped — a DISABLED step is
// not an executing step (review r1 of #2484: commenting a run line
// out must redden, not silently satisfy the gate).
func ciRunLines(root string) ([]string, error) {
	data, err := os.ReadFile(filepath.Join(root, ciWorkflowPath))
	if err != nil {
		return nil, err
	}
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(strings.TrimSpace(strings.TrimRight(line, "\r")), "#") {
			continue
		}
		out = append(out, line)
	}
	return out, nil
}

// suiteAddressed reports whether a -run regex addresses testify suite
// subtests (`TestBoardSuite/TestSlotGate_` — any `/` means the first
// component selects a top-level runner and the rest the subtests).
func suiteAddressed(runRe string) bool { return strings.Contains(runRe, "/") }

// extractRunRegex pulls the argument of a `-run` flag from a command
// line, quoted or bare, `-run X` or `-run=X`. Make recipe lines carry
// `$$` for a literal `$` (the end-anchor in a selector) — unescaped
// here so the regex compares byte-fair against the manifest.
func extractRunRegex(line string) string {
	idx := strings.Index(line, "-run")
	if idx < 0 {
		return ""
	}
	rest := line[idx+len("-run"):]
	rest = strings.TrimPrefix(rest, "=")
	rest = strings.TrimLeft(rest, " \t")
	if rest == "" {
		return ""
	}
	if rest[0] == '\'' || rest[0] == '"' {
		quote := rest[0]
		if end := strings.IndexByte(rest[1:], quote); end >= 0 {
			return unescapeMakeDollar(rest[1 : 1+end])
		}
		return unescapeMakeDollar(rest[1:])
	}
	if end := strings.IndexAny(rest, " \t"); end >= 0 {
		return unescapeMakeDollar(rest[:end])
	}
	return unescapeMakeDollar(rest)
}

func unescapeMakeDollar(s string) string { return strings.ReplaceAll(s, "$$", "$") }

// packageTokens returns the Go package arguments on a line. A bare
// `./...` matches nothing by design: the battery never uses it, and
// letting it match everything would make lane inclusion vacuous.
func packageTokens(line string) []string { return makePackageToken.FindAllString(line, -1) }

// packageMatches reports whether any token runs dir: exact (trailing
// slash normalized) or `prefix/...` subtree form.
func packageMatches(tokens []string, dir string) bool {
	for _, tok := range tokens {
		norm := strings.TrimSuffix(strings.TrimPrefix(tok, "./"), "/")
		if norm == "..." {
			continue
		}
		if norm == dir {
			return true
		}
		if strings.HasSuffix(norm, "/...") && strings.HasPrefix(dir, strings.TrimSuffix(norm, "/...")+"/") {
			return true
		}
	}
	return false
}

// goTestDecl is one test the pin's files declare, with its FILE's
// build-constraint posture (a `//go:build integration` file's tests
// run only under a lane line carrying the tag) and its declaration
// shape (a testify suite METHOD is addressable by a `Suite/(...)`
// filter's subtest component; a top-level func never is — review r1 of
// #2484: a same-package top-level func must not satisfy a suite
// filter's name check).
type goTestDecl struct {
	Name                string
	IsMethod            bool
	RequiresIntegration bool
	ExcludesIntegration bool
}

// collectTestDecls gathers every Go test (top-level funcs AND testify
// suite methods) declared under path, each with the file's own build
// tag posture and its declaration shape. The walk is rooted via
// os.Root (the G122 posture: no symlink-TOCTOU traversal out of the
// pin's own package tree).
func collectTestDecls(path string) []goTestDecl {
	var decls []goTestDecl
	seen := map[string]bool{}
	addFile := func(data []byte) {
		requires, excludes := fileBuildTagPosture(data)
		for _, m := range goTestFuncName.FindAllStringSubmatch(string(data), -1) {
			if !seen[m[1]] {
				seen[m[1]] = true
				decls = append(decls, goTestDecl{Name: m[1], IsMethod: false, RequiresIntegration: requires, ExcludesIntegration: excludes})
			}
		}
		for _, m := range goTestMethodName.FindAllStringSubmatch(string(data), -1) {
			if !seen[m[1]] {
				seen[m[1]] = true
				decls = append(decls, goTestDecl{Name: m[1], IsMethod: true, RequiresIntegration: requires, ExcludesIntegration: excludes})
			}
		}
	}
	if isDirPath(path) {
		root, err := os.OpenRoot(path)
		if err != nil {
			return decls // the pin's existence was already verified upstream
		}
		defer root.Close() //nolint:errcheck // best-effort read-only scan
		fsys := root.FS()
		_ = fs.WalkDir(fsys, ".", func(rel string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(rel, "_test.go") {
				return nil
			}
			data, err := fs.ReadFile(fsys, rel)
			if err == nil {
				addFile(data)
			}
			return nil
		})
		return decls
	}
	data, err := os.ReadFile(path)
	if err == nil {
		addFile(data)
	}
	return decls
}

// fileBuildTagPosture reads the file's `//go:build` constraint (in the
// header block before the package clause) and reports whether the file
// REQUIRES or EXCLUDES the integration tag — only the integration axis
// is load-bearing for lane eligibility here.
func fileBuildTagPosture(data []byte) (requiresIntegration, excludesIntegration bool) {
	for i, line := range strings.Split(string(data), "\n") {
		if i >= 20 {
			return // no constraint in the header block
		}
		trimmed := strings.TrimSpace(strings.TrimRight(line, "\r"))
		if strings.HasPrefix(trimmed, "package ") {
			return // the package clause: no build constraint
		}
		if constraint, ok := strings.CutPrefix(trimmed, "//go:build"); ok {
			for _, tok := range strings.Fields(constraint) {
				if t, ok := strings.CutPrefix(tok, "!"); ok && t == "integration" {
					excludesIntegration = true
					continue
				}
				if tok == "integration" {
					requiresIntegration = true
				}
			}
			return
		}
	}
	return
}

// extractLineTags pulls the argument of a `-tags` flag (comma- or
// space-separated, quoted or bare) so tag eligibility can be checked
// against the lane line.
func extractLineTags(line string) []string {
	idx := strings.Index(line, "-tags")
	if idx < 0 {
		return nil
	}
	rest := strings.TrimPrefix(line[idx+len("-tags"):], "=")
	rest = strings.TrimLeft(rest, " \t")
	if rest == "" {
		return nil
	}
	arg := ""
	if rest[0] == '\'' || rest[0] == '"' {
		quote := rest[0]
		if end := strings.IndexByte(rest[1:], quote); end >= 0 {
			arg = rest[1 : 1+end]
		}
	} else if end := strings.IndexAny(rest, " \t"); end >= 0 {
		arg = rest[:end]
	} else {
		arg = rest
	}
	var tags []string
	for _, t := range strings.FieldsFunc(arg, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' }) {
		if t != "" {
			tags = append(tags, t)
		}
	}
	return tags
}

// isDirPath reports whether dir looks like a directory (a suite
// package pin) rather than a single file: no known test-file suffix.
// The gate only feeds it Go pin dirs (frontend pins verify by lane
// surface), so the .ts/.tsx arms are the conservative floor.
func isDirPath(dir string) bool {
	base := filepath.Base(dir)
	if strings.HasSuffix(base, "_test.go") || strings.HasSuffix(base, ".go") {
		return false
	}
	return true
}
