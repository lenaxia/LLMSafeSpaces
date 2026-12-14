// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// configwriter_failoud_test.go — the no-silent-fallback contract
// (tsk-cloven-loggia-thirsts, the 2026-12-13 incident), opencode arm:
// a model source set on this writer that does not resolve against the
// RENDERED provider set is a RENDER ERROR — the render fails with
// agent.UnresolvedModelError naming the unresolvable id and the
// available catalog. Pre-fix the writer rendered any model key
// verbatim; a model orphaned by a provider rotation re-rendered into
// agent-config.json and poisoned opencode's model resolution
// (ProviderModelNotFoundError on every prompt of every session — the
// born-broken pod the incident's spawner half exists to refuse).
//
// Resolution semantics are the boot resolver's verbatim
// (resolveModelWithProvider, cmd/workspace-agentd/secrets.go — the
// 2026-08-16 incident's qualified follow-up): a qualified
// "providerID/modelID" requires the provider entry to exist and an
// allowlisted provider to CLAIM the model (first-party providers
// render no allowlist — catalog-sourced — so existence stands); a
// flat id is claimed by the first provider whose models map lists it.
//
// The class-level matrix (the no-silent-fallback contract generally):
// resolution failure point × writer, parametrized here over
//
//	unknown model id        — a flat id no rendered provider claims,
//	missing provider        — a qualified id whose provider is absent,
//	provider w/o the model  — a qualified id the provider's allowlist
//	                          does not claim,
//
// with the pi twin in pkg/agent/pi/configwriter_failoud_test.go. The
// pi arm carries a disk-seeded carve-out (its materialize routes
// through the writer, so a hard render error there would wedge the
// boot); opencode's materialize writes the config directly (the boot
// resolver owns the omit + marker surface), so this arm is strict on
// every render — the resync's 500 is the loud surface, never a
// poisoned re-render.

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// acmeAllowlistedProviders stages a custom-endpoint provider WITH a
// model allowlist (the #1300 stale-qualified-default shape).
func acmeAllowlistedProviders() []agent.ProviderEntry {
	return []agent.ProviderEntry{
		{
			ID:      "acme",
			APIKey:  "sk-acme",
			BaseURL: "https://api.acme.test/v1",
			Models: []agent.ProviderModelEntry{
				{ID: "acme-large", Name: "Acme Large", ContextLimit: 200000, OutputLimit: 32000},
			},
		},
	}
}

func modelSelectionPtr(s string) *agent.ModelSelection {
	sel := agent.ModelSelection(s)
	return &sel
}

// TestApply_UnresolvableModel_FailsLoud — the born-red pin: every
// resolution failure point of a model claim fails the render with the
// typed error; the verbatim-poison render path is gone.
func TestApply_UnresolvableModel_FailsLoud(t *testing.T) {
	cases := []struct {
		name string
		// providers staged in the SAME Apply (nil = none).
		providers []agent.ProviderEntry
		relay     bool
		model     string
		// wantInCatalog: a fragment the error MUST name (the available
		// provider/model set).
		wantInCatalog string
	}{
		{
			name:          "missing provider — qualified id, provider absent from the render",
			model:         "ghost-provider/ghost-model",
			wantInCatalog: "no providers",
		},
		{
			name:          "missing provider with other providers rendered — catalog named",
			providers:     acmeAllowlistedProviders(),
			model:         "ghost-provider/ghost-model",
			wantInCatalog: "acme",
		},
		{
			name:          "provider without the model — allowlist does not claim it",
			providers:     acmeAllowlistedProviders(),
			model:         "acme/not-in-list",
			wantInCatalog: "acme/acme-large",
		},
		{
			name:          "unknown flat model id — no rendered provider claims it",
			providers:     acmeAllowlistedProviders(),
			model:         "no-provider-claims-this",
			wantInCatalog: "acme",
		},
		{
			name:          "relay does not claim it either",
			relay:         true,
			model:         "opencode-relay/not-a-free-model",
			wantInCatalog: "opencode-relay/glm-5-free",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "agent-config.json")
			w := newTestWriter(t, path)
			in := agent.AgentConfigInput{Model: modelSelectionPtr(tc.model)}
			if tc.providers != nil {
				in.Providers = &agent.AgentProvidersChange{Providers: tc.providers}
			}
			if tc.relay {
				in.Relay = &agent.RelayState{
					URL: "https://relay.example.test/v1",
					Models: []agent.RelayModel{
						{ID: "glm-5-free", Name: "GLM-5 Free", ContextLimit: 200000, OutputLimit: 100000},
					},
				}
			}

			_, err := w.Apply(in)
			require.Error(t, err, "an unresolvable model must FAIL the render, never poison the file")

			var typed *agent.UnresolvedModelError
			require.True(t, errors.As(err, &typed),
				"the failure must be the typed render error, got %T: %v", err, err)
			assert.Equal(t, tc.model, typed.Model, "the error must name the unresolvable id")
			assert.Contains(t, err.Error(), tc.model)
			assert.Contains(t, err.Error(), tc.wantInCatalog,
				"the error must name the available provider/model set")

			// The render failed: nothing was written — agent-config.json
			// does not exist (or a prior render's bytes stand untouched).
			if data, readErr := os.ReadFile(path); readErr == nil {
				var cfg map[string]json.RawMessage
				require.NoError(t, json.Unmarshal(data, &cfg))
				assert.NotContains(t, cfg, "model",
					"an unresolvable model must never land in the file")
			} else {
				require.ErrorIs(t, readErr, os.ErrNotExist,
					"the failed render must not create the file")
			}

			// Rollback: the writer state never carries the failed claim.
			state := w.ModelSourceRouted()
			assert.False(t, state.Routed)
			assert.NotEqual(t, tc.model, state.UnresolvedModel)
		})
	}
}

// TestRebuild_UnresolvableModelViaSetModel_FailsLoud — SetModel claims
// the same contract: a Rebuild (the boot stamp's empty-Apply shape
// included) over a set-and-unresolvable source fails with the typed
// error.
func TestRebuild_UnresolvableModelViaSetModel_FailsLoud(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agent-config.json")
	w := newTestWriter(t, path)

	require.NoError(t, w.SetProviders(acmeAllowlistedProviders()))
	w.SetModel("acme/not-in-list")

	err := w.Rebuild()
	require.Error(t, err)
	var typed *agent.UnresolvedModelError
	require.True(t, errors.As(err, &typed))
	assert.Equal(t, "acme/not-in-list", typed.Model)
}

// TestApply_ResolvableModel_Renders — the happy-path guards: existence
// stands for first-party providers without an allowlist, allowlisted
// claims pass, and relay-qualified claims verify against the relay
// entry being rendered in the SAME render.
func TestApply_ResolvableModel_Renders(t *testing.T) {
	t.Run("first-party provider existence stands", func(t *testing.T) {
		dir := t.TempDir()
		w := newTestWriter(t, filepath.Join(dir, "agent-config.json"))
		_, err := w.Apply(agent.AgentConfigInput{
			Providers: &agent.AgentProvidersChange{Providers: []agent.ProviderEntry{
				{ID: "openai", APIKey: "sk-test"}, // no allowlist — catalog-sourced
			}},
			Model: modelSelectionPtr("openai/gpt-4o"),
		})
		require.NoError(t, err)
		data, err := os.ReadFile(filepath.Join(dir, "agent-config.json"))
		require.NoError(t, err)
		assert.Contains(t, string(data), `"model": "openai/gpt-4o"`)
	})

	t.Run("allowlisted provider claims the model", func(t *testing.T) {
		dir := t.TempDir()
		w := newTestWriter(t, filepath.Join(dir, "agent-config.json"))
		_, err := w.Apply(agent.AgentConfigInput{
			Providers: &agent.AgentProvidersChange{Providers: acmeAllowlistedProviders()},
			Model:     modelSelectionPtr("acme/acme-large"),
		})
		require.NoError(t, err)
		state := w.ModelSourceRouted()
		assert.True(t, state.Routed)
		assert.Equal(t, "acme", state.Provider)
		assert.Equal(t, "acme-large", state.Model)
	})

	t.Run("relay-qualified claim resolves in the same render", func(t *testing.T) {
		dir := t.TempDir()
		w := newTestWriter(t, filepath.Join(dir, "agent-config.json"))
		_, err := w.Apply(agent.AgentConfigInput{
			Relay: &agent.RelayState{
				URL: "https://relay.example.test/v1",
				Models: []agent.RelayModel{
					{ID: "glm-5-free", Name: "GLM-5 Free", ContextLimit: 200000, OutputLimit: 100000},
				},
			},
			Model: modelSelectionPtr("opencode-relay/glm-5-free"),
		})
		require.NoError(t, err)
		assert.True(t, w.ModelSourceRouted().Routed)
	})
}

// TestModelSourceRouted_UnresolvableOverPoisonedDisk — the statusz
// models leg is HONEST over a poisoned on-disk config (pre-fix drift
// population): the writer constructed over a file whose model no
// provider serves reports unrouted with the id named — the surface the
// spawn pre-flight gate reads.
func TestModelSourceRouted_UnresolvableOverPoisonedDisk(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agent-config.json")
	poisoned := `{
		"$schema": "https://opencode.ai/config.json",
		"provider": {"acme": {"npm": "@ai-sdk/openai-compatible", "options": {"baseURL": "https://api.acme.test/v1"},
			"models": {"acme-large": {"name": "Acme Large"}}}},
		"model": "acme/rotated-away"
	}`
	require.NoError(t, os.WriteFile(path, []byte(poisoned), 0o640))

	w := NewConfigWriter(path)
	state := w.ModelSourceRouted()
	assert.False(t, state.Routed, "a model no rendered provider serves is unrouted")
	assert.Equal(t, "acme/rotated-away", state.UnresolvedModel,
		"the leg must name the unresolvable id (statusz + the spawn gate)")
	assert.NotEmpty(t, state.Reason)

	// The render contract holds over poisoned disk state too: the next
	// render refuses to re-emit the poison.
	err := w.Rebuild()
	require.Error(t, err)
	var typed *agent.UnresolvedModelError
	require.True(t, errors.As(err, &typed))
	assert.Equal(t, "acme/rotated-away", typed.Model)
}

// TestApply_ResolvableModel_OverPreviouslyPoisonedDisk — the heal: a
// resolvable claim over poisoned disk state re-renders clean.
func TestApply_ResolvableModel_OverPreviouslyPoisonedDisk(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agent-config.json")
	require.NoError(t, os.WriteFile(path, []byte(`{
		"$schema": "https://opencode.ai/config.json",
		"model": "acme/rotated-away"
	}`), 0o640))

	w := NewConfigWriter(path)
	_, err := w.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{Providers: acmeAllowlistedProviders()},
		Model:     modelSelectionPtr("acme/acme-large"),
	})
	require.NoError(t, err)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(data), `"model": "acme/acme-large"`)
	assert.NotContains(t, string(data), "rotated-away")
}
