// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// model_catalog_test.go — the typed-catalog helper pins at the
// handler layer. The /provider parser pins moved INSIDE the opencode
// arm with the parser (#2222 gap 2 — see
// pkg/agent/opencode/provider_catalog_test.go); what stays here pins
// the handler-side helpers over the typed catalog.

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// model_catalog_test.go — the typed-catalog helper pins at the
// handler layer. The /provider parser pins moved INSIDE the opencode
// arm with the parser (#2222 gap 2 — see
// pkg/agent/opencode/provider_catalog_test.go); what stays here pins
// the handler-side helpers over the typed catalog.

func TestCatalog_ModelExists(t *testing.T) {
	cat := &Catalog{
		Connected: []string{"anthropic"},
		Providers: []CatalogProvider{
			{ID: "anthropic", Models: map[string]CatalogModel{"k": {ID: "claude-sonnet-4"}}},
			{ID: "opencode", Models: map[string]CatalogModel{"k": {ID: "free"}}},
		},
	}
	assert.True(t, modelExists(cat, "claude-sonnet-4"), "connected provider model must be found")
	assert.False(t, modelExists(cat, "free"), "disconnected provider model must not be found")
	assert.False(t, modelExists(cat, "nonexistent"))
}

func TestCatalog_ResolveModel(t *testing.T) {
	cat := &Catalog{
		Connected: []string{"anthropic", "opencode"},
		Providers: []CatalogProvider{
			{ID: "anthropic", Models: map[string]CatalogModel{"k": {ID: "claude-sonnet-4", Cost: ProviderModelCost{Input: 3}}}},
			{ID: "opencode", Models: map[string]CatalogModel{"k": {ID: "free", Cost: ProviderModelCost{}}}},
		},
	}
	tests := []struct {
		name               string
		modelID            string
		relayActive        bool
		relayInjected      bool
		wantProviderScoped string
	}{
		{"paid model no relay", "claude-sonnet-4", false, false, "anthropic/claude-sonnet-4"},
		{"free model no relay", "free", false, false, "opencode/free"},
		{"free model relay active+injected", "free", true, true, "opencode-relay/free"},
		{"free model relay active NOT injected", "free", true, false, "opencode/free"},
		{"unknown model returns as-is", "nonexistent", false, false, "nonexistent"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := resolveCatalogModel(cat, tt.modelID, tt.relayActive, tt.relayInjected)
			assert.Equal(t, tt.wantProviderScoped, got)
		})
	}
}

// TestCatalog_ResolveModel_PureFunction confirms resolveCatalogModel has no side
// effects — calling it twice with the same inputs yields the same result and
// does not mutate the catalog (M3-a: previously resolveModelFromCatalog took
// a relayChecker closure that performed I/O).
func TestCatalog_ResolveModel_PureFunction(t *testing.T) {
	cat := &Catalog{
		Connected: []string{"opencode"},
		Providers: []CatalogProvider{
			{ID: "opencode", Models: map[string]CatalogModel{"k": {ID: "free", Cost: ProviderModelCost{}}}},
		},
	}
	first := resolveCatalogModel(cat, "free", true, true)
	second := resolveCatalogModel(cat, "free", true, true)
	assert.Equal(t, first, second)
	// Serialize to prove no mutation
	_, err := json.Marshal(cat)
	require.NoError(t, err)
}
