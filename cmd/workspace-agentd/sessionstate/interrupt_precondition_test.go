package sessionstate_test

import (
	"context"
	"sync"
	"testing"

	"connectrpc.com/connect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// Design 0081 §3A over the real Act surface: a refused interrupt NEVER
// reaches the harness (the actor records nothing), and the system
// stuck-input reason is agentd's own — refused from any Act caller.
func TestActOp_InterruptPrecondition_RefusalNeverReachesTheHarness(t *testing.T) {
	actor := &recordingActor{}
	a := actionsAuthority(t, actor, allActions(), &recordingAdmitter{})
	_, h := a.Handler()
	c := newAuthedServer(t, h)
	ctx := context.Background()
	turn := int64(7)

	// No record for the session: the turn the stop was aimed at is not
	// in flight → stale_turn, no harness call.
	_, err := c.Act(ctx, connect.NewRequest(&abiv1.ActionRequest{
		SessionId: "s-gone",
		Action:    &abiv1.ActionRequest_Interrupt{Interrupt: &abiv1.InterruptAction{Reason: abiv1.InterruptReason_INTERRUPT_REASON_USER, IfTurnSeq: &turn}},
	}))
	require.Error(t, err)
	require.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err))

	_, err = c.Act(ctx, connect.NewRequest(&abiv1.ActionRequest{
		SessionId: "s1",
		Action:    &abiv1.ActionRequest_Interrupt{Interrupt: &abiv1.InterruptAction{Reason: abiv1.InterruptReason_INTERRUPT_REASON_SYSTEM_STUCK_INPUT}},
	}))
	require.Error(t, err)
	require.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err), "SYSTEM_STUCK_INPUT is reserved for agentd's own reaper")

	actor.mu.Lock()
	require.Empty(t, actor.verbs, "a refused interrupt must never reach the harness")
	actor.mu.Unlock()

	// The legacy unconditional stop still executes.
	res, err := c.Act(ctx, connect.NewRequest(&abiv1.ActionRequest{
		SessionId: "s1",
		Action:    &abiv1.ActionRequest_Interrupt{Interrupt: &abiv1.InterruptAction{}},
	}))
	require.NoError(t, err)
	require.NotNil(t, res.Msg.GetInterrupt())
}

// TurnLifecycle.tla W1 (#2572, I-A2 trace 2): a conditional stop holds
// the session admission lock from its check until the harness abort
// returns — no turn can be admitted in between, so the abort lands on
// exactly the turn the check passed for.
func TestActOp_ConditionalStopHoldsTheAdmissionLockUntilTheAbortReturns(t *testing.T) {
	actor := &recordingActor{enter: make(chan string), relead: make(chan struct{})}
	a := actionsAuthority(t, actor, allActions(), &recordingAdmitter{})
	_, h := a.Handler()
	c := newAuthedServer(t, h)
	ctx := context.Background()
	// Make the session's turn identity known (turn 1 in flight).
	a.SetSessionTurnForTest("s1", 1)
	turn := int64(1)
	done := make(chan error, 1)
	go func() {
		_, err := c.Act(ctx, connect.NewRequest(&abiv1.ActionRequest{
			SessionId: "s1",
			Action:    &abiv1.ActionRequest_Interrupt{Interrupt: &abiv1.InterruptAction{Reason: abiv1.InterruptReason_INTERRUPT_REASON_USER, IfTurnSeq: &turn}},
		}))
		done <- err
	}()
	<-actor.enter // the harness abort is in flight
	// Release the parked abort even when an assertion below fails, or the
	// test server's cleanup waits on the in-flight request forever.
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(actor.relead) }) }
	t.Cleanup(release)
	lock := a.SessionLockForTest("s1")
	if !assert.False(t, lock.TryLock(), "an admission must not be able to start a turn while the checked abort is in flight") {
		lock.Unlock()
	}
	release()
	require.NoError(t, <-done)
	require.True(t, lock.TryLock(), "the lock is released once the abort returns")
	lock.Unlock()
}
