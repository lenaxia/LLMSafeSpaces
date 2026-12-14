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
	"context"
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
func dispatchSpecThroughGate(t *testing.T, gate func(ctx context.Context) (string, string), nodeID, spec string) *httptest.ResponseRecorder {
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
	gate := func(ctx context.Context) (string, string) {
		refused++
		return agentd.ErrorCodeModelUnresolved,
			`model source "opencode-relay/big-pickle" does not resolve against the rendered provider set`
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

	gate := func(ctx context.Context) (string, string) { return "", "" }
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

		code, detail := modelPreflightGate(deps)(context.Background())
		require.Equal(t, agentd.ErrorCodeModelUnresolved, code)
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

		code, detail := modelPreflightGate(serverDeps{})(context.Background())
		require.Equal(t, agentd.ErrorCodeModelUnresolved, code)
		require.Contains(t, detail, "opencode-relay/big-pickle")
	})

	t.Run("no signal passes", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("LLMSAFESPACES_AGENT_CONFIG_PATH", filepath.Join(dir, "agent-config.json"))
		t.Setenv(agentd.EnvAgentdHarness, "opencode")

		code, _ := modelPreflightGate(serverDeps{})(context.Background())
		require.Empty(t, code)
	})

	t.Run("unknown harness consults no marker (fail-closed parity)", func(t *testing.T) {
		t.Setenv(agentd.EnvAgentdHarness, "definitely-not-a-harness")
		code, _ := modelPreflightGate(serverDeps{})(context.Background())
		require.Empty(t, code)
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

	code, detail := modelPreflightGate(serverDeps{})(context.Background())
	require.Equal(t, agentd.ErrorCodeModelUnresolved, code)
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
	{
		code, detail := modelPreflightGate(serverDeps{})(context.Background())
		require.Equal(t, agentd.ErrorCodeModelUnresolved, code)
		require.Contains(t, detail, "ghost-provider/ghost-model")
	}

	// Lifetime 2 — the boot stamp: fresh writer, empty Apply.
	w2 := pi.NewConfigWriter(dir)
	_, err = w2.Apply(agent.AgentConfigInput{})
	require.NoError(t, err, "the stamp renders (no wedge — the batch-atomicity carve-out shape)")

	// The marker SURVIVED the stamp; the gate still refuses.
	data, readErr := os.ReadFile(markerPath)
	require.NoError(t, readErr, "the boot stamp must not erase the failed-claim marker")
	require.Contains(t, string(data), "ghost-provider/ghost-model")
	gate := modelPreflightGate(serverDeps{agentConfigWriter: w2})
	code, detail := gate(context.Background())
	require.Equal(t, agentd.ErrorCodeModelUnresolved, code)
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

// catalogStub is the harness image's live catalog probe target: the V1
// GET /provider shape (connected providers + their models) — what the
// seam's AvailableModels parses. probeCount exposes the cache's
// cadence.
type catalogStub struct {
	srv        *httptest.Server
	probeCount int
	fail       bool
	catalog    string
}

func newCatalogStub(t *testing.T, catalogJSON string) *catalogStub {
	t.Helper()
	st := &catalogStub{catalog: catalogJSON}
	mux := http.NewServeMux()
	mux.HandleFunc("/provider", func(w http.ResponseWriter, r *http.Request) {
		st.probeCount++
		if st.fail {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(st.catalog))
	})
	st.srv = httptest.NewServer(mux)
	t.Cleanup(st.srv.Close)
	return st
}

// routedWriter builds an opencode writer whose model leg ROUTES — the
// provider is staged (existence stands) and the selection resolves
// against the rendered provider set.
func routedWriter(t *testing.T) *opencode.ConfigWriter {
	t.Helper()
	w := opencode.NewConfigWriter(filepath.Join(t.TempDir(), "agent-config.json"))
	_, err := w.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{Providers: []agent.ProviderEntry{
			{ID: "acme", APIKey: "sk-acme"},
		}},
		Model: modelSelectionPtr("acme/acme-large"),
	})
	require.NoError(t, err)
	require.True(t, w.ModelSourceRouted().Routed)
	return w
}

// gateEnv pins the harness-keyed inputs (opencode + a marker-free warn
// path) and returns the wired gate for the given writer + password.
func gateEnv(t *testing.T, writer agent.AgentConfigWriter, password string) func(context.Context) (string, string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("LLMSAFESPACES_AGENT_CONFIG_PATH", filepath.Join(dir, "agent-config.json"))
	t.Setenv(agentd.EnvAgentdHarness, "opencode")
	invalidateModelCatalogCache()
	return modelPreflightGate(serverDeps{agentConfigWriter: writer, password: password})
}

// TestModelPreflightGate_ImageCatalogDroppedModel — THE REFINEMENT'S
// CORE SCENARIO: the model source RESOLVES against the rendered
// provider config (the last successful render), but the HARNESS IMAGE's
// live catalog does not serve the resolved id — an image bump that
// dropped the model. Validating against the render alone would
// false-green the spawn onto a model-blind session; the gate refuses
// with model_not_in_image_catalog and the disagreement is named (which
// side serves what — provider survives vs provider dropped).
func TestModelPreflightGate_ImageCatalogDroppedModel(t *testing.T) {
	t.Run("provider survives, model dropped from its list", func(t *testing.T) {
		st := newCatalogStub(t, `{"connected":["acme"],"all":[{"id":"acme","models":{"other-model":{"id":"other-model","name":"Other"}}}]}`)
		pointAgentAddrAt(t, st.srv.URL)
		gate := gateEnv(t, routedWriter(t), "pw-image-drop")

		code, detail := gate(context.Background())
		require.Equal(t, agentd.ErrorCodeModelNotInImageCatalog, code)
		require.Contains(t, detail, "acme/acme-large")
		require.Contains(t, detail, "resolves against the rendered provider config")
		require.Contains(t, detail, "NOT served by the harness image's live catalog")
		require.Contains(t, detail, `provider "acme" is served but does not list the model`,
			"the disagreement names which side serves what")
	})

	t.Run("provider dropped entirely — the image-bump signature", func(t *testing.T) {
		st := newCatalogStub(t, `{"connected":["zen"],"all":[{"id":"zen","models":{"zen-free":{"id":"zen-free","name":"Zen Free"}}}]}`)
		pointAgentAddrAt(t, st.srv.URL)
		gate := gateEnv(t, routedWriter(t), "pw-image-bump")

		code, detail := gate(context.Background())
		require.Equal(t, agentd.ErrorCodeModelNotInImageCatalog, code)
		require.Contains(t, detail, `provider "acme" is not in the image catalog either`,
			"an image bump that drops the provider is named as such")
		require.Contains(t, detail, "the last render is stale")
	})
}

// TestModelPreflightGate_ImageCatalogAgrees — the pass arm: the render
// and the image agree → no refusal, and the DISPATCH proceeds (no
// session lost to a false green in either direction).
func TestModelPreflightGate_ImageCatalogAgrees(t *testing.T) {
	st := newCatalogStub(t, `{"connected":["acme"],"all":[{"id":"acme","models":{"acme-large":{"id":"acme-large","name":"Acme Large"}}}]}`)
	pointAgentAddrAt(t, st.srv.URL)
	writer := routedWriter(t)
	gate := gateEnv(t, writer, "pw-agrees")

	code, detail := gate(context.Background())
	require.Empty(t, code, "the render and the image agree — the spawn may proceed: %s", detail)

	h := newDedupeHarness(t)
	pointAgentAddrAt(t, h.srv.URL)
	w := dispatchSpecThroughGate(t, gate, "board-worker",
		`{"agent":"build","prompt":"work the charter","session":"new"}`)
	require.Equal(t, http.StatusOK, w.Code)
	out := decodeA8Envelope(t, w)
	require.Empty(t, out.ErrorCode, "%s", out.Detail)
	require.NotEmpty(t, out.SessionID)
}

// TestModelPreflightGate_ImageDisagreementSurfacedOnStaleRender — the
// mirrored disagreement: the writer's model leg does NOT route (the
// config-time refusal stands) but the image catalog DOES serve the id —
// the rendered config is STALE, and the refusal names it (the
// operator's remedy is a re-materialize/resync, not a model change).
func TestModelPreflightGate_ImageDisagreementSurfacedOnStaleRender(t *testing.T) {
	st := newCatalogStub(t, `{"connected":["acme"],"all":[{"id":"acme","models":{"acme-large":{"id":"acme-large","name":"Acme Large"}}}]}`)
	pointAgentAddrAt(t, st.srv.URL)

	dir := t.TempDir()
	path := filepath.Join(dir, "agent-config.json")
	// A poisoned on-disk config: the model no rendered provider serves.
	require.NoError(t, os.WriteFile(path, []byte(`{
		"$schema": "https://opencode.ai/config.json",
		"provider": {"ghost": {"options": {"apiKey": "sk-x"}}},
		"model": "acme/acme-large"
	}`), 0o640))
	t.Setenv("LLMSAFESPACES_AGENT_CONFIG_PATH", path)
	t.Setenv(agentd.EnvAgentdHarness, "opencode")
	invalidateModelCatalogCache()

	code, detail := modelPreflightGate(serverDeps{agentConfigWriter: opencode.NewConfigWriter(path), password: "pw-stale"})(context.Background())
	require.Equal(t, agentd.ErrorCodeModelUnresolved, code,
		"the config refusal stands — the pod's config does not route the model")
	require.Contains(t, detail, "DISAGREEMENT: the harness image's catalog DOES serve this id")
	require.Contains(t, detail, "the rendered config is stale")
}

// TestModelPreflightGate_CatalogProbeFailureFailsLoud — the A8
// agent_list_failed twin: an unvalidatable dispatch is not a
// validatable-in-practice one. The writer's model leg routes, the image
// catalog probe fails → the node fails loudly (model_catalog_failed),
// never a pass-through unvalidated.
func TestModelPreflightGate_CatalogProbeFailureFailsLoud(t *testing.T) {
	st := newCatalogStub(t, `{}`)
	st.fail = true
	pointAgentAddrAt(t, st.srv.URL)
	gate := gateEnv(t, routedWriter(t), "pw-probe-fail")

	code, detail := gate(context.Background())
	require.Equal(t, "model_catalog_failed", code)
	require.Contains(t, detail, "could not be probed")
}

// TestModelPreflightGate_CatalogProbeCachedAndInvalidated — the probe
// cadence: TTL-cached (one probe per password per window — spawn
// latency stays ~100ms-class) and invalidated when the writer Apply
// sites say the catalog changed (credential resync / relay injection),
// so a resync that drops a provider is visible to the very next spawn.
func TestModelPreflightGate_CatalogProbeCachedAndInvalidated(t *testing.T) {
	st := newCatalogStub(t, `{"connected":["acme"],"all":[{"id":"acme","models":{"acme-large":{"id":"acme-large","name":"Acme Large"}}}]}`)
	pointAgentAddrAt(t, st.srv.URL)
	gate := gateEnv(t, routedWriter(t), "pw-cache")

	_, _ = gate(context.Background())
	require.Equal(t, 1, st.probeCount)
	_, _ = gate(context.Background())
	require.Equal(t, 1, st.probeCount, "the TTL cache serves the second dispatch")

	invalidateModelCatalogCache()
	_, _ = gate(context.Background())
	require.Equal(t, 2, st.probeCount, "the resync/relay invalidation re-probes immediately")
}
