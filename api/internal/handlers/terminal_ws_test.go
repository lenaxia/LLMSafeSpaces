// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// --- The WS-bridge lifecycle pins (the PTY surface's executable contract) ---
//
// The ticket HTTP flow is pinned by terminal_test.go (unit) and
// router_terminal_test.go (through the real router + middleware); the
// WebSocket upgrade's Origin policy by terminal_origin_test.go (G35). What
// NOTHING pinned — and what US-14.2's acceptance criteria require
// ("Integration test: connect, run `echo hello`, verify output, disconnect")
// — is the bridge itself: attach via a real WebSocket upgrade, the
// input→output round-trip, resize delivery, the exit frame (the terminal
// process's death observed at the surface), the mid-stream tear, and the
// exec-refusal error frames. These pins drive the REAL handler through a
// REAL gin router and a REAL gorilla WebSocket upgrade against an
// httptest.Server; only the K8s SPDY transport is mocked away, behind the
// newExecExecutor seam (terminal.go) — the stdin/stdout pipes and the
// TerminalSizeQueue the script sees are the handler's own machinery.

// scriptedExecutor is the remotecommand.Executor stand-in behind the
// newExecExecutor seam. It runs against the handler's REAL stdin/stdout
// pipes and TerminalSizeQueue; only the K8s network is fake. finalErr is
// what the stream returns — it drives the exit frame's code (nil → 0,
// non-nil → 1), i.e. the scripted process's death observed at the surface.
type scriptedExecutor struct {
	script   func(opts remotecommand.StreamOptions) error
	finalErr error

	mu    sync.Mutex
	sizes []remotecommand.TerminalSize
	ran   bool
}

func (s *scriptedExecutor) Stream(remotecommand.StreamOptions) error {
	return fmt.Errorf("scriptedExecutor: legacy Stream is not wired (the handler uses StreamWithContext)")
}

func (s *scriptedExecutor) StreamWithContext(_ context.Context, opts remotecommand.StreamOptions) error {
	s.mu.Lock()
	s.ran = true
	s.mu.Unlock()
	if opts.TerminalSizeQueue != nil {
		// Consume the handler's pre-buffered initial size here: the
		// handler's resize send is non-blocking and DROPS when the 1-slot
		// buffer still holds the initial size, so a later client resize
		// is only deliverable once this initial size was consumed.
		if size := opts.TerminalSizeQueue.Next(); size != nil {
			s.recordSize(*size)
		}
	}
	if s.script != nil {
		if err := s.script(opts); err != nil {
			return err
		}
	}
	return s.finalErr
}

func (s *scriptedExecutor) recordSize(size remotecommand.TerminalSize) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sizes = append(s.sizes, size)
}

func (s *scriptedExecutor) recordedSizes() []remotecommand.TerminalSize {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]remotecommand.TerminalSize(nil), s.sizes...)
}

func (s *scriptedExecutor) didRun() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ran
}

// --- Harness ---

type terminalWSHarness struct {
	server  *httptest.Server
	handler *TerminalHandler
	cache   *mockTerminalCache
	wsGet   *mockWorkspaceGetter
	exec    *scriptedExecutor
	k8sStub *podStubServer
}

// podStubServer stands in for the K8s API server's ONE read the bridge
// makes: the F1.3.6 pod-ownership Get. The exec request itself never
// leaves the process (the newExecExecutor seam intercepts before any SPDY
// dial), so the stub only needs to serve — or 404 — the pod object over
// the clientset's real HTTP path. (A fake clientset cannot stand in here:
// its RESTClient has no transport, so the bridge's exec-URL build panics
// — the stub exercises the handler's real URL-building path instead.)
type podStubServer struct {
	srv  *httptest.Server
	mu   sync.Mutex
	pods map[string]*corev1.Pod // by name
}

func newPodStubServer(t *testing.T, pods ...*corev1.Pod) *podStubServer {
	t.Helper()
	s := &podStubServer{pods: make(map[string]*corev1.Pod, len(pods))}
	for _, p := range pods {
		s.pods[p.Name] = p
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.servePod)
	s.srv = httptest.NewServer(mux)
	t.Cleanup(s.srv.Close)
	return s
}

func (s *podStubServer) servePod(w http.ResponseWriter, r *http.Request) {
	// GET /api/v1/namespaces/{ns}/pods/{name}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) != 6 || parts[0] != "api" || parts[1] != "v1" ||
		parts[2] != "namespaces" || parts[4] != "pods" {
		http.Error(w, "unexpected stub path", http.StatusNotFound)
		return
	}
	s.mu.Lock()
	pod, ok := s.pods[parts[5]]
	s.mu.Unlock()
	if !ok {
		http.Error(w, "pod not found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(pod)
}

// newTerminalWSHarness builds the full in-process surface: the real
// TerminalHandler on a real gin router (both routes, the ticket route with
// the auth middleware stub) served by a real httptest.Server, a real
// clientset pointed at the pod stub for the ownership Get (F1.3.6), and
// the scripted executor behind the seam. Pods are pre-seeded with the
// llmsafespaces.dev/workspace label; an empty workspaceID seeds an
// UNLABELED pod (the ownership-mismatch arm).
func newTerminalWSHarness(t *testing.T, pods ...*corev1.Pod) *terminalWSHarness {
	t.Helper()
	gin.SetMode(gin.TestMode)

	cache := newMockTerminalCache()
	wsGetter := &mockWorkspaceGetter{workspaces: map[string]*v1.Workspace{
		"ws-1":         makeTerminalWorkspace("ws-1", string(v1.WorkspacePhaseActive)),
		"ws-suspended": makeTerminalWorkspace("ws-suspended", "Suspended"),
	}}
	exec := &scriptedExecutor{}

	stub := newPodStubServer(t, pods...)
	client, err := kubernetes.NewForConfig(&rest.Config{Host: stub.srv.URL})
	require.NoError(t, err)

	h := NewTerminalHandler(cache, wsGetter, "llmsafespaces", nil, nil)
	h.SetExecConfig(&rest.Config{Host: stub.srv.URL}, client)

	orig := currentNewExecExecutor()
	setNewExecExecutor(func(_ *rest.Config, _ string, _ *url.URL) (remotecommand.Executor, error) {
		return exec, nil
	})
	t.Cleanup(func() { setNewExecExecutor(orig) })

	srv := newTerminalWSServer(h)
	t.Cleanup(srv.Close)

	return &terminalWSHarness{server: srv, handler: h, cache: cache, wsGet: wsGetter, exec: exec, k8sStub: stub}
}

func newTerminalWSServer(h *TerminalHandler) *httptest.Server {
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("userID", "user-1")
		c.Next()
	})
	r.POST("/api/v1/workspaces/:id/terminal/ticket", h.HandleTicket)
	r.GET("/api/v1/workspaces/:id/terminal", h.HandleTerminal)
	return httptest.NewServer(r)
}

func terminalPod(name, workspaceID string) *corev1.Pod {
	labels := map[string]string{}
	if workspaceID != "" {
		labels["llmsafespaces.dev/workspace"] = workspaceID
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "llmsafespaces",
			Labels:    labels,
		},
	}
}

func requestTerminalTicket(t *testing.T, serverURL, workspaceID string) string {
	t.Helper()
	resp, err := http.Post(serverURL+"/api/v1/workspaces/"+workspaceID+"/terminal/ticket", "", nil)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode, "ticket request must succeed")
	var body TicketResponse
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
	return body.Ticket
}

func dialTerminalWS(t *testing.T, srv *httptest.Server, workspaceID, rawQuery string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") +
		"/api/v1/workspaces/" + workspaceID + "/terminal" + rawQuery
	dialer := websocket.Dialer{HandshakeTimeout: 5 * time.Second}
	return dialer.Dial(wsURL, nil)
}

func readWSFrame(t *testing.T, conn *websocket.Conn) TerminalMessage {
	t.Helper()
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
	_, raw, err := conn.ReadMessage()
	require.NoError(t, err, "expected a JSON frame, got a read error (close/teardown instead)")
	var msg TerminalMessage
	require.NoError(t, json.Unmarshal(raw, &msg), "terminal frames are JSON (US-14.2 protocol)")
	return msg
}

// readWSTeardown asserts the connection is closed by the server after the
// last frame (the bridge's own teardown, not a hang).
func readWSTeardown(t *testing.T, conn *websocket.Conn) {
	t.Helper()
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
	_, _, err := conn.ReadMessage()
	require.Error(t, err, "the server must close the connection after the last frame")
}

func seedTicket(t *testing.T, cache *mockTerminalCache, ticket, workspaceID string) {
	t.Helper()
	data, err := json.Marshal(ticketData{UserID: "user-1", WorkspaceID: workspaceID})
	require.NoError(t, err)
	require.NoError(t, cache.Set(context.Background(), ticketKeyPrefix+ticket, string(data), ticketTTL))
}

// TestTerminalTicket_DenyWithoutAuth_401 pins the ticket route's own
// fail-closed fallback: with NO auth middleware (no userID in the gin
// context), HandleTicket returns 401 and mints nothing. The middleware is
// the primary ownership gate (design 0041 Story 2); this is the handler's
// own second line — a missing middleware can never silently mint tickets.
func TestTerminalTicket_DenyWithoutAuth_401(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cache := newMockTerminalCache()
	wsGetter := &mockWorkspaceGetter{workspaces: map[string]*v1.Workspace{
		"ws-1": makeTerminalWorkspace("ws-1", string(v1.WorkspacePhaseActive)),
	}}
	h := NewTerminalHandler(cache, wsGetter, "llmsafespaces", nil, nil)
	r := gin.New() // deliberately NO auth middleware
	r.POST("/api/v1/workspaces/:id/terminal/ticket", h.HandleTicket)
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)

	resp, err := http.Post(srv.URL+"/api/v1/workspaces/ws-1/terminal/ticket", "", nil)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()

	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	var body map[string]string
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
	assert.Equal(t, "authentication required", body["error"])
	assert.Empty(t, cache.store, "an unauthenticated ticket request must mint no ticket")
}

// --- Happy path: attach → stream → round-trip → exit ---

// TestTerminalWS_AttachWithoutExecConfig_ErrorFrame pins the designed
// degradation when the handler has no exec wiring (the historical test
// mode): the ticket-only WebSocket upgrade SUCCEEDS (auth is the ticket,
// not the exec config), and the surface says so — a typed error frame,
// then close. Never silence (B0): an unbridgeable attach is an error
// frame, not a hung connection. Source of truth: terminal.go's
// restConfig/clientset-nil arm; the openapi entry's error framing.
func TestTerminalWS_AttachWithoutExecConfig_ErrorFrame(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cache := newMockTerminalCache()
	wsGetter := &mockWorkspaceGetter{workspaces: map[string]*v1.Workspace{
		"ws-1": makeTerminalWorkspace("ws-1", string(v1.WorkspacePhaseActive)),
	}}
	h := NewTerminalHandler(cache, wsGetter, "llmsafespaces", nil, nil)
	// No SetExecConfig — the exec-not-configured arm.
	srv := newTerminalWSServer(h)
	t.Cleanup(srv.Close)

	ticket := requestTerminalTicket(t, srv.URL, "ws-1")
	conn, resp, err := dialTerminalWS(t, srv, "ws-1", "?ticket="+ticket)
	require.NoError(t, err, "a valid ticket must upgrade even without exec wiring")
	require.Equal(t, http.StatusSwitchingProtocols, resp.StatusCode)
	defer func() { _ = conn.Close() }()

	msg := readWSFrame(t, conn)
	assert.Equal(t, "error", msg.Type, "the degradation must surface as an error frame")
	assert.Equal(t, "exec not configured", msg.Message)
	readWSTeardown(t, conn)
}

// TestTerminalWS_RoundTrip_InputToOutput pins US-14.2's acceptance
// criterion end to end: ticket → WebSocket upgrade → an input frame
// reaches the bridge's stdin → the bridge's stdout comes back as an
// output frame with the SAME bytes → the shell's clean death is observed
// as {"type":"exit","code":0} → the server closes. The round-trip runs
// over the handler's own io.Pipe machinery; only the SPDY transport is
// scripted.
func TestTerminalWS_RoundTrip_InputToOutput(t *testing.T) {
	input := "echo hello\n"
	h := newTerminalWSHarness(t, terminalPod("ws-1-pod", "ws-1"))
	h.exec.script = func(opts remotecommand.StreamOptions) error {
		buf := make([]byte, len(input))
		if _, err := io.ReadFull(opts.Stdin, buf); err != nil {
			return err
		}
		if _, err := opts.Stdout.Write(buf); err != nil {
			return err
		}
		return nil
	}

	ticket := requestTerminalTicket(t, h.server.URL, "ws-1")
	conn, resp, err := dialTerminalWS(t, h.server, "ws-1", "?ticket="+ticket)
	require.NoError(t, err)
	require.Equal(t, http.StatusSwitchingProtocols, resp.StatusCode)
	defer func() { _ = conn.Close() }()

	require.NoError(t, conn.WriteJSON(TerminalMessage{Type: "input", Data: input}))

	out := readWSFrame(t, conn)
	assert.Equal(t, "output", out.Type)
	assert.Equal(t, input, out.Data, "the bridge must echo the input bytes verbatim")

	exit := readWSFrame(t, conn)
	assert.Equal(t, "exit", exit.Type)
	assert.Equal(t, 0, exit.Code, "a clean script exit must observe code 0 at the surface")
	readWSTeardown(t, conn)
	assert.True(t, h.exec.didRun(), "the bridge must have run the exec stream")
}

// TestTerminalWS_Resize_ReachesExecStream pins the resize control frame:
// the handler's pre-buffered initial 80x24 is the stream's first size,
// and a client resize frame lands as the next TerminalSizeQueue entry —
// the US-14.2 example shape (cols 120, rows 40).
func TestTerminalWS_Resize_ReachesExecStream(t *testing.T) {
	input := "echo\n"
	h := newTerminalWSHarness(t, terminalPod("ws-1-pod", "ws-1"))
	h.exec.script = func(opts remotecommand.StreamOptions) error {
		buf := make([]byte, len(input))
		if _, err := io.ReadFull(opts.Stdin, buf); err != nil {
			return err
		}
		if _, err := opts.Stdout.Write(buf); err != nil {
			return err
		}
		// The initial size was consumed at stream entry; this Next()
		// blocks until the client's resize is in the handler's buffer.
		size := opts.TerminalSizeQueue.Next()
		if size == nil {
			return fmt.Errorf("size queue closed before the resize arrived")
		}
		h.exec.recordSize(*size)
		return nil
	}

	ticket := requestTerminalTicket(t, h.server.URL, "ws-1")
	conn, resp, err := dialTerminalWS(t, h.server, "ws-1", "?ticket="+ticket)
	require.NoError(t, err)
	require.Equal(t, http.StatusSwitchingProtocols, resp.StatusCode)
	defer func() { _ = conn.Close() }()

	require.NoError(t, conn.WriteJSON(TerminalMessage{Type: "input", Data: input}))
	out := readWSFrame(t, conn)
	require.Equal(t, "output", out.Type)

	require.NoError(t, conn.WriteJSON(TerminalMessage{Type: "resize", Cols: 120, Rows: 40}))
	exit := readWSFrame(t, conn)
	require.Equal(t, "exit", exit.Type)

	sizes := h.exec.recordedSizes()
	require.Len(t, sizes, 2, "initial size + the client resize")
	assert.Equal(t, uint16(80), sizes[0].Width, "the handler pre-buffers 80x24")
	assert.Equal(t, uint16(24), sizes[0].Height)
	assert.Equal(t, uint16(120), sizes[1].Width, "the resize frame must reach the exec stream")
	assert.Equal(t, uint16(40), sizes[1].Height)
}

// --- Happy-adjacent unhappy arms: the process's death typed at the surface ---

// TestTerminalWS_ExitCode1_OnExecFailure pins the failed-process arm: an
// exec stream that ends with an error is observed at the surface as
// {"type":"exit","code":1} — never silence, never a bare close.
func TestTerminalWS_ExitCode1_OnExecFailure(t *testing.T) {
	input := "boom\n"
	h := newTerminalWSHarness(t, terminalPod("ws-1-pod", "ws-1"))
	h.exec.script = func(opts remotecommand.StreamOptions) error {
		buf := make([]byte, len(input))
		if _, err := io.ReadFull(opts.Stdin, buf); err != nil {
			return err
		}
		if _, err := opts.Stdout.Write(buf); err != nil {
			return err
		}
		// The script's own error return is what the bridge maps to the
		// exit frame's code 1 (terminal.go: err != nil → exitCode 1).
		return fmt.Errorf("scripted process died uncleanly")
	}

	ticket := requestTerminalTicket(t, h.server.URL, "ws-1")
	conn, resp, err := dialTerminalWS(t, h.server, "ws-1", "?ticket="+ticket)
	require.NoError(t, err)
	require.Equal(t, http.StatusSwitchingProtocols, resp.StatusCode)
	defer func() { _ = conn.Close() }()

	require.NoError(t, conn.WriteJSON(TerminalMessage{Type: "input", Data: input}))
	out := readWSFrame(t, conn)
	require.Equal(t, "output", out.Type)

	exit := readWSFrame(t, conn)
	assert.Equal(t, "exit", exit.Type)
	assert.Equal(t, 1, exit.Code, "a failed exec stream must be observed as exit code 1")
	readWSTeardown(t, conn)
}

// --- Tear mid-stream ---

// TestTerminalWS_TearMidStream_ReleasesSlot pins the mid-stream tear: an
// abrupt client disconnect tears the bridge (the exec stream's stdin
// closes → the stream ends), the exit write on the dead connection is
// best-effort (no panic, no hang), and the per-workspace connection slot
// is RELEASED — a fresh attach on the same workspace succeeds (per-limit
// 1 makes the release observable). The US-14.2 tear-down class observed
// at the surface.
func TestTerminalWS_TearMidStream_ReleasesSlot(t *testing.T) {
	h := newTerminalWSHarness(t, terminalPod("ws-1-pod", "ws-1"))
	h.handler.maxPerWorkspaceConns = 1 // make the slot accounting observable
	h.exec.script = func(opts remotecommand.StreamOptions) error {
		if _, err := opts.Stdout.Write([]byte("mid-stream marker")); err != nil {
			return err
		}
		_, err := io.ReadAll(opts.Stdin) // ends when the tear closes the bridge's stdin
		return err
	}

	// Attach 1: hold the workspace's only slot, then tear abruptly.
	ticket := requestTerminalTicket(t, h.server.URL, "ws-1")
	conn1, resp, err := dialTerminalWS(t, h.server, "ws-1", "?ticket="+ticket)
	require.NoError(t, err)
	require.Equal(t, http.StatusSwitchingProtocols, resp.StatusCode)

	marker := readWSFrame(t, conn1)
	require.Equal(t, "output", marker.Type)
	require.Equal(t, "mid-stream marker", marker.Data)
	require.NoError(t, conn1.Close()) // THE TEAR — mid-stream, no exit frame read

	// The slot must come back: a fresh attach succeeds. Each attempt uses
	// a FRESH ticket — a dial that hits the not-yet-released slot still
	// consumes its ticket (single-use consumption precedes the limit
	// check), so a reused ticket would turn the retry into a 401.
	ticket2 := ""
	var conn2 *websocket.Conn
	require.NoError(t, wait.PollUntilContextTimeout(context.Background(), 50*time.Millisecond, 5*time.Second, true,
		func(_ context.Context) (bool, error) {
			ticket2 = requestTerminalTicket(t, h.server.URL, "ws-1")
			c, _, dialErr := dialTerminalWS(t, h.server, "ws-1", "?ticket="+ticket2)
			if dialErr != nil {
				return false, nil // slot not yet released; retry on a fresh ticket
			}
			conn2 = c
			return true, nil
		}), "the torn connection's slot must be released for a fresh attach")
	defer func() { _ = conn2.Close() }()

	marker2 := readWSFrame(t, conn2)
	assert.Equal(t, "mid-stream marker", marker2.Data, "the fresh attach must bridge again")
}

// --- Deny without auth (ticket-only surface) ---

// TestTerminalWS_Deny_NoTicket_401 pins the WS route's deny arm over the
// REAL transport: no ticket → HTTP 401 before any upgrade. The WS route
// sits outside the JWT middleware by design (design 0041 edge case 3) —
// the ticket IS the auth, so its absence is a pre-upgrade 401.
func TestTerminalWS_Deny_NoTicket_401(t *testing.T) {
	h := newTerminalWSHarness(t, terminalPod("ws-1-pod", "ws-1"))

	_, resp, err := dialTerminalWS(t, h.server, "ws-1", "")
	require.Error(t, err, "a dial without a ticket must not upgrade")
	require.NotNil(t, resp)
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	assert.False(t, h.exec.didRun(), "no bridge may run for an unauthenticated dial")
}

// TestTerminalWS_Deny_ExpiredTicket_401 pins the expiry shape: a ticket
// that is no longer in the store (the Redis TTL expiry surfaces as a
// cache miss) is a pre-upgrade 401.
func TestTerminalWS_Deny_ExpiredTicket_401(t *testing.T) {
	h := newTerminalWSHarness(t, terminalPod("ws-1-pod", "ws-1"))

	_, resp, err := dialTerminalWS(t, h.server, "ws-1", "?ticket=tkt_never_issued")
	require.Error(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	assert.False(t, h.exec.didRun())
}

// TestTerminalWS_TicketSingleUse_OverRealUpgrade pins single-use at the
// real upgrade: the first dial consumes the ticket and upgrades; a second
// dial with the SAME ticket is a 401. (The router pin proves consumption
// over a non-upgrade request; this proves it over a real WebSocket
// handshake — the attack-relevant path.)
func TestTerminalWS_TicketSingleUse_OverRealUpgrade(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cache := newMockTerminalCache()
	wsGetter := &mockWorkspaceGetter{workspaces: map[string]*v1.Workspace{
		"ws-1": makeTerminalWorkspace("ws-1", string(v1.WorkspacePhaseActive)),
	}}
	h := NewTerminalHandler(cache, wsGetter, "llmsafespaces", nil, nil)
	srv := newTerminalWSServer(h)
	t.Cleanup(srv.Close)

	ticket := requestTerminalTicket(t, srv.URL, "ws-1")
	conn, _, err := dialTerminalWS(t, srv, "ws-1", "?ticket="+ticket)
	require.NoError(t, err, "first use must upgrade")
	msg := readWSFrame(t, conn)
	require.Equal(t, "error", msg.Type) // exec not configured (no exec wiring in this harness)
	_ = conn.Close()

	_, resp, err := dialTerminalWS(t, srv, "ws-1", "?ticket="+ticket)
	require.Error(t, err, "the ticket is single-use")
	require.NotNil(t, resp)
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
}

// --- Attach-time phase re-check (the stale-ticket arm) ---

// TestTerminalWS_Attach_PhaseRecheck_SuspendedWorkspace_409 pins the
// attach-time re-check: a ticket seeded for a workspace that has since
// left Active (suspend between ticket issue and connect) is rejected with
// 409 BEFORE the upgrade — a dead workspace never upgrades a terminal.
func TestTerminalWS_Attach_PhaseRecheck_SuspendedWorkspace_409(t *testing.T) {
	h := newTerminalWSHarness(t)

	seedTicket(t, h.cache, "tkt_stale_phase", "ws-suspended")

	_, resp, err := dialTerminalWS(t, h.server, "ws-suspended", "?ticket=tkt_stale_phase")
	require.Error(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, http.StatusConflict, resp.StatusCode)
	assert.False(t, h.exec.didRun())
}

// --- Exec refusal arms (F1.3.6 defense-in-depth) ---

// TestTerminalWS_PodOwnershipMismatch_RefusesExec pins the F1.3.6
// ownership probe: a pod whose llmsafespaces.dev/workspace label does not
// match the authenticated workspace is refused BEFORE any exec — typed
// error frame, close, and the executor never runs.
func TestTerminalWS_PodOwnershipMismatch_RefusesExec(t *testing.T) {
	h := newTerminalWSHarness(t, terminalPod("ws-1-pod", "ws-other"))

	ticket := requestTerminalTicket(t, h.server.URL, "ws-1")
	conn, resp, err := dialTerminalWS(t, h.server, "ws-1", "?ticket="+ticket)
	require.NoError(t, err, "the attach itself succeeds — the refusal is in the bridge")
	require.Equal(t, http.StatusSwitchingProtocols, resp.StatusCode)
	defer func() { _ = conn.Close() }()

	msg := readWSFrame(t, conn)
	assert.Equal(t, "error", msg.Type)
	assert.Equal(t, "pod ownership mismatch — refusing exec", msg.Message)
	readWSTeardown(t, conn)
	assert.False(t, h.exec.didRun(), "no exec may run against an unowned pod")
}

// TestTerminalWS_PodLookupFailed_ErrorFrame pins the pod-lookup arm: a
// workspace Status.PodName that resolves to nothing is a typed error
// frame, never a hang or a silent close.
func TestTerminalWS_PodLookupFailed_ErrorFrame(t *testing.T) {
	h := newTerminalWSHarness(t) // no pods in the fake cluster

	ticket := requestTerminalTicket(t, h.server.URL, "ws-1")
	conn, resp, err := dialTerminalWS(t, h.server, "ws-1", "?ticket="+ticket)
	require.NoError(t, err)
	require.Equal(t, http.StatusSwitchingProtocols, resp.StatusCode)
	defer func() { _ = conn.Close() }()

	msg := readWSFrame(t, conn)
	assert.Equal(t, "error", msg.Type)
	assert.Equal(t, "pod lookup failed", msg.Message)
	readWSTeardown(t, conn)
	assert.False(t, h.exec.didRun())
}

// --- Connection limit observed at the WS transport ---

// TestTerminalWS_ConnectionLimit_429_AtSurface pins the per-workspace
// limit at the real transport: a held terminal connection exhausts the
// (test-shrunk) limit and the next dial is a pre-upgrade 429 naming the
// limit; releasing the held connection restores attachability.
func TestTerminalWS_ConnectionLimit_429_AtSurface(t *testing.T) {
	h := newTerminalWSHarness(t, terminalPod("ws-1-pod", "ws-1"))
	h.handler.maxPerWorkspaceConns = 1
	h.exec.script = func(opts remotecommand.StreamOptions) error {
		_, err := io.ReadAll(opts.Stdin) // hold the bridge open until the client tears
		return err
	}

	ticket1 := requestTerminalTicket(t, h.server.URL, "ws-1")
	conn1, resp, err := dialTerminalWS(t, h.server, "ws-1", "?ticket="+ticket1)
	require.NoError(t, err)
	require.Equal(t, http.StatusSwitchingProtocols, resp.StatusCode)

	ticket2 := requestTerminalTicket(t, h.server.URL, "ws-1")
	_, resp2, err := dialTerminalWS(t, h.server, "ws-1", "?ticket="+ticket2)
	require.Error(t, err, "the limit is enforced before the upgrade")
	require.NotNil(t, resp2)
	assert.Equal(t, http.StatusTooManyRequests, resp2.StatusCode)

	// Release, then attach again. Fresh ticket per attempt: a dial that
	// lands on the not-yet-released slot burns its ticket (consumption
	// precedes the limit check), so a fixed ticket cannot survive retries.
	require.NoError(t, conn1.Close())
	ticket3 := ""
	var conn3 *websocket.Conn
	require.NoError(t, wait.PollUntilContextTimeout(context.Background(), 50*time.Millisecond, 5*time.Second, true,
		func(_ context.Context) (bool, error) {
			ticket3 = requestTerminalTicket(t, h.server.URL, "ws-1")
			c, _, dialErr := dialTerminalWS(t, h.server, "ws-1", "?ticket="+ticket3)
			if dialErr != nil {
				return false, nil
			}
			conn3 = c
			return true, nil
		}), "a released slot must be re-attachable")
	_ = conn3.Close()
}
