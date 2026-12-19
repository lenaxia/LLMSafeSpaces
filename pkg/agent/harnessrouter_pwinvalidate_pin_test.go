// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package agent_test

// harnessrouter_pwinvalidate_pin_test.go — the router leg of the
// workspace-password invalidation hook (the b7e9c337 N+1 PR's round-0
// review, pwmemo-invalidation-bypass): the pi transport's walk-level
// password memo is dropped through the router — the exact shape
// ProxyHandler.invalidateCaches invokes (structural assertion →
// HarnessRouter.InvalidatePassword → every constructed adapter). A
// same-ID rotation (Failed → secret deleted + regenerated) must leave
// NO memoized old credential behind, regardless of the workspace's
// bound harness.
//
// The observation trick: with the pod resolver returning "" (no pod),
// resolve() consults the password leg FIRST — a successful resolution
// memoizes even though the walk then fails at the no-running-pod leg —
// so a counting password resolver observes memo hits and invalidation
// drops with no bridge HTTP at all.

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
)

func TestHarnessRouter_InvalidatePassword_ReachesTransportMemo(t *testing.T) {
	var calls atomic.Int64
	tr := pi.NewPodTransport(func(context.Context, string) (string, error) {
		calls.Add(1)
		return "pre-rotation-password", nil
	}, noPodResolver{}, nil)

	router, err := agent.NewHarnessRouter(agent.HarnessRouterConfig{
		Default: agent.AgentTypePi,
		Factory: func(agent.AgentType, agent.AdapterFactoryDeps) (agent.Adapter, error) {
			return pi.NewAdapter(tr, nil), nil
		},
	})
	require.NoError(t, err)

	walk := func() {
		_, werr := router.ListSessions(context.Background(), "u", "ws-rotate")
		require.ErrorIs(t, werr, agent.ErrNoRunningPod,
			"the walk fails at the pod leg (the honest no-pod verdict)")
	}

	// Walk 1: the resolver is consulted once and the credential memoizes.
	walk()
	require.EqualValues(t, 1, calls.Load())

	// Walk 2 (no invalidation): the memo answers — zero consultations.
	walk()
	require.EqualValues(t, 1, calls.Load(), "the memo holds across walks — the N+1 discipline")

	// The rotation hook at the router (the handler's exact invocation).
	router.InvalidatePassword("ws-rotate")

	// Walk 3: the memo is cold — the resolver is consulted again. A
	// same-ID rotation can no longer serve the memoized old credential.
	walk()
	require.EqualValues(t, 2, calls.Load(),
		"the router's invalidation reaches the transport's memo — no ≤TTL window of stale credentials")
}

// TestHarnessRouter_InvalidatePassword_FansOutToAllAdapters pins the
// per-harness-TYPE fan-out: EVERY constructed adapter carrying the
// hook is invalidated (a workspace's memo may exist on a harness it is
// no longer bound to), and adapters without the hook no-op.
func TestHarnessRouter_InvalidatePassword_FansOutToAllAdapters(t *testing.T) {
	var piCalls, ocCalls atomic.Int64
	tr := pi.NewPodTransport(func(context.Context, string) (string, error) {
		piCalls.Add(1)
		return "pw", nil
	}, noPodResolver{}, nil)

	router, err := agent.NewHarnessRouter(agent.HarnessRouterConfig{
		Default: agent.AgentTypeOpenCode,
		Lookup: func(context.Context, string) (agent.AgentType, error) {
			return agent.AgentTypePi, nil
		},
		Factory: func(agentType agent.AgentType, _ agent.AdapterFactoryDeps) (agent.Adapter, error) {
			switch agentType {
			case agent.AgentTypePi:
				return pi.NewAdapter(tr, nil), nil
			default:
				return &invalidationCountingAdapter{calls: &ocCalls}, nil
			}
		},
	})
	require.NoError(t, err)

	// Drive the pi adapter into existence (lazy construction): the
	// resolver consults once and the credential memoizes.
	_, listErr := router.ListSessions(context.Background(), "u", "ws-fan")
	require.ErrorIs(t, listErr, agent.ErrNoRunningPod)
	require.EqualValues(t, 1, piCalls.Load())

	router.InvalidatePassword("ws-fan")

	// The next walk re-consults (the memo was dropped through the
	// fan-out) and the default-harness adapter received the hook too.
	_, _ = router.ListSessions(context.Background(), "u", "ws-fan")
	require.EqualValues(t, 2, piCalls.Load(),
		"the pi transport's memo was dropped through the router's fan-out")
	require.EqualValues(t, 1, ocCalls.Load(),
		"every constructed adapter received the hook — including the default-harness adapter")
}

// noPodResolver is the canonical no-running-pod verdict: the resolve
// order (password leg FIRST, pod leg second) lets the counting
// resolver observe memoization without any bridge HTTP.
type noPodResolver struct{}

func (noPodResolver) GetWorkspacePodIP(context.Context, string, string) (string, error) {
	return "", nil
}

// invalidationCountingAdapter is the minimal hook-carrying adapter for
// the fan-out pin: it embeds the agent.Adapter interface (nil panics on any
// real call — the pin never makes one) and counts invalidations.
type invalidationCountingAdapter struct {
	agent.Adapter
	calls *atomic.Int64
}

func (a *invalidationCountingAdapter) InvalidatePassword(workspaceID string) {
	a.calls.Add(1)
}
