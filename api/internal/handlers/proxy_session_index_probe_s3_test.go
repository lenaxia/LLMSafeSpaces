// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// Session anti-entropy S3 (root-cause report 01 §5 S3, modeling finding
// F1): the reconcile pass's probe scheduler — bounded-parallel probes, a
// per-pass budget, rotation with oldest-deferred first, persisted
// progress, decided rows never re-probed, and the overdue signal after K
// undecided passes.

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	promtestutil "github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/services/sessionindex"
	"github.com/lenaxia/llmsafespaces/api/internal/services/wsstate"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// reapingSessionIndex is the index mock whose row removals converge, so
// successive passes see the converging index. The reconcile pass reaps
// through the registry's Reap, which in production (TombstoneSessionRow)
// writes the tombstone and removes the row in one statement: the
// override removes the row in the same call, not on the next pass's
// CleanTombstoned sweep. DeleteSession also removes the row (the
// delete-effects tail).
type reapingSessionIndex struct {
	*mockSessionIndex
}

func (r *reapingSessionIndex) Reap(ctx context.Context, workspaceID, sessionID string) error {
	if err := r.mockSessionIndex.Reap(ctx, workspaceID, sessionID); err != nil {
		return err
	}
	r.dropRow(workspaceID, sessionID)
	return nil
}

func (r *reapingSessionIndex) DeleteSession(ctx context.Context, workspaceID, sessionID string) error {
	if err := r.mockSessionIndex.DeleteSession(ctx, workspaceID, sessionID); err != nil {
		return err
	}
	r.dropRow(workspaceID, sessionID)
	return nil
}

func (r *reapingSessionIndex) dropRow(workspaceID, sessionID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	kept := r.rows[workspaceID][:0]
	for _, row := range r.rows[workspaceID] {
		if row.ID != sessionID {
			kept = append(kept, row)
		}
	}
	r.rows[workspaceID] = kept
}

func (r *reapingSessionIndex) rowCount(workspaceID string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.rows[workspaceID])
}

// probeRecorder is a by-ID probe stub: it records calls per id and the
// peak number of probes in flight, waits delay (honoring ctx), and
// answers verdict(id).
type probeRecorder struct {
	delay    time.Duration
	verdict  func(id string) (*session.Session, error)
	mu       sync.Mutex
	calls    map[string]int
	inFlight atomic.Int32
	peak     atomic.Int32
}

func (p *probeRecorder) get(ctx context.Context, _, _, id string) (*session.Session, error) {
	n := p.inFlight.Add(1)
	defer p.inFlight.Add(-1)
	for {
		old := p.peak.Load()
		if n <= old || p.peak.CompareAndSwap(old, n) {
			break
		}
	}
	p.mu.Lock()
	p.calls[id]++
	p.mu.Unlock()
	if p.delay > 0 {
		select {
		case <-time.After(p.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return p.verdict(id)
}

func (p *probeRecorder) callsFor(id string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls[id]
}

func s3Handler(t *testing.T, probe *probeRecorder) (*ProxyHandler, *reapingSessionIndex) {
	t.Helper()
	idx := &reapingSessionIndex{newMockSessionIndex()}
	h := newProxyHandlerForAdapterTest(t)
	h.sessionIndex = idx
	h.adapter = &mockAdapter{
		listSessionsFn: func(_ context.Context, _, _ string) ([]session.Session, error) {
			return nil, nil // every indexed row is absent from the harness list
		},
		getSessionFn: probe.get,
	}
	return h, idx
}

func newProbeRecorder(delay time.Duration, verdict func(string) (*session.Session, error)) *probeRecorder {
	return &probeRecorder{delay: delay, verdict: verdict, calls: map[string]int{}}
}

func goneVerdict(string) (*session.Session, error) { return nil, agent.ErrSessionNotFound }

func outcome(name string) float64 {
	return promtestutil.ToFloat64(sessionindex.ReconcileOutcomeForTest(name))
}

// Criterion 1: 200 count-zero ghost rows against a slow (500 ms) probe
// converge across passes, with the production schedule (no tuning).
// Before S3 the pass probed serially under a 15 s deadline: 30 probes
// per pass, always the same head rows when they were indeterminate.
func TestReconcileS3_200GhostsSlowProbeConvergeAcrossPasses(t *testing.T) {
	probe := newProbeRecorder(500*time.Millisecond, goneVerdict)
	h, idx := s3Handler(t, probe)
	const n = 200
	for i := 0; i < n; i++ {
		idx.seedRow("ws-s3", fmt.Sprintf("ses_ghost_%03d", i))
	}
	reapedBefore := outcome("reaped")
	budgetBefore := outcome("reap_probe_budget_deferred")

	// Pass 1 counts the first absence; probing starts on pass 2.
	runReconcile(t, h, "ws-s3")
	require.Equal(t, n, idx.rowCount("ws-s3"))

	sched := h.probeSchedule()
	want := (n + sched.budget - 1) / sched.budget // probe passes needed
	probePasses := 0
	for idx.rowCount("ws-s3") > 0 && probePasses < want+2 {
		start := time.Now()
		runReconcile(t, h, "ws-s3")
		probePasses++
		assert.Less(t, time.Since(start), 15*time.Second, "each pass stays inside the 15 s pass deadline")
	}
	assert.Equal(t, 0, idx.rowCount("ws-s3"), "all 200 ghosts converge")
	assert.Equal(t, want, probePasses, "converged in ceil(200/budget) probe passes")
	assert.Equal(t, float64(n), outcome("reaped")-reapedBefore)
	assert.Positive(t, outcome("reap_probe_budget_deferred")-budgetBefore, "the budget spread the work across passes")
	assert.LessOrEqual(t, probe.peak.Load(), int32(reconcileProbeConcurrency), "probes are bounded-parallel")
	assert.Greater(t, probe.peak.Load(), int32(1), "probes run in parallel")
	for i := 0; i < n; i++ {
		assert.Equal(t, 1, probe.callsFor(fmt.Sprintf("ses_ghost_%03d", i)), "each ghost probed exactly once")
	}
	assert.Nil(t, h.state().GetReconcileProbeProgress(context.Background(), "ws-s3"), "progress drains with the backlog")
}

// The F1 starvation shape: permanently indeterminate rows sort ahead of
// real ghosts. Rotation still reaches every row, so the ghosts behind
// them converge and every indeterminate row keeps being retried.
func TestReconcileS3_RotationReachesTheTail(t *testing.T) {
	probe := newProbeRecorder(0, func(id string) (*session.Session, error) {
		if id < "ses_m" { // the head: ses_a_*
			return nil, errors.New("transport: connection reset")
		}
		return nil, agent.ErrSessionNotFound
	})
	h, idx := s3Handler(t, probe)
	h.reconcileProbeTuning = reconcileProbeSchedule{budget: 10, concurrency: 4}
	for i := 0; i < 30; i++ {
		idx.seedRow("ws-rot", fmt.Sprintf("ses_a_%02d", i))
	}
	for i := 0; i < 30; i++ {
		idx.seedRow("ws-rot", fmt.Sprintf("ses_z_%02d", i))
	}
	runReconcile(t, h, "ws-rot")      // first absence
	for pass := 0; pass < 6; pass++ { // 60 candidates / budget 10
		runReconcile(t, h, "ws-rot")
	}
	assert.Equal(t, 30, idx.rowCount("ws-rot"), "every tail ghost converged; only the indeterminate head remains")
	for i := 0; i < 30; i++ {
		assert.Equal(t, 1, probe.callsFor(fmt.Sprintf("ses_a_%02d", i)), "each indeterminate row probed once per rotation")
		assert.Equal(t, 1, probe.callsFor(fmt.Sprintf("ses_z_%02d", i)))
	}
	// The next rotation serves the oldest-deferred rows first.
	for pass := 0; pass < 3; pass++ {
		runReconcile(t, h, "ws-rot")
	}
	for i := 0; i < 30; i++ {
		assert.Equal(t, 2, probe.callsFor(fmt.Sprintf("ses_a_%02d", i)), "second rotation: every deferred row retried once more")
	}
}

// Criterion 2: no row is deferred more than K passes without an alert.
// A permanently indeterminate row counts reap_deferred_overdue on the
// K-th undecided pass and every pass after it; the backlog gauges carry
// the count and the streak.
func TestReconcileS3_OverdueAfterKPasses(t *testing.T) {
	probe := newProbeRecorder(0, func(string) (*session.Session, error) {
		return nil, errors.New("400 InvalidRequestError") // the class-A wire before S1
	})
	h, idx := s3Handler(t, probe)
	k := h.probeSchedule().alertPasses
	require.Equal(t, reconcileDeferAlertPasses, k)
	idx.seedRow("ws-k", "0123456789abcdef0123456789abcdef")
	idx.seedRow("ws-k", "fedcba9876543210fedcba9876543210")

	runReconcile(t, h, "ws-k") // first absence: not yet a candidate
	overdue0 := outcome("reap_deferred_overdue")
	for pass := 1; pass < k; pass++ {
		runReconcile(t, h, "ws-k")
		assert.Equal(t, overdue0, outcome("reap_deferred_overdue"), "pass %d of %d: not yet overdue", pass, k)
	}
	runReconcile(t, h, "ws-k")
	assert.Equal(t, overdue0+2, outcome("reap_deferred_overdue"), "the K-th undecided pass raises the alert input for both rows")
	runReconcile(t, h, "ws-k")
	assert.Equal(t, overdue0+4, outcome("reap_deferred_overdue"), "and keeps raising it every pass")

	deferred, oldest := sessionindex.ReconcileBacklogForTest("ws-k")
	assert.Equal(t, 2.0, promtestutil.ToFloat64(deferred), "the deferred count is exported")
	assert.Equal(t, float64(k+1), promtestutil.ToFloat64(oldest))
	p := h.state().GetReconcileProbeProgress(context.Background(), "ws-k")
	assert.Equal(t, k+1, p["0123456789abcdef0123456789abcdef"].Deferrals)
}

// A row the budget never reaches is still undecided: it counts toward
// the overdue threshold like a deferred one, so a backlog larger than
// K budgets alerts instead of waiting silently.
func TestReconcileS3_BudgetStarvedBacklogAlsoAlerts(t *testing.T) {
	probe := newProbeRecorder(0, func(string) (*session.Session, error) {
		return nil, errors.New("503")
	})
	h, idx := s3Handler(t, probe)
	h.reconcileProbeTuning = reconcileProbeSchedule{budget: 1, concurrency: 1, alertPasses: 3}
	for i := 0; i < 5; i++ {
		idx.seedRow("ws-b", fmt.Sprintf("ses_b_%d", i))
	}
	runReconcile(t, h, "ws-b")
	before := outcome("reap_deferred_overdue")
	for pass := 0; pass < 3; pass++ {
		runReconcile(t, h, "ws-b")
	}
	assert.Equal(t, before+5, outcome("reap_deferred_overdue"), "all 5 rows overdue after 3 passes, probed or not")
	probed := 0
	for i := 0; i < 5; i++ {
		probed += probe.callsFor(fmt.Sprintf("ses_b_%d", i))
	}
	assert.Equal(t, 3, probed, "budget 1 per pass")
}

// Decided rows are not re-probed every pass: a kept_for_operator row
// (history-bearing, held by the guard) never reaches the probe, and a
// row the probe answered live leaves the candidate set (its miss streak
// restarts, so it is probed again only after Threshold fresh misses).
func TestReconcileS3_DecidedRowsNotReprobedEveryPass(t *testing.T) {
	probe := newProbeRecorder(0, func(id string) (*session.Session, error) {
		if id == "ses_live_hidden" {
			return &session.Session{ID: id}, nil
		}
		return nil, agent.ErrSessionNotFound
	})
	h, idx := s3Handler(t, probe)
	idx.seedRowCounted("ws-d", "ses_kept", 12)
	idx.seedRow("ws-d", "ses_live_hidden")
	const passes = 9
	for pass := 0; pass < passes; pass++ {
		runReconcile(t, h, "ws-d")
	}
	assert.Zero(t, probe.callsFor("ses_kept"), "kept rows never spend probe budget")
	assert.LessOrEqual(t, probe.callsFor("ses_live_hidden"), passes/reconcileMissThreshold,
		"a live-confirmed row is probed once per fresh miss streak, not every pass")
	assert.Positive(t, probe.callsFor("ses_live_hidden"))
	assert.Equal(t, 2, idx.rowCount("ws-d"), "neither row is reaped")
	assert.Nil(t, h.state().GetReconcileProbeProgress(context.Background(), "ws-d"), "decided rows hold no rotation state")
	deferred, _ := sessionindex.ReconcileBacklogForTest("ws-d")
	assert.Zero(t, promtestutil.ToFloat64(deferred))
}

// A failed harness list decides nothing, so the rotation state survives
// it untouched (a list outage must not reset the overdue streak).
func TestReconcileS3_ListFailureKeepsProgress(t *testing.T) {
	probe := newProbeRecorder(0, func(string) (*session.Session, error) { return nil, errors.New("timeout") })
	h, idx := s3Handler(t, probe)
	listFails := false
	h.adapter.(*mockAdapter).listSessionsFn = func(_ context.Context, _, _ string) ([]session.Session, error) {
		if listFails {
			return nil, errors.New("harness down")
		}
		return nil, nil
	}
	idx.seedRow("ws-l", "ses_x")
	runReconcile(t, h, "ws-l")
	runReconcile(t, h, "ws-l")
	runReconcile(t, h, "ws-l")
	before := h.state().GetReconcileProbeProgress(context.Background(), "ws-l")
	require.Equal(t, 2, before["ses_x"].Passes)
	listFails = true
	runReconcile(t, h, "ws-l")
	assert.Equal(t, before, h.state().GetReconcileProbeProgress(context.Background(), "ws-l"))
}

// The probe phase deadline stops dispatch: rows not dispatched stay at
// the head of the rotation (budget-deferred), never counted as probed.
func TestReconcileS3_ProbePhaseDeadlineStopsDispatch(t *testing.T) {
	probe := newProbeRecorder(200*time.Millisecond, goneVerdict)
	h, idx := s3Handler(t, probe)
	h.reconcileProbeTuning = reconcileProbeSchedule{budget: 50, concurrency: 2, phase: 300 * time.Millisecond}
	for i := 0; i < 20; i++ {
		idx.seedRow("ws-p", fmt.Sprintf("ses_p_%02d", i))
	}
	runReconcile(t, h, "ws-p")
	runReconcile(t, h, "ws-p")
	remaining := idx.rowCount("ws-p")
	assert.Less(t, remaining, 20, "the probes that finished in the phase reaped")
	assert.Greater(t, remaining, 10, "dispatch stopped at the phase deadline")
	p := h.state().GetReconcileProbeProgress(context.Background(), "ws-p")
	assert.Len(t, p, remaining)
	for pass := 0; pass < 20 && idx.rowCount("ws-p") > 0; pass++ {
		runReconcile(t, h, "ws-p")
	}
	assert.Zero(t, idx.rowCount("ws-p"), "the rest converge on later passes")
}

func TestOrderProbeCandidates_OldestServedFirst(t *testing.T) {
	progress := map[string]wsstate.ReconcileProbeProgress{
		"probed_t1": {QueuedAt: 1, LastProbedAt: 1},
		"queued_t1": {QueuedAt: 1},
		"probed_t3": {QueuedAt: 1, LastProbedAt: 3},
		"queued_t2": {QueuedAt: 2},
		"b_new":     {QueuedAt: 4},
		"a_new":     {QueuedAt: 4},
	}
	got := orderProbeCandidates([]string{"b_new", "probed_t3", "queued_t2", "probed_t1", "a_new", "queued_t1"}, progress)
	assert.Equal(t, []string{"queued_t1", "probed_t1", "queued_t2", "probed_t3", "a_new", "b_new"}, got)
}

// backlogSeriesPresent reports whether either S3 backlog gauge carries a
// series for the workspace.
func backlogSeriesPresent(t *testing.T, workspaceID string) bool {
	t.Helper()
	for _, c := range sessionindex.ReconcileBacklogCollectorsForTest() {
		ch := make(chan prometheus.Metric, 256)
		go func() { c.Collect(ch); close(ch) }()
		for m := range ch {
			var d dto.Metric
			require.NoError(t, m.Write(&d))
			for _, l := range d.GetLabel() {
				if l.GetName() == "workspace_id" && l.GetValue() == workspaceID {
					return true
				}
			}
		}
	}
	return false
}

// seedS3Backlog leaves ws with two undecided candidates and live gauges.
func seedS3Backlog(t *testing.T) (*ProxyHandler, *reapingSessionIndex) {
	t.Helper()
	probe := newProbeRecorder(0, func(string) (*session.Session, error) { return nil, errors.New("503") })
	h, idx := s3Handler(t, probe)
	idx.seedRow(t.Name(), "ses_u1")
	idx.seedRow(t.Name(), "ses_u2")
	runReconcile(t, h, t.Name())
	runReconcile(t, h, t.Name())
	require.True(t, backlogSeriesPresent(t, t.Name()), "precondition: the backlog gauges are set")
	require.NotNil(t, h.state().GetReconcileProbeProgress(context.Background(), t.Name()))
	return h, idx
}

// Review r1: an index emptied between passes (the delete-effects tail
// removed the deferred rows) drains the gauges and the rotation state;
// the len(rows)==0 early return must not strand them.
func TestReconcileS3_BacklogDrainsWhenIndexEmpties(t *testing.T) {
	h, idx := seedS3Backlog(t)
	ws := t.Name()
	require.NoError(t, idx.DeleteSession(context.Background(), ws, "ses_u1"))
	require.NoError(t, idx.DeleteSession(context.Background(), ws, "ses_u2"))
	runReconcile(t, h, ws)
	assert.False(t, backlogSeriesPresent(t, ws), "both backlog gauges withdrawn")
	assert.Nil(t, h.state().GetReconcileProbeProgress(context.Background(), ws))
}

// Review r1: a suspended or deleted workspace runs no more passes; the
// phase-change invalidation withdraws its gauges on every replica.
func TestReconcileS3_BacklogDrainsOnPhaseInvalidation(t *testing.T) {
	h, _ := seedS3Backlog(t)
	ws := t.Name()
	h.invalidateCaches(context.Background(), ws)
	assert.False(t, backlogSeriesPresent(t, ws), "both backlog gauges withdrawn")
	assert.Nil(t, h.state().GetReconcileProbeProgress(context.Background(), ws))
}
