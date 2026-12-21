// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// spawn_persona_model_attach_internal_test.go — the #2307 §5.1
// application lane's regression pin for the spawnFor model attach (the
// reviewer/persona lane's half of the contract). In-package because
// spawnFor is unexported; integration because the attach resolves
// against the row. The e2e family
// (TestPersona_ReviewerSpawnCarriesResolvedModel) pins the contract
// THROUGH the stage entry; this pin holds the PRIMITIVE directly:
//
//   - the attach: a persona spawn (spawnFor) dispatches the claim's
//     resolved story model — the 2026-12-21 live exercise caught this
//     lane born model-less (every persona dispatch carried NO model
//     key and the harness default applied; on a relay pod that is
//     opencode-relay/big-pickle, whose exhausted free tier 429'd each
//     reviewer's first turn and the reclaim loop burned the attempts
//     into the failure terminus);
//   - the honest-absence arm: a task with an empty model chain
//     dispatches model-less, byte-identical (never a fabricated ref).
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

// personaAttachRole is the internal test's directory fixture (the
// board_test fakes live in another package).
var personaAttachRole = AgentRoleRef{ID: "22222222-2222-2222-2222-222222222222", Slug: "attach-reviewer", Name: "Attach Reviewer", Scope: "platform"}

type attachRoleDirectory struct{}

func (attachRoleDirectory) AgentRolesForUser(context.Context, string) ([]AgentRoleRef, error) {
	return []AgentRoleRef{personaAttachRole}, nil
}

// attachCaptureSpawner records the claims spawnSync dispatches.
type attachCaptureSpawner struct {
	claims []*Claim
}

func (a *attachCaptureSpawner) Spawn(_ context.Context, c *Claim) (string, error) {
	a.claims = append(a.claims, c)
	return "sess-attach-" + c.ShortID, nil
}

func TestSpawnFor_PersonaAttachRidesResolvedModel(t *testing.T) {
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

	// Seed the minimum shape (the spawn-heal internal-test precedent):
	// user → workspace → project → epic → two in_review task rows
	// carrying live claim tokens (spawnFor's own guard set), one with a
	// story model_ref and one without.
	const owner = "spawn-attach-user"
	const ref = "thekaocloud/glm-5.3-flash"
	wsID := uuid.Must(uuid.NewV7()).String()
	projID := uuid.Must(uuid.NewV7()).String()
	epicID := uuid.Must(uuid.NewV7()).String()
	taskWithModel := uuid.Must(uuid.NewV7()).String()
	taskWithoutModel := uuid.Must(uuid.NewV7()).String()
	tokenWith := uuid.Must(uuid.NewV7()).String()
	tokenWithout := uuid.Must(uuid.NewV7()).String()
	_, err = pool.Exec(ctx, `
		TRUNCATE TABLE board_events, board_transitions, board_dependencies, board_sweeps, tasks, epics, projects, workspaces CASCADE`)
	require.NoError(t, err, "truncate")
	_, err = pool.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ($1, $1, 'spawn-attach@example.com', 'hash', true, 'user')
		ON CONFLICT (id) DO NOTHING`, owner)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		VALUES ($1::uuid, $2, 'spawn-attach-ws', 'default', now(), now())`, wsID, owner)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO projects (id, short_id, user_id, name, target_workspace_id, worker_slots, tags)
		VALUES ($1::uuid, 'prj-spawn-attach-pin', $2, 'spawn-attach-proj', $3::uuid, 2, '{}')`, projID, owner, wsID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO epics (id, project_id, short_id, title, project_name, status)
		VALUES ($1::uuid, $2::uuid, 'epc-spawn-attach-pin', 'spawn attach epic', 'spawn-attach-proj', 'active')`, epicID, projID)
	require.NoError(t, err)
	seedTask := func(id, shortID, model, token string) {
		_, err := pool.Exec(ctx, `
			INSERT INTO tasks (id, project_id, epic_id, short_id, title, description, stage, kind,
			                   project_name, epic_name, tags, acceptance_criteria,
			                   claim_token, lease_expires_at, stage_entered_at, model_ref)
			VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $4, 'the attach primitive',
			        'in_review', 'story',
			        'spawn-attach-proj', 'spawn attach epic', '{}',
			        '[{"text":"the attach holds"}]'::jsonb,
			        $5::uuid, now() + interval '2 minutes', now(),
			        NULLIF($6, ''))`,
			id, projID, epicID, shortID, token, model)
		require.NoError(t, err, "seed task %s", shortID)
	}
	seedTask(taskWithModel, "tsk-attach-with-model", ref, tokenWith)
	seedTask(taskWithoutModel, "tsk-attach-no-model", "", tokenWithout)

	spawner := &attachCaptureSpawner{}
	svc := NewService(pool, EngineConfig{LeaseDuration: 200 * time.Millisecond},
		WithWorkerSpawner(spawner.Spawn),
		WithRoleDirectory(attachRoleDirectory{}))
	_, cfgErr := svc.SetProjectBoardConfig(ctx,
		Actor{Kind: ActorUser, UserID: owner, Surface: SurfaceREST}, projID, "",
		&BoardConfigOverride{StagePersonas: &map[string]PersonaConfig{
			"in_review": {RoleID: personaAttachRole.ID},
		}})
	require.NoError(t, cfgErr, "set stage personas")

	// Arm 1 — the attach: the model-bearing task's persona spawn rides
	// the resolved story ref (born-RED: spawnFor never attached).
	svc.spawnFor(ctx, taskWithModel, tokenWith)
	require.Len(t, spawner.claims, 1, "the persona spawn fired")
	disp := spawner.claims[0]
	require.NotNil(t, disp.Persona, "the persona resolved (the spawn went through the persona arm)")
	require.Equal(t, personaAttachRole.ID, disp.Persona.RoleID)
	require.NotNil(t, disp.Model, "the persona spawn carries the claim's resolved model — born-RED")
	assert.Equal(t, ref, disp.Model.String())
	assert.Equal(t, ModelSourceStory, disp.ModelSource)
	assert.Equal(t, StageInReview, disp.Stage)

	// Arm 2 — the honest absence: an empty chain dispatches model-less,
	// byte-identical (never a fabricated ref).
	svc.spawnFor(ctx, taskWithoutModel, tokenWithout)
	require.Len(t, spawner.claims, 2, "the model-less persona spawn fired too")
	absent := spawner.claims[1]
	require.NotNil(t, absent.Persona, "the persona resolved on the model-less arm too")
	assert.Nil(t, absent.Model, "an empty chain dispatches model-less (honest absence)")
	assert.Empty(t, absent.ModelSource)
}
