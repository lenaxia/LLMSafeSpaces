// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The third-harness test (#2193 acceptance): a NEW harness implements
// the AgentConfigWriter seam over the neutral provider entries alone —
// it never parses a sibling arm's formatter output, because the seam
// carries typed entries and nothing else. In-package tests cannot
// import pkg/agent/opencode or pkg/agent/pi at all (both import this
// package — the compiler rejects the cycle), so the isolation this
// file demonstrates is structural: everything the third arm needs
// lives in this package's vocabulary.
//
// thirdHarnessWriter is a deliberately minimal arm: it renders its own
// one-file format (a flat provider table) from the entries, the same
// way the opencode writer renders its provider map and the pi writer
// renders models.json/auth.json.

type thirdHarnessWriter struct {
	path      string
	providers []ProviderEntry
}

func newThirdHarnessWriter(dir string) *thirdHarnessWriter {
	return &thirdHarnessWriter{path: filepath.Join(dir, "thirdharness.json")}
}

func (w *thirdHarnessWriter) Apply(in AgentConfigInput) (bool, error) {
	if in.Providers != nil {
		w.providers = append([]ProviderEntry(nil), in.Providers.Providers...)
	}
	if err := w.render(); err != nil {
		return false, err
	}
	return in.Providers != nil, nil
}

func (w *thirdHarnessWriter) HasRelay() bool { return false }

// render emits the third arm's OWN config format: a flat id-keyed
// table with each entry's credential, endpoint, and model ids. Every
// field the render uses is agent-neutral seam vocabulary.
func (w *thirdHarnessWriter) render() error {
	table := make(map[string]any, len(w.providers))
	for _, e := range w.providers {
		models := make([]string, 0, len(e.Models))
		for _, m := range e.Models {
			models = append(models, m.ID)
		}
		table[e.ID] = map[string]any{
			"key":      e.APIKey,
			"endpoint": e.BaseURL,
			"models":   models,
		}
	}
	b, err := json.MarshalIndent(table, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(w.path, b, 0o640)
}

func TestThirdHarness_ImplementsProviderSeamWithoutSiblingFormats(t *testing.T) {
	dir := t.TempDir()
	w := newThirdHarnessWriter(dir)

	attachment := false
	restart, err := w.Apply(AgentConfigInput{Providers: &AgentProvidersChange{
		Providers: []ProviderEntry{
			{
				ID: "acme", APIKey: "sk-acme", BaseURL: "https://api.acme.test/v1", Default: "acme/acme-large",
				Models: []ProviderModelEntry{
					{ID: "acme-large", Name: "Acme Large", ContextLimit: 200000, OutputLimit: 32000},
					{ID: "acme-vision", Name: "Acme Vision", Attachment: &attachment},
				},
			},
			{ID: "anthropic", APIKey: "sk-ant"},
		},
	}})
	require.NoError(t, err)
	assert.True(t, restart, "the Providers source is restart-bounded on this arm too")

	// The third arm's own render landed — built from the neutral
	// entries alone (its ID-keyed table, its model-id list).
	raw, err := os.ReadFile(filepath.Join(dir, "thirdharness.json"))
	require.NoError(t, err)
	var table map[string]map[string]any
	require.NoError(t, json.Unmarshal(raw, &table))
	require.Contains(t, table, "acme")
	assert.Equal(t, "sk-acme", table["acme"]["key"])
	assert.Equal(t, "https://api.acme.test/v1", table["acme"]["endpoint"])
	require.Contains(t, table, "anthropic")
	assert.Equal(t, "sk-ant", table["anthropic"]["key"])

	// Clear semantics are seam semantics (the MCPServerChange
	// contract): a non-nil pointer with an empty slice clears.
	_, err = w.Apply(AgentConfigInput{Providers: &AgentProvidersChange{}})
	require.NoError(t, err)
	raw, err = os.ReadFile(filepath.Join(dir, "thirdharness.json"))
	require.NoError(t, err)
	assert.Equal(t, "{}", string(raw), "an empty provider set renders the third arm's empty table")
}

func TestThirdHarness_ProviderEntryCarriesTheFullRenderVocabulary(t *testing.T) {
	// The neutral entry must carry every datum a rendering arm needs:
	// identity, credential, endpoint, the model allowlist with display
	// name / limit pair / attachment tri-state, and the declared
	// default model. Nothing in this vocabulary names a harness — that
	// is the third-harness question answered at the type level.
	yes, no := true, false
	entries := []ProviderEntry{{
		ID: "acme", APIKey: "sk-acme", BaseURL: "https://api.acme.test/v1", Default: "acme/acme-large",
		Models: []ProviderModelEntry{
			{ID: "acme-large", Name: "Acme Large", ContextLimit: 200000, OutputLimit: 32000},
			{ID: "acme-vision", Name: "Acme Vision", Attachment: &yes},
			{ID: "acme-text", Name: "Acme Text", Attachment: &no},
		},
	}}
	e := entries[0]
	assert.Equal(t, "acme", e.ID)
	assert.Equal(t, "sk-acme", e.APIKey)
	assert.Equal(t, "https://api.acme.test/v1", e.BaseURL)
	assert.Equal(t, "acme/acme-large", e.Default)
	require.Len(t, e.Models, 3)
	assert.Equal(t, 200000, e.Models[0].ContextLimit)
	assert.Equal(t, 32000, e.Models[0].OutputLimit)
	require.NotNil(t, e.Models[1].Attachment)
	assert.True(t, *e.Models[1].Attachment)
	require.NotNil(t, e.Models[2].Attachment)
	assert.False(t, *e.Models[2].Attachment)
}
