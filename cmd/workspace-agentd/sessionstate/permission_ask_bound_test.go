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
// Red discipline: the pins bite by mutation — neutering the deny arm
// (BoardWorkers gate or the arm itself) reddens every pin below; on
// main (no arm at all) they cannot compile, so the mutation is the
// honest red both directions (the repo's seam-dependent convention).

// denyRecordingActor records every ANSWER_QUESTION the authority
// forwards and (mirroring the real harness) resolves the ask through
// the authority's contract entry on success — the INPUT_RESOLVED fold
// is what clears the projection in production (the event stream), so
// the test drives the same loop.
type denyRecordingActor struct {
	mu      sync.Mutex
	answers []abiv1.AnswerInputAction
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
	d.answers = append(d.answers, *ans)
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

func (d *denyRecordingActor) answersOf() []abiv1.AnswerInputAction {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]abiv1.AnswerInputAction, len(d.answers))
	copy(out, d.answers)
	return out
}

// permissionAskConfig builds the #2127 authority shape: an actor, the
// board-workers scope gate, and a shrink bound.
func permissionAskConfig(t *testing.T, actor sessionstate.Actor, workers func(string) bool, bound time.Duration) sessionstate.Config {
	t.Helper()
	return sessionstate.Config{
		PlatformDir:        t.TempDir(),
		Parser:             &fixtureParser{},
		Store:              &mapStore{},
		Passwords:          []string{"agentd-password"},
		Actor:              actor,
		BoardWorkers:       workers,
		PermissionAskBound: bound,
	}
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
	actor := &denyRecordingActor{}
	a := newAuthority(t, permissionAskConfig(t, actor, func(sid string) bool { return sid == "ses_worker" }, 40*time.Millisecond))
	actor.resolve = func(sid, inputID string) { a.IngestForTest(askResolved(sid, inputID)) }

	a.IngestForTest(askPermission("ses_worker", "per_1"))
	require.Equal(t, []string{"per_1"}, pendingIDsOf(t, a, "ses_worker"))

	time.Sleep(60 * time.Millisecond) // past the bound

	stats := a.Reconcile(context.Background())
	require.Equal(t, 1, stats.PermissionAskDenied, "the deny arm counted one bounded ask")
	answers := actor.answersOf()
	require.Len(t, answers, 1, "exactly one deny forward")
	require.Equal(t, "per_1", answers[0].GetInputId())
	require.Equal(t, "reject", answers[0].GetReply(), "the bound resolves DENIED")
	require.NotEmpty(t, answers[0].GetMessage(), "deny feedback rides the message field (the worker sees WHY)")
	require.Contains(t, answers[0].GetMessage(), "2127")

	require.Empty(t, pendingIDsOf(t, a, "ses_worker"), "the resolution folded — the turn proceeds")
	require.Equal(t, int64(1), a.Metrics().PermissionAskDenied, "the cumulative metric counts the deny")
}

// PIN 2127-B (the scope gate): a USER chat session's ask is NEVER
// denied — the bound exists to free board workers whose asks no human
// is watching; an interactive user's ask waits for the human for as
// long as the human takes (the inbox re-presentation owns that class).
func TestPin_2127_UserSessionAskNeverDenied(t *testing.T) {
	actor := &denyRecordingActor{}
	a := newAuthority(t, permissionAskConfig(t, actor, func(sid string) bool { return false }, 40*time.Millisecond))

	a.IngestForTest(askPermission("ses_user", "per_u1"))
	time.Sleep(60 * time.Millisecond) // past the bound

	stats := a.Reconcile(context.Background())
	require.Equal(t, 0, stats.PermissionAskDenied)
	require.Empty(t, actor.answersOf(), "no deny forward for a user session")
	require.Equal(t, []string{"per_u1"}, pendingIDsOf(t, a, "ses_user"), "the user's ask survives the bound")
}

// PIN 2127-C (permission-only): a QUESTION ask on a board worker is
// not denied by this bound — questions are the explicit ask-the-user
// surface with their own lifecycle; the bound exists for the tool-call
// permission class that suspends mid-turn.
func TestPin_2127_QuestionAskNotDenied(t *testing.T) {
	actor := &denyRecordingActor{}
	a := newAuthority(t, permissionAskConfig(t, actor, func(sid string) bool { return true }, 40*time.Millisecond))

	a.IngestForTest(askQuestion("ses_worker", "que_1"))
	time.Sleep(60 * time.Millisecond)

	stats := a.Reconcile(context.Background())
	require.Equal(t, 0, stats.PermissionAskDenied)
	require.Empty(t, actor.answersOf())
	require.Equal(t, []string{"que_1"}, pendingIDsOf(t, a, "ses_worker"))
}

// PIN 2127-D (fresh asks untouched): an ask YOUNGER than the bound is
// left alone this pass — the human keeps the whole bound to answer.
func TestPin_2127_FreshAskWithinBoundUntouched(t *testing.T) {
	actor := &denyRecordingActor{}
	a := newAuthority(t, permissionAskConfig(t, actor, func(sid string) bool { return true }, 10*time.Minute))

	a.IngestForTest(askPermission("ses_worker", "per_fresh"))
	stats := a.Reconcile(context.Background())
	require.Equal(t, 0, stats.PermissionAskDenied)
	require.Empty(t, actor.answersOf())
	require.Equal(t, []string{"per_fresh"}, pendingIDsOf(t, a, "ses_worker"))
}

// PIN 2127-E (absence is the resolution): a deny forward that 404s
// (the ask died between collection and the POST — user answered, turn
// aborted) folds resolved-by-absence, returns success, and still
// counts: the class of outcome is "the ask is gone; the turn
// proceeds".
func TestPin_2127_DenyResolvesByAbsenceOnNotFound(t *testing.T) {
	actor := &denyRecordingActor{failIDs: map[string]error{
		"per_gone": connect.NewError(connect.CodeNotFound, fmt.Errorf("harness: input not found")),
	}}
	a := newAuthority(t, permissionAskConfig(t, actor, func(sid string) bool { return true }, 40*time.Millisecond))

	a.IngestForTest(askPermission("ses_worker", "per_gone"))
	time.Sleep(60 * time.Millisecond)

	stats := a.Reconcile(context.Background())
	require.Equal(t, 1, stats.PermissionAskDenied, "the absence resolution counts — the ask is gone, the turn proceeds")
	require.Empty(t, pendingIDsOf(t, a, "ses_worker"), "resolve-by-absence folded the projected ask away")
}

// PIN 2127-F (retryable failure): a deny forward that fails with a
// non-404 error leaves the ask untouched — the next pass retries it
// (the deny arm is idempotent per ask); nothing is lost, nothing is
// half-resolved.
func TestPin_2127_DenyFailureRetriedNextPass(t *testing.T) {
	actor := &denyRecordingActor{}
	a := newAuthority(t, permissionAskConfig(t, actor, func(sid string) bool { return true }, 40*time.Millisecond))
	actor.resolve = func(sid, inputID string) { a.IngestForTest(askResolved(sid, inputID)) }

	a.IngestForTest(askPermission("ses_worker", "per_flaky"))
	time.Sleep(60 * time.Millisecond)

	// Round 1: the forward fails (unavailable harness).
	actor.mu.Lock()
	actor.failIDs = map[string]error{"per_flaky": connect.NewError(connect.CodeUnavailable, fmt.Errorf("harness busy"))}
	actor.mu.Unlock()
	stats := a.Reconcile(context.Background())
	require.Equal(t, 0, stats.PermissionAskDenied, "a failed forward does not count as a resolution")
	require.Equal(t, []string{"per_flaky"}, pendingIDsOf(t, a, "ses_worker"), "the ask survives a failed deny")

	// Round 2: the forward succeeds — bounded on the NEXT pass, no
	// state lost between passes.
	actor.mu.Lock()
	delete(actor.failIDs, "per_flaky")
	actor.mu.Unlock()
	stats = a.Reconcile(context.Background())
	require.Equal(t, 1, stats.PermissionAskDenied)
	require.Empty(t, pendingIDsOf(t, a, "ses_worker"))
}

// PIN 2127-G (the restart shape): an ask that survives an agentd
// restart is seeded back into the projection WITHOUT a first-seen
// stamp; the seed stamps one (seed time is the conservative floor —
// the ask already waited the restart gap), so the bound still
// terminates it instead of parking it forever on a restarted pod.
func TestPin_2127_SeededAskBoundedFromSeed(t *testing.T) {
	dir := t.TempDir()
	actor := &denyRecordingActor{}
	st := &askSeedStore{seeds: map[string]sessionstate.SessionSeed{
		"ses_worker": {
			Status: abiv1.SessionStatus_SESSION_STATUS_BUSY,
			PendingInputs: []*abiv1.InputRequest{
				{Id: "per_seed", Kind: abiv1.InputKind_INPUT_KIND_PERMISSION},
			},
		},
	}}
	cfg := permissionAskConfig(t, actor, func(sid string) bool { return sid == "ses_worker" }, 40*time.Millisecond)
	cfg.PlatformDir = dir
	cfg.Store = st
	a := newAuthority(t, cfg)
	require.NoError(t, a.Reseed(context.Background(), sessionstate.ReseedReasonBoot))
	require.Equal(t, []string{"per_seed"}, pendingIDsOf(t, a, "ses_worker"))

	time.Sleep(60 * time.Millisecond) // past the bound, measured from the seed stamp
	actor.resolve = func(sid, inputID string) { a.IngestForTest(askResolved(sid, inputID)) }

	stats := a.Reconcile(context.Background())
	require.Equal(t, 1, stats.PermissionAskDenied, "a seeded ask is bounded from its seed stamp")
	require.Empty(t, pendingIDsOf(t, a, "ses_worker"))
	require.Len(t, actor.answersOf(), 1)
}

// askSeedStore is a mapStore whose SessionStates carries pending inputs.
type askSeedStore struct {
	seeds map[string]sessionstate.SessionSeed
}

func (s *askSeedStore) SessionStates(context.Context) (map[string]sessionstate.SessionSeed, error) {
	return s.seeds, nil
}

func (s *askSeedStore) MessagePresence(_ context.Context, _ string, _ []string) (map[string]bool, error) {
	return map[string]bool{}, nil
}

func (s *askSeedStore) PendingInputs(context.Context) (map[string][]*abiv1.InputRequest, error) {
	return map[string][]*abiv1.InputRequest{}, nil
}

// PIN 2127-H (the unwired seam is inert): no BoardWorkers gate, no
// denies — the deploy posture where the registry seam is absent must
// not invent worker identity (degraded = today's behavior, loudly
// bounded elsewhere).
func TestPin_2127_UnwiredWorkersGateInert(t *testing.T) {
	actor := &denyRecordingActor{}
	cfg := permissionAskConfig(t, actor, nil, 40*time.Millisecond)
	a := newAuthority(t, cfg)

	a.IngestForTest(askPermission("ses_worker", "per_w1"))
	time.Sleep(60 * time.Millisecond)

	stats := a.Reconcile(context.Background())
	require.Equal(t, 0, stats.PermissionAskDenied)
	require.Empty(t, actor.answersOf())
	require.Equal(t, []string{"per_w1"}, pendingIDsOf(t, a, "ses_worker"))
}
