// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstate_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// permission_ask_bound_test.go — the #2127 pins: an unanswered PERMISSION
// ask on a BOARD-SPAWNED WORKER session suspends the worker's turn
// invisibly (subscriptions fire on turn END only; the board reads the
// worker busy/quiet). The agentd-side bound terminates that suspension:
// past the bound the ask resolves DENIED (reply "reject") so the turn
// proceeds — the worker sees the denial and declares its user-wait,
// reports, and ends the turn instead of parking mid-turn forever.
//
// The store models the HARNESS's live ask registry honestly (the
// reconcile pass's lease diff reaps asks the live registry does not
// hold — #1310 slice B — so a pin that projects an ask without
// registering it live measures the DIFF, not the deny bound).
//
// Red discipline: the pins bite by mutation — neutering the deny arm
// or the BoardWorkers gate reddens them (the repo's seam-dependent
// convention; the mutation rounds are in the lane worklog).

// denyRecordingActor records every ANSWER_QUESTION the authority
// forwards and (mirroring the real harness) resolves the ask through
// the authority's contract entry on success — the INPUT_RESOLVED fold
// is what clears the projection in production (the event stream), so
// the test drives the same loop.
type denyRecordingActor struct {
	mu      sync.Mutex
	answers []*abiv1.AnswerInputAction
	resolve func(sessionID, inputID string)
	failIDs map[string]error // inputID -> typed error to return instead
}

func (d *denyRecordingActor) Act(_ context.Context, sessionID string, req *abiv1.ActionRequest) (*abiv1.ActionResult, error) {
	ans := req.GetAnswerQuestion()
	if ans == nil {
		return &abiv1.ActionResult{SessionId: sessionID}, nil
	}
	d.mu.Lock()
	if err, ok := d.failIDs[ans.GetInputId()]; ok {
		d.mu.Unlock()
		return nil, err
	}
	d.answers = append(d.answers, ans)
	resolve := d.resolve
	d.mu.Unlock()
	if resolve != nil {
		resolve(sessionID, ans.GetInputId())
	}
	return &abiv1.ActionResult{
		SessionId: sessionID,
		Result:    &abiv1.ActionResult_AnswerQuestion{AnswerQuestion: &abiv1.AnswerInputResult{InputId: ans.GetInputId()}},
	}, nil
}

func (d *denyRecordingActor) answersOf() []*abiv1.AnswerInputAction {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]*abiv1.AnswerInputAction, len(d.answers))
	copy(out, d.answers)
	return out
}

func (d *denyRecordingActor) setFailure(inputID string, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err == nil {
		delete(d.failIDs, inputID)
		return
	}
	if d.failIDs == nil {
		d.failIDs = map[string]error{}
	}
	d.failIDs[inputID] = err
}

// askRegistryStore models the harness ask registry: SessionStates seeds
// (the Reseed path — the restart pin) and PendingInputs (the LIVE ask
// set the lease diff consults). Tests register an ask live when they
// project it; the resolve callback drops it from the registry exactly
// as the real harness does when a reply lands.
type askRegistryStore struct {
	mu    sync.Mutex
	live  map[string][]*abiv1.InputRequest
	seeds map[string]sessionstate.SessionSeed
}

func (s *askRegistryStore) register(sessionID string, in *abiv1.InputRequest) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.live == nil {
		s.live = map[string][]*abiv1.InputRequest{}
	}
	s.live[sessionID] = append(s.live[sessionID], in)
}

func (s *askRegistryStore) drop(sessionID, inputID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rest := s.live[sessionID][:0]
	for _, in := range s.live[sessionID] {
		if in.GetId() != inputID {
			rest = append(rest, in)
		}
	}
	s.live[sessionID] = rest
}

func (s *askRegistryStore) SessionStates(context.Context) (map[string]sessionstate.SessionSeed, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]sessionstate.SessionSeed, len(s.seeds))
	for k, v := range s.seeds {
		out[k] = v
	}
	return out, nil
}

func (s *askRegistryStore) MessagePresence(_ context.Context, _ string, _ []string) (map[string]bool, error) {
	return map[string]bool{}, nil
}

func (s *askRegistryStore) PendingInputs(context.Context) (map[string][]*abiv1.InputRequest, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string][]*abiv1.InputRequest, len(s.live))
	for k, v := range s.live {
		out[k] = v
	}
	return out, nil
}

// boundHarness is the #2127 authority shape: an actor, the
// board-workers scope gate, a shrink bound, and the honest ask
// registry. The resolve callback wires the actor's resolution back
// through BOTH the projection fold and the live registry.
type boundHarness struct {
	a     *sessionstate.Authority
	actor *denyRecordingActor
	store *askRegistryStore
}

func newBoundHarness(t *testing.T, workers func(string) bool, bound time.Duration) *boundHarness {
	t.Helper()
	h := &boundHarness{
		actor: &denyRecordingActor{},
		store: &askRegistryStore{},
	}
	h.a = newAuthority(t, sessionstate.Config{
		PlatformDir:        t.TempDir(),
		Parser:             &fixtureParser{},
		Store:              h.store,
		Passwords:          []string{"agentd-password"},
		Actor:              h.actor,
		BoardWorkers:       workers,
		PermissionAskBound: bound,
	})
	h.actor.resolve = func(sid, inputID string) {
		h.a.IngestForTest(askResolved(sid, inputID))
		h.store.drop(sid, inputID)
	}
	return h
}

func askPermission(sessionID, inputID string) *abiv1.Event {
	return &abiv1.Event{
		SessionId: sessionID,
		Type:      abiv1.EventType_EVENT_TYPE_INPUT_REQUEST,
		Input: &abiv1.InputRequest{
			Id:         inputID,
			Kind:       abiv1.InputKind_INPUT_KIND_PERMISSION,
			Tool:       &abiv1.ToolRef{CallId: "call-1"},
			Permission: "bash",
		},
	}
}

func askQuestion(sessionID, inputID string) *abiv1.Event {
	return &abiv1.Event{
		SessionId: sessionID,
		Type:      abiv1.EventType_EVENT_TYPE_INPUT_REQUEST,
		Input: &abiv1.InputRequest{
			Id:       inputID,
			Kind:     abiv1.InputKind_INPUT_KIND_QUESTION,
			Question: "continue?",
		},
	}
}

func askResolved(sessionID, inputID string) *abiv1.Event {
	return &abiv1.Event{
		SessionId: sessionID,
		Type:      abiv1.EventType_EVENT_TYPE_INPUT_RESOLVED,
		Input:     &abiv1.InputRequest{Id: inputID},
	}
}

func pendingIDsOf(t *testing.T, a *sessionstate.Authority, sessionID string) []string {
	t.Helper()
	st := a.State()
	v, ok := st.Sessions[sessionID]
	require.True(t, ok, "session %s projected", sessionID)
	ids := make([]string, 0, len(v.PendingInputs))
	for _, in := range v.PendingInputs {
		ids = append(ids, in.GetId())
	}
	return ids
}

// PIN 2127-A (the core bound): a board worker's PERMISSION ask past the
// bound resolves DENIED — the authority forwards exactly one
// answer_question carrying the input id, reply "reject", and the
// deny-feedback message naming the bound and the user-wait remedy; the
// resolution clears the projection (the turn proceeds); the per-pass
// stat and the cumulative metric both count it.
func TestPin_2127_WorkerPermissionAskDeniedAfterBound(t *testing.T) {
	h := newBoundHarness(t, func(sid string) bool { return sid == "ses_worker" }, 40*time.Millisecond)

	h.a.IngestForTest(askPermission("ses_worker", "per_1"))
	h.store.register("ses_worker", &abiv1.InputRequest{Id: "per_1", Kind: abiv1.InputKind_INPUT_KIND_PERMISSION})
	require.Equal(t, []string{"per_1"}, pendingIDsOf(t, h.a, "ses_worker"))

	time.Sleep(60 * time.Millisecond) // past the bound

	stats := h.a.Reconcile(context.Background())
	require.Equal(t, 1, stats.PermissionAskDenied, "the deny arm counted one bounded ask")
	answers := h.actor.answersOf()
	require.Len(t, answers, 1, "exactly one deny forward")
	require.Equal(t, "per_1", answers[0].GetInputId())
	require.Equal(t, "reject", answers[0].GetReply(), "the bound resolves DENIED")
	require.NotEmpty(t, answers[0].GetMessage(), "deny feedback rides the message field (the worker sees WHY)")
	require.Contains(t, answers[0].GetMessage(), "2127")
	require.Contains(t, answers[0].GetMessage(), "bound")

	require.Empty(t, pendingIDsOf(t, h.a, "ses_worker"), "the resolution folded — the turn proceeds")
	require.Equal(t, int64(1), h.a.Metrics().PermissionAskDenied, "the cumulative metric counts the deny")
}

// PIN 2127-B (the scope gate): a USER chat session's ask is NEVER
// denied — the bound exists to free board workers whose asks no human
// is watching; an interactive user's ask waits for the human for as
// long as the human takes (the inbox re-presentation owns that class).
func TestPin_2127_UserSessionAskNeverDenied(t *testing.T) {
	h := newBoundHarness(t, func(sid string) bool { return false }, 40*time.Millisecond)

	h.a.IngestForTest(askPermission("ses_user", "per_u1"))
	h.store.register("ses_user", &abiv1.InputRequest{Id: "per_u1", Kind: abiv1.InputKind_INPUT_KIND_PERMISSION})
	time.Sleep(60 * time.Millisecond) // past the bound

	stats := h.a.Reconcile(context.Background())
	require.Equal(t, 0, stats.PermissionAskDenied)
	require.Empty(t, h.actor.answersOf(), "no deny forward for a user session")
	require.Equal(t, []string{"per_u1"}, pendingIDsOf(t, h.a, "ses_user"), "the user's ask survives the bound")
}

// PIN 2127-C (permission-only): a QUESTION ask on a board worker is
// not denied by this bound — questions are the explicit ask-the-user
// surface with their own lifecycle; the bound exists for the tool-call
// permission class that suspends mid-turn.
func TestPin_2127_QuestionAskNotDenied(t *testing.T) {
	h := newBoundHarness(t, func(sid string) bool { return true }, 40*time.Millisecond)

	h.a.IngestForTest(askQuestion("ses_worker", "que_1"))
	h.store.register("ses_worker", &abiv1.InputRequest{Id: "que_1", Kind: abiv1.InputKind_INPUT_KIND_QUESTION})
	time.Sleep(60 * time.Millisecond)

	stats := h.a.Reconcile(context.Background())
	require.Equal(t, 0, stats.PermissionAskDenied)
	require.Empty(t, h.actor.answersOf())
	require.Equal(t, []string{"que_1"}, pendingIDsOf(t, h.a, "ses_worker"))
}

// PIN 2127-D (fresh asks untouched): an ask YOUNGER than the bound is
// left alone this pass — the human keeps the whole bound to answer.
func TestPin_2127_FreshAskWithinBoundUntouched(t *testing.T) {
	h := newBoundHarness(t, func(sid string) bool { return true }, 10*time.Minute)

	h.a.IngestForTest(askPermission("ses_worker", "per_fresh"))
	h.store.register("ses_worker", &abiv1.InputRequest{Id: "per_fresh", Kind: abiv1.InputKind_INPUT_KIND_PERMISSION})
	stats := h.a.Reconcile(context.Background())
	require.Equal(t, 0, stats.PermissionAskDenied)
	require.Empty(t, h.actor.answersOf())
	require.Equal(t, []string{"per_fresh"}, pendingIDsOf(t, h.a, "ses_worker"))
}

// PIN 2127-E (absence is the resolution): a deny forward that 404s
// (the ask died between collection and the POST — user answered, turn
// aborted) folds resolved-by-absence, returns success, and still
// counts: the class of outcome is "the ask is gone; the turn
// proceeds".
func TestPin_2127_DenyResolvesByAbsenceOnNotFound(t *testing.T) {
	h := newBoundHarness(t, func(sid string) bool { return true }, 40*time.Millisecond)
	h.actor.setFailure("per_gone", connect.NewError(connect.CodeNotFound, fmt.Errorf("harness: input not found")))

	// The ask is NOT registered live: the 404 means the harness already
	// dropped it (turn aborted mid-ask) — the live registry holds it no
	// more than the reply route does.
	h.a.IngestForTest(askPermission("ses_worker", "per_gone"))
	time.Sleep(60 * time.Millisecond)

	stats := h.a.Reconcile(context.Background())
	require.Equal(t, 1, stats.PermissionAskDenied, "the absence resolution counts — the ask is gone, the turn proceeds")
	require.Empty(t, pendingIDsOf(t, h.a, "ses_worker"), "resolve-by-absence folded the projected ask away")
}

// PIN 2127-F (retryable failure): a deny forward that fails with a
// non-404 error leaves the ask untouched — the next pass retries it
// (the deny arm is idempotent per ask); nothing is lost, nothing is
// half-resolved.
func TestPin_2127_DenyFailureRetriedNextPass(t *testing.T) {
	h := newBoundHarness(t, func(sid string) bool { return true }, 40*time.Millisecond)

	h.a.IngestForTest(askPermission("ses_worker", "per_flaky"))
	h.store.register("ses_worker", &abiv1.InputRequest{Id: "per_flaky", Kind: abiv1.InputKind_INPUT_KIND_PERMISSION})
	time.Sleep(60 * time.Millisecond)

	// Round 1: the forward fails (unavailable harness).
	h.actor.setFailure("per_flaky", connect.NewError(connect.CodeUnavailable, fmt.Errorf("harness busy")))
	stats := h.a.Reconcile(context.Background())
	require.Equal(t, 0, stats.PermissionAskDenied, "a failed forward does not count as a resolution")
	require.Equal(t, []string{"per_flaky"}, pendingIDsOf(t, h.a, "ses_worker"), "the ask survives a failed deny")

	// Round 2: the forward succeeds — bounded on the NEXT pass, no
	// state lost between passes.
	h.actor.setFailure("per_flaky", nil)
	stats = h.a.Reconcile(context.Background())
	require.Equal(t, 1, stats.PermissionAskDenied)
	require.Empty(t, pendingIDsOf(t, h.a, "ses_worker"))
}

// PIN 2127-G (the restart shape): an ask that survives an agentd
// restart is seeded back into the projection WITHOUT a first-seen
// stamp; the seed stamps one (seed time is the conservative floor —
// the ask already waited the restart gap), so the bound still
// terminates it instead of parking it forever on a restarted pod.
func TestPin_2127_SeededAskBoundedFromSeed(t *testing.T) {
	h := newBoundHarness(t, func(sid string) bool { return sid == "ses_worker" }, 40*time.Millisecond)
	h.store.mu.Lock()
	h.store.seeds = map[string]sessionstate.SessionSeed{
		"ses_worker": {
			Status: abiv1.SessionStatus_SESSION_STATUS_BUSY,
			PendingInputs: []*abiv1.InputRequest{
				{Id: "per_seed", Kind: abiv1.InputKind_INPUT_KIND_PERMISSION},
			},
		},
	}
	h.store.mu.Unlock()
	require.NoError(t, h.a.Reseed(context.Background(), sessionstate.ReseedReasonBoot))
	require.Equal(t, []string{"per_seed"}, pendingIDsOf(t, h.a, "ses_worker"))

	// The restarted pod's ask registry still holds the live ask (the
	// harness process was not restarted — only agentd).
	h.store.register("ses_worker", &abiv1.InputRequest{Id: "per_seed", Kind: abiv1.InputKind_INPUT_KIND_PERMISSION})

	time.Sleep(60 * time.Millisecond) // past the bound, measured from the seed stamp
	stats := h.a.Reconcile(context.Background())
	require.Equal(t, 1, stats.PermissionAskDenied, "a seeded ask is bounded from its seed stamp")
	require.Empty(t, pendingIDsOf(t, h.a, "ses_worker"))
	require.Len(t, h.actor.answersOf(), 1)
}

// PIN 2127-H (the unwired seam is inert): no BoardWorkers gate, no
// denies — the deploy posture where the registry seam is absent must
// not invent worker identity (degraded = today's behavior, loudly
// bounded elsewhere).
func TestPin_2127_UnwiredWorkersGateInert(t *testing.T) {
	h := newBoundHarness(t, nil, 40*time.Millisecond)

	h.a.IngestForTest(askPermission("ses_worker", "per_w1"))
	h.store.register("ses_worker", &abiv1.InputRequest{Id: "per_w1", Kind: abiv1.InputKind_INPUT_KIND_PERMISSION})
	time.Sleep(60 * time.Millisecond)

	stats := h.a.Reconcile(context.Background())
	require.Equal(t, 0, stats.PermissionAskDenied)
	require.Empty(t, h.actor.answersOf())
	require.Equal(t, []string{"per_w1"}, pendingIDsOf(t, h.a, "ses_worker"))
}

// hangActor parks every answer forward until the caller's budget cuts
// it (the worst-case harness: the POST never completes on its own).
type hangActor struct {
	mu      sync.Mutex
	entered int
}

func (h *hangActor) Act(ctx context.Context, _ string, _ *abiv1.ActionRequest) (*abiv1.ActionResult, error) {
	h.mu.Lock()
	h.entered++
	h.mu.Unlock()
	<-ctx.Done() // the hang: only the caller's deadline can end it
	return nil, ctx.Err()
}

func (h *hangActor) enteredOf() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.entered
}

// PIN 2127-I (the pass budget — round-0's blocker): the deny arm is
// bounded by ONE pass budget. Three aged candidates against a hung
// harness complete the Reconcile pass within ~1 budget cycle — never
// N × answerForwardBudget serial forwards on the single watchdog
// goroutine (which would delay lease convergence for every session on
// the pod, the exact #2127 incident class the arm exists to end). The
// un-bounded candidates retry on the next pass (idempotent per ask).
func TestPin_2127_DenyArmPassBounded(t *testing.T) {
	actor := &hangActor{}
	store := &askRegistryStore{}
	a := newAuthority(t, sessionstate.Config{
		PlatformDir:        t.TempDir(),
		Parser:             &fixtureParser{},
		Store:              store,
		Passwords:          []string{"agentd-password"},
		Actor:              actor,
		BoardWorkers:       func(string) bool { return true },
		PermissionAskBound: 40 * time.Millisecond,
	})
	a.SetReconcileTimeoutForTest(250 * time.Millisecond)

	for i := 1; i <= 3; i++ {
		sid := fmt.Sprintf("ses_w%d", i)
		id := fmt.Sprintf("per_w%d", i)
		a.IngestForTest(askPermission(sid, id))
		store.register(sid, &abiv1.InputRequest{Id: id, Kind: abiv1.InputKind_INPUT_KIND_PERMISSION})
	}
	time.Sleep(60 * time.Millisecond) // all three past the bound

	t0 := time.Now()
	stats := a.Reconcile(context.Background())
	elapsed := time.Since(t0)

	require.Less(t, elapsed, 1500*time.Millisecond,
		"the arm must complete within ~1 pass budget (250ms), not N x answerForwardBudget serial forwards — took %s", elapsed)
	require.Equal(t, 0, stats.PermissionAskDenied, "a hung harness denies nothing this pass")
	require.GreaterOrEqual(t, actor.enteredOf(), 1, "the arm attempted at least one forward before the budget cut")
	require.Equal(t, []string{"per_w1"}, pendingIDsOf(t, a, "ses_w1"),
		"the un-forwarded candidates survive for the next pass (idempotent per ask)")
}
