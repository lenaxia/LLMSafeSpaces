// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// session_status_vocab_test.go — issue #2151 lane 6, pin P-D9 (the
// phase-1 state audit finding D9): ONE busy answer per raw
// /session/status value on every agentd surface that classifies one —
// the statusz registry floor, MCP session_metadata's busy flag, and
// the 0073 presence row's state mapping. The mapping itself is the
// artifact under test: every row of the expected table is asserted
// against all three surfaces at once, so a raw status value cannot
// answer differently on two surfaces (the finding's shape: a harness
// session in `error` read BUSY on the statusz floor and NOT-busy on
// session_metadata — two agentd surfaces, opposite answers for one
// session).
//
// Born red on the pre-lane base: the floor counted
// busy/retry/error/compacting as live (session_tracker.go
// registrySaysBusy), session_metadata counted busy/retry only
// (mcp_tools.go), and the pi presence row counted busy only
// (board_presence_publisher.go) — the error and compacting rows fail
// the floor∥metadata agreement, and retry/error/compacting fail the
// presence agreement.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	opencode "github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// d9Expected is the lane-6 mapping decision, stated as the pin's own
// table (the implementation table must match it exactly — see
// TestPin_D9_VocabularyTableContent). A raw status value is live turn
// activity iff the harness has NOT declared the turn ended: only
// "idle" declares a turn ended; busy (streaming), retry (backoff
// inside a running turn), error (a turn tearing down — the #1722 wire
// observation: the abort's clear burst is session.error THEN
// session.status idle, so error is pre-idle, not post-turn), and
// compacting (a compaction turn is a turn) all mean a turn is in
// flight. "running" is the 2.x active map's presence word (GET
// /api/session/active entries; the seam renders it verbatim). A value
// the table does not know is never busy evidence.
var d9Expected = []struct {
	status   string
	liveTurn bool
}{
	{"busy", true},
	{"running", true}, // the 2.x presence word (GET /api/session/active)
	{"retry", true},
	{"error", true},
	{"compacting", true},
	{"idle", false},
	{"wire-drift-unknown", false},
}

// TestPin_D9_OneBusyAnswerPerStatusValue is P-D9: for every raw
// /session/status value, the statusz registry floor, MCP
// session_metadata's busy flag, and the presence row's state mapping
// produce ONE answer. Each leg drives its production surface (the
// cachedState render behind /v1/statusz, the real mcpSessionMetadata
// tool against a fake harness, and the pi leg's piPresenceTickOnce
// publication) — no leg reads the shared table directly, so a surface
// that stops consuming the table fails here even if the table itself
// stays correct.
//
// The 2.x opencode wire is presence-only (absence = idle): the idle row
// is served ABSENT, every other row PRESENT carrying its word. The
// unknown-word row is pinned on the raw-word surfaces only (the presence
// row and the table): the statusz floor reads presence alone, so an
// unknown word that is present on the active map is a live turn there.
func TestPin_D9_OneBusyAnswerPerStatusValue(t *testing.T) {
	for _, tc := range d9Expected {
		t.Run(tc.status, func(t *testing.T) {
			presenceBusy := d9PresenceRowAnswer(t, tc.status) == sessionstate.PresenceStateMidTurn
			if tc.status != "wire-drift-unknown" {
				floor := d9StatuszFloorAnswer(t, tc.status)
				assert.Equal(t, tc.liveTurn, floor,
					"P-D9 statusz registry floor: %q must answer live-turn=%v", tc.status, tc.liveTurn)
			}
			metadata := d9SessionMetadataBusyAnswer(t, tc.status)
			assert.Equal(t, tc.liveTurn, metadata,
				"P-D9 MCP session_metadata busy: %q must answer live-turn=%v", tc.status, tc.liveTurn)
			assert.Equal(t, tc.liveTurn, presenceBusy,
				"P-D9 presence row state: %q must map to mid_turn=%v (else idle)", tc.status, tc.liveTurn)
		})
	}
}

// TestPin_D9_MCPBusySitesFollowTheTable (review round 1, the
// test-integrity finding): the four NON-metadata MCP busy
// classifications follow the table too — resolveCallerSession (the
// degraded-pod delete self-guard), resolveSingleBusySession (the
// omitted-id default), mcpCompact's busy path, and send_message's
// delivery label. Every LIVE row of the table drives each site
// through the real tool paths against the fake harness; a revert to
// busy/retry-only at any one of them fails its row here — the exact
// D9 two-surface divergence (session_metadata says an erroring
// session is live while mcpCompact compacts it inline against a
// tearing-down turn) can no longer return silently.
func TestPin_D9_MCPBusySitesFollowTheTable(t *testing.T) {
	for _, st := range []string{"busy", "running", "retry", "error", "compacting"} {
		t.Run(st, func(t *testing.T) {
			f := newFakeAgent()
			s1 := f.newSession("d9-" + st)
			caller := f.newSession("caller")
			withAgentServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/api/session/active" {
					fmt.Fprintf(w, `{"data":{"%s":{"type":%q}}}`, s1, st)
					return
				}
				f.handler(t)(w, r)
			})

			// The degraded-pod self-guard: exactly one live-turn session
			// resolves as the caller.
			assert.Equal(t, s1, resolveCallerSession(context.Background(), mcpTestPassword, ""),
				"resolveCallerSession must count a %q session as the single busy one", st)

			// The omitted-id default: the live-turn session resolves.
			resolved, err := resolveSingleBusySession(context.Background(), seamClientWithPassword(mcpTestPassword))
			require.NoError(t, err)
			assert.Equal(t, s1, resolved,
				"resolveSingleBusySession must resolve the %q session", st)

			// compact's busy path: the live-turn target detaches.
			out, err := mcpCompact(context.Background(), mcpTestPassword, s1, "")
			require.NoError(t, err)
			assert.Contains(t, out, "scheduled",
				"mcpCompact must take the detached (run-at-boundary) path for a %q session", st)
			// Join the detached summarize before the stub closes.
			require.Eventually(t, func() bool { return f.lastSummary(s1) != nil },
				7*time.Second, 25*time.Millisecond, "detached summarize must complete before test end")

			// send_message's label: delivery waits for the live turn.
			out, err = mcpSendMessage(context.Background(), mcpTestPassword, s1, "d9 pin", caller)
			require.NoError(t, err)
			assert.Contains(t, out, "delivering_after_current_turn",
				"mcpSendMessage must label a %q target delivering_after_current_turn", st)
			// Join the detached delivery before the stub closes.
			require.Eventually(t, func() bool { return len(f.sentFor(s1)) == 1 },
				7*time.Second, 25*time.Millisecond, "detached delivery must fire")
			f.awaitMsgDone(t, s1, 1)
		})
	}
}

// TestPin_D9_VocabularyTableContent pins the mapping decision itself:
// the implementation table's content must be exactly the expected set —
// no silent row additions, removals, or answer flips (the answers ARE
// the lane's ruling; changing one is a decision, made here in the
// open, not a drive-by edit in a consumer).
func TestPin_D9_VocabularyTableContent(t *testing.T) {
	expected := map[string]sessionStatusClass{}
	for _, tc := range d9Expected {
		if tc.status == "wire-drift-unknown" {
			continue // the not-a-row case: unknown values classify not-busy
		}
		expected[tc.status] = sessionStatusClass{liveTurn: tc.liveTurn}
	}
	assert.Equal(t, expected, sessionStatusTable,
		"the lane-6 table must hold exactly the P-D9 mapping (one row per harness status, one answer per row)")

	for _, tc := range d9Expected {
		assert.Equal(t, tc.liveTurn, sessionStatusSaysBusy(tc.status),
			"sessionStatusSaysBusy(%q) must answer the table (unknown values: never busy)", tc.status)
	}
}

// d9StatuszFloorAnswer drives the exact composition behind /v1/statusz
// (the registry_floor_test.go repro shape): one session whose live
// registry entry holds the status under test, a blind tracker, and no
// authority — the rendered busy comes from the registry floor alone.
func d9StatuszFloorAnswer(t *testing.T, status string) bool {
	t.Helper()
	client, _ := newRegistryFloorTestClient(t,
		map[string]string{"s1": status},
		"s1")
	tracker := newSessionStatusTracker()

	cache := &providerCache{}
	_, _, sessions, _ := cachedState(context.Background(), client, cache, tracker, nil)
	require.NotEmpty(t, sessions)
	return sessions[0].Status == "busy"
}

// d9SessionMetadataBusyAnswer drives the real mcpSessionMetadata tool
// against the fake harness with the status under test served on the 2.x
// active map (GET /api/session/active; "idle" = absent) — the tool's
// busy field is the MCP surface's answer.
func d9SessionMetadataBusyAnswer(t *testing.T, status string) bool {
	t.Helper()
	f := newFakeAgent()
	s1 := f.newSession("d9")
	withAgentServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/session/active" {
			if status == "idle" {
				_, _ = w.Write([]byte(`{"data":{}}`))
				return
			}
			fmt.Fprintf(w, `{"data":{"%s":{"type":%q}}}`, s1, status)
			return
		}
		f.handler(t)(w, r)
	})
	t.Setenv("WORKSPACE_ID", "ws-d9")

	out, err := mcpSessionMetadata(context.Background(), mcpTestPassword, "", "", true, false)
	require.NoError(t, err)
	var res struct {
		Sessions []struct {
			ID   string `json:"session_id"`
			Busy bool   `json:"busy"`
		} `json:"sessions"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &res))
	require.Len(t, res.Sessions, 1, "one session must render: %s", out)
	return res.Sessions[0].Busy
}

// d9PresenceRowAnswer drives the pi leg's publication
// (piPresenceTickOnce) with one session carrying the status under
// test in the statusz parity state, the sink's transport pointed at a
// capturing fake — the published row's State is the presence
// surface's answer (mid_turn = live turn, idle = not).
func d9PresenceRowAnswer(t *testing.T, status string) sessionstate.PresenceState {
	t.Helper()
	var wire presenceWireBody
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &wire)
		_ = json.NewEncoder(w).Encode(map[string]string{})
	}))
	t.Cleanup(srv.Close)
	sink := &platformPresenceSink{
		client:       opencode.NewLoopbackClient(srv.URL, ""),
		resolveToken: func() (string, error) { return "d9-token", nil },
		workspaceID:  "ws-d9",
		instance:     "d9",
		harness:      "pi",
	}
	poller := &harnessStatusPoller{store: &harnessStatusStore{}}
	poller.store.store(harnessStatusSnapshot{
		Sessions: []agentd.SessionInfo{{ID: "s1", Status: status}},
		BusyAges: map[string]int{},
	})
	piPresenceTickOnce(context.Background(), poller, sink)
	require.Len(t, wire.Rows, 1, "one row must publish: %+v", wire)
	return sessionstate.PresenceState(wire.Rows[0].State)
}
