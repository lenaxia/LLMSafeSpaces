// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode/filediff"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// US-65.3 Adapter integration tests — drive the Adapter against an
// httptest.Server that mocks opencode's HTTP API. This validates the
// full HTTP + translation stack end-to-end without needing a real
// opencode pod.
//
// The fake speaks the opencode 2.x HttpApi (the /api/info generation
// gate answers 2.x). What's covered here: the error classification,
// auth, model-form and pending-input contracts of the adapter verbs;
// the per-verb 2.x wire shapes are pinned in adapter_v2_arms_test.go
// and adapter_v2_remaining_test.go.

// --- Test fixtures ---

// fakeOpencode is an httptest.Server wrapper that records every
// request and serves canned responses by path/method. Tests configure
// the response map before invoking the Adapter.
type fakeOpencode struct {
	*httptest.Server
	password string
	// requests records method+path for assertion at the end of a test.
	requests []string
	// bodies records the last request body per "METHOD /path".
	bodies map[string][]byte
	// responses maps "METHOD /path" → canned response body.
	responses map[string]string
	// statusCodes maps "METHOD /path" → status code (default 200).
	statusCodes map[string]int
}

func newFakeOpencode(t *testing.T) *fakeOpencode {
	t.Helper()
	f := &fakeOpencode{
		password:    testPassword,
		bodies:      map[string][]byte{},
		responses:   map[string]string{},
		statusCodes: map[string]int{},
	}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Basic-auth check — verifies the Adapter wires credentials.
		_, pw, _ := r.BasicAuth()
		if pw != f.password {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		// The resolve seam's generation gate (generation.go): this fake
		// is an opencode 2.x pod. The probe is not recorded — the
		// request log holds the verbs under test.
		if isV2InfoProbe(r) {
			writeV2Info(w)
			return
		}
		key := r.Method + " " + r.URL.Path
		f.requests = append(f.requests, key)
		if reqBody, err := io.ReadAll(r.Body); err == nil {
			f.bodies[key] = reqBody
		}
		body, ok := f.responses[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		status := f.statusCodes[key]
		if status == 0 {
			status = http.StatusOK
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		w.Write([]byte(body))
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeOpencode) register(method, path, body string, statusCode int) {
	key := method + " " + path
	f.responses[key] = body
	if statusCode != 0 {
		f.statusCodes[key] = statusCode
	}
}

// staticResolver returns fixed values — the test sets them once.
// Satisfies agent.PasswordResolver and agent.PodIPResolver.
func staticResolver(ip, password string) (PasswordResolver, PodIPResolver) {
	pw := func(_ context.Context, _ string) (string, error) { return password, nil }
	ipr := &staticPodIPResolver{ip: ip}
	return pw, ipr
}

type staticPodIPResolver struct{ ip string }

func (s *staticPodIPResolver) GetWorkspacePodIP(_ context.Context, _, _ string) (string, error) {
	return s.ip, nil
}

// newTestAdapter constructs an Adapter whose HTTP calls land at srv.
// Extracts the random port from srv.URL so the static resolver +
// WithAdapterPort route requests to the fake server.
func newTestAdapter(t *testing.T, srv *httptest.Server) *Adapter {
	t.Helper()
	// srv.URL is "http://127.0.0.1:PORT". Extract host + port.
	hostPort := srv.URL[len("http://"):]
	parts := strings.SplitN(hostPort, ":", 2)
	host := parts[0]
	port, err := strconv.Atoi(parts[1])
	require.NoError(t, err, "parse test server port from %s", srv.URL)

	pw, ip := staticResolver(host, testPassword)
	return NewAdapter(pw, ip, zap.NewNop(),
		WithAdapterHTTPClient(srv.Client()),
		WithAdapterPort(port),
	)
}

// --- Sessions ---

// --- Messaging ---

func TestAdapter_SendAsync_UsesV2PromptEndpoint(t *testing.T) {
	srv := newFakeOpencode(t)
	srv.register("POST", "/api/session/ses_1/prompt", `{"data":{
		"admittedSeq":1,"id":"msg_v2_1","sessionID":"ses_1"
	}}`, 0)

	a := newTestAdapter(t, srv.Server)
	msgID, err := a.SendAsync(context.Background(), "u-1", "ws-1", "ses_1", "hello", session.SendOpts{})
	require.NoError(t, err)
	assert.Equal(t, "msg_v2_1", msgID)
	require.Contains(t, srv.requests, "POST /api/session/ses_1/prompt")
}

func TestAdapter_SendAsync_SteerDelivery(t *testing.T) {
	srv := newFakeOpencode(t)
	srv.register("POST", "/api/session/ses_1/prompt", `{"data":{"admittedSeq":1,"id":"m1","sessionID":"ses_1"}}`, 0)

	a := newTestAdapter(t, srv.Server)
	_, err := a.SendAsync(context.Background(), "u-1", "ws-1", "ses_1", "steer me",
		session.SendOpts{Admission: session.AdmissionSteer})
	require.NoError(t, err)
	// The V2 endpoint receives the delivery mode in the body; we can't
	// see body here, but the request reached the right path. Body
	// verification would need a custom handler.
}

// TestAdapter_SendAsync_ModelReferenceForm extends the model-form contract
// (see TestAdapter_Send_ModelReferenceForm) to the async prompt path.
// The 2.x inbox has NO per-prompt model field (a carried override is
// silently dropped — the #1119 regression class), so a qualified
// override is a LOUD refusal that never admits the prompt; a
// bare/unqualified override is unexpressible and omitted, the prompt
// riding the flat {text, delivery} body.
func TestAdapter_SendAsync_ModelReferenceForm(t *testing.T) {
	t.Run("qualified override is refused loudly, never dropped", func(t *testing.T) {
		srv := newFakeOpencode(t)
		srv.register("POST", "/api/session/ses_1/prompt", `{"data":{"id":"m1","sessionID":"ses_1"}}`, 0)

		a := newTestAdapter(t, srv.Server)
		_, err := a.SendAsync(context.Background(), "u-1", "ws-1", "ses_1", "hi",
			session.SendOpts{Model: &session.ModelRef{ID: "glm-5.3", Provider: "thekaocloud"}})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "set the session model first")
		assert.NotContains(t, srv.requests, "POST /api/session/ses_1/prompt",
			"the prompt must never be admitted with its model selection silently dropped")
	})

	t.Run("bare override omitted", func(t *testing.T) {
		srv := newFakeOpencode(t)
		srv.register("POST", "/api/session/ses_1/prompt", `{"data":{"id":"m1","sessionID":"ses_1"}}`, 0)

		a := newTestAdapter(t, srv.Server)
		_, err := a.SendAsync(context.Background(), "u-1", "ws-1", "ses_1", "hi",
			session.SendOpts{Model: &session.ModelRef{ID: "glm-5.3"}})
		require.NoError(t, err)
		assert.JSONEq(t, `{"text":"hi","delivery":"queue"}`, string(srv.bodies["POST /api/session/ses_1/prompt"]),
			"the flat 2.x inbox body — no model key")
	})
}

// TestAdapter_Abort_UsesV2InterruptEndpoint: Abort rides the 2.x
// interrupt route (POST /api/session/:id/interrupt — the rewrite's
// restored session.interrupt); the deleted V1 /session/:id/abort is
// never dialed.
func TestAdapter_Abort_UsesV2InterruptEndpoint(t *testing.T) {
	srv := newFakeOpencode(t)
	srv.register("POST", "/api/session/ses_1/interrupt", `{"interrupted":true}`, http.StatusOK)

	a := newTestAdapter(t, srv.Server)
	require.NoError(t, a.Abort(context.Background(), "u-1", "ws-1", "ses_1"))
	require.Equal(t, []string{"POST /api/session/ses_1/interrupt"}, srv.requests,
		"Abort must use the 2.x interrupt route, never the deleted V1 /session/:id/abort")
}

// --- Models ---

func TestAdapter_ListAvailableModels_TranslatesConnectedOnly(t *testing.T) {
	srv := newFakeOpencode(t)
	// 2.x catalog (GET /api/model): `enabled` is the connected truth.
	srv.register("GET", "/api/model", `{"location":{"directory":"/ws"},"data":[
		{"id":"openai/gpt-4o","modelID":"gpt-4o","providerID":"openai","name":"GPT-4o","enabled":true,
			"limit":{"context":128000,"output":16384}},
		{"id":"anthropic/claude-3","modelID":"claude-3","providerID":"anthropic","name":"Claude 3","enabled":true,
			"limit":{"context":200000,"output":8000}},
		{"id":"not-connected/x","modelID":"x","providerID":"not-connected","name":"X","enabled":false,
			"limit":{"context":1000,"output":1000}}
	]}`, 0)

	a := newTestAdapter(t, srv.Server)
	models, err := a.ListAvailableModels(context.Background(), "u-1", "ws-1")
	require.NoError(t, err)
	require.Len(t, models, 2, "only connected providers' models surface")

	byID := map[string]struct{}{}
	for _, m := range models {
		byID[m.ID] = struct{}{}
	}
	assert.Contains(t, byID, "gpt-4o")
	assert.Contains(t, byID, "claude-3")
	assert.NotContains(t, byID, "x", "unconnected provider's model must NOT appear")

	var gpt session.ModelInfo
	for _, m := range models {
		if m.ID == "gpt-4o" {
			gpt = m
		}
	}
	assert.Equal(t, "openai", gpt.Provider)
	assert.Equal(t, "GPT-4o", gpt.DisplayName)
	assert.EqualValues(t, 128000, gpt.ContextWindow)
	assert.EqualValues(t, 16384, gpt.MaxOutput)
}

func TestAdapter_SetModel_QualifiesWithProvider(t *testing.T) {
	srv := newFakeOpencode(t)
	var receivedBody map[string]any
	srv.Config.Handler = withV2Info(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, pw, _ := r.BasicAuth()
		if pw != testPassword {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method == "PATCH" && r.URL.Path == "/api/experimental/config" {
			_ = json.NewDecoder(r.Body).Decode(&receivedBody)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))

	a := newTestAdapter(t, srv.Server)
	err := a.SetModel(context.Background(), "u-1", "ws-1", "ses_1",
		session.ModelRef{ID: "gpt-4o", Provider: "openai"})
	require.NoError(t, err)
	require.NotNil(t, receivedBody)
	assert.Equal(t, map[string]any{"build": map[string]any{"model": "openai/gpt-4o"}}, receivedBody["agents"],
		"the provider-qualified ref lands as the build agent's model (the 2.x default model)")
}

// --- Capabilities ---

func TestAdapter_Capabilities_ReportsQueueReasoningDiff(t *testing.T) {
	a := NewAdapter(
		func(_ context.Context, _ string) (string, error) { return "", nil },
		&staticPodIPResolver{ip: ""},
		zap.NewNop(),
	)
	caps := a.Capabilities()
	assert.Contains(t, caps, session.CapQueue)
	assert.Contains(t, caps, session.CapReasoning)
	assert.NotContains(t, caps, session.CapDiff, "CapDiff must not be advertised when differ is nil (#745)")
}

func TestAdapter_Capabilities_WithDiffer_ReportsCapDiff(t *testing.T) {
	a := NewAdapter(
		func(_ context.Context, _ string) (string, error) { return "", nil },
		&staticPodIPResolver{ip: ""},
		zap.NewNop(),
		WithFileDiffProducer(&filediff.Producer{}),
	)
	caps := a.Capabilities()
	assert.Contains(t, caps, session.CapDiff, "CapDiff must be advertised when differ is wired")
}

// --- Stream ---

func TestAdapter_Stream_Non200Response_ReturnsError(t *testing.T) {
	srv := newFakeOpencode(t)
	srv.Config.Handler = withV2Info(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))

	a := newTestAdapter(t, srv.Server)
	_, err := a.Stream(context.Background(), "u-1", "ws-1", "ses_1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "503")
}

// --- Error handling ---

func TestAdapter_GetSession_5xx_ReturnsErrorWithStatusAndBody(t *testing.T) {
	srv := newFakeOpencode(t)
	srv.register("GET", "/api/session/ses_1", `{"error":"internal"}`, http.StatusInternalServerError)

	a := newTestAdapter(t, srv.Server)
	_, err := a.GetSession(context.Background(), "u-1", "ws-1", "ses_1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "500")
	assert.Contains(t, err.Error(), "internal")
}

func TestAdapter_GetSession_404_PropagatesCleanError(t *testing.T) {
	srv := newFakeOpencode(t)
	srv.register("GET", "/api/session/missing", `{"error":"not found"}`, http.StatusNotFound)

	a := newTestAdapter(t, srv.Server)
	_, err := a.GetSession(context.Background(), "u-1", "ws-1", "missing")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "404")
}

// #1340: the 2.x store's tagged 404 is the definitive not-found
// verdict — it must classify into agent.ErrSessionNotFound so callers
// never string-match.
func TestAdapter_GetHistory_404_ClassifiesSessionNotFound(t *testing.T) {
	srv := newFakeOpencode(t)
	srv.register("GET", "/api/session/missing/message", `{"_tag":"SessionNotFoundError","message":"session not found"}`, http.StatusNotFound)

	a := newTestAdapter(t, srv.Server)
	_, err := a.GetHistory(context.Background(), "u-1", "ws-1", "missing")
	require.Error(t, err)
	assert.ErrorIs(t, err, agent.ErrSessionNotFound)
}

func TestAdapter_GetSession_500_DoesNotClassifySessionNotFound(t *testing.T) {
	srv := newFakeOpencode(t)
	srv.register("GET", "/api/session/ses_1", `{"error":"boom"}`, http.StatusInternalServerError)

	a := newTestAdapter(t, srv.Server)
	_, err := a.GetSession(context.Background(), "u-1", "ws-1", "ses_1")
	require.Error(t, err)
	assert.NotErrorIs(t, err, agent.ErrSessionNotFound, "only 404 is the not-found verdict")
}

// #1340 r1: the reap sentinel is SESSION-READ-ONLY. A 404 on a
// non-session route (question/permission replies mean "pending input
// gone", prompts mean other verdicts) must NOT carry
// ErrSessionNotFound — an over-broad wrap is a latent reap footgun.
func TestAdapter_QuestionReply404_NotClassifiedSessionNotFound(t *testing.T) {
	srv := newFakeOpencode(t)
	srv.register("GET", "/api/form", pendingFormListV2("frm_x"), 0)
	srv.register("POST", "/api/session/ses_1/form/frm_x/reply", `{"_tag":"FormNotFoundError","message":"not found"}`, http.StatusNotFound)

	a := newTestAdapter(t, srv.Server)
	err := a.AnswerQuestion(context.Background(), "u-1", "ws-1", "frm_x", [][]string{{"Yes"}})
	require.Error(t, err)
	assert.NotErrorIs(t, err, agent.ErrSessionNotFound,
		"non-session-read 404s must not carry the reap sentinel")
	assert.True(t, v2StatusIs(err, http.StatusNotFound), "the status marker still applies, got: %v", err)
}

// pendingFormListV2 renders a 2.x GET /api/form body carrying one
// pending form (session ses_1, one select field).
func pendingFormListV2(formID string) string {
	return `{"location":{"directory":"/ws"},"data":[{"id":"` + formID + `","sessionID":"ses_1","title":"Pick","fields":[` +
		`{"key":"choice","title":"Pick","description":"Choose","type":"select","options":[{"value":"yes","label":"Yes"},{"value":"go","label":"Go"}]}` +
		`]}]}`
}

// pendingPermissionListV2 renders a 2.x GET /api/permission/request
// body carrying one pending request (session ses_1).
func pendingPermissionListV2(requestID string) string {
	return `{"location":{"directory":"/ws"},"data":[{"id":"` + requestID + `","sessionID":"ses_1","action":"bash","resources":["**"]}]}`
}

func TestAdapter_NoRunningPod_ReturnsWrappingError(t *testing.T) {
	// When PodIPResolver returns "", the adapter must surface
	// ErrNoRunningPod so callers can map to HTTP 404.
	pw := func(_ context.Context, _ string) (string, error) { return "pw", nil }
	ip := &staticPodIPResolver{ip: ""} // no pod
	a := NewAdapter(pw, ip, zap.NewNop())

	_, err := a.GetSession(context.Background(), "u-1", "ws-1", "ses_1")
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrNoRunningPod)
}

// --- Auth ---

func TestAdapter_AuthenticatesEveryRequest(t *testing.T) {
	// If the Adapter forgets to wire Basic auth, every request
	// returns 401 and the test surfaces it as "401" in the error.
	srv := newFakeOpencode(t)
	srv.register("GET", "/api/session", `{"data":[],"cursor":{"next":null}}`, 0)

	a := newTestAdapter(t, srv.Server)
	_, err := a.ListSessions(context.Background(), "u-1", "ws-1")
	require.NoError(t, err, "Adapter must authenticate; if this fails with 401 the auth header was not sent")
}

// --- ListPending ---

// --- AnswerQuestion / ReplyPermission (#828 batch 3) ---

// The Epic-25 G1 bounded-read invariant, re-pinned at the adapter seam
// after fetchFromPod's deletion: readBody (the adapter's pod-read
// chokepoint — ListPending uses the 1 MiB cap) truncates at the limit,
// never buffering a runaway upstream unbounded.
func TestReadBody_TruncatesAtLimit(t *testing.T) {
	resp := &http.Response{Body: io.NopCloser(strings.NewReader(strings.Repeat("x", 2<<20)))}
	got, err := readBody(resp, 1<<20)
	require.NoError(t, err)
	assert.Len(t, got, 1<<20, "a 2MiB body reads as exactly the 1MiB cap — bounded, not unbounded")
}

func TestAdapter_AnswerQuestion_5xx_ReturnsError(t *testing.T) {
	srv := newFakeOpencode(t)
	srv.register("GET", "/api/form", pendingFormListV2("frm_9"), 0)
	srv.register("POST", "/api/session/ses_1/form/frm_9/reply", `boom`, http.StatusBadGateway)

	a := newTestAdapter(t, srv.Server)
	err := a.AnswerQuestion(context.Background(), "u-1", "ws-1", "frm_9", [][]string{{"Go"}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "502")
}

func TestAdapter_ReplyPermission_EmptyMessageOmitted(t *testing.T) {
	srv := newFakeOpencode(t)
	srv.register("GET", "/api/permission/request", pendingPermissionListV2("per_9"), 0)
	srv.register("POST", "/api/session/ses_1/permission/per_9/reply", ``, http.StatusNoContent)

	a := newTestAdapter(t, srv.Server)
	err := a.ReplyPermission(context.Background(), "u-1", "ws-1", "per_9", "once", "")
	require.NoError(t, err)
	assert.JSONEq(t, `{"decision":"once"}`, string(srv.bodies["POST /api/session/ses_1/permission/per_9/reply"]),
		"the message key is omitted when empty — matches the optional schema field")
}

func TestAdapter_ReplyPermission_5xx_ReturnsError(t *testing.T) {
	srv := newFakeOpencode(t)
	srv.register("GET", "/api/permission/request", pendingPermissionListV2("per_9"), 0)
	srv.register("POST", "/api/session/ses_1/permission/per_9/reply", `boom`, http.StatusInternalServerError)

	a := newTestAdapter(t, srv.Server)
	err := a.ReplyPermission(context.Background(), "u-1", "ws-1", "per_9", "once", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "500")
}

// --- FormatProviderConfig (PR #714 review follow-up: was untested) ---

func TestAdapter_FormatProviderConfig_ProducesValidConfig(t *testing.T) {
	a := NewAdapter(
		func(_ context.Context, _ string) (string, error) { return "", nil },
		&staticPodIPResolver{ip: ""},
		zap.NewNop(),
	)
	out, err := a.FormatProviderConfig([]agent.LLMProviderData{
		{Kind: "openai", Slug: "openai", APIKey: "sk-test"},
	})
	require.NoError(t, err)
	require.NotEmpty(t, out)

	var cfg map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(out, &cfg))
	require.Contains(t, cfg, "provider", "formatted config must have provider map")

	var providers map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(cfg["provider"], &providers))
	require.Contains(t, providers, "openai")
}

// --- ValidateCredentials (PR #714 review follow-up: was untested) ---

func TestAdapter_ValidateCredentials_AllStates(t *testing.T) {
	a := NewAdapter(
		func(_ context.Context, _ string) (string, error) { return "", nil },
		&staticPodIPResolver{ip: ""},
		zap.NewNop(),
	)
	cases := []struct {
		name      string
		input     []byte
		wantState agent.CredentialState
	}{
		{"empty bytes", []byte(``), agent.CredentialStateMissing},
		{"empty object", []byte(`{}`), agent.CredentialStateMissing},
		{"present provider", []byte(`{"provider":{"openai":{}}}`), agent.CredentialStatePresent},
		{"invalid json", []byte(`not json`), agent.CredentialStateInvalid},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res, err := a.ValidateCredentials(c.input)
			require.NoError(t, err)
			require.NotNil(t, res)
			assert.Equal(t, c.wantState, res.State)
			assert.Equal(t, agent.AgentTypeOpenCode, res.Agent)
		})
	}
}

// --- Send error path (PR #714 review follow-up) ---

func TestAdapter_Send_5xx_ReturnsErrorWithStatus(t *testing.T) {
	srv := newFakeOpencode(t)
	srv.register("POST", "/api/session/ses_1/prompt", `{"error":"internal"}`, http.StatusInternalServerError)

	a := newTestAdapter(t, srv.Server)
	_, err := a.Send(context.Background(), "u-1", "ws-1", "ses_1", "hi", session.SendOpts{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "500")
	assert.Contains(t, err.Error(), "internal")
}

// TestAdapter_Send_LargeResponseOver4MB_NoTruncation is the regression
// test for the Send response cap: an assistant turn with verbose
// output (>4 MB) must decode intact. On 2.x the completed exchange is
// read back from the message store (GET /api/session/:id/message), so
// the store read's bound is what is under test — a 4 MB cap would
// truncate the body, the JSON parse would fail, and the send would
// never see its terminal message.
func TestAdapter_Send_LargeResponseOver4MB_NoTruncation(t *testing.T) {
	// 5 MB > the old 4 MB cap but well under the 64 MB bound.
	largeText := strings.Repeat("x", 5<<20)

	srv := newFakeOpencode(t)
	srv.register("POST", "/api/session/ses_1/prompt", `{"data":{"id":"msg_u","sessionID":"ses_1"}}`, 0)
	srv.register("GET", "/api/session/ses_1/message", `{"data":[`+
		`{"id":"msg_big","type":"assistant","time":{"created":2,"completed":3},"content":[{"type":"text","id":"pt_big","text":"`+largeText+`"}],"finish":"stop"},`+
		`{"id":"msg_u","type":"user","time":{"created":1},"text":"hi"}`+
		`],"cursor":{"next":null}}`, 0)

	a := newTestAdapter(t, srv.Server)
	msg, err := a.Send(context.Background(), "u-1", "ws-1", "ses_1", "hi", session.SendOpts{})
	require.NoError(t, err, "Send must not fail on response bodies >4 MB")
	require.NotNil(t, msg)
	assert.Equal(t, "msg_big", msg.ID)
	require.Len(t, msg.Parts, 1)
	assert.Equal(t, 5<<20, len(msg.Parts[0].Text), "full text must survive (not truncated at the old 4 MB cap)")
}

// --- SendAsync error paths (PR #714 review follow-up) ---

func TestAdapter_SendAsync_404_NotFound(t *testing.T) {
	srv := newFakeOpencode(t)
	srv.register("POST", "/api/session/ses_missing/prompt", `not found`, http.StatusNotFound)

	a := newTestAdapter(t, srv.Server)
	_, err := a.SendAsync(context.Background(), "u-1", "ws-1", "ses_missing", "hi", session.SendOpts{})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrV2SessionNotFound,
		"404 from V2 prompt must surface as ErrV2SessionNotFound so callers can distinguish missing-session from transient errors")
}

func TestAdapter_SendAsync_409_Conflict(t *testing.T) {
	srv := newFakeOpencode(t)
	srv.register("POST", "/api/session/ses_1/prompt", `conflict`, http.StatusConflict)

	a := newTestAdapter(t, srv.Server)
	_, err := a.SendAsync(context.Background(), "u-1", "ws-1", "ses_1", "hi", session.SendOpts{})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrV2PromptConflict,
		"409 from V2 prompt must surface as ErrV2PromptConflict so callers can retry or surface to user")
}

// --- ParseSessionListWire empty wrapped (PR #714 review C2 regression) ---

func TestParseSessionListWire_EmptyWrapped_ReturnsEmptyNotError(t *testing.T) {
	// C2 regression: {"data": []} is a valid wrapped response with
	// zero sessions. The previous logic fell through to the bare-array
	// parse, which failed because the body is an object, not an array.
	body := []byte(`{"data":[]}`)
	sessions, err := ParseSessionListWire(body, "ws-1")
	require.NoError(t, err)
	assert.Empty(t, sessions, "empty wrapped response must return empty slice, not error")
}

// --- ListPending error path (PR #714 review R1 follow-up; PR #852 C1 fix) ---

func TestAdapter_ListPending_ServerError_ReturnsPendingUnavailable(t *testing.T) {
	srv := newFakeOpencode(t)
	srv.register("GET", "/api/form", `internal`, http.StatusInternalServerError)
	srv.register("GET", "/api/permission/request", `internal`, http.StatusInternalServerError)

	a := newTestAdapter(t, srv.Server)
	reqs, err := a.ListPending(context.Background(), "u-1", "ws-1", "ses_1")
	require.Error(t, err, "5xx must surface as an error — the pending set is unknown")
	assert.ErrorIs(t, err, ErrPendingUnavailable)
	assert.Empty(t, reqs)
	assert.Contains(t, srv.requests, "GET /api/form", "the failure is the list route's, not the resolve's")
}

func TestAdapter_ListPending_TransportError_ReturnsPendingUnavailable(t *testing.T) {
	// Server closed before the call — connection refused on both endpoints.
	srv := newFakeOpencode(t)
	a := newTestAdapter(t, srv.Server)
	srv.Close()

	_, err := a.ListPending(context.Background(), "u-1", "ws-1", "ses_1")
	require.Error(t, err, "transport failure must surface as an error — the pending set is unknown")
	assert.ErrorIs(t, err, ErrPendingUnavailable)
}

func TestAdapter_ListPending_PermissionsServerError_ReturnsPendingUnavailable(t *testing.T) {
	// Partial failure: questions list fine, permissions 5xx. The snapshot is
	// not a complete picture of the workspace's pending set — still an error.
	srv := newFakeOpencode(t)
	srv.register("GET", "/api/form", `{"location":{"directory":"/ws"},"data":[]}`, http.StatusOK)
	srv.register("GET", "/api/permission/request", `internal`, http.StatusInternalServerError)

	a := newTestAdapter(t, srv.Server)
	_, err := a.ListPending(context.Background(), "u-1", "ws-1", "ses_1")
	require.Error(t, err, "partial fetch failure must surface as an error")
	assert.ErrorIs(t, err, ErrPendingUnavailable)
	assert.Contains(t, srv.requests, "GET /api/permission/request", "the failure is the permission list's")
}

// TestAdapter_Send_ModelReferenceForm pins the model wire form at the
// adapter seam across both incidents:
//
//   - 2026-08-16: a bare ID parses as providerID-with-empty-modelID and
//     fails EVERY prompt ("ProviderModelNotFoundError: <bare>/.").
//   - 2026-08-17: the "providerID/modelID" STRING form fails the
//     harness's schema decode ("Expected object | null, got string") —
//     the all-sessions-502 regression from #909, missed because mocked
//     tests asserted the string shape.
//
// On 2.x the prompt carries no model: a message's selection lands on
// the SESSION first (POST /api/session/:id/model, body
// {"model":{"id","providerID"}}). The adapter must send the object
// (Provider-authoritative split rules per #913 round-5), or skip the
// model set entirely for unexpressible shapes — never a bare ID, never
// a string.
func TestAdapter_Send_ModelReferenceForm(t *testing.T) {
	// sendAndInspect returns the model-set body's "model" value, or nil
	// when the send skipped the model route.
	sendAndInspect := func(t *testing.T, opts session.SendOpts) map[string]any {
		t.Helper()
		srv := newFakeOpencode(t)
		srv.register("POST", "/api/session/ses_1/model", ``, http.StatusNoContent)
		srv.register("POST", "/api/session/ses_1/prompt", `{"data":{"id":"msg_u","sessionID":"ses_1"}}`, 0)
		srv.register("GET", "/api/session/ses_1/message", `{"data":[`+
			`{"id":"msg_1","type":"assistant","time":{"created":2,"completed":3},"content":[{"type":"text","id":"pt_1","text":"ok"}],"finish":"stop"},`+
			`{"id":"msg_u","type":"user","time":{"created":1},"text":"hi"}`+
			`],"cursor":{"next":null}}`, 0)

		a := newTestAdapter(t, srv.Server)
		_, err := a.Send(context.Background(), "u-1", "ws-1", "ses_1", "hi", opts)
		require.NoError(t, err)

		var prompt map[string]any
		require.NoError(t, json.Unmarshal(srv.bodies["POST /api/session/ses_1/prompt"], &prompt))
		_, promptModel := prompt["model"]
		require.False(t, promptModel, "the 2.x prompt schema carries no model — the selection rides the session route")

		raw, called := srv.bodies["POST /api/session/ses_1/model"]
		if !called {
			return nil
		}
		var sent map[string]any
		require.NoError(t, json.Unmarshal(raw, &sent))
		// Schema-shape guard: model is an object with EXACTLY
		// id+providerID, both non-empty strings. Fails on any
		// regression to the string form — the failure mode that let
		// #909 ship.
		m, ok := sent["model"].(map[string]any)
		require.True(t, ok, "model must be the OBJECT wire form ({id, providerID}) — a string fails the schema decode")
		require.Len(t, m, 2, "exactly id+providerID")
		mid, midOK := m["id"].(string)
		prov, provOK := m["providerID"].(string)
		require.True(t, midOK && provOK, "id+providerID are required strings")
		require.NotEmpty(t, mid, "empty model id is the incident parse shape (<bare>/.)")
		require.NotEmpty(t, prov, "empty providerID routes nowhere")
		return m
	}

	modelObj := func(t *testing.T, m map[string]any) (modelID, providerID string) {
		t.Helper()
		require.NotNil(t, m, "expressible override must set the session model")
		return m["id"].(string), m["providerID"].(string)
	}

	t.Run("provider and id form the object", func(t *testing.T) {
		mid, prov := modelObj(t, sendAndInspect(t, session.SendOpts{Model: &session.ModelRef{ID: "glm-5.3", Provider: "thekaocloud"}}))
		assert.Equal(t, "glm-5.3", mid)
		assert.Equal(t, "thekaocloud", prov)
	})

	t.Run("provider-less slashed id splits first segment", func(t *testing.T) {
		// opencode's own routing rule (proven by the 2026-08-16
		// incident): the FIRST '/' separates provider from model.
		mid, prov := modelObj(t, sendAndInspect(t, session.SendOpts{Model: &session.ModelRef{ID: "thekaocloud/glm-5.3"}}))
		assert.Equal(t, "glm-5.3", mid)
		assert.Equal(t, "thekaocloud", prov)
	})

	t.Run("slash-bearing id with provider is never double-prefixed", func(t *testing.T) {
		// PR #909 review round: Provider="x" + ID="x/y" previously
		// produced "x/x/y" — a guaranteed per-prompt failure reachable
		// via hand-crafted /prompt bodies.
		mid, prov := modelObj(t, sendAndInspect(t, session.SendOpts{Model: &session.ModelRef{ID: "thekaocloud/glm-5.3", Provider: "thekaocloud"}}))
		assert.Equal(t, "glm-5.3", mid)
		assert.Equal(t, "thekaocloud", prov,
			"a slash-bearing ID already carrying the authoritative prefix is stripped, never re-prefixed")
	})

	t.Run("provider is authoritative for the frontend double form", func(t *testing.T) {
		// Round 5: the frontend sends the advertised (slashed) catalog ID
		// plus the routing providerID. Provider is authoritative: the
		// vendor namespace ("anthropic") must land in the model id, never
		// in providerID — opencode would otherwise route via a
		// nonexistent provider.
		mid, prov := modelObj(t, sendAndInspect(t, session.SendOpts{Model: &session.ModelRef{ID: "anthropic/claude-sonnet-4.5", Provider: "openrouter"}}))
		assert.Equal(t, "anthropic/claude-sonnet-4.5", mid,
			"the advertised slashed catalog ID is the model id verbatim")
		assert.Equal(t, "openrouter", prov,
			"the explicit routing provider prefixes routing; the vendor namespace is never the provider")
	})

	for _, tc := range []struct {
		name string
		ref  *session.ModelRef
		why  string
	}{
		{"bare id without provider is omitted", &session.ModelRef{ID: "glm-5.3"},
			"a bare ID cannot be expressed in opencode form and must be omitted so the session default applies"},
		// "a/" is the 2026-08-16 incident's own parse shape: provider "a"
		// with an empty model id.
		{"empty tail without provider is omitted", &session.ModelRef{ID: "thekaocloud/"}, "an empty-tail ID is unexpressible"},
		// "a/b/" splits at the first "/" into model id "b/" — a
		// degenerate empty tail again.
		{"provider-less multi-segment empty tail is omitted", &session.ModelRef{ID: "thekaocloud/glm/"},
			"a trailing slash leaves a degenerate empty model id after the split — omit"},
		{"empty tail with matching provider is omitted", &session.ModelRef{ID: "thekaocloud/", Provider: "thekaocloud"},
			"provider + empty tail leaves no model id — omit"},
		// TrimPrefix("x/","y/") does not match, so the degenerate empty
		// model id would otherwise be forwarded verbatim.
		{"empty tail with non-matching provider is omitted", &session.ModelRef{ID: "thekaocloud/", Provider: "openrouter"},
			"any empty-tail ID is unexpressible, even with a non-matching provider"},
		{"no model sends no model key", nil, "no selection, no session model set"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Nil(t, sendAndInspect(t, session.SendOpts{Model: tc.ref}), tc.why)
		})
	}
}

// --- ContextUsageFromEvent (epic 65 S3: live context occupancy) ---

func TestAdapterContextUsageFromEvent(t *testing.T) {
	a := NewAdapter(nil, nil, zap.NewNop())

	t.Run("step-finish part event maps to prompt occupancy", func(t *testing.T) {
		raw := `{"id":"evt1","type":"message.part.updated.1","properties":{"sessionID":"ses_a","part":{"type":"step-finish","reason":"tool-calls","cost":0,"tokens":{"total":3950,"input":2310,"output":285,"reasoning":75,"cache":{"read":1280,"write":0}}}}}`
		sid, usage, ok := a.ContextUsageFromEvent("message.part.updated.1", raw)
		assert.True(t, ok)
		assert.Equal(t, "ses_a", sid)
		require.NotNil(t, usage)
		assert.Equal(t, int64(2310+1280+0), usage.Used, "Used = input + cache.read + cache.write")
		assert.Zero(t, usage.Window, "Window comes from ListAvailableModels, not usage events")
	})

	t.Run("legacy step.ended event still decodes (mixed fleet)", func(t *testing.T) {
		raw := `{"type":"session.next.step.ended","properties":{"sessionID":"ses_old","tokens":{"input":800,"output":400,"reasoning":100,"cache":{"read":200,"write":50}}}}`
		sid, usage, ok := a.ContextUsageFromEvent("session.next.step.ended", raw)
		assert.True(t, ok)
		assert.Equal(t, "ses_old", sid)
		require.NotNil(t, usage)
		assert.Equal(t, int64(1050), usage.Used)
	})

	t.Run("text part events carry no usage", func(t *testing.T) {
		raw := `{"id":"evt1","type":"message.part.updated.1","properties":{"sessionID":"ses_a","part":{"type":"text","text":"hi"}}}`
		_, _, ok := a.ContextUsageFromEvent("message.part.updated.1", raw)
		assert.False(t, ok)
	})

	t.Run("delta events are not usage", func(t *testing.T) {
		raw := `{"type":"message.part.delta","properties":{"sessionID":"ses_a","part":{"type":"text"}}}`
		_, _, ok := a.ContextUsageFromEvent("message.part.delta", raw)
		assert.False(t, ok)
	})

	t.Run("step-finish without tokens is drift, not usage", func(t *testing.T) {
		raw := `{"id":"evt1","type":"message.part.updated.1","properties":{"sessionID":"ses_a","part":{"type":"step-finish"}}}`
		_, _, ok := a.ContextUsageFromEvent("message.part.updated.1", raw)
		assert.False(t, ok, "claims-usage-but-undecodable must surface as ok=false (logged as drift)")
	})

	t.Run("golden fixture step-finish events all decode", func(t *testing.T) {
		for _, fixture := range []string{
			"testdata/sse_events_1_18_10_live.jsonl",
			"testdata/event_store_1_18_10.jsonl",
			"testdata/sse_events_1_18_15_live.jsonl",
			"testdata/event_store_1_18_15.jsonl",
			"testdata/sse_events_1_19_5_live.jsonl",
			"testdata/event_store_1_19_5.jsonl",
			"testdata/sse_events_1_18_35_live.jsonl",
			"testdata/event_store_1_18_35.jsonl",
		} {
			data, err := os.ReadFile(fixture)
			require.NoError(t, err)
			decoded, total := 0, 0
			for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
				var env struct {
					Type string `json:"type"`
				}
				require.NoError(t, json.Unmarshal([]byte(line), &env))
				if !strings.HasPrefix(env.Type, "message.part.updated") {
					continue
				}
				var probe struct {
					Part struct {
						Type string `json:"type"`
					} `json:"part"`
				}
				var wrapper struct {
					Properties json.RawMessage `json:"properties"`
				}
				_ = json.Unmarshal([]byte(line), &wrapper)
				if json.Unmarshal(wrapper.Properties, &probe) == nil && probe.Part.Type == "step-finish" {
					total++
					sid, usage, ok := a.ContextUsageFromEvent(env.Type, line)
					assert.True(t, ok, "%s: golden step-finish must decode: %s", fixture, line[:min(80, len(line))])
					assert.NotEmpty(t, sid)
					assert.NotNil(t, usage)
					assert.Positive(t, usage.Used)
					decoded++
				}
			}
			assert.Positive(t, decoded, "%s must contain decodable step-finish events", fixture)
			assert.Equal(t, total, decoded, "%s: every golden step-finish must decode", fixture)
		}
	})
}

// --- MeteringFromEvent (the seam's billing decode contract) ---

// --- ClientEventsFromEvent / RetryFromEvent (US-65.8 client bridge) ---

func TestAdapterClientEventsFromEvent(t *testing.T) {
	a := NewAdapter(nil, nil, zap.NewNop())

	t.Run("part delta maps to contract part.delta", func(t *testing.T) {
		raw := `{"id":"evt1","type":"message.part.delta","properties":{"sessionID":"ses_a","messageID":"msg_1","partID":"prt_1","field":"text","delta":"The"}}`
		evts := a.ClientEventsFromEvent("message.part.delta", raw)
		require.Len(t, evts, 1)
		e := evts[0]
		assert.Equal(t, session.EventPartDelta, e.Type)
		assert.Equal(t, "ses_a", e.SessionID)
		assert.Equal(t, "msg_1", e.MessageID)
		assert.Equal(t, "prt_1", e.PartID)
		assert.Equal(t, "The", e.Delta)
	})

	t.Run("part update maps to contract part.end with translated part", func(t *testing.T) {
		raw := `{"id":"evt2","type":"message.part.updated","properties":{"sessionID":"ses_a","part":{"id":"prt_2","sessionID":"ses_a","messageID":"msg_1","type":"text","text":"hello world"}}}`
		evts := a.ClientEventsFromEvent("message.part.updated", raw)
		require.Len(t, evts, 1)
		e := evts[0]
		assert.Equal(t, session.EventPartEnd, e.Type)
		assert.Equal(t, "ses_a", e.SessionID)
		assert.Equal(t, "msg_1", e.MessageID)
		assert.Equal(t, "prt_2", e.PartID)
		require.NotNil(t, e.Part)
		assert.Equal(t, session.PartText, e.Part.Type)
		assert.Equal(t, "hello world", e.Part.Text)
	})

	// Stage A's second consumer path (design 0063): a tool part through
	// the live SSE bridge must route native -> AcpToolCall -> ToolPart.
	// Without this pin the bridge could silently stop routing tools
	// through the vocabulary and nothing would notice.
	t.Run("tool part update routes through the vocabulary to part.end tool", func(t *testing.T) {
		raw := `{"id":"evt2b","type":"message.part.updated","properties":{"sessionID":"ses_a","part":{"id":"prt_2b","sessionID":"ses_a","messageID":"msg_1","type":"tool","tool":"bash","callID":"call_b1","state":{"status":"running","input":{"command":"echo hi"}}}}}`
		evts := a.ClientEventsFromEvent("message.part.updated", raw)
		require.Len(t, evts, 1)
		e := evts[0]
		assert.Equal(t, session.EventPartEnd, e.Type)
		assert.Equal(t, "prt_2b", e.PartID)
		require.NotNil(t, e.Part)
		assert.Equal(t, session.PartTool, e.Part.Type)
		require.NotNil(t, e.Part.Tool)
		assert.Equal(t, "bash", e.Part.Tool.Name)
		assert.Equal(t, "call_b1", e.Part.Tool.CallID)
		assert.Equal(t, session.ToolStatusRunning, e.Part.Tool.State.Status)
		assert.JSONEq(t, `{"command":"echo hi"}`, string(e.Part.Tool.Input))
	})

	t.Run("tool part update with malformed properties yields no event", func(t *testing.T) {
		raw := `{"id":"evt2c","type":"message.part.updated","properties":{"part":"not-an-object"}}`
		assert.Empty(t, a.ClientEventsFromEvent("message.part.updated", raw))
	})

	t.Run("tool part update with null tool yields no tool part", func(t *testing.T) {
		raw := `{"id":"evt2d","type":"message.part.updated","properties":{"sessionID":"ses_a","part":{"id":"prt_2d","sessionID":"ses_a","messageID":"msg_1","type":"tool","tool":null}}}`
		assert.Empty(t, a.ClientEventsFromEvent("message.part.updated", raw))
	})

	t.Run("step-finish part update yields context usage session update", func(t *testing.T) {
		raw := `{"id":"evt3","type":"message.part.updated","properties":{"sessionID":"ses_a","part":{"id":"prt_3","type":"step-finish","tokens":{"input":2310,"cache":{"read":1280,"write":0}}}}}`
		evts := a.ClientEventsFromEvent("message.part.updated", raw)
		require.Len(t, evts, 1)
		e := evts[0]
		assert.Equal(t, session.EventSessionUpdated, e.Type)
		require.NotNil(t, e.Session)
		require.NotNil(t, e.Session.ContextUsage)
		assert.Equal(t, int64(3590), e.Session.ContextUsage.Used)
	})

	t.Run("step-start part update yields nothing", func(t *testing.T) {
		raw := `{"id":"evt4","type":"message.part.updated","properties":{"sessionID":"ses_a","part":{"id":"prt_4","type":"step-start"}}}`
		assert.Empty(t, a.ClientEventsFromEvent("message.part.updated", raw))
	})

	t.Run("session.updated yields title/parent session update", func(t *testing.T) {
		raw := `{"id":"evt5","type":"session.updated","properties":{"sessionID":"ses_a","info":{"id":"ses_a","title":"New title","parentID":"ses_root"}}}`
		evts := a.ClientEventsFromEvent("session.updated", raw)
		require.Len(t, evts, 1)
		e := evts[0]
		assert.Equal(t, session.EventSessionUpdated, e.Type)
		require.NotNil(t, e.Session)
		assert.Equal(t, "ses_a", e.Session.ID)
		assert.Equal(t, "New title", e.Session.Title)
		assert.Equal(t, "ses_root", e.Session.ParentID)
		assert.Nil(t, e.Session.ContextUsage, "session.updated tokens are CUMULATIVE — never map to ContextUsage (per-step semantics)")
	})

	t.Run("error events map to contract error", func(t *testing.T) {
		raw := `{"id":"evt6","type":"session.error","properties":{"sessionID":"ses_a","error":{"name":"ContextOverflowError","data":{"message":"too long"}}}}`
		evts := a.ClientEventsFromEvent("session.error", raw)
		require.Len(t, evts, 1)
		assert.Equal(t, session.EventError, evts[0].Type)
		require.NotNil(t, evts[0].Error)
		assert.Equal(t, "ContextOverflowError", evts[0].Error.Code)
		assert.Equal(t, "too long", evts[0].Error.Message)

		raw2 := `{"id":"evt7","type":"session.next.step.failed","properties":{"sessionID":"ses_a","error":{"type":"unknown","message":"HTTP 401"}}}`
		evts2 := a.ClientEventsFromEvent("session.next.step.failed", raw2)
		require.Len(t, evts2, 1)
		assert.Equal(t, session.EventError, evts2[0].Type)
		assert.Equal(t, "HTTP 401", evts2[0].Error.Message)
	})

	t.Run("non-client events yield nothing (hot path)", func(t *testing.T) {
		for _, typ := range []string{"session.status", "server.heartbeat", "plugin.added", "file.edited"} {
			assert.Empty(t, a.ClientEventsFromEvent(typ, `{"id":"e","type":"`+typ+`","properties":{"sessionID":"s"}}`), typ)
		}
	})
}

func TestAdapterRetryFromEvent(t *testing.T) {
	a := NewAdapter(nil, nil, zap.NewNop())

	t.Run("retry status decodes", func(t *testing.T) {
		raw := `{"id":"evt8","type":"session.status","properties":{"sessionID":"ses_a","status":{"type":"retry","attempt":2,"message":"provider 429","next":1787023325114,"action":"retry"}}}`
		sid, retry, ok := a.RetryFromEvent("session.status", raw)
		require.True(t, ok)
		assert.Equal(t, "ses_a", sid)
		require.NotNil(t, retry)
		assert.Equal(t, 2, retry.Attempt)
		assert.Equal(t, "provider 429", retry.Message)
		assert.Equal(t, int64(1787023325114), retry.NextAt)
		assert.Equal(t, "retry", retry.Action)
	})

	t.Run("busy and idle are not retries", func(t *testing.T) {
		_, _, ok := a.RetryFromEvent("session.status", `{"properties":{"sessionID":"s","status":{"type":"busy"}}}`)
		assert.False(t, ok)
	})

	t.Run("other event types are not retries", func(t *testing.T) {
		_, _, ok := a.RetryFromEvent("session.updated", `{"properties":{}}`)
		assert.False(t, ok)
	})
}

// --- V2 store history (design 0052) ---

func TestGetHistory_V2StoreBranch(t *testing.T) {
	fixture, err := os.ReadFile("testdata/v2_messages_1_18_15.json")
	require.NoError(t, err)

	var served bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isV2InfoProbe(r) {
			writeV2Info(w)
			return
		}
		assert.True(t, strings.HasPrefix(r.URL.Path, "/api/session/"), "V2 branch must read the V2 endpoint, got %s", r.URL.Path)
		served = true
		w.Header().Set("Content-Type", "application/json")
		// Live-probed cursor semantics: the store ALWAYS emits a
		// non-null next cursor at the page boundary — following it
		// yields the EMPTY page (0 rows, null cursor), which is the
		// observable end of the store.
		if r.URL.Query().Get("cursor") != "" {
			_, _ = w.Write([]byte(`{"data":[],"cursor":{"next":null}}`))
			return
		}
		_, _ = w.Write(fixture)
	}))
	t.Cleanup(srv.Close)

	hostPort := srv.URL[len("http://"):]
	parts := strings.SplitN(hostPort, ":", 2)
	port, err := strconv.Atoi(parts[1])
	require.NoError(t, err)
	pw, ip := staticResolver(parts[0], testPassword)
	a := NewAdapter(pw, ip, zap.NewNop(),
		WithAdapterHTTPClient(srv.Client()),
		WithAdapterPort(port),
	)
	// #1314: the V2 store read
	av2 := newV2StoreReader(a)

	msgs, err := av2.GetHistory(context.Background(), "u-1", "ws-1", "ses_1")
	require.NoError(t, err)
	assert.True(t, served)
	require.Len(t, msgs, 6, "fixture carries 6 messages")

	// Chronological: first is the OLDEST (user), last the newest.
	assert.Equal(t, session.MessageUser, msgs[0].Type)
	assert.Equal(t, "v2 fixture message one", msgs[0].Parts[0].Text)
	assert.Equal(t, session.MessageAssistant, msgs[len(msgs)-1].Type)

	// Limit slices the NEWEST N (V1 GetHistoryPage semantics).
	paged, err := av2.GetHistoryPage(context.Background(), "u-1", "ws-1", "ses_1", 2)
	require.NoError(t, err)
	require.Len(t, paged, 2)
	assert.Equal(t, session.MessageAssistant, paged[0].Type, "oldest-first within the newest-2 page")
}

func TestAdapter_RejectInput_PrefixAware(t *testing.T) {
	// r8 (re-based on the 2.x id vocabulary): both legs are the
	// reachable stranding cases r6 enumerated. A frm_ id probes ONLY
	// the form surface; a per_ id ONLY the permission surface — a
	// cross-kind probe is never made.
	srv := newFakeOpencode(t)
	srv.register("GET", "/api/form", `{"location":{"directory":"/ws"},"data":[]}`, 0)
	srv.register("GET", "/api/permission/request", pendingPermissionListV2("per_live1"), 0)
	srv.register("POST", "/api/session/ses_1/permission/per_live1/reply", ``, http.StatusNoContent)

	a := newTestAdapter(t, srv.Server)

	// Leg 1 — dead frm_ reject: the form's absence from the pending
	// list is the absence signal; the permission surface must never be
	// probed for a form id.
	err := a.RejectInput(context.Background(), "", "ws", "frm_dead1")
	require.Error(t, err, "dead frm_ reject must surface the absence signal")
	assert.Contains(t, err.Error(), "not pending")
	assert.NotContains(t, srv.requests, "GET /api/permission/request", "a frm_ id must never probe cross-kind")

	// Leg 2 — live per_ dismiss: the permission reply must carry the
	// reject and succeed, without a form probe.
	srv.requests = nil
	require.NoError(t, a.RejectInput(context.Background(), "", "ws", "per_live1"),
		"per_ dismiss must reach the permission reply")
	assert.Equal(t, []string{"GET /api/permission/request", "POST /api/session/ses_1/permission/per_live1/reply"}, srv.requests)
	assert.JSONEq(t, `{"decision":"reject"}`, string(srv.bodies["POST /api/session/ses_1/permission/per_live1/reply"]))
}

// 4a r10/r11: the transport corner — a frm_ id whose form probe fails
// at the TRANSPORT level surfaces that error as-is and never attempts
// the cross-kind permission surface (which would mask it).
func TestAdapter_RejectInput_TransportErrorSurfaces_FormID(t *testing.T) {
	permCalls := 0
	srv := httptest.NewServer(withV2Info(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/permission") {
			permCalls++
		}
		w.WriteHeader(http.StatusNoContent)
	})))
	t.Cleanup(srv.Close)

	base := srv.Client().Transport
	rt := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		if strings.Contains(req.URL.Path, "/form") {
			return nil, errors.New("connection reset by peer (injected)")
		}
		return base.RoundTrip(req)
	})
	client := &http.Client{Transport: rt}

	hostPort := srv.URL[len("http://"):]
	parts := strings.SplitN(hostPort, ":", 2)
	port, err := strconv.Atoi(parts[1])
	require.NoError(t, err)
	pw, ip := staticResolver(parts[0], testPassword)
	a := NewAdapter(pw, ip, zap.NewNop(),
		WithAdapterHTTPClient(client),
		WithAdapterPort(port),
	)

	err = a.RejectInput(context.Background(), "u-1", "ws-1", "frm_transport1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "connection reset by peer",
		"the transport error surfaces as-is, not a cross-kind verdict")
	assert.Zero(t, permCalls, "a frm_ id must never reach the permission surface, even on transport failure")
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// TestAdapter_ListPending_WireDriftCorruption (leg-10, epic-71 /
// leg10-pins, #1312 — r4 finding 1: the pending helpers swallowed every
// corruption mode into (empty, nil), fabricating the "no pending input"
// verdict the fail-closed dismiss path treats as positive death
// evidence). A corrupted 200 must surface ErrPendingUnavailable —
// "pending set unknown", never authoritative empty. 404 stays the
// documented authoritative-empty (endpoint not implemented).
func TestAdapter_ListPending_WireDriftCorruption(t *testing.T) {
	corrupt := map[string]string{
		"invalid_json":     `{"data":[{"id":"frm_1","sessionID":"ses_1","ti`,
		"trailing_garbage": `{"data":[]}garbage-bytes`,
		"empty_body":       ``,
		"html_error_page":  `<html><body>502 Bad Gateway</body></html>`,
	}
	for name, formBody := range corrupt {
		t.Run(name, func(t *testing.T) {
			srv := newFakeOpencode(t)
			srv.register("GET", "/api/form", formBody, 0)
			srv.register("GET", "/api/permission/request", `{"data":[]}`, 0)
			a := newTestAdapter(t, srv.Server)

			pending, err := a.ListPending(context.Background(), "u-1", "ws-1", "ses_1")
			require.Error(t, err, "a corrupted pending-inputs 200 must never read as authoritative empty")
			assert.ErrorIs(t, err, ErrPendingUnavailable)
			assert.Empty(t, pending)
			assert.Contains(t, srv.requests, "GET /api/form", "the failure is the parse's, not the resolve's")
		})
	}
}

// Item-level drift: a valid JSON list whose entries fail the dialect
// shape guard (missing id) is drift, not absence — same philosophy as
// fetchListStrict.
func TestAdapter_ListPending_ItemDriftErrors(t *testing.T) {
	srv := newFakeOpencode(t)
	srv.register("GET", "/api/form", `{"data":[{"sessionID":"ses_1"},{"sessionID":"ses_1"}]}`, 0)
	srv.register("GET", "/api/permission/request", `{"data":[]}`, 0)
	a := newTestAdapter(t, srv.Server)

	pending, err := a.ListPending(context.Background(), "u-1", "ws-1", "ses_1")
	require.Error(t, err, "shape-drifted items must not silently vanish from the pending set")
	assert.ErrorIs(t, err, ErrPendingUnavailable)
	assert.Empty(t, pending)
	assert.Contains(t, err.Error(), "drift")
}
