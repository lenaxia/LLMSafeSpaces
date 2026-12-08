package opencode

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"go.uber.org/zap"
)

// Capabilities is what the adapter needs to know about the opencode binary
// it is talking to. Upstream does not offer interface stability across
// patch releases (the v2 route group was deleted in 1.18.10 and revived
// with a different model-ref schema by 1.18.15 — see #1119), so the adapter
// detects instead of assuming. Every field must be probed from the live
// binary; none may be inferred from a version comment.
type Capabilities struct {
	// V2PromptRoute is true when POST /api/session/:sid/prompt exists.
	V2PromptRoute bool
	// ModelRefIDKey is true when Model.Ref serializes as {"id", "providerID"}
	// (observed on opencode >= 1.18.15). False means the legacy
	// {"modelID", "providerID"} shape (<= 1.18.14). The per-prompt model
	// override is silently rejected when the wrong shape is sent (#1119
	// stress finding 5) — this probe is what prevents a repeat.
	ModelRefIDKey bool
	// ModelRefLegacy is true ONLY on a positive legacy probe (the 400
	// named ["model"]["modelID"]). It distinguishes "probed legacy" from
	// "indeterminate" — the latter defaults to the pinned floor's
	// id-key shape (see probeCapabilities).
	ModelRefLegacy bool
	// ServerGenerationV2 is true when the server is opencode 2.x (the
	// rewritten HttpApi). Discriminator: GET /api/info answers JSON with
	// a "version" string on 2.x; on 1.18.x the same URL answers the
	// web-app HTML catch-all — 200 text/html, the SAME silent-200 trap
	// as the dead V1 GET routes on 2.x (spike 2026-12-08, both binaries
	// live-probed: 1.18.35 /api/info → 200 HTML; 2.4.5 → 200 JSON
	// {"version":"2.4.5"}). The status code carries no information; only
	// the decoded body does. This field selects the prompt body
	// generation (nested {prompt:{text}} on 1.18.x vs flat
	// {text, delivery} on 2.x — spike-verified) and gates the 2.x-only
	// routes.
	ServerGenerationV2 bool
	// Probed is true once a probe completed (successfully or not); callers
	// can distinguish "not yet probed" from "probed, route absent".
	Probed bool
}

// missingKeyRe matches the missing-required-key pointer inside a 400
// InvalidRequestError from the model-set route. The live body is
// JSON-in-JSON, so the inner quotes arrive backslash-escaped
// (captured 1.18.15: `Missing key\n  at [\"model\"][\"id\"]`); the
// optional \\? keeps one regex correct for both escaped and bare forms.
var missingKeyRe = regexp.MustCompile(`\[\\?"model\\?"\]\[\\?"(id|modelID)\\?"\]`)

// probeCapabilities classifies the binary with read-only requests. Every
// probe sends a payload that CANNOT be accepted (empty model object; empty
// prompt body), so no session state is ever mutated — responses are
// validation errors whose shape carries the information.
//
// sessionID is the REAL session the caller is about to use: some binaries
// validate session existence BEFORE payload shape (observed live: a 1.18.15
// answering `{"message":"Invalid session ID"}` for a synthetic ID), which
// makes a bogus-session probe indeterminate — the 2026-08-29 regression:
// indeterminate fell back to the legacy modelID wire shape, 1.18.15
// silently dropped every per-prompt override, and all production messages
// ran on the workspace default model. The real session makes payload
// validation observable; the indeterminate fallback is now the pinned
// runtime floor (id-key shape).
func (c *Client) probeCapabilities(ctx context.Context, sessionID string) Capabilities {
	caps := Capabilities{Probed: true}

	// Server generation: GET /api/info — JSON with a version string means
	// the 2.x HttpApi; anything else (1.18.x answers the web-app HTML
	// catch-all with 200) means the 1.x line. Read-only, no session
	// state touched.
	if code, body := c.getRaw(ctx, "/api/info"); code == http.StatusOK {
		var info struct {
			Version string `json:"version"`
		}
		if err := json.Unmarshal(body, &info); err == nil && info.Version != "" {
			caps.ServerGenerationV2 = true
		}
	}

	// Route existence: POST /api/session/:sid/prompt with an invalid body.
	// Route present  -> 400 InvalidRequestError (JSON, "_tag":"InvalidRequestError")
	// Route absent   -> 404 or the SPA HTML fallback (non-JSON).
	if code, body := c.postRaw(ctx, "/api/session/00000000000000000000000000/prompt", map[string]any{}); code == 400 &&
		strings.Contains(string(body), "InvalidRequestError") {
		caps.V2PromptRoute = true
	}

	// Model.Ref shape: POST /api/session/:sid/model with an empty model
	// object. The 400 names the first missing required key:
	//   >= 1.18.15: Missing key ["model"]["id"]
	//   <= 1.18.14: Missing key ["model"]["modelID"]
	if sid := sessionID; sid != "" {
		if code, body := c.postRaw(ctx, "/api/session/"+sid+"/model", map[string]any{"model": map[string]any{}}); code == 400 {
			if m := missingKeyRe.FindSubmatch(body); m != nil {
				caps.ModelRefIDKey = string(m[1]) == "id"
				caps.ModelRefLegacy = string(m[1]) == "modelID"
			}
		}
	}
	// Indeterminate probe (validation ordering, transport, unknown body):
	// default to the pinned runtime floor — opencode 1.18.15's id-key
	// shape (the runbook floor since #1106). The legacy modelID shape is
	// only used on a POSITIVE legacy probe, never as a fallback.
	if caps.ModelRefIDKey {
		// positive id probe
	} else if !caps.ModelRefLegacy {
		caps.ModelRefIDKey = true
	}
	return caps
}

// Capabilities returns the probed capabilities, probing lazily once.
// On transport failure it returns the zero value with Probed=true and the
// adapter must treat the run as degraded (log loudly, use floor defaults).
func (c *Client) Capabilities(ctx context.Context) (Capabilities, error) {
	return c.capabilitiesFor(ctx, "")
}

// capabilitiesFor probes with an optional real session ID for
// existence-checked binaries (see probeCapabilities).
func (c *Client) capabilitiesFor(ctx context.Context, sessionID string) (Capabilities, error) {
	if c.capsSource != nil {
		return c.capsSource(ctx, sessionID)
	}
	c.capsOnce.Do(func() {
		if c.baseURL == "" {
			c.cached = Capabilities{Probed: true}
			return
		}
		pctx, cancel := context.WithTimeout(ctx, probeTimeout)
		defer cancel()
		c.cached = c.probeCapabilities(pctx, sessionID)
		if c.logger != nil && (!c.cached.V2PromptRoute || !c.cached.ModelRefIDKey) {
			// Indeterminate probes (transport error vs genuinely absent
			// route) degrade to the pinned-floor shapes; a missing prompt
			// route on a binary the platform intends to drive via V2 is a
			// deployment error worth failing loudly on.
			c.logger.Warn("opencode capability probe incomplete — adapter will use pinned-floor shapes",
				zap.Bool("v2PromptRoute", c.cached.V2PromptRoute),
				zap.Bool("modelRefIDKey", c.cached.ModelRefIDKey))
		}
	})
	return c.cached, nil
}

// probeTimeout bounds each capability probe. Probes are single-round-trip
// validation-error requests against a local agent process; anything slower
// than this is a transport problem, not a slow probe.
const probeTimeout = 5 * time.Second

// modelRefID is the Model.Ref wire shape observed on opencode >= 1.18.15
// (missing-key probe: `Missing key ["model"]["id"]`; a live 204 setModel
// with this shape was verified on the production runtime, #1119).
type modelRefID struct {
	ID         string `json:"id"`
	ProviderID string `json:"providerID"`
}

// modelRefWire converts the caller-facing V2ModelRef into the wire shape
// the probed binary expects. nil passes through as nil (no override).
// Indeterminate probes default to the pinned runtime floor (1.18.15,
// id-key shape) — the platform's runbook floor — and the incomplete probe
// was already warned about in Capabilities().
// modelRefWireFor serializes the override for the caller's real session:
// the shape probe must reach payload validation on existence-first
// binaries (synthetic session IDs 404 before the schema is observable).
func (c *Client) modelRefWireFor(ctx context.Context, sessionID string, m *V2ModelRef) (any, error) {
	if m == nil {
		return nil, nil
	}
	caps, err := c.capabilitiesFor(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("probe capabilities for model ref: %w", err)
	}
	if caps.ModelRefIDKey {
		return modelRefID{ID: m.ModelID, ProviderID: m.ProviderID}, nil
	}
	return V2ModelRef{ModelID: m.ModelID, ProviderID: m.ProviderID}, nil
}

// postRaw issues a JSON POST with the standard opencode basic auth and
// returns the status code and (bounded) body. It is for capability probes:
// payloads are constructed to be rejected by validation, so a non-2xx is
// the expected outcome, never an error.
func (c *Client) postRaw(ctx context.Context, path string, body any) (int, []byte) {
	payload, err := json.Marshal(body)
	if err != nil {
		return 0, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(payload))
	if err != nil {
		return 0, nil
	}
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth(agentd.AuthUsername, c.password)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0, nil
	}
	defer func() { _ = resp.Body.Close() }() //nolint:errcheck // probe path
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
	return resp.StatusCode, b
}

// getRaw issues a GET with the standard opencode basic auth and returns
// the status code and (bounded) body. Like postRaw it is for capability
// probes: the body is inspected, never treated as an error.
func (c *Client) getRaw(ctx context.Context, path string) (int, []byte) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return 0, nil
	}
	req.SetBasicAuth(agentd.AuthUsername, c.password)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0, nil
	}
	defer func() { _ = resp.Body.Close() }() //nolint:errcheck // probe path
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
	return resp.StatusCode, b
}

// adapterCapabilities resolves the wire-shape classification for a
// workspace endpoint with an ADAPTER-scoped, positive-only cache.
//
// Two defects of the earlier per-Client cache motivated this scope
// (#1119 review, 2026-08-29): (1) resolveWorkspaceClient constructs a
// fresh Client per call, so a per-Client cache re-probed (2 extra POSTs)
// on every message; (2) a transient probe failure cached an
// indeterminate — and therefore floor-defaulted — classification for
// the client's lifetime. Indeterminate results are never cached here.
func (a *Adapter) adapterCapabilities(ctx context.Context, c *Client, sessionID string) (Capabilities, error) {
	if v, ok := a.capsCache.Load(c.baseURL); ok {
		return v.(Capabilities), nil
	}
	pctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	caps := c.probeCapabilities(pctx, sessionID)
	if caps.V2PromptRoute && (caps.ModelRefIDKey || caps.ModelRefLegacy) {
		a.capsCache.Store(c.baseURL, caps)
	}
	return caps, nil
}
