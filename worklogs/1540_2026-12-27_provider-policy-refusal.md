# Provider policy refusals are never auto-resumed (2026-12-27, aacdc929)

## Incident

Workspace aacdc929 (v0.44.79), session `ses_d4a88616affel6z8uVEMO1o6Yj`, model `amazon-bedrock/global.openai.gpt-6.2-sol`:

- 2:02:38 PM PT: the step failed `provider.invalid-request` with Bedrock's `validationException`, "cyber_policy: This request has been flagged for potentially high-risk cyber activity".
- 2:03:02 PM PT: agentd's turn-resume supervisor (#1732) injected `[auto-resume] The previous turn was interrupted by a platform infrastructure event (not a user action)`.
- 2:04:50 PM PT: the resumed turn hit the same refusal.

Cause: the 2.x arm fired a resume on every `session.execution.failed`, whatever its error. The #1732 premise ("execution.failed = the persistent severed-stream cut") held for the stream-cut probe, not for a provider that rejected the request outright.

## Fix

1. **Classification** (`pkg/session/providerrefusal.go`): `IsProviderPolicyRefusal` matches the providers' own policy vocabulary (Bedrock `cyber_policy` / `safety_check` / guardrails, OpenAI `content_filter` / `invalid_prompt` / usage policy, Anthropic content filtering). `ProviderFailureCode` maps it to the new non-retryable `provider_policy_refusal` outcome code (the closed vocabulary from #2558), else `provider_error`. Applied in the opencode V2 translation (step error and idle verdict), the zero-part and partial-turn repairs, and the pi translations.
2. **Auto-resume eligibility** (`turn_resume.go` `failureResumeEligible`): a FAILED turn resumes only when its error is a platform-infrastructure loss (the severed-stream / connection-drop class, an ABORTED_SYSTEM cause). Any other provider error is PROVIDER_ERROR and is never replayed. The error comes from the execution verdict, else from the turn's last `step.failed` record. A failure with no error record anywhere keeps the #1732 reading. The wire's `ExecutionV2` now carries the verdict's `{type, message}`.
3. **Board**: `ClassifyGenerationCause` escalates a policy refusal even when a 429/"retry after" shape wraps it (no cooldown re-attempt).
4. **UI**: the outcome table shows "The provider refused this request", the provider's text verbatim, and "Switch to a different model or start a new session", never "send again".

## Tests (each verified to fail without its fix)

- `TestV2TurnResume_EligibilityByFailureCause` (the sanitized aacdc929 frames in `pkg/session/testdata/provider_policy_refusal.json`): refusal on the verdict and on the step only → 0 resumes; non-policy invalid request → 0; severed stream and no-error → 1. Red with the rule removed, and red on the step-only row with the step fallback removed.
- `TestProviderFailureClassification`, `TestAttachTurnFailure_PolicyRefusalCarriesItsCode`, `TestTranslateV2History_PolicyRefusalCarriesTheNonRetryableCode`, `TestClassifyGenerationCause_PolicyRefusalIsNeverRetried`.
- Frontend: `MessageBubble.turnFailure.test.tsx` and the shared-fixture pin in `turnOutcome.test.ts`.

## Model (review r1)

`spec/tla/GenerationBreaker.tla` mirrors `ClassifyGenerationCause`'s order, so the new arm is modeled: a `refusal429` verbatim (a policy refusal wrapped in a 429 + retry-after shape) classifies `unknown`, and the new invariant `PolicyRefusalNeverRetried` pins it. TLC v1.8.0: green, 8,244 distinct states (unchanged, so `models.tsv` stays). Mutation M7, mapping the refusal `retryable`, makes it fail ("The invariant of PolicyRefusalNeverRetried is equal to FALSE").

## Not covered

V1 (1.x) already blocks resume on a `session.error` within the recency window, so a V1 policy refusal never resumed; unchanged.
