// Design 0081 §3B: the closed turn-outcome vocabulary, mirroring
// pkg/session TurnOutcomeCodes. Every failed terminal assistant turn
// carries one of these codes end to end (harness translation → agentd →
// API → here). The table is pinned against the shared fixture
// pkg/session/testdata/turn_outcomes.json (turnOutcome.test.ts), so a
// code added on one side without the other reddens.
export interface TurnOutcome {
  code: string;
  label: string;
  hint: string;
}

export const TURN_OUTCOMES: readonly TurnOutcome[] = [
  { code: "provider_error", label: "Turn failed", hint: "The provider returned an error. Send your message again to retry." },
  { code: "provider_timeout", label: "The model provider did not respond in time", hint: "The provider went silent and the turn hit its deadline. Send your message again to retry; if it keeps happening, the provider endpoint is unreachable or stalled." },
  { code: "empty_completion", label: "The model returned no content", hint: "Send your message again to retry." },
  { code: "aborted", label: "Stopped", hint: "You stopped this turn. Send a message to continue." },
  { code: "aborted_system", label: "Interrupted by a platform restart", hint: "This was not your action. Send \"continue\" to resume." },
  { code: "interrupted_awaiting_input", label: "Interrupted while waiting for your answer", hint: "Answer the question above to resume." },
  { code: "provider_policy_refusal", label: "The provider refused this request", hint: "The model's provider declined this request under its usage policy, and sending it again will be refused the same way. Switch to a different model or start a new session." },
];

// An unknown code (a newer backend) still renders as a failure, never as
// a clean completion — with no invented recovery advice.
const UNKNOWN_OUTCOME: TurnOutcome = { code: "", label: "Turn failed", hint: "" };

export function turnOutcome(code: string): TurnOutcome {
  return TURN_OUTCOMES.find((o) => o.code === code) ?? UNKNOWN_OUTCOME;
}

// EMPTY_COMPLETION_CODE is the render seam's last-line marker for a
// zero-part assistant turn that arrived with no envelope at all.
export const EMPTY_COMPLETION_CODE = "empty_completion";
