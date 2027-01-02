// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// wait.go — the typed-wait entry verb (claim-wait lifecycle, low-level
// design §2; migration 000060): board_wait, the WORKER surface's wait
// declaration. A wait is a claim-holder's statement, never a manager
// imposition — the claim token is the guard on every arm.
//
// waitOn='user' is today's 000050 flag-op enter, byte-identically:
// pending_input=true, pending_origin='worker', wait_on='user',
// wait_reason — the ladder freezes (the victims scan's NOT
// t.pending_input predicate is untouched), the exits stay the
// enumerated manager ones. move_stage(toStage=pending_input) keeps
// working as the alias (implicit wait_on='user').
//
// waitOn='event' is the NEW state: pending_input stays FALSE, the row
// stays in its stage with its claim (in_progress, or — tsk-tonal-sitar-
// generates — a reviewer's in_review claim), wait_on='event' + wait_reason go
// on the row, and the declarative condition is validated HERE (the
// closed grammar below) and recorded ONLY in the wait_declared event
// payload — the row stores the human prose; nothing executable ever
// crosses the worker surface. An ACTIVE event-wait's lapsed lease is
// HELD before the ladder (event_wait_hold.go — the 2026-12-27
// amendment of §3's "full ladder citizen" posture: no lapse arm, no
// sentinel, no wedge, no stuck_turn) until EventWaitMax, past which the
// wait escalates the owner question. No broker dependency:
// event-waits declare and sit; resolution is the wait-event-broker
// story's machinery consuming the wait_declared events minted here.

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// MaxWaitReasonBytes caps wait_reason prose (the textguard seam's field
// cap; the design's 512 — a reason is a pointer for humans, never a
// charter).
const MaxWaitReasonBytes = 512

// WaitOn vocabulary (migration 000060's CHECK constraint).
const (
	WaitOnUser  = "user"
	WaitOnEvent = "event"
)

// WaitCondition is a parsed declarative condition — DATA, never code
// (the broker compiles it into a gate script; the worker surface only
// ever sees this grammar). Primitive ∈ {pr_merged, ci_green,
// story_done}; Arg is a PR number (1..9 digits) or a tsk-… story short
// id per the primitive's argument class.
type WaitCondition struct {
	Primitive string `json:"primitive"`
	Arg       string `json:"arg"`
}

// String renders the canonical wire form (the grammar's spelling — the
// form the broker re-parses and the audit payload carries).
func (c WaitCondition) String() string {
	return c.Primitive + "(" + c.Arg + ")"
}

// waitConditionGrammar is the accepted-vocabulary error suffix every
// parse refusal carries (the textguard discipline: refuse loudly, name
// what IS accepted).
const waitConditionGrammar = `condition must be primitive "(" arg ")" with primitive ∈ {pr_merged, ci_green, story_done}; arg is a 1-9 digit PR number (pr_merged/ci_green) or a tsk-… story short id (story_done) — e.g. pr_merged(2101), ci_green(2101), story_done(tsk-ebony-javelin-tramps)`

// parseWaitCondition parses the closed v1 grammar (low-level design
// §4.1 — shared by the verb edge and the broker):
//
//	condition := primitive "(" arg ")"
//	primitive := "pr_merged" | "ci_green" | "story_done"
//	arg       := 1..9 digit run (PR number) | tsk-[a-z-]+ (story short id)
//
// pr_merged/ci_green take a PR number; story_done takes a story short
// id. The grammar is CLOSED: anything else refuses with the accepted
// vocabulary in the error (never a silent best-effort parse — nothing
// executable may cross the worker surface on a guess).
func parseWaitCondition(s string) (WaitCondition, error) {
	open := strings.IndexByte(s, '(')
	if open < 0 || !strings.HasSuffix(s, ")") || len(s) < open+3 {
		return WaitCondition{}, &GuardError{Code: GuardInput, Detail: "wait condition " + strconv.Quote(s) + " does not parse: " + waitConditionGrammar}
	}
	primitive := s[:open]
	arg := s[open+1 : len(s)-1]
	switch primitive {
	case "pr_merged", "ci_green":
		if !isPRNumber(arg) {
			return WaitCondition{}, &GuardError{Code: GuardInput, Detail: primitive + " takes a PR number (1-9 digits), got " + strconv.Quote(arg) + ": " + waitConditionGrammar}
		}
	case "story_done":
		if !isStoryShortID(arg) {
			return WaitCondition{}, &GuardError{Code: GuardInput, Detail: "story_done takes a tsk-… story short id (lowercase words + hyphens), got " + strconv.Quote(arg) + ": " + waitConditionGrammar}
		}
	default:
		return WaitCondition{}, &GuardError{Code: GuardInput, Detail: "unknown wait-condition primitive " + strconv.Quote(primitive) + ": " + waitConditionGrammar}
	}
	return WaitCondition{Primitive: primitive, Arg: arg}, nil
}

// isPRNumber: a canonical positive decimal, 1..9 digits (no zero PR,
// no leading zeros — GitHub PR numbers are positive integers in their
// canonical spelling; "07" is a different string, not a different PR).
func isPRNumber(s string) bool {
	if len(s) < 1 || len(s) > 9 || s[0] == '0' {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// isStoryShortID: the tsk-[a-z-]+ class (design §4.1's literal — the
// phrase form's lowercase word run; resolution is the broker's job,
// the grammar only pins the shape).
func isStoryShortID(s string) bool {
	if len(s) < 5 || !strings.HasPrefix(s, "tsk-") {
		return false
	}
	for i := 4; i < len(s); i++ {
		c := s[i]
		if (c < 'a' || c > 'z') && c != '-' {
			return false
		}
	}
	return true
}

// composePendingWaitReason is the #2127 auto-stage's wait_reason
// composer: the coupling knows WHAT the worker is blocked on (the
// source's per-kind counts), and the waiting surface should say it —
// "worker session holds an unanswered permission ask" reads; the
// counts ride the audit event. Both classes name themselves; a
// stateless truth composes the generic line (never empty — the dress
// is the visibility).
// pendingWaitReasonPrefix is the composed reason's stable head — the
// SINGLE definition the composer and the stage arm's refresh predicate
// share. It marks a wait_reason the COUPLING wrote: a refresh may only
// rewrite a reason carrying this prefix (class transitions); a DECLARED
// reason (board_wait's own prose — richer, worker-authored) never
// matches and is never clobbered by the coupling.
const pendingWaitReasonPrefix = "worker session holds"

func composePendingWaitReason(st PendingInputState) string {
	switch {
	case st.PendingPermissions > 0 && st.PendingQuestions > 0:
		return pendingWaitReasonPrefix + " unanswered permission and question asks (waiting on a human)"
	case st.PendingPermissions > 0:
		return pendingWaitReasonPrefix + " an unanswered permission ask (waiting on a human)"
	case st.PendingQuestions > 0:
		return pendingWaitReasonPrefix + " an unanswered question ask (waiting on a human)"
	default:
		return pendingWaitReasonPrefix + " an unanswered ask (waiting on a human)"
	}
}

// composeAskLoopWaitReason is the 0073 §3.3 F2 escalation's dress: the
// repeated-ask orbit's terminus parks as an OWNER question, and the
// waiting surface (board_health's pending section reads wait_reason
// verbatim) must name the orbit class — "ask loop" — with the count
// and the cap, so the owner sees exactly what tripped. It deliberately
// does NOT carry the stage composer's prefix: an ask_loop row is an
// owner question, not a live-ask dress, and the prefix is the
// clobber-predicate's key — the stage arm's refresh leg can never
// rewrite this reason back into a worker wait.
func composeAskLoopWaitReason(episodes, cap int) string {
	return fmt.Sprintf("ask loop: the worker session resolved %d ask-resolution cycles in this claim (cap %d) — the owner decides whether it keeps asking",
		episodes, cap)
}

// composeWaitingOn renders the wire's composed prose (low-level design
// §2.3): the event-wait's reason bare ("PR 2083 merge"), the user-wait
// prefixed ("user: runtime bump scope" — the human is the blocker,
// the reason names what they hold). Empty wait_on composes nothing.
func composeWaitingOn(waitOn, waitReason string) string {
	switch waitOn {
	case WaitOnUser:
		if waitReason == "" {
			return WaitOnUser
		}
		return WaitOnUser + ": " + waitReason
	case WaitOnEvent:
		return waitReason
	}
	return ""
}

// waitEventID builds the wait lifecycle's deterministic event ids
// (low-level design §2.1): wait:<taskID>:<claimToken>:<unix-nanos> —
// the persona-escalation nanos precedent, so a within-episode
// re-declaration gets its OWN event (replays converge by the guards:
// the second event-wait refuses wait_already_declared; the flag-op
// refuses already-flagged). seq separates the (rare) cleared+declared
// pair a conversion writes inside one transaction.
func waitEventID(taskID, claimToken string, nanos int64, seq int64) string {
	return "wait:" + taskID + ":" + claimToken + ":" + strconv.FormatInt(nanos+seq, 10)
}

// validateWaitReason runs the textguard seam over wait_reason: the
// 512-byte cap, the corruption heuristics, and the whole-value
// placeholder-token scan (#1820 discipline — a placeholder reason is
// the emission-corruption substitute, never a wait statement).
//
// #2203 (review round 1): the composer's prefix (pendingWaitReason
// Prefix) is the coupling's RESERVED namespace. The coupling's resume
// guard keys on it to tell its own parks from declared waits — a
// declared reason carrying the prefix would be indistinguishable from
// a park the coupling staged, and the resume arm would clear it on the
// next quiet-registry sweep (exactly the defect this fix kills,
// resurrected through one forgeable prose prefix — the phrasing is
// worker-visible on board_health/reads, so the collision needs no
// adversary, only imitation). The verb is the only writer that could
// forge the key: refuse it here and the discriminator stays
// single-key and unforgeable.
func validateWaitReason(reason string) error {
	if err := validateTextField("wait_reason", reason, MaxWaitReasonBytes); err != nil {
		return err
	}
	if IsPlaceholderClass(reason) {
		return seedFieldPlaceholderError("wait_reason")
	}
	if strings.HasPrefix(reason, pendingWaitReasonPrefix) {
		return &GuardError{Code: GuardInput, Detail: "wait_reason may not begin with " + strconv.Quote(pendingWaitReasonPrefix) +
			" — that prefix is the pending-coupling's reserved marker (the auto-staged ask-wait's dress, which the coupling itself resumes when the asks resolve); a declared reason is your own prose: name what the owner is being asked to decide"}
	}
	return nil
}

// DeclareWait is board_wait — the typed-wait entry verb (worker
// surface, claim token required on every arm). waitOn='user' enters
// today's pending_input flag-op byte-identically (plus the typed
// dress); waitOn='event' parks the claim on a declarative condition
// the platform (the wait-broker, a later story) resolves. Any
// worker-anchored advance clears the wait — the exits are the stage
// machine's, never this verb's (a wait has no self-exit; the worker
// either advances, or the enumerated exits move the row).
func (s *Service) DeclareWait(ctx context.Context, actor Actor, taskID, shortIDOrID, waitOn, waitReason, condition, requestID string) (*Task, error) {
	// Argument validation at the verb edge, loudly, before any row is
	// touched (the grammar is closed HERE — nothing unparseable ever
	// reaches the event the broker consumes).
	switch waitOn {
	case WaitOnUser:
		if condition != "" {
			return nil, &GuardError{Code: GuardInput, Detail: "waitOn='user' takes no condition — a user-wait's exit is the human's decision, not a declarative event (drop the condition, or declare waitOn='event')"}
		}
	case WaitOnEvent:
		if _, err := parseWaitCondition(condition); err != nil {
			return nil, err
		}
	default:
		return nil, &GuardError{Code: GuardInput, Detail: "waitOn must be 'user' or 'event' (the typed-wait vocabulary, migration 000060), got " + strconv.Quote(waitOn)}
	}
	if waitOn == WaitOnEvent && strings.TrimSpace(waitReason) == "" {
		return nil, &GuardError{Code: GuardInput, Detail: "wait_reason is required on an event-wait — the reason is what every surface (wire, health, UI badge) shows for what the story needs"}
	}
	if err := validateWaitReason(waitReason); err != nil {
		return nil, err
	}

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

	ew := &eventWriter{svc: s, projectID: p.ID, requestID: requestID, action: "wait", itemKind: "task", itemID: t.ID, actor: actor}
	_, dup, err := ew.run(ctx, func(tx pgx.Tx) (map[string]any, error) {
		return s.declareWaitTx(ctx, tx, actor, t.ID, waitOn, waitReason, condition, &ew.extra)
	})
	if err != nil {
		return nil, err
	}
	_ = dup // 200-with-original: the reloaded row IS the original outcome
	out, err := s.store.resolveTask(ctx, s.q(), p.ID, t.ID)
	if err != nil {
		return nil, err
	}
	// #1922: the wait echo rides the read-edge phrase translation.
	s.translateTaskReads(ctx, out)
	return out, nil
}

// declareWaitTx performs one guarded wait declaration inside tx (the
// row is locked and re-read — server arbitration, the SetCriteriaMet
// posture): stage, token, and the wait-state guards re-run against the
// fresh row, then the typed write + the deterministic wait events land
// in the same transaction.
func (s *Service) declareWaitTx(ctx context.Context, tx pgx.Tx, actor Actor, taskID, waitOn, waitReason, condition string, pendingEvents *[]Event) (map[string]any, error) {
	cur, err := s.store.taskForUpdate(ctx, tx, taskID)
	if err != nil {
		return nil, err
	}
	// Stage guard: the verb enters a wait from LIVE WORK only — an
	// in_progress claim, or (event-waits only, tsk-tonal-sitar-generates)
	// the REVIEWER's in_review claim: a reviewer waiting on CI is the
	// designed event-wait case, and without the declaration the idle
	// reviewer was reaped as a stale lease every 5 minutes, striking the
	// story up to the attempts cap. A user-wait stays in_progress-only:
	// a reviewer's question already has its alias (move_stage
	// toStage=pending_input from in_review), and the flag's exits land
	// in_progress/backlog — never a verdict. Pause does NOT gate entry
	// (the flag-op's own rule: the question path stays open on a paused
	// row).
	if cur.Stage != StageInProgress && (waitOn != WaitOnEvent || cur.Stage != StageInReview) {
		if cur.Stage == StageInReview {
			return nil, &GuardError{Code: GuardStage, Detail: "board_wait waitOn='user' enters from in_progress only — a reviewer on an in_review claim may declare waitOn='event' (e.g. ci_green(<pr>)); a reviewer's question rides move_stage(toStage=pending_input)"}
		}
		return nil, &GuardError{Code: GuardStage, Detail: "board_wait enters a wait from in_progress (or, for event-waits, the reviewer's in_review claim) only — the row is " + cur.Stage + " (the flag-op alias move_stage(toStage=pending_input) keeps its own stage set)"}
	}
	// The in-flight guard, every arm: a wait is a claim-holder's
	// declaration (empty or stale tokens never match).
	if actor.ClaimToken == "" || actor.ClaimToken != cur.ClaimToken {
		return nil, &GuardError{Code: GuardClaimToken, Detail: "wait declarations require the row's live claim token (the in-flight guard from your charter envelope)"}
	}

	outcome := map[string]any{"task_id": taskID, "wait_on": waitOn}
	nanos := time.Now().UnixNano()

	switch waitOn {
	case WaitOnUser:
		// Byte-identical flag-op enter (the move_stage alias's write +
		// its already-flagged refusal), plus the typed dress. An
		// event-waiting row CONVERTS here: the flag wins, wait_on='user'.
		// THE PER-EPISODE RAISE EPOCH (review r0's residual finding):
		// the retraction makes DECLARED waits retractable — declare→
		// retract→re-declare is a same-attempts worker cycle, and the
		// attempts-keyed deterministic id replayed the first
		// declaration's, dropping the re-ask's question while the flag
		// sat set (the human never hears the re-ask). The epoch
		// (migration 000069's invariant: incremented at EVERY raise) is
		// the dimension here too — no raise path is exempt.
		var waitEpoch int
		err := tx.QueryRow(ctx, `
			UPDATE tasks SET pending_input=true, pending_origin='worker', wait_on='user', wait_reason=$2,
				pending_flag_epoch=pending_flag_epoch+1, updated_at=now()
			WHERE id=$1 AND stage='in_progress' AND NOT pending_input
			RETURNING pending_flag_epoch`, taskID, waitReason).Scan(&waitEpoch)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, &GuardError{Code: GuardStage, Detail: "the row moved or was already flagged — server-arbitrated refusal"}
			}
			return nil, err
		}
		// Today's flag audit: same shape as the alias's write, the
		// per-raise epoch dimensioning the id (000069) — ON CONFLICT DO
		// NOTHING keeps it inert as the tx-replay guard. The committed
		// event rides post-commit publication (§4.6): a question must
		// REACH the event plane to wake the story's subscribers — a
		// discarded recordEventTx result commits a row nobody hears (the
		// wake's silent hole; the e2e pin's first CI exposure). A replayed
		// id (no row, no view) publishes nothing.
		flagEvt, err := recordEventTx(ctx, tx, cur.ProjectID, engineEventID("flag", taskID, cur.Attempts)+":"+itoa(waitEpoch), "pending_input_flag",
			"task", taskID, actor, map[string]any{"task_id": taskID, "flag": true, "origin": "worker"})
		if err != nil {
			return nil, err
		}
		if pendingEvents != nil {
			*pendingEvents = append(*pendingEvents, flagEvt)
		}
		if cur.WaitOn == WaitOnEvent {
			// Conversion: the event-wait ended at the flag — audited so
			// the broker's orphan-clean sees the transition in the trail.
			if _, err := recordEventTx(ctx, tx, cur.ProjectID, waitEventID(taskID, cur.ClaimToken, nanos, 0), "wait_cleared",
				"task", taskID, actor, map[string]any{"task_id": taskID, "cleared": "user_conversion"}); err != nil {
				return nil, err
			}
			outcome["converted_from"] = WaitOnEvent
		}
		outcome["wait_reason"] = waitReason

	case WaitOnEvent:
		// Cap: ONE active event-wait per story — a live event-wait
		// refuses re-declaration (the advance clears; the next
		// declaration is the next episode).
		if cur.WaitOn == WaitOnEvent {
			return nil, &GuardError{Code: GuardWaitDeclared, Detail: "this story already carries an active event-wait — one per story (advance the row or clear the wait before declaring another)"}
		}
		cond, err := parseWaitCondition(condition)
		if err != nil {
			return nil, err
		}
		// A flagged row CONVERTS: the flag clears, wait_on='event', the
		// reason replaces the user-wait's (pendingCoupling's auto-stage
		// machinery keys on the flag — it must not re-stage the row out
		// from under the event-wait).
		// The stage predicate is the row's LOCKED stage (in_progress, or
		// the reviewer's in_review) — the server-arbitration belt.
		tag, err := tx.Exec(ctx, `
			UPDATE tasks SET wait_on='event', wait_reason=$2, pending_input=false, pending_origin=NULL, updated_at=now()
			WHERE id=$1 AND stage=$3 AND claim_token=$4`, taskID, waitReason, cur.Stage, cur.ClaimToken)
		if err != nil {
			return nil, err
		}
		if tag.RowsAffected() == 0 {
			return nil, &GuardError{Code: GuardStage, Detail: "the row moved — server-arbitrated refusal"}
		}
		if cur.PendingInput {
			if _, err := recordEventTx(ctx, tx, cur.ProjectID, waitEventID(taskID, cur.ClaimToken, nanos, 0), "wait_cleared",
				"task", taskID, actor, map[string]any{"task_id": taskID, "cleared": "event_conversion"}); err != nil {
				return nil, err
			}
			outcome["converted_from"] = WaitOnUser
		}
		// The declaration the broker consumes: condition DATA in the
		// payload, prose on the row — nothing executable crosses the
		// worker surface.
		if _, err := recordEventTx(ctx, tx, cur.ProjectID, waitEventID(taskID, cur.ClaimToken, nanos, 1), "wait_declared",
			"task", taskID, actor, map[string]any{
				"task_id": taskID, "wait_on": WaitOnEvent, "wait_reason": waitReason,
				"condition": map[string]any{"primitive": cond.Primitive, "arg": cond.Arg, "text": cond.String()},
			}); err != nil {
			return nil, err
		}
		outcome["wait_reason"] = waitReason
		outcome["condition"] = cond.String()
	default:
		return nil, &GuardError{Code: GuardInput, Detail: "waitOn must be 'user' or 'event'"}
	}
	return outcome, nil
}
