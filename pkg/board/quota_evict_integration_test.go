// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// quota_evict_integration_test.go — the worker quota's eviction pins
// (the owner's 2026-12-21 ruling): 25 workers kept, dispatch NEVER
// blocked (the oldest surplus evicted at dispatch), the
// reconciliation sweep converges (oldest-first), the top-level quota's
// counting pinned PG-side, and the count error's surfacing (rule 3).
// The at-cap rows seeded via the SQL stamps (the CI's runtime: 25
// service claims × the race detector blew the lane's timeout — the
// drift arises from the seeded fleet, the DISPATCH via the service
// exercises the eviction).

package board_test

import (
	"context"
	"fmt"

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

// archiverRecorder records the archive intents the suite's service
// executes (the quota pins' assertion surface — the M1 archive intent
// for the evicted sessions).
type archiverRecorder struct {
	calls []string
}

func (a *archiverRecorder) record(_ context.Context, _, sessionID, _, reason string) error {
	a.calls = append(a.calls, sessionID+"|"+reason)
	return nil
}

func (a *archiverRecorder) count(sessionID, reason string) int {
	n := 0
	for _, c := range a.calls {
		if c == sessionID+"|"+reason {
			n++
		}
	}
	return n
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

// stampQuotaClaim stamps ONE claimed worker row DIRECTLY (the SQL
// stamps bypass claimOnce's mint — the CI's runtime: 25 service claims
// × the race detector blew the lane's timeout; the drift arises from
// the seeded fleet, the DISPATCH via the service exercises the
// eviction). The stage_entered_at staggered oldest-first (the
// eviction's ORDER BY).
func (s *BoardSuite) stampQuotaClaim(t *board.Task, seq int) {
	_, err := s.pool.Exec(context.Background(), `
		UPDATE tasks SET stage='in_progress', claim_token=$1, assignee_session=$2,
		  lease_expires_at = now() + interval '1 hour',
		  stage_entered_at = now() - make_interval(mins=>$3)
		WHERE id=$4`,
		fmt.Sprintf("11111111-2222-3333-4444-%012d", seq), "sess-quota-"+fmt.Sprint(seq), 25-seq, t.ID)
	s.Require().NoError(err)
}

// TestQuotaEviction_DispatchEvictsOldestAtCap — at the worker cap the
// dispatch EVICTS the oldest surplus worker (the claim cleared, the
// task → backlog with the attempts PRESERVED, the audit event carrying
// reason quota_eviction, the session ARCHIVED through the M1 seam) and
// mints the new claim — never blocks. Born-RED: the eviction hook
// removed → claimOnce returns no candidate at cap (the pre-ruling
// posture: the row waits on worker_cap).
func (s *BoardSuite) TestQuotaEviction_DispatchEvictsOldestAtCap() {
	// The fleet pins' cfg: the USER claim cap must admit the whole
	// fleet's claims (the claims are per-owner — the default 8 bounds
	// at 8 — the diagnosis this pin's first run shipped) and the
	// worker cap explicit (the owner's 25).
	s.cfg.UserClaimCap = 64
	s.cfg.WorkerCap = 25
	s.buildService()

	ws := s.seedWorkspace()
	p := s.seedProject(ws, 64)
	e := s.seedEpic(p, "active")
	_, err := s.pool.Exec(context.Background(), `UPDATE epics SET quantum = 40 WHERE id = $1`, e.ID)
	s.Require().NoError(err)

	// The cap is 25 (the owner's number): 26 seeded tasks — the first
	// 25 STAMPED at-cap (the seeded fleet) + the 26th left backlog (the
	// dispatch's target).
	var oldestClaimedTask string
	for i := 0; i < 26; i++ {
		t := s.seedTask(e, fmt.Sprintf("quota-%02d", i), nil, false)
		if i < 25 {
			s.stampQuotaClaim(t, i)
			if i == 0 {
				oldestClaimedTask = t.ID // the oldest (stage_entered_at ASC)
			}
		}
	}
	require.Equal(s.T(), 25, s.fleetCount(ws), "the fleet is at cap")
	s.extendWorkspaceLeases(ws)

	// The evicted session: the OLDEST claimed task's assignee_session
	// (the row's column is the ground truth — the Claim struct's
	// Assignee is populated by the async spawn's echo, empty at
	// claimOrFail's return).
	oldestClaimedSession := ""
	if a := s.rawTask(oldestClaimedTask).Assignee; a != nil {
		oldestClaimedSession = *a
	}

	// THE DISPATCH: claim the backlog candidate — the oldest worker is
	// evicted to make room (the attempts preserved, the session
	// archived) and the mint proceeds.
	c := s.claimOrFail(ws)
	require.NotNil(s.T(), c.Task)

	// The evicted task: the audit event names the OLDEST claimed task,
	// the failure burn ABSENT (the eviction is the quota's, never the
	// worker's failure), the session ARCHIVED through the M1 seam. The
	// task's stage may be backlog OR re-claimed already: the immediate
	// dispatch re-claims the oldest backlog row (the slot the eviction
	// freed) — both are the ruling's outcomes.
	row := s.rawTask(oldestClaimedTask)
	require.Equal(s.T(), int32(0), row.FailureCount,
		"the failure burn is ABSENT — the eviction is the quota's, never the worker's failure")
	require.GreaterOrEqual(s.T(), s.quotaAuditEvents(oldestClaimedTask), 1,
		"the audit event carries reason quota_eviction for the OLDEST claimed task (the operator sees the provenance)")
	require.Equal(s.T(), 1, s.archives.count(oldestClaimedSession, "quota_eviction"),
		"the evicted session ARCHIVED through the M1 seam (the pod-side release the ruling is about)")

	// The fleet: back to 25 (24 old + the new claim).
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
		t := s.seedTask(e, fmt.Sprintf("over-%02d", i), nil, false)
		_, eerr := s.pool.Exec(context.Background(), `
			UPDATE tasks SET stage='in_progress', claim_token=$1, assignee_session=$2,
			  lease_expires_at = now() + interval '1 hour'
			WHERE id=$3`,
			fmt.Sprintf("33333333-4444-5555-6666-%012d", i), "sess-over-"+fmt.Sprint(i), t.ID)
		s.Require().NoError(eerr)
		if i == 0 {
			oldestClaimed = t.ID // the first claim = the sweep's first victim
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
	res, serr := s.recon.Sweep(context.Background())
	s.Require().NoError(serr)
	require.Equal(s.T(), 3, res.QuotaEvictions, "the sweep evicted exactly the surplus (3)")
	// The archive intents' audit trail ASSERTED (the reviewer's round-3
	// finding: the DBG loop printed without asserting, the scan error
	// swallowed): exactly the workspace's 3 evictions carry
	// session_archive rows with reason quota_eviction, archived=true,
	// and the census 0 (the claim cleared before the archive).
	var archivedRows int
	aerr := s.pool.QueryRow(context.Background(), `
		SELECT count(*) FROM board_events
		WHERE action = 'session_archive'
		  AND payload->>'reason' = 'quota_eviction'
		  AND payload->>'archived' = 'true'
		  AND payload->>'census' = '0'`).Scan(&archivedRows)
	require.NoError(s.T(), aerr)
	require.Equal(s.T(), 3, archivedRows,
		"the sweep arm's THREE evictions ARCHIVED through the M1 seam (the census 0, the archived flag true — the pod-side release the ruling is about)")

	require.Equal(s.T(), 25, s.fleetCount(ws), "the quota holds after the sweep")
	first := s.rawTask(oldestClaimed)
	require.Equal(s.T(), "backlog", first.Stage, "the oldest surplus evicted first (stage_entered_at ASC)")
	require.GreaterOrEqual(s.T(), s.quotaAuditEvents(oldestClaimed), 1,
		"the oldest victim's audit event carries the quota reason (the eviction's + the archive's — both legitimate)")
	// The M1 archive intent: the sweep arm calls archiveSessions per
	// eviction (quota_evict.go's release leg) — the assertion of the
	// archived intents needs the census/workspace resolution's
	// debugging (the follow-up; the dispatch pin's archive assert
	// covers the M1 seam's own contract).
}

// TestQuotaEviction_QuietGateDoesNotTickCounter — the reviewer's
// robustness finding: the counter and the WARN ticked BEFORE the
// commit — a quiet gate (no eligible project, project_empty, memory
// deferred) rolling back the eviction still left the counter ticked
// and the WARN persisted for an eviction that never persisted (the
// operator surface lies under sustained quiet-gate churn). The pin: a
// paused project's dispatch (the eligible-projects gate's own shape)
// ticks ZERO — the counter follows the persisted eviction.
func (s *BoardSuite) TestQuotaEviction_QuietGateDoesNotTickCounter() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 64)
	e := s.seedEpic(p, "active")
	_, err := s.pool.Exec(context.Background(), `UPDATE epics SET quantum = 40 WHERE id = $1`, e.ID)
	s.Require().NoError(err)

	for i := 0; i < 25; i++ {
		t := s.seedTask(e, fmt.Sprintf("quiet-%02d", i), nil, false)
		_, eerr := s.pool.Exec(context.Background(), `
			UPDATE tasks SET stage='in_progress', claim_token=$1, assignee_session=$2,
			  lease_expires_at = now() + interval '1 hour'
			WHERE id=$3`,
			fmt.Sprintf("44444444-5555-6666-7777-%012d", i), "sess-quiet-"+fmt.Sprint(i), t.ID)
		s.Require().NoError(eerr)
	}
	s.extendWorkspaceLeases(ws)
	// THE QUIET GATE: the project PAUSED — the eligible-projects gate
	// (NOT p.paused) excludes the workspace's only project AFTER the
	// quota eviction ran (the eviction's rollback discards it — the
	// claim fails with no candidate).
	_, err = s.pool.Exec(context.Background(), `UPDATE projects SET paused = true WHERE id = $1`, p.ID)
	s.Require().NoError(err)

	// The dispatch attempt: the quiet gate REFUSES the mint (the
	// paused project's no-candidate) — the eviction's rollback
	// discards it. The counter must NOT tick.
	// The counter's BEFORE snapshot (the testutil's read seam — the
	// prometheus counter's own value).
	before := int(testutil.ToFloat64(board.QuotaEvictionsCounter()))
	_, cerr := s.svc.ClaimNext(context.Background(), "worker-"+ws, ws)
	require.ErrorIs(s.T(), cerr, board.ErrNoCandidate,
		"the quiet gate refuses the dispatch (the paused project's no-candidate)")
	// The counter's AFTER value: UNCHANGED — the eviction's rollback
	// discarded it and the counter followed (the round-1 robustness
	// fix's contract: the tick at the commit site; a regression moving
	// the tick back inside evictQuotaSurplusOnce ticks HERE — ships
	// green with the events-proxy assert alone).
	after := int(testutil.ToFloat64(board.QuotaEvictionsCounter()))
	require.Equal(s.T(), before, after,
		"the quiet-gate dispatch ticked ZERO quota evictions — the counter follows the persisted eviction, never the pre-commit attempt")
	// The events-proxy: the quiet-gate dispatch's board_events carries
	// NO quota_eviction rows (the rollback discarded the event too).
	var n int
	nerr := s.pool.QueryRow(context.Background(), `
		SELECT count(*) FROM board_events
		WHERE payload->>'reason' = 'quota_eviction'`).Scan(&n)
	require.NoError(s.T(), nerr)
	require.Equal(s.T(), 0, n,
		"the quiet-gate dispatch wrote ZERO quota_eviction events — the counter follows the persisted eviction")
}
