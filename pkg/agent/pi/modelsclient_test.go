// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

// modelsclient_test.go — the pi arm of the ModelClient seam (#2164
// scope 2). Pins: the catalog round-trip over the bridge's control RPC
// (basic auth, the get_available_models command, the interchange
// shape — provider grouping, cost carry-through, the #1307 vision
// tri-state, unroutable entries skipped), the no-running-pod verdict,
// the userID threading to the pod resolver (the ownership parity with
// the opencode WorkspaceClient — resolve must not silently drop it),
// the bridge error surface, and the spawn-bounded PatchConfig verdict.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// recordingPodResolver records the userID each resolve received.
type recordingPodResolver struct {
	ip      string
	gotUser []string
}

func (r *recordingPodResolver) GetWorkspacePodIP(_ context.Context, userID, _ string) (string, error) {
	r.gotUser = append(r.gotUser, userID)
	return r.ip, nil
}

// modelsBridgeHandler serves the bridge's control RPC surface,
// capturing every request for assertions. reply is the raw JSON
// envelope written back.
type modelsBridgeHandler struct {
	requests chan recordedBridgeRequest
	reply    string
}

type recordedBridgeRequest struct {
	method string
	path   string
	user   string
	pass   string
	body   map[string]any
}

func newModelsBridgeHandler(reply string) *modelsBridgeHandler {
	return &modelsBridgeHandler{
		requests: make(chan recordedBridgeRequest, 8),
		reply:    reply,
	}
}

func (h *modelsBridgeHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	var cmd map[string]any
	_ = json.Unmarshal(body, &cmd)
	user, pass, _ := r.BasicAuth()
	h.requests <- recordedBridgeRequest{
		method: r.Method,
		path:   r.URL.Path,
		user:   user,
		pass:   pass,
		body:   cmd,
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(h.reply))
}

// modelsClientTestRig wires a ModelsClient at a fake bridge with a
// userID-recording pod resolver.
func modelsClientTestRig(t *testing.T, reply string) (*ModelsClient, *recordingPodResolver, *modelsBridgeHandler) {
	t.Helper()
	h := newModelsBridgeHandler(reply)
	tr, _ := bridgeServer(t, h)
	res := &recordingPodResolver{ip: "127.0.0.1"}
	tr.ip = res
	return &ModelsClient{transport: tr, logger: nil}, res, h
}

// fixtureModelsReply is a get_available_models envelope with the
// shapes the interchange conversion must discriminate: two providers
// (one vision-capable with a cost block, one text-only without cost),
// and an unroutable provider-less entry.
const fixtureModelsReply = `{"id":"r1","type":"response","command":"get_available_models","success":true,"data":{"models":[
  {"id":"claude-4.6-sonnet","name":"Claude 4.6 Sonnet","api":"anthropic","provider":"anthropic","reasoning":true,"input":["text","image"],"cost":{"input":3,"output":15,"cacheRead":0.3,"cacheWrite":3.75},"contextWindow":200000,"maxTokens":64000},
  {"id":"claude-haiku-4.1","name":"Claude Haiku 4.1","api":"anthropic","provider":"anthropic","reasoning":false,"input":["text"],"cost":{"input":0.8,"output":4,"cacheRead":0.08,"cacheWrite":1},"contextWindow":200000,"maxTokens":64000},
  {"id":"fixture-model","name":"fixture-model","api":"openai-completions","provider":"fixture","baseUrl":"http://127.0.0.1:18085/v1","reasoning":false,"input":["text"],"cost":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0},"contextWindow":200000,"maxTokens":4096},
  {"id":"no-provider-entry","name":"Unroutable","reasoning":false}
]}}`

func TestModelsClient_ListModels_InterchangeShape(t *testing.T) {
	mc, _, h := modelsClientTestRig(t, fixtureModelsReply)

	catalog, err := mc.ListModels(context.Background(), "user-1", "ws-1")
	require.NoError(t, err)

	// The bridge request: POST /v1/pi/control/rpc, basic auth, the
	// get_available_models command.
	req := <-h.requests
	assert.Equal(t, http.MethodPost, req.method)
	assert.Equal(t, "/v1/pi/control/rpc", req.path)
	assert.Equal(t, agentd.AuthUsername, req.user)
	assert.Equal(t, "test-bridge-password", req.pass)
	assert.Equal(t, map[string]any{"type": "get_available_models"}, req.body)

	// The typed interchange (#2222 gap 2): the catalog arrives as
	// agent.ModelCatalog — pi's wire knowledge never crosses the seam,
	// and no sibling-arm JSON is forged.
	require.NotNil(t, catalog)

	// Provider grouping + connected: both routable providers, in
	// first-seen order; the provider-less entry is skipped.
	assert.Equal(t, []string{"anthropic", "fixture"}, catalog.Connected)
	require.Len(t, catalog.Providers, 2)
	assert.Equal(t, "anthropic", catalog.Providers[0].ID)
	assert.Equal(t, "fixture", catalog.Providers[1].ID)

	sonnet, ok := catalog.Providers[0].Models["claude-4.6-sonnet"]
	require.True(t, ok, "models keyed by id")
	assert.Equal(t, "Claude 4.6 Sonnet", sonnet.Name)
	assert.Equal(t, 3.0, sonnet.Cost.Input, "cost rides through")
	assert.Equal(t, 15.0, sonnet.Cost.Output)
	require.NotNil(t, sonnet.SupportsVision, "a present modality list is a KNOWN verdict")
	assert.True(t, *sonnet.SupportsVision, "input [text,image] → vision true")

	fixture, ok := catalog.Providers[1].Models["fixture-model"]
	require.True(t, ok)
	assert.Equal(t, 0.0, fixture.Cost.Input, "zero cost is carried as zero (evidence), not dropped")
	require.NotNil(t, fixture.SupportsVision, "input [text] → KNOWN verdict")
	assert.False(t, *fixture.SupportsVision)

	_, present := catalog.Providers[0].Models["no-provider-entry"]
	assert.False(t, present, "provider-less entries are unroutable — skipped")

	// The conversion is deterministic (map iteration order is the
	// only variable and the provider order is first-seen).
	again, err := mc.ListModels(context.Background(), "user-1", "ws-1")
	require.NoError(t, err)
	require.NotNil(t, again)
	assert.Equal(t, catalog.Connected, again.Connected)
}

func TestModelsClient_ListModels_VisionTriState(t *testing.T) {
	// The #1307 tri-state at the conversion boundary: a model with NO
	// input list stays unknown (nil SupportsVision — never a false).
	reply := `{"success":true,"data":{"models":[{"id":"m1","name":"m1","provider":"p1"},{"id":"m2","name":"m2","provider":"p1","input":["text"]}]}}`
	mc, _, _ := modelsClientTestRig(t, reply)
	catalog, err := mc.ListModels(context.Background(), "u", "ws")
	require.NoError(t, err)
	require.Len(t, catalog.Providers, 1)

	m1, ok := catalog.Providers[0].Models["m1"]
	require.True(t, ok)
	assert.Nil(t, m1.SupportsVision, "absent input list → nil → unknown")

	m2, ok := catalog.Providers[0].Models["m2"]
	require.True(t, ok)
	require.NotNil(t, m2.SupportsVision, "present list → KNOWN verdict")
	assert.False(t, *m2.SupportsVision, "input [text] → text-only")
}

func TestModelsClient_ListModels_UserIDThreadsToPodResolver(t *testing.T) {
	// The opencode WorkspaceClient passes the caller's userID into the
	// pod resolver (the ownership check's input). The pi arm must not
	// silently drop it — resolve threads it (the pre-fix transport
	// passed "" internally).
	mc, res, _ := modelsClientTestRig(t, fixtureModelsReply)
	_, err := mc.ListModels(context.Background(), "user-7", "ws-1")
	require.NoError(t, err)
	require.NotEmpty(t, res.gotUser)
	assert.Equal(t, "user-7", res.gotUser[0], "the caller's userID reaches the pod resolver")
}

func TestModelsClient_ListModels_NoRunningPod(t *testing.T) {
	mc, res, _ := modelsClientTestRig(t, fixtureModelsReply)
	res.ip = ""
	_, err := mc.ListModels(context.Background(), "u", "ws-1")
	require.ErrorIs(t, err, agent.ErrNoRunningPod)
}

func TestModelsClient_ListModels_ResolverErrorSurfaces(t *testing.T) {
	mc, _, _ := modelsClientTestRig(t, fixtureModelsReply)
	mc.transport.pw = func(context.Context, string) (string, error) {
		return "", errors.New("secret gone")
	}
	_, err := mc.ListModels(context.Background(), "u", "ws-1")
	require.ErrorContains(t, err, "secret gone")
}

func TestModelsClient_ListModels_BridgeCommandFailure(t *testing.T) {
	reply := `{"type":"response","command":"get_available_models","success":false,"error":"no models configured"}`
	mc, _, _ := modelsClientTestRig(t, reply)
	_, err := mc.ListModels(context.Background(), "u", "ws-1")
	require.ErrorContains(t, err, "no models configured")
}

func TestModelsClient_ListModels_MalformedData(t *testing.T) {
	reply := `{"success":true,"data":{"models":"not-a-list"}}`
	mc, _, _ := modelsClientTestRig(t, reply)
	_, err := mc.ListModels(context.Background(), "u", "ws-1")
	require.ErrorContains(t, err, "decode")
}

func TestModelsClient_PatchConfig_SpawnBoundedVerdict(t *testing.T) {
	mc, _, h := modelsClientTestRig(t, fixtureModelsReply)

	err := mc.PatchConfig(context.Background(), "u", "ws-1", map[string]any{"model": "anthropic/claude-4.6-sonnet"})
	require.ErrorIs(t, err, ErrModelPushSpawnBounded)
	require.ErrorContains(t, err, "anthropic/claude-4.6-sonnet", "the verdict names the persisted selection")

	// The verdict is stable for the empty/no-model shape too.
	err = mc.PatchConfig(context.Background(), "u", "ws-1", nil)
	require.ErrorIs(t, err, ErrModelPushSpawnBounded)

	// No bridge request may be made on the push leg — the verdict is
	// decided client-side (nothing to probe; a spawned control child
	// cannot persist a workspace default).
	select {
	case req := <-h.requests:
		t.Fatalf("PatchConfig must not reach the bridge; got %+v", req)
	default:
	}
}

func TestNewModelsClient_ConstructsTransport(t *testing.T) {
	// The exported constructor wires the same resolver pair the
	// opencode WorkspaceClient receives into a PodTransport.
	pw := func(context.Context, string) (string, error) { return "pw", nil }
	ip := &recordingPodResolver{ip: "10.0.0.1"}
	mc := NewModelsClient(pw, ip, nil)
	require.NotNil(t, mc.transport)
	assert.NotNil(t, mc.logger, "nil logger degrades to the nop logger, never a nil field")
}
