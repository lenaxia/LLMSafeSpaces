// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

import (
	"context"
	"time"
)

// idle_activity_integration_test.go — the live-DB pin for
// IdleActivityForWorkspace (tsk-visioned-toybox-restricts): the newest
// session frame and live-claim clock on the workspace, live claims and
// declared waits counted in ANY pause state (the parked board of the
// 091fa3f6 incident), archived projects and foreign workspaces excluded,
// future-stamped frames clamped. Runs on PendingCountsSuite (same seeds,
// same skip-without-PG contract).

func (s *PendingCountsSuite) seedPresence(wsID, sessionID string, lastFrame *time.Time) {
	_, err := s.pool.Exec(context.Background(), `
		INSERT INTO session_presence (session_id, workspace_id, state, state_since, last_frame_at, published_at)
		VALUES ($1, $2::uuid, 'idle', now(), $3, now())`, sessionID, wsID, lastFrame)
	s.Require().NoError(err)
}

func (s *PendingCountsSuite) seedClaimedTask(projectID, epicID, stage string, leaseIn time.Duration, heartbeat *time.Time, waitOn any) {
	_, err := s.pool.Exec(context.Background(), `
		INSERT INTO tasks (project_id, epic_id, short_id, title, stage, project_name, epic_name,
			claim_token, lease_expires_at, last_heartbeat_at, last_progress_at, wait_on)
		VALUES ($1::uuid, $2::uuid, 'tsk-' || substr(md5(random()::text) || md5(random()::text), 1, 8), 't', $3, 'p', 'e',
			gen_random_uuid(), now() + make_interval(secs => $4::float8), $5, now() - interval '3 hours', $6)`,
		projectID, epicID, stage, leaseIn.Seconds(), heartbeat, waitOn)
	s.Require().NoError(err)
}

func (s *PendingCountsSuite) clearPresence() {
	_, err := s.pool.Exec(context.Background(), `TRUNCATE TABLE session_presence`)
	s.Require().NoError(err)
}

func (s *PendingCountsSuite) TestIdleActivityEmptyWorkspace() {
	s.clearPresence()
	const ws = "091fa3f6-0000-0000-0000-000000000001"
	s.seedWorkspace(ws)

	a, err := s.svc.IdleActivityForWorkspace(context.Background(), ws)
	s.Require().NoError(err)
	s.Nil(a.LastActivityAt)
	s.Zero(a.LiveClaims)
	s.Zero(a.DeclaredWaits)
	s.False(a.HoldsClaims())
}

func (s *PendingCountsSuite) TestIdleActivityNewestSessionFrameClamped() {
	s.clearPresence()
	const ws = "091fa3f6-0000-0000-0000-000000000002"
	const other = "091fa3f6-0000-0000-0000-000000000003"
	s.seedWorkspace(ws)
	s.seedWorkspace(other)
	old := time.Now().Add(-2 * time.Hour)
	recent := time.Now().Add(-30 * time.Second)
	foreign := time.Now().Add(-time.Second)
	s.seedPresence(ws, "ses-old", &old)
	s.seedPresence(ws, "ses-orchestrator", &recent)
	s.seedPresence(ws, "ses-never", nil)
	s.seedPresence(other, "ses-foreign", &foreign)

	a, err := s.svc.IdleActivityForWorkspace(context.Background(), ws)
	s.Require().NoError(err)
	s.Require().NotNil(a.LastSessionFrameAt)
	s.WithinDuration(recent, *a.LastSessionFrameAt, time.Second, "the newest frame of THIS workspace's sessions")
	s.Equal(a.LastSessionFrameAt, a.LastActivityAt)

	future := time.Now().Add(24 * time.Hour)
	s.seedPresence(ws, "ses-skewed", &future)
	a, err = s.svc.IdleActivityForWorkspace(context.Background(), ws)
	s.Require().NoError(err)
	s.Require().NotNil(a.LastActivityAt)
	s.True(a.LastActivityAt.Before(time.Now().Add(time.Minute)),
		"a future-stamped frame is clamped to now(): skew cannot pin a workspace awake")
}

func (s *PendingCountsSuite) TestIdleActivityCountsParkedClaimsAndWaits() {
	s.clearPresence()
	const ws = "091fa3f6-0000-0000-0000-000000000004"
	p, e := s.seedTargetingProject(ws, "parked")
	_, err := s.pool.Exec(context.Background(), `UPDATE projects SET paused = true WHERE id = $1::uuid`, p)
	s.Require().NoError(err)
	hb := time.Now().Add(-time.Minute)
	s.seedClaimedTask(p, e, "in_progress", time.Hour, &hb, nil)      // live claim, heartbeat 1m ago
	s.seedClaimedTask(p, e, "in_progress", -time.Hour, nil, "event") // declared wait, lease lapsed
	s.seedClaimedTask(p, e, "in_progress", -time.Hour, nil, nil)     // dead claim: neither
	pa, ea := s.seedTargetingProject(ws, "archived")
	s.seedClaimedTask(pa, ea, "in_progress", time.Hour, &hb, "event")
	_, err = s.pool.Exec(context.Background(), `UPDATE projects SET status = 'archived' WHERE id = $1::uuid`, pa)
	s.Require().NoError(err)

	counts, err := s.svc.PendingWorkForWorkspace(context.Background(), ws)
	s.Require().NoError(err)
	s.True(counts.IsZero(), "the parked board: pending counts exclude paused rows")

	a, err := s.svc.IdleActivityForWorkspace(context.Background(), ws)
	s.Require().NoError(err)
	s.Equal(1, a.LiveClaims, "unexpired leases only, paused rows included, archived excluded")
	s.Equal(1, a.DeclaredWaits, "claimed in_progress rows with a wait, lease or not; archived excluded")
	s.True(a.HoldsClaims())
	s.Require().NotNil(a.LastClaimActivityAt)
	s.WithinDuration(hb, *a.LastClaimActivityAt, time.Second,
		"the live claim's newest board clock (heartbeat beats the 3h-old progress)")
	s.Equal(a.LastClaimActivityAt, a.LastActivityAt)
}
