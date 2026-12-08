// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// turn_resume.go — #1732 leg A2: the infra-loss abort-classification
// and ONE bounded auto-resume of an interrupted turn.
//
// The wire-proven asymmetry this component owns (real opencode 1.18.10
// probe, #1732; abort side from the #1722 probe):
//
//   - USER ABORT  emits session.error {name: "MessageAbortedError"}
//     BEFORE the idle burst — an EVENT;
//   - INFRA CUT   (provider stream severed mid-generation — the
//     relay-router/api-roll halt mechanism) emits NO session.error;
//     the assistant message completes with finish "unknown" and the
//     session settles idle cleanly — a FINISH.
//
// Therefore: finish "unknown" on a completed assistant turn, with no
// session.error observed for the session, is ROLL-CLASSIFIED loss —
// never a user abort. The supervisor re-prompts the session ONCE
// (bounded per-session budget + cooldown), never for user aborts, and
// never when the user has already re-engaged (a user message newer than
// the interrupted turn means the human took over).
//
// Dual-stack (the 2.4.5 port, #2238 consumer 3/4): the 2.x taxonomy
// carries the same asymmetry in first-class shapes — the turn terminal
// is session.step.ended with a finish value from the SAME enum as V1's
// message finish ("unknown" = the severed stream; "stop"/"length"/
// "tool-calls"/"content-filter" are clean ends), the user-abort marker
// is session.execution.interrupted {reason:"user"} plus a step.failed
// error terminal (the openapi-2.4.5 finish enum carries "error" for
// that leg — never "unknown"), and the user-takeover clock stamps on
// session.inbox.enqueued of a "user" item (V1's user-sent
// message.updated twin; a RESUME's own admission stamps it too, exactly
// as V1's own re-prompt did). The V1 and V2 taxonomies are disjoint
// (LEG 3, pinned by the taxonomy-disjointness gate), so both arms run
// on every frame and exactly one can ever match. The re-prompt itself
// is generation-dispatched at the prompter (OpenCodeClient.ResumeTurn):
// V1 POST /session/:id/message (admit-and-schedule, byte-identical to
// the pre-port wire), 2.x POST /api/session/:id/prompt with delivery
// "queue" (the queue-at-boundary replacement) and an IDEMPOTENT
// msg_-prefixed inbox id derived from the interrupted turn's assistant
// message — a re-drive (SSE replay after reconnect, a supervisor
// restart re-observing the same turn-end) re-POSTs the same id and the
// 2.x inbox dedupes server-side: one resume per interrupted turn,
// durable, exactly the V1 budget's semantics with a wire-native
// guarantee underneath.

import (
	"context"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode/wire"
)

// TurnResumeText is the single re-prompt sent on roll-classified loss.
// It lands as a user-visible message by design: the resume must be
// auditable in the transcript (the owner's amendment: infra-loss must
// never masquerade as silent user action).
const TurnResumeText = "[auto-resume] The previous turn was interrupted by a platform infrastructure event (not a user action). Please continue from where the response left off."

// v2ResumePromptIDPrefix builds the 2.x resume prompt's idempotency id
// from the interrupted turn's assistant message id: the inbox requires
// the msg_ prefix (spike §8), so the resume id is "msg_resume_" + the
// message id with its own msg_ prefix trimmed (msg_0002 →
// msg_resume_0002). A message id that does not carry the prefix is
// kept verbatim after the resume prefix. Deterministic by INPUT — the
// same interrupted turn always derives the same id, on any supervisor
// instance, across any restart (the re-drive dedup's source).
const v2ResumePromptIDPrefix = "msg_resume_"

// v2ResumePromptID derives the resume prompt's inbox id from the
// interrupted turn's assistant message id ("" for "" — no message
// identity, no idempotency: the 2.x arm then omits the id and the
// server assigns one; the supervisor's own budget still bounds fires).
func v2ResumePromptID(messageID string) string {
	if messageID == "" {
		return ""
	}
	return v2ResumePromptIDPrefix + strings.TrimPrefix(messageID, "msg_")
}

// Turn-resume bounds. The budget shape (per-session hourly cap + hard
// cooldown) guarantees a persistently-broken provider path can never
// hot-loop resumes: at most ResumeCooldown between attempts and at most
// ResumeHourlyCap attempts per rolling hour per session.
const (
	// ResumeCooldown is the minimum spacing between auto-resumes of one
	// session.
	ResumeCooldown = 10 * time.Minute
	// ResumeHourlyCap bounds auto-resumes per session per rolling hour.
	ResumeHourlyCap = 3
	// ErrorRecencyWindow: a session.error newer than the interrupted
	// turn's completion marks the turn user-aborted (or errored) — never
	// resumed. The window's width only needs to cover event reordering
	// on the wire (the abort burst's ~30ms, generously bounded).
	ErrorRecencyWindow = 5 * time.Minute
)

// turnResumePrompter is the action seam (OpenCodeClient satisfies it;
// tests fake it). resumeID is the 2.x idempotency key derived from the
// interrupted turn's assistant message (v2ResumePromptID): the V1 arm
// ignores it (V1's message POST has no id field — the wire stays
// byte-identical), the 2.x arm passes it as the prompt's inbox id so a
// re-drive of the SAME interrupted turn dedupes server-side.
type turnResumePrompter interface {
	ResumeTurn(ctx context.Context, sessionID, resumeID, text string) error
}

// turnResumeSupervisor classifies turn ends off the tracker's raw event
// feed and fires the bounded auto-resume.
type turnResumeSupervisor struct {
	// prompt executes the resume. Nil disables the supervisor (bare
	// tracker behavior — pre-#1732 constructions).
	prompt turnResumePrompter
	// watch is the #2045 prompt-path admission canary. Timeout-class
	// resume failures feed it (strike ring + restart escalation), and
	// a REPEATED failure within ResumeCooldown escalates the give-up
	// log to ERROR with wedge_suspect=true plus the suspects counter
	// (R4 — the incident's six silent WARNs). Defaults to the
	// process-wide pkgAdmissionWatch; injectable for tests.
	watch *admissionWatch
	// now is the clock seam (tests).
	now func() time.Time

	mu    sync.Mutex
	state map[string]*turnResumeSession
}

type turnResumeSession struct {
	// lastErrorAt is the last session.error observed for the session.
	lastErrorAt time.Time
	// lastUserMessageAt is the last user-sent message stamp.
	lastUserMessageAt time.Time
	// lastInterruptedAt is the last finish-unknown completion seen.
	lastInterruptedAt time.Time
	// lastInterruptedMsgID is the 2.x interrupted turn's assistant
	// message id — the resume prompt's idempotency key source (empty on
	// the V1 arm, which has no message identity on the turn-end event
	// and no inbox id to pass anyway).
	lastInterruptedMsgID string
	// lastResumeAt stamps fired resumes; resumes[] is the rolling-hour
	// budget ledger.
	lastResumeAt time.Time
	resumes      []time.Time
	// admissionFailures is the #2045 R4 ledger: timeout-class
	// resume-prompt failures, pruned to ResumeCooldown. The second
	// failure inside the window is the wedge-suspect escalation.
	admissionFailures []time.Time
}

func newTurnResumeSupervisor(prompt turnResumePrompter) *turnResumeSupervisor {
	return newTurnResumeSupervisorWithWatch(prompt, pkgAdmissionWatch)
}

// newTurnResumeSupervisorWithWatch is the test seam for an isolated
// canary (the production constructions share pkgAdmissionWatch).
func newTurnResumeSupervisorWithWatch(prompt turnResumePrompter, watch *admissionWatch) *turnResumeSupervisor {
	return &turnResumeSupervisor{
		prompt: prompt,
		watch:  watch,
		now:    time.Now,
		state:  map[string]*turnResumeSession{},
	}
}

// Observe classifies one raw /event payload (the tracker calls this in
// processEvent, before dialect parsing — same position as onRawEvent).
// Fires the resume SYNCHRONOUSLY when the classification lands: the
// tracker's read loop tolerates a bounded HTTP call here (the prompt is
// admit-and-schedule, milliseconds).
//
// Branch order matters: an assistant turn-end upsert ALSO matches
// ParseMessageLevelProgress's LLM-completed leg, so the turn-end parse
// must consume assistant completions first; the progress branch then
// sees user-sent messages in practice (the user-takeover clock).
func (s *turnResumeSupervisor) Observe(eventType string, props []byte) {
	if s == nil || s.prompt == nil {
		return
	}

	// The interrupted-turn finish (assistant terminal upserts only).
	if te, ok := wire.ParseAssistantTurnEnd(eventType, props); ok {
		if te.Finish != wire.TurnFinishUnknown {
			return
		}
		s.mu.Lock()
		st := s.stateFor(te.SessionID)
		st.lastInterruptedAt = s.now()
		now := s.now()
		eligible := s.eligibleLocked(st, now)
		s.mu.Unlock()
		if eligible {
			s.resume(te.SessionID)
		}
		return
	}

	// The abort marker: any session.error recency kills resume
	// eligibility for the session's interrupted turns.
	if se, ok := wire.ParseSessionError(eventType, props); ok {
		s.markError(se.SessionID)
		return
	}

	// User re-engagement: a user-sent message (the #1685 progress
	// definition's user leg) newer than a pending interruption cancels
	// the resume — the human took over.
	if sid, ok := wire.ParseMessageLevelProgress(eventType, props); ok {
		s.markUserMessage(sid)
	}

	// ---- The 2.x arms (the 2.4.5 port, #2238 consumer 3/4). The V1
	// and V2 taxonomies are DISJOINT (LEG 3, pinned by the
	// taxonomy-disjointness gate): a frame can never match a V1 arm
	// above and a V2 arm below, so both run on every frame and exactly
	// one can ever fire — no generation dispatch needed here, the same
	// generation-neutrality the tracker's own event arms use. ----

	// The 2.x turn terminal: session.step.ended (finish "unknown" = the
	// severed stream — the roll-classified loss, the SAME enum value
	// V1's message finish used) or session.step.failed (an error-typed
	// terminal: the user-abort burst's companion — never a silent cut;
	// it feeds the error clock, never a resume). err checks FIRST (the
	// parsers' drift contract: a matching type that fails to decode
	// returns ok=false WITH err — the tracker's own usage-arm shape).
	te, ok, err := wire.ParseAssistantTurnEndV2Props(eventType, props)
	if err != nil {
		// A turn-terminal frame that claims the type but fails to
		// decode is wire drift: LOUD, and never a classification
		// (a failed read must not read as a clean end — the #1310
		// rule).
		log.Warn("turn auto-resume: 2.x turn terminal undecodable — wire drift?",
			zap.String("eventType", eventType), zap.Error(err))
		return
	}
	if ok {
		if te.Failed {
			s.markError(te.SessionID)
			return
		}
		if te.Finish != wire.TurnFinishUnknown {
			return
		}
		s.mu.Lock()
		st := s.stateFor(te.SessionID)
		st.lastInterruptedAt = s.now()
		st.lastInterruptedMsgID = te.MessageID
		now := s.now()
		eligible := s.eligibleLocked(st, now)
		s.mu.Unlock()
		if eligible {
			s.resume(te.SessionID)
		}
		return
	}

	// The 2.x abort/error markers: session.execution.interrupted (the
	// FIRST-CLASS user abort — reason "user"; V1 needed the
	// MessageAbortedError heuristic for this) and session.execution.failed
	// (the explicit turn failure). Both stamp the error clock — the
	// #1732 amendment's hard rule, 2.x-first-class: user abort and
	// explicit failure never auto-resume. started/succeeded never stamp
	// (a clean turn is not an abort; the interrupted FINISH is the only
	// loss signal).
	ex, ok, err := wire.ParseExecutionV2Props(eventType, props)
	if err != nil {
		log.Warn("turn auto-resume: 2.x execution event undecodable — wire drift?",
			zap.String("eventType", eventType), zap.Error(err))
		return
	}
	if ok {
		switch ex.Outcome {
		case "interrupted", "failed":
			s.markError(ex.SessionID)
		}
		return
	}

	// The 2.x user-takeover clock: a USER prompt's inbox admission
	// (session.inbox.enqueued with item.type "user" — the user-sent
	// message.updated twin; the compaction inbox item never counts,
	// V1's summarize never stamped this clock either). The supervisor's
	// own resume admission stamps it too — exactly as V1's own
	// re-prompt did (the budget's built-in single-flight shape).
	in, inOK, err := wire.ParseInboxUserPromptV2Props(eventType, props)
	if err != nil {
		log.Warn("turn auto-resume: 2.x inbox admission undecodable — wire drift?",
			zap.String("eventType", eventType), zap.Error(err))
		return
	}
	if inOK {
		s.markUserMessage(in.SessionID)
	}
}

// markError stamps the session's error clock (the abort-marker leg:
// V1 session.error, 2.x execution.interrupted/failed + step.failed).
func (s *turnResumeSupervisor) markError(sessionID string) {
	if sessionID == "" {
		return
	}
	s.mu.Lock()
	st := s.stateFor(sessionID)
	st.lastErrorAt = s.now()
	s.mu.Unlock()
}

// markUserMessage stamps the session's user-message clock.
func (s *turnResumeSupervisor) markUserMessage(sessionID string) {
	if sessionID == "" {
		return
	}
	s.mu.Lock()
	st := s.stateFor(sessionID)
	st.lastUserMessageAt = s.now()
	s.mu.Unlock()
}

// eligibleLocked applies the full gate stack. Caller holds s.mu.
func (s *turnResumeSupervisor) eligibleLocked(st *turnResumeSession, now time.Time) bool {
	// Abort classification: a session.error within the recency window
	// means the turn's end was user-initiated (or explicitly errored) —
	// the #1732 amendment's hard rule: infra-loss must never count as
	// user abort, and user abort must never auto-resume.
	if !st.lastErrorAt.IsZero() && now.Sub(st.lastErrorAt) < ErrorRecencyWindow {
		return false
	}
	// Human takeover: a user message after the interrupted turn ended.
	if st.lastUserMessageAt.After(st.lastInterruptedAt) && !st.lastUserMessageAt.IsZero() {
		return false
	}
	// Cooldown + hourly budget.
	if !st.lastResumeAt.IsZero() && now.Sub(st.lastResumeAt) < ResumeCooldown {
		return false
	}
	kept := st.resumes[:0]
	for _, at := range st.resumes {
		if now.Sub(at) < time.Hour {
			kept = append(kept, at)
		}
	}
	st.resumes = kept
	return len(st.resumes) < ResumeHourlyCap
}

// resume fires the single bounded re-prompt: the fixed audit text via
// the prompter (OpenCodeClient.ResumeTurn — admit-and-schedule). The
// ledger is stamped ONLY on a successful prompt, so a wedged harness
// (prompt refused) stays eligible and the next interrupted turn retries
// within the same bounds. The 2.x arm carries the resume's idempotency
// id (resumeIDFor): the inbox dedupes a re-drive of the SAME
// interrupted turn server-side, underneath the in-memory budget.
//
// #2045 R4: a timeout-class failure additionally feeds the admission
// canary (strike ring), and the SECOND such failure inside
// ResumeCooldown escalates this give-up to ERROR with
// wedge_suspect=true and increments the suspects counter — the
// incident's signature (six silent WARNs for the wedged session over
// ~15 minutes, nothing escalated) can no longer disappear into WARN.
// Non-timeout failures never declare a suspect (R5).
func (s *turnResumeSupervisor) resume(sessionID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := s.prompt.ResumeTurn(ctx, sessionID, s.resumeIDFor(sessionID), TurnResumeText); err != nil {
		if classified := classifyAdmission(sessionID, err); classified != nil {
			s.watch.record(classified)
			if s.noteAdmissionFailure(sessionID, s.now()) {
				log.Error("turn auto-resume prompt failed repeatedly — session wedge-suspect (admission timeouts inside the cooldown window)",
					zap.String("sessionID", sessionID),
					zap.Bool("wedge_suspect", true),
					zap.Error(err))
				s.watch.noteSuspect(sessionID)
				return
			}
		}
		log.Warn("turn auto-resume prompt failed (roll-classified loss; bounded retry on the next interrupted turn)",
			zap.String("sessionID", sessionID), zap.Error(err))
		return
	}
	s.noteTurnResume(sessionID)
}

// noteAdmissionFailure records one timeout-class resume failure in the
// R4 ledger and reports whether this failure is the ≥2nd inside
// ResumeCooldown (the escalation trigger).
func (s *turnResumeSupervisor) noteAdmissionFailure(sessionID string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.stateFor(sessionID)
	kept := st.admissionFailures[:0]
	for _, at := range st.admissionFailures {
		if now.Sub(at) < ResumeCooldown {
			kept = append(kept, at)
		}
	}
	st.admissionFailures = append(kept, now)
	return len(st.admissionFailures) >= 2
}

// noteTurnResume records a fired resume (the ledger the eligibility
// gates consume).
func (s *turnResumeSupervisor) noteTurnResume(sessionID string) {
	s.mu.Lock()
	st := s.stateFor(sessionID)
	now := s.now()
	st.lastResumeAt = now
	st.resumes = append(st.resumes, now)
	s.mu.Unlock()
	log.Info("turn auto-resume fired (roll-classified loss)",
		zap.String("sessionID", sessionID))
	pkgOpsMetrics.RecordTurnResume(workspaceIDFromEnv())
}

func (s *turnResumeSupervisor) stateFor(sessionID string) *turnResumeSession {
	st, ok := s.state[sessionID]
	if !ok {
		st = &turnResumeSession{}
		s.state[sessionID] = st
	}
	return st
}

// resumeIDFor derives the 2.x idempotency key for the session's most
// recent interrupted turn ("" when the interrupted turn carried no
// assistant message identity — the 2.x arm then omits the id and the
// server assigns one; the supervisor's in-memory budget still bounds
// fires).
func (s *turnResumeSupervisor) resumeIDFor(sessionID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.state[sessionID]
	if st == nil || st.lastInterruptedMsgID == "" {
		return ""
	}
	return v2ResumePromptID(st.lastInterruptedMsgID)
}
