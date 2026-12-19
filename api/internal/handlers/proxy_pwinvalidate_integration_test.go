// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// proxy_pwinvalidate_integration_test.go — the integration pin of the
// workspace-password memo × the phase-change invalidation (the
// b7e9c337 N+1 PR's round-0 review, pwmemo-invalidation-bypass; the
// round-1 review tightened it to the PRODUCTION wrapper shape): the
// pi transport's walk-level password memo MUST die on the SAME
// invalidation path that clears the wsstate shared cache — the
// controller deletes and regenerates the password secret under the
// SAME workspaceID (Failed recycle, the lost-secret heal), and a
// memoized old credential would serve ≤TTL of stale-credential 401s
// exactly where the pre-memo resolution picked the fresh one up.
//
// The full production chain is exercised — handler.invalidateCaches →
// systemnotices.Wrap(noticingAdapter) → HarnessRouter → pi Adapter →
// PodTransport.pwMemo — with no bridge HTTP: with the pod resolver
// answering "" (no pod), resolve() consults the password leg FIRST
// (memoizing on success) before failing at the no-running-pod leg — a
// counting resolver observes memo hits and invalidation drops.

import (
	"context"
	"sync/atomic"
	"testing"

	k8smocks "github.com/lenaxia/llmsafespaces/mocks/kubernetes"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
	"github.com/lenaxia/llmsafespaces/pkg/agent/systemnotices"
)

func TestProxyHandler_InvalidateCaches_DropsAdapterPasswordMemo(t *testing.T) {
	var calls atomic.Int64
	tr := pi.NewPodTransport(func(context.Context, string) (string, error) {
		calls.Add(1)
		return "pre-rotation-password", nil
	}, noPodIPResolver{}, nil)

	router, err := agent.NewHarnessRouter(agent.HarnessRouterConfig{
		Default: agent.AgentTypePi,
		Factory: func(agent.AgentType, agent.AdapterFactoryDeps) (agent.Adapter, error) {
			return pi.NewAdapter(tr, nil), nil
		},
	})
	require.NoError(t, err)

	// The EXACT production wiring shape (app.go): the handler's
	// adapter is systemnotices.Wrap(harnessRouter, …) — NOT the raw
	// router. noticingAdapter embeds the agent.Adapter interface, so
	// the structural assertion below would silently fail at this
	// wrapper without its explicit InvalidatePassword forward (the
	// #1127 lesson). The pin drives the wrapped shape; a nil usage
	// source makes the decorator a pass-through (the disk-pressure
	// seam is not under test here).
	handler, herr := NewProxyHandler(k8smocks.NewMockKubernetesClient(), &testLogger{}, "default", nil,
		systemnotices.Wrap(router, nil))
	require.NoError(t, herr)

	// Seed the shared cache the way a proxied request would, so the
	// pin also shows the wsstate leg and the memo leg dying TOGETHER.
	handler.SetCachedPasswordForTest("ws-rotate", "pre-rotation-password")
	_, cached := handler.GetCachedPasswordForTest("ws-rotate")
	require.True(t, cached)

	walk := func() {
		_, werr := handler.adapter.ListSessions(context.Background(), "u", "ws-rotate")
		require.ErrorIs(t, werr, agent.ErrNoRunningPod,
			"the walk fails at the pod leg (the honest no-pod verdict)")
	}

	// Walk 1: the resolver consults once; the memo holds the credential.
	walk()
	require.EqualValues(t, 1, calls.Load())

	// Walk 2: the memo answers (the N+1 discipline) — the shared cache
	// still holds the password too.
	walk()
	require.EqualValues(t, 1, calls.Load())
	_, cached = handler.GetCachedPasswordForTest("ws-rotate")
	require.True(t, cached)

	// The phase-change invalidation (the Failed → secret-regenerated
	// transition's exact invocation): the shared cache AND the
	// transport memo must die together.
	handler.invalidateCaches(context.Background(), "ws-rotate")

	_, cached = handler.GetCachedPasswordForTest("ws-rotate")
	require.False(t, cached, "the wsstate leg invalidates (US-45.4 — unchanged)")

	walk()
	require.EqualValues(t, 2, calls.Load(),
		"the memo leg invalidates with it — the next resolution re-consults the resolver, a same-ID rotation never serves the old credential from the memo")
}

// noPodIPResolver answers the canonical no-running-pod verdict; the
// resolve order (password leg first) lets the counting resolver
// observe memoization without any bridge HTTP.
type noPodIPResolver struct{}

func (noPodIPResolver) GetWorkspacePodIP(context.Context, string, string) (string, error) {
	return "", nil
}
