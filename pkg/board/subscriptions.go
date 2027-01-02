// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// subscriptions.go — design 0076 §4/§5: the board-entity subscription
// REGISTRY (migration 000065). One row per (entity, subscriber) edge of
// the bipartite session→entity wake graph: story/epic/project watch
// edges with a per-kind closed event vocabulary, mirrored from 0071's
// session-watch registry (upsert-on-re-subscribe, phrases never stored
// — the addressing surface resolves them, the #1816 discipline).
//
// This store is the matcher's consult (one indexed read over
// entity_id; no edges ⇒ no enqueue) and the lifecycle writer (terminal
// transitions DELETE the entity's edges after the wake mint; the
// dead-subscriber drop deletes the subscriber's every edge; the lazy
// sweep drops orphans). Pending wakes live in Redis (boardsubwake —
// the #2152 asknotify pattern), never here.

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Subscription entity kinds — the REST wire terms (the board's
// established wire term for story is task; the MCP layer accepts
// 'story' and maps it).
const (
	SubEntityTask    = "task"
	SubEntityEpic    = "epic"
	SubEntityProject = "project"
)

// Subscription event names — the ONE wake-set vocabulary (the
// 2026-12-13 owner design session's replacement of the per-kind closed
// sets): "Failures and questions wake you wherever they happen; done
// wakes you only on the thing you subscribed to." Exceptions (failed,
// question, gaps, generation_unhealthy, session_hung) propagate upward
// through every containing entity and can never be excluded by the
// events filter; terminals (done, completed) are local to the
// subscribed entity; interference (paused/resumed/archived/unarchived)
// fires at the entity's own edge. stage_changed and drained are RETIRED
// as wake events — progress never wakes (the recorded rationale:
// in_review entries, new-story filings, event-wait declarations and
// stage moves are progress the subscriber does not need a turn for).
const (
	SubEventFailed   = "failed"   // exception: a story's failure (every terminus) or cooldown entry
	SubEventQuestion = "question" // exception: a story parked on a user-wait (wait_on=user ONLY)
	SubEventGaps     = "gaps"     // exception: an epic's wrap-up verdict recorded gaps (the epic asking)
	// SubEventGenerationUnhealthy: the escalation-park wake (2026-12-13
	// provider-exhaustion incident) — the breaker's ESCALATE policy's
	// audit event, the exception class (persistent exhaustion is a
	// failure wherever it happens; the story identity rides the mint).
	// The self-healing cooldown blip publishes but the matcher classifies
	// it unread (never a wake).
	SubEventGenerationUnhealthy = "generation_unhealthy"
	// SubEventSessionHung: the D6 hang's manager wake (2026-12-14
	// incident) — the proxy sweep's unattended-escalation rode
	// notify-only log lines for 2.5h while the orchestrator received
	// zero wakes; the sweep's session_hung audit event wakes the
	// claim's story subscribers AND the containing entities' subscribers
	// (the exception class's propagation) with the session identity and
	// the hang metrics on the payload.
	SubEventSessionHung = "session_hung"
	SubEventDone        = "done"       // terminal: the subscribed story landed done
	SubEventCompleted   = "completed"  // terminal: the subscribed epic/project completed
	SubEventPaused      = "paused"     // interference: another session paused the watched entity
	SubEventResumed     = "resumed"    // interference: another session resumed the watched entity
	SubEventArchived    = "archived"   // interference: another session archived the watched entity
	SubEventUnarchived  = "unarchived" // interference: another session unarchived the watched entity
	// SubEventBackpressureStarted / SubEventBackpressureCleared: the
	// board backpressure state's DEBOUNCED transitions on the watched
	// project's target workspace (pressure_state.go, 2026-12-27) — the
	// claims are gated / the gate reopened. Project watches only;
	// local + filterable (an advisory, not an exception: nothing about
	// a story failed, and the clear is announced too).
	SubEventBackpressureStarted = "backpressure_started"
	SubEventBackpressureCleared = "backpressure_cleared"
	// SubEventBackpressureContinuing (2027-01-02): the pressure
	// notice's repeat — the gate is STILL deferring (at most one per
	// PressureNoticeRepeat). Since the 2027-01-02 fix the three
	// backpressure wakes ride the pressure_notice event
	// (pressure_notice.go) to the workspace's MANAGER LANE — every
	// project AND epic edge in the workspace's projects — and are
	// filter-immune there: a gate that refuses every claim mint is not
	// an advisory a done-only epic watch may narrow away.
	SubEventBackpressureContinuing = "backpressure_continuing"
)

// SubscriptionBackpressureEvent reports whether an event name is one
// of the pressure notice's wakes (filter-immune on the manager lane).
func SubscriptionBackpressureEvent(name string) bool {
	return name == SubEventBackpressureStarted || name == SubEventBackpressureContinuing || name == SubEventBackpressureCleared
}

// SubscriptionTerminalEvent reports whether an event name is one of the
// terminal arms (the matcher's wake-then-unsubscribe discipline; a failed
// story, a done story, a completed epic and an archived project have
// nothing left to watch). Questions are NOT terminal — the story keeps
// living behind its answer, so its edges survive the wake.
func SubscriptionTerminalEvent(name string) bool {
	return name == SubEventDone || name == SubEventFailed || name == SubEventCompleted || name == SubEventArchived
}

// SubscriptionExceptionEvent reports whether an event name is one of the
// exception class — the propagation arms. Exceptions wake every
// containing entity's subscribers and are NEVER excludable by the events
// filter (the charter: the filter may only narrow the wake set, never
// opt out of exceptions). generation_unhealthy (the breaker's ESCALATE
// park) and session_hung (the D6 hang's manager wake) joined the class
// on main after the amendment: a problem you must act on wakes you
// wherever it happens.
func SubscriptionExceptionEvent(name string) bool {
	return name == SubEventFailed || name == SubEventQuestion || name == SubEventGaps ||
		name == SubEventGenerationUnhealthy || name == SubEventSessionHung
}

// subscriptionEventVocabulary is the per-kind admission set for the
// events filter (0071's closed-vocabulary discipline — loud, never
// silent coercion). The wake vocabulary is ONE set across kinds; the
// admission set is what an edge of that kind can actually receive: a
// story edge sees its own failed/question/done plus the two breaker
// exceptions (generation_unhealthy, session_hung); an epic edge
// additionally sees its own gaps and lifecycle interference; a project
// edge additionally sees gaps and the epic-completed terminal (both
// propagate from contained epics). Exceptions never need naming — they
// arrive on every edge, filter-immune. An EMPTY events array means all
// events for the kind.
var subscriptionEventVocabulary = map[string][]string{
	SubEntityTask:    {SubEventFailed, SubEventQuestion, SubEventDone, SubEventGenerationUnhealthy, SubEventSessionHung},
	SubEntityEpic:    {SubEventFailed, SubEventQuestion, SubEventGaps, SubEventCompleted, SubEventPaused, SubEventResumed, SubEventArchived, SubEventUnarchived, SubEventBackpressureStarted, SubEventBackpressureContinuing, SubEventBackpressureCleared},
	SubEntityProject: {SubEventFailed, SubEventQuestion, SubEventGaps, SubEventCompleted, SubEventPaused, SubEventResumed, SubEventArchived, SubEventUnarchived, SubEventBackpressureStarted, SubEventBackpressureContinuing, SubEventBackpressureCleared},
}

// SubscriptionEventVocabulary renders the closed vocabulary for one
// entity kind (admission's loud-refusal text; "" for an unknown kind).
func SubscriptionEventVocabulary(kind string) []string {
	out, ok := subscriptionEventVocabulary[kind]
	if !ok {
		return nil
	}
	return append([]string{}, out...)
}

// subscriptionCap is the per-entity subscriber cap (0071's storm
// backstop, mirrored): ≤ 32 subscribers per entity.
const subscriptionCap = 32

// Guard codes for the subscription registry (additive).
const (
	GuardEntityTerminal   = "entity_terminal"   // subscribing to a terminalized entity
	GuardSubscriptionCap  = "subscription_cap"  // > 32 subscribers on one entity
	GuardSubscriptionKind = "subscription_kind" // unknown entity kind
	// GuardSubscriberSubtask: a subtask-session subscriber refuses
	// loudly (0071 §7 mirrored — subtasks return synchronously to their
	// parent and never take wake-up turns).
	GuardSubscriberSubtask = "subscriber_subtask"
)

// SubscriptionRow is one registry edge (mirrors 0071's SubscriptionRow
// shape: broadcaster→entity, subscriber, events set, created_at).
type SubscriptionRow struct {
	ID         string    `json:"id"`
	ProjectID  string    `json:"project_id"`
	EntityKind string    `json:"entity_kind"`
	EntityID   string    `json:"entity_id"`
	Subscriber string    `json:"subscriber"`
	Events     []string  `json:"events"`
	CreatedAt  time.Time `json:"created_at"`
}

// SubscriptionEdge is the matcher's consult view of one row (the
// minimum the wake fan-out needs; the row's display fields never
// cross this seam).
type SubscriptionEdge struct {
	EntityID   string
	EntityKind string
	Subscriber string
	Events     []string
}

// WantsEvent reports whether the edge subscribes to the named event
// (an empty events set = the whole kind vocabulary).
func (e SubscriptionEdge) WantsEvent(name string) bool {
	return e.WantsAny([]string{name})
}

// WantsAny reports whether the edge subscribes to any of the named
// events (an empty events set = the whole wake vocabulary). The
// matcher's filter — applied to terminal and interference wakes only:
// exceptions (failed/question/gaps) bypass it entirely (the events
// parameter may narrow the wake set, never opt out of exceptions).
func (e SubscriptionEdge) WantsAny(names []string) bool {
	if len(e.Events) == 0 {
		return true
	}
	for _, want := range names {
		for _, ev := range e.Events {
			if ev == want {
				return true
			}
		}
	}
	return false
}

// SubscriptionStore is the registry's data access (pkg/workflows
// shape: constructed once at boot, safe for concurrent use). It rides
// the board's own Store for entity resolution (uuid or short id, the
// #1663 near-miss machinery → did-you-mean).
type SubscriptionStore struct {
	store *Store
	pool  *pgxpool.Pool
	// onSubscribe is the post-commit hook (app-wired: design 0076 §5b's
	// subscribe-time flip-latch initialization — a subscriber's
	// expectation is "wake me on the NEXT transition", so the latch
	// must snapshot the entity's state AT ADMISSION; without it the
	// first flip after a fresh subscription would be swallowed by the
	// lazy initialize). Best-effort by contract: a hook failure warns
	// and the lazy evaluation covers it.
	onSubscribe func(ctx context.Context, row *SubscriptionRow)
}

// NewSubscriptionStore constructs the registry store over the board
// pool.
func NewSubscriptionStore(pool *pgxpool.Pool) *SubscriptionStore {
	return &SubscriptionStore{store: NewStore(pool), pool: pool}
}

// SetSubscribeObserver installs the post-subscribe hook (called after
// a successful Subscribe commit; never blocks the admission — the
// caller owns the timeout).
func (s *SubscriptionStore) SetSubscribeObserver(fn func(ctx context.Context, row *SubscriptionRow)) {
	s.onSubscribe = fn
}

// SubscribeInput is the admission payload (entity typed, canonical or
// short id — resolution is the store's; subscriber is the canonical
// raw harness session id, resolved by the caller's identity surface).
type SubscribeInput struct {
	EntityKind string
	EntityID   string
	Subscriber string
	Events     []string
}

// ValidateSubscriptionEvents refuses any event outside the kind's
// closed vocabulary (0071's closed-vocabulary discipline — loud, never
// silent coercion). An empty set is the all-events default.
func ValidateSubscriptionEvents(kind string, events []string) error {
	vocab, ok := subscriptionEventVocabulary[kind]
	if !ok {
		return &GuardError{Code: GuardSubscriptionKind, Detail: fmt.Sprintf("entity kind %q is not one of task|epic|project", kind)}
	}
	allowed := map[string]bool{}
	for _, ev := range vocab {
		allowed[ev] = true
	}
	for _, ev := range events {
		if !allowed[ev] {
			return &GuardError{Code: GuardInput, Detail: fmt.Sprintf("event %q is not in the %s subscription vocabulary (%s)", ev, kind, strings.Join(vocab, ", "))}
		}
	}
	return nil
}

// subscribeEntity is the resolved entity the admission guards read.
type subscribeEntity struct {
	id       string
	project  string
	shortID  string
	terminal string // "" when live; else the terminal reason
}

// SubscriptionScope is the SURFACED arms' admission/read perimeter
// (design 0076 §9): the user-level REST surface (R7 — the caller's own
// boards) or the pod's workspace (the internal automation seam). The
// zero value is the matcher/worker posture — no perimeter, the whole
// registry (the wake machinery is global by construction; only the
// addressed surfaces carry a perimeter).
type SubscriptionScope struct {
	UserID      string // the /me surface: the acting user's boards
	WorkspaceID string // the internal seam: the pod's workspace
}

// resolveSubscribeEntity resolves the entity by kind and canonical-or-
// short id and renders its terminal classification (§4: a story
// done/failed, an epic completed, a project archived is terminal —
// there is nothing left to watch). A foreign-workspace entity is a
// 404 (workspace scoping is every manager tool's posture — the caller
// binds the workspace before the store sees the call).
func (s *SubscriptionStore) resolveSubscribeEntity(ctx context.Context, in SubscribeInput) (*subscribeEntity, error) {
	q := s.store.Pool()
	switch in.EntityKind {
	case SubEntityTask:
		t, err := s.store.resolveTask(ctx, q, "", in.EntityID)
		if err != nil {
			return nil, err
		}
		e := &subscribeEntity{id: t.ID, project: t.ProjectID, shortID: t.ShortID}
		switch t.Stage {
		case StageDone:
			e.terminal = "story is done"
		case StageFailed:
			e.terminal = "story is failed"
		}
		return e, nil
	case SubEntityEpic:
		e, err := s.store.resolveEpic(ctx, q, "", in.EntityID)
		if err != nil {
			return nil, err
		}
		out := &subscribeEntity{id: e.ID, project: e.ProjectID, shortID: e.ShortID}
		if e.Status == EpicCompleted {
			out.terminal = "epic is completed"
		}
		return out, nil
	case SubEntityProject:
		p, err := s.store.resolveProject(ctx, q, "", in.EntityID)
		if err != nil {
			return nil, err
		}
		out := &subscribeEntity{id: p.ID, project: p.ID, shortID: p.ShortID}
		if p.Status == ProjectArchived {
			out.terminal = "project is archived"
		}
		return out, nil
	default:
		return nil, &GuardError{Code: GuardSubscriptionKind, Detail: fmt.Sprintf("entity kind %q is not one of task|epic|project", in.EntityKind)}
	}
}

// SubscribeEntityInfo is the resolved entity's admission facts — the
// surfacing seam between resolution and admission: the surfaces
// resolve the entity FIRST (its workspace scopes the subscriber's
// session_index consult, #1816), then admit. Terminal carries §4's
// classification ("" live).
type SubscribeEntityInfo struct {
	Kind        string
	EntityID    string
	ShortID     string
	ProjectID   string
	WorkspaceID string
	Terminal    string
}

// ResolveSubscribeEntity resolves the entity by kind and canonical-or-
// short id (the #1663 near-miss machinery → did-you-mean) and enforces
// the scope perimeter: a foreign entity renders the SAME plain 404 a
// miss renders — never disclosed, never suggested across the boundary
// (the read perimeter's rule, ownerProject's posture). The zero scope
// skips the perimeter (the matcher's global posture). Terminal carries
// §4's classification (story done/failed, epic completed, project
// archived — the admission re-refuses it; resolution here only reads).
func (s *SubscriptionStore) ResolveSubscribeEntity(ctx context.Context, kind, idOrShort string, scope SubscriptionScope) (*SubscribeEntityInfo, error) {
	ent, err := s.resolveSubscribeEntity(ctx, SubscribeInput{EntityKind: kind, EntityID: strings.TrimSpace(idOrShort)})
	if err != nil {
		return nil, err
	}
	// The entity's workspace (the subscriber consult's scope) — read
	// with the perimeter in ONE statement.
	q := `SELECT target_workspace_id::text FROM projects WHERE id=$1`
	args := []any{ent.project}
	if scope.UserID != "" {
		q = `SELECT target_workspace_id::text FROM projects WHERE id=$1 AND user_id=$2`
		args = append(args, scope.UserID)
	} else if scope.WorkspaceID != "" {
		q = `SELECT target_workspace_id::text FROM projects WHERE id=$1 AND target_workspace_id=$2`
		args = append(args, scope.WorkspaceID)
	}
	var ws string
	if err := s.pool.QueryRow(ctx, q, args...).Scan(&ws); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			// The entity resolves but sits OUTSIDE the perimeter — the
			// plain 404 a miss renders, no suggestions (never disclosed).
			return nil, &NotFoundError{Item: kind, Identifier: strings.TrimSpace(idOrShort)}
		}
		return nil, err
	}
	return &SubscribeEntityInfo{
		Kind: kind, EntityID: ent.id, ShortID: ent.shortID,
		ProjectID: ent.project, WorkspaceID: ws, Terminal: ent.terminal,
	}, nil
}

// Subscribe admits (or re-admits) one edge. Guards (§4): entity exists
// (uuid or short id, did-you-mean), entity not terminal, vocabulary
// closed, cap ≤ 32, idempotent upsert — a re-subscribe updates the
// events set and returns the same row. Subscriber liveness and the
// subtask exclusion are the IDENTITY surface's guards (the #2258 seam
// attests the caller; subtask sessions never take wake-up turns) —
// they run at admission in the tools, not here.
func (s *SubscriptionStore) Subscribe(ctx context.Context, in SubscribeInput) (*SubscriptionRow, error) {
	ent, err := s.resolveSubscribeEntity(ctx, in)
	if err != nil {
		return nil, err
	}
	return s.SubscribeEntity(ctx, in, &SubscribeEntityInfo{
		Kind: in.EntityKind, EntityID: ent.id, ShortID: ent.shortID,
		ProjectID: ent.project, Terminal: ent.terminal,
	})
}

// SubscribeEntity admits one edge onto a RESOLVED entity (the §4
// guards: terminal refusal, closed vocabulary, cap, idempotent
// upsert) — the surfacing arms' admission leg, taking the facts
// ResolveSubscribeEntity read so the entity resolves exactly once
// per admission. The zero-Workspace info (the unscoped Subscribe
// path) skips nothing: the guards are the same either way.
func (s *SubscriptionStore) SubscribeEntity(ctx context.Context, in SubscribeInput, info *SubscribeEntityInfo) (*SubscriptionRow, error) {
	if strings.TrimSpace(in.Subscriber) == "" {
		return nil, &GuardError{Code: GuardInput, Detail: "subscriber session id is required"}
	}
	if err := ValidateSubscriptionEvents(in.EntityKind, in.Events); err != nil {
		return nil, err
	}
	if info == nil {
		return nil, &GuardError{Code: GuardInput, Detail: "resolved entity is required"}
	}
	if info.Terminal != "" {
		return nil, &GuardError{Code: GuardEntityTerminal, Detail: fmt.Sprintf("cannot subscribe: %s (%s %s)", info.Terminal, in.EntityKind, info.ShortID)}
	}
	ent := &subscribeEntity{id: info.EntityID, project: info.ProjectID, shortID: info.ShortID}
	events := in.Events
	if events == nil {
		events = []string{}
	}
	// The admission (cap + upsert) runs under a per-entity advisory
	// xact lock in ONE transaction: the count-then-insert is TOCTOU
	// under concurrent admissions — two replicas' final-slot
	// subscribers can both read n=31 and both insert (the unique key
	// bounds identity only), overshooting the storm backstop. The
	// lock serializes admissions per entity so the cap sees every
	// committed predecessor; an EXISTING subscriber re-subscribing at
	// or over the cap stays the idempotent upsert (never a refusal).
	// Same discipline as replaceBoardConfigDefaults' per-scope lock.
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "board_subscriptions:"+ent.id); err != nil {
		return nil, err
	}
	// The cap counts DISTINCT subscribers (the unique key collapses
	// re-subscribes; only a NEW subscriber can breach the cap).
	var n int
	if err := tx.QueryRow(ctx,
		`SELECT count(*) FROM board_subscriptions WHERE entity_id=$1`, ent.id).Scan(&n); err != nil {
		return nil, err
	}
	if n >= subscriptionCap {
		var existing bool
		if err := tx.QueryRow(ctx,
			`SELECT EXISTS(SELECT 1 FROM board_subscriptions WHERE entity_id=$1 AND subscriber=$2)`,
			ent.id, in.Subscriber).Scan(&existing); err != nil {
			return nil, err
		}
		if !existing {
			return nil, &GuardError{Code: GuardSubscriptionCap, Detail: fmt.Sprintf("entity %s already has %d subscribers (cap %d)", ent.shortID, n, subscriptionCap)}
		}
	}
	row, err := s.scanRow(tx.QueryRow(ctx, `
		INSERT INTO board_subscriptions (project_id, entity_kind, entity_id, subscriber, events)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (entity_id, subscriber) DO UPDATE SET events = EXCLUDED.events
		RETURNING id, project_id, entity_kind, entity_id, subscriber, events, created_at`,
		ent.project, in.EntityKind, ent.id, in.Subscriber, events))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	if s.onSubscribe != nil {
		s.onSubscribe(ctx, row)
	}
	return row, nil
}

// Unsubscribe removes one edge — idempotent: an absent edge is a
// no-op success (removed=false), the unsubscribe_session contract.
func (s *SubscriptionStore) Unsubscribe(ctx context.Context, entityKind, entityID, subscriber string) (bool, error) {
	if strings.TrimSpace(subscriber) == "" {
		return false, &GuardError{Code: GuardInput, Detail: "subscriber session id is required"}
	}
	resolved := strings.TrimSpace(entityID)
	switch entityKind {
	case SubEntityTask, SubEntityEpic, SubEntityProject:
	default:
		return false, &GuardError{Code: GuardSubscriptionKind, Detail: fmt.Sprintf("entity kind %q is not one of task|epic|project", entityKind)}
	}
	// Canonicalize a short id (uuid passes through) — an unresolvable
	// id is already unsubscribed (idempotent miss).
	if !isCanonicalUUID(resolved) {
		ent, err := s.resolveSubscribeEntity(ctx, SubscribeInput{EntityKind: entityKind, EntityID: resolved})
		if err != nil {
			var nf *NotFoundError
			if errors.As(err, &nf) {
				return false, nil
			}
			return false, err
		}
		resolved = ent.id
	}
	tag, err := s.pool.Exec(ctx,
		`DELETE FROM board_subscriptions WHERE entity_id=$1 AND subscriber=$2`,
		resolved, subscriber)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// SubscriptionsOf lists one subscriber's outbound edges (the
// list_subscriptions surface), oldest first.
func (s *SubscriptionStore) SubscriptionsOf(ctx context.Context, subscriber string) ([]SubscriptionRow, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, project_id, entity_kind, entity_id, subscriber, events, created_at
		FROM board_subscriptions WHERE subscriber=$1
		ORDER BY created_at, id`, subscriber)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only sweep
	return s.scanRows(rows)
}

// SubscriptionView is one SURFACED edge: the registry row with the
// entity's display address (short id) rendered at read — phrases
// never stored, resolved at the addressing surface, rendered here
// (the #1816 discipline). The subscriber phrase renders at the
// handler (the session_index consult is workspace-scoped, which the
// row alone does not know).
type SubscriptionView struct {
	SubscriptionRow
	ShortID string `json:"short_id"`
}

// subscriptionViewSelect is the surfaced reads' projection: the row
// plus the entity's short id resolved per kind (a LEFT JOIN per table
// keyed on entity_kind — one statement, no per-row consults).
const subscriptionViewSelect = `
	SELECT s.id, s.project_id, s.entity_kind, s.entity_id, s.subscriber, s.events, s.created_at,
	       COALESCE(t.short_id, e.short_id, p.short_id, '')
	FROM board_subscriptions s
	LEFT JOIN tasks t    ON s.entity_kind = 'task'    AND t.id = s.entity_id
	LEFT JOIN epics e    ON s.entity_kind = 'epic'    AND e.id = s.entity_id
	LEFT JOIN projects p ON s.entity_kind = 'project' AND p.id = s.entity_id`

// SubscriptionsOfScoped lists one subscriber's outbound edges within
// the scope (the surfaced list: that session's board edges), oldest
// first, display addresses rendered.
func (s *SubscriptionStore) SubscriptionsOfScoped(ctx context.Context, subscriber string, scope SubscriptionScope) ([]SubscriptionView, error) {
	if strings.TrimSpace(subscriber) == "" {
		return nil, &GuardError{Code: GuardInput, Detail: "subscriber session id is required"}
	}
	q := subscriptionViewSelect + " WHERE s.subscriber=$1"
	args := []any{subscriber}
	if scope.UserID != "" {
		q += ` AND EXISTS (SELECT 1 FROM projects pp WHERE pp.id = s.project_id AND pp.user_id = $2)`
		args = append(args, scope.UserID)
	} else if scope.WorkspaceID != "" {
		q += ` AND EXISTS (SELECT 1 FROM projects pp WHERE pp.id = s.project_id AND pp.target_workspace_id = $2)`
		args = append(args, scope.WorkspaceID)
	}
	q += " ORDER BY s.created_at, s.id"
	return s.scanViews(s.pool.Query(ctx, q, args...))
}

// SubscriptionsForUser lists EVERY edge the user's boards carry (the
// user-level view, R7 — the /me surface's session-agnostic listing),
// oldest first, display addresses rendered.
func (s *SubscriptionStore) SubscriptionsForUser(ctx context.Context, userID string) ([]SubscriptionView, error) {
	if strings.TrimSpace(userID) == "" {
		return nil, &GuardError{Code: GuardInput, Detail: "user id is required"}
	}
	q := subscriptionViewSelect + `
		JOIN projects pp ON pp.id = s.project_id AND pp.user_id = $1
		ORDER BY s.created_at, s.id`
	return s.scanViews(s.pool.Query(ctx, q, userID))
}

func (s *SubscriptionStore) scanViews(rows pgx.Rows, qerr error) ([]SubscriptionView, error) {
	if qerr != nil {
		return nil, qerr
	}
	defer rows.Close() //nolint:errcheck // read-only sweep
	out := []SubscriptionView{}
	for rows.Next() {
		var v SubscriptionView
		if err := rows.Scan(&v.ID, &v.ProjectID, &v.EntityKind, &v.EntityID, &v.Subscriber, &v.Events, &v.CreatedAt, &v.ShortID); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out, nil
}

// UnsubscribeScoped removes one edge within the scope — idempotent
// (absent or FOREIGN edge ⇒ false, never an error): a foreign entity
// is the same absent edge the perimeter never disclosed (the read
// rule holds on the write side — an un-subscribe probes nothing
// across the boundary).
func (s *SubscriptionStore) UnsubscribeScoped(ctx context.Context, entityKind, entityID, subscriber string, scope SubscriptionScope) (bool, error) {
	resolved := strings.TrimSpace(entityID)
	if strings.TrimSpace(subscriber) == "" {
		return false, &GuardError{Code: GuardInput, Detail: "subscriber session id is required"}
	}
	if !isCanonicalUUID(resolved) {
		info, err := s.ResolveSubscribeEntity(ctx, entityKind, resolved, scope)
		if err != nil {
			var nf *NotFoundError
			if errors.As(err, &nf) {
				return false, nil // unresolvable = already unsubscribed (idempotent miss)
			}
			return false, err
		}
		resolved = info.EntityID
	}
	q := `DELETE FROM board_subscriptions WHERE entity_id=$1 AND subscriber=$2`
	args := []any{resolved, subscriber}
	if scope.UserID != "" {
		q += ` AND EXISTS (SELECT 1 FROM projects pp WHERE pp.id = board_subscriptions.project_id AND pp.user_id = $3)`
		args = append(args, scope.UserID)
	} else if scope.WorkspaceID != "" {
		q += ` AND EXISTS (SELECT 1 FROM projects pp WHERE pp.id = board_subscriptions.project_id AND pp.target_workspace_id = $3)`
		args = append(args, scope.WorkspaceID)
	}
	tag, err := s.pool.Exec(ctx, q, args...)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// DeleteSubscriptionScoped removes one edge by ROW id within the
// scope — idempotent (absent or foreign row ⇒ false, never an error).
func (s *SubscriptionStore) DeleteSubscriptionScoped(ctx context.Context, subID string, scope SubscriptionScope) (bool, error) {
	if strings.TrimSpace(subID) == "" {
		return false, &GuardError{Code: GuardInput, Detail: "subscription id is required"}
	}
	q := `DELETE FROM board_subscriptions WHERE id=$1`
	args := []any{subID}
	if scope.UserID != "" {
		q += ` AND EXISTS (SELECT 1 FROM projects pp WHERE pp.id = board_subscriptions.project_id AND pp.user_id = $2)`
		args = append(args, scope.UserID)
	} else if scope.WorkspaceID != "" {
		q += ` AND EXISTS (SELECT 1 FROM projects pp WHERE pp.id = board_subscriptions.project_id AND pp.target_workspace_id = $2)`
		args = append(args, scope.WorkspaceID)
	}
	tag, err := s.pool.Exec(ctx, q, args...)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// SubscribersOfEntity lists one entity's edges (the registry read the
// surfaces and the cap share).
func (s *SubscriptionStore) SubscribersOfEntity(ctx context.Context, entityID string) ([]SubscriptionRow, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, project_id, entity_kind, entity_id, subscriber, events, created_at
		FROM board_subscriptions WHERE entity_id=$1
		ORDER BY created_at, id`, entityID)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only sweep
	return s.scanRows(rows)
}

// EdgesForEntity is the matcher's consult — ONE indexed read resolving
// the direct entity's edges, (for a task event) the parent epic's edges
// AND the containing project's edges: the derived flips fire to epic
// watchers, and exceptions propagate upward (the 2026-12-13 owner
// ruling — a story's failure or question must find every watch edge
// above it in the same read). The project arm resolves off the TASK row
// for a story event and off the EPIC row for an epic event (the epic's
// own gaps question and completed terminal reach project subscribers);
// it is inert for project events and unknown ids (both subqueries
// NULL). epicHint is the epic's canonical uuid when the caller already
// knows it (a delete_task payload's snapshot — the task row is gone
// post-commit); empty means resolve via the tasks table.
func (s *SubscriptionStore) EdgesForEntity(ctx context.Context, entityID, epicHint string) ([]SubscriptionEdge, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT entity_id, entity_kind, subscriber, events
		FROM board_subscriptions
		WHERE entity_id = $1::uuid
		   OR (entity_kind = 'epic' AND entity_id = COALESCE(
		         NULLIF($2, '')::uuid,
		         (SELECT t.epic_id FROM tasks t WHERE t.id = $1::uuid)))
		   OR (entity_kind = 'project' AND entity_id = COALESCE(
		         (SELECT t.project_id FROM tasks t WHERE t.id = $1::uuid),
		         (SELECT e.project_id FROM epics e WHERE e.id = $1::uuid)))`,
		entityID, epicHint)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only sweep
	out := []SubscriptionEdge{}
	for rows.Next() {
		var e SubscriptionEdge
		if err := rows.Scan(&e.EntityID, &e.EntityKind, &e.Subscriber, &e.Events); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ManagerLaneEdges resolves a workspace's MANAGER LANE for the pressure
// notice (pressure_notice.go, 2027-01-02): every project edge on a
// non-archived project targeting the workspace AND every epic edge on
// an epic inside one — the orchestrator's watch shape ("subscribe_board
// on each epic (or project)"). Story edges are deliberately excluded
// (a story watch is about that story, and workers' own edges live
// there). One indexed read; the matcher dedupes per subscriber.
func (s *SubscriptionStore) ManagerLaneEdges(ctx context.Context, workspaceID string) ([]SubscriptionEdge, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT bs.entity_id, bs.entity_kind, bs.subscriber, bs.events
		FROM board_subscriptions bs
		JOIN projects p ON p.id = bs.project_id
		WHERE p.target_workspace_id = $1::uuid
		  AND p.status <> 'archived'
		  AND bs.entity_kind IN ('project', 'epic')
		ORDER BY bs.created_at, bs.id`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only sweep
	out := []SubscriptionEdge{}
	for rows.Next() {
		var e SubscriptionEdge
		if err := rows.Scan(&e.EntityID, &e.EntityKind, &e.Subscriber, &e.Events); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// DeleteEntityEdges removes the entity's every edge — the terminal
// transition's post-mint cleanup (§8: mint the wake, THEN delete) and
// the entity-deletion drop (no wake, edges die with the row). Returns
// the number dropped.
func (s *SubscriptionStore) DeleteEntityEdges(ctx context.Context, entityID string) (int64, error) {
	tag, err := s.pool.Exec(ctx,
		`DELETE FROM board_subscriptions WHERE entity_id=$1`, entityID)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// DeleteSubscriberEdges removes the subscriber's EVERY board edge —
// the dead-subscriber drop (§8: a dead session takes no wake-up turns
// ever again; keeping its edges mints forever-doomed records).
// Returns the number dropped.
func (s *SubscriptionStore) DeleteSubscriberEdges(ctx context.Context, subscriber string) (int64, error) {
	tag, err := s.pool.Exec(ctx,
		`DELETE FROM board_subscriptions WHERE subscriber=$1`, subscriber)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// SweepOrphanEdges is the worker pass's lazy litter sweep: edges whose
// entity row is gone, whose entity is terminal (story done/failed,
// epic completed), or whose project is archived (archived projects
// stop ALL wakes — no writes can land, the edges can only ever mint
// doomed records). Entity deletion and the terminal arm already drop
// edges eagerly; this pass is the convergence backstop for anything
// that slipped between (a delete event lost to a full queue, a status
// flipped outside the matcher's vocabulary). Returns the number
// dropped.
func (s *SubscriptionStore) SweepOrphanEdges(ctx context.Context) (int64, error) {
	tag, err := s.pool.Exec(ctx, `
		DELETE FROM board_subscriptions s
		WHERE
		  (s.entity_kind = 'task' AND NOT EXISTS (
		     SELECT 1 FROM tasks t WHERE t.id = s.entity_id))
		  OR (s.entity_kind = 'task' AND EXISTS (
		     SELECT 1 FROM tasks t WHERE t.id = s.entity_id AND t.stage IN ('done','failed')))
		  OR (s.entity_kind = 'epic' AND NOT EXISTS (
		     SELECT 1 FROM epics e WHERE e.id = s.entity_id))
		  OR (s.entity_kind = 'epic' AND EXISTS (
		     SELECT 1 FROM epics e WHERE e.id = s.entity_id AND e.status = 'completed'))
		  OR (s.entity_kind = 'project' AND NOT EXISTS (
		     SELECT 1 FROM projects p WHERE p.id = s.entity_id))
		  OR (s.entity_kind = 'project' AND EXISTS (
		     SELECT 1 FROM projects p WHERE p.id = s.entity_id AND p.status = 'archived'))
		  OR EXISTS (
		     SELECT 1 FROM projects p WHERE p.id = s.project_id AND p.status = 'archived')`)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// FlipEntity is one distinct epic or project entity id carrying
// edges — the boot latch reconciliation's perimeter (the matcher
// initializes missing flip latches for exactly these). The WORKSPACE
// (the latch key's scope) resolves through the entity's project's
// target workspace; a NULL target discovers nothing.
type FlipEntity struct {
	Kind        string // 'epic' | 'project'
	EntityID    string
	WorkspaceID string
}

// DistinctFlipEntities lists distinct epics/projects with edges.
func (s *SubscriptionStore) DistinctFlipEntities(ctx context.Context) ([]FlipEntity, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT s.entity_kind, s.entity_id, COALESCE(p.target_workspace_id::text, '')
		FROM board_subscriptions s
		LEFT JOIN projects p ON p.id = s.project_id
		WHERE s.entity_kind IN ('epic','project')`)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only sweep
	out := []FlipEntity{}
	for rows.Next() {
		var e FlipEntity
		if err := rows.Scan(&e.Kind, &e.EntityID, &e.WorkspaceID); err != nil {
			return nil, err
		}
		if e.WorkspaceID != "" {
			out = append(out, e)
		}
	}
	return out, rows.Err()
}

// EpicFlipState is the epic's CURRENT derived-flip state (the matcher
// compares it against the Redis latch): the status (the completed
// flip's truth) and the drain predicate (wrapup.go's, kind='story'
// only — the design's §5 predicate).
type EpicFlipState struct {
	Status    string
	Drained   bool
	EpicID    string
	ShortID   string
	ProjectID string
}

// EpicIDOfTask resolves a task's containing epic — the matcher's flip
// arm gap shape (the consult resolved the containing project's edges
// but ZERO epic edges: an epic with no subscribers inside a watched
// project; the epic id must come from the row itself). Empty when the
// task carries no epic; a gone task row returns empty (nothing to
// evaluate).
func (s *SubscriptionStore) EpicIDOfTask(ctx context.Context, taskID string) (string, error) {
	var epic *string
	err := s.pool.QueryRow(ctx,
		`SELECT epic_id FROM tasks WHERE id=$1::uuid`, taskID).Scan(&epic)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil // the row is gone post-commit — nothing to evaluate
		}
		return "", err
	}
	if epic == nil {
		return "", nil // an epic-less task drives no epic flip
	}
	return *epic, nil
}

// EpicFlipState reads one epic's current status + drain predicate (one
// indexed read; ErrNoRows when the epic is gone — the caller's sweep
// arm handles it).
func (s *SubscriptionStore) EpicFlipState(ctx context.Context, epicID string) (EpicFlipState, error) {
	var e EpicFlipState
	err := s.pool.QueryRow(ctx, `
		SELECT e.id, e.short_id, e.project_id, e.status,
		       NOT EXISTS(SELECT 1 FROM tasks t
		                  WHERE t.epic_id = e.id AND t.kind = 'story' AND t.stage <> 'done')
		FROM epics e WHERE e.id = $1::uuid`, epicID).
		Scan(&e.EpicID, &e.ShortID, &e.ProjectID, &e.Status, &e.Drained)
	return e, err
}

// ProjectStatusOf reads one project's status (the project wake's
// from-latch reconciliation source).
func (s *SubscriptionStore) ProjectStatusOf(ctx context.Context, projectID string) (string, error) {
	var status string
	err := s.pool.QueryRow(ctx, `SELECT status FROM projects WHERE id=$1::uuid`, projectID).Scan(&status)
	return status, err
}

// EntityShortID resolves the entity's display address (the wake
// sentinel's entityId — the short id, the agent-facing address).
// Projects key on their own id; tasks/epics on their rows.
func (s *SubscriptionStore) EntityShortID(ctx context.Context, kind, entityID string) (string, error) {
	switch kind {
	case SubEntityTask:
		var short string
		err := s.pool.QueryRow(ctx, `SELECT COALESCE(short_id,'') FROM tasks WHERE id=$1::uuid`, entityID).Scan(&short)
		return short, err
	case SubEntityEpic:
		var short string
		err := s.pool.QueryRow(ctx, `SELECT COALESCE(short_id,'') FROM epics WHERE id=$1::uuid`, entityID).Scan(&short)
		return short, err
	case SubEntityProject:
		var short string
		err := s.pool.QueryRow(ctx, `SELECT COALESCE(short_id,'') FROM projects WHERE id=$1::uuid`, entityID).Scan(&short)
		return short, err
	default:
		return "", &GuardError{Code: GuardSubscriptionKind, Detail: fmt.Sprintf("entity kind %q is not one of task|epic|project", kind)}
	}
}

func (s *SubscriptionStore) scanRows(rows pgx.Rows) ([]SubscriptionRow, error) {
	out := []SubscriptionRow{}
	for rows.Next() {
		var r SubscriptionRow
		if err := rows.Scan(&r.ID, &r.ProjectID, &r.EntityKind, &r.EntityID, &r.Subscriber, &r.Events, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out, nil
}

func (s *SubscriptionStore) scanRow(row pgx.Row) (*SubscriptionRow, error) {
	var r SubscriptionRow
	if err := row.Scan(&r.ID, &r.ProjectID, &r.EntityKind, &r.EntityID, &r.Subscriber, &r.Events, &r.CreatedAt); err != nil {
		return nil, err
	}
	return &r, nil
}

// isCanonicalUUID reports whether the ref is a canonical uuid (the
// store's addressing floor — anything else resolves through the
// short-id machinery).
func isCanonicalUUID(ref string) bool {
	if len(ref) != 36 {
		return false
	}
	for i, c := range ref {
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
				return false
			}
		}
	}
	return true
}
