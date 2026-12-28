// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// generation_cause_class_test.go — the cause-class-to-policy map's
// classifier pins (PG-free, pure function; 2026-12-13 provider-
// exhaustion incident, the design review's refinement 1). A retryable
// capacity 429 must NOT escalate to the terminus: only a capacity 429
// WITH the provider's own Retry-After signal cooldowns; unresolvable
// config outranks it; the bare quota-429 (no hint — the sibling
// harness story fails quota-429s fast), 5xx, and the silent
// empty-completion are unknown → escalate.

import (
	"testing"
	"time"
)

func TestClassifyGenerationCause(t *testing.T) {
	cases := []struct {
		name     string
		verbatim string
		class    GenerationCauseClass
		policy   GenerationPolicy
		after    time.Duration
	}{
		{
			// #2585: the provider deadline's verbatims (opencode 2.5.1,
			// pkg/agent/opencode/testdata/v2_provider_deadline_errors_2_5_1.json):
			// a silent provider the harness already retried is the unknown
			// class (GenerationBreaker.tla Verbatim "timeout"), escalated.
			name:     "provider_deadline_headers",
			verbatim: `Timed out waiting for response headers`,
			class:    GenerationCauseUnknown, policy: GenerationPolicyEscalate,
		},
		{
			name:     "provider_deadline_data",
			verbatim: `Timed out waiting for response data`,
			class:    GenerationCauseUnknown, policy: GenerationPolicyEscalate,
		},
		{
			name:     "capacity429_with_retry_window",
			verbatim: `429 "No deployments available for selected model, Try again in 300 seconds. Passed model=glm-5.3-flash"`,
			class:    GenerationCauseRetryable, policy: GenerationPolicyCooldown, after: 300 * time.Second,
		},
		{
			name:     "retry_after_header_prose",
			verbatim: `rate limit exceeded, Retry-After: 45`,
			class:    GenerationCauseRetryable, policy: GenerationPolicyCooldown, after: 45 * time.Second,
		},
		{
			name:     "retry_window_bounded_at_cap",
			verbatim: `429 slow backend, try again in 86400 seconds`,
			class:    GenerationCauseRetryable, policy: GenerationPolicyCooldown, after: time.Hour,
		},
		{
			name:     "capacity_signal_without_parseable_window_gets_default",
			verbatim: `429 deployments saturated — try again shortly`,
			class:    GenerationCauseRetryable, policy: GenerationPolicyCooldown, after: 300 * time.Second,
		},
		{
			name:     "bare_quota_429_without_hint_is_unknown",
			verbatim: `429 FreeUsageLimitError`,
			class:    GenerationCauseUnknown, policy: GenerationPolicyEscalate, after: 0,
		},
		{
			name:     "unresolvable_outranks_a_retry_hint",
			verbatim: `model glm-9-not-real not found (try again in 5 seconds)`,
			class:    GenerationCauseUnresolvable, policy: GenerationPolicySpawnRefusal, after: 0,
		},
		{
			name:     "unresolvable_model_not_found",
			verbatim: `404 {"error":{"message":"The model 'glm-5.3-flash' does not exist"}}`,
			class:    GenerationCauseUnresolvable, policy: GenerationPolicySpawnRefusal, after: 0,
		},
		{
			name:     "server_crash_is_unknown",
			verbatim: `500 upstream connect error, stream reset during generation`,
			class:    GenerationCauseUnknown, policy: GenerationPolicyEscalate, after: 0,
		},
		{
			name:     "silent_empty_completion_is_unknown",
			verbatim: "",
			class:    GenerationCauseUnknown, policy: GenerationPolicyEscalate, after: 0,
		},
		{
			name:     "hint_without_capacity_marker_is_unknown",
			verbatim: `gateway said: try again in 60 seconds`,
			class:    GenerationCauseUnknown, policy: GenerationPolicyEscalate, after: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			class, policy, after := ClassifyGenerationCause(tc.verbatim)
			if class != tc.class {
				t.Fatalf("class: got %q, want %q (verbatim %q)", class, tc.class, tc.verbatim)
			}
			if policy != tc.policy {
				t.Fatalf("policy: got %q, want %q", policy, tc.policy)
			}
			if after != tc.after {
				t.Fatalf("retry window: got %v, want %v", after, tc.after)
			}
		})
	}
}

// TestGenerationCauseClassVocabulary: the map's vocabulary is closed —
// the wake discipline keys on the escalate policy, the ledger on the
// class; a renamed term would silently detach both.
func TestGenerationCauseClassVocabulary(t *testing.T) {
	if GenerationCauseRetryable != "retryable" ||
		GenerationCauseUnresolvable != "unresolvable" ||
		GenerationCauseUnknown != "unknown" {
		t.Fatalf("class vocabulary drifted: %q %q %q", GenerationCauseRetryable, GenerationCauseUnresolvable, GenerationCauseUnknown)
	}
	if GenerationPolicyCooldown != "cooldown" ||
		GenerationPolicyEscalate != "escalate" ||
		GenerationPolicySpawnRefusal != "spawn_refusal" {
		t.Fatalf("policy vocabulary drifted: %q %q %q", GenerationPolicyCooldown, GenerationPolicyEscalate, GenerationPolicySpawnRefusal)
	}
}
