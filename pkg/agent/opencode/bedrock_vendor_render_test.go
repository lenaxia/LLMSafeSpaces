// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/secrets"
)

// Vendor-agnostic Bedrock render (OpenAI-on-Bedrock, 2026-12-27).
//
// The seeded Bedrock-via-IRSA credential (ensureBedrockCredential)
// carries one LLMModelConfig per CDK/IAM-invokable inference profile,
// now including OpenAI profiles (global.openai.gpt-6.2-sol, ...). The
// boot formatter (formatConfig) rendered those as models under the
// amazon-bedrock provider, but the runtime writer's IRSA branch
// (openCodeProviderFromEntry) returned region-only and DROPPED the
// model map — a boot/runtime parity break that left opencode depending
// on its own catalog to know an OpenAI-on-Bedrock profile exists at
// all after the first secrets resync.

func bedrockMixedVendorEntry() agent.ProviderEntry {
	return agent.ProviderEntry{
		ID:           "amazon-bedrock",
		IsIRSABacked: true,
		Region:       "us-west-2",
		Models: []agent.ProviderModelEntry{
			{ID: "global.openai.gpt-6.2-sol", Name: "GPT-6.2 Sol"},
			{ID: "global.openai.gpt-6.3-astra"},
			{ID: "global.anthropic.claude-fable-5-2"},
		},
	}
}

// readBedrockProvider applies entries and returns the raw
// provider.amazon-bedrock object from agent-config.json.
func readBedrockProvider(t *testing.T, path string) map[string]json.RawMessage {
	t.Helper()
	written, err := os.ReadFile(path)
	require.NoError(t, err)
	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(written, &raw))
	var providers map[string]map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw["provider"], &providers))
	entry, ok := providers["amazon-bedrock"]
	require.True(t, ok, "amazon-bedrock provider entry must be present")
	return entry
}

func TestApply_IRSABedrock_OpenAIModels_RenderedUnderAmazonBedrock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent-config.json")
	w := newTestWriter(t, path)
	_, err := w.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{Providers: []agent.ProviderEntry{bedrockMixedVendorEntry()}},
	})
	require.NoError(t, err)

	entry := readBedrockProvider(t, path)

	// Provider shape: region-only options, no npm override (opencode's
	// built-in @ai-sdk/amazon-bedrock package must stay in charge for
	// every vendor), no credential fields.
	assert.ElementsMatch(t, []string{"options", "models"}, keysOf(entry),
		"IRSA Bedrock provider must carry exactly options + models — no npm, no vendor-specific blocks")
	var options map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(entry["options"], &options))
	assert.Equal(t, []string{"region"}, keysOf(options),
		"options must be region-only for every Bedrock vendor (no apiKey/baseURL, no Anthropic-only thinking/cache options)")

	var models map[string]map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(entry["models"], &models))
	require.Contains(t, models, "global.openai.gpt-6.2-sol", "OpenAI-on-Bedrock profile ID must be the model key verbatim")
	require.Contains(t, models, "global.openai.gpt-6.3-astra")
	require.Contains(t, models, "global.anthropic.claude-fable-5-2")

	// Display name only when declared; nothing else on any model —
	// no reasoning/thinking/cache/options/variants keys for EITHER
	// vendor (the platform declares none; opencode's catalog owns them).
	var sol map[string]string
	require.NoError(t, json.Unmarshal(mustMarshal(t, models["global.openai.gpt-6.2-sol"]), &sol))
	assert.Equal(t, map[string]string{"name": "GPT-6.2 Sol"}, sol)
	assert.Empty(t, models["global.openai.gpt-6.3-astra"], "undeclared name renders an empty model object")
	assert.Empty(t, models["global.anthropic.claude-fable-5-2"])
}

// TestApply_IRSABedrock_ByteParityWithFormatter extends #2193's
// boot/runtime parity pin to the IRSA branch with a mixed-vendor
// model list: boot (formatter bytes → loadExisting → Rebuild) and
// runtime (entries → Apply) must render the same agent-config.json.
func TestApply_IRSABedrock_ByteParityWithFormatter(t *testing.T) {
	staged := []secrets.LLMProviderData{{
		Kind: "bedrock", Slug: "amazon-bedrock", Region: "us-west-2", IsIRSABacked: true,
		ModelAllowlist: []string{"global.openai.gpt-6.2-sol", "global.openai.gpt-6.3-astra", "global.anthropic.claude-fable-5-2"},
		Models: []secrets.LLMModelConfig{
			{ID: "global.openai.gpt-6.2-sol", Label: "GPT-6.2 Sol"},
			{ID: "global.openai.gpt-6.3-astra"},
			{ID: "global.anthropic.claude-fable-5-2"},
		},
	}}
	formatted, err := FormatOpenCodeConfig(staged)
	require.NoError(t, err)

	pathA := filepath.Join(t.TempDir(), "agent-config.json")
	require.NoError(t, os.WriteFile(pathA, formatted, 0o640))
	wA := NewConfigWriter(pathA)
	require.NoError(t, wA.Rebuild())

	pathB := filepath.Join(t.TempDir(), "agent-config.json")
	wB := newTestWriter(t, pathB)
	_, err = wB.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{Providers: []agent.ProviderEntry{bedrockMixedVendorEntry()}},
	})
	require.NoError(t, err)

	gotA, err := os.ReadFile(pathA)
	require.NoError(t, err)
	gotB, err := os.ReadFile(pathB)
	require.NoError(t, err)
	assert.Equal(t, string(gotA), string(gotB),
		"IRSA Bedrock: boot formatter render and runtime Apply render must be byte-identical")
}

func keysOf[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return b
}
