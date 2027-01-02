// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// pause.go — the #1747 scheduling lever. PAUSE MUST PAUSE (owner ruling
// 6261172515): pause_task/project/epic sets a FLAG (never a stage — the
// five-stage vocabulary is binding) AND delivers a HALT directive to the
// in-flight worker's session over the existing message machinery; the
// directive lands at the current turn's boundary (finish the thought,
// then stop — never a mid-generation cut). Pause gates claiming, claim
// MINTS, and FORWARD stage-writes; it never revokes a lease or token.
//
// Lease accounting during pause is LAPSE, not freeze (worker proposal,
// adopted): the lease clock runs, but the ladder is PAUSE-EXEMPT
// (#2100-R3: a paused row takes NO nudge and NO renewal — the HALT
// directive already stopped the worker, so asking it whether it is
// alive is moot and the prod shape was a paused probe renewed every
// ~45m for 2.5 days). A long pause lapses naturally at its next expiry
// sweep — the reconciler
// requeues the row to backlog where the paused flag parks it, as a
// NON-STRIKE release (tsk-fuzzy-rodeo-pricks, paused_lapse.go: no
// failure count, no cooldown, no session archived, the implementer kept).
// Resume clears the flag AND delivers a RESUME directive: the held
// session continues if its lease survived; otherwise the row re-enters
// the FIFO pool and the next claim resumes the same implementer when its
// session still exists (the requeue affinity; a fresh worker otherwise —
// the stale token's next write 409s and it re-reads).

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// PauseTask parks one task: paused=true, claim candidacy off, forward
// stage-writes refused, HALT delivered to a live in-flight worker.
// Terminal rows refuse (done is immutable; cancel is eliminated —
// #1747 round 3).
func (s *Service) PauseTask(ctx context.Context, actor Actor, taskID, shortIDOrID, requestID string) (*Task, error) {
	t, p, err := s.taskProjectForActor(ctx, actor, taskID, shortIDOrID)
	if err != nil {
		return nil, err
	}
	if t.Stage == StageDone {
		return nil, &GuardError{Code: GuardPaused, Detail: "terminal rows refuse pause (done is immutable)"}
	}
	if t.Paused {
		// Idempotent: the echo still rides the read-edge translation.
		s.translateTaskReads(ctx, t)
		return t, nil
	}
	ew := &eventWriter{svc: s, projectID: p.ID, requestID: requestID, action: "pause_task", itemKind: "task", itemID: t.ID, actor: actor}
	_, dup, err := ew.run(ctx, func(tx pgx.Tx) (map[string]any, error) {
		tag, err := tx.Exec(ctx, `UPDATE tasks SET paused=true, updated_at=now() WHERE id=$1`, t.ID)
		if err != nil {
			return nil, err
		}
		if tag.RowsAffected() == 0 {
			return nil, &NotFoundError{Item: "task", Identifier: t.ShortID}
		}
		return map[string]any{"task_id": t.ID, "paused": true}, nil
	})
	if err != nil {
		return nil, err
	}
	_ = dup
	// The halt directive: post-commit, best-effort — the flag is the
	// authority; a lost directive self-heals at lease lapse (parked).
	s.deliverToWorker(ctx, t, DirectiveHalt)
	out, err := s.store.resolveTask(ctx, s.q(), p.ID, t.ID)
	if err != nil {
		return nil, err
	}
	s.decorateTask(ctx, out, p, nil)
	// #1922: the pause echo rides the read-edge phrase translation.
	s.translateTaskReads(ctx, out)
	return out, nil
}

// ResumeTask clears the flag and delivers the RESUME directive to the
// held session. A survived lease simply continues; a lapsed one parked
// the row in backlog — it re-enters the FIFO pool now.
//
// The merged-PR hold (resume_merged.go): a row that would re-enter the
// pool whose recorded PR is already merged refuses GuardAlreadyMerged,
// and one whose recorded PR's merge state cannot be read refuses
// GuardMergeStateUnknown; either way it stays paused, unless opts.Rerun
// asks for the re-run explicitly.
func (s *Service) ResumeTask(ctx context.Context, actor Actor, taskID, shortIDOrID, requestID string, opts ResumeOptions) (*Task, error) {
	t, p, err := s.taskProjectForActor(ctx, actor, taskID, shortIDOrID)
	if err != nil {
		return nil, err
	}
	if !t.Paused {
		return nil, &GuardError{Code: GuardPaused, Detail: "the task is not paused"}
	}
	if !opts.Rerun && resumeReentersPool(t, time.Now()) {
		hold, err := s.mergedPRHold(ctx, t)
		if err != nil {
			return nil, err
		}
		if hold != nil {
			s.recordResumeHold(ctx, actor, t, hold)
			return nil, hold.guard(t.ShortID)
		}
	}
	ew := &eventWriter{svc: s, projectID: p.ID, requestID: requestID, action: "resume_task", itemKind: "task", itemID: t.ID, actor: actor}
	_, dup, err := ew.run(ctx, func(tx pgx.Tx) (map[string]any, error) {
		tag, err := tx.Exec(ctx, `UPDATE tasks SET paused=false, updated_at=now() WHERE id=$1`, t.ID)
		if err != nil {
			return nil, err
		}
		if tag.RowsAffected() == 0 {
			return nil, &NotFoundError{Item: "task", Identifier: t.ShortID}
		}
		out := map[string]any{"task_id": t.ID, "paused": false}
		if opts.Rerun {
			out["rerun"] = true
		}
		return out, nil
	})
	if err != nil {
		return nil, err
	}
	_ = dup
	s.deliverToWorker(ctx, t, DirectiveResume)
	s.pokeDrive(p.ID)
	out, err := s.store.resolveTask(ctx, s.q(), p.ID, t.ID)
	if err != nil {
		return nil, err
	}
	s.decorateTask(ctx, out, p, nil)
	// #1922: the resume echo rides the read-edge phrase translation.
	s.translateTaskReads(ctx, out)
	return out, nil
}

// PauseProject pauses the project ("pause this project so another moves
// forward"): claim candidacy off for every task under it (query
// scoping — no duplicated flags), HALT cascades to all in-flight
// workers. Archived projects refuse.
func (s *Service) PauseProject(ctx context.Context, actor Actor, projectID, shortIDOrID, requestID string) (*Project, error) {
	return s.projectPause(ctx, actor, projectID, shortIDOrID, true, "pause_project")
}

// ResumeProject clears the project pause; RESUME cascades to in-flight
// workers under it.
func (s *Service) ResumeProject(ctx context.Context, actor Actor, projectID, shortIDOrID, requestID string) (*Project, error) {
	return s.projectPause(ctx, actor, projectID, shortIDOrID, false, "resume_project")
}

func (s *Service) projectPause(ctx context.Context, actor Actor, projectID, shortIDOrID string, to bool, action string) (*Project, error) {
	p, err := s.store.resolveProject(ctx, s.q(), actor.UserID, pick(projectID, shortIDOrID))
	if err != nil {
		return nil, err
	}
	if err := requireOwner(actor, p.UserID, "project", pick(projectID, shortIDOrID)); err != nil {
		return nil, err
	}
	if err := requireManagerAction(actor, p); err != nil {
		return nil, err
	}
	if to && p.Status == ProjectArchived {
		return nil, &GuardError{Code: GuardProjectState, Detail: "archived projects refuse pause (unarchive first)"}
	}
	if p.Paused == to {
		s.decorateProject(ctx, p)
		return p, nil // idempotent
	}
	ew := &eventWriter{svc: s, projectID: p.ID, requestID: "", action: action, itemKind: "project", itemID: p.ID, actor: actor}
	_, dup, err := ew.run(ctx, func(tx pgx.Tx) (map[string]any, error) {
		if _, err := tx.Exec(ctx, `UPDATE projects SET paused=$2, updated_at=now() WHERE id=$1`, p.ID, to); err != nil {
			return nil, err
		}
		return map[string]any{"id": p.ID, "paused": to}, nil
	})
	if err != nil {
		return nil, err
	}
	_ = dup
	directive := DirectiveResume
	if to {
		directive = DirectiveHalt
	}
	s.deliverToProjectWorkers(ctx, p.ID, directive)
	out, err := s.store.resolveProject(ctx, s.q(), actor.UserID, p.ID)
	if err != nil {
		return nil, err
	}
	s.decorateProject(ctx, out)
	return out, nil
}

// --- directive delivery (#2046 discipline) ---------------------------------------
//
// Every delivery is structured (Directive{Kind, TaskShortID, AuditID}),
// audited (a "directive" board_event carrying the delivery outcome,
// sentinel-keyed on task + audit id), and best-effort: a delivery
// failure WARNs with task + session and lands in the event payload —
// the pause/resume that triggered it NEVER fails (the flags are the
// authority; a lost directive self-heals at lease lapse).

// directiveDeliveryOutcomes.
const (
	directiveOutcomeDispatched = "dispatched"
	directiveOutcomeFailed     = "failed"
)

// boardDirectiveDeliveryConcurrency bounds the cascade's parallel
// messenger calls (the nudge sweep's semaphore pattern): a project-wide
// pause must not serialize N fast-fail windows.
const boardDirectiveDeliveryConcurrency = 8

// deliverToWorker sends one directive to a task's live in-flight
// session (halt/resume), if any — best-effort, never blocking the write
// beyond the messenger's fast-fail window.
func (s *Service) deliverToWorker(ctx context.Context, t *Task, kind string) {
	if s.messenger == nil {
		return
	}
	if t.AssigneeSession == "" || t.Stage != StageInProgress {
		return
	}
	s.deliverDirective(ctx, t.ProjectID, t.ID, t.ShortID, t.AssigneeSession, kind)
}

// deliverDirective delivers one structured directive and writes its
// audit event. The messenger's return is the delivery outcome the event
// records: nil = dispatched (a busy target queues server-side at its
// turn boundary); an error = a failure observed inside the seam's
// fast-fail window.
func (s *Service) deliverDirective(ctx context.Context, projectID, taskID, shortID, session, kind string) {
	d := Directive{Kind: kind, TaskShortID: shortID, AuditID: uuidNew()}
	err := s.messenger(ctx, session, d)
	outcome := directiveOutcomeDispatched
	if err != nil {
		outcome = directiveOutcomeFailed
		slog.WarnContext(ctx, "board: worker directive delivery failed (flags stay authoritative; lease lapse heals)",
			"directive", kind, "task", shortID, "session", session,
			"auditId", d.AuditID, "error", err.Error())
	}
	s.recordDirectiveEvent(ctx, projectID, taskID, session, d, outcome, err)
}

// deliverToEpicWorkers cascades a directive to every in-flight worker
// under an epic — one audit event per delivery, bounded concurrency.
func (s *Service) deliverToEpicWorkers(ctx context.Context, epicID, kind string) {
	s.cascadeDirective(ctx, `t.epic_id = $1`, epicID, kind)
}

// deliverToProjectWorkers cascades a directive to every in-flight
// worker under a project.
func (s *Service) deliverToProjectWorkers(ctx context.Context, projectID, kind string) {
	s.cascadeDirective(ctx, `t.project_id = $1`, projectID, kind)
}

func (s *Service) cascadeDirective(ctx context.Context, predicate, id, kind string) {
	if s.messenger == nil {
		return
	}
	workers := s.inFlightUnder(ctx, predicate, id)
	if len(workers) == 0 {
		return
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, boardDirectiveDeliveryConcurrency)
	for _, w := range workers {
		wg.Add(1)
		go func(w inFlightWorker) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			s.deliverDirective(ctx, w.projectID, w.taskID, w.shortID, w.session, kind)
		}(w)
	}
	wg.Wait()
}

type inFlightWorker struct {
	taskID, projectID, session, shortID string
}

func (s *Service) inFlightUnder(ctx context.Context, predicate, id string) []inFlightWorker {
	rows, err := s.q().Query(ctx, fmt.Sprintf(`
		SELECT t.id::text, t.project_id::text, t.assignee_session, t.short_id FROM tasks t
		WHERE %s AND t.stage='in_progress' AND t.assignee_session IS NOT NULL`, predicate), id)
	if err != nil {
		// r2 explicit-error fix: a DB blip must not silently disable the
		// halt/resume cascade — log loudly and deliver nothing (the
		// flags stay authoritative; the next lifecycle action retries).
		slog.WarnContext(ctx, "board: in-flight worker census failed (directives skipped this call)",
			"error", err.Error())
		return nil
	}
	defer rows.Close()
	var out []inFlightWorker
	for rows.Next() {
		var w inFlightWorker
		if err := rows.Scan(&w.taskID, &w.projectID, &w.session, &w.shortID); err != nil {
			slog.WarnContext(ctx, "board: in-flight worker census scan failed",
				"error", err.Error())
			return nil
		}
		out = append(out, w)
	}
	return out
}

// --- resource pressure (#1747 round 3) -------------------------------------------

// ReportResourcePressure records a workspace-pod's latest pressure
// sample (agentd pushes over the seam; thresholds + hysteresis are the
// reporter's). The claim choke point skips pressured workspaces; reads
// surface the informational note.
func (s *Service) ReportResourcePressure(ctx context.Context, workspaceID string, sample PressureSample) error {
	sample.At = time.Now().UTC()
	if sample.MemSourceUnavailable {
		pressureMemoryBlindSamples.Inc()
	}
	h := s.pressureHub()
	h.mu.Lock()
	h.samples[workspaceID] = sample
	h.mu.Unlock()
	// 2026-12-27: the debounced board backpressure state folds the
	// fresh sample's guard verdict in at push time (the reconciler's
	// sweep re-evaluates between pushes, so a silent reporter clears).
	raw, _, reasons := sampleAdmissionVerdict(&sample)
	s.observePressure(ctx, workspaceID, raw, reasons, sample.At)
	return nil
}

// ActivePressure returns the workspace's live sample (nil when absent
// or stale past the TTL — silence heals).
func (s *Service) ActivePressure(workspaceID string) *PressureSample {
	h := s.pressureHub()
	h.mu.RLock()
	sample, ok := h.samples[workspaceID]
	h.mu.RUnlock()
	if !ok || time.Since(sample.At) > s.cfg.PressureSampleTTL {
		return nil
	}
	return &sample
}

// --- concurrency caps + read decoration ------------------------------------------

// ConcurrencyCounts is the raw per-owner / per-instance in_progress
// census the #1747 caps compare against (service.go's helper owns the
// query — see inFlightCountsForProject).
type ConcurrencyCounts struct {
	UserInFlight   int
	GlobalInFlight int
}

// UserAtCap reports whether the owner's in_progress count reached the cap.
func (c ConcurrencyCounts) UserAtCap(cap int) bool { return c.UserInFlight >= cap }

// GlobalAtCap reports whether the instance's in_progress count reached the cap.
func (c ConcurrencyCounts) GlobalAtCap(cap int) bool { return c.GlobalInFlight >= cap }

// ConcurrencyState is the derived backpressure answer for one project's
// owner: whether the per-user or per-instance concurrent-claim cap is
// saturated (informational — never an error at the claim path). The
// counts ride along so the read edge can name them.
type ConcurrencyState struct {
	UserAtCap   bool
	GlobalAtCap bool
	Counts      ConcurrencyCounts
}

// concurrencyFor is the read-edge twin of the claim choke point's cap
// check: the SAME census (claimCapCensusSQL, service.go — live claims
// only) against the same caps.
func (s *Service) concurrencyFor(ctx context.Context, p *Project) ConcurrencyState {
	c, err := claimCapCensus(ctx, s.q(), p.UserID)
	if err != nil {
		// r2 explicit-error fix: an unreadable census renders NO note (a
		// lying waiting_on is worse than none) — logged, never silent.
		slog.WarnContext(ctx, "board: concurrency census failed (waiting_on suppressed)",
			"error", err.Error())
		return ConcurrencyState{}
	}
	return ConcurrencyState{
		UserAtCap:   c.UserAtCap(s.cfg.UserClaimCap),
		GlobalAtCap: c.GlobalAtCap(s.cfg.GlobalClaimCap),
		Counts:      c,
	}
}

// concurrencyWaiting renders a saturated cap as the read edge's
// (waiting_on, waiting_detail) pair; ("", "") when neither cap is
// saturated. The user cap is named first: it is the per-owner wall a
// board owner can act on.
func concurrencyWaiting(cs ConcurrencyState, userCap, globalCap int) (string, string) {
	switch {
	case cs.UserAtCap:
		return "concurrency_limit", fmt.Sprintf(
			"per-user claim cap: %d live claims of cap %d (counted across all the owner's workspaces)",
			cs.Counts.UserInFlight, userCap)
	case cs.GlobalAtCap:
		return "concurrency_limit", fmt.Sprintf(
			"per-instance claim cap: %d live claims of cap %d",
			cs.Counts.GlobalInFlight, globalCap)
	}
	return "", ""
}

// Waiting-gate codes (Task.WaitingOn) for a backlog row the claim
// predicates exclude structurally (2026-12-28).
const (
	WaitingProjectInactive = "project_inactive"
	WaitingProjectPaused   = "project_paused"
	WaitingEpicDraft       = "epic_draft"
	WaitingEpicPaused      = "epic_paused"
	WaitingEpicInactive    = "epic_inactive"
	WaitingCooldown        = "cooldown"
	WaitingSlotCooldown    = "slot_cooldown"
)

// taskWaitingGate mirrors the claim predicates' STRUCTURAL arms
// (eligibleProjectsSQL + candidateSQL, engine.go) for one row and
// answers, in the order a board owner would act on them:
//
//   - eligible=false, code="": the row is not a ready story at all
//     (not backlog, blocked, paused, pending_input, a wrap-up row) —
//     its own badges explain it; no waiting note.
//   - eligible=false, code set: the row is ready but a project, epic,
//     or cooldown gate keeps it out of the claimable set. The caps are
//     never consulted for it: pre-fix such rows read concurrency_limit,
//     which hid the real reason (draft and paused epics in aacdc929).
//   - eligible=true: claimable now; only the caps, the fleet, and
//     admission can hold it (the caller consults those).
//
// epicStatus "" means the epic read failed; the epic arm is skipped
// (degraded, never a fabricated reason). Pre-fix the ready predicate
// also had its cooldown comparison inverted (a row still IN cooldown
// read as ready); the cooldown arm here is the corrected form.
func taskWaitingGate(t *Task, p *Project, epicStatus string, now time.Time) (eligible bool, code, detail string) {
	if t.Stage != StageBacklog || t.IsBlocked || t.Paused || t.PendingInput || t.Kind == TaskKindWrapup {
		return false, "", ""
	}
	switch {
	case p.Status != ProjectActive:
		return false, WaitingProjectInactive, "the project is " + p.Status + " — only active projects are claimed"
	case p.Paused:
		return false, WaitingProjectPaused, "the project is paused — resume it to resume claims"
	}
	switch epicStatus {
	case "", EpicActive:
	case EpicDraft:
		return false, WaitingEpicDraft, "the epic is a draft — activate it (or task_start the story) to claim"
	case EpicPaused:
		return false, WaitingEpicPaused, "the epic is paused — resume it to resume claims"
	default:
		return false, WaitingEpicInactive, "the epic is " + epicStatus + " — only active epics are claimed"
	}
	if t.CooldownUntil != nil && t.CooldownUntil.After(now) {
		return false, WaitingCooldown, "retry backoff until " + t.CooldownUntil.UTC().Format(time.RFC3339)
	}
	if p.SlotCooldownUntil != nil && p.SlotCooldownUntil.After(now) {
		return false, WaitingSlotCooldown, "the project's slots are throttled until " + p.SlotCooldownUntil.UTC().Format(time.RFC3339)
	}
	return true, "", ""
}

// decorateTask attaches the derived informational fields (waiting_on,
// backpressure) to one task read. p may be nil (lookup skipped); b may
// be nil (a fresh per-call batch is built from the resolved p — the
// single-read shape; a LIST passes its shared batch so the project
// decode and per-distinct-epic reads ride the §3 load discipline). The
// EFFECTIVE project row is returned so the caller's follow-on
// decorations reuse the same resolution — a nil return means the
// lookup failed and every project-derived decoration degraded (the
// existing posture).
func (s *Service) decorateTask(ctx context.Context, t *Task, p *Project, b *modelBatch) *Project {
	if t == nil {
		return p
	}
	// The pending_input usability seam (tsk-smooth-myriad-remembers): a
	// flagged row's read names the clear paths (board_read / board_list
	// — the frozen state's own surface). Pure and idempotent; the echo
	// edges carry the same note via translateTaskReads.
	decoratePendingInputExit(t)
	if p == nil {
		var err error
		p, err = s.store.resolveProject(ctx, s.q(), "", t.ProjectID)
		if err != nil {
			return nil
		}
	}
	if b == nil {
		b = s.modelBatchFor(p)
	}
	t.WaitingOn, t.WaitingDetail = "", ""
	epicStatus := ""
	if t.Stage == StageBacklog {
		epicStatus = b.epicStatus(ctx, s, t.EpicID)
	}
	ready, code, detail := taskWaitingGate(t, p, epicStatus, time.Now())
	if code != "" {
		t.WaitingOn, t.WaitingDetail = code, detail
	}
	if ready {
		if capCode, capDetail := concurrencyWaiting(s.concurrencyFor(ctx, p), s.cfg.UserClaimCap, s.cfg.GlobalClaimCap); capCode != "" {
			t.WaitingOn, t.WaitingDetail = capCode, capDetail
		} else if s.workspaceFleetAtCap(ctx, p.TargetWorkspaceID) {
			// #2265 M2: the workspace fleet cap — the row is ready, the
			// workspace is full (the worker_cap note's class).
			t.WaitingOn = "worker_cap"
		}
	}
	s.decorateTaskPressure(t, p.TargetWorkspaceID, ready)
	// #2307 §7.1: the read-edge model render — the resolved chain
	// ({model, source}) + the live-catalog stale advisory, re-derived
	// here where the project row is already at hand (p resolved above;
	// the batch carries the per-call shared inputs — a list passes its
	// shared batch, a single read builds one fresh).
	s.decorateTaskModel(ctx, t, b)
	return p
}

// decorateTaskPressure is decorateTask's backpressure arm (factored out
// DB-free so the hermetic pins drive the exact read path): the live
// sample's note + waiting_on, then the debounced state's arm for a
// ready row the sample did not explain.
func (s *Service) decorateTaskPressure(t *Task, workspaceID string, ready bool) {
	if sample := s.ActivePressure(workspaceID); sample != nil {
		// #2265 M3: the memory guard's waiting note — the row is ready,
		// the workspace is below the spawn-admission floor. The note
		// carries the numbers (the same string the mint site logs).
		note := sample.Summary()
		if sample.MemoryDeferred() {
			if note != "" {
				note += "; "
			}
			note += sample.SpawnAdmissionReason()
			if ready {
				t.WaitingOn = "memory_guard"
			}
		} else if sample.Pressured() && ready {
			// 2026-12-27: the #1747 pressure latch defers admission too
			// (admissionDeferred folds it) — the ready row says so
			// instead of reading as an unexplained idle board.
			t.WaitingOn = "backpressure"
		}
		t.Backpressure = note
	}
	if workspaceID == "" {
		return
	}
	snap := s.pressureState().snapshot(workspaceID)
	if snap.active && ready && t.WaitingOn == "" {
		// The debounced state gates admission (admissionDeferred folds
		// it). The note follows the LIVE verdict (review
		// bp-clearing-note-truth): "clearing" only when the guard's raw
		// verdict reads open (the clear dwell). A raw-TRUE verdict here
		// means the guard is still deferring without a live sample to
		// explain it (the sample TTL'd; the CRD stale-sample backstop
		// holds the verdict) — the note must not claim it is clearing.
		t.WaitingOn = "backpressure"
		if t.Backpressure == "" {
			since := snap.since.UTC().Format(time.RFC3339)
			if !snap.raw {
				t.Backpressure = "backpressure clearing (active since " + since + ")"
			} else {
				state := "guard deferring"
				if s.ActivePressure(workspaceID) == nil {
					state += ", sample stale"
				}
				t.Backpressure = "backpressure active (" + state + "; active since " + since + ")"
				if len(snap.reasons) > 0 {
					t.Backpressure += ": " + strings.Join(snap.reasons, "; ")
				}
			}
		}
	}
}

// workspaceFleetAtCap answers the M2 read-side question for one target
// workspace: is the fleet count (claimed rows, reviewers included) at
// the cap? A census failure answers FALSE (a lying waiting_on is worse
// than none — the concurrencyFor posture).
func (s *Service) workspaceFleetAtCap(ctx context.Context, workspaceID string) bool {
	n, err := s.WorkspaceFleetCount(ctx, workspaceID)
	if err != nil {
		slog.WarnContext(ctx, "board: workspace fleet census failed (worker_cap note suppressed)",
			"error", err.Error())
		return false
	}
	return n >= s.cfg.workerCapOrDefault()
}

// WorkspaceFleetCount is the workspace's live worker census (the
// concurrently claimed rows — in_progress ∪ in_review carrying a claim
// token; reviewers are fleet members): the worker quota's count source
// for the surfacing (the quota endpoint reads it beside the top-level
// count) and the at-cap check's own predicate. Exported — the quota
// endpoint is the operator-facing read of BOTH caps.
func (s *Service) WorkspaceFleetCount(ctx context.Context, workspaceID string) (int, error) {
	var n int
	err := s.q().QueryRow(ctx, `
		SELECT count(*) FROM tasks tw
		JOIN projects pw ON pw.id = tw.project_id
		WHERE pw.target_workspace_id = $1::uuid
		  AND tw.stage IN ('in_progress','in_review')
		  AND tw.claim_token IS NOT NULL`, workspaceID).Scan(&n)
	return n, err
}

// decorateEpic/decorateProject attach the backpressure note.
func (s *Service) decorateEpic(ctx context.Context, e *Epic) {
	if e == nil {
		return
	}
	p, err := s.store.resolveProject(ctx, s.q(), "", e.ProjectID)
	if err != nil {
		return
	}
	if sample := s.ActivePressure(p.TargetWorkspaceID); sample != nil {
		e.Backpressure = sample.Summary()
	}
	// The #2307 epic read-edge render (§7.1): the epic's own chain
	// (source epic | project | creator), riding the project row the
	// decoration already resolved.
	s.decorateEpicModel(ctx, e, p)
}

// decorateProject attaches the backpressure note and, when a row reached
// the service WITHOUT the projectColumns JOIN (hand-built rows — fakes,
// tests; every SQL scan pre-derives), the #2309 provenance fallback:
// the same read-edge expressions the projection computes
// (coalesce(name,”) / deleted_at IS NOT NULL), via one PK lookup.
// Provenance is NEVER stored — decoration derives it at the read edge
// or leaves the fields unset (the omitempty discipline keeps those rows
// byte-identical).
func (s *Service) decorateProject(ctx context.Context, p *Project) {
	if p == nil {
		return
	}
	if sample := s.ActivePressure(p.TargetWorkspaceID); sample != nil {
		p.Backpressure = sample.Summary()
	}
	// 2026-12-27: the board-level pressure state (debounced) rides every
	// project read — board_list's project row, the UI's banner source.
	p.Pressure = s.BoardPressureFor(p.TargetWorkspaceID)
	// The underived signature: a target present, both provenance fields
	// still zero-valued. Any derived state (name rendered, or the
	// impossible-per-FK hard-missing row's orphaned=true) skips — the
	// JOIN already answered.
	if p.TargetWorkspaceID == "" || p.TargetWorkspaceName != "" || p.TargetWorkspaceOrphaned {
		return
	}
	var name string
	var orphaned bool
	err := s.q().QueryRow(ctx,
		`SELECT coalesce(name, ''), deleted_at IS NOT NULL FROM workspaces WHERE id=$1::uuid`,
		p.TargetWorkspaceID).Scan(&name, &orphaned)
	if err != nil {
		if err == pgx.ErrNoRows {
			p.TargetWorkspaceOrphaned = true
		}
		// Derivation is best-effort decoration — never a read failure.
		return
	}
	p.TargetWorkspaceName = name
	p.TargetWorkspaceOrphaned = orphaned
}

// taskProjectForActor resolves a task + its project through the actor's
// scope (agent surface: workspace-scoped resolution, r1-S1) and stamps
// the manager guards (R7 ownership + the #1747 workspace binding).
func (s *Service) taskProjectForActor(ctx context.Context, actor Actor, taskID, shortIDOrID string) (*Task, *Project, error) {
	t, err := s.resolveTaskForActor(ctx, actor, pick(taskID, shortIDOrID))
	if err != nil {
		return nil, nil, err
	}
	p, err := s.store.resolveProject(ctx, s.q(), "", t.ProjectID)
	if err != nil {
		return nil, nil, err
	}
	if err := requireOwner(actor, p.UserID, "task", pick(taskID, shortIDOrID)); err != nil {
		return nil, nil, err
	}
	if err := requireManagerAction(actor, p); err != nil {
		return nil, nil, err
	}
	return t, p, nil
}
