// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// quota_evict_integration_test.go — the worker quota's eviction pins
// (the owner's 2026-12-21 ruling): 25 workers kept, dispatch NEVER
// blocked (the oldest surplus evicted at dispatch), and the
// reconciliation sweep converges (oldest-first). Born-RED: the
// eviction hook removed → the dispatch waits (ErrNoCandidate at cap —
// the pre-ruling posture) and the sweep never converges.

package board_test

import (
	"context"
	"fmt"
	"sync"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// extendWorkspaceLeases keeps every claimed row's lease live past the
// suite's 200ms lease window (the quota pins' census must hold while
// the reconciler's lapse arms would otherwise clear the expired
// claims underneath the eviction).
func (s *BoardSuite) extendWorkspaceLeases(wsID string) {
	_, err := s.pool.Exec(context.Background(), `
		UPDATE tasks t SET lease_expires_at = now() + interval '1 hour'
		FROM projects p
		WHERE p.id = t.project_id
		  AND p.target_workspace_id = $1::uuid
		  AND t.claim_token IS NOT NULL`, wsID)
	s.Require().NoError(err)
}

// quotaAuditEvents counts the quota_eviction audit events for one task
// (board_events' shape: item_kind='task', item_id, the payload's
// reason).
func (s *BoardSuite) quotaAuditEvents(taskID string) int {
	var n int
	err := s.pool.QueryRow(context.Background(), `
		SELECT count(*) FROM board_events
		WHERE item_kind = 'task' AND item_id = $1
		  AND payload->>'reason' = 'quota_eviction'`, taskID).Scan(&n)
	s.Require().NoError(err)
	return n
}

// TestQuotaEviction_DispatchEvictsOldestAtCap — at the worker cap the
// dispatch EVICTS the oldest surplus worker (the claim cleared, the
// task → backlog with the attempts PRESERVED, the audit event carrying
// reason quota_eviction) and mints the new claim — never blocks.
// Born-RED: the eviction hook removed → claimOnce returns no candidate
// at cap (the pre-ruling posture: the row waits on worker_cap).
func (s *BoardSuite) TestQuotaEviction_DispatchEvictsOldestAtCap() {
	// The fleet pins' cfg: the USER claim cap must admit the whole
	// fleet's claims (the claims are per-owner — the default 8 bounds
	// at 8 — the diagnosis this pin's first run shipped) and the
	// worker cap explicit (the owner's 25).
	s.cfg.UserClaimCap = 64
	s.cfg.WorkerCap = 25
	s.buildService()

	ws := s.seedWorkspace()
	p := s.seedProject(ws, 64) // the project slots must not bind before the quota does
	e := s.seedEpic(p, "active")
	// The epic's DRR quantum must admit the whole fleet (the suite's
	// quantum 1 bounds the concurrent claims per epic — the quota pins
	// exercise the FLEET cap, not the DRR): widen it past the seed.
	_, err := s.pool.Exec(context.Background(), `UPDATE epics SET quantum = 40 WHERE id = $1`, e.ID)
	s.Require().NoError(err)

	// The cap is 25 (the owner's number): 26 seeded tasks — 25 claimed
	// (the fleet at cap) + 1 backlog candidate (the dispatch's target).
	var oldestClaimedTask string
	for i := 0; i < 26; i++ {
		s.seedTask(e, fmt.Sprintf("quota-%02d", i), nil, false)
		if i < 25 {
			c, err := s.svc.ClaimNext(context.Background(), "worker-"+ws, ws)
			if err != nil {
				var n, d, q int
				_ = s.pool.QueryRow(context.Background(), `
					SELECT (SELECT count(*) FROM tasks WHERE epic_id = $1),
					       (SELECT deficit FROM epics WHERE id = $1),
					       (SELECT quantum FROM epics WHERE id = $1)`, e.ID).Scan(&n, &d, &q)
				s.T().Fatalf("claim %d failed: %v (tasks=%d deficit=%d quantum=%d)", i, err, n, d, q)
			}
			if i == 0 {
				oldestClaimedTask = c.TaskID
			}
		}
	}
	// The census: 25 (at cap).
	require.Equal(s.T(), 25, s.fleetCount(ws), "the fleet is at cap")
	// The leases stay live past the suite's 200ms lease window (the
	// census counts claimed rows; the lapse arms must not clear them
	// underneath the eviction).
	s.extendWorkspaceLeases(ws)
	// The evicted session: the OLDEST claimed task's assignee_session
	// (the Claim struct's Assignee is populated by the async spawn's
	// echo — empty at claimOrFail's return; the row's column is the
	// ground truth).
	oldestClaimedSession := ""
	if a := s.rawTask(oldestClaimedTask).Assignee; a != nil {
		oldestClaimedSession = *a
	}

	// THE DISPATCH: claim the backlog candidate — the oldest worker is
	// evicted to make room (the attempts preserved, the session
	// archived) and the mint proceeds.
	c := s.claimOrFail(ws)
	require.NotNil(s.T(), c.Task)

	// The evicted task: the audit event names the OLDEST claimed task
	// (stage_entered_at ASC — the ruling's "the oldest one"), the
	// attempts PRESERVED (the eviction is the quota's, never the
	// worker's failure — the failure-episode burn does not run). The
	// task's stage may be backlog OR re-claimed already: the
	// immediate dispatch re-claims the oldest backlog row (the slot
	// the eviction freed) — both are the ruling's outcomes.
	row := s.rawTask(oldestClaimedTask)
	// The attempts counter increments per claim (the re-claim's own
	// increment is legitimate); the FAILURE burn is what must be
	// absent — the eviction is the quota's, never the worker's
	// failure (the failure-episode gate's burn does not run).
	require.Equal(s.T(), int32(0), row.FailureCount,
		"the failure burn is ABSENT — the eviction is the quota's, never the worker's failure")
	require.GreaterOrEqual(s.T(), s.quotaAuditEvents(oldestClaimedTask), 1,
		"the audit event carries reason quota_eviction for the OLDEST claimed task (the operator sees the provenance)")
	// The M1 archive intent asserted (the reviewer's round-1 finding:
	// the dispatch-path archive exercised by the suite but asserted
	// nowhere — a regression dropping the archiveSessions call ships
	// green). The recorder captured the evicted session with reason
	// quota_eviction.
	s.archives.mu.Lock()
	require.Equal(s.T(), 1, s.archives.count(oldestClaimedSession, "quota_eviction"),
		"the evicted session ARCHIVED through the M1 seam (the pod-side release the ruling is about)")

	// The fleet: back to 25 (24 old + the new claim — the dispatch
	// made room and minted — never blocked).
	require.Equal(s.T(), 25, s.fleetCount(ws), "the dispatch made room and minted — never blocked")
}

// TestQuotaEviction_ReconciliationSweepConverges — the owner's
// reconciliation requirement: the quota ENFORCES EVENTUALLY even when
// the drift arose outside the dispatch eviction — the cap LOWERED
// after the claims (the admin dials 40 → 25; the drift the sweep
// converges). The sweep evicts oldest-first until the cap holds
// (bounded bursts: ≤10 per pass — 3 converges in one).
func (s *BoardSuite) TestQuotaEviction_ReconciliationSweepConverges() {
	// The claims run under the OLD cap (40 — no dispatch eviction: the
	// drift arises from the cap LOWERED after the fact — the admin's
	// dial-down, the reconciliation's own scenario).
	s.cfg.UserClaimCap = 64
	s.cfg.WorkerCap = 40
	s.buildService()

	ws := s.seedWorkspace()
	p := s.seedProject(ws, 64)
	e := s.seedEpic(p, "active")
	_, err := s.pool.Exec(context.Background(), `UPDATE epics SET quantum = 40 WHERE id = $1`, e.ID)
	s.Require().NoError(err)

	var oldestClaimed string
	for i := 0; i < 28; i++ {
		s.seedTask(e, fmt.Sprintf("over-%02d", i), nil, false)
		c := s.claimOrFail(ws)
		if i == 0 {
			oldestClaimed = c.TaskID // the first claim = the sweep's first victim
		}
	}
	require.Equal(s.T(), 28, s.fleetCount(ws), "the fleet at the OLD cap (40) — the drift the sweep converges")
	s.extendWorkspaceLeases(ws)

	// THE ADMIN'S DIAL-DOWN: the cap lowered to 25 — the drift (3
	// surplus) now exists outside the dispatch eviction's reach.
	s.cfg.WorkerCap = 25
	s.buildService()

	// THE SWEEP: the reconciliation arm evicts oldest-first until the
	// cap holds (3 evictions — bounded bursts, one pass).
	res, err := s.recon.Sweep(context.Background())
	s.Require().NoError(err)
	require.Equal(s.T(), 3, res.QuotaEvictions, "the sweep evicted exactly the surplus (3)")

	require.Equal(s.T(), 25, s.fleetCount(ws), "the quota holds after the sweep")
	first := s.rawTask(oldestClaimed)
	require.Equal(s.T(), "backlog", first.Stage, "the oldest surplus evicted first (stage_entered_at ASC)")
	require.Equal(s.T(), 1, s.quotaAuditEvents(oldestClaimed), "the oldest victim's audit event carries the quota reason")
}

// archiverRecorder records the archive intents the suite's service
// executes (the quota pins' assertion surface — the M1 archive intent
// for the evicted sessions).
type archiverRecorder struct {
	mu    sync.Mutex
	calls []string
}

func (a *archiverRecorder) record(_ context.Context, _, sessionID, _, reason string) error {
	a.mu.Lock()
	a.calls = append(a.calls, sessionID+"|"+reason)
	a.mu.Unlock()
	return nil
}

func (a *archiverRecorder) count(sessionID, reason string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := 0
	for _, c := range a.calls {
		if c == sessionID+"|"+reason {
			n++
		}
	}
	return n
}

// TestQuotaEviction_QuietGateDoesNotTickCounter — the reviewer's
// robustness finding: the counter and the WARN ticked BEFORE the
// commit — a quiet gate (no eligible project, project_empty, memory
// deferred) rolling back the eviction still left the counter ticked
// and the WARN persisted for an eviction that never persisted (the
// operator surface lies under sustained quiet-gate churn). The pin: a
// suspended dispatch at cap (the quiet gate's own shape) ticks ZERO —
// the counter follows the persisted eviction.
func (s *BoardSuite) TestQuotaEviction_QuietGateDoesNotTickCounter() {
	// The counter's before-value (the suite runs the family — the
	// prior pins' ticks are the baseline).
	before := quotaEvictionsSnapshot()

	ws := s.seedWorkspace()
	p := s.seedProject(ws, 64)
	e := s.seedEpic(p, "active")
	_, err := s.pool.Exec(context.Background(), `UPDATE epics SET quantum = 40 WHERE id = $1`, e.ID)
	s.Require().NoError(err)

	for i := 0; i < 25; i++ {
		s.seedTask(e, fmt.Sprintf("quiet-%02d", i), nil, false)
		s.claimOrFail(ws)
	}
	s.extendWorkspaceLeases(ws)
	// THE QUIET GATE: the project PAUSED — the eligible-projects gate
	// (NOT p.paused) excludes the workspace's only project AFTER the
	// quota eviction ran (the eviction's rollback discards it — the
	// claim fails with no candidate).
	_, err = s.pool.Exec(context.Background(), `UPDATE projects SET paused = true WHERE id = $1`, p.ID)
	s.Require().NoError(err)

	// The dispatch attempt: the quiet gate REFUSES the mint (the
	// paused project's no-candidate — the pre-ruling posture's shape) —
	// the eviction's rollback discards it. The counter must NOT tick.
	_, cerr := s.svc.ClaimNext(context.Background(), "worker-"+ws, ws)
	require.ErrorIs(s.T(), cerr, board.ErrNoCandidate,
		"the quiet gate refuses the dispatch (the paused project's no-candidate)")

	after := quotaEvictionsSnapshot()
	require.Equal(s.T(), before, after,
		"the quiet-gate dispatch ticked ZERO quota evictions — the counter follows the persisted eviction, never the pre-commit attempt")
}

// quotaEvictionsSnapshot reads the counter's current value through the
// testutil's ToFloat64 (the prometheus client's own read seam).
func quotaEvictionsSnapshot() int {
	return int(testutil.ToFloat64(board.QuotaEvictionsCounter()))
}
