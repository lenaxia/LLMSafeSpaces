// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package configplanesvc

import (
	"context"
	"sort"
	"strings"
	"sync"

	"github.com/lenaxia/llmsafespaces/pkg/configplane"
)

// Workspaces resolves the workspaces a scope covers. Only Active
// workspaces matter: a suspended pod pulls its whole desired state at
// boot.
type Workspaces interface {
	// ListActive lists every Active workspace with its owner and org.
	ListActive(ctx context.Context) ([]WorkspaceRef, error)
	// GetActive returns one workspace; ok=false when it is not Active
	// (or does not exist).
	GetActive(ctx context.Context, workspaceID string) (WorkspaceRef, bool, error)
}

// PodNotifier nudges one running pod to re-pull (agentpush.Notify).
type PodNotifier interface {
	Notify(ctx context.Context, userID, workspaceID string) error
}

// Logger is the minimal logger the fan-out uses.
type Logger interface {
	Warn(msg string, keysAndValues ...interface{})
	Info(msg string, keysAndValues ...interface{})
}

// FanOut implements configplane.Notifier: Changed(scope) queues the
// scope and returns at once; a worker resolves it to the Active
// workspaces in scope, rebuilds each one's manifest (so the revision
// advances durably at the write, not at the next pull) and notifies its
// pod. Pending scopes are coalesced: N writes to one scope before the
// worker runs cost one pass.
//
// Every failure is logged and dropped. Correctness never depends on the
// fan-out (design §2.5; the model's NEG_ConfigNotifyOnly): the
// reconcile loop re-derives and re-notifies on its own tick.
type FanOut struct {
	workspaces  Workspaces
	pods        PodNotifier
	builder     *Builder // optional
	logger      Logger   // optional
	concurrency int

	mu      sync.Mutex
	pending map[string]configplane.Scope
	order   []string
	wake    chan struct{}
}

// NewFanOut constructs the fan-out. builder and logger may be nil.
func NewFanOut(ws Workspaces, pods PodNotifier, builder *Builder, logger Logger) *FanOut {
	return &FanOut{
		workspaces:  ws,
		pods:        pods,
		builder:     builder,
		logger:      logger,
		concurrency: 8,
		pending:     map[string]configplane.Scope{},
		wake:        make(chan struct{}, 1),
	}
}

var _ configplane.Notifier = (*FanOut)(nil)

// SetBuilder installs the manifest builder after construction (its
// sources may be wired later than the notifier). Call before Run.
func (f *FanOut) SetBuilder(b *Builder) { f.builder = b }

func scopeKey(s configplane.Scope) string {
	ids := append([]string(nil), s.IDs...)
	sort.Strings(ids)
	return string(s.Kind) + "|" + s.ID + "|" + strings.Join(ids, ",")
}

// Changed queues scope for the worker. Never blocks, never fails.
func (f *FanOut) Changed(_ context.Context, scope configplane.Scope) {
	if !scope.Valid() {
		return
	}
	key := scopeKey(scope)
	f.mu.Lock()
	if _, dup := f.pending[key]; !dup {
		f.pending[key] = scope
		f.order = append(f.order, key)
	}
	f.mu.Unlock()
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

// Run drains queued scopes until ctx is done.
func (f *FanOut) Run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-f.wake:
		}
		for {
			scope, ok := f.next()
			if !ok {
				break
			}
			f.Process(ctx, scope)
		}
	}
}

func (f *FanOut) next() (configplane.Scope, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.order) == 0 {
		return configplane.Scope{}, false
	}
	key := f.order[0]
	f.order = f.order[1:]
	s := f.pending[key]
	delete(f.pending, key)
	return s, true
}

// Process resolves one scope and rebuilds + notifies every Active
// workspace in it, at most `concurrency` at a time. Exported for tests
// and for callers that want a synchronous pass.
func (f *FanOut) Process(ctx context.Context, scope configplane.Scope) {
	targets, err := f.resolve(ctx, scope)
	if err != nil {
		f.warn("configplane: resolve scope failed; the reconcile loop will converge",
			"scope", string(scope.Kind), "id", scope.ID, "error", err.Error())
		return
	}
	sem := make(chan struct{}, f.concurrency)
	var wg sync.WaitGroup
	for _, ws := range targets {
		ws := ws
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			f.deliver(ctx, ws)
		}()
	}
	wg.Wait()
}

func (f *FanOut) deliver(ctx context.Context, ws WorkspaceRef) {
	if f.builder != nil {
		if _, _, err := f.builder.Build(ctx, ws); err != nil {
			f.warn("configplane: manifest build failed; the next build converges",
				"workspaceID", ws.WorkspaceID, "error", err.Error())
		}
	}
	if f.pods == nil {
		return
	}
	if err := f.pods.Notify(ctx, ws.OwnerUserID, ws.WorkspaceID); err != nil {
		f.info("configplane: pod notify failed; the reconcile loop will converge",
			"workspaceID", ws.WorkspaceID, "error", err.Error())
	}
}

func (f *FanOut) resolve(ctx context.Context, scope configplane.Scope) ([]WorkspaceRef, error) {
	switch scope.Kind {
	case configplane.ScopeWorkspace, configplane.ScopeWorkspaces:
		ids := scope.IDs
		if scope.Kind == configplane.ScopeWorkspace {
			ids = []string{scope.ID}
		}
		out := make([]WorkspaceRef, 0, len(ids))
		seen := map[string]bool{}
		for _, id := range ids {
			if seen[id] {
				continue
			}
			seen[id] = true
			ref, ok, err := f.workspaces.GetActive(ctx, id)
			if err != nil {
				return nil, err
			}
			if ok {
				out = append(out, ref)
			}
		}
		return out, nil
	default:
		all, err := f.workspaces.ListActive(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]WorkspaceRef, 0, len(all))
		for _, ws := range all {
			if scope.Contains(ws.WorkspaceID, ws.OwnerUserID, ws.OrgID) {
				out = append(out, ws)
			}
		}
		return out, nil
	}
}

func (f *FanOut) warn(msg string, kv ...interface{}) {
	if f.logger != nil {
		f.logger.Warn(msg, kv...)
	}
}

func (f *FanOut) info(msg string, kv ...interface{}) {
	if f.logger != nil {
		f.logger.Info(msg, kv...)
	}
}
