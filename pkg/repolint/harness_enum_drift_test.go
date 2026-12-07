// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package repolint

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// harnessEnumFixture builds a minimal repo tree carrying the three
// enum sites: the Go types file with the kubebuilder marker, and the
// two CRD yaml copies. marker / chartEnum / mirrorEnum are the enum
// values each site spells (nil = omit the site's enum).
func harnessEnumFixture(t *testing.T, marker, chartEnum, mirrorEnum []string) string {
	t.Helper()
	root := t.TempDir()

	markerLine := ""
	if marker != nil {
		markerLine = "\t// +kubebuilder:validation:Enum=" + strings.Join(marker, ";") + "\n"
	}
	types := "package v1\n\ntype WorkspaceSpec struct {\n" + markerLine +
		"\tHarness string `json:\"harness,omitempty\"`\n}\n"
	if err := os.MkdirAll(filepath.Join(root, filepath.Dir(harnessMarkerFile)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, harnessMarkerFile), []byte(types), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, f := range []string{harnessChartCRD, harnessMirrorCRD} {
		if err := os.MkdirAll(filepath.Join(root, filepath.Dir(f)), 0o755); err != nil {
			t.Fatal(err)
		}
		enum := chartEnum
		if f == harnessMirrorCRD {
			// nil mirrorEnum = the site's enum omitted entirely (the
			// missing-enum verdict), not "inherit the chart".
			enum = mirrorEnum
		}
		if err := os.WriteFile(filepath.Join(root, f), []byte(harnessCRDFixture(enum)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// harnessCRDFixture renders a minimal Workspace CRD with the given
// harness enum (nil = no enum key at the harness property).
func harnessCRDFixture(enum []string) string {
	enumLine := ""
	if enum != nil {
		enumLine = "                  enum: [\"" + strings.Join(enum, "\", \"") + "\"]\n"
	}
	return "apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\n" +
		"metadata:\n  name: workspaces.llmsafespaces.dev\nspec:\n  versions:\n" +
		"    - name: v1\n      schema:\n        openAPIV3Schema:\n          properties:\n" +
		"            spec:\n              properties:\n                harness:\n" +
		"                  type: string\n" + enumLine
}

func TestHarnessEnumDrift_AllSitesMatchRegistry_OK(t *testing.T) {
	names := harnessFixtureNames(t)
	root := harnessEnumFixture(t, names, names, names)
	rep, err := HarnessEnumDriftCheck(root)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !rep.OK() {
		t.Fatalf("expected OK, got:\n%s", rep.String())
	}
}

func TestHarnessEnumDrift_RegistryAdditionWithoutSchemaBump_Fails(t *testing.T) {
	// The registry-addition shape: a harness entry landed in
	// pkg/agent's registry without the schema sites following — from
	// the check's side every schema site spells a stale SUBSET of the
	// vocabulary (the overlap marks them as harness enums, the
	// mismatch as drift). This is the born-red pin for the guard
	// itself: the exact PR shape (entry without `make
	// sync-harness-enum`) it exists to catch.
	names := harnessFixtureNames(t) // ["opencode","pi"] from the real registry
	if len(names) != 2 {
		t.Fatalf("fixture assumes the two-harness registry; got %v", names)
	}
	stale := names[:1] // the registry minus its newest entry
	root := harnessEnumFixture(t, stale, stale, stale)
	rep, err := HarnessEnumDriftCheck(root)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rep.OK() {
		t.Fatal("expected drift failure: schema sites behind the registry")
	}
	if !stringSlicesEqual(rep.Registry, names) {
		t.Fatalf("registry side must read the real vocabulary, got %v", rep.Registry)
	}
	if rep.String() == "(ok)" {
		t.Fatal("expected a rendered failure report")
	}
}

func TestHarnessEnumDrift_MarkerDrift_Fails(t *testing.T) {
	names := harnessFixtureNames(t)
	root := harnessEnumFixture(t, []string{names[0]}, names, names)
	rep, err := HarnessEnumDriftCheck(root)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rep.OK() {
		t.Fatal("expected failure: marker enum drifts from the registry")
	}
	if stringSlicesEqual(rep.Marker, rep.Registry) {
		t.Fatalf("report must surface the drifted marker value, got %v", rep.Marker)
	}
}

func TestHarnessEnumDrift_ChartEnumDrift_Fails(t *testing.T) {
	names := harnessFixtureNames(t)
	root := harnessEnumFixture(t, names, append(names, "gustav"), names)
	rep, err := HarnessEnumDriftCheck(root)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rep.OK() {
		t.Fatal("expected failure: chart CRD enum drifts from the registry")
	}
}

func TestHarnessEnumDrift_MirrorEnumDrift_Fails(t *testing.T) {
	names := harnessFixtureNames(t)
	root := harnessEnumFixture(t, names, names, []string{"opencode", "pi", "stale"})
	rep, err := HarnessEnumDriftCheck(root)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rep.OK() {
		t.Fatal("expected failure: mirror enum drift")
	}
	// The file is NOT missing (a version carries the harness enum) —
	// the per-version drift line names the file and version.
	found := false
	for _, d := range rep.CRDVersionDrift {
		if strings.Contains(d, harnessMirrorCRD) && strings.Contains(d, "stale") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected the mirror's stale enum in CRDVersionDrift, got %v (CRD=%v)", rep.CRDVersionDrift, rep.CRD)
	}
	// The enum-missing verdict: a harness property with NO enum is a
	// per-version drift line now (the versions[0] hardcode could not
	// see it), not a file-level missing.
	root = harnessEnumFixture(t, names, names, nil)
	rep, err = HarnessEnumDriftCheck(root)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rep.OK() {
		t.Fatal("expected failure: mirror harness property carries no enum")
	}
	found = false
	for _, d := range rep.CRDVersionDrift {
		if strings.Contains(d, harnessMirrorCRD) && strings.Contains(d, "no enum") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected the mirror's no-enum line in CRDVersionDrift, got %v", rep.CRDVersionDrift)
	}
}

// TestHarnessEnumDrift_SecondVersionDrift_Fails pins the review
// finding-3 hole: the guard reads EVERY served version — a stale
// enum on a non-first version is drift even when versions[0] matches
// (the apiserver validates against each served version's schema).
func TestHarnessEnumDrift_SecondVersionDrift_Fails(t *testing.T) {
	names := harnessFixtureNames(t)
	root := harnessEnumFixture(t, names, names, names)

	// Two served versions under `versions:`: v1 matching, v1beta1
	// stale. The sequence item block is everything from the first
	// `    - name:` line.
	fresh := harnessCRDFixture(names)
	stale := harnessCRDFixture([]string{"opencode"})
	idx := strings.Index(fresh, "    - name: v1")
	if idx < 0 {
		t.Fatalf("fixture shape changed: no sequence item found")
	}
	head := fresh[:idx]
	item := fresh[idx:]
	staleItem := strings.Replace(stale[idx:], "name: v1\n", "name: v1beta1\n", 1)
	twoVersions := head + item + staleItem

	path := filepath.Join(root, harnessChartCRD)
	if err := os.WriteFile(path, []byte(twoVersions), 0o644); err != nil {
		t.Fatal(err)
	}

	rep, err := HarnessEnumDriftCheck(root)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rep.OK() {
		t.Fatal("expected failure: the second served version's stale enum must not hide behind a matching first version")
	}
	found := false
	for _, d := range rep.CRDVersionDrift {
		if strings.Contains(d, harnessChartCRD+"@v1beta1") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected v1beta1 in CRDVersionDrift, got %v", rep.CRDVersionDrift)
	}
}

func TestSyncHarnessEnums_RewritesAllSitesFromRegistry(t *testing.T) {
	names := harnessFixtureNames(t)
	stale := []string{"opencode"} // the pre-third-harness schema
	root := harnessEnumFixture(t, stale, stale, stale)

	if err := SyncHarnessEnums(root); err != nil {
		t.Fatalf("sync failed: %v", err)
	}

	// The sync regenerates every site from the registry — and nothing
	// else in the files changes (the surgical line-swap contract).
	rep, err := HarnessEnumDriftCheck(root)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !rep.OK() {
		t.Fatalf("expected OK after sync, got:\n%s", rep.String())
	}

	typesRaw, err := os.ReadFile(filepath.Join(root, harnessMarkerFile))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(typesRaw), "+kubebuilder:validation:Enum="+strings.Join(names, ";")) {
		t.Fatalf("marker not regenerated:\n%s", typesRaw)
	}
	chartRaw, err := os.ReadFile(filepath.Join(root, harnessChartCRD))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(chartRaw), "enum: [\""+strings.Join(names, "\", \"")+"\"]") {
		t.Fatalf("chart enum not regenerated:\n%s", chartRaw)
	}
	mirrorRaw, err := os.ReadFile(filepath.Join(root, harnessMirrorCRD))
	if err != nil {
		t.Fatal(err)
	}
	if string(chartRaw) != string(mirrorRaw) {
		t.Fatal("chart and mirror must stay byte-identical after sync")
	}
	// Surgical: the bytes OUTSIDE the swapped lines are untouched.
	if !strings.Contains(string(chartRaw), "name: workspaces.llmsafespaces.dev") {
		t.Fatal("sync must not disturb the rest of the CRD")
	}
}

// harnessFixtureNames returns the real registry's names — the tests
// are registry-relative so they hold for any vocabulary size (a third
// entry flips the fixture checks' expectations honestly).
func harnessFixtureNames(t *testing.T) []string {
	t.Helper()
	names := agent.HarnessTypeNames()
	if len(names) < 2 {
		t.Fatalf("registry must carry at least two harnesses for the fixture; got %v", names)
	}
	return names
}

// TestSyncHarnessEnums_ToleratesMissingMirror pins the review
// finding-5 fix: with the flux mirror absent (fresh checkout / a
// brand-new chart), the harness-enum sync still succeeds on the
// marker + chart — the flux-sync step that follows in the make
// target recreates the mirror from the synced chart, so
// `make sync-harness-enum` self-heals in one invocation.
func TestSyncHarnessEnums_ToleratesMissingMirror(t *testing.T) {
	names := harnessFixtureNames(t)
	stale := []string{"opencode"}
	root := harnessEnumFixture(t, stale, stale, stale)
	if err := os.Remove(filepath.Join(root, harnessMirrorCRD)); err != nil {
		t.Fatal(err)
	}
	if err := SyncHarnessEnums(root); err != nil {
		t.Fatalf("sync must tolerate the absent mirror (flux-sync recreates it): %v", err)
	}
	// The marker + chart WERE regenerated.
	typesRaw, err := os.ReadFile(filepath.Join(root, harnessMarkerFile))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(typesRaw), "+kubebuilder:validation:Enum="+strings.Join(names, ";")) {
		t.Fatalf("marker not regenerated:\n%s", typesRaw)
	}
	chartRaw, err := os.ReadFile(filepath.Join(root, harnessChartCRD))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(chartRaw), "enum: [\""+strings.Join(names, "\", \"")+"\"]") {
		t.Fatalf("chart enum not regenerated:\n%s", chartRaw)
	}
	// The mirror stays absent (the flux step's job).
	if _, err := os.Stat(filepath.Join(root, harnessMirrorCRD)); !os.IsNotExist(err) {
		t.Fatal("the mirror must stay absent — flux-sync recreates it, not this sync")
	}
}
