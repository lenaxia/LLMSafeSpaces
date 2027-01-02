package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// withAgentServer swaps the agent addr to a fake opencode for one test
// and restores it after.
func withAgentServer(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	old := agentAddrAtomic.Load().(string)
	agentAddrAtomic.Store(srv.URL)
	t.Cleanup(func() { agentAddrAtomic.Store(old) })
	return srv
}

// fakeAgent is the stateful L1 fake: an in-memory opencode sufficient
// for every tool path — sessions, renames, sends (with part recording),
// statuses (busy set), summarize, context, catalog, message pages.
type fakeAgent struct {
	mu sync.Mutex

	nextID       int
	titles       map[string]string // id -> title
	renamed      map[string]string
	deleted      []string
	aborted      []string
	msgArrived   map[string][]map[string]any
	msgDone      map[string]int // POST completions (deliveries AND refusals) — joins detached goroutines
	abortDropped map[string]bool
	sentBodies   map[string][]map[string]any // id -> decoded message bodies
	summaries    map[string]map[string]string
	busySet      map[string]bool
	models       map[string]string // session -> "prov/model"
	slugs        map[string]string // session -> adjective-noun slug (design 0066 alias material)
	parents      map[string]string // session -> parent session id (subtask lineage, the wire list's parentID)

	catalogImage map[string]bool // "prov/model" -> image input

	failCreate    bool
	failSend      bool
	sendEmpty     bool // return no text parts
	sendReasoning bool // return reasoning-only parts (with text) + tool part, no text
	sendNoParts   bool // return a response with no parts at all
	summarizeLat  time.Duration

	// configProvidersJSON overrides the served /config/providers body
	// (the vision-gate per-call resolution pin flips it mid-test).
	configProvidersJSON string
}

func newFakeAgent() *fakeAgent {
	return &fakeAgent{
		nextID:       1,
		titles:       map[string]string{},
		renamed:      map[string]string{},
		sentBodies:   map[string][]map[string]any{},
		summaries:    map[string]map[string]string{},
		busySet:      map[string]bool{},
		msgArrived:   map[string][]map[string]any{},
		msgDone:      map[string]int{},
		abortDropped: map[string]bool{},
		models:       map[string]string{},
		slugs:        map[string]string{},
		parents:      map[string]string{},
		catalogImage: map[string]bool{"p/vision": true, "p/text": false},
	}
}

func (f *fakeAgent) newSession(title string) string {
	f.nextID++
	id := fmt.Sprintf("ses_%d", f.nextID)
	f.titles[id] = title
	f.models[id] = "p/text"
	return id
}

// newSubtaskSession births a session carrying parentID on the wire
// list (opencode task-tool children) — the lineage signal the
// subscription tools refuse on (§4.6 both sides).
func (f *fakeAgent) newSubtaskSession(parent, title string) string {
	id := f.newSession(title)
	f.parents[id] = parent
	return id
}

func (f *fakeAgent) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "opencode" || pass != mcpTestPassword {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		path := r.URL.Path
		switch {
		case r.Method == http.MethodPost && path == "/session":
			if f.failCreate {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			title, _ := body["title"].(string)
			_, hasTitle := body["title"]
			if !hasTitle {
				// title omitted = auto-title (assertable via list)
				title = "auto"
			}
			id := f.newSession(title)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "title": title})
		case r.Method == http.MethodPost && strings.HasSuffix(path, "/summarize"):
			id := sessionIDFromPath(path, "/summarize")
			if f.summarizeLat > 0 {
				f.mu.Unlock()
				time.Sleep(f.summarizeLat)
				f.mu.Lock()
			}
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.summaries[id] = body
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("true"))
		case (r.Method == http.MethodPost || r.Method == http.MethodPatch) && strings.HasPrefix(path, "/session/"):
			id, action := splitSessionPath(path)
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			switch action {
			case "/message":
				if f.failSend {
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				// Arrival sentinel: visible to tests BEFORE the busy wait,
				// so a test can prove the detached POST actually arrived
				// (and was held) rather than passing vacuously.
				f.msgArrived[id] = append(f.msgArrived[id], body)
				// Real wire shape: a BUSY session blocks the POST until
				// the turn ends, then delivers as the next turn (L2-proven
				// boundary delivery). ABORT during the wait drops the
				// queued message (V1 abort is destructive to queued input
				// — pinned by TestMCPSendMessage_AbortDropsQueued). Wait
				// exhaustion while still busy refuses rather than
				// delivering late.
				dropped := false
				for i := 0; i < 200 && f.busySet[id]; i++ {
					f.mu.Unlock()
					time.Sleep(25 * time.Millisecond)
					f.mu.Lock()
					if f.abortDropped[id] {
						dropped = true
					}
				}
				if dropped || f.busySet[id] {
					w.WriteHeader(http.StatusConflict)
					f.msgDone[id]++
					return
				}
				f.sentBodies[id] = append(f.sentBodies[id], body)
				f.msgDone[id]++
				if m, ok := body["model"].(map[string]any); ok {
					if pid, ok := m["providerID"].(string); ok {
						if mid, ok := m["modelID"].(string); ok {
							f.models[id] = pid + "/" + mid
						}
					}
				}
				parts := []map[string]any{{"type": "text", "text": "answer"}}
				switch {
				case f.sendNoParts:
					parts = []map[string]any{}
				case f.sendReasoning:
					// The classifier shape: reasoning parts carry text,
					// no text part ever arrives (#1598 ask 4).
					parts = []map[string]any{
						{"type": "step-start"},
						{"type": "reasoning", "text": "cls: positive sentiment"},
						{"type": "tool", "name": "x"},
					}
				case f.sendEmpty:
					parts = []map[string]any{{"type": "tool", "name": "x"}}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"info":  map[string]any{"id": "msg_1", "role": "assistant", "modelID": f.models[id]},
					"parts": parts,
				})
			case "/abort":
				// NOTE: no locking here — the handler holds f.mu for the
				// whole request (locked at entry); re-locking deadlocks.
				f.aborted = append(f.aborted, id)
				f.busySet[id] = false
				f.abortDropped[id] = true // queued input is dropped (real V1 semantics)
				w.WriteHeader(http.StatusOK)
			default: // rename
				f.renamed[id], _ = body["title"].(string)
				w.WriteHeader(http.StatusOK)
			}
		case r.Method == http.MethodDelete && strings.HasPrefix(path, "/session/"):
			id := strings.TrimPrefix(path, "/session/")
			f.deleted = append(f.deleted, id)
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && path == "/session":
			var list []map[string]any
			for id, title := range f.titles {
				prov, model := "p", "text"
				if strings.Contains(f.models[id], "/") {
					prov, model, _ = strings.Cut(f.models[id], "/")
				}
				row := map[string]any{
					"id": id, "title": title, "agent": "build", "version": "1.18.15",
					"model": map[string]any{"id": model, "providerID": prov},
					"time":  map[string]int64{"created": 1789274402332, "updated": 1789274854576},
					"tokens": map[string]any{
						"input": 100, "output": 50, "reasoning": 10,
						"cache": map[string]int64{"read": 400, "write": 0},
					},
				}
				if slug := f.slugs[id]; slug != "" {
					row["slug"] = slug
				}
				if parent := f.parents[id]; parent != "" {
					row["parentID"] = parent
				}
				list = append(list, row)
			}
			_ = json.NewEncoder(w).Encode(list)
		case r.Method == http.MethodGet && path == "/session/status":
			out := map[string]map[string]string{}
			for id, busy := range f.busySet {
				if busy {
					out[id] = map[string]string{"type": "busy"}
				}
			}
			_ = json.NewEncoder(w).Encode(out)
		case r.Method == http.MethodGet && strings.Contains(path, "/context"):
			_, _ = w.Write([]byte(`{"data":[{"id":"m1"},{"id":"m2"},{"id":"m3"}]}`))
		case r.Method == http.MethodGet && path == "/provider":
			// The model catalog (opencode /provider shape): connected
			// provider "p" offering vision + text. Bare-name
			// did-you-mean and the catalog pre-check read this.
			// "nocaps" is listed here but carries NO /config/providers
			// entry — the vision-unknown join case for list_models.
			_, _ = w.Write([]byte(`{"connected":["p"],"all":[{"id":"p","models":{
				"vision":{"id":"vision","name":"Vision Model","limit":{"context":1000,"output":512}},
				"text":{"id":"text","name":"Text Model","limit":{"context":2000,"output":256}},
				"declared":{"id":"declared","name":"Declared Vision Model","limit":{"context":3000,"output":128}},
				"nocaps":{"id":"nocaps","name":"No Caps Model","limit":{"context":4000,"output":64}}
			}}]}`))
		case r.Method == http.MethodGet && strings.Contains(path, "/config/providers"):
			if f.configProvidersJSON != "" {
				_, _ = w.Write([]byte(f.configProvidersJSON))
				return
			}
			_, _ = w.Write([]byte(`{"providers":[{"id":"p","models":{
				"vision":{"id":"vision","limit":{"context":1000},"capabilities":{"input":{"image":true}}},
				"text":{"id":"text","limit":{"context":2000},"capabilities":{"input":{"image":false}}},
				"declared":{"id":"declared","limit":{"context":3000},"capabilities":{"attachment":true,"input":{"image":false}}}
			}}]}`))
		case r.Method == http.MethodGet && strings.Contains(path, "/message"):
			_, _ = w.Write([]byte(`[{"info":{"role":"assistant","tokens":{"input":84,"cache":{"read":916,"write":0}}}}]`))
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/session/"):
			// By-ID get (the SessionExists probe): unknown IDs return
			// the live-proven 404 NotFoundError shape.
			id := strings.TrimPrefix(path, "/session/")
			title, ok := f.titles[id]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"name":"NotFoundError","data":{"message":"Session not found: ` + id + `"}}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "title": title})
		case r.Method == http.MethodGet && path == "/api/info":
			// The authority's construction-time generation probe
			// (newOCAskGeneration) — an unknown-route 404 latches the V1
			// arm gracefully (the wiring's not-yet-up posture); never a
			// test failure (the #2515 wiring pin rides this fake).
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodGet && path == "/global/health":
			// The authority's health probe — same graceful 404 posture.
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodPost && strings.HasSuffix(path, "/switchAgent"):
			// The actor surface's probe — graceful 404 (not a failure).
			w.WriteHeader(http.StatusNotFound)
		default:
			t.Errorf("fakeAgent: unexpected %s %s", r.Method, path)
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

func sessionIDFromPath(path, suffix string) string {
	return strings.TrimSuffix(strings.TrimPrefix(path, "/session/"), suffix)
}

func splitSessionPath(path string) (id, action string) {
	rest := strings.TrimPrefix(path, "/session/")
	if i := strings.Index(rest, "/"); i >= 0 {
		return rest[:i], rest[i:]
	}
	return rest, ""
}

// awaitMsgDone blocks until n /message POSTs have COMPLETED (delivered
// or refused) for the session — the join point for mcpSendMessage's
// detached goroutine, so no goroutine outlives the test (the package
// swaps the global log between tests; a live goroutine logging after
// test end is the cross-test race).
func (f *fakeAgent) awaitMsgDone(t *testing.T, id string, n int) {
	t.Helper()
	require.Eventually(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.msgDone[id] >= n
	}, 7*time.Second, 25*time.Millisecond, "detached delivery goroutine must complete before test end")
}

func (f *fakeAgent) sentFor(id string) []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any{}, f.sentBodies[id]...)
}

func (f *fakeAgent) lastSummary(id string) map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.summaries[id]
}

// --- rename_session -------------------------------------------------------

func TestMCPRenameSession_HappyPath(t *testing.T) {
	f := newFakeAgent()
	withAgentServer(t, f.handler(t))

	out, err := mcpRenameSession(context.Background(), mcpTestPassword, "ses_9", "New Title")
	require.NoError(t, err)
	assert.Equal(t, "New Title", f.renamed["ses_9"])
	var res map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &res))
	assert.Equal(t, "renamed", res["status"])
}

func TestMCPRenameSession_MissingArgs(t *testing.T) {
	for _, fn := range []struct {
		name string
		call func() error
	}{
		{"no id", func() error { _, err := mcpRenameSession(context.Background(), mcpTestPassword, "", "t"); return err }},
		{"no title", func() error {
			_, err := mcpRenameSession(context.Background(), mcpTestPassword, "ses_1", "")
			return err
		}},
		{"blank title", func() error {
			_, err := mcpRenameSession(context.Background(), mcpTestPassword, "ses_1", "   ")
			return err
		}},
	} {
		require.Error(t, fn.call(), fn.name)
	}
}

func TestMCPRenameSession_TitleTooLong(t *testing.T) {
	_, err := mcpRenameSession(context.Background(), mcpTestPassword, "ses_1", strings.Repeat("a", 201))
	require.Error(t, err)
}

func TestMCPRenameSession_Non200(t *testing.T) {
	withAgentServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	_, err := mcpRenameSession(context.Background(), mcpTestPassword, "ses_missing", "t")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "404")
}

// --- rename_workspace -----------------------------------------------------

func setupRenameWorkspaceEnv(t *testing.T, apiSrv *httptest.Server) {
	t.Helper()
	t.Setenv("WORKSPACE_ID", "ws-1")
	t.Setenv("LLMSAFESPACE_API_URL", apiSrv.URL)
	token := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(token, []byte("sa-token"), 0o600))
	t.Setenv("LLMSAFESPACE_BOOTSTRAP_TOKEN_FILE", token)
}

func TestMCPRenameWorkspace_HappyPath(t *testing.T) {
	var gotAuth, gotPath, gotBody string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		buf := make([]byte, r.ContentLength)
		_, _ = r.Body.Read(buf)
		gotBody = string(buf)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer api.Close()
	setupRenameWorkspaceEnv(t, api)

	out, err := mcpRenameWorkspace(context.Background(), "  Renamed  ")
	require.NoError(t, err)
	assert.Equal(t, "Bearer sa-token", gotAuth)
	assert.Equal(t, "/internal/v1/workspace-rename", gotPath)
	assert.Contains(t, gotBody, `"workspaceID":"ws-1"`)
	assert.Contains(t, gotBody, `"name":"Renamed"`)
	var res map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &res))
	assert.Equal(t, "renamed", res["status"])
}

func TestMCPRenameWorkspace_MissingName(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("API must not be called for an invalid name")
	}))
	defer api.Close()
	setupRenameWorkspaceEnv(t, api)

	_, err := mcpRenameWorkspace(context.Background(), "")
	require.Error(t, err)
	_, err = mcpRenameWorkspace(context.Background(), "   ")
	require.Error(t, err)
}

func TestMCPRenameWorkspace_NameTooLong(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("API must not be called for an invalid name")
	}))
	defer api.Close()
	setupRenameWorkspaceEnv(t, api)

	_, err := mcpRenameWorkspace(context.Background(), strings.Repeat("a", 256))
	require.Error(t, err)
}

func TestMCPRenameWorkspace_MissingEnv(t *testing.T) {
	t.Setenv("WORKSPACE_ID", "")
	t.Setenv("LLMSAFESPACE_API_URL", "http://api.example.com")

	_, err := mcpRenameWorkspace(context.Background(), "x")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "WORKSPACE_ID")
}

func TestMCPRenameWorkspace_MissingTokenFile(t *testing.T) {
	t.Setenv("WORKSPACE_ID", "ws-1")
	t.Setenv("LLMSAFESPACE_API_URL", "http://api.example.com")
	t.Setenv("LLMSAFESPACE_BOOTSTRAP_TOKEN_FILE", filepath.Join(t.TempDir(), "absent"))

	_, err := mcpRenameWorkspace(context.Background(), "x")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "token")
}

func TestMCPRenameWorkspace_APIRejects(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   string
	}{
		{http.StatusUnauthorized, "identity"},
		{http.StatusForbidden, "identity"},
		{http.StatusNotFound, "not found"},
		{http.StatusInternalServerError, "500"},
	} {
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
		}))
		setupRenameWorkspaceEnv(t, api)

		_, err := mcpRenameWorkspace(context.Background(), "x")
		require.Error(t, err, "status %d must error", tc.status)
		assert.Contains(t, err.Error(), tc.want)
		api.Close()
	}
}

// --- call_with_model ------------------------------------------------------

func TestMCPCallWithModel_HappyPath_WireContract(t *testing.T) {
	f := newFakeAgent()
	withAgentServer(t, f.handler(t))

	out, err := mcpCallWithModel(context.Background(), mcpTestPassword, "describe this", "p/vision", nil)
	require.NoError(t, err)

	// The carrier: one created session (titled for auditability) that is
	// deleted after the call.
	require.Len(t, f.titles, 1)
	var carrierID string
	for id := range f.titles {
		carrierID = id
	}
	assert.Equal(t, "call_with_model", f.titles[carrierID])
	assert.Equal(t, []string{carrierID}, f.deleted)

	// The send: model override in the OBJECT form + text part.
	bodies := f.sentFor(carrierID)
	require.Len(t, bodies, 1)
	model, ok := bodies[0]["model"].(map[string]any)
	require.True(t, ok, "model override must be the V1 object form")
	assert.Equal(t, "vision", model["modelID"])
	assert.Equal(t, "p", model["providerID"])
	parts := bodies[0]["parts"].([]any)
	require.Len(t, parts, 1)
	assert.Equal(t, "describe this", parts[0].(map[string]any)["text"])

	var res map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &res))
	assert.Equal(t, "vision", res["model"])
	assert.Equal(t, "answer", res["text"])
}

func TestMCPCallWithModel_ImagesAsDataURLs(t *testing.T) {
	f := newFakeAgent()
	withAgentServer(t, f.handler(t))
	dir := t.TempDir()
	png := filepath.Join(dir, "pic.PNG")
	pngBytes := []byte{0x89, 0x50, 0x4e, 0x47, 0x00}
	require.NoError(t, os.WriteFile(png, pngBytes, 0o600))

	_, err := mcpCallWithModel(context.Background(), mcpTestPassword, "look", "p/vision", []string{png})
	require.NoError(t, err)

	var carrierID string
	for id := range f.titles {
		carrierID = id
	}
	parts := f.sentFor(carrierID)[0]["parts"].([]any)
	require.Len(t, parts, 2)
	file := parts[1].(map[string]any)
	assert.Equal(t, "file", file["type"])
	assert.Equal(t, "image/png", file["mime"], "extension match must be case-insensitive")
	assert.Equal(t, "pic.PNG", file["filename"])
	want := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)
	assert.Equal(t, want, file["url"])
}

func TestMCPCallWithModel_VisionIncapableModelRefused(t *testing.T) {
	f := newFakeAgent()
	withAgentServer(t, f.handler(t))
	dir := t.TempDir()
	png := filepath.Join(dir, "a.png")
	require.NoError(t, os.WriteFile(png, []byte("x"), 0o600))

	_, err := mcpCallWithModel(context.Background(), mcpTestPassword, "look", "p/text", []string{png})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "image input")
	// The refusal must name the declaration path — custom-endpoint
	// models are marked text-only by default until the credential
	// declares attachment:true (the classifier lesson).
	assert.Contains(t, err.Error(), "attachment:true")
	assert.Empty(t, f.sentBodies, "no send may happen for a refused model")
	assert.Empty(t, f.deleted, "no carrier was created")
}

func TestMCPCallWithModel_DeclaredAttachment_OverridesSynthesizedTextOnly(t *testing.T) {
	// The classifier case end-to-end: a custom-endpoint model whose
	// catalog input.image is the synthesized false but whose
	// credential declares attachment:true — the image must ride.
	f := newFakeAgent()
	withAgentServer(t, f.handler(t))
	dir := t.TempDir()
	png := filepath.Join(dir, "shot.png")
	require.NoError(t, os.WriteFile(png, []byte("img"), 0o600))

	_, err := mcpCallWithModel(context.Background(), mcpTestPassword, "look", "p/declared", []string{png})
	require.NoError(t, err)

	var carrierID string
	for id := range f.titles {
		carrierID = id
	}
	parts := f.sentFor(carrierID)[0]["parts"].([]any)
	require.Len(t, parts, 2)
	assert.Equal(t, "file", parts[1].(map[string]any)["type"])
}

func TestMCPCallWithModel_BadImageInputs(t *testing.T) {
	f := newFakeAgent()
	withAgentServer(t, f.handler(t))
	dir := t.TempDir()
	big := filepath.Join(dir, "big.png")
	require.NoError(t, os.WriteFile(big, make([]byte, imageMaxFileBytes+1), 0o600))
	txt := filepath.Join(dir, "a.txt")
	require.NoError(t, os.WriteFile(txt, []byte("x"), 0o600))
	absent := filepath.Join(dir, "nope.png")

	for _, tc := range []struct {
		path string
		want string
	}{
		{big, "per-image cap"},
		{txt, "unsupported image type"},
		{absent, "unreadable"},
	} {
		_, err := mcpCallWithModel(context.Background(), mcpTestPassword, "p", "p/vision", []string{tc.path})
		require.Error(t, err)
		assert.Contains(t, err.Error(), tc.want)
	}
	assert.Empty(t, f.titles, "guards run before any carrier is created")
}

func TestMCPCallWithModel_CombinedCap(t *testing.T) {
	f := newFakeAgent()
	withAgentServer(t, f.handler(t))
	dir := t.TempDir()
	var paths []string
	for i := 0; i < 3; i++ {
		p := filepath.Join(dir, fmt.Sprintf("img%d.png", i))
		require.NoError(t, os.WriteFile(p, make([]byte, 3<<20), 0o600)) // 3 MiB each: per-file OK, 9 MiB combined
		paths = append(paths, p)
	}

	_, err := mcpCallWithModel(context.Background(), mcpTestPassword, "p", "p/vision", paths)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "combined cap")
}

func TestMCPCallWithModel_BareModelRejected(t *testing.T) {
	f := newFakeAgent()
	withAgentServer(t, f.handler(t))
	_, err := mcpCallWithModel(context.Background(), mcpTestPassword, "p", "flatmodel", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "provider-id/model-id")
	assert.Contains(t, err.Error(), "list_models", "the failure must point at the catalog tool")
	assert.Empty(t, f.titles)
}

func TestMCPCallWithModel_BareModelDidYouMean(t *testing.T) {
	f := newFakeAgent()
	withAgentServer(t, f.handler(t))
	// Case-insensitive match on the bare name; multiple providers
	// offering the same ID would each surface (sorted, quoted).
	_, err := mcpCallWithModel(context.Background(), mcpTestPassword, "p", "TEXT", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "did you mean 'p/text'?")
	assert.Contains(t, err.Error(), "list_models")
	assert.Empty(t, f.titles, "no carrier may be created for a refused model ref")
}

func TestMCPCallWithModel_UnknownQualifiedModel(t *testing.T) {
	f := newFakeAgent()
	withAgentServer(t, f.handler(t))
	_, err := mcpCallWithModel(context.Background(), mcpTestPassword, "p", "p/nope", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `model "nope" is not offered by provider "p"`)
	assert.Contains(t, err.Error(), "'text', 'vision'", "the failure names what IS available")
	assert.Contains(t, err.Error(), "list_models")
	assert.Empty(t, f.titles, "the catalog pre-check runs before the carrier exists")
}

func TestMCPCallWithModel_UnknownProvider(t *testing.T) {
	f := newFakeAgent()
	withAgentServer(t, f.handler(t))
	_, err := mcpCallWithModel(context.Background(), mcpTestPassword, "p", "q/whatever", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `provider "q" is not in this workspace's model catalog`)
	assert.Contains(t, err.Error(), "'p'", "connected providers are named")
	assert.Empty(t, f.titles)
}

func TestMCPCallWithModel_CaseTypoQualifiedRef_Suggests(t *testing.T) {
	// The GATE is case-sensitive (opencode keys are exact); the SUGGESTION
	// is case-insensitive — a case-typo'd ref gets the same one-hop
	// self-correction a bare name gets, while still being refused (review
	// r3 missing-test-1: gate case-sensitivity is load-bearing and pinned
	// only here).
	f := newFakeAgent()
	withAgentServer(t, f.handler(t))

	_, err := mcpCallWithModel(context.Background(), mcpTestPassword, "p", "P/text", nil)
	require.Error(t, err, "case-typo'd provider must still be REFUSED")
	assert.Contains(t, err.Error(), `provider "P" is not in this workspace's model catalog`)
	assert.Contains(t, err.Error(), "did you mean 'p'?")
	assert.Empty(t, f.titles)

	_, err = mcpCallWithModel(context.Background(), mcpTestPassword, "p", "p/Text", nil)
	require.Error(t, err, "case-typo'd model must still be REFUSED")
	assert.Contains(t, err.Error(), `model "Text" is not offered by provider "p"`)
	assert.Contains(t, err.Error(), "did you mean 'text'?")
	assert.Empty(t, f.titles)
}

func TestCaseInsensitiveMatches(t *testing.T) {
	got := caseInsensitiveMatches("Text", []string{"text", "vision", "TEXT2", "text"})
	assert.Equal(t, []string{"text", "text"}, got, "exact-modulo-case matches only; order preserved")
	assert.Empty(t, caseInsensitiveMatches("nope", []string{"text", "vision"}))
	assert.Empty(t, caseInsensitiveMatches("tex", []string{"text"}), "prefix matches are NOT suggestions")
}

func TestQuotedList_Dedup(t *testing.T) {
	assert.Equal(t, "'a', 'b'", quotedList([]string{"b", "a", "a", "b"}), "duplicates collapse after sort")
	assert.Equal(t, "'p/one', 'q/one'", quotedList([]string{"q/one", "p/one"}), "distinct qualified refs survive")
}

func TestMCPCallWithModel_CatalogUnreachable_FailOpen(t *testing.T) {
	// The pre-check is advisory, never a gate: a catalog that cannot
	// be read must leave the call's fate to the wire itself.
	f := newFakeAgent()
	withAgentServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/provider" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		f.handler(t)(w, r)
	})
	_, err := mcpCallWithModel(context.Background(), mcpTestPassword, "p", "p/vision", nil)
	require.NoError(t, err, "fail-open: an unreachable catalog must not block the call")
}

func TestMCPListModels(t *testing.T) {
	f := newFakeAgent()
	withAgentServer(t, f.handler(t))
	out, err := mcpListModels(context.Background(), mcpTestPassword)
	require.NoError(t, err)

	var res struct {
		Count  int `json:"count"`
		Models []struct {
			Model         string `json:"model"`
			Name          string `json:"name"`
			ContextWindow int64  `json:"contextWindow"`
			MaxOutput     int64  `json:"maxOutput"`
			Vision        *bool  `json:"vision"`
		} `json:"models"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &res))
	assert.Equal(t, 4, res.Count)
	require.Len(t, res.Models, 4)
	assert.Equal(t, "p/declared", res.Models[0].Model, "sorted by qualified name")
	assert.Equal(t, "Declared Vision Model", res.Models[0].Name)
	assert.Equal(t, int64(3000), res.Models[0].ContextWindow)
	assert.Equal(t, int64(128), res.Models[0].MaxOutput)
	assert.Equal(t, "p/nocaps", res.Models[1].Model)
	assert.Equal(t, "p/text", res.Models[2].Model)
	assert.Equal(t, "p/vision", res.Models[3].Model)

	// Vision tri-state (#1598 ask 2): the catalog join carries
	// true/false when known and ABSENT when unknown — an agent told to
	// "pick a vision-capable model" can finally act on the remedy.
	require.NotNil(t, res.Models[3].Vision, "p/vision capabilities known")
	assert.True(t, *res.Models[3].Vision)
	require.NotNil(t, res.Models[2].Vision, "p/text capabilities known")
	assert.False(t, *res.Models[2].Vision)
	require.NotNil(t, res.Models[0].Vision, "p/declared: attachment:true OR-merged")
	assert.True(t, *res.Models[0].Vision)
	assert.Nil(t, res.Models[1].Vision, "p/nocaps: no capability signal → field ABSENT (unknown, never guessed)")
}

// TestMCPListModels_CapabilityCatalogUnreachable_FailOpen pins the
// join's fail direction: /config/providers failing must degrade
// list_models to name-only output, never error — the name catalog is
// still a valid answer.
func TestMCPListModels_CapabilityCatalogUnreachable_FailOpen(t *testing.T) {
	f := newFakeAgent()
	withAgentServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/config/providers") {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		f.handler(t)(w, r)
	})
	out, err := mcpListModels(context.Background(), mcpTestPassword)
	require.NoError(t, err, "fail-open: capability failure must not break the catalog listing")
	var res struct {
		Count  int `json:"count"`
		Models []struct {
			Vision *bool `json:"vision"`
		} `json:"models"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &res))
	assert.Equal(t, 4, res.Count)
	for _, m := range res.Models {
		assert.Nil(t, m.Vision, "no capability source → vision absent everywhere")
	}
}

func TestMCPListModels_CatalogError(t *testing.T) {
	withAgentServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/provider" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
	})
	_, err := mcpListModels(context.Background(), mcpTestPassword)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "model catalog")
}

func TestMCPCallWithModel_EmptyPromptRejected(t *testing.T) {
	_, err := mcpCallWithModel(context.Background(), mcpTestPassword, "  ", "a/b", nil)
	require.Error(t, err)
}

func TestMCPCallWithModel_CreateFails(t *testing.T) {
	f := newFakeAgent()
	f.failCreate = true
	withAgentServer(t, f.handler(t))
	_, err := mcpCallWithModel(context.Background(), mcpTestPassword, "p", "p/vision", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "carrier session")
}

func TestMCPCallWithModel_MessageFailsStillCleansUp(t *testing.T) {
	f := newFakeAgent()
	f.failSend = true
	withAgentServer(t, f.handler(t))

	_, err := mcpCallWithModel(context.Background(), mcpTestPassword, "p", "p/vision", nil)
	require.Error(t, err)
	assert.Len(t, f.deleted, 1, "carrier must be deleted even when the send fails")
}

func TestMCPCallWithModel_NoTextParts(t *testing.T) {
	f := newFakeAgent()
	f.sendEmpty = true
	withAgentServer(t, f.handler(t))
	_, err := mcpCallWithModel(context.Background(), mcpTestPassword, "p", "p/vision", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no text")
	// #1598 ask 4: the failure names what the model DID return —
	// part types with counts — instead of leaving the agent to guess.
	assert.Contains(t, err.Error(), "response parts: tool×1")
	assert.Len(t, f.deleted, 1)
}

// TestMCPCallWithModel_NoTextParts_ReasoningExcerpt pins the classifier
// shape from the issue: a reasoning-only completion is reported with
// its part types AND a bounded excerpt of the reasoning text, making
// the failure diagnosable from the tool error alone.
func TestMCPCallWithModel_NoTextParts_ReasoningExcerpt(t *testing.T) {
	f := newFakeAgent()
	f.sendReasoning = true
	withAgentServer(t, f.handler(t))
	_, err := mcpCallWithModel(context.Background(), mcpTestPassword, "classify", "p/vision", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no text parts")
	assert.Contains(t, err.Error(), "response parts: step-start×1, reasoning×1, tool×1")
	assert.Contains(t, err.Error(), `first non-text excerpt: "cls: positive sentiment"`)
}

// TestMCPCallWithModel_EmptyResponse pins the zero-part shape's own
// message: an empty completion is a different failure than a
// wrong-shaped one.
func TestMCPCallWithModel_EmptyResponse(t *testing.T) {
	f := newFakeAgent()
	f.sendNoParts = true
	withAgentServer(t, f.handler(t))
	_, err := mcpCallWithModel(context.Background(), mcpTestPassword, "p", "p/vision", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no text parts")
	assert.Contains(t, err.Error(), "no parts at all")
	assert.NotContains(t, err.Error(), "response parts:", "no part histogram exists for an empty response")
}

// TestMCPCallWithModel_VisionRefusalNamesRestartPath pins #1598 ask 3's
// honesty requirement: the refusal that tells the user to declare
// attachment:true must also say the catalog does not hot-reload and a
// workspace restart is what makes the declaration take effect —
// otherwise the remedy silently changes nothing.
func TestMCPCallWithModel_VisionRefusalNamesRestartPath(t *testing.T) {
	f := newFakeAgent()
	withAgentServer(t, f.handler(t))
	dir := t.TempDir()
	png := filepath.Join(dir, "a.png")
	require.NoError(t, os.WriteFile(png, []byte("x"), 0o600))

	_, err := mcpCallWithModel(context.Background(), mcpTestPassword, "look", "p/text", []string{png})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "attachment:true")
	assert.Contains(t, err.Error(), "does not hot-reload")
	assert.Contains(t, err.Error(), "restart")
	assert.Contains(t, err.Error(), "list_models", "the remedy must be actionable: name a discoverable vision model")
}

// TestMCPCallWithModel_VisionGateResolvesPerCall pins #1598 ask 3's
// resolution semantics at the agentd layer: the vision gate reads the
// opencode server's catalog LIVE on every call — a catalog change
// between two calls flips the decision. (What stays frozen is the
// opencode server's own config — see the restart truth in the refusal.
// This pin guards against any future agentd-side snapshot caching.)
func TestMCPCallWithModel_VisionGateResolvesPerCall(t *testing.T) {
	f := newFakeAgent()
	withAgentServer(t, f.handler(t))
	dir := t.TempDir()
	png := filepath.Join(dir, "a.png")
	require.NoError(t, os.WriteFile(png, []byte("x"), 0o600))

	// Catalog v1: p/text is known text-only → refused.
	f.configProvidersJSON = `{"providers":[{"id":"p","models":{
		"text":{"id":"text","limit":{"context":2000},"capabilities":{"input":{"image":false}}}
	}}]}`
	_, err := mcpCallWithModel(context.Background(), mcpTestPassword, "look", "p/text", []string{png})
	require.Error(t, err, "v1 catalog: known text-only must refuse images")

	// Catalog v2 (served differently on the NEXT call): same model now
	// vision-capable → the image must ride. No restart, no cache.
	f.configProvidersJSON = `{"providers":[{"id":"p","models":{
		"text":{"id":"text","limit":{"context":2000},"capabilities":{"input":{"image":true}}}
	}}]}`
	out, err := mcpCallWithModel(context.Background(), mcpTestPassword, "look", "p/text", []string{png})
	require.NoError(t, err, "v2 catalog: per-call resolution must see the new capability")
	assert.Contains(t, out, `"text"`)
}

// TestMCPCallWithModel_BareRefusal_NoConcreteProviderExample pins
// #1598 ask 1's guidance rule at the error layer: refusal text
// illustrates the FORM (provider-id/model-id) and never names a
// concrete provider — a hardcoded example steers agents into the
// unknown-provider path in workspaces where that provider is absent.
func TestMCPCallWithModel_BareRefusal_NoConcreteProviderExample(t *testing.T) {
	f := newFakeAgent()
	withAgentServer(t, f.handler(t))
	_, err := mcpCallWithModel(context.Background(), mcpTestPassword, "p", "classifier", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "provider-id/model-id")
	for _, banned := range []string{"anthropic", "openai", "claude", "gpt", "thekaocloud"} {
		assert.NotContains(t, err.Error(), banned, "no concrete provider example in refusal guidance")
	}
}

// --- create_session -------------------------------------------------------

func TestMCPCreateSession_HappyPath(t *testing.T) {
	f := newFakeAgent()
	f.summarizeLat = 0
	var sendDone = make(chan struct{})
	srv := withAgentServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/message") {
			f.handler(t)(w, r)
			select {
			case <-sendDone:
			default:
				close(sendDone)
			}
			return
		}
		f.handler(t)(w, r)
	})

	start := time.Now()
	out, err := mcpCreateSession(context.Background(), mcpTestPassword, "go build the feature", "Feature build", false, "")
	elapsed := time.Since(start)
	require.NoError(t, err)
	assert.Less(t, elapsed, time.Second, "create_session must return before delivery blocks")

	var res map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &res))
	id := res["session_id"].(string)
	assert.Equal(t, "created", res["status"])
	assert.Equal(t, "Feature build", f.titles[id])

	select {
	case <-sendDone:
	case <-time.After(5 * time.Second):
		t.Fatal("background prompt delivery never happened")
	}
	require.Eventually(t, func() bool {
		return len(f.sentFor(id)) == 1
	}, 5*time.Second, 50*time.Millisecond)
	bodies := f.sentFor(id)
	parts := bodies[0]["parts"].([]any)
	assert.Equal(t, "go build the feature", parts[0].(map[string]any)["text"])
	_, hasModel := bodies[0]["model"]
	assert.False(t, hasModel, "no model override — the new session runs its own default")
	_ = srv
}

func TestMCPCreateSession_EmptyPrompt(t *testing.T) {
	withAgentServer(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("no opencode call may happen without a prompt")
	})
	_, err := mcpCreateSession(context.Background(), mcpTestPassword, "  ", "", false, "")
	require.Error(t, err)
}

func TestMCPCreateSession_CreateFails(t *testing.T) {
	f := newFakeAgent()
	f.failCreate = true
	withAgentServer(t, f.handler(t))
	_, err := mcpCreateSession(context.Background(), mcpTestPassword, "p", "", false, "")
	require.Error(t, err)
}

func TestMCPCreateSession_TitleOptional(t *testing.T) {
	f := newFakeAgent()
	withAgentServer(t, f.handler(t))
	out, err := mcpCreateSession(context.Background(), mcpTestPassword, "p", "", false, "")
	require.NoError(t, err)
	require.Len(t, f.titles, 1)
	var id string
	for k := range f.titles {
		id = k
	}
	assert.Equal(t, "auto", f.titles[id], "empty title omitted → agent auto-titles")
	assert.Contains(t, out, id)
}

// --- get_datetime ---------------------------------------------------------

func TestMCPGetDatetime(t *testing.T) {
	resetUserTimezone(t)
	out, err := mcpGetDatetime("")
	require.NoError(t, err)

	var res map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &res))
	for _, k := range []string{"utc", "local", "utc_offset", "source"} {
		require.Contains(t, res, k)
		require.NotEmpty(t, res[k], "%s must be non-empty", k)
	}
	assert.Equal(t, "pod", res["source"])
	assert.NotContains(t, res, "timezone", "pod fallback emits NO zone name — the key is absent, not empty-string faked")
	utc, err := time.Parse(time.RFC3339, res["utc"].(string))
	require.NoError(t, err, "utc must be RFC3339")
	assert.Equal(t, time.UTC.String(), utc.Location().String())
	local, err := time.Parse(time.RFC3339, res["local"].(string))
	require.NoError(t, err, "local must be RFC3339 (carries its own offset)")
	assert.WithinDuration(t, utc, local, 2*time.Minute, "utc and local are the same instant")
	assert.Regexp(t, `^[+-]\d{2}:\d{2}$|^Z$`, res["utc_offset"].(string))
}

// --- session_metadata -----------------------------------------------------

func TestMCPSessionMetadata_AllSessions(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("one")
	s2 := f.newSession("two")
	f.busySet[s1] = true
	withAgentServer(t, f.handler(t))
	t.Setenv("WORKSPACE_ID", "ws-meta")

	out, err := mcpSessionMetadata(context.Background(), mcpTestPassword, "", "", true, false)
	require.NoError(t, err)
	var res map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &res))

	assert.Equal(t, "ws-meta", res["workspace_id"])
	assert.Equal(t, "1.18.15", res["agent_version"])
	sessions := res["sessions"].([]any)
	require.Len(t, sessions, 2)
	byID := map[string]map[string]any{}
	for _, s := range sessions {
		m := s.(map[string]any)
		byID[m["session_id"].(string)] = m
	}
	require.Contains(t, byID, s1)
	require.Contains(t, byID, s2)
	one := byID[s1]
	assert.Equal(t, true, one["busy"])
	assert.Equal(t, float64(3), one["in_context"])
	assert.Equal(t, float64(1000), one["context_tokens"], "Epic36 formula from the fake's message page")
	assert.Equal(t, float64(2000), one["context_limit"], "p/text catalog limit")
	assert.InDelta(t, 0.5, one["context_fill"], 0.0001, "1000/2000")
	assert.Equal(t, "p/text", one["model"])
	assert.Equal(t, float64(160), one["tokens_total"], "input+output+reasoning")
	assert.NotEmpty(t, one["age"])
	assert.NotEmpty(t, one["created_at"])
	assert.Equal(t, false, byID[s2]["busy"])
}

func TestMCPSessionMetadata_SingleSession(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("one")
	f.newSession("two")
	withAgentServer(t, f.handler(t))

	out, err := mcpSessionMetadata(context.Background(), mcpTestPassword, s1, "", false, false)
	require.NoError(t, err)
	var res map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &res))
	assert.Len(t, res["sessions"].([]any), 1)
}

func TestMCPSessionMetadata_UnknownSession(t *testing.T) {
	f := newFakeAgent()
	withAgentServer(t, f.handler(t))
	_, err := mcpSessionMetadata(context.Background(), mcpTestPassword, "ses_absent", "", false, false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found")
}

// Secrecy contract: the output carries no credential material, no env
// values beyond WORKSPACE_ID, no platform internals.
func TestMCPSessionMetadata_Secrecy(t *testing.T) {
	f := newFakeAgent()
	f.newSession("one")
	withAgentServer(t, f.handler(t))
	t.Setenv("WORKSPACE_ID", "ws-meta")
	t.Setenv("LLMSAFESPACE_API_URL", "http://llmsafespaces-api.llmsafespaces.svc:8080")
	t.Setenv("AGENTD_ADMIN_TOKEN", "super-secret-admin-token")

	out, err := mcpSessionMetadata(context.Background(), mcpTestPassword, "", "", true, false)
	require.NoError(t, err)
	for _, forbidden := range []string{
		mcpTestPassword,
		"super-secret-admin-token",
		"svc.cluster.local",
		"Authorization",
		"127.0.0.1",
		"password",
	} {
		assert.NotContains(t, out, forbidden, "metadata must not leak %q", forbidden)
	}
}

// --- compact --------------------------------------------------------------

func TestMCPCompact_IdleSynchronous(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("one")
	withAgentServer(t, f.handler(t))

	out, err := mcpCompact(context.Background(), mcpTestPassword, s1, "")
	require.NoError(t, err)
	assert.Contains(t, out, "compacted")
	summary := f.lastSummary(s1)
	require.NotNil(t, summary)
	// Default summarizing model = the session's current model.
	assert.Equal(t, "p", summary["providerID"])
	assert.Equal(t, "text", summary["modelID"])
}

func TestMCPCompact_ExplicitModel(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("one")
	withAgentServer(t, f.handler(t))

	_, err := mcpCompact(context.Background(), mcpTestPassword, s1, "p/vision")
	require.NoError(t, err)
	summary := f.lastSummary(s1)
	assert.Equal(t, "p", summary["providerID"])
	assert.Equal(t, "vision", summary["modelID"])
}

func TestMCPCompact_BusyScheduled(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("mine")
	f.busySet[s1] = true
	withAgentServer(t, f.handler(t))

	start := time.Now()
	out, err := mcpCompact(context.Background(), mcpTestPassword, s1, "")
	elapsed := time.Since(start)
	require.NoError(t, err)
	assert.Less(t, elapsed, time.Second, "busy compact must return immediately (run-at-boundary)")
	assert.Contains(t, out, "scheduled")

	require.Eventually(t, func() bool {
		return f.lastSummary(s1) != nil
	}, 5*time.Second, 50*time.Millisecond, "detached summarize must fire")
}

func TestMCPCompact_OmittedID_ResolvesSingleBusy(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("mine")
	f.busySet[s1] = true
	withAgentServer(t, f.handler(t))

	out, err := mcpCompact(context.Background(), mcpTestPassword, "", "")
	require.NoError(t, err)
	assert.Contains(t, out, s1)

	// Wait for the detached summarize before ending: the goroutine
	// outlives this test otherwise, and once withAgentServer's cleanup
	// closes the stub its error path reads the package-level `log` —
	// racing the next test's withObservedLog global swap (CI data race,
	// 2026-09-14). BusyScheduled waits for the same reason.
	require.Eventually(t, func() bool {
		return f.lastSummary(s1) != nil
	}, 5*time.Second, 50*time.Millisecond, "detached summarize must fire before the test ends")
}

func TestMCPCompact_OmittedID_NoBusy(t *testing.T) {
	f := newFakeAgent()
	f.newSession("idle")
	withAgentServer(t, f.handler(t))

	_, err := mcpCompact(context.Background(), mcpTestPassword, "", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "sessionId")
}

func TestMCPCompact_OmittedID_AmbiguousBusy(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("a")
	s2 := f.newSession("b")
	f.busySet[s1] = true
	f.busySet[s2] = true
	withAgentServer(t, f.handler(t))

	_, err := mcpCompact(context.Background(), mcpTestPassword, "", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "multiple")
	assert.Contains(t, err.Error(), s1)
}

func TestMCPCompact_SummarizeFails(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("one")
	withAgentServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/summarize") {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"message":"Session compact is not available yet"}`))
			return
		}
		f.handler(t)(w, r)
	})

	_, err := mcpCompact(context.Background(), mcpTestPassword, s1, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "503")
}

// --- dispatcher + tools/list integration ----------------------------------

func TestCallMCPTool_RenameSession(t *testing.T) {
	f := newFakeAgent()
	withAgentServer(t, f.handler(t))
	out, err := callMCPTool(context.Background(), mcpTestPassword, "rename_session", map[string]any{
		"sessionId": "ses_9",
		"title":     "T",
	})
	require.NoError(t, err)
	assert.Contains(t, out, "renamed")
}

func TestCallMCPTool_RenameSession_MissingID(t *testing.T) {
	_, err := callMCPTool(context.Background(), mcpTestPassword, "rename_session", map[string]any{
		"title": "T",
	})
	assert.Error(t, err)
}

func TestCallMCPTool_GetDatetime(t *testing.T) {
	resetUserTimezone(t)
	out, err := callMCPTool(context.Background(), mcpTestPassword, "get_datetime", map[string]any{})
	require.NoError(t, err)
	assert.Contains(t, out, "utc")
	assert.Contains(t, out, `"source":"pod"`)

	out, err = callMCPTool(context.Background(), mcpTestPassword, "get_datetime", map[string]any{
		"timezone": "Asia/Tokyo",
	})
	require.NoError(t, err)
	assert.Contains(t, out, `"source":"argument"`)
	assert.Contains(t, out, "Asia/Tokyo")
	assert.Contains(t, out, "+09:00")
}

func TestCallMCPTool_SessionMetadata(t *testing.T) {
	f := newFakeAgent()
	f.newSession("one")
	withAgentServer(t, f.handler(t))
	t.Setenv("WORKSPACE_ID", "ws-dispatch")

	// all_sessions:true — the dispatch-plumbing pin stays scope-stable
	// under the #1627 default (bare args would error by design).
	out, err := callMCPTool(context.Background(), mcpTestPassword, "session_metadata", map[string]any{"allSessions": true})
	require.NoError(t, err)
	assert.Contains(t, out, "ws-dispatch")
}

func TestCallMCPTool_Compact(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("one")
	withAgentServer(t, f.handler(t))

	out, err := callMCPTool(context.Background(), mcpTestPassword, "compact", map[string]any{
		"sessionId": s1,
	})
	require.NoError(t, err)
	assert.Contains(t, out, "compacted")
}

func TestMCPHandler_ToolsList_IncludesNewTools(t *testing.T) {
	req := mcpRequest{JSONRPC: "2.0", ID: 7, Method: "tools/list"}
	body, _ := json.Marshal(req)
	w := httptest.NewRecorder()
	r := mcpAuthedRequest(body)
	mcpHandler(mcpTestPassword)(w, r)

	var resp mcpResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	tools := resp.Result.(map[string]any)["tools"].([]any)
	names := map[string]bool{}
	for _, tool := range tools {
		names[tool.(map[string]any)["name"].(string)] = true
	}
	for _, want := range []string{
		"session_list", "session_read", "dev_preview_url", "secrets_resync",
		"rename_session", "rename_workspace", "call_with_model",
		"create_session", "send_message", "get_datetime", "session_metadata",
		"compact", "abort_session",
		"trigger_list", "trigger_create", "trigger_update", "trigger_delete",
		"trigger_fires", "trigger_rotate_webhook_secret",
		"workflow_list", "workflow_create", "workflow_update",
		"workflow_delete", "workflow_run", "workflow_runs",
	} {
		assert.True(t, names[want], "%s must be in tools/list", want)
	}
}

// --- MCP seam duplicate-key refusal (#1530) -----------------------------
//
// Go's encoding/json collapses duplicated object keys SILENTLY (last
// wins) — a duplicated session_id in a tools/call body would misbind
// with zero trace (the KEY twin of the value-fragment emission slip
// the send_message recovery handles; both are model-emission shapes).
// The seam refuses such bodies with -32602 naming the duplicated
// paths: loud refusal beats guessing which copy was intended.
func TestMCPHandler_ToolsCallDuplicateKeyRefused(t *testing.T) {
	// RAW body (not json.Marshal of a map — Go maps cannot express a
	// duplicated key): the exact silent-collapse shape.
	body := []byte(`{"jsonrpc":"2.0","id":31,"method":"tools/call","params":{"name":"send_message","arguments":{"destination":"ses_A","destination":"ses_B","message":"hi"}}}`)
	w := httptest.NewRecorder()
	mcpHandler(mcpTestPassword)(w, mcpAuthedRequest(body))

	var resp struct {
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.NotNil(t, resp.Error, "a duplicated-key tools/call must be refused, not dispatched")
	assert.Equal(t, -32602, resp.Error.Code)
	assert.Contains(t, resp.Error.Message, "$.params.arguments.destination", "the refusal names the duplicated path")
	assert.Contains(t, resp.Error.Message, "re-emit the call with each key exactly once")
}

// The composition branch (r4's untested line): more duplicate
// occurrences than maxReportedDupPaths exercises the production
// "…and K more" suffix at the SEAM — the scanner-level test replicates
// the composition test-side; this row pins the actual handler line.
func TestMCPHandler_ToolsCallManyDuplicatesBoundedMessage(t *testing.T) {
	// 21 copies of one key in the arguments object → 20 duplicate
	// occurrences → 16 reported paths + "…and 4 more".
	var b strings.Builder
	b.WriteString(`{"jsonrpc":"2.0","id":37,"method":"tools/call","params":{"name":"send_message","arguments":{`)
	for i := 0; i < 21; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`"k":1`)
	}
	b.WriteString("}}}")
	w := httptest.NewRecorder()
	mcpHandler(mcpTestPassword)(w, mcpAuthedRequest([]byte(b.String())))

	var resp struct {
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
		Result *json.RawMessage `json:"result"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.NotNil(t, resp.Error, "the many-duplicate body must refuse, never dispatch")
	assert.Equal(t, -32602, resp.Error.Code)
	assert.Contains(t, resp.Error.Message, "…and 4 more", "the production composition suffix names the unreported remainder")
	assert.Contains(t, resp.Error.Message, "duplicated object key(s)")
	assert.Less(t, len(resp.Error.Message), 4096, "the refusal message is bounded kilobyte-scale")
	assert.Nil(t, resp.Result)
}

// The refusal is scoped to tools/call: other methods (and clean
// bodies) pass through to normal dispatch untouched.
func TestMCPHandler_DuplicateKeyRefusalScopedAndCleanPasses(t *testing.T) {
	// A duplicated key in a NON-tools/call method is not the seam's
	// exposure surface — normal dispatch (result or method-specific
	// error), never -32602.
	body := []byte(`{"jsonrpc":"2.0","id":32,"method":"tools/list","jsonrpc":"2.0"}`)
	w := httptest.NewRecorder()
	mcpHandler(mcpTestPassword)(w, mcpAuthedRequest(body))
	assert.NotContains(t, w.Body.String(), "-32602", "non-tools/call methods are out of scope")

	// A CLEAN tools/call reaches the tool (its own arg validation may
	// error — but never the duplicate-key refusal).
	params, _ := json.Marshal(map[string]any{
		"name":      "send_message",
		"arguments": map[string]any{"destination": "ses_A", "message": "hi"},
	})
	clean, _ := json.Marshal(mcpRequest{JSONRPC: "2.0", ID: 33, Method: "tools/call", Params: params})
	w2 := httptest.NewRecorder()
	mcpHandler(mcpTestPassword)(w2, mcpAuthedRequest(clean))
	assert.NotContains(t, w2.Body.String(), "-32602", "clean tools/call bodies never hit the refusal")
}

// r2's verified escape, pinned shut (migration layering note: the
// garbage tail is now rejected EVEN EARLIER — #1561's strict
// decodeOneDocument boundary on main refuses trailing data with
// diagnostics before the duplicate-key scan runs; the fail-closed
// scanner branch below it remains as parser-divergence defense).
// Whatever layer catches it: refused, never dispatched.
func TestMCPHandler_ToolsCallTrailingGarbageDuplicateKeyRefused(t *testing.T) {
	body := []byte(`{"jsonrpc":"2.0","id":34,"method":"tools/call","params":{"name":"send_message","arguments":{"destination":"ses_A","destination":"ses_B","message":"hi"}}} junk`)
	w := httptest.NewRecorder()
	mcpHandler(mcpTestPassword)(w, mcpAuthedRequest(body))

	var resp struct {
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
		Result *json.RawMessage `json:"result"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.NotNil(t, resp.Error, "a garbage-tailed duplicate-key tools/call must be refused, never dispatched")
	assert.Equal(t, -32700, resp.Error.Code, "trailing garbage refuses as a parse error")
	assert.Nil(t, resp.Result, "nothing dispatches")

	// And the garbage tail WITHOUT duplicate keys also refuses — the
	// strict boundary applies to every tools/call body, dupes or not.
	tailOnly := []byte(`{"jsonrpc":"2.0","id":35,"method":"tools/call","params":{"name":"get_datetime","arguments":{}}} x`)
	w2 := httptest.NewRecorder()
	mcpHandler(mcpTestPassword)(w2, mcpAuthedRequest(tailOnly))
	assert.Contains(t, w2.Body.String(), "-32700", "garbage-tailed tools/call bodies refuse regardless of duplicate presence")
}

// r3: the raw-body read is bounded (migrated onto #1561's socialized
// cap — maxMCPBodyBytes, 1MiB, 413 on trip; the #1562 lane's own
// 16MiB layer was reconciled into that boundary at migration) — an
// over-limit tools/call body refuses as a parse error and never
// dispatches.
func TestMCPHandler_ToolsCallBodyLimitRefused(t *testing.T) {
	pad := strings.Repeat("x", 1<<20) // > the 1MiB cap
	body := []byte(`{"jsonrpc":"2.0","id":36,"method":"tools/call","params":{"name":"send_message","arguments":{"destination":"ses_A","message":"` + pad + `"}}}`)
	w := httptest.NewRecorder()
	mcpHandler(mcpTestPassword)(w, mcpAuthedRequest(body))

	assert.Equal(t, http.StatusRequestEntityTooLarge, w.Code, "over-limit rides 413 (#1561's classification)")
	var resp struct {
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
		Result *json.RawMessage `json:"result"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.NotNil(t, resp.Error, "an over-limit body must refuse, never dispatch")
	assert.Equal(t, -32700, resp.Error.Code)
	assert.Contains(t, resp.Error.Message, "byte cap")
	assert.Nil(t, resp.Result)
}

// Every tool sits behind the Basic gate — the per-tool 401 probe.
func TestMCPHandler_EveryToolRequiresAuth(t *testing.T) {
	for _, tool := range []string{
		"session_list", "session_read", "rename_session", "rename_workspace",
		"call_with_model", "create_session", "send_message", "abort_session", "get_datetime",
		"session_metadata", "compact", "secrets_resync", "dev_preview_url",
		"trigger_list", "trigger_create", "trigger_update", "trigger_delete",
		"trigger_fires", "trigger_rotate_webhook_secret",
		"workflow_list", "workflow_create", "workflow_update",
		"workflow_delete", "workflow_run", "workflow_runs",
	} {
		params, _ := json.Marshal(map[string]any{"name": tool, "arguments": map[string]any{}})
		req := mcpRequest{JSONRPC: "2.0", ID: 1, Method: "tools/call", Params: params}
		body, _ := json.Marshal(req)
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/v1/mcp", newBodyReader(body))
		r.Header.Set("Authorization", "Basic "+basicAuth("wrong"))
		mcpHandler(mcpTestPassword)(w, r)
		assert.Equal(t, http.StatusUnauthorized, w.Code, "%s must sit behind the gate", tool)
	}
}

// --- full-stack JSON-RPC integration (L1) ---------------------------------

func TestMCPHandler_RenameWorkspaceFullStack(t *testing.T) {
	var gotPath string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.WriteHeader(http.StatusNoContent)
	}))
	defer api.Close()
	setupRenameWorkspaceEnv(t, api)

	params, _ := json.Marshal(map[string]any{
		"name":      "rename_workspace",
		"arguments": map[string]any{"name": "Full Stack"},
	})
	req := mcpRequest{JSONRPC: "2.0", ID: 8, Method: "tools/call", Params: params}
	body, _ := json.Marshal(req)
	w := httptest.NewRecorder()
	r := mcpAuthedRequest(body)
	mcpHandler(mcpTestPassword)(w, r)

	var resp mcpResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	result := resp.Result.(map[string]any)
	assert.Nil(t, result["isError"], "tool must succeed: %v", result)
	content := result["content"].([]any)
	first := content[0].(map[string]any)
	assert.Contains(t, first["text"], "renamed")
	assert.Equal(t, "/internal/v1/workspace-rename", gotPath)
}

func TestMCPHandler_CallWithModelFullStack(t *testing.T) {
	f := newFakeAgent()
	withAgentServer(t, f.handler(t))
	dir := t.TempDir()
	png := filepath.Join(dir, "cam.png")
	require.NoError(t, os.WriteFile(png, []byte("imagedata"), 0o600))

	params, _ := json.Marshal(map[string]any{
		"name": "call_with_model",
		"arguments": map[string]any{
			"prompt": "what is this",
			"model":  "p/vision",
			"images": []string{png},
		},
	})
	req := mcpRequest{JSONRPC: "2.0", ID: 9, Method: "tools/call", Params: params}
	body, _ := json.Marshal(req)
	w := httptest.NewRecorder()
	r := mcpAuthedRequest(body)
	mcpHandler(mcpTestPassword)(w, r)

	var resp mcpResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	result := resp.Result.(map[string]any)
	assert.Nil(t, result["isError"], "%v", result)

	var carrierID string
	require.Len(t, f.titles, 1)
	for id := range f.titles {
		carrierID = id
	}
	parts := f.sentFor(carrierID)[0]["parts"].([]any)
	require.Len(t, parts, 2)
	file := parts[1].(map[string]any)
	assert.Contains(t, file["url"], "data:image/png;base64,")
}

func TestMCPHandler_CompactBusyFullStack(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("current")
	f.busySet[s1] = true
	withAgentServer(t, f.handler(t))

	params, _ := json.Marshal(map[string]any{
		"name":      "compact",
		"arguments": map[string]any{},
	})
	req := mcpRequest{JSONRPC: "2.0", ID: 10, Method: "tools/call", Params: params}
	body, _ := json.Marshal(req)
	w := httptest.NewRecorder()
	r := mcpAuthedRequest(body)
	mcpHandler(mcpTestPassword)(w, r)

	var resp mcpResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	result := resp.Result.(map[string]any)
	assert.Nil(t, result["isError"], "%v", result)
	content := result["content"].([]any)
	text := content[0].(map[string]any)["text"].(string)
	assert.Contains(t, text, "scheduled")
	require.Eventually(t, func() bool {
		return f.lastSummary(s1) != nil
	}, 5*time.Second, 50*time.Millisecond)
}

// The FIFO wedge (review finding, PR #1364): a named pipe passes a
// size-0 stat, then ReadFile blocks forever — file I/O ignores the
// context, so the tool call would wedge. Regular-file gate + capped
// read must refuse it up front.
func TestMCPCallWithModel_FIFORefused(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("mkfifo is linux/unix-only")
	}
	f := newFakeAgent()
	withAgentServer(t, f.handler(t))
	dir := t.TempDir()
	fifo := filepath.Join(dir, "pipe.png")
	require.NoError(t, syscall.Mkfifo(fifo, 0o600))

	done := make(chan error, 1)
	go func() {
		_, err := mcpCallWithModel(context.Background(), mcpTestPassword, "p", "p/vision", []string{fifo})
		done <- err
	}()
	select {
	case err := <-done:
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not a regular file")
	case <-time.After(5 * time.Second):
		t.Fatal("loadImages wedged on the FIFO — the regular-file gate is missing")
	}
}

// A file that grows between stat and read (TOCTOU) is capped by the
// read itself, not trusted by its earlier stat.
func TestMCPCallWithModel_ReadCapTOCTOU(t *testing.T) {
	f := newFakeAgent()
	withAgentServer(t, f.handler(t))
	dir := t.TempDir()
	oversize := filepath.Join(dir, "big.png")
	require.NoError(t, os.WriteFile(oversize, make([]byte, imageMaxFileBytes+2), 0o600))

	_, err := mcpCallWithModel(context.Background(), mcpTestPassword, "p", "p/vision", []string{oversize})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "per-image cap")
}

// --- send_message ---------------------------------------------------------
//
// Origin attribution contract (#1465): the caller's session ID arrives
// as an INJECTED from_session_id argument (the platform's opencode
// plugin stamps it from the harness's tool context — the LLM never
// supplies it; the tools/list schema does not advertise it). agentd
// validates it by ID (SessionExists — the #1452-immune probe), stamps
// the agent-message-v1 sentinel, and echoes origin in the result.
// Missing/invalid origin refuses delivery outright: every delivered
// agent message carries attribution.

func TestMCPSendMessage_IdleTarget(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("target")
	caller := f.newSession("caller")
	withAgentServer(t, f.handler(t))

	out, err := mcpSendMessage(context.Background(), mcpTestPassword, s1, "please continue", caller)
	require.NoError(t, err)
	assert.Contains(t, out, `"delivering"`)
	assert.Contains(t, out, fmt.Sprintf(`"origin":%q`, caller))
	assert.Contains(t, out, `"origin_mode":"injected"`)

	require.Eventually(t, func() bool {
		bodies := f.sentFor(s1)
		return len(bodies) == 1
	}, 5*time.Second, 50*time.Millisecond, "detached delivery must land")
	parts := f.sentFor(s1)[0]["parts"].([]any)
	delivered := parts[0].(map[string]any)["text"].(string)
	assert.True(t, strings.HasPrefix(delivered, "<!-- lsp:agent-message-v1 "),
		"delivered text must open with the sentinel, got %q", delivered)
	assert.Contains(t, delivered, `"fromSession":"`+caller+`"`)
	assert.Contains(t, delivered, `"mode":"injected"`)
	assert.True(t, strings.HasSuffix(delivered, "\nplease continue"), "payload follows the sentinel line")
	_, hasModel := f.sentFor(s1)[0]["model"]
	assert.False(t, hasModel, "no model override — the target runs its own default")
}

func TestMCPSendMessage_BusyTargetQueues(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("busy-target")
	caller := f.newSession("caller")
	f.busySet[s1] = true
	withAgentServer(t, f.handler(t))

	out, err := mcpSendMessage(context.Background(), mcpTestPassword, s1, "next: run the tests", caller)
	require.NoError(t, err)
	assert.Contains(t, out, "delivering_after_current_turn")
	assert.Contains(t, out, fmt.Sprintf(`"origin":%q`, caller))

	// While the target stays busy, the detached POST blocks server-side
	// — it must ARRIVE (sentinel) but never DELIVER (the L2 test proves
	// this shape on the real binary; the L1 fake mirrors it).
	require.Eventually(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.msgArrived[s1]) == 1
	}, 2*time.Second, 25*time.Millisecond, "the detached POST must arrive and be held")
	require.Never(t, func() bool { return len(f.sentFor(s1)) > 0 }, 300*time.Millisecond, 50*time.Millisecond,
		"no delivery while the target is busy")

	// Stand in for the busy turn ending: the blocked POST then delivers
	// at the boundary.
	f.mu.Lock()
	f.busySet[s1] = false
	f.mu.Unlock()

	require.Eventually(t, func() bool {
		return len(f.sentFor(s1)) == 1
	}, 7*time.Second, 50*time.Millisecond, "delivery lands once the turn ends (boundary)")
	f.awaitMsgDone(t, s1, 1)
	parts := f.sentFor(s1)[0]["parts"].([]any)
	delivered := parts[0].(map[string]any)["text"].(string)
	assert.True(t, strings.HasPrefix(delivered, "<!-- lsp:agent-message-v1 "))
	assert.True(t, strings.HasSuffix(delivered, "\nnext: run the tests"))
}

func TestMCPSendMessage_UnknownSession(t *testing.T) {
	f := newFakeAgent()
	caller := f.newSession("caller")
	f.newSession("real")
	withAgentServer(t, f.handler(t))

	_, err := mcpSendMessage(context.Background(), mcpTestPassword, "ses_absent", "hi", caller)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found")
}

func TestMCPSendMessage_MissingArgs(t *testing.T) {
	f := newFakeAgent()
	withAgentServer(t, f.handler(t))
	for _, tc := range []struct {
		name, target, message, injected string
	}{
		{"no target", "", "hi", "ses_2"},
		{"blank message", "ses_1", "   ", "ses_2"},
		{"no origin at all", "ses_1", "hi", ""},
		{"blank injected only", "ses_1", "hi", "  "},
	} {
		_, err := mcpSendMessage(context.Background(), mcpTestPassword, tc.target, tc.message, tc.injected)
		require.Error(t, err, tc.name)
	}
	assert.Empty(t, f.sentBodies, "no delivery without valid args")
	assert.Empty(t, f.msgArrived, "no wire traffic at all without valid args")
}

// The ALWAYS-ATTRIBUTED invariant (#1849 tightening): origin is
// platform-injected ONLY. Absent injection (plugin missing/drifted —
// a degraded pod) there is nothing to attribute, so delivery refuses
// and the error names the platform-side cause. The former
// from_session_id self-declared fallback is gone: the agent is never
// responsible for supplying its own return address.
func TestMCPSendMessage_NoOriginAtAllRefusesDelivery(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("target")
	withAgentServer(t, f.handler(t))

	_, err := mcpSendMessage(context.Background(), mcpTestPassword, s1, "hi", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "plugin", "the error must name the platform-side cause")
	assert.Contains(t, err.Error(), "degraded pod")
	assert.NotContains(t, err.Error(), "from_session_id", "the fallback is gone — the error must not teach it")
	assert.Empty(t, f.msgArrived, "nothing may reach the wire — delivery without attribution is forbidden")
}

// Injection is the platform's attestation and wins over any
// model-supplied value — the mode label must reflect the trustworthy
// source, and the model's copy never downgrades it.
func TestMCPSendMessage_InjectionWinsOverDeclared(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("target")
	caller := f.newSession("caller")
	decoy := f.newSession("decoy")
	withAgentServer(t, f.handler(t))

	out, err := mcpSendMessage(context.Background(), mcpTestPassword, s1, "hi", caller)
	require.NoError(t, err)
	assert.Contains(t, out, fmt.Sprintf(`"origin":%q`, caller))
	assert.Contains(t, out, `"origin_mode":"injected"`)
	assert.NotContains(t, out, decoy)
}

func TestMCPSendMessage_OriginUnknownIDRefusesDelivery(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("target")
	withAgentServer(t, f.handler(t))

	_, err := mcpSendMessage(context.Background(), mcpTestPassword, s1, "hi", "ses_ghost")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ses_ghost")
	assert.Empty(t, f.msgArrived, "an unattributable origin must never deliver")
}

func TestMCPSendMessage_OriginProbeIndeterminateRefusesDelivery(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("target")
	caller := f.newSession("caller")
	inner := f.handler(t)
	withAgentServer(t, func(w http.ResponseWriter, r *http.Request) {
		// Fail ONLY the bare by-ID GET; everything else serves normally.
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/session/") &&
			!strings.Contains(strings.TrimPrefix(r.URL.Path, "/session/"), "/") {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		inner(w, r)
	})

	_, err := mcpSendMessage(context.Background(), mcpTestPassword, s1, "hi", caller)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "500")
	assert.Empty(t, f.msgArrived)
}

// Self-send (from == target): no DELIVERY special case — the result now
// carries the #1525 warning (pinned by the SelfSendGuard rows below);
// the sentinel still carries the caller's own ID and delivery schedules
// as the next turn.
func TestMCPSendMessage_SelfSend(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("self")
	f.busySet[s1] = true // the caller's own turn is running the tool
	withAgentServer(t, f.handler(t))

	out, err := mcpSendMessage(context.Background(), mcpTestPassword, s1, "follow-up after this turn", s1)
	require.NoError(t, err)
	assert.Contains(t, out, "delivering_after_current_turn")
	assert.Contains(t, out, fmt.Sprintf(`"origin":%q`, s1))
	assert.Contains(t, out, `"origin_mode":"injected"`)

	f.mu.Lock()
	f.busySet[s1] = false
	f.mu.Unlock()
	require.Eventually(t, func() bool { return len(f.sentFor(s1)) == 1 }, 7*time.Second, 50*time.Millisecond)
	f.awaitMsgDone(t, s1, 1)
	parts := f.sentFor(s1)[0]["parts"].([]any)
	delivered := parts[0].(map[string]any)["text"].(string)
	assert.True(t, strings.HasPrefix(delivered, "<!-- lsp:agent-message-v1 "))
	assert.Contains(t, delivered, `"fromSession":"`+s1+`"`)
}

// A re-sent message whose payload already carries a sentinel (copied
// from a prior hop) must never double-sentinel: compose strips the
// leading line and stamps exactly one, carrying the CURRENT origin.
func TestMCPSendMessage_ResendNeverDoubleSentinels(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("target")
	caller := f.newSession("caller")
	withAgentServer(t, f.handler(t))

	preSentineled := "<!-- lsp:agent-message-v1 {\"fromSession\":\"ses_priorhop\"} -->\nforwarded payload"
	_, err := mcpSendMessage(context.Background(), mcpTestPassword, s1, preSentineled, caller)
	require.NoError(t, err)
	require.Eventually(t, func() bool { return len(f.sentFor(s1)) == 1 }, 5*time.Second, 50*time.Millisecond)
	f.awaitMsgDone(t, s1, 1)

	parts := f.sentFor(s1)[0]["parts"].([]any)
	delivered := parts[0].(map[string]any)["text"].(string)
	assert.Equal(t, 1, strings.Count(delivered, "<!-- lsp:agent-message-v1 "),
		"exactly one sentinel line, never stacked")
	assert.Contains(t, delivered, `"fromSession":"`+caller+`"`)
	assert.NotContains(t, delivered, "ses_priorhop", "the current origin replaces the prior hop's")
	assert.True(t, strings.HasSuffix(delivered, "\nforwarded payload"))
}

// The model-facing schema advertises exactly destination + messageFile
// + message (#1849 tightening, #2030b body shapes): from_session_id is
// GONE (origin is platform-injected; the agent never supplies its own
// return address) and lsp_injected_session (the platform plugin's
// harness-attested key) must stay invisible — an advertised attestation
// key invites spoofing the mode label. Message must be the LAST
// property on the wire: the 5 live send_message corruptions all died
// resuming structural emission after the long prose string (Unterminated
// string / Expected '}'); write/edit-style long-string-last
// ordering never corrupts. messageFile (a short PATH argument — the
// #2030b emission-safe body transport) is discrete and sits before
// message.
func TestMCPSendMessage_SchemaInjectedOnly_MessageLast(t *testing.T) {
	req := mcpRequest{JSONRPC: "2.0", ID: 1, Method: "tools/list"}
	body, _ := json.Marshal(req)
	w := httptest.NewRecorder()
	r := mcpAuthedRequest(body)
	mcpHandler(mcpTestPassword)(w, r)

	// ORDER must be asserted on the RAW wire bytes: unmarshaling into
	// map[string]any destroys key order (Go maps are unordered), and
	// the whole point of the ordered RawMessage schema is the byte
	// order the model actually sees.
	raw := w.Body.Bytes()
	var resp mcpResponse
	require.NoError(t, json.Unmarshal(raw, &resp))
	tools := resp.Result.(map[string]any)["tools"].([]any)
	found := false
	for _, tool := range tools {
		if tt := tool.(map[string]any); tt["name"] == "send_message" {
			found = true
		}
	}
	require.True(t, found, "send_message must be advertised")

	// Extract the send_message schema's raw bytes from the body.
	// Match the registry key (`"name":"send_message"`), not the bare
	// tool name: other tools' descriptions reference send_message and
	// would match first.
	idx := bytes.Index(raw, []byte(`"name":"send_message"`))
	require.GreaterOrEqual(t, idx, 0)
	seg := raw[idx:]
	var schema struct {
		Properties map[string]any `json:"properties"`
		Required   []string       `json:"required"`
	}
	sidx := bytes.Index(seg, []byte(`"properties"`))
	require.GreaterOrEqual(t, sidx, 0)
	// decode the properties object value ({...}) that follows the key;
	// json.Decoder.Decode cannot cross the key's colon after Token(),
	// so position the reader at the opening brace.
	bidx := bytes.IndexByte(seg[sidx:], '{')
	require.GreaterOrEqual(t, bidx, 0)
	dec := json.NewDecoder(bytes.NewReader(seg[sidx+bidx:]))
	var propsRaw json.RawMessage
	require.NoError(t, dec.Decode(&propsRaw), "decode the properties object")
	require.NoError(t, json.Unmarshal(propsRaw, &schema.Properties))
	assert.ElementsMatch(t, []string{"destination", "messageFile", "message"}, mcpSchemaKeys(schema.Properties),
		"no from_session_id — origin is injected, never model-supplied; messageFile joins as the #2030b emission-safe body transport")
	// `required` is a sibling of `properties` — decode it separately.
	ridx := bytes.Index(seg, []byte(`"required"`))
	require.GreaterOrEqual(t, ridx, 0)
	raidx := bytes.IndexByte(seg[ridx:], '[')
	require.GreaterOrEqual(t, raidx, 0)
	rest := seg[ridx+raidx:]
	end := bytes.IndexByte(rest, ']')
	require.GreaterOrEqual(t, end, 0)
	var required []string
	require.NoError(t, json.Unmarshal(rest[:end+1], &required))
	assert.ElementsMatch(t, []string{"destination"}, required,
		"destination only — the body is exactly-one-of message|messageFile, enforced at dispatch")
	// Wire ORDER (this is why the schema is ordered RawMessage, not a
	// Go map): message last; messageFile (a short PATH argument — the
	// #2030b mitigation) sits with the discrete keys before it.
	assert.Equal(t, []string{"destination", "messageFile", "message"}, propertyOrder(propsRaw),
		"destination first, messageFile mid (a short path arg), message LAST — long-string-last ordering (the alphabetical-coincidence note is superseded: message < messageFile, so the explicit order is load-bearing)")
}

// --- catalog-wide emission-shape invariant (#1849) ------------------------
//
// glm-class models latch into duplicate-key runaway when a long
// freeform string (or repetition-prone bulk array) is emitted with
// structural keys still owed AFTER it, and when repetition-prone bulk
// fields come first in repeated-skeleton payloads. The live evidence:
// send_message corrupted 5/5 with `message` opening the object;
// board_create_story/board_update_story runaways (#1832, #1849) with
// acceptanceCriteria/dependsOn/description emitted before the discrete
// ids (alphabetical map marshaling put them first). The safe shape —
// proven by bash/read/edit/write across thousands of calls — is
// discrete/scalar keys first, bulk arrays mid, longest freeform string
// LAST. This test pins that shape for EVERY tool in the catalog, on
// the raw wire bytes (order-preserving), recursively into nested
// object schemas.
//
// bulkLast fields are the long-freeform/bulk set; anything not in the
// set is discrete (ids, flags, short enums). A schema violates the
// invariant when a bulk property appears before ANY non-bulk property.
var emissionBulkFields = map[string]bool{
	"prompt": true, "message": true, "description": true, "outcome": true,
	"tasks": true, "content": true, "notes": true, "text": true,
	"body": true, "patch": true, "input": true, "trigger": true,
	"workflow": true, "acceptanceCriteria": true, "dependsOn": true,
	"images": true, "handler": true, "reasoning": true,
}

func assertBulkLastInvariant(t *testing.T, propsOrder []string, where string) {
	t.Helper()
	bulkSeen := false
	for _, k := range propsOrder {
		if emissionBulkFields[k] {
			bulkSeen = true
		} else if bulkSeen {
			t.Errorf("%s: bulk field precedes discrete field %q — wire order %v (discrete first, longest freeform LAST; #1849)",
				where, k, propsOrder)
		}
	}
}

func TestMCPCatalogEmissionShape_BulkLastEverywhere(t *testing.T) {
	req := mcpRequest{JSONRPC: "2.0", ID: 1, Method: "tools/list"}
	body, _ := json.Marshal(req)
	w := httptest.NewRecorder()
	r := mcpAuthedRequest(body)
	mcpHandler(mcpTestPassword)(w, r)
	raw := w.Body.Bytes()

	// Walk the raw bytes tool by tool: find each "name":"<tool>" entry
	// and its properties objects in wire order (json.Decoder over the
	// raw segment preserves byte order; unmarshaling into Go maps
	// would destroy it).
	var resp struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	require.NoError(t, json.Unmarshal(raw, &resp))
	require.NotEmpty(t, resp.Result.Tools)

	for _, tool := range resp.Result.Tools {
		key := `"name":"` + tool.Name + `"`
		idx := bytes.Index(raw, []byte(key))
		require.GreaterOrEqual(t, idx, 0, "tool %s not found in raw body", tool.Name)
		// segment: from this tool's name to the next tool's name (or end)
		seg := raw[idx:]
		if next := bytes.Index(raw[idx+len(key):], []byte(`"name":"`)); next >= 0 {
			seg = seg[:len(key)+next]
		}
		for _, at := range bytesAllIndexes(seg, []byte(`"properties"`)) {
			b := bytes.IndexByte(seg[at:], '{')
			if b < 0 {
				continue
			}
			dec := json.NewDecoder(bytes.NewReader(seg[at+b:]))
			var propsObj json.RawMessage
			if err := dec.Decode(&propsObj); err != nil {
				continue // not a properties object (e.g. inside a description string is impossible — escaped)
			}
			order := propertyOrder(propsObj)
			if len(order) == 0 {
				continue
			}
			assertBulkLastInvariant(t, order, tool.Name+".properties")
		}
	}
}

func bytesAllIndexes(haystack, needle []byte) []int {
	var out []int
	for i := 0; ; {
		j := bytes.Index(haystack[i:], needle)
		if j < 0 {
			return out
		}
		out = append(out, i+j)
		i += j + 1
	}
}

// #1849 review r1: the legacy session_id spelling (destination's
// one-release alias) must deliver at the HANDLER level — the alias is
// what prior-call precedent in a live model's context emits during
// transition.
// --- post-v3 destination-injection recovery (2026-11-14 live shapes) ---
//
// The emission now injects escaped-JSON fragments INTO the destination
// string value (TARGET","message":"<prose>" } — the fragment vocabulary
// moved; two live losses tonight, both with a clean leading id). The
// generalized recovery splits at the first quote and delivers to the
// leading ref with a loud warning. The two probes below are the EXACT
// live shapes.

// --- recoverInjectedDestination direct unit tests (r1 review B1: the
// sibling extractor's pinned convention — rejection table, acceptance
// half, boundaries, the v1-continuity claim, precedence) ---

func TestRecoverInjectedDestination_RejectionTable(t *testing.T) {
	// CONTRACT (post-v3, 2026-11-14): rows whose LEADING ref is a valid
	// target (junk/empty/malformed embedded origins, trailing }junk,
	// multi-mark) NO LONGER refuse recovery at handler level - they fall
	// through to recoverInjectedDestination and DELIVER to the leading
	// id with the generic warning (the #2030 intent-preserving
	// inversion, pinned at handler level by
	// TestMCPSendMessage_V1ValidOriginKeepsRichRecovery and the
	// InjectedDestination live-shape pins; the junk-origin fall-through
	// itself is pinned by TestMCPSendMessage_V1MarkJunkOriginFalls-
	// ThroughToGenericRecovery). THIS unit table pins the EXTRACTOR's
	// own rejections: these rows must return ok=false so the caller's
	// fall-through has something to fall through TO.
	for _, tc := range []struct {
		name, v string
	}{
		{"clean ses_ id", "ses_abc123"},
		{"clean phrase", "calm-otter-naps"},
		{"empty", ""},
		{"leading quote", `","message":"x`},
		{"ContainsAny hit, no quote (brace only)", "ses_abc{}"},
		{"tail-guard rejection: quote but neither key-colon nor brace", `ses_abc"justtext`},
		{"target fails recoverableRefForm (not ses_, not phrase)", `zzz","message":"x}`},
		{"over-length target (125+ chars after ses_)", "ses_" + strings.Repeat("a", 125) + `","message":"x`},
		{"junk with quote+brace, invalid leading ref (alphabet gate — no ses_ prefix)", "random text with quotes and braces but no valid leading ref"},
	} {
		target, ok := recoverInjectedDestination(tc.v)
		assert.False(t, ok, tc.name+": must NOT recover")
		assert.Empty(t, target, tc.name)
	}
}

func TestRecoverInjectedDestination_Acceptance(t *testing.T) {
	for _, tc := range []struct {
		name, v, want string
	}{
		{"live shape: brace + prose", `torrid-oxbow-indicates","message":"this is the last probe — full report follows"}`, "torrid-oxbow-indicates"},
		{"live shape: brace-less, prose tail", `rainy-welder-restricts","message":"ruling (b) posted on PR 2009 — reopen, CI`, "rainy-welder-restricts"},
		{"brace-only arm", `ses_abc"}`, "ses_abc"},
		{"key-colon arm, no brace", `ses_abc","message":"x`, "ses_abc"},
		{"v1 shape with JUNK origin (continuity: the old extractor rejects the junk origin; this path recovers the target)", `ses_abc","lsp_injected_session":"JUNK_NOT_AN_ID"}`, "ses_abc"},
		{"ses_ 124-char boundary + injection", "ses_" + strings.Repeat("a", 124) + `","message":"x`, "ses_" + strings.Repeat("a", 124)},
	} {
		target, ok := recoverInjectedDestination(tc.v)
		assert.True(t, ok, tc.name+": must recover")
		assert.Equal(t, tc.want, target, tc.name)
	}
}

// TestRecoverInjectedDestination_V1Precedence — a VALID-origin v1 shape
// keeps the OLD extractor (splitDuplicatedArgFragment) and its richer
// embedded-origin-mismatch warnings; the generalized path only fires
// when the old extractor rejects (r1 review B3: precedence pinned).
func TestMCPSendMessage_V1ValidOriginKeepsRichRecovery(t *testing.T) {
	f := newFakeAgent()
	target := f.newSession("target")
	origin := f.newSession("origin")
	withAgentServer(t, f.handler(t))

	// v1 shape with a VALID embedded origin: splitDuplicatedArgFragment
	// handles it — the result carries the #1530-specific warning, not
	// the generic injection warning.
	req := mcpRequest{JSONRPC: "2.0", ID: 1, Method: "tools/call",
		Params: marshalParams(t, map[string]any{
			"name": "send_message",
			"arguments": map[string]any{
				"destination":          target + `","lsp_injected_session":"` + origin + `"}`,
				"message":              "v1-shape precedence probe",
				"lsp_injected_session": origin,
			},
		})}
	body, _ := json.Marshal(req)
	w := httptest.NewRecorder()
	r := mcpAuthedRequest(body)
	mcpHandler(mcpTestPassword)(w, r)

	var resp struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.NotEmpty(t, resp.Result.Content)
	assert.Contains(t, resp.Result.Content[0].Text, "duplicated-argument fragment",
		"the v1 shape keeps the OLD extractor's richer warning")
	assert.NotContains(t, resp.Result.Content[0].Text, "injected JSON fragments",
		"the generic injection warning must not co-fire on v1-valid shapes")
}

// TestMCPSendMessage_RecoveredNonexistentTargetFailsLoudly — a
// recovered destination that does not EXIST fails with the STRIPPED id
// named (the diagnosability improvement over the pre-recovery mangled
// blob; r1 review B2).
func TestMCPSendMessage_RecoveredNonexistentTargetFailsLoudly(t *testing.T) {
	f := newFakeAgent()
	caller := f.newSession("caller")
	withAgentServer(t, f.handler(t))

	req := mcpRequest{JSONRPC: "2.0", ID: 1, Method: "tools/call",
		Params: marshalParams(t, map[string]any{
			"name": "send_message",
			"arguments": map[string]any{
				"destination":          `ses_ghost_recoverable","message":"x}`,
				"message":              "must fail loudly naming the stripped id",
				"lsp_injected_session": caller,
			},
		})}
	body, _ := json.Marshal(req)
	w := httptest.NewRecorder()
	r := mcpAuthedRequest(body)
	mcpHandler(mcpTestPassword)(w, r)

	var resp struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.NotEmpty(t, resp.Result.Content)
	assert.Contains(t, resp.Result.Content[0].Text, "ses_ghost_recoverable",
		"the error names the STRIPPED id — diagnosable, not the injected blob")
	// r2 B7 - the DISCRIMINATING half: pre-recovery code failed with the
	// whole injected blob (which CONTAINS the stripped id as a substring,
	// so a Contains pin passes either way). The stripped form must NOT
	// carry the injected tail.
	assert.NotContains(t, resp.Result.Content[0].Text, `","message":"`,
		"the error names the clean stripped id, not the injected blob")
}

func TestMCPSendMessage_V1MarkJunkOriginFallsThroughToGenericRecovery(t *testing.T) {
	// r2 B8: a v1 MARK with a REJECTED (junk) embedded origin — the old
	// extractor refuses, the generalized path recovers the target, and
	// the GENERIC injection warning fires (not the rich v1 warning).
	// A regression confined to this composition would pass the whole
	// suite without this pin.
	f := newFakeAgent()
	target := f.newSession("target")
	caller := f.newSession("caller")
	withAgentServer(t, f.handler(t))

	dest := target + `","lsp_injected_session":"JUNK_NOT_AN_ID"}`
	req := mcpRequest{JSONRPC: "2.0", ID: 1, Method: "tools/call",
		Params: marshalParams(t, map[string]any{
			"name": "send_message",
			"arguments": map[string]any{
				"destination":          dest,
				"message":              "junk-origin fall-through probe",
				"lsp_injected_session": caller,
			},
		})}
	body, _ := json.Marshal(req)
	w := httptest.NewRecorder()
	r := mcpAuthedRequest(body)
	mcpHandler(mcpTestPassword)(w, r)

	var resp struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.NotEmpty(t, resp.Result.Content)
	assert.NotContains(t, resp.Result.Content[0].Text, "Error:", "falls through and delivers to the leading id")
	assert.Contains(t, resp.Result.Content[0].Text, "injected JSON fragments",
		"the GENERIC injection warning fires")
	assert.NotContains(t, resp.Result.Content[0].Text, "duplicated-argument fragment",
		"the rich v1 warning must not co-fire")
	require.Eventually(t, func() bool { return len(f.sentFor(target)) == 1 }, 5*time.Second, 50*time.Millisecond)
}

func TestMCPSendMessage_InjectedDestinationRecovers_HandlerLevel(t *testing.T) {
	f := newFakeAgent()
	target := f.newSession("target")
	caller := f.newSession("caller")
	withAgentServer(t, f.handler(t))

	dest := target + `","message":"this is the last probe — the result is: short clean, long send payloads still storm — full report follows"}`
	req := mcpRequest{JSONRPC: "2.0", ID: 1, Method: "tools/call",
		Params: marshalParams(t, map[string]any{
			"name": "send_message",
			"arguments": map[string]any{
				"destination":          dest,
				"message":              "probe sequence complete: short payloads emit clean",
				"lsp_injected_session": caller,
			},
		})}
	body, _ := json.Marshal(req)
	w := httptest.NewRecorder()
	r := mcpAuthedRequest(body)
	mcpHandler(mcpTestPassword)(w, r)

	var resp struct {
		Result struct {
			StructuredContent map[string]any `json:"structuredContent"`
			Content           []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.NotEmpty(t, resp.Result.Content)
	assert.NotContains(t, resp.Result.Content[0].Text, "Error:",
		"the injected destination recovers and delivers")
	assert.Contains(t, resp.Result.Content[0].Text, `"warning"`,
		"the recovery warns loudly")
	require.Eventually(t, func() bool { return len(f.sentFor(target)) == 1 }, 5*time.Second, 50*time.Millisecond,
		"delivered to the leading id")
}

func TestMCPSendMessage_InjectedDestinationNoCloseBraceStillRecovers(t *testing.T) {
	f := newFakeAgent()
	target := f.newSession("rainy-welder")
	caller := f.newSession("caller")
	withAgentServer(t, f.handler(t))

	dest := target + `","message":"ruling (b) posted on PR 2009 — reopen, apply alias entry, catch up vs main, re-push, CI, /review`
	req := mcpRequest{JSONRPC: "2.0", ID: 1, Method: "tools/call",
		Params: marshalParams(t, map[string]any{
			"name": "send_message",
			"arguments": map[string]any{
				"destination":          dest,
				"message":              "end of turn",
				"lsp_injected_session": caller,
			},
		})}
	body, _ := json.Marshal(req)
	w := httptest.NewRecorder()
	r := mcpAuthedRequest(body)
	mcpHandler(mcpTestPassword)(w, r)

	var resp struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.NotEmpty(t, resp.Result.Content)
	assert.NotContains(t, resp.Result.Content[0].Text, "Error:", "the brace-less injection still recovers")
	require.Eventually(t, func() bool { return len(f.sentFor(target)) == 1 }, 5*time.Second, 50*time.Millisecond)
}

func TestMCPSendMessage_CleanDestinationNeverMangled(t *testing.T) {
	f := newFakeAgent()
	target := f.newSession("target")
	caller := f.newSession("caller")
	withAgentServer(t, f.handler(t))

	// A destination that merely CONTAINS a quote-shaped prefix is not
	// the shape: non-recoverable prefixes fall to the normal error path
	// unmangled.
	_, err := mcpSendMessage(context.Background(), mcpTestPassword, `weird"quote`+target, "hi", caller)
	require.Error(t, err, "a quote-containing destination is not silently recovered unless the leading ref is valid")
	assert.Empty(t, f.msgArrived)
}

// The retired session_id spelling of destination no longer delivers:
// it is ignored and the call refuses (camelCase-only catalog).
func TestMCPSendMessage_LegacySessionIdAliasRefused_HandlerLevel(t *testing.T) {
	f := newFakeAgent()
	target := f.newSession("target")
	caller := f.newSession("caller")
	withAgentServer(t, f.handler(t))

	req := mcpRequest{JSONRPC: "2.0", ID: 1, Method: "tools/call",
		Params: marshalParams(t, map[string]any{
			"name": "send_message",
			"arguments": map[string]any{
				"session_id":           target, // retired spelling of destination
				"message":              "alias hi",
				"lsp_injected_session": caller,
			},
		})}
	body, _ := json.Marshal(req)
	w := httptest.NewRecorder()
	r := mcpAuthedRequest(body)
	mcpHandler(mcpTestPassword)(w, r)

	var resp struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.NotEmpty(t, resp.Result.Content)
	assert.Contains(t, resp.Result.Content[0].Text, "destination", "the retired alias is ignored: the refusal names destination")
	assert.Empty(t, f.sentFor(target), "nothing delivers through the retired alias")
}

// --- structuredContent twin (#1849 best-practices pass, MCP 2026-07-28) --

// send_message declares an outputSchema; a successful tools/call must
// carry the structuredContent twin alongside the text block (spec:
// both, for compatibility). The text form stays the source of truth;
// the structured form is validated shape, not a second authority.
func TestMCPSendMessage_StructuredContentTwin(t *testing.T) {
	f := newFakeAgent()
	target := f.newSession("target")
	caller := f.newSession("caller")
	withAgentServer(t, f.handler(t))

	req := mcpRequest{JSONRPC: "2.0", ID: 1, Method: "tools/call",
		Params: marshalParams(t, map[string]any{
			"name":      "send_message",
			"arguments": map[string]any{"destination": target, "message": "struct hi", "lsp_injected_session": caller},
		})}
	body, _ := json.Marshal(req)
	w := httptest.NewRecorder()
	r := mcpAuthedRequest(body)
	mcpHandler(mcpTestPassword)(w, r)

	var resp struct {
		Result struct {
			StructuredContent map[string]any `json:"structuredContent"`
			Content           []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.NotEmpty(t, resp.Result.Content, "the text form always rides along")
	sc := resp.Result.StructuredContent
	require.NotNil(t, sc, "outputSchema-declaring tool carries the structured twin")
	assert.Equal(t, "delivering", sc["status"])
	assert.Equal(t, caller, sc["origin"])
	assert.Equal(t, "injected", sc["origin_mode"])
}

// marshalParams is a test helper for tools/call request params.
func marshalParams(t *testing.T, m map[string]any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(m)
	require.NoError(t, err)
	return b
}

// --- argStr/argBool presence semantics + empty-destination precedence --

// camelCase-only catalog (the one-release snake_case fallback is
// retired): a snake_case key is IGNORED — it reads as absent, so a
// required argument refuses with its own camelCase "…is required".
func TestArgStrPresenceSemantics(t *testing.T) {
	// camel present + empty -> authoritative empty
	assert.Equal(t, "", argStr(map[string]any{"sessionId": "", "session_id": "ses-real"}, "sessionId"))
	// camel present + valued -> wins
	assert.Equal(t, "ses-a", argStr(map[string]any{"sessionId": "ses-a", "session_id": "ses-b"}, "sessionId"))
	// snake only -> ignored
	assert.Equal(t, "", argStr(map[string]any{"session_id": "ses-b"}, "sessionId"))
	// camel present with WRONG TYPE -> "", never the snake key
	assert.Equal(t, "", argStr(map[string]any{"sessionId": 42, "session_id": "ses-b"}, "sessionId"))
	// neither -> ""
	assert.Equal(t, "", argStr(map[string]any{}, "sessionId"))
}

func TestArgBoolPresenceSemantics(t *testing.T) {
	v, ok := argBool(map[string]any{"includeArchived": false, "include_archived": true}, "includeArchived")
	assert.True(t, ok)
	assert.False(t, v, "explicit camel false wins")
	_, ok = argBool(map[string]any{"include_archived": true}, "includeArchived")
	assert.False(t, ok, "a snake-only key is ignored (reads as absent)")
	_, ok = argBool(map[string]any{}, "includeArchived")
	assert.False(t, ok)
	_, ok = argSlice(map[string]any{"session_ids": []any{"ses-1"}}, "sessionIds")
	assert.False(t, ok, "argSlice ignores snake keys too")
}

// TestMCPCatalog_SnakeCaseArgRefusedAsRequired: dispatch-level pin of
// the camelCase-only catalog — a model replaying a retired snake_case
// spelling gets the required-argument refusal naming the camelCase key
// (never a silent resolution).
func TestMCPCatalog_SnakeCaseArgRefusedAsRequired(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("snake")
	withAgentServer(t, f.handler(t))
	_, err := callMCPTool(context.Background(), mcpTestPassword, "session_read", map[string]any{"session_id": s1})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "sessionId is required")
	_, err = callMCPTool(context.Background(), mcpTestPassword, "send_message", map[string]any{
		"session_id": s1, "message": "hi", "lsp_injected_session": s1,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "destination")
}

// Handler level: {"destination":"", "session_id":X} refuses — the
// empty destination is present-and-authoritative, never an alias
// fall-through (r2 review finding 2's dispatch shape). The MISTYPED
// corner refuses identically (r5/r6 review: the destination alias is
// absence-gated only — argStr's wrong-type case cannot reach it).
func TestMCPSendMessage_EmptyDestinationRefuses_HandlerLevel(t *testing.T) {
	t.Run("mistyped destination refuses identically", func(t *testing.T) {
		f := newFakeAgent()
		target := f.newSession("target")
		caller := f.newSession("caller")
		withAgentServer(t, f.handler(t))

		req := mcpRequest{JSONRPC: "2.0", ID: 1, Method: "tools/call",
			Params: marshalParams(t, map[string]any{
				"name": "send_message",
				"arguments": map[string]any{
					"destination":          42, // present, mistyped — authoritative
					"session_id":           target,
					"message":              "must not deliver",
					"lsp_injected_session": caller,
				},
			})}
		body, _ := json.Marshal(req)
		w := httptest.NewRecorder()
		r := mcpAuthedRequest(body)
		mcpHandler(mcpTestPassword)(w, r)

		var resp struct {
			Result struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		require.NotEmpty(t, resp.Result.Content)
		assert.Contains(t, resp.Result.Content[0].Text, "destination is required")
		assert.Empty(t, f.msgArrived, "nothing may deliver")
	})
	f := newFakeAgent()
	target := f.newSession("target")
	caller := f.newSession("caller")
	withAgentServer(t, f.handler(t))

	req := mcpRequest{JSONRPC: "2.0", ID: 1, Method: "tools/call",
		Params: marshalParams(t, map[string]any{
			"name": "send_message",
			"arguments": map[string]any{
				"destination":          "", // present and empty — authoritative
				"session_id":           target,
				"message":              "must not deliver",
				"lsp_injected_session": caller,
			},
		})}
	body, _ := json.Marshal(req)
	w := httptest.NewRecorder()
	r := mcpAuthedRequest(body)
	mcpHandler(mcpTestPassword)(w, r)

	var resp struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.NotEmpty(t, resp.Result.Content)
	assert.Contains(t, resp.Result.Content[0].Text, "destination is required",
		"the empty destination refuses loudly instead of falling through to the alias")
	assert.Empty(t, f.msgArrived, "nothing may deliver")
}

// --- description spellings conformance (r2 review: prevents the whole
// stale-teaching repeat class — the PR's own red pin at
// mcp_server_test.go:909 was exactly this failure mode) ---
//
// Model-facing tool/property descriptions must not teach REMOVED or
// RENAMED input spellings. Result-field names that remain snake on
// the wire (e.g. a returned session_id) are out of scope here.
func TestMCPCatalogDescriptionsTeachNoRemovedSpellings(t *testing.T) {
	req := mcpRequest{JSONRPC: "2.0", ID: 1, Method: "tools/list"}
	body, _ := json.Marshal(req)
	w := httptest.NewRecorder()
	r := mcpAuthedRequest(body)
	mcpHandler(mcpTestPassword)(w, r)

	var resp struct {
		Result struct {
			Tools []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
				InputSchema struct {
					Properties map[string]struct {
						Description string `json:"description"`
					} `json:"properties"`
				} `json:"inputSchema"`
			} `json:"tools"`
		} `json:"result"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	banned := []string{
		"from_session_id",      // removed (#1849) — never taught
		"include_archived",     // renamed includeArchived
		"all_sessions",         // renamed allSessions
		"description_file",     // renamed descriptionFile
		"outcome_file",         // renamed outcomeFile
		"pass session_id",      // param renamed destination/sessionId
		"Omit session_id",      // compact's former teaching
		"The session_id comes", // session_archive/delete_session former teaching
	}
	for _, tool := range resp.Result.Tools {
		texts := append([]string{tool.Description},
			func() []string {
				var ds []string
				for _, p := range tool.InputSchema.Properties {
					ds = append(ds, p.Description)
				}
				return ds
			}()...)
		for _, text := range texts {
			for _, b := range banned {
				assert.NotContains(t, text, b,
					"%s: description teaches removed/renamed spelling %q — stale-shape precedent", tool.Name, b)
			}
		}
	}
}

// --- catalog casing + annotations invariants (#1849 best-practices pass) --

// TestMCPCatalogNoSnakeCaseProperties: one camelCase catalog. The
// casing pass unified the last snake_case params (session_id →
// sessionId/destination, include_archived → includeArchived,
// all_sessions → allSessions, description_file → descriptionFile,
// outcome_file → outcomeFile); legacy spellings resolve at dispatch
// for one release but are never advertised. Mixed casing is the
// audit's conformance gap #3 (no source endorses mixing; both
// vendors favor one convention).
func TestMCPCatalogNoSnakeCaseProperties(t *testing.T) {
	req := mcpRequest{JSONRPC: "2.0", ID: 1, Method: "tools/list"}
	body, _ := json.Marshal(req)
	w := httptest.NewRecorder()
	r := mcpAuthedRequest(body)
	mcpHandler(mcpTestPassword)(w, r)
	raw := w.Body.Bytes()

	var resp struct {
		Result struct {
			Tools []struct {
				Name        string          `json:"name"`
				InputSchema json.RawMessage `json:"inputSchema"`
			} `json:"tools"`
		} `json:"result"`
	}
	require.NoError(t, json.Unmarshal(raw, &resp))
	for _, tool := range resp.Result.Tools {
		// every property NAME anywhere in the schema (recursive walk)
		var walk func(v any, path string)
		walk = func(v any, path string) {
			switch x := v.(type) {
			case map[string]any:
				if props, ok := x["properties"].(map[string]any); ok {
					for k, sub := range props {
						if strings.Contains(k, "_") {
							t.Errorf("%s: snake_case property %q — one camelCase catalog (#1849 casing pass)", tool.Name, k)
						}
						walk(sub, path+"."+k)
					}
				}
				for k, sub := range x {
					if k != "properties" {
						walk(sub, path)
					}
				}
			case []any:
				for _, e := range x {
					walk(e, path)
				}
			}
		}
		var schema any
		require.NoError(t, json.Unmarshal(tool.InputSchema, &schema), tool.Name)
		walk(schema, tool.Name)
	}
}

// TestMCPCatalogAnnotations: the MCP spec's behavioral hints disclose
// state mutation. Destructive tools MUST carry destructiveHint:true
// (best-practices gap #1: board deletes, session delete/abort,
// trigger/workflow delete); read-only tools carry readOnlyHint:true.
func TestMCPCatalogAnnotations(t *testing.T) {
	req := mcpRequest{JSONRPC: "2.0", ID: 1, Method: "tools/list"}
	body, _ := json.Marshal(req)
	w := httptest.NewRecorder()
	r := mcpAuthedRequest(body)
	mcpHandler(mcpTestPassword)(w, r)

	type annFields struct {
		ReadOnlyHint    *bool `json:"readOnlyHint"`
		DestructiveHint *bool `json:"destructiveHint"`
		IdempotentHint  *bool `json:"idempotentHint"`
		OpenWorldHint   *bool `json:"openWorldHint"`
	}
	type toolRow struct {
		Name        string     `json:"name"`
		Annotations *annFields `json:"annotations"`
	}
	var resp struct {
		Result struct {
			Tools []toolRow `json:"tools"`
		} `json:"result"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	byName := map[string]*toolRow{}
	for i := range resp.Result.Tools {
		byName[resp.Result.Tools[i].Name] = &resp.Result.Tools[i]
	}
	for _, n := range []string{"board_delete_epic", "board_delete_story", "delete_session", "abort_session", "workflow_delete", "trigger_delete"} {
		a := byName[n].Annotations
		require.NotNil(t, a, "%s must carry annotations", n)
		require.NotNil(t, a.DestructiveHint, "%s destructiveHint", n)
		assert.True(t, *a.DestructiveHint, "%s is destructive — destructiveHint:true", n)
	}
	for _, n := range []string{"session_list", "session_read", "board_list", "board_health", "board_read", "trigger_list", "trigger_fires", "workflow_list", "workflow_runs", "list_models", "session_metadata"} {
		a := byName[n].Annotations
		require.NotNil(t, a, "%s must carry annotations", n)
		require.NotNil(t, a.ReadOnlyHint, "%s readOnlyHint", n)
		assert.True(t, *a.ReadOnlyHint, "%s is read-only — readOnlyHint:true", n)
	}
	// #1849 review r1: pin the idempotent pair and openWorldHint:false
	// catalog-wide (every annotated tool operates on closed workspace
	// state).
	for _, n := range []string{"board_add_dependency", "board_remove_dependency"} {
		a := byName[n].Annotations
		require.NotNil(t, a, "%s must carry annotations", n)
		require.NotNil(t, a.IdempotentHint, "%s idempotentHint", n)
		assert.True(t, *a.IdempotentHint, "%s duplicate edges are no-ops — idempotentHint:true", n)
	}
	for n, row := range byName {
		if row.Annotations != nil {
			require.NotNil(t, row.Annotations.OpenWorldHint,
				"%s: annotated tools must declare openWorldHint explicitly (no open-world interaction — false)", n)
			assert.False(t, *row.Annotations.OpenWorldHint, "%s: no open-world interaction — openWorldHint must be false", n)
		}
	}
}

// No tool may advertise a platform-attestation field: lsp_injected_session
// is the harness's own key (an advertised attestation key invites the
// model to spoof it) and from_session_id is gone entirely (#1849 —
// origin is injected, the agent never supplies its own return address).
func TestMCPCatalogAdvertisesNoAttestationFields(t *testing.T) {
	req := mcpRequest{JSONRPC: "2.0", ID: 1, Method: "tools/list"}
	body, _ := json.Marshal(req)
	w := httptest.NewRecorder()
	r := mcpAuthedRequest(body)
	mcpHandler(mcpTestPassword)(w, r)
	raw := w.Body.Bytes()
	assert.NotContains(t, string(raw), `"from_session_id"`,
		"from_session_id is removed — origin is platform-injected only")
	// lsp_injected_session must never appear as a schema property name
	// (a description may legitimately MENTION the recovery shape; the
	// check is on the property-key position).
	for _, pat := range []string{`"lsp_injected_session":{`, `"properties":{"lsp_injected_session"`} {
		assert.NotContains(t, string(raw), pat, "attestation key must stay schema-invisible")
	}
}

// propertyOrder returns the properties object's key order from raw
// schema JSON — Go maps destroy it, so this only works on schemas
// emitted as ordered RawMessage.
func propertyOrder(propsObj json.RawMessage) []string {
	dec := json.NewDecoder(bytes.NewReader(propsObj))
	dec.Token() // opening {
	var out []string
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return out
		}
		if k, ok := kt.(string); ok {
			out = append(out, k)
		}
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return out
		}
	}
	return out
}

func mcpSchemaKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// Full-stack JSON-RPC: the busy path returns immediately with the
// queued status while the POST lands in the background.
func TestMCPHandler_SendMessageFullStack(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("steer-me")
	f.busySet[s1] = true
	withAgentServer(t, f.handler(t))

	caller := f.newSession("caller")
	params, _ := json.Marshal(map[string]any{
		"name": "send_message",
		"arguments": map[string]any{
			"destination":          s1,
			"message":              "pivot to the fallback design",
			"lsp_injected_session": caller, // the plugin's injection, as it arrives on the wire
		},
	})
	req := mcpRequest{JSONRPC: "2.0", ID: 11, Method: "tools/call", Params: params}
	body, _ := json.Marshal(req)
	w := httptest.NewRecorder()
	r := mcpAuthedRequest(body)
	mcpHandler(mcpTestPassword)(w, r)

	var resp mcpResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	result := resp.Result.(map[string]any)
	assert.Nil(t, result["isError"], "%v", result)
	content := result["content"].([]any)
	text := content[0].(map[string]any)["text"].(string)
	assert.Contains(t, text, "delivering_after_current_turn")
	assert.Contains(t, text, fmt.Sprintf(`"origin":%q`, caller))
	assert.Contains(t, text, `"origin_mode":"injected"`)
	// End the fake busy turn so the blocked POST delivers at the boundary.
	f.mu.Lock()
	f.busySet[s1] = false
	f.mu.Unlock()
	require.Eventually(t, func() bool {
		return len(f.sentFor(s1)) == 1
	}, 7*time.Second, 50*time.Millisecond)
	f.awaitMsgDone(t, s1, 1)
	parts := f.sentFor(s1)[0]["parts"].([]any)
	delivered := parts[0].(map[string]any)["text"].(string)
	assert.True(t, strings.HasPrefix(delivered, "<!-- lsp:agent-message-v1 "))
	assert.True(t, strings.HasSuffix(delivered, "\npivot to the fallback design"))
}

// --- abort_session --------------------------------------------------------

func TestMCPAbortSession_HappyPath(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("busy")
	f.busySet[s1] = true
	withAgentServer(t, f.handler(t))

	out, err := mcpAbortSession(context.Background(), mcpTestPassword, s1)
	require.NoError(t, err)
	assert.Contains(t, out, "aborted")
	assert.Equal(t, []string{s1}, f.aborted)
}

func TestMCPAbortSession_MissingID(t *testing.T) {
	_, err := mcpAbortSession(context.Background(), mcpTestPassword, "  ")
	require.Error(t, err)
}

func TestMCPAbortSession_Non2xx(t *testing.T) {
	withAgentServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	_, err := mcpAbortSession(context.Background(), mcpTestPassword, "ses_x")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "404")
}

func TestMCPHandler_AbortSessionFullStack(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("runaway")
	f.busySet[s1] = true
	withAgentServer(t, f.handler(t))

	params, _ := json.Marshal(map[string]any{
		"name":      "abort_session",
		"arguments": map[string]any{"sessionId": s1},
	})
	req := mcpRequest{JSONRPC: "2.0", ID: 12, Method: "tools/call", Params: params}
	body, _ := json.Marshal(req)
	w := httptest.NewRecorder()
	r := mcpAuthedRequest(body)
	mcpHandler(mcpTestPassword)(w, r)

	var resp mcpResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	result := resp.Result.(map[string]any)
	assert.Nil(t, result["isError"], "%v", result)
	assert.Equal(t, []string{s1}, f.aborted)
}

// A session in retry backoff behaves like busy: the POST waits for the
// retrying turn to settle, so the label says after_current_turn.
func TestMCPSendMessage_RetryStatusTreatedAsBusy(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("retrying")
	caller := f.newSession("caller")
	withAgentServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/session/status" {
			fmt.Fprintf(w, `{"%s":{"type":"retry","attempt":2}}`, s1)
			return
		}
		f.handler(t)(w, r)
	})

	out, err := mcpSendMessage(context.Background(), mcpTestPassword, s1, "hold please", caller)
	require.NoError(t, err)
	assert.Contains(t, out, "delivering_after_current_turn")
	require.Eventually(t, func() bool { return len(f.sentFor(s1)) == 1 }, 7*time.Second, 25*time.Millisecond)
	f.awaitMsgDone(t, s1, 1)
}

// The tools' one interaction: a message queued mid-turn is DROPPED when
// the target is aborted (V1 abort is destructive to queued input — the
// description tells the agent to re-send). The fake models the drop;
// the pin keeps the warning honest.
func TestMCPSendMessage_AbortDropsQueued(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("busy-abort")
	f.busySet[s1] = true
	caller := f.newSession("caller")
	withAgentServer(t, f.handler(t))

	_, err := mcpSendMessage(context.Background(), mcpTestPassword, s1, "will be dropped", caller)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.msgArrived[s1]) == 1
	}, 2*time.Second, 25*time.Millisecond, "message must be queued (held)")

	_, err = mcpAbortSession(context.Background(), mcpTestPassword, s1)
	require.NoError(t, err)

	require.Never(t, func() bool { return len(f.sentFor(s1)) > 0 }, 500*time.Millisecond, 50*time.Millisecond,
		"the queued message must NOT deliver after abort — it was dropped")
	f.awaitMsgDone(t, s1, 1) // the refusal completed the handler

	// The detached goroutine captured its logger at spawn (mcp_tools.go),
	// so it can no longer race the global log swap — but still join its
	// completion window for cleanliness: the Warn is observable once the
	// refusal's error propagates. Best-effort settle, not a correctness
	// gate.
	time.Sleep(50 * time.Millisecond)
}

// compact with omitted session_id resolves the single running session;
// a RETRYING session counts as running (retry-as-busy convention).
func TestMCPCompact_OmittedID_ResolvesRetryingSession(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("backing-off")
	withAgentServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/session/status" {
			fmt.Fprintf(w, `{"%s":{"type":"retry","attempt":3}}`, s1)
			return
		}
		f.handler(t)(w, r)
	})

	out, err := mcpCompact(context.Background(), mcpTestPassword, "", "")
	require.NoError(t, err)
	assert.Contains(t, out, "scheduled", "retrying target takes the busy path (detached summarize)")
	assert.Contains(t, out, s1)
	require.Eventually(t, func() bool { return f.lastSummary(s1) != nil }, 7*time.Second, 25*time.Millisecond,
		"the detached summarize goroutine must complete before test end")
}

// --- get_datetime: user-timezone resolution ---------------------------------

func resetUserTimezone(t *testing.T) {
	t.Helper()
	userTimezoneAtomic.Store("")
}

func TestMCPGetDatetime_FallbackPodZone(t *testing.T) {
	resetUserTimezone(t)
	out, err := mcpGetDatetime("")
	require.NoError(t, err)
	var res map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &res))
	assert.Equal(t, "pod", res["source"])
	assert.NotContains(t, res, "timezone", "no zone known — the key is absent, not empty-string faked")
}

func TestMCPGetDatetime_BrowserZoneWinsWhenNoArg(t *testing.T) {
	resetUserTimezone(t)
	userTimezoneAtomic.Store("America/Los_Angeles")
	t.Cleanup(func() { userTimezoneAtomic.Store("") })

	out, err := mcpGetDatetime("")
	require.NoError(t, err)
	var res map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &res))
	assert.Equal(t, "browser", res["source"])
	assert.Equal(t, "America/Los_Angeles", res["timezone"])
	utc, err := time.Parse(time.RFC3339, res["utc"].(string))
	require.NoError(t, err)
	local, err := time.Parse(time.RFC3339, res["local"].(string))
	require.NoError(t, err)
	assert.WithinDuration(t, utc, local, 2*time.Minute)
	assert.Contains(t, []string{"-07:00", "-08:00"}, res["utc_offset"], "PDT or PST")
}

func TestMCPGetDatetime_ArgumentOverridesBrowser(t *testing.T) {
	resetUserTimezone(t)
	userTimezoneAtomic.Store("America/Los_Angeles")
	t.Cleanup(func() { userTimezoneAtomic.Store("") })

	out, err := mcpGetDatetime("Europe/Berlin")
	require.NoError(t, err)
	var res map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &res))
	assert.Equal(t, "argument", res["source"])
	assert.Equal(t, "Europe/Berlin", res["timezone"])
	assert.Contains(t, []string{"+01:00", "+02:00"}, res["utc_offset"])
}

func TestMCPGetDatetime_UnknownZoneRejected(t *testing.T) {
	resetUserTimezone(t)
	_, err := mcpGetDatetime("Mars/Olympus_Mons")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown timezone")
}

func TestUserTimezoneHandler_AuthAndValidation(t *testing.T) {
	h := userTimezoneHandler("cp-pw", "oc-pw")

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/user-timezone", strings.NewReader(`{"timezone":"America/New_York"}`))
	h(rr, req)
	assert.Equal(t, http.StatusUnauthorized, rr.Code, "unauthenticated push must be rejected")

	rr = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/v1/user-timezone", strings.NewReader(`{"timezone":"Not/AZone"}`))
	req.SetBasicAuth("opencode", "oc-pw")
	h(rr, req)
	assert.Equal(t, http.StatusBadRequest, rr.Code)
	assert.Empty(t, userTimezone())

	rr = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/v1/user-timezone", strings.NewReader(`{"timezone":"America/New_York"}`))
	req.SetBasicAuth("opencode", "oc-pw")
	h(rr, req)
	assert.Equal(t, http.StatusOK, rr.Code)
	assert.Equal(t, "America/New_York", userTimezone())
	t.Cleanup(func() { userTimezoneAtomic.Store("") })

	// The control-plane credential must also pass (the §D1 carve-out pair).
	userTimezoneAtomic.Store("")
	rr = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/v1/user-timezone", strings.NewReader(`{"timezone":"Europe/Berlin"}`))
	req.SetBasicAuth("opencode", "cp-pw")
	h(rr, req)
	assert.Equal(t, http.StatusOK, rr.Code)
	assert.Equal(t, "Europe/Berlin", userTimezone())
}

// --- automation tools (trigger_* / workflow_*) ------------------------------

// automationCallRecord captures one wire request to the fake automation API.
type automationCallRecord struct {
	method string
	path   string
	query  string
	auth   string
	body   string
}

// newAutomationAPI spins up a fake /internal/v1/automation backend that
// records the last request and replies with the given status+body.
func newAutomationAPI(t *testing.T, status int, reply string) (*httptest.Server, *automationCallRecord) {
	t.Helper()
	rec := &automationCallRecord{}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.method, rec.path, rec.query, rec.auth = r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization")
		if r.Body != nil && r.ContentLength > 0 {
			// Read the body FULLY: a single Read into a ContentLength
			// buffer can return short (chunked transfers), leaving NUL
			// padding that breaks later JSON assertions on large bodies
			// (the >4KB file-backed payloads, design 0070).
			buf, rerr := io.ReadAll(r.Body)
			if rerr == nil {
				rec.body = string(buf)
			}
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(reply))
	}))
	t.Cleanup(api.Close)
	return api, rec
}

func TestMCPAutomation_ListWire(t *testing.T) {
	api, rec := newAutomationAPI(t, 200, `{"triggers":[]}`)
	setupRenameWorkspaceEnv(t, api)

	out, err := mcpAutomation(context.Background(), mcpTestPassword, "trigger_list", nil)
	require.NoError(t, err)
	assert.Equal(t, `{"triggers":[]}`, out, "platform body passes through verbatim")
	assert.Equal(t, http.MethodGet, rec.method)
	assert.Equal(t, "/internal/v1/automation/triggers", rec.path)
	assert.Equal(t, "workspaceID=ws-1", rec.query)
	assert.Equal(t, "Bearer sa-token", rec.auth)
	assert.Empty(t, rec.body)
}

func TestMCPAutomation_CreateStampsWorkspace(t *testing.T) {
	api, rec := newAutomationAPI(t, 201, `{"id":"t-1"}`)
	setupRenameWorkspaceEnv(t, api)

	// The schema-documented wrapper form: {"workflow": {...}}. The real
	// delegated handler binds FLAT — the wire body must be the unwrapped
	// object with the resolver-spelling workspace stamp.
	out, err := mcpAutomation(context.Background(), mcpTestPassword, "workflow_create", map[string]any{
		"workflow": map[string]any{"name": "wf", "spec": map[string]any{"nodes": []any{}}},
	})
	require.NoError(t, err)
	assert.Contains(t, out, `"id":"t-1"`)
	assert.Equal(t, http.MethodPost, rec.method)
	assert.Equal(t, "/internal/v1/automation/workflows", rec.path)

	var wire map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(rec.body), &wire))
	assert.Contains(t, wire, "workspaceID", "create body carries the resolver-spelling stamp")
	assert.NotContains(t, wire, "workflow", "wrapper key must NOT reach the wire (real handler binds flat)")
	assert.NotContains(t, wire, "trigger", "wrapper key must NOT reach the wire (real handler binds flat)")
	var ws string
	require.NoError(t, json.Unmarshal(wire["workspaceID"], &ws))
	assert.Equal(t, "ws-1", ws)
}

func TestMCPAutomation_UpdatePatchPurity(t *testing.T) {
	api, rec := newAutomationAPI(t, 200, `{"id":"11111111-1111-1111-1111-111111111111"}`)
	setupRenameWorkspaceEnv(t, api)

	_, err := mcpAutomation(context.Background(), mcpTestPassword, "trigger_update", map[string]any{
		"id":    "11111111-1111-1111-1111-111111111111",
		"patch": map[string]any{"enabled": false},
	})
	require.NoError(t, err)
	assert.Equal(t, http.MethodPut, rec.method)
	assert.Equal(t, "/internal/v1/automation/triggers/11111111-1111-1111-1111-111111111111", rec.path)
	assert.Equal(t, `{"enabled":false}`, rec.body, "patch carries caller fields only — no id, no workspaceID")
}

func TestMCPAutomation_DeleteAndFiresWire(t *testing.T) {
	api, rec := newAutomationAPI(t, 204, "")
	setupRenameWorkspaceEnv(t, api)

	out, err := mcpAutomation(context.Background(), mcpTestPassword, "trigger_delete", map[string]any{"id": "11111111-1111-1111-1111-111111111111"})
	require.NoError(t, err)
	assert.Equal(t, `{"status":204}`, out, "empty platform body degrades to status-only")
	assert.Equal(t, http.MethodDelete, rec.method)
	assert.Equal(t, "/internal/v1/automation/triggers/11111111-1111-1111-1111-111111111111", rec.path)
	assert.Equal(t, "workspaceID=ws-1", rec.query)

	_, err = mcpAutomation(context.Background(), mcpTestPassword, "trigger_fires", map[string]any{"id": "11111111-1111-1111-1111-111111111111"})
	require.NoError(t, err)
	assert.Equal(t, http.MethodGet, rec.method)
	assert.Equal(t, "/internal/v1/automation/triggers/11111111-1111-1111-1111-111111111111/fires", rec.path)
}

func TestMCPAutomation_WorkflowRunInputWrapped(t *testing.T) {
	api, rec := newAutomationAPI(t, 202, `{"runId":"r-9"}`)
	setupRenameWorkspaceEnv(t, api)

	out, err := mcpAutomation(context.Background(), mcpTestPassword, "workflow_run", map[string]any{
		"id":    "11111111-1111-1111-1111-111111111111",
		"input": map[string]any{"topic": "ship"},
	})
	require.NoError(t, err)
	assert.Contains(t, out, `"runId":"r-9"`)
	assert.Equal(t, http.MethodPost, rec.method)
	assert.Equal(t, "/internal/v1/automation/workflows/11111111-1111-1111-1111-111111111111/runs", rec.path)
	assert.Contains(t, rec.body, `"input"`)
	assert.Contains(t, rec.body, `"topic"`)
}

func TestMCPAutomation_ErrorPassthrough(t *testing.T) {
	api, _ := newAutomationAPI(t, 400, `{"error":{"message":"name is required"}}`)
	setupRenameWorkspaceEnv(t, api)

	_, err := mcpAutomation(context.Background(), mcpTestPassword, "trigger_create", map[string]any{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "trigger_create failed")
	assert.Contains(t, err.Error(), "name is required", "platform error text surfaces verbatim")
}

func TestMCPAutomation_InvalidIDNeverDials(t *testing.T) {
	api, rec := newAutomationAPI(t, 200, `{}`)
	setupRenameWorkspaceEnv(t, api)

	_, err := mcpAutomation(context.Background(), mcpTestPassword, "workflow_runs", map[string]any{"id": "../../etc/passwd"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid automation id")
	assert.Empty(t, rec.method, "hostile ID rejected before any dial")

	_, err = mcpAutomation(context.Background(), mcpTestPassword, "trigger_delete", map[string]any{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid automation id")
	assert.Empty(t, rec.method)
}

func TestMCPAutomation_MissingDeps(t *testing.T) {
	api, _ := newAutomationAPI(t, 200, `{}`)
	setupRenameWorkspaceEnv(t, api)

	t.Setenv("WORKSPACE_ID", "")
	_, err := mcpAutomation(context.Background(), mcpTestPassword, "trigger_list", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "WORKSPACE_ID")

	t.Setenv("WORKSPACE_ID", "ws-1")
	t.Setenv("LLMSAFESPACE_API_URL", "")
	_, err = mcpAutomation(context.Background(), mcpTestPassword, "trigger_list", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "LLMSAFESPACE_API_URL")

	t.Setenv("LLMSAFESPACE_API_URL", api.URL)
	t.Setenv("LLMSAFESPACE_BOOTSTRAP_TOKEN_FILE", filepath.Join(t.TempDir(), "missing"))
	_, err = mcpAutomation(context.Background(), mcpTestPassword, "trigger_list", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "SA token unreadable")
}

func TestMCPAutomation_RotateWebhookSecret(t *testing.T) {
	api, rec := newAutomationAPI(t, 200, `{"webhookSecret":"whs_x","webhookUrl":"/api/v1/hooks/11111111-1111-1111-1111-111111111111"}`)
	setupRenameWorkspaceEnv(t, api)

	out, err := mcpAutomation(context.Background(), mcpTestPassword, "trigger_rotate_webhook_secret", map[string]any{
		"id": "11111111-1111-1111-1111-111111111111",
	})
	require.NoError(t, err)
	assert.Contains(t, out, `"webhookSecret":"whs_x"`, "credential surfaces verbatim to the agent")
	assert.Equal(t, http.MethodPost, rec.method)
	assert.Equal(t, "/internal/v1/automation/triggers/11111111-1111-1111-1111-111111111111/rotate-secret", rec.path)
}

// newTriggerStoreAPI fakes the automation API's trigger + workflow
// collection: POST /triggers appends (201, the created trigger — or the
// webhook wrapper), GET /triggers lists, GET /workflows lists.
// listStatus overrides the list reply status (a list failure).
type fakeTriggerStore struct {
	triggers   []map[string]any
	workflows  []map[string]any
	listStatus int
	lists      int
}

func newTriggerStoreAPI(t *testing.T, store *fakeTriggerStore) *httptest.Server {
	t.Helper()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/internal/v1/automation/triggers":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			tr := map[string]any{"id": fmt.Sprintf("t-%d", len(store.triggers)+1), "name": body["name"], "prompt": body["prompt"]}
			if ws, _ := body["workspaceID"].(string); ws != "" && body["workflowId"] == nil {
				tr["workspaceId"] = ws
			}
			if wf, _ := body["workflowId"].(string); wf != "" {
				tr["workflowId"] = wf
			}
			store.triggers = append(store.triggers, tr)
			w.WriteHeader(http.StatusCreated)
			if body["sourceType"] == "webhook" {
				_ = json.NewEncoder(w).Encode(map[string]any{"trigger": tr, "webhookUrl": "/api/v1/hooks/" + tr["id"].(string)})
				return
			}
			_ = json.NewEncoder(w).Encode(tr)
		case r.Method == http.MethodGet && r.URL.Path == "/internal/v1/automation/triggers":
			store.lists++
			if store.listStatus != 0 {
				w.WriteHeader(store.listStatus)
				_, _ = w.Write([]byte(`{"error":"boom"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"triggers": store.triggers})
		case r.Method == http.MethodGet && r.URL.Path == "/internal/v1/automation/workflows":
			_ = json.NewEncoder(w).Encode(map[string]any{"workflows": store.workflows})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(api.Close)
	return api
}

func createTriggerForTest(t *testing.T, trigger map[string]any) map[string]any {
	t.Helper()
	out, err := mcpAutomation(context.Background(), mcpTestPassword, "trigger_create", map[string]any{"trigger": trigger})
	require.NoError(t, err, "creation is never blocked")
	var resp map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &resp), "the response stays JSON: %s", out)
	return resp
}

// TestMCPAutomation_TriggerCreate_FirstTriggerDocsNote (owner decision
// 2026-12-29): the workspace's FIRST trigger — the only one after the
// create — gets the docs-index note; the second create does not; both
// creates succeed.
func TestMCPAutomation_TriggerCreate_FirstTriggerDocsNote(t *testing.T) {
	store := &fakeTriggerStore{}
	setupRenameWorkspaceEnv(t, newTriggerStoreAPI(t, store))

	first := createTriggerForTest(t, map[string]any{"name": "one", "prompt": "a < b & c"})
	assert.Equal(t, "t-1", first["id"], "the created trigger passes through")
	assert.Equal(t, "a < b & c", first["prompt"])
	assert.Equal(t, firstTriggerDocsNote, first["note"], "the first trigger carries the note")
	assert.Contains(t, first["note"], "/sandbox-runtime/docs/README.md")
	assert.Contains(t, first["note"], "Please read these docs, and verify that your trigger aligns with best practices unless you know better")

	second := createTriggerForTest(t, map[string]any{"name": "two", "prompt": "p"})
	assert.Equal(t, "t-2", second["id"])
	assert.NotContains(t, second, "note", "later creates are unchanged")
	assert.Len(t, store.triggers, 2, "both creates landed")
}

func TestMCPAutomation_TriggerCreate_DocsNoteCountsOnlyThisWorkspace(t *testing.T) {
	t.Run("other workspaces' triggers do not count", func(t *testing.T) {
		store := &fakeTriggerStore{triggers: []map[string]any{
			{"id": "x-1", "workspaceId": "ws-other"},
			{"id": "x-2", "workflowId": "wf-other"},
		}, workflows: []map[string]any{{"id": "wf-other", "targetWorkspaceId": "ws-other"}}}
		setupRenameWorkspaceEnv(t, newTriggerStoreAPI(t, store))
		resp := createTriggerForTest(t, map[string]any{"name": "mine", "prompt": "p"})
		assert.Equal(t, firstTriggerDocsNote, resp["note"])
	})

	t.Run("a workflow trigger targeting this workspace counts", func(t *testing.T) {
		store := &fakeTriggerStore{triggers: []map[string]any{
			{"id": "x-1", "workflowId": "wf-mine"},
		}, workflows: []map[string]any{{"id": "wf-mine", "targetWorkspaceId": "ws-1"}}}
		setupRenameWorkspaceEnv(t, newTriggerStoreAPI(t, store))
		resp := createTriggerForTest(t, map[string]any{"name": "second", "prompt": "p"})
		assert.NotContains(t, resp, "note")
	})

	t.Run("webhook create wrapper", func(t *testing.T) {
		store := &fakeTriggerStore{}
		setupRenameWorkspaceEnv(t, newTriggerStoreAPI(t, store))
		resp := createTriggerForTest(t, map[string]any{"name": "hook", "sourceType": "webhook", "prompt": "p"})
		assert.Equal(t, firstTriggerDocsNote, resp["note"])
		assert.Contains(t, resp, "webhookUrl", "the wrapper passes through")
		assert.Contains(t, resp, "trigger")
	})
}

// TestMCPAutomation_TriggerCreate_DocsNoteNeverBlocks: a failed count
// (the list call errors) leaves the successful create response
// unchanged — the note is advisory, creation never fails on it.
func TestMCPAutomation_TriggerCreate_DocsNoteNeverBlocks(t *testing.T) {
	store := &fakeTriggerStore{listStatus: http.StatusInternalServerError}
	setupRenameWorkspaceEnv(t, newTriggerStoreAPI(t, store))
	resp := createTriggerForTest(t, map[string]any{"name": "one", "prompt": "p"})
	assert.Equal(t, "t-1", resp["id"])
	assert.NotContains(t, resp, "note")
	assert.Equal(t, 1, store.lists, "the count was attempted")

	// A 200 list whose body is malformed or carries no triggers field
	// takes the parse arm: still no note, still the create response.
	for _, body := range []string{`{"oops":1}`, `[]`, `not json`} {
		t.Run("unparseable list "+body, func(t *testing.T) {
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					w.WriteHeader(http.StatusCreated)
					_, _ = w.Write([]byte(`{"id":"t-9","name":"one"}`))
					return
				}
				_, _ = w.Write([]byte(body))
			}))
			t.Cleanup(api.Close)
			setupRenameWorkspaceEnv(t, api)
			resp := createTriggerForTest(t, map[string]any{"name": "one", "prompt": "p"})
			assert.Equal(t, "t-9", resp["id"])
			assert.NotContains(t, resp, "note", "uncertain count: no note")
		})
	}
	setupRenameWorkspaceEnv(t, newTriggerStoreAPI(t, store))

	// Other automation tools never pay the extra list call.
	store.lists = 0
	_, err := mcpAutomation(context.Background(), mcpTestPassword, "workflow_create", map[string]any{"workflow": map[string]any{"name": "wf"}})
	require.Error(t, err, "the fake has no workflow create route")
	assert.Equal(t, 0, store.lists)
}

func TestMCPAutomation_UnknownTool(t *testing.T) {
	api, _ := newAutomationAPI(t, 200, `{}`)
	setupRenameWorkspaceEnv(t, api)
	_, err := mcpAutomation(context.Background(), mcpTestPassword, "trigger_deploy", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown automation tool")
}

// L1: full JSON-RPC through mcpHandler for a representative pair —
// trigger_create then trigger_fires, the iterate-on-automation loop.
func TestMCPHandler_AutomationFullStack(t *testing.T) {
	// The fake API enforces the REAL delegated bind contract: flat
	// CreateTriggerRequest (name required), wrapper bodies 400 — the
	// exact contract the API-layer integration tests pin against the
	// real TriggersHandler (import boundaries forbid mounting the real
	// handler in-process here).
	var createdName, createdPrompt string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/triggers"):
			var fields map[string]json.RawMessage
			_ = json.NewDecoder(r.Body).Decode(&fields)
			if _, wrapped := fields["trigger"]; wrapped {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"Key: 'CreateTriggerRequest.Name' Error:Field validation for 'Name' failed on the 'required' tag"}`))
				return
			}
			_ = json.Unmarshal(fields["name"], &createdName)
			_ = json.Unmarshal(fields["prompt"], &createdPrompt)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"11111111-1111-1111-1111-111111111111"}`))
		case strings.HasSuffix(r.URL.Path, "/fires"):
			_, _ = w.Write([]byte(`{"fires":[{"status":"delivered"}]}`))
		}
	}))
	defer api.Close()
	setupRenameWorkspaceEnv(t, api)

	for _, call := range []struct {
		name string
		args map[string]any
	}{
		{"trigger_create", map[string]any{"trigger": map[string]any{"name": "cron", "prompt": "ship it"}}},
		{"trigger_fires", map[string]any{"id": "11111111-1111-1111-1111-111111111111"}},
	} {
		params, _ := json.Marshal(map[string]any{"name": call.name, "arguments": call.args})
		req := mcpRequest{JSONRPC: "2.0", ID: 42, Method: "tools/call", Params: params}
		body, _ := json.Marshal(req)
		w := httptest.NewRecorder()
		r := mcpAuthedRequest(body)
		mcpHandler(mcpTestPassword)(w, r)

		var resp mcpResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp), "%s", call.name)
		result := resp.Result.(map[string]any)
		assert.Nil(t, result["isError"], "%s must succeed: %v", call.name, result)
	}

	assert.Equal(t, "cron", createdName, "unwrapped flat body reached the delegated bind")
	assert.Equal(t, "ship it", createdPrompt)
}

// Every advertised tool must be dispatchable: table over tools/list,
// each name probed through the real dispatcher. Catches the
// advertised-but-uncallable class (a tool added to tools/list and the
// executor but missing from the dispatcher's case list).
func TestMCPHandler_EveryAdvertisedToolDispatches(t *testing.T) {
	req := mcpRequest{JSONRPC: "2.0", ID: 1, Method: "tools/list"}
	body, _ := json.Marshal(req)
	w := httptest.NewRecorder()
	r := mcpAuthedRequest(body)
	mcpHandler(mcpTestPassword)(w, r)
	var resp mcpResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	tools := resp.Result.(map[string]any)["tools"].([]any)
	require.NotEmpty(t, tools)

	// Valid auth, empty args: every tool must get PAST the dispatcher
	// (its own arg validation may error — but never "unknown tool").
	for _, tool := range tools {
		name := tool.(map[string]any)["name"].(string)
		_, err := callMCPTool(context.Background(), mcpTestPassword, name, map[string]any{})
		if err == nil {
			continue
		}
		assert.NotContains(t, err.Error(), "unknown tool", "%s is advertised in tools/list but not dispatchable", name)
	}
}

// L1: rotate through the full JSON-RPC surface — the rotated secret
// must reach the tool response.
func TestMCPHandler_RotateWebhookSecretFullStack(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"webhookSecret":"whs_l1","webhookUrl":"/api/v1/hooks/11111111-1111-1111-1111-111111111111"}`))
	}))
	defer api.Close()
	setupRenameWorkspaceEnv(t, api)

	params, _ := json.Marshal(map[string]any{
		"name":      "trigger_rotate_webhook_secret",
		"arguments": map[string]any{"id": "11111111-1111-1111-1111-111111111111"},
	})
	req := mcpRequest{JSONRPC: "2.0", ID: 77, Method: "tools/call", Params: params}
	body, _ := json.Marshal(req)
	w := httptest.NewRecorder()
	rr := mcpAuthedRequest(body)
	mcpHandler(mcpTestPassword)(w, rr)

	var resp mcpResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	result := resp.Result.(map[string]any)
	assert.Nil(t, result["isError"], "%v", result)
	content := result["content"].([]any)
	assert.Contains(t, content[0].(map[string]any)["text"], `"webhookSecret":"whs_l1"`)
}

// --- send_message self-send guard (#1525) ---------------------------------
//
// The orchestrator's 11-misfire evidence class: a caller addressing
// send_message at its OWN session delivers silently (the message
// boomerangs as the caller's next turn) with no send-time signal. The
// guard: target==origin (injected OR declared) DELIVERS anyway
// (legitimate self-notes exist — the issue's explicit not-a-refusal
// ruling) but the result carries a LOUD warning field plus a
// plain-language line in the result body.

func TestMCPSendMessage_SelfSendGuard_WarnsButDelivers_Injected(t *testing.T) {
	f := newFakeAgent()
	caller := f.newSession("orchestrator")
	withAgentServer(t, f.handler(t))

	out, err := mcpSendMessage(context.Background(), mcpTestPassword, caller, "self note: re-check the board", caller)
	require.NoError(t, err, "self-send is a WARNING, never a refusal")
	assert.Contains(t, out, `"warning"`, "the warning field must be present on self-send")
	assert.Contains(t, out, "target is your own session", "the warning text names the condition")
	assert.Contains(t, out, `"status":"delivering"`)

	require.Eventually(t, func() bool {
		return len(f.sentFor(caller)) == 1
	}, 5*time.Second, 50*time.Millisecond, "self-send still delivers (the self-note use case)")
	parts := f.sentFor(caller)[0]["parts"].([]any)
	delivered := parts[0].(map[string]any)["text"].(string)
	assert.Contains(t, delivered, "self note: re-check the board")
}

func TestMCPSendMessage_SelfSendGuard_AbsentOnNormalSend(t *testing.T) {
	f := newFakeAgent()
	target := f.newSession("worker")
	caller := f.newSession("orchestrator")
	withAgentServer(t, f.handler(t))

	out, err := mcpSendMessage(context.Background(), mcpTestPassword, target, "status?", caller)
	require.NoError(t, err)
	assert.NotContains(t, out, `"warning"`, "a normal cross-session send carries NO warning — the guard must not fire")
}

// --- send_message emission-duplication recovery (#1530) -------------------
//
// The 13-misfire evidence class (the orchestrator's 11 + this
// worker's 2, all while REPORTING the #1525 fix): the model emits
// send_message with session_id carrying an ESCAPED JSON tail
// fragment — `TARGET","lsp_injected_session":"ORIGIN"}` — a
// duplication slip over a similar prior call made visible in
// context. Probes (scripts/1530-arg-mutation-probe.mjs,
// 1530-corrupt-args-liveprobe.py) FALSIFIED the plugin/serializer
// race: V8's synchronous stringify cannot emit the shape; the
// escapes prove the corruption predates serialization (model
// emission). agentd currently hard-fails these — the message is
// LOST though the intent (leading target id) is mechanically
// recoverable. The guard: detect the exact fragment mark, recover
// the target from the leading id, deliver, and warn LOUDLY
// (omit-when-clean, the #1525 pattern).

// The exact instance shape: escaped tail fragment WITH the trailing
// brace, injected origin matching the fragment's embedded copy.
func TestMCPSendMessage_EmissionDuplicationGuard_RecoversTargetAndWarns(t *testing.T) {
	f := newFakeAgent()
	target := f.newSession("worker")
	caller := f.newSession("orchestrator")
	withAgentServer(t, f.handler(t))

	corrupt := target + `","lsp_injected_session":"` + caller + `"}`
	out, err := mcpSendMessage(context.Background(), mcpTestPassword, corrupt, "lane report", caller)
	require.NoError(t, err, "recovery is a WARNING + delivery, never a refusal")
	assert.Contains(t, out, `"warning"`, "the warning field must be present on a recovered send")
	assert.Contains(t, out, "duplicated-argument fragment", "the warning names the condition")
	assert.Contains(t, out, `"session_id":"`+target+`"`, "the result reports the RECOVERED target id")

	require.Eventually(t, func() bool {
		return len(f.sentFor(target)) == 1
	}, 5*time.Second, 50*time.Millisecond, "the recovered send delivers to the intended target")
	parts := f.sentFor(target)[0]["parts"].([]any)
	delivered := parts[0].(map[string]any)["text"].(string)
	assert.Contains(t, delivered, "lane report")
	assert.NotContains(t, delivered, "lsp_injected_session", "no fragment bytes bleed into the delivered payload")
}

// The no-brace variant (probe v2): everything else identical.
func TestMCPSendMessage_EmissionDuplicationGuard_NoBraceVariant(t *testing.T) {
	f := newFakeAgent()
	target := f.newSession("worker")
	caller := f.newSession("orchestrator")
	withAgentServer(t, f.handler(t))

	corrupt := target + `","lsp_injected_session":"` + caller + `"`
	out, err := mcpSendMessage(context.Background(), mcpTestPassword, corrupt, "lane report", caller)
	require.NoError(t, err)
	assert.Contains(t, out, `"warning"`)
	assert.Contains(t, out, `"session_id":"`+target+`"`)

	require.Eventually(t, func() bool {
		return len(f.sentFor(target)) == 1
	}, 5*time.Second, 50*time.Millisecond)
}

// The fragment's embedded origin copy is NOT trusted: a mismatch is
// cosmetic (the resolved origin — injected or declared — wins), but
// the warning names it so the odd shape is visible at send time.
func TestMCPSendMessage_EmissionDuplicationGuard_MismatchedEmbeddedOriginStillDelivers(t *testing.T) {
	f := newFakeAgent()
	target := f.newSession("worker")
	caller := f.newSession("orchestrator")
	withAgentServer(t, f.handler(t))

	corrupt := target + `","lsp_injected_session":"` + `ses_SOMEONE_ELSE` + `"}`
	out, err := mcpSendMessage(context.Background(), mcpTestPassword, corrupt, "lane report", caller)
	require.NoError(t, err)
	assert.Contains(t, out, `"warning"`)
	assert.Contains(t, out, "differs from the resolved origin", "the mismatch is surfaced, not silently ignored")
	assert.Contains(t, out, `"origin":"`+caller+`"`, "the RESOLVED origin wins attribution")

	require.Eventually(t, func() bool {
		return len(f.sentFor(target)) == 1
	}, 5*time.Second, 50*time.Millisecond)
}

// The predicate's EXTRACTOR-level contract ("Both extracted ids must
// be well-formed session ids") — the never-guess boundary: every row
// must refuse extraction. HANDLER-level behavior diverges deliberately
// since the post-v3 recovery (2026-11-14): rows with a VALID leading
// ses_TARGET fall through to recoverInjectedDestination and DELIVER
// (pinned: TestMCPSendMessage_V1MarkJunkOriginFallsThroughToGeneric-
// Recovery; see the CONTRACT note on the rejection-table comment
// above and the CONTRACT UPDATE in the extractor doc).
func TestSplitDuplicatedArgFragment_RejectionHalf(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value string
	}{
		{"clean id, no fragment mark", "ses_TARGET"},
		{"empty target (mark at index 0)", `","lsp_injected_session":"ses_ORIGIN"}`},
		// #1816: a 3-word leading form IS a phrase — recoverable now
		// (phrases are the canonical address; the acceptance half
		// pins it). The malformed row stays genuinely non-ref: spaces
		// can never be a session address.
		{"malformed leading id (spaces)", `not an id","lsp_injected_session":"ses_ORIGIN"}`},
		{"two-word leading form (not a phrase)", `two-words","lsp_injected_session":"ses_ORIGIN"}`},
		{"malformed embedded origin", `ses_TARGET","lsp_injected_session":"not an id"}`},
		{"two-word embedded origin (not a phrase)", `ses_TARGET","lsp_injected_session":"two-words"}`},
		{"empty embedded origin", `ses_TARGET","lsp_injected_session":""}`},
		{"trailing garbage after origin", `ses_TARGET","lsp_injected_session":"ses_ORIGIN"}junk`},
		{"multi-mark value", `ses_A","lsp_injected_session":"ses_B","lsp_injected_session":"ses_C"}`},
		{"non-ses prefix target", `xxx_TARGET","lsp_injected_session":"ses_ORIGIN"}`},
		{"non-ses prefix origin", `ses_TARGET","lsp_injected_session":"xxx_ORIGIN"}`},
		{"empty string", ""},
		{"fragment mark alone", `","lsp_injected_session":"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target, embedded, ok := splitDuplicatedArgFragment(tc.value)
			assert.False(t, ok, "must refuse recovery for %q", tc.value)
			assert.Empty(t, target)
			assert.Empty(t, embedded)
		})
	}
}

// The acceptance half, directly (the four integration rows above
// exercise it through mcpSendMessage; this pins the extractor's own
// return values).
func TestSplitDuplicatedArgFragment_AcceptanceHalf(t *testing.T) {
	target, embedded, ok := splitDuplicatedArgFragment(`ses_TARGET","lsp_injected_session":"ses_ORIGIN"}`)
	assert.True(t, ok)
	assert.Equal(t, "ses_TARGET", target)
	assert.Equal(t, "ses_ORIGIN", embedded)

	target, embedded, ok = splitDuplicatedArgFragment(`ses_TARGET","lsp_injected_session":"ses_ORIGIN"`)
	assert.True(t, ok, "no-brace variant accepts")
	assert.Equal(t, "ses_TARGET", target)
	assert.Equal(t, "ses_ORIGIN", embedded)

	// #1816: 3-word phrase forms recover on BOTH halves — phrases are
	// the canonical address and the emission slip follows the form the
	// caller sees in context.
	target, embedded, ok = splitDuplicatedArgFragment(`amber-falcon-glides","lsp_injected_session":"calm-otter-naps"}`)
	assert.True(t, ok, "phrase target + phrase origin recovers")
	assert.Equal(t, "amber-falcon-glides", target)
	assert.Equal(t, "calm-otter-naps", embedded)

	target, embedded, ok = splitDuplicatedArgFragment(`amber-falcon-glides","lsp_injected_session":"ses_ORIGIN"}`)
	assert.True(t, ok, "phrase target + legacy origin recovers")
	assert.Equal(t, "amber-falcon-glides", target)
	assert.Equal(t, "ses_ORIGIN", embedded)

	// Underscores are legal id characters (mirrors the seam grammar —
	// the recovered target is re-validated by SessionExists after).
	_, embedded, ok = splitDuplicatedArgFragment(`ses_T_1","lsp_injected_session":"ses_O_2"}`)
	assert.True(t, ok)
	assert.Equal(t, "ses_O_2", embedded)

	// r3 grammar alignment: HYPHENS are legal in the seam's id grammar
	// (#1364's deliberate widening) — a hyphenated leading id now
	// RECOVERS instead of silently falling back to the lossy pre-fix
	// path (the divergence the round pinned).
	target, embedded, ok = splitDuplicatedArgFragment(`ses_AB-C","lsp_injected_session":"ses_O-X_9"}`)
	assert.True(t, ok, "hyphenated ids recover (seam grammar parity)")
	assert.Equal(t, "ses_AB-C", target)
	assert.Equal(t, "ses_O-X_9", embedded)

	// The seam grammar's 1-128 TOTAL-length cap: an id past it is not
	// the platform's grammar and does not recover.
	_, _, ok = splitDuplicatedArgFragment(`ses_` + strings.Repeat("a", 125) + `","lsp_injected_session":"ses_O"}`)
	assert.False(t, ok, "ids past the seam grammar's 128-total cap refuse")
	_, _, ok = splitDuplicatedArgFragment(`ses_` + strings.Repeat("a", 124) + `","lsp_injected_session":"ses_O"}`)
	assert.True(t, ok, "the 128-total cap itself recovers (boundary)")
}

// The composition row (r1's missing case): a recovered target that
// ALSO equals the origin — the orchestrator's original misfire shape
// (a self-report addressed to itself with a corrupted id). Both
// warnings must appear, joined in the single warning field: the
// self-send note AND the recovery note.
func TestMCPSendMessage_EmissionDuplicationGuard_ComposedWithSelfSend(t *testing.T) {
	f := newFakeAgent()
	caller := f.newSession("orchestrator")
	withAgentServer(t, f.handler(t))

	corrupt := caller + `","lsp_injected_session":"` + caller + `"}`
	out, err := mcpSendMessage(context.Background(), mcpTestPassword, corrupt, "self report", caller)
	require.NoError(t, err)
	assert.Contains(t, out, `"warning"`, "the composed warning must be present")
	assert.Contains(t, out, "target is your own session", "the self-send part survives composition")
	assert.Contains(t, out, "duplicated-argument fragment", "the recovery part survives composition")
	assert.Contains(t, out, `"session_id":"`+caller+`"`, "the recovered target is reported")

	require.Eventually(t, func() bool {
		return len(f.sentFor(caller)) == 1
	}, 5*time.Second, 50*time.Millisecond, "the composed case still delivers (the self-note)")
}

// The guard must not mangle clean ids: a normal send carries no
// warning, and a clean bogus id still fails naming the CLEAN value.
func TestMCPSendMessage_EmissionDuplicationGuard_AbsentOnCleanIDs(t *testing.T) {
	f := newFakeAgent()
	target := f.newSession("worker")
	caller := f.newSession("orchestrator")
	withAgentServer(t, f.handler(t))

	out, err := mcpSendMessage(context.Background(), mcpTestPassword, target, "status?", caller)
	require.NoError(t, err)
	assert.NotContains(t, out, `"warning"`, "a normal send carries NO warning — the recovery must not fire")

	_, err = mcpSendMessage(context.Background(), mcpTestPassword, "ses_CLEAN_BOGUS", "hi", caller)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "fragment", "clean bogus ids take the plain not-found path")
	assert.Contains(t, err.Error(), "ses_CLEAN_BOGUS", "the error names the clean id")
}

// #1756 §1 (post-union verify find): origin is a canonical harness id
// post-resolution — the result must emit the PHRASE when the replica
// knows it and the raw id FLAGGED (origin_deprecated) when cold, never
// a silent full-id leak.
func TestMCPSendMessage_OriginEmitsPhraseOrFlaggedID(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("target")
	caller := f.newSession("ses_live_origin_x")
	withAgentServer(t, f.handler(t))

	// Cold replica: raw id ships, but FLAGGED.
	out, err := mcpSendMessage(context.Background(), mcpTestPassword, s1, "hi", caller)
	require.NoError(t, err)
	assert.Contains(t, out, fmt.Sprintf(`"origin":%q`, caller))
	assert.Contains(t, out, `"origin_deprecated":"true"`, "cold replica: the raw origin id must be flagged, never silent")

	// Warm replica (phrase known for the origin): the phrase ships,
	// unflagged.
	store := withShortIDStore(t)
	store.put("calm-otter-naps", caller)
	out2, err2 := mcpSendMessage(context.Background(), mcpTestPassword, s1, "hi again", caller)
	require.NoError(t, err2)
	assert.Contains(t, out2, `"origin":"calm-otter-naps"`)
	assert.NotContains(t, out2, `"origin_deprecated"`, "warm replica: the phrase needs no flag")
}

// r3 missing-test 1 (compact idle only): the session_id_deprecated
// marker emission, warm AND cold, plus the guarded deprecation note
// (clean refs carry NO empty-string field). The SIX other sites
// (rename, archive, delete, send_message session_id, abort, and
// compact's BUSY branch) are pinned by
// TestMCPEmission_SessionIDDeprecatedMarker_AllSurfaces below —
// together the two tests hold all seven `if idDegraded` blocks.
func TestMCPEmission_SessionIDDeprecatedMarker(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("one")
	withAgentServer(t, f.handler(t))

	// COLD replica: the raw id ships FLAGGED.
	outCold, err := mcpCompact(context.Background(), mcpTestPassword, s1, "")
	require.NoError(t, err)
	assert.Contains(t, outCold, `"session_id_deprecated":"true"`,
		"cold replica: the raw harness id must be flagged")
	assert.Contains(t, outCold, s1)
	// A clean canonical ref (the harness id is the deprecated form
	// here) carries the NOTE — non-empty.
	assert.Contains(t, outCold, `"deprecation":`)

	// WARM replica: the phrase ships, unflagged, and NO deprecation
	// field at all (r3 f4: never an empty-string emission). The
	// phrase goes in as the user typed it — mcpCompact resolves
	// internally and the note keys off the ORIGINAL ref.
	store := withShortIDStore(t)
	store.put("amber-falcon-naps", s1)
	outWarm, err := mcpCompact(context.Background(), mcpTestPassword, "amber-falcon-naps", "")
	require.NoError(t, err)
	assert.Contains(t, outWarm, `"session_id":"amber-falcon-naps"`)
	assert.NotContains(t, outWarm, "session_id_deprecated",
		"warm replica: the phrase needs no flag")
	assert.NotContains(t, outWarm, `"deprecation":`,
		"a phrase-form ref carries NO deprecation field — not an empty one")
}

// r3 missing-test 2: session_metadata rows emit the phrase from a
// warm replica (substituting s.ID would fail) and FLAG cold rows
// (id_deprecated, parity with session_list).
func TestMCPSessionMetadata_WarmReplicaEmitsPhraseAndFlagsCold(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("warm-row")
	s2 := f.newSession("cold-row")
	withAgentServer(t, f.handler(t))
	t.Setenv("WORKSPACE_ID", "ws-meta")

	store := withShortIDStore(t)
	store.put("amber-falcon-naps", s1)

	out, err := mcpSessionMetadata(context.Background(), mcpTestPassword, "", "", true, false)
	require.NoError(t, err)
	var res map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &res))
	byID := map[string]map[string]any{}
	for _, s := range res["sessions"].([]any) {
		m := s.(map[string]any)
		byID[m["session_id"].(string)] = m
	}
	warm, ok := byID["amber-falcon-naps"]
	require.True(t, ok, "the warm session's row must carry the PHRASE as its id")
	assert.NotContains(t, warm, "id_deprecated", "the phrase row carries no cold flag")
	cold, ok := byID[s2]
	require.True(t, ok, "the cold session's row keeps its harness id")
	assert.Equal(t, true, cold["id_deprecated"], "the cold row's harness id must be flagged")
}

// r4 missing-test 1 + retro completion: the five sibling
// session_id_deprecated sites (rename, archive, delete, send_message
// session_id, abort) plus compact's BUSY branch — the 7th site,
// asserted by no test even at r4 (#1806 post-merge residual) — each
// pins the marker PRESENT on a cold replica and ABSENT (with the
// phrase emitted) on a warm one, so no `if idDegraded` block can be
// deleted green.
func TestMCPEmission_SessionIDDeprecatedMarker_AllSurfaces(t *testing.T) {
	run := func(t *testing.T, call func(password, sessionID string) (string, error)) {
		t.Helper()
		f := newFakeAgent()
		s1 := f.newSession("marker")
		withAgentServer(t, f.handler(t))

		cold, err := call(mcpTestPassword, s1)
		require.NoError(t, err)
		assert.Contains(t, cold, `"session_id_deprecated":"true"`,
			"cold: the raw harness id must be flagged")

		store := withShortIDStore(t)
		store.put("amber-falcon-naps", s1)
		warm, err := call(mcpTestPassword, "amber-falcon-naps")
		require.NoError(t, err)
		assert.Contains(t, warm, `"session_id":"amber-falcon-naps"`,
			"warm: the phrase is the emitted id")
		assert.NotContains(t, warm, "session_id_deprecated",
			"warm: no flag on the phrase")
	}
	t.Run("rename", func(t *testing.T) {
		run(t, func(pw, sid string) (string, error) {
			return mcpRenameSession(context.Background(), pw, sid, "new title")
		})
	})
	// archive + delete ride the pod-identity platform surface — the
	// automation env seam (token file + API URL) needs a stub.
	withPlatformStub := func(t *testing.T) {
		t.Helper()
		platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		}))
		t.Cleanup(platform.Close)
		token := filepath.Join(t.TempDir(), "sa-token")
		require.NoError(t, os.WriteFile(token, []byte("tok"), 0o600))
		t.Setenv("WORKSPACE_ID", "ws-markers")
		t.Setenv("LLMSAFESPACE_API_URL", platform.URL)
		t.Setenv("LLMSAFESPACE_BOOTSTRAP_TOKEN_FILE", token)
	}
	t.Run("archive", func(t *testing.T) {
		withPlatformStub(t)
		run(t, func(pw, sid string) (string, error) {
			return mcpSessionArchive(context.Background(), pw, sid, true)
		})
	})
	t.Run("delete", func(t *testing.T) {
		withPlatformStub(t)
		run(t, func(pw, sid string) (string, error) {
			return mcpDeleteSession(context.Background(), pw, sid, "")
		})
	})
	t.Run("send_message session_id", func(t *testing.T) {
		// Inline: the ORIGIN must be a real session (validated by ID
		// — the #1452-immune probe), so this case builds its own
		// fixture instead of the shared run().
		f := newFakeAgent()
		target := f.newSession("marker-target")
		origin := f.newSession("marker-origin")
		withAgentServer(t, f.handler(t))
		cold, err := mcpSendMessage(context.Background(), mcpTestPassword, target, "hi", origin)
		require.NoError(t, err)
		assert.Contains(t, cold, `"session_id_deprecated":"true"`,
			"cold: the target's raw harness id must be flagged")
		store := withShortIDStore(t)
		store.put("amber-falcon-naps", target)
		warm, err := mcpSendMessage(context.Background(), mcpTestPassword, "amber-falcon-naps", "hi", origin)
		require.NoError(t, err)
		assert.Contains(t, warm, `"session_id":"amber-falcon-naps"`)
		assert.NotContains(t, warm, "session_id_deprecated")
	})
	t.Run("abort", func(t *testing.T) {
		run(t, func(pw, sid string) (string, error) {
			return mcpAbortSession(context.Background(), pw, sid)
		})
	})
	t.Run("compact busy", func(t *testing.T) {
		// Inline: the busy leg (mcp_tools.go:1193) detaches the
		// summarize and answers "scheduled", so it needs a busy
		// fixture the shared run() doesn't build — the send_message
		// subtest's inline precedent.
		f := newFakeAgent()
		s1 := f.newSession("marker-busy")
		f.busySet[s1] = true
		withAgentServer(t, f.handler(t))

		cold, err := mcpCompact(context.Background(), mcpTestPassword, s1, "")
		require.NoError(t, err)
		assert.Contains(t, cold, `"status":"scheduled"`,
			"the BUSY branch is the leg under test (idle is the sibling test above)")
		assert.Contains(t, cold, `"session_id_deprecated":"true"`,
			"cold: the raw harness id must be flagged on the busy leg")
		assert.Contains(t, cold, s1)

		store := withShortIDStore(t)
		store.put("amber-falcon-naps", s1)
		warm, err := mcpCompact(context.Background(), mcpTestPassword, "amber-falcon-naps", "")
		require.NoError(t, err)
		assert.Contains(t, warm, `"status":"scheduled"`,
			"still busy — the phrase resolves to the same scheduled leg")
		assert.Contains(t, warm, `"session_id":"amber-falcon-naps"`,
			"warm: the phrase is the emitted id")
		assert.NotContains(t, warm, "session_id_deprecated",
			"warm: no flag on the phrase")

		// Join the detached summarize goroutine(s) before test end
		// (CompactBusyFullStack convention — no goroutine may
		// outlive the test's server swap).
		require.Eventually(t, func() bool {
			return f.lastSummary(s1) != nil
		}, 5*time.Second, 50*time.Millisecond)
	})
}
