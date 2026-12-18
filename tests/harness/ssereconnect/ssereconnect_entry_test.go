// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package ssereconnect

// ssereconnect_entry_test.go — the go-test entry for the B6 suite: the
// tier lanes' -run selectors key on this name (TestHarnessSSEReconnect-
// BusyTruth); it runs HarnessSSEReconnectBusyTruth, the suite the
// contract §6 column wires into harness-behavior-tier2/3.

import "testing"

// TestHarnessSSEReconnectBusyTruth runs the full B6 suite: the 5-cycle
// matrix, the replay-ordering leg, the reconnect storm, the resync leg,
// the torn-frame leg, and the tier-2/3 real-LLM legs (skipped loudly
// without credentials).
func TestHarnessSSEReconnectBusyTruth(t *testing.T) {
	HarnessSSEReconnectBusyTruth(t)
}

// The tier-2/3 hook wiring: the adapter legs' construction imports the
// adapter implementations (pkg/agent/{pi,opencode}) — legitimate ONLY
// in test files (the agent-import boundary, Epic 65 US-65.6). The init
// wires them into the suite's real-llm arm so the go-test entry runs
// the full tree, tiers included.
func init() {
	realLLMLegsHook = func(t *testing.T) {
		for _, h := range RegistryHandles() {
			t.Run("adapter/"+string(h.ID), func(t *testing.T) {
				runRealLLMReconnectLeg(t, h)
			})
		}
		t.Run("agentd-abi", runRealLLMABIDriveLeg)
	}
}
