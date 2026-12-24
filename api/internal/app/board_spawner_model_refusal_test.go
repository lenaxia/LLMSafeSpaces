// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_spawner_model_refusal_test.go — the spawner half of the
// no-silent-fallback contract (tsk-cloven-loggia-thirsts, the
// 2026-12-13 incident): when agentd's model pre-flight refuses the
// dispatch (error_code model_unresolved — the pod's model leg does not
// route: a configured model selection failed to resolve against the
// harness catalog the config writer rendered, or failed to land at the
// last materialize), the spawner REFUSES with the typed
// board.SpawnRefusedError — the board dresses the story's wait_reason
// and classifies the failed-fire episode spawn_refused. Pre-fix the
// dispatch minted the session anyway (a born-doomed worker running
// model-blind on the harness default) and the failure was invisible
// until stories hit the failure terminus hours later.
//
// NO degrade arm (contrast the A8 agent_not_found degrade): a model
// problem is not persona-shaped — re-dispatching into the same refusal
// would churn identically.

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apiwf "github.com/lenaxia/llmsafespaces/api/internal/workflows"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// TestBoardSpawner_ModelUnresolvedRefuses — the core pin: the pod's
// model pre-flight refusal surfaces as the TYPED spawn refusal (the
// detail verbatim), with no session, no retry, no degrade dispatch.
func TestBoardSpawner_ModelUnresolvedRefuses(t *testing.T) {
	c := &board.Claim{
		TaskID: "4d5e6f70-8a9b-4c0d-8e1f-2a3b4c5d6e7f", Stage: board.StageInProgress,
		ProjectID:   "e2fa7e6a-6216-406f-9ff6-45ef337fb155",
		WorkspaceID: "ws-model", ClaimToken: "tok-model",
		ShortID: "tsk-model-refusal",
		Task:    &board.Task{Description: "probe charter"},
	}
	exe := &a8StubDispatcher{resps: []*apiwf.NodeExecResponse{
		{ErrorCode: agentd.ErrorCodeModelUnresolved,
			Detail: `model source "opencode-relay/big-pickle" does not resolve against the rendered provider set`},
	}}
	spawner := newBoardSpawner(&stubActivator{ip: "10.42.0.9"}, exe, nil, nil, nil)

	id, err := spawner(context.Background(), c)
	require.Empty(t, id, "a refused spawn mints no session")
	require.Error(t, err)

	var refused *board.SpawnRefusedError
	require.True(t, errors.As(err, &refused),
		"the refusal must be the typed SpawnRefusedError, got %T: %v", err, err)
	assert.Equal(t, agentd.ErrorCodeModelUnresolved, refused.Code)
	assert.Contains(t, refused.Detail, "opencode-relay/big-pickle",
		"the pod's refusal detail rides verbatim — the story names what to fix")
	assert.Contains(t, err.Error(), "opencode-relay/big-pickle")

	require.Len(t, exe.reqs, 1, "no degrade/retry dispatch — a model refusal is terminal for the episode")
}

// TestBoardSpawner_ModelRefusalBeforePersonaDegrade — ordering pin: a
// refusal wins over the A8 persona degrade (a doomed model leg dooms
// the degraded dispatch too — the degrade arm must not run).
func TestBoardSpawner_ModelRefusalBeforePersonaDegrade(t *testing.T) {
	c := &board.Claim{
		TaskID: "4d5e6f70-8a9b-4c0d-8e1f-2a3b4c5d6e7f", Stage: board.StageInReview,
		ProjectID:   "e2fa7e6a-6216-406f-9ff6-45ef337fb155",
		WorkspaceID: "ws-model", ClaimToken: "tok-model-2",
		ShortID: "tsk-model-refusal-2",
		Persona: &board.PersonaConfig{RoleID: "11111111-2222-3333-4444-555555555555"},
		Task:    &board.Task{Description: "probe charter"},
	}
	exe := &a8StubDispatcher{resps: []*apiwf.NodeExecResponse{
		{ErrorCode: agentd.ErrorCodeModelUnresolved, Detail: "model leg unrouted"},
	}}
	spawner := newBoardSpawner(&stubActivator{ip: "10.42.0.9"}, exe, nil, nil, nil)

	_, err := spawner(context.Background(), c)
	require.Error(t, err)
	var refused *board.SpawnRefusedError
	require.True(t, errors.As(err, &refused), "typed refusal, got %T: %v", err, err)
	require.Len(t, exe.reqs, 1, "the persona-less degrade must NOT run past a model refusal")
}

// TestBoardSpawner_ModelNotInImageCatalogRefuses — the refinement's
// image-catalog refusal rides the SAME typed path: the harness image's
// live catalog does not serve the resolved id (an image bump dropped
// it — the last render is stale), the pod names the disagreement, and
// the spawner refuses with the typed error (no session, no degrade).
func TestBoardSpawner_ModelNotInImageCatalogRefuses(t *testing.T) {
	c := &board.Claim{
		TaskID: "4d5e6f70-8a9b-4c0d-8e1f-2a3b4c5d6e7f", Stage: board.StageInProgress,
		ProjectID:   "e2fa7e6a-6216-406f-9ff6-45ef337fb155",
		WorkspaceID: "ws-image", ClaimToken: "tok-image",
		ShortID: "tsk-image-refusal",
		Task:    &board.Task{Description: "probe charter"},
	}
	exe := &a8StubDispatcher{resps: []*apiwf.NodeExecResponse{
		{ErrorCode: agentd.ErrorCodeModelNotInImageCatalog,
			Detail: `model "acme/acme-large" resolves against the rendered provider config but is NOT served by the harness image's live catalog`},
	}}
	spawner := newBoardSpawner(&stubActivator{ip: "10.42.0.11"}, exe, nil, nil, nil)

	id, err := spawner(context.Background(), c)
	require.Empty(t, id)
	require.Error(t, err)
	var refused *board.SpawnRefusedError
	require.True(t, errors.As(err, &refused), "typed refusal, got %T: %v", err, err)
	assert.Equal(t, agentd.ErrorCodeModelNotInImageCatalog, refused.Code)
	assert.Contains(t, refused.Detail, "NOT served by the harness image's live catalog")
	require.Len(t, exe.reqs, 1, "no degrade/retry dispatch — an image-catalog refusal is terminal for the episode")
}

// TestBoardSpawner_SessionlessOtherCodesStillFailPlain — the refusal
// classification is the model code ONLY: any other session-less error
// code keeps the plain spawn-failure contract (never a typed refusal).
func TestBoardSpawner_SessionlessOtherCodesStillFailPlain(t *testing.T) {
	c := &board.Claim{
		TaskID: "4d5e6f70-8a9b-4c0d-8e1f-2a3b4c5d6e7f", Stage: board.StageInProgress,
		ProjectID:   "e2fa7e6a-6216-406f-9ff6-45ef337fb155",
		WorkspaceID: "ws-model", ClaimToken: "tok-model-3",
		ShortID: "tsk-model-refusal-3",
		Task:    &board.Task{Description: "probe charter"},
	}
	exe := &a8StubDispatcher{resps: []*apiwf.NodeExecResponse{
		{ErrorCode: agentd.ErrorCodeAgentNotFound, Detail: `agent "x" not found`},
	}}
	spawner := newBoardSpawner(&stubActivator{ip: "10.42.0.9"}, exe, nil, nil, nil)

	_, err := spawner(context.Background(), c)
	require.Error(t, err)
	var refused *board.SpawnRefusedError
	require.False(t, errors.As(err, &refused),
		"a persona-less agent_not_found is a plain spawn failure (no degrade arm, no refusal)")
}
