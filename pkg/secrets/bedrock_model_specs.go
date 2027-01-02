// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets

import "strings"

// BedrockModelSpec is the platform-maintained declaration of one Bedrock
// model's display name and token limits. Bedrock's control-plane APIs
// (ListFoundationModels / GetInferenceProfile) carry no context-window or
// max-output fields, so the IRSA-backed credential's model list — derived
// from the IAM allowlist (BedrockInvokeModelIDs) — would otherwise reach the
// harnesses as bare IDs. A bare ID is not harmless: pi's models.json
// `models[]` entry REPLACES the harness's built-in catalog entry and
// defaults an undeclared contextWindow to 128000 (pi v1.10.0
// packages/coding-agent/src/core/provider-composer.ts modelFromJson), which
// is how a 1M-window Claude Opus 5.5 showed a 128k total on pi
// (tsk-gilded-harvest-notices).
type BedrockModelSpec struct {
	Name         string
	ContextLimit int
	OutputLimit  int
	ImageInput   bool
}

// bedrockModelSpecs is keyed by the BASE Bedrock model ID (no inference-
// profile geo prefix). Every value is cited from the vendor's published
// model card; add a row only with a citation, never by analogy.
//
// Sources (retrieved 2026-12-29):
//   - AWS Bedrock model card "Claude Opus 5.5"
//     (docs.aws.amazon.com/bedrock/latest/userguide/model-card-anthropic-claude-opus-5-5.html):
//     Context window 1M tokens, Max output tokens 128K, image input yes,
//     profiles us./eu./au./jp./global.anthropic.claude-opus-5-5. No beta
//     header or request flag is needed for the 1M window.
//   - Anthropic "Models overview" (platform.claude.com/docs/en/models/overview),
//     All models table: Fable 5.2/5.1/5, Opus 5.6/5.5/5, Sonnet 5.6/5.5/5,
//     Haiku 5.5 — 1M tokens context, 128K tokens max output; "All current
//     models support text and image input".
//   - AWS Bedrock model card "GPT-6.2 Sol"
//     (docs.aws.amazon.com/bedrock/latest/userguide/model-card-openai-gpt-6-2-sol.html):
//     Context window 1,050,000 tokens, Max output tokens 128,000, image
//     input yes.
var bedrockModelSpecs = map[string]BedrockModelSpec{
	"anthropic.claude-fable-5-2":  {Name: "Claude Fable 5.2", ContextLimit: 1_000_000, OutputLimit: 128_000, ImageInput: true},
	"anthropic.claude-fable-5-1":  {Name: "Claude Fable 5.1", ContextLimit: 1_000_000, OutputLimit: 128_000, ImageInput: true},
	"anthropic.claude-fable-5":    {Name: "Claude Fable 5", ContextLimit: 1_000_000, OutputLimit: 128_000, ImageInput: true},
	"anthropic.claude-opus-5-6":   {Name: "Claude Opus 5.6", ContextLimit: 1_000_000, OutputLimit: 128_000, ImageInput: true},
	"anthropic.claude-opus-5-5":   {Name: "Claude Opus 5.5", ContextLimit: 1_000_000, OutputLimit: 128_000, ImageInput: true},
	"anthropic.claude-opus-5":     {Name: "Claude Opus 5", ContextLimit: 1_000_000, OutputLimit: 128_000, ImageInput: true},
	"anthropic.claude-sonnet-5-6": {Name: "Claude Sonnet 5.6", ContextLimit: 1_000_000, OutputLimit: 128_000, ImageInput: true},
	"anthropic.claude-sonnet-5-5": {Name: "Claude Sonnet 5.5", ContextLimit: 1_000_000, OutputLimit: 128_000, ImageInput: true},
	"anthropic.claude-sonnet-5":   {Name: "Claude Sonnet 5", ContextLimit: 1_000_000, OutputLimit: 128_000, ImageInput: true},
	"anthropic.claude-haiku-5-5":  {Name: "Claude Haiku 5.5", ContextLimit: 1_000_000, OutputLimit: 128_000, ImageInput: true},
	"openai.gpt-6.2-sol":          {Name: "GPT-6.2 Sol", ContextLimit: 1_050_000, OutputLimit: 128_000, ImageInput: true},
}

// bedrockProfilePrefixes maps a cross-region inference-profile prefix to the
// display suffix the name carries, so the us. and global. profiles of one
// model stay distinguishable in a model picker.
var bedrockProfilePrefixes = map[string]string{
	"us":     "US",
	"us-gov": "US GovCloud",
	"eu":     "EU",
	"au":     "AU",
	"jp":     "JP",
	"apac":   "APAC",
	"ca":     "Canada",
	"in":     "India",
	"global": "Global",
}

// LookupBedrockModelSpec resolves a Bedrock model or inference-profile ID
// ("us.anthropic.claude-opus-5-5", "global.anthropic.claude-opus-5-5",
// "anthropic.claude-opus-5-5") to its declared spec. The returned Name
// carries the profile's geography ("Claude Opus 5.5 (Global)"). ok=false
// for an ID the table does not declare — callers leave it undeclared.
func LookupBedrockModelSpec(id string) (BedrockModelSpec, bool) {
	base, suffix := id, ""
	if prefix, rest, found := strings.Cut(id, "."); found {
		if s, isProfile := bedrockProfilePrefixes[prefix]; isProfile {
			base, suffix = rest, s
		}
	}
	spec, ok := bedrockModelSpecs[base]
	if !ok {
		return BedrockModelSpec{}, false
	}
	if suffix != "" {
		spec.Name += " (" + suffix + ")"
	}
	return spec, true
}

// EnrichBedrockModel fills the undeclared fields of one Bedrock model entry
// from the platform table. Declared values always win (a credential's
// explicit limit or label is never overwritten); an ID the table does not
// declare is returned unchanged.
func EnrichBedrockModel(m LLMModelConfig) LLMModelConfig {
	spec, ok := LookupBedrockModelSpec(m.ID)
	if !ok {
		return m
	}
	if m.Label == "" {
		m.Label = spec.Name
	}
	if m.ContextLimit == 0 {
		m.ContextLimit = spec.ContextLimit
	}
	if m.OutputLimit == 0 {
		m.OutputLimit = spec.OutputLimit
	}
	if m.Attachment == nil && spec.ImageInput {
		img := true
		m.Attachment = &img
	}
	return m
}
