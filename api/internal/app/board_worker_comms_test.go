// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_worker_comms_test.go — the #1959 delivery-seam WIRING pins.
//
// The #1959 root cause: the bounce re-dispatch seam (and the halt/resume
// directive messenger) delivered via a route the pinned opencode did
// not serve, and the fake-based TestBounce1959_* pins faked the
// adapter, so they could not see the HTTP route the production adapter
// actually rides — every bounce deterministically fell back to a fresh
// spawn (the owner's token-drain concern) while the fakes stayed green.
//
// These pins drive the PRODUCTION constructors against a stub opencode
// 2.x pod (boardV2Pod): the generation probe answers 2.x, the prompt
// route (POST /api/session/:id/prompt) admits the turn into the inbox,
// and the message store (GET /api/session/:id/message) carries the
// turn's terminal records once the turn ends — the wire the adapter's
// synchronous Send awaits.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	agentoc "github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// boardV2Turn is one admitted turn in the stub's message store.
type boardV2Turn struct {
	anchor  string    // the inbox item id (the user record)
	n       int       // the store-wide sequence (unique record ids)
	readyAt time.Time // the turn ends (its terminal records appear) at this instant
	served  bool      // the terminal records were served at least once
}

// boardV2Pod is the shared opencode 2.x wire core of the board-comms
// stubs: the /api/info generation answer, the inbox admission, and the
// newest-first {data, cursor} message store the adapter's Send awaits
// (the assistant reply with a terminal finish, then the idle record).
type boardV2Pod struct {
	mu    sync.Mutex
	seq   int
	turns map[string][]*boardV2Turn // session id → turns, oldest first
}

func newBoardV2Pod() *boardV2Pod {
	return &boardV2Pod{turns: map[string][]*boardV2Turn{}}
}

// serveBoardV2Info answers the resolve seam's generation probe as 2.x.
func serveBoardV2Info(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"version":"2.4.5"}`))
}

// decodeBoardV2PromptText reads the 2.x flat prompt body {text,
// delivery}.
func decodeBoardV2PromptText(r *http.Request) string {
	var body struct {
		Text     string `json:"text"`
		Delivery string `json:"delivery"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	return body.Text
}

// admit records a turn whose terminal records appear after delay and
// writes the inbox item the prompt route answers.
func (p *boardV2Pod) admit(w http.ResponseWriter, sessionID string, delay time.Duration) {
	p.mu.Lock()
	p.seq++
	turn := &boardV2Turn{anchor: fmt.Sprintf("msg_user_%d", p.seq), n: p.seq, readyAt: time.Now().Add(delay)}
	p.turns[sessionID] = append(p.turns[sessionID], turn)
	p.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"data":{"id":%q,"sessionID":%q,"type":"user","delivery":"queue"}}`, turn.anchor, sessionID)
}

// serveMessages writes the session's store newest-first and reports
// how many turns ended for the FIRST time on this read (the "the turn
// completed" signal the slow-turn pins wait on).
func (p *boardV2Pod) serveMessages(w http.ResponseWriter, sessionID string) (completed int) {
	p.mu.Lock()
	turns := p.turns[sessionID]
	now := time.Now()
	records := make([]string, 0, 3*len(turns))
	for i := len(turns) - 1; i >= 0; i-- {
		t := turns[i]
		if !now.Before(t.readyAt) {
			records = append(records,
				fmt.Sprintf(`{"id":"msg_idle_%d","type":"idle","outcome":"succeeded","time":{"created":1786400000300}}`, t.n),
				fmt.Sprintf(`{"id":"msg_reply_%d","type":"assistant","time":{"created":1786400000200,"completed":1786400000250},"content":[{"type":"text","text":"reply"}],"finish":"stop"}`, t.n))
			if !t.served {
				t.served = true
				completed++
			}
		}
		records = append(records, fmt.Sprintf(`{"id":%q,"type":"user","text":"turn","time":{"created":1786400000100}}`, t.anchor))
	}
	p.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"data":[` + strings.Join(records, ",") + `],"cursor":{"next":null}}`))
	return completed
}

// boardV2SessionRoute splits /api/session/:id/<verb> into (id, verb);
// ok is false for any other path.
func boardV2SessionRoute(path string) (id, verb string, ok bool) {
	rest, found := strings.CutPrefix(path, "/api/session/")
	if !found {
		return "", "", false
	}
	id, verb, found = strings.Cut(rest, "/")
	if !found || id == "" {
		return "", "", false
	}
	return id, verb, true
}

// writeBoardV2NotFound renders the 2.x typed session-not-found answer.
func writeBoardV2NotFound(w http.ResponseWriter, sessionID string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotFound)
	_, _ = fmt.Fprintf(w, `{"_tag":"SessionNotFoundError","message":"session not found: %s"}`, sessionID)
}

// stubOpencode is the accept-any-session 2.x backend: every prompt is
// admitted (or every prompt 404s — the dead-session shape).
type stubOpencode struct {
	*httptest.Server
	mu  sync.Mutex
	pod *boardV2Pod

	promptRequests int           // POST /api/session/:id/prompt count
	texts          []string      // the prompt texts, in order
	promptStatus   int           // prompt response status (0 → admitted; 404 = dead session)
	responded      chan struct{} // one signal per turn that ended (its terminal records served)
	once           sync.Once     // responded channel construction
	turnDelay      time.Duration // how long an admitted turn runs before it ends (the slow-turn shape)
}

func newStubOpencode(t *testing.T) *stubOpencode {
	t.Helper()
	s := &stubOpencode{pod: newBoardV2Pod()}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/info" {
			serveBoardV2Info(w)
			return
		}
		id, verb, ok := boardV2SessionRoute(r.URL.Path)
		switch {
		case ok && r.Method == http.MethodPost && verb == "prompt":
			text := decodeBoardV2PromptText(r)
			s.mu.Lock()
			s.promptRequests++
			s.texts = append(s.texts, text)
			status := s.promptStatus
			delay := s.turnDelay
			s.mu.Unlock()
			if status == http.StatusNotFound {
				writeBoardV2NotFound(w, id)
				return
			}
			s.pod.admit(w, id, delay)
		case ok && r.Method == http.MethodGet && verb == "message":
			for n := s.pod.serveMessages(w, id); n > 0; n-- {
				s.signal()
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *stubOpencode) respondedSignal() <-chan struct{} {
	s.once.Do(func() { s.responded = make(chan struct{}, 64) })
	return s.responded
}

func (s *stubOpencode) signal() {
	s.respondedSignal() // ensure the channel exists
	s.responded <- struct{}{}
}

func (s *stubOpencode) counts() (prompts int, texts []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.promptRequests, append([]string(nil), s.texts...)
}

// newBoardCommsAdapter builds the PRODUCTION opencode.Adapter pointed at
// the stub (static pod-IP/password resolvers + WithAdapterPort — the
// pkg/agent/opencode adapter_test.go pattern, mirrored here because its
// helpers are package-private).
func newBoardCommsAdapter(t *testing.T, srv *httptest.Server) *agentoc.Adapter {
	t.Helper()
	hostPort := strings.TrimPrefix(srv.URL, "http://")
	parts := strings.SplitN(hostPort, ":", 2)
	port, err := strconv.Atoi(parts[1])
	require.NoError(t, err, "parse stub server port from %s", srv.URL)
	pw := agentoc.PasswordResolver(func(_ context.Context, _ string) (string, error) {
		return "test-password", nil
	})
	ip := &staticBoardPodIP{ip: parts[0]}
	return agentoc.NewAdapter(pw, ip, zap.NewNop(),
		agentoc.WithAdapterHTTPClient(srv.Client()),
		agentoc.WithAdapterPort(port),
	)
}

type staticBoardPodIP struct{ ip string }

func (p *staticBoardPodIP) GetWorkspacePodIP(_ context.Context, _, _ string) (string, error) {
	return p.ip, nil
}

// newBoardTestSender wraps the production adapter in the #1959c
// resolving sender with a FAIL-LOUD phrase lookup: these route pins
// address sessions by RAW ids only, so the registry must never be
// consulted (a raw passthrough that suddenly consulted would fail the
// pin loudly instead of silently passing).
func newBoardTestSender(adapter *agentoc.Adapter) *boardResolvingSender {
	return newBoardResolvingSender(adapter, func(_ context.Context, _, phrase string) (string, error) {
		return "", fmt.Errorf("unexpected phrase-registry lookup for %q in a raw-id route pin", phrase)
	})
}

// stubScope is the injected boardScopeResolver: fixed addressing keys,
// recording the task ref it resolved.
type stubScope struct {
	mu   sync.Mutex
	refs []string
	err  error
}

func (s *stubScope) resolve(_ context.Context, taskRef string) (string, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refs = append(s.refs, taskRef)
	if s.err != nil {
		return "", "", s.err
	}
	return "u-owner", "ws-target", nil
}

func (s *stubScope) recorded() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.refs...)
}

const (
	redispatchText = "BOARD BOUNCE RE-DISPATCH: your task tsk-wiring-pin failed review. Your FRESH claim token: tok-fresh"
	wireShortID    = "tsk-wiring-pin"
)

// TestBoardWorkerComms_Redispatcher_DeliversOverThePromptRoute is THE
// #1959 wiring pin: the production re-dispatch seam must deliver the
// turn to the ORIGINAL session over the live prompt route (POST
// /api/session/:id/prompt) and return success once the turn ends — an
// error here is the deterministic fresh-worker fallback observed live
// on 0.44.2.
func TestBoardWorkerComms_Redispatcher_DeliversOverThePromptRoute(t *testing.T) {
	stub := newStubOpencode(t)
	adapter := newBoardCommsAdapter(t, stub.Server)
	scope := &stubScope{}
	redispatch := newBoardRedispatcher(scope.resolve, newBoardTestSender(adapter))

	err := redispatch(context.Background(), "ses_original", redispatchText, wireShortID)
	require.NoError(t, err,
		"the re-dispatch must deliver over the live prompt route — an error here fires the fresh-worker fallback")

	prompts, texts := stub.counts()
	assert.Equal(t, 1, prompts, "POST /api/session/:id/prompt must be hit exactly once")
	require.Len(t, texts, 1)
	assert.Contains(t, texts[0], "BOARD BOUNCE RE-DISPATCH", "the prompt body must carry the re-dispatch turn text")
	assert.Contains(t, texts[0], "tok-fresh", "the fresh bounce claim token must ride the delivered text")
	assert.Equal(t, []string{wireShortID}, scope.recorded(), "the seam must resolve scope through the task ref")
}

// TestBoardWorkerComms_Redispatcher_DeadSession_FastFailKeepsFallback
// pins the fallback contract: an immediate 4xx on a dead/reaped
// session MUST surface as a synchronous seam error — pkg/board's
// fresh-worker fallback keys on it (the engine's decision tree is
// correct; only the transport was broken).
func TestBoardWorkerComms_Redispatcher_DeadSession_FastFailKeepsFallback(t *testing.T) {
	stub := newStubOpencode(t)
	stub.mu.Lock()
	stub.promptStatus = http.StatusNotFound // the session is gone; the prompt route answers 404
	stub.mu.Unlock()
	adapter := newBoardCommsAdapter(t, stub.Server)
	redispatch := newBoardRedispatcher((&stubScope{}).resolve, newBoardTestSender(adapter))

	start := time.Now()
	err := redispatch(context.Background(), "ses_reaped", redispatchText, wireShortID)
	elapsed := time.Since(start)
	require.Error(t, err, "a dead session's immediate 4xx must return error so pkg/board spawns a fresh worker")
	assert.Less(t, elapsed, boardV1FastFail, "the fast-fail verdict must arrive within the window, not after the turn budget")
	assert.ErrorIs(t, err, agentoc.ErrV2SessionNotFound,
		"the error must carry the harness's session-not-found verdict (the liveness answer's provenance)")
	assert.Contains(t, err.Error(), "ses_reaped", "the error must name the dead session")
}

// TestBoardWorkerComms_Redispatcher_SlowTurnIsInFlight_NotCallerBlocked
// pins the dispatch context discipline: a live session's re-dispatch
// turn routinely runs minutes — the seam must return nil (in-flight)
// once the fast-fail window expires, the caller (the reviewer's verdict
// request) must not block on Round 2, and the DETACHED delivery must
// survive the caller's ctx ending (the send_message WithoutCancel
// discipline — canceling the caller must not kill the re-dispatched
// turn mid-flight).
func TestBoardWorkerComms_Redispatcher_SlowTurnIsInFlight_NotCallerBlocked(t *testing.T) {
	restore := boardV1FastFail
	boardV1FastFail = 100 * time.Millisecond
	t.Cleanup(func() { boardV1FastFail = restore })

	stub := newStubOpencode(t)
	stub.mu.Lock()
	stub.turnDelay = 600 * time.Millisecond // the slow-turn shape: the turn runs past the window
	stub.mu.Unlock()
	adapter := newBoardCommsAdapter(t, stub.Server)
	redispatch := newBoardRedispatcher((&stubScope{}).resolve, newBoardTestSender(adapter))

	ctx, cancel := context.WithCancel(context.Background())
	start := time.Now()
	err := redispatch(ctx, "ses_original", redispatchText, wireShortID)
	elapsed := time.Since(start)
	require.NoError(t, err, "a window expiry is NOT a delivery failure — nil means in-flight, no fresh-worker fallback")
	assert.Less(t, elapsed, 500*time.Millisecond, "the caller must return at the fast-fail window, not wait out the turn")

	// The caller leaves; the detached delivery must still await the turn.
	cancel()
	select {
	case <-stub.respondedSignal():
	case <-time.After(5 * time.Second):
		t.Fatal("the detached delivery did not await the turn's end after the caller's ctx was canceled — the re-dispatched turn died with the request")
	}
	prompts, _ := stub.counts()
	assert.Equal(t, 1, prompts, "the detached delivery must land exactly one prompt")
}

// TestBoardWorkerComms_Messenger_HaltAndResume_RideDetached pins the
// same-disease fix: the pause/resume directives ride the same seam. The
// messenger is fire-and-forget — the pause request must not block on
// the worker's turn — and both directive texts must land on the live
// prompt route.
func TestBoardWorkerComms_Messenger_HaltAndResume_RideDetached(t *testing.T) {
	stub := newStubOpencode(t)
	adapter := newBoardCommsAdapter(t, stub.Server)
	scope := &stubScope{}
	messenger := newBoardMessenger(scope.resolve, newBoardTestSender(adapter))

	start := time.Now()
	require.NoError(t, messenger(context.Background(), "ses_worker",
		board.Directive{Kind: board.DirectiveHalt, TaskShortID: wireShortID, AuditID: "dir-halt-1"}))
	assert.Less(t, time.Since(start), 500*time.Millisecond,
		"a directive send is fire-and-forget — the pause request must not block on the worker's turn")

	// Wait for the detached delivery, then assert route + text.
	require.Eventually(t, func() bool {
		prompts, _ := stub.counts()
		return prompts >= 1
	}, 5*time.Second, 20*time.Millisecond, "the halt directive must be delivered")

	require.NoError(t, messenger(context.Background(), "ses_worker",
		board.Directive{Kind: board.DirectiveResume, TaskShortID: wireShortID, AuditID: "dir-resume-1"}))
	require.Eventually(t, func() bool {
		prompts, _ := stub.counts()
		return prompts >= 2
	}, 5*time.Second, 20*time.Millisecond, "the resume directive must be delivered")

	prompts, texts := stub.counts()
	assert.Equal(t, 2, prompts, "both directives must land on POST /api/session/:id/prompt")
	require.Len(t, texts, 2)
	assert.Contains(t, texts[0], "lsp:agent-message-v1", "#2046: the directive carries the sentinel")
	assert.Contains(t, texts[0], "BOARD PAUSE DIRECTIVE", "the halt text must carry the pause contract")
	assert.Contains(t, texts[0], wireShortID)
	assert.Contains(t, texts[1], "lsp:agent-message-v1", "#2046: the directive carries the sentinel")
	assert.Contains(t, texts[1], "BOARD RESUME DIRECTIVE", "the resume text must carry the resume contract")
	assert.Contains(t, texts[1], wireShortID)
}

// TestBoardWorkerComms_Messenger_Deposed_RideDetached pins the S5
// DEPOSED directive's transport: the same detached seam as
// halt/resume (the HALT/RESUME family — the transport precedent), with
// the deposed text carrying the stop contract (the token is revoked;
// the salvage pointer lives on the row for the inheritor).
func TestBoardWorkerComms_Messenger_Deposed_RideDetached(t *testing.T) {
	stub := newStubOpencode(t)
	adapter := newBoardCommsAdapter(t, stub.Server)
	scope := &stubScope{}
	messenger := newBoardMessenger(scope.resolve, newBoardTestSender(adapter))

	require.NoError(t, messenger(context.Background(), "ses_worker",
		board.Directive{Kind: board.DirectiveDeposed, TaskShortID: wireShortID, AuditID: "dir-deposed-1"}))
	require.Eventually(t, func() bool {
		prompts, _ := stub.counts()
		return prompts >= 1
	}, 5*time.Second, 20*time.Millisecond, "the deposed directive must be delivered")

	prompts, texts := stub.counts()
	assert.Equal(t, 1, prompts, "the deposed directive lands on POST /api/session/:id/prompt")
	require.Len(t, texts, 1)
	assert.Contains(t, texts[0], "BOARD DEPOSED DIRECTIVE", "the deposed text must carry the deposed contract")
	assert.Contains(t, texts[0], wireShortID)
	assert.Contains(t, texts[0], "salvage pointer", "the text names what was recorded for the inheritor")
	assert.Contains(t, texts[0], "409 claim_token", "the deposed worker is told its writes now refuse")
}

// TestBoardWorkerComms_ScopeErrorPropagatesToFallback: an unresolvable
// task scope is a synchronous seam error — pkg/board's fallback arm.
func TestBoardWorkerComms_ScopeErrorPropagatesToFallback(t *testing.T) {
	stub := newStubOpencode(t)
	adapter := newBoardCommsAdapter(t, stub.Server)
	scope := &stubScope{err: fmt.Errorf("no such task")}
	redispatch := newBoardRedispatcher(scope.resolve, newBoardTestSender(adapter))

	err := redispatch(context.Background(), "ses_original", redispatchText, wireShortID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "re-dispatch scope", "the error must be attributable to the scope leg")

	prompts, _ := stub.counts()
	assert.Equal(t, 0, prompts, "no delivery may fire when the scope fails")
}
