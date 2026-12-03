// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package usagestream

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	abiclient "github.com/lenaxia/llmsafespaces/pkg/abi/abiclient"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/stretchr/testify/require"
)

// laneFakeClient fakes abiclient.Client for the lane: Stream registers
// the applied-events callback, signals connected, and holds until the
// ctx ends or the test kills the stream (the reconnect path). The
// client INSTANCE is the fold+cursor carrier — the lane must reuse it
// across stream retries while the endpoint is stable.
type laneFakeClient struct {
	mu        sync.Mutex
	onEvent   func(evt *abiv1.Event, seq uint64)
	connected chan struct{}
	killed    bool
	connects  int
	// onStream lets a test observe each Stream invocation (the
	// reconnect-count seam).
	onStream func(connect int)
}

func (f *laneFakeClient) Stream(ctx context.Context, _ func(*abiclient.SessionState), opts ...abiclient.StreamOption) error {
	f.mu.Lock()
	f.onEvent = abiclient.AppliedEventsOf(opts)
	f.connects++
	n := f.connects
	if f.connected != nil {
		f.connected <- struct{}{}
	}
	f.mu.Unlock()
	if f.onStream != nil {
		f.onStream(n)
	}
	<-ctx.Done()
	return context.Canceled
}

func (f *laneFakeClient) GetSnapshot(_ context.Context, _ string) (*abiv1.SessionSnapshot, error) {
	return nil, errors.New("lane: snapshots unused")
}

// publish delivers one applied frame to the connected lane, if any.
func (f *laneFakeClient) publish(evt *abiv1.Event) {
	f.mu.Lock()
	cb := f.onEvent
	f.mu.Unlock()
	if cb != nil {
		cb(evt, 1)
	}
}

func (f *laneFakeClient) connectCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.connects
}

// laneTestHarness composes a Lane over controllable seams.
type laneTestHarness struct {
	lane     *Lane
	client   *laneFakeClient
	sets     chan []string
	setErr   chan error
	frames   chan *abiv1.Event
	observed []string
	mu       sync.Mutex
}

func newLaneHarness(t *testing.T, interval time.Duration) *laneTestHarness {
	t.Helper()
	h := &laneTestHarness{
		client: &laneFakeClient{connected: make(chan struct{}, 8)},
		sets:   make(chan []string, 8),
		setErr: make(chan error, 8),
		frames: make(chan *abiv1.Event, 16),
	}
	var curMu sync.Mutex
	var current []string
	newClients := 0
	var cmu sync.Mutex
	h.lane = NewLane(LaneConfig{
		Resolve: func(_ context.Context, _ string) (string, string, error) {
			return "http://pod:4097", "pw", nil
		},
		NewClient: func(_, _ string) Client {
			cmu.Lock()
			defer cmu.Unlock()
			newClients++
			return h.client
		},
		Workspaces: func(_ context.Context) ([]string, error) {
			select {
			case ids := <-h.sets:
				curMu.Lock()
				current = ids
				curMu.Unlock()
				return ids, nil
			case err := <-h.setErr:
				return nil, err
			default:
				curMu.Lock()
				defer curMu.Unlock()
				return current, nil
			}
		},
		OnFrame: func(_ string, evt *abiv1.Event) {
			h.mu.Lock()
			h.observed = append(h.observed, evt.GetType().String())
			h.mu.Unlock()
			select {
			case h.frames <- evt:
			default:
			}
		},
		Interval: interval,
		Retry:    10 * time.Millisecond,
	})
	return h
}

// TestLane_HoldsSubscriptionForClaimSet — the lifecycle: a workspace
// entering the claim set gets a lane (one client, held), a workspace
// leaving it is torn down, and a claim-set QUERY failure holds the
// current lanes (fail-open — a DB blip must never drop live
// subscriptions).
func TestLane_HoldsSubscriptionForClaimSet(t *testing.T) {
	h := newLaneHarness(t, 15*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go h.lane.Run(ctx)

	h.sets <- []string{"ws-a"}
	require.Eventually(t, func() bool { return h.lane.Has("ws-a") }, 2*time.Second, 5*time.Millisecond,
		"the claim-set workspace gets a lane")

	// Two claim workspaces: two lanes, one client each.
	h.sets <- []string{"ws-a", "ws-b"}
	require.Eventually(t, func() bool { return h.lane.Count() == 2 }, 2*time.Second, 5*time.Millisecond,
		"the second claim workspace gets its own lane")

	// Query failure mid-flight: current lanes HELD (fail-open).
	h.setErr <- errors.New("db blip")
	time.Sleep(60 * time.Millisecond)
	require.True(t, h.lane.Has("ws-a"), "a claim-set query failure keeps current lanes")
	require.True(t, h.lane.Has("ws-b"))

	// The claim drains: the lane closes.
	h.sets <- []string{"ws-b"}
	require.Eventually(t, func() bool { return !h.lane.Has("ws-a") }, 2*time.Second, 5*time.Millisecond,
		"a drained workspace loses its lane")
	require.Equal(t, 1, h.lane.Count())

	// Shutdown tears everything down.
	cancel()
	require.Eventually(t, func() bool { return h.lane.Count() == 0 }, 2*time.Second, 5*time.Millisecond,
		"Run's end closes every lane")
}

// TestLane_FramesReachObserver — the delivery: an applied frame on the
// lane's stream reaches OnFrame (the composite the busy-gated consumer
// also feeds) while the workspace holds claims.
func TestLane_FramesReachObserver(t *testing.T) {
	h := newLaneHarness(t, 15*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go h.lane.Run(ctx)

	h.sets <- []string{"ws-boardonly"}
	require.Eventually(t, func() bool { return h.lane.Has("ws-boardonly") }, 2*time.Second, 5*time.Millisecond)
	// The stream connected (one Stream call on the shared fake).
	require.Eventually(t, func() bool { return h.client.connectCount() == 1 }, 2*time.Second, 5*time.Millisecond)

	h.client.publish(&abiv1.Event{Type: abiv1.EventType_EVENT_TYPE_BOARD_TURN_END, SessionId: "ses_w"})
	select {
	case evt := <-h.frames:
		require.Equal(t, abiv1.EventType_EVENT_TYPE_BOARD_TURN_END, evt.GetType(),
			"the turn-end frame reaches the observer chain")
	case <-time.After(2 * time.Second):
		t.Fatal("the frame never reached OnFrame")
	}
}

// TestLane_NothingWithoutClaims — a workspace outside the claim set
// never gets a subscription: the lane adds nothing to an idle
// board-only workspace with no claims (scale-to-zero posture kept).
func TestLane_NothingWithoutClaims(t *testing.T) {
	h := newLaneHarness(t, 15*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go h.lane.Run(ctx)

	h.sets <- []string{""} // one empty id: filtered, never a lane
	time.Sleep(80 * time.Millisecond)
	require.Zero(t, h.lane.Count(), "no claim set ⇒ no lanes, no streams")
	require.Zero(t, h.client.connectCount())
}

// TestLane_ResolveFailureRetriesLoudOnce — an unresolvable pod (a
// suspended-with-claims workspace) retries forever without dropping
// the lane, warning ONCE until a connection succeeds.
func TestLane_ResolveFailureRetriesLoudOnce(t *testing.T) {
	var warns atomicIntLane
	resolveOK := false
	h := newLaneHarness(t, 15*time.Millisecond)
	cfg := LaneConfig{
		Resolve: func(_ context.Context, _ string) (string, string, error) {
			if !resolveOK {
				return "", "", errors.New("no pod ip")
			}
			return "http://pod:4097", "pw", nil
		},
		NewClient: func(_, _ string) Client { return h.client },
		Workspaces: func(_ context.Context) ([]string, error) {
			return []string{"ws-suspended"}, nil
		},
		OnFrame:  func(string, *abiv1.Event) {},
		Logger:   warnCounterLane{&warns},
		Interval: 15 * time.Millisecond,
		Retry:    5 * time.Millisecond,
	}
	lane := NewLane(cfg)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go lane.Run(ctx)

	require.Eventually(t, func() bool { return warns.get() >= 1 }, 2*time.Second, 5*time.Millisecond,
		"the resolve failure warns")
	time.Sleep(80 * time.Millisecond)
	require.Equal(t, 1, warns.get(), "loud-once: the retry loop does not re-warn while failing")
	require.True(t, lane.Has("ws-suspended"), "the lane is held while the claim lives — retrying, never dropped")
}

type warnCounterLane struct{ n *atomicIntLane }

func (w warnCounterLane) Warn(string, ...interface{}) { w.n.add(1) }

type atomicIntLane struct {
	mu sync.Mutex
	n  int
}

func (a *atomicIntLane) add(d int) {
	a.mu.Lock()
	a.n += d
	a.mu.Unlock()
}

func (a *atomicIntLane) get() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.n
}

// TestClearDerivedBusyInvalidatesTheLatch — #2118 AC3's belt: a gate
// holding a derived-true (busy) answer for a session forgets it the
// moment the folded turn-end says the turn is over — the busy leg's
// latch cannot outlive a folded turn. No gate ⇒ inert.
func TestClearDerivedBusyInvalidatesTheLatch(t *testing.T) {
	c, fc, _, _ := newTestConsumer(t)
	requireOpen(t, c, fc)

	// Arm the latch consult-style: the harness reported idle while the
	// authority's derived truth says busy (the silent-tool-run shape —
	// exactly the incident's stale-latch risk).
	fc.setSnapshot("s1", true)
	fc.apply(1, &abiv1.Event{Type: abiv1.EventType_EVENT_TYPE_SESSION_STATUS, SessionId: "s1", Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	busy, ok := c.DerivedBusy("ws1", "s1")
	require.True(t, ok)
	require.True(t, busy, "sanity: the consult armed the latch")

	// The folded turn-end clears it — ok=false (unknown), never a
	// stale-true the wedge verdict would honor.
	c.ClearDerivedBusy("ws1", "s1")
	busy, ok = c.DerivedBusy("ws1", "s1")
	require.False(t, ok)
	require.False(t, busy)

	// A no-gate workspace is inert (nothing latched, no panic).
	c.ClearDerivedBusy("ws-nogate", "ses_other")
	c.Close("ws1")
}

// TestLane_ClientReusedAcrossStreamRetries — the fix's central
// invariant (review r1): the lane must keep the SAME client across
// stream retries while the endpoint is stable — the client holds the
// persisted fold, so a retry that rebuilt it would reconnect
// snapshot-first and widen the #2118 loss window to EVERY reconnect.
// One stream failure, then a live retry: NewClient fires exactly once
// and both Stream calls ride the same instance.
func TestLane_ClientReusedAcrossStreamRetries(t *testing.T) {
	inner := &laneFakeClient{connected: make(chan struct{}, 8)}
	// failOnce: the FIRST Stream call dies on its own (the
	// stream-error reconnect path); every later call delegates to the
	// inner fake (a live connection).
	failOnce := &failOnceClient{inner: inner}

	var mu sync.Mutex
	newClients := 0
	lane := NewLane(LaneConfig{
		Resolve: func(_ context.Context, _ string) (string, string, error) {
			return "http://pod:4097", "pw", nil
		},
		NewClient: func(_, _ string) Client {
			mu.Lock()
			defer mu.Unlock()
			newClients++
			return failOnce
		},
		Workspaces: func(_ context.Context) ([]string, error) {
			return []string{"ws-retry"}, nil
		},
		OnFrame:  func(string, *abiv1.Event) {},
		Interval: 15 * time.Millisecond,
		Retry:    5 * time.Millisecond,
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go lane.Run(ctx)

	// The reconnect path driven: one failed stream, then a live one.
	require.Eventually(t, func() bool { return failOnce.streams() >= 2 && failOnce.failures() == 1 }, 5*time.Second, 5*time.Millisecond,
		"one failed stream then a live retry (the retry loop traversed)")
	mu.Lock()
	clients := newClients
	mu.Unlock()
	require.Equal(t, 1, clients,
		"the client is built ONCE for the claim's lifetime — the retry reuses it (the fold+cursor survive, never snapshot-first)")
	require.True(t, lane.Has("ws-retry"), "the lane survives the stream failure (the claim still holds)")
}

// failOnceClient lets the FIRST Stream call fail on its own (the
// stream-error reconnect path) and delegates the rest to the inner
// fake (a live connection).
type failOnceClient struct {
	inner *laneFakeClient
	mu    sync.Mutex
	done  bool
	n     int
	fails int
}

func (f *failOnceClient) streams() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.n
}

func (f *failOnceClient) failures() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fails
}

func (f *failOnceClient) Stream(ctx context.Context, onUpdate func(*abiclient.SessionState), opts ...abiclient.StreamOption) error {
	f.mu.Lock()
	f.n++
	first := !f.done
	f.done = true
	f.mu.Unlock()
	if first {
		f.mu.Lock()
		f.fails++
		f.mu.Unlock()
		return errors.New("connection reset mid-turn")
	}
	return f.inner.Stream(ctx, onUpdate, opts...)
}

func (f *failOnceClient) GetSnapshot(ctx context.Context, sessionID string) (*abiv1.SessionSnapshot, error) {
	return f.inner.GetSnapshot(ctx, sessionID)
}
