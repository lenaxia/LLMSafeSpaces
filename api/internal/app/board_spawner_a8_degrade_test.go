// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_spawner_a8_degrade_test.go — the A8 degrade pins (review round 2
// of the role-only model, PR #1990 F1; reworked by the 2026-12-16
// wrap-up-dispatch finding): when agentd's pre-validation rejects a
// persona'd dispatch with agent_not_found (the referenced role never
// materialized in that pod's harness agent registry — opencode itself
// would have silently fallen back to the build agent, and the PI leg
// has NO named-agent registry at all, so the verdict is permanent
// there), the spawner degrades ONCE to a dispatch without the agent
// key and with a FRESH RunID (the #1957 mux drops a re-used
// (workflow, run) charter key), and any OTHER error code keeps today's
// spawn-failure contract.
//
// The 2026-12-16 finding LANE-SPLITS the degraded charter: on the
// REVIEW lane (an in_review story row, a wrapup row) the degraded
// dispatch must carry the persona's verdict-channel charter INLINE —
// the pinned DefaultReviewerRoleSystemPrompt /
// DefaultWrapUpReviewerRoleSystemPrompt prose — because a persona-less
// WORKER charter on the review lane is the idle-hold defect class
// itself: the session holds the reviewer claim chartered with the
// IMPLEMENTER loop ("move the task to in_review" — already behind it),
// records no verdict, and the row idle-holds its claim + fleet slot
// until the ladder churns it to the wedge terminus (the 2026-12-14/15
// incident: every verify-and-close row manual-minted). The implementer
// lane keeps the byte-identical worker-charter degrade (the task body
// + implementer loop IS the working charter there).

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	apiwf "github.com/lenaxia/llmsafespaces/api/internal/workflows"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// a8StubDispatcher records every dispatch and answers from a scripted
// queue of responses (one per Execute call).
type a8StubDispatcher struct {
	resps    []*apiwf.NodeExecResponse
	reqs     []*apiwf.NodeExecRequest
	spawnErr error
}

func (d *a8StubDispatcher) Execute(ctx context.Context, workspaceID, podIP string, req *apiwf.NodeExecRequest) (*apiwf.NodeExecResponse, error) {
	d.reqs = append(d.reqs, req)
	if d.spawnErr != nil {
		return nil, d.spawnErr
	}
	if len(d.resps) == 0 {
		panic("a8StubDispatcher: scripted responses exhausted")
	}
	r := d.resps[0]
	d.resps = d.resps[1:]
	return r, nil
}

// a8PersonaClaim is the REVIEW-lane claim shape (an in_review story row
// carrying the in_review persona — the spawn the in_review handoff's
// entry mint fires).
func a8PersonaClaim() *board.Claim {
	return &board.Claim{
		TaskID: "3eec1981-b775-4934-bd52-90e9baca03da", Stage: board.StageInReview,
		ProjectID:   "e2fa7e6a-6216-406f-9ff6-45ef337fb155",
		WorkspaceID: "ws-a8", ClaimToken: "tok-a8",
		ShortID: "tsk-a8-degrade",
		Persona: &board.PersonaConfig{RoleID: "11111111-2222-3333-4444-555555555555"},
		Task:    &board.Task{Description: "probe charter", Kind: board.TaskKindStory},
	}
}

// a8ImplementerClaim is the IMPLEMENTER-lane claim shape (an
// in_progress row carrying the in_progress persona — the grant's
// spawn).
func a8ImplementerClaim() *board.Claim {
	c := a8PersonaClaim()
	c.Stage = board.StageInProgress
	c.Task.Kind = board.TaskKindStory
	return c
}

// a8WrapupClaim is the wrap-up row's claim shape (kind=wrapup, the
// epic wrap-up reviewer's dispatch).
func a8WrapupClaim() *board.Claim {
	c := a8PersonaClaim()
	c.Task.Kind = board.TaskKindWrapup
	return c
}

// a8RefusedThenSessioned scripts the canonical A8-then-degrade exchange.
func a8RefusedThenSessioned() *a8StubDispatcher {
	return &a8StubDispatcher{resps: []*apiwf.NodeExecResponse{
		{ErrorCode: agentd.ErrorCodeAgentNotFound, Detail: "agent \"11111111-2222-3333-4444-555555555555\" not found"},
		{SessionID: "sess-degraded-1"},
	}}
}

// a8Specs unmarshals the recorded dispatches' specs.
func a8Specs(t *testing.T, reqs []*apiwf.NodeExecRequest) []map[string]any {
	t.Helper()
	out := make([]map[string]any, 0, len(reqs))
	for _, r := range reqs {
		var spec map[string]any
		if err := json.Unmarshal(r.Spec, &spec); err != nil {
			t.Fatalf("spec not json: %v", err)
		}
		out = append(out, spec)
	}
	return out
}

// TestBoardSpawner_A8DegradeReviewLaneCarriesVerdictCharter — THE
// born-red pin (the 2026-12-16 wrap-up-dispatch finding): the in_review
// handoff's reviewer dispatch refused agent_not_found degrades to a
// dispatch that carries NO agent key (the harness cannot resolve the
// role) but keeps the persona preamble AND carries the pinned
// verdict-channel charter INLINE — the spawned session can actually
// perform the review (record the verdict, walk the criteria, honor the
// Done guard). The implementer loop must NOT render: a worker charter
// on the review lane is the idle-hold defect class itself. The RunID
// stays fresh (-np) per #1957.
func TestBoardSpawner_A8DegradeReviewLaneCarriesVerdictCharter(t *testing.T) {
	c := a8PersonaClaim()
	exe := a8RefusedThenSessioned()
	spawner := newBoardSpawner(&stubActivator{ip: "10.42.0.7"}, exe, nil, nil, nil)
	id, err := spawner(context.Background(), c)
	if err != nil || id != "sess-degraded-1" {
		t.Fatalf("degraded spawn failed: id=%s err=%v", id, err)
	}
	if len(exe.reqs) != 2 {
		t.Fatalf("expected exactly 2 dispatches (refused + degraded), got %d", len(exe.reqs))
	}
	first, second := exe.reqs[0], exe.reqs[1]
	specs := a8Specs(t, exe.reqs)
	spec1, spec2 := specs[0], specs[1]

	if spec1["agent"] != "11111111-2222-3333-4444-555555555555" {
		t.Fatalf("the refused dispatch must carry the role reference: %+v", spec1)
	}
	if _, ok := spec2["agent"]; ok {
		t.Fatalf("the degraded dispatch must carry NO agent key: %+v", spec2)
	}
	p, _ := spec2["prompt"].(string)
	if !strings.Contains(p, "agent role for task") {
		t.Fatalf("the degraded review-lane charter must keep the persona preamble (the reviewer knows its role): %q", p)
	}
	if !strings.Contains(p, "board_record_verdict") {
		t.Fatalf("the degraded review-lane charter must carry the pinned verdict-channel charter inline (board_record_verdict procedure): %q", p)
	}
	if strings.Contains(p, "Work the task to completion") {
		t.Fatalf("the degraded review-lane charter must NOT render the implementer loop (the idle-hold defect class): %q", p)
	}
	if second.RunID == first.RunID {
		t.Fatalf("the degraded dispatch re-used the refused episode's RunID (#1957 charter drop): %s", second.RunID)
	}
	if !strings.HasSuffix(second.RunID, "-np") {
		t.Fatalf("the degraded RunID must carry the -np marker: %s", second.RunID)
	}
}

// TestBoardSpawner_A8DegradeWrapupCarriesWrapupCharter — the wrap-up
// row's dispatch (kind=wrapup) degrades to the WRAP-UP reviewer's
// judgment charter inline (DefaultWrapUpReviewerRoleSystemPrompt) —
// never the story reviewer's verdict charter, never the implementer
// loop.
func TestBoardSpawner_A8DegradeWrapupCarriesWrapupCharter(t *testing.T) {
	c := a8WrapupClaim()
	exe := a8RefusedThenSessioned()
	spawner := newBoardSpawner(&stubActivator{ip: "10.42.0.7"}, exe, nil, nil, nil)
	id, err := spawner(context.Background(), c)
	if err != nil || id != "sess-degraded-1" {
		t.Fatalf("degraded spawn failed: id=%s err=%v", id, err)
	}
	specs := a8Specs(t, exe.reqs)
	if _, ok := specs[1]["agent"]; ok {
		t.Fatalf("the degraded dispatch must carry NO agent key: %+v", specs[1])
	}
	p, _ := specs[1]["prompt"].(string)
	if !strings.Contains(p, "aggregate diff") {
		t.Fatalf("the degraded wrap-up charter must carry the wrap-up judgment charter inline: %q", p)
	}
	if strings.Contains(p, "Work the task to completion") {
		t.Fatalf("the degraded wrap-up charter must NOT render the implementer loop: %q", p)
	}
}

// TestBoardSpawner_A8DegradeImplementerLaneStaysWorkerCharter — the
// implementer lane's degrade stays BYTE-IDENTICAL to the pre-finding
// shape: no agent key, NO persona preamble, the worker charter (task
// body + the implementer loop — the working charter on in_progress),
// fresh -np RunID. The lane split must not touch the grant/bounce
// spawns.
func TestBoardSpawner_A8DegradeImplementerLaneStaysWorkerCharter(t *testing.T) {
	c := a8ImplementerClaim()
	exe := a8RefusedThenSessioned()
	spawner := newBoardSpawner(&stubActivator{ip: "10.42.0.7"}, exe, nil, nil, nil)
	id, err := spawner(context.Background(), c)
	if err != nil || id != "sess-degraded-1" {
		t.Fatalf("degraded spawn failed: id=%s err=%v", id, err)
	}
	if len(exe.reqs) != 2 {
		t.Fatalf("expected exactly 2 dispatches (refused + degraded), got %d", len(exe.reqs))
	}
	specs := a8Specs(t, exe.reqs)
	if _, ok := specs[1]["agent"]; ok {
		t.Fatalf("the degraded dispatch must carry NO agent key: %+v", specs[1])
	}
	p, _ := specs[1]["prompt"].(string)
	if strings.Contains(p, "agent role for task") {
		t.Fatalf("the degraded implementer charter must be the persona-less render (no role preamble): %q", p)
	}
	if !strings.Contains(p, "Work the task to completion") {
		t.Fatalf("the degraded implementer charter must carry the implementer loop: %q", p)
	}
	if !strings.HasSuffix(exe.reqs[1].RunID, "-np") {
		t.Fatalf("the degraded RunID must carry the -np marker: %s", exe.reqs[1].RunID)
	}
}

// TestBoardSpawner_A8DegradeIsOneShot — a persona-LESS claim refused
// agent_not_found (cannot happen — no agent key is dispatched) must
// NOT loop or degrade: the spawn fails with today's contract.
func TestBoardSpawner_A8DegradeIsOneShot(t *testing.T) {
	c := a8PersonaClaim()
	c.Persona = nil
	exe := &a8StubDispatcher{resps: []*apiwf.NodeExecResponse{
		{ErrorCode: agentd.ErrorCodeAgentNotFound},
	}}
	spawner := newBoardSpawner(&stubActivator{ip: "10.42.0.7"}, exe, nil, nil, nil)
	id, err := spawner(context.Background(), c)
	if err == nil || id != "" {
		t.Fatalf("a persona-less agent_not_found must fail the spawn (no degrade arm): id=%s err=%v", id, err)
	}
	if len(exe.reqs) != 1 {
		t.Fatalf("expected exactly 1 dispatch (no persona to degrade), got %d", len(exe.reqs))
	}
}

// TestBoardSpawner_OtherErrorCodesKeepTheFailureContract — only the A8
// code degrades; any other errorCode (e.g. agent_list_failed, script
// failures) keeps the spawn-failure contract so transient outages heal
// by lease lapse instead of silently downgrading the worker.
func TestBoardSpawner_OtherErrorCodesKeepTheFailureContract(t *testing.T) {
	for _, code := range []string{"agent_list_failed", "script_failed", "session_create_failed", ""} {
		exe := &a8StubDispatcher{resps: []*apiwf.NodeExecResponse{{ErrorCode: code, Detail: "boom"}}}
		spawner := newBoardSpawner(&stubActivator{ip: "10.42.0.7"}, exe, nil, nil, nil)
		id, err := spawner(context.Background(), a8PersonaClaim())
		if err == nil || id != "" {
			t.Fatalf("errorCode %q must fail the spawn: id=%s err=%v", code, id, err)
		}
		if len(exe.reqs) != 1 {
			t.Fatalf("errorCode %q: expected exactly 1 dispatch, got %d", code, len(exe.reqs))
		}
	}
}

// TestBoardSpawnRequestPersonalessRetry_Shape — the degraded request
// builder pinned directly: no agent key on the degraded spec, the
// fresh-session contract kept, the RunID suffixed, and the identity
// fields derived from the SAME claim (nothing else may drift). The
// review-lane claim's degraded spec additionally carries the inline
// charter (the prompt differs from the base) while the identity fields
// hold.
func TestBoardSpawnRequestPersonalessRetry_Shape(t *testing.T) {
	c := a8PersonaClaim()
	base := boardSpawnRequest(c)
	degraded := boardSpawnRequestPersonalessRetry(c)
	if degraded.RunID != base.RunID+"-np" {
		t.Fatalf("degraded RunID must be the base + -np: got %s want %s-np", degraded.RunID, base.RunID)
	}
	var spec map[string]any
	if err := json.Unmarshal(degraded.Spec, &spec); err != nil {
		t.Fatalf("degraded spec not json: %v", err)
	}
	if _, ok := spec["agent"]; ok {
		t.Fatalf("degraded spec must carry no agent key: %+v", spec)
	}
	if spec["session"] != "new" {
		t.Fatalf("degraded spec must keep the fresh-session contract: %+v", spec)
	}
	if degraded.WorkflowID != base.WorkflowID || degraded.NodeID != base.NodeID {
		t.Fatalf("degraded request must not drift identity fields: %+v vs %+v", degraded, base)
	}
}
