// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package session

import "strings"

// providerrefusal.go — the provider POLICY refusal (2026-12-27, workspace
// aacdc929): Bedrock answered a gpt-6.2 step with a validationException
// "cyber_policy: This request has been flagged for potentially high-risk
// cyber activity". The refusal is PERMANENT for that request on that
// model, yet the turn-resume supervisor read the turn's failure as a
// platform infrastructure event, injected "[auto-resume] …" and replayed
// the same request into the same refusal — misleading, and tokens burned.
//
// The rule: a provider policy refusal is a PROVIDER_ERROR-family outcome
// with its own non-retryable code. It is never auto-resumed or
// auto-retried, and the user is told to switch the model or start a new
// session, never "send again".

// ErrCodeProviderPolicyRefusal is the non-retryable member of the
// provider-error family: the provider declined the request under its
// usage/safety policy. Resending the same request is refused the same way.
const ErrCodeProviderPolicyRefusal = "provider_policy_refusal"

// policyRefusalMarkers are lowercase substrings of the provider's own
// refusal text. Each is a provider's policy vocabulary, not a transport
// or capacity error — a 429, a 5xx or a severed stream never carries one.
var policyRefusalMarkers = []string{
	// Bedrock: validationException reasons carry the policy name.
	"cyber_policy",
	"flagged for potentially high-risk",
	"safety_check",
	"content_policy",
	"content policy",
	// Bedrock Guardrails / Anthropic output filtering.
	"blocked by content filtering",
	"content filtering policy",
	"guardrail intervened",
	// OpenAI / Azure OpenAI.
	"content_filter",
	"invalid_prompt",
	"usage policy",
	"usage policies",
	"responsibleaipolicyviolation",
}

// IsProviderPolicyRefusal reports whether a provider error (its type and
// message, either may be empty) is a usage/safety-policy refusal.
func IsProviderPolicyRefusal(errType, errMsg string) bool {
	s := strings.ToLower(errType + " " + errMsg)
	for _, m := range policyRefusalMarkers {
		if strings.Contains(s, m) {
			return true
		}
	}
	return false
}

// ProviderFailureCode is the provider-family outcome code for an observed
// provider error: ErrCodeProviderPolicyRefusal for a policy refusal, else
// ErrCodeProviderError.
func ProviderFailureCode(errType, errMsg string) string {
	if IsProviderPolicyRefusal(errType, errMsg) {
		return ErrCodeProviderPolicyRefusal
	}
	return ErrCodeProviderError
}

// infraLossMarkers are lowercase substrings of the PLATFORM-infrastructure
// loss class: the provider stream was severed under the turn (the #1732
// relay-router/api-roll cut — a 2.x harness reports it as
// provider.invalid-output "stream ended without finish_reason") or the
// connection dropped. These are the only provider-shaped failures whose
// cause is ABORTED_SYSTEM.
var infraLossMarkers = []string{
	"provider.invalid-output",
	"stream ended without finish_reason",
	"econnreset",
	"connection reset",
	"socket hang up",
	"fetch failed",
	"network error",
	"premature close",
}

// IsAutoResumeEligibleFailure is the auto-resume eligibility rule for a
// turn that ended FAILED with an error record (design 0081 §3B): only a
// platform-infrastructure loss (ABORTED_SYSTEM cause) is resumed. Every
// other provider error — a policy refusal, an invalid request, auth, a
// quota — is PROVIDER_ERROR: the same request fails the same way, so it
// is never replayed. A turn with NO error record is not this function's
// question (the caller's own infra-loss signal applies).
func IsAutoResumeEligibleFailure(errType, errMsg string) bool {
	if IsProviderPolicyRefusal(errType, errMsg) {
		return false
	}
	s := strings.ToLower(errType + " " + errMsg)
	for _, m := range infraLossMarkers {
		if strings.Contains(s, m) {
			return true
		}
	}
	return false
}
