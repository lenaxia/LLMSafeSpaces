// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// workflow_agent_node_pi_test.go — the born-red pins for routing the
// workflow executor's agent-node verbs through the harness seam
// (#2176/#2164 scope 7). Pre-fix, execAgentNode and its helpers issue
// RAW opencode HTTP against the agent addr (POST /session, POST
// /session/:id/message, GET /agent, DELETE /session/:id — the five
// sites this change removes): on a pi pod the agent addr is the
// supervise-pi bridge serving only /v1/pi/*, so every opencode-shaped
// call 404s and ANY workflow/routine/trigger DAG with an agent node
// fails session_create_failed. The pins ride the REAL path: the
// handler → seamClientWithPassword (the ONE selection point) → the
// pi seam arm → the REAL bridge → the scripted pi fixture binary
// (pi_fake_test.go, the same wiring the #2175 MCP pins ride).
//
// Acceptance 1 (born-red): an agent-node workflow COMPLETES on pi
// wiring — create → send → turn-end (agent_settled) → history (the
// response surfaces from the persisted transcript) → ephemeral
// teardown.
//
// Acceptance 2 (parity): the opencode path is pinned UNCHANGED by the
// existing families (workflow_dedupe_test.go's byte-level wire pins,
// workflow_agent_a8_test.go's registry gate, the #1470/#1882 envelope
// suites) — those drive the same handler against opencode-shaped
// stubs through the seam's opencode arm, which builds byte-identical
// wire bodies. No pin in those files was edited for this change.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// agentNodeSpecDefault is the default-dispatch spec (no agent name —
// the A8 gate is skipped, the only shape a pi pod can honor).
const agentNodeSpecDefault = `{"prompt":"summarize {{.topic}}"}`

// dispatchAgentNodePi drives the REAL handler with an agent-node
// dispatch against the pi fixture. The handler password IS the seam
// client credential (the §D1 contract: workspacePassword is both an
// accepted credential and the CLIENT credential for agent-node harness
// calls) — so it must equal the bridge's password ("seam-pin-pw", what
// piSeamFixture wires), unlike the opencode-stub families whose stubs
// accept any Basic credential.
func dispatchAgentNodePi(t *testing.T, nodeID, workflowID, runID, spec string) *httptest.ResponseRecorder {
	t.Helper()
	body := fmt.Sprintf(`{"nodeId":%q,"nodeType":"agent","spec":%s,"input":{"topic":"kv"},"workflowId":%q,"runId":%q}`,
		nodeID, spec, workflowID, runID)
	req := authedReq(http.MethodPost, "/v1/workflow/node/execute", "seam-pin-pw", strings.NewReader(body))
	w := httptest.NewRecorder()
	workflowExecuteHandler("seam-pin-pw")(w, req)
	return w
}

// TestWorkflowAgentNode_PiHarness_Completes is the born-red main pin:
// the full agent-node lifecycle on pi wiring. Pre-fix the session
// create POST /session 404s at the bridge and the node fails
// session_create_failed before any prompt is delivered.
func TestWorkflowAgentNode_PiHarness_Completes(t *testing.T) {
	_, fixture := piSeamFixture(t, "PI_FAKE_ANSWER_ON_PROMPT=the scripted answer")

	w := dispatchAgentNodePi(t, "n1", "wf-1", "run-1", agentNodeSpecDefault)
	require.Equal(t, http.StatusOK, w.Code, "handler must succeed: %s", w.Body.String())
	errCode, output := decodeAgentNodeOutcome(t, w)
	require.Empty(t, errCode, "the agent node must complete on pi wiring, not fail: %s", w.Body.String())
	require.Equal(t, "the scripted answer", output["response"],
		"the turn's answer must surface from the persisted transcript (create → send → turn-end → history): %v", output)
	require.Equal(t, "summarize kv", output["prompt"], "the rendered prompt must ride the result unchanged")
	require.Equal(t, true, output["session_deleted"], "the ephemeral session must be torn down through the seam: %v", output)
	require.Empty(t, output["session_id"], "a deleted ephemeral leaves no surviving session id: %v", output)

	// The envelope reports the DELETED id (#1882): the engine's delete
	// propagation rides it platform-side.
	var env struct {
		DeletedSessionID string `json:"deletedSessionId"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &env))
	require.NotEmpty(t, env.DeletedSessionID, "the torn-down ephemeral must be reported as deleted")

	// The child booted pinned to the minted id and received the prompt
	// (the create → send legs reached a REAL pi child, not a 404 stub).
	_, statErr := os.Stat(filepath.Join(fixture, "boot", env.DeletedSessionID+".boot"))
	require.NoError(t, statErr, "the bridge must have spawned the fixture child for the node's session")
	prompted := false
	for _, l := range piFakeLines(filepath.Join(fixture, "cmds", env.DeletedSessionID+".cmds")) {
		if strings.HasPrefix(l, "prompt") {
			prompted = true
		}
	}
	require.True(t, prompted, "the node's message must reach the pinned child as one prompt command")

	// The teardown really unlinked the persisted carrier (reality over
	// intent): the file the fake persisted at prompt time is gone.
	matches, _ := filepath.Glob(filepath.Join(fixture, "persist", "*_"+env.DeletedSessionID+".jsonl"))
	require.Empty(t, matches, "the ephemeral carrier's persisted file must be unlinked")
}

// TestWorkflowAgentNode_PiHarness_NamedAgentRefused pins the honest
// A8 verdict on pi: the harness has no named-agent registry, so a
// named dispatch fails agent_not_found — the caller (the board
// spawner) degrades persona-less on exactly this code instead of the
// node silently running the persona-less default (the silent-fallback
// the A8 gate exists to prevent). The empty agent name is the only
// dispatch shape pi honors (the Completes pin above).
func TestWorkflowAgentNode_PiHarness_NamedAgentRefused(t *testing.T) {
	piSeamFixture(t)

	w := dispatchAgentNodePi(t, "n1", "wf-1", "run-1", `{"agent":"researcher","prompt":"summarize {{.topic}}"}`)
	require.Equal(t, http.StatusOK, w.Code)
	errCode, _ := decodeAgentNodeOutcome(t, w)
	require.Equal(t, "agent_not_found", errCode,
		"a named agent on a registry-less harness must be refused (never a silent persona-less run): %s", w.Body.String())
}

// TestWorkflowAgentNode_PiHarness_PreservedSessionKeepsSession pins
// the preserved mode on pi wiring: the session survives the node's
// completion and the envelope carries its id (the #1470 existence
// contract — preserved modes keep it).
func TestWorkflowAgentNode_PiHarness_PreservedSessionKeepsSession(t *testing.T) {
	piSeamFixture(t, "PI_FAKE_ANSWER_ON_PROMPT=the preserved answer")

	w := dispatchAgentNodePi(t, "n1", "wf-1", "run-1", `{"prompt":"summarize {{.topic}}","session":"preserve"}`)
	require.Equal(t, http.StatusOK, w.Code, "handler must succeed: %s", w.Body.String())
	errCode, output := decodeAgentNodeOutcome(t, w)
	require.Empty(t, errCode)
	require.Equal(t, "the preserved answer", output["response"])
	require.NotEmpty(t, output["session_id"], "a preserved session must survive the node")
	require.NotContains(t, output, "session_deleted", "a preserved session must not be torn down")

	var env struct {
		SessionID        string `json:"sessionId"`
		DeletedSessionID string `json:"deletedSessionId"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &env))
	require.Equal(t, output["session_id"], env.SessionID)
	require.Empty(t, env.DeletedSessionID)
}

// TestWorkflowAgentNode_HarnessContactOnlyThroughSeam is the drift
// pin for the fix itself: workflow_execute.go must hold NO direct
// agent-addr contact — every harness call the executor makes (session
// create, message send, agent registry, session delete) rides
// seamClientWithPassword, the ONE selection point. Pre-fix this pin
// is red by construction (five getAgentAddr call sites); post-fix a
// re-introduced raw call fails HERE, at test time — the
// mcp_seam_selection_pin_test.go posture applied to the executor.
func TestWorkflowAgentNode_HarnessContactOnlyThroughSeam(t *testing.T) {
	srcs := seamPinSources(t)
	body := srcs["workflow_execute.go"]
	require.NotEmpty(t, body, "the executor source must be present")
	require.NotContains(t, body, "getAgentAddr(",
		"the workflow executor must reach the harness ONLY through the seam client (no raw agent-addr HTTP; the agent addr is harness-keyed — opencode serve or the pi bridge)")
}
