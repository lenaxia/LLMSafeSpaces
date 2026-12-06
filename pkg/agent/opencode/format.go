// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"encoding/json"
	"fmt"

	"github.com/lenaxia/llmsafespaces/pkg/secrets"
)

// FormatOpenCodeConfig renders a slice of validated LLMProviderData into
// the JSON shape opencode accepts.
//
// **Schema** (evidence-driven; established by live cluster probe in
// worklog 0128. Do NOT change without re-validating against a running
// opencode):
//
//	{
//	  "$schema": "https://opencode.ai/config.json",
//	  "provider": {                          <-- SINGULAR (not "providers")
//	    "<id>": {
//	      "options": {                       <-- direct, NO aisdk wrapper
//	        "apiKey":  "...",                <-- the credential
//	        "baseURL": "..."                 <-- in options, NOT in a
//	      },                                     separate `endpoint` object
//	      "models": { "<id>": { "name": "..." } }
//	    }
//	  },
//	  "model": "<id>/<modelID>"
//	}
//
// What pre-fix code generated, and why opencode rejected it:
//   - top-level key was `providers` (plural) → ConfigInvalidError
//   - apiKey lived at options.aisdk.provider.apiKey → ConfigInvalidError
//   - baseURL lived at endpoint.url → silently ignored (chat requests
//     went to api.openai.com instead of the operator's endpoint)
//
// The function is pure — no side effects, no filesystem access.
//
// Returns an error if providers is empty (callers MUST check for this
// — opencode treats an empty config differently and a "no-op write of
// an empty config" is a bug).
func FormatOpenCodeConfig(providers []secrets.LLMProviderData) ([]byte, error) {
	return formatConfig(providers, false)
}

// FormatInterchangeConfig renders the FULL provider set — including the
// auth-store-delivered credentials FormatOpenCodeConfig skips — as the
// harness-neutral interchange payload (#2167): a writer whose harness
// delivers first-party keys through the provider map (the pi writer:
// BaseURL=="" entries land in auth.json) must receive the kind==
// "opencode" (zen) credentials too, or the relay bypass that keys on
// the rendered auth.json ("opencode": personal key) can never fire and
// a paying user's pod boot diverges by harness. The output shape is
// byte-identical to FormatOpenCodeConfig's; only the SKIP of the
// model-less kind:"opencode" entries differs (they render as bare
// {"options":{"apiKey":…}} first-party blocks).
//
// Byte-parity note: FormatOpenCodeConfig itself is unchanged — the
// opencode boot chain keeps its exact pre-#2167 bytes; only consumers
// that need every staged credential in the payload call this variant.
func FormatInterchangeConfig(providers []secrets.LLMProviderData) ([]byte, error) {
	return formatConfig(providers, true)
}

func formatConfig(providers []secrets.LLMProviderData, includeAuthStoreCredentials bool) ([]byte, error) {
	if len(providers) == 0 {
		return nil, fmt.Errorf("FormatOpenCodeConfig: no providers to render")
	}

	cfg := opencodeConfig{
		Schema:   "https://opencode.ai/config.json",
		Provider: make(map[string]*opencodeProvider, len(providers)),
	}

	for _, p := range providers {
		// #1300 fix-design 2(a): kind:"opencode" (zen) credentials carry
		// no model list and no baseURL — they would render
		// {"options":{"apiKey":…}} blocks that contribute nothing (their
		// delivery path is the auth-store merge, per #1296). opencode
		// admits such blocks, but they widen the config the V2 ingest
		// must tolerate for zero value. Skip exactly that shape —
		// NOT first-party keys without an allowlist (anthropic/openai/
		// … with Models empty): those blocks are the config-side key
		// delivery that opencode's catalog merges with built-in models.
		// FormatInterchangeConfig re-includes them for harnesses whose
		// writer delivers first-party keys through the provider map (see
		// its doc comment).
		if p.Kind == "opencode" && len(p.Models) == 0 && !includeAuthStoreCredentials {
			continue
		}

		op := &opencodeProvider{
			Options: opencodeOptions{
				APIKey:  p.APIKey,
				BaseURL: p.BaseURL, // empty string is omitted via omitempty
			},
		}

		// Providers with a custom BaseURL are OpenAI-compatible third-party
		// endpoints (e.g. LiteLLM proxies). Set npm so opencode uses the
		// @ai-sdk/openai-compatible SDK, which calls /v1/chat/completions.
		// Without this, built-in provider IDs like "openai" trigger opencode's
		// first-party OpenAI SDK which calls /v1/responses — a path that most
		// LiteLLM proxies don't expose.
		if p.BaseURL != "" {
			op.NPM = "@ai-sdk/openai-compatible"
		}

		if len(p.Models) > 0 {
			op.Models = make(map[string]*opencodeModel, len(p.Models))
			for _, m := range p.Models {
				om := &opencodeModel{}
				if m.Label != "" {
					om.Name = m.Label
				}
				// Credential-declared attachment capability (probe-
				// verified 2026-10-05): opencode's schema accepts a
				// per-model `attachment` boolean and surfaces it in
				// /config/providers capabilities.attachment. nil stays
				// omitted — undeclared is a valid state (opencode's
				// own catalog decides for models it knows).
				if m.Attachment != nil {
					om.Attachment = m.Attachment
				}
				// opencode's published JSON Schema requires BOTH context and
				// output when `limit` is present (required: ["context", "output"],
				// additionalProperties: false). Emitting a partial block makes
				// opencode reject the entire config with SchemaError, so we omit
				// the whole block when either value is missing. Re-validate against
				// https://opencode.ai/config.json before relaxing this rule.
				if m.ContextLimit > 0 && m.OutputLimit > 0 {
					om.Limit = &opencodeModelLimit{
						Context: m.ContextLimit,
						Output:  m.OutputLimit,
					}
				}
				op.Models[m.ID] = om
			}
		}

		// Key the provider map by Slug — this is the literal value
		// opencode persists as `providerID` on session records. Pre-
		// Epic-55 this was keyed by Provider (the SDK kind), causing
		// identity collisions when two credentials of the same SDK
		// kind existed for the same owner.
		cfg.Provider[p.Slug] = op

		// First provider with a Default wins.
		if cfg.Model == "" && p.Default != "" {
			cfg.Model = p.Default
		}
	}

	// json.Marshal is deterministic for maps (sorted keys) since Go 1.12.
	return json.MarshalIndent(cfg, "", "  ")
}

// --- internal types (not exported) ---
//
// JSON tag ordering matters for the snapshot test. Go's json package
// emits fields in struct-declaration order (NOT alphabetical), so the
// field order below is the wire-format order.

type opencodeConfig struct {
	Schema   string                       `json:"$schema"`
	Provider map[string]*opencodeProvider `json:"provider"`
	Model    string                       `json:"model,omitempty"`
}

type opencodeProvider struct {
	// NPM specifies the AI SDK package to use for this provider.
	// When set to "@ai-sdk/openai-compatible", opencode uses the generic
	// OpenAI-compatible SDK which calls /v1/chat/completions. This MUST
	// be set for any provider with a custom BaseURL — if omitted, opencode
	// treats built-in provider IDs (like "openai") as first-party and uses
	// their native SDK (which may call /v1/responses or other non-standard
	// paths that a LiteLLM proxy won't support).
	NPM     string                    `json:"npm,omitempty"`
	Options opencodeOptions           `json:"options"`
	Models  map[string]*opencodeModel `json:"models,omitempty"`
}

type opencodeOptions struct {
	APIKey  string `json:"apiKey,omitempty"`
	BaseURL string `json:"baseURL,omitempty"`
}

type opencodeModel struct {
	Name  string              `json:"name,omitempty"`
	Limit *opencodeModelLimit `json:"limit,omitempty"`
	// Attachment is the credential-declared image-input capability.
	// Pointer/omitempty: absent = undeclared. See FormatOpenCodeConfig.
	Attachment *bool `json:"attachment,omitempty"`
}

// opencodeModelLimit mirrors opencode's published JSON Schema for the model
// `limit` object (https://opencode.ai/config.json). The schema declares
// `required: ["context", "output"]` with `additionalProperties: false`, so
// callers MUST set both fields. FormatOpenCodeConfig enforces this by only
// allocating opencodeModelLimit when both are non-zero. The `input` field
// in the schema is optional and intentionally not modeled — opencode treats
// `input` as a separate cap from `context` and we have no source of truth
// for it; omitting it leaves opencode's built-in default in effect.
type opencodeModelLimit struct {
	Context int `json:"context"`
	Output  int `json:"output"`
}
