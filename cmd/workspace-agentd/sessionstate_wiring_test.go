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
		case "/api/session/ses_1/prompt":
			order = append(order, "prompt")
			_, _ = w.Write([]byte(`{"data":{"id":"msg_x"}}`))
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
// malformed body, non-enveloped body); a clean 200 maps the asks.
func TestOpencodeStoreReader_PendingInputsStrict(t *testing.T) {
	tests := []struct {
		name    string
		handler http.HandlerFunc
		wantErr bool
	}{
		{"clean 200 maps asks", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/api/form" {
				_, _ = w.Write([]byte(`{"data":[{"id":"frm_1","sessionID":"s1","title":"Proceed?","metadata":{"kind":"question"},"fields":[{"key":"q0","title":"Proceed?","type":"string","options":[{"value":"yes","label":"yes"}]}]}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"data":[]}`))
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
		{"non-enveloped body (null) is an error", func(w http.ResponseWriter, r *http.Request) {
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
			assert.Equal(t, "frm_1", got["s1"][0].GetId())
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
		{"invalid_json", `{"data":[{"id":"msg_1","ti`},
		{"trailing_garbage", `{"data":[],"cursor":{"next":null}}garbage-bytes`},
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
		{"invalid_json", `{"data":{"id":"msg_1`},
		{"trailing_garbage", `{"data":{"id":"msg_1"}}garbage`},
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
			err := a.post(context.Background(), "/api/session/ses_1/model", map[string]any{}, &out)
			require.Error(t, err, "a corrupted 200 must never decode as a posted payload")
		})
	}
}

// TestOpencodeStoreReader_SessionStates_WireDriftCorruption (leg-10,
// epic-71 / leg10-pins, #1312 — r3 review reproduced this on HEAD: a
// corrupted 200 on the question or permission list rode silently into
// SessionStates as err=nil, PendingInputs empty — phantom-empty
// pending inputs on the authority/reseed path). The documented
// authoritative-empty contract covers 404/conn-refused ONLY (opencode
// versions without the endpoints never had questions); a 200 carrying
// drift is indeterminate and must error.
func TestOpencodeStoreReader_SessionStates_WireDriftCorruption(t *testing.T) {
	corrupt := map[string]string{
		"invalid_json":     `{"data":[{"id":"frm_1","sessionID":"ses_1","ti`,
		"trailing_garbage": `{"data":[]}garbage-bytes`,
		"empty_body":       ``,
		"html_error_page":  `<html><body>502 Bad Gateway</body></html>`,
	}
	for name, questionBody := range corrupt {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/session":
					_, _ = w.Write([]byte(`{"data":[{"id":"ses_1","title":"t"}]}`))
				case "/api/form":
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(questionBody))
				default:
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(`{"data":[]}`))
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
		case "/api/session":
			_, _ = w.Write([]byte(`{"data":[{"id":"ses_1","title":"t"}]}`))
		case "/api/form":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"data":[{"sessionID":"ses_1"},{"sessionID":"ses_1"}]}`))
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"data":[]}`))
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
	r := opencodeStoreReader{client: client}
	seeds, err := r.SessionStates(context.Background())
	require.NoError(t, err, "404 = endpoint absent = authoritative empty (documented boot contract)")
	require.Len(t, seeds, 1)
	assert.Empty(t, seeds["ses_1"].PendingInputs)
}
