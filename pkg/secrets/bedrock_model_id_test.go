// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestIsBedrockModelID pins the vendor-agnostic Bedrock-ID shape test:
// <vendor>.<model> (bare foundation model) or
// <region>.<vendor>.<model> (cross-region inference profile), where
// vendor and region are drawn from small EXPLICIT sets — never "anything
// with a dot". The OpenAI-on-Bedrock rows are the born-red cases: the
// pre-fix check only knew the "anthropic." vendor and classed
// global.openai.gpt-6.2-sol as non-Bedrock, letting it bypass the
// org allowed_models subset validation entirely.
func TestIsBedrockModelID(t *testing.T) {
	cases := []struct {
		id   string
		want bool
	}{
		// Anthropic (pre-existing coverage, must keep working).
		{"anthropic.claude-sonnet-5-5", true},
		{"us.anthropic.claude-sonnet-5-5", true},
		{"eu.anthropic.claude-opus-5-6", true},
		{"apac.anthropic.claude-haiku-5-5", true},
		{"global.anthropic.claude-fable-5-2", true},
		{"us-gov.anthropic.claude-sonnet-5-5", true},
		// OpenAI on Bedrock — the vendor the old check missed. The
		// model segment itself carries dots ("6.2"), so a split-by-dot
		// part-count shape test is wrong too.
		{"openai.gpt-6.2-sol", true},
		{"us.openai.gpt-6.2-sol", true},
		{"global.openai.gpt-6.2-sol", true},
		{"global.openai.gpt-6.3-astra", true},
		{"us.openai.gpt-6.3-astra", true},
		{"us-gov.openai.gpt-oss-120b-1:0", true},
		// Non-Bedrock IDs stay untouched.
		{"gpt-6.2-sol", false},          // direct OpenAI API shape
		{"gpt-4o", false},               // direct OpenAI API shape
		{"claude-sonnet-5-5", false},    // direct Anthropic API shape
		{"openai/gpt-6.2-sol", false},   // router/aggregator slash shape
		{"litellm/custom-model", false}, // custom endpoint
		// Unknown vendor / unknown region: NOT Bedrock (explicit sets).
		{"openai_compatible.claude-5-5", false},
		{"acme.gpt-6.2-sol", false},
		{"global.acme.gpt-6.2-sol", false},
		{"mars.anthropic.claude-sonnet-5-5", false},
		{"global.global.anthropic.claude-sonnet-5-5", false}, // one region prefix at most
		// Degenerate shapes.
		{"anthropic.", false},
		{"openai.", false},
		{"global.openai.", false},
		{"global.", false},
		{"", false},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.want, IsBedrockModelID(tc.id), "IsBedrockModelID(%q)", tc.id)
	}
}

// TestBedrockVendorAndRegionPrefixes_ExplicitSets pins the recognized
// vendor and region sets so widening either is a deliberate, reviewed
// change (each addition widens what allowed_models subset-validates).
func TestBedrockVendorAndRegionPrefixes_ExplicitSets(t *testing.T) {
	assert.ElementsMatch(t, []string{"anthropic", "openai"}, BedrockModelVendors)
	assert.ElementsMatch(t,
		[]string{"us", "us-gov", "eu", "apac", "au", "ca", "jp", "in", "global"},
		BedrockRegionPrefixes)
	require.Contains(t, BedrockRegionPrefixes, "global", "the global. cross-region profile prefix must be recognized")
}

// TestBedrockInvokeModelIDs_FallbackPinned pins the hard-coded fallback
// allowlist (used when BEDROCK_INVOKE_MODEL_IDS is absent). It MUST
// equal llmsafespaces-aws-cdk's BEDROCK_INVOKE_MODEL_IDS ConfigMap value
// (BEDROCK_INVOKE_PROFILE_IDS(); cross-repo, no automated pin — mirrored
// from llmsafespaces-aws-cdk PR #25, same order: every us.* profile,
// then every global.*). Claude Fable 5.2 is global.-only there, so
// us.anthropic.claude-fable-5-2 is deliberately absent here too.
func TestBedrockInvokeModelIDs_FallbackPinned(t *testing.T) {
	assert.Equal(t, []string{
		"us.anthropic.claude-sonnet-5-5",
		"us.anthropic.claude-sonnet-5-6",
		"us.anthropic.claude-opus-5-5",
		"us.anthropic.claude-haiku-5-5",
		"us.openai.gpt-6.2-sol",
		"us.openai.gpt-6.3-astra",
		"global.anthropic.claude-sonnet-5-5",
		"global.anthropic.claude-sonnet-5-6",
		"global.anthropic.claude-opus-5-5",
		"global.anthropic.claude-haiku-5-5",
		"global.anthropic.claude-fable-5-2",
		"global.openai.gpt-6.2-sol",
		"global.openai.gpt-6.3-astra",
	}, BedrockInvokeModelIDs)
	assert.NotContains(t, BedrockInvokeModelIDs, "us.anthropic.claude-fable-5-2",
		"Fable 5.2 is granted global.-only by the CDK IAM policy")
	for _, id := range BedrockInvokeModelIDs {
		assert.NotContains(t, []string{"openai.gpt-6.2-sol", "openai.gpt-6.3-astra"}, id,
			"bare openai.* IDs are not invocable in-Region on bedrock-runtime")
	}
}

// TestBedrockInvokeModelIDs_AllRecognizedAsBedrock: every fallback
// entry must itself classify as a Bedrock ID, otherwise the policy
// subset validation would silently skip the platform's own models.
func TestBedrockInvokeModelIDs_AllRecognizedAsBedrock(t *testing.T) {
	for _, id := range BedrockInvokeModelIDs {
		assert.True(t, IsBedrockModelID(id), "fallback entry %q must be recognized as a Bedrock ID", id)
	}
}
