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
// Dual-stack (the 2.4.5 port, #2238 consumer 3/4): the 2.x wire carries
// the same asymmetry in OUTCOME-TYPED shapes — empirically resolved on
// the real 2.4.5 binary (r1 review tap + the persistent-severance
// probe): a severed provider stream is classified by the binary as
// session.step.failed {error: provider.*} and retried INTERNALLY (a
// transient cut self-heals — the supervisor must NOT interfere, or it
// would double-fire the turn); a persistent cut exhausts the retries
// and the turn terminates session.execution.failed {error} — the
// outcome-typed infra loss, the parity table's mapping of V1's
// assistant finish "unknown". The user-abort marker is
// session.execution.interrupted {reason: "user"} (first-class — no
// MessageAbortedError heuristic), with an abort-signature step.failed
// as its step companion. The step.ended finish "unknown" leg survives
// as the V1-shaped enum arm for any provider shape that surfaces it.
// The user-takeover clock stamps on session.inbox.enqueued of a "user"
// item (V1's user-sent message.updated twin; a RESUME's own admission
// stamps it too, exactly as V1's own re-prompt did). The V1 and V2
// taxonomies are disjoint (LEG 3, pinned by the taxonomy-disjointness
// gate), so both arms run on every frame and exactly one can ever
// match. The re-prompt itself is generation-dispatched at the prompter
// (OpenCodeClient.ResumeTurn, its construction-time pin): V1 POST
// /session/:id/message (admit-and-schedule, byte-identical to the
// pre-port wire), 2.x POST /api/session/:id/prompt with delivery
// "queue" (the queue-at-boundary replacement) and an IDEMPOTENT
// msg_-prefixed inbox id derived from the interrupted turn's last
// assistant message — a re-drive (SSE replay after reconnect, a
// supervisor restart re-observing the same turn-end) re-POSTs the
// same id and the 2.x inbox dedupes server-side: one resume per
// interrupted turn, durable, exactly the V1 budget's semantics with a
// wire-native guarantee underneath.

import (
	"context"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode/wire"
	"github.com/lenaxia/llmsafespaces/pkg/session"
	"github.com/lenaxia/llmsafespaces/pkg/session/agentmessage"
)

// TurnResumeText is the single re-prompt sent on roll-classified loss.
// It lands as a user-visible message by design: the resume must be
// auditable in the transcript (the owner's amendment: infra-loss must
// never masquerade as silent user action).
const TurnResumeText = "[auto-resume] The previous turn was interrupted by a platform infrastructure event (not a user action). Please continue from where the response left off."

// turnResumePrompt is TurnResumeText behind its v2 envelope (origin
// auto_resume — tsk-outland-yoke-covers: a "Continue" the owner did not
// type is labeled as such in the message itself). component names the
// firing leg (the opencode supervisor, pi's scan, the boot replay);
// eventID is the resume's idempotency id when it has one. The stamp
// cannot fail for these constants; if it ever did, the bare text still
// resumes the turn (and the send path logs origin "none").
//
//lsp:prompt-composer
func turnResumePrompt(component, eventID string) string {
	text, err := agentmessage.Stamp(TurnResumeText, agentmessage.Envelope{
		Origin:    agentmessage.OriginAutoResume,
		Component: component,
		EventID:   eventID,
	})
	if err != nil {
		log.Error("turn auto-resume: envelope stamp failed — resuming with the bare text", zap.Error(err))
		return TurnResumeText
	}
	return text
}

// Auto-resume components (the envelope's code-site label per leg).
const (
	componentTurnResume   = "agentd.turn_resume"
	componentTurnResumePi = "agentd.turn_resume_pi"
)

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
	// credResolver is awaitRuntimeCredentialReadiness's AWS credential
	// check seam; nil uses the real AWS SDK chain
	// (runtimeCredentialsLikelyReady's own default). Injectable for
	// tests (fakeCredentialResolver).
	credResolver awsCredentialsResolver
	// credGetenv is awaitRuntimeCredentialReadiness's env-lookup seam
	// (the AGENTD_CREDENTIAL_READINESS_GATE=0 disable switch);
	// defaults to credentialReadinessGetenv (the real os.Getenv
	// binding) when nil. Injectable for tests.
	credGetenv func(string) string
	// awaitingInput (TurnLifecycle.tla A1/G1, design 0081 §3C) reports
	// whether the session holds an unresolved durable ask: such a turn
	// ended INTERRUPTED_AWAITING_INPUT and is resumed by the user's
	// ANSWER (the recovered-answer resume) — a blind auto-resume here
	// would resume the same turn twice, the first time without the
	// answer. Nil = no durable asks wired (the pre-0081 behavior).
	awaitingInput func(sessionID string) bool
	// userStopHold reports whether a user's Stop holds auto-resume off
	// for the session (the authority's UserStopHold — a latched stop or
	// a stop inside the post-Stop window; tsk-spatial-coach-picnics). A
	// Stop refused while a turn was being admitted lands no abort, so
	// the abort-marker clock above never sees it. Nil = no authority.
	userStopHold func(sessionID string) bool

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
	// lastInterruptedMsgID is the session's most recent 2.x assistant
	// message id (the step-terminal ledger noteAssistantMessage keeps;
	// the execution verdicts that end a turn carry no message
	// identity) — the resume prompt's idempotency key source when the
	// terminal verdict fires (empty on the V1 arm, which has no
	// message identity on the turn-end event and no inbox id to pass
	// anyway).
	lastInterruptedMsgID string
	// lastStepErrType / lastStepErrMsg are the turn's last step.failed
	// error record (cleared by a clean step end): the eligibility rule's
	// fallback when the execution verdict carries no error of its own.
	lastStepErrType, lastStepErrMsg string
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
	//
	// The 2.x loss/abort mapping is EMPIRICALLY RESOLVED on the real
	// 2.4.5 binary (the r1 review tap + the persistent-severance
	// probe — the frames are pinned by the integration rows in
	// turn_resume_v2_integration_test.go): a severed provider stream is
	// classified BY THE BINARY as session.step.failed with a
	// provider-class error (provider.invalid-output, "stream ended
	// without finish_reason") and retried INTERNALLY — ~10 attempts
	// over ~85s of exponential backoff. A TRANSIENT cut heals via that
	// retry (the turn ends execution.succeeded — the supervisor must
	// NOT interfere; a re-prompt alongside the retry would double-fire
	// the turn). A PERSISTENT cut exhausts the retries and the turn
	// terminates session.execution.failed {error} — the OUTCOME-TYPED
	// infra loss, exactly the parity table's row ("assistant finish
	// unknown → session.execution.failed + session.step.failed
	// {error} — infra loss is outcome-typed, no finish-unknown
	// heuristic"). The user abort is session.execution.interrupted
	// {reason: user} (V1's MessageAbortedError heuristic, first-class).

	// The 2.x step terminals: session.step.ended / session.step.failed.
	// BOTH record the assistant-message ledger (execution events carry
	// no message identity — the resume's idempotency key derives from
	// the interrupted turn's LAST step terminal). Beyond the ledger:
	//
	//   - step.failed with a provider-class error is MID-TURN — the
	//     binary's retry owns it. NO fire (double-fire guard) and NO
	//     error-clock stamp: the clock would poison the very
	//     execution.failed resume that follows a persistent cut (the
	//     recency window spans the whole ~85s retry storm — the r1
	//     tap's finding).
	//   - step.failed with an ABORT-signature error ("aborted" — the
	//     user-abort burst's step companion, spike capture seq 12)
	//     stamps the error clock: the interrupt verdict follows at
	//     once, and the belt costs nothing.
	//   - step.ended finish "unknown" is the V1-shaped enum leg (the
	//     SAME finish vocabulary V1's message turn-end used — kept for
	//     whatever provider shape surfaces it; unobserved on 2.4.5,
	//     where the finish-less stream fails the step instead): the
	//     loss fires exactly as V1's message terminal did.
	//
	// err checks FIRST (the parsers' drift contract: a matching type
	// that fails to decode returns ok=false WITH err — the tracker's
	// own usage-arm shape).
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
			if isAbortSignatureError(te.ErrorType, te.ErrorMsg) {
				s.markError(te.SessionID)
			}
			s.mu.Lock()
			st := s.stateFor(te.SessionID)
			st.lastStepErrType, st.lastStepErrMsg = te.ErrorType, te.ErrorMsg
			s.mu.Unlock()
			s.noteAssistantMessage(te.SessionID, te.MessageID)
			return
		}
		s.mu.Lock()
		clean := s.stateFor(te.SessionID)
		clean.lastStepErrType, clean.lastStepErrMsg = "", ""
		s.mu.Unlock()
		if te.Finish != wire.TurnFinishUnknown {
			s.noteAssistantMessage(te.SessionID, te.MessageID)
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

	// The 2.x turn terminal — the EXECUTION verdict (the empirical
	// loss trigger): session.execution.failed is the outcome-typed
	// infra loss (the persistent cut's terminus — the resume fires
	// here); session.execution.interrupted is the first-class user
	// abort (V1's MessageAbortedError rule — the abort marker stamps
	// the error clock, never a resume; a platform-initiated interrupt
	// lands the same verdict and is equally intentional — V1's own
	// abort route twin). started/succeeded stamp nothing: a clean turn
	// is not an abort, and a step failure the binary's retry HEALED
	// (transient cut → succeeded) is exactly the non-interference
	// contract — the supervisor stays out of the binary's recovery.
	ex, ok, err := wire.ParseExecutionV2Props(eventType, props)
	if err != nil {
		log.Warn("turn auto-resume: 2.x execution event undecodable — wire drift?",
			zap.String("eventType", eventType), zap.Error(err))
		return
	}
	if ok {
		switch ex.Outcome {
		case "interrupted":
			s.markError(ex.SessionID)
		case "failed":
			s.mu.Lock()
			st := s.stateFor(ex.SessionID)
			st.lastInterruptedAt = s.now()
			now := s.now()
			errType, errMsg := ex.ErrorType, ex.ErrorMsg
			if errType == "" && errMsg == "" {
				errType, errMsg = st.lastStepErrType, st.lastStepErrMsg
			}
			eligible := failureResumeEligible(errType, errMsg) && s.eligibleLocked(st, now)
			s.mu.Unlock()
			if !failureResumeEligible(errType, errMsg) {
				log.Info("turn auto-resume skipped: the turn failed with a provider error, not a platform infrastructure loss — replaying it would fail the same way",
					zap.String("session", ex.SessionID), zap.String("errorType", errType),
					zap.Bool("policyRefusal", session.IsProviderPolicyRefusal(errType, errMsg)))
			}
			if eligible {
				s.resume(ex.SessionID)
			}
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

// noteAssistantMessage records the session's most recent assistant
// message id (the 2.x step terminals carry it; the execution verdicts
// that END a turn do not) — the ledger resumeIDFor reads when the
// turn's terminal verdict (session.execution.failed) fires the
// resume. Empty ids never overwrite: a turn whose steps carried no
// message identity keeps the ledger it has.
func (s *turnResumeSupervisor) noteAssistantMessage(sessionID, messageID string) {
	if sessionID == "" || messageID == "" {
		return
	}
	s.mu.Lock()
	st := s.stateFor(sessionID)
	st.lastInterruptedMsgID = messageID
	s.mu.Unlock()
}

// isAbortSignatureError reports whether a step.failed's error carries
// the user-abort signature — the 2.x twin of V1's MessageAbortedError
// name match. The spike capture's abort burst carries {"type":
// "aborted", "message": "Step interrupted"}; the substring match
// covers the family ("aborted", "AbortError", "MessageAbortedError")
// on either field. A provider-class error ("provider.invalid-output",
// "provider.*", timeouts) never matches — those are the loss class.
func isAbortSignatureError(errorType, errorMsg string) bool {
	return strings.Contains(strings.ToLower(errorType+errorMsg), "abort")
}

// failureResumeEligible is the explicit auto-resume eligibility rule for a
// turn that ended FAILED (design 0081 §3B): a failure with no error record
// keeps the #1732 infra-loss reading; a failure WITH one resumes only when
// that error is a platform-infrastructure loss (the severed-stream class,
// an ABORTED_SYSTEM cause). Every other provider error — a policy refusal
// above all (2026-12-27 aacdc929: Bedrock cyber_policy, replayed into the
// same refusal) — is PROVIDER_ERROR and is never replayed.
func failureResumeEligible(errType, errMsg string) bool {
	if errType == "" && errMsg == "" {
		return true
	}
	return session.IsAutoResumeEligibleFailure(errType, errMsg)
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
	s.resumeWithID(sessionID, s.resumeIDFor(sessionID))
}

// awaitRuntimeCredentialReadiness is resumeWithID's credential gate:
// retries runtimeCredentialsLikelyReady (via the shared
// awaitRuntimeCredentialReadinessBounded helper, credential_readiness.go)
// up to runtimeCredentialReadinessBudget (default 8s, env-overridable)
// before firing the resume regardless of the outcome -- never drops the
// resume itself, since a real interrupted turn must still get its one
// bounded re-prompt even if the credential chain stays down (the
// existing admission-timeout/wedge-suspect machinery further down
// resumeWithIDCtx is the backstop for a resume that still fails after
// this gate).
func (s *turnResumeSupervisor) awaitRuntimeCredentialReadiness() {
	getenv := s.credGetenv
	if getenv == nil {
		getenv = credentialReadinessGetenv
	}
	//nolint:contextcheck // resumeWithID has no caller ctx to thread (Observe is event-driven off the tracker's read loop, the same shape resumeWithIDCtx's own nolint documents) -- context.Background() here is explicit and deliberate, not a fabricated substitute for a real one
	awaitRuntimeCredentialReadinessBounded(context.Background(), s.credResolver, getenv, "turn auto-resume")
}

// resumeWithID is resume's explicit-id form: the runtime classification
// path passes resumeIDFor(sessionID) (the ledger's interrupted-turn
// message id); the #2420 boot-time replay passes the instruction-derived
// id through resumeWithIDCtx (the ctx-threading form — the boot pass
// owns a real ctx). Everything else is the ONE bounded-resume contract
// verbatim: the fixed audit text, the gate stack (error clock, takeover,
// cooldown, hourly cap), the ledger stamped only on success, the R4
// admission-canary feeding.
//
// Confirmed live (2026-12-25, a real v0.44.74 pod, ~6 minutes after a
// clean boot where the #2499 boot-time credential gate had already
// passed): this runtime path fired the exact same "AI.Error.Authentication:
// Missing auth credential: value" failure the #2499 boot gate exists to
// close, because this path -- Observe's live, event-driven classifier,
// which runs for the ENTIRE lifetime of the agentd process, not just at
// boot -- had no credential-readiness check of its own. #2499's gate
// only covers the ONE-TIME boot replay; a long-lived pod's turn can be
// interrupted and auto-resumed (a browser reconnect mid-generation, a
// roll-classified "lane torn" event) at any later point, and that fire
// was completely unprotected. runtimeCredentialsLikelyReady (new,
// credential_readiness.go) closes this with ONE fast, bounded,
// non-retried check per call; awaitRuntimeCredentialReadiness (above)
// is what RETRIES that check in a bounded loop (up to
// runtimeCredentialReadinessBudget, default 8s) before firing
// regardless -- the original shipped shape here was a single fixed
// grace delay (~1.75s total), confirmed live to still be too short;
// the bounded retry loop is the fix, not a change to
// runtimeCredentialsLikelyReady's own one-shot contract. Never drops
// the resume outright on a failed check -- that would silently lose a
// real interrupted turn -- it retries within the bound and fires
// regardless afterward (same "never block indefinitely" philosophy as
// the boot gate, with a shorter budget appropriate to running on the
// SSE read loop).
func (s *turnResumeSupervisor) resumeWithID(sessionID, resumeID string) {
	s.awaitRuntimeCredentialReadiness()
	//nolint:contextcheck // the runtime classification path has NO caller ctx to thread (Observe is event-driven off the tracker's read loop — the same shape the #1732 resume() landed with); the boot pass threads its real ctx through resumeWithIDCtx
	s.resumeWithIDCtx(context.Background(), sessionID, resumeID)
}

// resumeWithIDCtx is the ctx-threading form of the ONE bounded re-prompt
// fire (the #2420 boot pass owns a real ctx — its bounded read budget
// rides it; the runtime path's event-driven shape keeps resumeWithID).
func (s *turnResumeSupervisor) resumeWithIDCtx(ctx context.Context, sessionID, resumeID string) {
	if s == nil || s.prompt == nil {
		return
	}
	if s.awaitingInput != nil && s.awaitingInput(sessionID) {
		log.Info("turn auto-resume skipped: the turn ended awaiting the user's input — the answer resumes it (TurnLifecycle A1)",
			zap.String("sessionID", sessionID))
		return
	}
	if s.userStopHold != nil && s.userStopHold(sessionID) {
		return // a user Stop holds resume off (logged once by the hold)
	}
	promptCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resumeText := turnResumePrompt(componentTurnResume, resumeID)
	logPromptWrite(resumeText, sessionID)
	if err := s.prompt.ResumeTurn(promptCtx, sessionID, resumeID, resumeText); err != nil {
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

// replayPendingTurn is the #2420 boot-time replay's ONE fire (design
// 0080 §6.2 step 2): re-drive the session's cut-interrupted turn once,
// through the SAME #1732-A2 contract — the auditable TurnResumeText
// (infra-loss never masquerades as silent user action), the gate stack,
// the ledger stamp on success, and the idempotent
// msg_resume_<instructionID> inbox id derived from the interrupted
// turn's durable identity (the transcript's dangling instruction, not
// an assistant message that may never have persisted). instructionID
// "" (no durable identity) fires with the server-assigned id and leans
// on the sweep's own once-per-boot bound. Returns whether the fire
// landed. The sweep pass's ctx threads through (the fire inherits its
// deadline discipline, bounded to the 30s prompt budget on top).
func (s *turnResumeSupervisor) replayPendingTurn(ctx context.Context, sessionID, instructionID string) bool {
	if s == nil || s.prompt == nil || sessionID == "" {
		return false
	}
	s.mu.Lock()
	st := s.stateFor(sessionID)
	now := s.now()
	eligible := s.eligibleLocked(st, now)
	s.mu.Unlock()
	if !eligible {
		log.Info("turn boot replay: gates refused the session (takeover/cooldown/budget)",
			zap.String("sessionID", sessionID))
		return false
	}
	s.resumeWithIDCtx(ctx, sessionID, v2ResumePromptID(instructionID))
	s.mu.Lock()
	fired := !st.lastResumeAt.IsZero()
	s.mu.Unlock()
	return fired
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
