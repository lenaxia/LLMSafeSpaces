// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// proxy_usagestream_demotion_test.go — design 0073 lane 4b (issue
// #2151 Option 5, gate-bridge demotion): the usagestream gate's
// session-status bridge RETIRES behind the v3 flip — session
// busy/status truth flows from the presence watcher (the delta leg);
// the bridge keeps its actual D1-B competence (billing, context,
// title, agent-death). BORN RED on pre-lane main: the demotion branch
// does not exist there — the v3-on pin below fails (the bridge
// publishes), and the retained-competence pin's v3-on shape cannot
// even be expressed.

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/services/eventbroker"
	apitypes "github.com/lenaxia/llmsafespaces/api/internal/types"
)

// demotionHarness wires a bridge over a broker with a subscriber.
func demotionHarness(t *testing.T) (*usageBridge, *ProxyHandler, *eventbroker.Subscriber, *eventbroker.UserEventBroker) {
	t.Helper()
	broker := eventbroker.NewUserEventBroker()
	sub, err := broker.SubscribeUser("user-dem")
	require.NoError(t, err)
	broker.RecordWorkspaceOwner("ws-dem", "user-dem")
	t.Cleanup(func() { broker.UnsubscribeUser("user-dem", sub) })
	h := &ProxyHandler{userBroker: broker, logger: &testLogger{}}
	return &usageBridge{h: h}, h, sub, broker
}

func drainDemotion(t *testing.T, sub *eventbroker.Subscriber) []apitypes.WorkspaceSSEEvent {
	t.Helper()
	var out []apitypes.WorkspaceSSEEvent
	for {
		select {
		case evt := <-sub.Ch:
			out = append(out, evt)
		default:
			return out
		}
	}
}

// GB1 (the demotion): behind the v3 flip the bridge's session-status
// leg publishes NOTHING — the watcher owns session.status truth.
func TestUsageBridge_SessionStatusDemotesBehindV3(t *testing.T) {
	b, h, sub, _ := demotionHarness(t)
	h.SetLadderV3(true)

	b.SessionStatusWithInternal("ws-dem", "ses-dem", "int-dem", true)
	b.SessionStatus("ws-dem", "ses-dem", false)
	assert.Empty(t, drainDemotion(t, sub), "v3-on: the gate bridge no longer emits session.status — truth flows from the watcher")
}

// GB2 (flag-off parity): v3-off keeps today's emission verbatim — the
// busy/idle translation and the additive internal id ride as before.
func TestUsageBridge_SessionStatusFlagOffKeepsTodayEmission(t *testing.T) {
	b, _, sub, _ := demotionHarness(t)
	// v3 stays off (the zero value — the parity default).

	b.SessionStatusWithInternal("ws-dem", "ses-dem", "int-dem", true)
	evts := drainDemotion(t, sub)
	require.Len(t, evts, 1)
	assert.Equal(t, "session.status", evts[0].Type)
	assert.Equal(t, "busy", evts[0].Status)
	assert.Equal(t, "ws-dem", evts[0].WorkspaceID)
	data, ok := evts[0].Data.(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "int-dem", data["internal_session_id"], "the additive harness id rides as today")
}

// GB3 (the retained competence): the demotion keeps the bridge's
// actual legs — agent death still fans out under BOTH flag states.
func TestUsageBridge_AgentDeathStaysBehindBothFlags(t *testing.T) {
	for _, on := range []bool{false, true} {
		b, h, sub, _ := demotionHarness(t)
		h.SetLadderV3(on)

		b.AgentDied("ws-dem")
		evts := drainDemotion(t, sub)
		require.Len(t, evts, 1, "agent death survives the demotion (flag on=%v)", on)
		assert.Equal(t, "agent_died", evts[0].Type)
	}
}

// GB4 (the retained competence, the write legs): context/title
// routing survives the demotion — ContextUsedWithInternal still keys
// the row by the harness id (a no-index handler is a no-op, the
// pre-wiring shape; the pin pins the NO-PANIC contract under the
// flag, the write routing itself is pinned in the 1817 suites).
func TestUsageBridge_WriteLegsSurviveDemotion(t *testing.T) {
	b, h, _, _ := demotionHarness(t)
	h.SetLadderV3(true)

	assert.NotPanics(t, func() {
		b.ContextUsedWithInternal("ws-dem", "ses-dem", "int-dem", 42)
		b.SessionTitle("ws-dem", "ses-dem", "t", "")
	})
}
