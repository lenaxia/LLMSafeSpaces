// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package session

// turnfailure.go — the harness-agnostic turn-failure contract
// (provider-exhaustion surfacing, 2026-12-13 incident): a provider
// error during generation (429 capacity exhaustion, 429 free-limit,
// 5xx, a mid-stream break) must surface as a FAILED-WITH-REASON turn,
// never a completed-empty one. The incident's shape: the provider
// rejected every generation, the harnesses recorded (or synthesized)
// assistant messages with ZERO parts and a clean stop reason, and the
// session transcript rendered four completed-empty turns in a row
// while the sidecar logs carried the verbatim `429 "No deployments
// available"` — the board saw lease-quiet, burned attempts, and four
// stories failed with empty failure overlays, none diagnosable from
// the session surface.
//
// The contract is ONE classifier + ONE error shape at the transcript
// surface, harness-agnostic: an assistant message that carries no
// parts is a failed turn. Both in-tree harnesses apply it where they
// translate their own wire into this package's Message (the adapter
// contract — a third harness complies by implementing the same rule
// over its own translation). The reason text carries the provider
// error VERBATIM when one was observed (the gateway's own words are
// the diagnosis — "No deployments available for selected model, Try
// again in 300 seconds" says more than any paraphrase), else the
// canonical zero-part reason.

const (
	// ErrCodeProviderError is the structured turn-failure error code:
	// the provider/generation layer failed. Shared by the explicit
	// stopReason=error mappings — the harness adapters' own error
	// markers — and the zero-part repair below.
	ErrCodeProviderError = "provider_error"
	// ErrCodeAborted is the user-abort marker — NOT a provider failure;
	// the zero-part repair must never overwrite it.
	ErrCodeAborted = "aborted"
	// ErrCodeAbortedSystem marks a turn the PLATFORM cut (a harness or
	// pod restart, an env/credential reload, a drain) — never the
	// user's stop. Stamped by agentd, which knows who interrupted
	// (design 0081 §3B), and by the read-time interrupted-turn repair
	// (AttachInterruptedTurn, #2596), which proves the cut from the
	// harness's LIVE registry: an open turn no running process owns.
	// A harness translation never infers it from the wire vocabulary.
	ErrCodeAbortedSystem = "aborted_system"
	// ErrCodeInterruptedAwaitingInput marks a turn that ended while a
	// question or permission it asked was still unanswered (a restart
	// lost the harness's ask). The ask itself survives as a recovered
	// pending input (design 0081 §3C).
	ErrCodeInterruptedAwaitingInput = "interrupted_awaiting_input"
	// DetailLostInputRecovered is the INTERRUPTED_AWAITING_INPUT detail
	// when agentd's lost-input reaper ended the BUSY turn so the dropped
	// question could be re-surfaced (TurnLifecycle.tla A3; the
	// 2026-12-27 ruling). Never ABORTED_SYSTEM: that tells the user to
	// retry, while the user's next action is to answer the recovered
	// question card, which resumes the turn.
	DetailLostInputRecovered = "lost_input_recovered"
	// ErrCodeEmptyCompletion is the zero-part turn with NO observed
	// error record and NO abort: the provider returned nothing (the
	// 2026-12-13 empty-200 gateway shape). Split from provider_error
	// (design 0081 §3B) so "empty assistant turn" is never the label
	// of an abort or of a failure whose reason was dropped.
	ErrCodeEmptyCompletion = "empty_completion"
	// ErrCodeProviderTimeout is the turn the provider never finished
	// within the platform's provider deadlines (#2585): no response
	// headers within the first-token bound, no streamed chunk within the
	// stall bound, or the request past its total bound. The harness
	// enforces the deadline on the request it holds (the platform renders
	// the bounds into every provider block) and records the timeout on the
	// message; the translation maps that record here. Split from
	// provider_error because the recovery differs: the provider did not
	// refuse, it went silent, and a hung upstream (a load-balancer black
	// hole, a stalled self-hosted endpoint) is the operator's to fix.
	ErrCodeProviderTimeout = "provider_timeout"

	// ZeroPartTurnReason is the canonical turn-failure reason when no
	// provider error text was observed: the generation ended with no
	// content at all (the 2026-12-13 empty-completion shape — some
	// gateways answer an exhausted backend with a 200 and an empty
	// body rather than the failure).
	ZeroPartTurnReason = "generation produced no content (empty assistant turn)"

	// PartialTurnReason is the canonical turn-failure reason for the
	// PARTIAL-stream death shape: content was emitted and the stream
	// broke mid-turn. The contract (design review refinement 2): the
	// turn carries the partial content PLUS a structured failure
	// marker — never a silent truncation. The verbatim provider error
	// rides when the harness recorded it; the canonical reason covers
	// the shapes where the failure verdict lived on a turn-end record
	// (the harness's own outcome vocabulary) with no error text on the
	// message.
	PartialTurnReason = "generation ended early — stream broke mid-turn (partial content preserved)"
)

// TurnFailureReason picks the transcript's failure reason: the observed
// provider error verbatim when present, else the canonical zero-part
// reason. Whitespace-only verbatim counts as absent.
func TurnFailureReason(verbatim string) string {
	for _, r := range verbatim {
		if r != ' ' && r != '\t' && r != '\n' && r != '\r' {
			return verbatim
		}
	}
	return ZeroPartTurnReason
}

// IsZeroPartAssistant reports whether m is the completed-empty turn
// shape: an assistant message with NO parts and no error attached.
// Tool-only turns (a tool call is a part) and already-failed turns
// (Error set) are not zero-part.
func IsZeroPartAssistant(m Message) bool {
	return m.Type == MessageAssistant && len(m.Parts) == 0 && m.Error == nil
}

// AttachTurnFailure returns m marked as a FAILED-WITH-REASON turn:
// Error{provider_error, verbatim} when a provider error was observed,
// else Error{empty_completion, the canonical zero-part reason}. Pure — callers reassign. The rule is
// total: an assistant message with no parts NEVER renders as a clean
// completed turn, and an existing error is preserved verbatim (the
// repair only fills the silent shape).
func AttachTurnFailure(m Message, verbatim string) Message {
	if !IsZeroPartAssistant(m) {
		return m
	}
	code := ProviderFailureCode("", verbatim)
	if !hasNonWhitespace(verbatim) {
		code = ErrCodeEmptyCompletion
	}
	m.Error = &Error{Code: code, Message: TurnFailureReason(verbatim)}
	return m
}

// TurnOutcomeCodes is the closed failure-outcome vocabulary a terminal
// assistant message's Error.Code carries end to end (design 0081 §3B):
// harness translation → agentd → API → frontend. A completed turn
// carries no error. Every layer pins against this list
// (testdata/turn_outcomes.json is the shared fixture the frontend
// render pins read too).
var TurnOutcomeCodes = []string{
	ErrCodeProviderError,
	ErrCodeProviderTimeout,
	ErrCodeEmptyCompletion,
	ErrCodeAborted,
	ErrCodeAbortedSystem,
	ErrCodeInterruptedAwaitingInput,
	ErrCodeProviderPolicyRefusal,
}

// IsTurnOutcomeCode reports whether code is in the closed vocabulary.
func IsTurnOutcomeCode(code string) bool {
	for _, c := range TurnOutcomeCodes {
		if c == code {
			return true
		}
	}
	return false
}

// hasNonWhitespace reports whether verbatim carries any real text
// (whitespace-only counts as absent — same rule as TurnFailureReason).
func hasNonWhitespace(verbatim string) bool {
	for _, r := range verbatim {
		if r != ' ' && r != '\t' && r != '\n' && r != '\r' {
			return true
		}
	}
	return false
}

// AttachPartialTurnFailure returns m marked as a FAILED-WITH-REASON
// turn while PRESERVING its parts: the partial-stream death shape —
// content was emitted, then the stream broke mid-turn, and the failure
// verdict lived somewhere the message's own error field never caught
// (a turn-end outcome record, a finish marker). The transcript keeps
// the partial content AND the structured failure marker; the verbatim
// provider error rides when observed, else the canonical partial
// reason. Pure — callers reassign. The rule never fires on zero-part
// messages (that shape is AttachTurnFailure's contract — a partial
// marker on an empty turn would lie about content existing) and never
// overwrites an existing error (the abort marker and an already-
// attached failure are preserved verbatim).
func AttachPartialTurnFailure(m Message, verbatim string) Message {
	if m.Type != MessageAssistant || len(m.Parts) == 0 || m.Error != nil {
		return m
	}
	reason := PartialTurnReason
	if hasNonWhitespace(verbatim) {
		reason = verbatim
	}
	m.Error = &Error{Code: ProviderFailureCode("", reason), Message: reason}
	return m
}

// InterruptedTurnReason is the canonical ABORTED_SYSTEM reason for a
// turn whose agent process died under it (#2596): the workspace
// container was OOM-killed or the harness crashed or was restarted
// mid-turn. The harness never wrote a turn end, so without this marker
// the turn silently vanished (no assistant reply, no error) and the
// session read busy forever.
const InterruptedTurnReason = "the agent restarted while this turn was running (for example after running out of memory), so the turn was interrupted before it finished"

// AttachInterruptedTurn ends an OPEN turn that no live process owns
// with the ABORTED_SYSTEM outcome (#2596). msgs is a chronological
// transcript whose tail is that turn. Pure: it returns the transcript
// to serve.
//
//   - A trailing assistant message with no error, or with only the
//     empty_completion heuristic, gains Error{aborted_system,
//     InterruptedTurnReason}. Its partial content is kept.
//   - A trailing assistant message that already carries a typed error
//     (provider_error, aborted, ...) keeps it: the harness's own
//     record is more specific.
//   - Otherwise (the harness died before it wrote any assistant
//     record, the J3 shape) one assistant message carrying only the
//     error is appended. Its id derives from the newest message's id
//     ("<id>_interrupted"), so repeated reads serve the same id.
func AttachInterruptedTurn(msgs []Message) []Message {
	if len(msgs) == 0 {
		return msgs
	}
	last := &msgs[len(msgs)-1]
	if last.Type == MessageAssistant {
		if last.Error == nil || last.Error.Code == ErrCodeEmptyCompletion {
			last.Error = &Error{Code: ErrCodeAbortedSystem, Message: InterruptedTurnReason}
		}
		return msgs
	}
	return append(msgs, Message{
		ID:        last.ID + "_interrupted",
		SessionID: last.SessionID,
		Type:      MessageAssistant,
		CreatedAt: last.CreatedAt,
		Error:     &Error{Code: ErrCodeAbortedSystem, Message: InterruptedTurnReason},
	})
}
