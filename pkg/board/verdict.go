package board

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// #1832 item 5 (1/2): structured review verdicts. The verdict CORE is
// forge-agnostic (owner ruling on PR-B): a verdict is a validated
// payload persisted as an ordered per-task record (a board_events
// action) plus a guarded transition through the EXISTING stage machine
// — approve → done still passes the Done guard (ALL criteria met +
// evidence URL), fail → backlog: the reviewer's claim ends and the story
// re-queues ahead of never-started backlog (requeue.go; owner decision
// 2026-12-30). No strike and no attempt — a review round is an iteration
// inside the verdict chain, never a failure-ledger entry (the amended
// #1832 semantics); the per-story review-round cap bounds the loop. Forge adapters (PR reviews, etc.) map INTO this core;
// they never re-implement it.

// VerdictKind is the verdict core's two-value outcome.
type VerdictKind string

const (
	VerdictApprove VerdictKind = "approve"
	VerdictFail    VerdictKind = "fail"
)

// VerdictFindingSeverity — the severity enum (blocker: must fix before
// merge; major: must fix before or in immediate follow-up; minor:
// advisory). The enum is closed; unknown severities are rejected at
// validation, mirroring the server's unknown-key posture.
type VerdictFindingSeverity string

const (
	SeverityBlocker VerdictFindingSeverity = "blocker"
	SeverityMajor   VerdictFindingSeverity = "major"
	SeverityMinor   VerdictFindingSeverity = "minor"
)

// VerdictFinding localizes one defect: severity + pointer (file:line,
// or the criterion text when the finding maps to a criterion) + the
// optional 0-based acceptance-criterion index it refutes.
type VerdictFinding struct {
	Severity       VerdictFindingSeverity `json:"severity"`
	Pointer        string                 `json:"pointer"`
	CriterionIndex *int                   `json:"criterionIndex,omitempty"`
}

// VerdictInput is the wire payload a reviewer submits.
type VerdictInput struct {
	Verdict     VerdictKind      `json:"verdict"`
	Findings    []VerdictFinding `json:"findings"`
	Reviewer    string           `json:"reviewer"`
	EvidenceURL string           `json:"evidenceUrl,omitempty"`
}

// Verdict is a persisted record (the ordered chain B2 surfaces in the
// next claimant's charter envelope).
type Verdict struct {
	Verdict  VerdictKind      `json:"verdict"`
	Findings []VerdictFinding `json:"findings"`
	Reviewer string           `json:"reviewer"`
	// EvidenceURL is persisted on the verdict record (the review_verdict
	// event payload) so the wrap-up charter's §5 evidence fallback chain
	// can recover it when a story's latest →done transition carries no
	// evidence_url (the re-done shape: approved with evidence, later
	// re-done on a transition that recorded none).
	EvidenceURL string    `json:"evidenceUrl,omitempty"`
	Timestamp   time.Time `json:"timestamp"`
	TaskStage   string    `json:"taskStage"`  // the stage the task was in when the verdict landed
	Applied     bool      `json:"applied"`    // did the guarded transition succeed
	Transition  string    `json:"transition"` // "" | done | backlog | failed | refused:<code> (in_progress on pre-requeue records)
	// RefusalReason / NextStep (applied=false only — tsk-salted-hurdle-
	// covers): the guard's own detail and the reviewer-facing instruction
	// (what to do now), so a refused transition is never mistaken for an
	// applied one. Persisted on the record (a replay returns them).
	RefusalReason string `json:"refusalReason,omitempty"`
	NextStep      string `json:"nextStep,omitempty"`
}

// ValidateVerdict checks the payload against the task's criteria:
// verdict enum, at least the reviewer identity, severity enum, pointer
// presence, criterion-index bounds. A fail verdict SHOULD carry at
// least one finding (a fail with nothing to fix is a review smell) —
// enforced as validation.
func ValidateVerdict(in VerdictInput, criteria []AcceptanceCriterion) error {
	if in.Verdict != VerdictApprove && in.Verdict != VerdictFail {
		return fmt.Errorf("verdict must be %q or %q", VerdictApprove, VerdictFail)
	}
	if in.Reviewer == "" {
		return fmt.Errorf("reviewer identity is required")
	}
	if in.Verdict == VerdictFail && len(in.Findings) == 0 {
		return fmt.Errorf("a fail verdict requires at least one finding (what to fix)")
	}
	n := len(criteria)
	for i, f := range in.Findings {
		switch f.Severity {
		case SeverityBlocker, SeverityMajor, SeverityMinor:
		default:
			return fmt.Errorf("finding %d: severity must be blocker, major, or minor", i)
		}
		if f.Pointer == "" {
			return fmt.Errorf("finding %d: pointer is required (file:line or criterion text)", i)
		}
		if f.CriterionIndex != nil && (*f.CriterionIndex < 0 || *f.CriterionIndex >= n) {
			return fmt.Errorf("finding %d: criterionIndex %d out of bounds (task has %d criteria)", i, *f.CriterionIndex, n)
		}
	}
	return nil
}

// RecordVerdict validates + records the verdict and applies its
// transition through the EXISTING guarded stage machine, atomically
// (one review_verdict event carries record + transition outcome; the
// requestID is the idempotency key). A refused transition (approve
// with unmet criteria / missing evidence; bounce on a paused row) does
// NOT lose the record: the verdict persists with Applied=false,
// Transition="refused:<code>", the guard's RefusalReason and the
// reviewer's NextStep — the chain keeps the evidence, the task stays in
// its stage, and the response's notice (VerdictNotice) states the
// refusal plainly. A refused verdict never costs a strike: the record's
// claimRef marks the reviewer claim as ANSWERED and every reaper arm
// ends it without a failure increment (verdict_refusal.go). A fail
// verdict re-queues the story to backlog (requeue.go): the reviewer's
// claim ends, nothing is minted (so no gate and no exemption — #2720's
// slot-gate exemption is gone), and the next claim passes the normal
// gates, picked ahead of never-started backlog and resuming the previous
// implementer when alive. At the review-round cap the story fails for a
// human instead (Transition "failed").
func (s *Service) RecordVerdict(ctx context.Context, actor Actor, taskID, shortIDOrID string, in VerdictInput, requestID string) (*Task, *Verdict, error) {
	ref := pick(taskID, shortIDOrID)
	t, err := s.resolveTaskForActor(ctx, actor, ref)
	if err != nil {
		return nil, nil, err
	}
	p, err := s.store.resolveProject(ctx, s.q(), "", t.ProjectID)
	if err != nil {
		return nil, nil, err
	}
	if err := requireOwner(actor, p.UserID, "task", ref); err != nil {
		return nil, nil, err
	}
	// #1947 (the verdict channel): the reviewer persona the engine
	// spawns is a WORKER session — an agent-surface caller whose ONE
	// authorized write is this verdict, keyed to the persona claim its
	// charter carries. An agent-surface RecordVerdict therefore requires
	// the in_review row's LIVE claim token (the reviewer's own): a
	// wrong or missing token refuses. The guard binds the CLAIM
	// CAPABILITY, not a session identity — the token is the same
	// capability the heartbeat/move-stage guards rely on. The
	// owner/REST surface keeps today's semantics (no token required).
	if isAgentSurface(actor.Surface) {
		if t.Stage != StageInReview || actor.ClaimToken == "" || t.ClaimToken == "" || actor.ClaimToken != t.ClaimToken {
			return nil, nil, &GuardError{Code: GuardClaimToken, Detail: "an agent-surface verdict requires the in_review row's live claim token (the spawned reviewer's own claim)"}
		}
	}
	if err := ValidateVerdict(in, t.AcceptanceCriteria); err != nil {
		return nil, nil, &GuardError{Code: "validation", Detail: err.Error()}
	}

	v := Verdict{Verdict: in.Verdict, Findings: in.Findings, Reviewer: in.Reviewer,
		EvidenceURL: in.EvidenceURL, TaskStage: t.Stage}
	target := StageDone
	if in.Verdict == VerdictFail {
		target = StageBacklog
		// The implementer must be idle before its seat is handed on: a
		// still-running turn is stopped (pause-mode abort, then HALT)
		// BEFORE the row moves (requeue.go). Pre-transaction: no network
		// I/O under the row lock; a later refusal only costs an abort of
		// a worker whose claim had already ended at review entry.
		if t.Stage == StageInReview && !t.PendingInput {
			s.haltRunningImplementer(ctx, t)
		}
	}

	var pendingNudge nudge
	buildOutcome := func(applied bool, transition, resultingStage string) map[string]any {
		out := map[string]any{
			"verdict": v.Verdict, "reviewer": v.Reviewer, "findings": v.Findings,
			"evidenceUrl": v.EvidenceURL,
			"applied":     applied, "transition": transition,
			"taskStage": v.TaskStage, "resulting_stage": resultingStage,
		}
		if !applied {
			out["refusalReason"] = v.RefusalReason
			out["nextStep"] = v.NextStep
		}
		return out
	}
	outcome, dup, err := (&eventWriter{svc: s, projectID: p.ID, requestID: requestID, action: "review_verdict", itemKind: "task", itemID: t.ID, actor: actor}).run(ctx, func(tx pgx.Tx) (map[string]any, error) {
		// The pre-verdict row, locked (tsk-tonal-sitar-generates): a
		// reviewer may hold an event-wait (ci_green on the PR under
		// review), and the verdict is its answer — the wait must not
		// outlive it on either outcome.
		pre, perr := s.store.taskForUpdate(ctx, tx, t.ID)
		if perr != nil {
			return nil, perr
		}
		var res moveStageResult
		var n nudge
		var txErr error
		if in.Verdict == VerdictFail {
			res, n, txErr = s.verdictRequeueTx(ctx, tx, actor, t.ID, in.EvidenceURL)
		} else {
			res, n, txErr = s.moveStageTx(ctx, tx, actor, t.ID, target, in.EvidenceURL, nil, nil)
		}
		pendingNudge = n
		if txErr != nil {
			var guard *GuardError
			if errors.As(txErr, &guard) {
				if cerr := clearVerdictWaitTx(ctx, tx, pre, actor, in.Verdict, false); cerr != nil {
					return nil, cerr
				}
				// The refusal IS an outcome, not an error: the record
				// persists, the task stays put, the chain shows why.
				// tsk-salted-hurdle-covers: the record carries the reason
				// + the reviewer's next step, and the claimRef marker (the
				// live claim's token hash) that tells every reaper arm this
				// reviewer ALREADY ANSWERED — its claim ends without a
				// strike (verdict_refusal.go).
				v.Applied = false
				v.Transition = "refused:" + guard.Code
				v.RefusalReason = guard.Detail
				v.NextStep = verdictRefusalNextStep(in.Verdict, guard.Code, unmetCriteria(t), in.EvidenceURL == "")
				out := buildOutcome(false, v.Transition, v.TaskStage)
				var ref *string
				if qerr := tx.QueryRow(ctx, verdictClaimRefSQL, t.ID).Scan(&ref); qerr != nil && !errors.Is(qerr, pgx.ErrNoRows) {
					return nil, qerr
				}
				if ref != nil {
					out["claimRef"] = *ref
				}
				return out, nil
			}
			return nil, txErr // db-class failures roll back — no phantom verdicts
		}
		v.Applied = true
		v.Transition = res.ResultingStage // backlog, or failed at the review-round cap
		pendingNudge = n
		if cerr := clearVerdictWaitTx(ctx, tx, pre, actor, in.Verdict, true); cerr != nil {
			return nil, cerr
		}
		return buildOutcome(true, v.Transition, res.ResultingStage), nil
	})
	if err != nil {
		return nil, nil, err
	}
	if dup != nil {
		// 200-with-original (§4.2): a replayed requestId returns the
		// ORIGINAL outcome from the event row, not a freshly-built row.
		if orig := dup.Result; orig != nil {
			if b, err := json.Marshal(orig); err == nil {
				var original Verdict
				if json.Unmarshal(b, &original) == nil && original.Verdict != "" {
					out, err := s.store.resolveTask(ctx, s.q(), p.ID, t.ID)
					if err != nil {
						return nil, &original, err
					}
					s.translateTaskReads(ctx, out)
					return out, &original, nil
				}
			}
		}
	}
	_ = outcome
	// Deliveries fire only AFTER commit (r1-C5); the bounce's fresh
	// claim nudge and the done-cascade drive ride the established paths.
	pendingNudge.fire(ctx, s)
	if !v.Applied {
		verdictTransitionRefusals.WithLabelValues(string(v.Verdict), strings.TrimPrefix(v.Transition, "refused:")).Inc()
	}
	if v.Applied && v.Transition == StageDone {
		s.pokeDrive(p.ID)
	}
	out, err := s.store.resolveTask(ctx, s.q(), p.ID, t.ID)
	if err != nil {
		return nil, &v, err
	}
	// #1922: the verdict echo rides the read-edge phrase translation.
	s.translateTaskReads(ctx, out)
	return out, &v, nil
}

// unmetCriteria lists the 0-based indices of the task's unmet
// acceptance criteria (the done_guard refusal's next-step pointer).
func unmetCriteria(t *Task) []int {
	var out []int
	for i, c := range t.AcceptanceCriteria {
		if !c.Met {
			out = append(out, i)
		}
	}
	return out
}

// clearVerdictWaitTx ends a reviewer's event-wait at its verdict
// (tsk-tonal-sitar-generates): the verdict IS the reviewer's answer to
// whatever it waited on. An applied verdict's transition already
// cleared the columns (updateStageTx / bounceTx); a REFUSED verdict
// leaves the row in_review under the answered claim, so the wait is
// cleared here — otherwise the event-wait hold would keep an answered
// reviewer's claim alive up to EventWaitMax instead of letting the
// reaper release it strike-free (verdict_refusal.go). Both outcomes
// audit wait_cleared{cleared:verdict} for the broker's orphan trail.
func clearVerdictWaitTx(ctx context.Context, tx pgx.Tx, pre *Task, actor Actor, verdict VerdictKind, applied bool) error {
	if pre == nil || pre.WaitOn != WaitOnEvent {
		return nil
	}
	if !applied {
		if _, err := tx.Exec(ctx, `
			UPDATE tasks SET wait_on=NULL, wait_reason=NULL, updated_at=now()
			WHERE id=$1 AND stage=$2 AND wait_on='event'`, pre.ID, pre.Stage); err != nil {
			return err
		}
	}
	_, err := recordEventTx(ctx, tx, pre.ProjectID, waitEventID(pre.ID, pre.ClaimToken, time.Now().UnixNano(), 0), "wait_cleared",
		"task", pre.ID, actor, map[string]any{"task_id": pre.ID, "cleared": "verdict", "verdict": string(verdict), "applied": applied})
	return err
}

// RenderVerdictChain renders the charter/message-shared iteration
// history block: every prior verdict + its findings. The fresh-spawn
// charter (app/board_spawner.go) and the #1959 re-dispatch message
// (bounceRedispatchText) render the SAME block — the previous
// implementer sees byte-equivalent findings whether it is re-dispatched
// or replaced. When the latest APPLIED verdict is a fail (the reason the
// story was re-queued, requeue.go), its findings lead the block so the
// next worker sees what to fix first.
func RenderVerdictChain(verdicts []Verdict) string {
	if len(verdicts) == 0 {
		return ""
	}
	var b strings.Builder
	if last := latestAppliedVerdict(verdicts); last != nil && last.Verdict == VerdictFail {
		fmt.Fprintf(&b, "LATEST REVIEW FAILED (reviewer %s) — the story was re-queued for these findings; fix them first:\n", last.Reviewer)
		renderFindings(&b, last.Findings, "  ")
		b.WriteString("\n")
	}
	b.WriteString("PRIOR REVIEW VERDICTS (address every outstanding finding):\n")
	for _, v := range verdicts {
		fmt.Fprintf(&b, "  - %s by %s", v.Verdict, v.Reviewer)
		if !v.Applied {
			fmt.Fprintf(&b, " (transition refused: %s)", v.Transition)
		}
		fmt.Fprintln(&b)
		renderFindings(&b, v.Findings, "      ")
	}
	b.WriteString("\n")
	return b.String()
}

// latestAppliedVerdict is the chain's last verdict whose transition
// applied (nil when none did).
func latestAppliedVerdict(verdicts []Verdict) *Verdict {
	for i := len(verdicts) - 1; i >= 0; i-- {
		if verdicts[i].Applied {
			return &verdicts[i]
		}
	}
	return nil
}

func renderFindings(b *strings.Builder, findings []VerdictFinding, indent string) {
	for _, f := range findings {
		crit := ""
		if f.CriterionIndex != nil {
			crit = fmt.Sprintf(" [criterion %d]", *f.CriterionIndex)
		}
		fmt.Fprintf(b, "%s%s: %s%s\n", indent, f.Severity, f.Pointer, crit)
	}
}

// TaskVerdicts renders the task's ordered verdict chain (the record
// PR-B2 embeds in the next claimant's charter envelope). Owner
// perimeter identical to the task read.
func (s *Service) TaskVerdicts(ctx context.Context, actor Actor, taskID, shortIDOrID string) ([]Verdict, error) {
	t, err := s.resolveTaskForActor(ctx, actor, pick(taskID, shortIDOrID))
	if err != nil {
		return nil, err
	}
	p, err := s.store.resolveProject(ctx, s.q(), "", t.ProjectID)
	if err != nil {
		return nil, err
	}
	if err := requireOwner(actor, p.UserID, "task", pick(taskID, shortIDOrID)); err != nil {
		return nil, err
	}
	rows, err := s.q().Query(ctx, `
		SELECT payload, created_at FROM board_events
		WHERE project_id = $1 AND item_kind = 'task' AND item_id = $2 AND action = 'review_verdict'
		ORDER BY created_at ASC`, p.ID, t.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Verdict, 0, 4)
	for rows.Next() {
		var payload []byte
		var at time.Time
		if err := rows.Scan(&payload, &at); err != nil {
			return nil, err
		}
		var rec Verdict
		if err := json.Unmarshal(payload, &rec); err != nil {
			return nil, fmt.Errorf("board: verdict payload decode: %w", err)
		}
		rec.Timestamp = at
		out = append(out, rec)
	}
	return out, rows.Err()
}
