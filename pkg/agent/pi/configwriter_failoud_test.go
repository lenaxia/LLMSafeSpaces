// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

// configwriter_failoud_test.go — the no-silent-fallback contract
// (tsk-cloven-loggia-thirsts, the 2026-12-13 incident): a model source
// CLAIMED by this writer lifetime that does not resolve against the
// rendered provider set is a RENDER ERROR — the Apply fails with
// agent.UnresolvedModelError naming the unresolvable id and the
// available catalog. Pre-fix (the configwriter.go package comment:
// "an unresolvable id is omitted from settings.json") the apply
// SUCCEEDED and settings.json silently lost the default, so pi fell
// back to its harness default and every spawned worker ran
// model-blind on a dead free tier. Degradation was invisible at every
// layer; this pin is the writer's half of making it impossible.
//
// The class-level matrix (the no-silent-fallback contract generally):
// resolution failure point × writer, parametrized here over
//
//	unknown model id        — a flat id no rendered provider claims,
//	missing provider        — a qualified id whose provider is absent,
//	provider w/o the model  — a qualified id the provider's allowlist
//	                          does not claim,
//
// with the opencode twin in pkg/agent/opencode/configwriter_failoud_test.go.
//
// The disk-seeded carve-out (a writer lifetime that INHERITED an
// unresolvable model from settings.json — pre-fix disk state, or a
// provider rotation since the last render) is pinned too: that render
// must NOT fail (batch-atomicity — the provider batch must land; a
// hard render error there would wedge the boot before the model leg
// could re-claim) but must stay LOUD: the default keys leave
// settings.json, the model-resolution marker records the failed
// selection (healthz), and ModelSourceRouted reports the unresolvable
// id (statusz + the spawn pre-flight gate).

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

// TestApply_UnresolvableModelClaim_FailsLoud — the born-red pin: every
// resolution failure point of a CLAIMED model source fails the Apply
// with the typed error; the omission-and-succeed path is gone.
func TestApply_UnresolvableModelClaim_FailsLoud(t *testing.T) {
	// failure points: the class matrix. Each case claims a model that
	// cannot resolve against the provider set the render carries.
	cases := []struct {
		name string
		// providers staged in the SAME Apply (nil = none) — the claim
		// must resolve against what THIS render renders.
		providers []agent.ProviderEntry
		relay     bool
		model     string
		// wantInCatalog: a fragment the error MUST name so the operator
		// sees what IS available (the contract's "available provider set").
		wantInCatalog string
	}{
		{
			name:          "unknown flat model id — no rendered provider claims it",
			providers:     agentShapedProviders(),
			model:         "no-provider-claims-this",
			wantInCatalog: "acme",
		},
		{
			name:          "missing provider — qualified id, provider absent from the render",
			model:         "ghost-provider/ghost-model",
			wantInCatalog: "no providers",
		},
		{
			name:          "missing provider with other providers rendered — catalog named",
			providers:     agentShapedProviders(),
			model:         "ghost-provider/ghost-model",
			wantInCatalog: "acme",
		},
		{
			name:          "provider without the model — allowlist does not claim it",
			providers:     agentShapedProviders(),
			model:         "acme/not-in-list",
			wantInCatalog: "acme/acme-large",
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
			w, dir := newTestWriter(t)
			in := agent.AgentConfigInput{Model: modelSelectionPtr(tc.model)}
			if tc.providers != nil {
				in.Providers = &agent.AgentProvidersChange{Providers: tc.providers}
			}
			if tc.relay {
				in.Relay = testRelay()
			}

			_, err := w.Apply(in)
			require.Error(t, err, "an unresolvable model claim must FAIL the render, not omit-and-continue")

			var typed *agent.UnresolvedModelError
			require.True(t, errors.As(err, &typed),
				"the failure must be the typed render error, got %T: %v", err, err)
			assert.Equal(t, tc.model, typed.Model, "the error must name the unresolvable id")
			assert.Contains(t, err.Error(), tc.model)
			assert.Contains(t, err.Error(), tc.wantInCatalog,
				"the error must name the available provider/model set")

			// The omission path is gone: the render wrote NOTHING —
			// settings.json carries no default selection (and, with no
			// other sources, is absent outright).
			data, readErr := os.ReadFile(filepath.Join(dir, "settings.json"))
			if readErr == nil {
				var settings map[string]json.RawMessage
				require.NoError(t, json.Unmarshal(data, &settings))
				assert.NotContains(t, settings, "defaultProvider",
					"an unresolvable claim must never land a default")
				assert.NotContains(t, settings, "defaultModel")
			}

			// The failed Apply rolled back: the writer holds no model
			// source (or the pre-Apply one), never the failed claim.
			state := w.ModelSourceRouted()
			assert.False(t, state.Routed)
			assert.NotEqual(t, tc.model, state.UnresolvedModel,
				"the failed claim must not stay in the writer state (rollback)")
		})
	}
}

// TestApply_UnresolvableModelClaim_ViaLaterClaim — a model that
// resolved at its own Apply can be re-claimed against a set that no
// longer serves it (workspace re-selection after a provider
// rotation): the NEW claim still fails loud.
func TestApply_UnresolvableModelClaim_ViaLaterClaim(t *testing.T) {
	w, _ := newTestWriter(t)
	_, err := w.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{Providers: agentShapedProviders()},
	})
	require.NoError(t, err)

	model := modelSelectionPtr("acme/acme-large")
	_, err = w.Apply(agent.AgentConfigInput{Model: model})
	require.NoError(t, err, "the first claim resolves")

	// Providers rotated away — the SAME id re-claimed now must fail.
	_, err = w.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{Providers: []agent.ProviderEntry{
			{ID: "other", APIKey: "sk-other", BaseURL: "https://other.test/v1"},
		}},
		Model: modelSelectionPtr("acme/acme-large"),
	})
	require.Error(t, err, "a re-claim against a rotated provider set fails loud")
	var typed *agent.UnresolvedModelError
	require.True(t, errors.As(err, &typed))
	assert.Equal(t, "acme/acme-large", typed.Model)
	assert.Contains(t, err.Error(), "other", "the error names the rotated catalog")
}

// TestApply_DiskSeededUnresolvableModel_CarveOutStaysLoud — the
// batch-atomicity carve-out: a writer lifetime that INHERITED an
// unresolvable model from settings.json (pre-fix disk state, or a
// provider rotation since the last render) renders WITHOUT failing —
// the provider batch must land — but the degradation is loud: the
// default keys leave settings.json, the marker records the failed
// selection, and ModelSourceRouted names the unresolvable id.
func TestApply_DiskSeededUnresolvableModel_CarveOutStaysLoud(t *testing.T) {
	dir := t.TempDir()
	markerPath := filepath.Join(dir, modelResolutionWarningFile)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "settings.json"),
		[]byte(`{"theme":"dark","defaultProvider":"ghost-provider","defaultModel":"ghost-model"}`), 0o640))

	w := NewConfigWriter(dir, WithModelResolutionWarningPath(markerPath))

	// A provider batch lands under the inherited stale selection: the
	// render must NOT fail (batch-atomicity — the boot wedge class).
	_, err := w.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{Providers: agentShapedProviders()},
	})
	require.NoError(t, err, "an inherited unresolvable source must not wedge the provider batch")

	settings := readJSON(t, filepath.Join(dir, "settings.json"))
	assert.NotContains(t, settings, "defaultProvider",
		"the stale selection leaves settings.json (never poisons pi's startup model)")
	assert.Contains(t, settings, "theme", "unrelated settings preserved")

	// The typed condition: the marker records the failed selection for
	// healthz, and the model-source state names it for statusz and the
	// spawn pre-flight gate.
	marker, err := os.ReadFile(markerPath)
	require.NoError(t, err, "the inherited-stale carve-out stays loud via the marker")
	var payload struct {
		DefaultModel string `json:"defaultModel"`
	}
	require.NoError(t, json.Unmarshal(marker, &payload))
	assert.Equal(t, "ghost-provider/ghost-model", payload.DefaultModel)

	state := w.ModelSourceRouted()
	assert.False(t, state.Routed)
	assert.Equal(t, "ghost-provider/ghost-model", state.UnresolvedModel,
		"statusz and the spawn gate must see the unresolvable id")
}

// TestApply_UnresolvableClaim_ClearsThenReclaims — the clear (empty
// selection) is not a claim: it succeeds and removes the marker; the
// next real claim is verified against the live set.
func TestApply_UnresolvableClaim_ClearsThenReclaims(t *testing.T) {
	w, dir := newTestWriter(t)
	markerPath := filepath.Join(dir, modelResolutionWarningFile)

	// Seed a marker the way a pre-fix boot left it (the stale-marker
	// hygiene the render maintains).
	require.NoError(t, os.WriteFile(markerPath, []byte(`{"defaultModel":"old/stale"}`), 0o640))

	clear := modelSelectionPtr("")
	_, err := w.Apply(agent.AgentConfigInput{Model: clear})
	require.NoError(t, err, "a clear is not a claim — never a render error")
	assert.NoFileExists(t, markerPath, "a clear clears the marker")

	model := modelSelectionPtr("acme/acme-large")
	_, err = w.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{Providers: agentShapedProviders()},
		Model:     model,
	})
	require.NoError(t, err)
	settings := readJSON(t, filepath.Join(dir, "settings.json"))
	assert.Equal(t, `"acme"`, string(settings["defaultProvider"]))
}

// TestApply_UnresolvableModelClaim_OtherSourcesUnaffected — a failed
// model claim does not poison the OTHER sources' Applies: the render
// error is scoped to the model leg (the claim), and a providers-only
// Apply on the same writer still succeeds.
func TestApply_UnresolvableModelClaim_OtherSourcesUnaffected(t *testing.T) {
	w, dir := newTestWriter(t)

	_, err := w.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{Providers: agentShapedProviders()},
	})
	require.NoError(t, err)

	_, err = w.Apply(agent.AgentConfigInput{
		MCPServers: &agent.MCPServerChange{Servers: []agent.MCPServerEntry{
			{Name: "docs", Transport: "http", URL: "https://docs.example.test/mcp"},
		}},
	})
	require.NoError(t, err)

	providers := readModelsProviders(t, dir)
	assert.Contains(t, providers, "acme")
	servers := readMCPServers(t, dir)
	assert.Contains(t, servers, "docs")
}

func modelSelectionPtr(s string) *agent.ModelSelection {
	sel := agent.ModelSelection(s)
	return &sel
}

// TestBootStamp_PreservesFailedClaimMarker — the two-lifetime pin
// (review round 0, pi-bootstamp-clears-failedclaim-marker): the
// materialize chain's applyModel error path writes the model-resolution
// marker for a REFUSED workspace-model claim, and agentd's boot stamp
// (ensureBootPiConfig — a NEW writer lifetime over the same dir, empty
// Apply, no model source anywhere) runs AFTER it. The stamp's render
// must NOT treat "writer has no model source" as evidence the failed
// selection healed: the marker IS the record of the failed selection —
// healthz reads it into the AgentHealthy condition and the spawn
// pre-flight's marker leg refuses worker sessions on it. Erasing it
// here would restore the incident's silent fallback for every fresh-pod
// failed claim. The marker clears on the HEAL (a render that RESOLVES
// the selection) or an explicit clear — never on mere absence.
func TestBootStamp_PreservesFailedClaimMarker(t *testing.T) {
	dir := t.TempDir()
	markerPath := filepath.Join(dir, modelResolutionWarningFile)

	// Lifetime 1 — the materialize chain: the workspace default's claim
	// is refused (typed render error), and the boot chain records the
	// failed selection in the marker (boot_harness.go applyModel's
	// error path → writeModelResolutionWarning).
	w1 := NewConfigWriter(dir, WithModelResolutionWarningPath(markerPath))
	_, err := w1.Apply(agent.AgentConfigInput{Model: modelSelectionPtr("ghost-provider/ghost-model")})
	require.Error(t, err, "the claim fails loud (the fail-loud contract)")
	var typed *agent.UnresolvedModelError
	require.True(t, errors.As(err, &typed))
	require.NoError(t, os.WriteFile(markerPath,
		[]byte(`{"defaultModel":"ghost-provider/ghost-model"}`), 0o640))

	// Lifetime 2 — the agentd boot stamp: a fresh writer over the same
	// dir, empty Apply, no model source anywhere.
	w2 := NewConfigWriter(dir, WithModelResolutionWarningPath(markerPath))
	_, err = w2.Apply(agent.AgentConfigInput{})
	require.NoError(t, err)

	marker, readErr := os.ReadFile(markerPath)
	require.NoError(t, readErr, "the boot stamp's empty render must NOT erase the failed-claim marker")
	var payload struct {
		DefaultModel string `json:"defaultModel"`
	}
	require.NoError(t, json.Unmarshal(marker, &payload))
	assert.Equal(t, "ghost-provider/ghost-model", payload.DefaultModel)

	// The gate's writer leg stays silent (no source), the marker leg
	// carries the signal: ModelSourceRouted reports the honest
	// no-model-source state the spawn pre-flight pairs with the marker.
	state := w2.ModelSourceRouted()
	assert.False(t, state.Routed)
	assert.Empty(t, state.UnresolvedModel,
		"no source in this lifetime — the marker names the failed selection")

	// The heal clears it: a RESOLVING claim in the same lifetime
	// removes the marker (never on mere absence, always on resolve).
	_, err = w2.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{Providers: agentShapedProviders()},
		Model:     modelSelectionPtr("acme/acme-large"),
	})
	require.NoError(t, err)
	assert.NoFileExists(t, markerPath, "a resolving render heals the marker away")
}
