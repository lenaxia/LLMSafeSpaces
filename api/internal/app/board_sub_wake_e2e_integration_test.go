// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package app

// board_sub_wake_e2e_integration_test.go — design 0076's END-TO-END
// acceptance pin (tsk-florid-flatboat-squeals, the #2258 + #2257 + the
// feature in one flow): a PI session — the harness that could not even
// subscribe before the #2258 caller-identity seam — subscribes to a
// story; a WORKER moves the story's stage through the real board engine;
// the pi session's next turn carries EXACTLY ONE wake message, and a
// simulated redelivery of the same wake (the #2257 incident in
// miniature) no-ops at the agentd session-message admission.
//
// THE TWO-PROCESS SHAPE (why this is one test and one child): Go's
// internal-package rule splits this pin across a boundary nothing can
// bridge in one process — this side (the API/backend) owns the real
// matcher, the real boardsubwake outbox, the real wake worker, and
// composeBoardWake (api/internal/{app,services}), while the agentd half
// owns the real MCP surface with the #2258 X-LLS-Caller-Session seam,
// the real pi bridge whose session-message admission carries the #2257
// boundary dedup ledger, and the scripted pi fixture child
// (cmd/workspace-agentd package main — importable from nowhere). So the
// parent runs the backend for real and SPAWNS the agentd half as a real
// process (board_sub_wake_child_test.go, compiled with `go test -c`),
// joined over the two HTTP seams they share in production:
//
//	subscribe leg:  parent's MCP client POST → the child's REAL mcpHandler
//	                (Basic auth + the X-LLS-Caller-Session header) → the
//	                real dispatch → the parent's REAL PodAutomationHandler
//	                automation routes over the REAL engine + registry
//	                (Postgres) — the exact agentd→API wire.
//	wake leg:       the REAL move_stage (the worker route, claim-token
//	                guarded, session-attributed) → publishCommitted → the
//	                matcher WRAPPING the bus-first publisher chain (the
//	                REAL eventbus.RedisBus over miniredis — the
//	                board_bus_test.go harness posture, the charter's
//	                anchor #2) → the real outbox mint → the real wake
//	                worker's pass → the REAL boardV1Sender → the REAL pi
//	                adapter over pkg/agent/pi's URL-based transport (the
//	                production in-pod arm; its bridgeSessionClient is the
//	                very machinery the API-side PodTransport drives — the
//	                pod-IP/fixed-port RESOLUTION leg is the one seam the
//	                host forces us to stub: a shared host cannot bind the
//	                harness port 4096, while the PROTOCOL leg — the one
//	                #2257's dedup key threads — stays production code) →
//	                the child's bridge /v1/pi/sessions/{id}/rpc → the
//	                admission's dedupeKey ledger → the fake pi child →
//	                the persisted transcript (the charter's anchor #1).
//
// Everything on the path is production code; the only doubles are the
// ones the anchors name (the scripted pi child, miniredis, the k8s fake
// TokenReview — the established board_manager_e2e posture) plus
// Postgres itself (TEST_DATABASE_URL, testharness.New's skip contract).
//
// The five pinned legs (the subtests, in order):
//
//	(1) THE #2258 LEG — the pi session subscribes through the REAL MCP
//	    surface: the header-bearing connection resolves to a live
//	    session and the wire carries the RESOLVED id as the subscriber
//	    (the pre-seam surface refused with 'no caller identity'); the
//	    board section carries the armed edge.
//	(2) THE WAKE (2026-12-13's ONE semantics, end to end): a PROGRESS
//	    move (the in_review entry) mints nothing for anyone; the worker
//	    parks the story on a USER QUESTION (the pending_input flag-op —
//	    the exception class) and exactly ONE wake lands in the pi
//	    session's transcript with §6's shape — the sentinel line parses
//	    as the typed payload {mode "board-wake", entity, entityId (the
//	    short id), to, actor {kind, session}, eventId}, json.Unmarshal'd
//	    and field-asserted, never substring-matched; the prose line
//	    states the advisory contract naming the event id ("a repeat of
//	    this id is a redelivery — ignore it"); the provenance grammar's
//	    own parser (pkg/session/agentmessage) degrades it to plain text
//	    (the additive-v1 forward-compat posture).
//	(3) THE REDELIVERY (§7.1): the same wake body + the same stable
//	    event id as the send's dedup key, re-POSTed after the successful
//	    first delivery — the admission's bounded recent-key ledger
//	    no-ops it (a clean 200/handled envelope, the child NEVER
//	    reached: zero new prompt commands) and the transcript still
//	    carries exactly ONE wake. Plus the worker's own last-mile retry
//	    (the record reset to pending-pre-ack, the pass re-POSTs,
//	    at-least-once) landing the same no-op.
//	(4) THE PARITY LEG: the same subscribe from an opencode session —
//	    the origin-plugin identity path (lsp_injected_session riding the
//	    args, no header) — answers byte-identically (the same platform
//	    row, the same verbatim pass-through), and a distinct opencode
//	    session's edge arms the same way.
//	(5) THE TERMINAL LEG: the human answers via the manager-grade move
//	    (the flag-clear — progress, no wake), the story moves to
//	    in_review (progress, no wake), and the →done transition wakes
//	    every remaining edge, deletes them, and a replayed move event
//	    mints NOTHING (no edges AND the mint dedup).
//
// Runs against TEST_DATABASE_URL (skips when unreachable — the
// testharness contract) and needs the Go toolchain to compile the child
// (the CI integration tier provides both).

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
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	authv1 "k8s.io/api/authentication/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/lenaxia/llmsafespaces/api/internal/handlers"
	"github.com/lenaxia/llmsafespaces/api/internal/services/boardsubwake"
	"github.com/lenaxia/llmsafespaces/api/internal/testharness"
	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/board"
	"github.com/lenaxia/llmsafespaces/pkg/eventbus"
	"github.com/lenaxia/llmsafespaces/pkg/session"
	"github.com/lenaxia/llmsafespaces/pkg/session/agentmessage"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// The e2e's fixed identities: one workspace/owner pair, three sessions —
// the pi subscriber (the #2258 header leg), the opencode subscriber (the
// origin-plugin identity path), and the worker (the mover — the wake's
// actor attribution) — plus the registered phrases the subscriber
// rendering resolves. None of the session ids is short-id-shaped, so the
// delivery seam's ResolveSessionRef passes each through as the canonical
// raw id exactly as production stores it.
const (
	bswWorkspace  = "11111111-2222-3333-4444-555555555555" // the workspaces.id is a UUID; every seam carries its text form
	bswOwner      = "user-bswe2e"
	bswNamespace  = "default"
	bswSAToken    = "bswe2e-sa-token"
	bswPassword   = "bswe2e-bridge-pw"
	bswPiSub      = "bswe2episub1"
	bswOcSub      = "bswe2eocsub1"
	bswWorker     = "bswe2eworker1"
	bswPiPhrase   = "amber-falcon-glides"
	bswOcPhrase   = "cobalt-heron-drifts"
	bswWorkPhrase = "dusk-otter-lumbers"
)

// bswWorkspaceLookup is the automation handler's workspace lookup: the
// seeded workspace → owner binding (the identity tier's one consult).
type bswWorkspaceLookup struct{}

func (bswWorkspaceLookup) GetWorkspace(_ context.Context, workspaceID string) (*types.WorkspaceMetadata, error) {
	if workspaceID != bswWorkspace {
		return nil, fmt.Errorf("unknown workspace %s", workspaceID)
	}
	return &types.WorkspaceMetadata{ID: workspaceID, UserID: bswOwner}, nil
}

// --- the child process -------------------------------------------------------

// bswChildReady is the child's readiness contract (one JSON file the
// parent polls).
type bswChildReady struct {
	MCPURL    string `json:"mcpURL"`
	BridgeURL string `json:"bridgeURL"`
	Fixture   string `json:"fixture"`
}

// bswChild is the spawned agentd half: the compiled cmd/workspace-agentd
// test binary running TestBoardSubWakeE2EChild in server mode, with its
// log captured for failure diagnosis.
type bswChild struct {
	cmd     *exec.Cmd
	logFile *os.File
	logPath string
	dir     string
	ready   bswChildReady
}

// bswRepoRoot walks up from the test's CWD to the repository root (the
// go.mod directory) — the child compile and exec run from there.
func bswRepoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	require.NoError(t, err)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("cannot find the repository root (go.mod) walking up from " + dir)
		}
		dir = parent
	}
}

// bswSpawnChild compiles the agentd test binary (integration-tagged —
// the child test carries the same tag) and starts it in server mode,
// pointing its automation seam at the parent's automation server. The
// compile is a real `go test -c` (the CI tier's toolchain); the exec is
// a real process whose children (the fake pi sessions) are re-execs of
// the same binary — the full process tree production has: API server →
// agentd → per-session harness child.
func bswSpawnChild(t *testing.T, apiURL, tokenFile string) *bswChild {
	t.Helper()
	root := bswRepoRoot(t)
	dir := t.TempDir()
	childBin := filepath.Join(dir, "agentd-child.test")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	build := exec.CommandContext(ctx, "go", "test", "-c", "-tags=integration",
		"-o", childBin, "./cmd/workspace-agentd")
	build.Dir = root
	out, err := build.CombinedOutput()
	require.NoError(t, err, "compiling the agentd child test binary (go test -c): %s", string(out))

	logPath := filepath.Join(dir, "child.log")
	logFile, err := os.Create(logPath)
	require.NoError(t, err)
	cmd := exec.Command(childBin, "-test.run=^TestBoardSubWakeE2EChild$", "-test.timeout=13m", "-test.v")
	cmd.Dir = root
	cmd.Env = append(os.Environ(),
		"E2E_BOARD_WAKE=1",
		"E2E_BOARD_WAKE_DIR="+dir,
		"E2E_BOARD_WAKE_PASSWORD="+bswPassword,
		"E2E_BOARD_WAKE_WORKSPACE="+bswWorkspace,
		"E2E_BOARD_WAKE_API_URL="+apiURL,
		"E2E_BOARD_WAKE_TOKEN_FILE="+tokenFile,
		"E2E_BOARD_WAKE_SESSIONS="+strings.Join([]string{bswPiSub, bswOcSub}, ","),
	)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	require.NoError(t, cmd.Start(), "starting the agentd child")

	child := &bswChild{cmd: cmd, logFile: logFile, logPath: logPath, dir: dir}
	t.Cleanup(func() { child.stop(t) })

	// Readiness: the child writes ready.json once the bridge and the MCP
	// surface are serving. The compile is already done, so this is the
	// child's own boot (fast); the generous bound covers a cold runner.
	require.Eventually(t, func() bool {
		raw, err := os.ReadFile(filepath.Join(dir, "ready.json")) //nolint:gosec // test coordination file
		if err != nil {
			return false
		}
		return json.Unmarshal(raw, &child.ready) == nil && child.ready.MCPURL != ""
	}, 60*time.Second, 250*time.Millisecond,
		"the agentd child must become ready (child log: %s)", bswLogTail(t, child.logPath))
	return child
}

// stop signals the child's stop file, waits a bounded interval, and
// kills whatever remains — an orphaned child never outlives the test.
func (c *bswChild) stop(t *testing.T) {
	t.Helper()
	if c.cmd.Process == nil || c.cmd.ProcessState != nil {
		_ = c.logFile.Close()
		return
	}
	_ = os.WriteFile(filepath.Join(c.dir, "stop"), []byte("stop"), 0o644)
	done := make(chan struct{})
	go func() { _ = c.cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		_ = c.cmd.Process.Kill()
		<-done
	}
	_ = c.logFile.Close()
}

// bswLogTail reads the child's log tail for failure messages.
func bswLogTail(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path) //nolint:gosec // test log path
	if err != nil {
		return "(no child log)"
	}
	lines := strings.Split(string(raw), "\n")
	if len(lines) > 40 {
		lines = lines[len(lines)-40:]
	}
	return strings.Join(lines, "\n")
}

// --- the transcript oracles (the fake pi child's persisted truth) ------------

// bswUserTexts returns every USER message text the pi child persisted
// for one session — JSON-decoded, the piMeshPersistBody discipline (the
// sentinel rides INSIDE a JSON string value; a raw byte scan would hunt
// for escaped quotes). Every persist glob match is read: each prompt
// lands in its own timestamped file.
func bswUserTexts(t *testing.T, fixture, sid string) []string {
	t.Helper()
	matches, _ := filepath.Glob(filepath.Join(fixture, "persist", "*_"+sid+".jsonl"))
	require.NotEmpty(t, matches, "session %s must have a persisted file (child log: %s)",
		sid, "(see the child's ready fixture)")
	var texts []string
	for _, m := range matches {
		raw, err := os.ReadFile(m) //nolint:gosec // test fixture path
		require.NoError(t, err)
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			var rec struct {
				Message struct {
					Role    string `json:"role"`
					Content []struct {
						Type string `json:"type"`
						Text string `json:"text"`
					} `json:"content"`
				} `json:"message"`
			}
			if json.Unmarshal([]byte(line), &rec) == nil && rec.Message.Role == "user" {
				for _, p := range rec.Message.Content {
					if p.Type == "text" {
						texts = append(texts, p.Text)
					}
				}
			}
		}
	}
	return texts
}

// bswWakes filters the persisted user texts down to the board wakes.
func bswWakes(t *testing.T, fixture, sid string) []string {
	t.Helper()
	var wakes []string
	for _, text := range bswUserTexts(t, fixture, sid) {
		if strings.HasPrefix(text, "<!-- lsp:agent-message-v2 ") && strings.Contains(text, "BOARD WAKE:") {
			wakes = append(wakes, text)
		}
	}
	return wakes
}

// bswPromptCount counts the prompt commands the child's session child
// actually received — the child-reached oracle for the redelivery no-op
// (an admission no-op never reaches the child; a prompt is a turn).
func bswPromptCount(t *testing.T, fixture, sid string) int {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(fixture, "cmds", sid+".cmds")) //nolint:gosec // test fixture path
	if err != nil {
		return 0
	}
	n := 0
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.TrimSpace(line) == "prompt" || strings.HasPrefix(strings.TrimSpace(line), "prompt ") {
			n++
		}
	}
	return n
}

// --- the wire drivers ---------------------------------------------------------

// bswMCPResult is the MCP tools/call envelope the child answers.
type bswMCPResult struct {
	Result struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	} `json:"result"`
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// bswMCP drives one tools/call through the child's REAL MCP HTTP surface
// — the exact client shape a harness session is: a JSON-RPC POST with
// Basic auth and, for the pi leg, the connection-scoped
// X-LLS-Caller-Session header the platform mcp.json renders per child.
// An empty callerHeader is the OPENCODE leg: the origin plugin's
// lsp_injected_session must ride the ARGUMENTS instead (the caller
// passes it inside args).
func bswMCP(t *testing.T, mcpURL, tool string, args map[string]any, callerHeader string) bswMCPResult {
	t.Helper()
	params, err := json.Marshal(map[string]any{"name": tool, "arguments": args})
	require.NoError(t, err)
	body, err := json.Marshal(struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      int             `json:"id"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params"`
	}{"2.0", 43, "tools/call", params})
	require.NoError(t, err)
	req, err := http.NewRequest(http.MethodPost, mcpURL, bytes.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(agentd.AuthUsername+":"+bswPassword)))
	req.Header.Set("Content-Type", "application/json")
	if callerHeader != "" {
		req.Header.Set("X-LLS-Caller-Session", callerHeader)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close() //nolint:errcheck // read below
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var out bswMCPResult
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	require.NoError(t, json.Unmarshal(raw, &out), "mcp envelope: %s", string(raw))
	require.Nil(t, out.Error, "tools/call %s must not answer a JSON-RPC error: %s", tool, string(raw))
	require.False(t, out.Result.IsError, "tools/call %s must not error: %s", tool, string(raw))
	return out
}

// bswMCPText returns the call's single text block.
func bswMCPText(t *testing.T, res bswMCPResult) string {
	t.Helper()
	require.NotEmpty(t, res.Result.Content, "the tool must answer a content block")
	require.Equal(t, "text", res.Result.Content[0].Type)
	return res.Result.Content[0].Text
}

// bswAPIPost issues one automation-route POST as the pod (the SA bearer
// token, the workspace in-query — the seam's identity legs).
func bswAPIPost(t *testing.T, apiURL, path string, body any) (int, []byte) {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	req, err := http.NewRequest(http.MethodPost,
		apiURL+path+"?workspaceID="+bswWorkspace, bytes.NewReader(raw))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+bswSAToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close() //nolint:errcheck // read below
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, out
}

// --- the parent harness -------------------------------------------------------

// bswE2E is the whole backend side plus the spawned agentd child.
type bswE2E struct {
	h        *testharness.Harness
	pool     *pgxpool.Pool
	svc      *board.Service
	registry *board.SubscriptionStore
	outbox   *boardsubwake.Service
	matcher  *boardSubscriptionMatcher
	worker   *boardWakeWorker
	sender   *boardResolvingSender
	v1leg    *v1Spy
	api      *httptest.Server
	child    *bswChild

	task      board.Task
	claim     *board.Claim
	wakeText  string // the first delivered wake body (the redelivery leg re-POSTs it)
	wakeEvent string // its stable event id (the dedup key)
}

// newBswE2E wires the entire backend exactly as app.go does, in
// miniature: the shared subscription registry, the bus-armed publisher
// chain (miniredis + the REAL eventbus — the board_bus_test.go harness
// posture), the matcher WRAPPING the installed chain, the wake worker
// with the REAL pi adapter over the REAL PodTransport (the pod resolver
// pinned to loopback — the child IS the pod), and the REAL automation
// routes over the REAL engine — then creates the story through the real
// manager routes, claims it for the worker, and spawns the agentd child.
func newBswE2E(t *testing.T) *bswE2E {
	t.Helper()
	h := testharness.New(t)
	require.NoError(t, h.Reset(), "the e2e must start from a hermetic store")
	pool := h.Pool()

	// The platform rows production has by the time a session can
	// subscribe: the owner, the workspace the pod SA binds to, and the
	// session_index rows the subscriber consult resolves (the raw ids +
	// their registered phrases).
	seed := []string{
		`INSERT INTO users (id, username, email, password_hash, active, role)
		 VALUES ('` + bswOwner + `', 'bswe2e', 'bswe2e@example.com', 'hash', true, 'user')
		 ON CONFLICT (id) DO NOTHING`,
		`INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		 VALUES ('` + bswWorkspace + `', '` + bswOwner + `', 'bswe2e', '` + bswNamespace + `', now(), now())
		 ON CONFLICT (id) DO NOTHING`,
		`INSERT INTO session_index (workspace_id, session_id, short_id, message_count, updated_at) VALUES
		 ('` + bswWorkspace + `', '` + bswPiSub + `', '` + bswPiPhrase + `', 1, now()),
		 ('` + bswWorkspace + `', '` + bswOcSub + `', '` + bswOcPhrase + `', 1, now()),
		 ('` + bswWorkspace + `', '` + bswWorker + `', '` + bswWorkPhrase + `', 1, now())`,
	}
	for _, q := range seed {
		_, err := pool.Exec(context.Background(), q)
		require.NoError(t, err, "seeding: %s", q)
	}

	// The engine (no background loops: NewService starts none — the
	// reconciler owns those, so the e2e stays deterministic) and the ONE
	// shared registry (the matcher's consult AND the surfaces' store —
	// app.go's hoisted instance).
	cfg := board.EngineConfig{
		AttemptsCap:     3,
		LeaseDuration:   15 * time.Minute,
		ThrottleBackoff: time.Hour,
		DRRQuantum:      1,
		SweepInterval:   time.Hour,
	}
	svc := board.NewService(pool, cfg)
	registry := board.NewSubscriptionStore(pool)

	// The publisher chain, bus-first (the armed posture — the unarmed
	// twin is the backend story's matcherHarness): the REAL eventbus over
	// the harness miniredis, the pool-backed scope cache, the v1 leg a
	// spy (the retired-on-success oracle board_bus_test.go pins).
	busClient := newBoardBusClient(h.Miniredis().Addr(), "", "bswe2e-bus")
	require.NotNil(t, busClient, "the miniredis bus client must arm")
	v1leg := &v1Spy{}
	busPub := newBoardBusPublisher(busClient, newBoardScopeCache(pool), v1leg.publisher)
	boardPub := boardBusPublisherOrV1(busPub, v1leg.publisher)

	// The matcher WRAPS the installed chain (app.go:1954-2019 verbatim
	// posture): every committed row the bus plane sees, the matcher sees
	// too; the outbox and the flip latches ride the same Redis.
	outbox := boardsubwake.New(h.Redis())
	require.NotNil(t, outbox)
	matcherDB := newBoardSubMatcherDB(registry, pool)
	latches := newBoardFlipLatches(h.Redis())
	registry.SetSubscribeObserver(boardSubscriptionLatchInit(matcherDB, latches, slogNop()))
	matcher := newBoardSubscriptionMatcher(context.Background(), boardSubscriptionMatcherDeps{
		Next:    boardPub,
		DB:      matcherDB,
		Outbox:  outbox,
		Latches: latches,
		Logger:  slogNop(),
	})
	require.NotNil(t, matcher)
	boardPub = matcher.Publisher()
	svc.SetEventPublisher(boardPub)

	// The automation routes: the REAL PodAutomationHandler over the real
	// engine + registry, the pod SA identity answered by the k8s fake's
	// TokenReview (the board_manager_e2e posture — the identity tier's
	// contract mirror; everything BELOW the identity is production).
	cs := k8sfake.NewSimpleClientset()
	cs.PrependReactor("create", "tokenreviews", func(action k8stesting.Action) (bool, runtime.Object, error) {
		tr := action.(k8stesting.CreateAction).GetObject().(*authv1.TokenReview)
		tr.Status = authv1.TokenReviewStatus{
			Authenticated: true,
			User:          authv1.UserInfo{Username: "system:serviceaccount:" + bswNamespace + ":workspace-" + bswWorkspace},
		}
		return true, tr, nil
	})
	podH := handlers.NewPodAutomationHandlerFromClientset(cs, bswWorkspaceLookup{}, nil, nil, bswNamespace)
	podH.SetBoardService(svc)
	podH.SetBoardSubscriptions(registry, pool)
	gin.SetMode(gin.TestMode)
	router := gin.New()
	b := router.Group("/internal/v1/automation/board")
	// The subset of registerInternalAutomationRoutes this flow speaks:
	// the manager creates + activation (the board's birth), the worker's
	// move-stage (the acceptance pin's mover), and design 0076 §9's
	// subscription twins (the agentd's subscribe wire).
	b.POST("/projects", podH.BoardCreateProject)
	b.POST("/projects/:id/epics", podH.BoardCreateEpic)
	b.POST("/epics/:id/activate", podH.BoardEpicActivate)
	b.POST("/epics/:id/tasks", podH.BoardCreateTask)
	b.POST("/tasks/move-stage", podH.BoardMoveStage)
	b.POST("/tasks/:id/move-stage", podH.BoardManagerMoveStage) // the manager-grade move (#1832 WS2): the pending_input exits' only serviceable surface
	b.POST("/subscriptions", podH.BoardSubscribe)
	b.GET("/subscriptions", podH.BoardListSubscriptions)
	b.DELETE("/subscriptions", podH.BoardUnsubscribeByEntity)
	api := httptest.NewServer(router)
	t.Cleanup(api.Close)

	// The SA token file the agentd's automation seam reads (the pod's
	// projected token — the child presents it on every wire call).
	tokenFile := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(tokenFile, []byte(bswSAToken), 0o600))

	// The agentd child: the real MCP surface + the real pi bridge + the
	// fake pi children, pointed at THIS process as its platform API.
	child := bswSpawnChild(t, api.URL, tokenFile)

	// The wake worker: the ask_notify_worker shape, its delivery seam the
	// REAL resolving sender over the REAL pi adapter. The transport is
	// pkg/agent/pi's URL-based loopback arm — the production IN-POD
	// construction whose bridgeSessionClient is the very machinery the
	// API-side PodTransport drives; the pod-IP/fixed-port RESOLUTION leg
	// is the one seam this host forces us to stub (its own agentd holds
	// the wildcard harness port, and a shared runner cannot bind a fixed
	// port), while the PROTOCOL leg — the one #2257's dedup key threads
	// through the bridge admission — stays production code.
	piAdapter := pi.NewAdapter(
		pi.NewLoopbackTransport(child.ready.BridgeURL, bswPassword),
		zap.NewNop())
	sender := newBoardResolvingSender(piAdapter, boardPhraseLookupFor(pool))
	worker := newBoardWakeWorker(boardWakeWorkerDeps{
		Store:  outbox,
		DB:     newBoardWakeDB(pool, svc),
		Sender: sender,
		Logger: slogNop(),
	})
	require.NotNil(t, worker)

	e := &bswE2E{
		h: h, pool: pool, svc: svc, registry: registry, outbox: outbox,
		matcher: matcher, worker: worker, sender: sender, v1leg: v1leg,
		api: api, child: child,
	}

	e.createBoard(t)
	return e
}

// slogNop returns the shared nop logger for the matcher/worker seams
// (their Warn/Info surface; recordingLogger is the backend story's —
// the e2e keeps the production quiet posture and asserts on effects).
func slogNop() boardSubLogger { return noopBoardSubLogger{} }

// createBoard births the story through the REAL manager routes (the
// same wire the agentd's board tools speak): project → epic → story →
// activation, then the engine's claim (the reconciler's own entry —
// claim-then-spawn's claim half; the spawn is the parent's worker) so
// the worker holds the claim token its move must present.
func (e *bswE2E) createBoard(t *testing.T) {
	t.Helper()

	code, body := bswAPIPost(t, e.api.URL, "/internal/v1/automation/board/projects",
		map[string]any{"name": "bswe2e board", "workerSlots": 4, "sessionId": bswWorker})
	require.Equal(t, http.StatusCreated, code, "project create: %s", string(body))
	var prj board.Project
	require.NoError(t, json.Unmarshal(body, &prj))

	code, body = bswAPIPost(t, e.api.URL, "/internal/v1/automation/board/projects/"+prj.ID+"/epics",
		map[string]any{"title": "bswe2e epic", "sessionId": bswWorker})
	require.Equal(t, http.StatusCreated, code, "epic create: %s", string(body))
	var epic board.Epic
	require.NoError(t, json.Unmarshal(body, &epic))

	code, body = bswAPIPost(t, e.api.URL, "/internal/v1/automation/board/epics/"+epic.ID+"/activate",
		map[string]any{"sessionId": bswWorker})
	require.Equal(t, http.StatusOK, code, "epic activate: %s", string(body))

	code, body = bswAPIPost(t, e.api.URL, "/internal/v1/automation/board/epics/"+epic.ID+"/tasks",
		map[string]any{"title": "the watched story", "description": "design 0076 e2e",
			"acceptanceCriteria": []map[string]any{{"text": "the e2e lands", "met": true}},
			"sessionId":          bswWorker})
	require.Equal(t, http.StatusCreated, code, "task create: %s", string(body))
	require.NoError(t, json.Unmarshal(body, &e.task))
	require.NotEmpty(t, e.task.ShortID, "the story must carry its short id (the wake's agent-facing address)")

	claim, err := e.svc.ClaimNext(context.Background(), bswWorker, bswWorkspace)
	require.NoError(t, err, "the worker must claim the story (the engine's claim path)")
	require.Equal(t, e.task.ID, claim.TaskID, "the claim must be the created story")
	require.NotEmpty(t, claim.ClaimToken, "the claim must mint the token the move presents")
	e.claim = claim
}

// moveStage drives the worker's move-stage route — the acceptance pin's
// mover: the claim token, the target stage, and the worker's session
// attribution (the wake's actor {kind, session} rides this stamp).
func (e *bswE2E) moveStage(t *testing.T, toStage, evidenceURL string) board.Task {
	t.Helper()
	code, body := bswAPIPost(t, e.api.URL, "/internal/v1/automation/board/tasks/move-stage",
		map[string]any{
			"taskId":      e.task.ID,
			"claimToken":  e.claim.ClaimToken,
			"toStage":     toStage,
			"evidenceUrl": evidenceURL,
			"sessionId":   bswWorker,
		})
	require.Equal(t, http.StatusOK, code, "move-stage → %s: %s", toStage, string(body))
	var task board.Task
	require.NoError(t, json.Unmarshal(body, &task))
	return task
}

// managerMoveStage drives the MANAGER-grade move route (§ tasks/:id/move-stage,
// BoardManagerMoveStage — #1832 WS2). 000050: a pending_input EXIT is a
// human or manager decision — the worker surface is denied by the very
// guard this flow exercises — and the flag-clear's re-claim branch
// mints the fresh worker token the forward moves need.
func (e *bswE2E) managerMoveStage(t *testing.T, toStage string) board.Task {
	t.Helper()
	code, body := bswAPIPost(t, e.api.URL,
		"/internal/v1/automation/board/tasks/"+e.task.ID+"/move-stage",
		map[string]any{
			"toStage": toStage,
		})
	require.Equal(t, http.StatusOK, code, "manager move-stage → %s: %s", toStage, string(body))
	var task board.Task
	require.NoError(t, json.Unmarshal(body, &task))
	return task
}

// lastTaskEvent reads the story's newest row of one action — the
// stable event id (the row's own id: the dedup key end to end) and the
// exact committed actor/payload the wake renders.
func (e *bswE2E) lastTaskEvent(t *testing.T, action string) board.Event {
	t.Helper()
	var evt board.Event
	err := e.pool.QueryRow(context.Background(), `
		SELECT id, project_id, item_kind, item_id, action, actor, payload, created_at
		FROM board_events WHERE item_id=$1 AND action=$2
		ORDER BY created_at DESC LIMIT 1`, e.task.ID, action).
		Scan(&evt.ID, &evt.ProjectID, &evt.ItemKind, &evt.ItemID, &evt.Action, &evt.Actor, &evt.Payload, &evt.CreatedAt)
	require.NoError(t, err, "the %s row must exist", action)
	return evt
}

// lastMoveEvent reads the story's newest move_stage row — the stable
// event id (the row's own id: the dedup key end to end) and the exact
// committed actor/payload the wake renders.
func (e *bswE2E) lastMoveEvent(t *testing.T) board.Event {
	t.Helper()
	return e.lastTaskEvent(t, "move_stage")
}

// records lists the outbox's every record (all statuses).
func (e *bswE2E) records(t *testing.T) []boardsubwake.Record {
	t.Helper()
	recs, err := e.outbox.List(context.Background(), bswWorkspace)
	require.NoError(t, err)
	return recs
}

// deliverPass runs the worker's ONE delivery pass and waits for its
// spawned deliveries to settle (the pass is async by design — the
// detached delivery outlives it).
func (e *bswE2E) deliverPass(t *testing.T) {
	t.Helper()
	e.worker.pass(context.Background())
}

// findRecord returns the record for one subscriber + event id.
func (e *bswE2E) findRecord(t *testing.T, subscriber, eventID string) (boardsubwake.Record, bool) {
	t.Helper()
	for _, rec := range e.records(t) {
		if rec.Subscriber == subscriber && rec.EventID == eventID {
			return rec, true
		}
	}
	return boardsubwake.Record{}, false
}

// bswParseSentinel extracts the typed payload from one wake's sentinel
// line — the charter's parse bar: json.Unmarshal on the line's JSON,
// never substring matching.
func bswParseSentinel(t *testing.T, wake string) map[string]any {
	t.Helper()
	line := strings.SplitN(wake, "\n", 2)[0]
	require.True(t, strings.HasPrefix(line, "<!-- lsp:agent-message-v2 "),
		"the wake must open with the v2 envelope line: %q", line)
	require.True(t, strings.HasSuffix(line, " -->"), "the sentinel line must close: %q", line)
	raw := strings.TrimSuffix(strings.TrimPrefix(line, "<!-- lsp:agent-message-v2 "), " -->")
	var payload map[string]any
	require.NoError(t, json.Unmarshal([]byte(raw), &payload), "the sentinel payload must parse: %q", raw)
	return payload
}

// TestBoardSubWakeE2E is the acceptance pin: #2258 (the pi session CAN
// subscribe), the feature (the wake lands), and #2257's idempotency
// (exactly ONE wake under redelivery) — in one flow, over the real
// seams, in both harness identities.
func TestBoardSubWakeE2E(t *testing.T) {
	e := newBswE2E(t)
	fixture := e.child.ready.Fixture

	// (1) THE #2258 LEG — the pi session subscribes through the REAL MCP
	// surface on the connection-scoped header the pre-seam surface could
	// not resolve ('no caller identity').
	t.Run("pi session subscribes through the real MCP surface", func(t *testing.T) {
		res := bswMCP(t, e.child.ready.MCPURL, "subscribe_board",
			map[string]any{"entity": "story", "entityId": e.task.ShortID}, bswPiSub)
		var subOut map[string]any
		require.NoError(t, json.Unmarshal([]byte(bswMCPText(t, res)), &subOut))
		assert.Equal(t, "subscribed", subOut["status"])
		assert.Equal(t, "task", subOut["entity_kind"], "the story spelling maps onto the wire enum")
		assert.Equal(t, e.task.ShortID, subOut["short_id"])
		assert.Equal(t, bswPiPhrase, subOut["subscriber"],
			"the wire resolves the subscriber and renders its phrase")
		assert.Equal(t, bswPiSub, subOut["attributed_session"],
			"the RESOLVED pi session id is the wire's sessionId (stamped by the platform, never self-declared)")

		// The registry: the edge armed under the canonical raw id (the
		// store production keeps — phrases never stored).
		rows, err := e.registry.SubscriptionsOfScoped(context.Background(), bswPiSub,
			board.SubscriptionScope{WorkspaceID: bswWorkspace})
		require.NoError(t, err)
		require.Len(t, rows, 1, "exactly one edge armed")
		assert.Equal(t, e.task.ID, rows[0].EntityID)
		assert.Equal(t, board.SubEntityTask, rows[0].EntityKind)

		// The merged listing (the extended list_subscriptions, on the same
		// header-derived identity): the board section answers.
		lres := bswMCP(t, e.child.ready.MCPURL, "list_subscriptions", map[string]any{}, bswPiSub)
		var listOut struct {
			Board []struct {
				Entity   string   `json:"entity"`
				EntityID string   `json:"entity_id"`
				Events   []string `json:"events"`
			} `json:"board"`
		}
		require.NoError(t, json.Unmarshal([]byte(bswMCPText(t, lres)), &listOut))
		require.Len(t, listOut.Board, 1, "the board section carries the armed edge")
		assert.Equal(t, "task", listOut.Board[0].Entity)
		assert.Equal(t, e.task.ShortID, listOut.Board[0].EntityID)
	})

	// (2) THE WAKE — the worker parks the story on a USER QUESTION (the
	// pending_input flag-op); exactly one wake lands with §6's shape.
	// The ONE semantics pinned end to end on the way there: a progress
	// move (in_review entry) wakes NOBODY — the exception (the
	// question) wakes the story's subscriber.
	t.Run("worker parks on a question and exactly one wake lands", func(t *testing.T) {
		// PROGRESS NEVER WAKES: the in_review entry mints no record for
		// anyone (stage_changed is excluded by design; the auto-reviewer
		// owns in_review and the worker handoff arrives as a message).
		move := e.moveStage(t, "in_review", "")
		assert.Equal(t, "in_review", move.Stage)

		moveEvt := e.lastMoveEvent(t)
		require.Never(t, func() bool { return len(e.records(t)) > 0 },
			2*time.Second, 100*time.Millisecond,
			"a progress stage move must mint NO wake (the 2026-12-13 exclusion, end to end)")

		// The bus leg (the armed posture): the stage event landed on the
		// workspace stream — the wrapped leg never starved behind the
		// matcher, and the v1 point-to-point leg stayed retired.
		entries := streamEntries(t, e.h.Miniredis().Addr(), bswWorkspace)
		found := false
		for _, ent := range entries {
			if ent["topic"] == "task."+e.task.ID+".stage_changed" && ent[eventbus.FieldBoardEventID] == moveEvt.ID {
				found = true
			}
		}
		assert.True(t, found, "the stage change must publish task.%s.stage_changed on the bus stream", e.task.ID)
		assert.Equal(t, 0, e.v1leg.count(), "the v1 leg stays retired while the bus answers")

		// THE QUESTION: the worker parks the story on a user-wait (the
		// move_stage alias → pending_input; every flag-set stamps
		// wait_on='user') — the exception class.
		task := e.moveStage(t, "pending_input", "")
		assert.Equal(t, "in_review", task.Stage, "pending_input is a flag, not a stage — the row keeps its stage")
		evt := e.lastTaskEvent(t, "pending_input_flag")

		// The matcher minted exactly one record (async drainer) — the
		// story's own subscriber (the question exception also propagates
		// to containing-entity subscribers; none are armed here).
		require.Eventually(t, func() bool {
			recs := e.records(t)
			return len(recs) == 1 && recs[0].Subscriber == bswPiSub
		}, 10*time.Second, 100*time.Millisecond, "the question mints exactly one wake record")
		rec, ok := e.findRecord(t, bswPiSub, evt.ID)
		require.True(t, ok, "the record's event id is the committed flag row's id")
		assert.Equal(t, "question", rec.Event)
		assert.Equal(t, "", rec.From)
		assert.Equal(t, "question", rec.To)
		assert.Equal(t, board.SubEntityTask, rec.EntityKind)
		assert.Equal(t, e.task.ShortID, rec.EntityShortID)
		assert.Equal(t, "user", rec.ActorKind)
		assert.Equal(t, bswWorker, rec.ActorSession, "the worker's session attribution rides the record")
		assert.Equal(t, bswOwner, rec.OwnerUserID)

		// THE DELIVERY: the worker's pass drives the real sender chain
		// into the child's bridge and the pi session's transcript.
		e.deliverPass(t)
		require.Eventually(t, func() bool { return len(bswWakes(t, fixture, bswPiSub)) == 1 },
			45*time.Second, 250*time.Millisecond,
			"exactly one wake must land in the pi session's transcript (child log: %s)",
			bswLogTail(t, e.child.logPath))
		wake := bswWakes(t, fixture, bswPiSub)[0]

		// THE SHAPE (§6): the sentinel PARSES with the charter's fields —
		// typed, never substring-matched.
		payload := bswParseSentinel(t, wake)
		assert.Equal(t, "board-wake", payload["mode"])
		assert.Equal(t, "task", payload["entity"])
		assert.Equal(t, e.task.ShortID, payload["entityId"])
		assert.Equal(t, "question", payload["to"])
		assert.Equal(t, map[string]any{"kind": "user", "session": bswWorker}, payload["actor"])
		assert.Equal(t, evt.ID, payload["eventId"])
		// tsk-outland-yoke-covers: the v2 envelope's known keys (origin,
		// component, queuedAt) and the wake-set event name ride with them.
		assert.Equal(t, "board_wake", payload["origin"])
		assert.Equal(t, "api.board_wake_worker", payload["component"])
		assert.NotEmpty(t, payload["queuedAt"])
		assert.Len(t, payload, 10, "exactly the envelope's and the charter's fields ride the sentinel (a question wake carries no from)")

		// The prose line: the advisory contract stated plainly, naming the
		// event id (the consumer-side dedup belt).
		assert.Contains(t, wake, "BOARD WAKE: task "+e.task.ShortID+" question (by "+bswWorker+").")
		assert.Contains(t, wake, "No reply required unless you want to act on it. Event id: "+evt.ID+
			" (a repeat of this id is a redelivery — ignore it).")

		// The provenance grammar degrades this to plain text (additive v1:
		// an unknown-mode payload with no fromSession is prose, never a
		// broken origin) — the forward-compat posture the design names.
		_, foundOrigin, rest := agentmessage.Parse(wake)
		assert.False(t, foundOrigin, "the board-wake sentinel is not a provenance origin")
		assert.Equal(t, wake, rest, "the grammar-ignorant parser must leave the text intact")
		envl, foundEnv, _ := agentmessage.ParseEnvelope(wake)
		require.True(t, foundEnv, "the v2 envelope parses")
		assert.Equal(t, agentmessage.OriginBoardWake, envl.Origin)
		assert.Equal(t, evt.ID, envl.EventID)

		// The turn count: ONE prompt reached the child (the wake IS the
		// next turn) and the record terminalized delivered.
		assert.Equal(t, 1, bswPromptCount(t, fixture, bswPiSub),
			"the wake must be exactly one turn on the pi session")
		require.Eventually(t, func() bool {
			rec, ok := e.findRecord(t, bswPiSub, evt.ID)
			return ok && rec.Status == boardsubwake.StatusDelivered
		}, 10*time.Second, 100*time.Millisecond, "the record must terminalize delivered")

		// The record terminalized delivered; stash the delivered body +
		// its event id for the redelivery leg (the same wake, the same
		// dedup key, re-POSTed after the successful first delivery).
		require.NotEmpty(t, wake)
		e.wakeText = wake
		e.wakeEvent = evt.ID
	})

	// (3) THE REDELIVERY (§7.1's seam — the #2257 incident in miniature):
	// the same wake body, the same stable event id as the dedup key,
	// re-POSTed after the successful first delivery. The admission's
	// bounded recent-key ledger must no-op it: a clean success, the child
	// NEVER reached, the transcript still exactly ONE wake.
	t.Run("redelivered wake no-ops at the admission", func(t *testing.T) {
		wake := e.wakeText
		eventID := e.wakeEvent
		require.NotEmpty(t, wake, "the first delivery must have landed (the prior subtest)")

		// (a) The raw re-POST through the SAME real sender chain the
		// worker used — the retry's landing, exactly as a worker that
		// lost the ack would re-POST it.
		msg, err := e.sender.Send(context.Background(), bswOwner, bswWorkspace, bswPiSub, wake,
			session.SendOpts{DedupKey: eventID})
		require.NoError(t, err, "the re-POST must answer a clean 200 (the synthetic handled envelope)")
		require.NotNil(t, msg)
		assert.Equal(t, 1, bswPromptCount(t, fixture, bswPiSub),
			"the re-admitted key must NEVER reach the child (no second turn)")
		assert.Len(t, bswWakes(t, fixture, bswPiSub), 1,
			"the transcript still carries exactly ONE wake (the boundary key, #2257)")

		// (b) The worker's own last-mile retry: the record returns to its
		// pre-ack pending shape (the crash-between-POST-and-ack window),
		// the next pass re-POSTs (at-least-once), the admission no-ops,
		// the record re-acks — and nothing new lands.
		raw, err := e.h.Redis().HGet(context.Background(), "boardsubwake:"+bswWorkspace,
			bswPiSub+":"+eventID).Result()
		require.NoError(t, err, "the outbox hash carries the record")
		var rec boardsubwake.Record
		require.NoError(t, json.Unmarshal([]byte(raw), &rec))
		rec.Status = boardsubwake.StatusPending
		rec.Channel = &boardsubwake.ChannelState{}
		b, err := json.Marshal(rec)
		require.NoError(t, err)
		require.NoError(t, e.h.Redis().HSet(context.Background(), "boardsubwake:"+bswWorkspace,
			bswPiSub+":"+eventID, string(b)).Err())

		e.deliverPass(t)
		require.Eventually(t, func() bool {
			rec, ok := e.findRecord(t, bswPiSub, eventID)
			return ok && rec.Status == boardsubwake.StatusDelivered
		}, 15*time.Second, 100*time.Millisecond, "the re-POST re-acks the record")
		assert.Equal(t, 1, bswPromptCount(t, fixture, bswPiSub),
			"the worker's retry re-POSTed (at-least-once) and the admission no-oped it — still ONE turn")
		assert.Len(t, bswWakes(t, fixture, bswPiSub), 1, "still exactly ONE wake in the transcript")
	})

	// (4) THE PARITY LEG — the same flow from an opencode session: the
	// origin-plugin identity path (lsp_injected_session riding the
	// arguments, no header) answers byte-identically, and a distinct
	// opencode session's edge arms the same way.
	t.Run("opencode session parity", func(t *testing.T) {
		// The byte-identical subscribe: the SAME session (the pi
		// subscriber) through the OTHER identity path — the plugin's
		// stamp where the header was. The upsert returns the same row,
		// the platform's response passes through verbatim on both legs,
		// so the tool answers byte-for-byte the same text.
		piRes := bswMCP(t, e.child.ready.MCPURL, "subscribe_board",
			map[string]any{"entity": "story", "entityId": e.task.ShortID}, bswPiSub)
		ocRes := bswMCP(t, e.child.ready.MCPURL, "subscribe_board",
			map[string]any{"entity": "story", "entityId": e.task.ShortID, "lsp_injected_session": bswPiSub}, "")
		assert.Equal(t, bswMCPText(t, piRes), bswMCPText(t, ocRes),
			"the opencode leg's subscribe response must be byte-identical (the same platform row, the same verbatim pass-through)")

		// The same row, not a sibling: still ONE edge for the session.
		rows, err := e.registry.SubscriptionsOfScoped(context.Background(), bswPiSub,
			board.SubscriptionScope{WorkspaceID: bswWorkspace})
		require.NoError(t, err)
		require.Len(t, rows, 1, "the re-subscribe through the other identity path upserts, never duplicates")

		// The DISTINCT opencode session (its own identity, its own
		// phrase): subscribes identically — the wire resolves it the
		// same way.
		res := bswMCP(t, e.child.ready.MCPURL, "subscribe_board",
			map[string]any{"entity": "story", "entityId": e.task.ShortID, "lsp_injected_session": bswOcSub}, "")
		var subOut map[string]any
		require.NoError(t, json.Unmarshal([]byte(bswMCPText(t, res)), &subOut))
		assert.Equal(t, "subscribed", subOut["status"])
		assert.Equal(t, bswOcPhrase, subOut["subscriber"])
		assert.Equal(t, bswOcSub, subOut["attributed_session"])
	})

	// (5) THE TERMINAL LEG — the human answers the question (the
	// flag-clear: progress, no wake), the story moves on (in_review:
	// progress, no wake), and the →done transition wakes every
	// remaining edge, deletes them, and a replayed move mints nothing.
	t.Run("done wakes and removes the edge", func(t *testing.T) {
		// THE ANSWER: the flag-clear (pending_input exit) wakes NOBODY —
		// the answer is progress, exactly as the question was the
		// exception. The exit rides the MANAGER surface (000050: a
		// pending_input exit is a human/manager decision — the worker
		// surface is denied by the very guard this flow exercises). The
		// exit's branches key on the ROW's identity: present → the
		// re-claim mint; none → the honest backlog degrade (the dead
		// worker is never re-nudged). THIS harness spawns no worker (the
		// claim mint stamps the assignee at spawn; no spawner is wired),
		// so the identity-less exit takes the BACKLOG branch and the
		// worker re-claims fresh — the platform's own 000050 contract.
		recordsBefore := len(e.records(t))
		answer := e.managerMoveStage(t, "in_progress")
		assert.Equal(t, board.StageBacklog, answer.Stage,
			"the identity-less manager exit takes the backlog branch (the re-claim mint is the assignee-stamped shape)")
		require.Never(t, func() bool { return len(e.records(t)) > recordsBefore },
			2*time.Second, 100*time.Millisecond,
			"the flag-clear (the answer) must mint NO wake — progress never wakes")

		// The worker re-claims the unparked row: a FRESH claim token and
		// a live in_progress row for the forward moves.
		fresh, err := e.svc.ClaimNext(context.Background(), bswWorker, bswWorkspace)
		require.NoError(t, err, "the unparked row re-claims")
		require.Equal(t, e.task.ID, fresh.TaskID)
		e.claim = fresh

		// Progress again: the in_review entry wakes nobody.
		_ = e.moveStage(t, "in_review", "")
		require.Never(t, func() bool { return len(e.records(t)) > recordsBefore },
			2*time.Second, 100*time.Millisecond,
			"the in_review entry must mint NO wake — progress never wakes")

		// The terminal move.
		task := e.moveStage(t, "done", "https://example.com/evidence/bswe2e")
		assert.Equal(t, "done", task.Stage)
		evt := e.lastMoveEvent(t)

		// Both subscribers mint (the done terminal wakes every remaining
		// edge — the story's OWN edges only), then the edges are GONE.
		require.Eventually(t, func() bool {
			_, piOK := e.findRecord(t, bswPiSub, evt.ID)
			_, ocOK := e.findRecord(t, bswOcSub, evt.ID)
			return piOK && ocOK
		}, 10*time.Second, 100*time.Millisecond, "the terminal transition mints a wake for every edge")
		require.Eventually(t, func() bool {
			rows, err := e.registry.SubscriptionsOfScoped(context.Background(), bswPiSub,
				board.SubscriptionScope{WorkspaceID: bswWorkspace})
			return err == nil && len(rows) == 0
		}, 10*time.Second, 100*time.Millisecond, "the terminal arm must delete the entity's edges")
		ocRows, err := e.registry.SubscriptionsOfScoped(context.Background(), bswOcSub,
			board.SubscriptionScope{WorkspaceID: bswWorkspace})
		require.NoError(t, err)
		require.Empty(t, ocRows, "the opencode subscriber's edge is gone too")

		// The delivered shape: the done wake carries the terminal event
		// and its own event id (a DIFFERENT dedup key — the ledger admits
		// it; only repeats of the SAME id no-op).
		e.deliverPass(t)
		require.Eventually(t, func() bool {
			return len(bswWakes(t, fixture, bswPiSub)) == 2 && len(bswWakes(t, fixture, bswOcSub)) == 1
		}, 45*time.Second, 250*time.Millisecond,
			"the done wake must land for BOTH subscribers (pi: two wakes total, opencode: one)")
		doneWake := bswWakes(t, fixture, bswPiSub)[1]
		payload := bswParseSentinel(t, doneWake)
		assert.Equal(t, "board-wake", payload["mode"])
		assert.Equal(t, "done", payload["to"])
		assert.Equal(t, "in_review", payload["from"])
		assert.Equal(t, evt.ID, payload["eventId"])
		assert.Equal(t, map[string]any{"kind": "user", "session": bswWorker}, payload["actor"])

		// A second move on the gone edge mints NOTHING: the replayed
		// event (the same stable id) finds no edges AND the mint dedup —
		// the outbox stays at its two-per-subscriber shape forever.
		before := len(e.records(t))
		e.matcher.Publisher()(evt) // the replayed move: the redelivered event id
		require.Never(t, func() bool { return len(e.records(t)) != before },
			3*time.Second, 100*time.Millisecond,
			"a replayed move on an edgeless (terminal) entity must mint NOTHING")
		assert.Equal(t, 2, bswPromptCount(t, fixture, bswPiSub),
			"no third turn for the pi subscriber — the edge is gone")
		assert.Equal(t, 1, bswPromptCount(t, fixture, bswOcSub))
	})
}
