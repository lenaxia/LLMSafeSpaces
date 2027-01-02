// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// opencode_v2_models_fake_test.go — the models-flow pins' opencode 2.x
// pod wiring: the generation probe answer (GET /api/info → 200 JSON
// {"version"}; opencode 1.x is refused at resolve), the 2.x model
// catalog document (GET /api/model → {location, data: [Model.Info]})
// and the 2.x config patch body (PATCH /api/experimental/config →
// {"agents": {"build": {"model": "provider/model"}}}).

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// v2ModelsPod wraps a pod handler as an opencode 2.x pod: GET /api/info
// answers the 2.x generation, every other request reaches inner.
func v2ModelsPod(inner http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/info" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"version":"2.4.5"}`))
			return
		}
		inner(w, r)
	}
}

// v2ModelCatalog renders a catalog fixture written in the compact
// provider notation — {"connected": [providerID...], "all": [{"id":
// providerID, "models": {modelID: {"name", "cost": {input, output},
// "attachment"?, "capabilities"?: {"input": {"image"}}}}}]} — as the
// 2.x GET /api/model document: one Model.Info per model, enabled iff
// its provider is connected (the 2.x connected truth), the cost as the
// one-tier cost list, the image-input capability as capabilities.input.
func v2ModelCatalog(t *testing.T, fixture string) string {
	t.Helper()
	var doc struct {
		Connected []string `json:"connected"`
		All       []struct {
			ID     string `json:"id"`
			Models map[string]struct {
				Name string `json:"name"`
				Cost *struct {
					Input  float64 `json:"input"`
					Output float64 `json:"output"`
				} `json:"cost"`
				Attachment   *bool `json:"attachment"`
				Capabilities *struct {
					Input *struct {
						Image *bool `json:"image"`
					} `json:"input"`
				} `json:"capabilities"`
			} `json:"models"`
		} `json:"all"`
	}
	require.NoError(t, json.Unmarshal([]byte(fixture), &doc), "catalog fixture must parse")
	connected := map[string]bool{}
	for _, id := range doc.Connected {
		connected[id] = true
	}
	data := make([]map[string]any, 0)
	for _, p := range doc.All {
		for modelID, m := range p.Models {
			entry := map[string]any{
				"id":         p.ID + "/" + modelID,
				"modelID":    modelID,
				"providerID": p.ID,
				"name":       m.Name,
				"enabled":    connected[p.ID],
			}
			if m.Cost != nil {
				entry["cost"] = []map[string]float64{{"input": m.Cost.Input, "output": m.Cost.Output}}
			}
			var image *bool
			if m.Capabilities != nil && m.Capabilities.Input != nil {
				image = m.Capabilities.Input.Image
			}
			if m.Attachment != nil {
				image = m.Attachment
			}
			if image != nil {
				input := []string{"text"}
				if *image {
					input = append(input, "image")
				}
				entry["capabilities"] = map[string]any{"input": input}
			}
			data = append(data, entry)
		}
	}
	out, err := json.Marshal(map[string]any{"location": map[string]any{}, "data": data})
	require.NoError(t, err)
	return string(out)
}

// v2PatchedModel decodes a 2.x config patch body and returns the model
// it sets (agents.build.model — PatchConfigV2's "model" key mapping).
func v2PatchedModel(r *http.Request) string {
	var body struct {
		Agents map[string]struct {
			Model string `json:"model"`
		} `json:"agents"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	return body.Agents["build"].Model
}
