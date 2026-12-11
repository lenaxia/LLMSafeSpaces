// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/services/eventbroker"
	"github.com/lenaxia/llmsafespaces/api/internal/services/wsstate"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// inbox_zombie_2155_test.go — the #2155 born-red pins (the D4 finding of
// the state-truth audit): every HARNESS-side ask resolution — the #2127
// deny bound, the turn-end/lease-diff cleanup, the agentd-side Act
// answer — folds an INPUT_RESOLVED frame that agentd fans out to the
// API's usagestream consumer. The bridge (usageBridge.InputResolved*)
// consumed those frames as SSE publications ONLY: the resolved event
// cleared the pill in CONNECTED tabs while the inbox record stayed
// PENDING in redis for the full 24h TTL, and every browser SSE
// reconnect (emitInboxOnlyRecords) re-presented it as whileAway — the
// live-reported (?) on sessions with nothing pending (the two audit
// cases: tropical-lobster-rushes, thematic-sodium-folds — both deny
// bounded during the flaky provider period, never terminalized).
//
// Red discipline: every pin here is born RED on the pre-fix tree — the
// record stays pending and the reconnect flight re-presents it. The fix
// is the inbox terminalize call wired into InputResolvedWithInternal
// (proxy_usagestream.go). The agentd legs that produce these frames are
// pinned on their own side (permission_ask_bound_test.go, lease_test.go,
// resolve_absence_test.go); these pins own the API-side consumption —
// the seam the audit found silent.

// denyBoundResolutionShape is the bridge call exactly as the deny
// bound's resolution produces it: the #2127 arm forwards reject through
// actAnswer, the harness folds INPUT_RESOLVED (or the 404 resolves by
// absence), agentd fans the frame out, the consumer emits the bridge
// call with the wire session id and the ask id — NO human answer
// anywhere in the shape.
func TestInbox_Zombie_DenyBoundResolution_TerminalizesAndDoesNotRepresent(t *testing.T) {
	h, in, _, _ := newInboxBackend(t)
	h.state().SetWorkspaceConfig(context.Background(), "ws-1", wsstate.Config{})
	h.adapter = &mockAdapter{
		listPendingFn: func(_ context.Context, _, _, _ string) ([]session.InputRequest, error) {
			return nil, nil
		},
	}

	// The consumer's bridge is a singleton in production — the kinds map
	// (the resolved event's wire type) survives across the ask and its
	// resolution. One instance for the whole pin.
	b := &usageBridge{h: h}

	// The ask surfaces while a browser is connected: the live doorbell
	// (agent.permission) AND the inbox record (#1313) — the (?) is
	// legitimate right now.
	b.InputRequested("ws-1", inboxAbiPermission("per_deny", "ses_worker"))
	got, err := in.List(context.Background(), "ws-1", "ses_worker")
	require.NoError(t, err)
	require.Len(t, got, 1, "precondition: the ask recorded pending")

	// Ten minutes pass with no human answer; the deny bound resolves
	// the ask; the frame reaches the bridge.
	userSub, _ := h.userBroker.SubscribeUser("user-1")
	defer h.userBroker.UnsubscribeUser("user-1", userSub)
	b.InputResolved("ws-1", "ses_worker", "per_deny")

	// The clear-every-tab leg is unchanged: connected tabs still get the
	// resolved SSE event.
	resolved := recvTypeWithTimeout(t, userSub, "agent.permission.resolved")
	assert.Equal(t, "per_deny", resolved.RequestID)

	// THE PIN: the inbox record terminalized with the resolution — it
	// must not survive as a pending zombie.
	got, err = in.List(context.Background(), "ws-1", "ses_worker")
	require.NoError(t, err)
	assert.Empty(t, got, "the deny-bound resolution terminalized the inbox record (the #2155 zombie class)")

	// THE RECONNECT LEG: the next browser SSE connect runs the snapshot
	// flight; the (?) must NOT reappear.
	h.emitPendingInputRequests(context.Background(), "ws-1")
	_ = recvTypeWithTimeout(t, userSub, "agent.input.snapshot_begin")
	marker := recvTypeWithTimeout(t, userSub, "agent.input.snapshot_complete")
	require.NotNil(t, marker.SnapshotOK)
	assert.True(t, *marker.SnapshotOK, "empty live + terminalized inbox = authoritative empty")
	assertNoAskEventsRemain(t, userSub)
}

// TestInbox_Zombie_TurnEndCleanup_TerminalizesAndDoesNotRepresent — the
// turn-end cleanup pin, in the refreshed-pod id shape: the ask was
// recorded under its own (harness) session id — the nested
// InputRequest's SessionId, which wireEvent never translates — while the
// resolution frame carries the PHRASE on the wire with the harness id
// riding additively as internal_session_id (the #1817/#1821 emission
// contract). The terminalize must find the harness-keyed record through
// the phrase-keyed frame.
func TestInbox_Zombie_TurnEndCleanup_TerminalizesAndDoesNotRepresent(t *testing.T) {
	h, in, _, _ := newInboxBackend(t)
	h.state().SetWorkspaceConfig(context.Background(), "ws-1", wsstate.Config{})
	h.adapter = &mockAdapter{
		listPendingFn: func(_ context.Context, _, _, _ string) ([]session.InputRequest, error) {
			return nil, nil
		},
	}

	// The ask surfaces: the record is keyed by the ask's own session id
	// (the harness id — the nested field the wire never translates).
	b := &usageBridge{h: h}
	b.InputRequested("ws-1", inboxAbiQuestion("que_turn", "ses_h_worker"))

	// The turn ends; the lease diff folds the ask resolved (absence from
	// live truth); the frame is phrase-keyed with the harness id
	// additive — the exact consumer emission shape
	// (emitInputResolved → InputResolvedWithInternal).
	userSub, _ := h.userBroker.SubscribeUser("user-1")
	defer h.userBroker.UnsubscribeUser("user-1", userSub)
	b.InputResolvedWithInternal("ws-1", "amber-river-7", "ses_h_worker", "que_turn")

	resolved := recvTypeWithTimeout(t, userSub, "agent.question.resolved")
	assert.Equal(t, "que_turn", resolved.RequestID)

	// THE PIN: the harness-keyed record terminalized through the
	// phrase-keyed frame.
	got, err := in.List(context.Background(), "ws-1", "ses_h_worker")
	require.NoError(t, err)
	assert.Empty(t, got, "the turn-end cleanup terminalized the harness-keyed inbox record")

	// THE RECONNECT LEG: no whileAway re-presentation on the next
	// browser SSE connect.
	h.emitPendingInputRequests(context.Background(), "ws-1")
	_ = recvTypeWithTimeout(t, userSub, "agent.input.snapshot_begin")
	marker := recvTypeWithTimeout(t, userSub, "agent.input.snapshot_complete")
	require.NotNil(t, marker.SnapshotOK)
	assert.True(t, *marker.SnapshotOK)
	assertNoAskEventsRemain(t, userSub)
}

// TestInbox_Zombie_ActAnswer_Terminalizes — the agentd-side Act answer
// leg (a typed action, an Act-forwarded reply, or the dismiss live
// reject): the harness folds INPUT_RESOLVED, the bridge consumes it,
// the record terminalizes. The question-kind twin of the deny-bound pin
// (the deny bound answers permissions; Act answers both kinds).
func TestInbox_Zombie_ActAnswer_Terminalizes(t *testing.T) {
	h, in, _, _ := newInboxBackend(t)

	b := &usageBridge{h: h}
	b.InputRequested("ws-1", inboxAbiQuestion("que_act", "ses_act"))
	b.InputResolved("ws-1", "ses_act", "que_act")

	got, err := in.List(context.Background(), "ws-1", "ses_act")
	require.NoError(t, err)
	assert.Empty(t, got, "the agentd-side Act answer terminalized the record")
}

// TestInbox_Zombie_TerminalizedByBridge_LateHumanAnswerStillIdempotent —
// the terminalize races nothing: a human late-answer on an
// already-terminal record (the deny bound got there first) stays a
// no-op (the resolveScript's terminal guard) and the API edge keeps
// behaving — the late-answer flow resolves an already-resolved record
// without resurrecting it.
func TestInbox_Zombie_TerminalizedByBridge_LateHumanAnswerStillIdempotent(t *testing.T) {
	h, in, _, _ := newInboxBackend(t)
	b := &usageBridge{h: h}
	b.InputRequested("ws-1", inboxAbiQuestion("que_race", "ses_race"))

	// The deny bound terminalizes first.
	b.InputResolved("ws-1", "ses_race", "que_race")
	// A duplicate resolution event (the replay ring re-delivering) and
	// the terminal record's immutability guard hold.
	b.InputResolved("ws-1", "ses_race", "que_race")

	got, err := in.ListWorkspace(context.Background(), "ws-1")
	require.NoError(t, err)
	assert.Empty(t, got, "duplicate resolutions stay terminal (the record never re-opens)")
}

// assertNoAskEventsRemain drains everything left on the subscription
// after the snapshot flight's complete marker: nothing may be an
// agent.question / agent.permission event — those are the (?) shapes,
// and their absence is the reconnect invariant (#2155's born-red pin).
func assertNoAskEventsRemain(t *testing.T, sub *eventbroker.Subscriber) {
	t.Helper()
	for {
		select {
		case evt := <-sub.Ch:
			if evt.Type == "agent.question" || evt.Type == "agent.permission" {
				t.Fatalf("the (?) reappeared after the harness-side resolution: %s ask %s re-presented", evt.Type, evt.RequestID)
			}
		default:
			return
		}
	}
}
