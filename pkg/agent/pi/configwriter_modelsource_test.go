// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

// configwriter_modelsource_test.go — the models seam's pod-side
// observability pins (#2192, epic #2164 Am. 10 — the statusz
// seam-routing block's models:routed leg): the model source ROUTED
// into the harness's model read (settings.json's default resolves
// against the rendered provider set), and the two failure classes
// the leg must name — the boot chain's model leg never landing, and
// the source that cannot resolve against this render's providers.

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

func TestModelSourceRouted_ResolvedAfterRender(t *testing.T) {
	w, _ := newTestWriter(t)
	m := agent.ModelSelection("acme/acme-large")
	_, err := w.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{Formatted: opencodeShapedProviders()},
		Model:     &m,
	})
	require.NoError(t, err)

	state := w.ModelSourceRouted()
	assert.True(t, state.Routed, "a landed model source resolves: %+v", state)
	assert.Equal(t, "acme", state.Provider)
	assert.Equal(t, "acme-large", state.Model)
	assert.Empty(t, state.Reason)
}

func TestModelSourceRouted_NoModelSource(t *testing.T) {
	w, _ := newTestWriter(t)
	_, err := w.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{Formatted: opencodeShapedProviders()},
	})
	require.NoError(t, err)

	state := w.ModelSourceRouted()
	assert.False(t, state.Routed)
	assert.NotEmpty(t, state.Reason, "the leg must NAME the failure, not just flag it")
}

func TestModelSourceRouted_UnresolvableAgainstProviderSet(t *testing.T) {
	w, _ := newTestWriter(t)
	m := agent.ModelSelection("nope/nope-small")
	_, err := w.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{Formatted: opencodeShapedProviders()},
		Model:     &m,
	})
	require.NoError(t, err)

	state := w.ModelSourceRouted()
	assert.False(t, state.Routed)
	assert.Contains(t, state.Reason, "nope/nope-small")
}
