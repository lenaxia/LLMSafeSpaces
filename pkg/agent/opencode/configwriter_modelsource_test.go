// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// configwriter_modelsource_test.go — the models seam's pod-side
// observability pins (#2192, epic #2164 Am. 10 — the statusz
// seam-routing block's models:routed leg), opencode arm: the model
// source ROUTED into agent-config.json's model key, and the
// no-model-source failure the leg must name.

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

func TestModelSourceRouted_ResolvedAfterSet(t *testing.T) {
	w := NewConfigWriter(filepath.Join(t.TempDir(), "agent-config.json"))
	// The claim must resolve against the rendered provider set
	// (tsk-cloven-loggia-thirsts): stage the first-party provider whose
	// existence the resolution stands on.
	_, err := w.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{Providers: []agent.ProviderEntry{
			{ID: "acme", APIKey: "sk-acme"},
		}},
	})
	require.NoError(t, err)
	m := agent.ModelSelection("acme/acme-large")
	_, err = w.Apply(agent.AgentConfigInput{Model: &m})
	require.NoError(t, err)

	state := w.ModelSourceRouted()
	assert.True(t, state.Routed, "a landed model source routes: %+v", state)
	assert.Equal(t, "acme", state.Provider)
	assert.Equal(t, "acme-large", state.Model)
	assert.Empty(t, state.Reason)
}

func TestModelSourceRouted_NoModelSource(t *testing.T) {
	w := NewConfigWriter(filepath.Join(t.TempDir(), "agent-config.json"))

	state := w.ModelSourceRouted()
	assert.False(t, state.Routed)
	assert.NotEmpty(t, state.Reason, "the leg must NAME the failure, not just flag it")
}
