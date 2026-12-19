// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package ssereconnect

// ssereconnect_entry_test.go — the go-test entry for the B6 suite: the
// tier lanes' -run selectors key on this name (TestHarnessSSEReconnect-
// BusyTruth); it runs HarnessSSEReconnectBusyTruth, the suite the
// contract §6 column wires into harness-behavior-tier2/3.

import (
	"strings"
	"testing"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/tests/harness/localspawn"
)

// TestHarnessSSEReconnectBusyTruth runs the full B6 suite: the 5-cycle
// matrix, the replay-ordering leg, the reconnect storm, the resync leg,
// the torn-frame leg, and the tier-2/3 real-LLM legs (skipped loudly
// without credentials).
func TestHarnessSSEReconnectBusyTruth(t *testing.T) {
	HarnessSSEReconnectBusyTruth(t)
}

// localSpawn is the LOCAL-SPAWN mode's opencode server, resolved by the
// hook below before the real legs run (nil = pod mode). The legs read
// it through harnessEndpoint/buildHandleAdapter — the pod-mode paths
// are byte-identical when it is nil.
var localSpawn *localspawn.Server

// The tier-2/3 hook wiring: the adapter legs' construction imports the
// adapter implementations (pkg/agent/{pi,opencode}) — legitimate ONLY
// in test files (the agent-import boundary, Epic 65 US-65.6). The init
// wires them into the suite's real-llm arm so the go-test entry runs
// the full tree, tiers included.
//
// The lane mode (the LOCAL-SPAWN contract, tests/harness/localspawn):
// SSERECONNECT_HARNESS_SPAWN ∈ {local, pod}; unset resolves LOCAL when
// neither pod endpoint env is set, POD when one is. The ABI leg stays
// pod-only in the local mode (typed loud skip naming the platform
// piece): the ABI plane is the agentd boot's authority + tracker +
// admitter wiring — the platform process, not the bare harness binary.
func init() {
	realLLMLegsHook = func(t *testing.T) {
		mode, merr := localspawn.ResolveMode("SSERECONNECT",
			"SSERECONNECT_HARNESS_BASE_URL", "SSERECONNECT_AGENTD_ABI_URL")
		if merr != nil {
			t.Fatal(merr)
		}
		if mode == localspawn.ModeLocal {
			// The credential gate BEFORE the spawn (typed, loud): the
			// local mode writes the spawned harness's provider config
			// from the credential pattern — absent credentials skip the
			// real legs, never spawn a model-blind harness.
			if missing := localspawn.MissingCredentials(); len(missing) > 0 {
				t.Skipf("SKIP (typed, loud — the LOCAL-SPAWN mode is the resolved lane): missing %s — the local mode spawns the harness and writes its provider config from the local/test.sh pattern; a SKIP is never a pass (§5 rule 5)", strings.Join(missing, ", "))
			}
			localSpawn = localspawn.OpenCode(t)
		}
		for _, h := range RegistryHandles() {
			h := h
			t.Run("adapter/"+string(h.ID), func(t *testing.T) {
				if localSpawn != nil && h.ID != agent.AgentTypeOpenCode {
					t.Skipf("SKIP (typed, loud — the LOCAL-SPAWN mode is active): the local mode boots the opencode harness; the %s adapter's loopback surface is the supervise-pi bridge (the platform process) — pod mode on a %s pod serves it", h.ID, h.ID)
				}
				runRealLLMReconnectLeg(t, h)
			})
		}
		t.Run("agentd-abi", func(t *testing.T) {
			if localSpawn != nil {
				t.Skip("SKIP (typed, loud — the LOCAL-SPAWN mode is active): the agentd-ABI plane is the agentd boot's authority + tracker + admitter wiring (the platform process — the projection's event feed and the keyed admission ride the pod's own agentd); the local mode boots the harness plane only — pod mode serves the ABI on :4097 (a SKIP is never a pass)")
			}
			runRealLLMABIDriveLeg(t)
		})
	}
}
