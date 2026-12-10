// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package main

// board_sub_wake_child_test.go — design 0076 e2e (tsk-florid-flatboat-squeals):
// the AGENTD half of the two-process acceptance pin, spawned as a server
// mode by the parent at
// api/internal/app/board_sub_wake_e2e_integration_test.go.
//
// WHY TWO PROCESSES: Go's internal-package rule splits this pin across a
// boundary nothing can bridge in one process — the real backend (the
// matcher, the boardsubwake outbox, the wake worker, composeBoardWake —
// api/internal/app + api/internal/services) is importable ONLY from within
// api/, and the real agentd arm (the MCP surface with the #2258
// X-LLS-Caller-Session seam, the pi bridge's session-message admission
// carrying the #2257 boundary dedup ledger — cmd/workspace-agentd package
// main) is importable from nowhere. So the e2e runs BOTH sides as real
// processes joined over the two HTTP seams they share in production:
//
//	agentd → API:   POST /internal/v1/automation/board/* (the automation
//	                seam the agentd's board tools speak — the parent hosts
//	                the REAL PodAutomationHandler over the REAL engine)
//	API → agentd:   the wake worker's REAL boardV1Sender → the REAL pi
//	                adapter → pkg/agent/pi's URL-based transport (the
//	                production in-pod arm — its bridgeSessionClient is
//	                the very machinery the API-side PodTransport drives)
//	                → the bridge's /v1/pi/sessions/{id}/rpc → the
//	                admission's dedupeKey ledger → the fake pi child. The
//	                pod-IP/fixed-port RESOLUTION leg is the one seam
//	                stubbed: a shared host cannot bind the harness port
//	                4096 (this sandbox's own agentd holds the wildcard)
//	                and a fixed-port bind would collide with any sibling
//	                test process — while the PROTOCOL leg (the one
//	                #2257's dedup key threads) stays production code.
//
// This child is everything the agentd arm is on a pi pod, minus the parts
// the parent owns: the REAL mcpHandler (Basic-gated, header-stamping, full
// tool dispatch), the REAL pi bridge (per-session spawn-or-resume, the
// admission's dedupeKey ledger — design 0076 §7.1's seam), and the scripted
// pi fixture child (pi_fake_test.go's TestPiFakeProcess re-exec — the
// charter's anchor #1; its session id rides LLMSAFESPACES_CALLER_SESSION,
// the mcp_session_mesh_pi_test.go shape). The pre-seeded sessions land in
// the bridge's SessionDir so the caller-identity probe resolves them.
//
// Coordination is deliberately boring: env in (E2E_BOARD_WAKE_*), one
// ready.json out ({mcpURL, bridgeURL, fixture}), one stop file in. The
// fixture dir is the PARENT's tempdir, so the pi children's persisted
// transcripts are readable by the parent directly off disk (the
// piMeshPersistBody shape: message.content[].text JSON-decoded — the
// sentinel rides inside a JSON string value).

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// TestBoardSubWakeE2EChild is the server-mode entry point. It no-ops
// (skips) unless E2E_BOARD_WAKE=1 — the flag only the parent sets — so a
// plain `go test ./cmd/workspace-agentd` never starts a server.
func TestBoardSubWakeE2EChild(t *testing.T) {
	if os.Getenv("E2E_BOARD_WAKE") != "1" {
		t.Skip("board-sub e2e child server mode — spawned by the api-side parent (E2E_BOARD_WAKE=1)")
	}
	dir := os.Getenv("E2E_BOARD_WAKE_DIR")
	password := os.Getenv("E2E_BOARD_WAKE_PASSWORD")
	workspace := os.Getenv("E2E_BOARD_WAKE_WORKSPACE")
	apiURL := os.Getenv("E2E_BOARD_WAKE_API_URL")
	tokenFile := os.Getenv("E2E_BOARD_WAKE_TOKEN_FILE")
	sessions := strings.Split(os.Getenv("E2E_BOARD_WAKE_SESSIONS"), ",")
	require.NotEmpty(t, dir, "E2E_BOARD_WAKE_DIR")
	require.NotEmpty(t, password, "E2E_BOARD_WAKE_PASSWORD")
	require.NotEmpty(t, workspace, "E2E_BOARD_WAKE_WORKSPACE")
	require.NotEmpty(t, apiURL, "E2E_BOARD_WAKE_API_URL")
	require.NotEmpty(t, tokenFile, "E2E_BOARD_WAKE_TOKEN_FILE")
	require.NotEmpty(t, sessions, "E2E_BOARD_WAKE_SESSIONS")

	withTestLogger(t)

	// The pi supervisor + bridge (the piSeamFixture composition, verbatim
	// posture): the scripted fixture child, process-per-session, the
	// aggregator the SSE/status surfaces read. The bridge's SessionDir and
	// the fake's PI_FAKE_PERSIST_DIR are ONE dir so the persisted-session
	// truth surfaces in listings (the seam harness's own discipline).
	fixture := filepath.Join(dir, "fixture")
	cfg := piFakeBaseConfig(t, fixture)
	cfg.SessionDir = filepath.Join(fixture, "persist")

	agg := newPiStateAggregator()
	sup := &piSupervisor{
		log:       zap.NewNop(),
		policy:    newProcessPerSessionPolicy(cfg, zap.NewNop(), agg),
		agg:       agg,
		cfg:       cfg,
		pollEvery: time.Hour,
	}
	b := newPiBridge(sup, password)

	// The any-id script: every prompt settles (a delivered wake runs one
	// full turn — agent_start then agent_settled — so the adapter's
	// settle-gated Send completes).
	piFakeWriteFile(filepath.Join(fixture, "script"), "_default.script",
		`{"type":"agent_start"}`+"\n"+`{"type":"agent_settled"}`+"\n")

	// Pre-seed the sessions the parent will act as: the persisted files
	// are the bridge's session-listing truth, so the MCP caller-identity
	// derivation (#2258's probe) resolves every header value to a LIVE
	// session — the shape a real pi pod presents after its sessions exist.
	for _, sid := range sessions {
		sid = strings.TrimSpace(sid)
		if sid == "" {
			continue
		}
		piAuthSessionFile(t, fixture, sid)
	}

	// The pod env the MCP surface and its wire legs read: the harness
	// selection (AGENTD_HARNESS=pi — the seam client speaks the bridge),
	// the automation seam (the parent's automation server is this pod's
	// "platform API" — WORKSPACE_ID + the SA token file the same env the
	// setupBoardSubscriptionEnv battery drives), and the agent address the
	// in-pod clients dial (the bridge itself).
	t.Setenv("AGENTD_HARNESS", "pi")
	t.Setenv("WORKSPACE_ID", workspace)
	t.Setenv("LLMSAFESPACE_API_URL", apiURL)
	t.Setenv("LLMSAFESPACE_BOOTSTRAP_TOKEN_FILE", tokenFile)
	// The caller-identity derivation cache is process-global; the child's
	// is fresh by construction, but the reset keeps the shape identical to
	// the mesh battery's (a stale entry can never mask the probe).
	resetCallerSessionCache()

	// The bridge serves on an EPHEMERAL loopback listener (the production
	// harness port 4096 cannot be bound on a shared host — this sandbox's
	// own agentd holds the wildcard — and a fixed-port bind would collide
	// with any sibling test process; the parent drives the SAME bridge
	// HTTP surface through pkg/agent/pi's URL-based transport, whose
	// sessionClient is the one the production PodTransport drives).
	bridgeSrv := httptest.NewServer(b.handler())
	t.Cleanup(bridgeSrv.Close)

	// The agent address the in-pod clients dial (the seam client's
	// caller-identity probe and the harness-keyed selection): the bridge.
	old := agentAddrAtomic.Load().(string)
	agentAddrAtomic.Store(bridgeSrv.URL)
	t.Cleanup(func() { agentAddrAtomic.Store(old) })

	// THE MCP surface: the real mcpHandler (Basic-gated, the envelope
	// parse, the tools/call dispatch) served over real HTTP so the parent
	// plays the pi session's MCP client — the exact client shape a pi
	// child is (JSON-RPC over HTTP with the connection-scoped
	// X-LLS-Caller-Session header the platform mcp.json renders).
	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mcpHandler(password)(w, r)
	}))
	t.Cleanup(mcpSrv.Close)

	// Readiness: one JSON file the parent polls for.
	ready, err := json.Marshal(map[string]string{
		"mcpURL":    mcpSrv.URL,
		"bridgeURL": bridgeSrv.URL,
		"fixture":   fixture,
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ready.json"), ready, 0o644))

	// Serve until the parent's stop file (bounded: an orphaned child exits
	// on its own; the parent also kills at cleanup).
	stop := filepath.Join(dir, "stop")
	deadline := time.Now().Add(12 * time.Minute)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(stop); err == nil {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
}
