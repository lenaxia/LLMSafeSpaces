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

	// ZeroPartTurnReason is the canonical turn-failure reason when no
	// provider error text was observed: the generation ended with no
	// content at all (the 2026-12-13 empty-completion shape — some
	// gateways answer an exhausted backend with a 200 and an empty
	// body rather than the failure).
	ZeroPartTurnReason = "generation produced no content (empty assistant turn)"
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
// Error{provider_error, reason}. Pure — callers reassign. The rule is
// total: an assistant message with no parts NEVER renders as a clean
// completed turn, and an existing error is preserved verbatim (the
// repair only fills the silent shape).
func AttachTurnFailure(m Message, verbatim string) Message {
	if !IsZeroPartAssistant(m) {
		return m
	}
	m.Error = &Error{Code: ErrCodeProviderError, Message: TurnFailureReason(verbatim)}
	return m
}
