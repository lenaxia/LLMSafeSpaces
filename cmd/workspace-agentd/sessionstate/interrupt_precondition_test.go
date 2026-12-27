package sessionstate_test

import (
	"context"
	"testing"

	"connectrpc.com/connect"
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
