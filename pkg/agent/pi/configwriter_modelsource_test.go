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
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

func TestModelSourceRouted_ResolvedAfterRender(t *testing.T) {
	w, _ := newTestWriter(t)
	m := agent.ModelSelection("acme/acme-large")
	_, err := w.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{Providers: agentShapedProviders()},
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
		Providers: &agent.AgentProvidersChange{Providers: agentShapedProviders()},
	})
	require.NoError(t, err)

	state := w.ModelSourceRouted()
	assert.False(t, state.Routed)
	assert.NotEmpty(t, state.Reason, "the leg must NAME the failure, not just flag it")
}

func TestModelSourceRouted_UnresolvableAgainstProviderSet(t *testing.T) {
	// The unresolvable state is reachable from an INHERITED (disk-seeded)
	// source — a claimed unresolvable selection fails the render outright
	// (tsk-cloven-loggia-thirsts), so the state pin rides the
	// batch-atomicity carve-out shape: settings.json carries a selection a
	// rotated provider set no longer serves.
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "settings.json"),
		[]byte(`{"defaultProvider":"nope","defaultModel":"nope-small"}`), 0o640))
	w := NewConfigWriter(dir)
	_, err := w.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{Providers: agentShapedProviders()},
	})
	require.NoError(t, err, "an inherited unresolvable source must not wedge the provider batch")

	state := w.ModelSourceRouted()
	assert.False(t, state.Routed)
	assert.Contains(t, state.Reason, "nope/nope-small")
	assert.Equal(t, "nope/nope-small", state.UnresolvedModel,
		"the spawn pre-flight gate reads the id off the state")
}
