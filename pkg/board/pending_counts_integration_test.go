// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/suite"
)

// pending_counts_integration_test.go — the engine-side seam's live-DB pin
// (tsk-fuzzy-whistle-recants): PendingWorkForWorkspace counts every
// non-terminal row (stage <> done) across EVERY project targeting the
// workspace, breaks the total down by stage, counts pending_input rows, and
// reports distinct contributing projects. Skips without a PG (the harness
// suite's TEST_DATABASE_URL contract).

type PendingCountsSuite struct {
	suite.Suite
	pool *pgxpool.Pool
	svc  *Service
}

func TestPendingCountsSuite(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://postgres:testpass@localhost:5433/llmsafespaces_test?sslmode=disable"
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Skipf("Skipping PG integration test: %v", err)
	}
	if err := pool.Ping(context.Background()); err != nil {
		t.Skipf("Skipping PG integration test: %v", err)
	}
	s := new(PendingCountsSuite)
	s.pool = pool
	s.svc = NewService(pool, EngineConfig{})
	suite.Run(t, s)
}

func (s *PendingCountsSuite) SetupTest() {
	ctx := context.Background()
	_, err := s.pool.Exec(ctx, `
		TRUNCATE TABLE tasks, epics, projects CASCADE`)
	s.Require().NoError(err)
	// users row is an FK target (projects.user_id).
	_, err = s.pool.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ('user-pending', 'user-pending', 'pending-counts@example.com', 'hash', true, 'user')
		ON CONFLICT (id) DO NOTHING`)
	s.Require().NoError(err)
}

func (s *PendingCountsSuite) TearDownSuite() {
	if s.pool != nil {
		s.pool.Close()
	}
}

// seedWorkspace inserts the workspaces row a targeting project's FK
// (projects_target_workspace_id_fkey, the real migrated schema's
// constraint) requires. Synthetic UUIDs must exist here BEFORE any
// project references them — CI's migrated-PG lane caught the missing
// seed on the first PR run.
func (s *PendingCountsSuite) seedWorkspace(wsID string) {
	ctx := context.Background()
	_, err := s.pool.Exec(ctx, `
		INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		VALUES ($1::uuid, 'user-pending', 'ws-pending-' || substr($1::text, 1, 8), 'default', now(), now())
		ON CONFLICT (id) DO NOTHING`,
		wsID)
	s.Require().NoError(err, "the workspace row must exist (projects_target_workspace_id_fkey target)")
}

// seedTargetingProject inserts a project targeting wsID and one epic under
// it (tasks reference (epic_id, project_id)); returns both ids.
func (s *PendingCountsSuite) seedTargetingProject(wsID, name string) (projectID, epicID string) {
	ctx := context.Background()
	s.seedWorkspace(wsID)
	s.Require().NoError(s.pool.QueryRow(ctx, `
		INSERT INTO projects (short_id, user_id, name, target_workspace_id)
		VALUES ('prj-' || substr(md5(random()::text) || md5(random()::text), 1, 8), 'user-pending', $1, $2::uuid)
		RETURNING id::text`, name, wsID).Scan(&projectID))
	s.Require().NoError(s.pool.QueryRow(ctx, `
		INSERT INTO epics (project_id, short_id, title, project_name, status)
		VALUES ($1::uuid, 'epc-' || substr(md5(random()::text) || md5(random()::text), 1, 8), 'e', $2, 'active')
		RETURNING id::text`, projectID, name).Scan(&epicID))
	return projectID, epicID
}

func (s *PendingCountsSuite) seedTask(projectID, epicID, stage string, pendingInput bool) {
	ctx := context.Background()
	var origin any
	if pendingInput {
		origin = "worker"
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO tasks (project_id, epic_id, short_id, title, stage, pending_input, pending_origin, project_name, epic_name)
		VALUES ($1::uuid, $2::uuid, 'tsk-' || substr(md5(random()::text) || md5(random()::text), 1, 8), 't', $3, $4, $5, 'p', 'e')`,
		projectID, epicID, stage, pendingInput, origin)
	s.Require().NoError(err)
}

func (s *PendingCountsSuite) TestCountsEveryNonTerminalStageAcrossProjects() {
	const ws = "11111111-2222-3333-4444-555555555555"
	p1, e1 := s.seedTargetingProject(ws, "alpha")
	p2, e2 := s.seedTargetingProject(ws, "beta")

	// The b7e9c337 board at suspend time: six pending rows across two
	// projects — 4 backlog, 1 in_progress (re-queued), 1 failed; zero
	// live leases (rows between claim cycles).
	s.seedTask(p1, e1, "backlog", false)
	s.seedTask(p1, e1, "backlog", false)
	s.seedTask(p1, e1, "backlog", false)
	s.seedTask(p2, e2, "backlog", false)
	s.seedTask(p2, e2, "in_progress", false)
	s.seedTask(p2, e2, "failed", false)

	w, err := s.svc.PendingWorkForWorkspace(context.Background(), ws)
	s.Require().NoError(err)
	s.Require().NotNil(w)
	s.Require().Equal(6, w.Total)
	s.Require().Equal(4, w.Backlog)
	s.Require().Equal(1, w.InProgress)
	s.Require().Equal(0, w.InReview)
	s.Require().Equal(1, w.Failed)
	s.Require().Equal(2, w.Projects)
	s.Require().False(w.IsZero())
}

func (s *PendingCountsSuite) TestDoneIsTerminalAndPendingInputCounts() {
	const ws = "aaaa1111-2222-3333-4444-555555555555"
	p, e := s.seedTargetingProject(ws, "gamma")

	s.seedTask(p, e, "done", false)       // settled — not pending
	s.seedTask(p, e, "in_review", false)  // awaiting verdict — pending
	s.seedTask(p, e, "in_progress", true) // parked on a pending ask — pending

	w, err := s.svc.PendingWorkForWorkspace(context.Background(), ws)
	s.Require().NoError(err)
	s.Require().Equal(2, w.Total)
	s.Require().Equal(1, w.InReview)
	s.Require().Equal(1, w.InProgress)
	s.Require().Equal(1, w.PendingInput, "a pending_input row is pending work with a named waiter")
}

func (s *PendingCountsSuite) TestUnrelatedWorkspaceIsZero() {
	const ws = "bbbb2222-3333-4444-5555-666666666666"
	const other = "cccc3333-4444-5555-6666-777777777777"
	p, e := s.seedTargetingProject(other, "elsewhere")
	s.seedTask(p, e, "backlog", false)

	w, err := s.svc.PendingWorkForWorkspace(context.Background(), ws)
	s.Require().NoError(err)
	s.Require().True(w.IsZero())
	s.Require().Equal(0, w.Projects)
}

func (s *PendingCountsSuite) TestEmptyWorkspaceIDShortCircuits() {
	w, err := s.svc.PendingWorkForWorkspace(context.Background(), "")
	s.Require().NoError(err)
	s.Require().True(w.IsZero())
}
