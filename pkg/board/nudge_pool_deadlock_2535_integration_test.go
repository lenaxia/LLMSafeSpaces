// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// nudge_pool_deadlock_2535_integration_test.go — born-red reproduction
// for issue #2535: deliverLadderNudges' per-victim goroutine holds a
// board-pool connection across stampLadderNudgeTx's transaction
// (s.store.pool.Begin) while nudgeOrdinalAnchorTx, inside that same
// transaction, calls ladderV3Active -> s.presence.ChannelState, which
// acquires a SECOND connection from the identical pool
// (service.go:NewService wires store and presence over the same
// *pgxpool.Pool). With N concurrent nudges >= the pool's MaxConns,
// every goroutine holds slot 1 waiting on slot 2 that no goroutine
// ever releases: full pool exhaustion, no deadline on the acquire, and
// the sweep (and every other board route sharing the pool) hangs
// forever.
//
// This suite builds its OWN pool (deliberately small MaxConns) rather
// than using BoardSuite's shared s.pool, because the shared suite pool
// is sized for everything else the harness does concurrently and
// would mask the exhaustion.
package board_test

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/suite"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// nudgePoolDeadlockMaxConns is deliberately BELOW
// boardNudgeDeliveryConcurrency (8): with this few connections and
// nudgeVictimCount concurrent victims, the double-acquire inside one
// held transaction exhausts the pool deterministically rather than
// only under incidental load. Matches the brief's "2-4" range.
const nudgePoolDeadlockMaxConns = 3

// nudgeVictimCount >= nudgePoolDeadlockMaxConns so that every pool slot
// is taken by a Begin() before any goroutine reaches its second
// acquire — the deadlock is deterministic, not a race that sometimes
// resolves.
const nudgeVictimCount = 6

// nudgePoolDeadlockBound is the time a correct sweep must finish
// within. It is generous for CI jitter yet far below what a real
// deadlock would ever recover from on its own (an acquire with no
// deadline hangs indefinitely) — a correct build finishes in
// milliseconds; this only needs to distinguish "fast" from "forever".
const nudgePoolDeadlockBound = 20 * time.Second

type NudgePoolDeadlockSuite struct {
	suite.Suite
	// sharedPool drives the harness (project/epic/task mint, claims):
	// ordinary-sized, so seeding itself never contends.
	sharedPool *pgxpool.Pool
	// smallPool is the board engine's own pool under test: capped to
	// nudgePoolDeadlockMaxConns, mirroring a production board pool
	// that never overrides pgxpool's MaxConns default on a small host
	// (api/internal/app/app.go's board pool construction, #1698).
	smallPool *pgxpool.Pool
}

func TestNudgePoolDeadlockSuite(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://postgres:testpass@localhost:5433/llmsafespaces_test?sslmode=disable"
	}
	sharedPool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Skipf("Skipping PG integration test: %v", err)
	}
	if err := sharedPool.Ping(context.Background()); err != nil {
		t.Skipf("Skipping PG integration test: %v", err)
	}

	smallCfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse small-pool config: %v", err)
	}
	smallCfg.MaxConns = nudgePoolDeadlockMaxConns
	smallPool, err := pgxpool.NewWithConfig(context.Background(), smallCfg)
	if err != nil {
		t.Fatalf("construct small pool: %v", err)
	}

	suite.Run(t, &NudgePoolDeadlockSuite{sharedPool: sharedPool, smallPool: smallPool})
}

func (s *NudgePoolDeadlockSuite) SetupTest() {
	ctx := context.Background()
	_, err := s.sharedPool.Exec(ctx, `
		TRUNCATE TABLE board_events, board_transitions, board_dependencies, board_sweeps, board_subscriptions, tasks, epics, projects,
			board_config_defaults, board_project_config_overrides, session_presence, presence_channels
		CASCADE
	`)
	s.Require().NoError(err)
	_, err = s.sharedPool.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ($1, $1, 'board-test@example.com', 'hash', true, 'user')
		ON CONFLICT (id) DO NOTHING
	`, testUser)
	s.Require().NoError(err, "users row must exist (FK target)")
	_, err = s.sharedPool.Exec(ctx, `
		INSERT INTO board_config_defaults (user_id, key, value)
		VALUES ($1, 'stagePersonas', '{}'::jsonb)
		ON CONFLICT (user_id, key) DO NOTHING
	`, testUser)
	s.Require().NoError(err)
}

func (s *NudgePoolDeadlockSuite) TearDownSuite() {
	s.smallPool.Close()
}

// seedLapsedNudgeVictims builds N claimed, lapsed, presence-silent
// tasks in one workspace: exactly the shape rc1Reclaims selects
// (stage=in_progress, lease expired, not pending_input) and
// decideVictimV3 routes to v3DecideNudge (no session_presence row for
// the assignee at all, so every row==nil early-out in decideV3 falls
// through to the quiet nudge arm; no busy-map entry, so the busy-belt
// veto in decideVictimV3 cannot fire either). The workspace's
// presence_channels row makes ladderV3Active(ws) observe a FRESH,
// non-stale channel, which is what arms the v3 coverage gate per
// ladder_v3.go's own doc comment — the exact consult
// stampLadderNudgeTx's nudgeOrdinalAnchorTx re-runs while holding the
// stamp's transaction.
func (s *NudgePoolDeadlockSuite) seedLapsedNudgeVictims(svc *board.Service, n int) []*board.Task {
	ctx := context.Background()
	wsID := s.seedWorkspace()

	// The coverage-gate's own fact (ladder_v3.go:107-118): a channel
	// row with a FRESH last_beat_at is the only way ladderV3Active
	// returns true. Writing it directly matches what agentd's presence
	// publisher would have written; this suite never spawns a real
	// publisher.
	_, err := s.sharedPool.Exec(ctx, `
		INSERT INTO presence_channels (workspace_id, last_beat_at, agentd_instance, sessions_published)
		VALUES ($1, now(), 'test-agentd', 0)
		ON CONFLICT (workspace_id) DO UPDATE SET last_beat_at = now()`, wsID)
	s.Require().NoError(err)

	p, err := svc.CreateProject(ctx, s.owner(),
		board.ProjectInput{Name: "proj-2535-" + wsID, TargetWorkspaceID: wsID, WorkerSlots: n, Tags: []string{}}, "")
	s.Require().NoError(err)
	e, err := svc.CreateEpic(ctx, s.owner(), p.ID, "", board.EpicInput{Title: "epic-2535", Outcome: "repro #2535"}, "")
	s.Require().NoError(err)
	// ClaimNext's candidate predicate requires e.status='active'
	// (engine.go) — CreateEpic mints drafts, so the harness's own
	// seedEpic pattern is followed here: flip it directly.
	_, err = s.sharedPool.Exec(ctx, `UPDATE epics SET status=$1 WHERE id=$2`, board.EpicActive, e.ID)
	s.Require().NoError(err)

	tasks := make([]*board.Task, 0, n)
	for i := 0; i < n; i++ {
		crit := []board.AcceptanceCriterion{{Text: "c1", Met: false}}
		_, err := svc.CreateTask(ctx, s.owner(), e.ID, "",
			board.TaskInput{Title: fmt.Sprintf("victim-%d", i), Description: "2535 repro", Tags: []string{}, AcceptanceCriteria: crit}, "")
		s.Require().NoError(err)

		c, err := svc.ClaimNext(ctx, fmt.Sprintf("worker-%d-%s", i, wsID), wsID)
		s.Require().NoError(err)
		s.Require().NotNil(c.Task)
		s.Require().False(c.Escalated)

		// Age the lease past expiry and strip any assignee_session a
		// claim mint may have left — the "never published" shape
		// decideV3's row==nil path requires: a session that HAS
		// published would carry a session_presence row and take a
		// different (non-quiet) arm.
		_, err = s.sharedPool.Exec(ctx, `
			UPDATE tasks SET lease_expires_at = now() - interval '1 millisecond', assignee_session = $2
			WHERE id = $1`, c.Task.ID, fmt.Sprintf("never-published-%d", i))
		s.Require().NoError(err)

		tasks = append(tasks, c.Task)
	}
	return tasks
}

// TestPin_2535_DeliverLadderNudgesPoolExhaustion is the born-red pin:
// on the unfixed code, N concurrent nudge deliveries against a
// MaxConns-capped board pool each hold one connection in
// stampLadderNudgeTx's Begin() and block forever acquiring a second
// one inside nudgeOrdinalAnchorTx -> ladderV3Active -> ChannelState's
// QueryRow — so deliverLadderNudges (and the Sweep that calls it)
// never returns. The pin bounds the wait and FAILS LOUDLY (instead of
// hanging the whole `go test` run / CI job) when the sweep does not
// converge within nudgePoolDeadlockBound.
func (s *NudgePoolDeadlockSuite) TestPin_2535_DeliverLadderNudgesPoolExhaustion() {
	nudger := &fakeNudger{}
	cfg := board.EngineConfig{
		AttemptsCap:        3,
		LadderV3:           true,
		LeaseDuration:      2 * time.Second,
		NudgeMeasureWindow: 200 * time.Millisecond,
		ThrottleBackoff:    time.Hour,
		FailureBackoff:     500 * time.Millisecond,
		DRRQuantum:         1,
		SweepInterval:      time.Second,
	}

	// The service that SEEDS the fixtures runs over the ordinary shared
	// pool (claim minting must not itself contend for the three slots
	// under test). The RECONCILER under test runs over the small pool —
	// the same pool board.Service's store and presence wrap in
	// production (app.go's single boardPool for both NewStore and
	// NewPresenceStore).
	seedSvc := board.NewService(s.sharedPool, cfg)
	recon := board.NewReconciler(s.smallPool, cfg, board.WithNudgeSender(nudger.Send))

	s.seedLapsedNudgeVictims(seedSvc, nudgeVictimCount)

	done := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), nudgePoolDeadlockBound)
		defer cancel()
		_, err := recon.Sweep(ctx)
		done <- err
	}()

	select {
	case err := <-done:
		s.Require().NoError(err, "Sweep must converge, not fail with a pool/context error")
		s.GreaterOrEqual(nudger.count(), 1,
			"at least one of the %d lapsed victims must have been nudged for this pin to mean anything", nudgeVictimCount)
	case <-time.After(nudgePoolDeadlockBound):
		s.Require().Fail("deliverLadderNudges deadlocked",
			"Sweep did not return within %s with %d concurrent nudge deliveries against a %d-conn board pool "+
				"(stampLadderNudgeTx holds a Begin() while nudgeOrdinalAnchorTx's ladderV3Active->ChannelState "+
				"acquires a SECOND connection from the SAME pool — issue #2535)",
			nudgePoolDeadlockBound, nudgeVictimCount, nudgePoolDeadlockMaxConns)
	}
}

// --- local seed helpers (this suite uses its own pool pair, so it
// cannot reuse BoardSuite's s.pool-bound seedWorkspace/owner) --------

func (s *NudgePoolDeadlockSuite) seedWorkspace() string {
	id := uuid.New().String()
	_, err := s.sharedPool.Exec(context.Background(),
		`INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		 VALUES ($1, $2, $3, 'default', now(), now())`, id, testUser, "ws-2535-"+id[:8])
	s.Require().NoError(err)
	return id
}

func (s *NudgePoolDeadlockSuite) owner() board.Actor {
	return board.Actor{Kind: board.ActorUser, UserID: testUser, Surface: board.SurfaceREST}
}
