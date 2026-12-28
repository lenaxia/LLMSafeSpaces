// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package settings

// Key is a typed reference to an instance setting. It replaces raw string
// keys ("workspace.defaultStorageSize") with compile-time-checked constants.
// A typo in a Key constant is a compile error; a typo in a string literal is
// a silent runtime default.
type Key struct {
	name    string
	section string
	def     any
}

// Name returns the dotted setting name (e.g. "workspace.defaultStorageSize").
func (k Key) Name() string { return k.name }

// Section returns the top-level section (e.g. "workspace", "auth").
func (k Key) Section() string { return k.section }

// Default returns the default value for this setting.
func (k Key) Default() any { return k.def }

// KnownKeys is the complete registry of typed instance-setting keys. It must
// mirror InstanceSettings() exactly — same key set, same defaults — which
// TestRegistry_DefaultsMatchSchema enforces. The schema (InstanceSettings /
// InstanceSettingIndex) is the authority: InstanceService validates reads and
// writes against the schema index, not against this map.
var KnownKeys = map[string]Key{}

func register(k Key) Key {
	KnownKeys[k.name] = k
	return k
}

// Workspace settings
var (
	KeyWorkspaceDefaultStorageSize     = register(Key{"workspace.defaultStorageSize", "workspace", "15Gi"})
	KeyWorkspaceDefaultStorageClass    = register(Key{"workspace.defaultStorageClass", "workspace", ""})
	KeyWorkspaceDefaultImage           = register(Key{"workspace.defaultImage", "workspace", ""})
	KeyWorkspaceDefaultSecurityLevel   = register(Key{"workspace.defaultSecurityLevel", "workspace", "standard"})
	KeyWorkspaceDefaultResourcesCPU    = register(Key{"workspace.defaultResources.cpu", "workspace", "500m"})
	KeyWorkspaceDefaultResourcesMemory = register(Key{"workspace.defaultResources.memory", "workspace", "2Gi"})
	// Explicit maxima (owner decision 2026-12-27): the Kubernetes limits.
	KeyWorkspaceDefaultResourcesCPULimit    = register(Key{"workspace.defaultResources.cpuLimit", "workspace", "4.0"})
	KeyWorkspaceDefaultResourcesMemoryLimit = register(Key{"workspace.defaultResources.memoryLimit", "workspace", "16Gi"})
	KeyWorkspaceAutoSuspendEnabled          = register(Key{"workspace.autoSuspend.enabled", "workspace", true})
	KeyWorkspaceAutoSuspendIdleTimeout      = register(Key{"workspace.autoSuspend.idleTimeoutMinutes", "workspace", 60})
	KeyWorkspaceTTLDaysAfterSuspended       = register(Key{"workspace.ttlDaysAfterSuspended", "workspace", 0})
	KeyWorkspaceDefaultNetworkIngress       = register(Key{"workspace.defaultNetworkAccess.ingress", "workspace", false})
	KeyWorkspaceDefaultNetworkEgress        = register(Key{"workspace.defaultNetworkAccess.egressDomains", "workspace", []string{}})
	KeyWorkspaceDefaultMaxActiveSessions    = register(Key{"workspace.defaultMaxActiveSessions", "workspace", 5})
	KeyWorkspaceMaxActivePerUser            = register(Key{"workspace.maxActiveWorkspacesPerUser", "workspace", 10})
	KeyWorkspaceAllowedExternalDirs         = register(Key{"workspace.allowedExternalDirectories", "workspace", []string{"/tmp/*"}})
	// S8 (settings audit F22): the per-user TOTAL workspace quota
	// (non-deleted workspaces, 429 at create), formerly the env-only
	// LLMSAFESPACES_MAX_WORKSPACES_PER_USER. 0 = unlimited.
	KeyWorkspaceMaxWorkspacesPerUser = register(Key{"workspace.maxWorkspacesPerUser", "workspace", 0})
)

// Upload settings (S8, settings audit F22 / 05 §4 X11): the file-upload
// cap and stream timeout, formerly the UPLOAD_MAX_BYTES /
// UPLOAD_TIMEOUT_MS env knobs duplicated across the API and agentd. The
// API reads them per request and forwards them to agentd on the hop
// (agentd.UploadMaxBytesHeader / UploadTimeoutMsHeader).
var (
	KeyUploadsMaxBytes  = register(Key{"uploads.maxBytes", "uploads", 25 << 20})
	KeyUploadsTimeoutMs = register(Key{"uploads.timeoutMs", "uploads", 300000})
)

// Auth settings
var (
	KeyAuthLockoutEnabled         = register(Key{"auth.lockoutEnabled", "auth", false})
	KeyAuthLockoutAttempts        = register(Key{"auth.lockoutAttempts", "auth", 5})
	KeyAuthLockoutDurationMinutes = register(Key{"auth.lockoutDurationMinutes", "auth", 15})
	KeyAuthRegistrationEnabled    = register(Key{"auth.registrationEnabled", "auth", true})
)

// Instance settings
var (
	KeyInstanceName = register(Key{"instance.name", "instance", "LLMSafeSpaces"})
	KeyInstanceMOTD = register(Key{"instance.motd", "instance", ""})
)

// Harness settings (owner ruling 2026-11-16: bind-once harness —
// workspaces do NOT switch harnesses). The enabled set is the
// instance-level offer list: which harnesses this deployment lets
// workspaces bind. opencode is ALWAYS enabled (union-enforced at the
// consumer — the platform's default harness cannot be withdrawn).
//
// pi is enabled BY DEFAULT (owner directive 2026-12-28: "pi harnesses
// supported by default"). Enabled is not the same as offered: the API
// intersects this set with the controller's deliverable set (the
// harnessDelivery facts the chart renders into the API ConfigMap), so
// a pi that this controller cannot build (no sidecar topology, no
// overlay image) is listed with its reason, never offered. A stored
// value is the operator's choice and is never rewritten — except the
// untouched seed of the PREVIOUS default (see SupersededDefaults).
var (
	KeyHarnessEnabled = register(Key{"harness.enabled", "harness", []string{"opencode", "pi"}})
)

// Workflow settings (Epic 64)
var (
	KeyWorkflowsMaxPerUser             = register(Key{"workflows.maxPerUser", "workflows", 50})
	KeyWorkflowsMaxPerOrg              = register(Key{"workflows.maxPerOrg", "workflows", 200})
	KeyWorkflowsMaxRunDurationSec      = register(Key{"workflows.maxRunDurationSec", "workflows", 3600})
	KeyWorkflowsWorkspaceActivationSec = register(Key{"workflows.workspaceActivationTimeoutSec", "workflows", 120})
	KeyWorkflowsMaxNodeOutputBytes     = register(Key{"workflows.maxNodeOutputBytes", "workflows", 1048576})
	KeyTriggersMaxPerUser              = register(Key{"triggers.maxPerUser", "triggers", 20})
	KeyTriggersMaxPerOrg               = register(Key{"triggers.maxPerOrg", "triggers", 100})
	KeyTriggersCronMinIntervalSec      = register(Key{"triggers.cronMinIntervalSec", "triggers", 60})
	KeyTriggersWebhookRateLimitPerSec  = register(Key{"triggers.webhookRateLimitPerSec", "triggers", 10})
)

// Credentials settings
var (
	KeyCredentialsAutoProvision  = register(Key{"credentials.autoProvision", "credentials", false})
	KeyCredentialsBedrockEnabled = register(Key{"credentials.bedrockEnabled", "credentials", false})
)

// Email settings (US-49.2)
var (
	KeyEmailProvider    = register(Key{"email.provider", "email", ""})
	KeyEmailSESRegion   = register(Key{"email.sesRegion", "email", ""})
	KeyEmailFromAddress = register(Key{"email.fromAddress", "email", ""})
	KeyEmailBaseURL     = register(Key{"email.baseUrl", "email", ""})
)

// MCP settings (Epic 53)
var (
	KeyMCPAllowOrgAdminServers = register(Key{"mcp.allowOrgAdminServers", "mcp", true})
)

// Dev Preview settings (Epic 66)
var (
	KeyDevPreviewEnabled              = register(Key{"devPreview.enabled", "devPreview", true})
	KeyDevPreviewMaxResponseBytes     = register(Key{"devPreview.maxResponseBytes", "devPreview", 52428800})
	KeyDevPreviewMaxConnsPerWorkspace = register(Key{"devPreview.maxConnsPerWorkspace", "devPreview", 50})
)

// Rate limiting settings
var (
	KeyRateLimitingEnabled       = register(Key{"rateLimiting.enabled", "rateLimiting", true})
	KeyRateLimitingDefaultLimit  = register(Key{"rateLimiting.defaultLimit", "rateLimiting", 100})
	KeyRateLimitingBurstSize     = register(Key{"rateLimiting.burstSize", "rateLimiting", 20})
	KeyRateLimitingStrategy      = register(Key{"rateLimiting.strategy", "rateLimiting", "token_bucket"})
	KeyRateLimitingWindowMinutes = register(Key{"rateLimiting.windowMinutes", "rateLimiting", 1})
)

// IsKnown reports whether keyName is a registered setting.
func IsKnown(keyName string) bool {
	_, ok := KnownKeys[keyName]
	return ok
}
