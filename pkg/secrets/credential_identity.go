// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets

import (
	"fmt"
	"regexp"
	"strings"
)

// Epic 55 identity validation. The constants below are the single source
// of truth for the kind enum and the slug regex. The DB CHECK constraints
// in api/migrations/000001_initial_schema.up.sql MUST stay in lockstep:
//
//   - kind CHECK: provider_credentials_kind_check
//   - slug CHECK: provider_credentials_slug_check
//
// A property test in pkg/secrets/credential_identity_test.go pins the
// Go-side and SQL-side definitions together.

// ValidKinds is the canonical SDK-class enum. Adding a new kind requires
// a coordinated migration that extends the DB CHECK constraint.
//
// Order matches the CHECK constraint declaration in the migration so the
// two are visually aligned during review.
var ValidKinds = []string{
	"openai",
	"anthropic",
	"google",
	"opencode",
	"bedrock",
	"azure_openai",
	"vertex",
	"cohere",
	"mistral",
	"perplexity",
	"groq",
	"xai",
	"openrouter",
	"together",
	"openai_compatible",
}

// validKindsSet is a lookup-optimized form of ValidKinds.
var validKindsSet = func() map[string]struct{} {
	m := make(map[string]struct{}, len(ValidKinds))
	for _, k := range ValidKinds {
		m[k] = struct{}{}
	}
	return m
}()

// SlugRegex is the canonical slug-validation regex. Must be byte-identical
// to the DB CHECK regex in 000001_initial_schema.up.sql:
//
//	CHECK (slug ~ '^[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?$')
//
// Semantics: 1-64 chars, lowercase alphanumeric + hyphens, must start AND
// end with alphanumeric (no leading/trailing hyphen).
const SlugRegex = `^[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?$`

var slugMatcher = regexp.MustCompile(SlugRegex)

// ValidateKind returns nil if kind is one of the recognized SDK-class
// enum values, otherwise an error describing the rejection. Empty kind
// is rejected with a distinct message so the handler can map both cases
// to HTTP 400 with a clear field-specific error.
func ValidateKind(kind string) error {
	if kind == "" {
		return fmt.Errorf("kind is required")
	}
	if _, ok := validKindsSet[kind]; !ok {
		return fmt.Errorf("kind %q is not a recognized SDK class; valid: %v", kind, ValidKinds)
	}
	return nil
}

// ValidateSlug returns nil if slug matches the canonical slug regex,
// otherwise an error describing the rejection.
//
// The error message names the constraint (length, charset, anchors)
// rather than echoing the regex verbatim, which is more useful to API
// consumers than "regex did not match".
func ValidateSlug(slug string) error {
	if slug == "" {
		return fmt.Errorf("slug is required")
	}
	if len(slug) > 64 {
		return fmt.Errorf("slug must be 1-64 characters (got %d)", len(slug))
	}
	if !slugMatcher.MatchString(slug) {
		return fmt.Errorf("slug must match %s (lowercase alphanumeric and hyphens, no leading/trailing hyphen)", SlugRegex)
	}
	return nil
}

// ValidateModelAllowlist rejects model_allowlist entries that can never
// reference a real catalog model: empty or whitespace-affected ids
// (#1575 ask 2 — mis-form protection moved from a silent delivery-time
// strip to a real create/update error). The literal "default" is NOT
// rejected: providers legitimately serve models named "default"
// (routers/aliases commonly do), and delivery decides it against the
// live catalog.
func ValidateModelAllowlist(ids []string) error {
	for _, id := range ids {
		if id == "" {
			return fmt.Errorf("model_allowlist ids must be non-empty (got \"\")")
		}
		if trimmed := strings.TrimSpace(id); trimmed != id {
			return fmt.Errorf("model_allowlist ids must carry no leading/trailing whitespace (got %q)", id)
		}
	}
	return nil
}

// BedrockInvokeModelIDs is the single source of truth for which Bedrock
// models an IRSA-backed Bedrock credential's ModelAllowlist carries.
//
// Design decision (bedrock-irsa-design-sketch.md §2 "two allowlists"):
// for Bedrock-via-IRSA, the IAM policy's ARN allowlist (the hard,
// AWS-enforced boundary — see llmsafespaces-aws-cdk's
// BEDROCK_INVOKE_MODEL_ARNS in lib/cluster-stack.ts) is treated as the
// SOURCE OF TRUTH, and ModelAllowlist (the soft, app-enforced boundary
// that decides what's offered to the user/opencode) is AUTO-DERIVED
// from it rather than independently validated against it. Auto-derive
// was chosen over validate-subset because there is exactly one producer
// of this credential (ensureBedrockCredential, the admin/org seed path)
// and no user-facing edit surface for an IRSA-backed credential's model
// list (§2: "no APIKey stored... the pod's own IRSA identity is the
// credential" — the same reasoning applies to the model list: nothing
// end-user-editable exists to drift from the policy), so there is no
// edit path a validate-subset check would need to guard. Auto-derive
// means the two lists cannot drift by construction, not just by
// discipline.
//
// These model IDs MUST stay in lockstep with
// BEDROCK_INVOKE_MODEL_ARNS(account, region) in
// llmsafespaces-aws-cdk/lib/cluster-stack.ts — changing one without the
// other reopens the exact "two allowlists" drift this design closes.
// There is no automated cross-repo pin for this (the two repos build
// independently); change both together and say so in the commit
// message, the same discipline the CDK file's own comment asks for.
var BedrockInvokeModelIDs = []string{
	// Per explicit user instruction 2026-12-22: no 4.6/4.8-generation
	// models anymore, only 5.5 or later. Per explicit user instruction
	// 2026-12-23: the "global." cross-region profiles too, not just
	// "us." -- a wider inference-profile capacity pool for the same
	// models, granted alongside (not instead of) "us.". claude-opus-5-6
	// removed 2026-12-23: confirmed BROKEN on Bedrock itself (a real
	// ValidationException about the model's data-retention-mode
	// requirement, reproduced directly via `aws bedrock-runtime
	// converse`, independent of this platform's IAM/config), not
	// something re-adding IAM access or any app-side fix could repair.
	// MUST stay in lockstep with llmsafespaces-aws-cdk's
	// BEDROCK_INVOKE_MODEL_IDS (cross-repo, no automated pin -- see
	// that function's comment for the real destination-region
	// verification this list depends on).
	//
	// 2026-12-27: Claude Fable 5.2 (global. only -- the CDK record
	// grants no us. profile for it) and OpenAI GPT-6.2 Sol / GPT-6.3
	// Astra (us. + global.; their model cards say bare in-Region
	// invocation is not supported on bedrock-runtime, so no bare
	// openai.* ID is ever listed). Mirrors the exact
	// BEDROCK_INVOKE_MODEL_IDS value llmsafespaces-aws-cdk PR #25
	// emits (BEDROCK_INVOKE_PROFILE_IDS(): every us.* profile, then
	// every global.*, in record order) -- pinned here by
	// TestBedrockInvokeModelIDs_FallbackPinned and, against the CDK
	// literal, by api/internal/app's
	// TestResolveBedrockInvokeModelIDs_CDKValue_MatchesFallback.
	"us.anthropic.claude-sonnet-5-5",
	"us.anthropic.claude-sonnet-5-6",
	"us.anthropic.claude-opus-5-5",
	"us.anthropic.claude-haiku-5-5",
	"us.openai.gpt-6.2-sol",
	"us.openai.gpt-6.3-astra",
	"global.anthropic.claude-sonnet-5-5",
	"global.anthropic.claude-sonnet-5-6",
	"global.anthropic.claude-opus-5-5",
	"global.anthropic.claude-haiku-5-5",
	"global.anthropic.claude-fable-5-2",
	"global.openai.gpt-6.2-sol",
	"global.openai.gpt-6.3-astra",
}
