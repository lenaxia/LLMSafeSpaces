// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"time"

	"k8s.io/apimachinery/pkg/util/validation"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

const WorkspaceFinalizer = "workspace.llmsafespaces.dev/finalizer"

// bootstrapAudience is the TokenReview audience for the projected SA token
// (Epic 35). Must match the API handler's TokenReview spec and the agentd
// bootstrap subcommand.
const bootstrapAudience = "llmsafespace-api"

// Pod naming: {workspaceName}-{uid[:8]}
const podNameSuffix = 8

// Requeue intervals.
//
// requeueCreating is the safety-net poll cadence during the Creating phase.
// Pod state changes are already delivered via the Owns(Pod) watch
// (SetupWithManager), and PVC Bound transitions are delivered via
// Owns(PersistentVolumeClaim), so this value only governs the worst-case
// gap between watch events. Was 5s historically; lowered to 2s after the
// 2026-06-23 cold-start audit found it was the dominant source of
// pre-PodScheduled latency. Lowering further is unlikely to help — at
// that point we'd be polling faster than kubelet/longhorn report
// progress.
//
// requeueActive is the cadence at which a healthy Active workspace is
// re-reconciled to refresh egress NetworkPolicies, accumulate billing
// metrics, and run health checks. Independent of cold-start latency.
const (
	requeueCreating = 2 * time.Second
	requeueActive   = 15 * time.Second
)

// pendingPhaseTimeout is how long a workspace can stay in Pending before
// entering recovery backoff.
const pendingPhaseTimeout = 5 * time.Minute

// agentdVerifyFailureRequeue (#863): cadence for re-reconciling a workspace
// whose agentd entrypoint verification failed (exit 81/82). Slow on purpose —
// the failure requires operator action (correct the pin or investigate
// tampering); reconciling faster only re-reads the same terminal state.
const agentdVerifyFailureRequeue = 5 * time.Minute

// opencodeVerifyFailureRequeue (design 0053 §4.2): the same cadence for
// opencode verify failures (exit 83/84) — same operator-action-only
// semantics as the agentd constant above.
const opencodeVerifyFailureRequeue = 5 * time.Minute
const piVerifyFailureRequeue = 5 * time.Minute

// stuckScheduledPendingTimeout is how long a pod can remain Pending
// despite being scheduled (PodScheduled=True) before the controller
// declares it stuck and enters recovery. This catches node-level
// volume-mount deadlocks (stale CSI mounts, dead CSI plugins, kubelet
// volume queue saturation) that block container creation without the
// pod ever becoming Unschedulable. The 10-minute window is generous:
// measured workspace startup is ~22s; init containers rarely exceed
// 2 min. A pod that is Pending with zero containers after 10 min has
// a broken node, not a slow startup.
const stuckScheduledPendingTimeout = 10 * time.Minute

// Labels applied to workspace pods.
const (
	LabelApp       = "app"
	LabelComponent = "component"
	LabelWorkspace = "llmsafespaces.dev/workspace"
	LabelRuntime   = "runtime"
	LabelTenant    = "llmsafespaces.dev/tenant"
	// LabelOwnerUser is spec.owner.UserID verbatim — the human owner of
	// the workspace, never the org. It exists because LabelTenant is the
	// OrgID on org-attributed workspaces, so it cannot select "all of one
	// user's workspaces and none of their org members'" (the k8s MCP
	// grant's selector). Derived ONLY from spec.owner (see
	// ownerUserLabelValue); omitted when the ID is not a valid label value.
	LabelOwnerUser = "llmsafespaces.dev/owner-user"

	AppName            = "llmsafespaces"
	ComponentWorkspace = "workspace"
)

// credentialSetupContainerName is the credential-setup init container
// (built in pod_builder.go, mutated for sidecar mode in agentd_sidecar.go).
const credentialSetupContainerName = "credential-setup"

// Password secret naming.
func passwordSecretName(workspaceName string) string {
	return "workspace-pw-" + workspaceName
}

// bootstrapSAName returns the per-workspace ServiceAccount name used for
// secretless credential injection (Epic 35). The SA holds a projected token
// that the init container presents to the API's /internal/v1/pod-bootstrap
// endpoint. Named "workspace-<workspaceName>" so the API can extract the
// workspaceID via strings.TrimPrefix (workspaceIDs are UUIDs — the embedded
// hyphens are safe under TrimPrefix but must never be split on "-").
func bootstrapSAName(workspaceName string) string {
	return "workspace-" + workspaceName
}

// Pod name from workspace name and UID.
func podName(workspaceName string, uid string) string {
	suffix := uid
	if len(suffix) > podNameSuffix {
		suffix = suffix[:podNameSuffix]
	}
	return workspaceName + "-" + suffix
}

// tenantID resolves the tenant identity for a workspace (Epic 51 S51.3).
// Per Design 0031 D4, org members' workspaces are org-attributed.
// tenant_id = Owner.OrgID if set, else Owner.UserID.
func tenantID(owner v1.WorkspaceOwner) string {
	if owner.OrgID != "" {
		return owner.OrgID
	}
	return owner.UserID
}

// ownerUserLabelValue returns the LabelOwnerUser value for a workspace
// owner, or "" when the label must be omitted.
//
// Unlike LabelTenant this deliberately does NOT go through
// sanitizeLabelValue: sanitization is lossy (':' '/' '@' -> '_', keeps the
// LAST 63 chars), so two distinct owner IDs could collide on one value —
// and this label is an authorization selector (the k8s MCP grant). An ID
// that is not already a valid label value (<=63 chars, alphanumeric ends,
// [-_.A-Za-z0-9] between) is omitted, which fails CLOSED: the pod matches
// no owner-user selector. Platform user IDs are 36-char UUIDs
// (users.id varchar(36)), which always qualify.
func ownerUserLabelValue(owner v1.WorkspaceOwner) string {
	if owner.UserID == "" || len(validation.IsValidLabelValue(owner.UserID)) > 0 {
		return ""
	}
	return owner.UserID
}

// ttlBoardDeferRequeue is how often a Suspended workspace whose TTL
// deletion is deferred by pending board work (settings audit F11) re-asks
// the board. The deletion is irreversible and the pod is already gone, so
// there is no cost pressure to poll fast; five minutes bounds how long a
// drained board waits before the deletion proceeds.
const ttlBoardDeferRequeue = 5 * time.Minute
