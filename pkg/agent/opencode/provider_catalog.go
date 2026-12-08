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
