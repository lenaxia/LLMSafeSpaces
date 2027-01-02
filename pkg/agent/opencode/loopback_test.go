// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const seamTestPassword = "seam-test-pw"

// newSeamServer spins a fake opencode recording requests; the returned
// client targets it.
func newSeamServer(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return NewLoopbackClient(srv.URL, seamTestPassword)
}

// recordingFake is a minimal stateful fake opencode 2.x for the seam
// tests: session create, the session-model route, the inbox prompt and
// the message store a send awaits (one completed turn), and the
// context route.
type recordingFake struct {
	mu          sync.Mutex
	created     []string                    // session titles, in order
	createdRaw  []map[string]any            // the raw create bodies, in order
	sent        map[string][]map[string]any // sessionID -> prompt bodies
	modelSets   map[string][]string         // sessionID -> model-route bodies
	turnMessage string                      // the message-store page a send awaits
}

func newRecordingFake() *recordingFake {
	return &recordingFake{
		sent:      map[string][]map[string]any{},
		modelSets: map[string][]string{},
		turnMessage: `{"data":[` +
			`{"id":"msg_1","type":"assistant","time":{"created":2,"completed":3},"model":{"id":"m1","providerID":"p1"},"content":[{"type":"text","id":"pt_1","text":"answer"}],"finish":"stop"},` +
			`{"id":"msg_user","type":"user","time":{"created":1},"text":"q"}` +
			`],"cursor":{"next":null}}`,
	}
}

func (f *recordingFake) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// The §D1 gate: every seam request carries the Basic credential.
		user, pass, ok := r.BasicAuth()
		require.True(t, ok, "seam requests must be Basic-authenticated")
		require.Equal(t, "opencode", user)
		require.Equal(t, seamTestPassword, pass)

		f.mu.Lock()
		defer f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		id := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/api/session/"), "/", 2)[0]
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/session":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			title, _ := body["title"].(string)
			f.created = append(f.created, title)
			f.createdRaw = append(f.createdRaw, body)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"id": "ses_new", "title": title}})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/model"):
			raw, _ := io.ReadAll(r.Body)
			f.modelSets[id] = append(f.modelSets[id], string(raw))
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/prompt"):
			var raw map[string]any
			_ = json.NewDecoder(r.Body).Decode(&raw)
			f.sent[id] = append(f.sent[id], raw)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"id": "msg_user", "sessionID": id}})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/message"):
			_, _ = w.Write([]byte(f.turnMessage))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/context"):
			_, _ = w.Write([]byte(`{"data":[{"id":"m1"},{"id":"m2"}]}`))
		default:
			t.Errorf("unexpected seam request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

func TestSeam_SessionCreate_TitleOmittedWhenEmpty(t *testing.T) {
	f := newRecordingFake()
	c := newSeamServer(t, f.handler(t))

	id, err := c.SessionCreate(context.Background(), "")
	require.NoError(t, err)
	assert.Equal(t, "ses_new", id)
	require.Len(t, f.created, 1)
	_, hasTitle := f.createdRaw[0]["title"]
	assert.False(t, hasTitle, "an empty title OMITS the key — an explicit \"\" disarms the harness's auto-title")

	_, err = c.SessionCreate(context.Background(), "T")
	require.NoError(t, err)
	assert.Equal(t, "T", f.created[1])
}

func TestSeam_SessionCreate_Non2xx(t *testing.T) {
	c := newSeamServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"boom"}`))
	})
	_, err := c.SessionCreate(context.Background(), "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "500")
	assert.Contains(t, err.Error(), "/session")
}

// The verb is load-bearing: POST is accepted-and-ignored by the real
// agent (live-proven 2026-09-13). Pin PATCH.
func TestSeam_SessionRename_UsesPatchNotPost(t *testing.T) {
	var method, path string
	c := newSeamServer(t, func(w http.ResponseWriter, r *http.Request) {
		method, path = r.Method, r.URL.Path
		w.WriteHeader(http.StatusNoContent)
	})
	require.NoError(t, c.SessionRename(context.Background(), "ses_1", "t"))
	assert.Equal(t, http.MethodPatch, method)
	assert.Equal(t, "/api/session/ses_1", path)
}

func TestSeam_SessionRename_Non2xx(t *testing.T) {
	c := newSeamServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	err := c.SessionRename(context.Background(), "ses_x", "t")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "404")
}

func TestSeam_SessionSend_NoModelOmitted(t *testing.T) {
	f := newRecordingFake()
	c := newSeamServer(t, f.handler(t))
	res, err := c.SessionSend(context.Background(), "ses_1", "hi", "", nil)
	require.NoError(t, err)
	assert.Equal(t, "answer", res.Text)
	assert.Empty(t, f.modelSets["ses_1"], "empty model must skip the session model route — session default applies")
	_, has := f.sent["ses_1"][0]["model"]
	assert.False(t, has, "the 2.x prompt never carries a model")
}

func TestSeam_SessionSend_ImagePartsAsDataURLs(t *testing.T) {
	f := newRecordingFake()
	c := newSeamServer(t, f.handler(t))
	png := []byte{0x89, 0x50, 0x4e, 0x47}

	_, err := c.SessionSend(context.Background(), "ses_1", "look", "p/m", []ImageAttachment{
		{Filename: "a.png", MIME: "image/png", Data: png},
	})
	require.NoError(t, err)

	body := f.sent["ses_1"][0]
	assert.Equal(t, "look", body["text"])
	files := body["files"].([]any)
	require.Len(t, files, 1)
	file := files[0].(map[string]any)
	assert.Equal(t, "a.png", file["name"])
	wantURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
	assert.Equal(t, wantURL, file["uri"])
}

// TestSeam_SessionSendAgent_KeylessBodyOmitsMessageID: the keyless
// shape — an empty identity key stays keyless (no prompt id field).
func TestSeam_SessionSendAgent_KeylessBodyOmitsMessageID(t *testing.T) {
	f := newRecordingFake()
	c := newSeamServer(t, f.handler(t))
	_, err := c.SessionSendAgent(context.Background(), "ses_1", "hi", "", "")
	require.NoError(t, err)
	require.Len(t, f.sent["ses_1"], 1)
	assert.Equal(t, map[string]any{"text": "hi", "delivery": "steer"}, f.sent["ses_1"][0])
}

// TestSeam_SessionSendAgent_SessionGoneIsTyped: the 404 verdict is the
// typed ErrSessionNotFound (the executor's session_not_found leg rides
// errors.Is, never status-text matching).
func TestSeam_SessionSendAgent_SessionGoneIsTyped(t *testing.T) {
	c := newSeamServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"_tag":"SessionNotFoundError"}`))
	})
	_, err := c.SessionSendAgent(context.Background(), "ses_gone", "hi", "", "")
	require.Error(t, err)
	require.ErrorIs(t, err, agent.ErrSessionNotFound)
}

// TestSeam_SessionSendAgent_StatusVerdictIsTyped: a non-404 status
// verdict is the typed HTTPStatusError carrying the number (the
// executor renders the frozen "opencode returned %d" lexicon from it).
func TestSeam_SessionSendAgent_StatusVerdictIsTyped(t *testing.T) {
	c := newSeamServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"error":"upstream"}`))
	})
	_, err := c.SessionSendAgent(context.Background(), "ses_1", "hi", "", "")
	require.Error(t, err)
	require.ErrorIs(t, err, agent.ErrHTTPStatus)
	var se *agent.HTTPStatusError
	require.ErrorAs(t, err, &se)
	require.Equal(t, http.StatusBadGateway, se.Status)
}

// TestSeam_SessionSendAgent_WireDriftIsTyped (leg-10, #1312 — the
// relocated TestWorkflowParse_WireDriftCorruption pin): a corrupted
// prompt 200 must fail AT THE PARSE with the typed ErrTurnUnparseable
// verdict — a lenient decode would emit phantom output. The
// trailing_garbage body is type-satisfying (a real inbox item followed
// by drift bytes). The created-session ID drift class rides
// TestSeam_SessionCreate_IDDriftLoud.
func TestSeam_SessionSendAgent_WireDriftIsTyped(t *testing.T) {
	for _, mode := range []struct {
		name string
		body string
	}{
		{"invalid_json", `{"data":{"id":"msg_1","sessionID":"ses`},
		{"trailing_garbage", `{"data":{"id":"msg_1","sessionID":"ses_1"}}garbage`},
		{"empty_body", ``},
		{"html_error_page", `<html><body>502 Bad Gateway</body></html>`},
		{"no_inbox_id", `{"data":{"sessionID":"ses_1"}}`},
	} {
		t.Run(mode.name, func(t *testing.T) {
			c := newSeamServer(t, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(mode.body))
			})
			_, err := c.SessionSendAgent(context.Background(), "ses_1", "hi", "", "")
			require.Error(t, err, "a corrupted 200 must fail the turn AT THE PARSE, never emit phantom output")
			require.ErrorIs(t, err, agent.ErrTurnUnparseable)
		})
	}
}

// TestSeam_AgentNames: the A8 registry probe — the 2.x agent ids
// parsed (GET /api/agent), non-200 a probe failure.
func TestSeam_AgentNames(t *testing.T) {
	c := newSeamServer(t, func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/api/agent", r.URL.Path)
		_, _ = w.Write([]byte(`{"location":{"directory":"/d"},"data":[{"id":"build","name":"Build"},{"id":"reviewer-coding","name":"Reviewer"}]}`))
	})
	names, err := c.AgentNames(context.Background())
	require.NoError(t, err)
	require.Equal(t, map[string]struct{}{"build": {}, "reviewer-coding": {}}, names)

	c2 := newSeamServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	_, err = c2.AgentNames(context.Background())
	require.Error(t, err)
	require.Contains(t, err.Error(), "500")
}

func TestSeam_SessionSend_BareModelRejectedPreCall(t *testing.T) {
	c := newSeamServer(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("no wire call may happen for an unexpressible model ref")
	})
	_, err := c.SessionSend(context.Background(), "ses_1", "t", "flatmodel", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "provider/model")
}

func TestSeam_SplitModelRef(t *testing.T) {
	p, m, err := SplitModelRef("a/b")
	require.NoError(t, err)
	assert.Equal(t, "a", p)
	assert.Equal(t, "b", m)

	p, m, err = SplitModelRef("a/b/c")
	require.NoError(t, err)
	assert.Equal(t, "a", p)
	assert.Equal(t, "b/c", m)

	for _, bad := range []string{"flat", "/b", "a/", "  ", "a//"} {
		_, _, err := SplitModelRef(bad)
		assert.Error(t, err, "%q must be rejected", bad)
	}
}

func TestSeam_SessionSend_BusyBlocks(t *testing.T) {
	// The live-proven busy semantics: the POST does not 409 — it blocks.
	// A caller deadline must surface as a context error, never a hang.
	release := make(chan struct{})
	c := newSeamServer(t, func(w http.ResponseWriter, r *http.Request) {
		<-release
		w.WriteHeader(http.StatusOK)
	})
	defer close(release)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err := c.SessionSend(ctx, "ses_1", "t", "", nil)
	require.Error(t, err)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestSeam_SessionSummarize_V2AbsenceClass(t *testing.T) {
	c := newSeamServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"message":"Session compact is not available yet"}`))
	})
	err := c.SessionSummarize(context.Background(), "ses_1", "p", "m")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "503")
}

func TestSeam_SessionMessagesRaw_CursorFromBody(t *testing.T) {
	c := newSeamServer(t, func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "2", r.URL.Query().Get("limit"))
		_, _ = w.Write([]byte(`{"data":[{"id":"m1"}],"cursor":{"next":"cur_1"}}`))
	})
	body, next, err := c.SessionMessagesRaw(context.Background(), "ses_1", 2, "")
	require.NoError(t, err)
	assert.Contains(t, string(body), "m1")
	assert.Equal(t, "cur_1", next, "the 2.x continuation cursor rides the body envelope")
}

func TestSeam_SessionMessageCount_BoundedWalk(t *testing.T) {
	pages := 0
	c := newSeamServer(t, func(w http.ResponseWriter, r *http.Request) {
		pages++
		// Two full pages then a short one that exhausts the cursor.
		if pages >= 3 {
			_, _ = w.Write([]byte(`{"data":[{"id":"x"}],"cursor":{"next":null}}`))
			return
		}
		require.Equal(t, "100", r.URL.Query().Get("limit"))
		arr := make([]string, 100)
		for i := range arr {
			arr[i] = `{"id":"x"}`
		}
		_, _ = fmt.Fprintf(w, `{"data":[%s],"cursor":{"next":"cur_%d"}}`, strings.Join(arr, ","), pages)
	})
	n, err := c.SessionMessageCount(context.Background(), "ses_1")
	require.NoError(t, err)
	assert.Equal(t, 201, n)
	assert.Equal(t, 3, pages)
}

func TestSeam_SessionContextCount(t *testing.T) {
	f := newRecordingFake()
	c := newSeamServer(t, f.handler(t))
	n, err := c.SessionContextCount(context.Background(), "ses_1")
	require.NoError(t, err)
	assert.Equal(t, 2, n)
}

func TestSeam_SessionPromptTokens_Epic36Formula(t *testing.T) {
	c := newSeamServer(t, func(w http.ResponseWriter, r *http.Request) {
		// Newest-first: the most recent assistant message carries
		// input+cache.read+cache.write.
		_, _ = w.Write([]byte(`{"data":[
			{"id":"a2","type":"assistant","tokens":{"input":84,"output":1,"cache":{"read":46208,"write":0}}},
			{"id":"u1","type":"user","text":"q"},
			{"id":"a1","type":"assistant","tokens":{"input":100,"output":1,"cache":{"read":1000,"write":50}}}
		],"cursor":{"next":null}}`))
	})
	got := c.SessionPromptTokens(context.Background(), "ses_1")
	assert.Equal(t, int64(84+46208+0), got, "most recent assistant input+cache.read+cache.write")
}

func TestSeam_SessionPromptTokens_NoAssistant(t *testing.T) {
	c := newSeamServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"info":{"role":"user"}}]`))
	})
	assert.Equal(t, int64(0), c.SessionPromptTokens(context.Background(), "ses_1"))
}

// Session IDs are interpolated into URL paths — hostile IDs must be
// rejected before ANY request is built (no dial, no path injection).
func TestSeam_SessionIDValidation(t *testing.T) {
	c := newSeamServer(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("no request may reach the wire for an invalid session id: %s %s", r.Method, r.URL.Path)
	})
	ctx := context.Background()
	for _, bad := range []string{"ses_\x7f", "../etc", "a/b", "", "ses x", "ses%20x"} {
		assert.Error(t, c.SessionRename(ctx, bad, "t"), "rename %q", bad)
		assert.Error(t, c.SessionDelete(ctx, bad), "delete %q", bad)
		_, err := c.SessionSend(ctx, bad, "t", "", nil)
		assert.Error(t, err, "send %q", bad)
		assert.Error(t, c.SessionSummarize(ctx, bad, "p", "m"), "summarize %q", bad)
		_, _, err = c.SessionMessagesRaw(ctx, bad, 5, "")
		assert.Error(t, err, "messages %q", bad)
		_, err = c.SessionContextCount(ctx, bad)
		assert.Error(t, err, "context %q", bad)
		_, err = c.SessionMessageCount(ctx, bad)
		assert.Error(t, err, "count %q", bad)
	}
	// Valid opaque IDs still pass.
	assert.NoError(t, validateSessionID("ses_f66ef51e3ffeFahEENfR3r2ia4"))
}

// Mid-turn, the in-flight assistant message carries a zeroed token
// stamp until step completion (live-proven 2026-09-14: busy sessions
// reported no context usage because the scan stopped at the
// placeholder). The scan must skip zero-total stamps and report the
// last COMPLETED step.
func TestSeam_SessionPromptTokens_SkipsInFlightZeroStamp(t *testing.T) {
	c := newSeamServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[
			{"id":"a2","type":"assistant","tokens":{"input":0,"output":0,"cache":{"read":0,"write":0}}},
			{"id":"u1","type":"user","text":"q"},
			{"id":"a1","type":"assistant","tokens":{"input":455,"output":1,"cache":{"read":559168,"write":0}}}
		],"cursor":{"next":null}}`))
	})
	got := c.SessionPromptTokens(context.Background(), "ses_1")
	assert.Equal(t, int64(455+559168), got, "must report the last COMPLETED step, skipping the zeroed in-flight stamp")
}

// First-turn mid-flight edge: the only assistant stamp is the zeroed
// in-flight one → 0 is the honest answer (nothing has completed yet).
func TestSeam_SessionPromptTokens_OnlyZeroStamps(t *testing.T) {
	c := newSeamServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[
			{"info":{"role":"user"}},
			{"info":{"role":"assistant","tokens":{"input":0,"cache":{"read":0,"write":0}}}}
		]`))
	})
	assert.Equal(t, int64(0), c.SessionPromptTokens(context.Background(), "ses_1"))
}

// --- leg-10 wire-drift pins (epic-71 / leg10-pins, #1312) ---
//
// The four canonical corruption shapes of fault leg 10 (the #1308
// class, mirroring pkg/abi/abitest.CorruptMode): schema-drifted bytes
// riding a valid HTTP 200 — the layer that defeats hand-adjacent
// parsers while passing transport checks. Every seam method that
// PARSES a 200 body must fail LOUDLY on every mode — never a silent
// success and never a misparse into a phantom result. The terminus
// (outbox_terminus_test.go:506) and abiAct (proxy_actions_test.go:226)
// sites already enforce this contract; these pins bring the #1379-era
// seam parse sites under the same discipline.
const (
	driftInvalidJSON   = `{"id":"ses_x","info":{"role":"assist`      // truncated mid-object
	driftTrailingJunk  = `{"id":"ses_x"}garbage-bytes`               // valid JSON + non-JSON tail
	driftEmptyBody     = ``                                          // zero-byte 200
	driftHTMLErrorPage = `<html><body>502 Bad Gateway</body></html>` // proxy error page riding 200
)

// leg10DriftModes enumerates the leg-10 corruption bodies by their
// abitest.CorruptMode name.
var leg10DriftModes = []struct {
	name string
	body string
}{
	{"invalid_json", driftInvalidJSON},
	{"trailing_garbage", driftTrailingJunk},
	{"empty_body", driftEmptyBody},
	{"html_error_page", driftHTMLErrorPage},
}

// seamDriftServer serves every seam route with the same corrupted 200
// body — the parse, not the routing, is under test.
func seamDriftServer(t *testing.T, body string) *Client {
	return newSeamServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(body))
	})
}

// TestSeam_WireDriftCorruption: each 200-parsing seam method × each
// leg-10 corruption mode → a returned error. Sites excluded by design:
//   - SessionRename/Delete/Summarize — 2xx-only, no body parse
//   - SessionListRaw/MessagesRaw — byte passthrough, no parse site
//   - SessionPromptTokens — best-effort display value, fail-open 0 by
//     contract; its shape is pinned by the Epic-36 formula tests above
func TestSeam_WireDriftCorruption(t *testing.T) {
	ctx := context.Background()
	sites := map[string]func(c *Client) error{
		"SessionCreate": func(c *Client) error {
			_, err := c.SessionCreate(ctx, "")
			return err
		},
		"SessionSend": func(c *Client) error {
			_, err := c.SessionSend(ctx, "ses_1", "t", "", nil)
			return err
		},
		"SessionList": func(c *Client) error {
			_, err := c.SessionList(ctx)
			return err
		},
		"SessionMessageCount": func(c *Client) error {
			_, err := c.SessionMessageCount(ctx, "ses_1")
			return err
		},
		"SessionContextCount": func(c *Client) error {
			_, err := c.SessionContextCount(ctx, "ses_1")
			return err
		},
		"SessionModelRef": func(c *Client) error {
			_, err := c.SessionModelRef(ctx, "ses_1")
			return err
		},
		"ModelInfo": func(c *Client) error {
			_, err := c.ModelInfo(ctx, "p1", "m1")
			return err
		},
	}
	for site, call := range sites {
		for _, mode := range leg10DriftModes {
			t.Run(site+"/"+mode.name, func(t *testing.T) {
				c := seamDriftServer(t, mode.body)
				err := call(c)
				require.Error(t, err, "a corrupted 200 must never parse as success")
				// DISCRIMINATION (the terminus r1 pattern): the failure
				// must be AT THE PARSE — every seam decode failure is
				// wrapped with "decode" — never a downstream phantom
				// (e.g. ModelInfo's not-found guard, which a swallowed
				// parse error would satisfy with an empty catalog).
				assert.Contains(t, err.Error(), "decode",
					"the corrupted 200 must fail AT THE PARSE, not degrade into a downstream sentinel")
			})
		}
	}
}

// TestSeam_SessionCreate_IDDriftLoud: a VALID-JSON 200 that no longer
// carries the id field (the renamed-field drift class) must fail loudly
// — the empty-ID guard is the seam's only shape-rename tripwire.
func TestSeam_SessionCreate_IDDriftLoud(t *testing.T) {
	c := newSeamServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"title":"t"}}`))
	})
	_, err := c.SessionCreate(context.Background(), "t")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "lacks id")
}

func TestSeam_Abort_ExactWire(t *testing.T) {
	var method, path, body string
	c := newSeamServer(t, func(w http.ResponseWriter, r *http.Request) {
		method, path = r.Method, r.URL.Path
		raw, _ := io.ReadAll(r.Body)
		body = string(raw)
		_, _ = w.Write([]byte(`{"interrupted":true}`))
	})
	require.NoError(t, c.Abort(context.Background(), "ses_1"))
	assert.Equal(t, http.MethodPost, method)
	assert.Equal(t, "/api/session/ses_1/interrupt", path)
	assert.Equal(t, "{}", body, "the interrupt takes an empty JSON body")
}

func TestSeam_Abort_Non2xx(t *testing.T) {
	c := newSeamServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	err := c.Abort(context.Background(), "ses_x")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "404")
}

func TestSeam_Abort_InvalidID(t *testing.T) {
	c := newSeamServer(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("no wire call for an invalid id")
	})
	assert.Error(t, c.Abort(context.Background(), "../x"))
}

// --- SessionExists (issue #1465 origin validation) -------------------------

// The by-ID existence probe: GET /api/session/{id} — 2xx exists, the
// typed 404 (SessionNotFoundError) not, anything else an error. By-ID
// beats session-list membership for origin validation: the #1452 bug
// class has live sessions readable by ID while never appearing in the
// LIST.
func TestSeam_SessionExists(t *testing.T) {
	tests := []struct {
		name      string
		status    int
		body      string
		want      bool
		wantError bool
	}{
		{"known session is 200", http.StatusOK, `{"data":{"id":"ses_1","title":"t","time":{"created":1,"updated":1}}}`, true, false},
		{"unknown session is the typed 404", http.StatusNotFound, `{"_tag":"SessionNotFoundError","message":"Session not found"}`, false, false},
		{"server error is indeterminate", http.StatusInternalServerError, `{}`, false, true},
		{"bad gateway is indeterminate", http.StatusBadGateway, `{}`, false, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := newSeamServer(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})
			got, err := c.SessionExists(context.Background(), "ses_1")
			if tc.wantError {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestSeam_SessionExists_ExactWire(t *testing.T) {
	var method, path string
	c := newSeamServer(t, func(w http.ResponseWriter, r *http.Request) {
		method, path = r.Method, r.URL.Path
		_, _ = w.Write([]byte(`{"data":{"id":"ses_1","title":"t","time":{"created":1,"updated":1}}}`))
	})
	got, err := c.SessionExists(context.Background(), "ses_1")
	require.NoError(t, err)
	assert.True(t, got)
	assert.Equal(t, http.MethodGet, method)
	assert.Equal(t, "/api/session/ses_1", path)
}

func TestSeam_SessionExists_InvalidID(t *testing.T) {
	c := newSeamServer(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("no wire call for an invalid id")
	})
	_, err := c.SessionExists(context.Background(), "../x")
	assert.Error(t, err)
}
