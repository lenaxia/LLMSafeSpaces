// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

// harnessrouter_test.go — S5 harness-selection plumbing pins
// (pi-scoping §6 item 4): the Adapter is constructed per-harness via
// the registry and routed per-workspace from the CRD.
//
// #2168 (parent #2164, review Am. 6) re-pinned the resolver's failure
// arms: fail-open-to-default was the defect class (a lookup error or a
// pre-bind cache hit dispatched the opencode adapter against pi pods —
// 34s of wrong-harness 404s, workspace 08d4585f), so the lookup-error
// and lazy-construction arms now fail CLOSED with the typed
// HarnessUnresolvedError, and an UNBOUND lookup result is never given a
// TTL cache entry (the bind-at-first-session transition is the one
// write that changes a workspace's harness; the cache must not freeze
// the pre-bind value across it).

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// recordingAdapter wraps fakeAdapter and records which harness handled
// each workspace-addressed call.
type recordingAdapter struct {
	fakeAdapter
	name string

	mu         sync.Mutex
	workspaces []string
}

func (r *recordingAdapter) CreateSession(_ context.Context, _, workspaceID, _ string) (*session.Session, error) {
	r.mu.Lock()
	r.workspaces = append(r.workspaces, r.name+":"+workspaceID)
	r.mu.Unlock()
	return &session.Session{}, nil
}

func (r *recordingAdapter) ListSessions(_ context.Context, _, workspaceID string) ([]session.Session, error) {
	r.mu.Lock()
	r.workspaces = append(r.workspaces, r.name+":"+workspaceID)
	r.mu.Unlock()
	return nil, nil
}

func (r *recordingAdapter) calls() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.workspaces...)
}

// --- per-workspace dispatch ---------------------------------------------------

func TestHarnessRouter_RoutesPerWorkspace(t *testing.T) {
	oc := &recordingAdapter{name: "opencode"}
	pi := &recordingAdapter{name: "pi"}
	lookups := atomic.Int64{}

	r, err := NewHarnessRouter(HarnessRouterConfig{
		Default: AgentTypeOpenCode,
		Lookup: func(_ context.Context, workspaceID string) (AgentType, error) {
			lookups.Add(1)
			if workspaceID == "ws-pi" {
				return AgentTypePi, nil
			}
			return AgentTypeOpenCode, nil
		},
		Factory: func(agentType AgentType, _ AdapterFactoryDeps) (Adapter, error) {
			if agentType == AgentTypePi {
				return pi, nil
			}
			return oc, nil
		},
	})
	require.NoError(t, err)

	ctx := context.Background()
	_, err = r.CreateSession(ctx, "u1", "ws-a", "t")
	require.NoError(t, err)
	_, err = r.CreateSession(ctx, "u1", "ws-pi", "t")
	require.NoError(t, err)
	_, err = r.CreateSession(ctx, "u1", "ws-b", "t")
	require.NoError(t, err)

	assert.Equal(t, []string{"opencode:ws-a", "opencode:ws-b"}, oc.calls())
	assert.Equal(t, []string{"pi:ws-pi"}, pi.calls(),
		"the pi-harness workspace must be served by the pi adapter — per-workspace dispatch, not a shared one")
}

// TestHarnessRouter_BindTransitionResolvesCurrentHarness is the #2168
// incident in miniature: a born-unbound workspace's first adapter-routed
// touch (the sidebar list / SSE watch / models read a fresh chat page
// fires) resolves the pre-bind row; the FIRST SESSION CREATE then binds
// the workspace (""→"pi", the one bind-once transition) and dispatches
// through the router in the same request. The pin injects that
// transition at the Lookup seam and asserts the create routes the
// CURRENT (bound) harness — never a TTL-cached pre-bind default that
// burns the opencode retry chain against the pi pod's bridge (34.15s
// of POST /session 404s, workspace 08d4585f; the 60s cache expiry at
// +61s was the "convergence").
func TestHarnessRouter_BindTransitionResolvesCurrentHarness(t *testing.T) {
	oc := &recordingAdapter{name: "opencode"}
	pi := &recordingAdapter{name: "pi"}
	bound := atomic.Bool{}
	lookups := atomic.Int64{}

	r, err := NewHarnessRouter(HarnessRouterConfig{
		Default: AgentTypeOpenCode,
		Lookup: func(_ context.Context, _ string) (AgentType, error) {
			lookups.Add(1)
			if bound.Load() {
				return AgentTypePi, nil
			}
			// Born-unbound: the harness is not yet selected. The
			// fixed GetWorkspaceHarness returns "" ONLY for these
			// (legacy marker-less rows resolve opencode-bound).
			return "", nil
		},
		Factory: func(agentType AgentType, _ AdapterFactoryDeps) (Adapter, error) {
			if agentType == AgentTypePi {
				return pi, nil
			}
			// "" (unbound) dispatches the default harness, like
			// opencode — the CRD default at the dispatch seam.
			return oc, nil
		},
	})
	require.NoError(t, err)

	ctx := context.Background()
	// Pre-bind first touch on the freshly-created workspace.
	_, err = r.ListSessions(ctx, "u1", "ws-new")
	require.NoError(t, err)
	assert.Equal(t, []string{"opencode:ws-new"}, oc.calls(),
		"the pre-bind touch dispatches the default harness (the CRD default; the pod is not built yet)")

	// The bind lands (the first session create's ""→pi spec write).
	bound.Store(true)

	// The create dispatches through the router in the same request:
	// the CURRENT harness must serve it.
	_, err = r.CreateSession(ctx, "u1", "ws-new", "t")
	require.NoError(t, err)
	assert.Equal(t, []string{"pi:ws-new"}, pi.calls(),
		"the post-bind session create must route the pi adapter — the bind transition must not be masked by a cached pre-bind lookup")
	assert.Equal(t, int64(2), lookups.Load(),
		"an unbound lookup result must not be cached across the bind transition — every pre-bind touch re-reads live")
}

// TestHarnessRouter_UnboundNotCached: an unbound row (harness "") never
// populates the TTL cache — repeated pre-bind touches re-read the CRD
// every time, so the first post-bind touch resolves the bound harness
// however early it arrives.
func TestHarnessRouter_UnboundNotCached(t *testing.T) {
	oc := &recordingAdapter{name: "opencode"}
	lookups := atomic.Int64{}

	r, err := NewHarnessRouter(HarnessRouterConfig{
		Default: AgentTypeOpenCode,
		Lookup: func(_ context.Context, _ string) (AgentType, error) {
			lookups.Add(1)
			return "", nil
		},
		Factory: func(AgentType, AdapterFactoryDeps) (Adapter, error) { return oc, nil },
	})
	require.NoError(t, err)

	ctx := context.Background()
	for i := 0; i < 3; i++ {
		_, err = r.CreateSession(ctx, "u1", "ws-unbound", "t")
		require.NoError(t, err)
	}
	assert.Equal(t, int64(3), lookups.Load(),
		"unbound lookups are live reads, not cacheable values — the bind transition changes this answer")
}

// TestHarnessRouter_LookupFailureFailsClosed: #2168 Am. 6 — the
// fail-open-to-default arm dispatched the opencode adapter on every
// lookup error (an apiserver hiccup mid-first-touch burned 34s of
// wrong-harness 404s against a pi pod's bridge). The resolver now fails
// CLOSED with the typed HarnessUnresolvedError: fast, retryable,
// correctly attributed. (The old fail-open rationale — "an apiserver
// hiccup must not take down the opencode hot path" — was illusory: the
// per-call pod-IP resolution (GetWorkspacePodIP) reads the same
// apiserver, so the hot path was already down when the harness lookup
// errored.)
func TestHarnessRouter_LookupFailureFailsClosed(t *testing.T) {
	oc := &recordingAdapter{name: "opencode"}
	lookups := atomic.Int64{}

	r, err := NewHarnessRouter(HarnessRouterConfig{
		Default: AgentTypeOpenCode,
		Lookup: func(_ context.Context, _ string) (AgentType, error) {
			lookups.Add(1)
			return "", errors.New("apiserver unavailable")
		},
		Factory: func(AgentType, AdapterFactoryDeps) (Adapter, error) { return oc, nil },
	})
	require.NoError(t, err)

	_, err = r.CreateSession(context.Background(), "u1", "ws-x", "t")
	require.Error(t, err)
	var unresolved *HarnessUnresolvedError
	require.ErrorAs(t, err, &unresolved, "the call must fail with the typed harness-unresolved error, not a wrong-harness dispatch")
	assert.Equal(t, "ws-x", unresolved.WorkspaceID)
	assert.ErrorContains(t, unresolved, "apiserver unavailable")
	assert.Empty(t, oc.calls(), "the default harness must NOT absorb the call — the wrong-harness dispatch was the defect")

	// The failure is not negatively cached: the next call re-attempts
	// the lookup (a transient apiserver blip must not poison the
	// workspace for the cache TTL).
	_, err = r.CreateSession(context.Background(), "u1", "ws-x", "t")
	require.ErrorAs(t, err, &unresolved)
	assert.Equal(t, int64(2), lookups.Load(), "a failed lookup must be retried on the next call, never cached")
}

// TestHarnessRouter_LazyConstructionFailureFailsClosed: a pi adapter
// construction failure surfaces the typed error on the pi call — never
// a panic (the pre-#2150 arm), never a wrong-harness default dispatch
// (the #2150 post-fix arm: the opencode adapter retrying against the
// pi bridge is the same 34s burn with worse attribution).
func TestHarnessRouter_LazyConstructionFailureFailsClosed(t *testing.T) {
	oc := &recordingAdapter{name: "opencode"}

	r, err := NewHarnessRouter(HarnessRouterConfig{
		Lookup: func(_ context.Context, workspaceID string) (AgentType, error) {
			if workspaceID == "ws-pi" {
				return AgentTypePi, nil
			}
			return AgentTypeOpenCode, nil
		},
		Factory: func(agentType AgentType, _ AdapterFactoryDeps) (Adapter, error) {
			if agentType == AgentTypePi {
				return nil, errors.New("pi transport unusable")
			}
			return oc, nil
		},
	})
	require.NoError(t, err)

	_, err = r.CreateSession(context.Background(), "u1", "ws-pi", "t")
	require.Error(t, err)
	var unresolved *HarnessUnresolvedError
	require.ErrorAs(t, err, &unresolved, "a construction failure is a harness-unresolved outcome, not a default-harness dispatch")
	assert.ErrorContains(t, unresolved, "pi transport unusable")
	assert.Empty(t, oc.calls(), "the opencode fleet is untouched; the failure is attributed to the harness that could not construct")

	// The opencode fleet on the same router is unaffected.
	_, err = r.CreateSession(context.Background(), "u1", "ws-oc", "t")
	require.NoError(t, err)
	assert.Equal(t, []string{"opencode:ws-oc"}, oc.calls())
}

// TestHarnessRouter_NilFactoryLazyBuildsNonDefaultHarness: the
// production wiring passes no Factory — the router must then build
// EVERY harness through the registry seam, not just the eagerly
// constructed default. A cfg.Factory left nil after construction
// panics on the first non-default-harness call (the pi workspace
// session-create 500s).
func TestHarnessRouter_NilFactoryLazyBuildsNonDefaultHarness(t *testing.T) {
	alt := &recordingAdapter{name: "alt-harness"}
	RegisterAdapter(testFactoryAgentType, func(deps AdapterFactoryDeps) (Adapter, error) {
		require.NotNil(t, deps.Logger, "the registry default factory must pass a non-nil logger")
		return alt, nil
	})
	RegisterAdapter(AgentTypeOpenCode, func(AdapterFactoryDeps) (Adapter, error) {
		return &fakeAdapter{}, nil
	})
	t.Cleanup(func() {
		UnregisterAdapter(testFactoryAgentType)
		UnregisterAdapter(AgentTypeOpenCode)
	})

	r, err := NewHarnessRouter(HarnessRouterConfig{
		Default: AgentTypeOpenCode,
		Lookup: func(_ context.Context, workspaceID string) (AgentType, error) {
			if workspaceID == "ws-alt" {
				return testFactoryAgentType, nil
			}
			return AgentTypeOpenCode, nil
		},
	})
	require.NoError(t, err)

	_, err = r.CreateSession(context.Background(), "u1", "ws-alt", "t")
	require.NoError(t, err)
	assert.Equal(t, []string{"alt-harness:ws-alt"}, alt.calls(),
		"a nil Factory must fall back to the registry — lazily constructing the non-default harness, never panicking")
}

// TestHarnessRouter_DefaultConstructionFailureIsFatal: the default
// harness's adapter construction failure fails NewHarnessRouter — the
// default harness must exist for the platform to boot (exactly as the
// pre-S5 hard-wired construction was).
func TestHarnessRouter_DefaultConstructionFailureIsFatal(t *testing.T) {
	_, err := NewHarnessRouter(HarnessRouterConfig{
		Factory: func(AgentType, AdapterFactoryDeps) (Adapter, error) {
			return nil, errors.New("boom")
		},
	})
	require.Error(t, err)
}

// TestHarnessRouter_CachesLookupWithinTTL: the harness is immutable
// after create; the TTL-bounded cache amortizes the CRD lookup to one
// per workspace per window.
func TestHarnessRouter_CachesLookupWithinTTL(t *testing.T) {
	oc := &recordingAdapter{name: "opencode"}
	lookups := atomic.Int64{}

	r, err := NewHarnessRouter(HarnessRouterConfig{
		Lookup: func(_ context.Context, _ string) (AgentType, error) {
			lookups.Add(1)
			return AgentTypeOpenCode, nil
		},
		Factory: func(AgentType, AdapterFactoryDeps) (Adapter, error) { return oc, nil },
	})
	require.NoError(t, err)

	ctx := context.Background()
	for i := 0; i < 5; i++ {
		_, err = r.CreateSession(ctx, "u1", "ws-a", "t")
		require.NoError(t, err)
	}
	assert.Equal(t, int64(1), lookups.Load(),
		"five calls over one workspace must issue exactly one lookup inside the TTL window")
}

// TestHarnessRouter_StatelessTranslatorsUseDefault: the stateless
// event translators and Capabilities carry no workspace identity and
// delegate to the DEFAULT harness's adapter — proven behaviorally: the
// default adapter's Capabilities returns a marker the pi fake's nil
// never produces.
func TestHarnessRouter_StatelessTranslatorsUseDefault(t *testing.T) {
	oc := &recordingAdapter{name: "opencode"}
	pi := &recordingAdapter{name: "pi"}
	ocCaps := &defaultCapsAdapter{recordingAdapter: oc}

	r, err := NewHarnessRouter(HarnessRouterConfig{
		Default: AgentTypeOpenCode,
		Lookup: func(_ context.Context, _ string) (AgentType, error) {
			return AgentTypePi, nil
		},
		Factory: func(agentType AgentType, _ AdapterFactoryDeps) (Adapter, error) {
			if agentType == AgentTypePi {
				return pi, nil
			}
			return ocCaps, nil
		},
	})
	require.NoError(t, err)

	// Even after a pi-routed call constructed the pi adapter, the
	// stateless surface stays on the default adapter.
	_, err = r.CreateSession(context.Background(), "u1", "ws-pi", "t")
	require.NoError(t, err)
	assert.Equal(t, []session.Capability{session.CapSteer}, r.Capabilities(),
		"Capabilities must come from the DEFAULT harness's adapter (the opencode marker), not pi's")
	_, _, ok := r.ContextUsageFromEvent("x", "{}")
	assert.False(t, ok)
	_, _, ok = r.RetryFromEvent("x", "{}")
	assert.False(t, ok)
	_, err = r.FormatProviderConfig(nil)
	require.NoError(t, err)
	_, err = r.ValidateCredentials(nil)
	require.NoError(t, err)
}

// defaultCapsAdapter stamps a marker Capabilities set so stateless
// delegation to the default adapter is observable.
type defaultCapsAdapter struct {
	*recordingAdapter
}

func (d *defaultCapsAdapter) Capabilities() []session.Capability {
	return []session.Capability{session.CapSteer}
}

// --- registry (RegisterAdapter / NewAdapterForType) ---------------------------

const testFactoryAgentType AgentType = "test-factory-harness"

func TestRegisterAdapter_FactoryRoundTrip(t *testing.T) {
	RegisterAdapter(testFactoryAgentType, func(deps AdapterFactoryDeps) (Adapter, error) {
		require.NotNil(t, deps.Logger, "NewAdapterForType must default a nil logger")
		return &fakeAdapter{}, nil
	})
	t.Cleanup(func() { UnregisterAdapter(testFactoryAgentType) })

	a, err := NewAdapterForType(testFactoryAgentType, AdapterFactoryDeps{})
	require.NoError(t, err)
	assert.NotNil(t, a)
}

func TestNewAdapterForType_UnknownTypeErrors(t *testing.T) {
	_, err := NewAdapterForType("never-registered", AdapterFactoryDeps{})
	require.ErrorContains(t, err, "no adapter factory registered")
}

func TestNewAdapterForType_NilLoggerDefaults(t *testing.T) {
	var seenLogger bool
	RegisterAdapter(testFactoryAgentType, func(deps AdapterFactoryDeps) (Adapter, error) {
		seenLogger = deps.Logger != nil
		return &fakeAdapter{}, nil
	})
	t.Cleanup(func() { UnregisterAdapter(testFactoryAgentType) })

	_, err := NewAdapterForType(testFactoryAgentType, AdapterFactoryDeps{})
	require.NoError(t, err)
	assert.True(t, seenLogger, "factories must never receive a nil logger")
}
