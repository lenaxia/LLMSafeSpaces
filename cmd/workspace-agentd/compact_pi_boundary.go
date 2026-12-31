// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// compact_pi_boundary.go — the pi arm's busy-branch half (compact.go's
// compactSessionPi): the deferred compaction that answers "scheduled"
// at call time and fires the compact RPC at the session's observed
// idle transition. The opencode leg needs none of this — its
// summarize route queues server-side and completes exactly when the
// current turn ends, so the shared busy branch fires it DETACHED and
// the promise keeps itself. pi's compact verb has no server-side
// queue: the RPC is synchronous and ABORTS a running turn first (pi's
// own AgentSession.compact — "Manual compaction never retries or
// continues the interrupted agent turn"), so a detached immediate
// fire would kill the very turn the "scheduled" answer claimed to
// wait for. The boundary wait therefore lives HERE, in agentd:
//
//   - the busy branch answers "scheduled" (matching the opencode
//     response shape) and arms ONE watcher per session;
//   - the watcher polls the status bridge — the same
//     GetSessionStatuses channel the call-time busy verdict read (the
//     design-0055 busy authority as the sidecar's seam wiring injects
//     it; the lane-6 table classifies every value) — until the target
//     stops saying busy;
//   - on an observed idle the watcher checks busy AGAIN before the
//     fire — against the FRESH authority, not the polled snapshot:
//     one control-socket harness_status round trip reading the
//     supervisor's LIVE aggregator fold (the r1 review finding
//     pi-boundary-stale-snapshot-fire: the snapshot channel is the
//     readiness loop's ~5s-stale cache, so a turn that started between
//     the snapshot's idle flip and the fire is INVISIBLE to a
//     snapshot-sourced confirm — the stale read would green-light an
//     abort of the very turn that just started). A busy fresh probe
//     re-arms the wait; a FAILED fresh probe holds the fire
//     (fail-closed: the never-at-a-running-turn guarantee outranks the
//     queue's progress — no fresh evidence, no fire);
//   - only then does it fire the compact RPC (SessionSummarize, the
//     ONE mechanism) and log the outcome — the caller already holds
//     its "scheduled" response.
//
// compactSessionPi binds the seam client's snapshot read as the
// watcher's poll channel; the fire gate's fresh probe is the package
// default below (piFreshSessionStatuses) — the unit pins script BOTH
// channels directly (piBoundaryWatcher.fresh), the e2e pins swap the
// package var the way they swap the busy truth.
//
// This is NOT the 2026-12-07 claret-persimmon regression (a busy
// session answered "scheduled" while the detached fire drowned a
// typed ErrSeamUnsupported in a WARN — a promise no arm could keep).
// That guard still stands at compactSession's entry: an arm with no
// compaction verb refuses at call time, busy or not. Here the verb
// exists (pinned pi serves the compact command), the wait is real,
// and the fire lands only on a freshly re-confirmed idle target.
//
// Edge cases the waiter owns:
//
//   - deletion: the target's entry vanishing from the status map —
//     the map is snapshot-atomic (the sidecar store replaces whole
//     snapshots; an entry present at schedule time cannot silently
//     disappear from a read) — means the busy authority FORGOT the
//     session (deleted; Forget) or the snapshot went empty (a
//     supervisor restart with nothing re-attached). Either way the
//     busy session the queue was armed against is void: the watcher
//     logs and exits, never firing at a session it cannot see.
//   - dedup: one queued compaction per session (schedulePiBoundaryCompact's
//     registry). A second compact while one is queued answers the
//     same "scheduled" and arms nothing — the queue drains to
//     exactly one fire. The slot frees when the watcher exits (fired,
//     deleted, or timed out), so a later compact can queue fresh.
//   - timeout: a session that never goes idle would pin the watcher
//     forever; the wait is bounded (piBoundaryCompactTimeout) and the
//     timeout outcome is logged. The caller's verdict ("scheduled")
//     is already delivered — a timed-out queue is an operational
//     WARN, never a caller-visible error.
//   - read misses: a failed status read is a transient miss (the pi
//     seam's read cannot fail today; the interface allows it) — the
//     watch keeps polling, bounded by the same timeout.

import (
	"context"
	"sync"
	"time"

	"go.uber.org/zap"
)

// piBoundaryCompactTimeout bounds one queued boundary compaction's
// wait (the task's leak guard: a session that never goes idle drops
// its queue at the deadline instead of pinning a goroutine forever).
const piBoundaryCompactTimeout = 10 * time.Minute

// piBoundaryCompactPoll is the idle-watch cadence. The status channel
// is the sidecar's snapshot of the supervisor's aggregator (refreshed
// on the readiness loop's ~5s poll), so one read per second observes
// the idle transition within a few seconds of the harness's settle —
// polling faster than the snapshot refresh buys nothing.
const piBoundaryCompactPoll = time.Second

// piFreshProbeTimeout bounds ONE fresh busy probe (the control-socket
// round trip). Without it a wedged socket would stall the waiter's
// loop up to the WATCH deadline; bounded, a missed probe is just one
// held fire (fail-closed) retried on the next tick.
const piFreshProbeTimeout = 5 * time.Second

// piFreshSessionStatuses is the fire gate's fresh busy probe: one
// control-socket harness_status round trip — the supervisor's LIVE
// aggregator fold (the design-0055 busy authority, the same source the
// sidecar's readiness loop caches into the snapshot channel) —
// projected to the session→status map. Package var (not a plain func)
// so the e2e pins can swap it the way they swap the busy truth; the
// production default never changes after boot.
var piFreshSessionStatuses = piControlSocketSessionStatuses

// piControlSocketSessionStatuses is the production fresh probe: one
// RTT to the supervise-pi control socket, one live HarnessStatus()
// read per connection (no caching, no per-session get_state fan-out).
func piControlSocketSessionStatuses(ctx context.Context) (map[string]string, error) {
	snap, err := fetchHarnessStatus(ctx, ControlSocketAddr())
	if err != nil {
		return nil, err
	}
	m := make(map[string]string, len(snap.Sessions))
	for _, s := range snap.Sessions {
		if s.ID != "" {
			m[s.ID] = s.Status
		}
	}
	return m, nil
}

// piBoundaryCompacts is the dedup registry: the set of sessions with
// a queued boundary compaction. Keyed by the resolved harness id (the
// same key the status map speaks); package-level because the queue
// outlives the tool invocation that armed it (the seam client is
// per-invocation; the wait is not).
var piBoundaryCompacts struct {
	mu      sync.Mutex
	pending map[string]struct{}
}

// piBoundaryCompactQueued reports whether a boundary compaction is
// currently queued for the session (read under the registry lock).
func piBoundaryCompactQueued(target string) bool {
	piBoundaryCompacts.mu.Lock()
	defer piBoundaryCompacts.mu.Unlock()
	_, queued := piBoundaryCompacts.pending[target]
	return queued
}

// piBoundaryCompactRelease frees the session's registry slot (the
// watcher's exit path: fired, deleted, or timed out — every queue is
// finite, so a later compact can schedule fresh).
func piBoundaryCompactRelease(target string) {
	piBoundaryCompacts.mu.Lock()
	delete(piBoundaryCompacts.pending, target)
	piBoundaryCompacts.mu.Unlock()
}

// piBoundaryWatcher is the waiter's scriptable surface: the poll
// channel (one snapshot status read), the fresh probe (the fire gate's
// live busy check), and the compact fire. Production binds the poll
// and fire to the seam client the tool call held
// (schedulePiBoundaryCompact's caller) and leaves fresh nil — the
// package default (piFreshSessionStatuses) resolves at call time; the
// unit pins script all three directly. poll/timeout override the
// cadence and the wait bound (zero → the package defaults) — the test
// knob, never a production input.
type piBoundaryWatcher struct {
	status  func(ctx context.Context) (map[string]string, error)
	fresh   func(ctx context.Context) (map[string]string, error)
	fire    func(ctx context.Context) error
	poll    time.Duration
	timeout time.Duration
}

// schedulePiBoundaryCompact arms the deferred fire for one session:
// dedup, one goroutine, the registry slot released on its exit.
// Returns false when a compaction is already queued — the caller
// answers the same "scheduled" either way; only the fire is deduped.
// ctx is the tool call's context (values ride along; the cancel does
// not — the wait must outlive the busy turn's own tool call, the
// opencode leg's WithoutCancel discipline).
func schedulePiBoundaryCompact(ctx context.Context, target string, w piBoundaryWatcher) bool {
	piBoundaryCompacts.mu.Lock()
	if piBoundaryCompacts.pending == nil {
		piBoundaryCompacts.pending = make(map[string]struct{})
	}
	if _, queued := piBoundaryCompacts.pending[target]; queued {
		piBoundaryCompacts.mu.Unlock()
		return false
	}
	piBoundaryCompacts.pending[target] = struct{}{}
	piBoundaryCompacts.mu.Unlock()
	go func() {
		defer piBoundaryCompactRelease(target)
		w.wait(ctx, target)
	}()
	return true
}

// wait is the waiter loop: poll the status bridge until the target
// stops saying busy, re-confirm idle immediately before the fire, and
// fire exactly once — logging the outcome (the caller already holds
// its "scheduled" response; these logs are the queue's audit trail).
// Exits without firing on deletion (the target left the status map),
// on timeout, or when the confirm re-read says busy again (back to
// polling — the timeout still bounds the watch).
func (w piBoundaryWatcher) wait(ctx context.Context, target string) {
	poll, timeout := w.poll, w.timeout
	if poll <= 0 {
		poll = piBoundaryCompactPoll
	}
	if timeout <= 0 {
		timeout = piBoundaryCompactTimeout
	}
	// WithoutCancel: the arming tool call's ctx dies with the busy
	// turn's response; the wait must not (the opencode leg's detached
	// fire carries the same discipline). Values survive; the timeout
	// below is the wait's own bound.
	watchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout) //nolint:contextcheck // deliberate fresh watch context
	defer cancel()

	logger := log
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for {
		if w.pollOnce(watchCtx, target, logger) {
			return
		}
		select {
		case <-watchCtx.Done():
			logger.Warn("compact: pi boundary compaction timed out waiting for the session to go idle",
				zap.String("sessionID", target), zap.Duration("waited", timeout))
			return
		case <-ticker.C:
		}
	}
}

// pollOnce is one pass: read the snapshot channel, classify, and on an
// observed idle run the fresh busy probe and fire. Returns true when
// the watch is over (fired, deleted, or a probe that found the session
// gone); false keeps polling.
func (w piBoundaryWatcher) pollOnce(ctx context.Context, target string, logger *zap.Logger) bool {
	statuses, err := w.status(ctx)
	if err != nil {
		// A transient read miss: keep watching (the timeout bounds the
		// wait). The pi seam's read cannot fail today; the interface
		// allows it and the watch degrades to polling, never to a
		// silent queue drop.
		return false
	}
	if st, present := statuses[target]; !present {
		// Deletion (or a restart-emptied snapshot): the busy authority
		// no longer knows the session — the queue is void.
		logger.Info("compact: pi boundary compaction dropped — the session left the status bridge",
			zap.String("sessionID", target))
		return true
	} else if sessionStatusSaysBusy(st) {
		return false
	}
	// Observed idle on the snapshot channel — check busy AGAIN before
	// calling, against the FRESH authority (r1 review finding
	// pi-boundary-stale-snapshot-fire): the snapshot lags the
	// supervisor by up to one readiness poll, so a turn that started
	// after the snapshot's idle flip is invisible to the snapshot but
	// NOT to the live aggregator this probe reads. Fail-closed: a
	// failed probe holds the fire (no fresh evidence, no fire).
	probe := w.fresh
	if probe == nil {
		probe = piFreshSessionStatuses
	}
	probeCtx, cancel := context.WithTimeout(ctx, piFreshProbeTimeout)
	defer cancel()
	confirm, err := probe(probeCtx)
	if err != nil {
		logger.Warn("compact: pi boundary compaction held — the fresh busy probe failed",
			zap.String("sessionID", target), zap.Error(err))
		return false
	}
	st, present := confirm[target]
	if !present {
		// The live authority forgot the session between the snapshot's
		// idle and the probe — deleted; the queue is void.
		logger.Info("compact: pi boundary compaction dropped — the session left the fresh authority at the fire gate",
			zap.String("sessionID", target))
		return true
	}
	if sessionStatusSaysBusy(st) {
		// A new turn is running (the snapshot's idle was stale): back
		// to the watch.
		return false
	}
	// #2469: the fire's outcome is a TYPED fact on the session surface —
	// the same surface rule the opencode leg's detached fire carries
	// (compact.go). The caller already holds its "scheduled" response;
	// this is the only place a fire failure could ever reach the user.
	compactTypedNotice(target, compactNoticeStart, "Compacting session history…")
	if err := w.fire(ctx); err != nil {
		logger.Warn("compact: pi boundary compaction failed",
			zap.String("sessionID", target), zap.Error(err))
		compactTypedNotice(target, compactNoticeFailure, compactNoticeFailureText(err))
		return true
	}
	logger.Info("compact: pi boundary compaction ran at the turn boundary",
		zap.String("sessionID", target))
	compactTypedNotice(target, compactNoticeDone, "Session history compacted.")
	return true
}
