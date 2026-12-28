// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app_test

// Fire-time workspace-target ownership backstop wiring pin (PR #2650,
// orchestrator review note 2). Every engine-level test passes with a nil
// TargetAuthz (unwired test engines skip the backstop), so production
// wiring is pinned here: both engine literals set TargetAuthz, and New()
// fails boot closed via apiwf.RequireTargetAuthz if either is dropped.

import (
	"os"
	"strings"
	"testing"
)

func TestWorkflowEngine_TargetAuthzWired(t *testing.T) {
	raw, err := os.ReadFile("app.go")
	if err != nil {
		t.Skipf("app.go not readable from test cwd: %v", err)
	}
	src := string(raw)
	const wiring = "TargetAuthz: svc.Workspace.(*workspace.Service)"
	for _, lit := range []string{"wfReconciler = &apiwf.Reconciler{", "wfScheduler = &apiwf.Scheduler{"} {
		at := strings.Index(src, lit)
		if at == -1 {
			t.Fatalf("app.go: %q not found — has New() been restructured?", lit)
		}
		end := strings.Index(src[at:], "\n\t\t}\n")
		if end == -1 || !strings.Contains(src[at:at+end], wiring) {
			t.Fatalf("app.go: %q literal lost the fire-time ownership backstop (%q)", lit, wiring)
		}
	}
	if !strings.Contains(src, "apiwf.RequireTargetAuthz(wfReconciler, wfScheduler)") {
		t.Fatal("app.go: New() must assert the engine's TargetAuthz wiring (apiwf.RequireTargetAuthz)")
	}
}
