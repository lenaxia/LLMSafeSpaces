// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_spawner_model_test.go — the #2307 APPLICATION lane's born-red
// spawn pins (design 0077 §5.1 + §9 pins 10 and 17): the resolved ref
// rides the dispatch spec's model key ONLY when the claim carries one
// (nil = byte-identical spec — the Persona nullability discipline), a
// model_apply_failed response FAILS the spawn with NO model-less retry
// (the §5.1 step-5 A8 contrast — the persona degrade is persona-only
// and stays that way), and the reviewer claim resolves and carries the
// SAME story model (§5.3 — no new machinery, the reviewer is every
// claim).

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	apiwf "github.com/lenaxia/llmsafespaces/api/internal/workflows"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/board"
	"github.com/stretchr/testify/require"
)

// modelClaim builds a claim carrying the resolved ref.
func modelClaim(stage string) *board.Claim {
	c := a8PersonaClaim()
	c.Stage = stage
	c.Model = &board.ModelRef{Provider: "thekaocloud", ID: "glm-5.3"}
	c.ModelSource = board.ModelSourceStory
	return c
}

// decodeSpecMap unmarshals a dispatch spec for assertions.
func decodeSpecMap(t *testing.T, req *apiwf.NodeExecRequest) map[string]any {
	t.Helper()
	var spec map[string]any
	if err := json.Unmarshal(req.Spec, &spec); err != nil {
		t.Fatalf("spec decode: %v", err)
	}
	return spec
}

// TestBoardSpawnRequest_CarriesModel (§9 pin 10): a claim with a
// resolved ref dispatches spec["model"]="provider/model" — the
// qualified one-encoding form; a NIL claim.Model dispatches the spec
// BYTE-IDENTICAL to today (no model key at all). The persona-less
// degraded retry carries the model TOO (the A8 retry is persona-only —
// the model is not its degrade axis). Born-red pre-fix: no model key
// exists on any spec.
func TestBoardSpawnRequest_CarriesModel(t *testing.T) {
	// A resolved ref rides the spec, qualified.
	spec := decodeSpecMap(t, boardSpawnRequest(modelClaim(board.StageInProgress)))
	require.Equal(t, "thekaocloud/glm-5.3", spec["model"],
		"the qualified form rides the dispatch — one encoding from storage to dispatch")
	require.Equal(t, "new", spec["session"], "the dispatch's other keys stay untouched")

	// A bare-flat ref rides VERBATIM (§6's fallback rule — the
	// unreadable-catalog optimistic arm applies the stored ref as-is).
	bare := modelClaim(board.StageInProgress)
	bare.Model = &board.ModelRef{ID: "glm-5.3"}
	spec = decodeSpecMap(t, boardSpawnRequest(bare))
	require.Equal(t, "glm-5.3", spec["model"], "a bare-flat ref rides verbatim")

	// NIL = byte-identical dispatch: no model key AT ALL (the Persona
	// nullability discipline — the spec renders exactly today's shape).
	nilSpec := decodeSpecMap(t, boardSpawnRequest(a8PersonaClaim()))
	_, has := nilSpec["model"]
	require.False(t, has, "a nil claim.Model dispatches BYTE-IDENTICAL — no model key, ever")
	require.Equal(t, "new", nilSpec["session"])
	require.NotNil(t, nilSpec["prompt"])

	// The persona-less degraded retry carries the model too: the A8
	// retry's degrade axis is the PERSONA (never the model — a model-less
	// retry would be the silent contract break §5.1 step 5 kills).
	retry := boardSpawnRequestPersonalessRetry(modelClaim(board.StageInProgress))
	retrySpec := decodeSpecMap(t, retry)
	require.Equal(t, "thekaocloud/glm-5.3", retrySpec["model"],
		"the degraded retry stays modeled — the persona-less retry is PERSONA-only")
	require.NotContains(t, retrySpec, "agent", "the degraded retry drops the agent key (its actual axis)")
}

// TestBoardSpawn_ModelApplyFailedFailsSpawn (§9 pin 10's contrast
// pin): a model_apply_failed response FAILS the spawn — NO model-less
// retry (unlike A8's persona degrade; a worker on the wrong model
// violates the story's contract), ONE dispatch total, and the minted
// session is never returned as the assignee. Born-red pre-fix: the
// non-empty SessionID falls through the A8 arm and the spawn SUCCEEDS.
func TestBoardSpawn_ModelApplyFailedFailsSpawn(t *testing.T) {
	exe := &a8StubDispatcher{resps: []*apiwf.NodeExecResponse{
		{SessionID: "ses-modeled-1", ErrorCode: agentd.ErrorCodeModelApplyFailed,
			Detail: "pi requires provider/model: model ref \"glm-5.3\" has no provider"},
	}}
	spawner := newBoardSpawner(&stubActivator{ip: "10.42.0.7"}, exe, nil, nil, nil)

	id, err := spawner(context.Background(), modelClaim(board.StageInProgress))
	require.Error(t, err, "a refused model apply FAILS the spawn — never a silently-unmodeled worker")
	require.Empty(t, id, "the refused episode mints NO assignee identity")
	require.Len(t, exe.reqs, 1,
		"NO model-less retry: exactly ONE dispatch (the persona-less degrade is persona-only — §5.1 step 5)")
	require.Contains(t, err.Error(), agentd.ErrorCodeModelApplyFailed,
		"the failure names the refusal code for the ladder's observability")
}

// TestReviewerClaimCarriesStoryModel (§9 pin 17): the in_review
// reviewer persona claim resolves and carries the SAME resolved model
// the worker claim carries (§5.3 — reviewers run on the story's model;
// no special case anywhere; the charter is unchanged — the model is
// dispatch state, never charter prose). Born-red pre-fix: no model key
// exists on any spec.
func TestReviewerClaimCarriesStoryModel(t *testing.T) {
	spec := decodeSpecMap(t, boardSpawnRequest(modelClaim(board.StageInReview)))
	require.Equal(t, "thekaocloud/glm-5.3", spec["model"],
		"the reviewer persona claim carries the SAME resolved model as the worker claim")
	require.Equal(t, "11111111-2222-3333-4444-555555555555", spec["agent"],
		"the charter dispatch (the agent role) is UNCHANGED — the model is dispatch state, never charter prose")
	prompt, _ := spec["prompt"].(string)
	require.False(t, strings.Contains(prompt, "glm-5.3"),
		"the model NEVER rides the charter prose — the persona charter stays role-only")
}
