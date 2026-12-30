// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets

import "strings"

// BedrockModelVendors is the explicit set of Bedrock model-provider
// prefixes this platform recognizes in a Bedrock model ID
// ("<vendor>.<model>"). It is deliberately an allowlist, not "anything
// with a dot": IsBedrockModelID decides which allowed_models entries
// are subset-validated against the CDK/IAM-derived invokable set, so a
// too-loose shape test would start rejecting non-Bedrock IDs that
// merely contain a dot (e.g. a custom endpoint's "acme.large"), and a
// too-narrow one lets a real Bedrock ID bypass that validation (the
// pre-2026-12-27 "anthropic." -only check classed
// global.openai.gpt-6.2-sol as non-Bedrock). Add a vendor here when
// the CDK BEDROCK_INVOKE_MODELS records gain one; the set is pinned by
// TestBedrockVendorAndRegionPrefixes_ExplicitSets.
var BedrockModelVendors = []string{"anthropic", "openai"}

// BedrockRegionPrefixes is the explicit set of cross-region
// inference-profile prefixes ("<region>.<vendor>.<model>") recognized
// by IsBedrockModelID. "global" is the global cross-region profile;
// the rest are AWS's geographic profile prefixes. Pinned by
// TestBedrockVendorAndRegionPrefixes_ExplicitSets.
var BedrockRegionPrefixes = []string{"us", "us-gov", "eu", "apac", "au", "ca", "jp", "in", "global"}

// IsBedrockModelID reports whether id has the shape of a Bedrock model
// identifier: a bare foundation-model ID "<vendor>.<model>" or a
// cross-region inference-profile ID "<region>.<vendor>.<model>", with
// vendor drawn from BedrockModelVendors, region (at most one) from
// BedrockRegionPrefixes, and a non-empty model segment. The model
// segment is opaque and may itself contain dots ("gpt-6.2-sol"), so
// the check is prefix-based, never a split-by-dot part count.
//
// Direct-API IDs ("gpt-6.2-sol", "claude-sonnet-5-5") and router/
// custom-endpoint IDs ("openai/gpt-6.2-sol") are NOT Bedrock IDs.
func IsBedrockModelID(id string) bool {
	if hasBedrockVendorPrefix(id) {
		return true
	}
	for _, region := range BedrockRegionPrefixes {
		if rest, ok := strings.CutPrefix(id, region+"."); ok {
			return hasBedrockVendorPrefix(rest)
		}
	}
	return false
}

// hasBedrockVendorPrefix reports whether s is "<vendor>.<non-empty>"
// for a vendor in BedrockModelVendors.
func hasBedrockVendorPrefix(s string) bool {
	for _, vendor := range BedrockModelVendors {
		if model, ok := strings.CutPrefix(s, vendor+"."); ok {
			return model != ""
		}
	}
	return false
}
