// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

// harnessrouter.go — the per-workspace Adapter dispatch (S5
// harness-selection plumbing, scoping §6 item 4). The platform holds
// ONE Adapter (the proxy handler's ctor-required seam, unchanged);
// THIS adapter resolves each call's workspace to its harness via the
// CRD (spec.harness) and delegates to that harness's adapter,
// constructed once per harness through the registry's factory.
//
// Routing rules:
//   - The per-workspace methods (sessions, messaging, models) route on
//     the caller's workspaceID — the one argument every one of them
//     already carries.
//   - The stateless event translators (ContextUsageFromEvent,
//     ClientEventsFromEvent, RetryFromEvent) and Capabilities carry no
//     workspace identity and have no production caller today (the SSE
//     translation paths live inside the adapters); they delegate to
//     the DEFAULT harness's adapter so the seam stays total. When a
//     caller with workspace context materializes, the method shapes
//     grow the argument — never a guess here.
//   - Lookup failures fail CLOSED with the typed HarnessUnresolvedError
//     (#2168): the pre-#2168 fail-open-to-default dispatched the
//     opencode adapter on every lookup error, and a pi workspace's
//     first touch burned the opencode retry chain against the pi
//     bridge (34s of wrong-harness 404s, workspace 08d4585f). The old
//     fail-open rationale — an apiserver hiccup "must not take down
//     the opencode fleet's hot path" — was illusory: the per-call
//     pod-IP resolution reads the same apiserver, so the hot path was
//     already failing when the harness lookup errored. Fail-closed is
//     fast, typed, retryable, and attributed to the actual fault.
//   - An UNBOUND row (harness "", bind pending — the Lookup contract
//     in GetWorkspaceHarness) dispatches the default harness but is
//     NEVER cached: the bind-at-first-session is the one ""→value
//     transition, and a TTL cache entry would serve the stale
//     pre-bind harness across it (the #2168 staleness race: the
//     pre-bind first touch cached the default for 60s; the session
//     create bound the workspace to pi and then dispatched through
//     that stale entry). Bound harnesses are immutable after the bind
//     (owner ruling 2026-11-16), so bound lookups cache for the TTL;
//     only a same-name delete+recreate can change them, and the TTL
//     bounds that window.
//
// systemnotices.Wrap wraps this router exactly as it wrapped the
// opencode adapter (it embeds the interface — harness-neutral by
// construction, #944's one-point injection preserved).

import (
	"context"
	"fmt"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// HarnessLookup resolves a workspaceID to its harness selection
// (#2168 contract): a BOUND row returns the bound harness; a
// BORN-UNBOUND row (bind pending, the AnnotationHarnessUnbound marker)
// returns "" — the dispatch seam reads that as "dispatch the default,
// never cache" (the bind is the one ""→value transition); a legacy
// marker-less empty-harness row returns the default (bound by
// convention, cacheable). The API wiring backs this with the workspace
// fetch (the same client the pod-IP resolver uses); tests back it with
// a map.
type HarnessLookup func(ctx context.Context, workspaceID string) (AgentType, error)

// HarnessRouterConfig is the router's construction input.
type HarnessRouterConfig struct {
	// Default is the harness assumed when the lookup fails or the
	// workspace's spec.harness is empty (the CRD default). Empty
	// defaults to AgentTypeOpenCode — the pre-S5 behavior.
	Default AgentType
	// Lookup backs the per-workspace routing (nil routes everything to
	// Default — the pre-S5 behavior, one adapter).
	Lookup HarnessLookup
	// Factory constructs per-harness adapters. Nil uses
	// NewAdapterForType (the registry); tests inject recorded fakes.
	Factory func(agentType AgentType, deps AdapterFactoryDeps) (Adapter, error)
	// Deps are the shared wiring inputs passed to every factory.
	Deps   AdapterFactoryDeps
	Logger *zap.Logger
}

// harnessCacheTTL bounds the stale same-name-recreate window (the
// harness itself is immutable after create; only a delete + recreate
// under the same name can change it).
const harnessCacheTTL = 60 * time.Second

type harnessCacheEntry struct {
	harness AgentType
	expiry  time.Time
}

// HarnessRouter is the Adapter that dispatches per workspace.
type HarnessRouter struct {
	cfg      HarnessRouterConfig
	defaultA Adapter

	mu       sync.RWMutex
	adapters map[AgentType]Adapter
	cache    map[string]harnessCacheEntry
}

var _ Adapter = (*HarnessRouter)(nil)

// NewHarnessRouter builds the router: the default harness's adapter is
// constructed EAGERLY (its failure is fatal — the default harness must
// exist for the platform to boot, exactly as the pre-S5 hard-wired
// construction was); every other harness constructs lazily on first
// use (a pi-adapter construction failure then surfaces on pi calls,
// never on the opencode fleet).
func NewHarnessRouter(cfg HarnessRouterConfig) (*HarnessRouter, error) {
	if cfg.Default == "" {
		cfg.Default = AgentTypeOpenCode
	}
	if cfg.Logger == nil {
		cfg.Logger = zap.NewNop()
	}
	factory := cfg.Factory
	if factory == nil {
		factory = func(agentType AgentType, deps AdapterFactoryDeps) (Adapter, error) {
			return NewAdapterForType(agentType, deps)
		}
	}
	cfg.Factory = factory
	def, err := factory(cfg.Default, cfg.Deps)
	if err != nil {
		return nil, err
	}
	return &HarnessRouter{
		cfg:      cfg,
		defaultA: def,
		adapters: map[AgentType]Adapter{cfg.Default: def},
		cache:    map[string]harnessCacheEntry{},
	}, nil
}

// adapterFor resolves the workspace's adapter: cached, live on cache
// miss, typed-fail-closed on lookup and construction failures (#2168).
func (h *HarnessRouter) adapterFor(ctx context.Context, workspaceID string) Adapter {
	t, err := h.harnessFor(ctx, workspaceID)
	if err != nil {
		h.cfg.Logger.Warn("harness router: workspace harness lookup failed; failing closed",
			zap.String("workspace", workspaceID), zap.Error(err))
		return &failedAdapter{err: &HarnessUnresolvedError{WorkspaceID: workspaceID, Cause: err}}
	}
	if t == "" {
		// Unbound (bind pending) or no lookup wiring: dispatch the
		// DEFAULT harness — the CRD default applied at the dispatch
		// seam. The unbound answer is never cached (see harnessFor).
		t = h.cfg.Default
	}
	return h.adapterForType(t, workspaceID)
}

// harnessFor serves the cached lookup; a lookup error propagates (the
// caller fails closed, never fail-open-to-default); "" denotes an
// unbound row (dispatch the default; never cached — the bind
// transitions "" to a value exactly once and a TTL entry would serve
// the stale pre-bind harness across it, #2168).
func (h *HarnessRouter) harnessFor(ctx context.Context, workspaceID string) (AgentType, error) {
	if h.cfg.Lookup == nil || workspaceID == "" {
		return h.cfg.Default, nil
	}
	h.mu.RLock()
	if e, hit := h.cache[workspaceID]; hit && time.Now().Before(e.expiry) {
		h.mu.RUnlock()
		return e.harness, nil
	}
	h.mu.RUnlock()

	t, err := h.cfg.Lookup(ctx, workspaceID)
	if err != nil {
		return "", err
	}
	if t == "" {
		return "", nil
	}
	h.mu.Lock()
	h.cache[workspaceID] = harnessCacheEntry{t, time.Now().Add(harnessCacheTTL)}
	h.mu.Unlock()
	return t, nil
}

// adapterForType returns the harness's adapter, constructing lazily. A
// lazy construction failure fails CLOSED (#2168): the call surfaces the
// typed HarnessUnresolvedError instead of dispatching the default
// adapter against the wrong harness — an opencode retry chain burning
// against a pi pod is the same 34s wrong-harness failure with worse
// attribution than the typed error.
func (h *HarnessRouter) adapterForType(t AgentType, workspaceID string) Adapter {
	h.mu.RLock()
	a, ok := h.adapters[t]
	h.mu.RUnlock()
	if ok {
		return a
	}
	a, err := h.cfg.Factory(t, h.cfg.Deps)
	if err != nil {
		h.cfg.Logger.Error("harness router: adapter construction failed; failing closed",
			zap.String("harness", string(t)), zap.Error(err))
		return &failedAdapter{err: &HarnessUnresolvedError{
			WorkspaceID: workspaceID,
			Cause:       fmt.Errorf("adapter construction for harness %q: %w", t, err),
		}}
	}
	h.mu.Lock()
	h.adapters[t] = a
	h.mu.Unlock()
	return a
}

// failedAdapter is the fail-closed dispatch verdict: a harness lookup
// or adapter construction failure, surfaced at whichever workspace-
// addressed method the caller invoked (the typed HarnessUnresolvedError,
// byte-identical across the surface so the attribution never depends on
// which call raced). Constructed per call — failures are never cached,
// so the next call re-attempts the lookup (#2168).
//
// The stateless translators and Capabilities never go through the
// per-workspace dispatch (the router routes them to the default
// adapter directly), so their failedAdapter implementations are
// unreachable; they return zero values for interface totality.
type failedAdapter struct {
	err error
}

var _ Adapter = (*failedAdapter)(nil)

func (f *failedAdapter) CreateSession(context.Context, string, string, string) (*session.Session, error) {
	return nil, f.err
}

func (f *failedAdapter) GetSession(context.Context, string, string, string) (*session.Session, error) {
	return nil, f.err
}

func (f *failedAdapter) ListSessions(context.Context, string, string) ([]session.Session, error) {
	return nil, f.err
}

func (f *failedAdapter) CountMessages(context.Context, string, string, string) (int, error) {
	return 0, f.err
}

func (f *failedAdapter) RenameSession(context.Context, string, string, string, string) error {
	return f.err
}

func (f *failedAdapter) DeleteSession(context.Context, string, string, string) error {
	return f.err
}

func (f *failedAdapter) Send(context.Context, string, string, string, string, session.SendOpts) (*session.Message, error) {
	return nil, f.err
}

func (f *failedAdapter) SendAsync(context.Context, string, string, string, string, session.SendOpts) (string, error) {
	return "", f.err
}

func (f *failedAdapter) Abort(context.Context, string, string, string) error {
	return f.err
}

func (f *failedAdapter) Release(context.Context, string, string, string) error {
	return f.err
}

func (f *failedAdapter) SetSessionModel(context.Context, string, string, string, *session.ModelRef) error {
	return f.err
}

func (f *failedAdapter) SessionModelRef(context.Context, string, string, string) (*session.ModelRef, error) {
	return nil, f.err
}

func (f *failedAdapter) VerifyDelivery(context.Context, string, string, string, string, time.Time) (bool, bool, error) {
	return false, false, f.err
}

func (f *failedAdapter) GetHistory(context.Context, string, string, string) ([]session.Message, error) {
	return nil, f.err
}

func (f *failedAdapter) GetHistoryPage(context.Context, string, string, string, int) ([]session.Message, error) {
	return nil, f.err
}

func (f *failedAdapter) Stream(context.Context, string, string, string) (<-chan session.Event, error) {
	return nil, f.err
}

func (f *failedAdapter) ListPending(context.Context, string, string, string) ([]session.InputRequest, error) {
	return nil, f.err
}

func (f *failedAdapter) RejectInput(context.Context, string, string, string) error {
	return f.err
}

func (f *failedAdapter) AnswerQuestion(context.Context, string, string, string, [][]string) error {
	return f.err
}

func (f *failedAdapter) ReplyPermission(context.Context, string, string, string, string, string) error {
	return f.err
}

func (f *failedAdapter) ListAvailableModels(context.Context, string, string) ([]session.ModelInfo, error) {
	return nil, f.err
}

func (f *failedAdapter) SetModel(context.Context, string, string, string, session.ModelRef) error {
	return f.err
}

func (f *failedAdapter) ContextUsageFromEvent(string, string) (string, *session.ContextUsage, bool) {
	return "", nil, false
}

func (f *failedAdapter) ClientEventsFromEvent(string, string) []session.Event {
	return nil
}

func (f *failedAdapter) RetryFromEvent(string, string) (string, *ClientRetryStatus, bool) {
	return "", nil, false
}

func (f *failedAdapter) Capabilities() []session.Capability {
	return nil
}

func (f *failedAdapter) FormatProviderConfig([]LLMProviderData) ([]byte, error) {
	return nil, f.err
}

func (f *failedAdapter) ValidateCredentials([]byte) (*CredentialCheckResult, error) {
	return nil, f.err
}

// --- Sessions ------------------------------------------------------------

func (h *HarnessRouter) CreateSession(ctx context.Context, userID, workspaceID, title string) (*session.Session, error) {
	return h.adapterFor(ctx, workspaceID).CreateSession(ctx, userID, workspaceID, title)
}

func (h *HarnessRouter) GetSession(ctx context.Context, userID, workspaceID, sessionID string) (*session.Session, error) {
	return h.adapterFor(ctx, workspaceID).GetSession(ctx, userID, workspaceID, sessionID)
}

func (h *HarnessRouter) ListSessions(ctx context.Context, userID, workspaceID string) ([]session.Session, error) {
	return h.adapterFor(ctx, workspaceID).ListSessions(ctx, userID, workspaceID)
}

// InvalidatePassword drops the workspace's memoized credentials on
// EVERY constructed harness adapter — the phase-change invalidation
// hook (ProxyHandler.invalidateCaches asserts its adapter to this
// shape structurally; see PodTransport.InvalidatePassword for the memo
// layer). Per harness TYPE, not per currently-bound workspace: the pi
// transport's memo is keyed by workspaceID and shared across the
// harness's adapter, so a same-ID rotation must clear it regardless of
// which harness the workspace is bound to right now. Adapters that
// hold no memo (loopback, the opencode arm) fail the structural
// assertion and no-op. Structural, not an agent.Adapter method: the
// invalidation hook is one transport layer's cache discipline, and
// widening the Adapter interface for it would tax every implementation.
func (h *HarnessRouter) InvalidatePassword(workspaceID string) {
	h.mu.RLock()
	adapters := make([]Adapter, 0, len(h.adapters))
	for _, a := range h.adapters {
		adapters = append(adapters, a)
	}
	h.mu.RUnlock()
	for _, a := range adapters {
		if inv, ok := a.(interface{ InvalidatePassword(workspaceID string) }); ok {
			inv.InvalidatePassword(workspaceID)
		}
	}
}

func (h *HarnessRouter) CountMessages(ctx context.Context, userID, workspaceID, sessionID string) (int, error) {
	return h.adapterFor(ctx, workspaceID).CountMessages(ctx, userID, workspaceID, sessionID)
}

func (h *HarnessRouter) RenameSession(ctx context.Context, userID, workspaceID, sessionID, title string) error {
	return h.adapterFor(ctx, workspaceID).RenameSession(ctx, userID, workspaceID, sessionID, title)
}

func (h *HarnessRouter) DeleteSession(ctx context.Context, userID, workspaceID, sessionID string) error {
	return h.adapterFor(ctx, workspaceID).DeleteSession(ctx, userID, workspaceID, sessionID)
}

// --- Messaging -----------------------------------------------------------

func (h *HarnessRouter) Send(ctx context.Context, userID, workspaceID, sessionID, text string, opts session.SendOpts) (*session.Message, error) {
	return h.adapterFor(ctx, workspaceID).Send(ctx, userID, workspaceID, sessionID, text, opts)
}

func (h *HarnessRouter) SendAsync(ctx context.Context, userID, workspaceID, sessionID, text string, opts session.SendOpts) (string, error) {
	return h.adapterFor(ctx, workspaceID).SendAsync(ctx, userID, workspaceID, sessionID, text, opts)
}

func (h *HarnessRouter) Abort(ctx context.Context, userID, workspaceID, sessionID string) error {
	return h.adapterFor(ctx, workspaceID).Abort(ctx, userID, workspaceID, sessionID)
}

// Release routes like Abort (#2265 M1, design 0076 §3.5: "wired exactly
// like the existing worker-directive seams — no new transport") — the
// harness's own release semantics apply (pi: stop the child, keep the
// transcript; opencode: no-op).
func (h *HarnessRouter) Release(ctx context.Context, userID, workspaceID, sessionID string) error {
	return h.adapterFor(ctx, workspaceID).Release(ctx, userID, workspaceID, sessionID)
}

func (h *HarnessRouter) SetSessionModel(ctx context.Context, userID, workspaceID, sessionID string, m *session.ModelRef) error {
	return h.adapterFor(ctx, workspaceID).SetSessionModel(ctx, userID, workspaceID, sessionID, m)
}

// SessionModelRef dispatches the DEDICATED model read (design 0077
// §2.3) to the workspace's adapter — the only honest model read (the
// 2.x row carries none; SessionSnapshot carries none at all).
func (h *HarnessRouter) SessionModelRef(ctx context.Context, userID, workspaceID, sessionID string) (*session.ModelRef, error) {
	return h.adapterFor(ctx, workspaceID).SessionModelRef(ctx, userID, workspaceID, sessionID)
}

func (h *HarnessRouter) VerifyDelivery(ctx context.Context, userID, workspaceID, sessionID, text string, since time.Time) (bool, bool, error) {
	return h.adapterFor(ctx, workspaceID).VerifyDelivery(ctx, userID, workspaceID, sessionID, text, since)
}

func (h *HarnessRouter) GetHistory(ctx context.Context, userID, workspaceID, sessionID string) ([]session.Message, error) {
	return h.adapterFor(ctx, workspaceID).GetHistory(ctx, userID, workspaceID, sessionID)
}

func (h *HarnessRouter) GetHistoryPage(ctx context.Context, userID, workspaceID, sessionID string, limit int) ([]session.Message, error) {
	return h.adapterFor(ctx, workspaceID).GetHistoryPage(ctx, userID, workspaceID, sessionID, limit)
}

// --- Streaming / Input ---------------------------------------------------

func (h *HarnessRouter) Stream(ctx context.Context, userID, workspaceID, sessionID string) (<-chan session.Event, error) {
	return h.adapterFor(ctx, workspaceID).Stream(ctx, userID, workspaceID, sessionID)
}

func (h *HarnessRouter) ListPending(ctx context.Context, userID, workspaceID, sessionID string) ([]session.InputRequest, error) {
	return h.adapterFor(ctx, workspaceID).ListPending(ctx, userID, workspaceID, sessionID)
}

func (h *HarnessRouter) RejectInput(ctx context.Context, userID, workspaceID, requestID string) error {
	return h.adapterFor(ctx, workspaceID).RejectInput(ctx, userID, workspaceID, requestID)
}

func (h *HarnessRouter) AnswerQuestion(ctx context.Context, userID, workspaceID, requestID string, answers [][]string) error {
	return h.adapterFor(ctx, workspaceID).AnswerQuestion(ctx, userID, workspaceID, requestID, answers)
}

func (h *HarnessRouter) ReplyPermission(ctx context.Context, userID, workspaceID, requestID, reply, message string) error {
	return h.adapterFor(ctx, workspaceID).ReplyPermission(ctx, userID, workspaceID, requestID, reply, message)
}

// --- Models --------------------------------------------------------------

func (h *HarnessRouter) ListAvailableModels(ctx context.Context, userID, workspaceID string) ([]session.ModelInfo, error) {
	return h.adapterFor(ctx, workspaceID).ListAvailableModels(ctx, userID, workspaceID)
}

func (h *HarnessRouter) SetModel(ctx context.Context, userID, workspaceID, sessionID string, model session.ModelRef) error {
	return h.adapterFor(ctx, workspaceID).SetModel(ctx, userID, workspaceID, sessionID, model)
}

// --- Stateless translators (no workspace identity — default harness) ------

func (h *HarnessRouter) ContextUsageFromEvent(eventType string, rawData string) (string, *session.ContextUsage, bool) {
	return h.defaultA.ContextUsageFromEvent(eventType, rawData)
}

func (h *HarnessRouter) ClientEventsFromEvent(eventType string, rawData string) []session.Event {
	return h.defaultA.ClientEventsFromEvent(eventType, rawData)
}

func (h *HarnessRouter) RetryFromEvent(eventType string, rawData string) (string, *ClientRetryStatus, bool) {
	return h.defaultA.RetryFromEvent(eventType, rawData)
}

func (h *HarnessRouter) Capabilities() []session.Capability {
	return h.defaultA.Capabilities()
}

// --- Credentials ---------------------------------------------------------

func (h *HarnessRouter) FormatProviderConfig(providers []LLMProviderData) ([]byte, error) {
	return h.defaultA.FormatProviderConfig(providers)
}

func (h *HarnessRouter) ValidateCredentials(rawConfig []byte) (*CredentialCheckResult, error) {
	return h.defaultA.ValidateCredentials(rawConfig)
}
