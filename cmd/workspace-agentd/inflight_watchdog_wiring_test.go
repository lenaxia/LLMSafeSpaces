// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// #2761 wiring pins: the watchdog pass exports its metrics and hands a
// wedge the abort did not clear to the supervised-restart seam; the
// seam shares the #2045 canary's storm guard.

// noopAbortActor "lands" every interrupt without ending the turn (the
// wedge survives the abort).
type noopAbortActor struct {
	mu         sync.Mutex
	interrupts int
}

func (n *noopAbortActor) Act(ctx context.Context, sessionID string, req *abiv1.ActionRequest) (*abiv1.ActionResult, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if req.GetInterrupt() != nil {
		n.interrupts++
	}
	return &abiv1.ActionResult{}, nil
}

type recordingRestarter struct {
	mu    sync.Mutex
	calls [][]string
}

func (r *recordingRestarter) requestStallRestart(sessions []string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, append([]string(nil), sessions...))
	return true
}

func TestInFlightWatchdogPass_SilentTurn_AbortThenEscalatesToRestart(t *testing.T) {
	actor := &noopAbortActor{}
	a, err := sessionstate.New(sessionstate.Config{
		PlatformDir: t.TempDir(),
		Parser:      noopParser{},
		Passwords:   []string{"pw"},
		Actor:       actor,
		FastCursor:  true,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = a.Close() })
	now := time.Now()
	var mu sync.Mutex
	a.SetPresenceClockForTest(func() time.Time { mu.Lock(); defer mu.Unlock(); return now })
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }

	a.IngestForTest(&abiv1.Event{Type: abiv1.EventType_EVENT_TYPE_SESSION_STATUS, SessionId: "s1", Status: abiv1.SessionStatus_SESSION_STATUS_BUSY})
	silenceBefore := testutil.ToFloat64(inFlightWatchdogMetrics.suspects.WithLabelValues(sessionstate.WedgeSignalEventSilence))
	landedBefore := testutil.ToFloat64(inFlightWatchdogMetrics.aborts.WithLabelValues("landed"))
	escBefore := testutil.ToFloat64(inFlightWatchdogMetrics.escalations)
	r := &recordingRestarter{}

	advance(11 * time.Minute)
	st := runInFlightWatchdogPass(context.Background(), "ws-wd", a, r)
	require.Len(t, st.Declared, 1)
	require.Equal(t, 1, actor.interrupts, "interrupt first")
	require.Empty(t, r.calls, "no restart before the abort had its grace")
	require.Equal(t, silenceBefore+1, testutil.ToFloat64(inFlightWatchdogMetrics.suspects.WithLabelValues(sessionstate.WedgeSignalEventSilence)))
	require.Equal(t, landedBefore+1, testutil.ToFloat64(inFlightWatchdogMetrics.aborts.WithLabelValues("landed")))
	require.GreaterOrEqual(t, testutil.ToFloat64(inFlightWatchdogMetrics.eventSilence.WithLabelValues("ws-wd")), (11 * time.Minute).Seconds())

	stalls := turnStallsFor(a)()
	require.Contains(t, stalls, "s1")
	require.Equal(t, sessionstate.WedgeSignalEventSilence, stalls["s1"].Suspect)
	require.NotEmpty(t, stalls["s1"].TurnStartedAt)

	advance(sessionstate.InFlightAbortGrace)
	runInFlightWatchdogPass(context.Background(), "ws-wd", a, r)
	require.Equal(t, [][]string{{"s1"}}, r.calls)
	require.Equal(t, escBefore+1, testutil.ToFloat64(inFlightWatchdogMetrics.escalations))

	// The turn finally settles: its in-flight duration lands in the
	// histogram and the silence gauge drops.
	a.IngestForTest(&abiv1.Event{Type: abiv1.EventType_EVENT_TYPE_SESSION_STATUS, SessionId: "s1", Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	runInFlightWatchdogPass(context.Background(), "ws-wd", a, r)
	require.Zero(t, testutil.ToFloat64(inFlightWatchdogMetrics.eventSilence.WithLabelValues("ws-wd")))
	require.Nil(t, turnStallsFor(a)())
}

func TestRequestStallRestart_SharesTheWedgeStormGuard(t *testing.T) {
	var mu sync.Mutex
	var fired [][]string
	done := make(chan struct{}, 4)
	w := newAdmissionWatch(func(s []string) {
		mu.Lock()
		fired = append(fired, s)
		mu.Unlock()
		done <- struct{}{}
	})
	now := time.Now()
	w.now = func() time.Time { return now }

	require.True(t, w.requestStallRestart([]string{"s1"}))
	<-done
	now = now.Add(5 * time.Minute)
	require.False(t, w.requestStallRestart([]string{"s1"}), "inside the storm guard")
	now = now.Add(admissionStormGuard)
	require.True(t, w.requestStallRestart([]string{"s2"}))
	<-done
	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, [][]string{{"s1"}, {"s2"}}, fired)
	require.False(t, newAdmissionWatch(nil).requestStallRestart([]string{"s1"}), "no trigger wired: observability only")
}
