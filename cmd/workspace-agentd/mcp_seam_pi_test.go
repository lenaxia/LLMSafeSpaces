// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// mcp_seam_pi_test.go — the born-red pins for the harness-keyed MCP
// seam client (#2175/#2164 scope 5): session_list, session_read,
// create_session (+ background first-prompt delivery), and
// rename_session round-trip on an AGENTD_HARNESS=pi wiring.
//
// Born-red: against the pre-seam construction
// (opencode.NewLoopbackClient(getAgentAddr()) unconditionally) every
// pin fails — the opencode-shaped routes 404 against the bridge's
// /v1/pi/*-only mux. The pins ride the REAL path: the MCP tool
// function → seamClientWithPassword (the ONE selection point) → the
// pi seam client → the REAL bridge (per-session policy + aggregator)
// → the scripted pi fixture binary (pi_fake_test.go).

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// piSeamFixture stands up the full pi wiring the pins need: the fake
// fixture env, the supervisor with the process-per-session policy, the
// REAL bridge behind Basic auth on a live listener, and the harness
// env + agent addr the selection point reads. Returns the listener
// and the fixture dir (for file-side assertions).
func piSeamFixture(t *testing.T) (srv *httptest.Server, fixture string) {
	t.Helper()
	withTestLogger(t)
	fixture = t.TempDir()
	cfg := piFakeBaseConfig(t, fixture)
	// The fake persists under <ts>_<sid>.jsonl in PERSIST_DIR; the
	// bridge lists its cfg.SessionDir — one dir so the file surfaces
	// (persisted-session truth) reach the listing.
	cfg.SessionDir = filepath.Join(fixture, "persist")

	agg := newPiStateAggregator()
	sup := &piSupervisor{
		log:       zap.NewNop(),
		policy:    newProcessPerSessionPolicy(cfg, zap.NewNop(), agg),
		agg:       agg,
		cfg:       cfg,
		pollEvery: time.Hour,
	}
	b := newPiBridge(sup, "seam-pin-pw")
	srv = httptest.NewServer(b.handler())
	t.Cleanup(srv.Close)

	// The any-id script: the fake emits start+settle for every prompt
	// (the minted ids are unknown to the test up front).
	piFakeWriteFile(filepath.Join(fixture, "script"), "_default.script",
		`{"type":"agent_start"}`+"\n"+
			`{"type":"agent_settled"}`+"\n")

	t.Setenv("AGENTD_HARNESS", "pi")
	old := agentAddrAtomic.Load().(string)
	agentAddrAtomic.Store(srv.URL)
	t.Cleanup(func() { agentAddrAtomic.Store(old) })

	// Same reset as TestMCPSessionList_HappyPath: the default listing
	// path filters the archived set; a stale seeded cache from an
	// earlier test must not bleed in.
	archivedSetCacheMu.Lock()
	archivedSetCacheVal, archivedSetCacheAt, archivedSetCacheFetchedAt = nil, time.Time{}, time.Time{}
	archivedSetCacheMu.Unlock()
	return srv, fixture
}

// piSeamWriteSessionFile writes one persisted pi session (the
// file-driven truth the read/list pins assert against).
func piSeamWriteSessionFile(t *testing.T, fixture, sid, title, userText, assistantText string) {
	t.Helper()
	body := fmt.Sprintf(
		`{"type":"session","id":%q,"timestamp":"2026-12-05T00:00:00Z"}`+"\n"+
			`{"type":"session_info","id":"si1","name":%q}`+"\n"+
			`{"type":"message","id":"m1","parent":null,"timestamp":"2026-12-05T00:00:01Z","message":{"role":"user","content":[{"type":"text","text":%q}]}}`+"\n"+
			`{"type":"message","id":"m2","parentId":"m1","timestamp":"2026-12-05T00:00:02Z","message":{"role":"assistant","content":[{"type":"text","text":%q}]}}`+"\n",
		sid, title, userText, assistantText)
	piFakeWriteFile(filepath.Join(fixture, "persist"), "20251205T000000_"+sid+".jsonl", body)
}

func TestMCPSessionList_PiHarness_RoundTrip(t *testing.T) {
	srv, fixture := piSeamFixture(t)
	piSeamWriteSessionFile(t, fixture, "pinlist1", "Pin List Title", "hello from pin", "pin reply back")

	body, err := mcpSessionList(context.Background(), "seam-pin-pw", false)
	require.NoError(t, err, "session_list must round-trip through the pi seam (was: opencode 404 at the bridge)")
	require.Contains(t, body, "pinlist1", "the persisted pi session must be listed")
	require.Contains(t, body, "Pin List Title", "the session_info name must surface as the title")
	_ = srv
}

func TestMCPSessionRead_PiHarness_RoundTrip(t *testing.T) {
	srv, fixture := piSeamFixture(t)
	piSeamWriteSessionFile(t, fixture, "pinread1", "Pin Read Title", "hello from pin read", "the pin read reply")

	body, err := mcpSessionRead(context.Background(), "seam-pin-pw", "pinread1", 0)
	require.NoError(t, err, "session_read must round-trip through the pi seam (was: opencode 404 at the bridge)")
	require.Contains(t, body, "hello from pin read", "the user turn must cross")
	require.Contains(t, body, "the pin read reply", "the assistant turn must cross")
	_ = srv
}

func TestMCPCreateSession_PiHarness_RoundTrip(t *testing.T) {
	srv, fixture := piSeamFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	out, err := mcpCreateSession(ctx, "seam-pin-pw", "the first prompt text", "Pin Create Title", false, "")
	require.NoError(t, err, "create_session must round-trip through the pi seam (was: opencode 404 at the bridge)")

	var res struct {
		Status    string `json:"status"`
		SessionID string `json:"session_id"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &res))
	require.Equal(t, "created", res.Status)
	require.NotEmpty(t, res.SessionID, "the harness id must emit (no platform API in tests → the degraded phrase path)")

	// The child booted (pinned to the minted id).
	_, statErr := os.Stat(filepath.Join(fixture, "boot", res.SessionID+".boot"))
	require.NoError(t, statErr, "the bridge must have spawned the fixture child")

	// The background first-prompt DELIVERED: the child's command log
	// records the prompt (bounded wait — the delivery is asynchronous
	// by design, "delivering_in_background").
	require.Eventually(t, func() bool {
		for _, l := range piFakeLines(filepath.Join(fixture, "cmds", res.SessionID+".cmds")) {
			if strings.HasPrefix(l, "prompt") {
				return true
			}
		}
		return false
	}, 10*time.Second, 50*time.Millisecond, "the first prompt must reach the pinned child")
	_ = srv
}

func TestMCPRenameSession_PiHarness_RoundTrip(t *testing.T) {
	srv, fixture := piSeamFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	out, err := mcpCreateSession(ctx, "seam-pin-pw", "the rename carrier prompt", "Before Title", false, "")
	require.NoError(t, err)
	var created struct {
		SessionID string `json:"session_id"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &created))
	require.NotEmpty(t, created.SessionID)

	// The carrier's persisted file exists once the first prompt lands.
	require.Eventually(t, func() bool {
		matches, _ := filepath.Glob(filepath.Join(fixture, "persist", "*_"+created.SessionID+".jsonl"))
		return len(matches) > 0
	}, 10*time.Second, 50*time.Millisecond, "the carrier session must persist before rename")

	out, err = mcpRenameSession(ctx, "seam-pin-pw", created.SessionID, "After Title")
	require.NoError(t, err, "rename_session must round-trip through the pi seam (was: opencode 404 at the bridge)")
	require.Contains(t, out, "renamed")
	require.Contains(t, out, "After Title")

	// set_session_name reached the pinned child...
	require.Eventually(t, func() bool {
		for _, l := range piFakeLines(filepath.Join(fixture, "cmds", created.SessionID+".cmds")) {
			if strings.HasPrefix(l, "set_session_name") {
				return true
			}
		}
		return false
	}, 10*time.Second, 50*time.Millisecond, "set_session_name must reach the pinned child")

	// ...and the new name SURFACES in the listing (the session_info
	// entry lands in the persisted file — real-pi behavior).
	require.Eventually(t, func() bool {
		body, err := mcpSessionList(context.Background(), "seam-pin-pw", false)
		return err == nil && strings.Contains(body, "After Title")
	}, 10*time.Second, 50*time.Millisecond, "the renamed title must surface in session_list")
	_ = srv
}
