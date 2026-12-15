// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// spawn_after_model_heal_internal_test.go — the #2307 acceptance lane's
// regression pin for the spawnAfter task-row self-heal (the review
// round-0 robustness finding's degradation arm). In-package because
// spawnAfter is unexported; integration because the heal's failure arm
// is a real resolveTask against the row. The acceptance lane's e2e
// family (model_hierarchy_end_to_end_integration_test.go) pins the
// heal's happy path THROUGH the mint (ClaimNext); this pin holds the
// PRIMITIVE and its two contracts directly:
//
//   - the heal: a nil-Task claim reaches the attach with the row
//     loaded — the model rides the dispatch (the dead-on-arrival bug
//     the family caught cannot come back through a caller that skips
//     the echo preload);
//   - the degradation: a FAILED resolve is LOUD but not fatal — the
//     dispatch continues model-less (byte-identical) with the WARN
//     naming the task (the projectFor/claimSalvage convention — never
//     a silent model-less dispatch while the read edge may still
//     render a resolved model).
package board

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// healCaptureSpawner records the claims spawnSync dispatches.
type healCaptureSpawner struct {
	claims []*Claim
}

func (h *healCaptureSpawner) Spawn(_ context.Context, c *Claim) (string, error) {
	h.claims = append(h.claims, c)
	return "sess-heal-" + c.ShortID, nil
}

func TestSpawnAfter_ModelHealLoadsTaskAndDegradesLoudly(t *testing.T) {
	ctx := context.Background()

	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://postgres:testpass@localhost:5433/llmsafespaces_test?sslmode=disable"
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Skipf("Skipping PG integration test: %v", err)
	}
	if err := pool.Ping(ctx); err != nil {
		t.Skipf("Skipping PG integration test: %v", err)
	}
	defer pool.Close()

	// Seed the minimum shape (the 2128 internal-test precedent):
	// user → workspace → project → epic → one task row carrying a
	// model_ref (deterministic uuids; the truncate isolates).
	const owner = "spawn-heal-user"
	wsID := uuid.Must(uuid.NewV7()).String()
	projID := uuid.Must(uuid.NewV7()).String()
	epicID := uuid.Must(uuid.NewV7()).String()
	taskID := uuid.Must(uuid.NewV7()).String()
	_, err = pool.Exec(ctx, `
		TRUNCATE TABLE board_events, board_transitions, board_dependencies, board_sweeps, tasks, epics, projects, workspaces CASCADE`)
	require.NoError(t, err, "truncate")
	_, err = pool.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ($1, $1, 'spawn-heal@example.com', 'hash', true, 'user')
		ON CONFLICT (id) DO NOTHING`, owner)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		VALUES ($1::uuid, $2, 'spawn-heal-ws', 'default', now(), now())`, wsID, owner)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO projects (id, short_id, user_id, name, target_workspace_id, worker_slots, tags)
		VALUES ($1::uuid, 'prj-spawn-heal-pin', $2, 'spawn-heal-proj', $3::uuid, 2, '{}')`, projID, owner, wsID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO epics (id, project_id, short_id, title, project_name, status)
		VALUES ($1::uuid, $2::uuid, 'epc-spawn-heal-pin', 'spawn heal epic', 'spawn-heal-proj', 'active')`, epicID, projID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO tasks (id, project_id, epic_id, short_id, title, description, stage, kind,
		                   project_name, epic_name, tags, acceptance_criteria,
		                   assignee_session, claim_token, lease_expires_at, stage_entered_at, model_ref)
		VALUES ($1::uuid, $2::uuid, $3::uuid, 'tsk-spawn-heal-pin', 'the heal pin', 'the attach primitive',
		        'backlog', 'story',
		        'spawn-heal-proj', 'spawn heal epic', '{}',
		        '[{"text":"the heal holds"}]'::jsonb,
		        NULL, NULL, NULL, now(), 'thekaocloud/glm-5.3-flash')`, taskID, projID, epicID)
	require.NoError(t, err)

	spawner := &healCaptureSpawner{}
	svc := NewService(pool, EngineConfig{LeaseDuration: 200 * time.Millisecond}, WithWorkerSpawner(spawner.Spawn))
	warns := captureWarns(t)

	// Arm 1 — the heal: the mint's ordering hands spawnAfter a nil-Task
	// claim; the heal loads the row and the attach rides the dispatch.
	c := &Claim{TaskID: taskID, ProjectID: projID, WorkspaceID: wsID}
	svc.spawnAfter(ctx, c)
	require.Len(t, spawner.claims, 1, "the dispatch continues (the spawn fired)")
	disp := spawner.claims[0]
	require.NotNil(t, disp.Task, "the heal loaded the row before the attach")
	require.NotNil(t, disp.Model, "the model attach rode the dispatch (the dead-on-arrival bug stays dead)")
	assert.Equal(t, "thekaocloud/glm-5.3-flash", disp.Model.String())
	assert.Equal(t, ModelSourceStory, disp.ModelSource)
	assert.NotContains(t, warns.String(), "spawn task resolve failed", "the happy heal is quiet")

	// Arm 2 — the degradation: a resolve that CANNOT find the row is
	// LOUD but not fatal — the dispatch continues model-less with the
	// warn naming the task (never a silent model-less dispatch).
	spawner.claims = nil
	ghost := uuid.Must(uuid.NewV7()).String()
	c2 := &Claim{TaskID: ghost, ProjectID: projID, WorkspaceID: wsID}
	svc.spawnAfter(ctx, c2)
	require.Len(t, spawner.claims, 1, "a failed heal still dispatches (never a failed spawn)")
	assert.Nil(t, spawner.claims[0].Model, "the failed heal dispatches model-less (byte-identical)")
	assert.Empty(t, spawner.claims[0].ModelSource)
	logged := warns.String()
	assert.Contains(t, logged, "spawn task resolve failed", "the failed heal is LOUD")
	assert.Contains(t, logged, ghost, "the WARN names the unresolvable task verbatim")
}
