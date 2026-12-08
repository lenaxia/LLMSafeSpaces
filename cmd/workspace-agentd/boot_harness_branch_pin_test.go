// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// boot_harness_branch_pin_test.go — the "zero site-level harness
// branching" pin (#2167): the materialize write stage, the runtime
// writer construction, and the relay injector's model-list source hold
// NO harness key of their own — every harness branch for the
// boot-time config chain lives in boot_harness.go (the ONE
// selection point the AgentConfigWriter ruling names). Layout pins of
// this class follow xdg_config_layer_test.go's source-inspection
// discipline: delete the seam and the pin goes red even though every
// behavioral test still passes.

import (
	"os"
	"strings"
	"testing"
)

// branchCallers names the files whose harness-blindness is pinned, and
// the seam symbol each must delegate to.
var branchCallers = []struct {
	file  string
	seam  string
	notes string
}{
	{"secrets.go", "newMaterializeBootChain", "the materialize write stage receives the chain"},
	{"sidecar_mode.go", "newRuntimeBootConfigWriter", "the sidecar's runtime writer comes from the factory"},
	{"main.go", "newRuntimeBootConfigWriter", "single-container's runtime writer comes from the factory"},
	{"main.go", "newRelayInjectorKit", "the injector's model-list source is harness-keyed via the kit"},
}

// forbiddenBranchSites are the harness-key reads that must NOT appear
// in the pinned callers (a read is allowed only inside boot_harness.go,
// harness_driver.go's key resolver, and the S5 status/loop wiring that
// predates this seam — the config chain's branch is the one being
// pinned here). #2222 gap 1 added the VALIDATED resolver to the
// forbidden set: agentdHarnessType is the branch key in its hardened
// form — a caller reaching for it directly is the same violation.
func forbiddenBranchSites(src string) []string {
	var hits []string
	for _, key := range []string{"harnessIsPi(", "harnessFromEnv(", "agentdHarnessType("} {
		if strings.Contains(src, key) {
			hits = append(hits, key)
		}
	}
	return hits
}

func TestBootConfigChain_HarnessBranchLivesOnlyInBootHarness(t *testing.T) {
	for _, caller := range branchCallers {
		raw, err := os.ReadFile(caller.file)
		if err != nil {
			t.Fatalf("read %s: %v", caller.file, err)
		}
		src := string(raw)
		if !strings.Contains(src, caller.seam) {
			t.Errorf("%s must delegate to %s (%s) — the seam was deleted or moved; revisit this pin",
				caller.file, caller.seam, caller.notes)
		}
		if hits := forbiddenBranchSites(src); len(hits) > 0 {
			// sidecar_mode.go legitimately reads the key ONCE for the S5
			// status/authority wiring (scope 1's surface, not the config
			// chain); pin that the config-chain construction itself is
			// the factory call, which the seam containment above covers.
			if caller.file != "sidecar_mode.go" {
				t.Errorf("%s branches on the harness key directly (%v) — the branch belongs in boot_harness.go, the ONE selection point",
					caller.file, hits)
			}
		}
	}

	// The seam file itself must exist and own the branch.
	raw, err := os.ReadFile("boot_harness.go")
	if err != nil {
		t.Fatalf("boot_harness.go is the ONE harness-selection point and must exist: %v", err)
	}
	// The seam file itself must exist and own the branch. #2222 gap 1
	// hardened the branch form: the arms select through the VALIDATED
	// resolver (agentdHarnessType — registry-checked, typed refusal)
	// rather than the raw pi string test, so the pin accepts either
	// form — the invariant is that the branch lives HERE, at the ONE
	// selection point. A file carrying neither is the regression (the
	// branch moved out).
	if !strings.Contains(string(raw), "agentdHarnessType(") && !strings.Contains(string(raw), "harnessIsPi(") {
		t.Error("boot_harness.go must own the harness branch for the boot config chain (agentdHarnessType( or harnessIsPi( — the ONE selection point)")
	}
}

// TestMaterializeWriteStage_NoInlineOpencodeWriterConstruction pins
// the ruling's other half in the materialize stage: pre_boot_relay.go
// constructs the opencode writer — that construction must now belong
// to the opencode ARM path only (the legacy function is the arm's
// body), and the pi arm must construct the pi writer. The concrete
// pin: runMaterializeCommand itself constructs nothing.
func TestMaterializeWriteStage_NoInlineOpencodeWriterConstruction(t *testing.T) {
	raw, err := os.ReadFile("secrets.go")
	if err != nil {
		t.Fatalf("read secrets.go: %v", err)
	}
	src := string(raw)
	start := strings.Index(src, "func runMaterializeCommand(")
	if start < 0 {
		t.Fatal("runMaterializeCommand not found — layout changed; revisit this pin")
	}
	end := strings.Index(src[start:], "\nfunc ")
	body := src[start : start+end]
	for _, forbidden := range []string{"opencode.NewConfigWriter", "pi.NewConfigWriter", "ensureBootPiConfig", "ensureBootAgentConfig"} {
		if strings.Contains(body, forbidden) {
			t.Errorf("runMaterializeCommand constructs %s inline — the concrete writer belongs behind newMaterializeBootChain (the ONE selection point)",
				forbidden)
		}
	}
}
