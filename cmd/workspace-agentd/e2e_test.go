// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/ocstorage"
)

// reExecHelperMarkerEnvVars lists every env var this package's test
// files set (via cmd.Env on an exec.Command(os.Args[0], ...) re-exec of
// the test binary itself) to select exactly one helper test function to
// run as a real subprocess. Each helper's own TestMain still runs
// first, same as any go test invocation -- only m.Run() is filtered to
// the one named helper -- and every helper os.Exits (or is skipped via
// t.Skip and the harness exits for it) from inside that m.Run() call,
// never returning to this TestMain's own post-m.Run() cleanup. A dir
// created in TestMain before dispatching to one of these would always
// be a dead allocation -- it is never read, since the dir is never
// reached by anything that would stamp into it, regardless of what the
// child's cmd.Env happens to carry. Most lanes build cmd.Env as a
// fresh, explicit list (supervisor, fake-opencode, write-probe) that
// never carries this parent's LLMSAFESPACES_BOARD_ADVANCES_PATH at
// all; the overlay lane is the one exception -- it calls
// filteredEnviron(overlayEnvKeys()...), whose argument is an EXCLUSION
// list despite the name, so that child's cmd.Env is the parent's FULL
// environ minus only the overlay-specific keys, and DOES inherit this
// var. Either way the child never uses it: it exits from inside its
// own m.Run() exactly like every other lane.
//
// Add a new entry here -- and nowhere else -- when a new re-exec helper
// marker is introduced; isReExecHelperProcess reads this list, so one
// line keeps the board-advances-dir skip (and anything else that wants
// to tell a real top-level test run from a re-exec'd helper child
// apart) correct without a second review round each time.
var reExecHelperMarkerEnvVars = []string{
	"GO_TEST_SUPERVISOR",               // TestSupervisorHelperProcess
	"GO_TEST_FAKE_OPENCODE",            // runFakeOpencode
	"GO_TEST_SINGLE_CONTAINER_OVERLAY", // TestSingleContainerOverlayHelperProcess
	"LSS_WRITE_PROBE",                  // TestHelperSidecarWriteProbe
	"PI_FAKE",                          // TestPiFakeProcess
}

// isReExecHelperProcess reports whether THIS process is a re-exec'd
// test-binary helper child (one of reExecHelperMarkerEnvVars set to
// "1"), as opposed to the top-level `go test` process itself -- which
// also sets its own -test.run flag on os.Args whenever a caller passes
// -run, so detecting a re-exec by presence of -test.run alone would
// wrongly match an ordinary filtered test run too (verified directly:
// `go test -run '^SomeTest$'` puts `-test.run=^SomeTest$` on os.Args
// of the TOP-LEVEL process, same flag name every helper's exec.Command
// call also sets). The marker env vars are the reliable signal: the
// exec.Command call sites set them deliberately and exclusively for
// this purpose, and nothing else in this package's real, non-test code
// or any CI invocation sets them.
//
// LLMSAFESPACES_ZOMBIE_SWEEP_LIVE is deliberately NOT in the list: it
// gates a manual, opt-in live-pod evidence test via t.Skip (see
// harness_zombie_sweep_test.go), not a re-exec'd subprocess -- there is
// no exec.Command(os.Args[0], ...) call site for it, so a process
// someone runs with that var set is still the top-level test process,
// not a helper child, and still wants its own board-advances dir.
func isReExecHelperProcess() bool {
	for _, k := range reExecHelperMarkerEnvVars {
		if os.Getenv(k) == "1" {
			return true
		}
	}
	return false
}

func TestMain(m *testing.M) {
	log = zap.NewNop()
	// tsk-rainy-gondola-exhales: no opencode storage pass on the real
	// data dir from any supervisor loop a test spins (the hook tests
	// re-enable it over a scratch XDG_DATA_HOME).
	opencodeStoragePreSpawnEnabled = false
	// …and the process-wide engine (the supervisors' socket side) points
	// at a nonexistent scratch dir: no production-construction test can
	// reach the pod's real opencode data dir.
	localOpencodeStorage = func() *ocstorage.Engine {
		return ocstorage.New(ocstorage.Config{DataDir: filepath.Join(os.TempDir(), "agentd-test-no-opencode-data-dir")})
	}
	// #944 r1: the disk-notice seam defaults to a HEALTHY pod volume for
	// the whole package — tests asserting exact send/admit bodies stay
	// deterministic regardless of the runner's real disk fill; rows that
	// exercise the notice override via withStubbedPodDiskUsage.
	podDiskUsage = func() (uint64, uint64, error) { return 10, 100, nil }
	// Same normalization for the controller's dev-preview projection:
	// this suite also runs inside real workspace pods, where
	// WORKSPACE_DEV_PREVIEW_ENABLED is set (a "false" projection made
	// the pre-#1580 TestCallMCPTool_DevPreviewURL_* family fail-loud
	// in-pod while passing in CI, where the env is unset). Normalize to
	// the CI ambient; tests that exercise the projection itself pin it
	// via t.Setenv (the #1580 family does).
	os.Unsetenv("WORKSPACE_DEV_PREVIEW_ENABLED")
	// tsk-fabled-deckhand-remembers: the pod's platform API URL,
	// workspace id and bootstrap token are live in a workspace pod.
	// Clear them so "deps unset" means unset here as it does in CI.
	isolatePlatformEnvForTests()
	// #2061/#2064 story 1: the board turn-end advance ledger's
	// shared-volume tail — redirect for the whole test binary BEFORE
	// the lazy singleton's first use (boardAdvanceLedgerInst): no test
	// stamp appends into the pod's real shared file. The pi leg's
	// journal and registry reads resolve their env paths per-call
	// (those tests t.Setenv their own redirects).
	//
	// Skip this for ANY re-exec'd helper child (isReExecHelperProcess,
	// reExecHelperMarkerEnvVars above), not just the supervisor one:
	// every one of this package's re-exec'd helpers creates its own
	// dead-allocation dir here otherwise and exits from inside its own
	// m.Run(), never reaching this TestMain's post-m.Run() cleanup
	// below -- see the doc comment on isReExecHelperProcess for the
	// grep-confirmed evidence and why presence of -test.run alone
	// isn't a safe generic signal.
	var boardAdvancesDir string
	if !isReExecHelperProcess() {
		if d, err := os.MkdirTemp("", "agentd-2064-advances-*"); err == nil {
			boardAdvancesDir = d
			_ = os.Setenv("LLMSAFESPACES_BOARD_ADVANCES_PATH", filepath.Join(d, "advances.jsonl"))
		}
	}
	code := m.Run()
	// Drain the shared test-binary temp dir recorded by buildAgentdBinary
	// (secrets_test.go). Runs after all tests so the once-per-process
	// sharing is unchanged; os.Exit would skip a plain defer.
	cleanupAgentdTestBinary()
	// Drain the board-advances temp dir created above — same os.Exit
	// caveat applies, so this can't be a plain defer either.
	if boardAdvancesDir != "" {
		_ = os.RemoveAll(boardAdvancesDir)
	}
	os.Exit(code)
}

// TestE2E_SSEToStatusz exercises the full flow:
// opencode SSE stream → sessionStatusTracker → cachedState → /v1/statusz response
func TestE2E_SSEToStatusz(t *testing.T) {
	// Channel to control when SSE events are sent
	sseEvents := make(chan string, 10)
	var sseConnected sync.WaitGroup
	sseConnected.Add(1)

	// Mock opencode server with SSE endpoint
	opencodeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/global/health":
			json.NewEncoder(w).Encode(map[string]interface{}{"healthy": true, "version": "2.0.0"})
		case "/provider":
			json.NewEncoder(w).Encode(map[string][]string{"connected": {"anthropic"}})
		case "/config/providers":
			json.NewEncoder(w).Encode(map[string][]struct{}{"providers": {{}}})
		case "/session":
			json.NewEncoder(w).Encode([]struct {
				ID string `json:"id"`
			}{
				{ID: "ses_1"}, {ID: "ses_2"}, {ID: "ses_3"},
			})
		case "/session/ses_1":
			json.NewEncoder(w).Encode(map[string]string{"title": "Auth refactor"})
		case "/session/ses_2":
			json.NewEncoder(w).Encode(map[string]string{"title": "Fix proxy"})
		case "/session/ses_3":
			json.NewEncoder(w).Encode(map[string]string{"title": ""})
		case "/event":
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
			w.WriteHeader(http.StatusOK)
			flusher, ok := w.(http.Flusher)
			if !ok {
				t.Fatal("server doesn't support flushing")
			}
			sseConnected.Done()
			for evt := range sseEvents {
				fmt.Fprintf(w, "data: %s\n\n", evt)
				flusher.Flush()
			}
		}
	}))
	defer opencodeSrv.Close()

	origAddr := getAgentAddr()
	defer func() { agentAddrAtomic.Store(origAddr) }()
	agentAddrAtomic.Store(opencodeSrv.URL)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 5 * time.Second}}
	cache := &providerCache{}
	tracker := newSessionStatusTracker()
	go tracker.subscribe(ctx, client)

	// Wait for SSE connection to be established
	sseConnected.Wait()

	// --- Phase 1: All sessions idle (no SSE events yet) ---
	_, _, sessions, _ := cachedState(context.Background(), client, cache, tracker, nil)
	require.Len(t, sessions, 3)
	assert.Equal(t, "idle", sessions[0].Status)
	assert.Equal(t, "idle", sessions[1].Status)
	assert.Equal(t, "idle", sessions[2].Status)
	assert.Equal(t, "Auth refactor", sessions[0].Title)
	assert.Equal(t, "Fix proxy", sessions[1].Title)

	// --- Phase 2: SSE marks ses_1 as busy ---
	sseEvents <- `{"type":"session.status","properties":{"sessionID":"ses_1","status":{"type":"busy"}}}`
	time.Sleep(50 * time.Millisecond) // let tracker process

	// Invalidate cache to force re-read with merged statuses
	cache.mu.Lock()
	cache.lastFetchedAt = time.Time{}
	cache.mu.Unlock()

	_, _, sessions, _ = cachedState(context.Background(), client, cache, tracker, nil)
	assert.Equal(t, "busy", sessions[0].Status, "ses_1 should be busy after SSE event")
	assert.Equal(t, "idle", sessions[1].Status, "ses_2 should still be idle")
	assert.Equal(t, "idle", sessions[2].Status, "ses_3 should still be idle")

	// --- Phase 3: SSE marks ses_2 as busy, ses_1 back to idle ---
	sseEvents <- `{"type":"session.status","properties":{"sessionID":"ses_2","status":{"type":"busy"}}}`
	sseEvents <- `{"type":"session.status","properties":{"sessionID":"ses_1","status":{"type":"idle"}}}`
	time.Sleep(50 * time.Millisecond)

	cache.mu.Lock()
	cache.lastFetchedAt = time.Time{}
	cache.mu.Unlock()

	_, _, sessions, _ = cachedState(context.Background(), client, cache, tracker, nil)
	assert.Equal(t, "idle", sessions[0].Status, "ses_1 should be idle again")
	assert.Equal(t, "busy", sessions[1].Status, "ses_2 should be busy")

	// --- Phase 4: Verify statusz response has correct active count ---
	healthy, version, _ := client.IsHealthy(context.Background())
	connected, configured, sessions, _ := cachedState(context.Background(), client, cache, tracker, nil)
	ready := healthy && len(connected) > 0

	activeCnt := 0
	for _, s := range sessions {
		if s.Status == "busy" {
			activeCnt++
		}
	}

	resp := agentd.StatuszResponse{
		Healthy:             healthy,
		Ready:               ready,
		Connected:           connected,
		ProvidersConfigured: configured,
		Sessions:            sessions,
		SessionsActive:      activeCnt,
		AgentType:           "opencode",
		AgentVersion:        version,
		UptimeSeconds:       1,
	}

	assert.True(t, resp.Healthy)
	assert.True(t, resp.Ready)
	assert.Equal(t, 1, resp.SessionsActive, "only ses_2 is busy")
	assert.Len(t, resp.Sessions, 3)
	assert.Equal(t, "2.0.0", resp.AgentVersion)

	close(sseEvents)
}

// TestE2E_SSEReconnectsOnDrop verifies the tracker reconnects after stream drops.
func TestE2E_SSEReconnectsOnDrop(t *testing.T) {
	var mu sync.Mutex
	connectionCount := 0

	opencodeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/event" {
			mu.Lock()
			connectionCount++
			count := connectionCount
			mu.Unlock()

			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			flusher := w.(http.Flusher)

			if count == 1 {
				// First connection: send busy then close (simulates drop)
				fmt.Fprintf(w, "data: %s\n\n", `{"type":"session.status","properties":{"sessionID":"ses_1","status":{"type":"busy"}}}`)
				flusher.Flush()
				return
			}
			// Second connection: send idle then hold open
			fmt.Fprintf(w, "data: %s\n\n", `{"type":"session.status","properties":{"sessionID":"ses_1","status":{"type":"idle"}}}`)
			flusher.Flush()
			<-r.Context().Done()
			return
		}
		json.NewEncoder(w).Encode(struct{}{})
	}))
	defer opencodeSrv.Close()

	origAddr := getAgentAddr()
	defer func() { agentAddrAtomic.Store(origAddr) }()
	agentAddrAtomic.Store(opencodeSrv.URL)

	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 5 * time.Second}}
	tracker := newSessionStatusTracker()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go tracker.subscribe(ctx, client)

	// First: tracker should get "busy" from first connection
	require.Eventually(t, func() bool {
		return tracker.get("ses_1") == "busy"
	}, 5*time.Second, 20*time.Millisecond, "should get busy from first connection")

	// Then: after reconnect, tracker should get "idle" from second connection
	require.Eventually(t, func() bool {
		return tracker.get("ses_1") == "idle"
	}, 10*time.Second, 50*time.Millisecond, "should get idle after reconnect")

	mu.Lock()
	defer mu.Unlock()
	assert.GreaterOrEqual(t, connectionCount, 2, "should have reconnected")
}

// TestE2E_SSENestedFormat verifies the tracker handles the legacy nested event format.
func TestE2E_SSENestedFormat(t *testing.T) {
	sseEvents := make(chan string, 5)
	var connected sync.WaitGroup
	connected.Add(1)

	opencodeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/event" {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			flusher := w.(http.Flusher)
			connected.Done()
			for evt := range sseEvents {
				fmt.Fprintf(w, "data: %s\n\n", evt)
				flusher.Flush()
			}
			return
		}
		json.NewEncoder(w).Encode(struct{}{})
	}))
	defer opencodeSrv.Close()

	origAddr := getAgentAddr()
	defer func() { agentAddrAtomic.Store(origAddr) }()
	agentAddrAtomic.Store(opencodeSrv.URL)

	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 5 * time.Second}}
	tracker := newSessionStatusTracker()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go tracker.subscribe(ctx, client)
	connected.Wait()

	// Send nested format event
	sseEvents <- `{"payload":{"type":"session.status","properties":{"sessionID":"ses_nested","status":{"type":"busy"}}}}`
	time.Sleep(50 * time.Millisecond)

	assert.Equal(t, "busy", tracker.get("ses_nested"))

	close(sseEvents)
}

// TestE2E_SSELargeEventDoesNotDropConnection is the regression test for
// the stuck-busy root cause. The SSE scanner had a 64KB per-line buffer.
// opencode 1.18.10 emits message.part.updated events that exceed 300KB
// (patch parts listing thousands of files). When the scanner hit such a
// line, it failed silently and dropped the SSE connection, causing the
// tracker to miss the subsequent session.status:idle event.
//
// This test sends:
//  1. A session.status:busy event
//  2. A very large (>64KB) message.part.updated event
//  3. A session.status:idle event
//
// With the old 64KB buffer, step 2 kills the scanner and step 3 is never
// received → session stays "busy". With the fix (16MB buffer), all three
// events are processed and the session transitions to idle.
func TestE2E_SSELargeEventDoesNotDropConnection(t *testing.T) {
	sseEvents := make(chan string, 10)
	var connected sync.WaitGroup
	connected.Add(1)

	opencodeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/event" {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			flusher := w.(http.Flusher)
			connected.Done()
			for evt := range sseEvents {
				fmt.Fprintf(w, "data: %s\n\n", evt)
				flusher.Flush()
			}
			return
		}
		json.NewEncoder(w).Encode(struct{}{})
	}))
	defer opencodeSrv.Close()

	origAddr := getAgentAddr()
	defer func() { agentAddrAtomic.Store(origAddr) }()
	agentAddrAtomic.Store(opencodeSrv.URL)

	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 5 * time.Second}}
	tracker := newSessionStatusTracker()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go tracker.subscribe(ctx, client)
	connected.Wait()

	// Step 1: session goes busy
	sseEvents <- `{"type":"session.status","properties":{"sessionID":"ses_big","status":{"type":"busy"}}}`
	require.Eventually(t, func() bool {
		return tracker.get("ses_big") == "busy"
	}, 3*time.Second, 20*time.Millisecond, "session must be busy before large event")

	// Step 2: send a large event (>64KB, simulating a patch part with
	// thousands of files). This must NOT kill the SSE connection.
	largeFiles := strings.Repeat(`"file.go",`, 8000) // ~72KB of file paths
	largeEvent := `{"type":"message.part.updated","properties":{"sessionID":"ses_big","part":{"type":"patch","files":[` +
		strings.TrimSuffix(largeFiles, ",") + `]},"time":1234567890}}`
	require.Greater(t, len(largeEvent), 64*1024,
		"large event must exceed the old 64KB scanner buffer (got %d bytes)", len(largeEvent))
	sseEvents <- largeEvent

	// Step 3: session goes idle — this is the event that was missed when
	// the scanner died on the large event.
	sseEvents <- `{"type":"session.status","properties":{"sessionID":"ses_big","status":{"type":"idle"}}}`

	// The tracker must receive the idle transition.
	require.Eventually(t, func() bool {
		return tracker.get("ses_big") == "idle"
	}, 5*time.Second, 50*time.Millisecond,
		"session must transition to idle AFTER the large event (stuck-busy regression)")

	close(sseEvents)
}
