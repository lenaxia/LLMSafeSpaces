// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// SecretType defines the type of secret.
type SecretType string

const (
	// APIKeySunsetDate is the fixed date on which new api-key secrets
	// become uncreatable (US-44.9). Six months after the Epic 44 ship
	// date. Existing api-key secrets remain functional after this date;
	// only creation is blocked by the CreateSecret gate.
	APIKeySunsetDate = "2026-12-19"

	// SecretTypeAPIKey is for generic API-key secrets (legacy).
	// New code should use SecretTypeLLMProvider for structured provider
	// credentials. Kept for backward compatibility with existing secrets.
	SecretTypeAPIKey SecretType = "api-key"
	// SecretTypeLLMProvider is for structured LLM provider credentials
	// (Anthropic, OpenAI, etc.). Each secret holds one provider with
	// its API key, optional base URL, model visibility allowlist, and
	// default model selection. Multiple llm-provider secrets bound to
	// the same workspace are merged by the agent's FormatProviderConfig.
	SecretTypeLLMProvider   SecretType = "llm-provider"
	SecretTypeSSHKey        SecretType = "ssh-key"
	SecretTypeGitCredential SecretType = "git-credential"
	SecretTypeSecretFile    SecretType = "secret-file"
	SecretTypeEnvSecret     SecretType = "env-secret"
	// SecretTypeMcpServer (Epic 53) carries an external MCP server config
	// through the injection pipeline. Metadata holds transport/url/command/args;
	// Plaintext is the JSON-encoded env+headers map (decrypted at injection).
	SecretTypeMcpServer SecretType = "mcp-server"
)

// isAPIKeySunset reports whether the fixed api-key sunset date has
// passed. It is a function variable so tests can force the post-sunset
// branch without waiting for the real date; production callers always
// use the default value, which compares now against 2026-12-19 (the
// value of APIKeySunsetDate, expressed as a time.Time literal).
var isAPIKeySunset = func() bool {
	return time.Now().After(time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC))
}

// ValidSecretTypes is the set of allowed secret types.
var ValidSecretTypes = map[SecretType]bool{
	SecretTypeAPIKey:        true,
	SecretTypeLLMProvider:   true,
	SecretTypeSSHKey:        true,
	SecretTypeGitCredential: true,
	SecretTypeSecretFile:    true,
	SecretTypeEnvSecret:     true,
	SecretTypeMcpServer:     true,
}

// ValidSecretTypesList returns the canonical list of valid secret types,
// in stable order. Used to format the error message returned when a
// caller submits an invalid type, so the response is self-documenting.
func ValidSecretTypesList() []SecretType {
	return []SecretType{
		SecretTypeAPIKey,
		SecretTypeLLMProvider,
		SecretTypeSSHKey,
		SecretTypeGitCredential,
		SecretTypeSecretFile,
		SecretTypeEnvSecret,
		SecretTypeMcpServer,
	}
}

// MetadataRequirementsBySecretType is a self-documenting map of which
// metadata keys each secret type requires. Surfaced in error responses
// (Bug 7 in worklog 0085) so callers don't have to reverse-engineer the
// schema from 400s.
var MetadataRequirementsBySecretType = map[SecretType][]string{
	SecretTypeAPIKey:        {}, // optional: provider, model
	SecretTypeLLMProvider:   {}, // all config in value JSON, metadata optional
	SecretTypeSSHKey:        {"key_type"},
	SecretTypeGitCredential: {}, // optional: host
	SecretTypeSecretFile:    {"mount_path"},
	SecretTypeEnvSecret:     {"var_name"},
}

// formatSecretTypes joins SecretType values with commas for use in
// error messages (e.g. "api-key, ssh-key, git-credential, secret-file,
// env-secret"). Stable order.
func formatSecretTypes(types []SecretType) string {
	parts := make([]string, 0, len(types))
	for _, t := range types {
		parts = append(parts, string(t))
	}
	return strings.Join(parts, ", ")
}

// UserSecret represents an encrypted secret record.
type UserSecret struct {
	ID            string          `json:"id"`
	UserID        string          `json:"userId"`
	Name          string          `json:"name"`
	Type          SecretType      `json:"type"`
	Ciphertext    []byte          `json:"-"` // never exposed via API
	KeyVersion    int             `json:"keyVersion"`
	Version       int64           `json:"version"` // value-version counter (US-70.2): create = 1, every value-affecting mutation bumps
	Metadata      json.RawMessage `json:"metadata"`
	GlobalDefault bool            `json:"globalDefault"`
	CreatedAt     time.Time       `json:"createdAt"`
	UpdatedAt     time.Time       `json:"updatedAt"`
}

// SecretBinding represents a secret-to-workspace binding.
type SecretBinding struct {
	SecretID    string    `json:"secretId"`
	WorkspaceID string    `json:"workspaceId"`
	CreatedAt   time.Time `json:"createdAt"`
}

// Binding provenance (migration 000033). The source records WHY a
// binding row exists: a user's explicit claim (manual — workspace
// bindings UI, SetWorkspaceEnv, SetBindings) or the global_default
// policy (global_default — workspace-create seeding and the reconcile
// loop's policy-convergence step). Policy convergence never adds,
// rewrites, or removes a manual row.
const (
	BindSourceManual        = "manual"
	BindSourceGlobalDefault = "global_default"
)

// AuditEntry represents a secret audit log entry.
type AuditEntry struct {
	ID          int64           `json:"id"`
	UserID      string          `json:"userId"`
	Action      string          `json:"action"`
	SecretID    *string         `json:"secretId,omitempty"`
	WorkspaceID *string         `json:"workspaceId,omitempty"`
	Metadata    json.RawMessage `json:"metadata,omitempty"`
	Timestamp   time.Time       `json:"timestamp"`
}

// CreateSecretRequest is the API request for creating a secret.
type CreateSecretRequest struct {
	Name          string          `json:"name" binding:"required,min=1,max=255"`
	Type          SecretType      `json:"type" binding:"required"`
	Value         string          `json:"value" binding:"required"` // plaintext, encrypted before storage
	Metadata      json.RawMessage `json:"metadata"`
	GlobalDefault bool            `json:"globalDefault,omitempty"`
}

// UpdateSecretRequest is the API request for updating a secret value.
type UpdateSecretRequest struct {
	Value    string          `json:"value" binding:"required"`
	Metadata json.RawMessage `json:"metadata,omitempty"`
	// GlobalDefault, when non-nil, updates whether this secret is automatically
	// bound to newly-created workspaces. Nil means "leave unchanged".
	GlobalDefault *bool `json:"globalDefault,omitempty"`
}

// SecretResponse is the API response for a secret (never includes value).
type SecretResponse struct {
	ID            string          `json:"id"`
	Name          string          `json:"name"`
	Type          SecretType      `json:"type"`
	Metadata      json.RawMessage `json:"metadata"`
	GlobalDefault bool            `json:"globalDefault"`
	CreatedAt     time.Time       `json:"createdAt"`
	UpdatedAt     time.Time       `json:"updatedAt"`
}

// SetBindingsRequest is the API request for setting workspace bindings.
type SetBindingsRequest struct {
	SecretIDs []string `json:"secretIds" binding:"required"`
}

// BindingsResponse is the API response for workspace bindings.
type BindingsResponse struct {
	Bindings []BoundSecret `json:"bindings"`
}

// BoundSecret is a secret reference in a binding response.
type BoundSecret struct {
	SecretID string     `json:"secretId"`
	Name     string     `json:"name"`
	Type     SecretType `json:"type"`
}

// AuditQuery defines filters for querying the audit log.
type AuditQuery struct {
	Action      string
	SecretID    string
	WorkspaceID string
	Since       *time.Time
	Until       *time.Time
	Limit       int
	Offset      int
}

// LLMModelConfig declares an allowlisted model and its display/limit metadata.
// At minimum, ID is required. Label is shown in pickers when set.
//
// ContextLimit and OutputLimit drive the opencode `limit` block in
// agent-config.json. opencode's published JSON Schema
// (https://opencode.ai/config.json) declares the model `limit` object with
// `"required": ["context", "output"]` and `"additionalProperties": false`.
// Therefore FormatOpenCodeConfig emits a `limit` block ONLY when BOTH are
// non-zero — emitting a partial block (only context, or only output) makes
// opencode reject the entire config with
// SchemaError: Missing key, which causes every endpoint that calls
// Config.state() (including POST /session) to return 500.
//
// ContextLimit is the total context window size in tokens. When set together
// with OutputLimit it is written into agent-config.json as limit.context,
// which makes opencode's /config/providers return ctx=N, which feeds
// ModelContextLimit() in agentd → context.total_tokens in /v1/statusz →
// CRD status.contextTotal → the frontend's "used / total" context bar.
//
// OutputLimit is the maximum response tokens for the model. opencode uses
// this for compaction sizing. Like ContextLimit it cannot be auto-discovered
// from a provider's /v1/models endpoint and must be configured explicitly
// by the workspace/credential owner.
//
// Attachment is the credential owner's declaration that the model accepts
// image (attachment) input. Tri-state: nil = undeclared (opencode's own
// catalog decides), true/false = declared truth that overrides the catalog.
// This is the ONLY way a custom-endpoint model can be marked vision-capable:
// opencode synthesizes an all-text-only capabilities block for models absent
// from its bundled models.dev catalog (probe-verified 2026-10-05 against
// pinned opencode 1.18.x: config `attachment` lands in the catalog's
// capabilities.attachment; config cannot reach capabilities.input.image).
// The vision gates (call_with_model's pre-check, the transcript repair)
// refuse images for models the catalog marks text-only — a synthesized
// false is indistinguishable from a declared one, so a custom vision model
// MUST declare attachment:true or image calls on it are refused.
type LLMModelConfig struct {
	ID           string `json:"id"`
	Label        string `json:"label,omitempty"`
	ContextLimit int    `json:"contextLimit,omitempty"`
	OutputLimit  int    `json:"outputLimit,omitempty"`
	Attachment   *bool  `json:"attachment,omitempty"`
}

// LLMProviderData holds structured credentials for one LLM provider.
// The Plaintext value of an "llm-provider" secret is the JSON encoding of this struct.
//
// Epic 55 identity model:
//   - Kind is the SDK-class enum (openai, anthropic, openai_compatible, ...).
//     Required. Determines which adapter opencode loads.
//   - Slug is the per-owner unique identity AND the literal key used in
//     agent-config.json's provider map. opencode persists this as
//     `providerID` on sessions.
//
// APIKey is required UNLESS IsIRSABacked is true (see below).
// BaseURL is optional; when empty the provider's default endpoint is used.
// Models is an optional allowlist. When empty or nil all models from the
// provider are visible (no filtering). When non-empty only the listed
// models are shown.
// Default is the model ID to use when no per-session model is specified.
// SmallModel is the model ID used for lightweight/cheap operations
// (e.g. summarization).
type LLMProviderData struct {
	Kind       string           `json:"kind"`
	Slug       string           `json:"slug"`
	APIKey     string           `json:"apiKey"`
	BaseURL    string           `json:"baseURL,omitempty"`
	Models     []LLMModelConfig `json:"models,omitempty"`
	Default    string           `json:"default,omitempty"`
	SmallModel string           `json:"smallModel,omitempty"`
	// Delivery-only fields (#1575), never stored in the encrypted blob:
	// for custom-endpoint providers the live catalog is fetched POD-SIDE
	// by the model enricher after delivery, so the batch builder attaches
	// the credential's model allowlist and per-model limits here and the
	// enricher filters the FETCHED list against them. Older pods ignore
	// the keys (additive JSON).
	ModelAllowlist     []string       `json:"modelAllowlist,omitempty"`
	ModelContextLimits map[string]int `json:"modelContextLimits,omitempty"`
	ModelOutputLimits  map[string]int `json:"modelOutputLimits,omitempty"`
	// Region is the AWS region the credential's upstream is scoped to.
	// Required when IsIRSABacked is true (Bedrock models and their
	// IAM-policy ARNs are region-scoped: see
	// bedrock-irsa-design-sketch.md §1/§2). Unused by every other kind
	// today; harness-agnostic by placement on the seam type so a future
	// region-scoped IRSA provider does not need its own field.
	Region string `json:"region,omitempty"`
	// IsIRSABacked marks a credential whose authentication is the pod's
	// own AWS identity (IRSA — IAM Roles for Service Accounts), not a
	// stored secret. There is deliberately no field for SigV4/IRSA
	// credential material on this struct: the pod's ServiceAccount
	// annotation and the cluster's OIDC trust relationship ARE the
	// credential (bedrock-irsa-design-sketch.md §2 "Adapter detection:
	// new field, not kind-sniffing"). This is an explicit, testable fact
	// rather than an inference from Kind=="bedrock": Kind names the SDK
	// class a credential of this kind would use (and ValidKinds already
	// allows a BYO Bedrock credential with real IAM keys, however
	// unlikely given SigV4 complexity); IsIRSABacked is the orthogonal,
	// separate fact "does this credential need no stored secret because
	// the platform's own pod identity authenticates it." Currently true
	// only for IRSA-provisioned Bedrock credentials (see
	// ensureBedrockCredential in api/internal/app/secrets_adapters.go),
	// but the field is not kind-scoped so it generalizes to any future
	// account-identity-backed provider without a new field.
	IsIRSABacked bool `json:"isIRSABacked,omitempty"`
}

// Validate checks that required fields are set in LLMProviderData.
func (d LLMProviderData) Validate() error {
	if d.Kind == "" {
		return fmt.Errorf("%w: kind is required", ErrInvalidLLMProvider)
	}
	if d.Slug == "" {
		return fmt.Errorf("%w: slug is required", ErrInvalidLLMProvider)
	}
	if d.IsIRSABacked {
		// The pod's own AWS identity IS the credential (see
		// IsIRSABacked's doc comment) — there is nothing to store in
		// APIKey, and storing one would be actively wrong (a stale
		// credential a reader might mistake for a real auth path).
		if d.APIKey != "" {
			return fmt.Errorf("%w: apiKey must be empty for an IRSA-backed credential (the pod's own AWS identity is the credential)", ErrInvalidLLMProvider)
		}
		if d.Region == "" {
			return fmt.Errorf("%w: region is required for an IRSA-backed credential", ErrInvalidLLMProvider)
		}
		return nil
	}
	if d.APIKey == "" {
		return fmt.Errorf("%w: apiKey is required", ErrInvalidLLMProvider)
	}
	return nil
}
