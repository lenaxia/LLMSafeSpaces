// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package main

// board_generation_chaos_integration_test.go — AC8's cross-layer chaos
// scenario (tsk-warped-nectar-rushes, design review refinement 3): ONE
// dead-gateway injection asserted through the WHOLE chain, in-process,
// every link REAL:
//
//	dead gateway (the incident's verbatim 429 carrying its own
//	  Retry-After window)
//	  → the harness-agnostic turn-failure marker (pkg/session — the
//	    transcript contract; the harness-INTERNAL translations are
//	    born-red pinned per harness in pkg/agent/{pi,opencode})
//	  → the REAL opencode sessionstate fold (busy / error / idle events;
//	    zero PART events — the dead gateway emitted no content)
//	  → the REAL generationBreaker decision (trip at 3, the captured
//	    cause rides verbatim)
//	  → the REAL board.GenerationStore SQL (the cause-class-to-policy
//	    map): episode 1 retryable → cooldown backlog, attempts
//	    PRESERVED, the story waits (NOT terminus); episode 2 — the
//	    exhaustion RECURRING across the cooldown — escalates the
//	    pending_input park with the typed condition
//	  → board_health's default-model probe line reads DEGRADED (the
//	    probe seam's dead-gateway verdict, verbatim detail)
//	  → the audit event rides the post-commit publisher chain (the
//	    matcher's input); the subscriber edge consult resolves the
//	    opted-in subscriber and the story identity rides the payload
//	    (the mint/delivery legs are pinned by the matcher suite's
//	    generation_unhealthy pins + the 0076 two-process e2e).
//
// Two seams are stubbed, each with its own dedicated real pin: the
// SA-token HTTP POST (the sink delivers the report payload in-process;
// the automation seam's handler is parity-pinned in
// api/internal/handlers) and the probe source (the dead gateway itself;
// the real prober's classification is pinned in
// api/internal/app/board_model_probe_test.go).

import (
	"context"
	"encoding/json"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	cmdsessionstate "github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/board"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// chaosCapacity429 is the incident's verbatim — a capacity 429 WITH the
// provider's own Retry-After signal: the retryable class.
const chaosCapacity429 = `429 "No deployments available for selected model, Try again in 300 seconds. Passed model=glm-5.3-flash"`

// chaosStoreSink adapts the breaker's GenerationUnhealthySink onto the
// REAL platform store (the automation seam's payload, delivered
// in-process — the HTTP leg is parity-pinned api-side).
type chaosStoreSink struct {
	store *board.GenerationStore
	ws    string

	mu    sync.Mutex
	calls []chaosReportCall
}

type chaosReportCall struct {
	sessionID   string
	consecutive int
	lastErr     string
}

func (s *chaosStoreSink) ReportGenerationUnhealthy(ctx context.Context, sessionID string, consecutive int, lastErr string) error {
	s.mu.Lock()
	s.calls = append(s.calls, chaosReportCall{sessionID, consecutive, lastErr})
	s.mu.Unlock()
	_, err := s.store.RecordGenerationUnhealthy(ctx, s.ws, board.GenerationUnhealthyIn{
		SessionID:             sessionID,
		ConsecutiveEmptyTurns: consecutive,
		LastProviderError:     lastErr,
	})
	return err
}

func (s *chaosStoreSink) reports() []chaosReportCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]chaosReportCall(nil), s.calls...)
}

// chaosProbe is the dead gateway at board_health's probe seam.
type chaosProbe struct{ v *board.HealthDefaultModel }

func (p *chaosProbe) DefaultModelProbe(_ context.Context) *board.HealthDefaultModel { return p.v }

// feedDeadTurn drives ONE dead-gateway turn through the REAL fold:
// busy → (the provider error verbatim, ZERO part events — the gateway
// emitted no content) → idle. The fold's busy→idle edge is the
// breaker's real observation site.
func feedDeadTurn(t *testing.T, a *cmdsessionstate.Authority, sid, verbatim string) {
	t.Helper()
	a.IngestForTest(&abiv1.Event{Type: abiv1.EventType_EVENT_TYPE_SESSION_STATUS, SessionId: sid, Status: abiv1.SessionStatus_SESSION_STATUS_BUSY})
	a.IngestForTest(&abiv1.Event{Type: abiv1.EventType_EVENT_TYPE_ERROR, SessionId: sid,
		Error: &abiv1.Error{Message: verbatim}})
	a.IngestForTest(&abiv1.Event{Type: abiv1.EventType_EVENT_TYPE_SESSION_STATUS, SessionId: sid, Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
}

func TestGenerationChaos_DeadGatewayFullChain(t *testing.T) {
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
	ctx := context.Background()

	// The suite's hermetic lane (the BoardSuite's truncate shape).
	_, err = pool.Exec(ctx, `
		TRUNCATE TABLE board_events, board_transitions, board_dependencies, board_sweeps, board_subscriptions, tasks, epics, projects,
			board_config_defaults, board_project_config_overrides, session_presence, presence_channels
		CASCADE
	`)
	require.NoError(t, err)
	const uid = "user-chaos"
	_, err = pool.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ($1, $1, 'chaos@example.com', 'hash', true, 'user')
		ON CONFLICT (id) DO NOTHING
	`, uid)
	require.NoError(t, err)
	ws := uuid.New().String()
	_, err = pool.Exec(ctx, `
		INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		VALUES ($1, $2, 'ws-chaos', 'default', now(), now())
	`, ws, uid)
	require.NoError(t, err)

	// The REAL board service: the spawner mints THE chaos session (the
	// claim's assignee the breaker's fold will report under); the probe
	// seam carries the dead-gateway verdict.
	const chaosSession = "ses_chaos_worker"
	svc := board.NewService(pool, board.EngineConfig{
		AttemptsCap:     3,
		LeaseDuration:   15 * time.Minute,
		ThrottleBackoff: time.Hour,
		DRRQuantum:      1,
		SweepInterval:   time.Second,
	},
		board.WithWorkerSpawner(func(_ context.Context, _ *board.Claim) (string, error) {
			return chaosSession, nil
		}),
		board.WithModelProbeSource(&chaosProbe{v: &board.HealthDefaultModel{
			ID:        "glm-5.3-flash",
			Status:    board.ModelProbe429,
			LastProbe: time.Now().UTC(),
			Detail:    chaosCapacity429,
		}}),
	)

	owner := board.Actor{Kind: board.ActorUser, UserID: uid, Surface: board.SurfaceREST}
	p, err := svc.CreateProject(ctx, owner, board.ProjectInput{Name: "chaos-proj", TargetWorkspaceID: ws, WorkerSlots: 2, Tags: []string{}}, "")
	require.NoError(t, err)
	e, err := svc.CreateEpic(ctx, owner, p.ID, "", board.EpicInput{Title: "chaos-epic", Outcome: "ride out the dead gateway"}, "")
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE epics SET status=$1 WHERE id=$2`, board.EpicActive, e.ID)
	require.NoError(t, err)
	task, err := svc.CreateTask(ctx, owner, e.ID, "", board.TaskInput{
		Title:       "chaos-story",
		Description: "the dead-gateway chaos scenario",
		Tags:        []string{},
		AcceptanceCriteria: []board.AcceptanceCriterion{
			{Text: "c1", Met: false}, {Text: "c2", Met: false},
		},
	}, "")
	require.NoError(t, err)

	// The pre-claim attempt level (the §4.4 baseline the cooldown rolls
	// the episode's increment back to). c.Task.Attempts is POST-claim —
	// the increment already rode — so the no-burn pins compare against
	// this pre-claim capture, not the post-claim value (the first
	// execution's finding). It must ride BEFORE the claim.
	var attempts0 int
	require.NoError(t, pool.QueryRow(ctx, `SELECT attempts FROM tasks WHERE id=$1`, task.ID).Scan(&attempts0))

	c, err := svc.ClaimNext(ctx, "worker-chaos", ws)
	require.NoError(t, err)
	require.NotNil(t, c.Task)
	require.Equal(t, task.ID, c.Task.ID)
	require.Equal(t, chaosSession, c.Task.AssigneeSession, "the spawner-minted assignee is the fold's session")

	// The REAL store + breaker; the publisher capture is the matcher's
	// input record (the mint/delivery legs carry their own pins).
	store := board.NewGenerationStore(pool)
	var pubMu sync.Mutex
	var published []board.Event
	store.SetEventPublisher(func(e board.Event) {
		pubMu.Lock()
		published = append(published, e)
		pubMu.Unlock()
	})
	sink := &chaosStoreSink{store: store, ws: ws}
	br := newGenerationBreaker(sink, nil)
	br.threshold = 3

	// The REAL opencode fold wired to the REAL breaker (the production
	// wiring's shape — sessionstate_wiring.go).
	a, err := cmdsessionstate.New(cmdsessionstate.Config{
		PlatformDir:       t.TempDir(),
		Parser:            &opencode.ABITranslator{},
		Passwords:         []string{"pw"},
		FastCursor:        true,
		GenerationBreaker: br.observeAssistantTurn,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = a.Close() })

	// --- The transcript leg (harness-agnostic) ------------------------
	// The dead gateway's persisted assistant shape: ZERO parts, no
	// error field — the harness-agnostic classifier must mark it
	// FAILED-WITH-REASON with the verbatim (never a completed-empty
	// turn); the harness-internal translations are born-red pinned per
	// harness.
	emptyTurn := session.AssistantMessage("chaos-empty", nil, time.Unix(0, 0).UTC())
	marked := session.AttachTurnFailure(emptyTurn, chaosCapacity429)
	require.NotNil(t, marked.Error, "the dead gateway's empty turn must NOT render completed-empty")
	require.Equal(t, session.ErrCodeProviderError, marked.Error.Code)
	require.Equal(t, chaosCapacity429, marked.Error.Message, "the verbatim rides")

	// --- EPISODE 1: three dead turns → breaker trips → cooldown -------
	for i := 0; i < 3; i++ {
		feedDeadTurn(t, a, chaosSession, chaosCapacity429)
	}
	reports := sink.reports()
	require.Len(t, reports, 1, "the breaker trips ONCE per episode at the threshold")
	require.Equal(t, chaosSession, reports[0].sessionID)
	require.Equal(t, 3, reports[0].consecutive)
	require.Equal(t, chaosCapacity429, reports[0].lastErr, "the captured cause rides verbatim")

	// The map applied it: retryable → cooldown backlog, attempts
	// PRESERVED — the story WAITS (not terminus).
	var stage string
	var attempts int
	var pending bool
	var cooldownUntil *time.Time
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT stage, attempts, pending_input, cooldown_until FROM tasks WHERE id=$1`,
		task.ID).Scan(&stage, &attempts, &pending, &cooldownUntil))
	assert.Equal(t, board.StageBacklog, stage, "the retryable trip requeues — the story waits, not terminus")
	assert.False(t, pending, "a cooldown is NOT an escalation park")
	assert.Equal(t, attempts0, attempts, "NO attempt burn — the episode's increment rolled back to the pre-claim level (the §4.4 shape)")
	require.NotNil(t, cooldownUntil)
	assert.True(t, cooldownUntil.After(time.Now().Add(250*time.Second)),
		"the cooldown rides the provider's own window (~300s): %v", *cooldownUntil)

	// The attempt ledger records WHY (class/policy/window/verbatim).
	var n int
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT count(*) FROM board_events WHERE item_id=$1 AND action=$2`,
		task.ID, board.ActionGenerationUnhealthy).Scan(&n))
	require.Equal(t, 1, n)
	var payload struct {
		ShortID          string `json:"short_id"`
		Class            string `json:"class"`
		Policy           string `json:"policy"`
		RetryAfter       int    `json:"retry_after_seconds"`
		LastProviderErro string `json:"last_provider_error"`
	}
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT payload FROM board_events WHERE item_id=$1 AND action=$2 ORDER BY created_at DESC LIMIT 1`,
		task.ID, board.ActionGenerationUnhealthy).Scan(&payload))
	assert.Equal(t, task.ShortID, payload.ShortID, "the story identity rides the ledger")
	assert.Equal(t, "retryable", payload.Class)
	assert.Equal(t, "cooldown", payload.Policy)
	assert.Equal(t, 300, payload.RetryAfter)
	assert.Equal(t, chaosCapacity429, payload.LastProviderErro)

	// The committed event reached the publisher chain (the matcher's
	// input — which ACKS the cooldown blip unread, per the matcher pin).
	pubMu.Lock()
	require.Len(t, published, 1)
	evt := published[0]
	pubMu.Unlock()
	assert.Equal(t, board.ActionGenerationUnhealthy, evt.Action)
	var evtPolicy struct {
		Policy string `json:"policy"`
	}
	require.NoError(t, json.Unmarshal(evt.Payload, &evtPolicy))
	assert.Equal(t, "cooldown", evtPolicy.Policy)

	// --- EPISODE 2: exhaustion RECURRING across the cooldown ----------
	// The engine re-claims after the window (expire it), the gateway is
	// STILL dead, three more dead turns.
	_, err = pool.Exec(ctx, `UPDATE tasks SET cooldown_until=now()-interval '1 second' WHERE id=$1`, task.ID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE projects SET slot_cooldown_until=NULL WHERE id=$1`, p.ID)
	require.NoError(t, err)
	c2, err := svc.ClaimNext(ctx, "worker-chaos", ws)
	require.NoError(t, err)
	require.NotNil(t, c2.Task)
	require.Equal(t, task.ID, c2.Task.ID, "the same story re-claims")
	for i := 0; i < 3; i++ {
		feedDeadTurn(t, a, chaosSession, chaosCapacity429)
	}

	// The map escalates the PERSISTENT exhaustion: the pending_input
	// park with the typed condition — attempts STILL not burning.
	var stage2 string
	var attempts2 int
	var pending2 bool
	var waitReason string
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT stage, attempts, pending_input, wait_reason FROM tasks WHERE id=$1`,
		task.ID).Scan(&stage2, &attempts2, &pending2, &waitReason))
	assert.Equal(t, board.StageInProgress, stage2, "the park is in place, not a stage move")
	assert.True(t, pending2, "the persistent exhaustion escalates the park")
	assert.False(t, waitReason == "", "the park carries the cause")
	require.Equal(t, board.GenerationUnhealthyCausePrefix+chaosCapacity429, waitReason,
		"the typed condition carries the provider error VERBATIM")
	assert.Equal(t, attempts0+1, attempts2,
		"two episodes — the cooldown episode rolled back; the parked claim keeps its OWN single increment: the burn loop is closed")

	// The wake input: the escalate event on the publisher chain, story
	// identity in the payload.
	pubMu.Lock()
	require.Len(t, published, 2)
	esc := published[1]
	pubMu.Unlock()
	var escPolicy struct {
		Policy  string `json:"policy"`
		ShortID string `json:"short_id"`
	}
	require.NoError(t, json.Unmarshal(esc.Payload, &escPolicy))
	assert.Equal(t, "escalate", escPolicy.Policy)
	assert.Equal(t, task.ShortID, escPolicy.ShortID, "the subscriber wake carries the story identity")

	// --- The subscriber wake leg --------------------------------------
	// A subscriber opts into the escalation wake on the story; the
	// matcher's consult (EdgesForEntity) resolves the edge and the
	// event filter matches — the mint rides the matcher's own pins.
	subs := board.NewSubscriptionStore(pool)
	_, err = subs.Subscribe(ctx, board.SubscribeInput{
		EntityKind: board.SubEntityTask,
		EntityID:   task.ID,
		Subscriber: "ses-watcher",
		Events:     []string{board.SubEventGenerationUnhealthy},
	})
	require.NoError(t, err, "the escalation wake is IN the task vocabulary — subscribers can opt in")
	edges, err := subs.EdgesForEntity(ctx, task.ID, e.ID)
	require.NoError(t, err)
	require.Len(t, edges, 1, "the consult resolves the opted-in subscriber")
	assert.Equal(t, "ses-watcher", edges[0].Subscriber)
	assert.True(t, edges[0].WantsAny([]string{board.SubEventGenerationUnhealthy}),
		"the escalate event matches the edge's filter — the wake mints (matcher-pinned) with the story identity")

	// --- board_health's probe line: the spawn surface reads DEGRADED --
	h, err := svc.BoardHealthInWorkspace(ctx, ws)
	require.NoError(t, err)
	require.NotNil(t, h.DefaultModel, "a wired probe renders the line")
	assert.Equal(t, "glm-5.3-flash", h.DefaultModel.ID)
	assert.Equal(t, board.ModelProbe429, h.DefaultModel.Status, "the dead gateway reads DEGRADED — no hand-probing")
	assert.Equal(t, chaosCapacity429, h.DefaultModel.Detail, "the verbatim rides the health line")
	assert.False(t, h.DefaultModel.LastProbe.IsZero())
}
