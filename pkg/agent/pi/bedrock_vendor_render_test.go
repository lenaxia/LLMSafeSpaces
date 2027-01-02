// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// TestApply_IRSABedrock_OpenAIModels_VendorNeutralRender pins the pi
// harness's models.json render for an OpenAI-on-Bedrock profile
// (2026-12-27): the seeded IRSA credential's model list reaches pi as
// an allowlist-only amazon-bedrock entry whose models carry the
// inference-profile ID verbatim (dots in the model segment intact) and
// the declared display name — and NOTHING vendor-specific: no api
// override (pi's built-in amazon-bedrock provider, bedrock-converse-
// stream, serves every Bedrock vendor), no baseUrl/apiKey, no
// reasoning/thinking/cache/compat keys on any model, and no auth.json
// entry.
func TestApply_IRSABedrock_OpenAIModels_VendorNeutralRender(t *testing.T) {
	w, dir := newTestWriter(t)
	_, err := w.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{Providers: []agent.ProviderEntry{{
			ID:           "amazon-bedrock",
			IsIRSABacked: true,
			Region:       "us-west-2",
			Models: []agent.ProviderModelEntry{
				{ID: "global.openai.gpt-6.2-sol", Name: "GPT-6.2 Sol"},
				{ID: "us.openai.gpt-6.3-astra"},
				{ID: "global.anthropic.claude-fable-5-2"},
			},
		}}},
	})
	require.NoError(t, err)

	providers := readModelsProviders(t, dir)
	require.Contains(t, providers, "amazon-bedrock")
	var entry map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(providers["amazon-bedrock"], &entry))
	keys := make([]string, 0, len(entry))
	for k := range entry {
		keys = append(keys, k)
	}
	assert.Equal(t, []string{"models"}, keys,
		"an IRSA Bedrock entry must be models-only — no api/baseUrl/apiKey, nothing vendor-specific")

	var models []map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(entry["models"], &models))
	require.Len(t, models, 3)
	// sortModels: deterministic ID order.
	wantIDs := []string{"global.anthropic.claude-fable-5-2", "global.openai.gpt-6.2-sol", "us.openai.gpt-6.3-astra"}
	for i, m := range models {
		var id string
		require.NoError(t, json.Unmarshal(m["id"], &id))
		assert.Equal(t, wantIDs[i], id)
		for k := range m {
			assert.Contains(t, []string{"id", "name"}, k,
				"model %s must carry only id (+ declared name) — no Anthropic-only reasoning/thinking/cache options", id)
		}
	}
	var solName string
	require.NoError(t, json.Unmarshal(models[1]["name"], &solName))
	assert.Equal(t, "GPT-6.2 Sol", solName)

	if _, statErr := os.Stat(filepath.Join(dir, "auth.json")); statErr == nil {
		assert.NotContains(t, readJSON(t, filepath.Join(dir, "auth.json")), "amazon-bedrock")
	}
}

// TestApply_IRSABedrock_OpusDeclaredWindowRenders pins the
// tsk-gilded-harvest-notices fix at the writer: a Bedrock Claude Opus 5.5
// entry with its declared limits renders contextWindow/maxTokens/name/
// input into models.json. pi's models.json model entry REPLACES its
// built-in catalog entry and defaults an absent contextWindow to 128000
// (pi v1.10.0 provider-composer.ts modelFromJson) — so the window must be
// rendered, never left to pi.
func TestApply_IRSABedrock_OpusDeclaredWindowRenders(t *testing.T) {
	w, dir := newTestWriter(t)
	yes := true
	_, err := w.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{Providers: []agent.ProviderEntry{{
			ID:           "amazon-bedrock",
			IsIRSABacked: true,
			Region:       "us-west-2",
			Models: []agent.ProviderModelEntry{{
				ID: "us.anthropic.claude-opus-5-5", Name: "Claude Opus 5.5 (US)",
				ContextLimit: 1_000_000, OutputLimit: 128_000, Attachment: &yes,
			}},
		}}},
	})
	require.NoError(t, err)

	var entry struct {
		Models []struct {
			ID            string   `json:"id"`
			Name          string   `json:"name"`
			ContextWindow int      `json:"contextWindow"`
			MaxTokens     int      `json:"maxTokens"`
			Input         []string `json:"input"`
		} `json:"models"`
	}
	require.NoError(t, json.Unmarshal(readModelsProviders(t, dir)["amazon-bedrock"], &entry))
	require.Len(t, entry.Models, 1)
	m := entry.Models[0]
	assert.Equal(t, "us.anthropic.claude-opus-5-5", m.ID)
	assert.Equal(t, "Claude Opus 5.5 (US)", m.Name)
	assert.Equal(t, 1_000_000, m.ContextWindow)
	assert.Equal(t, 128_000, m.MaxTokens)
	assert.Equal(t, []string{"text", "image"}, m.Input)
}
