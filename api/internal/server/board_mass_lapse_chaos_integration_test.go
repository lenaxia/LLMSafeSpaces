// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package server

// board_mass_lapse_chaos_integration_test.go — test-audit S2 (gap 1):
// #2535's trigger, reproduced. Eight board workers lose their pod at
// once (every lease lapses in the same instant, none of their sessions
// ever answers again), and the reconciler keeps sweeping them. Through
// all of it, EVERY board REST route on the production route table must
// still answer within 2s.
//
// #2535's outage was exactly this: 8 OOM-killed workers lapsed together,
// the sweep's nudge fan-out took every connection of the shared board
// pool while each goroutine waited on a second one, and every board
// route sharing that pool hung. Before this test no reproduction existed
// (test-audit 01-matrix.md §3.3: "#2535's trigger (8 workers OOM-killed
// together) has no reproduction").
//
// The pool is the shape production ran before #2537: ONE pool shared by
// the HTTP handlers' service and the reconciler, at pgxpool's default
// floor (max(4, NumCPU) = 4 on a 4-vCPU host — below the 8-wide nudge
// fan-out). Every board surface the API serves rides that pool: the
// /api/v1/me/* REST projection, the pod-identity agent/MCP seam at
// /internal/v1/automation/board/* (the routes every live worker hits
// during a mass lapse), and the controller's board-pending poll. The
// route inventory is read from the router itself and selected by
// HANDLER, not by path, so a board route added later — under any
// prefix — is covered (or fails the test for lacking a request
// template) automatically.
//
// Three victim shapes, one per pod-loss posture the sweep can see:
//   - sessions_gone: the workspace's presence channel is fresh (agentd
//     came back in a new pod) but no victim session ever published —
//     the v3 quiet-nudge arm, deliverLadderNudges' 8-wide fan-out.
//   - channel_stale: the whole pod is gone, the channel row is stale —
//     rc1Reclaims' stale-channel freeze consult.
//   - v2_busy_belt: the default board.ladderV3:false posture with
//     advisory-busy victims carrying authority rows — decideVictimV2's
//     busy-belt row read.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	authv1 "k8s.io/api/authentication/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/lenaxia/llmsafespaces/api/internal/handlers"
	apilogger "github.com/lenaxia/llmsafespaces/api/internal/logger"
	imocks "github.com/lenaxia/llmsafespaces/api/internal/mocks"
	"github.com/lenaxia/llmsafespaces/pkg/board"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

const (
	massLapseUser = "mass-lapse"
	// massLapseVictims is #2535's fan-out: 8 workers, one lapse.
	massLapseVictims = 8
	// massLapseRouteBound is the acceptance bound per request.
	massLapseRouteBound = 2 * time.Second
	// massLapsePoolMaxConns: pgxpool's default floor, the pool #2535 ran
	// on (app.go pins 16 since #2537; this test keeps the tighter shape
	// so a regression of the class cannot hide behind headroom).
	massLapsePoolMaxConns = 4
	// massLapseSweeps: repeated sweeps, each re-lapsing all 8 victims.
	massLapseSweeps = 6
	// massLapseMinRounds: full route rounds that must complete while
	// the sweeps run.
	massLapseMinRounds = 2
	// massLapseNamespace / massLapseInternalToken: the pod-identity and
	// internal-secret credentials the agent seam and board-pending see.
	massLapseNamespace     = "default"
	massLapseInternalToken = "mass-lapse-internal"
)

// massLapseNudger counts deliveries (the sweep's evidence it actually
// worked the victims).
type massLapseNudger struct{ n atomic.Int64 }

func (m *massLapseNudger) Send(context.Context, string, board.NudgePayload) error {
	m.n.Add(1)
	return nil
}

// busyLiveness answers every assignee observed-busy (decideVictimV2's
// busy-belt branch).
type busyLiveness struct{}

func (busyLiveness) ObserveAssignees(_ context.Context, sess board.SessionObservations) board.SessionObservationResults {
	out := make(board.SessionObservationResults, len(sess.Refs))
	for _, ref := range sess.Refs {
		out[ref.SessionID] = board.AssigneeObservation{Observed: true, Exists: true, Busy: true}
	}
	return out
}

type massLapseShape struct {
	name     string
	ladderV3 bool
	// channel: "" = no presence_channels row, "fresh", "stale".
	channel string
	// authorityRows: publish an idle opencode session_presence row per
	// victim (the busy belt's row read needs one to resolve).
	authorityRows bool
	liveness      board.AssigneeLivenessSource
}

func TestIntegrationBoardMassLapseChaos(t *testing.T) {
	// board-pending's shared-secret gate (fails closed when unset).
	t.Setenv("LLMSAFESPACES_INTERNAL_TOKEN", massLapseInternalToken)
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://postgres:testpass@localhost:5433/llmsafespaces_test?sslmode=disable"
	}
	seedPool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Skipf("Skipping PG integration test: %v", err)
	}
	if err := seedPool.Ping(context.Background()); err != nil {
		t.Skipf("Skipping PG integration test: %v", err)
	}
	t.Cleanup(seedPool.Close)
	// Full teardown, registered AFTER Close so it runs first (LIFO): the
	// lane runs the app testharness's #2118 pins next against this SAME
	// database, and their MigrateUp replays the migrations from version
	// 0 when the job's psql bootstrap left no golang-migrate tracking
	// table. Residual board rows make 000036's replay violate
	// board_transitions_task_id_fkey and leave the DB dirty at version
	// 36 (PR #2579's red run) — the contract BoardSuite.TearDownSuite
	// already honors. Nothing this test minted may outlive it.
	t.Cleanup(func() { teardownMassLapse(t, seedPool) })

	for _, sh := range []massLapseShape{
		{name: "sessions_gone", ladderV3: true, channel: "fresh"},
		{name: "channel_stale", ladderV3: true, channel: "stale"},
		{name: "v2_busy_belt", ladderV3: false, authorityRows: true, liveness: busyLiveness{}},
	} {
		t.Run(sh.name, func(t *testing.T) { runMassLapse(t, dsn, seedPool, sh) })
	}
}

func runMassLapse(t *testing.T, dsn string, seedPool *pgxpool.Pool, sh massLapseShape) {
	ctx := context.Background()
	resetMassLapseTables(t, seedPool)

	pcfg, err := pgxpool.ParseConfig(dsn)
	require.NoError(t, err)
	pcfg.MaxConns = massLapsePoolMaxConns
	pool, err := pgxpool.NewWithConfig(ctx, pcfg)
	require.NoError(t, err)
	defer pool.Close()

	cfg := board.EngineConfig{
		AttemptsCap: 1000, // the victims are re-claimed every sweep — never exhaust
		// The probes' start/rearm routes claim bystander tasks every
		// round; the claim caps must never be what stops a victim from
		// being re-claimed for the next lapse.
		UserClaimCap:       1000,
		GlobalClaimCap:     1000,
		WorkerCap:          1000,
		LadderV3:           sh.ladderV3,
		LeaseDuration:      200 * time.Millisecond,
		NudgeMeasureWindow: 200 * time.Millisecond,
		ThrottleBackoff:    time.Hour,
		FailureBackoff:     time.Millisecond,
		DRRQuantum:         1,
		SweepInterval:      time.Second,
	}
	seedSvc := board.NewService(seedPool, cfg)
	owner := board.Actor{Kind: board.ActorUser, UserID: massLapseUser, Surface: board.SurfaceREST}

	// --- the victims: 8 claimed tasks in one workspace -----------------
	victimWS := seedMassLapseWorkspace(t, seedPool, "victims")
	switch sh.channel {
	case "fresh":
		_, err = seedPool.Exec(ctx, `INSERT INTO presence_channels (workspace_id, last_beat_at, agentd_instance, sessions_published)
			VALUES ($1, now(), 'agentd-new-pod', 0)`, victimWS)
	case "stale":
		_, err = seedPool.Exec(ctx, `INSERT INTO presence_channels (workspace_id, last_beat_at, agentd_instance, sessions_published)
			VALUES ($1, now() - interval '1 hour', 'agentd-dead-pod', $2)`, victimWS, massLapseVictims)
	}
	require.NoError(t, err)
	vp, err := seedSvc.CreateProject(ctx, owner, board.ProjectInput{Name: "victims-" + sh.name, TargetWorkspaceID: victimWS, WorkerSlots: 1000, Tags: []string{}}, "")
	require.NoError(t, err)
	ve := seedMassLapseEpic(t, seedSvc, seedPool, owner, vp.ID)
	for i := 0; i < massLapseVictims; i++ {
		_, err := seedSvc.CreateTask(ctx, owner, ve, "", board.TaskInput{Title: fmt.Sprintf("victim-%d", i), Description: "mass lapse",
			Tags: []string{}, AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "c1"}}}, "")
		require.NoError(t, err)
	}

	// lapseAll is "8 workers lose their pod at once": every ready victim
	// is (re-)claimed by a fresh worker, then every claim's lease is
	// aged past expiry in ONE statement and its assignee pointed at a
	// session that will never answer. Returns the victim count.
	gen := 0
	lapseAll := func() int {
		gen++
		if gen > 1 {
			// A fresh batch of 8 per cycle: the previous batch's rows
			// move through the ladder (nudged, reclaimed, cooled down)
			// and are swept again as they lapse, but every sweep must
			// see at least 8 workers that just lost their pod.
			for i := 0; i < massLapseVictims; i++ {
				_, err := seedSvc.CreateTask(ctx, owner, ve, "", board.TaskInput{Title: fmt.Sprintf("victim-%d-%d", gen, i), Description: "mass lapse",
					Tags: []string{}, AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "c1"}}}, "")
				require.NoError(t, err)
			}
		}
		for i := 0; i < 2*massLapseVictims; i++ {
			c, err := seedSvc.ClaimNext(ctx, fmt.Sprintf("worker-%d-%d", gen, i), victimWS)
			if err != nil || c == nil || c.Task == nil {
				break
			}
		}
		_, err := seedPool.Exec(ctx, `
			UPDATE tasks SET lease_expires_at = now() - interval '1 millisecond',
			       assignee_session = 'dead-' || id::text
			WHERE project_id = $1 AND claim_token IS NOT NULL`, vp.ID)
		require.NoError(t, err)
		if sh.authorityRows {
			_, err = seedPool.Exec(ctx, `
				INSERT INTO session_presence (session_id, workspace_id, state, state_since, harness, agentd_instance, published_at,
				                              reaction_seq, turn_seq, ask_episodes)
				SELECT 'dead-' || id::text, $2, 'idle', now(), 'opencode', 'agentd-dead-pod', now(), 0, 0, 0
				FROM tasks WHERE project_id = $1 AND claim_token IS NOT NULL
				ON CONFLICT (session_id) DO NOTHING`, vp.ID, victimWS)
			require.NoError(t, err)
		}
		var n int
		require.NoError(t, seedPool.QueryRow(ctx,
			`SELECT count(*) FROM tasks WHERE project_id=$1 AND claim_token IS NOT NULL AND lease_expires_at < now()`, vp.ID).Scan(&n))
		return n
	}

	// --- the production router over the SAME constrained pool ----------
	nudger := &massLapseNudger{}
	opts := []board.Option{board.WithNudgeSender(nudger.Send)}
	if sh.liveness != nil {
		opts = append(opts, board.WithLivenessSource(sh.liveness))
	}
	recon := board.NewReconciler(pool, cfg, opts...)
	// The bystander workspace is the pod identity the agent seam
	// authenticates as: every probe's writes land on its fixtures.
	bystanderWS := seedMassLapseWorkspace(t, seedPool, "bystander")
	r := newMassLapseRouter(t, pool, board.NewService(pool, cfg), bystanderWS)
	routes, err := massLapseBoardRoutes(r)
	require.NoError(t, err)

	// round may run on the prober goroutine: it returns errors instead
	// of calling require (FailNow is only legal on the test goroutine).
	round := func(collect func(rt gin.RouteInfo, code int, took time.Duration, answered bool)) error {
		fx, err := seedMassLapseBystander(seedSvc, seedPool, owner, bystanderWS)
		if err != nil {
			return err
		}
		for _, rt := range routes {
			method, path, body, err := massLapseRequest(rt, fx)
			if err != nil {
				return err
			}
			code, took, answered := massLapseCall(r, method, path, body)
			collect(rt, code, took, answered)
		}
		return nil
	}

	// Baseline on a quiet pool: the 5xx a route renders with no load at
	// all (a template the handler rejects as a server error) is not the
	// sweep's doing.
	baseline5xx := map[string]bool{}
	baselineCode := map[string]int{}
	var quietSlow []string
	require.NoError(t, round(func(rt gin.RouteInfo, code int, took time.Duration, answered bool) {
		baselineCode[rt.Method+" "+rt.Path] = code
		if !answered {
			quietSlow = append(quietSlow, rt.Method+" "+rt.Path)
		}
		if code >= 500 {
			baseline5xx[rt.Method+" "+rt.Path] = true
		}
	}))
	require.Empty(t, quietSlow, "quiet baseline: these routes did not answer within %s with no load at all", massLapseRouteBound)
	baselineKeys := make([]string, 0, len(baseline5xx))
	for k := range baseline5xx {
		baselineKeys = append(baselineKeys, k)
	}
	sort.Strings(baselineKeys)
	t.Logf("%s: %d board routes probed; quiet-baseline 5xx (timing still asserted): %v", sh.name, len(routes), baselineKeys)
	// The probes must reach the store, not bounce off the stubbed
	// identity tiers: one canary read per handler family answers 200
	// on the quiet pool (a 401/403 here means the family's requests
	// never got past auth, and its timings prove nothing).
	for _, canary := range []string{
		"GET /api/v1/me/tasks/:id",
		"GET /internal/v1/automation/board/tasks/:id",
		"GET /api/v1/internal/workspaces/:workspaceID/board-pending",
	} {
		require.Equal(t, http.StatusOK, baselineCode[canary], "quiet baseline: canary %s must authenticate and read the store", canary)
	}

	// --- chaos: repeated sweeps of 8 simultaneous lapses ----------------
	var (
		mu       sync.Mutex
		failures []string
		worst    = map[string]time.Duration{}
		rounds   atomic.Int64
	)
	stopProbe := make(chan struct{})
	probeDone := make(chan struct{})
	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() { close(stopProbe) })
		<-probeDone
	}
	defer stop() // a failing require below must not leave the prober running past the test
	go func() {
		defer close(probeDone)
		for {
			select {
			case <-stopProbe:
				return
			default:
			}
			err := round(func(rt gin.RouteInfo, code int, took time.Duration, answered bool) {
				key := rt.Method + " " + rt.Path
				mu.Lock()
				defer mu.Unlock()
				if took > worst[key] {
					worst[key] = took
				}
				switch {
				case !answered:
					failures = append(failures, fmt.Sprintf("%s: no answer within %s", key, massLapseRouteBound))
				case code >= 500 && !baseline5xx[key]:
					failures = append(failures, fmt.Sprintf("%s: %d after %s (quiet baseline was not 5xx)", key, code, took.Round(time.Millisecond)))
				}
			})
			if err != nil {
				mu.Lock()
				failures = append(failures, "probe round: "+err.Error())
				mu.Unlock()
				return
			}
			rounds.Add(1)
		}
	}()

	sweepCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	firstSweepNudges := int64(-1)
	for i := 0; i < massLapseSweeps || rounds.Load() < massLapseMinRounds; i++ {
		n := lapseAll()
		require.GreaterOrEqual(t, n, massLapseVictims, "sweep %d must start with at least %d lapsed victims", i, massLapseVictims)
		before := nudger.n.Load()
		_, err := recon.Sweep(sweepCtx)
		require.NoError(t, err, "sweep %d", i)
		if i == 0 {
			firstSweepNudges = nudger.n.Load() - before
		}
		if i > 60 {
			t.Fatalf("the prober completed only %d rounds in %d sweeps", rounds.Load(), i)
		}
	}
	stop()

	keys := make([]string, 0, len(worst))
	for k := range worst {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var report strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&report, "  %-72s worst %-6s quiet %d\n", k, worst[k].Round(time.Millisecond), baselineCode[k])
	}
	t.Logf("%s: %d routes × %d rounds during %d+ sweeps of %d victims (pool MaxConns=%d), nudges=%d\n%s",
		sh.name, len(routes), rounds.Load(), massLapseSweeps, massLapseVictims, massLapsePoolMaxConns, nudger.n.Load(), report.String())
	require.Equal(t, len(routes), len(worst), "every board route must have been probed during the sweeps")
	// The acceptance assertion first (non-fatal), so a red run always
	// names the routes that stalled, then the fan-out evidence.
	assert.Empty(t, failures, "every board route must answer within %s while %d victims are swept", massLapseRouteBound, massLapseVictims)
	if sh.name == "sessions_gone" {
		assert.Equal(t, int64(massLapseVictims), firstSweepNudges,
			"the first sweep must nudge all %d lapsed victims (the 8-wide fan-out this test exists for)", massLapseVictims)
	}
}

// massLapseBoardHandlers are the handler families that serve the board:
// a route is selected by its HANDLER (gin's RouteInfo.Handler names the
// bound method), never by path prefix, so a board route registered
// under any prefix is probed without editing this list.
var massLapseBoardHandlers = []string{
	"handlers.(*BoardHandler).",                // the /api/v1/me/* REST projection
	"handlers.(*PodAutomationHandler).Board",   // the agent/MCP seam (/internal/v1/automation/board/*)
	"handlers.(*InternalBoardPendingHandler).", // the controller's idle-suspend veto poll
}

// massLapseBoardRoutes is the board route inventory, read from the
// production route table. Every board handler family must contribute,
// and a route whose PATH says board but whose handler is not in a
// selected family fails the test (a new board handler type must be
// added to massLapseBoardHandlers, not silently skipped).
func massLapseBoardRoutes(r *gin.Engine) ([]gin.RouteInfo, error) {
	var out []gin.RouteInfo
	perFamily := make([]int, len(massLapseBoardHandlers))
	var unselected []string
	for _, rt := range r.Routes() {
		selected := false
		for i, fam := range massLapseBoardHandlers {
			if strings.Contains(rt.Handler, fam) {
				perFamily[i]++
				selected = true
				break
			}
		}
		switch {
		case selected:
			out = append(out, rt)
		case strings.Contains(strings.ToLower(rt.Path), "board"):
			unselected = append(unselected, fmt.Sprintf("%s %s (%s)", rt.Method, rt.Path, rt.Handler))
		}
	}
	if len(unselected) > 0 {
		return nil, fmt.Errorf("board-path routes served by a handler outside massLapseBoardHandlers: %v", unselected)
	}
	for i, n := range perFamily {
		if n == 0 {
			return nil, fmt.Errorf("no route registered for board handler family %q: the mass-lapse router is not wiring it", massLapseBoardHandlers[i])
		}
	}
	sort.Slice(out, func(i, j int) bool {
		// Reads first, then writes, then deletes: one round exercises
		// every route against the fresh fixtures before it destroys them.
		rank := func(m string) int {
			switch m {
			case http.MethodGet:
				return 0
			case http.MethodDelete:
				return 2
			}
			return 1
		}
		if rank(out[i].Method) != rank(out[j].Method) {
			return rank(out[i].Method) < rank(out[j].Method)
		}
		return out[i].Method+out[i].Path < out[j].Method+out[j].Path
	})
	return out, nil
}

type massLapseFixture struct{ workspace, project, epic, task, task2 string }

// massLapseRequest renders one route against the round's fixtures.
// Every path parameter must have a template, so a new board route with
// a new parameter fails here instead of going unprobed. An :id binds by
// the collection segment before it (projects/epics/tasks), on every
// prefix.
func massLapseRequest(rt gin.RouteInfo, fx massLapseFixture) (method, path, body string, err error) {
	segs := strings.Split(rt.Path, "/")
	for i, s := range segs {
		if !strings.HasPrefix(s, ":") {
			continue
		}
		prev := ""
		if i > 0 {
			prev = segs[i-1]
		}
		switch {
		case s == ":id" && prev == "projects":
			segs[i] = fx.project
		case s == ":id" && prev == "epics":
			segs[i] = fx.epic
		case s == ":id" && prev == "tasks":
			segs[i] = fx.task
		case s == ":dependsOnId":
			segs[i] = fx.task2
		case s == ":subId":
			segs[i] = uuid.New().String()
		case s == ":workspaceID" && prev == "workspaces":
			segs[i] = fx.workspace
		default:
			return "", "", "", fmt.Errorf("board route %s %s has path parameter %s with no request template in massLapseRequest", rt.Method, rt.Path, s)
		}
	}
	path = strings.Join(segs, "/")
	var q []string
	if rt.Method == http.MethodGet && strings.HasSuffix(path, "/search") {
		q = append(q, "q=probe")
	}
	if strings.Contains(rt.Handler, "(*PodAutomationHandler).") {
		// The agent seam resolves the pod's workspace from the query
		// (resolve: query first, then body) and binds it to the SA.
		q = append(q, "workspaceID="+fx.workspace)
	}
	if len(q) > 0 {
		path += "?" + strings.Join(q, "&")
	}
	switch rt.Method {
	case http.MethodPost, http.MethodPut, http.MethodPatch:
		body = `{}`
	}
	return rt.Method, path, body, nil
}

// massLapseCall serves one request with the bound. A request that has
// not answered by the bound is reported unanswered; the handler is
// still given 10s (its context deadline) to unwind before the test
// moves on, so one hang does not pile up goroutines on the pool. Every
// request carries all three credentials: the user bearer (the /me
// stub auth), the same bearer as the pod SA token (the stubbed
// TokenReview), and the internal shared secret (board-pending).
func massLapseCall(r *gin.Engine, method, path, body string) (int, time.Duration, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req := httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+massLapseUser)
	req.Header.Set("X-Internal-Token", massLapseInternalToken)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	done := make(chan struct{})
	start := time.Now()
	go func() {
		defer close(done)
		r.ServeHTTP(w, req)
	}()
	select {
	case <-done:
		return w.Code, time.Since(start), true
	case <-time.After(massLapseRouteBound):
		<-done
		return w.Code, time.Since(start), false
	}
}

// massLapseWorkspaceLookup is the agent seam's workspace → owner
// consult: the bystander workspace belongs to the test user.
type massLapseWorkspaceLookup struct{ ws string }

func (l massLapseWorkspaceLookup) GetWorkspace(_ context.Context, id string) (*types.WorkspaceMetadata, error) {
	if id != l.ws {
		return nil, nil
	}
	return &types.WorkspaceMetadata{ID: id, UserID: massLapseUser}, nil
}

// newMassLapseRouter is the production router with every board handler
// family wired the way app.go wires it, over the ONE constrained pool:
// the REST projection, the pod-identity automation seam (board service,
// presence, generation and subscription stores — app.go's
// SetBoardService block), and board-pending. Only the identity tiers
// are stubbed: the user JWT and the pod's TokenReview (answered as the
// bystander workspace's service account).
func newMassLapseRouter(t *testing.T, pool *pgxpool.Pool, svc *board.Service, podWS string) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	log, err := apilogger.New(false, "error", "json")
	require.NoError(t, err)
	auth := &imocks.MockAuthMiddlewareService{}
	met := &imocks.MockMetricsService{}
	met.On("RecordRequest", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()
	met.On("IncrementActiveConnections", mock.Anything, mock.Anything).Maybe()
	met.On("DecrementActiveConnections", mock.Anything, mock.Anything).Maybe()
	auth.On("AuthMiddleware").Return(gin.HandlerFunc(func(c *gin.Context) {
		hdr := c.GetHeader("Authorization")
		if !strings.HasPrefix(hdr, "Bearer ") || len(hdr) == len("Bearer ") {
			c.AbortWithStatus(http.StatusUnauthorized)
			return
		}
		c.Set("userID", strings.TrimPrefix(hdr, "Bearer "))
		c.Next()
	}))
	auth.On("GetUserID", mock.Anything).Maybe().Return(massLapseUser)
	s := &mockServices{auth: auth, metrics: met}

	subs := board.NewSubscriptionStore(pool)
	rest := handlers.NewBoardHandler(svc)
	rest.SetBoardSubscriptions(subs, pool)

	cs := k8sfake.NewSimpleClientset()
	cs.PrependReactor("create", "tokenreviews", func(action k8stesting.Action) (bool, runtime.Object, error) {
		tr := action.(k8stesting.CreateAction).GetObject().(*authv1.TokenReview)
		tr.Status = authv1.TokenReviewStatus{
			Authenticated: true,
			User:          authv1.UserInfo{Username: "system:serviceaccount:" + massLapseNamespace + ":workspace-" + podWS},
		}
		return true, tr, nil
	})
	pod := handlers.NewPodAutomationHandlerFromClientset(cs, massLapseWorkspaceLookup{ws: podWS}, nil, nil, massLapseNamespace)
	pod.SetLogger(log)
	pod.SetBoardService(svc)
	pod.SetPresenceStore(board.NewPresenceStore(pool))
	pod.SetGenerationStore(board.NewGenerationStore(pool))
	pod.SetBoardSubscriptions(subs, pool)

	return NewRouter(s, log, nil, RouterConfig{
		BoardHandler:                rest,
		PodAutomationHandler:        pod,
		InternalBoardPendingHandler: handlers.NewInternalBoardPendingHandler(svc),
	})
}

func resetMassLapseTables(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	_, err := pool.Exec(ctx, `
		TRUNCATE TABLE board_events, board_transitions, board_dependencies, board_sweeps, board_subscriptions, tasks, epics, projects,
			board_config_defaults, board_project_config_overrides, session_presence, presence_channels
		CASCADE`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ($1, $1, 'mass-lapse@example.com', 'hash', true, 'user')
		ON CONFLICT (id) DO NOTHING`, massLapseUser)
	require.NoError(t, err)
	// Legacy-suite isolation (the BoardSuite harness's own opt-out): no
	// stage personas, so a probe's move/start renders no reviewer spawn.
	_, err = pool.Exec(ctx, `
		INSERT INTO board_config_defaults (user_id, key, value) VALUES ($1, 'stagePersonas', '{}'::jsonb)
		ON CONFLICT (user_id, key) DO NOTHING`, massLapseUser)
	require.NoError(t, err)
}

func seedMassLapseWorkspace(t *testing.T, pool *pgxpool.Pool, name string) string {
	t.Helper()
	id := uuid.New().String()
	_, err := pool.Exec(context.Background(), `
		INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		VALUES ($1, $2, $3, 'default', now(), now())`, id, massLapseUser, "ws-"+name+"-"+id[:8])
	require.NoError(t, err)
	return id
}

func seedMassLapseEpic(t *testing.T, svc *board.Service, pool *pgxpool.Pool, owner board.Actor, projectID string) string {
	t.Helper()
	ctx := context.Background()
	e, err := svc.CreateEpic(ctx, owner, projectID, "", board.EpicInput{Title: "mass-lapse", Outcome: "chaos"}, "")
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE epics SET status=$1 WHERE id=$2`, board.EpicActive, e.ID)
	require.NoError(t, err)
	return e.ID
}

// seedMassLapseBystander mints one round's fixtures in their own
// workspace/project: the routes' writes (archive, delete, pause …) land
// here, never on the victims. Runs on the prober goroutine: errors, not
// require.
func seedMassLapseBystander(svc *board.Service, pool *pgxpool.Pool, owner board.Actor, ws string) (massLapseFixture, error) {
	ctx := context.Background()
	p, err := svc.CreateProject(ctx, owner, board.ProjectInput{Name: "bystander-" + uuid.New().String()[:8], TargetWorkspaceID: ws, Tags: []string{}}, "")
	if err != nil {
		return massLapseFixture{}, err
	}
	e, err := svc.CreateEpic(ctx, owner, p.ID, "", board.EpicInput{Title: "bystander", Outcome: "probe"}, "")
	if err != nil {
		return massLapseFixture{}, err
	}
	if _, err := pool.Exec(ctx, `UPDATE epics SET status=$1 WHERE id=$2`, board.EpicActive, e.ID); err != nil {
		return massLapseFixture{}, err
	}
	fx := massLapseFixture{workspace: ws, project: p.ID, epic: e.ID}
	for i, dst := range []*string{&fx.task, &fx.task2} {
		tk, err := svc.CreateTask(ctx, owner, e.ID, "", board.TaskInput{Title: fmt.Sprintf("bystander-%d", i), Description: "bystander", Tags: []string{},
			AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "c1"}}}, "")
		if err != nil {
			return massLapseFixture{}, err
		}
		*dst = tk.ID
	}
	return fx, nil
}

// teardownMassLapse removes every row this test created: the board
// tables (truncated, the BoardSuite.TearDownSuite contract), then the
// test's own workspaces and user.
func teardownMassLapse(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	_, err := pool.Exec(ctx, `
		TRUNCATE TABLE board_events, board_transitions, board_dependencies, board_sweeps, board_subscriptions, tasks, epics, projects,
			board_config_defaults, board_project_config_overrides, session_presence, presence_channels
		CASCADE`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `DELETE FROM workspaces WHERE user_id = $1`, massLapseUser)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, massLapseUser)
	require.NoError(t, err)
}
