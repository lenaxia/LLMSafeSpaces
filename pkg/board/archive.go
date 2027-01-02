// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// archive.go — #2265 M1 (design 0076 §3): terminal stories drain their
// sessions out of the re-attachable pool. The incident's accumulation
// half (94 processes, 37 GB) lived exactly here: every claim mints a
// FRESH session (R9) and nothing ever archived a finished worker — the
// board, the only thing that knows a worker's work is over, never said
// so, and any send to a non-archived id re-attaches it as a live child.
//
// The trigger lives in the stage-write's post-commit carrier (the nudge
// — r1-C5: side effects observe DURABLE terminal state, never a
// rolled-back one); the reconciler's RC6 sweep is the convergence
// backstop for every writer and every crash. The verb itself is a SEAM
// (SessionArchiver, nil = inert — today's semantics byte-identical):
// the app wires it in-process to the platform archive (session index
// marker → SSE session.status frame → the pod-side release leg).
//
// The census is the whole safety argument (§3.2): a candidate archives
// ONLY when it holds NO other live claim — a session that worked
// multiple stories archives when its LAST story closes (tasks IS the
// bookkeeping; no per-session state), and a reviewer/implementer
// holding another claim survives. One rule, zero special cases.

import (
	"context"
	"log/slog"
)

// SessionArchiver executes one platform session-archive (design 0076
// §3.3: the marker write, the SSE frame, and the pod-side release leg
// live app-side — the board stays ownership-agnostic and pool-bound).
// Best-effort by contract: an error is logged loudly and leaves the row
// for the RC6 sweep (idempotent end-to-end). Nil = the seam is severed
// — today's semantics (sessions accumulate; the born-red pin's red arm).
type SessionArchiver func(ctx context.Context, workspaceID, sessionID, taskShortID, reason string) error

// WithSessionArchiver installs the M1 archive seam on the Service (and
// thereby on a Reconciler built over the same options — RC6 consults
// the same field).
func WithSessionArchiver(a SessionArchiver) Option {
	return func(s *Service) { s.archiver = a }
}

// Archive reasons (the audit event's payload + the app verb's label).
const (
	// ArchiveReasonDone: the story reached done (the worker — and on a
	// review row, the reviewer — finished).
	ArchiveReasonDone = "story_done"
	// ArchiveReasonFailed: the story failed terminally (rearm mints a
	// fresh worker; the failed episode's session is done with it).
	ArchiveReasonFailed = "story_failed"
	// ArchiveReasonExhausted: the attempts-cap escalation landed failed.
	ArchiveReasonExhausted = "attempts_exhausted"
	// ArchiveReasonWedge: the reconciler's wedge verdict ended the claim.
	ArchiveReasonWedge = "wedge_verdict"
	// ArchiveReasonDeposed: a lapsed claim was deposed/requeued (the rc1
	// wall-clock lapse arm or the DeposeTask lever) and the deposed
	// session drained. The 2026-12-18 incident's orphan leak: the
	// requeue arms released nothing pod-side, so every lapse cycle
	// leaked one ~90 MiB child — the fleet grew with CUMULATIVE
	// failures under caps that bound only CONCURRENT claims. Same
	// release leg as the wedge arm; the census guard protects a session
	// still holding a live claim elsewhere.
	ArchiveReasonDeposed = "claim_deposed"
	// ArchiveReasonSettle: an anchored review task settled with its
	// subject (doneCascade / completeReviewTask).
	ArchiveReasonSettle = "review_settle"
	// ArchiveReasonBounce: a fail verdict bounced the story — the
	// REVIEWER's claim ended (the implementer's continues: the fresh
	// bounce claim keeps it census-alive).
	ArchiveReasonBounce = "review_bounce"
	// ArchiveReasonQuota: the worker quota's eviction (the owner's
	// 2026-12-21 ruling — 25 workers kept, dispatch never blocked): the
	// oldest surplus worker's session archived to make room. The task
	// returns to backlog with its attempts PRESERVED (the eviction is
	// the quota's, never the worker's failure) — the next dispatch
	// re-runs it.
	ArchiveReasonQuota = "quota_eviction"
)

// sessionArchive is one post-commit archive intent, captured at the
// terminal write from the PRE-UPDATE row (the identity columns are read
// under the row lock — the →failed arm clears them in its UPDATE, the
// candidates must survive it).
type sessionArchive struct {
	taskID    string
	taskShort string
	projectID string
	session   string
	attempts  int
	reason    string
}

// collectArchiveCandidates appends the row's claim-holding identities
// as archive candidates (§3.2 — BOTH columns: assignee (the worker or
// the reviewer persona's stamped session) and implementer (captured at
// the forward exit). The census at fire time is the guard, so the wide
// candidate set is safe: an identity still holding any live claim —
// its own or another row's — survives; a stray (the original
// implementer after a fallback bounce) drains. The attempt number keys
// the audit event's episode (rearm resets it — a fresh episode earns a
// fresh deterministic id).
func (s *Service) collectArchiveCandidates(n *nudge, cur *Task, reason string) {
	if n == nil || cur == nil {
		return
	}
	for _, session := range []string{cur.AssigneeSession, cur.ImplementerSession} {
		if session == "" {
			continue
		}
		n.archives = append(n.archives, sessionArchive{
			taskID: cur.ID, taskShort: cur.ShortID, projectID: cur.ProjectID,
			session: session, attempts: cur.Attempts, reason: reason,
		})
	}
}

// collectArchiveCandidate records ONE named candidate (the bounce's
// reviewer arm and the wedge verdict's victim — identities known by
// name, not from a Task row).
func (s *Service) collectArchiveCandidate(n *nudge, taskID, taskShort, projectID, session string, attempts int, reason string) {
	if n == nil || session == "" {
		return
	}
	n.archives = append(n.archives, sessionArchive{
		taskID: taskID, taskShort: taskShort, projectID: projectID,
		session: session, attempts: attempts, reason: reason,
	})
}

// sessionLiveClaims is the census (§3.2's one query): how many live
// claims (in_progress ∪ in_review carrying a token) still name the
// session, in either identity column — plus re-queued backlog rows
// that keep it as their implementer (requeue.go's affinity). The mint-before-stamp window is
// covered by construction: a minted-but-unstamped row claims nobody
// (assignee NULL), and its spawn is a FRESH session (R9) — never a
// candidate mid-archive.
func (s *Service) sessionLiveClaims(ctx context.Context, sessionID string) (int, error) {
	var n int
	err := s.q().QueryRow(ctx, `
		SELECT count(*) FROM tasks
		WHERE ((stage IN ('in_progress','in_review') AND claim_token IS NOT NULL
		        AND (assignee_session = $1 OR implementer_session = $1))
		    -- a re-queued story keeps its implementer for the next claim's
		    -- affinity (requeue.go): that session is not done with yet
		    OR (stage = 'backlog' AND requeued_at IS NOT NULL AND implementer_session = $1))`, sessionID).Scan(&n)
	return n, err
}

// archiveSessions delivers the post-commit archive batch: census guard
// → the deterministic audit event → the archiver verb, each best-effort
// (a failure logs loudly — a session_archive_deferred note rides the
// event payload — and leaves the row for the RC6 sweep; the stage
// transition NEVER waited on any of this). Ordered AFTER the settle's
// own deliveries (events publication, deposed aborts) and BEFORE the
// spawn arms: a session being aborted must not also be mid-delivery,
// and the bounce's re-dispatch target must be resolved before any
// archive decision that could name it (the census keeps them apart
// regardless — the fresh bounce claim is the implementer's live claim).
// Returns the count of archives PERFORMED (verb successes — r0's
// finding #4: candidates examined is the caller's own knowledge; the
// performed count is what SweepResult.SessionArchives means).
func (s *Service) archiveSessions(ctx context.Context, cands []sessionArchive) int {
	if len(cands) == 0 {
		return 0
	}
	if s.archiver == nil {
		// The seam is severed (the born-red pin's red arm): sessions
		// accumulate — nothing here can say otherwise. Debug, not Warn:
		// this is the configured-inert shape, not a failed archive.
		slog.DebugContext(ctx, "board: session-archive seam unwired — terminal candidates accumulate (the #1966 retainer remains the belt)",
			"candidates", len(cands))
		return 0
	}
	seen := make(map[string]bool, len(cands))
	performed := 0
	for _, c := range cands {
		if c.session == "" || seen[c.session] {
			continue
		}
		seen[c.session] = true
		live, err := s.sessionLiveClaims(ctx, c.session)
		if err != nil {
			// Unreadable census: never archive on an unanswerable
			// question (the claimStillLive posture). The sweep retries.
			slog.WarnContext(ctx, "board: session-archive census unreadable — deferring to the RC6 sweep",
				"task_id", c.taskID, "session", c.session, "err", err.Error())
			continue
		}
		if live > 0 {
			// The one-session-many-stories guard: this story closed but
			// the session still holds a live claim elsewhere — its LAST
			// story has not closed yet.
			continue
		}
		ws := s.projectWorkspace(ctx, c.projectID)
		var verbErr error
		archived := false
		if ws == "" {
			verbErr = errNoWorkspace
		} else {
			verbErr = s.archiver(ctx, ws, c.session, c.taskShort, c.reason)
			archived = verbErr == nil
		}
		if verbErr != nil {
			slog.WarnContext(ctx, "board: session archive verb failed — archived-but-unarchived row left for the RC6 sweep (idempotent re-run)",
				"task_id", c.taskID, "task_short_id", c.taskShort, "session", c.session, "reason", c.reason, "err", verbErr.Error())
		} else {
			performed++
		}
		s.recordSessionArchiveEvent(ctx, c, live, archived, verbErr)
	}
	return performed
}

// errNoWorkspace separates the unresolvable-workspace shape (logged as
// a deferred verb, never a silent skip) from a verb failure.
var errNoWorkspace = &GuardError{Code: GuardProjectState, Detail: "session archive: the row's target workspace is unresolvable"}

// sessionArchiveEventID builds the deterministic audit id (§3.3: the
// engineEventID pattern — task + session + episode attempts — so a
// replayed sweep writes no duplicate trail; ON CONFLICT DO NOTHING).
func sessionArchiveEventID(c sessionArchive) string {
	return "engine:session_archive:" + c.taskID + ":" + c.session + ":" + itoa(c.attempts)
}

// recordSessionArchiveEvent writes the board audit row (action
// session_archive — "a record, never just a warn log", the #2124
// discipline): WHICH session drained, WHY (the reason), the census
// verdict, and whether the verb landed. Best-effort: the event write
// never fails the archive (the marker is the truth; this is the trail).
func (s *Service) recordSessionArchiveEvent(ctx context.Context, c sessionArchive, liveClaims int, archived bool, verbErr error) {
	tx, err := s.store.pool.Begin(ctx)
	if err != nil {
		slog.WarnContext(ctx, "board: session-archive audit event write failed (open tx)", "task_id", c.taskID, "session", c.session, "err", err.Error())
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()
	payload := map[string]any{
		"session_id":    c.session,
		"task_short_id": c.taskShort,
		"task_id":       c.taskID,
		"reason":        c.reason,
		"census":        liveClaims,
		"archived":      archived,
	}
	if verbErr != nil {
		// §3.3: the failure note rides the event payload.
		payload["deferred"] = "session_archive_deferred: " + verbErr.Error()
	}
	evt, err := recordEventTx(ctx, tx, c.projectID, sessionArchiveEventID(c), "session_archive",
		"task", c.taskID, Actor{Kind: ActorSystem, Surface: SurfaceReconciler}, payload)
	if err != nil {
		slog.WarnContext(ctx, "board: session-archive audit event write failed", "task_id", c.taskID, "session", c.session, "err", err.Error())
		return
	}
	if err := s.commitPublishing(ctx, tx, evt); err != nil {
		slog.WarnContext(ctx, "board: session-archive audit event commit failed", "task_id", c.taskID, "session", c.session, "err", err.Error())
	}
}

// terminalArchiveCandidates is the non-interactive terminal writers'
// collector (claimOnce's and TaskStart's attempts-exhaustion arms): the
// pre-update row's identities, fired post-commit by the caller (those
// arms do not ride the nudge carrier — they commit through
// commitPublishing and return).
func (s *Service) terminalArchiveCandidates(cur *Task, reason string) []sessionArchive {
	var n nudge
	s.collectArchiveCandidates(&n, cur, reason)
	return n.archives
}
