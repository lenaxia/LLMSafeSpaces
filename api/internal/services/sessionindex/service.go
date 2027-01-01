// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionindex

import (
	"container/list"
	"context"
	"errors"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/lenaxia/llmsafespaces/api/internal/interfaces"
	"github.com/lenaxia/llmsafespaces/api/internal/logger"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// DeletedSessionChecker reports whether a (workspace, session) pair is
// tombstoned — deleted recently enough that late-arriving writes must
// not re-mint its index row (#1901 item c). Satisfied in production by
// the wsstate store's IsSessionDeleted (in-memory same-replica, or the
// Redis-backed cluster-wide tombstone with its fail-closed outage
// policy: during a Redis outage the checker answers true and the
// drainer suppresses re-mints — data integrity over availability, the
// existing worklog-371 posture extended to the drain).
type DeletedSessionChecker func(ctx context.Context, workspaceID, sessionID string) bool

// sessionIndexEvents counts the write path's outcomes (#754 fold-in via
// #1340): queue drops were previously Warn-log-only — not queryable.
var sessionIndexEvents = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "session_index_events_total",
	Help: "Session-index write outcomes by kind (queued, applied, db_error, dropped_queue_full, drain_skip_tombstoned, register_skip_tombstoned).",
}, []string{"outcome"})

// reconcileOutcomes counts the convergence pass's dispositions (#1340):
// reaped (guard-admitted deletion), reap_vetoed_live (#1850 via #1865:
// the by-ID probe found the session alive — the list gap alone never
// reaps), reap_deferred_probe (#1850 via #1865: the probe was
// indeterminate — deferred, retried next pass), kept_for_operator
// (history-bearing absent — the triage guard held it), kept_spawn_window
// (#1850 via #1881: fresh count-zero rows sheltered by the reap grace —
// not history-bearing, a distinct population from kept_for_operator,
// split so the metric never conflates them), delete_failed,
// reaped_carrier (#1882 via #1901: the reaped row carried a
// CARRIER-class origin mark — kind='carrier', a platform-deleted
// routine ephemeral admitted past the history exception and the
// spawn-window grace; a carrier's absence is platform policy, not
// harness-list lag; preserved sessions' marks — kind='session' — can
// never reach this outcome); the count rebuild's count_pass_ran (the #1880 r2
// denominator — a pass whose count leg executed with a live
// present-set; sidebar traffic without it means the pass is never
// scheduled, the issue's third skip class), count_rebuilt /
// count_unchanged / count_walk_error plus the #1880 skip outcomes
// (count_skip_not_present — a count-zero row the harness LIST omits,
// the #1452 gap the rebuild cannot reach; count_skip_pass_no_list —
// the whole pass skipped on a list failure); the #1880 listing
// serve-through's listing_count_served / listing_count_unchanged /
// listing_count_persist_error / listing_count_cooldown, plus the
// listing-latency async redesign's listing_count_walk_error
// (transient walk failure — re-arms), listing_count_walk_miss
// (confirmed ErrSessionNotFound absence — feeds the retirement
// streak), listing_count_retired (a row past the streak, out of walk
// candidacy for the window), and listing_count_inflight (the row is
// already being walked by an earlier dispatched pass); and #1889 F3's
// reaped_with_phrase (a row deletion — ghost reap post-grace,
// read-path reap, or the platform delete-effects tail — that orphaned
// a MINTED phrase; the recurrence signal for the re-phrase defect
// class, visible in ops dashboards instead of reconstructable only
// from repro tables). Session anti-entropy S2 adds the pass triggers:
// pass_tick (a background-tick pass ran — the per-workspace tick for
// Active workspaces, independent of the sidebar), pass_gate (the
// creation gate's bounded synchronous pass ran at the top-level cap),
// and pass_skipped_in_flight (a trigger found another pass holding the
// workspace's pass lock and did not run); and S4's reaped_tombstoned (a
// row the pass hard-cleaned because its session carries a durable
// tombstone or a legacy death mark — no probe, no history guard).
// Session anti-entropy S3 adds reap_probe_budget_deferred (a reap
// candidate the pass's probe budget or probe deadline did not reach; it
// keeps its place at the head of the rotation) and reap_deferred_overdue
// (one per pass for every candidate still undecided after
// reconcileDeferAlertPasses passes: the
// LLMSafeSpacesSessionReconcileDeferredOverdue alert's input).
var reconcileOutcomes = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "session_index_reconcile_outcomes_total",
	Help: "Session-index reconciliation dispositions (reaped, reaped_tombstoned, reap_vetoed_live, reap_deferred_probe, kept_for_operator, kept_spawn_window, delete_failed, reaped_carrier, reaped_with_phrase, count_pass_ran, count_rebuilt, count_unchanged, count_walk_error, count_skip_not_present, count_skip_pass_no_list, listing_count_served, listing_count_unchanged, listing_count_walk_error, listing_count_walk_miss, listing_count_retired, listing_count_inflight, listing_count_persist_error, listing_count_cooldown, pass_tick, pass_gate, pass_skipped_in_flight, reap_probe_budget_deferred, reap_deferred_overdue).",
}, []string{"outcome"})

// ReconcileOutcome records one convergence disposition (handler-side).
func ReconcileOutcome(outcome string) {
	reconcileOutcomes.WithLabelValues(outcome).Inc()
}

// ReconcileOutcomeN records n occurrences of one disposition.
func ReconcileOutcomeN(outcome string, n int64) {
	if n > 0 {
		reconcileOutcomes.WithLabelValues(outcome).Add(float64(n))
	}
}

// EventOutcomeForTest reads a write-path outcome counter (test
// assertions).
func EventOutcomeForTest(outcome string) prometheus.Counter {
	return sessionIndexEvents.WithLabelValues(outcome)
}

// ReconcileOutcomeForTest reads a disposition counter (test assertions).
func ReconcileOutcomeForTest(outcome string) prometheus.Counter {
	return reconcileOutcomes.WithLabelValues(outcome)
}

// reconcileDeferredRows and reconcileOldestDeferredPasses are session
// anti-entropy S3's backlog gauges, per workspace: the reap candidates a
// pass left undecided (probe indeterminate, or not reached by the probe
// budget), and the longest consecutive-pass streak among them. They are
// the last observation of the replica that ran the workspace's most
// recent pass; read them with max by (workspace_id). A label is deleted
// when its backlog drains, when the workspace's index empties, and on
// every replica at the suspend/terminate cache invalidation, so the
// series count is bounded by the workspaces that currently have one. Alerts key on the outcome
// counters instead (additive across replicas).
var (
	reconcileDeferredRows = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "session_index_reconcile_deferred_rows",
		Help: "Session-index reap candidates left undecided by the workspace's last reconcile pass (probe indeterminate or budget-deferred).",
	}, []string{"workspace_id"})
	reconcileOldestDeferredPasses = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "session_index_reconcile_oldest_deferred_passes",
		Help: "The longest run of consecutive reconcile passes any undecided reap candidate of the workspace has waited.",
	}, []string{"workspace_id"})
)

// ReconcileBacklog publishes a workspace's undecided-candidate backlog
// after a pass. A zero backlog deletes the workspace's series.
func ReconcileBacklog(workspaceID string, deferred, oldestPasses int) {
	if deferred == 0 {
		reconcileDeferredRows.DeleteLabelValues(workspaceID)
		reconcileOldestDeferredPasses.DeleteLabelValues(workspaceID)
		return
	}
	reconcileDeferredRows.WithLabelValues(workspaceID).Set(float64(deferred))
	reconcileOldestDeferredPasses.WithLabelValues(workspaceID).Set(float64(oldestPasses))
}

// ReconcileBacklogCollectorsForTest exposes the backlog gauge vectors so
// tests can assert a workspace's series was withdrawn (reading a label
// through WithLabelValues would re-create it).
func ReconcileBacklogCollectorsForTest() []prometheus.Collector {
	return []prometheus.Collector{reconcileDeferredRows, reconcileOldestDeferredPasses}
}

// ReconcileBacklogForTest reads a workspace's backlog gauges.
func ReconcileBacklogForTest(workspaceID string) (deferred, oldestPasses prometheus.Gauge) {
	return reconcileDeferredRows.WithLabelValues(workspaceID), reconcileOldestDeferredPasses.WithLabelValues(workspaceID)
}

// Service manages the session_index table with non-blocking writes.
type Service struct {
	db     interfaces.DatabaseService
	logger *logger.Logger
	queue  chan recordEvent
	closeC chan struct{}
	wg     sync.WaitGroup

	// registerLRU is the known-registered (workspace, session) cache
	// (design 0066 §4.2): the hot per-event paths call
	// Create or Observe; after first sight the pair is
	// LRU-resident and the seam costs one map lookup. Bounded; a miss
	// is never a correctness event (registration is idempotent).
	registerMu  sync.Mutex
	registerLRU *list.List // front = most recent
	registerMap map[string]*list.Element
	registerCap int

	// deletedChecker is the #1901 item-c tombstone consult for the
	// drain: a queued RecordMessage event whose session was deleted
	// between enqueue and drain must not re-mint the row (the #1850
	// phrase-bearing INSERT leg births a fresh visible ghost). Nil (or
	// never set) disables the consult — pre-#1901 drain semantics.
	deletedChecker DeletedSessionChecker

	// The ID1 adopter (adopter.go): observed ids with no row wait here
	// for one by-id harness probe; only a live verdict Creates the row.
	adoptProbe AdoptProbe
	adoptQ     chan adoptJob
	adoptMu    sync.Mutex
	adoptSeen  map[string]time.Time
}

// registeredPair is one LRU entry.
type registeredPair struct {
	key     string
	shortID string
}

// registerLRUCap bounds the known-registered set. Far above any sane
// workspace's live-session cardinality; small enough that the memory
// is noise.
const registerLRUCap = 8192

func (s *Service) knownRegistered(workspaceID, sessionID string) (string, bool) {
	key := workspaceID + "\x00" + sessionID
	s.registerMu.Lock()
	defer s.registerMu.Unlock()
	if el, ok := s.registerMap[key]; ok {
		s.registerLRU.MoveToFront(el)
		return el.Value.(*registeredPair).shortID, true
	}
	return "", false
}

func (s *Service) markRegistered(workspaceID, sessionID, shortID string) {
	key := workspaceID + "\x00" + sessionID
	s.registerMu.Lock()
	defer s.registerMu.Unlock()
	if s.registerMap == nil {
		s.registerMap = map[string]*list.Element{}
		s.registerLRU = list.New()
		s.registerCap = registerLRUCap
	}
	if el, ok := s.registerMap[key]; ok {
		el.Value.(*registeredPair).shortID = shortID
		s.registerLRU.MoveToFront(el)
		return
	}
	el := s.registerLRU.PushFront(&registeredPair{key: key, shortID: shortID})
	s.registerMap[key] = el
	for s.registerLRU.Len() > s.registerCap {
		oldest := s.registerLRU.Back()
		if oldest == nil {
			break
		}
		s.registerLRU.Remove(oldest)
		delete(s.registerMap, oldest.Value.(*registeredPair).key)
	}
}

// forgetRegistered evicts (workspace, session) pairs from the
// known-registered LRU (S4: on delete — a cached pair would otherwise
// answer Create or Observe with a phrase while no row exists).
func (s *Service) forgetRegistered(workspaceID string, sessionIDs ...string) {
	s.registerMu.Lock()
	defer s.registerMu.Unlock()
	for _, sessionID := range sessionIDs {
		key := workspaceID + "\x00" + sessionID
		if el, ok := s.registerMap[key]; ok {
			s.registerLRU.Remove(el)
			delete(s.registerMap, key)
		}
	}
}

// ResolveShortID is the #1817 piece-3 READ-ONLY seam: it returns the
// short id a session is registered to WITHOUT minting a new row (unlike
// Create and Observe, which reach the DB). It consults only the
// known-registered LRU (no DB write, no DB read). Today's caller is the
// delete tail, which resolves the phrase BEFORE TombstoneSession evicts
// the LRU (a minting translate there would try to re-register the
// deleted session, and the `deleted` clear would carry a new phrase the
// frontend does not recognize). Returns
// "" when unknown (the clear then passes the harness id through — never
// worse; the frontend removes the session by identity either way).
func (s *Service) ResolveShortID(workspaceID, sessionID string) string {
	if s.db == nil || workspaceID == "" || sessionID == "" {
		return ""
	}
	if shortID, ok := s.knownRegistered(workspaceID, sessionID); ok {
		return shortID
	}
	return ""
}

// Create is the registry's ONE row birth (session anti-entropy ID1;
// design 0066 §4.2's registration seam): every session_index row is born
// here, and only for a session the harness is known to hold —
// birth.Evidence names how that was established, and a birth without it
// answers types.ErrNoExistenceEvidence before any write. The birth
// statement is tombstone-gated (S4: types.ErrSessionTombstoned) and
// carries the parent link, so a subagent row is never top-level for even
// one write (S7's birth half). Idempotent: re-creating returns the
// surviving short id. The LRU makes the steady state a map lookup.
func (s *Service) Create(ctx context.Context, workspaceID, sessionID string, birth types.SessionBirth) (string, error) {
	if s.db == nil || workspaceID == "" || sessionID == "" {
		return "", types.ErrInvalidInput
	}
	if !birth.Evidence.Valid() {
		registryCreates.WithLabelValues("no_evidence", originLabel(birth.Origin)).Inc()
		return "", types.ErrNoExistenceEvidence
	}
	if birth.Parent == "" {
		// A parented birth always reaches the statement: the row may
		// pre-date its parent link (the LRU cannot know).
		if shortID, ok := s.knownRegistered(workspaceID, sessionID); ok {
			return shortID, nil
		}
	}
	regCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	shortID, err := s.db.EnsureSessionRegistered(regCtx, workspaceID, sessionID, birth)
	if errors.Is(err, types.ErrSessionTombstoned) {
		// S4: a deleted session is never re-created — the expected
		// answer for a late creator, not a degraded seam.
		sessionIndexEvents.WithLabelValues("register_skip_tombstoned").Inc()
		registryCreates.WithLabelValues("tombstoned", originLabel(birth.Origin)).Inc()
		return "", err
	}
	if err != nil {
		registryCreates.WithLabelValues("error", originLabel(birth.Origin)).Inc()
		if s.logger != nil {
			s.logger.Warn("session registry: create failed",
				"workspaceID", workspaceID, "sessionID", sessionID, "evidence", string(birth.Evidence),
				"origin", birth.Origin, "fireID", birth.FireID, "error", err.Error())
		}
		return "", err
	}
	registryCreates.WithLabelValues(string(birth.Evidence), originLabel(birth.Origin)).Inc()
	s.markRegistered(workspaceID, sessionID, shortID)
	return shortID, nil
}

// Observe is the registry's update-only identity read (ID1): the short
// id of the session's EXISTING row (filling a NULL one in place, the
// rollout backfill), never a new row. An id with no row and no
// tombstone is queued for the adopter — which probes the harness by id
// and Creates the row, with its parent, only on a live verdict — and
// answers "" (callers degrade exactly as on a failed registration). A
// tombstoned id answers "".
func (s *Service) Observe(ctx context.Context, workspaceID, sessionID string) string {
	if s.db == nil || workspaceID == "" || sessionID == "" {
		return ""
	}
	if shortID, ok := s.knownRegistered(workspaceID, sessionID); ok {
		return shortID
	}
	obsCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	shortID, err := s.db.EnsureSessionPhrase(obsCtx, workspaceID, sessionID)
	if err != nil {
		s.observeMiss(workspaceID, sessionID, adoptHint{}, err)
		return ""
	}
	s.markRegistered(workspaceID, sessionID, shortID)
	return shortID
}

// KnownShortID is Observe WITHOUT the adopter side effect: the phrase of
// an existing row (filling a NULL one in place), "" for anything else —
// an unknown id is NOT queued. The phrase-only output scrub uses it for
// values whose session-ness is uncertain (a generic "id" holding a
// dashless UUID may be any entity's id), so a non-session value never
// triggers a harness probe.
func (s *Service) KnownShortID(ctx context.Context, workspaceID, sessionID string) string {
	if s.db == nil || workspaceID == "" || sessionID == "" {
		return ""
	}
	if shortID, ok := s.knownRegistered(workspaceID, sessionID); ok {
		return shortID
	}
	kctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	shortID, err := s.db.EnsureSessionPhrase(kctx, workspaceID, sessionID)
	if err != nil {
		return ""
	}
	s.markRegistered(workspaceID, sessionID, shortID)
	return shortID
}

// Reap is the reconciler's state transition for a session whose by-id
// probe answered definitively gone (ID1): the durable tombstone for that
// one session and the removal of its row, in one statement, then the
// register-LRU eviction. The obligation behind AE_SessionRuntime's
// ExternalAuthDelete = FALSE: every harness-side death the identity
// reconciler confirms reaches the runtime plane as a tombstone, never as
// a silently missing row.
func (s *Service) Reap(ctx context.Context, workspaceID, sessionID string) error {
	if err := s.db.TombstoneSessionRow(ctx, workspaceID, sessionID); err != nil {
		return err
	}
	s.forgetRegistered(workspaceID, sessionID)
	return nil
}

// observeMiss routes an Observe-leg refusal: an unknown id is queued for
// the adopter (never minted); a tombstoned id and a DB fault are counted.
func (s *Service) observeMiss(workspaceID, sessionID string, hint adoptHint, err error) {
	switch {
	case errors.Is(err, types.ErrSessionUnknown):
		sessionIndexEvents.WithLabelValues("observe_unknown").Inc()
		s.enqueueAdopt(workspaceID, sessionID, hint)
	case errors.Is(err, types.ErrSessionTombstoned):
		sessionIndexEvents.WithLabelValues("observe_skip_tombstoned").Inc()
	default:
		sessionIndexEvents.WithLabelValues("observe_error").Inc()
		if s.logger != nil {
			s.logger.Warn("session registry: observe failed",
				"workspaceID", workspaceID, "sessionID", sessionID, "error", err.Error())
		}
	}
}

// observed classifies an Observe field write's error for the caller:
// unknown ids are queued for the adopter; the error is returned as is.
func (s *Service) observed(workspaceID, sessionID string, hint adoptHint, err error) error {
	if err != nil {
		s.observeMiss(workspaceID, sessionID, hint, err)
	}
	return err
}

type recordEvent struct {
	workspaceID string
	sessionID   string
	title       string
	at          time.Time
}

// New creates a new SessionIndexService.
func New(db interfaces.DatabaseService, log *logger.Logger) *Service {
	return &Service{
		db:        db,
		logger:    log,
		queue:     make(chan recordEvent, 1024),
		closeC:    make(chan struct{}),
		adoptQ:    make(chan adoptJob, adoptQueueCap),
		adoptSeen: map[string]time.Time{},
	}
}

// Start begins the background drainer goroutine.
func (s *Service) Start() error {
	s.wg.Add(1)
	go s.drain()
	if s.adoptProbe != nil {
		s.wg.Add(1)
		go s.adopt()
	}
	if s.logger != nil {
		s.logger.Info("SessionIndexService started")
	}
	return nil
}

// Stop signals the drainer to stop and waits for it to finish.
func (s *Service) Stop() error {
	close(s.closeC)
	s.wg.Wait()
	if s.logger != nil {
		s.logger.Info("SessionIndexService stopped")
	}
	return nil
}

// SetDeletedSessionChecker wires the #1901 item-c drain-time tombstone
// consult. Nil (or never called) disables it — the drainer keeps its
// pre-#1901 apply-unconditionally semantics. Must be called before
// Start (the drainer reads the field unsynchronized).
func (s *Service) SetDeletedSessionChecker(c DeletedSessionChecker) {
	s.deletedChecker = c
}

// RecordMessage is non-blocking: pushes to a bounded channel.
// If the channel is full, the oldest event is dropped.
func (s *Service) RecordMessage(workspaceID, sessionID, title string, at time.Time) {
	sessionIndexEvents.WithLabelValues("queued").Inc()
	select {
	case s.queue <- recordEvent{workspaceID: workspaceID, sessionID: sessionID, title: title, at: at}:
	default:
		if s.logger != nil {
			s.logger.Warn("session_index: channel full, dropping oldest event",
				"workspaceID", workspaceID, "sessionID", sessionID,
				"queueSize", len(s.queue))
		}
		select {
		case <-s.queue:
		default:
		}
		sessionIndexEvents.WithLabelValues("dropped_queue_full").Inc()
		s.queue <- recordEvent{workspaceID: workspaceID, sessionID: sessionID, title: title, at: at}
	}
}

// ListByWorkspace returns the workspace's complete session listing
// (#1886): message-recency head, created_at DESC through the #1880
// NULL-key pool, session_id as the total-order tiebreaker — no row
// cap, so live unarchived sessions survive past any row count.
func (s *Service) ListByWorkspace(ctx context.Context, workspaceID string) ([]types.SessionListItem, error) {
	return s.db.ListSessionIndex(ctx, workspaceID)
}

// CountTopLevelSessions is the top-level quota's count source (the
// owner's 2026-12-21 ruling): every non-deleted TOP-LEVEL index row —
// active AND archived counted, the children, workers and preserved
// routine/workflow sessions excluded (their own caps, S8).
func (s *Service) CountTopLevelSessions(ctx context.Context, workspaceID string) (int, error) {
	return s.db.CountTopLevelSessions(ctx, workspaceID)
}

// DeleteByWorkspace removes all session index entries for a workspace.
func (s *Service) DeleteByWorkspace(ctx context.Context, workspaceID string) error {
	return s.db.DeleteSessionIndex(ctx, workspaceID)
}

// TombstoneSession is the S4 delete commit point: the durable
// session_tombstones rows for the session + descendants and the removal
// of their index rows, in one transaction; then the register LRU forgets
// the tombstoned ids, so this replica's Create and Observe stop answering a
// phrase for a dead session. A nil return means the tombstone is
// durable.
func (s *Service) TombstoneSession(ctx context.Context, workspaceID, sessionID string) error {
	ids, err := s.db.TombstoneSessionTree(ctx, workspaceID, sessionID)
	if err != nil {
		return err
	}
	s.forgetRegistered(workspaceID, append(ids, sessionID)...)
	return nil
}

// CleanTombstoned hard-cleans the workspace's tombstoned (and legacy
// death-marked) index rows — the reconcile pass's S4 step. Returns the
// number of rows removed.
func (s *Service) CleanTombstoned(ctx context.Context, workspaceID string) (int64, error) {
	return s.db.CleanTombstonedSessionRows(ctx, workspaceID)
}

// UpsertTitle updates just the title for an existing session row
// (update-only Observe leg, ID1).
func (s *Service) UpsertTitle(ctx context.Context, workspaceID, sessionID, title string) error {
	return s.observed(workspaceID, sessionID, adoptHint{title: title},
		s.db.UpsertSessionTitle(ctx, workspaceID, sessionID, title))
}

// RebuildMessageCount sets a session's message_count absolutely from the
// harness-walked ground truth (#1481) — the reconcile-side repair for
// the incremental path's duplicate-event double-count. The DB-level
// DISTINCT guard keeps converged workspaces write-free.
func (s *Service) RebuildMessageCount(ctx context.Context, workspaceID, sessionID string, count int) error {
	return s.observed(workspaceID, sessionID, adoptHint{},
		s.db.UpsertSessionMessageCount(ctx, workspaceID, sessionID, count))
}

// UpsertParent records the parent session of a (sub)session. Used by the
// proxy to mirror opencode's session.parentID into the sidebar's
// session_index so the sidebar can render hierarchy without round-tripping
// the agent. Empty parentID is allowed (top-level session) but uncommon —
// callers typically only invoke this when they have observed a non-empty
// parentID on a session.
func (s *Service) UpsertParent(ctx context.Context, workspaceID, sessionID, parentID string) error {
	return s.observed(workspaceID, sessionID, adoptHint{parent: parentID},
		s.db.UpsertSessionParent(ctx, workspaceID, sessionID, parentID))
}

// UpsertContextUsed persists the prompt token count from the most recent LLM
// step for this session. Called synchronously from the proxy's onRawEvent
// handler on every adapter-declared usage event. Low frequency (at most
// once per LLM call), so a direct synchronous write is appropriate.
func (s *Service) UpsertContextUsed(ctx context.Context, workspaceID, sessionID string, contextUsed int64) error {
	return s.observed(workspaceID, sessionID, adoptHint{},
		s.db.UpsertSessionContextUsed(ctx, workspaceID, sessionID, contextUsed))
}

// UpdateLastSeen stamps last_seen_at on an existing row (PUT
// /sessions/:id/seen; update-only, ID1).
func (s *Service) UpdateLastSeen(ctx context.Context, workspaceID, sessionID string) error {
	return s.observed(workspaceID, sessionID, adoptHint{},
		s.db.UpdateSessionLastSeen(ctx, workspaceID, sessionID))
}

// SetArchived flips the platform-level archived marker (#1627). The
// marker is llmsafespaces-only: nothing inside the agent changes.
func (s *Service) SetArchived(ctx context.Context, workspaceID, sessionID string, archived bool) error {
	return s.db.SetSessionArchivedStatus(ctx, workspaceID, sessionID, archived)
}

// IsArchived reports the platform-level archived marker. Absent index
// rows read as not-archived (see the DB layer).
func (s *Service) IsArchived(ctx context.Context, workspaceID, sessionID string) (bool, error) {
	return s.db.IsSessionArchived(ctx, workspaceID, sessionID)
}

// PlanReconciliation is the #1340 convergence decision (S5b): given the
// index's session IDs, a harness-list provider, and the previous
// consecutive-miss counters, it returns which rows to DELETE now and the
// next counters. Pure — orchestration (adapter call, counter storage,
// deletion) lives with the proxy handler; this function IS the
// invariant:
//
//   - harness present → keep, counter cleared
//   - harness absent  → counter+1; removal at threshold consecutive
//     misses (N=2 survives one mid-restart snapshot miss)
//   - harness call error → keep everything, counters frozen (an
//     unreachable pod is NOT evidence of deletion)
//   - counters for rows no longer indexed are dropped (bounded state)
//
// The lister returning an error models the entire check failing: no
// session is treated as absent on a failed check.
//
// ReapGuard is the #1340 triage safety rule: auto-deletion only removes
// rows the guard admits (message_count == 0 — the never-persisted /
// probe-shell class). Rows the harness reports gone but that carry
// message history are returned as keptForOperator instead: a vanished
// session WITH history may indicate a harness store reset, so the row
// is surfaced (the orchestration layer records the
// session_index_reconcile_outcomes_total metric + a Warn log) rather
// than silently destroyed. threshold <= 1 removes on the first absence;
// callers pass 2. keptForOperator rows carry no miss counter here —
// the orchestration layer pins theirs at the threshold so the signal
// repeats consistently.
func PlanReconciliation(indexRows []types.SessionListItem, harnessList func() (map[string]bool, error), prevMiss map[string]int, threshold int, reap ReapGuard) (remove, keptForOperator []string, nextMiss map[string]int) {
	nextMiss = map[string]int{}
	present, err := harnessList()
	if err != nil {
		// Keyed by InternalID like every other path below: a minted
		// row's ID is the phrase — carrying miss counters under the
		// phrase would drop them on a transient list error and delay
		// reap convergence (found by the #1756 post-union verify).
		for _, r := range indexRows {
			if n, ok := prevMiss[r.InternalID]; ok {
				nextMiss[r.InternalID] = n
			}
		}
		return nil, nil, nextMiss
	}
	for _, row := range indexRows {
		if present[row.InternalID] {
			continue
		}
		n := prevMiss[row.InternalID] + 1
		if n < threshold {
			nextMiss[row.InternalID] = n
			continue
		}
		if reap(row) {
			remove = append(remove, row.InternalID)
			continue
		}
		keptForOperator = append(keptForOperator, row.InternalID)
	}
	return remove, keptForOperator, nextMiss
}

// ReapGuard admits an index row for auto-deletion. The default guard
// (#1340 triage): only rows with no message history (message_count == 0).
type ReapGuard func(types.SessionListItem) bool

// reapGraceWindow is the #1850 spawn-window protection: a row younger
// than this is never reaped, even at message_count == 0. A freshly
// created create_session worker keeps count 0 through its whole first
// turn (the prompt delivery is a pod-local POST the API never sees),
// so without the grace two harness-list misses inside that window
// reaped the LIVE row and orphaned the phrase minted at creation —
// the re-phrase defect's five reproductions. Aged count-zero rows
// keep the #1340 ghost-hygiene verdict (they converge one grace
// period later; stillborn rows are the accepted, documented cost).
const reapGraceWindow = 15 * time.Minute

// CountServeEligible is the #1880 listing serve-through gate: whether
// this row's message_count is KNOWN-untrustworthy on the platform side
// and therefore worth one bounded harness count walk on the listing
// read path. The drift signature is "never counted OR never
// message-timestamped" — the class whose message stream never
// traversed the API proxy (board/dispatch-spawned sessions: pod-local
// prompt delivery, no SSE subscriber), which the incremental
// RecordMessage path cannot see and the reconcile rebuild cannot
// reach (its candidates are present[]-derived; these rows are exactly
// the #1452 list-invisible live sessions). The age gate shares the
// reap grace window: a fresh spawn's 0 is legitimate inside the window
// (#1881's belt owns it), and archived rows never spend walk budget.
// The signature deliberately stays hot AFTER a serve-through persist
// (the rebuild seam writes message_count but not last_message_at), so
// a growing never-traversed session keeps converging on the listing.
func CountServeEligible(row types.SessionListItem) bool {
	if row.Archived {
		return false
	}
	if row.CreatedAt != nil && time.Since(*row.CreatedAt) < reapGraceWindow {
		return false
	}
	return row.MessageCount == 0 || row.LastMessageAt == nil
}

// DefaultReapGuard is the message_count == 0 safety guard, extended
// by the #1850 spawn-window grace: a count-zero row inside
// reapGraceWindow of its creation is NOT admitted (a fresh session is
// not a ghost — harness-list lag must never orphan a minted phrase).
// Rows without creation-time information keep the pre-#1850 verdict.
func DefaultReapGuard(row types.SessionListItem) bool {
	if row.MessageCount == 0 {
		if row.CreatedAt != nil && time.Since(*row.CreatedAt) < reapGraceWindow {
			return false
		}
		return true
	}
	return false
}

func (s *Service) drain() {
	defer s.wg.Done()
	for {
		select {
		case ev := <-s.queue:
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if s.tombstoned(ctx, ev) {
				cancel()
				continue
			}
			if err := s.db.UpsertSessionMessage(ctx, ev.workspaceID, ev.sessionID, ev.at); errors.Is(err, types.ErrSessionTombstoned) {
				// S4: the durable tombstone refused the late write (the
				// wsstate consult above expires after 30 minutes).
				sessionIndexEvents.WithLabelValues("drain_skip_tombstoned").Inc()
			} else if errors.Is(err, types.ErrSessionUnknown) {
				// ID1: a message for a session with no row is never a
				// birth — the adopter probes it and Creates the row.
				sessionIndexEvents.WithLabelValues("drain_skip_unknown").Inc()
				s.enqueueAdopt(ev.workspaceID, ev.sessionID, adoptHint{title: ev.title})
			} else if err != nil {
				sessionIndexEvents.WithLabelValues("db_error").Inc()
				if s.logger != nil {
					s.logger.Error("session index upsert failed", err)
				}
			} else {
				sessionIndexEvents.WithLabelValues("applied").Inc()
			}
			cancel()
		case <-s.closeC:
			// Drain remaining
			for len(s.queue) > 0 {
				ev := <-s.queue
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				if s.tombstoned(ctx, ev) {
					cancel()
					continue
				}
				if err := s.db.UpsertSessionMessage(ctx, ev.workspaceID, ev.sessionID, ev.at); errors.Is(err, types.ErrSessionTombstoned) {
					sessionIndexEvents.WithLabelValues("drain_skip_tombstoned").Inc()
				} else if errors.Is(err, types.ErrSessionUnknown) {
					sessionIndexEvents.WithLabelValues("drain_skip_unknown").Inc()
				} else if err != nil {
					if s.logger != nil {
						s.logger.Warn("Failed to flush session message on shutdown", "error", err, "workspaceID", ev.workspaceID, "sessionID", ev.sessionID)
					}
				}
				cancel()
			}
			return
		}
	}
}

// tombstoned is the #1901 item-c drain-time consult: a queued event
// whose session the platform deleted between enqueue and drain must be
// DROPPED, not applied — UpsertSessionMessage is row-creating with a
// #1850 phrase-bearing INSERT leg, so applying it re-mints a fresh
// VISIBLE row under a new phrase (deleted_at NULL: the durable death
// mark died with the hard-deleted row; message_count ≥ 1 →
// DefaultReapGuard refuses → the kept_for_operator ghost of #1882, at
// drain-race rate). The skip is a queryable outcome, never silent. A
// nil checker (unwired construction) keeps the pre-#1901
// apply-unconditionally semantics.
func (s *Service) tombstoned(ctx context.Context, ev recordEvent) bool {
	if s.deletedChecker == nil || !s.deletedChecker(ctx, ev.workspaceID, ev.sessionID) {
		return false
	}
	sessionIndexEvents.WithLabelValues("drain_skip_tombstoned").Inc()
	return true
}
