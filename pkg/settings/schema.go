// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package settings

import "github.com/lenaxia/llmsafespaces/pkg/agent"

// SchemaVersion is incremented on any schema change (add/remove/modify keys).
// Used by the seed job to detect orphaned keys and by the frontend to cache-bust.
//
// Bumped to 3 (2026-06-18): added Pattern + magnitude constraints to
// workspace.defaultResources.{cpu,memory}; tightened the existing
// pattern on workspace.defaultStorageSize to reject zero-magnitude
// values. The schema response shape exposed to the admin UI changed,
// so clients caching the schema need to refresh.
//
// Bumped to 4 (2026-06-19): tightened
// workspace.defaultResources.cpu Pattern to reject zero-magnitude
// values ("0m", "0.0", "0.00"). Closes the parallel zero-magnitude
// gap that the memory and storage tightening in v3 missed.
// Bumped to 5 (2026-06-19): added ReadOnly field to SettingDef (US-49.2
// helm-precedence model — helm-managed keys are read-only in the admin UX)
// and added four email.* instance settings (provider/sesRegion/fromAddress/
// baseUrl). The schema response shape changed (new field + new keys); clients
// caching the schema need to refresh.
// Bumped to 6 (2026-07-06): flipped user setting sendOnEnter Default from
// true to false and updated its Description (desktop Enter is now newline by
// default; Ctrl/Cmd+Enter sends; mobile is button-only). Same class of
// change as v3/v4 (modifying a property of an existing key) — admin UI and
// frontend schema caches must refresh to show the new description.
// Bumped to 7 (2026-07-30): added workspace.allowedExternalDirectories
// (TypeStrings) — directories pre-approved as opencode
// external_directory "allow" rules so agents stop prompting for /tmp/* on
// every session. New key; admin UI schema cache must refresh.
// Bumped to 10 (2026-08-05): added 8 Epic 64 instance settings —
// workflows.maxPerUser/maxPerOrg/maxRunDurationSec/workspaceActivationTimeoutSec/
// maxNodeOutputBytes + triggers.maxPerUser/cronMinIntervalSec/webhookRateLimitPerSec.
// New keys; admin UI schema cache must refresh.
// Bumped to 11 (2026-08-15): workspace.defaultImage Default changed from the
// floating "ghcr.io/lenaxia/llmsafespaces/base:latest" to "" (fall through to
// the chart-pinned base RuntimeEnvironment), its Description rewritten, and a
// new RejectMutableTags field added to SettingDef (schema response shape
// change). Context: the floating default let a registry mirror serve a
// 4-day-stale image digest to new workspaces (incident 2026-08-14); writes of
// mutable-tag image refs are now rejected. Existing deployments are cleaned
// by migration 000023.
// Bumped to 12 (2026-08-19): added 3 Epic 66 instance settings —
// devPreview.enabled/maxResponseBytes/maxConnsPerWorkspace — closing issue
// #946, where they were registered in KnownKeys only and unreachable through
// every consumer (no admin UI section, boot-time index-miss hard-disable,
// Set rejection). Same change class as v10. New keys; admin UI schema cache
// must refresh. Canary twins updated in lockstep
// (TestCanary_SchemaVersion_TwinParity).
// Bumped to 13 (2026-08-19): devPreview.enabled Label/Description rewritten
// (property modification of an existing key, same class as v6) — "Dev
// Preview"/"Kill-switch…" read as ON = feature killed; the toggle is an
// enable-flag. Now "Enable Dev Preview" with explicit ON/OFF semantics.
// Admin UI schema caches must refresh to show the new copy.
// Bumped to 14 (2026-08-27): added user setting composerDrawerOpen (TypeEnum,
// Epic 68 D12) — the composer options-drawer preference. New key; frontend and
// admin schema caches must refresh. Canary twins updated in lockstep
// (TestCanary_SchemaVersion_TwinParity).
// Bumped to 15 (2026-09-16): added the user `timezone` key (IANA name
// from the browser; pushed live to workspace pods for user-local time).
// Bumped to 16 (2026-11-16): added harness.enabled (TypeStrings) — the
// instance-level harness enablement set for the bind-once harness
// model (owner ruling 2026-11-16): which harnesses this deployment
// offers to workspace creation/binding. opencode is always enabled
// (consumer-side union); pi is opt-in. New key; admin UI schema cache
// must refresh. Canary twins updated in lockstep
// (TestCanary_SchemaVersion_TwinParity).
// Bumped to 17 (2026-12-20): added credentials.bedrockEnabled (TypeBool,
// default false) — the admin/org-level flag gating whether the platform
// seeds the Bedrock-via-IRSA admin credential (bedrock-irsa-design-sketch.md
// §2, §4). Off by default so Bedrock access is opt-in per the design.
// Bumped to 18 (2026-12-27): added triggers.maxPerOrg (TypeInt, default
// 100, Min 0 = unlimited) — the org trigger quota read by
// TriggersHandler.checkQuota had no schema entry, so InstanceService
// rejected it as unknown and every POST /orgs/:id/triggers returned 500
// (settings-audit F1; same class as #946). New key; admin UI schema cache
// must refresh. Canary twins updated in lockstep
// (TestCanary_SchemaVersion_TwinParity).
// Bumped to 19 (2026-12-27): removed the user settings
// notifyOnSessionComplete and notifyOnWorkspaceReady — default-on toggles
// with no reader anywhere (settings audit F20). Stored rows are inert:
// UserService.GetAll returns schema keys only. Canary twins updated in
// lockstep (TestCanary_SchemaVersion_TwinParity).
// Bumped to 20 (2026-12-27, tsk-torrid-sapling-kicks; rebased over the
// triggers.maxPerOrg bump to 18 and the S7 bump to 19): harness.enabled
// gained its element vocabulary (Enum = the harness registry,
// pkg/agent.HarnessTypeNames) and the new SettingDef.Locked field
// (values always present — opencode); PUT now rejects unknown harness
// ids with a 400 naming the valid ones instead of storing them for the
// read side to silently drop. Schema response shape changed (new
// field); admin UI schema caches must refresh. Canary twins updated in
// lockstep (TestCanary_SchemaVersion_TwinParity).
// Bumped to 21 (2026-12-27; rebased over the triggers.maxPerOrg bump to
// 18, the S7 bump to 19 and the harness.enabled bump to 20): explicit
// workspace limits (owner decision 2026-12-27).
// workspace.defaultResources.{cpu,memory} relabeled as the GUARANTEED
// values (they always were the Kubernetes request — the old "limit" copy
// was false) with memory default 1Gi → 2Gi; added
// workspace.defaultResources.{cpuLimit,memoryLimit} (defaults 4.0 /
// 16Gi), the MAXIMUM values that replace the controller's hidden 4x
// derived limit. New keys + property changes; admin UI schema cache must
// refresh. Canary twins updated in lockstep
// (TestCanary_SchemaVersion_TwinParity).
// Bumped to 22 (2026-12-27, settings audit S2, tsk-gusty-shanty-upholds;
// rebased over the explicit-limits bump to 21):
// the workspace.autoSuspend.{enabled,idleTimeoutMinutes} and
// workspace.ttlDaysAfterSuspended descriptions now state they are
// create-time defaults reached by existing workspaces only through the
// admin apply-defaults action (POST /admin/workspaces/apply-defaults),
// and the TTL key states it deletes the workspace volume (label renamed
// "Delete After Suspend (days)"). Schema response content changed; admin
// UI schema caches must refresh. Canary twins updated in lockstep
// (TestCanary_SchemaVersion_TwinParity).
// Bumped to 23 (2026-12-28; rebased over the explicit-limits bump to
// 21 and the S2 bump to 22; settings audit S6 — F12-F16): removed the
// inert instance keys credentials.autoProvision (seeding is unconditional),
// workspace.defaultSecurityLevel (only a metric label; isolation is the
// Helm runtimeClass) and workflows.maxNodeOutputBytes (node output is
// uncapped by design, ledger item 7b) — migration 000072 deletes their
// stored rows; made email.* statically ReadOnly (Helm-only projections,
// PUT → 409); added SettingDef.RequiresRestart (set on
// credentials.bedrockEnabled and devPreview.*); rewrote the
// rateLimiting.defaultLimit/windowMinutes and the now-wired
// workflows/triggers descriptions. Schema response shape changed (new
// field, removed keys); admin UI schema caches must refresh. Canary twins
// updated in lockstep (TestCanary_SchemaVersion_TwinParity).
// Bumped to 24 (2026-12-28, tsk-crimson-tanker-endures; rebased over S6's 23): harness.enabled's
// default is now [opencode, pi] (owner directive: pi supported by
// default) and its description states the buildability rule. Stored
// values are untouched except the never-edited seed of the old default
// (Seed's SupersededDefaults upgrade). Schema response content changed;
// admin UI schema caches must refresh. Canary twins updated in lockstep
// (TestCanary_SchemaVersion_TwinParity).
// Bumped to 25 (2026-12-30, design 0082 S2): added board.admissionPolicy
// (TypeEnum legacy|flat, default legacy) — the board admission
// controller's per-decision policy flag. New key; admin UI schema cache
// must refresh. Canary twins updated in lockstep
// (TestCanary_SchemaVersion_TwinParity).
// Bumped to 26 (2026-12-30, design 0082 S4a): board.admissionPolicy's
// enum gained `hierarchical` (flat plus the human owner reserve), and
// board.ownerReserve (TypeInt 0-8, default 1) sizes that reserve. New
// key; admin UI schema cache must refresh. Canary twins updated in
// lockstep (TestCanary_SchemaVersion_TwinParity).
const SchemaVersion = 26

// SettingType defines the data type of a setting.
type SettingType string

const (
	TypeBool    SettingType = "bool"
	TypeInt     SettingType = "int"
	TypeString  SettingType = "string"
	TypeEnum    SettingType = "enum"
	TypeStrings SettingType = "strings"
)

// SettingDef defines a single mutable setting. Every setting has a default —
// there is no concept of a "required" setting that can be missing.
type SettingDef struct {
	Key     string      `json:"key"`
	Tier    int         `json:"tier"` // 2=instance, 3=user
	Type    SettingType `json:"type"`
	Default any         `json:"default"`
	Min     *int        `json:"min,omitempty"`     // int range
	Max     *int        `json:"max,omitempty"`     // int range
	Pattern string      `json:"pattern,omitempty"` // string regex
	// Enum is the allowed-value vocabulary: the single value of a
	// TypeEnum setting, or EVERY element of a TypeStrings setting
	// (empty = free-form list).
	Enum []string `json:"enum,omitempty"`
	// Locked lists TypeStrings values that are always present: Normalize
	// unions them in and the admin UI renders them as non-removable
	// (harness.enabled's opencode — the platform default harness can
	// never be withdrawn).
	Locked      []string `json:"locked,omitempty"`
	Category    string   `json:"category"`    // UI grouping
	Label       string   `json:"label"`       // UI display name
	Description string   `json:"description"` // UI help text
	// ReadOnly is set to true when the key is managed by Helm (Tier 1
	// helm-precedence model, US-49.2). The admin UX must disable edits to
	// these keys and show a "Managed by Helm" badge. Set() rejects writes
	// to read-only keys with ErrReadOnly.
	// RejectMutableTags causes Validate to reject values shaped like
	// container image references (contain '/') unless they are pinned to
	// an explicit non-mutable tag or a digest. Un-tagged refs are rejected
	// too — registries resolve them to :latest implicitly. Values without
	// '/' are RuntimeEnvironment names and pass. Use for any setting whose
	// value becomes a workspace image.
	RejectMutableTags bool `json:"rejectMutableTags,omitempty"`
	// ReadOnly declared in the schema itself (not via SetHelmOverrides)
	// marks a display-only projection of deploy config: the value is
	// always pinned from Helm at boot, Set refuses every write with
	// ErrReadOnly, and the seed job writes no row for it (email.*).
	ReadOnly bool `json:"readOnly,omitempty"`
	// RequiresRestart marks a key read once at API boot: a change is
	// stored immediately but only takes effect after the API restarts.
	// The admin UI badges these keys (settings audit F14).
	RequiresRestart bool `json:"requiresRestart,omitempty"`
}

// intPtr returns a pointer to an int value.
func intPtr(v int) *int { return &v }

// InstanceSettings returns all Tier 2 (admin-mutable) setting definitions.
func InstanceSettings() []SettingDef {
	return []SettingDef{
		// Auth
		{Key: "auth.registrationEnabled", Tier: 2, Type: TypeBool, Default: true, Category: "Auth", Label: "Registration Enabled", Description: "Allow new user sign-ups"},
		{Key: "auth.lockoutEnabled", Tier: 2, Type: TypeBool, Default: false, Category: "Auth", Label: "Account Lockout", Description: "Account lockout on failed attempts"},
		{Key: "auth.lockoutAttempts", Tier: 2, Type: TypeInt, Default: 5, Min: intPtr(1), Max: intPtr(100), Category: "Auth", Label: "Lockout Attempts", Description: "Failed attempts before lockout"},
		{Key: "auth.lockoutDurationMinutes", Tier: 2, Type: TypeInt, Default: 15, Min: intPtr(1), Max: intPtr(1440), Category: "Auth", Label: "Lockout Duration (min)", Description: "Lockout duration in minutes"},

		// Rate Limiting
		{Key: "rateLimiting.enabled", Tier: 2, Type: TypeBool, Default: true, Category: "Rate Limiting", Label: "Rate Limiting", Description: "Global rate limiting"},
		{Key: "rateLimiting.defaultLimit", Tier: 2, Type: TypeInt, Default: 100, Min: intPtr(1), Max: intPtr(100000), Category: "Rate Limiting", Label: "Default Limit", Description: "token_bucket (default): requests per second per API replica (each replica keeps its own bucket, so N replicas allow about N× this). fixed_window/sliding_window: requests per window."},
		{Key: "rateLimiting.windowMinutes", Tier: 2, Type: TypeInt, Default: 1, Min: intPtr(1), Max: intPtr(1440), Category: "Rate Limiting", Label: "Window (min)", Description: "Window length in minutes for the fixed_window and sliding_window strategies. No effect under token_bucket (the default)."},
		{Key: "rateLimiting.burstSize", Tier: 2, Type: TypeInt, Default: 20, Min: intPtr(1), Max: intPtr(1000), Category: "Rate Limiting", Label: "Burst Size", Description: "Burst size"},
		{Key: "rateLimiting.strategy", Tier: 2, Type: TypeEnum, Default: "token_bucket", Enum: []string{"token_bucket", "fixed_window", "sliding_window"}, Category: "Rate Limiting", Label: "Strategy", Description: "Rate limiting algorithm"},

		// Workspace
		{Key: "workspace.defaultImage", Tier: 2, Type: TypeString, Default: "", RejectMutableTags: true, Category: "Workspace", Label: "Default Image", Description: "Image for new workspaces (pinned tag or digest). Empty = the chart-pinned 'base' RuntimeEnvironment. Floating tags like :latest are rejected — they resolve differently per pull and per registry mirror."},
		{Key: "workspace.defaultStorageSize", Tier: 2, Type: TypeString, Default: "15Gi", Pattern: StorageQuantityPattern, Category: "Workspace", Label: "Default Storage", Description: "Default PVC size"},
		{Key: "workspace.defaultStorageClass", Tier: 2, Type: TypeString, Default: "", Category: "Workspace", Label: "Storage Class", Description: "K8s StorageClass (empty = cluster default)"},
		{Key: "workspace.maxActiveWorkspacesPerUser", Tier: 2, Type: TypeInt, Default: 10, Min: intPtr(1), Max: intPtr(50), Category: "Workspace", Label: "Max Active Workspaces", Description: "Max running pods per user; oldest auto-suspended"},
		// S8 (settings audit F22): the per-user TOTAL quota, formerly the
		// env-only LLMSAFESPACES_MAX_WORKSPACES_PER_USER. Read per request
		// at POST /workspaces. Distinct from maxActiveWorkspacesPerUser
		// (running pods, oldest auto-suspended) — this one counts every
		// non-deleted workspace and rejects the create with 429.
		{Key: "workspace.maxWorkspacesPerUser", Tier: 2, Type: TypeInt, Default: 0, Min: intPtr(0), Max: intPtr(10000), Category: "Workspace", Label: "Max Workspaces Per User", Description: "Max total (non-deleted) workspaces a user can own; creates beyond it get 429 (0 = unlimited)"},
		{Key: "workspace.defaultMaxActiveSessions", Tier: 2, Type: TypeInt, Default: 5, Min: intPtr(1), Max: intPtr(20), Category: "Workspace", Label: "Max Sessions", Description: "Concurrent sessions per workspace"},
		// workspace.allowedExternalDirectories: glob patterns pre-approved as
		// opencode external_directory "allow" rules, injected into every
		// workspace's agent-config.json at boot. Agents prompt for any path
		// outside the /workspace project root; /tmp/* is a PVC subPath with no
		// credentials (US-35.7 moved them to tmpfs), so auto-approving it is
		// safe. DO NOT add /sandbox-cfg/* here — that emptyDir holds plaintext
		// credential files the agent must never silently read.
		{Key: "workspace.allowedExternalDirectories", Tier: 2, Type: TypeStrings, Default: []string{"/tmp/*"}, Category: "Workspace", Label: "Allowed External Dirs", Description: "Glob patterns auto-approved as agent external_directory allow-rules (e.g. /tmp/*). Avoid credential paths like /sandbox-cfg/*."},
		// Explicit workspace resources (owner decision 2026-12-27, design
		// NNNN_2026-12-27_explicit-workspace-limits): each resource is a
		// guaranteed value (the Kubernetes request — what the scheduler and
		// tenant quota pack by) plus a maximum (the Kubernetes limit). The
		// API writes all four into every new Workspace CR; there is no
		// derived limit. The packing ratio (maximum ÷ guaranteed) is the
		// deliberate overcommit. Set() enforces maximum >= guaranteed and
		// the cluster caps (webhooks.maxWorkspace*) across the pair.
		{Key: "workspace.defaultResources.cpu", Tier: 2, Type: TypeString, Default: "500m", Pattern: CPUQuantityPattern, Category: "Workspace", Label: "Guaranteed CPU", Description: "Guaranteed CPU — what the scheduler packs by (Kubernetes request). Millicores or decimal cores: 500m, 1.0. New workspaces only; existing ones adopt it on Refresh compute."},
		{Key: "workspace.defaultResources.cpuLimit", Tier: 2, Type: TypeString, Default: "4.0", Pattern: CPUQuantityPattern, Category: "Workspace", Label: "Maximum CPU", Description: "Maximum CPU — what a workspace can use before it is throttled (Kubernetes limit). Must be >= Guaranteed CPU. Write whole cores as 4.0 or 4000m."},
		{Key: "workspace.defaultResources.memory", Tier: 2, Type: TypeString, Default: "2Gi", Pattern: MemoryQuantityPattern, Category: "Workspace", Label: "Guaranteed memory", Description: "Guaranteed memory — what the scheduler packs by (Kubernetes request). Under node memory pressure, workspaces furthest above this value are evicted first. e.g. 2Gi, 512Mi (case-sensitive suffix)."},
		{Key: "workspace.defaultResources.memoryLimit", Tier: 2, Type: TypeString, Default: "16Gi", Pattern: MemoryQuantityPattern, Category: "Workspace", Label: "Maximum memory", Description: "Maximum memory — what a workspace can use before the OOM killer (Kubernetes limit). Must be >= Guaranteed memory. Also sizes the Go build cache (maximum ÷ 4, at most 8Gi)."},

		// Auto-Suspend
		{Key: "workspace.autoSuspend.enabled", Tier: 2, Type: TypeBool, Default: true, Category: "Auto-Suspend", Label: "Auto-Suspend", Description: "Suspend a workspace's pod after the idle timeout (its files are kept). Default for new workspaces; use Apply defaults for existing ones."},
		{Key: "workspace.autoSuspend.idleTimeoutMinutes", Tier: 2, Type: TypeInt, Default: 60, Min: intPtr(5), Max: intPtr(10080), Category: "Auto-Suspend", Label: "Idle Timeout (min)", Description: "Minutes without user activity before auto-suspend. Default for new workspaces; use Apply defaults for existing ones."},
		{Key: "workspace.ttlDaysAfterSuspended", Tier: 2, Type: TypeInt, Default: 0, Min: intPtr(0), Max: intPtr(365), Category: "Auto-Suspend", Label: "Delete After Suspend (days)", Description: "Days after a workspace is suspended before the platform deletes the workspace volume (all its files, permanently); held while board work still targets the workspace. 0 = never. Default for new workspaces; use Apply defaults for existing ones."},

		// Credentials
		// credentials.bedrockEnabled: admin/org-level, off by default
		// (bedrock-irsa-design-sketch.md §2 "Enable flag" — IRSA is a
		// platform-identity concern, so availability is naturally an
		// admin/org decision, not workspace- or user-level). Read by
		// ensureBedrockCredential (api/internal/app/secrets_adapters.go)
		// at API startup, which seeds/removes the admin-owned
		// Bedrock-via-IRSA credential to match this setting's value.
		{Key: "credentials.bedrockEnabled", Tier: 2, Type: TypeBool, Default: false, Category: "Credentials", Label: "Bedrock (IRSA) Enabled", Description: "Offer AWS Bedrock as an inference backend, authenticated via the workspace pod's own IRSA identity (no stored API key). Takes effect after an API restart.", RequiresRestart: true},

		// Network
		{Key: "workspace.defaultNetworkAccess.ingress", Tier: 2, Type: TypeBool, Default: false, Category: "Network", Label: "Default Ingress", Description: "Allow inbound by default"},
		{Key: "workspace.defaultNetworkAccess.egressDomains", Tier: 2, Type: TypeStrings, Default: []string{}, Category: "Network", Label: "Default Egress Domains", Description: "Default allowed egress domains"},

		// Branding
		{Key: "instance.name", Tier: 2, Type: TypeString, Default: "LLMSafeSpaces", Pattern: `^.{1,64}$`, Category: "Branding", Label: "Instance Name", Description: "Instance display name"},
		{Key: "instance.motd", Tier: 2, Type: TypeString, Default: "", Pattern: `^.{0,500}$`, Category: "Branding", Label: "Message of the Day", Description: "Login page message"},

		// Email (US-49.2, settings audit F13). Helm-only: the mailer and
		// every email link builder read cfg.Email (the Helm email.* values)
		// and nothing else, so these keys are statically ReadOnly display
		// projections. app.New pins them from cfg.Email via
		// SetHelmOverrides on every boot (empty = not configured); PUT is
		// refused with 409. Change email delivery in the Helm values.
		{Key: "email.provider", Tier: 2, Type: TypeString, Default: "", ReadOnly: true, Category: "Email", Label: "Provider", Description: "Email provider from the Helm values (empty = not configured: no email is sent; ses = AWS SES)"},
		{Key: "email.sesRegion", Tier: 2, Type: TypeString, Default: "", ReadOnly: true, Category: "Email", Label: "SES Region", Description: "AWS region for SES, from the Helm values"},
		{Key: "email.fromAddress", Tier: 2, Type: TypeString, Default: "", ReadOnly: true, Pattern: `^.{0,254}$`, Category: "Email", Label: "From Address", Description: "Verified SES sender address, from the Helm values"},
		{Key: "email.baseUrl", Tier: 2, Type: TypeString, Default: "", ReadOnly: true, Pattern: `^.{0,500}$`, Category: "Email", Label: "Base URL", Description: "Public origin for links in email bodies, from the Helm values"},

		// MCP (Epic 53)
		{Key: "mcp.allowOrgAdminServers", Tier: 2, Type: TypeBool, Default: true, Category: "MCP", Label: "Allow Org-Admin MCP Servers", Description: "When false, org admins cannot register MCP servers (platform-wide kill-switch)"},

		// Workflows (Epic 64)
		{Key: "workflows.maxPerUser", Tier: 2, Type: TypeInt, Default: 50, Min: intPtr(0), Max: intPtr(10000), Category: "Workflows", Label: "Max Workflows Per User", Description: "Maximum workflow definitions a single user can own (0 = unlimited)"},
		{Key: "workflows.maxPerOrg", Tier: 2, Type: TypeInt, Default: 200, Min: intPtr(0), Max: intPtr(100000), Category: "Workflows", Label: "Max Workflows Per Org", Description: "Maximum workflow definitions per org (0 = unlimited)"},
		{Key: "workflows.maxRunDurationSec", Tier: 2, Type: TypeInt, Default: 3600, Min: intPtr(60), Max: intPtr(86400), Category: "Workflows", Label: "Max Run Duration (sec)", Description: "Hard deadline per workflow run, from the start of its first node; a run still going at the deadline ends timed_out. Read when each run starts."},
		{Key: "workflows.workspaceActivationTimeoutSec", Tier: 2, Type: TypeInt, Default: 120, Min: intPtr(10), Max: intPtr(600), Category: "Workflows", Label: "Workspace Activation Timeout (sec)", Description: "Deadline for waking a suspended workspace before failing the workflow run or routine fire fast. Read per run/fire."},

		// Triggers (Epic 64)
		{Key: "triggers.maxPerUser", Tier: 2, Type: TypeInt, Default: 20, Min: intPtr(0), Max: intPtr(1000), Category: "Triggers", Label: "Max Triggers Per User", Description: "Maximum triggers a single user can own (0 = unlimited)"},
		{Key: "triggers.maxPerOrg", Tier: 2, Type: TypeInt, Default: 100, Min: intPtr(0), Max: intPtr(100000), Category: "Triggers", Label: "Max Triggers Per Org", Description: "Maximum triggers per org (0 = unlimited)"},
		{Key: "triggers.cronMinIntervalSec", Tier: 2, Type: TypeInt, Default: 60, Min: intPtr(10), Max: intPtr(86400), Category: "Triggers", Label: "Cron Min Interval (sec)", Description: "Minimum gap between two fires of a cron trigger; a schedule that fires more often is rejected (400) at create/update. Existing triggers are not re-checked."},
		{Key: "triggers.webhookRateLimitPerSec", Tier: 2, Type: TypeInt, Default: 10, Min: intPtr(1), Max: intPtr(1000), Category: "Triggers", Label: "Webhook Rate Limit (per sec)", Description: "Per-webhook token-bucket refill rate (burst = 2× rate) per API replica; deliveries over it get 429. Read per delivery."},

		// Dev Preview (Epic 66). Registered in KnownKeys by US-66.5 but
		// missing here, which made every consumer unreachable: no admin UI
		// section (schema-driven), a boot-time GetBool index-miss error that
		// app.go swallowed (hard-disable), and Set rejecting the key (no
		// remediation). Defaults mirror registry.go (issue #946).
		{Key: "devPreview.enabled", Tier: 2, Type: TypeBool, Default: true, Category: "Dev Preview", Label: "Enable Dev Preview", Description: "ON: workspaces that also enable Dev Preview in their own settings can serve live previews of in-workspace dev servers. OFF: every preview URL returns 503 platform-wide. Takes effect after an API restart.", RequiresRestart: true},
		{Key: "devPreview.maxResponseBytes", Tier: 2, Type: TypeInt, Default: 52428800, Min: intPtr(1024), Max: intPtr(1073741824), Category: "Dev Preview", Label: "Max Response (bytes)", Description: "Per-response body cap on the dev-preview proxy (default 50 MiB). Takes effect after an API restart.", RequiresRestart: true},
		{Key: "devPreview.maxConnsPerWorkspace", Tier: 2, Type: TypeInt, Default: 50, Min: intPtr(1), Max: intPtr(1000), Category: "Dev Preview", Label: "Max Conns Per Workspace", Description: "Concurrent dev-preview connections per workspace (separate from the agent-session budget). Takes effect after an API restart.", RequiresRestart: true},

		// Uploads (S8, settings audit F22 / 05 §4 X11): formerly the
		// UPLOAD_MAX_BYTES / UPLOAD_TIMEOUT_MS env pair, duplicated on the
		// API and agentd hops. The API reads these per request and
		// forwards them to agentd, so one value governs both hops. Max
		// values mirror agentd.UploadMaxBytesCeiling /
		// UploadTimeoutMsCeiling (agentd ignores a forwarded value above
		// them).
		{Key: "uploads.maxBytes", Tier: 2, Type: TypeInt, Default: 25 << 20, Min: intPtr(1024), Max: intPtr(1 << 30), Category: "Uploads", Label: "Max Upload Size (bytes)", Description: "Per-file chat upload cap (default 25 MiB). Applies to the next upload, no restart."},
		{Key: "uploads.timeoutMs", Tier: 2, Type: TypeInt, Default: 300000, Min: intPtr(1000), Max: intPtr(3600000), Category: "Uploads", Label: "Upload Timeout (ms)", Description: "Stream deadline for one upload body (default 5 min). Applies to the next upload, no restart."},

		// Harness (owner ruling 2026-11-16: bind-once harness — no
		// switching, ever). The instance-level enablement set: which
		// harnesses this deployment offers at workspace create/bind.
		// opencode is ALWAYS enabled regardless of this list (the
		// consumer unions it in — the platform's default harness
		// cannot be withdrawn); add "pi" when the second harness is
		// deployed. Changes affect only NEW binds: a bound workspace
		// keeps its harness for life (immutability protects it).
		{Key: "harness.enabled", Tier: 2, Type: TypeStrings, Default: []string{"opencode", "pi"}, Enum: agent.HarnessTypeNames(), Locked: []string{string(agent.AgentTypeOpenCode)}, Category: "Harness", Label: "Enabled Harnesses", Description: "Harnesses offered for NEW workspace binds (new workspaces and workspaces not yet bound). Values must be registry harness ids (see enum); unknown ids are rejected. opencode is always enabled; pi is enabled by default. An enabled harness is offered only if this deployment's controller can build it (pi needs the agentd sidecar topology and its overlay image). Workspaces already bound keep their harness — harness is bind-once, immutable forever."},
		// Design 0082 S2: the board admission controller's policy, read
		// per admission decision (never a per-pod env, so both API
		// replicas decide under the same value). legacy = today's four
		// flat caps checked at each mint site; flat = one controller
		// (owner lock, single census, the accounted coupling resume,
		// gated re-admissions).
		{Key: "board.admissionPolicy", Tier: 2, Type: TypeEnum, Default: "legacy", Enum: []string{"legacy", "flat", "hierarchical"}, Category: "Board", Label: "Admission Policy", Description: "How the board decides whether a story may start. legacy (default): the per-project, workspace, per-owner and instance caps are each checked separately at every claim site. flat: one admission controller — the owner's caps are checked atomically under one lock, a full workspace fleet evicts only after a claim is admitted, a worker whose question is answered resumes at once and is counted, and a worker resuming its own wait is re-admitted (queued when a cap binds, resumed when a seat frees). hierarchical: flat plus the owner reserve (board.ownerReserve) — a story you start or resume yourself from the UI/REST may take a reserved seat when your per-owner claim cap is full. Fail-verdict bounces behave the same under every value. Read on every decision; takes effect immediately on both API replicas."},
		// Design 0082 S4a: the owner reserve — seats above the per-owner
		// claim cap that only a human's own task_start or pending exit
		// (REST/UI surface) may take, under the hierarchical policy.
		{Key: "board.ownerReserve", Tier: 2, Type: TypeInt, Default: 1, Min: intPtr(0), Max: intPtr(8), Category: "Board", Label: "Owner Reserve Seats", Description: "Under the hierarchical admission policy: how many seats above the per-owner claim cap a person may use when they start a story (task_start) or resume a parked one from the UI/REST while the cap is full. Workers acting for you never use it. A reserve seat counts against the cap and converts to an ordinary seat as soon as the owner is back under the cap, which frees the reserve again. It only lifts the per-owner cap: the story's project must still have a free worker_slots seat, and the instance cap, the workspace worker fleet and spawn admission still apply. 0 disables the reserve. Read on every decision."},
	}
}

// UserSettings returns all Tier 3 (per-user) setting definitions.
func UserSettings() []SettingDef {
	return []SettingDef{
		// Appearance
		{Key: "theme", Tier: 3, Type: TypeEnum, Default: "system", Enum: []string{"light", "dark", "system"}, Category: "Appearance", Label: "Theme", Description: "Color theme"},
		{Key: "fontSize", Tier: 3, Type: TypeInt, Default: 14, Min: intPtr(10), Max: intPtr(24), Category: "Appearance", Label: "Font Size", Description: "Base font size"},
		{Key: "compactMode", Tier: 3, Type: TypeBool, Default: false, Category: "Appearance", Label: "Compact Mode", Description: "Reduce spacing"},

		// Chat
		{Key: "codeBlockWordWrap", Tier: 3, Type: TypeBool, Default: false, Category: "Chat", Label: "Code Word Wrap", Description: "Wrap long lines in code blocks"},
		{Key: "sendOnEnter", Tier: 3, Type: TypeBool, Default: false, Category: "Chat", Label: "Send on Enter", Description: "Enter sends message on desktop (off: Ctrl+Enter sends; mobile is always button-only)"},
		{Key: "preferredModel", Tier: 3, Type: TypeString, Default: "", Category: "Chat", Label: "Preferred Model", Description: "Default model ID"},
		// Locale — pushed live to the user's workspace pods so agents
		// report user-local time (get_datetime source: browser).
		{Key: "timezone", Tier: 3, Type: TypeString, Default: "", Pattern: `^[A-Za-z_]+(/[A-Za-z0-9_+-]+)+$|^UTC$|^$`, Category: "Locale", Label: "Timezone", Description: "IANA timezone name from the browser (e.g. America/Los_Angeles); used by workspace agents to report user-local times"},
		// Epic 68 D12: composer options-drawer state. "auto" is the
		// media-query-aware default (open on desktop, collapsed on mobile);
		// "open"/"collapsed" are the persisted explicit overrides. The enum
		// keeps unset distinguishable from an explicit choice — a bool cannot.
		{Key: "composerDrawerOpen", Tier: 3, Type: TypeEnum, Default: "auto", Enum: []string{"auto", "open", "collapsed"}, Category: "Chat", Label: "Composer Options Drawer", Description: "Show model and persona selectors in the composer drawer (auto: open on desktop, collapsed on mobile)"},

		// Workspace
		{Key: "preferredRuntime", Tier: 3, Type: TypeString, Default: "", Category: "Workspace", Label: "Default Image", Description: "Image-factory config hash to use for new workspaces (empty = use org/platform default)"},

		// Notifications
		// #2152 (ask-notification outbox): the out-of-band ask channels.
		// The webhook is the owner-configured endpoint every ask is POSTed
		// to (retry/backoff, 2xx acks); the digest toggle opts the
		// waiting-asks summary email in or out (active only when the
		// instance has a real email provider).
		{Key: "notifyAskWebhookURL", Tier: 3, Type: TypeString, Default: "", Pattern: `^https?://[^\s]+$|^$`, Category: "Notifications", Label: "Ask Webhook URL", Description: "HTTPS endpoint that receives your workers' questions and permission asks (POST, JSON, retried with backoff until acknowledged)"},
		{Key: "notifyAskDigest", Tier: 3, Type: TypeBool, Default: true, Category: "Notifications", Label: "Ask Digest Email", Description: "Periodic summary email of unanswered worker asks (requires instance email delivery)"},
	}
}

// AllSettings returns all setting definitions across all tiers.
func AllSettings() []SettingDef {
	all := make([]SettingDef, 0, len(InstanceSettings())+len(UserSettings()))
	all = append(all, InstanceSettings()...)
	all = append(all, UserSettings()...)
	return all
}

// settingIndex builds a lookup map from key to SettingDef.
func settingIndex(defs []SettingDef) map[string]SettingDef {
	m := make(map[string]SettingDef, len(defs))
	for _, d := range defs {
		m[d.Key] = d
	}
	return m
}

// InstanceSettingIndex returns a key→SettingDef map for Tier 2 settings.
func InstanceSettingIndex() map[string]SettingDef {
	return settingIndex(InstanceSettings())
}

// UserSettingIndex returns a key→SettingDef map for Tier 3 settings.
func UserSettingIndex() map[string]SettingDef {
	return settingIndex(UserSettings())
}
