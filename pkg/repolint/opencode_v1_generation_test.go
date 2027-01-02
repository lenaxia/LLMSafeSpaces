// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package repolint

import (
	"os"
	"path/filepath"
	"sort"
	"testing"
)

// TestOpencodeV1GenerationCheck_DetectsResurrection: a deleted dispatch
// identifier in non-test Go, a 1.18.x fixture under pkg/agent/opencode
// and a workflow pinning a 1.18.x version are each reported; test files,
// the kept V2-store fixture, CHANGELOG.md and the historical trees are
// exempt.
func TestOpencodeV1GenerationCheck_DetectsResurrection(t *testing.T) {
	dir := t.TempDir()
	latchID := "WithServer" + "Generation"
	binaryEnv := "OPENCODE_V1" + "_BINARY"
	v1Fixture := "sse_events_" + "1_18_35_live.jsonl"
	v119Fixture := "event_store_" + "1_19_5.jsonl"
	v1Recorded := "opencode-provider-" + "recorded.json"
	v2Fixture := "v2_store_keyset_2_5_1.json"
	keptFixture := "v2_messages_" + "1_18_15.json"
	v1Pin := "1" + ".18.35"
	files := map[string]string{
		"pkg/agent/opencode/loopback.go":                    "package opencode\n\nfunc " + latchID + "() {}\n",
		"pkg/agent/opencode/integration_harness.go":         "package opencode\n\nconst env = \"" + binaryEnv + "\"\n",
		"pkg/agent/opencode/loopback_test.go":               "package opencode\n\n// " + latchID + " in a test is not production code\n",
		"pkg/agent/opencode/testdata/" + v1Fixture:          "{}\n",
		"pkg/agent/opencode/testdata/" + v119Fixture:        "{}\n",
		"pkg/agent/opencode/testdata/" + v1Recorded:         "{}\n",
		"pkg/agent/opencode/testdata/" + v2Fixture:          "{}\n",
		"pkg/agent/opencode/testdata/" + keptFixture:        "{}\n",
		"pkg/agent/opencode/testdata/sse_2_4_5_live.json":   "{}\n",
		".github/workflows/ci.yml":                          "env:\n  OPENCODE_VERSION: " + v1Pin + "\n  GO: 1.18.1\n",
		".github/workflows/docs.yml":                        "env:\n  OPENCODE_VERSION: 2.5.1\n",
		"worklogs/0001_w.md":                                latchID + " " + v1Pin + " version\n",
		"worklogs/pkg/agent/opencode/testdata/" + v1Fixture: "{}\n",
		"design/d.go":  "package d\n\nvar _ = \"" + latchID + "\"\n",
		"reports/r.md": latchID + "\n",
		"CHANGELOG.md": "- removed " + latchID + "\n",
	}
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	rep, err := OpencodeV1GenerationCheck(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		".github/workflows/ci.yml:2: opencode 1.18.x version pin",
		"pkg/agent/opencode/integration_harness.go: " + binaryEnv,
		"pkg/agent/opencode/loopback.go: " + latchID,
		"pkg/agent/opencode/testdata/" + v119Fixture + ": 1.x fixture",
		"pkg/agent/opencode/testdata/" + v1Recorded + ": 1.x fixture",
		"pkg/agent/opencode/testdata/" + v1Fixture + ": 1.x fixture",
	}
	got := append([]string(nil), rep.Violations...)
	sort.Strings(got)
	if len(got) != len(want) {
		t.Fatalf("expected %d violations, got %d:\n%v", len(want), len(got), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("violation %d: got %q, want %q (all: %v)", i, got[i], want[i], got)
		}
	}
	if rep.OK() {
		t.Fatal("report with violations must not be OK")
	}
}

// TestOpencodeV1GenerationCheck_RepoTree is the live pin: no opencode
// 1.x generation branch, fixture or version pin is left in the tree.
func TestOpencodeV1GenerationCheck_RepoTree(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	rep, err := OpencodeV1GenerationCheck(root)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK() {
		t.Fatalf("opencode 1.x generation branches present:\n%s", rep.String())
	}
}
