// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package v1

import (
	"fmt"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// WorkspaceOwner identifies the user who owns a Workspace.
type WorkspaceOwner struct {
	UserID string `json:"userID"`
	OrgID  string `json:"orgID,omitempty"`
}

// Annotation keys written by the API server and read by the controller.
const (
	// AnnotationRequestedAt is set by the API at POST /workspaces time
	// (RFC3339Nano). The controller uses it as the start anchor for
	// WorkspaceCreateDurationSeconds so the measurement covers the full
	// user-perceived latency, not just the controller reconcile latency.
	AnnotationRequestedAt = "llmsafespaces.dev/requested-at"

	// AnnotationForceRecycle is the #1505 user-consent force marker for
	// pod deletion. Set by the API ONLY on RefreshWorkspaceCompute (the
	// one action whose UI warns the user that in-flight turns are cut) —
	// never by automated suspend sources, and not by the suspend path at
	// all since #1510 (#1507) made every suspend bounded-immediate.
	// Value semantics: a generation number ("42") applies to the
	// refresh-compute recycle observing exactly that restartGeneration;
	// any other value is stale and inert. The controller clears the
	// annotation in the same reconcile that observes the stamped
	// generation — at every gen-observe site (Active recycle, Creating,
	// Failed recovery) — so the force never leaks into a later
	// automated lifecycle action.
	AnnotationForceRecycle = "llmsafespaces.dev/force-recycle"

	// AnnotationCustomResources marks a workspace whose
	// spec.resources were set per-workspace by an owner/admin via
	// PATCH /workspaces/:id/resources (explicit workspace limits, design
	// NNNN_2026-12-27). Refresh compute keeps such resources instead of
	// re-applying the instance defaults; a resize with resetToDefaults
	// removes the marker. Value "true"; written and read by the API only.
	AnnotationCustomResources = "llmsafespaces.dev/custom-resources"

	// AnnotationLastActivityAt stores the last user-activity timestamp
	// (RFC3339). Written by the API service (activity tracker + activate
	// flow); read by the controller for idle auto-suspend. Lives in
	// metadata.annotations so it uses the main-resource optimistic-
	// concurrency lane and never conflicts with Status().Update
	// (US-23.3 single-writer migration).
	AnnotationLastActivityAt = "llmsafespaces.dev/last-activity-at"

	// AnnotationHarnessUnbound marks a workspace as INTENTIONALLY
	// unbound at create (owner ruling 2026-11-16: harness is a
	// nullable, bind-once field; "opencode" is no longer the implicit
	// create default). Stamped by the API server (value "true") ONLY
	// when CreateWorkspace omits the harness param — the
	// frontend-picker path, whose first session (or an explicit bind)
	// sets
	// spec.harness exactly once. The marker is the LEGACY
	// DISCRIMINATOR at both enforcement tiers: a workspace with
	// spec.harness == "" AND this marker is a born-unbound workspace
	// (bindable to any enabled harness), while spec.harness == ""
	// WITHOUT the marker is a pre-binding-ruling object that has only
	// ever run opencode (the old schema default) — the controller
	// backfills those to an explicit "opencode" on first observe, and
	// until then binding them to anything but opencode is refused.
	// Removed at bind; its absence on a bound workspace is normal.
	AnnotationHarnessUnbound = "llmsafespaces.dev/harness-unbound"
)

// WorkspaceStorageConfig defines PVC configuration for a Workspace.
type WorkspaceStorageConfig struct {
	// +kubebuilder:validation:Pattern=^[1-9][0-9]*(Gi|Mi)$
	Size             string `json:"size"`
	StorageClassName string `json:"storageClassName,omitempty"`
	// +kubebuilder:validation:Enum=ReadWriteOnce;ReadWriteMany
	// +kubebuilder:default=ReadWriteOnce
	AccessMode string `json:"accessMode,omitempty"`
}

// WorkspacePackageSet defines runtime-specific packages installed on every pod start.
type WorkspacePackageSet struct {
	Runtime      string   `json:"runtime"`
	Requirements []string `json:"requirements"`
}

// WorkspaceNetworkAccess defines network access rules for workspace pods.
type WorkspaceNetworkAccess struct {
	Egress []WorkspaceEgressRule `json:"egress,omitempty"`
	// +kubebuilder:default=false
	Ingress bool `json:"ingress,omitempty"`
	// DevPreview enables the authenticated HTTP/WS tunnel for viewing in-workspace
	// dev servers (Vite, Next, etc.) from a browser (Epic 66). Off by default;
	// the API handler reads this on the request path and refuses traffic when
	// false. No NetworkPolicy change is involved — the tunnel reuses the existing
	// API→pod:4097 allowance.
	// +kubebuilder:default=false
	DevPreview bool `json:"devPreview,omitempty"`
}

// WorkspaceEgressRule defines an egress domain rule.
type WorkspaceEgressRule struct {
	Domain string `json:"domain"`
}

// WorkspaceAutoSuspend configures automatic workspace suspension after idle.
type WorkspaceAutoSuspend struct {
	// Enabled is serialized WITHOUT omitempty (settings audit F2,
	// tsk-gusty-shanty-upholds): with omitempty an explicit false was
	// dropped on the wire and the CRD's structural `default: true`
	// restored it, so workspace.autoSuspend.enabled=false never took
	// effect. The default still applies when the whole block (or the
	// key, for non-Go writers like kubectl manifests) is omitted.
	// Go writers constructing this struct MUST set Enabled explicitly:
	// the zero value now means "disabled" on the wire.
	// +kubebuilder:default=true
	Enabled bool `json:"enabled"`
	// +kubebuilder:default=86400
	// +kubebuilder:validation:Minimum=1
	IdleTimeoutSeconds int64 `json:"idleTimeoutSeconds,omitempty"`
}

// HarnessType selects the coding-agent harness a Workspace runs. The
// harness is a structural dimension of the workspace — sessions,
// agent config, and artifacts are harness-specific — so it is
// BIND-ONCE and then immutable forever (owner ruling 2026-11-16:
// workspaces do NOT switch harnesses; users must never hunt for
// history or track which conversation happened on which harness —
// the workspace's identity includes its harness, and its pod
// topology never changes class). Values derive from the ONE harness
// vocabulary registry (pkg/agent/harness_registry.go, #2222 gap 3):
// the constants below are the registry's AgentType values in this
// package's type — no second spelling to drift (repolint's
// harness-enum check pins the kubebuilder marker and the CRD enums
// against the same registry; `make sync-harness-enum` regenerates
// them).
type HarnessType string

const (
	// HarnessOpencode is the default harness (opencode serve, HTTP+SSE).
	HarnessOpencode HarnessType = HarnessType(agent.AgentTypeOpenCode)
	// HarnessPi is the second harness (earendil-works/pi, RPC mode).
	HarnessPi HarnessType = HarnessType(agent.AgentTypePi)
)

// WorkspaceCredentialRef refers to a Kubernetes Secret holding agent credentials.
type WorkspaceCredentialRef struct {
	SecretName string `json:"secretName"`
}

// AgentdUpdatePolicy (#1746): when a running workspace pod adopts a NEW
// desired agentd overlay digest (platform upgrade re-pin).
//
//   - OnRefresh (default — the product posture): running pods are NOT
//     touched. The desired digest is recorded on the Workspace status
//     (agentdPendingDigest) and applies at the next natural pod
//     recreation — user compute refresh (restartGeneration bump),
//     suspend/resume, or any controller-initiated recreation for other
//     reasons. The user owns when their sessions are interrupted.
//   - Rolling: the controller proactively recreates the pod on digest
//     drift, drain-aware per #761 (deferred behind busy sessions until
//     idle or stalled). For instances that prefer platform cadence over
//     session continuity.
type AgentdUpdatePolicy string

const (
	AgentdUpdatePolicyOnRefresh AgentdUpdatePolicy = "OnRefresh"
	AgentdUpdatePolicyRolling   AgentdUpdatePolicy = "Rolling"
)

// AgentdDeliverySpec is the per-workspace agentd overlay delivery policy
// (#1746). Operator-facing: the user API does not expose it — it is set
// on the Workspace CRD directly (kubectl), like spec.runtimeClass. The
// instance-wide default comes from the controller's
// --agentd-update-policy flag (Helm controller.agentdDelivery.updatePolicy,
// default OnRefresh); this object overrides it per workspace.
type AgentdDeliverySpec struct {
	// UpdatePolicy selects when a desired agentd digest change applies
	// to a RUNNING pod. NO schema default (r2 Finding 1): kubernetes
	// defaulting would materialize a value on partial writes of
	// agentdDelivery (e.g. a forceRoll-only patch), silently pinning
	// the workspace away from the instance flag. Empty = the
	// controller's instance-level default (--agentd-update-policy,
	// OnRefresh unless pinned) — resolved in the controller, the one
	// place the whole chain is visible.
	// +kubebuilder:validation:Enum=Rolling;OnRefresh
	UpdatePolicy AgentdUpdatePolicy `json:"updatePolicy,omitempty"`

	// ForceRoll is the per-workspace escape hatch for security-critical
	// agentd fixes: when true, a desired-digest drift reconciles the pod
	// IMMEDIATELY regardless of updatePolicy — bypassing the session
	// drain, cutting in-flight turns. The operator setting it declares
	// that consent (same posture as the #1505 user-consented refresh).
	// Level-triggered: with no digest drift it is a no-op; clear it back
	// after the forced roll (a stale true means the NEXT digest bump
	// also cuts sessions immediately).
	// +kubebuilder:default=false
	ForceRoll bool `json:"forceRoll,omitempty"`
}

// PodSecurityContext defines security context for the workspace pod.
type PodSecurityContext struct {
	RunAsUser  int64 `json:"runAsUser,omitempty"`
	RunAsGroup int64 `json:"runAsGroup,omitempty"`
	// SeccompProfile is DEPRECATED in v1 (F1.2.8 / G24, Epic 17):
	// the controller unconditionally sets RuntimeDefault on the
	// generated PodSecurityContext to enforce the same hardening
	// baseline across every workspace. Setting this field has no
	// effect; it remains for API compatibility.
	SeccompProfile string `json:"seccompProfile,omitempty"`
}

// ResourceRequirements defines compute resource requirements for the workspace pod.
type ResourceRequirements struct {
	// +kubebuilder:validation:Pattern=^([1-9][0-9]*m|[1-9][0-9]*\.[0-9]+|0\.[0-9]*[1-9][0-9]*)$
	// +kubebuilder:default="500m"
	CPU string `json:"cpu,omitempty"`
	// +kubebuilder:validation:Pattern=^[1-9][0-9]*(Ki|Mi|Gi)$
	// +kubebuilder:default="512Mi"
	Memory     string `json:"memory,omitempty"`
	CPUPinning bool   `json:"cpuPinning,omitempty"`
	// +kubebuilder:validation:Pattern=^([1-9][0-9]*m|[1-9][0-9]*\.[0-9]+|0\.[0-9]*[1-9][0-9]*)$
	CPULimit string `json:"cpuLimit,omitempty"`
	// +kubebuilder:validation:Pattern=^[1-9][0-9]*(Ki|Mi|Gi)$
	MemoryLimit string `json:"memoryLimit,omitempty"`
}

// WorkspaceSpec defines the desired state of a Workspace.
type WorkspaceSpec struct {
	Owner WorkspaceOwner `json:"owner"`

	// Runtime is the runtime environment (e.g. "python:3.11").
	Runtime string `json:"runtime"`

	// Harness selects the coding-agent harness this workspace runs
	// (pi-scoping report §6, S5 plumbing). Nullable and BIND-ONCE
	// (owner ruling 2026-11-16): empty = UNBOUND — set exactly once,
	// at create (explicit harness param), via an explicit bind while
	// unbound, or atomically with the first session (the frontend
	// picker's submit); after that the value is immutable forever and
	// the validating webhook refuses every change (a switch would
	// strand the old harness's sessions/config/artifacts on the
	// shared PVC — there is deliberately NO switch or recreate path).
	// NO SCHEMA DEFAULT: pre-binding-ruling objects created under the
	// old default are backfilled to explicit "opencode" by the
	// controller on first observe (AnnotationHarnessUnbound is the
	// born-unbound discriminator).
	// +kubebuilder:validation:Enum=opencode;pi
	Harness HarnessType `json:"harness,omitempty"`

	// Architecture is the CPU architecture for the workspace pod.
	// The controller sets a nodeSelector to schedule on matching nodes.
	// Changing this field triggers a pod recreation.
	// +kubebuilder:validation:Enum=amd64;arm64
	// +kubebuilder:default=arm64
	Architecture string `json:"architecture,omitempty"`

	// +kubebuilder:validation:Enum=standard;high
	// +kubebuilder:default=standard
	SecurityLevel string `json:"securityLevel,omitempty"`

	Storage       WorkspaceStorageConfig  `json:"storage"`
	NetworkAccess *WorkspaceNetworkAccess `json:"networkAccess,omitempty"`
	AutoSuspend   *WorkspaceAutoSuspend   `json:"autoSuspend,omitempty"`

	// +kubebuilder:default=0
	TTLSecondsAfterSuspended int64 `json:"ttlSecondsAfterSuspended,omitempty"`

	Packages   []WorkspacePackageSet `json:"packages,omitempty"`
	InitScript string                `json:"initScript,omitempty"`

	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=20
	// +kubebuilder:default=5
	MaxActiveSessions int32 `json:"maxActiveSessions,omitempty"`

	Credentials *WorkspaceCredentialRef `json:"credentials,omitempty"`

	// Pod lifecycle fields (absorbed from Sandbox):

	// Timeout is the max pod lifetime in seconds. 0 = no limit.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=86400
	Timeout int `json:"timeout,omitempty"`

	Resources         *ResourceRequirements `json:"resources,omitempty"`
	RestartGeneration int64                 `json:"restartGeneration,omitempty"`

	// AgentdDelivery overrides the instance's agentd update policy for
	// this workspace (#1746). Nil/absent = controller default
	// (--agentd-update-policy, OnRefresh unless pinned). See
	// AgentdDeliverySpec.
	AgentdDelivery *AgentdDeliverySpec `json:"agentdDelivery,omitempty"`

	PodSecurityContext *PodSecurityContext `json:"podSecurityContext,omitempty"`

	// RuntimeClass overrides the container runtime for this workspace
	// (Epic 51 S51.1). Used for per-workspace gVisor opt-out: set to "runc"
	// to disable the default gVisor sandbox for workloads incompatible with
	// gVisor (ptrace debuggers, certain seccomp filters). Empty means use
	// the controller's DefaultRuntimeClass (typically "gvisor" in production,
	// empty/runc in dev).
	//
	// NOTE: spec.runtimeClass: "" (empty string) is NOT the same as
	// omitting the field. Per pod_builder.go, an empty-string *value*
	// explicitly clears RuntimeClassName — falling through to the kubelet
	// default (runc). An unset (nil) field uses the controller's
	// DefaultRuntimeClass. This asymmetry means an empty-string opt-out
	// ALSO requires the admin annotation below, not just a non-empty value.
	//
	// Enforcement: admin-gated by the workspace validating webhook
	// (WorkspaceValidator in controller/internal/webhooks/). Setting
	// spec.runtimeClass (to any value, including "") requires the object
	// to carry the annotation
	//   llmsafespaces.dev/allow-runtime-class-override: "true"
	// applied via cluster-admin RBAC. The API's CreateWorkspaceRequest does
	// not expose the field; direct kubectl users without the annotation are
	// rejected at admission.
	RuntimeClass *string `json:"runtimeClass,omitempty"`

	// AutoApprovePermissions controls whether permission requests from the agent
	// are automatically approved without user interaction. When true, the backend
	// replies "always" to all permission.asked events. Default: false.
	// +kubebuilder:default=false
	AutoApprovePermissions bool `json:"autoApprovePermissions,omitempty"`

	// Suspend is a tri-state request flag for workspace lifecycle control
	// (US-23.3). It uses a pointer so that "field absent" (nil) is
	// distinguishable from "explicitly set to false":
	//
	//   - nil   : request acknowledged or never set. The controller does NOT
	//             use this to make resume decisions. This is the state of
	//             workspaces created before the migration, and the state after
	//             the controller has consumed a suspend/resume request.
	//   - true  : API (or operator) requests suspension. The controller honors
	//             this from any pre-Suspended running-ish phase:
	//               Active    → Suspending → Suspended (drains the agent)
	//               Creating  → Suspended directly (no agent to drain; deletes
	//                            any stuck pod, retains PVC)
	//               Pending   → Suspended directly (no pod/PVC yet)
	//             then clears the flag. The Creating/Pending paths give
	//             operators a per-workspace escape hatch for stuck startup
	//             (issue #699) — previously the field was silently ignored
	//             outside Active, leaving no per-workspace halt.
	//   - false : API requests resume from Suspended. handleSuspended transitions
	//             to Resuming, then clears the flag.
	//
	// The controller MUST clear this field (set to nil) after acting on it,
	// otherwise a stale &false would cause handleSuspended to immediately
	// resume after any controller-initiated suspend (idle/timeout/TTL),
	// creating an infinite suspend/resume loop.
	//
	// The API service is the sole writer of this field (when non-nil); the
	// controller is the sole writer of Status.Phase and the sole writer of
	// the nil-clear. This eliminates the cross-writer race that was the root
	// cause of multiple incidents (see Epic 23 Story 3 design).
	// +kubebuilder:validation:Optional
	// +nullable
	Suspend *bool `json:"suspend,omitempty"`
}

// WorkspacePhase represents the lifecycle phase of a Workspace.
type WorkspacePhase string

const (
	WorkspacePhasePending     WorkspacePhase = "Pending"
	WorkspacePhaseCreating    WorkspacePhase = "Creating"
	WorkspacePhaseActive      WorkspacePhase = "Active"
	WorkspacePhaseSuspending  WorkspacePhase = "Suspending"
	WorkspacePhaseSuspended   WorkspacePhase = "Suspended"
	WorkspacePhaseResuming    WorkspacePhase = "Resuming"
	WorkspacePhaseTerminating WorkspacePhase = "Terminating"
	WorkspacePhaseTerminated  WorkspacePhase = "Terminated"
	WorkspacePhaseFailed      WorkspacePhase = "Failed"
)

// FailureReason is a typed enum identifying why a workspace entered Failed.
// Operators and frontend can switch on this for per-cause UX and alerting.
type FailureReason string

const (
	FailureReasonNone                    FailureReason = ""
	FailureReasonTransientPodLoss        FailureReason = "TransientPodLoss"
	FailureReasonPodFailedDuringCreation FailureReason = "PodFailedDuringCreation"
	FailureReasonPodBuildFailed          FailureReason = "PodBuildFailed"
	FailureReasonPVCBindTimeout          FailureReason = "PVCBindTimeout"
	FailureReasonPendingTimeout          FailureReason = "PendingTimeout"
	FailureReasonTooManyFailures         FailureReason = "TooManyFailures"
)

type PVCState string

const (
	PVCStateNone    PVCState = ""        // no PVC yet
	PVCStateCluster PVCState = "cluster" // PVC exists on cluster
	PVCStateS3      PVCState = "s3"      // PVC offloaded to S3
)

// WorkspaceConditionType identifies a condition on a Workspace.
type WorkspaceConditionType string

const (
	WorkspaceConditionReady                WorkspaceConditionType = "Ready"
	WorkspaceConditionPVCReady             WorkspaceConditionType = "PVCReady"
	WorkspaceConditionPodRunning           WorkspaceConditionType = "PodRunning"
	WorkspaceConditionSuspended            WorkspaceConditionType = "Suspended"
	WorkspaceConditionCredentialsAvailable WorkspaceConditionType = "CredentialsAvailable"
	WorkspaceConditionAgentHealthy         WorkspaceConditionType = "AgentHealthy"
	// WorkspaceConditionHarnessBindingPending (owner ruling
	// 2026-11-16): True while a BORN-UNBOUND workspace (spec.harness
	// == "" + AnnotationHarnessUnbound) waits for its harness choice —
	// the controller deliberately builds no pod in this state (the
	// pod's topology is harness-class, so nothing runs until the
	// bind). Flips to False/absent on bind; never set on legacy
	// (marker-less) workspaces — those are backfilled to opencode
	// instead.
	WorkspaceConditionHarnessBindingPending WorkspaceConditionType = "HarnessBindingPending"
	// WorkspaceConditionPodCreateFailed (2026-12-27 e845e1d1 incident):
	// True when the apiserver REFUSED the workspace pod (admission — a
	// LimitRange max, a ResourceQuota, a policy webhook), carrying the
	// apiserver's own message verbatim so the API can return the real
	// cause instead of a generic workspace_timeout. Flips False once a
	// pod create succeeds.
	WorkspaceConditionPodCreateFailed WorkspaceConditionType = "PodCreateFailed"
	// WorkspaceConditionPodBuildFailed (2026-12-27 57d76dfa incident):
	// True when the controller cannot BUILD the workspace pod with its
	// own configuration — a deterministic configuration error such as a
	// pi workspace on a controller without the agentd sidecar — carrying
	// the error verbatim (Reason ConfigurationError). The workspace is
	// parked (no recovery retries) until its spec or the controller
	// configuration changes; the API returns the message as a 422.
	// Flips False once a pod builds.
	WorkspaceConditionPodBuildFailed WorkspaceConditionType = "PodBuildFailed"
	// WorkspaceReasonBindNotPersisted (#2092): the DEGRADED reason on a
	// True HarnessBindingPending condition — the workspace is not merely
	// waiting for a choice; bind attempts are FAILING to persist because
	// the cluster's Workspace CRD predates spec.harness (the apiserver
	// prunes the bind write). Set by the API tier's bind-verify failure
	// path; surfaced to the user as the picker/sidebar's "blocked on
	// cluster CRD — operator action required" hint instead of an
	// unbounded Creating spinner. Cleared by any successful bind (the
	// controller's clearHarnessBindingPending bound path).
	WorkspaceReasonBindNotPersisted = "BindNotPersisted"
	// WorkspaceConditionLegacyKeysScrubbed (US-72.6, design 0058 §8):
	// the one-time legacy-key migration scrub's outcome, mirrored from
	// healthz's (/v1/healthz) legacyScrub slice. True/clean = the steady
	// state.
	WorkspaceConditionLegacyKeysScrubbed WorkspaceConditionType = "LegacyKeysScrubbed"
	WorkspaceConditionProviderReady      WorkspaceConditionType = "ProviderReady"
	WorkspaceConditionDiskPressure       WorkspaceConditionType = "DiskPressure"
	WorkspaceConditionMemoryPressure     WorkspaceConditionType = "MemoryPressure"
	// WorkspaceConditionStatuszPollFailed (#2291) is True while the
	// controller's /v1/statusz deep-status poll is failing consecutively
	// (auth drift, transport loss). It is informational — it never
	// restarts the pod and never flips AgentHealthy — its job is to make
	// the frozen-disk-mirror class observable: the condition's message
	// names the consecutive-failure count, the last error, and the age
	// of the last successful read.
	WorkspaceConditionStatuszPollFailed WorkspaceConditionType = "StatuszPollFailed"
	// WorkspaceConditionAgentdVerified reports the integrity state of the
	// image-volume-delivered workspace-agentd binary (#863). Only set when
	// agentd overlay delivery is enabled; absent in legacy baked-in mode.
	WorkspaceConditionAgentdVerified WorkspaceConditionType = "AgentdVerified"
	// WorkspaceConditionOpencodeVerified reports the integrity state of
	// the image-volume-delivered opencode binary (design 0053 §4.2).
	// Only set when opencode overlay delivery is enabled; absent when
	// the binary stays baked into runtimes/base.
	WorkspaceConditionOpencodeVerified WorkspaceConditionType = "OpencodeVerified"
	// WorkspaceConditionPiVerified reports the integrity state of the
	// image-volume-delivered pi binary (the second-harness overlay,
	// design 0053 §5.4). Only set when the pod carries the pi overlay
	// wiring (PI_IMAGE_VOLUME=1).
	WorkspaceConditionPiVerified WorkspaceConditionType = "PiVerified"
	// WorkspaceConditionIdleSuspendDeferred (tsk-fuzzy-whistle-recants,
	// 2026-12-15 b7e9c337; settings audit S3) is True while the AUTOMATIC
	// idle-suspend is deferred past the idle timeout: the observable
	// why-not-suspended surface. Reason carries WHY (AgentSessionBusy,
	// PendingBoardWork with the counts in Message, or SourceUnavailable).
	// LastTransitionTime is the deferral start; a deferral older than the
	// controller's --idle-suspend-max-deferral suspends anyway. The
	// condition is stripped when the suspend proceeds or activity resumes.
	// It never gates the explicit owner suspend.
	WorkspaceConditionIdleSuspendDeferred WorkspaceConditionType = "IdleSuspendDeferred"
	// WorkspaceConditionTTLDeletionDeferred (settings audit S2 / F11,
	// tsk-gusty-shanty-upholds) is True while a Suspended workspace's
	// elapsed TTL deletion (Terminating deletes the PVC — all workspace
	// data) is held back because the board still has pending work
	// targeting it, or the board answer is unavailable. Reasons reuse the
	// idle-suspend veto's: PendingBoardWork (counts in Message) and
	// SourceUnavailable. Cleared when the deletion proceeds, the
	// workspace resumes, or its TTL is removed.
	WorkspaceConditionTTLDeletionDeferred WorkspaceConditionType = "TTLDeletionDeferred"
	// WorkspaceConditionBootReady reports the platform boot phase
	// (design 0051 sidecar migration, step 1): init-fs, bootstrap, and
	// materialize as executed by the platform containers. False with
	// ReasonPlatformBootFailed means a platform container is
	// crash-looping on a boot-phase failure — the pod will never become
	// Ready and pod deletion cannot fix it (code or input bug).
	WorkspaceConditionBootReady WorkspaceConditionType = "BootReady"
	// WorkspaceConditionCredentialsApplyPending reports that a
	// restart-worthy credential change is staged on the pod but its
	// applying restart is deferred behind busy sessions (#1342, L11):
	// it applies on the next idle transition or a stalled-session
	// interrupt — never a fixed wall clock.
	WorkspaceConditionCredentialsApplyPending WorkspaceConditionType = "CredentialsApplyPending"
	// WorkspaceConditionRecoveryExhausted reports that the workspace's
	// recovery loop crossed the per-class consecutive-failure threshold
	// (#760): backoff retries continue, but the failure is not
	// self-healing and needs operator attention. Derived from
	// ConsecutiveFailures — set on the threshold crossing, cleared
	// wherever the recovery counters reset (2-minute stability window,
	// restartGeneration bump, suspend, Failed-phase self-heal). The
	// operator remedy is spec.suspend=true (#699), which halts the loop.
	WorkspaceConditionRecoveryExhausted WorkspaceConditionType = "RecoveryExhausted"
	// WorkspaceConditionCredentialsStaged (Epic 72 / design 0058 §4.6):
	// every stageable bound BYO llm-provider credential is sealed into
	// its llm-relay envelope Secret and a scoped token is staged in the
	// workspace-namespace handoff Secret ("sealed and sent"). True
	// carries the staged revision in its message. Written ONLY by the
	// controller's staging pass. It does NOT say the pod received the
	// credentials — that is CredentialsDelivered. Only set when
	// relay-only key delivery is enabled (relayOnlyKeyDelivery.enabled —
	// absent otherwise, mixed-fleet W15).
	WorkspaceConditionCredentialsStaged WorkspaceConditionType = "CredentialsStaged"
	// WorkspaceConditionCredentialsDelivered (design 0061 §6 / M4, split
	// from CredentialsStaged): the last secret batch the API built for
	// the pod carried usable relay credentials. True/CredentialsDelivered
	// on a clean relay batch; False/<relay degrade reason>
	// (relay_staging_not_ready, relay_fallback_delivery) when the batch
	// delivered no relay credentials. Written ONLY by the API's
	// pod-bootstrap path (SetCredentialsDeliveredCondition); the
	// controller never touches it, so a degrade survives reconciles.
	// This is the condition that predicts whether the workspace's AI
	// calls work. Absent when relay-only key delivery is disabled (W15)
	// and until the pod's first batch.
	WorkspaceConditionCredentialsDelivered WorkspaceConditionType = "CredentialsDelivered"
	// WorkspaceConditionCredentialStale (Epic 72 / design 0058 §4.6): a
	// staged credential fails closed at resolve time — token expired,
	// staged envelope Secret absent, batch not applying the staged
	// revision (incl. the #852 busy-session deferral window), credential
	// revoked (envelope deleted — D2 terminal), or corruption/wrong-pub
	// class (the one escalating cause, §4.2). Cause enumeration lives in
	// the Reason.
	WorkspaceConditionCredentialStale WorkspaceConditionType = "CredentialStale"
	// WorkspaceConditionCredentialRejected (Epic 72 / design 0058 §4.6):
	// the router explicitly rejected a token (bad scope, sanitization
	// refusal, quota) — an operator-visible anomaly signal, never silent
	// (§4.7).
	WorkspaceConditionCredentialRejected WorkspaceConditionType = "CredentialRejected"
	// WorkspaceConditionAgentRestarted (#1760) reports that the
	// in-workspace agent was restarted by the supervisor — the
	// mechanism (health_watchdog/crash/oom) rides the message's reason
	// field — set on the restart's observation, carrying the verdict
	// and time in the message and the structured attribution in
	// status.agentSupervisor. A historical fact: once set for a restart
	// it is replaced (not removed) by the next restart's record.
	WorkspaceConditionAgentRestarted WorkspaceConditionType = "AgentRestarted"
	// WorkspaceConditionAgentdVersionStale (RC-A, 2026-10-30 incident)
	// reports that the workspace pod's RUNNING agentd self-reported a
	// build version OLDER than the fleet release the controller was
	// deployed with — the silent multi-hour skew class (the incident's
	// pod ran v0.44.7 for ~15h after v0.44.9 shipped, discoverable only
	// by curling the pod's admin healthz). True = stale; False with
	// ReasonAgentdVersionCurrent = current; False with
	// ReasonAgentdVersionUnknown = the version could not be compared
	// (unstamped build or dev controller). Never gates health or
	// restarts — the roll decision stays with the #1746 updatePolicy.
	WorkspaceConditionAgentdVersionStale WorkspaceConditionType = "AgentdVersionStale"
)

const (
	ReasonCredentialsValid          = "CredentialsValid"
	ReasonCredentialSecretNotFound  = "CredentialSecretNotFound"
	ReasonCredentialEmpty           = "CredentialEmpty"
	ReasonCredentialInvalid         = "CredentialInvalid"
	ReasonCredentialCheckError      = "CredentialCheckError"
	ReasonCredentialValidationError = "CredentialValidationError"
	// ReasonCredentialsApplyDeferred is the CredentialsApplyPending
	// condition's reason (#1342): the restart that would apply the
	// staged credential change is waiting for busy sessions.
	ReasonCredentialsApplyDeferred = "CredentialsApplyDeferred"
	// ReasonRecoveryExhausted is the RecoveryExhausted condition's
	// reason and its warning-event reason (#760): consecutive failures
	// crossed the class's exhaustion threshold.
	ReasonRecoveryExhausted = "RecoveryExhausted"
	// ReasonPodBuildConfigurationError is the PodBuildFailed condition's
	// reason and its warning-event reason: the controller's configuration
	// cannot build this workspace's pod.
	ReasonPodBuildConfigurationError = "ConfigurationError"
)

// Epic 72 / design 0058 §4.6 condition reasons (US-72.3). CredentialStale
// carries its cause in the Reason per the §4.6 enumeration.
const (
	// ReasonCredentialsStaged: all stageable bound providers sealed +
	// tokened; the message carries the staged revision.
	ReasonCredentialsStaged = "CredentialsStaged"
	// ReasonCredentialsDelivered: CredentialsDelivered=True — the pod's
	// last batch carried usable relay credentials.
	ReasonCredentialsDelivered = "CredentialsDelivered"
	// ReasonStageFailed: the staging pass itself failed (credential source
	// unreachable, mint-key/pub Secret trouble, seal or mint error) —
	// surfaced on CredentialsStaged=False.
	ReasonStageFailed = "StageFailed"
	// ReasonStaleWrongPubLineage: corruption/wrong-pub-class resolve
	// failure — §4.2's ONE escalating cause (eligible for rotate
	// escalation under an intact spawn-layer lineage).
	ReasonStaleWrongPubLineage = "WrongPubLineage"
	// ReasonStalePubUnreadable: llm-relay-hpke-pub missing or
	// shape-invalid (seal-time parse fails loudly); not escalatable.
	ReasonStalePubUnreadable = "PubUnreadable"
	// ReasonStaleTokenExpired: token past expiry — renewal owns it.
	ReasonStaleTokenExpired = "TokenExpired"
	// ReasonStaleEnvelopeMissing: a staged envelope Secret is absent
	// while its provider remains bound (self-heals by re-seal).
	ReasonStaleEnvelopeMissing = "EnvelopeMissing"
	// ReasonStaleDeliveryDeferred: batch not applying the staged revision
	// / #852 busy-session restart deferral / relay unreachable — a wait or
	// fault rotation cannot repair.
	ReasonStaleDeliveryDeferred = "DeliveryDeferred"
	// ReasonStaleRevoked: credential unbound — envelope deleted (D2
	// terminal); resolves fail closed until the batch applies the removal.
	ReasonStaleRevoked = "CredentialRevoked"
	// ReasonCredentialRouterRejected: the router explicitly rejected a
	// token (scope violation, sanitization refusal, quota) — §4.7.
	ReasonCredentialRouterRejected = "RouterRejected"
	// ReasonWatchdogRestarted (#1760): the agent was restarted by the
	// supervisor — the mechanism (health_watchdog/crash/oom) rides the
	// message's reason field and status.agentSupervisor; the constant
	// name predates crash/oom attribution (#1796) and is kept for API
	// compatibility.
	ReasonWatchdogRestarted = "WatchdogRestarted"
)

const (
	ReasonAgentHealthy          = "AgentHealthy"
	ReasonAgentUnhealthy        = "AgentUnhealthy"
	ReasonAgentDegraded         = "AgentDegraded"
	ReasonHealthCheckFailed     = "HealthCheckFailed"
	ReasonProvidersReady        = "ProvidersReady"
	ReasonProvidersNotConnected = "ProvidersNotConnected"
	ReasonDiskPressure          = "DiskPressure"
	// ReasonStatuszPollFailed (#2291) is the StatuszPollFailed
	// condition's reason while consecutive polls fail.
	ReasonStatuszPollFailed = "StatuszPollFailed"
	ReasonMemoryPressure    = "MemoryPressure"
	// #863 agentd overlay delivery: entrypoint sha256 verification outcomes.
	ReasonAgentdVerificationFailed = "AgentdVerificationFailed"
	ReasonAgentdOverlayMissing     = "AgentdOverlayMissing"
	ReasonAgentdVerified           = "AgentdVerified"
	// #1573: the #863 contract's two non-tamper classes — an
	// operator/config signal (empty/malformed pin, exit 87) and the
	// baked-path refusal under the overlay contract (exit 88). Distinct
	// reasons so the event names the fixing action without reading as
	// tamper; codes 87/88 stay clear of opencode-overlay's 83/84.
	ReasonAgentdVerificationConfigError = "AgentdVerificationConfigError"
	ReasonAgentdBakedRefused            = "AgentdBakedRefused"
	// Design 0053 §4.2 opencode overlay delivery: supervisor sha256
	// verification outcomes (exit codes 83/84, distinct from agentd's
	// 81/82 so a dual-overlay pod's failure attribution never crosses).
	ReasonOpencodeVerificationFailed = "OpencodeVerificationFailed"
	ReasonOpencodeOverlayMissing     = "OpencodeOverlayMissing"
	ReasonOpencodeVerified           = "OpencodeVerified"
	// Second-harness pi overlay delivery: supervisor sha256
	// verification outcomes (exit codes 85/86, distinct from agentd's
	// 81/82 and opencode's 83/84 so a tri-overlay pod's failure
	// attribution never crosses artifacts).
	ReasonPiVerificationFailed = "PiVerificationFailed"
	ReasonPiOverlayMissing     = "PiOverlayMissing"
	ReasonPiVerified           = "PiVerified"
	// Idle-suspend deferral (tsk-fuzzy-whistle-recants; settings audit S3):
	// why an idle workspace past its threshold did NOT suspend.
	// PendingBoardWork carries the pending row counts in the condition
	// Message; SourceUnavailable is the fail-toward-defer degradation
	// (counts unknown); AgentSessionBusy means agentd reports a turn in
	// flight.
	ReasonIdleSuspendDeferredByBoardWork   = "PendingBoardWork"
	ReasonIdleSuspendSourceUnavailable     = "SourceUnavailable"
	ReasonIdleSuspendDeferredBySessionBusy = "AgentSessionBusy"
	// Design 0051 sidecar migration step 1: platform boot-phase outcomes
	// (init-fs / bootstrap / materialize in the platform containers).
	ReasonPlatformBootFailed = "PlatformBootFailed"
	ReasonBootReady          = "BootReady"
	// RC-A (2026-10-30 incident) agentd version-skew outcomes: the
	// running agentd's self-reported version vs the fleet release the
	// controller was deployed with. Stale is the flag the incident
	// killed; Current is the converged state; Unknown is "not
	// comparable" (an unstamped/dev build on either side) — surfaced
	// honestly instead of silently reading as current.
	ReasonAgentdVersionStale   = "AgentdVersionStale"
	ReasonAgentdVersionCurrent = "AgentdVersionCurrent"
	ReasonAgentdVersionUnknown = "AgentdVersionUnknown"
	// ReasonPVCCleanupDelegated is the warning-event reason for #772: the
	// explicit PVC delete during termination failed (transient or
	// persistent — RBAC denial, stuck CSI finalizer conflicts) and the
	// workspace finalized anyway, delegating PVC removal to owner-reference
	// garbage collection. "Orphan" is deliberately avoided — in Kubernetes
	// parlance orphaning means keeping the dependent, the opposite of the
	// delegated-delete semantics here.
	ReasonPVCCleanupDelegated = "PVCCleanupDelegated"
)

// WorkspaceCondition describes a condition of a Workspace.
type WorkspaceCondition struct {
	Type WorkspaceConditionType `json:"type"`
	// +kubebuilder:validation:Enum=True;False;Unknown
	Status             string      `json:"status"`
	LastTransitionTime metav1.Time `json:"lastTransitionTime,omitempty"`
	Reason             string      `json:"reason,omitempty"`
	Message            string      `json:"message,omitempty"`
}

// AgentSessionStatus describes a session reported by the workspace agent.
type AgentSessionStatus struct {
	ID          string `json:"id"`
	Title       string `json:"title,omitempty"`
	Status      string `json:"status"` // "idle" | "busy"
	ContextUsed int64  `json:"contextUsed"`
}

// SecretsDeliveryStatus reports the terminal-verified spawn-env
// delivery state (US-70.1, design 0057 R2): the revision of the secrets
// delta the supervised agent process actually spawned with (measured at
// the point of consumption — never at materialization or fetch), plus
// the machine-readable degrade reason when delivery is incomplete
// (spawn_env_unavailable, spawn_env_unauthorized, spawn_env_no_credential,
// spawn_env_bad_response). Mirrored by the controller from agentd's
// /v1/healthz. Empty DegradedReason means converged; the reconcile loop
// that consumes this for convergence lands with US-70.3.
//
// FilesRev (R2b, #1165): the terminal revision over the file-class
// credential set the uid-1000 supervisor actually wrote (ssh keys/config,
// git-credentials, secret-files) — ownership-by-construction delivery;
// its degrade rides DegradedReason with the spawn_files_* code family.
//
// RelayRevision + the relay degrade codes (US-72.4, design 0058
// §4.5/§4.6): agentd's relay liveness monitor reports the staged relay
// revision of the batch it applied (the token entries' metadata) and
// the active relay degrade code — relay_unreachable / token_expired /
// the router's reject reasons — through the same healthz surface. The
// relay reason joins DegradedReason (winning over a co-present
// spawn_env_* code: its codes are class-critical for the US-72.3
// staging classification); RelayRevision is the lineage-conjunct input
// the §4.2 terminator compares against the staged-revision annotation
// (a pre-US-72.4 runtime reports neither — escalation stays
// structurally suppressed, the documented pre-flip semantics).
type SecretsDeliveryStatus struct {
	SpawnedRev     string `json:"spawnedRev,omitempty"`
	DegradedReason string `json:"degradedReason,omitempty"`
	FilesRev       string `json:"filesRev,omitempty"`
	RelayRevision  string `json:"relayRevision,omitempty"`
	// ConfigConflicts (2026-12-13 incident) mirrors agentd's typed
	// agent-config per-file conflicts: a foreign-owned or hostile file
	// at one of the harness's config paths (the shared sticky-bit
	// agent dir) that the platform's writer could not replace — each
	// entry naming the file, the harness read coordinate (the ORIGINAL
	// path of the foreign file), the reason class, and where the
	// uid-1000 quarantine escalation moved the user's file. Empty
	// means no conflict (converged); the warning line rides the
	// AgentHealthy condition message alongside.
	ConfigConflicts []AgentConfigDeliveryConflict `json:"configConflicts,omitempty"`
}

// AgentConfigDeliveryConflict is one typed agent-config conflict
// mirrored from agentd's healthz (agentd.AgentConfigConflict — the
// controller-side wire twin).
type AgentConfigDeliveryConflict struct {
	// File is the managed config file name (e.g. "settings.json").
	File string `json:"file"`
	// Path is the absolute harness read coordinate the conflict was
	// detected at — the ORIGINAL location of the foreign file.
	Path string `json:"path"`
	// Reason is the closed reason class: cross_uid_unreplaceable |
	// write_failed.
	Reason string `json:"reason"`
	// QuarantinedTo names where the uid-1000 escalation moved the
	// foreign file (the user's bytes are preserved there); empty while
	// the conflict is unresolved.
	QuarantinedTo string `json:"quarantinedTo,omitempty"`
}

// AgentSupervisorStatus (#1760) mirrors agentd's supervisor slice from
// /v1/healthz: what the supervisor observed about agent restarts.
// AgentRestarts is a LIFETIME count since the pod's agentd boot
// (supervisor-watchdog restarts plus supervisor-attributed
// process-crash restarts — reason crash/oom — in both container
// topologies) — never a resetting crash-loop counter. Cleared to nil
// when the pod becomes unreachable (stale values from a previous pod
// must not survive); left as-is when a healthy scrape omits the field
// (mixed-fleet runtimes that never report it).
type AgentSupervisorStatus struct {
	// AgentRestarts: total recorded agent restarts since agentd boot.
	AgentRestarts int32 `json:"agentRestarts,omitempty"`
	// LastAgentRestart: attribution of the most recent recorded restart;
	// nil when none was recorded this boot.
	LastAgentRestart *AgentRestartEvent `json:"lastAgentRestart,omitempty"`
	// SuppressedRestarts: total would-fire watchdog restarts suppressed
	// by corroborating evidence since agentd boot.
	SuppressedRestarts int32 `json:"suppressedRestarts,omitempty"`
	// LastSuppressedVerdict: the verdict of the most recent suppression
	// (hung | starved | flat | respawn | unknown — empty when none).
	LastSuppressedVerdict string `json:"lastSuppressedVerdict,omitempty"`
}

// RestartStamp is the exactly-once identity of the restart record
// (#1760): "agentRestarts@unix-at". A climbed count with the same At
// (clock skew) still differs; a reset count (new pod boot) with a
// restart record also differs. Empty when no restart is recorded.
// Shared by the controller's event de-dup and the API watcher's SSE
// emission so the two can never disagree about what "a new restart" is.
func (s *AgentSupervisorStatus) RestartStamp() string {
	if s == nil || s.LastAgentRestart == nil {
		return ""
	}
	at := int64(0)
	if s.LastAgentRestart.At != nil {
		at = s.LastAgentRestart.At.Unix()
	}
	return fmt.Sprintf("%d@%d", s.AgentRestarts, at)
}

// AgentRestartEvent is one recorded agent restart (#1760). Reason is the
// closed reason set shared with the restart-reason marker
// (health_watchdog | health_watchdog_unknown_episode | crash | oom).
// Verdict is the supervisor watchdog's classification of the agent
// process at the restart decision (hung | starved | flat | respawn |
// unknown) — empty when the restart was not watchdog-initiated or was
// uncorroborated. Agent-neutral by construction: no tool names.
type AgentRestartEvent struct {
	Reason    string       `json:"reason,omitempty"`
	Verdict   string       `json:"verdict,omitempty"`
	LastError string       `json:"lastError,omitempty"`
	At        *metav1.Time `json:"at,omitempty"`
}

// WorkspaceStatus defines the observed state of a Workspace.
// Ownership is documented per-field to enforce the single-writer principle
// (US-23.3): each field has exactly one owner, eliminating cross-owner
// optimistic-concurrency conflicts.
type WorkspaceStatus struct {
	// Controller-owned: written by the controller's reconcile loop only.
	Phase              WorkspacePhase       `json:"phase,omitempty"`
	PVCName            string               `json:"pvcName,omitempty"`
	ActiveSessions     int32                `json:"activeSessions,omitempty"`
	SuspendedAt        *metav1.Time         `json:"suspendedAt,omitempty"`
	Conditions         []WorkspaceCondition `json:"conditions,omitempty"`
	Message            string               `json:"message,omitempty"`
	ObservedGeneration int64                `json:"observedGeneration,omitempty"`

	// FailureReason provides a typed enum for programmatic consumers when
	// Phase == Failed. Operators and frontend can switch on this without
	// parsing free-form Message strings. Empty when not in Failed phase.
	FailureReason FailureReason `json:"failureReason,omitempty"`

	// Pod status fields (absorbed from Sandbox) — controller-owned:
	PodName                   string       `json:"podName,omitempty"`
	PodNamespace              string       `json:"podNamespace,omitempty"`
	PodIP                     string       `json:"podIP,omitempty"`
	ImageTag                  string       `json:"imageTag,omitempty"`
	Endpoint                  string       `json:"endpoint,omitempty"`
	StartTime                 *metav1.Time `json:"startTime,omitempty"`
	RestartCount              int32        `json:"restartCount,omitempty"`
	ConsecutiveFailures       int32        `json:"consecutiveFailures,omitempty"`
	LastFailureClass          string       `json:"lastFailureClass,omitempty"`
	LastFailureAt             *metav1.Time `json:"lastFailureAt,omitempty"`
	NextRetryAt               *metav1.Time `json:"nextRetryAt,omitempty"`
	LastStableAt              *metav1.Time `json:"lastStableAt,omitempty"`
	ControllerRestartCount    int32        `json:"controllerRestartCount,omitempty"`
	ObservedRestartGeneration int64        `json:"observedRestartGeneration,omitempty"`
	CredentialSecretHash      string       `json:"credentialSecretHash,omitempty"`
	LastHealthCheckAt         *metav1.Time `json:"lastHealthCheckAt,omitempty"`
	ConsecutiveHealthFailures int32        `json:"consecutiveHealthFailures,omitempty"`

	// #1746 agentd delivery drift visibility. Controller-owned.
	//
	// AgentdEffectiveDigest is the agentd overlay image digest
	// ("sha256:<64 hex>") the current pod was BUILT with (read from the
	// pod's agentd image-volume reference at build time and on Active
	// observation). Empty while no overlay pod has been built (legacy
	// baked-in mode).
	AgentdEffectiveDigest string `json:"agentdEffectiveDigest,omitempty"`
	// AgentdPendingDigest is the DESIRED agentd digest, recorded
	// whenever it differs from AgentdEffectiveDigest and no immediate
	// roll is converged — under updatePolicy OnRefresh (or a Rolling /
	// forceRoll roll still deferred behind busy sessions). Surfaced by
	// the API as "agentd X pending — applies on next refresh". Cleared
	// when a pod built with the desired digest is observed (converged).
	AgentdPendingDigest string `json:"agentdPendingDigest,omitempty"`

	// AgentdVersion / AgentdCommit / AgentdBuildTime (RC-A, 2026-10-30
	// incident): the RUNNING agentd's self-reported build identity,
	// scraped from /v1/healthz (version / commit_sha / build_time — the
	// same fields the incident required a manual `curl
	// localhost:4098/v1/healthz` to see). Mirrored on every healthy
	// liveness scrape; cleared to empty when the pod is unreachable (a
	// dead pod's build identity is unknown, not carried forward). An
	// older runtime omitting a field keeps the previously mirrored
	// value (mixed-fleet policy). Surfaced by the API's workspace
	// status read so operators see fleet currency without shell access.
	AgentdVersion   string `json:"agentdVersion,omitempty"`
	AgentdCommit    string `json:"agentdCommit,omitempty"`
	AgentdBuildTime string `json:"agentdBuildTime,omitempty"`

	// LastActivityAt is DEPRECATED (US-23.3). The authoritative value is
	// now the metadata annotation llmsafespaces.dev/last-activity-at,
	// written by the API service. This field is retained for backward
	// compatibility during the migration window but is no longer written
	// to by any code path. New readers MUST use GetLastActivityAt().
	LastActivityAt *metav1.Time `json:"lastActivityAt,omitempty"`

	// Agent-reported fields (populated from agentd /v1/statusz scrape) — controller-owned:
	Sessions      []AgentSessionStatus `json:"sessions,omitempty"`
	DiskUsedBytes int64                `json:"diskUsedBytes,omitempty"`
	// DiskTotalBytes is the PVC capacity as reported by the agent on the
	// successful poll that produced DiskUsedBytes (stamped explicitly so
	// the pair is self-describing on the wire).
	DiskTotalBytes int64 `json:"diskTotalBytes,omitempty"`
	// DiskUsedAt (#2291) is the freshness stamp of the disk mirror: the
	// time of the LAST SUCCESSFUL /v1/statusz read that produced
	// DiskUsedBytes/DiskTotalBytes. The controller stamps it on every
	// successful read and — critically — leaves it alone when the poll
	// fails, so a poll that stops completing (the #2291 class: a pod
	// restart whose admin-token drift 401s every scrape) shows up as a
	// mirror whose stamp stops advancing while DiskUsedBytes stays
	// frozen. Consumers of the mirror (the disk-pressure notice
	// injector) bound the reading by age: an older-than-max-age reading
	// fails-safe to NO notice, the same posture as a not-yet-scraped
	// workspace. A stale mirror must never nag.
	DiskUsedAt *metav1.Time `json:"diskUsedAt,omitempty"`
	// StatuszConsecutiveFailures (#2291) counts consecutive failed
	// /v1/statusz polls (transport errors and all-bearer-rejected 401s).
	// Reset to 0 on the next successful poll. Paired with the
	// StatuszPollFailed condition and the workspace_statusz poll-failure
	// metrics it makes auth drift diagnosable instead of silent: the
	// disk mirror freezing was previously indistinguishable from a quiet
	// workspace.
	StatuszConsecutiveFailures int32 `json:"statuszConsecutiveFailures,omitempty"`
	MemoryUsedBytes            int64 `json:"memoryUsedBytes,omitempty"`
	MemoryTotalBytes           int64 `json:"memoryTotalBytes,omitempty"`
	// CpuUsageMicros is cumulative CPU microseconds from cgroup v2 cpu.stat.
	// Stored so enrichAgentStatus can compute delta on the next poll.
	CpuUsageMicros       int64 `json:"cpuUsageMicros,omitempty"`
	CpuLimitMicrosPerSec int64 `json:"cpuLimitMicrosPerSec,omitempty"`
	ContextUsed          int64 `json:"contextUsed"`
	ContextTotal         int64 `json:"contextTotal"`

	// SecretsDelivery (US-70.1, design 0057) is the terminal-verified
	// spawn-env delivery state scraped from agentd's /v1/healthz:
	// spawned_rev (what the agent process actually spawned with) and the
	// degrade reason when delivery is incomplete. Cleared to nil when
	// the pod becomes unreachable (a stale value from a previous pod
	// must not survive); left as-is when a healthy scrape omits the
	// field (mixed-fleet old runtimes never report it — W15).
	SecretsDelivery *SecretsDeliveryStatus `json:"secretsDelivery,omitempty"`

	// AgentSupervisor (#1760) is the supervisor/watchdog restart state
	// scraped from agentd's /v1/healthz supervisor slice: lifetime
	// restart count, the last restart's attribution, and the suppression
	// count. Same lifecycle policy as SecretsDelivery: cleared to nil
	// when the pod is unreachable; preserved when a healthy scrape
	// omits the field (pre-#1760 mixed fleet).
	AgentSupervisor *AgentSupervisorStatus `json:"agentSupervisor,omitempty"`

	// ---- Startup latency measurement anchors (S18.10) ----
	//
	// PendingAt is set by the controller on the first Pending-phase reconcile.
	// The controller prefers the llmsafespaces.dev/requested-at annotation
	// written by the API at POST /workspaces time (so the measurement starts
	// from the user request, not the controller reconcile). Cleared by the
	// controller after WorkspaceCreateDurationSeconds is recorded.
	//
	// Stale-anchor protection: if more than maxStartupAnchorAge elapses
	// between PendingAt and the Active transition (e.g. after a controller
	// restart), the observation is dropped and the field cleared to avoid
	// inflating the histogram with multi-hour values.
	PendingAt *metav1.Time `json:"pendingAt,omitempty"`

	// ResumedAt is set by the controller when the workspace enters Resuming
	// phase. Cleared after WorkspaceResumeDurationSeconds is recorded.
	// Same stale-anchor protection as PendingAt.
	ResumedAt *metav1.Time `json:"resumedAt,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced,shortName=ws
// +kubebuilder:printcolumn:name="Phase",type="string",JSONPath=".status.phase"
// +kubebuilder:printcolumn:name="Runtime",type="string",JSONPath=".spec.runtime"
// +kubebuilder:printcolumn:name="Storage",type="string",JSONPath=".spec.storage.size"
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"

// Workspace is the Schema for the workspaces API.
type Workspace struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   WorkspaceSpec   `json:"spec,omitempty"`
	Status WorkspaceStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// WorkspaceList contains a list of Workspace.
type WorkspaceList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Workspace `json:"items"`
}

// GetLastActivityAt reads the last-activity timestamp from the
// metadata annotation (authoritative) with a fallback to the
// deprecated Status.LastActivityAt field for workspaces created
// before the migration (US-23.3).
func GetLastActivityAt(ws *Workspace) *metav1.Time {
	if ws.Annotations != nil {
		if v, ok := ws.Annotations[AnnotationLastActivityAt]; ok && v != "" {
			if t, err := time.Parse(time.RFC3339, v); err == nil {
				mt := metav1.NewTime(t)
				return &mt
			}
		}
	}
	return ws.Status.LastActivityAt
}

// SetLastActivityAtAnnotation writes the last-activity timestamp into
// the metadata annotation. The caller must ensure the map is initialized
// (use EnsureAnnotations).
func SetLastActivityAtAnnotation(annotations map[string]string, t metav1.Time) {
	annotations[AnnotationLastActivityAt] = t.Format(time.RFC3339)
}
