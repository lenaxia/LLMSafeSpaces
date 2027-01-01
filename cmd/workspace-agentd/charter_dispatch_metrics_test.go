// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// charter_dispatch_metrics_test.go — the F pin: a charter dispatch
// failure INCREMENTS the counter. The incident ran ~480 failures as
// log-only warns; the pin holds that the class is scrape-able now.
// Driven against a dead seam target (the boot-time agentAddrAtomic
// seam — connection refused inside the send's own dial), so the
// failure path is the real one: the send fails, the warn fires, the
// counter ticks.

import (
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
)

func TestCharterDispatchFailureIncrementsCounter(t *testing.T) {
	// The seam target seam: point the agent address at a dead port for
	// the duration (restored after — the atomic is boot-time state).
	orig := agentAddrAtomic.Load()
	agentAddrAtomic.Store("http://127.0.0.1:1")
	t.Cleanup(func() { agentAddrAtomic.Store(orig) })

	before := testutil.ToFloat64(charterDispatchFailures)

	// Synchronous invocation (the detached goroutine's body): the send
	// fails fast (refused), the warn fires, the counter ticks.
	dispatchAgentMessageDetached(seamClientWithPassword("pw"), "s-storm", "worker", "the charter", "wf", "node", "run-1")

	require.Eventually(t, func() bool {
		return testutil.ToFloat64(charterDispatchFailures) == before+1
	}, 10*time.Second, 50*time.Millisecond,
		"a charter dispatch failure must tick the counter (the storm's invisible leg, made visible)")
}
