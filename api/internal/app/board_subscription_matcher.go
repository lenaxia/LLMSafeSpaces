// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_subscription_matcher.go — design 0076 §3: the SOURCE of the
// board-subscription wake pipeline. NOT a bus consumer: it WRAPS the
// installed EventPublisher chain (app.go: boardBusPublisherOrV1 →
// boardSvc.SetEventPublisher) — pkg/board/events.go's
// publishCommitted seam, post-commit, in BOTH bus postures (armed and
// unarmed; no new consumer group). Every committed board_events row
// the SSE/bus plane sees, the matcher sees too.
//
// Shape (the bounded hand-off — a lost wake is recoverable, a blocked
// board write is not):
//
//	matcher.Publisher()(evt):
//	    1. forward to the wrapped leg (the SSE/bus plane never starves
//	       behind the matcher — byte-first in time, unchanged cost)
//	    2. hand off to a channel (256, single drainer); overflow drops
//	       the WAKE LOUDLY (warn + expvar) — the event itself already
//	       crossed the wrapped leg, and the next event on the entity
//	       re-arms the wake
//
// The drainer (one goroutine, per-event budget):
//
//	1. classify the row (wake event / flip trigger / ack-unread) under
//	   the ONE semantics: "Failures and questions wake you wherever
//	   they happen; done wakes you only on the thing you subscribed
//	   to." (2026-12-13's owner design session — the classes: failed /
//	   question / gaps propagate upward; done / completed are local;
//	   lifecycle interference is the entity's own)
//	2. consult the registry — ONE indexed read resolving the direct
//	   entity's edges AND the containing entities' edges (a story
//	   event consults its epic's AND its project's edges; an epic
//	   event consults its project's); no edges ⇒ no enqueue
//	3. self-actor suppression (§8): actor session == subscriber ⇒ no
//	   record — you know your own write
//	4. exceptions mint to EVERY consult edge (direct + containing),
//	   filter-immune; terminals and interference mint to the direct
//	   edges only, filtered
//	5. terminal transitions: mint the wake, THEN delete the entity's
//	   OWN edges (§8 order — a redelivered terminal event finds no
//	   edges and the mint dedup holds; containing edges survive)
//	6. derived flip (epic completed): the latch flip only
//	   (boardsub-flip:{ws}), deterministic id
//	   flip:{triggeringEventID}:epic_completed — minted to the epic's
//	   AND the containing project's subscribers, then the epic's edges
//	   die (the epic's drained flip is latch-tracked but wakes
//	   nobody: progress)
//	7. mint into boardsubwake (Redis Lua single-insert, deduped on
//	   {subscriber}:{eventID} across ALL statuses — a terminal record
//	   blocks re-mint; a session holding overlapping edges gets
//	   exactly ONE wake per transition)
//
// Engine-dark deployments (no EventPublisher installed) get no
// matcher, exactly as they get no SSE plane (§10).

import (
	"context"
	"encoding/json"
	"errors"
	"expvar"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/lenaxia/llmsafespaces/api/internal/services/boardsubwake"
	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// boardSubMatcherQueue bounds the matcher's hand-off channel (drop-
// loud on overflow; the wrapped leg always saw the event).
const boardSubMatcherQueue = 256

// boardSubHandleBudget bounds one event's whole matcher pass (the
// consult + the mint + the terminal delete): a hung DB or Redis must
// wedge ONE event's wake, never the drainer — the channel behind a
// wedged drainer overflows, and overflow drops LOUD.
const boardSubHandleBudget = 10 * time.Second

// The API-side visibility (expvar on /debug/vars — the boardBusClient
// posture).
var (
	boardSubMatcherDropped expvar.Int
	boardSubWakeMinted     expvar.Int
	boardSubWakeMintDups   expvar.Int
	boardSubFlipFired      expvar.Int
	boardSubTerminalSwept  expvar.Int
	boardSubSelfSuppressed expvar.Int
	boardSubHandleFailures expvar.Int
)

func init() {
	expvar.Publish("board_sub_matcher_dropped_total", &boardSubMatcherDropped)
	expvar.Publish("board_sub_wake_minted_total", &boardSubWakeMinted)
	expvar.Publish("board_sub_wake_mint_dupes_total", &boardSubWakeMintDups)
	expvar.Publish("board_sub_flip_fired_total", &boardSubFlipFired)
	expvar.Publish("board_sub_terminal_edges_deleted_total", &boardSubTerminalSwept)
	expvar.Publish("board_sub_self_suppressed_total", &boardSubSelfSuppressed)
	expvar.Publish("board_sub_handle_failures_total", &boardSubHandleFailures)
}

// boardSubMatcherDB is the matcher's Postgres seam (narrow,
// test-injectable — the ask_notify_worker discipline; the production
// implementation is pool-backed with small TTL caches).
type boardSubMatcherDB interface {
	// EdgesForEntity is the consult: one indexed read over
	// board_subscriptions resolving the direct entity's edges and (for
	// a task) the parent epic's edges. epicHint carries the payload's
	// epic id (a delete_task snapshot — the task row is gone
	// post-commit).
	EdgesForEntity(ctx context.Context, entityID, epicHint string) ([]board.SubscriptionEdge, error)
	// DeleteEntityEdges removes the entity's edges (terminal arm, and
	// entity deletion — no wake).
	DeleteEntityEdges(ctx context.Context, entityID string) (int64, error)
	// EpicFlipState reads the epic's current status + drain predicate.
	EpicFlipState(ctx context.Context, epicID string) (board.EpicFlipState, error)
	// EpicIDOfTask resolves a task's containing epic (the flip arm's
	// gap shape: the consult carried the containing project's edges but
	// ZERO epic edges — the epic id must come from the row itself).
	// Empty when the task carries no epic or the row is gone.
	EpicIDOfTask(ctx context.Context, taskID string) (string, error)
	// ProjectStatusOf reads the project's current status.
	ProjectStatusOf(ctx context.Context, projectID string) (string, error)
	// EntityShortID resolves the entity's display address.
	EntityShortID(ctx context.Context, kind, entityID string) (string, error)
	// ScopeForProject resolves the project's (owner, workspace) — the
	// outbox key and the delivery addressing.
	ScopeForProject(ctx context.Context, projectID string) (boardBusScope, error)
	// DistinctFlipEntities lists the distinct epic/project entities
	// carrying edges (the boot latch reconciliation's perimeter).
	DistinctFlipEntities(ctx context.Context) ([]board.FlipEntity, error)
	// ManagerLaneEdges resolves a workspace's manager lane — every
	// project and epic edge in the non-archived projects targeting it
	// (the pressure notice's audience, 2027-01-02).
	ManagerLaneEdges(ctx context.Context, workspaceID string) ([]board.SubscriptionEdge, error)
}

// boardSubMatcherCache is the TTL cache the pool-backed seam rides
// (scope + short ids — the boardScopeCache shape: near-static rows,
// one indexed read per entity per TTL).
type boardSubMatcherCache struct {
	mu  sync.Mutex
	at  map[string]time.Time
	val map[string]string
}

const boardSubMatcherCacheTTL = 60 * time.Second
const boardSubMatcherCacheMax = 4096

func newBoardSubMatcherCache() *boardSubMatcherCache {
	return &boardSubMatcherCache{
		at:  map[string]time.Time{},
		val: map[string]string{},
	}
}

func (c *boardSubMatcherCache) get(ctx context.Context, key string, q func(context.Context) (string, error)) (string, error) {
	c.mu.Lock()
	if v, ok := c.val[key]; ok && time.Since(c.at[key]) < boardSubMatcherCacheTTL {
		c.mu.Unlock()
		return v, nil
	}
	c.mu.Unlock()
	v, err := q(ctx)
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	if len(c.val) >= boardSubMatcherCacheMax {
		for k := range c.val {
			delete(c.val, k)
			delete(c.at, k)
			if len(c.val) < boardSubMatcherCacheMax/2 {
				break
			}
		}
	}
	c.val[key] = v
	c.at[key] = time.Now()
	c.mu.Unlock()
	return v, nil
}

// boardSubMatcherPoolDB is the production seam (pool-backed; the
// registry store's SQL + cached scope/short-id reads).
type boardSubMatcherPoolDB struct {
	store  *board.SubscriptionStore
	pool   *pgxpool.Pool
	scope  *boardScopeCache
	shorts *boardSubMatcherCache
}

// newBoardSubMatcherDB binds the production seam over the SHARED
// registry store (the one whose subscribe observer the app wires —
// one store, one observer, one matcher).
func newBoardSubMatcherDB(store *board.SubscriptionStore, pool *pgxpool.Pool) *boardSubMatcherPoolDB {
	return &boardSubMatcherPoolDB{
		store:  store,
		pool:   pool,
		scope:  newBoardScopeCache(pool),
		shorts: newBoardSubMatcherCache(),
	}
}

// boardSubscriptionLatchInit is the subscribe-time flip-latch
// initializer (design 0076 §5b — the app-side closure the registry's
// SetSubscribeObserver receives): snapshot the entity's CURRENT state
// into the latch, init-if-absent, so the subscriber's expectation
// ("wake me on the NEXT transition") holds from the admission instant.
// Best-effort: a failure warns and the lazy evaluation covers it.
func boardSubscriptionLatchInit(db boardSubMatcherDB, latches *boardFlipLatches, logger boardSubLogger) func(ctx context.Context, row *board.SubscriptionRow) {
	return func(ctx context.Context, row *board.SubscriptionRow) {
		if latches == nil || row == nil {
			return
		}
		switch row.EntityKind {
		case board.SubEntityEpic, board.SubEntityProject:
		default:
			return // flips and lifecycle from-latches exist only for epics and projects
		}
		scope, err := db.ScopeForProject(ctx, row.ProjectID)
		if err != nil {
			if logger != nil {
				logger.Warn("board sub: subscribe-time latch init — scope unresolved", "entity", row.EntityID, "error", err.Error())
			}
			return
		}
		if row.EntityKind == board.SubEntityEpic {
			state, err := db.EpicFlipState(ctx, row.EntityID)
			if err != nil {
				if logger != nil {
					logger.Warn("board sub: subscribe-time latch init — epic state unreadable", "entity", row.EntityID, "error", err.Error())
				}
				return
			}
			if _, err := latches.InitEpicIfAbsent(ctx, scope.workspaceID, row.EntityID, epicFlipLatch{
				Drained: state.Drained, Completed: state.Status == board.EpicCompleted, Status: state.Status,
			}); err != nil && logger != nil {
				logger.Warn("board sub: subscribe-time latch init failed", "entity", row.EntityID, "error", err.Error())
			}
			return
		}
		status, err := db.ProjectStatusOf(ctx, row.EntityID)
		if err != nil {
			if logger != nil {
				logger.Warn("board sub: subscribe-time latch init — project state unreadable", "entity", row.EntityID, "error", err.Error())
			}
			return
		}
		if _, err := latches.InitProjectStatusIfAbsent(ctx, scope.workspaceID, row.EntityID, status); err != nil && logger != nil {
			logger.Warn("board sub: subscribe-time latch init failed", "entity", row.EntityID, "error", err.Error())
		}
	}
}

func (d *boardSubMatcherPoolDB) EdgesForEntity(ctx context.Context, entityID, epicHint string) ([]board.SubscriptionEdge, error) {
	return d.store.EdgesForEntity(ctx, entityID, epicHint)
}

func (d *boardSubMatcherPoolDB) DeleteEntityEdges(ctx context.Context, entityID string) (int64, error) {
	return d.store.DeleteEntityEdges(ctx, entityID)
}

func (d *boardSubMatcherPoolDB) EpicFlipState(ctx context.Context, epicID string) (board.EpicFlipState, error) {
	return d.store.EpicFlipState(ctx, epicID)
}

func (d *boardSubMatcherPoolDB) EpicIDOfTask(ctx context.Context, taskID string) (string, error) {
	return d.store.EpicIDOfTask(ctx, taskID)
}

func (d *boardSubMatcherPoolDB) ProjectStatusOf(ctx context.Context, projectID string) (string, error) {
	return d.store.ProjectStatusOf(ctx, projectID)
}

func (d *boardSubMatcherPoolDB) EntityShortID(ctx context.Context, kind, entityID string) (string, error) {
	return d.shorts.get(ctx, kind+":"+entityID, func(ctx context.Context) (string, error) {
		return d.store.EntityShortID(ctx, kind, entityID)
	})
}

func (d *boardSubMatcherPoolDB) ScopeForProject(ctx context.Context, projectID string) (boardBusScope, error) {
	return d.scope.scopeForProject(ctx, projectID)
}

func (d *boardSubMatcherPoolDB) DistinctFlipEntities(ctx context.Context) ([]board.FlipEntity, error) {
	return d.store.DistinctFlipEntities(ctx)
}

func (d *boardSubMatcherPoolDB) ManagerLaneEdges(ctx context.Context, workspaceID string) ([]board.SubscriptionEdge, error) {
	return d.store.ManagerLaneEdges(ctx, workspaceID)
}

// boardSubscriptionMatcher is the wake source.
type boardSubscriptionMatcher struct {
	next    board.EventPublisher // the wrapped installed leg (bus-first or v1)
	events  chan board.Event
	db      boardSubMatcherDB
	outbox  *boardsubwake.Service
	latches *boardFlipLatches
	logger  boardSubLogger
}

// boardSubLogger is the logger seam (slog's Warn/Info subset; tests
// inject a recorder).
type boardSubLogger interface {
	Warn(msg string, args ...any)
	Info(msg string, args ...any)
}

// boardSubscriptionMatcherDeps is the app-assembly wiring (nil seams
// degrade loudly, never panic).
type boardSubscriptionMatcherDeps struct {
	Next    board.EventPublisher
	DB      boardSubMatcherDB
	Outbox  *boardsubwake.Service
	Latches *boardFlipLatches
	Logger  boardSubLogger
}

// newBoardSubscriptionMatcher wires the matcher over the wrapped leg.
// ctx is the drainer's parent scope (the caller's boot/app context) and
// MUST be non-nil — drain derives every per-event handle budget from it
// and WithTimeout(nil) panics. The ctx rides the drain call, not the
// struct (contextcheck): the drainer is a process-lifetime goroutine
// whose budgets derive from the boot scope captured at spawn. Returns
// nil when any wire is missing (the install arms nothing rather than
// arming a broken chain).
func newBoardSubscriptionMatcher(ctx context.Context, d boardSubscriptionMatcherDeps) *boardSubscriptionMatcher {
	if d.Next == nil || d.DB == nil || d.Outbox == nil || d.Latches == nil {
		return nil
	}
	lg := d.Logger
	if lg == nil {
		lg = noopBoardSubLogger{}
	}
	m := &boardSubscriptionMatcher{
		next:    d.Next,
		events:  make(chan board.Event, boardSubMatcherQueue),
		db:      d.DB,
		outbox:  d.Outbox,
		latches: d.Latches,
		logger:  lg,
	}
	go m.drain(ctx)
	return m
}

// noopBoardSubLogger keeps a nil Logger inert.
type noopBoardSubLogger struct{}

func (noopBoardSubLogger) Warn(string, ...any) {}
func (noopBoardSubLogger) Info(string, ...any) {}

// Publisher returns the wrapping board.EventPublisher: forward to the
// wrapped leg FIRST (the pre-matcher plane stays byte-first in time),
// then hand off to the matcher channel — never blocking, drop-LOUD on
// overflow.
func (m *boardSubscriptionMatcher) Publisher() board.EventPublisher {
	if m == nil {
		return nil
	}
	return func(evt board.Event) {
		m.next(evt)
		select {
		case m.events <- evt:
		default:
			boardSubMatcherDropped.Add(1)
			boardSubLoggerWarn(m.logger, "board sub matcher: queue full — wake dropped LOUD (the event crossed the SSE/bus leg; the next event on the entity re-arms)",
				"eventID", evt.ID, "action", evt.Action, "item", evt.ItemID)
		}
	}
}

func boardSubLoggerWarn(lg boardSubLogger, msg string, args ...any) {
	lg.Warn(msg, args...)
}

// drain is the single drainer (per-project order preserved through the
// single channel; runs for the process lifetime — the v1 leg's drainer
// has no shutdown either).
func (m *boardSubscriptionMatcher) drain(ctx context.Context) {
	for evt := range m.events {
		hctx, cancel := context.WithTimeout(ctx, boardSubHandleBudget)
		m.handle(hctx, evt)
		cancel()
	}
}

// wakeClassKind is the wake's class — the one-sentence rule's three
// event classes (the 2026-12-13 owner design session):
//
//	"Failures and questions wake you wherever they happen; done wakes
//	 you only on the thing you subscribed to."
//
// Exceptions propagate upward through every containing entity and are
// NEVER excludable by the events filter; terminals and interference are
// local to the subscribed entity and filterable.
type wakeClassKind string

const (
	wakeNone         wakeClassKind = ""
	wakeException    wakeClassKind = "exception"    // failed, question, gaps, generation_unhealthy, session_hung
	wakeTerminal     wakeClassKind = "terminal"     // done, completed
	wakeInterference wakeClassKind = "interference" // paused/resumed/archived/unarchived
	// wakeManagerLane (2027-01-02): the pressure notice — delivered to
	// the workspace's manager lane (every project AND epic edge in the
	// workspace's projects), filter-immune, one wake per subscriber.
	wakeManagerLane wakeClassKind = "manager_lane"
)

// boardWakeClass is one committed row's matcher classification.
type boardWakeClass struct {
	kind     string // task|epic|project ("" = ack unread — no consult)
	entityID string
	event    string // the wake-set name ("" = no wake, edges may still drop)
	class    wakeClassKind
	from     string
	to       string
	terminal bool // mint the wakes, THEN delete the entity's edges
	// dropEdges (entity deletion — delete_task/delete_epic): drop the
	// edges WITHOUT a wake (§8: a delete has no "to").
	dropEdges bool
	// flip: evaluate the epic's derived-flip latches (completed) for the
	// epic's watchers.
	flip bool
	// epicHint is the payload's epic id (delete_task's snapshot).
	epicHint string
	// statusTo is a lifecycle row's payload status (the to of epic and
	// project lifecycle wakes).
	statusTo string
	// askKind/askEntityID name the entity a GAP question belongs to: the
	// wrap-up verdict is recorded on the epic's instrument row, but the
	// question is the EPIC's. Empty = the event row's own entity.
	askKind     string
	askEntityID string
	// workspaceHint is the pressure notice's workspace (the manager
	// lane's key; empty = the project's scope).
	workspaceHint string
}

// boardSubEventNames maps the lifecycle actions onto the closed
// vocabulary (§5).
var boardSubEventNames = map[string]string{
	"epic_pause":        board.SubEventPaused,
	"epic_activate":     board.SubEventResumed,
	"epic_archive":      board.SubEventArchived,
	"epic_unarchive":    board.SubEventUnarchived,
	"pause_project":     board.SubEventPaused,
	"resume_project":    board.SubEventResumed,
	"archive_project":   board.SubEventArchived,
	"unarchive_project": board.SubEventUnarchived,
}

// boardSubCanonicalFrom is a lifecycle action's canonical from — the
// fallback when the status latch was never observed (the design's §5
// transition table; the latch renders the true from when it differs).
var boardSubCanonicalFrom = map[string]string{
	"epic_pause":        board.EpicActive,
	"epic_activate":     board.EpicPaused,
	"epic_archive":      board.EpicActive,
	"epic_unarchive":    board.EpicArchived,
	"pause_project":     board.ProjectActive,
	"resume_project":    board.EpicPaused,
	"archive_project":   board.ProjectActive,
	"unarchive_project": board.ProjectArchived,
}

// classifyBoardEvent renders one committed row's classification — the
// ONE wake semantics (2026-12-13's owner design session, replacing the
// per-kind closed vocabularies): "Failures and questions wake you
// wherever they happen; done wakes you only on the thing you
// subscribed to."
//
// Exception (propagates upward through every containing entity):
//   - a story's `failed` — the worker self-fail (move_stage), the
//     attempts-exhausted/escalated terminus (escalate, wedge) and the
//     cooldown entry (depose);
//   - a story's `question` — pending_input with wait_on=user ONLY (the
//     flag-op, the pendingCoupling auto-stage, the ask-loop /
//     stuck-turn / stale-presence / drift-review parks; event-waits
//     are worker-domain and never wake);
//   - an epic's wrap-up verdict `gaps` (the epic asking a question);
//   - a story's `generation_unhealthy` — the breaker's ESCALATE park
//     ONLY (the self-healing cooldown blip stays ack-unread);
//   - a story's `session_hung` — the D6 hang's manager wake (every
//     recorded escalation IS a hang).
//
// Terminal (local to the subscribed entity): a story's `done`
// (move_stage, the review verdict's pass, the drift-done merge) and
// the epic's `completed` (the derived flip — which ALSO reaches the
// containing project's subscribers, the one terminal visible above its
// own edge, per the acceptance contract).
//
// Interference (rare): pause/resume/archive performed by another
// session — the entity's own lifecycle events at the entity's own
// edge (self-suppression keeps your own lifecycle writes silent).
// Manager lane (2027-01-02): the pressure notice (pressure_notice —
// started / continuing / lifted) reaches every project AND epic edge in
// the workspace's projects, filter-immune, one wake per subscriber. The
// per-project backpressure_started / backpressure_cleared rows stay the
// audit record and are acked unread (the notice supersedes them — the
// 2026-12-27 project-local, filterable delivery missed an orchestrator
// that watched its epics for ~5 hours).
//
// Excluded by design (progress — the recorded rationale): stage_changed
// generally, in_review entries (the auto-reviewer owns them; the worker
// handoff arrives as a message; a reviewer wedge exhausts into failed —
// covered by the exception), new-story filings, event-wait declarations,
// re-arms, reclaims, nudges, spawn-death records (the ladder converges
// them), and the epic's `drained` flip (the wrap-up machinery owns
// convergence; the completed terminal carries the human-relevant
// moment).
func classifyBoardEvent(evt board.Event) boardWakeClass {
	cls := boardWakeClass{kind: evt.ItemKind, entityID: evt.ItemID}
	switch evt.Action {
	case "move_stage":
		if evt.ItemKind != "task" {
			return boardWakeClass{}
		}
		var row struct {
			TaskID         string `json:"task_id"`
			FromStage      string `json:"from_stage"`
			ResultingStage string `json:"resulting_stage"`
		}
		if err := json.Unmarshal(evt.Payload, &row); err != nil {
			// A row whose own payload does not parse is not a stage
			// change we can attest — ack unread (the publishStageChanged
			// discipline).
			return boardWakeClass{}
		}
		cls.from = row.FromStage
		cls.to = row.ResultingStage
		// stage_changed generally NEVER wakes — progress. Only the two
		// termini do: done (terminal, LOCAL to the story's own edges) and
		// failed (EXCEPTION, propagating to every containing entity).
		switch row.ResultingStage {
		case board.StageDone:
			cls.event = board.SubEventDone
			cls.class = wakeTerminal
			cls.terminal = true
		case board.StageFailed:
			cls.event = board.SubEventFailed
			cls.class = wakeException
			cls.terminal = true
		}
		cls.flip = true
		return cls
	case "escalate":
		// The attempts-exhausted terminus (the reconciler's claim-time
		// escalation): the row is FAILED, origin escalated — the
		// exception class.
		if evt.ItemKind != "task" {
			return boardWakeClass{}
		}
		var row struct {
			Stage string `json:"stage"`
		}
		_ = json.Unmarshal(evt.Payload, &row)
		cls.event = board.SubEventFailed
		cls.class = wakeException
		cls.from = row.Stage
		cls.to = board.StageFailed
		cls.terminal = true
		return cls
	case "wedge":
		// The machine verdict (a sentinel wedge): the row is FAILED,
		// origin escalated — the exception class.
		if evt.ItemKind != "task" {
			return boardWakeClass{}
		}
		cls.event = board.SubEventFailed
		cls.class = wakeException
		cls.to = board.StageFailed
		cls.terminal = true
		return cls
	case "depose":
		// The cooldown entry (the charter's failed-family arm): a failed
		// attempt re-pooled behind its backoff cooldown — a dead claim's
		// escape or a manager depose. The row LIVES (re-claimable), so
		// this is NOT a terminal sweep: the story's edges survive.
		if evt.ItemKind != "task" {
			return boardWakeClass{}
		}
		var row struct {
			FromStage string `json:"from_stage"`
		}
		_ = json.Unmarshal(evt.Payload, &row)
		cls.event = board.SubEventFailed
		cls.class = wakeException
		cls.from = row.FromStage
		cls.to = "cooldown"
		return cls
	case "pending_input_flag":
		// The flag-op: flag=true is a USER-wait — every flag-set arm
		// stamps wait_on='user' (stage.go, wait.go) — the question
		// exception. flag=false is the ANSWER (progress — no wake).
		// Event-waits never set the flag (they clear it and record
		// wait_declared instead — worker-domain, never a wake).
		if evt.ItemKind != "task" {
			return boardWakeClass{}
		}
		var row struct {
			Flag bool `json:"flag"`
		}
		if err := json.Unmarshal(evt.Payload, &row); err != nil || !row.Flag {
			return boardWakeClass{}
		}
		cls.event = board.SubEventQuestion
		cls.class = wakeException
		cls.to = "question"
		return cls
	case "pending_stage", "ask_loop_escalation", "stuck_turn_escalation", "stale_presence_escalation", "drift_review":
		// The engine's user-question parks — the pendingCoupling
		// auto-stage, the ask-loop orbit, the v3 owner questions, the
		// review drift: every one parks the row with wait_on='user'
		// (reconciler.go). The question exception, propagating.
		if evt.ItemKind != "task" {
			return boardWakeClass{}
		}
		cls.event = board.SubEventQuestion
		cls.class = wakeException
		cls.to = "question"
		return cls
	case "review_verdict":
		// The story adjudication: a PASS verdict moves the story to done
		// (terminal, local — the adjudication/merge time a story
		// subscriber waits for); a FAIL verdict bounces it to
		// in_progress (an iteration — progress, no wake).
		if evt.ItemKind != "task" {
			return boardWakeClass{}
		}
		var row struct {
			Transition string `json:"transition"`
			TaskStage  string `json:"taskStage"`
		}
		if err := json.Unmarshal(evt.Payload, &row); err != nil {
			return boardWakeClass{}
		}
		cls.flip = true
		if row.Transition == board.StageDone {
			cls.event = board.SubEventDone
			cls.class = wakeTerminal
			cls.from = row.TaskStage
			cls.to = board.StageDone
			cls.terminal = true
		}
		return cls
	case "drift_done":
		// External truth converged the story: the PR merged, the row is
		// done — terminal, local.
		if evt.ItemKind != "task" {
			return boardWakeClass{}
		}
		cls.event = board.SubEventDone
		cls.class = wakeTerminal
		cls.to = board.StageDone
		cls.terminal = true
		cls.flip = true
		return cls
	case "wrapup_verdict":
		// The epic's wrap-up verdict, recorded on the epic's instrument
		// row. GAPS: the epic asking a question — exception-class, waking
		// the epic's AND the containing project's subscribers (the wake's
		// entity context is the EPIC, resolved from the payload). PASS:
		// no direct wake — the derived completed flip (evaluateFlips) is
		// the epic's terminal, and it reaches the project's subscribers
		// on its own arm.
		if evt.ItemKind != "task" {
			return boardWakeClass{}
		}
		var row struct {
			Verdict string `json:"verdict"`
			EpicID  string `json:"epic_id"`
		}
		if err := json.Unmarshal(evt.Payload, &row); err != nil {
			return boardWakeClass{}
		}
		cls.flip = true
		if row.Verdict == "gaps" && row.EpicID != "" {
			cls.event = board.SubEventGaps
			cls.class = wakeException
			cls.to = "gaps"
			cls.askKind = board.SubEntityEpic
			cls.askEntityID = row.EpicID
		}
		return cls
	case "delete_task":
		if evt.ItemKind != "task" {
			return boardWakeClass{}
		}
		// Entity deletion: edges drop WITHOUT a wake; the payload's
		// snapshot carries the epic (the row is gone post-commit).
		cls.event = ""
		cls.dropEdges = true
		cls.flip = true
		var row struct {
			Snapshot struct {
				EpicID string `json:"epic_id"`
			} `json:"snapshot"`
		}
		if err := json.Unmarshal(evt.Payload, &row); err == nil {
			cls.epicHint = row.Snapshot.EpicID
		}
		return cls
	case "delete_epic":
		// The epic is gone: drop its edges without a wake.
		cls.event = ""
		cls.dropEdges = true
		return cls
	case "rearm", "create_task":
		if evt.ItemKind != "task" {
			return boardWakeClass{}
		}
		// Flip triggers only (a rearm re-queues, a creation gap-fills) —
		// no direct wake.
		cls.event = ""
		cls.flip = true
		return cls
	case "import_plan":
		if evt.ItemKind != "epic" {
			return boardWakeClass{}
		}
		cls.event = ""
		cls.flip = true
		return cls
	case "epic_pause", "epic_activate", "epic_archive", "epic_unarchive":
		if evt.ItemKind != "epic" {
			return boardWakeClass{}
		}
		cls.event = boardSubEventNames[evt.Action]
		cls.class = wakeInterference
		cls.statusTo = lifecycleStatusOf(evt)
		cls.flip = true
		return cls
	case "pause_project", "resume_project", "archive_project", "unarchive_project":
		if evt.ItemKind != "project" {
			return boardWakeClass{}
		}
		cls.event = boardSubEventNames[evt.Action]
		cls.class = wakeInterference
		cls.statusTo = lifecycleStatusOf(evt)
		cls.terminal = evt.Action == "archive_project"
		return cls
	case board.ActionGenerationUnhealthy:
		if evt.ItemKind != "task" {
			return boardWakeClass{}
		}
		// The empty-turn breaker's audit event (2026-12-13 incident):
		// the subscriber-wake discipline rides the payload's applied
		// POLICY — only the ESCALATE park wakes (persistent exhaustion;
		// the story identity rides the payload's short_id through the
		// mint). A self-healing cooldown blip is ACKED UNREAD — never a
		// wake (the three-level 429 discipline: wakes fire on persistent
		// escalation, never on a self-healing blip).
		var row struct {
			Policy string `json:"policy"`
		}
		if err := json.Unmarshal(evt.Payload, &row); err != nil || row.Policy != string(board.GenerationPolicyEscalate) {
			return boardWakeClass{}
		}
		cls.event = board.SubEventGenerationUnhealthy
		// The exception class (the amendment's post-merge joiners):
		// persistent exhaustion is a failure wherever it happens — the
		// wake propagates to every containing entity, filter-immune.
		cls.class = wakeException
		return cls
	case board.ActionBackpressureStarted, board.ActionBackpressureCleared:
		// The per-project debounced transition rows (pressure_state.go,
		// 2026-12-27) are the audit record; since 2027-01-02 the wake
		// rides the pressure_notice row below (ONE per episode edge,
		// manager lane). Acked unread — never a double wake.
		return boardWakeClass{}
	case board.ActionPressureNotice:
		if evt.ItemKind != "project" {
			return boardWakeClass{}
		}
		// The pressure gate's manager-lane notice (pressure_notice.go,
		// 2027-01-02 — a 96% disk gate refused every claim mint for ~5h
		// and the orchestrator, watching its epics, was never told). The
		// engine writes ONE row per (workspace, episode, phase[, repeat])
		// under the anchor project; the matcher resolves the WORKSPACE's
		// manager lane (every project and epic edge in its projects),
		// filter-immune. The wake renders the bare event; the detail
		// carries the numbers, the reopen threshold, and the top space
		// consumers.
		var row struct {
			Phase       string `json:"phase"`
			WorkspaceID string `json:"workspace_id"`
		}
		if err := json.Unmarshal(evt.Payload, &row); err != nil {
			return boardWakeClass{}
		}
		switch row.Phase {
		case board.PressureNoticeStarted:
			cls.event = board.SubEventBackpressureStarted
		case board.PressureNoticeContinuing:
			cls.event = board.SubEventBackpressureContinuing
		case board.PressureNoticeLifted:
			cls.event = board.SubEventBackpressureCleared
		default:
			return boardWakeClass{}
		}
		cls.to = cls.event
		cls.class = wakeManagerLane
		cls.workspaceHint = row.WorkspaceID
		return cls
	case board.ActionUserWaitRewake:
		if evt.ItemKind != "task" {
			return boardWakeClass{}
		}
		// The standing user-wait's re-delivery (the 2026-12-20 freeze
		// class: a worker-declared waitOn='user' emits ONE question wake
		// at entry and then silence for as long as the human is absent —
		// five days live-observed, zero events reaching the manager
		// lane). The re-wake re-delivers the SAME standing question per
		// window bucket: the vocabulary stays the question exception,
		// propagating, NOT terminal (the wait's exit stays the human's —
		// the timeout bound is another story's scope), and a persistent
		// freeze re-wakes next window. The story identity rides the mint
		// (short_id); the declaring session, the wait's age, and the ask
		// ride the payload's rendered detail line.
		cls.event = board.SubEventQuestion
		cls.class = wakeException
		cls.to = "question"
		return cls
	case board.ActionSessionHung:
		if evt.ItemKind != "task" {
			return boardWakeClass{}
		}
		// The D6 hang's manager wake (2026-12-14 incident: seven
		// notify-only log lines, zero wakes). The sweep's audit event
		// always wakes — every recorded escalation IS a hang (the store
		// resolves the claim; a session with no story publishes nothing),
		// so there is no policy branch to gate on. The story identity
		// rides the mint (short_id); the session identity and the hang
		// metrics ride the payload's rendered detail line. NOT terminal:
		// the hang resolves on its own clock (resolveHungs) and the
		// subscriber's edge must survive the wake (a persistent hang
		// re-wakes next window).
		cls.event = board.SubEventSessionHung
		// The exception class: the hang is a problem the manager must
		// act on wherever it happens — the wake propagates to every
		// containing entity, filter-immune (NOT terminal: the hang
		// resolves on its own clock and a persistent hang re-wakes).
		cls.class = wakeException
		return cls
	default:
		// Unknown future actions on known entities are ACKED UNREAD.
		return boardWakeClass{}
	}
}

// lifecycleStatusOf parses a lifecycle row's payload status (the to).
func lifecycleStatusOf(evt board.Event) string {
	var row struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(evt.Payload, &row); err != nil {
		return ""
	}
	return row.Status
}

// boardWakeActor is the actor view the wake carries (§6: the row's
// actor {kind, session} — actorViewOf's JSON, the SSE plane's
// attribution).
type boardWakeActor struct {
	Kind    string `json:"kind"`
	Session string `json:"session"`
}

// parseBoardWakeActor decodes the row's actor. An absent/unparseable
// actor attests nothing (empty fields — never a defaulted
// attribution).
func parseBoardWakeActor(actorJSON []byte) boardWakeActor {
	var a struct {
		Kind      string `json:"kind"`
		SessionID string `json:"session_id"`
	}
	if len(actorJSON) == 0 || json.Unmarshal(actorJSON, &a) != nil {
		return boardWakeActor{}
	}
	return boardWakeActor{Kind: a.Kind, Session: a.SessionID}
}

// handle is one event's whole matcher pass (bounded by the drainer's
// budget; every failure warns and drops this event's wake — never
// blocks, never retries).
func (m *boardSubscriptionMatcher) handle(ctx context.Context, evt board.Event) {
	cls := classifyBoardEvent(evt)
	if cls.kind == "" {
		return // ack unread: unknown action or item kind — zero matcher cost
	}
	if cls.class == wakeManagerLane {
		m.handleManagerLane(ctx, evt, cls)
		return
	}
	edges, err := m.db.EdgesForEntity(ctx, cls.entityID, cls.epicHint)
	if err != nil {
		boardSubHandleFailures.Add(1)
		m.logger.Warn("board sub matcher: consult failed — this event's wake is dropped",
			"eventID", evt.ID, "action", evt.Action, "error", err.Error())
		return
	}
	if len(edges) == 0 {
		return // no subscriber: nothing enqueued (one indexed miss)
	}
	actor := parseBoardWakeActor(evt.Actor)
	scope, err := m.db.ScopeForProject(ctx, evt.ProjectID)
	if err != nil {
		boardSubHandleFailures.Add(1)
		m.logger.Warn("board sub matcher: scope unresolved — this event's wake is dropped",
			"eventID", evt.ID, "project", evt.ProjectID, "error", err.Error())
		return
	}

	// The direct entity's edges (the consult's rows for THIS entity),
	// and the epic-kind / project-kind slices: the flip arm consumes the
	// epic's edges, and the propagation arms consume the containing
	// entities' edges (a story event consult resolves its epic's AND its
	// project's; an epic event resolves its project's).
	var direct, epicEdges, projectEdges []board.SubscriptionEdge
	for _, e := range edges {
		if e.EntityID == cls.entityID {
			direct = append(direct, e)
		}
		switch e.EntityKind {
		case board.SubEntityEpic:
			epicEdges = append(epicEdges, e)
		case board.SubEntityProject:
			projectEdges = append(projectEdges, e)
		}
	}

	if cls.event != "" {
		// The gaps question is the EPIC's, not its instrument row's: the
		// wake's entity context comes from the classification's ask-pair.
		kind, entityID := cls.kind, cls.entityID
		if cls.askKind != "" {
			kind, entityID = cls.askKind, cls.askEntityID
		}
		from := cls.from
		if cls.statusTo != "" {
			from = m.latchedFrom(ctx, cls, scope.workspaceID, actor)
		}
		in := wakeMintInput{
			eventID:  evt.ID,
			event:    cls.event,
			kind:     kind,
			entityID: entityID,
			shortID:  m.shortIDFor(ctx, kind, entityID),
			from:     from,
			to:       pickLifecycleTo(cls),
			actor:    actor,
			detail:   wakeDetailOf(evt.Payload),
		}
		if cls.class == wakeException {
			// "Failures and questions wake you wherever they happen":
			// exceptions mint to EVERY edge the consult resolved — the
			// story's own subscribers AND every containing entity's — and
			// the events filter CANNOT opt out (the charter: the filter
			// may only narrow, never exclude exceptions). The outbox's
			// {subscriber}:{eventID} key dedupes a multi-edge session to
			// exactly ONE record per transition.
			if cls.askKind != "" {
				// The epic's gaps question: the epic's edges and the
				// containing project's — the instrument row's own (rare)
				// edges are engine machinery, not the question's home.
				m.mintFanOut(ctx, scope, evt, epicEdges, in, true)
				m.mintFanOut(ctx, scope, evt, projectEdges, in, true)
			} else {
				m.mintFanOut(ctx, scope, evt, direct, in, true)
				containing := append(append([]board.SubscriptionEdge{}, epicEdges...), projectEdges...)
				m.mintFanOut(ctx, scope, evt, containing, in, true)
			}
		} else {
			// "done wakes you only on the thing you subscribed to":
			// terminals and interference are LOCAL — the direct edges
			// only, and the events filter applies (the one legitimate
			// narrowing). The epic's completed terminal is the exception's
			// mirror image: it reaches the containing project's edges on
			// the flip's own arm (evaluateFlips).
			m.mintFanOut(ctx, scope, evt, direct, in, false)
		}
	}

	if cls.dropEdges {
		if n, err := m.db.DeleteEntityEdges(ctx, cls.entityID); err != nil {
			boardSubHandleFailures.Add(1)
			m.logger.Warn("board sub matcher: entity-deleted edge drop failed",
				"eventID", evt.ID, "entity", cls.entityID, "error", err.Error())
		} else if n > 0 {
			boardSubTerminalSwept.Add(n)
		}
	}
	if cls.terminal {
		// §8 order: the wakes were minted ABOVE; the delete lands now —
		// a redelivered terminal event finds no edges (and the mint
		// dedup holds) and no-ops. Only the ENTITY'S OWN edges die: the
		// containing epic's/project's edges survive every terminal (they
		// watch the entity, not the story).
		if n, err := m.db.DeleteEntityEdges(ctx, cls.entityID); err != nil {
			boardSubHandleFailures.Add(1)
			m.logger.Warn("board sub matcher: terminal edge delete failed",
				"eventID", evt.ID, "entity", cls.entityID, "error", err.Error())
		} else if n > 0 {
			boardSubTerminalSwept.Add(n)
		}
	}

	// The derived flips: the epic's completed terminal (the consult's
	// epic edges — for an epic event those ARE the direct edges) and
	// the containing project's edges. The gate is ANY consult edge, not
	// just the epic's: an epic with zero subscribers inside a watched
	// project must still deliver its completed terminal to the
	// project's subscribers (the orchestrator shape — project-level
	// watch only; the epic id resolves off the row itself).
	if cls.flip && (len(epicEdges) > 0 || len(projectEdges) > 0) {
		if epicID, ok := m.flipEpicID(ctx, evt, cls, epicEdges); ok {
			m.evaluateFlips(ctx, evt, scope, epicID, epicEdges, projectEdges, actor)
		}
	}
	// The project status latch follows the lifecycle row (the next
	// lifecycle wake's honest from).
	if cls.kind == board.SubEntityProject && cls.statusTo != "" {
		_ = m.latches.SetProjectStatus(ctx, scope.workspaceID, cls.entityID, cls.statusTo)
	}
}

// handleManagerLane delivers a pressure notice to the workspace's
// manager lane: every project and epic edge in the workspace's
// projects, ONE wake per subscriber (deduped here; the outbox key
// dedupes a redelivery), filter-immune (a gate refusing every claim
// mint is not narrowable away).
func (m *boardSubscriptionMatcher) handleManagerLane(ctx context.Context, evt board.Event, cls boardWakeClass) {
	scope, err := m.db.ScopeForProject(ctx, evt.ProjectID)
	if err != nil {
		boardSubHandleFailures.Add(1)
		m.logger.Warn("board sub matcher: scope unresolved — this pressure notice's wake is dropped",
			"eventID", evt.ID, "project", evt.ProjectID, "error", err.Error())
		return
	}
	ws := cls.workspaceHint
	if ws == "" {
		ws = scope.workspaceID
	}
	edges, err := m.db.ManagerLaneEdges(ctx, ws)
	if err != nil {
		boardSubHandleFailures.Add(1)
		m.logger.Warn("board sub matcher: manager-lane consult failed — this pressure notice's wake is dropped",
			"eventID", evt.ID, "workspace", ws, "error", err.Error())
		return
	}
	seen := map[string]bool{}
	lane := make([]board.SubscriptionEdge, 0, len(edges))
	for _, e := range edges {
		if seen[e.Subscriber] {
			continue
		}
		seen[e.Subscriber] = true
		lane = append(lane, e)
	}
	if len(lane) == 0 {
		m.logger.Info("board sub matcher: pressure notice has no manager-lane subscriber (the engine's log line and board_health carry it)",
			"eventID", evt.ID, "workspace", ws)
		return
	}
	in := wakeMintInput{
		eventID:  evt.ID,
		event:    cls.event,
		kind:     cls.kind,
		entityID: cls.entityID,
		shortID:  m.shortIDFor(ctx, cls.kind, cls.entityID),
		to:       cls.to,
		actor:    parseBoardWakeActor(evt.Actor),
		detail:   wakeDetailOf(evt.Payload),
	}
	m.mintFanOut(ctx, scope, evt, lane, in, true)
}

// latchedFrom renders a lifecycle wake's from: the entity's latched
// last-known status, falling back to the action's canonical
// transition (the design's §5 table) when the latch was never
// observed.
func (m *boardSubscriptionMatcher) latchedFrom(ctx context.Context, cls boardWakeClass, workspaceID string, actor boardWakeActor) string {
	if cls.kind == board.SubEntityProject {
		status, err := m.latches.ProjectStatus(ctx, workspaceID, cls.entityID)
		if err != nil {
			m.logger.Warn("board sub matcher: project status latch read failed — canonical from used",
				"entity", cls.entityID, "error", err.Error())
		}
		if status != "" {
			return status
		}
		return boardSubCanonicalFrom[classifiedAction(cls)]
	}
	// Epic lifecycle: the epic-status latch (read-only here; the flip
	// evaluation below owns the write).
	latch, present, err := m.latches.Epic(ctx, workspaceID, cls.entityID)
	if err != nil {
		m.logger.Warn("board sub matcher: epic status latch read failed — canonical from used",
			"entity", cls.entityID, "error", err.Error())
	}
	if present && latch.Status != "" {
		return latch.Status
	}
	return boardSubCanonicalFrom[classifiedAction(cls)]
}

// classifiedAction recovers the action from the classification (the
// canonical-from map's key). The classification is derived FROM the
// action, so the inverse is total for lifecycle classes.
func classifiedAction(cls boardWakeClass) string {
	if cls.kind == board.SubEntityProject {
		switch cls.event {
		case board.SubEventPaused:
			return "pause_project"
		case board.SubEventResumed:
			return "resume_project"
		case board.SubEventArchived:
			return "archive_project"
		case board.SubEventUnarchived:
			return "unarchive_project"
		}
	}
	switch cls.event {
	case board.SubEventPaused:
		return "epic_pause"
	case board.SubEventResumed:
		return "epic_activate"
	case board.SubEventArchived:
		return "epic_archive"
	case board.SubEventUnarchived:
		return "epic_unarchive"
	}
	return ""
}

func pickLifecycleTo(cls boardWakeClass) string {
	if cls.statusTo != "" {
		return cls.statusTo
	}
	return cls.to
}

// shortIDFor resolves the entity's display address (the sentinel's
// entityId); an unresolved entity renders its canonical id (never
// empty — the wake must be addressable).
func (m *boardSubscriptionMatcher) shortIDFor(ctx context.Context, kind, entityID string) string {
	short, err := m.db.EntityShortID(ctx, kind, entityID)
	if err != nil || short == "" {
		return entityID
	}
	return short
}

// wakeMintInput is one wake's compose payload (shared by row events
// and derived flips).
type wakeMintInput struct {
	eventID  string
	event    string
	kind     string
	entityID string
	shortID  string
	from     string
	to       string
	actor    boardWakeActor
	detail   string
}

// wakeDetailOf is the payload's rendered detail line (optional): the
// writer owns the wording, the matcher copies it verbatim onto the
// mint (the D6 session-hung wake's session identity + hang metrics
// ride it — the subscriber body reads them without a board read).
func wakeDetailOf(payload []byte) string {
	var row struct {
		Detail string `json:"detail"`
	}
	if err := json.Unmarshal(payload, &row); err != nil {
		return ""
	}
	return row.Detail
}

// mintOne composes and mints ONE wake record (the outbox's
// single-insert Lua: deduped on {subscriber}:{eventID} across ALL
// statuses — a terminal record blocks re-mint). Shared by every
// fan-out arm (the direct/local arm and the exception's propagation
// arm — the mint body cannot drift between them).
func (m *boardSubscriptionMatcher) mintOne(ctx context.Context, scope boardBusScope, evt board.Event, e board.SubscriptionEdge, in wakeMintInput) (bool, error) {
	rec := boardsubwake.Record{
		Key:           boardsubwake.RecordKey(e.Subscriber, in.eventID),
		Subscriber:    e.Subscriber,
		EventID:       in.eventID,
		Event:         in.event,
		EntityKind:    in.kind,
		EntityID:      in.entityID,
		EntityShortID: in.shortID,
		From:          in.from,
		To:            in.to,
		ActorKind:     in.actor.Kind,
		ActorSession:  in.actor.Session,
		Detail:        in.detail,
		WorkspaceID:   scope.workspaceID,
		ProjectID:     evt.ProjectID,
		OwnerUserID:   scope.owner,
		Status:        boardsubwake.StatusPending,
		CreatedAt:     time.Now().UTC(),
	}
	return m.outbox.Mint(ctx, scope.workspaceID, rec)
}

// mintFanOut mints the wake for every edge that passes the gates:
// self-actor suppression (§8 — you know your own write), and — unless
// the wake is an EXCEPTION — the events filter (an empty set = the
// whole wake vocabulary). Exceptions bypass the filter entirely: the
// events parameter may narrow the wake set, never opt out of "failures
// and questions wake you wherever they happen". A session holding
// overlapping edges (the story AND its containing entities) dedupes at
// the outbox key to exactly ONE record per transition.
func (m *boardSubscriptionMatcher) mintFanOut(ctx context.Context, scope boardBusScope, evt board.Event, edges []board.SubscriptionEdge, in wakeMintInput, exception bool) {
	for _, e := range edges {
		if in.actor.Session != "" && in.actor.Session == e.Subscriber {
			boardSubSelfSuppressed.Add(1)
			continue // you know your own write (§8 rule 1)
		}
		if !exception && !e.WantsAny([]string{in.event}) {
			continue
		}
		created, err := m.mintOne(ctx, scope, evt, e, in)
		if err != nil {
			boardSubHandleFailures.Add(1)
			m.logger.Warn("board sub matcher: wake mint failed — this subscriber's wake is dropped",
				"eventID", in.eventID, "subscriber", e.Subscriber, "error", err.Error())
			continue
		}
		if created {
			boardSubWakeMinted.Add(1)
		} else {
			boardSubWakeMintDups.Add(1)
		}
	}
}

// flipEpicID resolves the epic whose flips this event drives. An
// epic-kind event IS the epic (its own status flip); a task event
// takes the consult's epic edges when they exist, else the gap shape
// — the containing project watched without the epic — resolves the
// epic from the row itself (EpicIDOfTask). ok=false: nothing to
// evaluate (no epic known — an epic-less task, or the resolution
// failed; the failure is loud, this event's flips are dropped).
func (m *boardSubscriptionMatcher) flipEpicID(ctx context.Context, evt board.Event, cls boardWakeClass, epicEdges []board.SubscriptionEdge) (string, bool) {
	if cls.kind == board.SubEntityEpic {
		return cls.entityID, true
	}
	if len(epicEdges) > 0 {
		return epicEdges[0].EntityID, true
	}
	if cls.kind != board.SubEntityTask {
		return "", false
	}
	epicID, err := m.db.EpicIDOfTask(ctx, cls.entityID)
	if err != nil {
		boardSubHandleFailures.Add(1)
		m.logger.Warn("board sub matcher: containing-epic resolution failed — this event's flips are dropped",
			"eventID", evt.ID, "entity", cls.entityID, "error", err.Error())
		return "", false
	}
	return epicID, epicID != ""
}

// evaluateFlips is the derived-flip arm (§5b): the epic's CURRENT
// state (one indexed read: status + the wrapup.go drain predicate,
// kind='story' only) against the Redis latch — fire on the LATCH FLIP
// ONLY. The completed flip is TERMINAL for the epic: mint to the epic's
// subscribers AND the containing project's subscribers (the acceptance
// contract's explicit rule — the ONE terminal visible above its own
// edge), then delete the epic's edges (the project's edges survive:
// they watch the project, not the epic). The drained flip is RETIRED
// as a wake (2026-12-13: drained is progress — the wrap-up machinery
// owns convergence; the completed terminal carries the human-relevant
// moment); the latch still tracks it as the completed flip's state
// input. The latch's re-arm (false) lets a gap-filed re-drain fire
// again under its own trigger's id.
func (m *boardSubscriptionMatcher) evaluateFlips(ctx context.Context, evt board.Event, scope boardBusScope, epicID string, epicEdges, projectEdges []board.SubscriptionEdge, actor boardWakeActor) {
	state, err := m.db.EpicFlipState(ctx, epicID)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return
		}
		// The epic row is gone (deleted between the consult and now —
		// the delete event's own drop arm handles the edges): nothing
		// to evaluate.
		boardSubHandleFailures.Add(1)
		m.logger.Warn("board sub matcher: flip state unreadable — this event's flips are dropped",
			"eventID", evt.ID, "epic", epicID, "error", err.Error())
		return
	}
	// ONE atomic compare-and-set advances the latch to the observed
	// state and reports the flips THIS caller won (the multi-replica
	// posture: two API replicas draining near-simultaneous triggers
	// for the same epic — the read-modify-write shape could let both
	// mint under distinct flip ids; the CAS winner is the only minter).
	verdict, err := m.latches.CASEpic(ctx, scope.workspaceID, epicID, epicFlipLatch{
		Drained:   state.Drained,
		Completed: state.Status == board.EpicCompleted,
		Status:    state.Status,
	})
	if err != nil {
		boardSubHandleFailures.Add(1)
		m.logger.Warn("board sub matcher: latch cas failed — this event's flips are dropped",
			"eventID", evt.ID, "epic", epicID, "error", err.Error())
		return
	}
	if verdict.Initialized {
		// Never observed: the CAS initialized from the CURRENT state,
		// no fire (a latch that was never observed cannot attest a
		// transition — the boot/subscribe posture, applied lazily).
		return
	}

	// epic drained — the flip is tracked, the wake is RETIRED (progress
	// never wakes; the completed terminal carries the signal).
	if verdict.WonDrained {
		boardSubFlipFired.Add(1)
	}

	// epic completed — TERMINAL: mint to the epic's AND the containing
	// project's subscribers, then delete the epic's edges. The events
	// filter applies on both (a terminal is filterable — unlike
	// exceptions); the wake carries the epic's identity everywhere.
	if verdict.WonCompleted {
		in := wakeMintInput{
			eventID:  flipEventID(evt.ID, "epic_completed"),
			event:    board.SubEventCompleted,
			kind:     board.SubEntityEpic,
			entityID: epicID,
			shortID:  m.shortIDFor(ctx, board.SubEntityEpic, epicID),
			from:     verdict.PriorStatus,
			to:       board.SubEventCompleted,
			actor:    actor,
		}
		m.mintFanOut(ctx, scope, evt, epicEdges, in, false)
		m.mintFanOut(ctx, scope, evt, projectEdges, in, false)
		boardSubFlipFired.Add(1)
		if n, err := m.db.DeleteEntityEdges(ctx, epicID); err != nil {
			boardSubHandleFailures.Add(1)
			m.logger.Warn("board sub matcher: completed-flip edge delete failed",
				"eventID", evt.ID, "epic", epicID, "error", err.Error())
		} else if n > 0 {
			boardSubTerminalSwept.Add(n)
		}
	}
}

// flipEventID renders the derived flip's deterministic id (§5b): the
// triggering event id makes it unique per episode and identical
// across redeliveries — a re-drain after a gap-filed story or an ack
// has a different trigger, so a new, legitimate wake.
func flipEventID(triggeringEventID, flip string) string {
	return "flip:" + triggeringEventID + ":" + flip
}

// ReconcileLatches is the BOOT reconciliation (§5b): initialize
// missing latches from the entities' current state — init-if-absent
// only, never clobbering a live latch. A restart with Redis intact
// changes nothing (no re-fire); a flip that landed while the matcher
// was down stays unlatched-false and fires on the next trigger event
// (not swallowed); Redis data loss re-initializes (no spurious fire).
func (m *boardSubscriptionMatcher) ReconcileLatches(ctx context.Context) error {
	entities, err := m.db.DistinctFlipEntities(ctx)
	if err != nil {
		return err
	}
	inited := 0
	for _, ent := range entities {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		switch ent.Kind {
		case board.SubEntityEpic:
			state, err := m.db.EpicFlipState(ctx, ent.EntityID)
			if err != nil {
				m.logger.Warn("board sub matcher: boot reconcile — epic state unreadable",
					"epic", ent.EntityID, "error", err.Error())
				continue
			}
			ok, err := m.latches.InitEpicIfAbsent(ctx, ent.WorkspaceID, ent.EntityID, epicFlipLatch{
				Drained: state.Drained, Completed: state.Status == board.EpicCompleted, Status: state.Status,
			})
			if err != nil {
				m.logger.Warn("board sub matcher: boot reconcile — epic latch init failed",
					"epic", ent.EntityID, "error", err.Error())
				continue
			}
			if ok {
				inited++
			}
		case board.SubEntityProject:
			status, err := m.db.ProjectStatusOf(ctx, ent.EntityID)
			if err != nil {
				m.logger.Warn("board sub matcher: boot reconcile — project state unreadable",
					"project", ent.EntityID, "error", err.Error())
				continue
			}
			ok, err := m.latches.InitProjectStatusIfAbsent(ctx, ent.WorkspaceID, ent.EntityID, status)
			if err != nil {
				m.logger.Warn("board sub matcher: boot reconcile — project latch init failed",
					"project", ent.EntityID, "error", err.Error())
				continue
			}
			if ok {
				inited++
			}
		}
	}
	if inited > 0 {
		m.logger.Info("board sub matcher: boot latch reconciliation initialized missing latches", "count", inited)
	}
	return nil
}
