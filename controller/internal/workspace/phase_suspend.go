package workspace

import (
	"context"
	"time"

	"github.com/lenaxia/llmsafespaces/controller/internal/metrics"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/log"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// suspendFromPreActive honors a Spec.Suspend=true request on a workspace in
// the Pending or Creating phase. These phases have no running agent to drain,
// so they bypass the Suspending phase and transition directly to Suspended.
// The PVC (if any) is retained; any existing pod is deleted to halt CSI
// volume retries (the data-loss amplifier documented in issue #699).
//
// Unlike handleSuspending, this path does NOT decrement WorkspacesRunning —
// that gauge is only incremented on the Creating→Active transition, so a
// pre-Active workspace has never incremented it.
//
// Ordering follows clearSuspendRequest's contract: Status().Update commits
// the phase transition first, then clearSuspendRequest clears the spec
// field using a fresh fetch (so the stale resourceVersion from the status
// write does not cause a 409 on the spec write).
func (r *WorkspaceReconciler) suspendFromPreActive(ctx context.Context, workspace *v1.Workspace) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	// Delete any existing pod. In Creating this detaches the volume and
	// halts kubelet's NodeStageVolume retries (and CSI's mkfs retries on
	// the PVC). In Pending there is typically no pod; the delete is a
	// no-op. Computes the pod name from workspace name + UID rather than
	// trusting Status.PodName, which may not be set yet or may be stale
	// (same convention as handleSuspending).
	name := podName(workspace.Name, string(workspace.UID))
	r.deletePodByName(ctx, name, workspace.Namespace)

	// RC-A review r2: the skew gauge series dies with the pod — same
	// rule as handleSuspending. This path usually runs before any pod
	// was ever scraped (Pending/Creating), but a workspace that was
	// Active (gauge set), recycled to Creating (password-secret heal,
	// restart-generation, arch drift), and suspended from there parks
	// Suspended indefinitely — the old pod's verdict must not linger.
	r.clearAgentdSkewGauge(workspace)
	// #2291: the poll-failure gauge dies with the pod too —
	// its mirror-frozen alert must not outlive the workspace's pod.
	r.clearStatuszPollGauge(workspace)

	// US-24.8 F22 parity: suspend clears recovery state for a fresh start
	// on resume — including the derived RecoveryExhausted condition
	// (#760): it must not outlive the counters it is derived from.
	wasInRecovery := workspace.Status.ConsecutiveFailures > 0
	if wasInRecovery {
		metrics.WorkspacesInRecovery.Dec()
	}

	now := metav1.Now()
	priorPhase := workspace.Status.Phase
	workspacePhaseTransitions.WithLabelValues(string(priorPhase), string(v1.WorkspacePhaseSuspended)).Inc()
	workspace.Status.Phase = v1.WorkspacePhaseSuspended
	workspace.Status.PodName = ""
	workspace.Status.PodNamespace = ""
	workspace.Status.PodIP = ""
	workspace.Status.Endpoint = ""
	workspace.Status.SuspendedAt = &now
	clearRecoveryState(workspace)
	workspace.Status.ControllerRestartCount = 0
	if err := r.Status().Update(ctx, workspace); err != nil {
		recordStatusUpdateConflictOnError("suspendFromPreActive_suspended", err)
		if wasInRecovery {
			metrics.WorkspacesInRecovery.Inc()
		}
		return ctrl.Result{}, err
	}

	logger.Info("Suspended from pre-Active phase via Spec.Suspend request",
		"priorPhase", priorPhase)

	// Acknowledge the suspend request by clearing Spec.Suspend. Must come
	// after the status update (see clearSuspendRequest doc).
	if err := r.clearSuspendRequest(ctx, workspace); err != nil {
		return ctrl.Result{Requeue: true}, nil
	}
	return ctrl.Result{}, nil
}

func (r *WorkspaceReconciler) handleSuspending(ctx context.Context, workspace *v1.Workspace) (ctrl.Result, error) {
	uid := string(workspace.UID)
	name := podName(workspace.Name, uid)

	// #1507: NO busy-session gate on the suspend path. The owner-ruled
	// semantics (incident 2026-09-21, workspace d8bed486: a wedged
	// opencode at 69h CPU kept sessions re-marked busy forever —
	// busySessions flapped 4↔5 with progressAge pinned at 0s, so the
	// #761 deferral never aged toward its 60-minute drainStallBound and
	// Suspending hung for 1h+): suspend
	// is a BOUNDED GRACEFUL termination, not a session-completion wait.
	// The pod deletion below triggers kubelet SIGTERM → agentd's serial
	// shutdown (HTTP drain 25s → bg wait 5s → opencode child
	// SIGTERM→SIGKILL 5s), hard-cut at the pod's
	// terminationGracePeriodSeconds (default 40s,
	// --workspace-termination-grace-seconds). Busy sessions are NOT
	// saved by waiting — the pod is deleted either way and the PVC is
	// retained; the only question is whether in-flight turns get the
	// grace window, and they do. Waiting provided no value and unbounded
	// the latency.

	r.deletePodByName(ctx, name, workspace.Namespace)

	// RC-A review r1: the skew gauge series dies with the pod — a
	// suspended workspace rebuilds with the CURRENT agentd digest at
	// resume (converges by construction), so its stale verdict is
	// meaningless while suspended and must not hold the alert.
	r.clearAgentdSkewGauge(workspace)
	// #2291: the poll-failure gauge dies with the pod too —
	// its mirror-frozen alert must not outlive the workspace's pod.
	r.clearStatuszPollGauge(workspace)

	// US-24.8 F22: suspend clears recovery state for a fresh start on
	// resume — including the derived RecoveryExhausted condition (#760).
	wasInRecovery := workspace.Status.ConsecutiveFailures > 0
	if wasInRecovery {
		metrics.WorkspacesInRecovery.Dec()
	}

	now := metav1.Now()
	workspacePhaseTransitions.WithLabelValues(string(v1.WorkspacePhaseSuspending), string(v1.WorkspacePhaseSuspended)).Inc()
	runtime := workspace.Spec.Runtime
	secLevel := string(workspace.Spec.SecurityLevel)
	metrics.WorkspacesRunning.WithLabelValues(runtime, secLevel).Dec()
	workspace.Status.Phase = v1.WorkspacePhaseSuspended
	workspace.Status.PodName = ""
	workspace.Status.PodNamespace = ""
	workspace.Status.PodIP = ""
	workspace.Status.Endpoint = ""
	workspace.Status.SuspendedAt = &now
	clearRecoveryState(workspace)
	workspace.Status.ControllerRestartCount = 0
	workspace.Status.Sessions = nil
	workspace.Status.ActiveSessions = 0
	if err := r.Status().Update(ctx, workspace); err != nil {
		recordStatusUpdateConflictOnError("handleSuspending_suspended", err)
		metrics.WorkspacesRunning.WithLabelValues(runtime, secLevel).Inc()
		if wasInRecovery {
			metrics.WorkspacesInRecovery.Inc()
		}
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

func (r *WorkspaceReconciler) handleSuspended(ctx context.Context, workspace *v1.Workspace) (ctrl.Result, error) {
	// US-23.3: if the API explicitly set Spec.Suspend=false (pointer
	// non-nil, value false), transition to Resuming and clear the request.
	// The controller MUST clear Spec.Suspend after consuming it, otherwise
	// a stale &false would cause handleSuspended to immediately resume
	// after any controller-initiated suspend (idle/timeout/TTL), creating
	// an infinite suspend/resume loop.
	// A nil pointer means "field not set" or "request already acknowledged"
	// — treat as "no resume requested."
	//
	// Order matters: Status().Update must come FIRST (using the cache's
	// resourceVersion), then clearSuspendRequest fetches its own fresh
	// copy. Reversing them would bump the RV via Update, then the
	// Status().Update would 409 on the stale local RV and the request
	// would be permanently lost on re-reconcile.
	if workspace.Spec.Suspend != nil && !*workspace.Spec.Suspend {
		workspacePhaseTransitions.WithLabelValues(string(v1.WorkspacePhaseSuspended), string(v1.WorkspacePhaseResuming)).Inc()
		workspace.Status.Phase = v1.WorkspacePhaseResuming
		// A resumed workspace is no longer awaiting TTL deletion — strip
		// any deferral surface in the same write (F11).
		clearTTLDeletionDeferral(workspace)
		if err := r.Status().Update(ctx, workspace); err != nil {
			recordStatusUpdateConflictOnError("handleSuspended_resume", err)
			return ctrl.Result{}, err
		}
		if err := r.clearSuspendRequest(ctx, workspace); err != nil {
			return ctrl.Result{Requeue: true}, nil
		}
		return ctrl.Result{}, nil
	}

	if workspace.Spec.TTLSecondsAfterSuspended <= 0 || workspace.Status.SuspendedAt == nil {
		// TTL removed (e.g. an admin zeroed it and applied defaults) while a
		// deletion was deferred: the "deletion deferred" surface would now
		// describe a deletion that will never happen — strip it.
		if clearTTLDeletionDeferral(workspace) {
			if err := r.Status().Update(ctx, workspace); err != nil {
				recordStatusUpdateConflictOnError("handleSuspended_ttl_cleared", err)
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{}, nil
	}
	elapsed := time.Since(workspace.Status.SuspendedAt.Time)
	ttl := time.Duration(workspace.Spec.TTLSecondsAfterSuspended) * time.Second
	if elapsed >= ttl {
		// Settings audit F11: Terminating deletes the PVC — every byte of
		// the workspace. Pending board work targeting the workspace (or an
		// unknown board) holds the deletion back; the deferral is loud
		// (condition + edge-triggered Event) and re-checked periodically.
		if deferred, changed := r.deferTTLDeletionForBoardWork(ctx, workspace); deferred {
			if changed {
				if err := r.Status().Update(ctx, workspace); err != nil {
					recordStatusUpdateConflictOnError("handleSuspended_ttl_deferred", err)
					return ctrl.Result{}, err
				}
			}
			return ctrl.Result{RequeueAfter: ttlBoardDeferRequeue}, nil
		}
		workspacePhaseTransitions.WithLabelValues(string(v1.WorkspacePhaseSuspended), string(v1.WorkspacePhaseTerminating)).Inc()
		workspace.Status.Phase = v1.WorkspacePhaseTerminating
		if err := r.Status().Update(ctx, workspace); err != nil {
			recordStatusUpdateConflictOnError("handleSuspended_ttl_expired", err)
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, nil
	}
	return ctrl.Result{RequeueAfter: ttl - elapsed}, nil
}

func (r *WorkspaceReconciler) handleResuming(ctx context.Context, workspace *v1.Workspace) (ctrl.Result, error) {
	// Ensure password secret exists (may have been cleaned up).
	if err := r.ensurePasswordSecret(ctx, workspace); err != nil {
		return ctrl.Result{}, err
	}
	// US-23.3: LastActivityAt is now written by the API service to the
	// metadata annotation (see ActivateWorkspace). The controller no
	// longer writes LastActivityAt — single-writer principle.
	// Set the resume anchor so handleCreating can measure end-to-end
	// resume latency via WorkspaceResumeDurationSeconds. Stamped once per
	// resume: a PVC convergence below may take several passes.
	stamped := false
	if workspace.Status.ResumedAt == nil || (workspace.Status.SuspendedAt != nil && workspace.Status.ResumedAt.Before(workspace.Status.SuspendedAt)) {
		now := metav1.Now()
		workspace.Status.ResumedAt = &now
		stamped = true
	}
	// Finding L7 (WorkspaceLifecycle.tla): a workspace suspended while
	// Pending, before handlePending created its PVC, has no
	// Status.PVCName. Converge the PVC here — the create path's step —
	// before Creating builds the pod; otherwise buildPod would mount
	// claimName "" and the apiserver refuses the pod on every attempt.
	// The phase stays Resuming until the PVC exists.
	if workspace.Status.PVCName == "" {
		// ResumedAt anchors ensurePVC's Pending timeout; its not-ready
		// branches (an unbound, non-WaitForFirstConsumer PVC) write no
		// status, so persist the fresh stamp first or the anchor is ~now
		// on every pass and the recovery never fires.
		if stamped {
			if err := r.Status().Update(ctx, workspace); err != nil {
				recordStatusUpdateConflictOnError("handleResuming_anchor", err)
				return ctrl.Result{}, err
			}
		}
		if ready, _, res, err := r.ensurePVC(ctx, workspace); !ready {
			return res, err
		}
	}
	workspace.Status.Phase = v1.WorkspacePhaseCreating
	workspace.Status.SuspendedAt = nil
	if err := r.Status().Update(ctx, workspace); err != nil {
		recordStatusUpdateConflictOnError("handleResuming_creating", err)
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}
