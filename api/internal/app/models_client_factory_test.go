// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// models_client_factory_test.go — the #2164 scope 2 selection-point
// pins, layered so every pin RUNS everywhere (no fixed-port binding —
// the harness port is controllable only inside the agent packages,
// whose own suites pin the wire shapes; the handlers' models tests
// bind the real port in CI):
//
//   - DISPATCH (recording arms): a pi-routed workspace's calls go to
//     the pi arm and ONLY the pi arm (the pre-#2164 wiring sent them
//     to the opencode arm — GET /provider against the pi bridge, the
//     production 404); an opencode workspace (and the unbound "" /
//     missing-row / nil-lookup legs) goes to the opencode arm — the
//     parity contract; a lookup error or an unknown harness probes
//     NOTHING (the #2168 fail-closed lesson) and surfaces the typed
//     agent.HarnessUnresolvedError.
//
//   - REAL ARMS (the production factory, resolver-visible): the
//     factory wires the SAME password + pod resolvers into BOTH arms
//     (a resolver failure or a no-pod verdict surfaces through either
//     arm's ListModels — the arms are the pre-#2164 opencode
//     WorkspaceClient and the pi ModelsClient, structurally pinned),
//     and the real pi arm's PatchConfig verdict (the spawn-bounded
//     sentinel — no network needed) rides the routing intact.
//
// The picker-load contract (the pi arm's interchange bytes → the
// production parser → the ModelsHandler payload) is pinned at the
// handler layer in api/internal/handlers/models_pi_interchange_test.go
// and at the emission layer in pkg/agent/pi/modelsclient_test.go.

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	agentoc "github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	agentpi "github.com/lenaxia/llmsafespaces/pkg/agent/pi"
)

// --- recording arms --------------------------------------------------------

// recordingArm records every call and answers canned results.
type recordingArm struct {
	name       string
	listCalls  []string
	patchCalls []string
	listBody   *agent.ModelCatalog
	listErr    error
	patchErr   error
}

func (a *recordingArm) ListModels(_ context.Context, userID, workspaceID string) (*agent.ModelCatalog, error) {
	a.listCalls = append(a.listCalls, userID+"/"+workspaceID)
	return a.listBody, a.listErr
}

func (a *recordingArm) PatchConfig(_ context.Context, userID, workspaceID string, config map[string]any) error {
	a.patchCalls = append(a.patchCalls, userID+"/"+workspaceID+"/"+config["model"].(string))
	return a.patchErr
}

func newRecordingRig(lookup agent.HarnessLookup) (*harnessModelsClient, *recordingArm, *recordingArm) {
	oc := &recordingArm{name: "oc", listBody: &agent.ModelCatalog{
		Connected: []string{"opencode"},
		Providers: []agent.ModelProviderEntry{{ID: "opencode", Models: map[string]agent.ModelEntry{"glm-free": {ID: "glm-free"}}}},
	}}
	pi := &recordingArm{name: "pi", listBody: &agent.ModelCatalog{
		Connected: []string{"anthropic"},
		Providers: []agent.ModelProviderEntry{{ID: "anthropic", Models: map[string]agent.ModelEntry{"claude-4.6-sonnet": {ID: "claude-4.6-sonnet"}}}},
	}}
	return &harnessModelsClient{lookup: lookup, oc: oc, pi: pi}, oc, pi
}

// tableLookup answers from a map (missing key: "" — the unbound leg).
func tableLookup(table map[string]agent.AgentType) agent.HarnessLookup {
	return func(_ context.Context, ws string) (agent.AgentType, error) {
		if ws == "ws-lookup-err" {
			return "", errors.New("apiserver down")
		}
		if ws == "ws-unknown" {
			return agent.AgentType("claude-code"), nil
		}
		return table[ws], nil
	}
}

// --- dispatch pins ---------------------------------------------------------

func TestHarnessModelsClient_PiWorkspaceDispatchesPiArmOnly(t *testing.T) {
	// THE dispatch pin: a pi-routed workspace's catalog + push calls
	// go to the pi arm and ONLY the pi arm. Pre-#2164 the wiring
	// dispatched them to the opencode arm — the production failure
	// ("failed to load models", dead PUT push leg).
	lookup := tableLookup(map[string]agent.AgentType{"ws-pi": agent.AgentTypePi})
	client, oc, pi := newRecordingRig(lookup)

	body, err := client.ListModels(context.Background(), "user-1", "ws-pi")
	require.NoError(t, err)
	assert.Equal(t, []string{"user-1/ws-pi"}, pi.listCalls)
	assert.Empty(t, oc.listCalls, "no opencode-arm call may leave the routing for a pi workspace")
	require.NotNil(t, body)
	assert.Equal(t, []string{"anthropic"}, body.Connected, "the typed catalog crosses the seam")

	err = client.PatchConfig(context.Background(), "user-1", "ws-pi", map[string]any{"model": "anthropic/claude-4.6-sonnet"})
	require.NoError(t, err)
	assert.Equal(t, []string{"user-1/ws-pi/anthropic/claude-4.6-sonnet"}, pi.patchCalls)
	assert.Empty(t, oc.patchCalls)
}

func TestHarnessModelsClient_OpencodeWorkspaceDispatchesOcArmOnly(t *testing.T) {
	// The parity contract: bound-opencode workspaces keep the
	// pre-#2164 leg — every call routes to the opencode arm.
	lookup := tableLookup(map[string]agent.AgentType{"ws-oc": agent.AgentTypeOpenCode})
	client, oc, pi := newRecordingRig(lookup)

	_, err := client.ListModels(context.Background(), "user-1", "ws-oc")
	require.NoError(t, err)
	assert.Equal(t, []string{"user-1/ws-oc"}, oc.listCalls)
	assert.Empty(t, pi.listCalls)

	require.NoError(t, client.PatchConfig(context.Background(), "user-1", "ws-oc", map[string]any{"model": "openai/gpt-5.5"}))
	assert.Equal(t, []string{"user-1/ws-oc/openai/gpt-5.5"}, oc.patchCalls)
	assert.Empty(t, pi.patchCalls)
}

func TestHarnessModelsClient_UnboundAndMissingDispatchDefault(t *testing.T) {
	// The router's rules at this seam: "" (born-unbound, bind
	// pending) and a missing table row both dispatch the default
	// harness — the opencode arm — never an error, never the pi arm.
	lookup := tableLookup(map[string]agent.AgentType{"ws-unbound": ""})
	client, oc, pi := newRecordingRig(lookup)

	for _, ws := range []string{"ws-unbound", "ws-missing"} {
		_, err := client.ListModels(context.Background(), "user-1", ws)
		require.NoError(t, err, "workspace %s", ws)
	}
	require.Len(t, oc.listCalls, 2, "both legs served by the opencode arm")
	assert.Empty(t, pi.listCalls)
}

func TestHarnessModelsClient_NilLookupRoutesDefault(t *testing.T) {
	// Pre-S5 parity: no lookup wiring → everything routes to the
	// default (opencode) arm.
	client, oc, pi := newRecordingRig(nil)

	_, err := client.ListModels(context.Background(), "user-1", "ws-any")
	require.NoError(t, err)
	require.Len(t, oc.listCalls, 1)
	assert.Empty(t, pi.listCalls)
}

func TestHarnessModelsClient_LookupErrorFailsClosed(t *testing.T) {
	// The #2168 lesson at this seam: a harness-lookup error surfaces
	// the typed verdict and probes NOTHING (fail-open-to-default was
	// the 34s wrong-harness burn's cause).
	lookup := tableLookup(map[string]agent.AgentType{})
	client, oc, pi := newRecordingRig(lookup)

	_, err := client.ListModels(context.Background(), "user-1", "ws-lookup-err")
	require.Error(t, err)
	var unresolved *agent.HarnessUnresolvedError
	require.ErrorAs(t, err, &unresolved)
	assert.Equal(t, "ws-lookup-err", unresolved.WorkspaceID)
	assert.Empty(t, oc.listCalls, "no probe on a failed lookup")
	assert.Empty(t, pi.listCalls, "no probe on a failed lookup")

	err = client.PatchConfig(context.Background(), "user-1", "ws-lookup-err", map[string]any{"model": "openai/gpt-5.5"})
	require.ErrorAs(t, err, &unresolved)
	assert.Empty(t, oc.patchCalls)
	assert.Empty(t, pi.patchCalls)
}

func TestHarnessModelsClient_UnknownHarnessFailsClosed(t *testing.T) {
	lookup := tableLookup(map[string]agent.AgentType{})
	client, oc, pi := newRecordingRig(lookup)

	_, err := client.ListModels(context.Background(), "user-1", "ws-unknown")
	require.Error(t, err)
	var unresolved *agent.HarnessUnresolvedError
	require.ErrorAs(t, err, &unresolved)
	require.ErrorContains(t, err, "claude-code")
	assert.Empty(t, oc.listCalls, "an unknown harness probes nothing — a wiring gap, not a default probe")
	assert.Empty(t, pi.listCalls)
}

// --- real-arm pins (the production factory) ---------------------------------

// failingPW is a password resolver whose failure identifies which arm
// received it: the error text surfaces through whichever arm the
// factory wired it into.
func failingPW(errText string) func(context.Context, string) (string, error) {
	return func(context.Context, string) (string, error) {
		return "", errors.New(errText)
	}
}

// staticSeamPodResolver answers one IP for every workspace (or "" for
// the no-pod verdict).
type staticSeamPodResolver struct{ ip string }

func (r staticSeamPodResolver) GetWorkspacePodIP(context.Context, string, string) (string, error) {
	return r.ip, nil
}

func TestNewHarnessModelsClient_ConstructsBothArmsWithSharedResolvers(t *testing.T) {
	// The structural pin: the factory's opencode arm IS the
	// agentoc.WorkspaceClient the pre-#2164 call site built (the
	// parity contract), the pi arm is the agentpi.ModelsClient — and
	// BOTH resolve through the SAME password + pod resolvers the call
	// site held (a resolver failure surfaces through either arm).
	client := newHarnessModelsClient(
		tableLookup(map[string]agent.AgentType{"ws-pi": agent.AgentTypePi, "ws-oc": agent.AgentTypeOpenCode}),
		failingPW("pw-refused-seam"),
		staticSeamPodResolver{ip: "10.1.2.3"},
		nil,
	)

	routing, ok := client.(*harnessModelsClient)
	require.True(t, ok, "the factory returns the routing client")
	_, ok = routing.oc.(*agentoc.WorkspaceClient)
	require.True(t, ok, "the opencode arm is the pre-#2164 WorkspaceClient")
	_, ok = routing.pi.(*agentpi.ModelsClient)
	require.True(t, ok, "the pi arm is the pi ModelsClient")

	// The shared-resolver proof: the password failure surfaces through
	// BOTH arms' ListModels (each arm resolves pod + password fresh —
	// the failure names the resolver, not the arm).
	_, err := routing.ListModels(context.Background(), "u", "ws-oc")
	require.ErrorContains(t, err, "pw-refused-seam", "the opencode arm resolves through the factory's password resolver")
	_, err = routing.ListModels(context.Background(), "u", "ws-pi")
	require.ErrorContains(t, err, "pw-refused-seam", "the pi arm resolves through the factory's password resolver")
}

func TestNewHarnessModelsClient_NoRunningPodVerdictBothArms(t *testing.T) {
	// The handler maps agent.ErrNoRunningPod to a 404 "workspace pod
	// not running" — the routing must surface the arms' canonical
	// verdict unwrapped, on both harness legs.
	client := newHarnessModelsClient(
		tableLookup(map[string]agent.AgentType{"ws-pi": agent.AgentTypePi, "ws-oc": agent.AgentTypeOpenCode}),
		func(context.Context, string) (string, error) { return "pw", nil },
		staticSeamPodResolver{ip: ""}, // every workspace: no pod
		nil,
	)

	_, err := client.ListModels(context.Background(), "u", "ws-oc")
	require.ErrorIs(t, err, agent.ErrNoRunningPod)
	_, err = client.ListModels(context.Background(), "u", "ws-pi")
	require.ErrorIs(t, err, agent.ErrNoRunningPod)
}

func TestNewHarnessModelsClient_PiPatchVerdictRidesRouting(t *testing.T) {
	// The REAL pi arm's PatchConfig verdict (no network: the verdict
	// is decided client-side) rides the routing intact — the handler
	// maps it to applied=false, the frontend's benign branch.
	client := newHarnessModelsClient(
		tableLookup(map[string]agent.AgentType{"ws-pi": agent.AgentTypePi, "ws-oc": agent.AgentTypeOpenCode}),
		failingPW("unreachable — irrelevant to the verdict"),
		staticSeamPodResolver{ip: "10.1.2.3"},
		nil,
	)

	err := client.PatchConfig(context.Background(), "u", "ws-pi", map[string]any{"model": "anthropic/claude-4.6-sonnet"})
	require.ErrorIs(t, err, agentpi.ErrModelPushSpawnBounded)
	require.ErrorContains(t, err, "anthropic/claude-4.6-sonnet")

	// The opencode push leg is NOT short-circuited by the verdict: it
	// resolves and surfaces its own (here: password) error — the two
	// arms keep their distinct push semantics.
	err = client.PatchConfig(context.Background(), "u", "ws-oc", map[string]any{"model": "openai/gpt-5.5"})
	require.ErrorContains(t, err, "unreachable")
	require.NotErrorIs(t, err, agentpi.ErrModelPushSpawnBounded)
}
