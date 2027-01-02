// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package repolint

import (
	"os"
	"path/filepath"
	"testing"
)

// TestRetiredDeliveryFlagsCheck_DetectsResurrection: a live file naming a
// retired flag is reported in any file type; CHANGELOG.md and the
// historical trees are exempt.
func TestRetiredDeliveryFlagsCheck_DetectsResurrection(t *testing.T) {
	dir := t.TempDir()
	for _, sub := range []string{"api", "helm", "worklogs", "design", "reports"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	flagEnv := "AGENTD_STATE_" + "AUTHORITY"
	flagValue := "opencodeV2" + "Delivery"
	files := map[string]string{
		filepath.Join("api", "a.go"):         "package api\n// os.Getenv(\"" + flagEnv + "\")\n",
		filepath.Join("helm", "values.yaml"): "api:\n  " + flagValue + ": true\n",
		filepath.Join("worklogs", "w.md"):    flagEnv + " history\n",
		filepath.Join("design", "d.md"):      flagEnv + " history\n",
		filepath.Join("reports", "r.md"):     flagEnv + " history\n",
		"CHANGELOG.md":                       "- removed " + flagEnv + "\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	rep, err := RetiredDeliveryFlagsCheck(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		"api/a.go: " + flagEnv:           true,
		"helm/values.yaml: " + flagValue: true,
	}
	if len(rep.Violations) != len(want) {
		t.Fatalf("expected %d violations, got %v", len(want), rep.Violations)
	}
	for _, v := range rep.Violations {
		if !want[v] {
			t.Fatalf("unexpected violation %q (all: %v)", v, rep.Violations)
		}
	}
}

// TestRetiredDeliveryFlagsCheck_RepoTree is the live pin: the repository
// names the retired delivery flags nowhere outside CHANGELOG.md and the
// historical trees.
func TestRetiredDeliveryFlagsCheck_RepoTree(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	rep, err := RetiredDeliveryFlagsCheck(root)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK() {
		t.Fatalf("retired delivery flags referenced:\n%s", rep.String())
	}
}
