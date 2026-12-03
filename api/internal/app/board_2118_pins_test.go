// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_2118_pins_test.go — issue #2118's born-red pins: the turn-end
// delivery hole in board-only workspaces. The #2100 pin suite drove
// turn-ends straight into consumer.ObserveFrame — simulating a fold
// that, in the incident topology, never happened: the API's only
// turn-end subscriber is the busy-gated usagestream consumer, its gate
// is armed by user-activity triggers alone, and a board worker drives
// its session pod-locally, so at the settle instant a board-only
// workspace holds NO subscription — the fold+cursor died with the
// dropped gate and the turn-end was published into a stream nobody
// held (unrecoverable by construction: the emission-site rule forbids
// re-publication and a cursorless reconnect is served the snapshot).
//
// The pins, against a REAL engine + the PRODUCTION lane wiring:
//
//	2118    THE delivery pin, board-only shape: a claimed task, a
//	        worker parking (turn-end published on the pod's ABI stream
//	        with NO user SSE, NO proxy send, and NO usagestream gate in
//	        the rig at all — gate closed by construction), and the
//	        claim-scoped lane as the only subscription. The lane must
//	        discover the workspace through the PRODUCTION claim-set
//	        query (boardClaimWorkspaces over the real schema), hold
//	        the stream, land the FOLD (board_turn_end_events_folded_total)
//	        and the DUE-MARK (lease collapses) — within one sweep bound
//	        — and the FIRST sweep after the park NUDGES (park→nudge ≤
//	        2 sweeps, the #2100 compression, now in the board-only
//	        topology the original incident actually ran in).
//	2118-hole  the born-red leg: the identical scenario MINUS the lane
//	        (byte-identical to main's wiring — no lane exists there).
//	        The turn-end is published into the unsubscribed stream and
//	        the due-mark NEVER lands: the executable form of the root
//	        cause, pinning that the lane is the mechanism that closes
//	        it (and that a regression silently dropping the lane fails
//	        THIS leg's positive twin).
//	2118-C   the busy latch (#2118 AC3): an accepted fold clears the
//	        usagestream busy latch under BOTH identity keys.
//	2118-D   the claim-scoped health line (#2118 AC4): two claims in
//	        ONE workspace, one fresh, one never-folded ⇒ DEGRADED with
//	        stale_claims=1 — pre-fix the process-global fold stamp let
//	        any session's fold clear every claim's stall signal.

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/services/usagestream"
	abiclient "github.com/lenaxia/llmsafespaces/pkg/abi/abiclient"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// fakePodStream fakes the pod-side ABI stream the lane subscribes to:
// one connection at a time, frames published by the test land on the
// connected subscriber's applied-events callback (the lane), and a
// publish with NO subscriber is the incident's shape — the frame goes
// nowhere (the pod ring holds it, but nobody holds a cursor to ask).
type fakePodStream struct {
	mu        sync.Mutex
	onEvent   func(evt *abiv1.Event, seq uint64)
	connected chan struct{}
	seq       uint64
}

func (f *fakePodStream) Stream(ctx context.Context, _ func(*abiclient.SessionState), opts ...abiclient.StreamOption) error {
	f.mu.Lock()
	f.onEvent = abiclient.AppliedEventsOf(opts)
	f.mu.Unlock()
	if f.connected != nil {
		f.connected <- struct{}{}
	}
	<-ctx.Done()
	return context.Canceled
}

func (f *fakePodStream) GetSnapshot(_ context.Context, _ string) (*abiv1.SessionSnapshot, error) {
	return nil, context.DeadlineExceeded // the lane never consults; pins that it must not need to
}

// publish emits one applied frame onto the stream — delivered iff a
// subscriber holds the connection (the lane), dropped into the void
// otherwise (the #2118 hole, modeled honestly).
func (f *fakePodStream) publish(evt *abiv1.Event) {
	f.mu.Lock()
	f.seq++
	seq := f.seq
	cb := f.onEvent
	f.mu.Unlock()
	if cb != nil {
		cb(evt, seq)
	}
}

// laneRig is the board-only workspace rig: real Postgres, real board
// Service + Reconciler, real liveness hub, real turn-end consumer, and
// the lane wired over the PRODUCTION claim-set query with a fake pod
// stream. No usagestream consumer exists anywhere in the rig — the
// busy-gated channel is closed by construction.
type laneRig struct {
	pool     *pgxpool.Pool
	svc      *board.Service
	recon    *board.Reconciler
	hub      *boardLivenessHub
	consumer *boardTurnEndConsumer
	lane     *usagestream.Lane
	pod      *fakePodStream
	ws       string
	taskID   string
	assignee string
	nudges   *atomicInt
}

func newLaneRig(t *testing.T, withLane bool) *laneRig {
	t.Helper()
	pool := livenessPool(t)
	ctx := context.Background()
	_, err := pool.Exec(ctx, `
		TRUNCATE TABLE board_events, board_transitions, board_dependencies, board_sweeps, tasks, epics, projects
		CASCADE
	`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ('pin-2118-user', 'pin-2118-user', 'p2118@example.com', 'hash', true, 'user')
		ON CONFLICT (id) DO NOTHING
	`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO board_config_defaults (user_id, key, value)
		VALUES ('pin-2118-user', 'stagePersonas', '{}'::jsonb)
		ON CONFLICT (user_id, key) DO NOTHING
	`)
	require.NoError(t, err)

	hub := newBoardLivenessHub(pool)
	cfg := board.EngineConfig{
		AttemptsCap:     3,
		LeaseDuration:   time.Hour,
		SweepInterval:   time.Second,
		ThrottleBackoff: time.Hour,
		FailureBackoff:  500 * time.Millisecond,
		DRRQuantum:      1,
	}
	svc := board.NewService(pool, cfg, board.WithLivenessSource(hub))
	owner := board.Actor{Kind: board.ActorUser, UserID: "pin-2118-user", Surface: board.SurfaceREST}

	ws := uuid.New().String()
	_, err = pool.Exec(ctx, `
		INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		VALUES ($1::uuid, 'pin-2118-user', $2, 'default', now(), now())`, ws, "ws-"+ws[:8])
	require.NoError(t, err)
	p, err := svc.CreateProject(ctx, owner, board.ProjectInput{
		Name: "proj-pin-2118", TargetWorkspaceID: ws, WorkerSlots: 2, Tags: []string{},
	}, "")
	require.NoError(t, err)
	e, err := svc.CreateEpic(ctx, owner, p.ID, "", board.EpicInput{Title: "ep", Outcome: "ship"}, "")
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE epics SET status='active' WHERE id=$1`, e.ID)
	require.NoError(t, err)
	task, err := svc.CreateTask(ctx, owner, e.ID, "", board.TaskInput{
		Title: "board-only-worker", Description: "charter", Tags: []string{},
		AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "c1"}},
	}, "")
	require.NoError(t, err)

	c, err := svc.ClaimNext(ctx, "worker-pin-2118", ws)
	require.NoError(t, err)
	require.Equal(t, task.ID, c.TaskID)
	assignee := "ses_boardonly_" + strings.ReplaceAll(task.ShortID, "-", "_")
	_, err = pool.Exec(ctx, `UPDATE tasks SET assignee_session=$2 WHERE id=$1`, task.ID, assignee)
	require.NoError(t, err)
	seedLivenessSession(t, pool, ws, assignee, "", 2, false)

	// The production nudger composition (scope + V1 sender + the hub's
	// send-mark), wrapped only to count — the same shape as the #2100
	// timeline pin.
	rigNudges := &atomicInt{}
	prodNudger := newBoardNudger(boardScopeFor(pool), &recordingV1Sender{}, hub, nil)
	recon := board.NewReconciler(pool, cfg,
		board.WithLivenessSource(hub),
		board.WithNudgeSender(func(ctx context.Context, sessionID string, p board.NudgePayload) error {
			rigNudges.add(1)
			return prodNudger(ctx, sessionID, p)
		}),
	)

	consumer := newBoardTurnEndConsumer(svc.ConsumeTurnEnd, nil, hub)
	runCtx, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	go consumer.Run(runCtx)

	pod := &fakePodStream{connected: make(chan struct{}, 4)}
	r := &laneRig{
		pool:     pool,
		svc:      svc,
		recon:    recon,
		hub:      hub,
		consumer: consumer,
		pod:      pod,
		ws:       ws,
		taskID:   task.ID,
		assignee: assignee,
		nudges:   rigNudges,
	}
	if withLane {
		// The #2118 lane: the PRODUCTION claim-set closure over the real
		// schema (nil phase cache = nothing suspended, the honest
		// default), the fake pod stream as the client, and the SAME
		// observer composite the app installs (hub stamp + turn-end
		// fold). Interval is test-compressed; the default is 10s.
		r.lane = usagestream.NewLane(usagestream.LaneConfig{
			Resolve:    func(context.Context, string) (string, string, error) { return "http://pod-fake:4097", "pw", nil },
			NewClient:  func(string, string) usagestream.Client { return pod },
			Workspaces: boardClaimWorkspaces(pool, nil),
			OnFrame:    chainFrameObservers(hub.ObserveFrame, consumer.ObserveFrame),
			Interval:   20 * time.Millisecond,
			Retry:      5 * time.Millisecond,
		})
		go r.lane.Run(runCtx)
	}
	return r
}

// park publishes the worker's turn-end on the pod stream: epoch 1, no
// advance, a two-minute turn window behind it — the incident's frame.
func (r *laneRig) park() {
	r.pod.publish(&abiv1.Event{
		Type:              abiv1.EventType_EVENT_TYPE_BOARD_TURN_END,
		InternalSessionId: r.assignee,
		BoardTurnEnd: &abiv1.BoardTurnEnd{
			Advanced:            false,
			Epoch:               1,
			TurnDurationMs:      120_000,
			TurnStartedAtUnixMs: time.Now().UTC().Add(-2 * time.Minute).UnixMilli(),
		},
	})
}

// leaseDue polls the row's lease state (bounded — row-delta waits, not
// clock kindness).
func (r *laneRig) leaseDue(t *testing.T) bool {
	t.Helper()
	var due bool
	require.NoError(t, r.pool.QueryRow(context.Background(),
		`SELECT lease_expires_at <= now() + interval '1 second' FROM tasks WHERE id=$1`, r.taskID).Scan(&due))
	return due
}

// TestPin_2118_BoardOnlyShape_TurnEndLandsFoldDueMarkAndNudge — the
// delivery pin. Pre-fix (no lane — main), the same scenario is the
// TestPin_2118_Hole lane below: the turn-end lands nowhere and the row
// waits out its full lease (the incident). Post-fix the lane is the
// ONLY subscription in a gate-closed workspace and the acceleration
// works end-to-end.
func TestPin_2118_BoardOnlyShape_TurnEndLandsFoldDueMarkAndNudge(t *testing.T) {
	r := newLaneRig(t, true)
	ctx := context.Background()

	// The lane discovered the claim through the PRODUCTION claim-set
	// query and holds the workspace's subscription.
	require.Eventually(t, func() bool { return r.lane.Has(r.ws) }, 5*time.Second, 10*time.Millisecond,
		"the lane discovers the claim's workspace through the production claim-set query")
	// The stream connected (the subscription is LIVE before the park).
	select {
	case <-r.pod.connected:
	case <-time.After(5 * time.Second):
		t.Fatal("the lane never connected to the pod stream")
	}

	before := boardTurnEndsFolded.Value()
	r.park()

	// The FOLD landed (the channel's heartbeat): one accepted fold.
	require.Eventually(t, func() bool { return boardTurnEndsFolded.Value() == before+1 },
		5*time.Second, 10*time.Millisecond, "the turn-end folded through the lane (the fold counter is the channel's heartbeat)")

	// The DUE-MARK landed: lease_expires_at collapses to now() — within
	// one sweep bound (the engine's cadence is 30s in production; the
	// rig's is 1s, the wait bound covers both postures).
	dueDeadline := time.After(5 * time.Second)
	for {
		if r.leaseDue(t) {
			break
		}
		select {
		case <-dueDeadline:
			t.Fatal("the due-mark never landed — the board-only turn-end was lost (the #2118 hole)")
		case <-time.After(20 * time.Millisecond):
		}
	}

	// ONE sweep nudges (the #2100 compression, now in the board-only
	// topology): the sentinel goes out, the row stays in_progress.
	_, err := r.recon.Sweep(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, r.nudges.get(), "the FIRST sweep after park sends the sentinel (park→nudge ≤ 2 sweeps)")
	var stage, nudgeID *string
	require.NoError(t, r.pool.QueryRow(ctx,
		`SELECT stage::text, nudge_id::text FROM tasks WHERE id=$1`, r.taskID).Scan(&stage, &nudgeID))
	require.NotNil(t, stage)
	assert.Equal(t, board.StageInProgress, *stage, "the nudge episode opened; the row is not reclaimed")
	require.NotNil(t, nudgeID, "the sentinel is recorded on the row (nudge_id)")
	assert.NotEmpty(t, *nudgeID)
}

// TestPin_2118_Hole_NoLaneMeansNoDueMark — the born-red leg: the
// identical board-only scenario with NO lane — byte-identical to
// main's wiring (nothing else in the rig changed). The turn-end is
// published into a stream nobody subscribes to; the accelerator
// silently no-ops; the row's lease stays armed. This is the
// executable root cause, and the guard against a regression that
// silently drops the lane (the positive twin above fails with it).
func TestPin_2118_Hole_NoLaneMeansNoDueMark(t *testing.T) {
	r := newLaneRig(t, false)

	before := boardTurnEndsFolded.Value()
	r.park() // into the void: no subscriber holds the stream

	// A bounded window — generous against the rig's 1s sweep cadence —
	// in which the due-mark demonstrably never lands.
	bound := time.Now().Add(700 * time.Millisecond)
	for time.Now().Before(bound) {
		if r.leaseDue(t) {
			t.Fatal("the due-mark landed without the lane — the rig no longer models the hole")
		}
		time.Sleep(20 * time.Millisecond)
	}
	assert.False(t, r.leaseDue(t), "the lease stays armed: the closed-gate turn-end accelerated nothing (main's shape)")
	assert.Equal(t, before, boardTurnEndsFolded.Value(), "nothing folded — the channel never saw the event")
}

// TestPin_2118_FoldClearsBusyLatchBothKeys — #2118 AC3's app-side leg:
// an accepted fold drives the clearBusy seam (production:
// usagestream.Consumer.ClearDerivedBusy) under BOTH identity keys the
// frame carried — the latch cannot outlive the turn whose end just
// folded. (The gate-side invalidation itself is pinned package-side:
// TestClearDerivedBusyInvalidatesTheLatch.)
func TestPin_2118_FoldClearsBusyLatchBothKeys(t *testing.T) {
	var mu sync.Mutex
	var cleared []string
	sink := newRecordingSink()
	c := newBoardTurnEndConsumer(sink.deliver, nil, nil)
	c.SetBusyLatchClear(func(workspaceID, sessionID string) {
		mu.Lock()
		cleared = append(cleared, workspaceID+"|"+sessionID)
		mu.Unlock()
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Run(ctx)

	// A duplicate (watermark-dropped) epoch never re-clears; the
	// accepted fold clears once, under both keys.
	ws, evt := turnEndFrame("ws-2118c", "ses_raw_1", "phrase-1", 1, false)
	c.ObserveFrame(ws, evt)
	select {
	case <-sink.next:
	case <-time.After(5 * time.Second):
		t.Fatal("the accepted fold never dispatched")
	}
	mu.Lock()
	got := append([]string(nil), cleared...)
	mu.Unlock()
	assert.ElementsMatch(t, []string{"ws-2118c|ses_raw_1", "ws-2118c|phrase-1"}, got,
		"the accepted fold clears the busy latch under BOTH identity keys")

	c.ObserveFrame(ws, evt) // duplicate epoch: dropped at the watermark
	mu.Lock()
	got = append([]string(nil), cleared...)
	mu.Unlock()
	assert.Len(t, got, 2, "a watermark-dropped duplicate never re-clears (idempotent by acceptance)")
}

// TestPin_2118_HealthEventChannelIsClaimScoped — #2118 AC4: two claims
// in ONE workspace; claim A's assignee folded recently, claim B's
// never. Pre-fix (the process-global fold stamp) A's fold cleared the
// workspace's stall signal and B's dead channel was invisible — the
// masking shape. Post-fix the line reads DEGRADED with stale_claims=1,
// and folds to healthy only when B's channel also folds.
func TestPin_2118_HealthEventChannelIsClaimScoped(t *testing.T) {
	pool := livenessPool(t)
	ctx := context.Background()
	_, err := pool.Exec(ctx, `
		TRUNCATE TABLE board_events, board_transitions, board_dependencies, board_sweeps, tasks, epics, projects
		CASCADE
	`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ('pin-2118d-user', 'pin-2118d-user', 'p2118d@example.com', 'hash', true, 'user')
		ON CONFLICT (id) DO NOTHING
	`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO board_config_defaults (user_id, key, value)
		VALUES ('pin-2118d-user', 'stagePersonas', '{}'::jsonb)
		ON CONFLICT (user_id, key) DO NOTHING
	`)
	require.NoError(t, err)

	hub := newBoardLivenessHub(pool)
	cfg := board.EngineConfig{
		AttemptsCap: 3, LeaseDuration: time.Hour, SweepInterval: time.Second,
		ThrottleBackoff: time.Hour, FailureBackoff: 500 * time.Millisecond, DRRQuantum: 1,
	}
	svc := board.NewService(pool, cfg, board.WithLivenessSource(hub))
	owner := board.Actor{Kind: board.ActorUser, UserID: "pin-2118d-user", Surface: board.SurfaceREST}

	ws := uuid.New().String()
	_, err = pool.Exec(ctx, `
		INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		VALUES ($1::uuid, 'pin-2118d-user', $2, 'default', now(), now())`, ws, "ws-"+ws[:8])
	require.NoError(t, err)
	p, err := svc.CreateProject(ctx, owner, board.ProjectInput{
		Name: "proj-pin-2118d", TargetWorkspaceID: ws, WorkerSlots: 2, Tags: []string{},
	}, "")
	require.NoError(t, err)
	e, err := svc.CreateEpic(ctx, owner, p.ID, "", board.EpicInput{Title: "ep", Outcome: "ship"}, "")
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE epics SET status='active' WHERE id=$1`, e.ID)
	require.NoError(t, err)

	type claimRow struct{ taskID, assignee string }
	var claims []claimRow
	for i, name := range []string{"claimA", "claimB"} {
		task, err := svc.CreateTask(ctx, owner, e.ID, "", board.TaskInput{
			Title: name, Description: "charter", Tags: []string{},
			AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "c1"}},
		}, "")
		require.NoError(t, err)
		c, err := svc.ClaimNext(ctx, "worker-2118d-"+name, ws)
		require.NoError(t, err)
		require.Equal(t, task.ID, c.TaskID)
		assignee := "ses_2118d_" + name + "_" + strings.ReplaceAll(task.ShortID, "-", "_")
		_, err = pool.Exec(ctx, `UPDATE tasks SET assignee_session=$2 WHERE id=$1`, task.ID, assignee)
		require.NoError(t, err)
		seedLivenessSession(t, pool, ws, assignee, "", i+1, false)
		claims = append(claims, claimRow{taskID: task.ID, assignee: assignee})
	}

	// The REAL consumer as the fold source (the production wiring's
	// shape: boardSvc.SetTurnEndFoldSource(boardTurnEnds.lastFoldFor)).
	sink := newRecordingSink()
	consumer := newBoardTurnEndConsumer(sink.deliver, nil, hub)
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go consumer.Run(runCtx)
	svc.SetTurnEndFoldSource(consumer.lastFoldFor)

	// Claim A's channel folds NOW; claim B's never does.
	wsFold, evt := turnEndFrame(ws, claims[0].assignee, "", 1, false)
	consumer.ObserveFrame(wsFold, evt)
	select {
	case <-sink.next:
	case <-time.After(5 * time.Second):
		t.Fatal("claim A's fold never dispatched")
	}

	h, err := svc.BoardHealthInWorkspace(ctx, ws)
	require.NoError(t, err)
	require.NotNil(t, h.EventChannel, "the claim-scoped line renders")
	assert.Equal(t, 2, h.EventChannel.ClaimsActive, "both live claims count")
	assert.Equal(t, 1, h.EventChannel.StaleClaims, "claim B's never-folded channel is stale — claim A's fresh fold does NOT clear it")
	assert.True(t, h.EventChannel.Degraded, "one stale claim ⇒ DEGRADED (the masking shape, closed)")

	// Claim B's channel folds: the line goes healthy.
	wsFold, evt = turnEndFrame(ws, claims[1].assignee, "", 1, false)
	consumer.ObserveFrame(wsFold, evt)
	select {
	case <-sink.next:
	case <-time.After(5 * time.Second):
		t.Fatal("claim B's fold never dispatched")
	}
	h2, err := svc.BoardHealthInWorkspace(ctx, ws)
	require.NoError(t, err)
	require.NotNil(t, h2.EventChannel)
	assert.False(t, h2.EventChannel.Degraded, "both claims' channels fresh ⇒ healthy")
	assert.Zero(t, h2.EventChannel.StaleClaims)
}

// TestPin_2118_ClaimSetSkipsSuspendedWorkspaces — the claim-set
// closure's Suspending/Suspended skip (review r1): a torn-down-or-
// tearing pod must not hold a lane (resolve-fail-retry against a pod
// that will not come back until resume); the skip is the watcher's
// phase cache through the newBoardSuspendSource posture — nil/unseen
// is NEVER suspended (the honest default).
func TestPin_2118_ClaimSetSkipsSuspendedWorkspaces(t *testing.T) {
	pool := livenessPool(t)
	ctx := context.Background()
	_, err := pool.Exec(ctx, `
		TRUNCATE TABLE board_events, board_transitions, board_dependencies, board_sweeps, tasks, epics, projects
		CASCADE
	`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ('pin-2118s-user', 'pin-2118s-user', 'p2118s@example.com', 'hash', true, 'user')
		ON CONFLICT (id) DO NOTHING
	`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO board_config_defaults (user_id, key, value)
		VALUES ('pin-2118s-user', 'stagePersonas', '{}'::jsonb)
		ON CONFLICT (user_id, key) DO NOTHING
	`)
	require.NoError(t, err)

	hub := newBoardLivenessHub(pool)
	cfg := board.EngineConfig{
		AttemptsCap: 3, LeaseDuration: time.Hour, SweepInterval: time.Second,
		ThrottleBackoff: time.Hour, FailureBackoff: 500 * time.Millisecond, DRRQuantum: 1,
	}
	svc := board.NewService(pool, cfg, board.WithLivenessSource(hub))
	owner := board.Actor{Kind: board.ActorUser, UserID: "pin-2118s-user", Surface: board.SurfaceREST}

	var workspaces []string
	for _, name := range []string{"suspended", "active"} {
		ws := uuid.New().String()
		_, err := pool.Exec(ctx, `
			INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
			VALUES ($1::uuid, 'pin-2118s-user', $2, 'default', now(), now())`, ws, "ws-"+ws[:8])
		require.NoError(t, err)
		p, err := svc.CreateProject(ctx, owner, board.ProjectInput{
			Name: "proj-" + name, TargetWorkspaceID: ws, WorkerSlots: 2, Tags: []string{},
		}, "")
		require.NoError(t, err)
		e, err := svc.CreateEpic(ctx, owner, p.ID, "", board.EpicInput{Title: "ep", Outcome: "ship"}, "")
		require.NoError(t, err)
		_, err = pool.Exec(ctx, `UPDATE epics SET status='active' WHERE id=$1`, e.ID)
		require.NoError(t, err)
		task, err := svc.CreateTask(ctx, owner, e.ID, "", board.TaskInput{
			Title: name, Description: "charter", Tags: []string{},
			AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "c1"}},
		}, "")
		require.NoError(t, err)
		c, err := svc.ClaimNext(ctx, "worker-2118s-"+name, ws)
		require.NoError(t, err)
		require.Equal(t, task.ID, c.TaskID)
		_, err = pool.Exec(ctx, `UPDATE tasks SET assignee_session=$2 WHERE id=$1`, task.ID, "ses_2118s_"+name)
		require.NoError(t, err)
		workspaces = append(workspaces, ws)
	}
	suspendedWS, activeWS := workspaces[0], workspaces[1]

	// The phase cache says the FIRST workspace is Suspending: the
	// closure must skip it and keep the active one.
	claimSet := boardClaimWorkspaces(pool, func() map[string]string {
		return map[string]string{suspendedWS: "Suspending", activeWS: "Active"}
	})
	got, err := claimSet(ctx)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{activeWS}, got,
		"a Suspending workspace is skipped (no resolve-retry lane against a tearing-down pod); the active claim workspace is held")

	// A stale/empty cache (watcher down, fresh replica) is the honest
	// default: NOTHING is suspended, both claim workspaces held (the
	// resolve retry loop owns a mid-flight suspension).
	nilSet := boardClaimWorkspaces(pool, nil)
	got, err = nilSet(ctx)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{suspendedWS, activeWS}, got,
		"nil phase cache ⇒ nothing skipped — unseen is never suspended")
}
