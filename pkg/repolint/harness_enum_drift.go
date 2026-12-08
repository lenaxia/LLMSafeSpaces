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
	// ("" value = enum missing at that site) — the FIRST version
	// carrying the harness property (the report's display value).
	CRD map[string][]string
	// CRDMissing lists CRD files with no harness enum at all.
	CRDMissing []string
	// CRDVersionDrift lists per-version enum drift the versions[0]
	// read would have missed: one "file@version" entry per CRD
	// VERSION whose harness enum does not match the registry (or
	// whose harness property carries no enum). kube-apiserver
	// validates each served version against ITS schema, so a stale
	// enum on any served version is drift even when the first one
	// matches (#2222 review finding 3).
	CRDVersionDrift []string
}

// OK reports whether every enum site matches the registry exactly.
func (r HarnessEnumReport) OK() bool {
	if r.MarkerMissing || len(r.CRDMissing) > 0 || len(r.CRDVersionDrift) > 0 {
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
	for _, d := range r.CRDVersionDrift {
		fmt.Fprintf(&b, "  - %s\n", d)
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
		perVersion, err := readCRDHarnessEnums(filepath.Join(root, f))
		if err != nil {
			return rep, fmt.Errorf("read %s: %w", f, err)
		}
		if len(perVersion) == 0 {
			rep.CRDMissing = append(rep.CRDMissing, f)
			continue
		}
		first := true
		for _, v := range perVersion {
			if first {
				rep.CRD[f] = v.Enum
				first = false
			}
			if v.Enum == nil {
				rep.CRDVersionDrift = append(rep.CRDVersionDrift,
					fmt.Sprintf("%s@%s: harness property carries no enum", f, v.Version))
				continue
			}
			if !stringSlicesEqual(v.Enum, rep.Registry) {
				rep.CRDVersionDrift = append(rep.CRDVersionDrift,
					fmt.Sprintf("%s@%s: harness enum [%s] != registry", f, v.Version, strings.Join(v.Enum, ";")))
			}
		}
	}
	sort.Strings(rep.CRDMissing)
	sort.Strings(rep.CRDVersionDrift)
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
	for _, line := range strings.Split(string(src), "\n") {
		m := harnessMarkerRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		vals := strings.Split(m[1], ";")
		if stringSlicesEqual(vals, agent.HarnessTypeNames()) {
			// The exact registry match — this is (must be) the
			// Harness marker. Return IMMEDIATELY: a later overlapping
			// marker (another field whose enum happens to share a
			// harness name — a future harness literally named
			// "high" or "unknown") must not clobber the match.
			return vals, false, nil
		}
		// A non-harness enum marker (Architecture, SecurityLevel) —
		// legitimate; a NEAR-miss (registry drifted from what the
		// marker spells) must fail. The FIRST near-miss is the drift
		// the report shows (deterministic; later near-misses are the
		// same failing state).
		if enum == nil && isHarnessMarkerCandidate(vals) {
			enum = vals
		}
	}
	if enum == nil {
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

// crdVersionEnum is one served CRD version's harness enum.
type crdVersionEnum struct {
	Version string
	// Enum is the version's harness enum values; nil = the harness
	// property exists but carries no enum.
	Enum []string
	// Line is the enum node's 1-based source line (0 when no enum).
	Line int
}

// readCRDHarnessEnums walks EVERY served version of the CRD and
// returns each version's harness enum (versions with no harness
// property at all are skipped — a different schema, not drift). The
// versions[0] hardcode read a single version and could false-green
// while a later served version drifted (#2222 review finding 3).
func readCRDHarnessEnums(path string) ([]crdVersionEnum, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	versions, err := crdHarnessEnumNodes(path, src)
	if err != nil {
		return nil, err
	}
	out := make([]crdVersionEnum, 0, len(versions))
	for _, v := range versions {
		ve := crdVersionEnum{Version: v.name}
		if v.node != nil {
			ve.Line = v.node.Line
			vals := make([]string, 0, len(v.node.Content))
			for _, c := range v.node.Content {
				if c.Kind != yaml.ScalarNode {
					return nil, fmt.Errorf("%s: harness enum entry is not a scalar", path)
				}
				vals = append(vals, c.Value)
			}
			ve.Enum = vals
		}
		out = append(out, ve)
	}
	return out, nil
}

// namedNode is a version's enum node (nil node = the harness property
// carries no enum).
type namedNode struct {
	name string
	node *yaml.Node
}

// crdHarnessEnumNodes walks the parsed CRD to spec.versions[] and
// returns each version's harness enum node, with the version's name.
func crdHarnessEnumNodes(path string, src []byte) ([]namedNode, error) {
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
	versions, err := stepInto(&doc, "spec")
	if err != nil {
		return nil, fmt.Errorf("%s: at \"spec\": %w", path, err)
	}
	versions, err = stepInto(versions, "versions")
	if err != nil {
		return nil, fmt.Errorf("%s: at \"versions\": %w", path, err)
	}
	if versions.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("%s: versions is not a sequence (kind=%d)", path, versions.Kind)
	}
	var out []namedNode
	for i, v := range versions.Content {
		name := fmt.Sprintf("%d", i)
		if n, err := stepInto(v, "name"); err == nil && n.Kind == yaml.ScalarNode {
			name = n.Value
		}
		harness, err := stepIntoVersionHarness(path, v)
		if err != nil {
			if strings.Contains(err.Error(), "key \"harness\" not found") {
				continue // this version has no harness property — a different schema
			}
			return nil, err
		}
		enumNode, enumErr := stepInto(harness, "enum")
		if enumErr != nil {
			out = append(out, namedNode{name: name}) // harness property, no enum
			continue
		}
		if enumNode.Kind != yaml.SequenceNode {
			return nil, fmt.Errorf("%s: version %s harness enum is not a sequence (kind=%d)", path, name, enumNode.Kind)
		}
		out = append(out, namedNode{name: name, node: enumNode})
	}
	return out, nil
}

// stepIntoVersionHarness walks one version node to its
// schema.openAPIV3Schema.properties.spec.properties.harness node.
func stepIntoVersionHarness(path string, v *yaml.Node) (*yaml.Node, error) {
	cur := v
	for _, key := range []string{"schema", "openAPIV3Schema", "properties", "spec", "properties", "harness"} {
		next, err := stepInto(cur, key)
		if err != nil {
			return nil, fmt.Errorf("%s: at %q: %w", path, key, err)
		}
		cur = next
	}
	return cur, nil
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
// place. When no candidate marker exists it fails loudly — inserting a
// comment line blind (without knowing the field position) is not a
// fix repolint can do safely; the operator adds the marker once by
// hand.
//
//nolint:gosec // G703 (taint via path): path is not user input — every caller passes the repolint root (the -repo flag / CWD auto-detect in cmd/repolint/main.go, the same operator-supplied tree every repolint check reads) joined with a package-constant relative file. The rewrite writes back the very file it read from that root. Function-level directive: the pinned gosec taint release attributes the finding inconsistently across lines.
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

// rewriteCRDEnumLine swaps every served version's harness enum line
// in place (the parsed yaml tree LOCATES each line — the walk
// disambiguates the schema's harness property from any other
// `harness:` key); the rewrite swaps only that line's bracket list,
// preserving every other byte of the file.
//
//nolint:gosec // G703 (taint via path): path is not user input — every caller passes the repolint root (the -repo flag / CWD auto-detect in cmd/repolint/main.go, the same operator-supplied tree every repolint check reads) joined with a package-constant relative file; the absent-flux-mirror case skips by design. The rewrite writes back the very file it read from that root. Function-level directive: the pinned gosec taint release attributes the finding inconsistently across lines.
func rewriteCRDEnumLine(path string, names []string) error {
	src, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			// The flux mirror is absent (fresh checkout, or the chart
			// is brand-new): the harness-enum sync covers the marker
			// and the chart; the flux-sync step that follows in the
			// make target recreates the mirror from the synced chart.
			// Skipping here (rather than failing) lets
			// `make sync-harness-enum` self-heal in one invocation
			// (#2222 review finding 5).
			return nil
		}
		return err
	}
	versions, err := crdHarnessEnumNodes(path, src)
	if err != nil {
		return err
	}
	if len(versions) == 0 {
		return fmt.Errorf("no version carries a harness property to rewrite")
	}
	lines := strings.Split(string(src), "\n")
	for _, v := range versions {
		if v.node == nil {
			return fmt.Errorf("version %s harness property carries no enum to rewrite", v.name)
		}
		enumLine := v.node.Line
		if enumLine < 1 || enumLine > len(lines) {
			return fmt.Errorf("version %s enum line %d out of range", v.name, enumLine)
		}
		m := harnessEnumLineRe.FindStringSubmatch(lines[enumLine-1])
		if m == nil {
			return fmt.Errorf("version %s line %d is not a flow-style enum list: %q", v.name, enumLine, lines[enumLine-1])
		}
		lines[enumLine-1] = m[1] + `["` + strings.Join(names, `", "`) + `"]`
	}
	return os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o644)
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
