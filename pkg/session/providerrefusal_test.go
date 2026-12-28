// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package session

import (
	"encoding/json"
	"os"
	"testing"
)

// policyRefusalFixture is the sanitized aacdc929 error record.
func policyRefusalFixture(t *testing.T) (errType, errMsg string) {
	t.Helper()
	raw, err := os.ReadFile("testdata/provider_policy_refusal.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		ExecutionFailed struct {
			Data struct {
				Error struct{ Type, Message string } `json:"error"`
			} `json:"data"`
		} `json:"executionFailed"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	return f.ExecutionFailed.Data.Error.Type, f.ExecutionFailed.Data.Error.Message
}

func TestProviderFailureClassification(t *testing.T) {
	fxType, fxMsg := policyRefusalFixture(t)
	cases := []struct {
		name          string
		errType, msg  string
		wantCode      string
		wantResumable bool
	}{
		{"aacdc929 Bedrock cyber_policy (captured)", fxType, fxMsg, ErrCodeProviderPolicyRefusal, false},
		{"Bedrock safety_check validationException", "provider.invalid-request", "ValidationException: safety_check: input blocked", ErrCodeProviderPolicyRefusal, false},
		{"Bedrock guardrail", "provider.invalid-request", "Guardrail intervened and blocked the request", ErrCodeProviderPolicyRefusal, false},
		{"OpenAI content_filter", "provider.invalid-request", "400 The response was filtered due to the prompt triggering content_filter", ErrCodeProviderPolicyRefusal, false},
		{"OpenAI invalid_prompt usage policy", "provider.invalid-request", "invalid_prompt: Invalid prompt: your prompt was flagged as potentially violating our usage policy", ErrCodeProviderPolicyRefusal, false},
		{"Anthropic output filter", "provider.api-error", "Output blocked by content filtering policy", ErrCodeProviderPolicyRefusal, false},
		{"severed stream (the #1732 infra loss)", "provider.invalid-output", "OpenAI Chat stream ended without finish_reason", ErrCodeProviderError, true},
		{"connection reset", "provider.api-error", "read ECONNRESET", ErrCodeProviderError, true},
		{"invalid request that is not a policy refusal", "provider.invalid-request", "max_tokens: must be <= 32000", ErrCodeProviderError, false},
		{"capacity exhaustion", "provider.api-error", `429 "No deployments available for selected model"`, ErrCodeProviderError, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ProviderFailureCode(tc.errType, tc.msg); got != tc.wantCode {
				t.Errorf("ProviderFailureCode = %q, want %q", got, tc.wantCode)
			}
			if got := IsAutoResumeEligibleFailure(tc.errType, tc.msg); got != tc.wantResumable {
				t.Errorf("IsAutoResumeEligibleFailure = %v, want %v", got, tc.wantResumable)
			}
		})
	}
}

// A zero-part turn whose provider error is a policy refusal carries the
// non-retryable code, never the generic provider_error ("send again").
func TestAttachTurnFailure_PolicyRefusalCarriesItsCode(t *testing.T) {
	_, msg := policyRefusalFixture(t)
	m := AttachTurnFailure(Message{Type: MessageAssistant}, msg)
	if m.Error == nil || m.Error.Code != ErrCodeProviderPolicyRefusal || m.Error.Message != msg {
		t.Fatalf("error = %+v, want {%s, the provider's text verbatim}", m.Error, ErrCodeProviderPolicyRefusal)
	}
	p := AttachPartialTurnFailure(Message{Type: MessageAssistant, Parts: []Part{{}}}, msg)
	if p.Error == nil || p.Error.Code != ErrCodeProviderPolicyRefusal {
		t.Fatalf("partial-turn error = %+v, want %s", p.Error, ErrCodeProviderPolicyRefusal)
	}
	if !IsTurnOutcomeCode(ErrCodeProviderPolicyRefusal) {
		t.Fatal("provider_policy_refusal must be in the closed outcome vocabulary")
	}
}
