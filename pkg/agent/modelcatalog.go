// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

// modelcatalog.go — the agent-neutral model catalog: the typed
// interchange the ModelClient seam carries (#2222 gap 2, the #2193
// ProviderEntry pattern applied one layer up).
//
// Pre-#2222 the seam's interchange was []byte carrying opencode's
// GET /provider JSON — the same disease as pre-#2193 F1: the pi arm
// FORGED a sibling opencode document (pkg/agent/pi/modelsclient.go's
// interchangeCatalogJSON) so the API's opencodeProviderParser could
// parse it, and a third harness would have to parse or forge
// opencode's JSON too. The fix is the Providers pattern: the seam
// carries typed entries; each arm's wire knowledge (the /provider
// body, the get_available_models envelope) is parsed INSIDE the arm,
// never across the seam.
//
// The types are the handlers package's former Catalog family moved
// to this package (the one place both seam sides can import — the
// handlers alias them back in api/internal/handlers/model_catalog.go
// so existing code keeps its names); the opencode parser moved to
// pkg/agent/opencode, the pi conversion renders these entries
// directly (no JSON forging).

import "errors"

// ErrModelCatalogUnparseable marks a catalog read whose transport
// leg succeeded but whose body the ARM could not decode (opencode
// schema drift across versions is the documented case). The handler
// degrades exactly as the pre-#2222 parse-error branch did — GET
// serves an empty model list, PUT skips catalog validation — instead
// of answering 502 for a fetch that DID answer.
var ErrModelCatalogUnparseable = errors.New("model catalog unparseable")

// ModelCost holds the per-token cost for a model. Zero on both
// fields identifies a free-tier model (e.g. opencode's built-in
// models).
type ModelCost struct {
	Input  float64 `json:"input"`
	Output float64 `json:"output"`
}

// ModelEntry is one model in a provider's catalog listing.
// SupportsVision is tri-state: nil means the catalog carried no
// capability metadata (unknown — callers must not treat unknown as
// text-only, issue #1307: a false "text-only" strips user images
// from vision models).
type ModelEntry struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	Cost           ModelCost `json:"cost"`
	SupportsVision *bool     `json:"supportsVision,omitempty"`
}

// ModelProviderEntry groups models under a provider. Models is keyed
// by the provider-local model key (which may differ from the model's
// own ID — opencode's /provider map key vs its id field; arms whose
// wire has no separate key key by ID).
type ModelProviderEntry struct {
	ID     string                `json:"id"`
	Models map[string]ModelEntry `json:"models"`
}

// ModelCatalog is the neutral, harness-agnostic shape of a model
// listing: the ModelClient seam's typed interchange (#2222 gap 2).
// Connected holds provider IDs the harness reports as active;
// Providers holds the full provider→model tree. A nil *ModelCatalog
// is "no catalog" (the degraded verdicts); an empty one is a valid,
// connected-nothing answer.
type ModelCatalog struct {
	Connected []string             `json:"connected"`
	Providers []ModelProviderEntry `json:"all"`
}
