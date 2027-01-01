// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// Session anti-entropy S2 (01-root-cause.md H4, TLA+ NEG_SidebarOnlyTrigger):
// the convergence pass runs on its own per-workspace tick. Nothing in
// this file calls GET /sessions or ReconcileSessionIndex (the sidebar
// trigger): every pass below is the tick's.

import (
	"context"
	"sync"
	"testing"
	"time"

	promtestutil "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/watch"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	"github.com/lenaxia/llmsafespaces/api/internal/interfaces"
	"github.com/lenaxia/llmsafespaces/api/internal/services/sessionindex"
	"github.com/lenaxia/llmsafespaces/api/internal/services/wsstate"
	k8smocks "github.com/lenaxia/llmsafespaces/mocks/kubernetes"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	"github.com/lenaxia/llmsafespaces/pkg/session"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// tickIndex is a session index with real delete semantics: a reaped row
// leaves the list and the top-level count.
type tickIndex struct {
	interfaces.SessionIndexService
	mu      sync.Mutex
	rows    map[string][]types.SessionListItem
	deleted map[string]bool
}

func newTickIndex() *tickIndex {
	return &tickIndex{rows: map[string][]types.SessionListItem{}, deleted: map[string]bool{}}
}

func (x *tickIndex) seed(workspaceID, id string, count int, age time.Duration) {
	x.mu.Lock()
	defer x.mu.Unlock()
	created := time.Now().Add(-age)
	x.rows[workspaceID] = append(x.rows[workspaceID], types.SessionListItem{
		ID: id, InternalID: id, ShortID: "phrase-" + id, Title: id, MessageCount: count, CreatedAt: &created,
	})
}

func (x *tickIndex) CleanTombstoned(_ context.Context, _ string) (int64, error) { return 0, nil }

func (x *tickIndex) ListByWorkspace(_ context.Context, workspaceID string) ([]types.SessionListItem, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	out := make([]types.SessionListItem, 0, len(x.rows[workspaceID]))
	for _, r := range x.rows[workspaceID] {
		if !x.deleted[workspaceID+"/"+r.InternalID] {
			out = append(out, r)
		}
	}
	return out, nil
}

func (x *tickIndex) CountTopLevelSessions(ctx context.Context, workspaceID string) (int, error) {
	rows, err := x.ListByWorkspace(ctx, workspaceID)
	return len(rows), err
}

func (x *tickIndex) DeleteSession(_ context.Context, workspaceID, id string) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.deleted[workspaceID+"/"+id] = true
	return nil
}

// Reap is the ID1 reconciler reap (the tombstone plus the row removal):
// here, the same row removal as DeleteSession.
func (x *tickIndex) Reap(ctx context.Context, workspaceID, id string) error {
	return x.DeleteSession(ctx, workspaceID, id)
}

func (x *tickIndex) isDeleted(workspaceID, id string) bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.deleted[workspaceID+"/"+id]
}

func (x *tickIndex) Register(_ context.Context, _, _, _ string) string { return "" }
func (x *tickIndex) RebuildMessageCount(_ context.Context, _, _ string, _ int) error {
	return nil
}

// tickHarness is the harness side: per-workspace live sets; the by-ID
// probe answers live or the definitive not-found. lists counts the
// harness list calls (one per pass).
type tickHarness struct {
	mu    sync.Mutex
	live  map[string]map[string]bool
	lists int
}

func (th *tickHarness) adapter() *mockAdapter {
	return &mockAdapter{
		listSessionsFn: func(_ context.Context, _, workspaceID string) ([]session.Session, error) {
			th.mu.Lock()
			defer th.mu.Unlock()
			th.lists++
			out := []session.Session{}
			for id := range th.live[workspaceID] {
				out = append(out, session.Session{ID: id})
			}
			return out, nil
		},
		getSessionFn: func(_ context.Context, _, workspaceID, id string) (*session.Session, error) {
			th.mu.Lock()
			defer th.mu.Unlock()
			if th.live[workspaceID][id] {
				return &session.Session{ID: id}, nil
			}
			return nil, agent.ErrSessionNotFound
		},
		countMessagesFn: func(_ context.Context, _, _, _ string) (int, error) { return 3, nil },
	}
}

func (th *tickHarness) listCalls() int {
	th.mu.Lock()
	defer th.mu.Unlock()
	return th.lists
}

// elapsedWindowStore models the 30 s cadence window elapsing between
// ticks, so a test can watch several windows without sleeping through
// them. Everything else is the real in-memory store.
type elapsedWindowStore struct {
	*wsstate.InMemoryStore
}

func (s elapsedWindowStore) ClaimReconcileTurn(ctx context.Context, workspaceID string, _ time.Duration) bool {
	return s.InMemoryStore.ClaimReconcileTurn(ctx, workspaceID, time.Nanosecond)
}

func tickTestHandler(t *testing.T, store wsstate.Store, idx *tickIndex, th *tickHarness, phases map[string]string) *ProxyHandler {
	t.Helper()
	h := newProxyHandlerForAdapterTest(t)
	h.SetStateStore(store)
	h.sessionIndex = idx
	h.adapter = th.adapter()
	h.phaseSource = fakePhaseSource(phases)
	h.stopCh = make(chan struct{})
	return h
}

// TestS2_Tick_GhostWorkspaceConvergesWithoutSidebar — criterion 1. A
// workspace with ghosts and NO sidebar traffic: nothing calls GET
// /sessions or ReconcileSessionIndex. The tick alone converges it: the
// count-zero ghosts past the grace are reaped (two consecutive misses,
// each by-ID confirmed), the live row stays, the top-level count drops
// to the live sessions. A Suspended workspace's rows are not touched
// (Active workspaces only).
func TestS2_Tick_GhostWorkspaceConvergesWithoutSidebar(t *testing.T) {
	idx := newTickIndex()
	idx.seed("ws-quiet", "ses_live", 5, time.Hour)
	for _, id := range []string{"ses_ghost1", "ses_ghost2", "ses_ghost3"} {
		idx.seed("ws-quiet", id, 0, time.Hour)
	}
	idx.seed("ws-susp", "ses_susp_ghost", 0, time.Hour)
	th := &tickHarness{live: map[string]map[string]bool{"ws-quiet": {"ses_live": true}}}
	h := tickTestHandler(t, elapsedWindowStore{wsstate.NewInMemoryStore()}, idx, th,
		map[string]string{"ws-quiet": "Active", "ws-susp": "Suspended"})

	ticksBefore := promtestutil.ToFloat64(sessionindex.ReconcileOutcomeForTest("pass_tick"))
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.sessionIndexTicker(10 * time.Millisecond)
	}()
	t.Cleanup(func() {
		close(h.stopCh)
		<-done
	})

	require.Eventually(t, func() bool {
		n, _ := idx.CountTopLevelSessions(context.Background(), "ws-quiet")
		return n == 1
	}, 5*time.Second, 10*time.Millisecond, "the tick alone must converge the ghost workspace")
	for _, id := range []string{"ses_ghost1", "ses_ghost2", "ses_ghost3"} {
		assert.True(t, idx.isDeleted("ws-quiet", id), "%s reaped", id)
	}
	assert.False(t, idx.isDeleted("ws-quiet", "ses_live"), "a live session's row is never reaped")
	assert.False(t, idx.isDeleted("ws-susp", "ses_susp_ghost"), "only Active workspaces are ticked")
	assert.GreaterOrEqual(t, promtestutil.ToFloat64(sessionindex.ReconcileOutcomeForTest("pass_tick"))-ticksBefore, 2.0,
		"convergence took at least the two passes the miss threshold needs")
}

// TestS2_Tick_CountPassRanPerTick — criterion 3: every ticked pass
// records count_pass_ran, including a ghost-only workspace whose count
// leg has no present row to walk (before S2 that pass recorded nothing,
// so a ghost-only workspace looked exactly like one that was never
// scheduled). The ghost here is history-bearing (S5's class: kept for
// the operator), so every tick still has a row to process.
func TestS2_Tick_CountPassRanPerTick(t *testing.T) {
	idx := newTickIndex()
	idx.seed("ws-ghosts", "ses_history_ghost", 12, time.Hour)
	th := &tickHarness{live: map[string]map[string]bool{}}
	h := tickTestHandler(t, elapsedWindowStore{wsstate.NewInMemoryStore()}, idx, th,
		map[string]string{"ws-ghosts": "Active"})

	ranBefore := promtestutil.ToFloat64(sessionindex.ReconcileOutcomeForTest("count_pass_ran"))
	tickBefore := promtestutil.ToFloat64(sessionindex.ReconcileOutcomeForTest("pass_tick"))
	const ticks = 3
	for i := 0; i < ticks; i++ {
		h.sessionIndexTick()
	}
	assert.Equal(t, float64(ticks), promtestutil.ToFloat64(sessionindex.ReconcileOutcomeForTest("count_pass_ran"))-ranBefore,
		"count_pass_ran once per tick")
	assert.Equal(t, float64(ticks), promtestutil.ToFloat64(sessionindex.ReconcileOutcomeForTest("pass_tick"))-tickBefore,
		"pass_tick once per tick")
	assert.Equal(t, ticks, th.listCalls(), "one harness list per ticked pass")
}

// TestS2_Tick_SharesTheCrossReplicaWindow — the tick takes the SAME
// cross-replica cadence claim as the sidebar: two replicas sharing one
// store (Redis in production) tick in the same 30 s window and the
// harness is listed once; a sidebar trigger in that window adds nothing.
func TestS2_Tick_SharesTheCrossReplicaWindow(t *testing.T) {
	store := wsstate.NewInMemoryStore()
	idx := newTickIndex()
	idx.seed("ws-1", "ses_ghost", 0, time.Hour)
	th := &tickHarness{live: map[string]map[string]bool{}}
	phases := map[string]string{"ws-1": "Active"}
	replicaA := tickTestHandler(t, store, idx, th, phases)
	replicaB := tickTestHandler(t, store, idx, th, phases)

	replicaA.sessionIndexTick()
	replicaB.sessionIndexTick()
	replicaB.ReconcileSessionIndex(context.Background(), "ws-1")
	time.Sleep(50 * time.Millisecond) // the sidebar trigger is fire-and-forget

	assert.Equal(t, 1, th.listCalls(), "one pass per workspace per window across replicas and triggers")
}

// TestS2_PassLock_SerializesTriggers — a trigger that finds another pass
// holding the workspace's pass lock does not run (the miss counters keep
// a single writer even for the creation gate, which skips the cadence
// claim).
func TestS2_PassLock_SerializesTriggers(t *testing.T) {
	store := wsstate.NewInMemoryStore()
	idx := newTickIndex()
	idx.seed("ws-1", "ses_ghost", 0, time.Hour)
	th := &tickHarness{live: map[string]map[string]bool{}}
	h := tickTestHandler(t, store, idx, th, map[string]string{"ws-1": "Active"})

	release, ok := store.AcquireReconcilePass(context.Background(), "ws-1", time.Minute)
	require.True(t, ok)
	skippedBefore := promtestutil.ToFloat64(sessionindex.ReconcileOutcomeForTest("pass_skipped_in_flight"))
	assert.False(t, h.runSessionIndexPass(context.Background(), "ws-1", time.Second), "a held lock blocks the pass")
	assert.False(t, h.gateReconcile(context.Background(), "ws-1"), "the gate's pass is serialized too")
	assert.Equal(t, 2.0, promtestutil.ToFloat64(sessionindex.ReconcileOutcomeForTest("pass_skipped_in_flight"))-skippedBefore)
	assert.Equal(t, 0, th.listCalls())

	release()
	assert.True(t, h.runSessionIndexPass(context.Background(), "ws-1", time.Second), "released: the pass runs")
	assert.Equal(t, 1, th.listCalls())
	_, ok = store.AcquireReconcilePass(context.Background(), "ws-1", time.Minute)
	assert.True(t, ok, "the pass released its lock")
}

// TestS2_Start_LaunchesTheTick — the wiring: ProxyHandler.Start() runs
// the tick over the CRD watcher's Active workspaces (the production
// phase source). Deleting the ticker launch in Start fails this test.
func TestS2_Start_LaunchesTheTick(t *testing.T) {
	const wsName = "ws-s2-start"
	orig := sessionIndexTickInterval
	sessionIndexTickInterval = 10 * time.Millisecond
	t.Cleanup(func() { sessionIndexTickInterval = orig })

	k8sMock := k8smocks.NewMockKubernetesClient()
	llmMock := k8smocks.NewMockLLMSafespacesV1Interface()
	wsMock := k8smocks.NewMockWorkspaceInterface()
	k8sMock.On("LlmsafespacesV1").Return(llmMock, nil)
	llmMock.On("Workspaces", "default").Return(wsMock)
	k8sMock.On("Clientset").Return(k8sfake.NewSimpleClientset())
	wsCR := &v1.Workspace{}
	wsCR.Name = wsName
	wsCR.Spec.Owner.UserID = "user-1"
	wsCR.Status.Phase = v1.WorkspacePhaseActive
	wsCR.Status.PodIP = "10.0.0.9"
	wsMock.On("List", mock.Anything, mock.Anything).Return(&v1.WorkspaceList{Items: []v1.Workspace{*wsCR}}, nil).Maybe()
	wsMock.On("Watch", mock.Anything, mock.Anything).Return(watch.NewFake(), nil).Maybe()
	wsMock.On("Get", mock.Anything, wsName, mock.Anything).Return(wsCR, nil).Maybe()
	wsMock.On("Patch", mock.Anything, wsName, mock.Anything, mock.Anything, mock.Anything).Return(wsCR, nil).Maybe()

	idx := newTickIndex()
	idx.seed(wsName, "ses_ghost", 0, time.Hour)
	th := &tickHarness{live: map[string]map[string]bool{}}
	h, err := NewProxyHandler(k8sMock, &testLogger{}, "default", nil, th.adapter())
	require.NoError(t, err)
	h.SetStateStore(elapsedWindowStore{wsstate.NewInMemoryStore()})
	h.SetPriorPhaseForTest(wsName, "Active")
	h.SetSessionIndex(idx)

	require.NoError(t, h.Start())
	t.Cleanup(func() { _ = h.Stop() })

	require.Eventually(t, func() bool { return idx.isDeleted(wsName, "ses_ghost") }, 5*time.Second, 10*time.Millisecond,
		"Start() must run the session-index tick over the watcher's Active workspaces")
}
