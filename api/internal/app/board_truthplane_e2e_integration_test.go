// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_truthplane_e2e_integration_test.go — the 2026-12-19/20
// pickup-starvation storm's E2E battery, over REAL wiring: the real
// sessionindex service (the production truth-plane feed's drainer —
// RecordMessage → UpsertSessionMessage, the row-creating, phrase-minting
// writer) over the real database service over the harness's Postgres;
// the real board engine (claim, spawn-stamp, reconciler sweep); the
// real production consult adapters (boardTurnEvidence / boardDeathSource
// — the storm's fixes). The three legs:
//
//	feed     a message event through the production feed lands an index
//	         row (message_count, the minted phrase) and the consults
//	         answer TRUTHFULLY — a registered, turned worker past grace
//	         is never falsely deaded by the scan or the phantom arm.
//	         This leg is the one the storm never had: the feed's
//	         silence on b7e9c337 is what armed the false verdicts, and
//	         nothing exercised the feed→consults chain against a real
//	         store.
//	storm    the feed DEAD (the b7e9c337 shape: no registration, the
//	         transport unwired) → the death/turn-evidence consults
//	         answer UNKNOWN → the spawn-death scan mints NOTHING (no
//	         verdict from unreachability) → the phantom/RC1 chain
//	         converges the row claimable with the accounting INTACT
//	         (failure_count ≤ attempts across two sweeps and a fresh
//	         episode — the 6-vs-3 shape, replayed end to end and
//	         refused).
//	surface  the truth_plane health line: a fed workspace reads fresh;
//	         a claims-carrying workspace whose feed never registered
//	         reads NeverRegistered + Degraded — the storm's exact
//	         signature, on a surface a human reads (the #2100 rule
//	         applied to the plane the verdicts consume). Before this
//	         line existed, the blindness surfaced only as a WARN log
//	         nothing gated on.
//
// BORN-RED EVIDENCE (the test-integrity gate, rule:14 — recorded
// 2026-12-20 first-hand, scratch tree HEAD + `git revert --no-commit
// 1024f3ab8`: the pre-#2425 production shape with THIS file present and
// unmodified): leg B REDS at BOTH of its storm pins —
//   no-verdict pin  the spawn-death scan minted a spawn_failed verdict
//                   from the unreachable consult (reason=
//                   session_record_gone, surface=spawn_death_scan) — the
//                   storm's false death from an ABSENT truth plane;
//   accounting pin  failure_count=2 against attempts=1 after the second
//                   sweep — the SAME episode counted twice (the gate
//                   deleted; the storm's live 6-vs-3 shape).
// Leg A passes on the pre-fix tree — a REGISTERED, turned worker is
// answered truthfully even by the pre-fix mappings (the false fire is
// the ABSENT shape, exactly what leg B isolates); leg C is unreached
// behind leg B's reds. On the fixed tree all three legs are green.
//
// Every leg runs production code end to end; the only doubles are the
// spawner identity stamps (the harness's recordingSpawner posture) —
// the feed, the writer, the consult adapters, the engine, and the store
// are production code.

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/services/database"
	"github.com/lenaxia/llmsafespaces/api/internal/services/sessionindex"
	"github.com/lenaxia/llmsafespaces/api/internal/testharness"
	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// truthPlaneAccounting is the failure-accounting view of one task row.
type truthPlaneAccounting struct {
	failures, attempts int
	stage              string
}

func accountingSnapshot(t *testing.T, pool *pgxpool.Pool, taskID string) truthPlaneAccounting {
	t.Helper()
	var r truthPlaneAccounting
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT failure_count, attempts, stage FROM tasks WHERE id=$1`, taskID).
		Scan(&r.failures, &r.attempts, &r.stage))
	return r
}

// truthPlaneSeed builds one project + active epic + task inside the
// GIVEN workspace (the legs share one workspace so the worker's claim
// scope and the health perimeter see every project), and returns the
// pieces the legs use.
func truthPlaneSeed(t *testing.T, pool *pgxpool.Pool, svc *board.Service, wsID, title string) (task *board.Task) {
	t.Helper()
	ctx := context.Background()
	owner := board.Actor{Kind: board.ActorUser, UserID: integTestUser, Surface: board.SurfaceREST}
	p, err := svc.CreateProject(ctx, owner, board.ProjectInput{
		Name: "proj-truthplane-" + title, TargetWorkspaceID: wsID, WorkerSlots: 2, Tags: []string{},
	}, "")
	require.NoError(t, err)
	e, err := svc.CreateEpic(ctx, owner, p.ID, "", board.EpicInput{Title: "epic-" + title, Outcome: "ship"}, "")
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE epics SET status='active' WHERE id=$1`, e.ID)
	require.NoError(t, err)
	task, err = svc.CreateTask(ctx, owner, e.ID, "", board.TaskInput{
		Title: title, Description: "seeded charter for " + title, Tags: []string{},
		AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "c1"}, {Text: "c2"}},
	}, "")
	require.NoError(t, err)
	return task
}

func TestIntegrationBoardTruthPlane_FeedConsultsAndSweep(t *testing.T) {
	h := testharness.New(t)
	pool := h.Pool()
	ctx := h.NewContext()
	_, err := pool.Exec(ctx, `
		TRUNCATE TABLE board_events, board_transitions, board_dependencies, board_sweeps, tasks, epics, projects
		CASCADE
	`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ($1, $1, $2, 'hash', true, 'user')
		ON CONFLICT (id) DO NOTHING
	`, integTestUser, integTestUser+"@example.com")
	require.NoError(t, err)

	// The REAL database service over the harness's sql handle: the real
	// UpsertSessionMessage writer (row-creating, phrase-minting) — no
	// fake, no reimplementation.
	dbSvc := &database.Service{DB: h.SQLDB()}
	// The REAL feed service (the production drainer).
	feed := sessionindex.New(dbSvc, nil)
	require.NoError(t, feed.Start())
	t.Cleanup(func() { _ = feed.Stop() })

	spawner := &recordingSpawner{}
	// The suite-tuned engine config (the harness_test.go posture): the
	// short leases and small backoffs make the sweep arms observable;
	// the legs pin their own lease/grace state explicitly.
	cfg := board.EngineConfig{
		AttemptsCap:        3,
		LeaseDuration:      200 * time.Millisecond,
		NudgeMeasureWindow: 200 * time.Millisecond,
		ThrottleBackoff:    time.Hour,
		FailureBackoff:     500 * time.Millisecond,
		DRRQuantum:         1,
		SweepInterval:      time.Second,
		WorkerCap:          8,
	}
	svc := board.NewService(pool, cfg,
		board.WithWorkerSpawner(spawner.Spawn),
	)
	wsID := uuid.NewString()
	_, err = pool.Exec(ctx, `INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		VALUES ($1::uuid, $2, $3, 'default', now(), now())`, wsID, integTestUser, "ws-"+wsID[:8])
	require.NoError(t, err)
	task1 := truthPlaneSeed(t, pool, svc, wsID, "truthplane-fed")

	// ---- LEG A: the feed lands the truth plane; the consults answer
	// truthfully; a registered, turned worker is never falsely deaded.
	claim1, err := svc.ClaimNext(ctx, "worker-"+wsID, wsID)
	require.NoError(t, err)
	require.Equal(t, task1.ID, claim1.TaskID)
	assignee := "ses-truthplane-fed-worker-1"
	_, err = pool.Exec(ctx, `UPDATE tasks SET assignee_session=$2 WHERE id=$1`, task1.ID, assignee)
	require.NoError(t, err)

	// The production feed events: two messages on the worker's session.
	for i := 0; i < 2; i++ {
		feed.RecordMessage(wsID, assignee, "truthplane", time.Now().UTC())
	}
	require.Eventually(t, func() bool {
		var n int
		err := pool.QueryRow(ctx,
			`SELECT message_count FROM session_index WHERE workspace_id=$1 AND session_id=$2`,
			wsID, assignee).Scan(&n)
		return err == nil && n == 2
	}, 10*time.Second, 50*time.Millisecond, "the feed's events land as index rows within the bounded window")

	// The row carries its MINTED phrase (#1850: the INSERT leg mints the
	// durable identity in the same statement).
	var phrase string
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT short_id FROM session_index WHERE workspace_id=$1 AND session_id=$2`,
		wsID, assignee).Scan(&phrase))
	require.NotEmpty(t, phrase, "the row is born with its minted phrase")

	// The PRODUCTION consults answer truthfully about the fed session:
	// the turn evidence reports the real count (never unknown, never
	// zero); the death source reports not-gone (a live row).
	evSrc := &boardTurnEvidence{pool}
	n, err := evSrc.SessionTurnEvidence(ctx, assignee)
	require.NoError(t, err)
	require.Equal(t, 2, n, "the turn evidence answers the REAL count — never zero, never unknown")
	deathSrc := &boardDeathSource{pool}
	gone, err := deathSrc.SessionRecordGone(ctx, assignee)
	require.NoError(t, err)
	require.False(t, gone, "a live registered row is not gone")

	// The scan consults the registered worker past grace: the row is
	// present and turned — the scan must NOT fire, the phantom arm must
	// NOT reap (the owner resolves), the claim must survive INTACT.
	_, err = pool.Exec(ctx,
		`UPDATE tasks SET stage_entered_at = now() - interval '1 hour',
			lease_expires_at = now() + interval '10 minutes' WHERE id=$1`, task1.ID)
	require.NoError(t, err)
	recon := board.NewReconciler(pool, board.DefaultEngineConfig(),
		board.WithDeathSource(deathSrc),
		board.WithTurnEvidenceSource(evSrc),
	)
	_, err = recon.Sweep(ctx)
	require.NoError(t, err)
	require.Len(t, scanFailedEvents(t, pool, task1.ID), 0,
		"a registered, turned worker past grace mints NO failed-fire verdict")
	var fc int
	require.NoError(t, pool.QueryRow(ctx, `SELECT failure_count FROM tasks WHERE id=$1`, task1.ID).Scan(&fc))
	require.Equal(t, 0, fc, "the live worker's episode is untouched")

	// ---- LEG B: the storm replay — the feed DEAD (no events ever), the
	// transport unwired (the b7e9c337 shape). The scan's consults answer
	// UNKNOWN: no verdict from unreachability. The convergence arms run;
	// the accounting holds across the phantom→RC1 chain and a fresh
	// episode.
	// Leg B isolates its own project: the DRR's project-ordering serves
	// ONE project per drive round, and project1 (task1 claimed live, no
	// backlog) wins first. The pause removes it from candidacy WITHOUT
	// touching its live lease (the #1747 lever's own contract) — task1's
	// claim survives for leg C's health assertion.
	_, err = pool.Exec(ctx, `UPDATE projects SET paused=true WHERE id=(SELECT project_id FROM tasks WHERE id=$1)`, task1.ID)
	require.NoError(t, err)
	task2 := truthPlaneSeed(t, pool, svc, wsID, "truthplane-blind")
	claim2, err := svc.ClaimNext(ctx, "worker-blind-"+wsID, wsID)
	require.NoError(t, err)
	require.Equal(t, task2.ID, claim2.TaskID)
	blind := "ses-truthplane-blind-worker-2"
	_, err = pool.Exec(ctx, `UPDATE tasks SET assignee_session=$2 WHERE id=$1`, task2.ID, blind)
	require.NoError(t, err)
	// NO feed events for `blind` — the transport is unwired (the storm's
	// precondition; the index has no row for this session at any lag).
	_, err = pool.Exec(ctx,
		`UPDATE tasks SET stage_entered_at = now() - interval '1 hour',
			last_progress_at = now() - interval '1 hour',
			lease_expires_at = now() + interval '10 minutes' WHERE id=$1`, task2.ID)
	require.NoError(t, err)

	// Sweep 1: the scan consults the blind session — the production
	// adapters answer UNKNOWN (absent row) → NO spawn_failed verdict
	// (born-red: the pre-fix mappings minted session_record_gone here —
	// the header's BORN-RED EVIDENCE block records the red run). The
	// phantom arm reaps the never-registered owner (the production
	// ghost definition — the blindness is SURFACED in leg C) — the
	// episode's ONE count.
	_, err = recon.Sweep(ctx)
	require.NoError(t, err)
	require.Len(t, scanFailedEvents(t, pool, task2.ID), 0,
		"born-red: an unreachable consult never mints a verdict (the storm's 38 false deaths)")
	row := accountingSnapshot(t, pool, task2.ID)
	require.Equal(t, 1, row.failures, "the phantom reap counts the episode ONCE")
	require.Equal(t, 1, row.attempts, "failure_count ≤ attempts under the blindness")

	// Sweep 2: RC1's lapse arm requeues the tokenless row — the SAME
	// episode: the requeue lands, the count does NOT (the gate).
	_, err = recon.Sweep(ctx)
	require.NoError(t, err)
	row = accountingSnapshot(t, pool, task2.ID)
	require.Equal(t, board.StageBacklog, row.stage, "the row converges to the claimable pool")
	require.Equal(t, 1, row.failures, "SAME episode: no second count (the storm's 6-vs-3 shape refused)")

	// The fresh episode counts again (the gate re-arms on the new mint).
	_, err = pool.Exec(ctx, `UPDATE tasks SET cooldown_until=NULL WHERE id=$1`, task2.ID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE projects SET slot_cooldown_until=NULL WHERE id=(SELECT project_id FROM tasks WHERE id=$1)`, task2.ID)
	require.NoError(t, err)
	claim3, err := svc.ClaimNext(ctx, "worker-blind-"+wsID, wsID)
	require.NoError(t, err)
	require.Equal(t, task2.ID, claim3.TaskID)
	_, err = pool.Exec(ctx, `UPDATE tasks SET assignee_session=$2, lease_expires_at = now() - interval '1 millisecond' WHERE id=$1`, task2.ID, blind)
	require.NoError(t, err)
	// NOTE: the mint clock is NOT rewound here — a fresh claim writes
	// last_progress_at=now() (engine.go:370), which is what re-arms the
	// gate for the new episode; rewinding it backwards would falsify the
	// mint-anchor premise the gate's honesty rests on.
	_, err = recon.Sweep(ctx)
	require.NoError(t, err)
	row = accountingSnapshot(t, pool, task2.ID)
	require.Equal(t, 2, row.failures, "a FRESH episode counts (the gate re-arms)")
	require.Equal(t, 2, row.attempts, "the invariant: failure_count == attempts after two episodes")

	// ---- LEG C: the truth_plane health line — the storm's signature on
	// a surface a human reads.
	health, err := svc.BoardHealthInWorkspace(ctx, wsID)
	require.NoError(t, err)
	require.NotNil(t, health.TruthPlane, "the fed workspace carries the truth_plane line")
	require.False(t, health.TruthPlane.Degraded, "a fed workspace with the feed live is NOT degraded")
	require.False(t, health.TruthPlane.NeverRegistered)
	require.GreaterOrEqual(t, health.TruthPlane.IndexedRows, 1)
	require.Less(t, *health.TruthPlane.LastRowAgeSeconds, float64((15 * time.Minute).Seconds()))

	// LEG C2 — the drain visibility (the storm's second lesson): a FRESH
	// UNKNOWN presence row (the boot re-derivation's own output) reads
	// Recovering + UnknownFresh + Degraded-with-claims — the flood is
	// visible on the health surface while it drains, never silent.
	_, derr := pool.Exec(ctx, `
		INSERT INTO session_presence (session_id, workspace_id, state, state_since, published_at)
		VALUES ($1, $2::uuid, 'unknown', now(), now())`, "ses_drain_pending", wsID)
	require.NoError(t, derr)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM session_presence WHERE session_id=$1`, "ses_drain_pending")
	})
	health2, err := svc.BoardHealthInWorkspace(ctx, wsID)
	require.NoError(t, err)
	require.NotNil(t, health2.TruthPlane)
	require.True(t, health2.TruthPlane.Recovering, "the boot drain in flight reads RECOVERING")
	require.GreaterOrEqual(t, health2.TruthPlane.UnknownFresh, 1, "the fresh unknown rows are counted")
	require.True(t, health2.TruthPlane.Degraded, "claims active + a draining plane reads Degraded")

	// A claims-carrying workspace whose feed NEVER registered (the storm
	// precondition, another workspace): NeverRegistered + Degraded.
	ws2 := uuid.NewString()
	_, err = pool.Exec(ctx, `INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		VALUES ($1::uuid, $2, $3, 'default', now(), now())`, ws2, integTestUser, "ws-"+ws2[:8])
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE projects SET target_workspace_id=$2::uuid WHERE id=(SELECT project_id FROM tasks WHERE id=$1)`, task1.ID, ws2)
	require.NoError(t, err)
	// task1 carries a LIVE lease (set above) — the claims-carrying shape.
	health2, err = svc.BoardHealthInWorkspace(ctx, ws2)
	require.NoError(t, err)
	require.NotNil(t, health2.TruthPlane)
	require.True(t, health2.TruthPlane.NeverRegistered, "a workspace the feed never registered reports it")
	require.Equal(t, 1, health2.TruthPlane.ClaimsActive, "the live claim is counted against the plane")
	require.True(t, health2.TruthPlane.Degraded,
		"THE STORM'S SIGNATURE: claims active + a never-registered plane reads DEGRADED — the surface the storm never had")
}
