// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// model_catalog.go — the handler-side view of the model catalog.
//
// #2222 gap 2: the ModelClient seam now carries the typed
// agent.ModelCatalog (pkg/agent/modelcatalog.go — the #2193
// ProviderEntry pattern applied to the catalog: no arm's wire JSON
// crosses the seam; each arm parses its own format inside itself).
// The names below are aliases so this package's consumers keep their
// vocabulary; the helpers (modelExists, resolveModel, connectedSet)
// operate on the typed catalog unchanged.
//
// The opencode wire parser moved to the arm
// (pkg/agent/opencode/provider_catalog.go); the ModelCatalogParser
// interface is RETIRED — with typed entries at the seam there is
// nothing left for the handler layer to parse, which is the point: a
// third harness implements its own conversion inside its arm and
// never forges a sibling arm's document.

import (
	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// ProviderModelCost holds the per-token cost for a model. Zero on both
// fields identifies a free-tier model (e.g. opencode's built-in models).
type ProviderModelCost = agent.ModelCost

// CatalogModel is a single model entry in a catalog.
// SupportsVision is tri-state: nil means the catalog carried no capability
// metadata (unknown — callers must not treat unknown as text-only, issue
// #1307: a false "text-only" strips user images from vision models).
type CatalogModel = agent.ModelEntry

// CatalogProvider groups models under a provider. Models is keyed by the
// provider-local model key (which may differ from the model's own ID).
type CatalogProvider = agent.ModelProviderEntry

// Catalog is the normalized, agent-agnostic shape of a model listing —
// the ModelClient seam's typed interchange (#2222 gap 2). Connected
// holds provider IDs the agent reports as active; Providers holds the
// full provider→model tree.
type Catalog = agent.ModelCatalog

// modelExists returns true if modelID appears in any connected
// provider's model list.
func modelExists(c *Catalog, modelID string) bool {
	if c == nil {
		return false
	}
	connectedSet := catalogConnectedSet(c)
	for _, p := range c.Providers {
		if !connectedSet[p.ID] {
			continue
		}
		for modelKey, m := range p.Models {
			id := m.ID
			if id == "" {
				id = modelKey
			}
			if id == modelID {
				return true
			}
		}
	}
	return false
}

// resolveCatalogModel finds the provider-scoped model ID
// ("providerID/modelID") for the given model, applying the relay remap
// when relay is active and injected.
//
// relayInjected is pre-resolved by the caller (M3-a) — this function
// is pure.
func resolveCatalogModel(c *Catalog, modelID string, relayGloballyEnabled, relayInjected bool) string {
	if c == nil {
		return modelID
	}
	connectedSet := catalogConnectedSet(c)
	for _, p := range c.Providers {
		if !connectedSet[p.ID] {
			continue
		}
		for modelKey, m := range p.Models {
			id := m.ID
			if id == "" {
				id = modelKey
			}
			if id != modelID {
				continue
			}
			providerID := p.ID
			if relayGloballyEnabled && relayInjected && isZeroCostOpencode(providerID, m.Cost) {
				providerID = "opencode-relay"
			}
			return providerID + "/" + id
		}
	}
	return modelID
}

func catalogConnectedSet(c *Catalog) map[string]bool {
	set := make(map[string]bool, len(c.Connected))
	for _, id := range c.Connected {
		set[id] = true
	}
	return set
}
