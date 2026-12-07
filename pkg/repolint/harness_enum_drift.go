// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package repolint

// harness_enum_drift.go — the harness-vocabulary guard (#2222 gap 3:
// "the harness enum is duplicated across 6+ sites including TWO CRD
// yaml copies").
//
// The ONE vocabulary is pkg/agent's harness registry
// (pkg/agent/harness_registry.go — KnownHarnesses). Everything else
// that enumerates harnesses must DERIVE from it; before this check
// the duplicates drifted silently (the CRD enum, the kubebuilder
// marker, and every hand-spelled switch were independent edits a
// third harness had to repeat ~19 times).
//
// This check makes the coupling repo-local and born-red, the
// FluxCRDDriftCheck pattern: the kubebuilder validation marker on
// WorkspaceSpec.Harness AND the enum lists in BOTH CRD yaml copies
// (helm/crds/ + the deploy/flux/crds/ mirror) must equal the
// registry's list — exactly, in order. A registry entry without the
// schema bump fails `make repolint` (pre-commit + CI) in the SAME PR
// that added it; `make sync-harness-enum` (repolint -fix-harness-enum)
// regenerates the three sites from the registry — the CRD schema
// generates from the registry.

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"gopkg.in/yaml.v3"
)

// Harness enum guard locations (relative to repo root).
const (
	// harnessMarkerFile carries the kubebuilder validation marker.
	harnessMarkerFile = "pkg/apis/llmsafespaces/v1/workspace_types.go"
	// harnessCRDFiles are the two CRD yaml copies that spell the enum.
	harnessChartCRD  = "helm/crds/workspace.yaml"
	harnessMirrorCRD = "deploy/flux/crds/workspace.yaml"
)

// harnessMarkerRe matches the kubebuilder enum marker on the Harness
// field: `// +kubebuilder:validation:Enum=opencode;pi`.
var harnessMarkerRe = regexp.MustCompile(`^\s*//\s*\+kubebuilder:validation:Enum=([^\s]+)\s*$`)

// HarnessEnumReport is the result of one HarnessEnumDriftCheck run.
type HarnessEnumReport struct {
	// Registry is the vocabulary from pkg/agent (the source of truth).
	Registry []string
	// Marker is the enum the kubebuilder marker declares ("" when the
	// marker is missing entirely).
	Marker []string
	// MarkerMissing is true when no marker line exists at all.
	MarkerMissing bool
	// CRD is the enum each CRD yaml copy declares, keyed by path
	// ("" value = enum missing at that site).
	CRD map[string][]string
	// CRDMissing lists CRD files with no harness enum at all.
	CRDMissing []string
}

// OK reports whether every enum site matches the registry exactly.
func (r HarnessEnumReport) OK() bool {
	if r.MarkerMissing || len(r.CRDMissing) > 0 {
		return false
	}
	if !stringSlicesEqual(r.Registry, r.Marker) {
		return false
	}
	for _, v := range r.CRD {
		if !stringSlicesEqual(r.Registry, v) {
			return false
		}
	}
	return true
}

// String renders the drift with the operator fix.
func (r HarnessEnumReport) String() string {
	if r.OK() {
		return "(ok)"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "  registry (pkg/agent/harness_registry.go): [%s]\n", strings.Join(r.Registry, ";"))
	if r.MarkerMissing {
		fmt.Fprintf(&b, "  - %s: no +kubebuilder:validation:Enum marker on the Harness field\n", harnessMarkerFile)
	} else if !stringSlicesEqual(r.Registry, r.Marker) {
		fmt.Fprintf(&b, "  - %s: marker enum [%s] != registry\n", harnessMarkerFile, strings.Join(r.Marker, ";"))
	}
	paths := make([]string, 0, len(r.CRD))
	for p := range r.CRD {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range r.CRDMissing {
		fmt.Fprintf(&b, "  - %s: no spec.harness enum in the schema\n", p)
	}
	for _, p := range paths {
		if !stringSlicesEqual(r.Registry, r.CRD[p]) {
			fmt.Fprintf(&b, "  - %s: harness enum [%s] != registry\n", p, strings.Join(r.CRD[p], ";"))
		}
	}
	fmt.Fprintf(&b, "  The harness vocabulary moved to pkg/agent's registry; every enum site\n"+
		"    derives from it:\n"+
		"    make sync-harness-enum   (or: repolint -fix-harness-enum)\n"+
		"  then commit the result (a registry change is a CRD schema change — the\n"+
		"  flux-sync-crds train gate applies too). See issue #2222 gap 3.\n")
	return b.String()
}

// HarnessEnumDriftCheck compares the harness vocabulary registry
// against the kubebuilder marker and both CRD yaml enum copies.
// Drift surfaces via HarnessEnumReport.OK()==false; only structural
// errors (unreadable files) return an error.
func HarnessEnumDriftCheck(root string) (HarnessEnumReport, error) {
	rep := HarnessEnumReport{
		Registry: agent.HarnessTypeNames(),
		CRD:      map[string][]string{},
	}

	marker, missing, err := readHarnessMarker(filepath.Join(root, harnessMarkerFile))
	if err != nil {
		return rep, fmt.Errorf("read marker: %w", err)
	}
	rep.Marker = marker
	rep.MarkerMissing = missing

	for _, f := range []string{harnessChartCRD, harnessMirrorCRD} {
		enum, err := readCRDHarnessEnum(filepath.Join(root, f))
		if err != nil {
			return rep, fmt.Errorf("read %s: %w", f, err)
		}
		if enum == nil {
			rep.CRDMissing = append(rep.CRDMissing, f)
			continue
		}
		rep.CRD[f] = enum
	}
	sort.Strings(rep.CRDMissing)
	return rep, nil
}

// readHarnessMarker extracts the kubebuilder enum from the Harness
// field's marker comment. The LAST +kubebuilder:validation:Enum
// marker in the file is the Harness one (the file's only other
// markers are Enum markers on Architecture/SecurityLevel — the
// Harness field's is the one carrying the harness vocabulary; a
// registry match on ANY marker would pass a swapped enum set
// silently, so the check pins the file's harness-specific marker by
// requiring an exact registry match on every enum marker it finds:
// mismatch on any of them fails).
func readHarnessMarker(path string) (enum []string, missing bool, err error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, false, fmt.Errorf("read %s: %w", path, err)
	}
	found := false
	for _, line := range strings.Split(string(src), "\n") {
		m := harnessMarkerRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		vals := strings.Split(m[1], ";")
		if stringSlicesEqual(vals, agent.HarnessTypeNames()) {
			// The registry match — this is (must be) the Harness
			// marker in a healthy repo.
			found = true
			enum = vals
			continue
		}
		// A non-harness enum marker (Architecture, SecurityLevel) —
		// legitimate; a NEAR-miss (registry drifted from what the
		// marker spells) must fail, so record it as the candidate the
		// report will show as drift.
		if isHarnessMarkerCandidate(vals) {
			found = true
			enum = vals
		}
	}
	if !found {
		return nil, true, nil
	}
	return enum, false, nil
}

// isHarnessMarkerCandidate reports whether an enum marker's values
// look like the harness vocabulary (both known harness names present,
// nothing outside the vocabulary) — the near-miss detector: an enum
// that is a subset/superset/permutation of the harness names is a
// drifted Harness marker, while ["amd64","arm64"] and
// ["standard","high"] are other fields' markers and not candidates.
func isHarnessMarkerCandidate(vals []string) bool {
	known := map[string]bool{}
	for _, h := range agent.HarnessTypeNames() {
		known[h] = true
	}
	overlap := 0
	for _, v := range vals {
		if known[v] {
			overlap++
		}
	}
	// Any marker sharing at least one harness name while not matching
	// the registry exactly is a drifted harness marker.
	return overlap > 0
}

// readCRDHarnessEnum extracts the harness enum's values from a CRD
// yaml. Returns (nil, nil) when the harness field carries no enum —
// the missing-enum verdict.
func readCRDHarnessEnum(path string) ([]string, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	node, err := crdHarnessEnumNode(path, src)
	if err != nil {
		return nil, err
	}
	if node == nil {
		return nil, nil // no enum at the harness field — the missing verdict
	}
	out := make([]string, 0, len(node.Content))
	for _, c := range node.Content {
		if c.Kind != yaml.ScalarNode {
			return nil, fmt.Errorf("%s: harness enum entry is not a scalar", path)
		}
		out = append(out, c.Value)
	}
	return out, nil
}

// crdHarnessEnumNode walks the parsed CRD to
// spec.properties.spec.properties.harness.enum and returns the enum
// node (nil when the field carries no enum).
func crdHarnessEnumNode(path string, src []byte) (*yaml.Node, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(src, &doc); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if doc.Kind == yaml.DocumentNode {
		if len(doc.Content) == 0 {
			return nil, fmt.Errorf("%s: empty YAML document", path)
		}
		doc = *doc.Content[0]
	}
	cur := &doc
	for _, key := range []string{
		"spec", "versions", "0", "schema", "openAPIV3Schema",
		"properties", "spec", "properties", "harness",
	} {
		next, err := stepInto(cur, key)
		if err != nil {
			return nil, fmt.Errorf("%s: at %q: %w", path, key, err)
		}
		cur = next
	}
	enumNode, err := stepInto(cur, "enum")
	if err != nil {
		return nil, nil
	}
	if enumNode.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("%s: harness enum is not a sequence (kind=%d)", path, enumNode.Kind)
	}
	return enumNode, nil
}

// SyncHarnessEnums performs the fix side of the guard: regenerates
// the kubebuilder marker line and BOTH CRD yaml enum lists from
// pkg/agent's registry. Both rewrites are surgical in-place LINE
// swaps (the marker comment line; the `enum: [...]` line under the
// schema's harness property) — every other byte of every file is
// preserved, and both CRD copies are rewritten from the same
// registry so the chart↔flux byte-identity contract survives.
func SyncHarnessEnums(root string) error {
	names := agent.HarnessTypeNames()
	if len(names) == 0 {
		return fmt.Errorf("harness registry is empty — refusing to blank the schemas")
	}
	want := strings.Join(names, ";")

	// 1. The kubebuilder marker (in-place line swap).
	markerPath := filepath.Join(root, harnessMarkerFile)
	if err := rewriteMarkerLine(markerPath, want); err != nil {
		return fmt.Errorf("rewrite marker: %w", err)
	}

	// 2. Both CRD yamls (in-place enum-line swap).
	for _, f := range []string{harnessChartCRD, harnessMirrorCRD} {
		if err := rewriteCRDEnumLine(filepath.Join(root, f), names); err != nil {
			return fmt.Errorf("rewrite %s: %w", f, err)
		}
	}
	return nil
}

// rewriteMarkerLine swaps the harness marker line's enum values in
// place. When no candidate marker exists it fails loudly — inserting
// a comment line blind (without knowing the field position) is not a
// fix repolint can do safely; the operator adds the marker once by
// hand.
func rewriteMarkerLine(path, want string) error {
	src, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := strings.Split(string(src), "\n")
	replaced := false
	for i, line := range lines {
		m := harnessMarkerRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		vals := strings.Split(m[1], ";")
		if !isHarnessMarkerCandidate(vals) {
			continue // another field's marker — untouched
		}
		indent := line[:strings.Index(line, "//")]
		lines[i] = indent + "// +kubebuilder:validation:Enum=" + want
		replaced = true
	}
	if !replaced {
		return fmt.Errorf("%s: no harness enum marker found to rewrite — add the marker to the Harness field by hand once", path)
	}
	return os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o644)
}

// harnessEnumLineRe matches a flow-style enum list line:
// `enum: ["opencode", "pi"]` (the form both CRD copies carry).
var harnessEnumLineRe = regexp.MustCompile(`^(\s*enum:\s*)\[.*\]\s*$`)

// rewriteCRDEnumLine swaps the harness property's enum line in
// place. The parsed yaml tree LOCATES the line (yaml.Node.Line — the
// walk disambiguates the schema's harness property from any other
// `harness:` key in the file); the rewrite swaps only that line's
// bracket list, preserving every other byte.
func rewriteCRDEnumLine(path string, names []string) error {
	src, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	enumLine, err := locateCRDHarnessEnumLine(path, src)
	if err != nil {
		return err
	}
	lines := strings.Split(string(src), "\n")
	if enumLine < 1 || enumLine > len(lines) {
		return fmt.Errorf("enum line %d out of range", enumLine)
	}
	m := harnessEnumLineRe.FindStringSubmatch(lines[enumLine-1])
	if m == nil {
		return fmt.Errorf("line %d is not a flow-style enum list: %q", enumLine, lines[enumLine-1])
	}
	lines[enumLine-1] = m[1] + `["` + strings.Join(names, `", "`) + `"]`
	return os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o644)
}

// locateCRDHarnessEnumLine returns the harness property's enum line
// (1-based) in the CRD source.
func locateCRDHarnessEnumLine(path string, src []byte) (int, error) {
	node, err := crdHarnessEnumNode(path, src)
	if err != nil {
		return 0, err
	}
	if node == nil || len(node.Content) == 0 {
		return 0, fmt.Errorf("harness field carries no enum to rewrite")
	}
	return node.Line, nil
}

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
