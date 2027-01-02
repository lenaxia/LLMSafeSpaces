// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package types

import (
	"fmt"
	"time"
)

// Workspace is the API transfer object for a workspace resource.
type Workspace struct {
	ID                      string            `json:"id"`
	Name                    string            `json:"name"`
	UserID                  string            `json:"userId"`
	Runtime                 string            `json:"runtime"`
	StorageSize             string            `json:"storageSize"`
	Phase                   string            `json:"phase"`
	PVCName                 string            `json:"pvcName,omitempty"`
	Labels                  map[string]string `json:"labels,omitempty"`
	DefaultModel            string            `json:"defaultModel,omitempty"`
	CreatedAt               time.Time         `json:"createdAt"`
	UpdatedAt               time.Time         `json:"updatedAt"`
	AgentNeedsRefresh       bool              `json:"agentNeedsRefresh"`
	CredentialsPendingSince *time.Time        `json:"credentialsPendingSince,omitempty"`
	// DevPreviewEnabled reflects spec.networkAccess.devPreview (Epic 66).
	DevPreviewEnabled bool `json:"devPreviewEnabled,omitempty"`
	// Harness is the bound coding-agent harness (owner ruling
	// 2026-11-16: bind-once, immutable forever — workspaces do NOT
	// switch harnesses). nil = UNBOUND: created without a harness
	// choice; no pod runs until the bind (first session's picker
	// submit, or PUT /workspaces/{id}/harness). "opencode"/"pi" =
	// bound for the workspace's lifetime.
	Harness *string `json:"harness,omitempty"`
	// HarnessOptions is the instance's enabled harness set (the
	// picker's offer list; opencode always present). Read-only
	// context for clients — binding consumes it, but a bound value
	// is unaffected by later enablement changes (immutability
	// protects it).
	HarnessOptions []string `json:"harnessOptions,omitempty"`
	// PhraseID is the #1757 workspace phrase (2 words + 1 digit,
	// fleet-unique) — THE address for display; the UUID stays the
	// internal key. omitempty: absent only pre-backfill.
	PhraseID string `json:"phraseId,omitempty"`
}

// CreateWorkspaceRequest is the request body for creating a workspace.
type CreateWorkspaceRequest struct {
	Name         string            `json:"name"`
	Runtime      string            `json:"runtime"`
	StorageSize  string            `json:"storageSize"`
	StorageClass string            `json:"storageClass,omitempty"`
	Labels       map[string]string `json:"labels,omitempty"`
	OrgID        *string           `json:"orgId,omitempty"`
	// ImageConfigHash references an image-factory config (design/0046).
	// When set, the workspace service resolves it to a Ready config's
	// built image ref and overrides Runtime with it. The config must be
	// Ready and owned by the user, their org, or be platform-scoped.
	ImageConfigHash string `json:"imageConfigHash,omitempty"`
	// Harness optionally binds the coding-agent harness at create
	// (owner ruling 2026-11-16: bind-once): "opencode" or "pi", must
	// be in the instance's enabled set (harnessOptions on reads).
	// DEFAULT CHANGE (2026-11-16): omitted no longer implicitly means
	// "opencode" — the workspace is created UNBOUND (no pod until the
	// harness is chosen at first session or via
	// PUT /workspaces/{id}/harness). Pre-existing workspaces were
	// backfilled to explicit opencode by the platform, so existing
	// callers see no change on old workspaces; new omitted-harness
	// creates must complete the bind before first use.
	Harness string `json:"harness,omitempty"`
}

// WorkspaceListResult bundles workspace list items with pagination.
type WorkspaceListResult struct {
	Items      []WorkspaceListItem `json:"items"`
	Pagination *PaginationMetadata `json:"pagination,omitempty"`
}

// WorkspaceListItem is a lightweight workspace representation for list responses.
type WorkspaceListItem struct {
	ID                      string     `json:"id"`
	Name                    string     `json:"name"`
	UserID                  string     `json:"userId"`
	Runtime                 string     `json:"runtime"`
	StorageSize             string     `json:"storageSize"`
	Phase                   string     `json:"phase,omitempty"`
	ImageTag                string     `json:"imageTag,omitempty"`
	AgentVersion            string     `json:"agentVersion,omitempty"`
	DefaultModel            string     `json:"defaultModel,omitempty"`
	MaxActiveSessions       int        `json:"maxActiveSessions,omitempty"`
	CreatedAt               time.Time  `json:"createdAt"`
	UpdatedAt               time.Time  `json:"updatedAt"`
	AgentNeedsRefresh       bool       `json:"agentNeedsRefresh"`
	CredentialsPendingSince *time.Time `json:"credentialsPendingSince,omitempty"`
	// OrgID is the owning org for org-scoped workspaces (Epic 11; nil for
	// personal workspaces). The frontend relies on this field to decide
	// whether to fetch and enforce the org's allow_user_prompt policy in
	// the Workspace Settings drawer's "Custom Instructions" Lock UI.
	// Mirrors WorkspaceMetadata.OrgID.
	OrgID *string `json:"orgId,omitempty"`
	// PhraseID is the #1757 workspace phrase (2 words + 1 digit,
	// fleet-unique) — THE address for the display surfaces (dashboard,
	// pickers, board refs — completion tracked in #1792); the UUID
	// above stays the internal key. omitempty: absent only pre-backfill.
	// Mirrors WorkspaceMetadata.PhraseID.
	PhraseID string `json:"phraseId,omitempty"`
	// Harness is the bound coding-agent harness (owner ruling
	// 2026-11-16: bind-once, immutable forever). nil = unbound (no
	// pod until the first-session picker submit or an explicit bind);
	// "opencode"/"pi" = bound for life.
	Harness *string `json:"harness,omitempty"`
	// HarnessOptions is the instance's enabled harness set (the
	// picker's offer list; opencode always present — the union
	// invariant). Mirrors Workspace.HarnessOptions / GetWorkspace.
	// MUST be populated by ListWorkspaces: the sidebar evaluates the
	// list it already holds when the user clicks "new session" — a
	// starved item degrades the frontend to the opencode-only fallback
	// and the first-session picker can never render (the 2026-11-18
	// prod incident; same defect class as OrgID #477 and PhraseID
	// #1757 r2).
	HarnessOptions []string `json:"harnessOptions,omitempty"`
	// BindBlocked (#2092): true while this unbound workspace's binds
	// are FAILING to persist — the HarnessBindingPending condition
	// carries reason BindNotPersisted because the cluster's Workspace
	// CRD predates spec.harness (every bind write is pruned). The
	// picker/sidebar renders the degraded hint ("blocked on cluster
	// CRD — operator action required") instead of the unbounded
	// Creating state. omitempty: only ever true; clears on the
	// successful bind.
	BindBlocked bool `json:"bindBlocked,omitempty"`
}

// WorkspaceStatusResult carries the status fields read from the Workspace CRD.
type WorkspaceStatusResult struct {
	Phase           string                     `json:"phase"`
	PVCName         string                     `json:"pvcName,omitempty"`
	ActiveSessions  int                        `json:"activeSessions"`
	LastActivityAt  *time.Time                 `json:"lastActivityAt,omitempty"`
	Message         string                     `json:"message,omitempty"`
	Conditions      []WorkspaceConditionResult `json:"conditions,omitempty"`
	CredentialState CredentialStateResult      `json:"credentialState"`
	AgentHealth     AgentHealthResult          `json:"agentHealth"`
	Sessions        []SessionStatusItem        `json:"sessions,omitempty"`
	ImageTag        string                     `json:"imageTag,omitempty"`
	DiskUsedBytes   int64                      `json:"diskUsedBytes,omitempty"`
	DiskTotalBytes  int64                      `json:"diskTotalBytes,omitempty"`
	// DiskUsedAt (#2291) is the freshness stamp of the disk pair above:
	// the time of the controller's last SUCCESSFUL /v1/statusz read.
	// Nil when the workspace has never been scraped. An old stamp while
	// the numbers sit still means the controller's poll is failing
	// (auth drift) and the mirror is frozen — the API surfaces it so
	// clients can render "stale" instead of a confidently-wrong
	// percentage.
	DiskUsedAt       *time.Time `json:"diskUsedAt,omitempty"`
	MemoryUsedBytes  int64      `json:"memoryUsedBytes,omitempty"`
	MemoryTotalBytes int64      `json:"memoryTotalBytes,omitempty"`
	ContextUsed      int64      `json:"contextUsed"`
	ContextTotal     int64      `json:"contextTotal"`
	// AgentdEffectiveDigest / AgentdPendingDigest (#1746): the agentd
	// overlay digest the current pod runs vs. the desired digest not yet
	// applied. Pending set + effective different = "agentd X pending —
	// applies on next refresh". Empty when converged or in legacy
	// baked-in delivery.
	AgentdEffectiveDigest string `json:"agentdEffectiveDigest,omitempty"`
	AgentdPendingDigest   string `json:"agentdPendingDigest,omitempty"`
	// AgentdVersion / AgentdCommit / AgentdBuildTime (RC-A, 2026-10-30
	// incident): the RUNNING agentd's self-reported build identity,
	// scraped from the pod's /v1/healthz by the controller's liveness
	// poll — the same fields the incident needed a manual
	// `curl localhost:4098/v1/healthz` to see. Empty while the pod is
	// unreachable. The AgentdVersionStale condition (in Conditions)
	// flags a version older than the fleet release.
	AgentdVersion   string `json:"agentdVersion,omitempty"`
	AgentdCommit    string `json:"agentdCommit,omitempty"`
	AgentdBuildTime string `json:"agentdBuildTime,omitempty"`
	// Supervisor (#1760): the supervisor/watchdog agent-restart slice —
	// lifetime restart count, the last restart's attribution
	// (reason/verdict/lastError/at), and the suppression count. Nil when
	// the workspace has no restart evidence (never restarted, or a
	// pre-#1760 runtime).
	Supervisor *SupervisorStatusResult `json:"supervisor,omitempty"`
}

// WorkspaceMetadata is the database record for a workspace.
//
// Phase and pvc_state used to live here as a denormalised cache of the
// Workspace CRD's status fields. The cache was removed in migration 9
// because it was eventually-consistent at best (best-effort writes from
// `syncPhase`) and routinely diverged from the CRD shortly after creation,
// which caused the sidebar to render new workspaces with no phase. The CRD
// is now the only source of truth; phase is fetched directly from the
// kube-apiserver in `ListWorkspaces` and `enforceMaxActiveWorkspaces`.
type WorkspaceMetadata struct {
	ID           string    `json:"id" db:"id"`
	UserID       string    `json:"userId" db:"user_id"`
	Name         string    `json:"name" db:"name"`
	Runtime      string    `json:"runtime" db:"runtime"`
	StorageSize  string    `json:"storageSize" db:"storage_size"`
	ImageTag     string    `json:"imageTag" db:"image_tag"`
	AgentVersion string    `json:"agentVersion" db:"agent_version"`
	CreatedAt    time.Time `json:"createdAt" db:"created_at"`
	UpdatedAt    time.Time `json:"updatedAt" db:"updated_at"`
	// Model selection (migration 000013)
	DefaultModel string `json:"defaultModel,omitempty" db:"default_model"`
	// Epic 27a: agent credential state (LEFT JOIN workspace_agent_state)
	AgentNeedsRefresh       bool       `json:"agentNeedsRefresh" db:"agent_needs_refresh"`
	CredentialsPendingSince *time.Time `json:"credentialsPendingSince,omitempty" db:"credentials_pending_since"`
	// Epic 11: org attribution (nullable — personal workspaces have no org)
	OrgID *string `json:"orgId,omitempty" db:"org_id"`
	// PhraseID is the #1757 workspace phrase (2 words + 1 digit,
	// fleet-unique) — THE address for display and cross-workspace
	// referencing; the UUID above stays the internal key. omitempty:
	// absent only in the pre-backfill window (converges on the next
	// authorized read).
	PhraseID string `json:"phraseId,omitempty" db:"phrase_id"`
}

// WorkspaceUpdates carries the fields that may be changed on a WorkspaceMetadata record.
type WorkspaceUpdates struct {
	Name         *string `json:"name,omitempty"`
	DefaultModel *string `json:"defaultModel,omitempty"`
	StorageSize  *string `json:"storageSize,omitempty"`
}

// WorkspaceConfig is non-sensitive workspace metadata (default model)
// delivered to the pod via the bootstrap HTTP endpoint at boot.
type WorkspaceConfig struct {
	DefaultModel string `json:"defaultModel,omitempty"`
}

// WorkspaceNotFoundError is returned when a workspace cannot be found.
type WorkspaceNotFoundError struct {
	ID string
}

func (e *WorkspaceNotFoundError) Error() string {
	return fmt.Sprintf("workspace %s not found", e.ID)
}

// ActivateWorkspaceResponse is returned by POST /workspaces/:id/activate.
type ActivateWorkspaceResponse struct {
	Resumed   string `json:"resumed"`
	Suspended string `json:"suspended,omitempty"`
}

// RefreshWorkspaceResult is returned by POST /workspaces/:id/refresh-compute.
// It reports the restartGeneration that will trigger a pod rebuild, which
// re-resolves the runtime image to its latest version and applies the
// refreshed resource requests.
type RefreshWorkspaceResult struct {
	RestartGeneration int64 `json:"restartGeneration"`
}

// WorkspaceResourceValues is the four-value resource model of a workspace
// (explicit workspace limits, design NNNN_2026-12-27): the GUARANTEED
// values (Kubernetes requests — what the scheduler packs by) and the
// MAXIMUM values (Kubernetes limits — what the workspace can use).
type WorkspaceResourceValues struct {
	CPU         string `json:"cpu"`
	CPULimit    string `json:"cpuLimit"`
	Memory      string `json:"memory"`
	MemoryLimit string `json:"memoryLimit"`
}

// WorkspaceResourcesResult is returned by GET and PATCH
// /workspaces/:id/resources.
type WorkspaceResourcesResult struct {
	// Resources is what the workspace CR states now. The running pod
	// adopts it on its next restart (resizes never restart the pod).
	Resources WorkspaceResourceValues `json:"resources"`
	// Defaults are the instance defaults new workspaces get.
	Defaults WorkspaceResourceValues `json:"defaults"`
	// Custom is true when the resources were set per-workspace; Refresh
	// compute then keeps them instead of re-applying the defaults.
	Custom bool `json:"custom"`
	// MaxCPUMillicores / MaxMemoryMi are the cluster caps a resize is
	// bounded by (Helm webhooks.maxWorkspace*; 0 = uncapped).
	MaxCPUMillicores int64 `json:"maxCPUMillicores"`
	MaxMemoryMi      int64 `json:"maxMemoryMi"`
	// AppliesOnRestart is always true: a resize is applied when the
	// workspace's pod is next rebuilt (restart, refresh, or resume).
	AppliesOnRestart bool `json:"appliesOnRestart"`
	// StorageSize is the workspace's spec.storage.size; MaxStorageGi is
	// the effective grow cap (see WorkspaceStorageResult).
	StorageSize  string `json:"storageSize"`
	MaxStorageGi int64  `json:"maxStorageGi"`
}

// UpdateWorkspaceResourcesRequest is the body for PATCH
// /workspaces/:id/resources. Omitted fields keep their current value.
// ResetToDefaults replaces all four with the instance defaults and clears
// the per-workspace marker (the other fields must then be omitted).
type UpdateWorkspaceResourcesRequest struct {
	CPU             *string `json:"cpu,omitempty"`
	CPULimit        *string `json:"cpuLimit,omitempty"`
	Memory          *string `json:"memory,omitempty"`
	MemoryLimit     *string `json:"memoryLimit,omitempty"`
	ResetToDefaults bool    `json:"resetToDefaults,omitempty"`
}

// UpdateWorkspaceRequest is the body for PATCH /workspaces/:id.
// StorageSize grows the workspace's volume online (grow-only, bounded by
// the effective cap).
type UpdateWorkspaceRequest struct {
	StorageSize *string `json:"storageSize,omitempty"`
}

// WorkspaceStorageResult is the response of a storage grow.
// MaxStorageGi is the effective cap: the smaller of the platform cap
// (Helm webhooks.maxWorkspaceStorageGi) and the workspace namespace's
// PersistentVolumeClaim LimitRange max (0 = uncapped); MaxStorageSource
// names which one binds ("platform" or "limitRange").
type WorkspaceStorageResult struct {
	StorageSize         string `json:"storageSize"`
	PreviousStorageSize string `json:"previousStorageSize"`
	MaxStorageGi        int64  `json:"maxStorageGi"`
	MaxStorageSource    string `json:"maxStorageSource,omitempty"`
	// Online is always true: the controller grows the PVC without
	// restarting the pod (the Workspace's Resizing /
	// FileSystemResizePending conditions report progress).
	Online bool `json:"online"`
}

// ApplyWorkspaceDefaultsResult is the response of the admin
// POST /api/v1/admin/workspaces/apply-defaults (settings audit S2 / F3):
// the current instance defaults for auto-suspend, TTL and CPU/memory
// (guaranteed + maximum) were re-stamped onto every non-terminal workspace.
type ApplyWorkspaceDefaultsResult struct {
	// Updated counts workspaces whose spec changed.
	Updated int `json:"updated"`
	// Unchanged counts workspaces already at the current defaults (no write).
	Unchanged int `json:"unchanged"`
	// Skipped counts terminal workspaces (Terminating/Terminated/deleting).
	Skipped int `json:"skipped"`
	// Failed lists per-workspace write failures; the rest still applied.
	Failed []ApplyWorkspaceDefaultsFailure `json:"failed"`
	// ResourcesKept counts workspaces an owner/admin resized
	// (llmsafespaces.dev/custom-resources): their CPU/memory were kept and
	// only auto-suspend/TTL were re-stamped (the Refresh compute rule).
	ResourcesKept int `json:"resourcesKept"`
	// Applied echoes the defaults that were stamped.
	Applied AppliedWorkspaceDefaults `json:"applied"`
}

// ApplyWorkspaceDefaultsFailure names one workspace the re-stamp could not write.
type ApplyWorkspaceDefaultsFailure struct {
	WorkspaceID string `json:"workspaceId"`
	Error       string `json:"error"`
}

// AppliedWorkspaceDefaults is the settings snapshot an apply-defaults run stamped.
type AppliedWorkspaceDefaults struct {
	AutoSuspendEnabled       bool   `json:"autoSuspendEnabled"`
	IdleTimeoutSeconds       int64  `json:"idleTimeoutSeconds"`
	TTLSecondsAfterSuspended int64  `json:"ttlSecondsAfterSuspended"`
	CPU                      string `json:"cpu"`
	CPULimit                 string `json:"cpuLimit"`
	Memory                   string `json:"memory"`
	MemoryLimit              string `json:"memoryLimit"`
}

// BindHarnessRequest is the body for PUT /workspaces/:id/harness — the
// explicit bind of an UNBOUND workspace's harness (owner ruling
// 2026-11-16: bind-once). On an already-bound workspace the same value
// is an idempotent no-op; any other value is a 409 harness_immutable
// (there is no switch or recreate path at any tier).
type BindHarnessRequest struct {
	// Harness to bind: "opencode" or "pi", must be in the instance's
	// enabled set.
	Harness string `json:"harness"`
}

// BindHarnessResult is the response for PUT /workspaces/:id/harness.
type BindHarnessResult struct {
	// Harness is the workspace's harness after the call (bound value,
	// or the pre-existing value on the idempotent path).
	Harness string `json:"harness"`
	// AlreadyBound is true when the workspace was already bound to
	// this value and nothing changed (the idempotent 200 path).
	AlreadyBound bool `json:"alreadyBound,omitempty"`
	// HarnessOptions echoes the instance's enabled set (picker context).
	HarnessOptions []string `json:"harnessOptions,omitempty"`
}

// HarnessCatalogEntry is one registry harness in the instance's
// harness catalog (GET /api/v1/harnesses, the harness_list MCP tools,
// the platform-admin Harnesses control).
type HarnessCatalogEntry struct {
	// ID is the harness identity (the spec.harness value).
	ID string `json:"id"`
	// Description is the registry's one-line summary.
	Description string `json:"description"`
	// Enabled reports whether the harness is offered for NEW binds
	// (new workspaces and not-yet-bound ones).
	Enabled bool `json:"enabled"`
	// Locked reports the harness is always enabled and cannot be
	// removed (opencode, the platform default harness).
	Locked bool `json:"locked"`
	// Buildable is false when the platform's controller reports it
	// cannot build this harness's pod (2026-12-27 57d76dfa); such a
	// harness is never offered and cannot be enabled or bound.
	// UnbuildableReason names the missing prerequisite.
	Buildable         bool   `json:"buildable"`
	UnbuildableReason string `json:"unbuildableReason,omitempty"`
	// Withheld is true when harness.enabled lists this harness (stored
	// or the unset default) but it is not offered because Buildable is
	// false. The first-session picker names a withheld harness with
	// UnbuildableReason (tsk-crimson-tanker-endures), so the omission is
	// visible; an unbuildable harness the operator did not list is not
	// withheld and the picker says nothing about it.
	Withheld bool `json:"withheld,omitempty"`
}

// HarnessCatalog is the instance's harness catalog: every registry
// harness with its flags, plus the effective enabled list. Workspaces
// that are already bound keep their harness regardless of this set
// (bind-once, owner ruling 2026-11-16).
type HarnessCatalog struct {
	Harnesses []HarnessCatalogEntry `json:"harnesses"`
	// Enabled is the effective offer list in registry order — the
	// same value workspace reads carry as harnessOptions.
	Enabled []string `json:"enabled"`
	// Fallback is true when the harness.enabled setting could not be
	// read and Enabled is the opencode-only degrade (NOT the
	// configured set — a configured pi is hidden until the read
	// recovers). FallbackReason carries the read error.
	Fallback       bool   `json:"fallback,omitempty"`
	FallbackReason string `json:"fallbackReason,omitempty"`
}
