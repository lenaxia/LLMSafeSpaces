// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// harness_zombie_sweep_test.go — #2151 lane 7 pins.
//
// P-D2 (the #2151 born-red class, phase-1 audit finding D2): a
// running-state part whose owning session the live registry proves
// idle MUST settle to a terminal state in the harness store, and a
// part whose session the registry shows live must NEVER be touched.
//
// The fake harness models the wire contracts the sweep rides
// (live-verified on 1.18.35): GET /session (list), GET /session/status
// (the live-turn registry — only sessions with active turns appear),
// GET /session/:sid/message?limit=&before= (pages newest-window-first,
// oldest-first within the page, X-Next-Cursor = the window's oldest
// message id, `before` = strictly-older-than), GET /session/:sid/
// message/:mid (the single-message re-read), and PATCH /session/:sid/
// message/:mid/part/:pid (the store write path — updates the row and
// records the body).

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agent "github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// fakeZombieHarness is the sweep's harness double: an in-memory store
// of sessions/messages/parts speaking the five routes the sweep uses,
// with failure injectors for the STRICT-semantics pins.
type fakeZombieHarness struct {
	mu       sync.Mutex
	sessions []string
	// messages is per-session, CHRONOLOGICAL (index 0 = oldest).
	messages map[string][]fakeMessage
	// registry is the live-turn registry (opencode reports only
	// sessions with ACTIVE turns — an idle session is absent).
	registry map[string]string
	// active is the 2.x active map (GET /api/session/active —
	// presence-only: a session present is running, absent = idle; the
	// portRoutes replacement for the registry route).
	active map[string]string
	// activeStatus injects /api/session/active failures (0 = ok).
	activeStatus int
	// registryStatus / listStatus / patchStatus inject endpoint
	// failures (0 = ok).
	registryStatus int
	listStatus     int
	patchStatus    int
	// listRequests records the limit of each GET /session (the
	// enumeration growth/cap pins read the actual sequence).
	listRequests []int
	// statusRequests counts GET /session/status hits (the pi-gate pin:
	// under AGENTD_HARNESS=pi the sweep must attempt the registry
	// exactly zero times; the V2-dispatch pin: a 2.x-pinned seam must
	// read the active map instead, zero V1 status hits).
	statusRequests int
	// activeRequests counts GET /api/session/active hits (the V2
	// dispatch pin's positive leg).
	activeRequests int
	// v1ServesHTML is the oc 2.4.5 truth: the V1 routes are dead on a
	// 2.x server and its SPA catch-all answers them with 200 +
	// index.html (#2392's live decode error, "invalid character '<'").
	// When true, /session and /session/status serve that page.
	v1ServesHTML bool
	// apiListServesHTML breaks the 2.x LIST arm the same way (200 +
	// HTML on /api/session — the abort pin's failure injection).
	apiListServesHTML bool
	// apiListRequests counts GET /api/session hits (the 2.x list
	// walk's positive pin).
	apiListRequests int
	// apiMessageRequests counts GET /api/session/{sid}/message hits
	// (the 2.x per-session walk's positive pin).
	apiMessageRequests int
	// apiListPageSize splits /api/session into cursor pages of this
	// size (0 = one page). The 2.x envelope's cursor.next is the
	// observable exhaustion signal the walk terminates on.
	apiListPageSize int
	// apiListAmbiguousPage serves the LYING shape on /api/session:
	// empty data with a non-empty cursor.next — a page that claims
	// more rows while delivering none. The guard's pin.
	apiListAmbiguousPage bool
	// flipOnRead simulates the harness settling a part between the
	// sweep's page walk and its single-message re-read (partID → the
	// terminal state the re-read must report instead).
	flipOnRead map[string]map[string]any

	patches []recordedPatch
	srv     *httptest.Server
}

type fakeMessage struct {
	ID    string
	Parts []map[string]any
}

type recordedPatch struct {
	sessionID string
	messageID string
	partID    string
	body      map[string]any
}

func newFakeZombieHarness(t *testing.T) *fakeZombieHarness {
	t.Helper()
	f := &fakeZombieHarness{
		messages: map[string][]fakeMessage{},
		registry: map[string]string{},
		active:   map[string]string{},
	}
	orig := agentAddrAtomic.Load().(string)
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	agentAddrAtomic.Store(f.srv.URL)
	t.Cleanup(func() {
		agentAddrAtomic.Store(orig)
		f.srv.Close()
	})
	return f
}

// serve is the route table (method-aware; the sweep's five verbs).
func (f *fakeZombieHarness) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rest := strings.TrimPrefix(r.URL.Path, "/")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/session":
		if f.v1ServesHTML {
			// The live 2.4.5 shape: 200 + the SPA page on dead V1
			// routes — the decode-error class, not a status error.
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<html><body>opencode 2.x</body></html>"))
			return
		}
		if f.listStatus != 0 {
			w.WriteHeader(f.listStatus)
			return
		}
		// Honor the limit param: the real endpoint's silent page cap is
		// exactly what the enumeration's growth logic exists for, so
		// the fake must be able to return a FULL page (len == limit)
		// for the growth to be exercised at all.
		limit := len(f.sessions)
		if l := r.URL.Query().Get("limit"); l != "" {
			if n, err := strconv.Atoi(l); err == nil && n >= 0 {
				limit = n
			}
		}
		f.listRequests = append(f.listRequests, limit)
		if limit > len(f.sessions) {
			limit = len(f.sessions)
		}
		out := make([]map[string]any, limit)
		for i := 0; i < limit; i++ {
			out[i] = map[string]any{"id": f.sessions[i]}
		}
		writeZombieJSON(w, out)

	case r.Method == http.MethodGet && r.URL.Path == "/session/status":
		if f.v1ServesHTML {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<html><body>opencode 2.x</body></html>"))
			return
		}
		f.statusRequests++
		if f.registryStatus != 0 {
			w.WriteHeader(f.registryStatus)
			return
		}
		out := map[string]any{}
		for id, typ := range f.registry {
			out[id] = map[string]any{"type": typ}
		}
		writeZombieJSON(w, out)

	case r.Method == http.MethodGet && r.URL.Path == "/api/session/active":
		// The 2.x busy truth (the portRoutes row for /session/status →
		// /api/session/active): {data: {sesID: {type: running}}} —
		// presence-only, only running sessions appear.
		f.activeRequests++
		if f.activeStatus != 0 {
			w.WriteHeader(f.activeStatus)
			return
		}
		active := map[string]any{}
		for id, typ := range f.active {
			active[id] = map[string]any{"type": typ}
		}
		writeZombieJSON(w, map[string]any{"data": active})

	case r.Method == http.MethodGet && r.URL.Path == "/api/session":
		// The 2.x LIST arm (#2392): the {data, cursor} envelope —
		// cursor.next is the observable exhaustion signal; the fake
		// pages f.sessions in apiListPageSize slices with the cursor
		// carrying the next start index (opaque to the caller).
		f.apiListRequests++
		if f.apiListServesHTML {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<html><body>opencode 2.x</body></html>"))
			return
		}
		if f.apiListAmbiguousPage {
			// The lying page: no rows, but a cursor that claims more.
			writeZombieJSON(w, map[string]any{"data": []map[string]any{}, "cursor": map[string]any{"next": "spin"}})
			return
		}
		start := 0
		if c := r.URL.Query().Get("cursor"); c != "" {
			if n, err := strconv.Atoi(c); err == nil && n >= 0 {
				start = n
			}
		}
		end := len(f.sessions)
		if f.apiListPageSize > 0 && start+f.apiListPageSize < end {
			end = start + f.apiListPageSize
		}
		page := make([]map[string]any, 0, end-start)
		for i := start; i < end; i++ {
			page = append(page, map[string]any{"id": f.sessions[i]})
		}
		next := ""
		if end < len(f.sessions) {
			next = strconv.Itoa(end)
		}
		writeZombieJSON(w, map[string]any{"data": page, "cursor": map[string]any{"next": next}})

	case r.Method == http.MethodGet && isMessageListPath(rest):
		if f.v1ServesHTML {
			// The 2.x truth (#2392 r1): the V1 message route is dead —
			// the SPA catch-all answers 200 + HTML.
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<html><body>opencode 2.x</body></html>"))
			return
		}
		sid := pathSegment(rest, 1)
		msgs := f.messages[sid]
		limit := 50
		if l := r.URL.Query().Get("limit"); l != "" {
			if n, err := strconv.Atoi(l); err == nil {
				limit = n
			}
		}
		before := r.URL.Query().Get("before")
		start := len(msgs)
		if before != "" {
			for i := len(msgs) - 1; i >= 0; i-- {
				if msgs[i].ID == before {
					start = i
					break
				}
			}
		}
		lo := start - limit
		if lo < 0 {
			lo = 0
		}
		page := msgs[lo:start]
		if len(page) > 0 {
			w.Header().Set("X-Next-Cursor", page[0].ID)
		}
		writeZombieJSON(w, renderMessages(page))

	case r.Method == http.MethodGet && isSingleMessagePath(rest):
		if f.v1ServesHTML {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<html><body>opencode 2.x</body></html>"))
			return
		}
		sid, mid := rest2(rest)
		for _, m := range f.messages[sid] {
			if m.ID != mid {
				continue
			}
			for pi, p := range m.Parts {
				if term, flip := f.flipOnRead[p["id"].(string)]; flip {
					m.Parts[pi]["state"] = term
				}
			}
			writeZombieJSON(w, renderMessage(m))
			return
		}
		w.WriteHeader(http.StatusNotFound)

	case r.Method == http.MethodPatch && isPartPath(rest):
		if f.v1ServesHTML {
			// The 2.x truth: the V1 part route is DEAD (no 2.x equivalent
			// exists — the portRoutes no-equivalent row); a 2.x server
			// refuses unknown non-GET routes. The sweep counts
			// patch_failed — the LOUD honest outcome.
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"message":"not found"}}`))
			return
		}
		if f.patchStatus != 0 {
			w.WriteHeader(f.patchStatus)
			return
		}
		sid, mid, pid := rest3(rest)
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if pid != body["id"] || mid != body["messageID"] || sid != body["sessionID"] {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		for mi, m := range f.messages[sid] {
			if m.ID != mid {
				continue
			}
			for pi, p := range m.Parts {
				if p["id"] != pid {
					continue
				}
				state, _ := body["state"].(map[string]any)
				f.messages[sid][mi].Parts[pi]["state"] = state
				f.patches = append(f.patches, recordedPatch{
					sessionID: sid, messageID: mid, partID: pid, body: body,
				})
				writeZombieJSON(w, renderMessage(m))
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)

	case r.Method == http.MethodGet && isAPIMessageListPath(r.URL.Path):
		// The 2.x message list (#2392 r1): {data: [rows], cursor} —
		// rows carry parts under `content` (the part-level time.created
		// is the age witness; the state carries no time).
		sid := apiSessionSegment(r.URL.Path, "message")
		f.apiMessageRequests++
		msgs := f.messages[sid]
		limit := len(msgs)
		if l := r.URL.Query().Get("limit"); l != "" {
			if n, err := strconv.Atoi(l); err == nil && n >= 0 {
				limit = n
			}
		}
		start := 0
		if c := r.URL.Query().Get("cursor"); c != "" {
			if n, err := strconv.Atoi(c); err == nil && n >= 0 {
				start = n
			}
		}
		end := start + limit
		if end > len(msgs) {
			end = len(msgs)
		}
		rows := make([]map[string]any, 0, end-start)
		for i := start; i < end; i++ {
			rows = append(rows, renderMessageV2(msgs[i]))
		}
		next := ""
		if end < len(msgs) {
			next = strconv.Itoa(end)
		}
		writeZombieJSON(w, map[string]any{"data": rows, "cursor": map[string]any{"next": next}})

	case r.Method == http.MethodGet && isAPISingleMessagePath(r.URL.Path):
		// The 2.x single-message read: {data: row} — the settle
		// re-read's fresh-state arm.
		sid := apiSessionSegment(r.URL.Path, "message")
		mid := apiMessageIDSegment(r.URL.Path)
		for _, m := range f.messages[sid] {
			if m.ID == mid {
				writeZombieJSON(w, map[string]any{"data": renderMessageV2(m)})
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)

	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// isAPIMessageListPath: /api/session/{sid}/message.
func isAPIMessageListPath(path string) bool {
	segs := strings.Split(strings.TrimPrefix(path, "/"), "/")
	return len(segs) == 4 && segs[0] == "api" && segs[1] == "session" && segs[3] == "message"
}

// isAPISingleMessagePath: /api/session/{sid}/message/{mid}.
func isAPISingleMessagePath(path string) bool {
	segs := strings.Split(strings.TrimPrefix(path, "/"), "/")
	return len(segs) == 5 && segs[0] == "api" && segs[1] == "session" && segs[3] == "message"
}

// apiSessionSegment returns the {sid} of an /api/session/{sid}/... path.
func apiSessionSegment(path, after string) string {
	segs := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(segs) >= 3 {
		return segs[2]
	}
	return ""
}

// apiMessageIDSegment returns the {mid} of /api/session/{sid}/message/{mid}.
func apiMessageIDSegment(path string) string {
	segs := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(segs) >= 5 {
		return segs[4]
	}
	return ""
}

// renderMessageV2 renders one fake message as a 2.x row: the parts
// move under `content`, the V1 part's tool name becomes `name`, the
// state's time moves to the part-level time.created (the 2.x state
// carries no timestamps).
func renderMessageV2(m fakeMessage) map[string]any {
	content := make([]map[string]any, 0, len(m.Parts))
	for _, p := range m.Parts {
		c := map[string]any{
			"type": p["type"],
			"id":   p["id"],
		}
		if tool, ok := p["tool"].(string); ok {
			c["name"] = tool
		}
		if state, ok := p["state"].(map[string]any); ok {
			st := map[string]any{"status": state["status"]}
			if input, ok := state["input"]; ok {
				st["input"] = input
			}
			c["state"] = st
			if tm, ok := state["time"].(map[string]any); ok {
				if start, ok := tm["start"]; ok {
					c["time"] = map[string]any{"created": start}
				}
			}
		}
		content = append(content, c)
	}
	return map[string]any{"id": m.ID, "content": content}
}

func writeZombieJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func renderMessages(ms []fakeMessage) []map[string]any {
	out := make([]map[string]any, len(ms))
	for i, m := range ms {
		out[i] = renderMessage(m)
	}
	return out
}

func renderMessage(m fakeMessage) map[string]any {
	parts := make([]map[string]any, len(m.Parts))
	copy(parts, m.Parts)
	return map[string]any{"info": map[string]any{"id": m.ID}, "parts": parts}
}

// --- route shape helpers -------------------------------------------------

// isMessageListPath: /session/{sid}/message.
func isMessageListPath(rest string) bool {
	segs := strings.Split(rest, "/")
	return len(segs) == 3 && segs[0] == "session" && segs[2] == "message"
}

// isSingleMessagePath: /session/{sid}/message/{mid}.
func isSingleMessagePath(rest string) bool {
	segs := strings.Split(rest, "/")
	return len(segs) == 4 && segs[0] == "session" && segs[2] == "message"
}

// isPartPath: /session/{sid}/message/{mid}/part/{pid}.
func isPartPath(rest string) bool {
	segs := strings.Split(rest, "/")
	return len(segs) == 6 && segs[0] == "session" && segs[2] == "message" && segs[4] == "part"
}

func pathSegment(rest string, i int) string {
	segs := strings.Split(rest, "/")
	if i < len(segs) {
		return segs[i]
	}
	return ""
}

func rest2(rest string) (string, string) {
	segs := strings.Split(rest, "/")
	return segs[1], segs[3]
}

func rest3(rest string) (string, string, string) {
	segs := strings.Split(rest, "/")
	return segs[1], segs[3], segs[5]
}

// --- store helpers -------------------------------------------------------

// addRunningToolPart injects a running-state tool part into sessionID
// as a new message (started at `started`), followed by extraMsgsAfter
// filler messages (a session that continued after the crashed turn).
func (f *fakeZombieHarness) addRunningToolPart(sessionID, partID string, started time.Time, extraMsgsAfter int) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	mid := "msg_" + strings.TrimPrefix(partID, "prt_")
	msg := fakeMessage{ID: mid, Parts: []map[string]any{{
		"type": "tool", "id": partID, "sessionID": sessionID, "messageID": mid,
		"tool": "bash", "callID": "call_" + partID,
		"state": map[string]any{
			"status": "running",
			"input":  map[string]any{"command": "echo stuck"},
			"time":   map[string]any{"start": started.UnixMilli()},
		},
	}}}
	f.messages[sessionID] = append(f.messages[sessionID], msg)
	for i := 0; i < extraMsgsAfter; i++ {
		fillerID := fmt.Sprintf("msg_filler_%s_%d", sessionID, i)
		f.messages[sessionID] = append(f.messages[sessionID], fakeMessage{
			ID: fillerID,
			Parts: []map[string]any{{
				"type": "text", "id": fmt.Sprintf("prt_filler_%d", i),
				"sessionID": sessionID, "messageID": fillerID, "text": "later turn message",
			}},
		})
	}
	return mid
}

// partState returns the live state map for one part (fresh-read truth).
func (f *fakeZombieHarness) partState(sessionID, partID string) (map[string]any, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range f.messages[sessionID] {
		for _, p := range m.Parts {
			if p["id"] == partID {
				st, _ := p["state"].(map[string]any)
				return st, true
			}
		}
	}
	return nil, false
}

// patchBodies returns the recorded PATCH bodies for one part.
func (f *fakeZombieHarness) patchCount(sessionID, partID string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, p := range f.patches {
		if p.sessionID == sessionID && p.partID == partID {
			n++
		}
	}
	return n
}

// requestedListLimits returns the limit sequence the sweep's
// enumeration actually requested (the growth/cap pins).
func (f *fakeZombieHarness) requestedListLimits() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]int(nil), f.listRequests...)
}

// zombieMetricDelta reads one parts-counter child before/after a sweep
// for order-robust assertions (the promauto registry is package-global).
func zombiePartDelta(t *testing.T, disposition string, fn func()) float64 {
	t.Helper()
	before := testutil.ToFloat64(zombieSweepMetrics.parts.WithLabelValues(disposition))
	fn()
	return testutil.ToFloat64(zombieSweepMetrics.parts.WithLabelValues(disposition)) - before
}

// --- the sweeper under test ----------------------------------------------

// newTestSweeper builds the sweeper with the PRODUCTION seam resolution
// (zombieSweepNewSeam — the ONE selection point, unpinned = the V1 wire
// path). Every pre-existing test below is therefore the V1 parity pin:
// the sweep's liveness consult now routes through the seam and the
// suite's behavior is unchanged — same routes, same verdicts, same
// settles (LEG 3's byte-identical V1 arm).
func newTestSweeper() *harnessZombieSweeper {
	return &harnessZombieSweeper{
		client:  &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 5 * time.Second}},
		newSeam: zombieSweepNewSeam,
		now:     time.Now,
	}
}

// TestZombieSweepSettlesIdleZombie_NeverTouchesLiveTurn is the P-D2
// pin: the idle-registry session's stuck-running part settles to a
// terminal state IN THE STORE (verified by a fresh read), and the
// busy-registry session's running part is never written.
func TestZombieSweepSettlesIdleZombie_NeverTouchesLiveTurn(t *testing.T) {
	f := newFakeZombieHarness(t)
	f.sessions = []string{"ses_idle", "ses_busy"}
	f.registry = map[string]string{"ses_busy": "busy"}

	oldStart := time.Now().Add(-3 * time.Hour)
	zombieID := "prt_idle_zombie"
	f.addRunningToolPart("ses_idle", zombieID, oldStart, 0)
	liveID := "prt_busy_live"
	f.addRunningToolPart("ses_busy", liveID, oldStart, 0)

	var reached bool
	settledDelta := zombiePartDelta(t, "settled", func() {
		reached = newTestSweeper().sweepOnce(context.Background(), "test")
	})
	require.True(t, reached, "harness was reachable — the sweep must complete")
	assert.Equal(t, 1.0, settledDelta, "one settle is counted")

	// The idle session's zombie settled, in the store, via ONE write.
	assert.Equal(t, 1, f.patchCount("ses_idle", zombieID),
		"the idle session's stuck-running part is written exactly once")
	st, ok := f.partState("ses_idle", zombieID)
	require.True(t, ok, "part still present after the sweep")
	assert.Equal(t, "error", st["status"], "the part settles to a terminal state")
	assert.Equal(t, session.ToolAbortReasonHarnessRestart, st["error"],
		"the terminal reason is the shared harness-restart vocabulary")
	timeMap, isMap := st["time"].(map[string]any)
	require.True(t, isMap, "the terminal state carries a time map")
	assert.InDelta(t, oldStart.UnixMilli(), timeMap["start"], 0.5,
		"the original start is preserved (JSON number)")
	assert.Greater(t, timeMap["end"], float64(0), "the end stamp is a real timestamp")
	assert.Greater(t, timeMap["end"], timeMap["start"], "the end stamp is after the start")
	input, _ := st["input"].(map[string]any)
	assert.Equal(t, "echo stuck", input["command"], "the input payload is preserved verbatim")

	// The busy session's part is untouched — never a write, still running.
	assert.Equal(t, 0, f.patchCount("ses_busy", liveID),
		"a session the registry shows live is never written")
	stBusy, ok := f.partState("ses_busy", liveID)
	require.True(t, ok)
	assert.Equal(t, "running", stBusy["status"], "the live turn's part stays running")

}

// TestZombieSweepRegistryUnreadAborts pins the STRICT failure semantic:
// an unreadable registry aborts the whole sweep — a transport failure
// never reads as "idle" (#1310's lesson, the write-path edition).
func TestZombieSweepRegistryUnreadAborts(t *testing.T) {
	f := newFakeZombieHarness(t)
	f.sessions = []string{"ses_idle"}
	f.addRunningToolPart("ses_idle", "prt_z", time.Now().Add(-3*time.Hour), 0)
	f.registryStatus = http.StatusInternalServerError

	reached := newTestSweeper().sweepOnce(context.Background(), "test")
	assert.False(t, reached, "an unreadable registry makes the sweep unreachable")
	assert.Equal(t, 0, f.patchCount("ses_idle", "prt_z"),
		"no write may happen when the registry cannot be read")
	st, _ := f.partState("ses_idle", "prt_z")
	assert.Equal(t, "running", st["status"], "the part is left as-is")
}

// TestZombieSweepListUnreadAborts pins the other abort leg.
func TestZombieSweepListUnreadAborts(t *testing.T) {
	f := newFakeZombieHarness(t)
	f.sessions = []string{"ses_idle"}
	f.addRunningToolPart("ses_idle", "prt_z", time.Now().Add(-3*time.Hour), 0)
	f.listStatus = http.StatusInternalServerError

	reached := newTestSweeper().sweepOnce(context.Background(), "test")
	assert.False(t, reached)
	assert.Equal(t, 0, f.patchCount("ses_idle", "prt_z"))
}

// TestZombieSweeperPiHarnessNeverAttemptsRegistry pins the pi topology
// gate (#2151 review r3): on a pi pod the agent addr is the
// supervise-pi bridge (/v1/pi/* only) — GET /session/status 404s
// deterministically and sweepUntilReachable's backoff would retry
// forever: a permanent false "sweep failing" signal with zero possible
// work (the pi store carries no opencode part rows). Under
// AGENTD_HARNESS=pi the sweep's entry points are inert: the start
// returns nil (no loop goroutine — the deterministic regression
// catch), the trigger is a no-op, and the counting fake observes ZERO
// registry attempts.
func TestZombieSweeperPiHarnessNeverAttemptsRegistry(t *testing.T) {
	t.Setenv("AGENTD_HARNESS", "pi")
	f := newFakeZombieHarness(t)
	f.sessions = []string{"ses_idle"}
	f.addRunningToolPart("ses_idle", "prt_z", time.Now().Add(-3*time.Hour), 0)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s := startHarnessZombieSweeper(ctx, &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 5 * time.Second}})
	require.Nil(t, s, "the sweeper must not start on a pi pod (the loop would 404-loop against the bridge forever)")

	triggerHarnessZombieSweep()

	assert.Equal(t, 0, f.statusRequests, "zero /session/status attempts under AGENTD_HARNESS=pi")
}

// TestZombieSweepYoungPartUntouched pins the age belt: a running part
// younger than zombieSweepMinAge is never written, however idle the
// session — the live-tool false-abort guard under the registry check.
func TestZombieSweepYoungPartUntouched(t *testing.T) {
	f := newFakeZombieHarness(t)
	f.sessions = []string{"ses_idle"}
	f.addRunningToolPart("ses_idle", "prt_young", time.Now().Add(-5*time.Minute), 0)

	var reached bool
	youngDelta := zombiePartDelta(t, "young", func() {
		reached = newTestSweeper().sweepOnce(context.Background(), "test")
	})
	require.True(t, reached)
	assert.Equal(t, 0, f.patchCount("ses_idle", "prt_young"),
		"a young running part is never written")
	st, _ := f.partState("ses_idle", "prt_young")
	assert.Equal(t, "running", st["status"])
	assert.Equal(t, 1.0, youngDelta)
}

// TestZombieSweepRereadConflictUntouched pins the stale-snapshot guard:
// a candidate that reached terminal state between the walk and the
// write is left alone (the write body is built from the fresh read —
// never a downgrade of someone else's terminal state).
func TestZombieSweepRereadConflictUntouched(t *testing.T) {
	f := newFakeZombieHarness(t)
	f.sessions = []string{"ses_idle"}
	partID := "prt_flipped"
	f.addRunningToolPart("ses_idle", partID, time.Now().Add(-3*time.Hour), 0)
	// The part flips to completed AFTER the page walk (the sweep's page
	// saw running) but BEFORE the re-read — the re-read must refuse the
	// write, and the harness's own terminal state must survive.
	f.flipOnRead = map[string]map[string]any{partID: {
		"status": "completed", "output": "done late",
		"time": map[string]any{
			"start": time.Now().Add(-3 * time.Hour).UnixMilli(),
			"end":   time.Now().UnixMilli(),
		},
	}}

	var reached bool
	conflictDelta := zombiePartDelta(t, "reread_conflict", func() {
		reached = newTestSweeper().sweepOnce(context.Background(), "test")
	})
	require.True(t, reached)
	assert.Equal(t, 0, f.patchCount("ses_idle", partID),
		"a part that is already terminal at re-read is never written")
	st, _ := f.partState("ses_idle", partID)
	assert.Equal(t, "completed", st["status"], "the harness's own terminal state survives")
	assert.Equal(t, 1.0, conflictDelta)
}

// TestZombieSweepPatchFailureCounted pins the write-failure posture: a
// refused PATCH is counted and logged, the sweep still completes, and
// the part is retried by the next wake.
func TestZombieSweepPatchFailureCounted(t *testing.T) {
	f := newFakeZombieHarness(t)
	f.sessions = []string{"ses_idle"}
	f.addRunningToolPart("ses_idle", "prt_refused", time.Now().Add(-3*time.Hour), 0)
	f.patchStatus = http.StatusInternalServerError

	var reached bool
	patchFailDelta := zombiePartDelta(t, "patch_failed", func() {
		reached = newTestSweeper().sweepOnce(context.Background(), "test")
	})
	assert.True(t, reached, "a refused write is per-part, not sweep-fatal")
	assert.Equal(t, 1.0, patchFailDelta, "one refused write is counted")
	assert.Equal(t, 0, f.patchCount("ses_idle", "prt_refused"))
	st, _ := f.partState("ses_idle", "prt_refused")
	assert.Equal(t, "running", st["status"], "the part stays running for the next sweep")
}

// TestZombieSweepBuriedZombieSettles pins the discovery shape: zombies
// are NOT always in the newest message — a session that continued
// after the crashed turn buries the zombie mid-transcript, and the
// page walk (cursor pagination) must reach it across pages.
func TestZombieSweepBuriedZombieSettles(t *testing.T) {
	f := newFakeZombieHarness(t)
	f.sessions = []string{"ses_buried"}
	// The zombie is 3 messages deep (its message + 3 later filler
	// messages) — the first page (limit 50) covers it, so bury it
	// across a PAGE boundary instead: 60 filler messages AFTER the
	// zombie push it into the second page of the walk.
	f.addRunningToolPart("ses_buried", "prt_buried", time.Now().Add(-3*time.Hour), 60)

	reached := newTestSweeper().sweepOnce(context.Background(), "test")
	require.True(t, reached)
	assert.Equal(t, 1, f.patchCount("ses_buried", "prt_buried"),
		"the multi-page walk finds the buried zombie")
	st, _ := f.partState("ses_buried", "prt_buried")
	assert.Equal(t, "error", st["status"])
}

// TestZombieSweepZeroStartPartUntouched pins the belt's fail-closed
// posture on unprovable age: a running tool part whose start stamp is
// missing (0) must NEVER become a write candidate — the zero time
// would read as ~2.56M hours old and fail the belt OPEN on a path
// that writes terminal state (review r2: the belt is the documented
// defense for the check-then-write race; it must not fail open).
func TestZombieSweepZeroStartPartUntouched(t *testing.T) {
	f := newFakeZombieHarness(t)
	f.sessions = []string{"ses_nostart"}
	f.addRunningToolPart("ses_nostart", "prt_nostart", time.Now().Add(-3*time.Hour), 0)
	// Wire drift: the harness never stamped the start (state.time.start 0).
	f.mu.Lock()
	for _, m := range f.messages["ses_nostart"] {
		for _, p := range m.Parts {
			if p["id"] == "prt_nostart" {
				st := p["state"].(map[string]any)
				st["time"].(map[string]any)["start"] = int64(0)
			}
		}
	}
	f.mu.Unlock()

	reached := false
	missing := zombiePartDelta(t, "start_missing", func() {
		reached = newTestSweeper().sweepOnce(context.Background(), "test")
	})
	require.True(t, reached)
	assert.Equal(t, 0, f.patchCount("ses_nostart", "prt_nostart"),
		"a zero-start running part is never written — age unprovable")
	st, ok := f.partState("ses_nostart", "prt_nostart")
	require.True(t, ok)
	assert.Equal(t, "running", st["status"], "the part stays running for the read-time repair")
	assert.Equal(t, 1.0, missing, "the zero-start skip is counted start_missing")
}

// TestZombieSweepEnumerationGrowsPastPartialPages pins the enumeration
// growth — the behavior the live run's catch added: GET /session's
// silent page cap hid the backlog in OLD sessions, so a full page
// (len == limit) means TRUNCATED and the limit must grow. A regression
// back to "full page = complete" leaves the oldest session's zombie
// unrepaired — this test fails on exactly that.
func TestZombieSweepEnumerationGrowsPastPartialPages(t *testing.T) {
	f := newFakeZombieHarness(t)
	// 600 sessions, all registry-busy except the OLDEST (the last row
	// — past the enumeration's 500-row start), which is registry-absent
	// (turnless) and holds the zombie.
	ids := make([]string, 0, 600)
	for i := 0; i < 599; i++ {
		id := fmt.Sprintf("ses_grow_%03d", i)
		ids = append(ids, id)
		f.registry[id] = "busy"
	}
	ids = append(ids, "ses_grow_old")
	f.sessions = ids
	f.addRunningToolPart("ses_grow_old", "prt_grow", time.Now().Add(-3*time.Hour), 0)

	reached := newTestSweeper().sweepOnce(context.Background(), "test")
	require.True(t, reached)
	assert.Equal(t, 1, f.patchCount("ses_grow_old", "prt_grow"),
		"the oldest session's zombie is reached by the grown enumeration")
	assert.Equal(t, []int{500, 1000}, f.requestedListLimits(),
		"a full 500-row page grows the limit once; the partial 1000-row page completes")
}

// TestZombieSweepEnumerationCapLoudAndBounded pins the cap leg: past
// the 10k cap the growth CLAMPS (the request never exceeds the cap),
// the walk takes the complete capped list to its last row, and the
// surplus sessions ride the next interval.
func TestZombieSweepEnumerationCapLoudAndBounded(t *testing.T) {
	f := newFakeZombieHarness(t)
	// The realistic cap shape: >10k sessions in the store, NONE in the
	// live-turn registry (the registry reports active turns only — the
	// 64KB registry read caps at ~2k busy entries, so 9999-busy is not
	// a real pod). The sweep walks every idle session's first page.
	total := zombieSweepSessionListCap + 1
	ids := make([]string, 0, total)
	for i := 0; i < total; i++ {
		ids = append(ids, fmt.Sprintf("ses_cap_%05d", i))
	}
	f.sessions = ids
	// The zombie at the cap's LAST row (index cap-1) is walked; one
	// PAST the cap (index cap) is not.
	f.addRunningToolPart("ses_cap_09999", "prt_incap", time.Now().Add(-3*time.Hour), 0)
	f.addRunningToolPart("ses_cap_10000", "prt_pastcap", time.Now().Add(-3*time.Hour), 0)

	reached := newTestSweeper().sweepOnce(context.Background(), "test")
	require.True(t, reached)
	assert.Equal(t, 1, f.patchCount("ses_cap_09999", "prt_incap"),
		"the complete capped list is walked to its last row")
	assert.Equal(t, 0, f.patchCount("ses_cap_10000", "prt_pastcap"),
		"a session past the enumeration cap rides the next interval")
	assert.Equal(t, []int{500, 1000, 2000, 4000, 8000, 10000}, f.requestedListLimits(),
		"the doubling clamps AT the cap — never a request past it")
}

// TestZombieSweepProductionBounds pins the sweep's bounds at their
// production values (the seam-comment's claim, now real evidence):
// tests may shrink the vars, the documented contract rides these.
func TestZombieSweepProductionBounds(t *testing.T) {
	assert.Equal(t, time.Hour, zombieSweepMinAge, "age belt: 1h, past the #1342 30m+ bash legs")
	assert.Equal(t, 6*time.Hour, zombieSweepInterval, "steady cadence: 6h (the <=24h contract's 4x margin)")
	assert.Equal(t, 50, zombieSweepPageSize, "message page: 50 (the presence recount discipline)")
	assert.Equal(t, 100, zombieSweepPageBudget, "page budget: 100 pages/session/sweep")
	assert.Equal(t, 10*time.Minute, zombieSweepSweepBudget, "whole-sweep deadline: 10m")
	assert.Equal(t, 8<<20, zombieSweepBodyCap, "decoded page cap: 8 MiB")
	assert.Equal(t, 500, zombieSweepSessionListStart, "enumeration start: 500 rows")
	assert.Equal(t, 10000, zombieSweepSessionListCap, "enumeration cap: 10k rows")
	assert.Equal(t, 250, zombieSweepWriteBudget, "writes per sweep: 250")
	assert.Equal(t, time.Minute, zombieSweepTriggerDebounce, "trigger debounce: 1m (crashloop bound)")
}

// TestZombieSweepVocabulary pins the write-path registry vocabulary:
// only "idle" or ABSENCE proves turnless; busy/retry/error/compacting
// are live activity; unknown values are conservatively live (wire
// drift must not manufacture writes). "running" is the 2.x active
// map's presence word — present is live, generation-neutrally.
func TestZombieSweepVocabulary(t *testing.T) {
	assert.True(t, reachedTurnlessVerdict(false, ""), "absent from the registry = no active turn")
	assert.True(t, reachedTurnlessVerdict(false, "busy"), "absence is turnless regardless of the would-be value")
	assert.True(t, reachedTurnlessVerdict(true, "idle"), "an explicit idle entry = no active turn")
	for _, live := range []string{"busy", "retry", "error", "compacting", "running", "banana"} {
		assert.False(t, reachedTurnlessVerdict(true, live),
			"registry value %q is conservatively live — the sweep never writes", live)
	}
}

// TestZombieSweepVocabularyEndToEnd runs the vocabulary through the
// full sweep: sessions carrying one aged zombie each, varied registry
// verdicts — only the turnless ones are written.
func TestZombieSweepVocabularyEndToEnd(t *testing.T) {
	f := newFakeZombieHarness(t)
	states := map[string]string{
		"ses_absent": "", "ses_idle": "idle", "ses_busy": "busy",
		"ses_retry": "retry", "ses_error": "error", "ses_compacting": "compacting", "ses_drift": "banana",
	}
	ids := make([]string, 0, len(states))
	for sid := range states {
		ids = append(ids, sid)
		f.addRunningToolPart(sid, "prt_"+sid, time.Now().Add(-3*time.Hour), 0)
	}
	f.sessions = ids
	for sid, st := range states {
		if st != "" {
			f.registry[sid] = st
		}
	}

	reached := newTestSweeper().sweepOnce(context.Background(), "test")
	require.True(t, reached)
	for sid, st := range states {
		want := st == "" || st == "idle"
		n := f.patchCount(sid, "prt_"+sid)
		if want {
			assert.Equal(t, 1, n, "session %s (registry %q) is turnless — settled", sid, st)
		} else {
			assert.Equal(t, 0, n, "session %s (registry %q) is live — never written", sid, st)
		}
	}
}

// TestZombieSweepV2LivenessConsultsActiveMap pins the V2 arm (the 2.4.5
// port, #2234): with a 2.x-pinned seam client the sweep's liveness
// consult reads GET /api/session/active — the V1 /session/status route
// is NEVER touched — and the verdict flows the presence semantics: a
// session ABSENT from the active map is turnless (its aged zombie is
// walked and settled), a session PRESENT is live (never written). The
// walk/settle store path stays V1-shaped under this pin: the 2.x API
// has no part-update route (the portRoutes no-equivalent decision —
// the #2151 lane-7 2.x redesign note), so this leg's port scope is the
// liveness dispatch the fake pins here.
func TestZombieSweepV2LivenessConsultsActiveMap(t *testing.T) {
	f := newFakeZombieHarness(t)
	f.sessions = []string{"ses_v2idle", "ses_v2run"}
	f.active = map[string]string{"ses_v2run": "running"}

	oldStart := time.Now().Add(-3 * time.Hour)
	zombieID := "prt_v2_zombie"
	f.addRunningToolPart("ses_v2idle", zombieID, oldStart, 0)
	liveID := "prt_v2_live"
	f.addRunningToolPart("ses_v2run", liveID, oldStart, 0)

	s := &harnessZombieSweeper{
		client: &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 5 * time.Second}},
		newSeam: func(string) agent.SeamClient {
			// The 2.x pin: CONSTRUCTION truth on the seam client
			// (WithServerGeneration), the generation dispatch the
			// supervisor's binary pin will carry in production.
			return opencode.NewClient(f.srv.URL, "pw", nil, opencode.WithServerGeneration(true))
		},
		now: time.Now,
	}

	var reached bool
	settledDelta := zombiePartDelta(t, "settled", func() {
		reached = s.sweepOnce(context.Background(), "test")
	})
	require.True(t, reached, "the 2.x-pinned seam must reach the harness (the active map answered)")
	assert.Equal(t, 1.0, settledDelta, "one settle is counted")
	assert.GreaterOrEqual(t, f.activeRequests, 1, "the liveness consult reads the 2.x active map")
	assert.Zero(t, f.statusRequests, "a 2.x-pinned seam NEVER touches the V1 /session/status route")

	// ABSENCE from the active map = turnless: the zombie settled in the store.
	assert.Equal(t, 1, f.patchCount("ses_v2idle", zombieID),
		"a session absent from the active map is turnless — its zombie is settled")
	st, ok := f.partState("ses_v2idle", zombieID)
	require.True(t, ok, "part still present after the sweep")
	assert.Equal(t, "error", st["status"], "the part settles to a terminal state")
	assert.Equal(t, session.ToolAbortReasonHarnessRestart, st["error"],
		"the terminal reason is the shared harness-restart vocabulary")

	// PRESENCE = a live turn: never written.
	assert.Equal(t, 0, f.patchCount("ses_v2run", liveID),
		"a session present in the active map is live — never written")
	stRun, ok := f.partState("ses_v2run", liveID)
	require.True(t, ok)
	assert.Equal(t, "running", stRun["status"], "the active session's part stays running")
}

// TestZombieSweepV2RegistryUnreadAborts pins the STRICT failure semantic
// on the 2.x arm (#1310's lesson, generation-neutrally): an unreadable
// active map aborts the whole sweep — a transport failure must never
// read as "absent = idle" and manufacture writes.
func TestZombieSweepV2RegistryUnreadAborts(t *testing.T) {
	f := newFakeZombieHarness(t)
	f.sessions = []string{"ses_v2idle"}
	f.addRunningToolPart("ses_v2idle", "prt_v2z", time.Now().Add(-3*time.Hour), 0)
	f.activeStatus = http.StatusInternalServerError

	s := &harnessZombieSweeper{
		client: &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 5 * time.Second}},
		newSeam: func(string) agent.SeamClient {
			return opencode.NewClient(f.srv.URL, "pw", nil, opencode.WithServerGeneration(true))
		},
		now: time.Now,
	}

	reached := s.sweepOnce(context.Background(), "test")
	assert.False(t, reached, "an unreadable active map makes the sweep unreachable")
	assert.Equal(t, 0, f.patchCount("ses_v2idle", "prt_v2z"),
		"no write may happen when the active map cannot be read")
	st, _ := f.partState("ses_v2idle", "prt_v2z")
	assert.Equal(t, "running", st["status"], "the part is left as-is")
}

// TestZombieSweepPatchBodyShape pins the wire body: the required Part
// envelope fields ride verbatim, the state union's error member drops
// the running state's title (not a member of the error schema), and
// metadata rides along when present.
func TestZombieSweepPatchBodyShape(t *testing.T) {
	f := newFakeZombieHarness(t)
	f.sessions = []string{"ses_idle"}
	partID := "prt_shape"
	mid := f.addRunningToolPart("ses_idle", partID, time.Now().Add(-3*time.Hour), 0)
	// Add a title + metadata to the running state — the error-state
	// member of the union has no title field.
	f.mu.Lock()
	f.messages["ses_idle"][0].Parts[0]["state"].(map[string]any)["title"] = "echo stuck"
	f.messages["ses_idle"][0].Parts[0]["state"].(map[string]any)["metadata"] = map[string]any{"output": "partial\n"}
	f.mu.Unlock()

	reached := newTestSweeper().sweepOnce(context.Background(), "test")
	require.True(t, reached)
	require.Equal(t, 1, f.patchCount("ses_idle", partID))
	f.mu.Lock()
	p := f.patches[0]
	f.mu.Unlock()
	assert.Equal(t, partID, p.body["id"])
	assert.Equal(t, mid, p.body["messageID"])
	assert.Equal(t, "ses_idle", p.body["sessionID"])
	assert.Equal(t, "tool", p.body["type"])
	assert.Equal(t, "bash", p.body["tool"])
	assert.Equal(t, "call_"+partID, p.body["callID"])
	st, _ := p.body["state"].(map[string]any)
	assert.Equal(t, "error", st["status"])
	assert.Equal(t, session.ToolAbortReasonHarnessRestart, st["error"])
	assert.NotContains(t, st, "title", "the error state carries no title (union member discipline)")
	md, _ := st["metadata"].(map[string]any)
	assert.Equal(t, "partial\n", md["output"], "metadata (partial output) is preserved")
}

// TestZombieSweepWriteBudgetBounds pins the per-sweep write budget:
// with the budget spent the sweep finishes early — bounded by design.
func TestZombieSweepWriteBudgetBounds(t *testing.T) {
	f := newFakeZombieHarness(t)
	f.sessions = []string{"ses_many"}
	// Aged zombies across many messages.
	for i := 0; i < 3; i++ {
		f.addRunningToolPart("ses_many", fmtPartID(i), time.Now().Add(-3*time.Hour), 0)
	}
	s := newTestSweeper()
	orig := zombieSweepWriteBudget
	zombieSweepWriteBudget = 1
	t.Cleanup(func() { zombieSweepWriteBudget = orig })
	reached := s.sweepOnce(context.Background(), "test")
	require.True(t, reached)
	total := 0
	for i := 0; i < 3; i++ {
		total += f.patchCount("ses_many", fmtPartID(i))
	}
	assert.Equal(t, 1, total, "the write budget bounds one sweep to one write")
}

func fmtPartID(i int) string { return fmt.Sprintf("prt_many_%d", i) }

// TestZombieSweepLivePod runs the LANDED sweep once against the LIVE
// harness on this pod — the live-backlog repair evidence (the PR body's
// before/after counts). Never runs in CI: it needs a live workspace
// pod with the real harness and the real password file. Run with:
//
//	LLMSAFESPACES_ZOMBIE_SWEEP_LIVE=1 \
//	  go test ./cmd/workspace-agentd/ -run TestZombieSweepLivePod -count=1 -v
//
// The count helper walks the same pages the sweep walks (all sessions,
// no registry filter) counting running tool parts older than the sweep
// age belt — the audit query's semantics over the harness API.
func TestZombieSweepLivePod(t *testing.T) {
	if os.Getenv("LLMSAFESPACES_ZOMBIE_SWEEP_LIVE") != "1" {
		t.Skip("live-pod evidence run only: set LLMSAFESPACES_ZOMBIE_SWEEP_LIVE=1 (needs a live workspace pod)")
	}
	pw, err := readAgentPasswordFromPath(agentd.PasswordPath)
	require.NoError(t, err, "read the workspace password")
	// A generous request budget for the live walk (the production loop
	// rides the shared 5s client; the evidence run must not skip heavy
	// sessions on a slow page).
	s := &harnessZombieSweeper{
		client:  &OpenCodeClient{password: pw, client: &http.Client{Timeout: 60 * time.Second}},
		newSeam: zombieSweepNewSeam,
		now:     time.Now,
	}
	ctx := context.Background()
	before := countAgedRunningParts(t, ctx, s)
	t.Logf("live zombie backlog BEFORE: %d aged running tool parts", before)

	require.True(t, s.sweepOnce(ctx, "live-evidence"), "the live sweep reached the harness")

	after := countAgedRunningParts(t, ctx, s)
	t.Logf("live zombie backlog AFTER: %d aged running tool parts (registry-busy sessions' parts are skipped by contract)", after)
	if before > 0 {
		assert.Less(t, after, before,
			"the landed sweep repaired the live backlog (the remainder is the registry-busy sessions' parts — never touched by contract)")
	}
}

// countAgedRunningParts counts running tool parts older than the sweep
// age belt across ALL sessions (no registry filter — the audit's
// semantics, not the sweep's).
func countAgedRunningParts(t *testing.T, ctx context.Context, s *harnessZombieSweeper) int {
	t.Helper()
	sessions, err := s.listAllSessions(ctx)
	require.NoError(t, err)
	now := time.Now()
	total := 0
	for _, sess := range sessions {
		cursor := ""
		for page := 0; page < zombieSweepPageBudget; page++ {
			path := "/session/" + sess.ID + "/message?limit=" + strconv.Itoa(zombieSweepPageSize)
			if cursor != "" {
				path += "&before=" + cursor
			}
			resp, err := s.client.doRequest(ctx, path)
			require.NoError(t, err)
			if resp.StatusCode >= 400 {
				_ = resp.Body.Close()
				t.Fatalf("GET %s: status %d", path, resp.StatusCode)
			}
			var msgs []zombieSweepMessage
			decodeErr := decodeStrict(io.LimitReader(resp.Body, zombieSweepBodyCap), &msgs)
			next := resp.Header.Get("X-Next-Cursor")
			_ = resp.Body.Close()
			require.NoError(t, decodeErr)
			for mi := range msgs {
				for pi := range msgs[mi].Parts {
					p := &msgs[mi].Parts[pi]
					if p.Type == "tool" && p.State != nil && p.State.Status == "running" &&
						now.Sub(unixMilli(p.State.Time.Start)) >= zombieSweepMinAge {
						total++
					}
				}
			}
			if next == "" {
				break
			}
			cursor = next
		}
	}
	return total
}

// joinZombieSweeper waits (bounded — a wedged loop is a test error,
// never a hang) for the sweeper's loop goroutine to exit after cancel.
// Called from cleanups registered AFTER the clock install, so LIFO
// runs it before the seam restore: join-before-restore, the
// runRefreshLoop precedent.
func joinZombieSweeper(t *testing.T, s *harnessZombieSweeper) {
	t.Helper()
	select {
	case <-s.done:
	case <-time.After(5 * time.Second):
		t.Errorf("the zombie sweeper loop did not exit within 5s of cancel")
	}
}

// TestZombieSweepLoopWakes pins the wake machine: the boot pass runs
// unprompted, the generation trigger wakes a second sweep, the debounce
// holds a crashloop to one sweep per window (the held wake still fires),
// and the interval tick wakes the loop after the manual clock advances.
func TestZombieSweepLoopWakes(t *testing.T) {
	f := newFakeZombieHarness(t)
	f.sessions = []string{"ses_loop"}
	f.addRunningToolPart("ses_loop", "prt_boot", time.Now().Add(-3*time.Hour), 0)

	mc := newManualClock(t)
	mc.install(t)
	origDebounce := zombieSweepTriggerDebounce
	zombieSweepTriggerDebounce = 50 * time.Millisecond
	t.Cleanup(func() { zombieSweepTriggerDebounce = origDebounce })

	ctx, cancel := context.WithCancel(context.Background())
	sw := startHarnessZombieSweeper(ctx, &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 5 * time.Second}})
	// Join before restore (LIFO: this cleanup runs before mc.install's
	// seam restore) — the loop goroutine must be gone before the clock
	// vars are written back, or its agentdNewTicker read races the
	// restore write under -race (the runRefreshLoop precedent).
	t.Cleanup(func() {
		cancel()
		joinZombieSweeper(t, sw)
	})

	// Boot: the first sweep settles the first zombie.
	require.Eventually(t, func() bool { return f.patchCount("ses_loop", "prt_boot") == 1 },
		5*time.Second, 10*time.Millisecond, "the boot pass runs unprompted")

	// Generation: a fresh zombie + a trigger → settled and counted.
	// The debounce arm is a manual one-shot: the window elapses when
	// the TEST fires it (deterministic, not 50ms of real time).
	f.addRunningToolPart("ses_loop", "prt_gen", time.Now().Add(-3*time.Hour), 0)
	beforeGen := testutil.ToFloat64(zombieSweepMetrics.runs.WithLabelValues("generation", "ok"))
	triggerHarnessZombieSweep()
	require.Eventually(t, func() bool { return mc.timerCount() >= 1 },
		5*time.Second, 10*time.Millisecond, "the trigger arms the debounce one-shot")
	mc.fireTimers()
	require.Eventually(t, func() bool { return f.patchCount("ses_loop", "prt_gen") == 1 },
		5*time.Second, 10*time.Millisecond, "the generation trigger wakes a sweep")
	require.Eventually(t, func() bool {
		return testutil.ToFloat64(zombieSweepMetrics.runs.WithLabelValues("generation", "ok")) == beforeGen+1
	}, 5*time.Second, 10*time.Millisecond, "the trigger sweep is counted as a generation wake")

	// Debounce: a trigger inside the window never runs a second sweep
	// immediately (the manual clock's frozen now holds the window —
	// the sweep runs only when the timer is fired, which is the
	// test's choice below).
	afterGen := testutil.ToFloat64(zombieSweepMetrics.runs.WithLabelValues("generation", "ok"))
	triggerHarnessZombieSweep()
	assert.Equal(t, afterGen, testutil.ToFloat64(zombieSweepMetrics.runs.WithLabelValues("generation", "ok")),
		"the debounce holds a crashloop to one sweep per window")
	// ...and the held wake still fires once the window elapses.
	require.Eventually(t, func() bool { return mc.timerCount() >= 2 },
		5*time.Second, 10*time.Millisecond, "the held trigger re-arms the debounce one-shot")
	mc.fireTimers()
	require.Eventually(t, func() bool {
		return testutil.ToFloat64(zombieSweepMetrics.runs.WithLabelValues("generation", "ok")) > afterGen
	}, 5*time.Second, 10*time.Millisecond, "the debounced wake still fires")

	// Interval: the manual clock's tick wakes the loop. Synchronize on
	// the ticker count first — a tick delivered before the consumer
	// built its ticker is silently lost (clock_test.go's discipline),
	// and the loop parks on a FRESH ticker after every completed sweep
	// (one per leg so far: boot, generation, debounced).
	require.Eventually(t, func() bool { return mc.tickerCount() >= 3 },
		5*time.Second, 10*time.Millisecond, "the loop parks on its post-sweep ticker")
	f.addRunningToolPart("ses_loop", "prt_tick", time.Now().Add(-3*time.Hour), 0)
	mc.advance(zombieSweepInterval)
	require.Eventually(t, func() bool { return f.patchCount("ses_loop", "prt_tick") == 1 },
		5*time.Second, 10*time.Millisecond, "the interval tick wakes a sweep")
}

// TestZombieSweepRetriesUntilReachable pins the boot-retry ladder: a
// sweep whose registry read fails retries with backoff — a trigger
// fired while the harness was still booting is not lost, and no write
// happens while the registry is unreadable.
func TestZombieSweepRetriesUntilReachable(t *testing.T) {
	f := newFakeZombieHarness(t)
	f.sessions = []string{"ses_retryboot"}
	f.addRunningToolPart("ses_retryboot", "prt_bootfail", time.Now().Add(-3*time.Hour), 0)
	f.registryStatus = http.StatusInternalServerError

	ctx, cancel := context.WithCancel(context.Background())
	sw := startHarnessZombieSweeper(ctx, &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 5 * time.Second}})
	t.Cleanup(func() {
		cancel()
		joinZombieSweeper(t, sw)
	})

	baseline := testutil.ToFloat64(zombieSweepMetrics.runs.WithLabelValues("boot", "registry_unread"))
	require.Eventually(t, func() bool {
		return testutil.ToFloat64(zombieSweepMetrics.runs.WithLabelValues("boot", "registry_unread")) > baseline
	}, 5*time.Second, 10*time.Millisecond, "the boot sweep aborts on the unreadable registry")
	assert.Equal(t, 0, f.patchCount("ses_retryboot", "prt_bootfail"),
		"no writes while the registry is unreadable")

	f.mu.Lock()
	f.registryStatus = 0
	f.mu.Unlock()
	require.Eventually(t, func() bool { return f.patchCount("ses_retryboot", "prt_bootfail") == 1 },
		15*time.Second, 25*time.Millisecond, "the retry ladder repairs once the harness answers")
}

// TestZombieSweepV2ListWalksTheCursorEnvelope is #2392's born-red pin:
// the LIVE oc-2.4.5 shape — the sweep's client pinned 2.x, the V1
// routes dead (200 + the SPA page, exactly the production decode
// error), the 2.x list answering the {data, cursor} envelope in
// pages. Before the 2.x list arm, listAllSessions hit the dead V1
// route, read the HTML page as a decode failure, and the sweep
// aborted on EVERY pass — the stranded-busy repair net fully dead on
// the upgraded fleet (workers "randomly stop" until a pod bounce).
// The pin asserts the repair net runs: the walk pages the envelope to
// exhaustion, the V1 route is never touched, the turnless zombie
// settles, the live session is never written.
func TestZombieSweepV2ListWalksTheCursorEnvelope(t *testing.T) {
	f := newFakeZombieHarness(t)
	f.sessions = []string{"ses_v2a", "ses_v2b", "ses_v2c"}
	f.active = map[string]string{"ses_v2c": "running"}
	f.v1ServesHTML = true
	f.apiListPageSize = 2 // three sessions → two pages (2 + 1)

	oldStart := time.Now().Add(-3 * time.Hour)
	zombieID := "prt_v2_zombie"
	f.addRunningToolPart("ses_v2a", zombieID, oldStart, 0)
	liveID := "prt_v2_live"
	f.addRunningToolPart("ses_v2c", liveID, oldStart, 0)

	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 5 * time.Second}}
	// The production pin on 2.4.5: the boot generation resolution
	// latches 2.x on the sweep's OWN client too — not just the seam.
	client.v2Server.Store(true)
	s := &harnessZombieSweeper{
		client: client,
		newSeam: func(string) agent.SeamClient {
			return opencode.NewClient(f.srv.URL, "pw", nil, opencode.WithServerGeneration(true))
		},
		now: time.Now,
	}

	var reached bool
	patchFailedDelta := zombiePartDelta(t, "patch_failed", func() {
		reached = s.sweepOnce(context.Background(), "test")
	})
	require.True(t, reached,
		"the 2.x-pinned sweep must reach the harness — the V1 routes are dead (HTML) and the 2.x list must answer")
	assert.Equal(t, 2, f.apiListRequests,
		"the walk pages the {data, cursor} envelope to exhaustion (2 pages of 2+1)")
	assert.GreaterOrEqual(t, f.apiMessageRequests, 1,
		"the per-session walk reads the 2.x message route (the V1 route is dead HTML)")
	assert.Empty(t, f.listRequests,
		"a 2.x-pinned sweep client NEVER touches the dead V1 /session route")
	assert.Zero(t, f.statusRequests,
		"a 2.x-pinned sweep never touches the dead V1 /session/status route")
	assert.GreaterOrEqual(t, f.activeRequests, 1, "the liveness consult reads the 2.x active map")

	// THE HONEST OUTCOME (#2392 r1): the zombie is DETECTED (the 2.x
	// walk + the 2.x fresh re-read) and the settle write is REFUSED —
	// the 2.x API has NO part-update route (the portRoutes
	// no-equivalent row), so the write attempt hits the dead V1 part
	// route, is refused, and is counted patch_failed — the gap stays
	// LOUD in the metrics, never a silent ok. Zero settles until the
	// tracked 2.x settle redesign lands.
	assert.Equal(t, 1.0, patchFailedDelta,
		"the settle attempt is refused and counted patch_failed — the loud honest outcome")
	assert.Equal(t, 0, f.patchCount("ses_v2a", zombieID),
		"no settle lands on 2.x (no part-update route exists) — the write is refused")
	st, ok := f.partState("ses_v2a", zombieID)
	require.True(t, ok, "part still present after the refused settle")
	assert.Equal(t, "running", st["status"],
		"the zombie stays running (honestly unsettled) — the boot reconcile + read-time repair own it until the settle redesign")
	assert.Equal(t, 0, f.patchCount("ses_v2c", liveID),
		"a session present in the active map is live — never written")
	stRun, ok := f.partState("ses_v2c", liveID)
	require.True(t, ok)
	assert.Equal(t, "running", stRun["status"], "the live session's part stays running")
}

// TestZombieSweepV2ListUnreadAborts pins the abort semantic on the NEW
// list arm (generation-neutrally with the registry leg's #1310
// lesson): an ambiguous 2.x list read — 200 + HTML, the exact live
// failure shape — must abort the sweep, never manufacture writes off a
// half-read store. (This is the new arm's own contract pin — it passes
// trivially on pre-fix source, where the sweep aborted earlier at the
// dead V1 list; the WALK pin above is the born-red one.)
func TestZombieSweepV2ListUnreadAborts(t *testing.T) {
	f := newFakeZombieHarness(t)
	f.sessions = []string{"ses_v2amb"}
	f.active = map[string]string{}
	f.v1ServesHTML = true
	f.apiListServesHTML = true

	oldStart := time.Now().Add(-3 * time.Hour)
	zombieID := "prt_v2_amb"
	f.addRunningToolPart("ses_v2amb", zombieID, oldStart, 0)

	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 5 * time.Second}}
	client.v2Server.Store(true)
	s := &harnessZombieSweeper{
		client: client,
		newSeam: func(string) agent.SeamClient {
			return opencode.NewClient(f.srv.URL, "pw", nil, opencode.WithServerGeneration(true))
		},
		now: time.Now,
	}

	var reached bool
	settledDelta := zombiePartDelta(t, "settled", func() {
		reached = s.sweepOnce(context.Background(), "test")
	})
	require.False(t, reached, "an ambiguous 2.x list read aborts the sweep — never a repair")
	assert.Equal(t, 0.0, settledDelta, "no writes on an aborted sweep")
	assert.Zero(t, f.patchCount("ses_v2amb", zombieID), "the zombie is left untouched")
}

// TestZombieSweepV2AmbiguousPageAborts pins the cursor walk's
// ambiguous-page guard: an EMPTY page carrying a non-empty cursor.next
// never grows the enumeration, so without the guard the walk spins to
// the sweep's context budget on every attempt (the V1 arm terminates
// structurally on a partial page — the cursor arm needed the explicit
// shape). The guard converts the lying page into a loud ambiguous-read
// error: the sweep aborts, no writes.
func TestZombieSweepV2AmbiguousPageAborts(t *testing.T) {
	f := newFakeZombieHarness(t)
	f.sessions = []string{"ses_v2spin"}
	f.active = map[string]string{}
	f.v1ServesHTML = true
	f.apiListAmbiguousPage = true

	oldStart := time.Now().Add(-3 * time.Hour)
	zombieID := "prt_v2_spin"
	f.addRunningToolPart("ses_v2spin", zombieID, oldStart, 0)

	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 5 * time.Second}}
	client.v2Server.Store(true)
	s := &harnessZombieSweeper{
		client: client,
		newSeam: func(string) agent.SeamClient {
			return opencode.NewClient(f.srv.URL, "pw", nil, opencode.WithServerGeneration(true))
		},
		now: time.Now,
	}

	var reached bool
	settledDelta := zombiePartDelta(t, "settled", func() {
		reached = s.sweepOnce(context.Background(), "test")
	})
	require.False(t, reached, "a lying enumeration page aborts the sweep — never a repair")
	assert.Equal(t, 0.0, settledDelta, "no writes on an aborted sweep")
	assert.Zero(t, f.patchCount("ses_v2spin", zombieID), "the zombie is left untouched")
	assert.Equal(t, 1, f.apiListRequests, "the walk aborts on the FIRST lying page — no spin")
}
