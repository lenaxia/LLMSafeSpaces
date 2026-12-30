// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package app

// board_wake_dead_subscriber_integration_test.go — the #2699 review
// residual, end to end over Postgres + the real outbox: an event-waiting
// claim whose session still has its session_index row (so the chain
// check shelters it) but which the harness has lost. The wake's POST
// 404s, the wake worker's provably-dead verdict releases the claim's
// event-wait (audited, the same transaction as the edge drop), and the
// next sweep's chain check reaps the claim. A 5xx or a transport error
// is ambiguous: the wait (and the claim) stay. A tombstoned phrase
// (#1882's deleted_at) is a session_index miss — the dead verdict one
// hop earlier, with no POST at all.

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/services/boardsubwake"
	"github.com/lenaxia/llmsafespaces/api/internal/testharness"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/board"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// wdsSender is the wake's delivery seam: the PRODUCTION phrase
// resolution (boardResolvingSender over boardPhraseLookupFor — the
// tombstone filter under test) with a scripted harness POST.
type wdsSender struct {
	resolver *boardResolvingSender
	mu       sync.Mutex
	errs     map[string]error // raw session → the POST's error (nil = 2xx)
	posts    []string
}

func (s *wdsSender) ResolveSessionRef(ctx context.Context, workspaceID, ref string) (string, error) {
	return s.resolver.ResolveSessionRef(ctx, workspaceID, ref)
}

func (s *wdsSender) Send(_ context.Context, _, _, sessionID, _ string, _ session.SendOpts) (*session.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.posts = append(s.posts, sessionID)
	if err := s.errs[sessionID]; err != nil {
		return nil, err
	}
	return &session.Message{}, nil
}

func (s *wdsSender) Abort(context.Context, string, string, string) error   { return nil }
func (s *wdsSender) Release(context.Context, string, string, string) error { return nil }

func (s *wdsSender) postsTo(sessionID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, p := range s.posts {
		if p == sessionID {
			n++
		}
	}
	return n
}

// wdsNoLive is the chain check's live-process leg: every worker turn has
// ended (event-waiters run no process by design).
type wdsNoLive struct{}

func (wdsNoLive) LiveSessions(context.Context, string) (map[string]bool, error) {
	return map[string]bool{}, nil
}

func TestIntegrationBoardWakeDeadSubscriberReleasesEventWait(t *testing.T) {
	h := testharness.New(t)
	require.NoError(t, h.Reset())
	pool := h.Pool()
	ctx := context.Background()

	const owner = "user-wake-dead-sub"
	_, err := pool.Exec(ctx, `INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ($1, $1, $2, 'hash', true, 'user') ON CONFLICT (id) DO NOTHING`, owner, owner+"@example.com")
	require.NoError(t, err)
	ws := uuid.NewString()
	_, err = pool.Exec(ctx, `INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		VALUES ($1::uuid, $2, 'ws-wake-dead', 'default', now(), now())`, ws, owner)
	require.NoError(t, err)

	// The holders. Every raw session keeps a LIVE index row (the
	// residual: the registry outlived the harness). The tombstoned holder
	// is addressed by its phrase, its row death-marked (#1882).
	const (
		sess404       = "ses_wake_dead_404"
		sess5xx       = "ses_wake_flaky_500"
		sessTransport = "ses_wake_dial_refused"
		sessTomb      = "ses_wake_tombstoned"
		phraseTomb    = "coral-heron-sleeps"
	)
	_, err = pool.Exec(ctx, `
		INSERT INTO session_index (workspace_id, session_id, short_id, message_count, updated_at) VALUES
		 ($1, $2, $2, 1, now()), ($1, $3, $3, 1, now()), ($1, $4, $4, 1, now()),
		 ($1, $5, $6, 1, now())`, ws, sess404, sess5xx, sessTransport, sessTomb, phraseTomb)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE session_index SET deleted_at=now() WHERE workspace_id=$1 AND session_id=$2`, ws, sessTomb)
	require.NoError(t, err)

	spawner := &recordingSpawner{}
	svc := board.NewService(pool, board.DefaultEngineConfig(), board.WithWorkerSpawner(spawner.Spawn))
	actor := board.Actor{Kind: board.ActorUser, UserID: owner, Surface: board.SurfaceREST}
	p, err := svc.CreateProject(ctx, actor, board.ProjectInput{
		Name: "proj-wake-dead", TargetWorkspaceID: ws, WorkerSlots: 4, Tags: []string{},
	}, "")
	require.NoError(t, err)
	e, err := svc.CreateEpic(ctx, actor, p.ID, "", board.EpicInput{Title: "epic-wake-dead", Outcome: "ship"}, "")
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE epics SET status='active' WHERE id=$1`, e.ID)
	require.NoError(t, err)

	// claimFor mints one claim and parks it in an event-wait held by
	// assignee, inside the chain check's window (old mint, live lease).
	claimFor := func(title, assignee, condition string) *board.Claim {
		_, err := svc.CreateTask(ctx, actor, e.ID, "", board.TaskInput{
			Title: title, Description: "charter", Tags: []string{},
			AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "c1"}},
		}, "")
		require.NoError(t, err)
		c, err := svc.ClaimNext(ctx, "worker-"+ws, ws)
		require.NoError(t, err)
		require.NotNil(t, c)
		_, err = pool.Exec(ctx, `
			UPDATE tasks SET assignee_session=$2, wait_on='event', wait_reason=$3,
				stage_entered_at=now()-interval '1 hour', last_progress_at=now()-interval '1 hour',
				lease_expires_at=now()+interval '10 minutes'
			WHERE id=$1`, c.TaskID, assignee, condition)
		require.NoError(t, err)
		return c
	}
	c404 := claimFor("waiter-404", sess404, "pr_merged(2801)")
	c5xx := claimFor("waiter-5xx", sess5xx, "ci_green(2802)")
	cDial := claimFor("waiter-dial", sessTransport, "ci_green(2803)")
	cTomb := claimFor("waiter-tomb", phraseTomb, "pr_merged(2804)")

	waitOn := func(taskID string) string {
		var w string
		require.NoError(t, pool.QueryRow(ctx, `SELECT COALESCE(wait_on,'') FROM tasks WHERE id=$1`, taskID).Scan(&w))
		return w
	}
	claimed := func(taskID string) bool {
		var ok bool
		require.NoError(t, pool.QueryRow(ctx, `SELECT claim_token IS NOT NULL FROM tasks WHERE id=$1`, taskID).Scan(&ok))
		return ok
	}
	deadClears := func(taskID string) int {
		var n int
		require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM board_events
			WHERE item_id=$1 AND action='wait_cleared' AND payload->>'cleared'='subscriber_dead'`, taskID).Scan(&n))
		return n
	}

	// The wake plane: the real outbox, the production wake DB seam (the
	// engine-backed dead-subscriber drop), the scripted harness.
	outbox := boardsubwake.New(h.Redis())
	require.NotNil(t, outbox)
	sender := &wdsSender{
		resolver: newBoardResolvingSender(nil, boardPhraseLookupFor(pool)),
		errs: map[string]error{
			sess404:       &agent.SessionNotFoundError{Err: &agent.HTTPStatusError{Op: "POST /session/" + sess404 + "/message", Status: 404, Body: "session gone"}},
			sess5xx:       &agent.HTTPStatusError{Op: "POST /session/" + sess5xx + "/message", Status: 503, Body: "upstream restarting"},
			sessTransport: errors.New("dial tcp 10.0.0.9:4096: connect: connection refused"),
		},
	}
	worker := newBoardWakeWorker(boardWakeWorkerDeps{
		Store: outbox, DB: newBoardWakeDB(pool, svc), Sender: sender, Logger: slogNop(),
	})
	require.NotNil(t, worker)
	deliverTo := func(subscriber string, c *board.Claim) boardsubwake.Record {
		evt := "evt-" + uuid.NewString()
		rec := boardsubwake.Record{
			Key: boardsubwake.RecordKey(subscriber, evt), Subscriber: subscriber, EventID: evt,
			Event: "question", EntityKind: "task", EntityID: c.TaskID, EntityShortID: c.Task.ShortID,
			WorkspaceID: ws, ProjectID: p.ID, OwnerUserID: owner,
			Status: boardsubwake.StatusPending, CreatedAt: time.Now().UTC(),
		}
		minted, err := outbox.Mint(ctx, ws, rec)
		require.NoError(t, err)
		require.True(t, minted)
		pending, err := outbox.ListPending(ctx, ws)
		require.NoError(t, err)
		for _, r := range pending {
			if r.Key == rec.Key {
				worker.deliver(ctx, ws, r)
				return r
			}
		}
		t.Fatalf("minted record %s not pending", rec.Key)
		return rec
	}

	recon := board.NewReconciler(pool, func() board.EngineConfig {
		cfg := board.DefaultEngineConfig()
		cfg.ResumeReconcileGrace = 500 * time.Millisecond
		return cfg
	}(), board.WithWorkerSpawner(spawner.Spawn), board.WithSessionLiveSource(wdsNoLive{}))

	t.Run("tombstoned phrase is a session_index miss: dead verdict with no POST", func(t *testing.T) {
		// Before any sweep (the phantom reap would otherwise own the
		// death-marked holder): the wake alone must release it.
		raw, err := boardPhraseLookupFor(pool)(ctx, ws, phraseTomb)
		require.NoError(t, err)
		require.Equal(t, "", raw, "a tombstoned phrase resolves to no live session")
		_, err = sender.ResolveSessionRef(ctx, ws, phraseTomb)
		require.True(t, isProvablyDeadSession(err), "the miss is the provably-dead verdict: %v", err)

		deliverTo(phraseTomb, cTomb)
		require.Equal(t, 0, sender.postsTo(sessTomb)+sender.postsTo(phraseTomb), "the miss is decided before any POST")
		require.Equal(t, "", waitOn(cTomb.TaskID), "the dead verdict releases the tombstoned holder's wait")
		require.Equal(t, 1, deadClears(cTomb.TaskID))
	})

	// Born-red shape: with every index row still live, the chain check
	// shelters all three raw-session event-waits.
	res, err := recon.Sweep(ctx)
	require.NoError(t, err)
	require.True(t, claimed(c404.TaskID) && claimed(c5xx.TaskID) && claimed(cDial.TaskID),
		"live index rows shelter the event-waits (sweep: %+v)", res)

	t.Run("harness 404 releases the wait; the next sweep reaps", func(t *testing.T) {
		rec := deliverTo(sess404, c404)
		require.Equal(t, 1, sender.postsTo(sess404))
		require.Equal(t, "", waitOn(c404.TaskID), "the provable 404 clears the event-wait")
		require.Equal(t, 1, deadClears(c404.TaskID), "audited wait_cleared{cleared: subscriber_dead}")
		require.True(t, claimed(c404.TaskID), "the wake never reaps itself")
		recs, err := outbox.List(ctx, ws)
		require.NoError(t, err)
		for _, r := range recs {
			if r.Key == rec.Key {
				require.Equal(t, boardsubwake.DropDeadSubscriber, r.Drop)
			}
		}

		res, err := recon.Sweep(ctx)
		require.NoError(t, err)
		require.False(t, claimed(c404.TaskID), "the next sweep's chain check reaps the released claim (sweep: %+v)", res)
		require.Equal(t, 1, res.ResumeReaps)
		require.Equal(t, 0, res.PhantomReaps, "the index row is live: the chain check, not the phantom arm, reaps")
	})

	t.Run("5xx and transport errors keep the wait", func(t *testing.T) {
		deliverTo(sess5xx, c5xx)
		deliverTo(sessTransport, cDial)
		require.Equal(t, 1, sender.postsTo(sess5xx))
		require.Equal(t, 1, sender.postsTo(sessTransport))
		for _, id := range []string{c5xx.TaskID, cDial.TaskID} {
			require.Equal(t, board.WaitOnEvent, waitOn(id), "an ambiguous failure never clears the wait")
			require.Equal(t, 0, deadClears(id))
		}
		res, err := recon.Sweep(ctx)
		require.NoError(t, err)
		require.True(t, claimed(c5xx.TaskID), "the held claim survives the sweep (sweep: %+v)", res)
		require.True(t, claimed(cDial.TaskID))

		pending, err := outbox.ListPending(ctx, ws)
		require.NoError(t, err)
		var booked int
		for _, r := range pending {
			if (r.Subscriber == sess5xx || r.Subscriber == sessTransport) && r.Channel != nil && r.Channel.Attempts == 1 {
				booked++
			}
		}
		require.Equal(t, 2, booked, "both ambiguous attempts take the bounded wait (booked, still pending)")
	})
}
