// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLookupBedrockModelSpec_OpusFiveFive(t *testing.T) {
	for id, wantName := range map[string]string{
		"us.anthropic.claude-opus-5-5":     "Claude Opus 5.5 (US)",
		"global.anthropic.claude-opus-5-5": "Claude Opus 5.5 (Global)",
		"eu.anthropic.claude-opus-5-5":     "Claude Opus 5.5 (EU)",
		"anthropic.claude-opus-5-5":        "Claude Opus 5.5",
	} {
		spec, ok := LookupBedrockModelSpec(id)
		require.True(t, ok, id)
		assert.Equal(t, wantName, spec.Name, id)
		assert.Equal(t, 1_000_000, spec.ContextLimit, "%s: AWS model card — 1M context", id)
		assert.Equal(t, 128_000, spec.OutputLimit, "%s: AWS model card — 128K output", id)
		assert.True(t, spec.ImageInput, id)
	}
}

func TestLookupBedrockModelSpec_UnknownStaysUndeclared(t *testing.T) {
	for _, id := range []string{"us.openai.gpt-6.3-astra", "xx.anthropic.claude-opus-5-5", "", "anthropic.claude-opus-9"} {
		_, ok := LookupBedrockModelSpec(id)
		assert.False(t, ok, "%q must not resolve — no guessed limits", id)
	}
}

// Every Claude profile the IAM allowlist grants must carry declared
// limits: an undeclared one reaches pi as a 128k default.
func TestBedrockInvokeModelIDs_ClaudeProfilesDeclared(t *testing.T) {
	for _, id := range BedrockInvokeModelIDs {
		if !strings.Contains(id, ".anthropic.") {
			continue
		}
		spec, ok := LookupBedrockModelSpec(id)
		require.True(t, ok, "allowlisted Claude profile %s has no BedrockModelSpec row", id)
		assert.Positive(t, spec.ContextLimit, id)
		assert.Positive(t, spec.OutputLimit, id)
	}
}

func TestEnrichBedrockModel_FillsOnlyUndeclared(t *testing.T) {
	got := EnrichBedrockModel(LLMModelConfig{ID: "global.anthropic.claude-opus-5-5"})
	assert.Equal(t, "Claude Opus 5.5 (Global)", got.Label)
	assert.Equal(t, 1_000_000, got.ContextLimit)
	assert.Equal(t, 128_000, got.OutputLimit)
	require.NotNil(t, got.Attachment)
	assert.True(t, *got.Attachment)

	no := false
	declared := EnrichBedrockModel(LLMModelConfig{
		ID: "us.anthropic.claude-opus-5-5", Label: "Mine", ContextLimit: 200_000, OutputLimit: 64_000, Attachment: &no,
	})
	assert.Equal(t, "Mine", declared.Label)
	assert.Equal(t, 200_000, declared.ContextLimit, "a declared limit wins")
	assert.Equal(t, 64_000, declared.OutputLimit)
	assert.False(t, *declared.Attachment)

	unknown := LLMModelConfig{ID: "us.openai.gpt-6.3-astra"}
	assert.Equal(t, unknown, EnrichBedrockModel(unknown))
}
