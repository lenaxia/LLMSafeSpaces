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

// #2761: the in-flight stall watchdog. A turn that goes in flight and
// never resolves (the 2026-12-31 pi incident) starved the delivery
// queue — queued messages stayed LEDGERED behind it, and the #2045
// admission canary never fired because a blocked delivery never
// attempts. The watchdog declares the session a wedge suspect on event
// silence or on blocked-delivery starvation and runs the recovery
// ladder (interrupt first, then the supervised-restart escalation).

// wedgeHarness is a fake harness: a turn goes live and then emits
// nothing; admissions are HELD while a turn is live (pi queues the
// prompt in memory); the interrupt ends the turn (idle) and the held
// prompt then lands.
type wedgeHarness struct {
	mu         sync.Mutex
	a          *sessionstate.Authority
	busy       bool
	interrupts int
	sends      int
	failAbort  bool
	abortNoop  bool // the abort "lands" but the turn stays wedged
	admitted   []string
}

func (h *wedgeHarness) Admit(ctx context.Context, sessionID, messageID, text, model string, since time.Time) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.busy {
		return "", sessionstate.ErrAdmissionHeld
	}
	h.admitted = append(h.admitted, messageID)
	return messageID, nil
}

func (h *wedgeHarness) Act(ctx context.Context, sessionID string, req *abiv1.ActionRequest) (*abiv1.ActionResult, error) {
	h.mu.Lock()
	switch req.GetAction().(type) {
	case *abiv1.ActionRequest_Interrupt:
		h.interrupts++
		if h.failAbort {
			h.mu.Unlock()
			return nil, errors.New("abort: child unreachable")
		}
		if h.abortNoop {
			h.mu.Unlock()
			return &abiv1.ActionResult{Result: &abiv1.ActionResult_Interrupt{Interrupt: &abiv1.InterruptResult{}}}, nil
		}
		h.busy = false
		h.mu.Unlock()
		h.a.IngestForTest(idle(sessionID))
		return &abiv1.ActionResult{Result: &abiv1.ActionResult_Interrupt{Interrupt: &abiv1.InterruptResult{}}}, nil
	case *abiv1.ActionRequest_Send:
		h.sends++
	}
	h.mu.Unlock()
	return &abiv1.ActionResult{}, nil
}

func (h *wedgeHarness) startTurn(sid string) {
	h.mu.Lock()
	h.busy = true
	h.mu.Unlock()
	h.a.IngestForTest(busy(sid))
	h.a.IngestForTest(&abiv1.Event{Type: abiv1.EventType_EVENT_TYPE_PART_START, SessionId: sid,
		Part: &abiv1.Part{Id: "p1", Type: abiv1.PartType_PART_TYPE_TEXT, Payload: &abiv1.Part_Text{Text: "working"}}})
}

func (h *wedgeHarness) counts() (interrupts, sends int, admitted []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.interrupts, h.sends, append([]string(nil), h.admitted...)
}

type wedgeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *wedgeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *wedgeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func wedgeRig(t *testing.T) (*sessionstate.Authority, *wedgeHarness, *wedgeClock, func(entry string)) {
	t.Helper()
	oldHeld := sessionstate.HeldRetryBackoff
	oldHeldMax := sessionstate.HeldRetryMaxBackoff
	sessionstate.HeldRetryBackoff = 5 * time.Millisecond
	sessionstate.HeldRetryMaxBackoff = 20 * time.Millisecond
	t.Cleanup(func() {
		sessionstate.HeldRetryBackoff = oldHeld
		sessionstate.HeldRetryMaxBackoff = oldHeldMax
	})
	h := &wedgeHarness{}
	a := actionsAuthority(t, h, allActions(), h)
	h.a = a
	clk := &wedgeClock{t: time.Now()}
	a.SetPresenceClockForTest(clk.now)
	_, handler := a.Handler()
	c := newAuthedServer(t, handler)
	deliver := func(entry string) {
		_, err := c.Deliver(context.Background(), connect.NewRequest(&abiv1.DeliveryRequest{
			SessionId: "s1", EntryId: entry, Attempt: 1,
			Parts: []*abiv1.DeliveryPart{{Part: &abiv1.DeliveryPart_Text{Text: "queued " + entry}}},
		}))
		require.NoError(t, err)
	}
	return a, h, clk, deliver
}

func ledgered(a *sessionstate.Authority) int64 {
	return a.Metrics().LedgerDepths["ledgered"]
}

// The incident shape: the turn goes silent, a message queues behind it.
// Past the bound the watchdog aborts (interrupt first) and the queue
// drains — the held message lands, nothing is re-prompted.
func TestInFlightWatchdog_SilentTurn_AbortsAndTheQueueDrains(t *testing.T) {
	a, h, clk, deliver := wedgeRig(t)
	ctx := context.Background()
	h.startTurn("s1")
	deliver("e-1")
	require.Eventually(t, func() bool { return ledgered(a) == 1 }, 2*time.Second, 5*time.Millisecond)

	// Inside the bound: no verdict.
	clk.advance(9 * time.Minute)
	st := a.CheckInFlightWedges(ctx)
	require.Empty(t, st.Declared)
	interrupts, _, _ := h.counts()
	require.Zero(t, interrupts)
	require.Equal(t, "", a.TurnStalls()["s1"].Suspect)
	require.False(t, a.TurnStalls()["s1"].TurnStartedAt.IsZero(), "turnStartedAt is reported for the in-flight turn")

	clk.advance(2 * time.Minute)
	st = a.CheckInFlightWedges(ctx)
	require.Len(t, st.Declared, 1)
	require.Equal(t, sessionstate.WedgeSignalEventSilence, st.Declared[0].Signal)
	require.Equal(t, 1, st.Aborted)
	require.Empty(t, st.Escalate)

	require.Eventually(t, func() bool { return ledgered(a) == 0 }, 2*time.Second, 5*time.Millisecond, "the held message must land once the wedged turn is aborted")
	interrupts, sends, admitted := h.counts()
	require.Equal(t, 1, interrupts)
	require.Zero(t, sends, "the watchdog never prompts")
	require.Equal(t, []string{"msg_e-1"}, admitted)
	require.NotContains(t, a.TurnStalls(), "s1", "the session is no longer in flight")

	m := a.Metrics()
	require.EqualValues(t, 1, m.WedgeSuspects[sessionstate.WedgeSignalEventSilence])
	require.EqualValues(t, 1, m.WedgeAborts)
	require.NotEmpty(t, a.DrainTurnDurations(), "the turn's in-flight duration is recorded at its end")
	require.True(t, a.UserStopHold("s1", "test"), "auto-resume must not re-prompt the turn the watchdog stopped")
}

// A child that keeps emitting status heartbeats is never silent — the
// starvation signal catches it: a delivery blocked past the bound while
// the turn makes no progress.
func TestInFlightWatchdog_HeartbeatsOnly_StarvationFires(t *testing.T) {
	a, h, clk, deliver := wedgeRig(t)
	ctx := context.Background()
	h.startTurn("s1")
	deliver("e-1")
	require.Eventually(t, func() bool { return ledgered(a) == 1 }, 2*time.Second, 5*time.Millisecond)

	for i := 0; i < 11; i++ {
		clk.advance(time.Minute)
		h.a.IngestForTest(busy("s1")) // heartbeat: status only
		st := a.CheckInFlightWedges(ctx)
		if i < 9 {
			require.Empty(t, st.Declared, "minute %d", i+1)
		}
	}
	require.Eventually(t, func() bool { return ledgered(a) == 0 }, 2*time.Second, 5*time.Millisecond)
	m := a.Metrics()
	require.EqualValues(t, 1, m.WedgeSuspects[sessionstate.WedgeSignalBlockedStarvation])
	require.Zero(t, m.WedgeSuspects[sessionstate.WedgeSignalEventSilence], "heartbeats keep the silence signal quiet")
	interrupts, _, _ := h.counts()
	require.Equal(t, 1, interrupts)
}

// A turn making real progress (parts streaming) with a message queued
// behind it is a healthy long turn, not a wedge.
func TestInFlightWatchdog_ProgressingTurn_NeverDeclared(t *testing.T) {
	a, h, clk, deliver := wedgeRig(t)
	ctx := context.Background()
	h.startTurn("s1")
	deliver("e-1")
	require.Eventually(t, func() bool { return ledgered(a) == 1 }, 2*time.Second, 5*time.Millisecond)
	for i := 0; i < 30; i++ {
		clk.advance(time.Minute)
		h.a.IngestForTest(&abiv1.Event{Type: abiv1.EventType_EVENT_TYPE_PART_DELTA, SessionId: "s1", PartId: "p1", Delta: "."})
		require.Empty(t, a.CheckInFlightWedges(ctx).Declared)
	}
	interrupts, _, _ := h.counts()
	require.Zero(t, interrupts)
}

// A turn parked on an ask waits on the USER — never a wedge.
func TestInFlightWatchdog_PendingAsk_NeverDeclared(t *testing.T) {
	a, h, clk, _ := wedgeRig(t)
	h.startTurn("s1")
	a.IngestForTest(&abiv1.Event{Type: abiv1.EventType_EVENT_TYPE_INPUT_REQUEST, SessionId: "s1",
		Input: &abiv1.InputRequest{Id: "q1", Kind: abiv1.InputKind_INPUT_KIND_QUESTION}})
	clk.advance(time.Hour)
	require.Empty(t, a.CheckInFlightWedges(context.Background()).Declared)
}

// A tool that declared a deadline still ahead is governed by its own
// contract; an undeclared tool stretches the bound (a quiet build).
func TestInFlightWatchdog_ToolInFlight_StretchesTheBound(t *testing.T) {
	a, h, clk, _ := wedgeRig(t)
	ctx := context.Background()
	h.startTurn("s1")
	a.IngestForTest(&abiv1.Event{Type: abiv1.EventType_EVENT_TYPE_PART_START, SessionId: "s1",
		Part: &abiv1.Part{Id: "t1", Type: abiv1.PartType_PART_TYPE_TOOL, Payload: &abiv1.Part_Tool{Tool: &abiv1.ToolPart{
			Name: "bash", State: &abiv1.ToolState{Status: abiv1.ToolStatus_TOOL_STATUS_RUNNING},
		}}}})
	clk.advance(20 * time.Minute)
	require.Empty(t, a.CheckInFlightWedges(ctx).Declared)
	clk.advance(11 * time.Minute)
	st := a.CheckInFlightWedges(ctx)
	require.Len(t, st.Declared, 1)
	require.Equal(t, sessionstate.WedgeSignalEventSilence, st.Declared[0].Signal)
}

// The ladder: an abort that lands but does not clear the wedge
// escalates after the grace; every abort failing escalates after the
// attempt bound. Re-escalation is spaced.
func TestInFlightWatchdog_AbortDoesNotClear_EscalatesToRestart(t *testing.T) {
	a, h, clk, _ := wedgeRig(t)
	ctx := context.Background()
	h.abortNoop = true
	h.startTurn("s1")
	clk.advance(11 * time.Minute)
	st := a.CheckInFlightWedges(ctx)
	require.Equal(t, 1, st.Aborted)
	require.Empty(t, st.Escalate)

	clk.advance(time.Minute)
	require.Empty(t, a.CheckInFlightWedges(ctx).Escalate, "inside the abort grace")
	clk.advance(sessionstate.InFlightAbortGrace)
	require.Equal(t, []string{"s1"}, a.CheckInFlightWedges(ctx).Escalate)
	clk.advance(time.Minute)
	require.Empty(t, a.CheckInFlightWedges(ctx).Escalate, "one escalation per spacing window")
	interrupts, _, _ := h.counts()
	require.Equal(t, 1, interrupts, "a landed abort is not repeated")
	require.EqualValues(t, 1, a.Metrics().WedgeEscalations)
}

func TestInFlightWatchdog_AbortFails_RetriesThenEscalates(t *testing.T) {
	a, h, clk, _ := wedgeRig(t)
	ctx := context.Background()
	h.failAbort = true
	h.startTurn("s1")
	clk.advance(11 * time.Minute)
	for i := 0; i < 3; i++ {
		st := a.CheckInFlightWedges(ctx)
		require.Equal(t, 1, st.AbortFailures, "pass %d", i)
		require.Empty(t, st.Escalate)
		clk.advance(30 * time.Second)
	}
	require.False(t, a.UserStopHold("s1", "test"), "no abort landed: no hold yet")
	require.Equal(t, []string{"s1"}, a.CheckInFlightWedges(ctx).Escalate)
	require.EqualValues(t, 3, a.Metrics().WedgeAbortFailures)
	require.True(t, a.UserStopHold("s1", "test"), "the restart cuts the wedged turn: auto-resume must not re-prompt it")
}

// tsk-spatial-coach-picnics: a user-stopped turn is never resumed —
// the watchdog issues no prompt and the user's stop hold stays.
func TestInFlightWatchdog_UserStoppedTurn_NeverResumed(t *testing.T) {
	a, h, clk, _ := wedgeRig(t)
	ctx := context.Background()
	h.abortNoop = true // the user's abort did not land — the turn is still wedged
	h.startTurn("s1")
	_, handler := a.Handler()
	c := newAuthedServer(t, handler)
	_, err := c.Act(ctx, connect.NewRequest(&abiv1.ActionRequest{
		SessionId: "s1",
		Action:    &abiv1.ActionRequest_Interrupt{Interrupt: &abiv1.InterruptAction{Reason: abiv1.InterruptReason_INTERRUPT_REASON_USER}},
	}))
	require.NoError(t, err)
	require.True(t, a.UserStopHold("s1", "test"))

	clk.advance(11 * time.Minute)
	a.CheckInFlightWedges(ctx)
	clk.advance(sessionstate.InFlightAbortGrace + time.Minute)
	a.CheckInFlightWedges(ctx)
	_, sends, _ := h.counts()
	require.Zero(t, sends, "a stopped turn is never resumed by the watchdog")
	require.True(t, a.UserStopHold("s1", "test"), "the stop hold survives the ladder")
}

func TestInFlightWatchdog_EnvBounds(t *testing.T) {
	t.Setenv("LLMSAFESPACES_INFLIGHT_STALL_BOUND", "60")
	a, h, clk, _ := wedgeRig(t)
	h.startTurn("s1")
	clk.advance(61 * time.Second)
	require.Len(t, a.CheckInFlightWedges(context.Background()).Declared, 1)
}
