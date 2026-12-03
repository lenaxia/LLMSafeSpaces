// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package usagestream

import (
	"context"
	"expvar"
	"fmt"
	"sync"
	"time"

	abiclient "github.com/lenaxia/llmsafespaces/pkg/abi/abiclient"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// lane.go — #2118: the claim-scoped, UNGATED board turn-end lane.
// The busy-gated Consumer above is the API's only turn-end subscriber,
// and its gate is armed exclusively by user-activity triggers (SSE
// attach, proxy writes, outbox deliveries, the 60s re-arm pass) — a
// board-only workspace holds none of those, the gate drops after
// DefaultIdleDrop, and the fold+cursor die with it (consumer.go's own
// "in-memory: it dies with the gate"): a turn-end published into that
// dark window is lost unrecoverably (the emission-site rule forbids
// re-publication, and a cursorless reconnect is served the snapshot,
// never the retained ring frames). That is the #2100 family's
// remaining delivery hole — event-path acceleration silently no-ops in
// board-only topologies.
//
// The Lane closes it by LIFETIME, not by activity: its subscription
// set is the claim registry's own live answer (LaneConfig.Workspaces —
// production: the due-mark's own match predicate, stage='in_progress'
// + claim_token + not paused/pending), reconciled on a short cadence.
// By construction, at the moment a claim-holder's turn settles its
// claim exists, so its workspace's lane is connected and the turn-end
// lands the SAME fold the busy-gated gate feeds (the observer chain,
// one watermark, one due-mark write). It is authoritative claim state,
// never a gate-open heuristic. Client reuse across stream retries
// keeps the fold+cursor alive for the claim's lifetime — the exact
// "cursor dies with the gate" mechanism, closed structurally.
//
// Billing / the state bridge / the busy consults stay on the
// busy-gated Consumer ALONE: the Lane routes frames only to OnFrame
// (the observer contract — non-blocking, never panics the fold), so a
// workspace with both lanes connected delivers each frame to the
// observers twice, which is safe by the observers' own shapes (the
// liveness hub stamps movement twice — same movement; the turn-end
// consumer's epoch watermark collapses the duplicate) and never bills
// or bridges twice.
//
// Degradation posture (R5 verbatim — the accelerator is never a
// dependency): resolve/stream failures retry on the backoff with a
// loud-once warn; a Workspaces query failure keeps the current lanes
// and retries next tick (a transient DB blip must never tear down
// live subscriptions); loss windows shrink to claim-mint → first
// reconcile (≤ Interval) and reconnects the ring cannot serve — both
// the sweep backstop's domain.

// Lane reconciles one ungated subscription per workspace in the claim
// registry's live set.
type Lane struct {
	cfg LaneConfig
	mu  sync.Mutex
	// lanes holds the open subscriptions, keyed by workspace. The map
	// entry is the lane goroutine's to remove on self-exit (ctx end);
	// reconcile's delete wins the race by making the identity check
	// fail — the Consumer's Close/self-drop posture.
	lanes  map[string]*laneGate
	closed bool
}

// LaneConfig wires the lane. Resolve, NewClient, and Workspaces are
// required; the rest may be nil/zero (defaults apply).
type LaneConfig struct {
	Resolve   Resolve
	NewClient NewClient
	// Workspaces yields the workspace IDs whose lanes must be held —
	// the claim registry's live set (production: pkg/board's claimed
	// in_progress rows via the app wiring). Fail-open on error: the
	// lane set is only ever ADDED to by a successful answer and torn
	// down by a successful one; an error keeps the current lanes.
	Workspaces func(ctx context.Context) ([]string, error)
	// OnFrame is the per-frame observer — the SAME composite the
	// busy-gated consumer feeds (hub stamp + turn-end fold). Called
	// synchronously on the lane goroutine: non-blocking, never panics.
	OnFrame FrameObserver
	Logger  Logger

	// Interval is the reconcile cadence (default 10s — a lane opens
	// within one interval of the claim mint, far inside any charter
	// turn's settle; the sweep backstop owns everything before that).
	Interval time.Duration
	// Retry is the reconnect backoff after resolve/stream failure
	// (default: the Consumer's DefaultRetry).
	Retry time.Duration
}

type laneGate struct {
	cancel context.CancelFunc
	done   chan struct{}
	// client is the connection holder with the persisted fold (design
	// 0069): rebuilt only when the resolved endpoint changes; across
	// stream retries the SAME client is reused so every reconnect is a
	// ring resume instead of a snapshot-first connect — the #2118
	// invariant: the cursor lives for the CLAIM's lifetime. Touched by
	// the lane goroutine alone (no cross-goroutine readers), unlike
	// the busy-gated gate whose consults race it.
	client Client
	// baseURL/password pin the endpoint the current client was built
	// for (pod replaced, credential rotation ⇒ fresh client, never a
	// foreign cursor).
	baseURL, password string
	// resolveWarned latches the loud-once resolve-failure warn until a
	// successful connect resets it (a suspended-with-claims workspace
	// retries forever; it must not log forever).
	resolveWarned bool
}

// Lane defaults.
const (
	DefaultLaneInterval = 10 * time.Second // claim-set reconcile cadence
)

var (
	lanesOpen      expvar.Int
	lanesOpened    expvar.Int
	lanesClosed    expvar.Int
	laneSetErrs    expvar.Int
	laneResolvErrs expvar.Int
)

func init() {
	expvar.Publish("board_turn_end_lanes", &lanesOpen)
	expvar.Publish("board_turn_end_lanes_opened_total", &lanesOpened)
	expvar.Publish("board_turn_end_lanes_closed_total", &lanesClosed)
	expvar.Publish("board_turn_end_lane_set_errors_total", &laneSetErrs)
	expvar.Publish("board_turn_end_lane_resolve_errors_total", &laneResolvErrs)
}

// NewLane constructs the lane (no goroutines until Run).
func NewLane(cfg LaneConfig) *Lane {
	if cfg.Interval <= 0 {
		cfg.Interval = DefaultLaneInterval
	}
	if cfg.Retry <= 0 {
		cfg.Retry = DefaultRetry
	}
	return &Lane{cfg: cfg, lanes: map[string]*laneGate{}}
}

// Count reports the number of open lanes (the observability seam; the
// expvar board_turn_end_lanes mirrors it).
func (l *Lane) Count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.lanes)
}

// Has reports whether the workspace's lane is currently held (test and
// reconcile idempotence seam).
func (l *Lane) Has(workspaceID string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, ok := l.lanes[workspaceID]
	return ok
}

// Run drives the lane until the context ends: reconcile on every tick
// (open the claim set's missing lanes, close the drained ones). One
// Run per process; reconcile serializes (one query, one diff — no
// overlap by construction).
func (l *Lane) Run(ctx context.Context) {
	tick := time.NewTicker(l.cfg.Interval)
	defer tick.Stop()
	l.reconcile(ctx) // open immediately: the first claims must not wait a tick
	for {
		select {
		case <-ctx.Done():
			l.closeAll()
			return
		case <-tick.C:
			l.reconcile(ctx)
		}
	}
}

// reconcile diff-holds the claim set: every wanted workspace gets a
// lane; every held-but-no-longer-wanted one is torn down (the claim
// resolved/lapsed — the events it still publishes belong to nobody).
// A Workspaces error fails OPEN (current lanes kept, retried next
// tick, counted).
func (l *Lane) reconcile(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	want, err := l.cfg.Workspaces(ctx)
	if err != nil {
		laneSetErrs.Add(1)
		if l.cfg.Logger != nil {
			l.cfg.Logger.Warn("usagestream lane: claim-set query failed — holding current lanes (retried next tick)",
				"error", err)
		}
		return
	}
	wantSet := make(map[string]struct{}, len(want))
	for _, id := range want {
		if id != "" {
			wantSet[id] = struct{}{}
		}
	}
	// Close first (drains frees nothing here, but the close-wait below
	// must not observe a half-open successor for the same workspace).
	l.mu.Lock()
	var closing []*laneGate
	for id, g := range l.lanes {
		if _, ok := wantSet[id]; !ok {
			delete(l.lanes, id)
			closing = append(closing, g)
		}
	}
	l.mu.Unlock()
	for _, g := range closing {
		g.cancel()
		<-g.done
		lanesOpen.Add(-1)
		lanesClosed.Add(1)
	}
	for id := range wantSet {
		l.mu.Lock()
		_, held := l.lanes[id]
		l.mu.Unlock()
		if held {
			continue
		}
		laneCtx, cancel := context.WithCancel(ctx)
		g := &laneGate{cancel: cancel, done: make(chan struct{})}
		l.mu.Lock()
		// Re-check under the lock: a concurrent reconcile cannot exist
		// (Run serializes), but CloseAll may have flipped closed.
		if l.closed {
			l.mu.Unlock()
			cancel()
			return
		}
		l.lanes[id] = g
		l.mu.Unlock()
		lanesOpen.Add(1)
		lanesOpened.Add(1)
		go l.runLane(laneCtx, id, g)
	}
}

// closeAll tears down every lane (shutdown).
func (l *Lane) closeAll() {
	l.mu.Lock()
	l.closed = true
	gates := make([]*laneGate, 0, len(l.lanes))
	for _, g := range l.lanes {
		gates = append(gates, g)
	}
	l.lanes = map[string]*laneGate{}
	l.mu.Unlock()
	for _, g := range gates {
		g.cancel()
		<-g.done
		lanesOpen.Add(-1)
		lanesClosed.Add(1)
	}
}

// runLane holds ONE workspace's subscription for the claim's
// lifetime: resolve → (re)use the client → stream → retry. The
// busy-gated consumer's run loop minus its idle watchdog (the lane's
// clock is the claim registry, not activity), its bridge/billing legs
// (frames route to OnFrame only), and its consults.
func (l *Lane) runLane(ctx context.Context, workspaceID string, g *laneGate) {
	defer func() {
		// Self-drop (ctx canceled with the lane still mapped): the map
		// entry is ours to remove (CloseAll's delete wins the race by
		// making the identity check fail — exactly one close).
		l.mu.Lock()
		self := l.lanes[workspaceID] == g
		if self {
			delete(l.lanes, workspaceID)
		}
		l.mu.Unlock()
		if self {
			lanesOpen.Add(-1)
			lanesClosed.Add(1)
		}
		g.cancel()
		close(g.done)
	}()
	for {
		if ctx.Err() != nil {
			return
		}
		baseURL, password, err := l.resolve(ctx, workspaceID)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			laneResolvErrs.Add(1)
			if !g.resolveWarned {
				g.resolveWarned = true
				if l.cfg.Logger != nil {
					l.cfg.Logger.Warn("usagestream lane: pod resolve failed — retrying until the claim drains (sweep backstop owns the rows)",
						"workspaceID", workspaceID, "error", err)
				}
			}
			if !l.sleep(ctx, l.cfg.Retry) {
				return
			}
			continue
		}
		// Client reuse (design 0069, the gate's own posture): keep the
		// SAME client across stream retries while the endpoint is
		// stable — its persisted fold makes every retry a ring resume,
		// never a snapshot-first connect.
		if g.client == nil || g.baseURL != baseURL || g.password != password {
			g.client = l.cfg.NewClient(baseURL, password)
			g.baseURL, g.password = baseURL, password
		}
		cl := g.client
		err = cl.Stream(ctx, func(*abiclient.SessionState) {}, abiclient.WithAppliedEvents(func(evt *abiv1.Event, _ uint64) {
			if l.cfg.OnFrame != nil {
				l.cfg.OnFrame(workspaceID, evt)
			}
		}))
		if ctx.Err() != nil {
			return
		}
		g.resolveWarned = false // a live connection existed; the next resolve failure re-arms the warn
		if l.cfg.Logger != nil {
			l.cfg.Logger.Warn("usagestream lane: pod stream ended — reconnecting (claim still held)",
				"workspaceID", workspaceID, "error", err)
		}
		if !l.sleep(ctx, l.cfg.Retry) {
			return
		}
	}
}

// resolve wraps the resolve seam with panic containment (the
// Consumer's own posture: a panicking seam degrades to a retry, never
// kills the process).
func (l *Lane) resolve(ctx context.Context, workspaceID string) (baseURL, password string, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("usagestream lane: resolve panicked: %v", r)
		}
	}()
	return l.cfg.Resolve(ctx, workspaceID)
}

func (l *Lane) sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
