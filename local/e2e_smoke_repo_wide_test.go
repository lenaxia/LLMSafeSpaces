// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package local_test

// Repo-wide ExecuteSmoke closure (Refs #1474 r6, #1480): every
// nightly-registered harness script runs under the shared shims and
// must produce a ROW VERDICT — the die marker (✗) with a non-zero
// exit, or its green gate — never a runtime abort (unbound variable,
// missing command) and never a webhook-secret leak. Under the generic
// shim surface these scripts die on semantic row assertions, which is
// exactly the deterministic outcome the smoke pins: the property under
// test is that the harness EXECUTES its rows, not that a fake cluster
// satisfies them. (1342 is sequenced after #1478 and is not covered
// here.) Constructing this suite surfaced one more corpse of the #1474
// r4 class — 1455 carried the same never-executable api() — fixed by
// applying the already-ruled no-subshell contract.

import (
	"strings"
	"testing"
)

func TestHarnessExecuteSmoke_RepoWide(t *testing.T) {
	if testing.Short() {
		t.Skip("execution smokes spawn ~hundreds of shim processes")
	}
	// depthMarker pins HOW FAR each script executes before its shim-
	// driven row death (the r1 review's finding: any-depth ✗ deaths
	// accepted regressions — a broken shared lib or a deleted shim rule
	// moved the death earlier and the suite stayed green). Each marker
	// is the last deterministic pre-death row boundary observed under
	// the shims; combined with the ✗/green gate it proves rows ran.
	tests := []struct {
		name        string
		script      string
		phase       string
		depthMarker string
		greenMarker string
		extraEnv    map[string]string
	}{
		{"test.sh", "test.sh", "Active", "Workspace reached phase=Active", "", nil},
		{"us-68 attachments", "us-68-attachments-e2e.sh", "Active", "both workspaces Active", "all green", nil},
		{"us-70 secret delivery", "us-70-secret-delivery-e2e.sh", "Active", "AC-1 — cold create", "all rows green", map[string]string{
			"SUSPEND_SECONDS": "1", "RESUME_SCALE": "1", "RESUME_SCALE_TIMEOUT_S": "5", "RECONCILE_INTERVAL_S": "1",
		}},
		{"1455 scriptenv", "issue-1455-scriptenv-e2e.sh", "Active", "R2 — http-node", "all rows green", nil},
		{"us-70 revisions", "us-70-revisions-e2e.sh", "Active", "minted an empty token", "revisions suite complete", nil},
		{"dev-preview tunnel", "dev-preview-tunnel-e2e.sh", "Active", "#1333-A: bare port", "ALL LEGS GREEN", nil},
		{"us-63 v2 behavior", "us-63-v2-behavior-e2e.sh", "Active", "starting long turn", "all V2 behavioral assertions PASSED", nil},
		{"us-1500 upload stress", "us-1500-upload-stress-e2e.sh", "Active", "SKIP-DOWN: staging gauges absent", "all rows passed", nil},
		// The born-red pi-chat e2e (#2192): no LLM creds under the
		// shims → the loud-skip green gate AFTER the block gate has
		// executed (R0 create/phase/env-wiring, R1, R2 the five-leg
		// statusz gate). The LLM-knobbed deep traversal + the
		// credential-row call-shape lock live in
		// pi_chat_e2e_script_test.go's own ExecuteSmoke.
		{"pi-chat e2e", "pi-chat-e2e.sh", "Active", "seam-routing block green (5/5 legs)", "SKIP: LLM_BASE_URL", nil},
		// The pi-restart lane (tsk-crimson-tanker-endures). Unarmed, the
		// shims serve no pi catalog, so it dies at P0 after the harness
		// start; the armed full P0–P6 traversal and its must-fail rows
		// live in pi_restart_e2e_script_test.go's ExecuteSmoke.
		{"pi-restart e2e", "pi-restart-e2e.sh", "Active", "P0 — pi is offered by default", "P0–P6 green", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			combined, exitVal := runScriptUnderShims(t, tt.script, tt.phase, tt.extraEnv)
			assertSmokeTraversal(t, tt.script, combined, exitVal, "✗", tt.greenMarker)
			if !strings.Contains(combined, tt.depthMarker) {
				t.Fatalf("%s died before its pinned traversal depth (%q) — a shared lib or shim rule regression moved the death point:\n%s", tt.script, tt.depthMarker, smokeTail(combined))
			}
		})
	}
}
