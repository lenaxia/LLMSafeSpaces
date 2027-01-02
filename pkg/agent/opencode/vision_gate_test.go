// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// wedgeBody is the exact provider-failure surface from the #1307 incident
// (verified 1:1 against the live litellm): opencode answers the message
// POST with HTTP 400 and the upstream error body, and EVERY subsequent
// turn replays the same fatal history — the permanent-wedge signature.
const wedgeBody = `{"name":"ProviderServerError","data":{"message":"Provider request failed with HTTP 400: litellm.BadRequestError: ZaiException - messages.content.type is invalid, allowed values: ['text']"}}`

// wedgeSendServer is a 2.x fake for one send: the inbox prompt answers
// status + body (a 200 admits msg_user), and the message store holds
// the turn's terminal assistant message.
func wedgeSendServer(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(withV2Info(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/prompt"):
			w.WriteHeader(status)
			if status < 400 {
				_, _ = w.Write([]byte(`{"data":{"id":"msg_user","sessionID":"ses_wedge"}}`))
				return
			}
			_, _ = w.Write([]byte(body))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/message"):
			_, _ = w.Write([]byte(`{"data":[{"id":"msg_a","type":"assistant","time":{"created":2,"completed":3},"content":[{"type":"text","id":"p1","text":"ok"}],"finish":"stop"}],"cursor":{"next":null}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})))
	t.Cleanup(srv.Close)
	return srv
}

func TestAdapterSend_ClassifiesTextOnlyWedge400(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		body       string
		wantWedges bool
	}{
		{
			name:       "incident signature",
			status:     http.StatusBadRequest,
			body:       wedgeBody,
			wantWedges: true,
		},
		{
			name:   "generic 400 is not classified",
			status: http.StatusBadRequest,
			body:   `{"name":"BadRequest","data":{"message":"Expected object | null"}}`,
		},
		{
			name:   "500 is not classified",
			status: http.StatusInternalServerError,
			body:   wedgeBody,
		},
		{
			name:   "200 does not classify",
			status: http.StatusOK,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := newTestAdapter(t, wedgeSendServer(t, tt.status, tt.body))

			_, err := a.Send(context.Background(), "", "ws-1", "ses_wedge", "hello", session.SendOpts{})
			if tt.status < 400 {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			require.ErrorIs(t, err, agent.ErrHTTPStatus, "definitive-rejection classification must be preserved")
			if tt.wantWedges {
				require.ErrorIs(t, err, agent.ErrImageInTextOnlyHistory, "wedge 400 must classify as image-in-text-only-history")
			} else {
				require.NotErrorIs(t, err, agent.ErrImageInTextOnlyHistory, "non-wedge failures must not classify")
			}
		})
	}
}

// TestAdapterSend_WedgeErrorMessageActionable pins the user-facing error
// text: it must name the cause (image in history, text-only model) so the
// raw provider body is not the only signal.
func TestAdapterSend_WedgeErrorMessageActionable(t *testing.T) {
	a := newTestAdapter(t, wedgeSendServer(t, http.StatusBadRequest, wedgeBody))

	_, err := a.Send(context.Background(), "", "ws-1", "ses_wedge", "hello", session.SendOpts{})
	require.Error(t, err)
	lowered := strings.ToLower(err.Error())
	require.Contains(t, lowered, "image")
	require.Contains(t, lowered, "text-only")
}

// TestAdapterSendAsync_ClassifiesTextOnlyWedge400 pins the same
// classification on the async prompt path.
func TestAdapterSendAsync_ClassifiesTextOnlyWedge400(t *testing.T) {
	a := newTestAdapter(t, wedgeSendServer(t, http.StatusBadRequest, wedgeBody))

	_, err := a.SendAsync(context.Background(), "", "ws-1", "ses_wedge", "hello", session.SendOpts{})
	require.Error(t, err)
	require.ErrorIs(t, err, agent.ErrImageInTextOnlyHistory)
}

// --- #1307 read-time repair (the #1374 pattern: strict failure semantics) ---

// historyWithImage is the incident transcript shape on the 2.x store:
// an assistant turn whose content carries the read tool's PNG as a
// file part (mime + data URL). No model attribution rides the
// transcript — the session ROW is the model source under test.
const historyWithImage = `{"data":[
	{"id":"msg_img2","type":"assistant","time":{"created":1786374885800},"content":[
		{"type":"text","id":"c1","text":"Here is what the screenshot shows."},
		{"type":"file","id":"c2","mime":"image/png","filename":"shot.png","url":"data:image/png;base64,aVBORw0KGgo="}
	],"finish":"stop"},
	{"id":"msg_img","type":"user","time":{"created":1786374881330},"text":"read the screenshot"}
],"cursor":{"next":null}}`

const sessionGLM = `{"data":{"id":"ses_wedge","title":"w","model":{"id":"glm-5.3","providerID":"thekao"},"time":{"created":1,"updated":2}}}`

func registerWedgeFlow(f *fakeOpencode, catalogBody string, catalogStatus int) {
	f.register("GET", "/api/session/ses_wedge/message", historyWithImage, 200)
	f.register("GET", "/api/session/ses_wedge", sessionGLM, 200)
	f.register("GET", "/api/model", catalogBody, catalogStatus)
}

// wedgeCatalog renders the 2.x catalog (GET /api/model) for the
// session's model with the given capabilities JSON ("" = none).
func wedgeCatalog(capabilities string) string {
	entry := `{"id":"thekao/glm-5.3","modelID":"glm-5.3","providerID":"thekao","limit":{"context":1000}`
	if capabilities != "" {
		entry += `,"capabilities":` + capabilities
	}
	return `{"location":{"directory":"/ws"},"data":[` + entry + `}]}`
}

var (
	providersTextOnly = wedgeCatalog(`{"input":["text"]}`)
	providersVision   = wedgeCatalog(`{"input":["text","image"]}`)
	providersNoCap    = wedgeCatalog("")
)

func requireDowngradedImagePart(t *testing.T, msgs []session.Message) {
	t.Helper()
	found := false
	for _, m := range msgs {
		for _, p := range m.Parts {
			if p.Custom != nil && p.Custom.Kind == "file" {
				data := string(p.Custom.Data)
				require.Contains(t, data, "image/png", "file part keeps its mime metadata")
				require.Contains(t, data, "shot.png", "file part keeps its filename")
				require.Contains(t, data, "omitted", "downgrade must be an explicit omission notice")
				require.NotContains(t, data, "base64", "no image bytes on the wire")
				found = true
			}
		}
	}
	require.True(t, found, "served page must keep an honest file-part record")
}

func requireUndowngradedImagePart(t *testing.T, msgs []session.Message) {
	t.Helper()
	for _, m := range msgs {
		for _, p := range m.Parts {
			if p.Custom != nil && p.Custom.Kind == "file" {
				require.NotContains(t, string(p.Custom.Data), "omitted", "no downgrade may occur on this path")
			}
		}
	}
}

// historyMinimalFilePart is the incident's EXACT minimal shape: a file
// part with a data-URL uri and NO mime field — detection must derive the
// image mime from the URL, not rely on a declared mime.
const historyMinimalFilePart = `{"data":[{"id":"msg_min","type":"assistant","time":{"created":1786374881330},"content":[
	{"type":"file","id":"c1","uri":"data:image/png;base64,aVBORw0KGgo="}
],"finish":"stop"}],"cursor":{"next":null}}`

func TestGetHistory_Repair_MinimalFilePartShapeDerivedFromURI(t *testing.T) {
	f := newFakeOpencode(t)
	f.register("GET", "/api/session/ses_wedge/message", historyMinimalFilePart, 200)
	f.register("GET", "/api/session/ses_wedge", sessionGLM, 200)
	f.register("GET", "/api/model", providersTextOnly, 200)
	a := newTestAdapter(t, f.Server)

	msgs, err := a.GetHistory(context.Background(), "", "ws-1", "ses_wedge")
	require.NoError(t, err)
	found := false
	for _, p := range msgs[0].Parts {
		if p.Custom != nil && p.Custom.Kind == "file" {
			found = true
			require.Contains(t, string(p.Custom.Data), "image/png", "mime derived from the data URL")
			require.Contains(t, string(p.Custom.Data), "omitted", "derived image part is downgraded for a text-only model")
		}
	}
	require.True(t, found)
}

// TestStripImageDataURLs pins the MCP session_read surface (r1 finding
// 3): the raw opencode message array must never carry image data URLs —
// image-bearing dicts keep their metadata and gain an explicit omission
// marker, everything else is byte-preserving.
func TestStripImageDataURLs(t *testing.T) {
	raw := []byte(`[{"info":{"id":"m1","role":"user"},"parts":[
		{"type":"text","text":"read the screenshot"},
		{"type":"file","mime":"image/png","filename":"shot.png","url":"data:image/png;base64,aVBORw0KGgo="},
		{"type":"file","uri":"data:image/jpeg;base64,aGVsbG8="}
	]},
	{"info":{"id":"m2","role":"assistant"},"parts":[
		{"type":"tool","tool":"read","state":{"status":"completed","structured":{"parts":[{"type":"file","mime":"image/png","uri":"data:image/png;base64,aVBORw0KGgo="}]}}}
	]}]`)

	out := string(StripImageDataURLs(raw))
	require.NotContains(t, out, "base64", "no image bytes on the MCP surface")
	require.NotContains(t, out, "data:image", "no data URLs on the MCP surface")
	require.Contains(t, out, "image/png", "mime metadata preserved")
	require.Contains(t, out, "shot.png", "filename metadata preserved")
	require.Contains(t, out, "imageOmitted", "explicit omission marker")
	require.Contains(t, out, "read the screenshot", "non-image content untouched")

	// Non-image JSON round-trips byte-identically.
	plain := []byte(`[{"info":{"id":"m","role":"user"},"parts":[{"type":"text","text":"hi"}]}]`)
	require.JSONEq(t, string(plain), string(StripImageDataURLs(plain)))
}

// TestGetHistory_Repair_PartialCapabilitiesBlocksStayUnknown is the r1
// finding-1 regression on the 2.x catalog: a PARTIAL capabilities
// block (no input modality list) is UNKNOWN capability — flattening it
// to known-text-only would strip images from possibly-vision models.
func TestGetHistory_Repair_PartialCapabilitiesBlocksStayUnknown(t *testing.T) {
	shapes := []string{
		wedgeCatalog(`{}`),
		wedgeCatalog(`{"tools":true,"output":["text"]}`),
	}
	for _, providers := range shapes {
		f := newFakeOpencode(t)
		registerWedgeFlow(f, providers, 200)
		a := newTestAdapter(t, f.Server)

		msgs, err := a.GetHistory(context.Background(), "", "ws-1", "ses_wedge")
		require.NoError(t, err)
		requireUndowngradedImagePart(t, msgs)
	}
}

func TestGetHistory_Repair_TextOnlyModelDowngrades(t *testing.T) {
	f := newFakeOpencode(t)
	registerWedgeFlow(f, providersTextOnly, 200)
	a := newTestAdapter(t, f.Server)

	msgs, err := a.GetHistory(context.Background(), "", "ws-1", "ses_wedge")
	require.NoError(t, err)
	requireDowngradedImagePart(t, msgs)
	require.Contains(t, f.requests, "GET /api/session/ses_wedge", "session model must be resolved")
	require.Contains(t, f.requests, "GET /api/model", "capability must be resolved")
}

func TestGetHistory_Repair_VisionModelNoDowngrade(t *testing.T) {
	f := newFakeOpencode(t)
	registerWedgeFlow(f, providersVision, 200)
	a := newTestAdapter(t, f.Server)

	msgs, err := a.GetHistory(context.Background(), "", "ws-1", "ses_wedge")
	require.NoError(t, err)
	requireUndowngradedImagePart(t, msgs)
}

// TestGetHistory_Repair_SessionFetchFailureLeavesTranscriptUntouched: a
// failure resolving the session model (the row read fails and the
// transcript carries no model attribution) must never read as
// "text-only" — render as-is (the #1310 lesson carried into #1374's
// STRICT failure semantics).
func TestGetHistory_Repair_SessionFetchFailureLeavesTranscriptUntouched(t *testing.T) {
	f := newFakeOpencode(t)
	f.register("GET", "/api/session/ses_wedge/message", historyWithImage, 200)
	f.register("GET", "/api/session/ses_wedge", `{"error":"boom"}`, 500)
	f.register("GET", "/api/model", providersTextOnly, 200)
	a := newTestAdapter(t, f.Server)

	msgs, err := a.GetHistory(context.Background(), "", "ws-1", "ses_wedge")
	require.NoError(t, err)
	requireUndowngradedImagePart(t, msgs)
	require.NotContains(t, f.requests, "GET /api/model", "capability must not be fetched when the model is unresolvable")
}

// TestGetHistory_Repair_CapabilityFetchFailureLeavesTranscriptUntouched:
// unknown capability (catalog unreachable) is treated as possibly-vision —
// never strips (the #1307 fail-safe direction).
func TestGetHistory_Repair_CapabilityFetchFailureLeavesTranscriptUntouched(t *testing.T) {
	f := newFakeOpencode(t)
	registerWedgeFlow(f, `{"error":"boom"}`, 500)
	a := newTestAdapter(t, f.Server)

	msgs, err := a.GetHistory(context.Background(), "", "ws-1", "ses_wedge")
	require.NoError(t, err)
	requireUndowngradedImagePart(t, msgs)
}

// TestGetHistory_Repair_CapabilityAbsentLeavesTranscriptUntouched: a
// catalog entry without capability metadata is UNKNOWN — unknown is not
// text-only.
func TestGetHistory_Repair_CapabilityAbsentLeavesTranscriptUntouched(t *testing.T) {
	f := newFakeOpencode(t)
	registerWedgeFlow(f, providersNoCap, 200)
	a := newTestAdapter(t, f.Server)

	msgs, err := a.GetHistory(context.Background(), "", "ws-1", "ses_wedge")
	require.NoError(t, err)
	requireUndowngradedImagePart(t, msgs)
}

// TestGetHistory_Repair_NoModelOnSessionLeavesTranscriptUntouched: no
// session model → nothing to gate on.
func TestGetHistory_Repair_NoModelOnSessionLeavesTranscriptUntouched(t *testing.T) {
	f := newFakeOpencode(t)
	f.register("GET", "/api/session/ses_wedge/message", historyWithImage, 200)
	f.register("GET", "/api/session/ses_wedge", `{"data":{"id":"ses_wedge","title":"w","time":{"created":1,"updated":2}}}`, 200)
	a := newTestAdapter(t, f.Server)

	msgs, err := a.GetHistory(context.Background(), "", "ws-1", "ses_wedge")
	require.NoError(t, err)
	requireUndowngradedImagePart(t, msgs)
}

// TestGetHistory_Repair_NoImagePartsMakesNoRemoteCalls: the common page
// carries no image part — the repair must not add a single request
// (the repairOrphanedRunningTools scan-first discipline).
func TestGetHistory_Repair_NoImagePartsMakesNoRemoteCalls(t *testing.T) {
	f := newFakeOpencode(t)
	// A closed turn (the idle record is newest), so the #2596 open-turn
	// liveness read does not fire either.
	f.register("GET", "/api/session/ses_plain/message", `{"data":[`+
		`{"id":"i1","type":"idle","outcome":"succeeded","time":{"created":3}},`+
		`{"id":"a1","type":"assistant","time":{"created":2,"completed":3},"content":[{"type":"text","id":"p1","text":"hello"}],"finish":"stop"},`+
		`{"id":"m1","type":"user","time":{"created":1},"text":"hi"}`+
		`],"cursor":{"next":null}}`, 200)
	a := newTestAdapter(t, f.Server)

	msgs, err := a.GetHistory(context.Background(), "", "ws-1", "ses_plain")
	require.NoError(t, err)
	require.NotEmpty(t, msgs)
	// The history read alone (the fake does not record the resolve's
	// /api/info probe) — the repair adds NOTHING (the scan-first
	// discipline this test pins).
	require.Equal(t, []string{"GET /api/session/ses_plain/message"}, f.requests)
}

// v2HistoryWithImage: the image rides both a file content part and a
// tool state.structured copy (the runbook's dual-write).
const v2HistoryWithImage = `{"data":[
	{"id":"msg_a2","type":"assistant","time":{"created":2},"model":{"id":"glm-5.3","providerID":"thekao"},"content":[
		{"type":"text","id":"c1","text":"Reading the screenshot"},
		{"type":"tool","id":"c2","name":"read","state":{"status":"completed","input":{"filePath":"shot.png"},
			"structured":{"type":"tool","parts":[{"type":"text","text":"read shot.png"},{"type":"file","mime":"image/png","filename":"shot.png","uri":"data:image/png;base64,aVBORw0KGgo="}]}}},
		{"type":"file","id":"c3","mime":"image/png","filename":"shot.png","url":"data:image/png;base64,aVBORw0KGgo="}
	]}
]}`

func TestGetHistoryV2_RepairDowngradesFileAndToolStructuredImage(t *testing.T) {
	f := newFakeOpencode(t)
	f.register("GET", "/api/session/ses_wedge/message", v2HistoryWithImage, 200)
	f.register("GET", "/api/session/ses_wedge", sessionGLM, 200)
	f.register("GET", "/api/model", providersTextOnly, 200)
	a := newTestAdapter(t, f.Server)

	msgs, err := a.GetHistory(context.Background(), "", "ws-1", "ses_wedge")
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	encoded, err := json.Marshal(msgs)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "base64", "V2 path must not leak image bytes (previously Raw rode Custom.Data verbatim)")
	require.NotContains(t, string(encoded), "data:image")

	// File content part: honest metadata + omission notice.
	sawFile, sawTool := false, false
	for _, p := range msgs[0].Parts {
		if p.Custom != nil && p.Custom.Kind == "file" {
			sawFile = true
			require.Contains(t, string(p.Custom.Data), "omitted")
			require.Contains(t, string(p.Custom.Data), "shot.png")
		}
		if p.Tool != nil && p.Tool.Name == "read" && len(p.Tool.Output) > 0 {
			sawTool = true
			out := string(p.Tool.Output)
			require.Contains(t, out, "omitted", "embedded image dict in structured output is replaced by a placeholder")
			require.Contains(t, out, "read shot.png", "non-image structured content survives")
		}
	}
	require.True(t, sawFile)
	require.True(t, sawTool)
}

// TestGetHistoryV2_FilePartStripsBlobRegardlessOfCapability: even on a
// vision-capable session the data URL never rides the platform wire.
func TestGetHistoryV2_FilePartStripsBlobRegardlessOfCapability(t *testing.T) {
	f := newFakeOpencode(t)
	f.register("GET", "/api/session/ses_wedge/message", v2HistoryWithImage, 200)
	f.register("GET", "/api/session/ses_wedge", sessionGLM, 200)
	f.register("GET", "/api/model", providersVision, 200)
	a := newTestAdapter(t, f.Server)

	msgs, err := a.GetHistory(context.Background(), "", "ws-1", "ses_wedge")
	require.NoError(t, err)
	encoded, err := json.Marshal(msgs)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "base64")
	sawFile := false
	for _, p := range msgs[0].Parts {
		if p.Custom != nil && p.Custom.Kind == "file" {
			sawFile = true
			require.Contains(t, string(p.Custom.Data), "shot.png")
			require.NotContains(t, string(p.Custom.Data), "omitted")
		}
	}
	require.True(t, sawFile)
}
