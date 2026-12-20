// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// workflow_agent_node_model_test.go — the #2307 APPLICATION lane's
// born-red pins for the agent-node model-apply step (design 0077 §5.1
// + §9 pins 8 and 16). The dispatch spec's new `model` key (the board
// spawner's resolved ref, and any user DAG that names one) must land
// on the LIVE session through the harness seam BEFORE either dispatch
// arm (the board-worker early return included — the model must
// precede the charter), shaped EXACTLY like the opencodeActor's pinned
// SwitchModel wire (the ≥ 1.18.15 golden, the providerID key), and a
// harness refusal must answer the 200-envelope model_apply_failed —
// never a silently-unmodeled worker, never a model-less retry (the
// §5.1 step-5 A8 contrast: the persona degrade is safe because the
// fallback is behavior-equivalent; a model fallback is a silent
// contract break).
//
// The spawn-bounded trap (§5.4) is pinned executable: the model
// application paths drive ONLY the per-session live surfaces — the
// opencode arm's model POST and the pi arm's bridge set_model (the
// cmdlog proves it) — and the workspace's config files (settings.json
// and the ConfigWriter's whole vocabulary) are byte-untouched, so an
// implementation that reached for the spawn-bounded config surface
// instead of the live one reddens here (ErrModelPushSpawnBounded's
// contract, made executable).

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// modelApplyHarness is a minimal opencode twin for the model-apply
// pins: POST /session mints ses_N, POST /api/session/:id/model records
// the model body (the actor's pinned route — note the /api prefix),
// POST /session/:id/message returns the canned turn, DELETE /session/:id
// records the teardown, GET /agent serves the A8 registry. Every
// request is logged with a sequence number so the apply-precedes-charter
// ordering is assertable, and every route — including anything a
// config-writing implementation would need (404 here) — is logged: the
// NeverPatchConfig pin reads that log.
type modelApplyHarness struct {
	mu          sync.Mutex
	seq         int
	nextSession int
	createdSess int
	srv         *httptest.Server
	modelPosts  []modelApplyPost
	messages    []modelApplyMessage
	deletedSess []string
	modelStatus int      // 0 = 200 OK; else the model POST's status
	requests    []string // every "METHOD /path" the stub served
	// sessionModels is the harness's session-model truth (the stamp
	// surface): the applied ref lands on the session and GET
	// /session/:id reports it — the real-harness semantics the stamp
	// pins read back. silentNoopModel arms the pre-#2347 stillborn
	// shape: the model POST is ACCEPTED (200) but never lands — the
	// session keeps the harness default (stubDefaultModel), and the
	// stamp read-back exposes exactly that.
	sessionModels   map[string]map[string]string
	silentNoopModel bool
	// stampStatus != 0 fails the stamp read-back itself (the
	// unvalidatable-read arm); nilStamp makes the stamp surface report
	// NO model (the born-model-blind arm).
	stampStatus int
	nilStamp    bool
	stampReads  []modelApplyStampRead
}

type modelApplyStampRead struct {
	seq       int
	sessionID string
}

// stubDefaultModel is what a session the stub minted boots on when no
// model ever landed — the harness-default boot (the born-model-blind
// shape's stamp, never a silent pass-through).
var stubDefaultModel = map[string]string{"id": "stub-default-model", "providerID": "stub-provider"}

type modelApplyPost struct {
	seq       int
	sessionID string
	model     map[string]any // the inner {"id","providerID"} object
}

type modelApplyMessage struct {
	seq       int
	sessionID string
}

func newModelApplyHarness(t *testing.T) *modelApplyHarness {
	t.Helper()
	// A8 cache hygiene (the dedupeHarness discipline): a cold agent
	// registry per harness, never a previous test's stub answer.
	t.Cleanup(func() {
		agentRegistryCache.Lock()
		agentRegistryCache.password = ""
		agentRegistryCache.names = nil
		agentRegistryCache.Unlock()
	})
	h := &modelApplyHarness{sessionModels: map[string]map[string]string{}}
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.seq++
		seq := h.seq
		h.requests = append(h.requests, r.Method+" "+r.URL.Path)
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/agent":
			_, _ = w.Write([]byte(`[{"name":"build"}]`))
		case r.Method == http.MethodPost && r.URL.Path == "/session":
			h.createdSess++
			h.nextSession++
			fmt.Fprintf(w, `{"id":"ses_%d"}`, h.nextSession)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/session/"):
			// The stamp surface (design 0080 class 5): the model the
			// session BOOTS with — the applied ref when one landed, the
			// harness default when none did (the born-model-blind
			// shape's truth).
			if h.stampStatus != 0 {
				h.stampReads = append(h.stampReads, modelApplyStampRead{seq: seq, sessionID: strings.TrimPrefix(r.URL.Path, "/session/")})
				w.WriteHeader(h.stampStatus)
				_, _ = w.Write([]byte(`{"error":"stamp read failed"}`))
				return
			}
			sid := strings.TrimPrefix(r.URL.Path, "/session/")
			h.stampReads = append(h.stampReads, modelApplyStampRead{seq: seq, sessionID: sid})
			if h.nilStamp {
				fmt.Fprintf(w, `{"id":%q,"model":null}`, sid)
				return
			}
			m := h.sessionModels[sid]
			if m == nil {
				m = stubDefaultModel
			}
			fmt.Fprintf(w, `{"id":%q,"model":{"id":%q,"providerID":%q}}`, sid, m["id"], m["providerID"])
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/session/") && strings.HasSuffix(r.URL.Path, "/model"):
			raw, _ := io.ReadAll(r.Body)
			var body struct {
				Model map[string]any `json:"model"`
			}
			_ = json.Unmarshal(raw, &body)
			sid := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/session/"), "/model")
			if !h.silentNoopModel {
				// The real-harness semantics: the applied model LANDS on
				// the session (the stamp surface reflects it).
				if body.Model != nil {
					id, _ := body.Model["id"].(string)
					pid, _ := body.Model["providerID"].(string)
					h.sessionModels[sid] = map[string]string{"id": id, "providerID": pid}
				}
			}
			h.modelPosts = append(h.modelPosts, modelApplyPost{
				seq:       seq,
				sessionID: sid,
				model:     body.Model,
			})
			if h.modelStatus != 0 {
				w.WriteHeader(h.modelStatus)
				_, _ = w.Write([]byte(`{"error":"boom"}`))
				return
			}
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/message"):
			h.messages = append(h.messages, modelApplyMessage{
				seq:       seq,
				sessionID: strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/session/"), "/message"),
			})
			_, _ = w.Write([]byte(`{"info":{"id":"msg_asst_1","agent":"build","tokens":{"input":1,"output":2,"total":3}},"parts":[{"type":"text","text":"done"}]}`))
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/session/"):
			h.deletedSess = append(h.deletedSess, strings.TrimPrefix(r.URL.Path, "/session/"))
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(h.srv.Close)
	return h
}

func (h *modelApplyHarness) posts() []modelApplyPost {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]modelApplyPost, len(h.modelPosts))
	copy(out, h.modelPosts)
	return out
}

func (h *modelApplyHarness) msgs() []modelApplyMessage {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]modelApplyMessage, len(h.messages))
	copy(out, h.messages)
	return out
}

func (h *modelApplyHarness) deletes() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, len(h.deletedSess))
	copy(out, h.deletedSess)
	return out
}

func (h *modelApplyHarness) served() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, len(h.requests))
	copy(out, h.requests)
	return out
}

func (h *modelApplyHarness) stampOf(sid string) map[string]string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if m, ok := h.sessionModels[sid]; ok {
		out := make(map[string]string, len(m))
		for k, v := range m {
			out[k] = v
		}
		return out
	}
	return map[string]string{"id": stubDefaultModel["id"], "providerID": stubDefaultModel["providerID"]}
}

func (h *modelApplyHarness) stampReadSeqs() []int {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]int, 0, len(h.stampReads))
	for _, r := range h.stampReads {
		out = append(out, r.seq)
	}
	return out
}

// waitForCharter polls for the detached board-worker charter delivery
// (the early return answers on identity alone; the delivery is
// asynchronous by design) — a bounded wait, never a sleep-loop guess.
func waitForCharter(t *testing.T, h *modelApplyHarness) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(h.msgs()) > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the detached charter delivery never fired")
}

// decodeAgentNodeEnvelope decodes the FULL 200 envelope the model pins
// need: errorCode/detail plus the #1470 session existence fields.
func decodeAgentNodeEnvelope(t *testing.T, w *httptest.ResponseRecorder) (errorCode, detail, sessionID, deletedSessionID string, output map[string]any) {
	t.Helper()
	var env struct {
		ErrorCode        string         `json:"errorCode"`
		Detail           string         `json:"detail"`
		SessionID        string         `json:"sessionId"`
		DeletedSessionID string         `json:"deletedSessionId"`
		Output           map[string]any `json:"output"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &env), "the envelope must decode: %s", w.Body.String())
	return env.ErrorCode, env.Detail, env.SessionID, env.DeletedSessionID, env.Output
}

// TestExecAgentNode_AppliesModelBeforeDispatch (§9 pin 8): the spec's
// model key lands on the LIVE session through the harness seam — the
// opencodeActor SwitchModel wire VERBATIM (POST /api/session/:id/model,
// {"model":{"id","providerID"}}, the providerID key — the pinned
// ≥ 1.18.15 golden) — and the apply PRECEDES the charter POST. Born-red
// pre-fix: no model POST exists, so the shape/order assertions have
// nothing to pass on.
func TestExecAgentNode_AppliesModelBeforeDispatch(t *testing.T) {
	h := newModelApplyHarness(t)
	pointAgentAddrAt(t, h.srv.URL)

	w := dispatchAgentNode(t, "n1", "wf-model-1", "run-1", `{"prompt":"work it","model":"thekaocloud/glm-5.3"}`)
	require.Equal(t, http.StatusOK, w.Code, "the 200 envelope family: %s", w.Body.String())
	errCode, _, _, _, output := decodeAgentNodeEnvelope(t, w)
	require.Empty(t, errCode, "the node must complete on an honoring harness: %s", w.Body.String())
	require.Equal(t, "done", output["response"])

	// Exactly ONE model POST, the actor's pinned wire shape.
	posts := h.posts()
	require.Len(t, posts, 1, "the apply rides the ONE live model surface: %s", w.Body.String())
	require.Equal(t, "ses_1", posts[0].sessionID, "the apply targets the session the node created")
	require.Equal(t, map[string]any{"id": "glm-5.3", "providerID": "thekaocloud"}, posts[0].model,
		"the providerID key is the pinned ≥ 1.18.15 golden (never the legacy \"provider\" key)")

	// The model PRECEDES the charter: the sequence log orders them.
	msgs := h.msgs()
	require.Len(t, msgs, 1, "the charter delivered once")
	require.Less(t, posts[0].seq, msgs[0].seq,
		"the /api/session/:id/model POST must precede the charter POST — the model must precede the charter")
}

// TestExecAgentNode_ModelRefuseAnswersModelApplyFailed pins the
// refusal envelope on the BOARD-WORKER arm (the spawner's shape): the
// harness refuses the apply ⇒ the node answers model_apply_failed in
// the 200 envelope (the agent_not_found family), the preserved
// session's id rides the envelope (#1470: the session still exists),
// and the charter is NEVER delivered (the model must precede the
// charter — the refusal precedes the dispatch). Born-red pre-fix: the
// board-worker arm answers success (dispatched) — no errorCode.
func TestExecAgentNode_ModelRefuseAnswersModelApplyFailed(t *testing.T) {
	h := newModelApplyHarness(t)
	h.modelStatus = http.StatusInternalServerError
	pointAgentAddrAt(t, h.srv.URL)

	body := `{"nodeId":"board-worker","nodeType":"agent","spec":{"prompt":"work it","model":"thekaocloud/glm-5.3"},"workflowId":"board:p-1","runId":"t-1-w-tok"}`
	req := authedReq(http.MethodPost, "/v1/workflow/node/execute", testAuthPassword, strings.NewReader(body))
	w := httptest.NewRecorder()
	workflowExecuteHandler(testAuthPassword)(w, req)
	require.Equal(t, http.StatusOK, w.Code, "the 200-envelope family: %s", w.Body.String())

	errCode, detail, sessionID, _, output := decodeAgentNodeEnvelope(t, w)
	require.Equal(t, "model_apply_failed", errCode, "the refusal is the agent_not_found family's new member: %s", w.Body.String())
	require.NotEmpty(t, detail, "the refusal carries the distinguishing detail")
	require.Empty(t, output, "a refusal carries no turn output")
	require.Equal(t, "ses_1", sessionID, "the preserved session still exists — the envelope reports it (#1470)")
	require.Empty(t, h.msgs(), "the charter is NEVER delivered past a refused apply — the model precedes the charter")
}

// TestExecAgentNode_ModelRefuseTearsDownEphemeral pins the user-DAG
// arm's #1470 contract: an ephemeral session that can never be modeled
// is torn down — the envelope omits sessionId (deleted) and reports
// deletedSessionId. Born-red pre-fix: the node completes successfully
// (no errorCode, no teardown).
func TestExecAgentNode_ModelRefuseTearsDownEphemeral(t *testing.T) {
	h := newModelApplyHarness(t)
	h.modelStatus = http.StatusInternalServerError
	pointAgentAddrAt(t, h.srv.URL)

	w := dispatchAgentNode(t, "n1", "wf-model-2", "run-1", `{"prompt":"work it","model":"thekaocloud/glm-5.3"}`)
	require.Equal(t, http.StatusOK, w.Code)
	errCode, _, sessionID, deletedSessionID, _ := decodeAgentNodeEnvelope(t, w)
	require.Equal(t, "model_apply_failed", errCode, "%s", w.Body.String())
	require.Empty(t, sessionID, "a torn-down ephemeral reports no surviving session id (#1470)")
	require.Equal(t, "ses_1", deletedSessionID, "the teardown is visible (#1882)")
	require.Len(t, h.deletes(), 1, "the unusable ephemeral is deleted")
	require.Empty(t, h.msgs(), "the charter is never delivered past a refused apply")
}

// TestBoardModelApplication_NeverPatchConfig (§9 pin 16, the §5.4
// spawn-bounded trap made executable): the board model application
// paths — the spawn apply (execAgentNode) AND the re-dispatch apply
// (the seam's SessionSetModel, the switcher's agentd-side leg) — drive
// ONLY the per-session live surfaces. The opencode half asserts the
// stub saw the model POST (twice — both paths) and NOTHING
// config-shaped: every request is logged, and the config-write shapes
// a PatchConfig-driven apply would need 404 here AND show in the log.
// The pi half lives in workflow_agent_node_model_pi_test.go's
// TestBoardModelApplication_NeverPatchConfig_PiConfigFilesUntouched
// (the settings.json byte-identity arm). Born-red pre-fix: no model
// POST exists at all — the positive live-surface proof has nothing to
// pass on.
func TestBoardModelApplication_NeverPatchConfig(t *testing.T) {
	h := newModelApplyHarness(t)
	pointAgentAddrAt(t, h.srv.URL)

	// The spawn path: execAgentNode's apply (the board-worker arm — the
	// spawner's dispatch shape; the early return answers after the
	// apply, detached).
	body := `{"nodeId":"board-worker","nodeType":"agent","spec":{"prompt":"work it","model":"thekaocloud/glm-5.3"},"workflowId":"board:p-1","runId":"t-1-w-tok"}`
	req := authedReq(http.MethodPost, "/v1/workflow/node/execute", testAuthPassword, strings.NewReader(body))
	w := httptest.NewRecorder()
	workflowExecuteHandler(testAuthPassword)(w, req)
	errCode, _, _, _, _ := decodeAgentNodeEnvelope(t, w)
	require.Empty(t, errCode, "the honoring harness completes the spawn: %s", w.Body.String())

	// The re-dispatch path: the seam's SessionSetModel (what the
	// switcher's switch leg rides agentd-side).
	err := seamClientWithPassword(testAuthPassword).SessionSetModel(
		t.Context(), "ses_1", agent.ModelRefWire{Provider: "thekaocloud", ID: "glm-5.3"})
	require.NoError(t, err, "the re-dispatch apply rides the same live surface: %v", err)

	// The positive proof: the LIVE surface ran, twice.
	require.Len(t, h.posts(), 2, "spawn + re-dispatch both applied through the live model POST")

	// The trap: NO config-write surface was touched. The stub logs every
	// request; a PatchConfig-shaped apply (PUT/PATCH to a config route,
	// a settings.json write leg) would appear here — the live model POST
	// and the stamp read-back (GET /session/:id, design 0080 class 5's
	// verification read) are the ONLY non-registry/create/message routes
	// the paths may serve.
	for _, r := range h.served() {
		switch {
		case strings.HasPrefix(r, "GET /agent"),
			r == "POST /session",
			strings.HasPrefix(r, "POST /api/session/") && strings.HasSuffix(r, "/model"),
			strings.HasPrefix(r, "GET /session/"),
			strings.HasPrefix(r, "POST /session/") && strings.HasSuffix(r, "/message"):
			continue
		default:
			t.Fatalf("the board model application paths touched a non-live surface: %s (PatchConfig/settings.json are spawn-bounded — §5.4)", r)
		}
	}
}

// TestBoardModelApplication_NeverPatchConfig_PiConfigFilesUntouched is
// pin 16's pi half: the pi arm's apply rides the BRIDGE (set_model —
// the live surface, proven by the cmdlog in TestExecAgentNode_PiSetModel)
// and the workspace's config-file vocabulary (settings.json first —
// ErrModelPushSpawnBounded's surface — plus models.json/auth.json/
// mcp.json/APPEND_SYSTEM.md) is byte-untouched by BOTH application
// paths. A settings.json pre-placed in the fixture workspace stays
// byte-identical; the writer's OTHER file names never materialize.
func TestBoardModelApplication_NeverPatchConfig_PiConfigFilesUntouched(t *testing.T) {
	_, fixture := piSeamFixture(t, "PI_FAKE_ANSWER_ON_PROMPT=the scripted answer")

	// Pre-place the workspace's settings.json (the spawn-bounded surface
	// ErrModelPushSpawnBounded names) and note the writer's other names.
	settingsPath := filepath.Join(fixture, "settings.json")
	before := []byte(`{"defaultProvider":"fixture","defaultModel":"fixture/fixture-model"}`)
	require.NoError(t, os.WriteFile(settingsPath, before, 0o600)) //nolint:gosec // test fixture
	writerFileNames := []string{"models.json", "auth.json", "mcp.json", "APPEND_SYSTEM.md"}

	// The spawn path: execAgentNode's apply over the pi arm — a
	// PRESERVED session ("new") so the id survives for the direct
	// re-dispatch call below.
	w := dispatchAgentNodePi(t, "n1", "wf-model-pi", "run-1",
		`{"prompt":"summarize {{.topic}}","model":"thekaocloud/glm-5.3","session":"new"}`)
	errCode, _, sessionID, _, output := decodeAgentNodeEnvelope(t, w)
	require.Empty(t, errCode, "the pi harness honors set_model: %s", w.Body.String())
	if sid, ok := output["session_id"].(string); ok && sessionID == "" {
		sessionID = sid
	}
	require.NotEmpty(t, sessionID, "the preserved session's id rides the envelope")

	// The re-dispatch path: the seam's SessionSetModel over the same
	// bridge.
	err := seamClientWithPassword("seam-pin-pw").SessionSetModel(
		t.Context(), sessionID, agent.ModelRefWire{Provider: "thekaocloud", ID: "glm-5.3"})
	require.NoError(t, err, "the re-dispatch apply rides the same bridge: %v", err)

	// The trap: the config files never moved and never materialized.
	after, rerr := os.ReadFile(settingsPath)
	require.NoError(t, rerr, "the spawn-bounded surface still exists")
	require.Equal(t, string(before), string(after),
		"workspace settings.json is NEVER touched by the board model application paths (§5.4)")
	for _, name := range writerFileNames {
		_, statErr := os.Stat(filepath.Join(fixture, name))
		require.True(t, os.IsNotExist(statErr),
			"the ConfigWriter's %s must never materialize from a model apply (spawn-bounded)", name)
	}
}
