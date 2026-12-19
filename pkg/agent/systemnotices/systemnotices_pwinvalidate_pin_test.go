// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package systemnotices

// systemnotices_pwinvalidate_pin_test.go — the wrapper leg of the
// workspace-password invalidation hook (the b7e9c337 N+1 PR's round-1
// review, pwmemo-invalidation-bypass): production hands
// NewProxyHandler a systemnotices.Wrap(harnessRouter, …) adapter, and
// noticingAdapter EMBEDS the agent.Adapter interface — whose method
// set has no InvalidatePassword. Without an explicit forward the
// handlers' structural assertion failed silently at this wrapper and
// the transports' password memo survived every phase-change
// invalidation (the #1127 lesson: seam assertions fail silently
// through wrappers). The pin drives Wrap ITSELF — memoize → invalidate
// through the wrapped shape → the resolver is re-consulted.
//
// The observation trick: with the pod resolver answering "" (no pod),
// resolve() consults the password leg FIRST (memoizing on success)
// before failing at the no-running-pod leg — a counting resolver
// observes memo hits and invalidation drops with no bridge HTTP.

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
)

func TestNoticingAdapter_ForwardsInvalidatePassword(t *testing.T) {
	var calls atomic.Int64
	tr := pi.NewPodTransport(func(context.Context, string) (string, error) {
		calls.Add(1)
		return "pre-rotation-password", nil
	}, noPodResolver{}, nil)

	inner, err := agent.NewHarnessRouter(agent.HarnessRouterConfig{
		Default: agent.AgentTypePi,
		Factory: func(agent.AgentType, agent.AdapterFactoryDeps) (agent.Adapter, error) {
			return pi.NewAdapter(tr, nil), nil
		},
	})
	require.NoError(t, err)

	// The EXACT production shape: the handler's adapter is
	// systemnotices.Wrap(harnessRouter, …) (app.go) — the pin asserts
	// the hook THROUGH the wrapper, not around it.
	wrapped := Wrap(inner, nil)

	walk := func() {
		_, werr := wrapped.ListSessions(context.Background(), "u", "ws-rotate")
		require.ErrorIs(t, werr, agent.ErrNoRunningPod)
	}

	// Walk 1: one resolution; the credential memoizes in the transport.
	walk()
	require.EqualValues(t, 1, calls.Load())

	// Walk 2: the memo answers — zero consultations.
	walk()
	require.EqualValues(t, 1, calls.Load(),
		"the memo holds across walks — the walk-level N+1 discipline")

	// The phase-change invalidation AT THE WRAPPED SHAPE — the exact
	// structural assertion ProxyHandler.invalidateCaches makes: the
	// hook must be VISIBLE on the wrapped adapter's method set (it
	// failed silently here before the explicit forward) and reach the
	// transport's memo through noticingAdapter.
	inv, ok := wrapped.(interface{ InvalidatePassword(workspaceID string) })
	require.True(t, ok,
		"the wrapped adapter must carry InvalidatePassword on its method set — the handlers' structural assertion depends on it")
	inv.InvalidatePassword("ws-rotate")

	walk()
	require.EqualValues(t, 2, calls.Load(),
		"the invalidation crossed the wrapper — the transport's memo is cold, a same-ID rotation is served fresh")

	// A wrapped adapter WITHOUT the hook no-ops (no panic) — the
	// structural assertion inside the forward fails silently BY DESIGN
	// for memo-less transports.
	wrapped2 := Wrap(&hooklessAdapter{}, nil)
	inv2, ok2 := wrapped2.(interface{ InvalidatePassword(workspaceID string) })
	require.True(t, ok2)
	inv2.InvalidatePassword("ws-any")
}

// noPodResolver answers the canonical no-running-pod verdict; the
// resolve order (password leg first) lets the counting resolver
// observe memoization without any bridge HTTP.
type noPodResolver struct{}

func (noPodResolver) GetWorkspacePodIP(context.Context, string, string) (string, error) {
	return "", nil
}

// hooklessAdapter is an adapter without the invalidation hook (the
// loopback-shaped case): the forward's assertion must no-op it.
type hooklessAdapter struct {
	agent.Adapter
}
