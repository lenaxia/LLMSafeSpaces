// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// provider_catalog.go — the opencode wire knowledge for the model
// catalog, INSIDE the opencode arm (#2222 gap 2).
//
// Pre-#2222 the ModelClient seam's interchange was this package's
// GET /provider JSON ([]byte) and the API's opencodeProviderParser
// parsed it one layer up — so the pi arm had to FORGE a sibling
// opencode document (the same disease as pre-#2193 F1). The seam now
// carries the typed agent.ModelCatalog; this file is where the
// opencode wire format converts to it (the parser moved here from
// api/internal/handlers/model_catalog.go, byte-identical logic) and
// WorkspaceClient.ListModels answers the typed catalog.

import (
	"encoding/json"
	"fmt"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// ParseProviderCatalog parses opencode's GET /provider response into
// the typed neutral catalog. The wire shape is
// {"connected":["id",...],"all":[{"id","models"}]}. An unparseable
// body wraps agent.ErrModelCatalogUnparseable (the handler's
// degraded-parse branch); an EMPTY body yields an empty catalog
// (the caller distinguishes transport truth from emptiness).
func ParseProviderCatalog(raw []byte) (*agent.ModelCatalog, error) {
	if len(raw) == 0 {
		return &agent.ModelCatalog{}, nil
	}
	var provResp struct {
		Connected []string `json:"connected"`
		All       []struct {
			ID     string `json:"id"`
			Models map[string]struct {
				ID   string          `json:"id"`
				Name string          `json:"name"`
				Cost agent.ModelCost `json:"cost"`
				modelVisionMeta
			} `json:"models"`
		} `json:"all"`
	}
	if err := json.Unmarshal(raw, &provResp); err != nil {
		return nil, fmt.Errorf("%w: parse opencode /provider response: %v", agent.ErrModelCatalogUnparseable, err)
	}
	catalog := &agent.ModelCatalog{Connected: provResp.Connected}
	for _, p := range provResp.All {
		cp := agent.ModelProviderEntry{ID: p.ID, Models: make(map[string]agent.ModelEntry, len(p.Models))}
		for k, m := range p.Models {
			cp.Models[k] = agent.ModelEntry{
				ID:             m.ID,
				Name:           m.Name,
				Cost:           m.Cost,
				SupportsVision: m.supportsVision(),
			}
		}
		catalog.Providers = append(catalog.Providers, cp)
	}
	return catalog, nil
}

// modelVisionMeta is the optional per-model metadata the provider catalog
// may carry about image input (issue #1307). All shapes are optional and
// independently evidenced: capabilities.input.image is the resolved
// /config/providers shape (live-validated 2026-09-13), capabilities.attachment
// is where a config-declared attachment surfaces in GET /provider
// (probe-verified 2026-10-05 — the ONLY signal a custom-endpoint model's
// credential can set; its input.image is a synthesized false), top-level
// attachment is the models.dev flag, modalities.input is the registry list
// the #1307 incident quoted.
type modelVisionMeta struct {
	Attachment   *bool `json:"attachment"`
	Capabilities *struct {
		// Attachment mirrors models.dev's flag inside the resolved
		// capabilities block; carries the credential declaration for
		// custom-endpoint models.
		Attachment *bool `json:"attachment"`
		Input      *struct {
			Image *bool `json:"image"`
		} `json:"input"`
	} `json:"capabilities"`
	Modalities *struct {
		Input []string `json:"input"`
	} `json:"modalities"`
}

// supportsVision resolves the tri-state capability. OR-merge over the
// capability block — AGREES with the seam's ModelInfo resolver
// (pkg/agent/opencode loopback.go, PR #1624 r2) on every capability-block
// shape: any PRESENT signal that is true makes the model vision-capable
// (a declared attachment overrides the synthesized image:false of
// custom-endpoint models); only every-present-signal-false resolves to
// false; NO signal present resolves to nil — unknown, never a silent
// false (the #1307 fail-safe direction: a false "text-only" would strip
// user images from vision models).
//
// DELIBERATE divergence beyond the capability block (review r2
// correctness-2): this resolver ALSO consumes the top-level
// models.dev `attachment` flag and the `modalities` registry list —
// endpoint-mediated extras the seam never parses (the seam's gates must
// not strip on seam-unknown, and this endpoint can see richer shapes).
// The divergences include picker-TRUE vs seam-KNOWN-FALSE (a model
// whose /provider entry carries top-level attachment:true but whose
// /config/providers capability block says input.image:false) — always
// in the OVERSTATING direction: the picker may claim vision the gates
// refuse, so a user-visible claim never strips images or blocks a send
// the seam would allow; seam-TRUE always comes from a capabilities
// boolean this resolver also reads.
func (m modelVisionMeta) supportsVision() *bool {
	var present []bool
	if m.Capabilities != nil {
		if m.Capabilities.Attachment != nil {
			present = append(present, *m.Capabilities.Attachment)
		}
		if m.Capabilities.Input != nil && m.Capabilities.Input.Image != nil {
			present = append(present, *m.Capabilities.Input.Image)
		}
	}
	if m.Attachment != nil {
		present = append(present, *m.Attachment)
	}
	if len(present) > 0 {
		v := false
		for _, p := range present {
			if p {
				v = true
				break
			}
		}
		return &v
	}
	if m.Modalities != nil {
		v := false
		for _, mod := range m.Modalities.Input {
			if mod == "image" {
				v = true
				break
			}
		}
		return &v
	}
	return nil
}

// --- The 2.x model catalog (GET /api/model — #2269's ListModels arm) ---
//
// The 2.x catalog is a DIFFERENT document than V1's GET /provider:
// {location, data: [Model.Info]} — per-model entries carrying
// providerID, modelID, name, limit{context,input,output},
// capabilities{input:[...]} (openapi-2.4.5). The two parsers below
// translate it into the SAME interchange the V1 parsers answer (the
// agent.ModelCatalog for the ModelClient seam, the []session.ModelInfo
// for the adapter's contract surface) so the consumers are
// generation-blind — the seam, not the caller, owns the wire.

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
