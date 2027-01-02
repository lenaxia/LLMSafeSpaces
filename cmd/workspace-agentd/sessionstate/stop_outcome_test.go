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

// tsk-ember-pelican-supports: every stop is counted by outcome, a stop
// that could not take the admission lock is logged and counted, and a
// stop whose harness process was killed leaves the session idle in the
// projection (agentd's live registry), with auto-resume held off.

// outcomeActor answers interrupts with a fixed outcome (or error).
type outcomeActor struct {
	mu       sync.Mutex
	outcome  abiv1.InterruptOutcome
	err      error
	inflight int
}

func (o *outcomeActor) Act(_ context.Context, _ string, req *abiv1.ActionRequest) (*abiv1.ActionResult, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if req.GetInterrupt() == nil {
		return verbResult(verbOf(req), req), nil
	}
	o.inflight++
	if o.err != nil {
		return nil, o.err
	}
	return &abiv1.ActionResult{Result: &abiv1.ActionResult_Interrupt{Interrupt: &abiv1.InterruptResult{Outcome: o.outcome}}}, nil
}

func (o *outcomeActor) interrupts() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.inflight
}

func outcomeRig(t *testing.T, actor sessionstate.Actor, admitter sessionstate.Admitter) (*sessionstate.Authority, abiclientIface) {
	t.Helper()
	a := actionsAuthority(t, actor, allActions(), admitter, func(c *sessionstate.Config) {
		c.InterruptLockWait = 30 * time.Millisecond
	})
	_, h := a.Handler()
	return a, newAuthedServer(t, h)
}

func userForceStop() *abiv1.ActionRequest {
	return &abiv1.ActionRequest{
		SessionId: "s1",
		Action: &abiv1.ActionRequest_Interrupt{Interrupt: &abiv1.InterruptAction{
			Reason: abiv1.InterruptReason_INTERRUPT_REASON_USER, Force: true,
		}},
	}
}

// A stop that killed the harness process: the result says KILLED, the
// projection's in-flight turn ends (busy clears), it is counted as an
// escalated kill, and auto-resume stays off.
func TestStopOutcome_KilledProcessSettlesTheTurn(t *testing.T) {
	withStopClock(t)
	actor := &outcomeActor{outcome: abiv1.InterruptOutcome_INTERRUPT_OUTCOME_KILLED}
	a, c := outcomeRig(t, actor, nil)
	a.IngestForTest(busy("s1"))
	require.True(t, a.State().Sessions["s1"].Busy)

	res, err := c.Act(context.Background(), connect.NewRequest(userForceStop()))
	require.NoError(t, err)
	require.Equal(t, abiv1.InterruptOutcome_INTERRUPT_OUTCOME_KILLED, res.Msg.GetInterrupt().GetOutcome())
	require.False(t, a.State().Sessions["s1"].Busy, "the killed turn is no longer in flight in agentd's registry")
	require.EqualValues(t, 1, a.StopOutcomes()[sessionstate.StopOutcomeEscalatedKill])
	require.True(t, a.UserStopHold("s1", "test"), "auto-resume does not restart the killed turn")
}

// A cooperative abort is counted as applied and leaves the projection to
// the harness's own settle.
func TestStopOutcome_AbortedIsApplied(t *testing.T) {
	actor := &outcomeActor{outcome: abiv1.InterruptOutcome_INTERRUPT_OUTCOME_ABORTED}
	a, c := outcomeRig(t, actor, nil)
	a.IngestForTest(busy("s1"))
	_, err := c.Act(context.Background(), connect.NewRequest(userForceStop()))
	require.NoError(t, err)
	require.EqualValues(t, 1, a.StopOutcomes()[sessionstate.StopOutcomeApplied])
	require.Zero(t, a.StopOutcomes()[sessionstate.StopOutcomeEscalatedKill])
}

func TestStopOutcome_ActorErrorIsFailed(t *testing.T) {
	actor := &outcomeActor{err: errors.New("bridge down")}
	a, c := outcomeRig(t, actor, nil)
	_, err := c.Act(context.Background(), connect.NewRequest(userForceStop()))
	require.Error(t, err)
	require.EqualValues(t, 1, a.StopOutcomes()[sessionstate.StopOutcomeFailed])
}

// Stops at the admission lock: a user stop naming a turn is latched
// (and says so in its result), a non-user conditional stop is refused;
// both are counted.
func TestStopOutcome_AtTheLock_LatchedAndRefusedCounted(t *testing.T) {
	withStopClock(t)
	actor := &outcomeActor{outcome: abiv1.InterruptOutcome_INTERRUPT_OUTCOME_KILLED}
	admitter := newBlockingAdmitter()
	a, c := outcomeRig(t, actor, admitter)
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(admitter.release) }) })
	_, err := c.Deliver(context.Background(), connect.NewRequest(&abiv1.DeliveryRequest{
		SessionId: "s1", EntryId: "e-1", Attempt: 1,
		Parts: []*abiv1.DeliveryPart{{Part: &abiv1.DeliveryPart_Text{Text: "hello"}}},
	}))
	require.NoError(t, err)
	awaitAdmission(t, admitter)

	res, err := c.Act(context.Background(), connect.NewRequest(userStop(1)))
	require.NoError(t, err)
	require.True(t, res.Msg.GetInterrupt().GetLatched(), "the latched stop says it was latched")
	require.EqualValues(t, 1, a.StopOutcomes()[sessionstate.StopOutcomeLatched])

	turn := int64(1)
	_, err = c.Act(context.Background(), connect.NewRequest(&abiv1.ActionRequest{
		SessionId: "s1",
		Action: &abiv1.ActionRequest_Interrupt{Interrupt: &abiv1.InterruptAction{
			Reason: abiv1.InterruptReason_INTERRUPT_REASON_SYSTEM_RESTART, IfTurnSeq: &turn,
		}},
	}))
	require.Equal(t, connect.CodeUnavailable, connect.CodeOf(err))
	require.EqualValues(t, 1, a.StopOutcomes()[sessionstate.StopOutcomeRefused])

	// The admitted turn goes live: the latch fires, the (killing) abort
	// lands, and the turn is settled in the projection.
	a.IngestForTest(busy("s1"))
	require.Eventually(t, func() bool { return actor.interrupts() == 1 }, 2*time.Second, 5*time.Millisecond)
	require.Eventually(t, func() bool {
		// The admission still parked in the blocking admitter keeps the
		// queue depth (a different busy component): the harness turn
		// itself is what the kill ends.
		return a.StopOutcomes()[sessionstate.StopOutcomeEscalatedKill] == 1 &&
			!a.State().Sessions["s1"].BusyComponents.GetStreaming()
	}, 2*time.Second, 5*time.Millisecond, "the latched stop's kill settles the turn too")
}

// A stop aimed at a turn that already ended is counted stale.
func TestStopOutcome_StaleCounted(t *testing.T) {
	actor := &outcomeActor{outcome: abiv1.InterruptOutcome_INTERRUPT_OUTCOME_ABORTED}
	a, c := outcomeRig(t, actor, nil)
	_, err := c.Act(context.Background(), connect.NewRequest(userStop(9)))
	require.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err))
	require.EqualValues(t, 1, a.StopOutcomes()[sessionstate.StopOutcomeStale])
	require.Zero(t, actor.interrupts())
}
