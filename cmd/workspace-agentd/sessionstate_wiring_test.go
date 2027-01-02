package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// #1288: the admission seam uses the TUI's delivery semantics — "steer".
// "queue" on the pinned opencode 1.18.10 never drains (#755: messages
// vanished; the API's adapter path abandoned it for the same reason) and
// the #1288 incident ran on queue-mode admission. A regression to "queue"
// must fail here first.
func TestOpencodeAdmitter_UsesV1MessagePath(t *testing.T) {
	// #1313: V1 message path, not V2 steer. The V2 session runner on
	// opencode 1.18.15 does NOT include MCP tools in the model's function
	// definitions — every platform-delivered message through V2 silently
	// lost workspace tools. V1 is the HTTP surface that matches the TUI's
	// behavior (the TUI calls the session runner directly).
	var gotPath string
	var gotBodyType string
	var gotMessageID any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if _, ok := body["parts"]; ok {
			gotBodyType = "parts"
		}
		if _, ok := body["delivery"]; ok {
			gotBodyType = "V2_SHAPE"
		}
		gotMessageID = body["messageID"]
		_, _ = w.Write([]byte(`{"info":{"id":"msg_x"}}`))
	}))
	defer srv.Close()
	orig := agentAddrAtomic.Load()
	defer agentAddrAtomic.Store(orig)
	agentAddrAtomic.Store(srv.URL)

	a := opencodeAdmitter{password: "pw"}
	id, err := a.Admit(context.Background(), "ses_1", "msg_ob_w1", "hello", "", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if id != "msg_x" {
		t.Fatalf("messageID roundtrip: %q", id)
	}
	// S2 (#1315): the entry-derived dedupe key MUST ride the POST body —
	// the pinned harness uses it verbatim as the user message's store ID
	// and upserts on collision, so dropping the field reopens the 16-copy
	// class (every re-POST an unconditional transcript append).
	if gotMessageID != "msg_ob_w1" {
		t.Fatalf("body messageID = %v — the entry dedupe key must ride the V1 POST body (S2)", gotMessageID)
	}
	if gotPath != "/session/ses_1/message" {
		t.Fatalf("path = %q — must be the V1 message endpoint, not V2 prompt (#1313)", gotPath)
	}
	if gotBodyType != "parts" {
		t.Fatalf("body shape = %q — must be parts-based V1, not V2 prompt/delivery (#1313)", gotBodyType)
	}
}

// #1292b: a model ref makes Admit POST the session-model FIRST (the V2
// prompt endpoint strips per-prompt overrides — verified live), with the
// object wire form; provider/id refs split; a rejected model fails the
// admission closed.
func TestOpencodeAdmitter_SetsSessionModelBeforeSteer(t *testing.T) {
	var order []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch r.URL.Path {
		case "/api/session/ses_1/model":
			order = append(order, "model:"+mustJSON(t, body))
			w.WriteHeader(200)
		case "/session/ses_1/message":
			order = append(order, "prompt")
			_, _ = w.Write([]byte(`{"info":{"id":"msg_x"}}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	orig := agentAddrAtomic.Load()
	defer agentAddrAtomic.Store(orig)
	agentAddrAtomic.Store(srv.URL)

	a := opencodeAdmitter{password: "pw"}
	id, err := a.Admit(context.Background(), "ses_1", "msg_ob_w1", "hello", "thekaocloud/glm-5.3", time.Time{})
	if err != nil || id != "msg_x" {
		t.Fatalf("admit: %v %q", err, id)
	}
	if len(order) != 2 || order[0] == "prompt" {
		t.Fatalf("model must be set BEFORE the prompt: %v", order)
	}
	if !strings.Contains(order[0], `"providerID":"thekaocloud"`) || !strings.Contains(order[0], `"id":"glm-5.3"`) {
		t.Fatalf("model wire form wrong: %s", order[0])
	}
}

func TestOpencodeAdmitter_ModelSetFailureFailsClosed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/session/ses_1/model" {
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"error":"unknown model"}`))
			return
		}
		t.Errorf("the prompt must never fire when the model set fails")
	}))
	defer srv.Close()
	orig := agentAddrAtomic.Load()
	defer agentAddrAtomic.Store(orig)
	agentAddrAtomic.Store(srv.URL)

	a := opencodeAdmitter{password: "pw"}
	if _, err := a.Admit(context.Background(), "ses_1", "msg_ob_w1", "hello", "bogus-model", time.Time{}); err == nil {
		t.Fatal("a rejected model must fail the admission loudly, not run the session default")
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, _ := json.Marshal(v)
	return string(b)
}

// TestOpencodeStoreReader_PendingInputsStrict (r5 missing test 5): the
// production strict seam — every non-clean read is an error (503, 404,
// malformed body, non-array body); a clean 200 maps the asks.
func TestOpencodeStoreReader_PendingInputsStrict(t *testing.T) {
	tests := []struct {
		name    string
		handler http.HandlerFunc
		wantErr bool
	}{
		{"clean 200 maps asks", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if strings.HasSuffix(r.URL.Path, "/question") {
				_, _ = w.Write([]byte(`[{"id":"que_1","sessionID":"s1","title":"Proceed?","options":["yes"]}]`))
				return
			}
			_, _ = w.Write([]byte(`[]`))
		}, false},
		{"503 is an error", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}, true},
		{"404 is an error (strict: indeterminate, not absence)", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
		}, true},
		{"malformed body is an error", func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{not json`))
		}, true},
		{"non-array body (null) is an error", func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`null`))
		}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(tt.handler)
			t.Cleanup(srv.Close)
			orig := agentAddrAtomic.Load()
			t.Cleanup(func() { agentAddrAtomic.Store(orig) })
			agentAddrAtomic.Store(srv.URL)
			rd := opencodeStoreReader{client: &OpenCodeClient{password: "pw", client: &http.Client{}}}
			got, err := rd.PendingInputs(context.Background())
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Len(t, got["s1"], 1)
			assert.Equal(t, "que_1", got["s1"][0].GetId())
		})
	}
}

// TestOpencodeStoreReader_MessagePresence_WireDriftCorruption (leg-10,
// epic-71 / leg10-pins, #1312 — r2 review reproduced this defect on
// HEAD: a valid-empty-page + garbage tail returned err=nil,
// present=false — ABSENCE PROVEN FROM DRIFT, flowing into definitive
// TurnEnded/Failed ledger transitions). The four canonical corruption
// modes must error (inconclusive), never prove absence.
func TestOpencodeStoreReader_MessagePresence_WireDriftCorruption(t *testing.T) {
	modes := []struct {
		name string
		body string
	}{
		{"invalid_json", `[{"info":{"id":"msg_1","ti`},
		{"trailing_garbage", `[]garbage-bytes`},
		{"empty_body", ``},
		{"html_error_page", `<html><body>502 Bad Gateway</body></html>`},
	}
	for _, mode := range modes {
		t.Run(mode.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(mode.body))
			}))
			t.Cleanup(srv.Close)
			orig := agentAddrAtomic.Load()
			t.Cleanup(func() { agentAddrAtomic.Store(orig) })
			agentAddrAtomic.Store(srv.URL)

			r := opencodeStoreReader{client: &OpenCodeClient{password: "pw", client: srv.Client()}}
			present, err := r.MessagePresence(context.Background(), "ses_1", []string{"msg_1"})
			require.Error(t, err, "a corrupted page must never resolve presence (drift is indeterminate, not absence)")
			assert.Empty(t, present, "no presence map — let alone an all-false one — escapes from drift")
		})
	}
}

// TestOpencodeAdmitter_WireDriftCorruption (leg-10, r2 sweep): the
// Admit ack decode (the promotion-correlation message ID) and the
// generic post decode must fail loudly on corrupted 200s — a phantom
// empty ack must never key the ledger's markAdmitted.
func TestOpencodeAdmitter_WireDriftCorruption(t *testing.T) {
	for _, mode := range []struct {
		name string
		body string
	}{
		{"invalid_json", `{"info":{"id":"msg_1`},
		{"trailing_garbage", `{"info":{"id":"msg_1"}}garbage`},
		{"empty_body", ``},
		{"html_error_page", `<html><body>502 Bad Gateway</body></html>`},
	} {
		t.Run("Admit/"+mode.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// The model-set call precedes the steer; both answer clean.
				if strings.HasSuffix(r.URL.Path, "/model") {
					w.WriteHeader(http.StatusOK)
					return
				}
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(mode.body))
			}))
			t.Cleanup(srv.Close)
			orig := agentAddrAtomic.Load()
			t.Cleanup(func() { agentAddrAtomic.Store(orig) })
			agentAddrAtomic.Store(srv.URL)

			a := opencodeAdmitter{password: "pw"}
			id, err := a.Admit(context.Background(), "ses_1", "msg_1", "hello", "", time.Time{})
			require.Error(t, err, "a corrupted ack must never admit")
			assert.Empty(t, id, "no phantom message ID escapes the admitter")
		})
		t.Run("post/"+mode.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(mode.body))
			}))
			t.Cleanup(srv.Close)
			orig := agentAddrAtomic.Load()
			t.Cleanup(func() { agentAddrAtomic.Store(orig) })
			agentAddrAtomic.Store(srv.URL)

			a := opencodeAdmitter{password: "pw"}
			var out struct {
				ID string `json:"id"`
			}
			err := a.post(context.Background(), "/session/ses_1", map[string]any{}, &out)
			require.Error(t, err, "a corrupted 200 must never decode as a posted payload")
		})
	}
}

// TestOpencodeStoreReader_SessionStates_WireDriftCorruption (leg-10,
// epic-71 / leg10-pins, #1312 — r3 review reproduced this on HEAD: a
// corrupted 200 on /question or /permission rode silently into
// SessionStates as err=nil, PendingInputs empty — phantom-empty
// pending inputs on the authority/reseed path). The documented
// authoritative-empty contract covers 404/conn-refused ONLY (opencode
// versions without the endpoints never had questions); a 200 carrying
// drift is indeterminate and must error.
func TestOpencodeStoreReader_SessionStates_WireDriftCorruption(t *testing.T) {
	corrupt := map[string]string{
		"invalid_json":     `[{"id":"que_1","sessionID":"ses_1","ti`,
		"trailing_garbage": `[]garbage-bytes`,
		"empty_body":       ``,
		"html_error_page":  `<html><body>502 Bad Gateway</body></html>`,
	}
	for name, questionBody := range corrupt {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/session":
					_, _ = w.Write([]byte(`[{"id":"ses_1","title":"t","status":"idle"}]`))
				case "/question":
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(questionBody))
				default:
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(`[]`))
				}
			}))
			t.Cleanup(srv.Close)
			orig := agentAddrAtomic.Load()
			t.Cleanup(func() { agentAddrAtomic.Store(orig) })
			agentAddrAtomic.Store(srv.URL)

			r := opencodeStoreReader{client: &OpenCodeClient{password: "pw", client: srv.Client()}}
			seeds, err := r.SessionStates(context.Background())
			require.Error(t, err, "a corrupted pending-inputs 200 must never read as authoritative-empty (drift is indeterminate)")
			assert.Empty(t, seeds)
		})
	}
}

// TestOpencodeStoreReader_SessionStates_ItemDriftErrors (leg-10, r4
// finding 2 — reproduced by the reviewer: a valid array whose items all
// fail the dialect shape guard yielded err=nil, PendingInputs=0): item
// drift is indeterminate, never authoritative-empty.
func TestOpencodeStoreReader_SessionStates_ItemDriftErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/session":
			_, _ = w.Write([]byte(`[{"id":"ses_1","title":"t","status":"idle"}]`))
		case "/question":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[{"sessionID":"ses_1"},{"sessionID":"ses_1"}]`))
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	t.Cleanup(srv.Close)
	orig := agentAddrAtomic.Load()
	t.Cleanup(func() { agentAddrAtomic.Store(orig) })
	agentAddrAtomic.Store(srv.URL)

	r := opencodeStoreReader{client: &OpenCodeClient{password: "pw", client: srv.Client()}}
	seeds, err := r.SessionStates(context.Background())
	require.Error(t, err, "shape-drifted pending items must never read as authoritative-empty")
	assert.Empty(t, seeds)
}

// The boot contract this file documents: 404 on the pending endpoints
// (opencode version without them) is authoritative-empty, not an error.
func TestOpencodeStoreReader_SessionStates_404IsAuthoritativeEmpty(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/session":
			_, _ = w.Write([]byte(`{"data":[{"id":"ses_1","title":"t"}],"cursor":{"previous":null,"next":null}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"not found"}`))
		}
	}))
	t.Cleanup(srv.Close)
	orig := agentAddrAtomic.Load()
	t.Cleanup(func() { agentAddrAtomic.Store(orig) })
	agentAddrAtomic.Store(srv.URL)

	client := &OpenCodeClient{password: "pw", client: srv.Client()}
	r := opencodeStoreReader{client: client, gen: newOCAskGeneration(client)}
	seeds, err := r.SessionStates(context.Background())
	require.NoError(t, err, "404 = endpoint absent = authoritative empty (documented boot contract)")
	require.Len(t, seeds, 1)
	assert.Empty(t, seeds["ses_1"].PendingInputs)
}
