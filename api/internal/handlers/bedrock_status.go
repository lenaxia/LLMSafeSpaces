// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later
//
// Bedrock-via-IRSA dedicated status surface (follow-up to #2444).
//
// #2444 landed Bedrock-via-IRSA end to end at the infrastructure/backend
// layer (CDK IRSA role, controller flags, ensureBedrockCredential's
// startup seeding) but deliberately left configuration at a single
// generic knob: the admin settings boolean "credentials.bedrockEnabled",
// readable/writable only through the generic
// GET/PUT /api/v1/admin/settings(/:key) passthrough. That commit's own
// message says so explicitly: it does not touch "any existing BYO-provider
// credential path... frontend."
//
// This file adds the dedicated, documented contract the design doc
// (bedrock-irsa-design-sketch.md §2, enable flag paragraph) and the
// task brief both call for: a Bedrock-specific READ surface reporting
// not just the bare on/off bit but whether the admin credential is
// actually seeded right now, which models are allowlisted, which
// region, and which IAM role ARN the controller is wired with. The
// generic settings endpoint cannot answer any of the last four without
// a client re-deriving them from unrelated sources (DB row, controller
// flags, ConfigMap) — this handler does that derivation once, in Go,
// and ships it as one typed response.
//
// Deliberate scope boundary (do not expand without re-reading
// secrets_adapters.go's ensureBedrockCredential doc comment first):
//   - The ENABLE/DISABLE write path is intentionally NOT duplicated
//     here. It stays on the existing, fully functional
//     PUT /api/v1/admin/settings/credentials.bedrockEnabled — toggling
//     that key already drives ensureBedrockCredential's seed/remove
//     cycle on the next API restart (today) and will drive it live once
//     a settings-change hook exists (tracked separately; not this
//     task's scope per the brief's non-goals). Adding a second
//     "/bedrock/enable" POST that also writes this same key would be
//     two write paths for one piece of state — exactly the kind of
//     drift the design doc's "two allowlists" section warns against
//     for a different field, and the same principle applies here.
//   - This does NOT create/list/delete a user- or org-managed row the
//     way AdminProviderCredentialsHandler does for BYO-key kinds. There
//     is exactly one Bedrock credential, it is platform/admin-owned,
//     it carries no secret, and its lifecycle is entirely driven by the
//     one enable flag — CRUD verbs would imply a shape (multiple rows,
//     a client-supplied secret) this credential deliberately does not
//     have.
package handlers

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/lenaxia/llmsafespaces/pkg/secrets"
)

// bedrockCredentialSlug mirrors pkg/secrets.PgSecretStore's unexported
// constant of the same literal value. Duplicated rather than exported
// from pkg/secrets because the real identity invariant (slug MUST be
// "amazon-bedrock") is already pinned there and in
// api/internal/app/secrets_adapters.go's bedrockProviderSlug; this is a
// read-only consumer, not a third place that could independently drift
// the write-side value. TestPin_BedrockStatusHandler_SlugMatchesSeeder
// (bedrock_status_test.go) pins this constant against the seeder's own
// value so the two can never silently diverge.
const bedrockCredentialSlug = "amazon-bedrock"

// bedrockEnabledSettingKey mirrors the unexported constant of the same
// name in api/internal/app/secrets_adapters.go (pkg/settings/schema.go's
// "credentials.bedrockEnabled" key). Duplicated for the same reason as
// bedrockCredentialSlug above; pinned by the same test.
const bedrockEnabledSettingKey = "credentials.bedrockEnabled"

// BedrockCredentialReader is the narrow read interface this handler
// needs from the credential store — just enough to look up the one
// admin-owned Bedrock row, without pulling in the full CredentialStore
// CRUD surface this handler deliberately does not use (see file header).
type BedrockCredentialReader interface {
	GetCredentialBySlug(ctx context.Context, ownerType, ownerID, slug string) (*secrets.CredentialRow, error)
}

// BedrockSettingsReader is the narrow read interface this handler needs
// from *settings.InstanceService.
type BedrockSettingsReader interface {
	GetBool(ctx context.Context, key string) (bool, error)
}

// BedrockStatusResponse is the dedicated Bedrock-via-IRSA status
// contract — the read half of "configurable via UX/API/MCP/SDK".
//
// Region and RoleARN are best-effort: they describe what the NEXT
// ensureBedrockCredential seed would write / what the controller was
// started with, not a live AWS call (there is no live AWS call to make
// here — IRSA has no credential object to probe; the controller's own
// --bedrock-region/--bedrock-invoke-role-arn flags are this app's only
// record of the role ARN, and this handler does not have controller
// process access, so RoleARN is populated from the same instance
// setting the Helm chart's bedrock.invokeRoleArn value flows from, if
// the deployment chooses to mirror it there — see SetRoleARNSettingKey).
type BedrockStatusResponse struct {
	// Enabled is the live value of credentials.bedrockEnabled.
	Enabled bool `json:"enabled"`

	// CredentialSeeded reports whether the admin-owned Bedrock
	// credential row actually exists right now. This can legitimately
	// disagree with Enabled for one restart cycle: flipping the flag
	// to true does not seed the row until the next
	// ensureBedrockCredential run (today: next API process start).
	// A caller building a "did my toggle take effect yet" UI should
	// poll this field, not assume Enabled implies CredentialSeeded.
	CredentialSeeded bool `json:"credentialSeeded"`

	// Region is the AWS region the seeded credential declares (or will
	// declare on next seed). Empty when no credential has ever been
	// seeded and no override is configured.
	Region string `json:"region,omitempty"`

	// RoleARN is the IRSA role ARN workspace pods assume for Bedrock
	// calls, when known to this API process (see type doc comment).
	// Empty string, not omitted, when unknown — distinguishes "known
	// to be unset" from "field absent" for API consumers.
	RoleARN string `json:"roleARN"`

	// ModelAllowlist is the Bedrock model IDs the seeded credential
	// allows, auto-derived from secrets.BedrockInvokeModelIDs at seed
	// time (never independently editable — see ensureBedrockCredential's
	// doc comment on the "two allowlists" design decision). Mirrors
	// CredentialResponse.ModelAllowlist's never-nil convention.
	ModelAllowlist []string `json:"modelAllowlist"`

	// Slug is the stable provider identity both harnesses key their
	// native Bedrock integration to. Always "amazon-bedrock" when
	// CredentialSeeded is true; empty otherwise. Exposed so API/MCP/SDK
	// consumers can display or assert on it without hard-coding the
	// literal themselves.
	Slug string `json:"slug,omitempty"`
}

// BedrockStatusHandler serves the dedicated Bedrock-via-IRSA status
// endpoint described in the file header.
type BedrockStatusHandler struct {
	store       BedrockCredentialReader
	settingsSvc BedrockSettingsReader
	// roleARN is a static, process-lifetime value: the same
	// --bedrock-invoke-role-arn-shaped configuration this API process
	// was started with, when the deployment chooses to surface it here
	// (see NewBedrockStatusHandler). Never mutated after construction.
	roleARN string
}

// NewBedrockStatusHandler creates a new handler. roleARN may be empty —
// RoleARN then reports "" (see BedrockStatusResponse.RoleARN doc).
func NewBedrockStatusHandler(store BedrockCredentialReader, settingsSvc BedrockSettingsReader, roleARN string) *BedrockStatusHandler {
	return &BedrockStatusHandler{store: store, settingsSvc: settingsSvc, roleARN: roleARN}
}

// GetStatus handles GET /api/v1/admin/bedrock/status.
func (h *BedrockStatusHandler) GetStatus(c *gin.Context) {
	resp := h.buildStatus(c.Request.Context())
	c.JSON(http.StatusOK, resp)
}

// buildStatus is split out from GetStatus so the MCP tool (pkg/mcp)
// and the Go SDK's in-process test doubles can build the identical
// response shape without round-tripping through gin — one function
// computes the status, every surface renders it.
func (h *BedrockStatusHandler) buildStatus(ctx context.Context) BedrockStatusResponse {
	resp := BedrockStatusResponse{
		ModelAllowlist: []string{},
		RoleARN:        h.roleARN,
	}

	if h.settingsSvc != nil {
		if enabled, err := h.settingsSvc.GetBool(ctx, bedrockEnabledSettingKey); err == nil {
			resp.Enabled = enabled
		}
		// A settings-read error (DB unavailable, unknown key) is
		// non-fatal here, same posture as SettingsHandler.GetAdminSettings'
		// graceful degradation: Enabled simply stays false (the schema
		// default) rather than failing the whole status read.
	}

	if h.store != nil {
		if row, err := h.store.GetCredentialBySlug(ctx, "admin", "_platform", bedrockCredentialSlug); err == nil && row != nil {
			resp.CredentialSeeded = true
			resp.Slug = row.Slug
			if row.ModelAllowlist != nil {
				resp.ModelAllowlist = row.ModelAllowlist
			}
		}
		// A lookup error or a nil row (not seeded) both mean
		// CredentialSeeded stays false — consistent with Get/List's
		// existing "nil row is not an error" convention in
		// admin_provider_credentials.go.
	}

	if resp.CredentialSeeded {
		resp.Region = bedrockDefaultRegionForStatus
	}

	return resp
}

// bedrockDefaultRegionForStatus mirrors
// api/internal/app/secrets_adapters.go's unexported bedrockDefaultRegion
// constant. Duplicated for the same "one write-side source of truth,
// read-only consumer here" reason as bedrockCredentialSlug above, and
// pinned by the same cross-package test.
const bedrockDefaultRegionForStatus = "us-west-2"
