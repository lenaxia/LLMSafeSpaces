// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// provider_catalog.go — the opencode wire knowledge for the model
// catalog, INSIDE the opencode arm (#2222 gap 2).
//
// Pre-#2222 the ModelClient seam's interchange was this package's raw
// catalog JSON ([]byte) and the API parsed it one layer up — so the pi
// arm had to FORGE a sibling opencode document (the same disease as
// pre-#2193 F1). The seam now carries the typed agent.ModelCatalog;
// this file is where the opencode wire format converts to it and
// WorkspaceClient.ListModels answers the typed catalog. (The 1.x
// GET /provider parser was deleted with 1.x support,
// tsk-daring-council-greets.)

import (
	"encoding/json"
	"fmt"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// --- The 2.x model catalog (GET /api/model — #2269's ListModels arm) ---
//
// The 2.x catalog is {location, data: [Model.Info]} — per-model entries
// carrying providerID, modelID, name, limit{context,input,output},
// capabilities{input:[...]} (openapi-2.4.5). The two parsers below
// translate it into the platform interchange (the agent.ModelCatalog
// for the ModelClient seam, the []session.ModelInfo for the adapter's
// contract surface) — the seam, not the caller, owns the wire.

// modelEntryV2 is one Model.Info record from GET /api/model (the
// fields the platform consumes).
type modelEntryV2 struct {
	ID         string `json:"id"`
	ModelID    string `json:"modelID"`
	ProviderID string `json:"providerID"`
	Name       string `json:"name"`
	Enabled    bool   `json:"enabled"`
	Limit      *struct {
		Context int64 `json:"context"`
		Input   int64 `json:"input"`
		Output  int64 `json:"output"`
	} `json:"limit"`
	Capabilities *struct {
		Input []string `json:"input"`
	} `json:"capabilities"`
	Cost []struct {
		Input  float64 `json:"input"`
		Output float64 `json:"output"`
	} `json:"cost"`
}

// visionV2 resolves the tri-state image-input capability from the 2.x
// entry's capabilities.input list ("image" present ⇒ true) — the #1307
// discipline: capabilities absent means UNKNOWN (nil), never a silent
// false that would strip user images.
func (m *modelEntryV2) visionV2() *bool {
	if m.Capabilities == nil {
		return nil
	}
	v := false
	for _, in := range m.Capabilities.Input {
		if in == "image" {
			v = true
			break
		}
	}
	return &v
}

// parseModelCatalogV2 parses the GET /api/model body into the seam's
// typed agent.ModelCatalog. The 2.x catalog carries no
// provider-level "connected" list (V1's {connected: [...]}); the
// per-model `enabled` flag is the connected truth: a provider is
// connected when it has at least one enabled model (the port
// decision — enabled is the server's own "this model is servable
// here" mark). Model keys: provider-local modelID (V1's /provider
// map-key twin), falling back to the full id.
func parseModelCatalogV2(raw []byte) (*agent.ModelCatalog, error) {
	if len(raw) == 0 {
		return &agent.ModelCatalog{}, nil
	}
	var env struct {
		Data []modelEntryV2 `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("%w: parse opencode /api/model response: %v", agent.ErrModelCatalogUnparseable, err)
	}
	byProvider := map[string]*agent.ModelProviderEntry{}
	connected := map[string]bool{}
	for i := range env.Data {
		m := &env.Data[i]
		provider := m.ProviderID
		model := m.ModelID
		if model == "" {
			model = m.ID
		}
		if provider == "" || model == "" {
			continue
		}
		entry := agent.ModelEntry{
			ID:             model,
			Name:           m.Name,
			SupportsVision: m.visionV2(),
		}
		if len(m.Cost) > 0 {
			entry.Cost = agent.ModelCost{Input: m.Cost[0].Input, Output: m.Cost[0].Output}
		}
		p, ok := byProvider[provider]
		if !ok {
			p = &agent.ModelProviderEntry{ID: provider, Models: make(map[string]agent.ModelEntry)}
			byProvider[provider] = p
		}
		p.Models[model] = entry
		if m.Enabled {
			connected[provider] = true
		}
	}
	catalog := &agent.ModelCatalog{Providers: make([]agent.ModelProviderEntry, 0, len(byProvider))}
	for _, p := range byProvider {
		catalog.Providers = append(catalog.Providers, *p)
	}
	for id := range connected {
		catalog.Connected = append(catalog.Connected, id)
	}
	return catalog, nil
}

// parseModelCatalogContractV2 parses the GET /api/model body into the
// adapter contract's []session.ModelInfo (the V1
// parseProviderCatalogForContract twin): one ModelInfo per ENABLED
// model — the 2.x connected truth — with the limit/capability fields
// the contract carries.
func parseModelCatalogContractV2(raw []byte) ([]session.ModelInfo, error) {
	var env struct {
		Data []modelEntryV2 `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("opencode 2.x model catalog: parse: %w", err)
	}
	var out []session.ModelInfo
	for _, m := range env.Data {
		if !m.Enabled {
			continue
		}
		id := m.ModelID
		if id == "" {
			id = m.ID
		}
		if id == "" || m.ProviderID == "" {
			continue
		}
		mi := session.ModelInfo{
			ID:          id,
			Provider:    m.ProviderID,
			DisplayName: m.Name,
		}
		if m.Limit != nil {
			mi.ContextWindow = m.Limit.Context
			mi.MaxOutput = m.Limit.Output
		}
		out = append(out, mi)
	}
	return out, nil
}
