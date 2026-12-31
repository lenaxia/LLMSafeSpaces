// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_wake_worker.go — design 0076 §3/§7/§8: the wake delivery
// worker (the ask_notify_worker shape): a 30s pass over every board
// workspace (DiscoverBoardWorkspaces — the SSE join's existing read),
// per pending record a ChannelState ledger, backoff 1m×2 cap 15m,
// MaxAttempts 10, TTL 24h + 6h slack whole-key, LOUD expiry (warn +
// expvar — advisory wakes take no email escalation).
//
// Delivery: deliverBoardTextV1's ROUTE — the detached V1
// POST /session/{subscriber}/message over boardV1Sender. A busy
// subscriber queues server-side at its turn boundary: the queue-wait
// IS the wake-up (no timeout is layered on the queue-wait; the
// boardV1DeliveryBudget 30m goroutine bound is the only cap). The POST
// carries the stable event id as the send's client DEDUP KEY (#2257's
// remediation at this seam): a retry that lands after a successful
// turn no-ops at the admission, never creates a sibling.
//
// Lifecycle arms per pass:
//   - EXPIRY: ExpireDue terminalizes past-TTL records; every expiry
//     WARNs and ticks expvar (never a silent drop — the #1844 class).
//     The edge SURVIVES expiry (the next event may deliver fine).
//   - DELIVERY: per record due for attempt — rate-bounded (60/h
//     per-subscriber token bucket, the notifyRateLimiter shape), one
//     detached goroutine per record (in-flight tracked so one pass
//     never double-POSTs its own record), the outcome booked
//     atomically (2xx → ack/terminal delivered; ambiguous → backoff;
//     provably dead → §8's drop).
//   - SWEEP: the lazy orphan sweep (edges whose entity is gone or
//     terminal, or whose project is archived — archived projects stop
//     ALL wakes).
//
// Multi-replica: every store mutation is an atomic Lua transition —
// replicas may double-attempt (at-least-once; the boundary key makes
// the landing a no-op) but cannot double-book a terminal state.

import (
	"context"
	"errors"
	"expvar"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/lenaxia/llmsafespaces/api/internal/services/boardsubwake"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/board"
	"github.com/lenaxia/llmsafespaces/pkg/session"
	"github.com/lenaxia/llmsafespaces/pkg/session/agentmessage"
)

// boardWakeInterval is the delivery pass cadence (the sweep rhythm's
// 30s class — bounded work per pass, no sleep-polling: one tick, one
// bounded pass).
const boardWakeInterval = 30 * time.Second

// boardWakeAttemptLeaseTTL bounds one record's cross-replica attempt
// lease: the delivery budget (the attempt's own bound) plus slack for
// the resolve and the outcome booking. A crashed holder's lease
// lapses and the next pass retries; every BOOKED outcome releases
// the lease immediately (the backoff window, not the TTL, governs
// the retry).
var boardWakeAttemptLeaseTTL = boardV1DeliveryBudget + time.Minute

// boardWakeSendDedupKeys is the #2257 boundary-key wiring knob: the
// wake POST carries the stable event id as the send's client dedup
// key. The born-red pin flips it OFF to drive the naive at-least-once
// shape (its negative control — the double delivery the key exists to
// prevent); production never touches it.
var boardWakeSendDedupKeys = true

// The worker's expvar counters.
var (
	boardWakeDelivered   expvar.Int
	boardWakeAttempts    expvar.Int
	boardWakeFailed      expvar.Int
	boardWakeExpired     expvar.Int
	boardWakeDeadDropped expvar.Int
	boardWakeSwept       expvar.Int
	boardWakeRateLimited expvar.Int
)

func init() {
	expvar.Publish("board_wake_delivered_total", &boardWakeDelivered)
	expvar.Publish("board_wake_attempts_total", &boardWakeAttempts)
	expvar.Publish("board_wake_failed_total", &boardWakeFailed)
	expvar.Publish("board_wake_expired_total", &boardWakeExpired)
	expvar.Publish("board_wake_dead_subscriber_dropped_total", &boardWakeDeadDropped)
	expvar.Publish("board_wake_swept_edges_total", &boardWakeSwept)
	expvar.Publish("board_wake_rate_limited_total", &boardWakeRateLimited)
}

// boardWakeDB is the worker's Postgres seam (narrow,
// test-injectable).
type boardWakeDB interface {
	// DiscoverWorkspaces lists every workspace carrying a board
	// project (DiscoverBoardWorkspaces).
	DiscoverWorkspaces(ctx context.Context) ([]string, error)
	// DropDeadSubscriber executes the provably-dead verdict in one
	// transaction: the subscriber's every board edge drops (§8: a dead
	// session takes no wake-up turns ever again) and every active
	// event-wait its claims hold in the workspace is cleared (audited
	// wait_cleared {cleared: subscriber_dead}) so the chain check reaps
	// them on its next sweep instead of sheltering them for
	// EventWaitMax (board.Service.DropDeadSubscriber).
	DropDeadSubscriber(ctx context.Context, workspaceID, subscriber string) (board.DeadSubscriberDrop, error)
	// SweepOrphanEdges drops orphaned edges (entity gone or terminal,
	// project archived) — the registry's litter bound.
	SweepOrphanEdges(ctx context.Context) (int64, error)
}

// boardWakePoolDB binds the worker's production seam over the board
// pool (discovery + the registry's subscriber-edge sweep) and the
// engine (the dead-subscriber drop's event-wait release).
type boardWakePoolDB struct {
	discover func(context.Context) ([]string, error)
	store    *board.SubscriptionStore
	svc      *board.Service
}

// newBoardWakeDB binds the production seam. A nil svc degrades the
// dead-subscriber drop to the edge drop alone (the pre-release
// behavior: the event-wait is then ended by EventWaitMax).
func newBoardWakeDB(pool *pgxpool.Pool, svc *board.Service) *boardWakePoolDB {
	return &boardWakePoolDB{
		discover: DiscoverBoardWorkspaces(pool),
		store:    board.NewSubscriptionStore(pool),
		svc:      svc,
	}
}

// DiscoverWorkspaces lists every workspace carrying a board project.
func (d *boardWakePoolDB) DiscoverWorkspaces(ctx context.Context) ([]string, error) {
	return d.discover(ctx)
}

// DropDeadSubscriber drops a dead subscriber's every board edge and
// releases its claims' event-waits in one transaction.
func (d *boardWakePoolDB) DropDeadSubscriber(ctx context.Context, workspaceID, subscriber string) (board.DeadSubscriberDrop, error) {
	if d.svc == nil {
		n, err := d.store.DeleteSubscriberEdges(ctx, subscriber)
		return board.DeadSubscriberDrop{EdgesDropped: n}, err
	}
	return d.svc.DropDeadSubscriber(ctx, workspaceID, subscriber)
}

// SweepOrphanEdges drops orphaned edges.
func (d *boardWakePoolDB) SweepOrphanEdges(ctx context.Context) (int64, error) {
	return d.store.SweepOrphanEdges(ctx)
}

// boardWakeWorker is the loop owner.
type boardWakeWorker struct {
	store    *boardsubwake.Service
	db       boardWakeDB
	sender   boardV1Sender
	limiter  *boardWakeRateLimiter
	interval time.Duration
	logger   boardSubLogger

	mu       sync.Mutex
	inflight map[string]bool // record keys with a live delivery goroutine
}

// boardWakeWorkerDeps is the app-assembly wiring (nil seams degrade
// loudly, never panic).
type boardWakeWorkerDeps struct {
	Store    *boardsubwake.Service
	DB       boardWakeDB
	Sender   boardV1Sender
	Interval time.Duration
	Limiter  *boardWakeRateLimiter
	Logger   boardSubLogger
}

func newBoardWakeWorker(d boardWakeWorkerDeps) *boardWakeWorker {
	if d.Store == nil || d.DB == nil || d.Sender == nil {
		return nil
	}
	interval := d.Interval
	if interval <= 0 {
		interval = boardWakeInterval
	}
	limiter := d.Limiter
	if limiter == nil {
		limiter = newBoardWakeRateLimiter()
	}
	lg := d.Logger
	if lg == nil {
		lg = noopBoardSubLogger{}
	}
	return &boardWakeWorker{
		store:    d.Store,
		db:       d.DB,
		sender:   d.Sender,
		limiter:  limiter,
		interval: interval,
		logger:   lg,
		inflight: map[string]bool{},
	}
}

// Run is the loop (one bounded pass per tick; shutdown is the ctx).
func (w *boardWakeWorker) Run(ctx context.Context) {
	t := time.NewTicker(w.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			w.pass(ctx)
		}
	}
}

// pass is one sweep: discovery, then per-workspace expiry + delivery,
// then the lazy orphan sweep.
func (w *boardWakeWorker) pass(ctx context.Context) {
	workspaces, err := w.db.DiscoverWorkspaces(ctx)
	if err != nil {
		w.logger.Warn("board wake: workspace discovery failed", "error", err.Error())
		return
	}
	now := time.Now().UTC()
	for _, ws := range workspaces {
		w.expiryArm(ctx, ws, now)
		w.deliveryArm(ctx, ws, now)
	}
	w.sweepArm(ctx)
}

// expiryArm terminalizes past-TTL records — LOUD: every expiry warns
// and ticks expvar (advisory wakes: no email escalation; the edge
// SURVIVES — the next event may deliver fine).
func (w *boardWakeWorker) expiryArm(ctx context.Context, workspaceID string, now time.Time) {
	expired, err := w.store.ExpireDue(ctx, workspaceID, now)
	if err != nil {
		w.logger.Warn("board wake: expiry pass failed", "workspace", workspaceID, "error", err.Error())
		return
	}
	for _, rec := range expired {
		boardWakeExpired.Add(1)
		attempts := 0
		if rec.Channel != nil {
			attempts = rec.Channel.Attempts
		}
		w.logger.Warn("board wake: record expired undeliverable (loud — an advisory wake was lost; verify via board_list)",
			"workspace", workspaceID, "subscriber", rec.Subscriber, "event", rec.EventID,
			"entity", rec.EntityShortID, "attempts", attempts,
			"age", now.Sub(rec.CreatedAt).Round(time.Second).String())
	}
}

// deliveryArm drives every pending record due for attempt.
func (w *boardWakeWorker) deliveryArm(ctx context.Context, workspaceID string, now time.Time) {
	pending, err := w.store.ListPending(ctx, workspaceID)
	if err != nil {
		w.logger.Warn("board wake: pending list failed", "workspace", workspaceID, "error", err.Error())
		return
	}
	for _, rec := range pending {
		ch := rec.Channel
		if ch == nil {
			ch = &boardsubwake.ChannelState{}
		}
		if ch.Delivered || ch.Acked {
			continue // already achieved (terminal race — the ack flip owns it)
		}
		if ch.Attempts >= boardsubwake.MaxAttempts {
			continue // bounded retries; the TTL clock escalates
		}
		if !ch.NextAttemptAt.IsZero() && now.Before(ch.NextAttemptAt) {
			continue // backoff window
		}
		if w.inFlight(rec.Key) {
			continue // this worker's own goroutine is mid-POST (queue-waiting)
		}
		if !w.limiter.allow(rec.Subscriber) {
			boardWakeRateLimited.Add(1) // the 60/h storm bound (§8 rule 4): skip, do not burn an attempt
			continue
		}
		// The cross-replica attempt lease (review round 1): design §7
		// sanctions double-attempts, but the loser's POST would be
		// refused at the admission with the synthetic handled envelope
		// (mapped to SUCCESS end-to-end) and ack the record delivered
		// while the winner is still mid-forward — a winner forward
		// that then fails un-admits, but the record is terminal: the
		// wake is LOST with a delivered ack. The lease makes one
		// replica own each record's attempt; a booked outcome releases
		// it (the backoff window governs the retry), a crashed holder's
		// lease lapses by TTL.
		claimed, err := w.store.ClaimAttempt(ctx, workspaceID, rec.Key, boardWakeAttemptLeaseTTL)
		if err != nil {
			w.logger.Warn("board wake: attempt lease claim failed — record deferred this pass",
				"workspace", workspaceID, "record", rec.Key, "error", err.Error())
			continue
		}
		if !claimed {
			continue // another replica's worker holds this record's attempt lease
		}
		w.spawnDelivery(ctx, workspaceID, rec)
	}
}

// spawnDelivery fires ONE detached delivery goroutine (the
// deliverBoardTextV1 detachment posture: the delivered turn outlives
// the pass's ctx; the budget is the only cap). The in-flight mark
// clears when the goroutine books its outcome.
func (w *boardWakeWorker) spawnDelivery(ctx context.Context, workspaceID string, rec boardsubwake.Record) {
	w.mu.Lock()
	if w.inflight[rec.Key] {
		w.mu.Unlock()
		// Unreachable from deliveryArm (it checks inFlight first), but
		// a claimed lease must never leak on an early return.
		w.releaseAttemptLease(ctx, workspaceID, rec.Key)
		return
	}
	w.inflight[rec.Key] = true
	w.mu.Unlock()
	go func() { //nolint:gosec,contextcheck // G118/contextcheck: deliberate — a busy target queues server-side at its turn boundary; the queue-wait IS the wait, bounded only by boardV1DeliveryBudget
		defer func() {
			w.mu.Lock()
			delete(w.inflight, rec.Key)
			w.mu.Unlock()
			// Every BOOKED outcome (ack, attempt booking, dead drop)
			// happens inside deliver before this defer runs — the lease
			// never outlives the attempt it gated.
			w.releaseAttemptLease(ctx, workspaceID, rec.Key)
		}()
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), boardV1DeliveryBudget)
		defer cancel()
		w.deliver(dctx, workspaceID, rec)
	}()
}

// releaseAttemptLease drops one record's attempt lease (best-effort,
// bounded — a leaked lease costs one TTL of retry latency, never
// correctness).
func (w *boardWakeWorker) releaseAttemptLease(ctx context.Context, workspaceID, recKey string) {
	// Detached from the pass's cancellation (the goroutine outlives
	// it) — WithoutCancel keeps the values chain, the bound is local.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	w.store.ReleaseAttempt(ctx, workspaceID, recKey)
}

func (w *boardWakeWorker) inFlight(recKey string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.inflight[recKey]
}

// deliver performs one attempt: resolve, POST (the dedup key rides
// the send), book the outcome. Provably dead subscribers (the POST
// 4xx's a not-found, or the ref resolves to no live session) drop
// LOUDLY — record terminal, the subscriber's EVERY board edge dropped
// (§8: keeping dead edges mints forever-doomed records). Ambiguous
// failures (timeout, 5xx, a pod restarting) take the bounded wait:
// backoff/MaxAttempts/TTL — the edge survives.
func (w *boardWakeWorker) deliver(ctx context.Context, workspaceID string, rec boardsubwake.Record) {
	attempts := 1
	if rec.Channel != nil {
		attempts = rec.Channel.Attempts + 1
	}
	boardWakeAttempts.Add(1)
	resolved, err := w.sender.ResolveSessionRef(ctx, workspaceID, rec.Subscriber)
	if err != nil {
		// The subscriber is stored CANONICAL RAW (passes through); a
		// phrase that misses the session index (absent or tombstoned)
		// is the provably-dead verdict (§8). A registry outage is NOT:
		// it takes the bounded wait like any ambiguous failure.
		if isProvablyDeadSession(err) {
			w.deadSubscriber(ctx, workspaceID, rec, attempts, err)
			return
		}
		w.bookFailedAttempt(ctx, workspaceID, rec, attempts, err)
		return
	}
	text := composeBoardWake(rec)
	opts := session.SendOpts{}
	if boardWakeSendDedupKeys {
		opts.DedupKey = rec.EventID // #2257: the stable event id — a retry landing after a successful turn no-ops
	}
	_, err = w.sender.Send(ctx, rec.OwnerUserID, workspaceID, resolved, text, opts)
	if err != nil {
		if isProvablyDeadSession(err) {
			w.deadSubscriber(ctx, workspaceID, rec, attempts, err)
			return
		}
		w.bookFailedAttempt(ctx, workspaceID, rec, attempts, err)
		return
	}
	boardWakeDelivered.Add(1)
	if _, err := w.store.Ack(ctx, workspaceID, rec.Key); err != nil {
		// The POST landed; the ack didn't. The record stays pending and
		// the next pass re-POSTs — the boundary key makes the landing a
		// no-op (the last-mile window, §7.1).
		w.logger.Warn("board wake: ack booking failed — the next pass re-POSTs (the boundary key no-ops it)",
			"workspace", workspaceID, "record", rec.Key, "error", err.Error())
	}
}

// bookFailedAttempt books an ambiguous failure: the bounded wait
// (backoff/MaxAttempts/TTL). The edge and any event-wait survive.
func (w *boardWakeWorker) bookFailedAttempt(ctx context.Context, workspaceID string, rec boardsubwake.Record, attempts int, cause error) {
	boardWakeFailed.Add(1)
	if err := w.store.Book(ctx, workspaceID, rec.Key, boardsubwake.AttemptResult{
		Attempts:      attempts,
		LastAttemptAt: time.Now().UTC(),
		LastError:     boundedErr(cause),
		NextAttemptAt: time.Now().UTC().Add(boardsubwake.NextBackoff(attempts)),
	}); err != nil {
		w.logger.Warn("board wake: attempt booking failed", "workspace", workspaceID, "record", rec.Key, "error", err.Error())
	}
}

// deadSubscriber executes §8's drop: the record terminalizes expired
// IMMEDIATELY (no backoff burn into a void — the #2152
// TTL-against-a-wall class), the subscriber's EVERY board edge drops,
// its claims' event-waits are released in the same transaction (the
// #2699 residual: the chain check reaps them on its next sweep instead
// of sheltering a dead session's claim until EventWaitMax), and the
// loss is LOUD (warn + expvar).
func (w *boardWakeWorker) deadSubscriber(ctx context.Context, workspaceID string, rec boardsubwake.Record, attempts int, cause error) {
	boardWakeDeadDropped.Add(1)
	if _, err := w.store.Drop(ctx, workspaceID, rec.Key, boardsubwake.DropDeadSubscriber); err != nil {
		w.logger.Warn("board wake: dead-subscriber drop booking failed", "workspace", workspaceID, "record", rec.Key, "error", err.Error())
	}
	drop, err := w.db.DropDeadSubscriber(ctx, workspaceID, rec.Subscriber)
	if err != nil {
		w.logger.Warn("board wake: dead-subscriber drop failed — the lazy sweep converges the edges, EventWaitMax bounds the wait",
			"workspace", workspaceID, "subscriber", rec.Subscriber, "error", err.Error())
	}
	w.logger.Warn("board wake: provably dead subscriber — wake dropped, every board edge dropped, its event-waits released",
		"workspace", workspaceID, "subscriber", rec.Subscriber, "event", rec.EventID,
		"entity", rec.EntityShortID, "attempts", attempts, "edges_dropped", drop.EdgesDropped,
		"waits_cleared", strings.Join(drop.WaitsCleared, ","),
		"cause", boundedErr(cause))
}

// sweepArm is the lazy orphan sweep (registry litter bound).
func (w *boardWakeWorker) sweepArm(ctx context.Context) {
	n, err := w.db.SweepOrphanEdges(ctx)
	if err != nil {
		w.logger.Warn("board wake: orphan sweep failed", "error", err.Error())
		return
	}
	if n > 0 {
		boardWakeSwept.Add(n)
		w.logger.Info("board wake: orphaned subscription edges swept", "count", n)
	}
}

// isProvablyDeadSession classifies the provably-dead verdict: the
// definitive not-found sentinel (#2190's errors.Is contract — never
// error-text matching), a phrase ref that misses the session index
// (boardSessionRefMissError — absent or tombstoned), or the typed HTTP
// 404/410 on the V1 route.
// Everything else (timeouts, 5xx, a pod restarting) is AMBIGUOUS —
// the bounded wait.
func isProvablyDeadSession(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, agent.ErrSessionNotFound) {
		return true
	}
	var miss *boardSessionRefMissError
	if errors.As(err, &miss) {
		return true
	}
	var httpErr *agent.HTTPStatusError
	if errors.As(err, &httpErr) {
		return httpErr.Status == 404 || httpErr.Status == 410
	}
	return false
}

// boundedErr caps an error's text for the ledger (the diagnostic
// excerpt discipline).
func boundedErr(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	if len(msg) > 512 {
		return msg[:512]
	}
	return msg
}

// --- the wake compose (§6) ----------------------------------------------

// boardWakeMode is the sentinel payload's mode — joins "notify"
// (session wakes) and "board-directive" (worker directives) as the
// third v1 mode.
const boardWakeMode = "board-wake"

// boardWakeActorView is the typed actor block (the row's actorViewOf
// attribution, the same provenance the SSE plane renders).
type boardWakeActorView struct {
	Kind    string `json:"kind,omitempty"`
	Session string `json:"session,omitempty"`
}

// boardWakeSentinel is the writer-specific payload a board wake's
// envelope carries after its known keys (mode and the event id ride the
// envelope's own mode / eventId keys; parsers that don't know these keys
// read plain prose). The typed payload carries the charter's fields:
// entity (kind + the short id, the agent-facing address), from, to,
// actor, and the wake-set event name.
type boardWakeSentinel struct {
	Entity   string              `json:"entity"`
	EntityID string              `json:"entityId"`
	Event    string              `json:"event,omitempty"`
	From     string              `json:"from,omitempty"`
	To       string              `json:"to,omitempty"`
	Actor    *boardWakeActorView `json:"actor,omitempty"`
}

// componentBoardWake names the wake writer in the envelope.
const componentBoardWake = "api.board_wake_worker"

// composeBoardWake renders the message the subscriber's session
// receives — one body, two layers (the directive/nudge discipline:
// agentMessageSentinelLine, board_liveness.go — THE one sentinel
// composer): the v2 envelope line (origin board_wake, eventId the stable
// event id, queuedAt the record's creation) carrying the typed payload,
// then the prose. The prose is the whole message for grammar-ignorant
// harnesses and states the advisory contract plainly (0071's wording
// posture), including the consumer-side dedup belt: a repeat of the
// event id is a redelivery — ignore it.
//
//lsp:prompt-composer
func composeBoardWake(rec boardsubwake.Record) string {
	var actor *boardWakeActorView
	if rec.ActorKind != "" || rec.ActorSession != "" {
		actor = &boardWakeActorView{Kind: rec.ActorKind, Session: rec.ActorSession}
	}
	text := agentMessageSentinelLine(agentmessage.Envelope{
		Origin:    agentmessage.OriginBoardWake,
		Component: componentBoardWake,
		EventID:   rec.EventID,
		QueuedAt:  rec.CreatedAt,
		Mode:      boardWakeMode,
	}, boardWakeSentinel{
		Entity:   rec.EntityKind,
		EntityID: rec.EntityShortID,
		Event:    rec.Event,
		From:     rec.From,
		To:       rec.To,
		Actor:    actor,
	})
	var b strings.Builder
	b.WriteString(text)
	fmt.Fprintf(&b, "BOARD WAKE: %s %s %s (by %s).\n",
		rec.EntityKind, rec.EntityShortID, wakeTransition(rec), wakeActor(rec))
	if rec.Detail != "" {
		b.WriteString(rec.Detail)
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "No reply required unless you want to act on it. Event id: %s (a repeat of this id is a redelivery — ignore it).", rec.EventID)
	return b.String()
}

// wakeTransition renders the moved-phrase: from→to when both are
// known, else the bare state (the drained flip carries no from — it
// is a state, not a transition, on the wire).
func wakeTransition(rec boardsubwake.Record) string {
	if rec.From != "" && rec.To != "" {
		return fmt.Sprintf("moved %s → %s", rec.From, rec.To)
	}
	if rec.To != "" {
		return rec.To
	}
	return rec.Event
}

// wakeActor renders the by-phrase: the session when attributed, else
// the kind, else "unknown" (an unattributed wake is honest about it).
func wakeActor(rec boardsubwake.Record) string {
	if rec.ActorSession != "" {
		return rec.ActorSession
	}
	if rec.ActorKind != "" {
		return rec.ActorKind
	}
	return "unknown"
}

// --- the per-subscriber rate bound (§8 rule 4) ---------------------------

// boardWakeRateLimiter is the 60/h whole-burst token bucket per
// subscriber (the notifyRateLimiter's exact shape — the livelock
// killer: a mutual wake loop amortizes to ≤1 wake/min per subscriber,
// visible and throttled to noise). Purely an in-process backstop.
type boardWakeRateLimiter struct {
	mu      sync.Mutex
	buckets map[string]*boardWakeTokenBucket
	burst   float64
	refill  float64 // tokens per second
}

type boardWakeTokenBucket struct {
	tokens float64
	last   time.Time
}

// boardWakeRateDefaults (§8): burst 60 = "generous default (60/h)",
// refill 60/3600.
const (
	boardWakeRateBurst = 60.0
	boardWakeRatePerH  = 60.0
)

func newBoardWakeRateLimiter() *boardWakeRateLimiter {
	return &boardWakeRateLimiter{
		buckets: map[string]*boardWakeTokenBucket{},
		burst:   boardWakeRateBurst,
		refill:  boardWakeRatePerH / 3600.0,
	}
}

// allow consumes one token for the subscriber (true) or reports the
// bound (false — the caller skips WITHOUT burning an attempt: the
// record stays due, the next pass retries inside the budget).
func (l *boardWakeRateLimiter) allow(subscriber string) bool {
	if l == nil {
		return true
	}
	subscriber = strings.TrimSpace(subscriber)
	if subscriber == "" {
		return false
	}
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	b, ok := l.buckets[subscriber]
	if !ok {
		b = &boardWakeTokenBucket{tokens: l.burst, last: now}
		l.buckets[subscriber] = b
	}
	b.tokens += now.Sub(b.last).Seconds() * l.refill
	if b.tokens > l.burst {
		b.tokens = l.burst
	}
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	// Opportunistic pruning (sessionLimiter's bound): a map grown past
	// the ceiling sheds subscribers idle for the refill window's span.
	if len(l.buckets) > 4096 {
		idle := time.Duration(float64(time.Hour) / l.refill)
		for id, bb := range l.buckets {
			if now.Sub(bb.last) > idle {
				delete(l.buckets, id)
			}
		}
	}
	return true
}
