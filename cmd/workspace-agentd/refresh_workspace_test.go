// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// refresh_workspace_test.go — tsk-rugged-porcupine-seizes pins:
//
//   1. catalog shape: the tool's args admit NO workspace-addressing
//      field (schema + strict-args refusal — the story's pin 1);
//   2. structural self-scope: the one fire request carries exactly the
//      pod's WORKSPACE_ID and the SA credential (pin 2, fake-API
//      fixture);
//   3. receipt-before-fire: the tool result returns BEFORE the restart
//      request leaves, and the fire lands only after the grace (pin 3);
//   4. idempotence-in-grace: the replay returns the ORIGINAL receipt,
//      one generation bump total — one POST (pin 4);
//   5. the restart marker carries the agent-supplied reason, typed
//      (pin 5) — on the PVC plane that survives the pod recreation;
//   6. the reason floor (≥16) refuses accidental refreshes.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// resetRefreshState clears the process-wide armed refresh between
// tests (the state is deliberately process-global in production —
// one armed cycle per pod).
func resetRefreshState(t *testing.T) {
	t.Helper()
	refreshState.mu.Lock()
	refreshState.pending = nil
	refreshState.mu.Unlock()
}

// refreshFakeAPI is the platform stand-in: it records every request
// (method, path, auth header, decoded body) and answers the refresh
// route like the real automation surface does (202 + the bumped
// generation).
type refreshFakeAPI struct {
	mu       sync.Mutex
	requests []refreshFakeAPIRequest
	status   int // 200-class by default; tests override to force failure
}

type refreshFakeAPIRequest struct {
	Path string
	Auth string
	Body map[string]any
}

func (f *refreshFakeAPI) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

func (f *refreshFakeAPI) bodies() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]map[string]any, 0, len(f.requests))
	for _, r := range f.requests {
		out = append(out, r.Body)
	}
	return out
}

func (f *refreshFakeAPI) firstRequest() (auth, path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.requests) == 0 {
		return "", ""
	}
	return f.requests[0].Auth, f.requests[0].Path
}

func (f *refreshFakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	f.mu.Lock()
	f.requests = append(f.requests, refreshFakeAPIRequest{
		Path: r.URL.Path,
		Auth: r.Header.Get("Authorization"),
		Body: body,
	})
	status := f.status
	f.mu.Unlock()
	if r.URL.Path == refreshFirePath {
		if status == 0 {
			status = http.StatusAccepted
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"restartGeneration":7}`))
		return
	}
	w.WriteHeader(http.StatusNotFound)
}

// setupRefreshWorkspaceEnv wires the pod env (WORKSPACE_ID, API URL,
// SA token file) plus both marker-plane overrides, and resets the
// process-wide armed state.
func setupRefreshWorkspaceEnv(t *testing.T, apiURL string) (markerDir, platformDir string) {
	t.Helper()
	resetRefreshState(t)
	t.Setenv("WORKSPACE_ID", "ws-self-123")
	t.Setenv("LLMSAFESPACE_API_URL", apiURL)
	token := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(token, []byte("sa-token-xyz"), 0o600))
	t.Setenv("LLMSAFESPACE_BOOTSTRAP_TOKEN_FILE", token)
	markerDir = t.TempDir()
	platformDir = t.TempDir()
	t.Setenv("LLMSAFESPACES_RESTART_MARKER_PATH", filepath.Join(markerDir, "last-restart-reason.json"))
	t.Setenv("LLMSAFESPACES_PLATFORM_DIR", platformDir)
	return markerDir, platformDir
}

const refreshTestReason = "pod memory leak growing every turn; clean rebuild needed"

// --- pin 1: the catalog shape --------------------------------------------

func TestMCPRefreshWorkspace_CatalogSchemaNoWorkspaceField(t *testing.T) {
	tool := mcpToolByName("refresh_workspace")
	require.NotNil(t, tool, "refresh_workspace must exist in the MCP catalog")

	props := boardSchemaProperties(tool.InputSchema)
	// The schema's ONLY property is reason — no workspace/session/
	// target field exists for a model to even discover (pin 1).
	assert.Equal(t, []string{"reason"}, sortedKeysOf(props),
		"the schema admits exactly one property: reason")
	reasonProp, _ := props["reason"].(map[string]any)
	require.NotNil(t, reasonProp, "reason must be a declared property")
	assert.Equal(t, "string", reasonProp["type"])
	assert.Contains(t, fmt.Sprint(reasonProp["description"]), "at least 16 characters")

	var required []string
	if raw, ok := tool.InputSchema.(map[string]any); ok {
		if r, ok := raw["required"].([]string); ok {
			required = r
		}
	}
	assert.Equal(t, []string{"reason"}, required, "reason is the one required argument")
}

func sortedKeysOf(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// --- pin 1 (strict-args lane): the refusal --------------------------------

func TestMCPRefreshWorkspace_IdentityFieldRefusal(t *testing.T) {
	api := &refreshFakeAPI{}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	setupRefreshWorkspaceEnv(t, srv.URL)

	// The refusal must fire UNCONDITIONALLY — not behind the board
	// strict-args rollout flag. The default (flag unset) is the
	// production posture.
	for _, key := range workspaceAddressingArgKeys {
		t.Run(key, func(t *testing.T) {
			_, err := callMCPTool(context.Background(), mcpTestPassword, "refresh_workspace", map[string]any{
				"reason": refreshTestReason,
				key:      "ws-someone-else",
			})
			require.Error(t, err, "%q must be refused: the tool is structurally self-scoped", key)
			assert.Contains(t, err.Error(), "workspace-addressing field")
			assert.Contains(t, err.Error(), key)
		})
	}
	// The refusal is the whole surface: nothing fired, nothing armed.
	assert.Equal(t, 0, api.count(), "a refused call must never reach the platform")
	assert.Nil(t, refreshState.pending, "a refused call must never arm a refresh")
}

// --- pins 2+3: receipt-before-fire + structural self-scope -----------------

func TestMCPRefreshWorkspace_ReceiptBeforeFireAndStructuralScope(t *testing.T) {
	api := &refreshFakeAPI{}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	setupRefreshWorkspaceEnv(t, srv.URL)
	t.Setenv("LLMSAFESPACES_REFRESH_WORKSPACE_GRACE_MS", "1200")

	receipt, err := callMCPTool(context.Background(), mcpTestPassword, "refresh_workspace",
		map[string]any{"reason": refreshTestReason})
	require.NoError(t, err)

	// THE ordering pin, in two deterministic halves: (a) the tool
	// result is in hand while the restart request has NOT left the pod
	// — and CANNOT have left, even a quarter-second later, because the
	// fire is gated on the grace — and (b) the fire lands after the
	// grace. Together: the exchange can never vanish into a pod death.
	assert.Equal(t, 0, api.count(),
		"receipt-before-fire: the restart request must not have left when the tool result returns")
	time.Sleep(250 * time.Millisecond)
	assert.Equal(t, 0, api.count(),
		"the fire is gated on the grace: it cannot leave before fires_at (grace 1200ms)")

	var decoded map[string]any
	require.NoError(t, json.Unmarshal([]byte(receipt), &decoded))
	assert.Equal(t, "refresh_scheduled", decoded["status"])
	assert.Equal(t, "ws-self-123", decoded["workspace_id"], "the receipt names the pod's own workspace — the only addressable scope")
	assert.Equal(t, refreshTestReason, decoded["reason"])
	assert.Equal(t, float64(1), decoded["grace_seconds"])
	assert.Contains(t, decoded["detail"], "TERMINATES THIS POD")
	// #2420 item 6: the resume story is the boot-time resume-replay —
	// the receipt's promise and the actual replay behavior agree (the
	// over-promise "#2222's turn-resume" named a classifier that cannot
	// fire for a refresh cut; TestPin_RR_ReceiptResumeText_Kept holds
	// the agreement pin).
	assert.Contains(t, decoded["resume"], "boot")
	assert.Contains(t, decoded["resume"], "ONCE")
	assert.Contains(t, decoded["idempotence"], "one restart")

	// The grace elapses; exactly ONE request leaves.
	require.Eventually(t, func() bool { return api.count() == 1 }, 3*time.Second, 20*time.Millisecond,
		"the fire must leave after the grace")
	reqs := api.bodies()
	require.Len(t, reqs, 1)
	// Pin 2: the request carries exactly the pod's own WORKSPACE_ID —
	// another workspace is structurally unaddressable (the value comes
	// from pod env; no argument ever touches it).
	assert.Equal(t, "ws-self-123", reqs[0]["workspaceID"])
	assert.Equal(t, refreshTestReason, reqs[0]["reason"])
	assert.NotContains(t, reqs[0], "workspaceId", "no other identity spelling rides the wire")
	firstAuth, firstPath := api.firstRequest()
	assert.Equal(t, "Bearer sa-token-xyz", firstAuth, "the pod SA credential authenticates the fire")
	assert.Equal(t, refreshFirePath, firstPath)
}

// --- pin 4: idempotence-in-grace -------------------------------------------

func TestMCPRefreshWorkspace_IdempotentReplayInGrace(t *testing.T) {
	api := &refreshFakeAPI{}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	markerDir, _ := setupRefreshWorkspaceEnv(t, srv.URL)
	t.Setenv("LLMSAFESPACES_REFRESH_WORKSPACE_GRACE_MS", "600")

	first, err := callMCPTool(context.Background(), mcpTestPassword, "refresh_workspace",
		map[string]any{"reason": refreshTestReason})
	require.NoError(t, err)
	markerPath := filepath.Join(markerDir, "last-restart-reason.json")
	markerBefore, err := os.ReadFile(markerPath)
	require.NoError(t, err)
	before, err := os.Stat(markerPath)
	require.NoError(t, err)

	// A replay inside the grace window: the ORIGINAL receipt, byte for
	// byte — never a second arm, never a marker rewrite.
	second, err := callMCPTool(context.Background(), mcpTestPassword, "refresh_workspace",
		map[string]any{"reason": refreshTestReason})
	require.NoError(t, err)
	assert.Equal(t, first, second, "the replay returns the original receipt verbatim")
	markerAfter, err := os.ReadFile(markerPath)
	require.NoError(t, err)
	assert.Equal(t, string(markerBefore), string(markerAfter),
		"the replay rewrites NOTHING — the original marker bytes stand (one cycle, one marker)")
	// The rewrite detector: bytes can be same-second identical while a
	// rewrite still churned the file — mtime is the honest witness
	// (a re-write produces a new mtime even with identical content).
	after, err := os.Stat(markerPath)
	require.NoError(t, err)
	assert.Equal(t, before.ModTime(), after.ModTime(),
		"the replay must not even touch the marker — the write happens once per armed cycle, at arm time")

	// And after the window: still ONE request, one generation bump
	// total — the replay never queued a second fire.
	require.Eventually(t, func() bool { return api.count() >= 1 }, 3*time.Second, 20*time.Millisecond)
	time.Sleep(300 * time.Millisecond) // let any (wrong) second fire land
	assert.Equal(t, 1, api.count(), "one generation bump total — the replay is a no-op replay")
}

// --- pin 5: the typed restart marker ---------------------------------------

func TestMCPRefreshWorkspace_MarkerCarriesTypedReason(t *testing.T) {
	api := &refreshFakeAPI{}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	markerDir, platformDir := setupRefreshWorkspaceEnv(t, srv.URL)
	// Sibling-pin discipline: a short grace so the armed fire lands
	// and clears WITHIN the test — a default-45s goroutine outlives
	// it and later dials the closed server (port reuse corrupts
	// sibling pins' exact-count assertions).
	t.Setenv("LLMSAFESPACES_REFRESH_WORKSPACE_GRACE_MS", "150")

	_, err := callMCPTool(context.Background(), mcpTestPassword, "refresh_workspace",
		map[string]any{"reason": refreshTestReason})
	require.NoError(t, err)

	// Both planes carry the typed reason + the agent's text: the
	// pod-local family member and the PVC twin that survives the pod
	// recreation (the resume-nudge's source).
	for _, path := range []string{
		filepath.Join(markerDir, "last-restart-reason.json"),
		filepath.Join(platformDir, "last-restart-reason.json"),
	} {
		raw, err := os.ReadFile(path)
		require.NoError(t, err, "marker must exist at %s", path)
		var m restartReason
		require.NoError(t, json.Unmarshal(raw, &m))
		assert.Equal(t, RestartReasonAgentRefresh, m.Reason,
			"the typed reason family member (path %s)", path)
		assert.Equal(t, refreshTestReason, m.AgentReason,
			"the agent-supplied reason rides the marker (path %s)", path)
		assert.NotEmpty(t, m.Timestamp)
	}

	// The fire lands within the test (grace 150ms): the goroutine
	// completes, nothing dials a closed server, nothing outlives the
	// test (the round-0 F3 hygiene class, closed at both ends).
	require.Eventually(t, func() bool { return api.count() == 1 }, 3*time.Second, 20*time.Millisecond)
}

// --- the reason floor -------------------------------------------------------

func TestMCPRefreshWorkspace_ReasonFloorAndCap(t *testing.T) {
	api := &refreshFakeAPI{}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	setupRefreshWorkspaceEnv(t, srv.URL)

	for name, reason := range map[string]string{
		"empty":      "",
		"short":      "restart it",
		"whitespace": "                   ",
		"too long":   string(make([]byte, 513)),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := callMCPTool(context.Background(), mcpTestPassword, "refresh_workspace",
				map[string]any{"reason": reason})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "reason")
		})
	}
	assert.Equal(t, 0, api.count(), "no request leaves on a refused reason")
	assert.Nil(t, refreshState.pending, "no refresh is armed on a refused reason")
}

// --- a failed fire re-arms honestly ----------------------------------------

func TestMCPRefreshWorkspace_FailedFireClearsArmForRetry(t *testing.T) {
	api := &refreshFakeAPI{status: http.StatusInternalServerError}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	setupRefreshWorkspaceEnv(t, srv.URL)
	t.Setenv("LLMSAFESPACES_REFRESH_WORKSPACE_GRACE_MS", "100")

	_, err := callMCPTool(context.Background(), mcpTestPassword, "refresh_workspace",
		map[string]any{"reason": refreshTestReason})
	require.NoError(t, err, "the receipt is composed before the fire; a later failure is not the caller's error")

	require.Eventually(t, func() bool { return api.count() >= 1 }, 3*time.Second, 20*time.Millisecond)
	// The fire failed: the armed state clears so a later call can
	// re-arm (the tool must not wedge for the pod's lifetime).
	require.Eventually(t, func() bool {
		refreshState.mu.Lock()
		defer refreshState.mu.Unlock()
		return refreshState.pending == nil
	}, 3*time.Second, 20*time.Millisecond, "a failed fire clears the armed state")

	// The platform recovers; the retry re-arms and fires again.
	api.mu.Lock()
	api.status = 0
	api.mu.Unlock()
	_, err = callMCPTool(context.Background(), mcpTestPassword, "refresh_workspace",
		map[string]any{"reason": refreshTestReason})
	require.NoError(t, err)
	require.Eventually(t, func() bool { return api.count() == 2 }, 3*time.Second, 20*time.Millisecond,
		"the re-armed cycle fires exactly one more request")
}

// --- the grace knob ---------------------------------------------------------

func TestRefreshWorkspaceGraceEnv(t *testing.T) {
	t.Setenv("LLMSAFESPACES_REFRESH_WORKSPACE_GRACE_MS", "")
	assert.Equal(t, 45*time.Second, refreshWorkspaceGrace(), "default grace is ~45s")

	t.Setenv("LLMSAFESPACES_REFRESH_WORKSPACE_GRACE_MS", "1500")
	assert.Equal(t, 1500*time.Millisecond, refreshWorkspaceGrace())

	t.Setenv("LLMSAFESPACES_REFRESH_WORKSPACE_GRACE_MS", "-5")
	assert.Equal(t, 45*time.Second, refreshWorkspaceGrace(), "a negative knob cannot shorten the ordering guarantee by accident")

	t.Setenv("LLMSAFESPACES_REFRESH_WORKSPACE_GRACE_MS", "garbage")
	assert.Equal(t, 45*time.Second, refreshWorkspaceGrace())

	// The strict-parse guard (review r0): Sscanf's %d silently accepted
	// partial parses ("1e3"→1ms, "0x10"→0ms, "800ms"→800) — a malformed
	// knob could void the ordering guarantee. ParseInt rejects every
	// shape but a bare base-10 integer; non-positive values fall back
	// too (zero would fire at goroutine-start, racing the receipt's
	// return — the ordering pin is the contract, not an accident of
	// scheduling).
	for _, bad := range []string{"1e3", "0x10", "800ms", "0", "-0", "1.5", "45s", "12,3"} {
		t.Run("bad:"+bad, func(t *testing.T) {
			t.Setenv("LLMSAFESPACES_REFRESH_WORKSPACE_GRACE_MS", bad)
			assert.Equal(t, 45*time.Second, refreshWorkspaceGrace(),
				"a malformed or non-positive knob must fall back to the default")
		})
	}
}

// --- #2420 item 6 pins: the pending-turn hint rides the DECISION-time
// marker write, and the receipt's resume promise agrees with the actual
// replay behavior (design 0080 §3.6 rows 2 and 5). ---

// refreshFakeHarness is the transcript-truth stand-in: the evidence
// route the decision-time capture reads (GET /session/:id/message — the
// newest-first bare array) plus the V1-generation verdict (no /api/info
// route: a real answer that is not the 2.x info route pins the V1 arm
// definitively).
type refreshFakeHarness struct {
	mu       sync.Mutex
	messages map[string][]fakeEvidenceRow
	fires    []fakeResumeFire
}

func newRefreshFakeHarness() *refreshFakeHarness {
	return &refreshFakeHarness{messages: map[string][]fakeEvidenceRow{}}
}

func (f *refreshFakeHarness) serve(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/global/health" {
			// The V1 IsHealthy route: healthy (the boot pass's bounded
			// wait passes immediately).
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"healthy":true,"version":"1.18.10"}`))
			return
		}
		if r.URL.Path == "/api/info" {
			// The 2.x Server Info document: the reader's generation pin
			// resolves 2.x, so the decision-time capture's evidence walk
			// takes the 2.x arm (the production capture runs on a pod
			// whose latch is resolved; the fake mirrors the resolved
			// verdict).
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"version":"2.4.5"}`))
			return
		}
		for sid := range f.messages {
			// The 2.x evidence route (newest-first, the
			// fetchMessageEvidencePageV2 shape).
			if r.URL.Path == "/api/session/"+sid+"/message" && r.Method == http.MethodGet {
				f.mu.Lock()
				rows := f.messages[sid]
				f.mu.Unlock()
				data := make([]map[string]any, 0, len(rows))
				for _, row := range rows {
					data = append(data, map[string]any{"id": row.ID, "type": row.Role})
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"data": data, "cursor": map[string]any{"next": nil}})
				return
			}
		}
		// The V1 resume route (the boot replay's fire — the receipt
		// pin's behavior leg re-drives the cut turn through the same
		// #1732-A2 POST the runtime supervisor serves).
		if r.Method == http.MethodPost && len(r.URL.Path) > len("/session/") &&
			r.URL.Path[:len("/session/")] == "/session/" &&
			len(r.URL.Path) > len("/session/x/message") &&
			r.URL.Path[len(r.URL.Path)-len("/message"):] == "/message" {
			var body struct {
				Parts []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"parts"`
			}
			_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body)
			text := ""
			if len(body.Parts) > 0 {
				text = body.Parts[0].Text
			}
			sid := r.URL.Path[len("/session/") : len(r.URL.Path)-len("/message")]
			f.mu.Lock()
			f.fires = append(f.fires, fakeResumeFire{SessionID: sid, Text: text})
			f.mu.Unlock()
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestPin_RR_ReplayMarker_AtDecisionTime — design 0080 §3.6 row 2.
// BORN-RED: a marker written at completion time (the M3 ruling's
// failure) carries no pending-turn hint, and the pre-fix marker writer
// carried none at all. Asserts the pending-turn hint (the calling
// session's id + the in-flight instruction's transcript identity) rides
// the DECISION-time atomic arm cycle — the same write the typed reason
// rides, below the idempotence gate (a replay rewrites NOTHING).
func TestPin_RR_ReplayMarker_AtDecisionTime(t *testing.T) {
	api := &refreshFakeAPI{}
	apiSrv := httptest.NewServer(api)
	t.Cleanup(apiSrv.Close)
	markerDir, platformDir := setupRefreshWorkspaceEnv(t, apiSrv.URL)
	t.Setenv("LLMSAFESPACES_REFRESH_WORKSPACE_GRACE_MS", "150")

	// The transcript truth at decision time: the calling session's
	// in-flight instruction is the newest message (the assistant has
	// not completed — the turn is mid-flight).
	harness := newRefreshFakeHarness()
	harness.messages["ses_caller"] = []fakeEvidenceRow{
		{ID: "msg_0007", Role: "user"},
		{ID: "msg_0004", Role: "assistant"},
	}
	harnessSrv := harness.serve(t)
	setAgentAddr(harnessSrv.URL)
	t.Cleanup(func() { setAgentAddr("http://127.0.0.1:4096") })

	_, err := callMCPTool(context.Background(), mcpTestPassword, "refresh_workspace",
		map[string]any{"reason": refreshTestReason, "lsp_injected_session": "ses_caller"})
	require.NoError(t, err)

	for _, path := range []string{
		filepath.Join(markerDir, "last-restart-reason.json"),
		filepath.Join(platformDir, "last-restart-reason.json"),
	} {
		raw, err := os.ReadFile(path)
		require.NoError(t, err, "marker must exist at %s", path)
		var m restartReason
		require.NoError(t, json.Unmarshal(raw, &m))
		require.NotNil(t, m.PendingTurn, "the pending-turn hint rides the DECISION-time marker (path %s)", path)
		assert.Equal(t, "ses_caller", m.PendingTurn.SessionID,
			"the calling session's id anchors the hint (path %s)", path)
		assert.Equal(t, "msg_0007", m.PendingTurn.InstructionID,
			"the in-flight instruction's transcript identity rides the hint (path %s)", path)
		assert.Equal(t, RestartReasonAgentRefresh, m.Reason,
			"the hint rides the SAME marker write as the typed reason (one DECISION-time cycle, path %s)", path)
	}

	// The identity-less degradation: an unstamped call (a legacy plugin
	// image) captures no hint — the marker carries NO pendingTurn field
	// and the legacy shape stays byte-identical (the boot sweep's tail
	// predicate still covers the session).
	api2 := &refreshFakeAPI{}
	apiSrv2 := httptest.NewServer(api2)
	t.Cleanup(apiSrv2.Close)
	markerDir2, _ := setupRefreshWorkspaceEnv(t, apiSrv2.URL)
	t.Setenv("LLMSAFESPACES_REFRESH_WORKSPACE_GRACE_MS", "150")
	_, err = callMCPTool(context.Background(), mcpTestPassword, "refresh_workspace",
		map[string]any{"reason": refreshTestReason})
	require.NoError(t, err)
	raw, err := os.ReadFile(filepath.Join(markerDir2, "last-restart-reason.json"))
	require.NoError(t, err)
	var m2 restartReason
	require.NoError(t, json.Unmarshal(raw, &m2))
	assert.Nil(t, m2.PendingTurn,
		"no caller identity, no hint — the legacy marker shape is byte-identical (omitempty)")
}

// TestPin_RR_ReceiptResumeText_Kept — design 0080 §3.6 row 5.
// BORN-RED: the pre-fix receipt promised "#2222's turn-resume re-drives
// an interrupted turn" — the RUNTIME classification, which never fires
// for a refresh cut (the pod dies before any turn-end event reaches
// the supervisor): a promise that cannot fire, the over-promise the
// #2420 evidence caught. Asserts the receipt's Resume/Detail text and
// the ACTUAL replay behavior agree (the promise is now backed by the
// boot-time sweep), and the receipt's idempotence contract survives
// byte-identical (its own documented contract — one restart armed,
// never two).
func TestPin_RR_ReceiptResumeText_Kept(t *testing.T) {
	api := &refreshFakeAPI{}
	apiSrv := httptest.NewServer(api)
	t.Cleanup(apiSrv.Close)
	setupRefreshWorkspaceEnv(t, apiSrv.URL)

	encoded, err := buildRefreshReceipt("ws-self-123", refreshTestReason, 45*time.Second, time.Now().Add(45*time.Second))
	require.NoError(t, err)
	var receipt refreshReceipt
	require.NoError(t, json.Unmarshal(encoded, &receipt))

	assert.Contains(t, receipt.Resume, "boot",
		"the receipt's resume promise names the boot-time replay that actually re-drives the cut turn")
	assert.Contains(t, receipt.Resume, "ONCE",
		"the promise is bounded — one replay per lost turn (the #1732 budget's shape)")
	assert.NotContains(t, receipt.Resume, "#2222's turn-resume",
		"the over-promise is gone: the runtime classifier never fires for a refresh cut (the pod dies before any turn-end event)")
	assert.Contains(t, receipt.Detail, "captured at decision time",
		"the detail names the decision-time capture the marker hint performs")

	// The receipt's idempotence contract, byte-identical to its own
	// documented wording (one restart armed, never two — the contract
	// TestMCPRefreshWorkspace_IdempotentReplayInGrace holds end to end;
	// this pin freezes the exact promise text against drift).
	assert.Equal(t, "A second call before this pod dies returns this same receipt — one restart is armed, never two.",
		receipt.Idempotence, "the idempotence contract text is EXACTLY as documented — untouched by the replay semantics")

	// The promise is TRUE: the behavior it names exists and fires —
	// the boot sweep re-drives a cut instruction against the harness
	// truth (the same wire shape the production sweep runs).
	harness := newRefreshFakeHarness()
	harness.messages["ses_cut"] = []fakeEvidenceRow{
		{ID: "msg_0007", Role: "user"},
	}
	hSrv := harness.serve(t)
	harnessClient := &OpenCodeClient{password: mcpTestPassword, client: hSrv.Client()}
	setAgentAddr(hSrv.URL)
	t.Cleanup(func() { setAgentAddr("http://127.0.0.1:4096") })

	hint := PendingTurnHint{SessionID: "ses_cut", InstructionID: "msg_0007"}
	supervisor := newTurnResumeSupervisor(harnessClient)
	supervisor.credResolver = &fakeCredentialResolver{failUntil: 0} // always-ready fake (PR #2533 review round 1 finding)
	require.NoError(t, runBootTurnReplay(context.Background(), harnessClient, hint, true, supervisor))
	assert.Equal(t, 1, harness.fireCount("ses_cut"),
		"the receipt's re-drive promise is backed by a replay that actually fires")
}

// fireCount counts the V1 resume fires recorded for one session (the
// POST /session/:id/message route the OpenCodeClient's ResumeTurn dials
// on the V1 arm — the stand-in records them like the replay fake does).
func (f *refreshFakeHarness) fireCount(sessionID string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, fr := range f.fires {
		if fr.SessionID == sessionID {
			n++
		}
	}
	return n
}
