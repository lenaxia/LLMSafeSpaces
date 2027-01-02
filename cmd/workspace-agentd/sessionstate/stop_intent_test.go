package sessionstate_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// tsk-spatial-coach-picnics: the user's Stop is remembered. A Stop that
// races a turn admission is latched (accepted, not 502) and aborts the
// admitted turn as it goes live; every user Stop holds auto-resume off
// for UserStopResumeWindow; a new send clears both.

func (r *recordingActor) interrupts() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, v := range r.verbs {
		if v == "interrupt" {
			n++
		}
	}
	return n
}

type stopClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *stopClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *stopClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func withStopClock(t *testing.T) *stopClock {
	t.Helper()
	c := &stopClock{t: time.Date(2026, 12, 30, 17, 33, 9, 0, time.UTC)}
	t.Cleanup(sessionstate.SetStopIntentClockForTest(c.now))
	return c
}

// stopLatchRig: an authority whose admission parks inside Admit (the
// session lock held — "a turn is being admitted") and whose W1 lock
// wait is short.
func stopLatchRig(t *testing.T) (*sessionstate.Authority, *recordingActor, *blockingAdmitter, func(ctx context.Context, req *abiv1.ActionRequest) error, func(entry string, attempt uint32)) {
	t.Helper()
	a, actor, admitter, actResult, deliver := stopLatchRigResult(t)
	act := func(ctx context.Context, req *abiv1.ActionRequest) error {
		_, err := actResult(ctx, req)
		return err
	}
	return a, actor, admitter, act, deliver
}

// stopLatchRigResult is stopLatchRig whose act also returns the result.
func stopLatchRigResult(t *testing.T) (*sessionstate.Authority, *recordingActor, *blockingAdmitter, func(ctx context.Context, req *abiv1.ActionRequest) (*abiv1.ActionResult, error), func(entry string, attempt uint32)) {
	t.Helper()
	actor := &recordingActor{}
	admitter := newBlockingAdmitter()
	a := actionsAuthority(t, actor, allActions(), admitter, func(c *sessionstate.Config) {
		c.InterruptLockWait = 30 * time.Millisecond
	})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(admitter.release) }) })
	_, h := a.Handler()
	c := newAuthedServer(t, h)
	act := func(ctx context.Context, req *abiv1.ActionRequest) (*abiv1.ActionResult, error) {
		res, err := c.Act(ctx, connect.NewRequest(req))
		if err != nil {
			return nil, err
		}
		return res.Msg, nil
	}
	deliver := func(entry string, attempt uint32) {
		_, err := c.Deliver(context.Background(), connect.NewRequest(&abiv1.DeliveryRequest{
			SessionId: "s1", EntryId: entry, Attempt: attempt,
			Parts: []*abiv1.DeliveryPart{{Part: &abiv1.DeliveryPart_Text{Text: "hello " + entry}}},
		}))
		require.NoError(t, err)
	}
	return a, actor, admitter, act, deliver
}

func userStop(turn int64) *abiv1.ActionRequest {
	return &abiv1.ActionRequest{
		SessionId: "s1",
		Action: &abiv1.ActionRequest_Interrupt{Interrupt: &abiv1.InterruptAction{
			Reason: abiv1.InterruptReason_INTERRUPT_REASON_USER, IfTurnSeq: &turn,
		}},
	}
}

func busy(sid string) *abiv1.Event {
	return &abiv1.Event{Type: abiv1.EventType_EVENT_TYPE_SESSION_STATUS, SessionId: sid, Status: abiv1.SessionStatus_SESSION_STATUS_BUSY}
}

func idle(sid string) *abiv1.Event {
	return &abiv1.Event{Type: abiv1.EventType_EVENT_TYPE_SESSION_STATUS, SessionId: sid, Status: abiv1.SessionStatus_SESSION_STATUS_IDLE}
}

func awaitAdmission(t *testing.T, admitter *blockingAdmitter) {
	t.Helper()
	select {
	case <-admitter.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("admission never started")
	}
}

// The incident: Stop while a turn is being admitted. Pre-fix: 502 and
// nothing remembered — the auto-resume started a 2 h 45 min turn four
// seconds later.
func TestStopLatch_StopDuringAdmission_AbortsTheTurnOnStartAndHoldsAutoResume(t *testing.T) {
	withStopClock(t)
	a, actor, admitter, act, deliver := stopLatchRig(t)
	ctx := context.Background()

	deliver("e-1", 1)
	awaitAdmission(t, admitter) // the session lock is held by the admission

	require.NoError(t, act(ctx, userStop(1)),
		"a user Stop racing an admission is accepted (latched), not refused 502")
	require.Zero(t, actor.interrupts(), "nothing is live yet: the stop waits for the admitted turn")
	require.True(t, a.UserStopHold("s1", "test"), "auto-resume never starts while a user stop is latched")

	// The admitted turn goes live: the latch aborts it.
	a.IngestForTest(busy("s1"))
	require.Eventually(t, func() bool { return actor.interrupts() == 1 }, 2*time.Second, 5*time.Millisecond,
		"the admitted turn must be aborted as soon as it is live")

	// One-shot: the next turn (a queued message delivered after the
	// abort) is not aborted again.
	a.IngestForTest(idle("s1"))
	a.IngestForTest(busy("s1"))
	time.Sleep(50 * time.Millisecond)
	require.Equal(t, 1, actor.interrupts(), "the latch aborts one turn, not every later one")

	// No auto-resume follows: the post-Stop window still holds.
	require.True(t, a.UserStopHold("s1", "test"))
}

// A latched stop whose named turn is live (the lock holder is that
// turn's own synchronous admission) aborts it at once; a stop naming
// a turn that already ended stays the 409.
func TestStopLatch_NamedTurnLive_AbortsNow_StaleTurnStays409(t *testing.T) {
	withStopClock(t)
	a, actor, _, act, _ := stopLatchRig(t)
	ctx := context.Background()
	a.SetSessionTurnForTest("s1", 3)
	lock := a.SessionLockForTest("s1")
	lock.Lock() // the turn's admission holds the lock for the whole turn
	defer lock.Unlock()

	err := act(ctx, userStop(2))
	require.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err), "a stop aimed at an ended turn never kills the next one")
	require.Zero(t, actor.interrupts())

	require.NoError(t, act(ctx, userStop(3)))
	require.Eventually(t, func() bool { return actor.interrupts() == 1 }, 2*time.Second, 5*time.Millisecond,
		"the live named turn is aborted without waiting for its admission's lock")
}

// tsk-basic-abbey-rambles: the latch answer is distinguishable from an
// executed stop, so the UI can say "will stop as the turn starts"
// instead of "stopped".
func TestStopLatch_ResultSaysLatchedOnlyWhenLatched(t *testing.T) {
	withStopClock(t)
	_, _, admitter, act, deliver := stopLatchRigResult(t)
	ctx := context.Background()

	deliver("e-1", 1)
	awaitAdmission(t, admitter)
	res, err := act(ctx, userStop(1))
	require.NoError(t, err)
	require.True(t, res.GetInterrupt().GetLatched(), "a stop racing an admission answers latched")

	// A live named turn is aborted at once: not latched.
	a2, actor2, _, act2, _ := stopLatchRigResult(t)
	a2.SetSessionTurnForTest("s1", 3)
	lock := a2.SessionLockForTest("s1")
	lock.Lock()
	defer lock.Unlock()
	res, err = act2(ctx, userStop(3))
	require.NoError(t, err)
	require.False(t, res.GetInterrupt().GetLatched(), "an executed stop is not latched")
	require.Eventually(t, func() bool { return actor2.interrupts() == 1 }, 2*time.Second, 5*time.Millisecond)
}

// A non-user conditional interrupt keeps the retryable refusal: only
// the user's stop is latched.
func TestStopLatch_NonUserConditionalStillRefusedWhileAdmitting(t *testing.T) {
	withStopClock(t)
	a, actor, admitter, act, deliver := stopLatchRig(t)
	deliver("e-1", 1)
	awaitAdmission(t, admitter)
	turn := int64(1)
	err := act(context.Background(), &abiv1.ActionRequest{
		SessionId: "s1",
		Action: &abiv1.ActionRequest_Interrupt{Interrupt: &abiv1.InterruptAction{
			Reason: abiv1.InterruptReason_INTERRUPT_REASON_ADMIN, IfTurnSeq: &turn,
		}},
	})
	require.Equal(t, connect.CodeUnavailable, connect.CodeOf(err))
	require.True(t, a.UserStopHold("s1", "test"),
		"an admin force-abort is not latched, but auto-resume honors it (tsk-ember-pelican-supports)")
	a.IngestForTest(busy("s1"))
	time.Sleep(50 * time.Millisecond)
	require.Zero(t, actor.interrupts())
}

// Any user Stop (here the unconditional Force Stop) holds auto-resume
// off for the window, then lets go.
func TestUserStopHold_WindowAfterAnyUserStop(t *testing.T) {
	clock := withStopClock(t)
	a, _, _, act, _ := stopLatchRig(t)
	require.False(t, a.UserStopHold("s1", "test"))
	require.NoError(t, act(context.Background(), &abiv1.ActionRequest{
		SessionId: "s1",
		Action:    &abiv1.ActionRequest_Interrupt{Interrupt: &abiv1.InterruptAction{Reason: abiv1.InterruptReason_INTERRUPT_REASON_USER}},
	}))
	require.True(t, a.UserStopHold("s1", "test"))
	clock.advance(sessionstate.UserStopResumeWindow - time.Second)
	require.True(t, a.UserStopHold("s1", "test"), "inside the post-Stop window auto-resume stays off")
	clock.advance(2 * time.Second)
	require.False(t, a.UserStopHold("s1", "test"), "past the window the hold lets go")
}

// The latch is bounded: a turn that goes live after the latch window
// is not aborted.
func TestStopLatch_ExpiresAfterTheLatchWindow(t *testing.T) {
	clock := withStopClock(t)
	a, actor, admitter, act, deliver := stopLatchRig(t)
	deliver("e-1", 1)
	awaitAdmission(t, admitter)
	require.NoError(t, act(context.Background(), userStop(1)))
	clock.advance(sessionstate.StopIntentLatchWindow + time.Second)
	a.IngestForTest(busy("s1"))
	time.Sleep(50 * time.Millisecond)
	require.Zero(t, actor.interrupts(), "an expired latch aborts nothing")
}

// The user's next send clears the latch and the post-Stop hold; a
// retry of an entry from before the stop does not.
func TestStopLatch_NewUserSendClearsTheLatch(t *testing.T) {
	withStopClock(t)
	a, actor, admitter, act, deliver := stopLatchRig(t)
	deliver("e-1", 1)
	awaitAdmission(t, admitter)
	require.NoError(t, act(context.Background(), userStop(1)))
	require.True(t, a.UserStopHold("s1", "test"))

	deliver("e-1", 2) // the outbox's re-arm of the pre-stop entry
	require.True(t, a.UserStopHold("s1", "test"), "a retry of an entry from before the stop is not a new send")

	deliver("e-2", 1) // the user's next message
	require.False(t, a.UserStopHold("s1", "test"), "a new send clears the latch and the post-Stop hold")

	a.IngestForTest(busy("s1"))
	time.Sleep(50 * time.Millisecond)
	require.Zero(t, actor.interrupts(), "the new send's turn is never aborted by the cleared latch")
}

// The Act send verb is a new send too.
func TestStopLatch_ActSendClearsTheLatch(t *testing.T) {
	withStopClock(t)
	a, _, admitter, act, deliver := stopLatchRig(t)
	deliver("e-1", 1)
	awaitAdmission(t, admitter)
	require.NoError(t, act(context.Background(), userStop(1)))
	require.NoError(t, act(context.Background(), &abiv1.ActionRequest{
		SessionId: "s1",
		Action:    &abiv1.ActionRequest_Send{Send: &abiv1.SendAction{Text: "again"}},
	}))
	require.False(t, a.UserStopHold("s1", "test"))
}

// failingInterruptActor fails the first failN interrupts.
type failingInterruptActor struct {
	mu    sync.Mutex
	failN int
	calls int
}

func (f *failingInterruptActor) Act(_ context.Context, _ string, req *abiv1.ActionRequest) (*abiv1.ActionResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if req.GetInterrupt() != nil {
		f.calls++
		if f.calls <= f.failN {
			return nil, errors.New("harness abort refused")
		}
	}
	return verbResult(verbOf(req), req), nil
}

func (f *failingInterruptActor) interruptCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func latchWithActor(t *testing.T, actor sessionstate.Actor) *sessionstate.Authority {
	t.Helper()
	t.Cleanup(sessionstate.SetLatchedAbortBackoffForTest(time.Millisecond))
	admitter := newBlockingAdmitter()
	a := actionsAuthority(t, actor, allActions(), admitter, func(c *sessionstate.Config) {
		c.InterruptLockWait = 30 * time.Millisecond
	})
	t.Cleanup(func() { close(admitter.release) })
	_, h := a.Handler()
	c := newAuthedServer(t, h)
	_, err := c.Deliver(context.Background(), connect.NewRequest(&abiv1.DeliveryRequest{
		SessionId: "s1", EntryId: "e-1", Attempt: 1,
		Parts: []*abiv1.DeliveryPart{{Part: &abiv1.DeliveryPart_Text{Text: "hello"}}},
	}))
	require.NoError(t, err)
	awaitAdmission(t, admitter)
	_, err = c.Act(context.Background(), connect.NewRequest(userStop(1)))
	require.NoError(t, err)
	a.IngestForTest(busy("s1"))
	return a
}

// The stop already answered 200, so a latched abort that fails every
// attempt must surface (the Metrics counter behind
// llmsafespaces_stop_latch_abort_failures_total), and the resume hold
// stays on.
func TestStopLatch_AbortFailureSurfaces(t *testing.T) {
	withStopClock(t)
	actor := &failingInterruptActor{failN: 100}
	a := latchWithActor(t, actor)
	require.Eventually(t, func() bool { return a.Metrics().StopLatchAbortFailures == 1 }, 3*time.Second, 5*time.Millisecond,
		"a latched abort that failed every attempt must be counted")
	require.Equal(t, 3, actor.interruptCalls(), "the latched abort is retried, bounded")
	require.True(t, a.UserStopHold("s1", "test"), "a failed abort never re-opens auto-resume")
}

// A transient failure is retried and the abort lands: nothing counted.
func TestStopLatch_AbortRetriesATransientFailure(t *testing.T) {
	withStopClock(t)
	actor := &failingInterruptActor{failN: 1}
	a := latchWithActor(t, actor)
	require.Eventually(t, func() bool { return actor.interruptCalls() == 2 }, 3*time.Second, 5*time.Millisecond)
	time.Sleep(20 * time.Millisecond)
	require.Zero(t, a.Metrics().StopLatchAbortFailures)
}

// A compaction going busy is not the admitted turn: the latch waits for
// the real turn.
func TestStopLatch_CompactionDoesNotConsumeTheLatch(t *testing.T) {
	withStopClock(t)
	a, actor, admitter, act, deliver := stopLatchRig(t)
	deliver("e-1", 1)
	awaitAdmission(t, admitter)
	require.NoError(t, act(context.Background(), userStop(1)))
	a.IngestForTest(&abiv1.Event{Type: abiv1.EventType_EVENT_TYPE_SESSION_STATUS, SessionId: "s1", Status: abiv1.SessionStatus_SESSION_STATUS_COMPACTING})
	time.Sleep(50 * time.Millisecond)
	require.Zero(t, actor.interrupts(), "a compaction is not aborted by the latch")
	a.IngestForTest(idle("s1"))
	a.IngestForTest(busy("s1"))
	require.Eventually(t, func() bool { return actor.interrupts() == 1 }, 2*time.Second, 5*time.Millisecond,
		"the latch still aborts the admitted turn")
}
