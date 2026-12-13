// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// workflow_model_gate_test.go — the model pre-flight pins
// (tsk-cloven-loggia-thirsts, the 2026-12-13 incident): an agent-node
// dispatch on a pod whose model leg does not route is refused with
// error_code model_unresolved in the 200 envelope BEFORE the session
// create — no born-doomed session is minted, no charter is dispatched,
// and the refusal fires ahead of the A8 registry probe (config-time
// first). The gate's two inputs are the same surfaces statusz and
// healthz already read: the writer's ModelSourceReporter state and the
// model-resolution warning marker.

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

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	opencode "github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// dispatchSpecThroughGate posts a raw agent spec through the handler
// with an explicit model gate (the Forward variant — the production
// wiring carries the gate; the bare workflowExecuteHandler is the
// inert/legacy shape).
func dispatchSpecThroughGate(t *testing.T, gate func() string, nodeID, spec string) *httptest.ResponseRecorder {
	t.Helper()
	body := fmt.Sprintf(`{"nodeId":%q,"nodeType":"agent","spec":%s,"input":{},"workflowId":"wf-gate","runId":"run-gate"}`,
		nodeID, spec)
	req := authedReq(http.MethodPost, "/v1/workflow/node/execute", testAuthPassword, strings.NewReader(body))
	w := httptest.NewRecorder()
	workflowExecuteHandlerForward(nil, gate, testAuthPassword)(w, req)
	return w
}

// TestAgentNode_ModelPreflight_RefusesUnroutedModelLeg — the core
// refusal: a pod whose model leg does not route refuses the dispatch
// model_unresolved before ANY session exists and before the A8
// registry probe runs (config-time first).
func TestAgentNode_ModelPreflight_RefusesUnroutedModelLeg(t *testing.T) {
	h := newDedupeHarness(t)
	pointAgentAddrAt(t, h.srv.URL)

	refused := 0
	gate := func() string {
		refused++
		return `model source "opencode-relay/big-pickle" does not resolve against the rendered provider set`
	}
	w := dispatchSpecThroughGate(t, gate, "board-worker",
		`{"agent":"build","prompt":"work the charter","session":"new"}`)
	require.Equal(t, http.StatusOK, w.Code, "the refusal rides the 200 envelope so the engine sees ErrorCode")

	out := decodeA8Envelope(t, w)
	require.Equal(t, agentd.ErrorCodeModelUnresolved, out.ErrorCode)
	require.Contains(t, out.Detail, "opencode-relay/big-pickle",
		"the refusal detail names the unresolvable id")
	require.Empty(t, out.SessionID, "the gate fires before the session create — no session exists")
	require.Equal(t, 0, h.created(), "no session may be created for a refused dispatch")
	require.Empty(t, h.messages, "no charter message may be dispatched for a refused dispatch")
	require.Equal(t, 1, refused, "the gate answers exactly once per dispatch")
	require.Equal(t, 0, h.agentListProbe,
		"the model gate fires FIRST — the A8 registry probe is never consulted on a refused leg")
}

// TestAgentNode_ModelPreflight_RoutedLegDispatches — the positive arm:
// an empty gate verdict (the leg routes) dispatches normally.
func TestAgentNode_ModelPreflight_RoutedLegDispatches(t *testing.T) {
	h := newDedupeHarness(t)
	pointAgentAddrAt(t, h.srv.URL)

	gate := func() string { return "" }
	w := dispatchSpecThroughGate(t, gate, "board-worker",
		`{"agent":"build","prompt":"work the charter","session":"new"}`)
	require.Equal(t, http.StatusOK, w.Code)
	out := decodeA8Envelope(t, w)
	require.Empty(t, out.ErrorCode, "a routed model leg never refuses: %s", out.Detail)
	require.NotEmpty(t, out.SessionID)
}

// TestAgentNode_ModelPreflight_InertWithoutGate — the nil contract:
// unwired gates (legacy callers, the bare handler) never refuse — the
// dispatch proceeds exactly as pre-gate.
func TestAgentNode_ModelPreflight_InertWithoutGate(t *testing.T) {
	h := newDedupeHarness(t)
	pointAgentAddrAt(t, h.srv.URL)

	w := dispatchSpec(t, "board-worker", "wf-gate", "run-gate-inert",
		`{"agent":"build","prompt":"work the charter","session":"new"}`)
	require.Equal(t, http.StatusOK, w.Code)
	out := decodeA8Envelope(t, w)
	require.Empty(t, out.ErrorCode)
	require.NotEmpty(t, out.SessionID)
}

// TestModelPreflightGate_Inputs — the gate's derivation, unit-pinned:
//
//   - (a) the writer's model-source report names an unresolvable id →
//     the report's reason rides verbatim;
//   - (b) the model-resolution marker records a failed selection → the
//     detail names it (the opencode boot resolver writes this marker
//     when the workspace default cannot resolve — the incident's
//     opencode-boot shape);
//   - no signal → "" (the empty-source-no-marker shape passes — the
//     harness default with no outstanding configured selection).
func TestModelPreflightGate_Inputs(t *testing.T) {
	t.Run("writer reports an unresolvable model source", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "agent-config.json")
		// A poisoned on-disk config (the pre-fix drift population): the
		// model no rendered provider serves.
		require.NoError(t, os.WriteFile(path, []byte(`{
			"$schema": "https://opencode.ai/config.json",
			"provider": {"acme": {"npm": "@ai-sdk/openai-compatible", "options": {"baseURL": "https://api.acme.test/v1"},
				"models": {"acme-large": {"name": "Acme Large"}}}},
			"model": "acme/rotated-away"
		}`), 0o640))
		w := opencode.NewConfigWriter(path)
		deps := serverDeps{agentConfigWriter: w}

		detail := modelPreflightGate(deps)()
		require.NotEmpty(t, detail)
		require.Contains(t, detail, "acme/rotated-away")
	})

	t.Run("model-resolution marker names the failed selection", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "agent-config.json")
		t.Setenv("LLMSAFESPACES_AGENT_CONFIG_PATH", cfgPath)
		t.Setenv(agentd.EnvAgentdHarness, "opencode")
		require.NoError(t, os.WriteFile(
			filepath.Join(dir, filepath.Base(agentd.ModelResolutionWarningPath)),
			[]byte(`{"defaultModel":"opencode-relay/big-pickle"}`), 0o640))

		detail := modelPreflightGate(serverDeps{})()
		require.NotEmpty(t, detail)
		require.Contains(t, detail, "opencode-relay/big-pickle")
	})

	t.Run("no signal passes", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("LLMSAFESPACES_AGENT_CONFIG_PATH", filepath.Join(dir, "agent-config.json"))
		t.Setenv(agentd.EnvAgentdHarness, "opencode")

		require.Empty(t, modelPreflightGate(serverDeps{})())
	})

	t.Run("unknown harness consults no marker (fail-closed parity)", func(t *testing.T) {
		t.Setenv(agentd.EnvAgentdHarness, "definitely-not-a-harness")
		require.Empty(t, modelPreflightGate(serverDeps{})())
	})
}

// TestModelPreflightGate_PiAgentDirMarker — the pi arm derives the
// marker from the pi agent dir (LLMSAFESPACES_PI_AGENT_DIR), the same
// coordinate the pi writer and healthz agree on.
func TestModelPreflightGate_PiAgentDirMarker(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("LLMSAFESPACES_PI_AGENT_DIR", dir)
	t.Setenv(agentd.EnvAgentdHarness, "pi")
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, filepath.Base(agentd.ModelResolutionWarningPath)),
		[]byte(`{"defaultModel":"acme/rotated-away"}`), 0o640))

	detail := modelPreflightGate(serverDeps{})()
	require.NotEmpty(t, detail)
	require.Contains(t, detail, "acme/rotated-away")
}

// compile-time: the gate builder consumes the deps shape this package
// wires (the same writer statusz's models leg reads).
var _ = agent.ModelSourceReporter(nil)

// TestModelPreflightGate_PostBootStampSequence — the review-round-0
// two-lifetime sequence, end to end at the gate: the materialize chain
// refuses the workspace-model claim (the pi writer's typed render
// error) and records the marker; the agentd boot stamp (a NEW pi writer
// lifetime over the same agent dir, empty Apply) runs after — its
// render must not erase the marker — and the gate must STILL refuse
// dispatches on the marker leg. Pre-guard, the boot stamp un-wrote the
// marker and the gate passed: healthz read healthy and the board minted
// model-blind workers (the incident shape, fresh-pod arm).
func TestModelPreflightGate_PostBootStampSequence(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("LLMSAFESPACES_PI_AGENT_DIR", dir)
	t.Setenv(agentd.EnvAgentdHarness, "pi")
	markerPath := filepath.Join(dir, filepath.Base(agentd.ModelResolutionWarningPath))

	// Lifetime 1 — the materialize chain: the claim is refused (typed)
	// and the boot chain records the failed selection.
	w1 := pi.NewConfigWriter(dir)
	_, err := w1.Apply(agent.AgentConfigInput{Model: modelSelectionPtr("ghost-provider/ghost-model")})
	require.Error(t, err, "the claim fails loud at the writer")
	require.NoError(t, os.WriteFile(markerPath,
		[]byte(`{"defaultModel":"ghost-provider/ghost-model"}`), 0o640))

	// The boot chain's own gate (mid-materialize) refuses on the marker.
	require.Contains(t, modelPreflightGate(serverDeps{})(), "ghost-provider/ghost-model")

	// Lifetime 2 — the boot stamp: fresh writer, empty Apply.
	w2 := pi.NewConfigWriter(dir)
	_, err = w2.Apply(agent.AgentConfigInput{})
	require.NoError(t, err, "the stamp renders (no wedge — the batch-atomicity carve-out shape)")

	// The marker SURVIVED the stamp; the gate still refuses.
	data, readErr := os.ReadFile(markerPath)
	require.NoError(t, readErr, "the boot stamp must not erase the failed-claim marker")
	require.Contains(t, string(data), "ghost-provider/ghost-model")
	gate := modelPreflightGate(serverDeps{agentConfigWriter: w2})
	detail := gate()
	require.NotEmpty(t, detail, "the gate refuses after the boot stamp — the marker leg carries the signal")
	require.Contains(t, detail, "ghost-provider/ghost-model")

	// And the DISPATCH refuses: the handler-level shape (the 200
	// envelope's model_unresolved, no session minted) — the board
	// spawner's branch point.
	h := newDedupeHarness(t)
	pointAgentAddrAt(t, h.srv.URL)
	w := dispatchSpecThroughGate(t, gate, "board-worker",
		`{"prompt":"work the charter","session":"new"}`)
	require.Equal(t, http.StatusOK, w.Code)
	var env struct {
		ErrorCode string `json:"errorCode"`
		Detail    string `json:"detail"`
		SessionID string `json:"sessionId"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &env))
	require.Equal(t, agentd.ErrorCodeModelUnresolved, env.ErrorCode)
	require.Contains(t, env.Detail, "ghost-provider/ghost-model")
	require.Empty(t, env.SessionID, "no born-doomed session — the gate fires before the create")
	require.Equal(t, 0, h.created(), "no session may be created for a refused dispatch")
}

func modelSelectionPtr(s string) *agent.ModelSelection {
	sel := agent.ModelSelection(s)
	return &sel
}
