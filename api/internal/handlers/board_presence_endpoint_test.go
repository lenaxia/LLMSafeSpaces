// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package handlers

// board_presence_endpoint_test.go — design 0073 lane 1 (review round:
// the handler had no test at all): the publication endpoint's own pins —
// the wiring seam (SetPresenceStore installs; HasPresence gates), the
// happy path (bind → resolve → upsert: the row lands under the RESOLVED
// pod workspace with a server-stamped published_at, the beat lands), and
// the error map (unwired 503 loud; wire drift 400; store/DB failure 500 —
// never a 400 misreporting a platform outage as agent wire drift).

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// newPresenceEndpointRouter mounts the publication route on a handler
// wired like the app path (resolve's three fakes + the store).
func newPresenceEndpointRouter(h *PodAutomationHandler) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	b := r.Group("/internal/v1/automation/board")
	b.POST("/presence", h.BoardPresencePublish)
	return r
}

func presencePublicationBody(now time.Time) string {
	return `{
		"rows": [{
			"sessionId": "ses-0073-endpoint",
			"state": "mid_turn",
			"stateSince": "` + now.Add(-time.Minute).UTC().Format(time.RFC3339Nano) + `",
			"turnStartedAt": "` + now.Add(-time.Minute).UTC().Format(time.RFC3339Nano) + `",
			"reactionSeq": 7, "turnSeq": 2, "askEpisodes": 1,
			"harness": "opencode"
		}],
		"channel": {"agentdInstance": "agentd-0073-endpoint", "sessionsPublished": 1}
	}`
}

func TestIntegrationBoardPresencePublish_WiringHappyPathAndStructuralBinding(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://postgres:testpass@localhost:5433/llmsafespaces_test?sslmode=disable"
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Skipf("Skipping PG integration test: %v", err)
	}
	if err := pool.Ping(context.Background()); err != nil {
		t.Skipf("Skipping PG integration test: %v", err)
	}
	defer pool.Close()

	ctx := context.Background()
	// The FK chain: users + the pod's own workspace row (one statement
	// per Exec — parameters force pgx's extended protocol, which
	// refuses multi-command prepared statements).
	_, err = pool.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ('user-7', 'user-7', 'board1701@example.com', 'hash', true, 'user')
		ON CONFLICT (id) DO NOTHING`)
	require.NoError(t, err, "seed users row")
	_, err = pool.Exec(ctx, `
		INSERT INTO workspaces (id, user_id, name, namespace)
		VALUES ($1::uuid, 'user-7', $1::text, 'default')
		ON CONFLICT (id) DO NOTHING`, wsPod)
	require.NoError(t, err, "seed workspace row")

	h := &PodAutomationHandler{
		tokenReviewer: &fakeTokenReviewer{
			username: "system:serviceaccount:" + testRenameNamespace + ":workspace-" + wsPod,
		},
		lookup:            &fakeBootstrapLookup{ws: &types.WorkspaceMetadata{ID: wsPod, UserID: "user-7"}},
		expectedNamespace: testRenameNamespace,
	}
	// The wiring pin: the app path installs the store beside
	// SetBoardService; HasPresence is the route's gate (the unwired
	// shape refuses loud, never 404s the loop's cadence).
	require.False(t, h.HasPresence(), "a fresh handler carries no store")
	h.SetPresenceStore(board.NewPresenceStore(pool))
	require.True(t, h.HasPresence(), "SetPresenceStore installs (the app.go call site's seam)")

	r := newPresenceEndpointRouter(h)
	now := time.Now().UTC()
	req := httptest.NewRequest(http.MethodPost,
		"/internal/v1/automation/board/presence?workspaceID="+wsPod,
		strings.NewReader(presencePublicationBody(now)))
	req.Header.Set("Authorization", "Bearer presence-test-token")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, "the publication lands: %s", w.Body.String())
	require.Contains(t, w.Body.String(), `"published":1`)
	require.Contains(t, w.Body.String(), wsPod, "the response names the resolved workspace")

	// The row landed under the RESOLVED pod workspace (the structural
	// binding — the endpoint's stamp, never a body-carried id) with a
	// SERVER-stamped published_at (write time, one clock domain).
	var state, rowWS string
	var publishedAt time.Time
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT state, workspace_id::text, published_at FROM session_presence WHERE session_id='ses-0073-endpoint'`,
	).Scan(&state, &rowWS, &publishedAt))
	require.Equal(t, "mid_turn", state)
	require.Equal(t, wsPod, rowWS, "the structural workspace binding (the resolved pod workspace)")
	require.WithinDuration(t, now, publishedAt, time.Minute,
		"published_at is the store's write-time stamp (the POST is the loop's attestation)")

	// The beat landed for the workspace.
	var beats int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM presence_channels WHERE workspace_id=$1 AND agentd_instance='agentd-0073-endpoint'`,
		wsPod).Scan(&beats))
	require.Equal(t, 1, beats, "the channel heartbeat lands with the publication")
}

func TestIntegrationBoardPresencePublish_ErrorMap(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://postgres:testpass@localhost:5433/llmsafespaces_test?sslmode=disable"
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Skipf("Skipping PG integration test: %v", err)
	}
	if err := pool.Ping(context.Background()); err != nil {
		t.Skipf("Skipping PG integration test: %v", err)
	}
	defer pool.Close()

	newHandler := func() *PodAutomationHandler {
		return &PodAutomationHandler{
			tokenReviewer: &fakeTokenReviewer{
				username: "system:serviceaccount:" + testRenameNamespace + ":workspace-" + wsPod,
			},
			lookup:            &fakeBootstrapLookup{ws: &types.WorkspaceMetadata{ID: wsPod, UserID: "user-7"}},
			expectedNamespace: testRenameNamespace,
		}
	}
	post := func(t *testing.T, h *PodAutomationHandler, body string) *httptest.ResponseRecorder {
		t.Helper()
		r := newPresenceEndpointRouter(h)
		req := httptest.NewRequest(http.MethodPost,
			"/internal/v1/automation/board/presence?workspaceID="+wsPod,
			strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer presence-test-token")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	now := time.Now().UTC()

	// (a) Unwired: the route refuses LOUD (503), never 404s the loop's
	// cadence into silence.
	w := post(t, newHandler(), presencePublicationBody(now))
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	require.Contains(t, w.Body.String(), "presence store unwired")

	// (b) Wire drift: a row outside the state vocabulary is a 400 naming
	// the refusal (the caller's payload is out of contract).
	drift := strings.Replace(presencePublicationBody(now), `"state": "mid_turn"`, `"state": "happy"`, 1)
	h := newHandler()
	h.SetPresenceStore(board.NewPresenceStore(pool))
	w = post(t, h, drift)
	require.Equal(t, http.StatusBadRequest, w.Code)
	require.Contains(t, w.Body.String(), "wire drift", "the 400 names the refusal class")
	require.Contains(t, w.Body.String(), "state outside vocabulary", "the 400 names the row")

	// (c) Store/DB failure: a 500 the loop retries next tick — NEVER a
	// 400 misreporting a platform outage as agent wire drift.
	brokenPool, err := pgxpool.New(context.Background(),
		"postgres://nobody:x@127.0.0.1:1/none?sslmode=disable&connect_timeout=1")
	require.NoError(t, err)
	defer brokenPool.Close()
	h = newHandler()
	h.SetPresenceStore(board.NewPresenceStore(brokenPool))
	w = post(t, h, presencePublicationBody(now))
	require.Equal(t, http.StatusInternalServerError, w.Code, "a DB outage maps to 500: %s", w.Body.String())
	require.Contains(t, w.Body.String(), "store_failure", "the 500 names the platform-failure class")
}

// TestIntegrationBoardPresencePublish_RefusesPastTheCap — the wire
// contract's cap pin (design 0073 §3.2): ONE upsert transaction carries
// at most agentd.PresencePublicationMaxBatch rows; a batch past the cap
// is refused loud (400, the exact error) — never truncated, never
// silently split, never accepted unlimited. Born-RED: removing the cap
// check lets the 1025-row publication land 200 and the blind-wholesale
// class returns through the other door (the api accepting what the
// store cannot bound).
//
// The AGENTD side of this contract is the chunking pin
// (TestPresence_BootBacklog_PublicationChunksPastTheApiCap): the
// publisher splits its tick at the SAME exported constant —
// PresencePublicationMaxBatch is the single source of truth both sides
// import.
func TestIntegrationBoardPresencePublish_RefusesPastTheCap(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://postgres:testpass@localhost:5433/llmsafespaces_test?sslmode=disable"
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Skipf("Skipping PG integration test: %v", err)
	}
	if err := pool.Ping(context.Background()); err != nil {
		t.Skipf("Skipping PG integration test: %v", err)
	}
	defer pool.Close()

	ctx := context.Background()
	_, err = pool.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ('user-7', 'user-7', 'board1701@example.com', 'hash', true, 'user')
		ON CONFLICT (id) DO NOTHING`)
	require.NoError(t, err, "seed users row")
	_, err = pool.Exec(ctx, `
		INSERT INTO workspaces (id, user_id, name, namespace)
		VALUES ($1::uuid, 'user-7', $1::text, 'default')
		ON CONFLICT (id) DO NOTHING`, wsPod)
	require.NoError(t, err, "seed workspace row")

	h := &PodAutomationHandler{
		tokenReviewer: &fakeTokenReviewer{
			username: "system:serviceaccount:" + testRenameNamespace + ":workspace-" + wsPod,
		},
		lookup:            &fakeBootstrapLookup{ws: &types.WorkspaceMetadata{ID: wsPod, UserID: "user-7"}},
		expectedNamespace: testRenameNamespace,
	}
	h.SetPresenceStore(board.NewPresenceStore(pool))
	r := newPresenceEndpointRouter(h)

	capRows := func(n int, now time.Time) string {
		var b strings.Builder
		b.WriteString(`{"rows": [`)
		for i := 0; i < n; i++ {
			if i > 0 {
				b.WriteString(",")
			}
			b.WriteString(`{"sessionId": "ses-cap-` + fmt.Sprintf("%05d", i) + `", "state": "mid_turn", "stateSince": "` +
				now.Add(-time.Minute).UTC().Format(time.RFC3339Nano) + `", "turnStartedAt": "` +
				now.Add(-time.Minute).UTC().Format(time.RFC3339Nano) + `", "reactionSeq": 0, "turnSeq": 0, "askEpisodes": 0, "harness": "opencode"}`)
		}
		b.WriteString(`], "channel": {"agentdInstance": "agentd-cap-pin", "sessionsPublished": ` + fmt.Sprintf("%d", n) + `}}`)
		return b.String()
	}

	now := time.Now().UTC()
	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost,
			"/internal/v1/automation/board/presence?workspaceID="+wsPod,
			strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer presence-test-token")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	// PAST the cap: refused loud with the exact error — the wholesale
	// refusal that makes the agentd's chunking load-bearing.
	w := post(capRows(agentd.PresencePublicationMaxBatch+1, now))
	require.Equal(t, http.StatusBadRequest, w.Code,
		"a publication past the cap is refused (400), never accepted unlimited: %s", w.Body.String())
	require.Contains(t, w.Body.String(), "presence publication batch exceeds cap",
		"the refusal names the cap (the operator's diagnosis starts here)")

	// AT the cap: accepted whole (the boundary holds — the chunking's
	// own shape, 1024-row chunks, always posts at-or-under this line).
	w = post(capRows(agentd.PresencePublicationMaxBatch, now))
	require.Equal(t, http.StatusOK, w.Code, "a publication AT the cap lands whole: %s", w.Body.String())
	require.Contains(t, w.Body.String(), fmt.Sprintf(`"published":%d`, agentd.PresencePublicationMaxBatch))

	// Born-RED ledger: deleting the cap check in pkg/board/presence.go
	// (the `if len(rows) > PresencePublicationMaxBatch` guard) turns the
	// first POST 200 and this pin fails at the status assert — the
	// unlimited-upsert class caught at the wire.
}

// TestIntegrationBoardPresencePublish_OneBadRowNeverBlacksOutTheChunk —
// tsk-salted-shanty-stencils (the 2026-12-30 aacdc929 restart: seven
// consecutive 400s because ONE suspended_ask row lacked turnStartedAt,
// and the whole 50-row chunk was refused — ~2 minutes with no presence
// for the workspace). Rows validate individually: the valid rows land,
// the refused row is named per row, and the response is a 200.
func TestIntegrationBoardPresencePublish_OneBadRowNeverBlacksOutTheChunk(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://postgres:testpass@localhost:5433/llmsafespaces_test?sslmode=disable"
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Skipf("Skipping PG integration test: %v", err)
	}
	if err := pool.Ping(context.Background()); err != nil {
		t.Skipf("Skipping PG integration test: %v", err)
	}
	defer pool.Close()

	ctx := context.Background()
	_, err = pool.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ('user-7', 'user-7', 'board1701@example.com', 'hash', true, 'user')
		ON CONFLICT (id) DO NOTHING`)
	require.NoError(t, err, "seed users row")
	_, err = pool.Exec(ctx, `
		INSERT INTO workspaces (id, user_id, name, namespace)
		VALUES ($1::uuid, 'user-7', $1::text, 'default')
		ON CONFLICT (id) DO NOTHING`, wsPod)
	require.NoError(t, err, "seed workspace row")
	_, err = pool.Exec(ctx, `DELETE FROM session_presence WHERE session_id LIKE 'ses-perrow-%'`)
	require.NoError(t, err)

	h := &PodAutomationHandler{
		tokenReviewer: &fakeTokenReviewer{
			username: "system:serviceaccount:" + testRenameNamespace + ":workspace-" + wsPod,
		},
		lookup:            &fakeBootstrapLookup{ws: &types.WorkspaceMetadata{ID: wsPod, UserID: "user-7"}},
		expectedNamespace: testRenameNamespace,
	}
	h.SetPresenceStore(board.NewPresenceStore(pool))
	r := newPresenceEndpointRouter(h)

	at := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano)
	body := `{
		"rows": [
			{"sessionId": "ses-perrow-ok-1", "state": "mid_turn", "stateSince": "` + at + `", "turnStartedAt": "` + at + `", "harness": "opencode"},
			{"sessionId": "ses-perrow-bad", "state": "suspended_ask", "stateSince": "` + at + `", "harness": "opencode"},
			{"sessionId": "ses-perrow-ok-2", "state": "idle", "stateSince": "` + at + `", "harness": "opencode"}
		],
		"channel": {"agentdInstance": "agentd-perrow", "sessionsPublished": 3}
	}`
	req := httptest.NewRequest(http.MethodPost,
		"/internal/v1/automation/board/presence?workspaceID="+wsPod, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer presence-test-token")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code, "one bad row must not refuse the chunk: %s", w.Body.String())
	var resp struct {
		Published int                      `json:"published"`
		Rejected  []board.PresenceRowError `json:"rejected"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Equal(t, 2, resp.Published, "the two valid rows landed")
	require.Len(t, resp.Rejected, 1, "exactly the bad row is refused")
	require.Equal(t, 1, resp.Rejected[0].Index)
	require.Equal(t, "ses-perrow-bad", resp.Rejected[0].SessionID)
	require.Contains(t, resp.Rejected[0].Error, "turnStartedAt", "the per-row error names the refusal")

	var landed []string
	rows, err := pool.Query(ctx, `SELECT session_id FROM session_presence WHERE session_id LIKE 'ses-perrow-%' ORDER BY session_id`)
	require.NoError(t, err)
	for rows.Next() {
		var sid string
		require.NoError(t, rows.Scan(&sid))
		landed = append(landed, sid)
	}
	rows.Close()
	require.Equal(t, []string{"ses-perrow-ok-1", "ses-perrow-ok-2"}, landed, "valid rows applied, the bad row not")

	var beats int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM presence_channels WHERE workspace_id=$1 AND agentd_instance='agentd-perrow' AND sessions_published=2`,
		wsPod).Scan(&beats))
	require.Equal(t, 1, beats, "the beat lands with the publication and counts the applied rows")
}
