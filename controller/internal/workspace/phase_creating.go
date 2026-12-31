package workspace

import (
	"context"
	stderrors "errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/lenaxia/llmsafespaces/controller/internal/metrics"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// maxStartupAnchorAge is the upper bound on a valid PendingAt or ResumedAt
// anchor. If more than this has elapsed when the workspace reaches Active
// (e.g. after a controller restart that left the anchor in etcd), the
// observation is silently dropped and the anchor cleared. This prevents
// multi-hour spurious values from inflating the histograms.
const maxStartupAnchorAge = 10 * time.Minute

func (r *WorkspaceReconciler) handleCreating(ctx context.Context, workspace *v1.Workspace) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	uid := string(workspace.UID)
	name := podName(workspace.Name, uid)

	// Issue #699: honor Spec.Suspend=true in Creating. Gives operators a
	// per-workspace escape hatch for stuck-Creating workspaces — deletes
	// any existing pod (halting CSI volume retries), parks in Suspended
	// with the PVC retained. Processed before any other logic so the
	// halt is immediate.
	if workspace.Spec.Suspend != nil && *workspace.Spec.Suspend {
		logger.Info("Spec.Suspend=true in Creating; transitioning to Suspended")
		return r.suspendFromPreActive(ctx, workspace)
	}

	// Harness bind-once gate (owner ruling 2026-11-16): a born-unbound
	// workspace never builds a pod — the pod's topology is
	// harness-class, so nothing runs until the bind (first session or
	// PUT /harness) sets spec.harness, whose write re-arms this phase
	// machine via the watch. Defense in depth: reconcileHarnessBinding
	// already steers legacy objects away from this state; only a
	// born-unbound workspace can be parked here.
	if halt, err := r.gateUnboundCreating(ctx, workspace); halt {
		return ctrl.Result{}, err
	}

	// Epic 72 / US-72.3: relay staging pass (nil-config no-op when the
	// deployment flag is off) — before pod build so the handoff Secret is
	// staged by the time a (post-US-72.4) token batch is first requested.
	if err := r.reconcileRelayStaging(ctx, workspace); err != nil {
		logger.Error(err, "relay staging reconcile failed; requeueing")
		return ctrl.Result{Requeue: true}, nil
	}

	// F19: restartGeneration bump bypasses backoff — user wants immediate retry.
	restartGenBumped := false
	if workspace.Spec.RestartGeneration > workspace.Status.ObservedRestartGeneration {
		logger.Info("RestartGeneration bumped in Creating phase; clearing recovery state",
			"gen", workspace.Spec.RestartGeneration)
		clearRecoveryState(workspace)
		// US-24.7 AC 5: restartGeneration bump clears ControllerRestartCount.
		// Worklog 0372 (M7): previously omitted, so a user-initiated retry
		// left stale health-restart state that could re-trip escalation.
		workspace.Status.ControllerRestartCount = 0
		workspace.Status.RestartCount++
		workspace.Status.ObservedRestartGeneration = workspace.Spec.RestartGeneration
		restartGenBumped = true
		// #1505: a suspended-refresh stamps the force marker and resumes
		// through Creating — observed HERE, where there is no pod to
		// recycle (no bypass applies). Clear the marker at the observe
		// site so it never lingers as annotation residue.
		if _, forced := workspace.Annotations[v1.AnnotationForceRecycle]; forced {
			if err := r.clearForceRecycleAnnotation(ctx, workspace); err != nil {
				logger.Error(err, "failed to clear force-recycle annotation; requeueing")
				return ctrl.Result{Requeue: true}, nil
			}
		}
		// Fall through to pod creation below.
	}

	// Check if pod already exists.
	existingPod := &corev1.Pod{}
	err := r.Get(ctx, types.NamespacedName{Name: name, Namespace: workspace.Namespace}, existingPod)
	if err != nil {
		if !errors.IsNotFound(err) {
			return ctrl.Result{}, err
		}
		// Defensive self-heal: ensure the workspace's bcrypt password
		// Secret exists before we build the pod. handlePending also
		// calls this when transitioning Pending -> Creating, but a
		// workspace can land in Creating without going through that
		// path (e.g. when restored from etcd after a controller
		// version that didn't create the Secret, or when an external
		// actor or an earlier controller left phase=Creating with the
		// Secret missing). Without the Secret the pod's pw-secret
		// volume mount fails with FailedMount and the pod is stuck
		// in Init forever. Idempotent: returns nil if Secret already
		// exists.
		if err := r.ensurePasswordSecret(ctx, workspace); err != nil {
			logger.Error(err, "Failed to ensure password secret in Creating phase")
			return ctrl.Result{}, err
		}
		// Epic 35 US-35.1 (F4): ensure per-workspace ServiceAccount here too.
		// handlePending calls this on first creation, but a workspace can
		// land in Creating via the resume path (Suspended → Resuming →
		// Creating) without going through handlePending. If the SA was
		// deleted out-of-band during suspend, the projected token volume
		// would fail to mount → CreateContainerConfigError. Idempotent.
		if err := r.ensureWorkspaceServiceAccount(ctx, workspace); err != nil {
			logger.Error(err, "Failed to ensure workspace ServiceAccount in Creating phase")
			return ctrl.Result{}, err
		}

		// F1/F16: enforce backoff — if NextRetryAt is set and not yet
		// elapsed, requeue without creating a pod.
		if wait := timeUntilNextRetry(workspace); wait > 0 {
			return ctrl.Result{RequeueAfter: wait}, nil
		}
		// Clear NextRetryAt once elapsed (avoid stale value on next cycle).
		workspace.Status.NextRetryAt = nil
		// Ensure per-workspace egress NetworkPolicy BEFORE pod creation
		// (F1.2.4 / G4 part 2). Built from spec.networkAccess.egress;
		// no-op when the field is nil/empty (chart-wide policy applies).
		// Failure is non-fatal: if DNS is flaky we still want the pod
		// to come up; the next reconcile will retry.
		if err := r.ensureWorkspaceEgressNetworkPolicy(ctx, workspace); err != nil {
			logger.Error(err, "Failed to ensure per-workspace egress NetworkPolicy (continuing)")
		}
		// Explicit limits (design NNNN_2026-12-27_explicit-workspace-limits
		// §3): never build a pod from a CR the one-time legacy-limits
		// backfill has not reached yet — it would run at limit == request
		// instead of the limit it ran with before. Backfill it inline and
		// rebuild from the migrated CR on the requeue.
		if requeue, err := r.backfillLegacyLimitsInline(ctx, workspace); err != nil {
			return ctrl.Result{}, err
		} else if requeue {
			return ctrl.Result{Requeue: true}, nil
		}
		// Pod doesn't exist — create it.
		pod, buildErr := r.buildPod(ctx, workspace)
		if buildErr != nil {
			// 2026-12-27 57d76dfa: a DETERMINISTIC configuration error
			// (the controller cannot build this harness) is surfaced
			// and parked — never enterRecovery, whose 5-minute retries
			// can never succeed and whose RecoveryExhausted hid the
			// reason. A spec change or a controller restart (a config
			// change requires one) reconciles again.
			if stderrors.Is(buildErr, errPVCNameUnset) {
				return r.recordVolumeNotProvisioned(ctx, workspace)
			}
			var cfgErr *podBuildConfigError
			if stderrors.As(buildErr, &cfgErr) {
				// restartGenBumped: the bump's status fields (observed
				// generation, counters) are in-memory only and must land.
				return r.recordPodBuildFailed(ctx, workspace, buildErr, restartGenBumped)
			}
			logger.Error(buildErr, "Failed to build pod")
			return r.enterRecovery(ctx, workspace, FailureClassConfiguration)
		}
		if err := controllerutil.SetControllerReference(workspace, pod, r.Scheme); err != nil {
			return ctrl.Result{}, err
		}
		if err := r.Create(ctx, pod); err != nil {
			if errors.IsAlreadyExists(err) {
				return ctrl.Result{RequeueAfter: 3 * time.Second}, nil
			}
			if isPodAdmissionRefusal(err) {
				// The apiserver REFUSED the pod (LimitRange max, quota,
				// a policy webhook): a spec/cluster mismatch no retry
				// fixes by itself. Surface the apiserver's own words on
				// the workspace (the API's create-wait returns them) and
				// back off instead of hot-looping the same refusal.
				return r.recordPodCreateRefused(ctx, workspace, err)
			}
			return ctrl.Result{}, err
		}
		r.clearPodCreateFailed(workspace)
		r.clearPodBuildFailed(workspace)
		r.clearVolumeNotProvisioned(workspace)
		workspace.Status.PodName = pod.Name
		workspace.Status.PodNamespace = pod.Namespace
		// #1746: the build applied the currently desired agentd digest —
		// stamp effective/pending before the status write below lands.
		r.recordAgentdDigestOnBuild(workspace, pod)
		if err := r.Status().Update(ctx, workspace); err != nil {
			recordStatusUpdateConflictOnError("handleCreating_pod_built", err)
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: requeueCreating}, nil
	}

	// Pod exists — check if running.

	// US-23.1: A pod with DeletionTimestamp set is being terminated (e.g.,
	// the controller itself just deleted it via checkAgentHealth). Its
	// Status.Phase is unreliable during this window — a SIGKILLed container
	// makes the pod briefly observable as Failed. Wait for it to finish
	// terminating rather than misclassifying it as a genuine failure.
	if isPodTerminating(existingPod) {
		logger.V(1).Info("Pod is terminating; waiting for reaping", "pod", existingPod.Name)
		return ctrl.Result{RequeueAfter: requeueCreating}, nil
	}

	// #935 Gap 3: a restartGeneration bump in Creating deletes the existing
	// pod so the create branch below rebuilds from the CURRENT spec
	// (including re-resolving spec.runtime for non-pinned refs) — parity
	// with handleActive's bump path. Without this, RestartWorkspace and
	// RefreshWorkspaceCompute (whose contract promises a pod rebuild) were
	// silent no-ops in the one phase where workspaces get stuck: the bump
	// cleared counters while the existing — possibly crash-looping — pod
	// was left alone, and the create branch never ran because the pod
	// existed. This is the operator escape hatch of last resort for any
	// future unknown-poison scenario.
	if restartGenBumped {
		logger.Info("RestartGeneration bumped in Creating; deleting pod for rebuild",
			"pod", existingPod.Name)
		r.deletePodByName(ctx, existingPod.Name, existingPod.Namespace)
		if err := r.Status().Update(ctx, workspace); err != nil {
			recordStatusUpdateConflictOnError("handleCreating_gen_bump_rebuild", err)
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: requeueCreating}, nil
	}

	if existingPod.Status.Phase == corev1.PodRunning && existingPod.Status.PodIP != "" && allContainersReady(existingPod) {
		now := metav1.Now()

		// Record startup latency metrics and clear anchors.
		recordStartupMetrics(workspace, existingPod)

		workspacePhaseTransitions.WithLabelValues(string(workspace.Status.Phase), string(v1.WorkspacePhaseActive)).Inc()
		// Increment active workspace gauge.
		runtime := workspace.Spec.Runtime
		secLevel := string(workspace.Spec.SecurityLevel)
		metrics.WorkspacesRunning.WithLabelValues(runtime, secLevel).Inc()
		metrics.WorkspacesCreatedTotal.WithLabelValues(runtime, secLevel).Inc()
		// If the workspace had prior failures, this Creating→Active transition is a recovery success.
		if workspace.Status.ConsecutiveFailures > 0 {
			metrics.WorkspaceRecoverySuccessTotal.WithLabelValues(workspace.Status.LastFailureClass).Inc()
			metrics.WorkspacesInRecovery.Dec()
			// US-24.11: observe recovery duration (enterRecovery → Active).
			if workspace.Status.LastFailureAt != nil {
				recoveryDuration := time.Since(workspace.Status.LastFailureAt.Time)
				metrics.WorkspaceRecoveryDurationSeconds.WithLabelValues(workspace.Status.LastFailureClass).Observe(recoveryDuration.Seconds())
			}
			// US-24.7: clear controller restart count on successful recovery.
			workspace.Status.ControllerRestartCount = 0
		}
		// A pod that reached Running+Ready passed its platform boot
		// phase — this transition's status write is what persists it.
		r.markBootReady(existingPod, workspace)
		// The build write's False flip may have conflicted; the pod
		// mounts its PVC, so never promote with VolumeNotProvisioned=True.
		r.clearVolumeNotProvisioned(workspace)
		workspace.Status.Phase = v1.WorkspacePhaseActive
		workspace.Status.PodName = existingPod.Name
		workspace.Status.PodNamespace = existingPod.Namespace
		workspace.Status.PodIP = existingPod.Status.PodIP
		workspace.Status.ImageTag = imageTagFromPod(existingPod)
		workspace.Status.Endpoint = fmt.Sprintf("http://%s:4096", existingPod.Status.PodIP)
		workspace.Status.StartTime = &now
		workspace.Status.Message = ""
		if err := r.Status().Update(ctx, workspace); err != nil {
			recordStatusUpdateConflictOnError("handleCreating_active", err)
			metrics.WorkspacesRunning.WithLabelValues(runtime, secLevel).Dec()
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, nil
	}

	if existingPod.Status.Phase == corev1.PodFailed {
		// F49: delete the failed pod BEFORE setting recovery state
		// to prevent re-observing the same Failed pod on next reconcile.
		obs := observePod(existingPod)
		class := classifyFailure(obs)
		r.deletePodByName(ctx, existingPod.Name, existingPod.Namespace)
		return r.enterRecovery(ctx, workspace, class)
	}

	// FN3: Pod stuck in Pending → recovery.
	if existingPod.Status.Phase == corev1.PodPending {
		obs := observePod(existingPod)

		// FN3a: Unschedulable — scheduler cannot place the pod. Only after
		// 5 minutes (give the scheduler time to find a node).
		if obs.Unschedulable && !existingPod.CreationTimestamp.IsZero() &&
			time.Since(existingPod.CreationTimestamp.Time) > 5*time.Minute {
			logger.Info("Pod unschedulable for >5min; entering recovery", "pod", existingPod.Name)
			r.deletePodByName(ctx, existingPod.Name, existingPod.Namespace)
			return r.enterRecovery(ctx, workspace, FailureClassInfrastructure)
		}

		// FN3b: Scheduled but stuck — kubelet never made progress on any
		// container. Catches node-level volume-mount deadlocks (stale CSI
		// mounts, dead CSI plugins, kubelet volume queue saturation,
		// FailedMount on an I/O-erroring CSI device) that block container
		// creation. The signal is "no init or main container has ever been
		// launched by the kubelet" — reliably detectable via container
		// state. A FailedMount pod has non-zero container status entries
		// (each in pure Waiting), which a naive "len(status)==0" check
		// misses; see issue #699 for the prod incident that motivated this.
		if obs.Scheduled &&
			noContainerHasEverStarted(existingPod) &&
			!existingPod.CreationTimestamp.IsZero() &&
			time.Since(existingPod.CreationTimestamp.Time) > stuckScheduledPendingTimeout {
			logger.Info("Pod scheduled but no container has ever started; entering recovery",
				"pod", existingPod.Name,
				"age", time.Since(existingPod.CreationTimestamp.Time).Round(time.Second))
			r.deletePodByName(ctx, existingPod.Name, existingPod.Namespace)
			return r.enterRecovery(ctx, workspace, FailureClassInfrastructure)
		}
	}

	// #863: agentd integrity check in Creating as well — a bad pin at
	// first boot or resume exits 81/82 before the container is ever
	// Ready, so the Running-ready branch above never fires and the
	// fall-through 2s requeue below would spin forever without surfacing
	// anything. Same semantics as the handleActive call site; the
	// condition/event/metric fire once per failure episode.
	if r.detectAgentdVerificationFailure(ctx, workspace, existingPod) {
		if err := r.Status().Update(ctx, workspace); err != nil {
			recordStatusUpdateConflictOnError("handleCreating_agentd_verify", err)
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: agentdVerifyFailureRequeue}, nil
	}

	// Design 0053 §4.2: opencode integrity check in Creating as well —
	// same first-boot/resume rationale as the agentd detector above (a
	// bad pin exits 83/84 before the container is ever Ready). Exit
	// codes are disjoint from agentd's, so attribution stays clean on a
	// dual-overlay pod.
	if r.detectOpencodeVerificationFailure(ctx, workspace, existingPod) {
		if err := r.Status().Update(ctx, workspace); err != nil {
			recordStatusUpdateConflictOnError("handleCreating_opencode_verify", err)
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: opencodeVerifyFailureRequeue}, nil
	}

	// Second-harness pi overlay: same first-boot/resume rationale; exit
	// 85/86 fires before the container is ever Ready and is disjoint
	// from agentd's 81/82 and opencode's 83/84.
	if r.detectPiVerificationFailure(ctx, workspace, existingPod) {
		if err := r.Status().Update(ctx, workspace); err != nil {
			recordStatusUpdateConflictOnError("handleCreating_pi_verify", err)
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: piVerifyFailureRequeue}, nil
	}

	// Design 0051 sidecar migration step 1: platform boot-phase failure
	// visibility. A crash-looping platform container (init-fs/bootstrap/
	// materialize/sidecar boot) never becomes Ready — surface the reason
	// on the Workspace instead of an eternal Creating, and skip crashloop
	// recovery (pod deletion cannot fix a platform bug).
	if r.detectPlatformBootFailure(ctx, workspace, existingPod) {
		if err := r.Status().Update(ctx, workspace); err != nil {
			recordStatusUpdateConflictOnError("handleCreating_platform_boot", err)
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: agentdVerifyFailureRequeue}, nil
	}
	r.markBootReady(existingPod, workspace)

	// #935 Gap 1 (FN3c): init-container crashloop recovery. An init
	// container that runs and crash-loops leaves the pod Pending with
	// Waiting/CrashLoopBackOff — matching NONE of the branches above
	// (PodFailed never happens for CrashLoopBackOff pods; FN3b requires
	// that no container ever started, and a crashing init HAS started),
	// so the fall-through used to be a silent 2s hot-requeue: no event,
	// no condition, no backoff, indefinitely (the 8- and 12-day wedges).
	// handleActive already recovers this exact signal; this is the
	// missing Creating call site. Deliberately placed AFTER the agentd
	// verify and platform-boot detectors: those failures are surfaced,
	// not recovered (deleting the pod cannot fix a platform bug); this
	// path catches everything else — with the #935 overlay fix, pod
	// recreation re-pulls current agentd, so recreation heals exactly
	// this incident class. Generic classification, no exit-code
	// special-casing.
	if existingPod.Status.Phase == corev1.PodPending &&
		initContainerCrashLooping(existingPod) &&
		!existingPod.CreationTimestamp.IsZero() &&
		time.Since(existingPod.CreationTimestamp.Time) > stuckScheduledPendingTimeout {
		logger.Info("Init container crash-looping beyond timeout; entering recovery",
			"pod", existingPod.Name,
			"age", time.Since(existingPod.CreationTimestamp.Time).Round(time.Second))
		r.deletePodByName(ctx, existingPod.Name, existingPod.Namespace)
		return r.enterRecovery(ctx, workspace, FailureClassProcess)
	}

	// FN3d (WorkspaceLifecycle model, CreateResolves counterexample): the
	// MAIN-container twin of FN3c. With RestartPolicy Always a crash-looping
	// user-plane container leaves the pod phase Running but never Ready, so
	// none of the branches above match: not the Ready promotion, not
	// PodFailed, not the Pending timeouts, not FN3c (inits only), not the
	// platform detectors (platform containers only). handleActive's
	// crashloop branch funnels such a pod back here via enterRecovery
	// WITHOUT deleting it, and a first-boot crash lands here directly —
	// either way the fall-through was a silent eternal Creating with
	// ConsecutiveFailures stuck below the exhaustion threshold (no
	// condition, no event). Same timeout and class as FN3c; recreation is
	// the remedy and the recovery counters make a deterministic crash
	// surface as RecoveryExhausted.
	if mainContainerCrashLooping(existingPod) &&
		!existingPod.CreationTimestamp.IsZero() &&
		time.Since(existingPod.CreationTimestamp.Time) > stuckScheduledPendingTimeout {
		logger.Info("Main container crash-looping beyond timeout; entering recovery",
			"pod", existingPod.Name,
			"age", time.Since(existingPod.CreationTimestamp.Time).Round(time.Second))
		r.deletePodByName(ctx, existingPod.Name, existingPod.Namespace)
		return r.enterRecovery(ctx, workspace, FailureClassProcess)
	}

	// Persist any status changes (e.g. ObservedRestartGeneration bump) that
	// were applied above but didn't fall into a branch that already calls
	// Status().Update. Without this, the in-memory status is lost on the next
	// reconcile — the controller re-reads the stale etcd value, detects the
	// restartGeneration bump again, and enters a hot reconcile loop that logs
	// every requeueCreating interval and burns API-server read traffic.
	if restartGenBumped {
		if err := r.Status().Update(ctx, workspace); err != nil {
			recordStatusUpdateConflictOnError("handleCreating_gen_bump_persist", err)
			return ctrl.Result{}, err
		}
	}

	return ctrl.Result{RequeueAfter: requeueCreating}, nil
}

// initContainerCrashLooping reports whether any init container is
// currently waiting in CrashLoopBackOff — it has run and crashed
// repeatedly (kubelet backs off between restarts). The incident signal
// for #935 FN3c.
func initContainerCrashLooping(pod *corev1.Pod) bool {
	for i := range pod.Status.InitContainerStatuses {
		if w := pod.Status.InitContainerStatuses[i].State.Waiting; w != nil && w.Reason == "CrashLoopBackOff" {
			return true
		}
	}
	return false
}

// mainContainerCrashLooping reports whether a non-platform main container
// is currently waiting in CrashLoopBackOff (FN3d). Platform boot
// containers are excluded: their failures are surfaced by
// detectPlatformBootFailure, never recovered.
func mainContainerCrashLooping(pod *corev1.Pod) bool {
	for i := range pod.Status.ContainerStatuses {
		cs := &pod.Status.ContainerStatuses[i]
		if platformBootContainer(cs.Name) {
			continue
		}
		if w := cs.State.Waiting; w != nil && w.Reason == "CrashLoopBackOff" {
			return true
		}
	}
	return false
}

// recordStartupMetrics fires once when a workspace pod first reaches Running.
// It records create or resume latency from the appropriate anchor, measures
// workspace-setup init container duration, and clears both anchors so they
// are not double-counted on the next reconcile.
//
// Stale-anchor protection: anchors older than maxStartupAnchorAge are silently
// dropped (not observed) to prevent controller-restart artifacts from inflating
// the histograms with multi-hour values.
func recordStartupMetrics(workspace *v1.Workspace, pod *corev1.Pod) {
	recordStartupMetricsInto(workspace, pod,
		metrics.WorkspaceCreateDurationSeconds,
		metrics.WorkspaceResumeDurationSeconds,
		metrics.WorkspaceInitContainerDurationSeconds,
	)
}

// recordStartupMetricsInto is the testable core of recordStartupMetrics.
// Callers inject metric objects so tests can use fresh, isolated instances.
func recordStartupMetricsInto(
	workspace *v1.Workspace,
	pod *corev1.Pod,
	createHist *prometheus.HistogramVec,
	resumeHist *prometheus.HistogramVec,
	initHist prometheus.Histogram,
) {
	// ---- init container duration ----
	if d := initContainerDuration(pod, "workspace-setup"); d > 0 {
		initHist.Observe(d.Seconds())
	}

	// ---- create vs resume path ----
	switch {
	case workspace.Status.ResumedAt != nil:
		// Resume path: anchor was set by handleResuming.
		elapsed := time.Since(workspace.Status.ResumedAt.Time)
		if elapsed <= maxStartupAnchorAge {
			resumeType := "subsequent_resume"
			if workspace.Status.RestartCount == 0 {
				resumeType = "first_resume"
			}
			resumeHist.WithLabelValues(resumeType).Observe(elapsed.Seconds())
		}
		// Clear both anchors: if PendingAt is also set (unexpected state),
		// clearing it here prevents a spurious create observation on the
		// next reconcile.
		workspace.Status.ResumedAt = nil
		workspace.Status.PendingAt = nil

	case workspace.Status.PendingAt != nil:
		// Create path: anchor was set by handlePending.
		elapsed := time.Since(workspace.Status.PendingAt.Time)
		if elapsed <= maxStartupAnchorAge {
			hasPackages := strconv.FormatBool(len(workspace.Spec.Packages) > 0)
			hasInit := strconv.FormatBool(workspace.Spec.InitScript != "")
			createHist.WithLabelValues(hasPackages, hasInit).Observe(elapsed.Seconds())
		}
		workspace.Status.PendingAt = nil
	}
}

// initContainerDuration returns the wall-clock duration of the named init
// container, derived from its StartedAt / FinishedAt timestamps. Returns 0
// if the container did not run or timestamps are unavailable.
func initContainerDuration(pod *corev1.Pod, name string) time.Duration {
	if pod == nil {
		return 0
	}
	for _, cs := range pod.Status.InitContainerStatuses {
		if cs.Name != name {
			continue
		}
		t := cs.State.Terminated
		if t == nil {
			return 0
		}
		if t.StartedAt.IsZero() || t.FinishedAt.IsZero() {
			return 0
		}
		d := t.FinishedAt.Sub(t.StartedAt.Time)
		if d < 0 {
			return 0
		}
		return d
	}
	return 0
}

// podCreateRefusedRequeue paces re-attempts after an admission refusal
// (the spec or the namespace policy must change first; a var for tests).
var podCreateRefusedRequeue = 30 * time.Second

// podCreateFailedMessageMax bounds the persisted apiserver message.
const podCreateFailedMessageMax = 1024

// isPodAdmissionRefusal reports whether a pod create failed because the
// apiserver refused the object (admission/validation), as opposed to a
// transient transport or conflict error.
func isPodAdmissionRefusal(err error) bool {
	return errors.IsForbidden(err) || errors.IsInvalid(err) || errors.IsBadRequest(err)
}

// recordPodCreateRefused persists the PodCreateFailed condition with the
// apiserver's message (2026-12-27 e845e1d1: "maximum cpu usage per
// Container is 2, but limit is 4" reached nobody — the UI showed
// "Creating" and the API a generic workspace_timeout).
func (r *WorkspaceReconciler) recordPodCreateRefused(ctx context.Context, ws *v1.Workspace, cause error) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	msg := cause.Error()
	if len(msg) > podCreateFailedMessageMax {
		msg = msg[:podCreateFailedMessageMax]
	}
	reason := string(errors.ReasonForError(cause))
	if reason == "" {
		reason = "AdmissionRejected"
	}
	// Parked-state discipline (harness_binding.go): a refusal already on
	// status writes nothing. Every Update bumps resourceVersion and fires a
	// watch event, and the For(&Workspace{}) watch has no predicate, so an
	// identical write re-enqueued at once and RequeueAfter never governed.
	statusMsg := "pod creation refused: " + msg
	// The pod BUILT, so a standing PodBuildFailed is stale: clear it, and
	// let that change force the write below.
	buildCleared := r.clearPodBuildFailed(ws)
	for _, c := range ws.Status.Conditions {
		if !buildCleared && c.Type == v1.WorkspaceConditionPodCreateFailed && c.Status == "True" && c.Reason == reason && c.Message == msg && ws.Status.Message == statusMsg {
			return ctrl.Result{RequeueAfter: podCreateRefusedRequeue}, nil
		}
	}
	logger.Info("Workspace pod refused by the apiserver; surfacing on status", "reason", reason, "message", msg)
	r.setCondition(ws, v1.WorkspaceConditionPodCreateFailed, "True", reason, msg)
	ws.Status.Message = statusMsg
	if err := r.Status().Update(ctx, ws); err != nil {
		recordStatusUpdateConflictOnError("handleCreating_pod_create_refused", err)
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: podCreateRefusedRequeue}, nil
}

// clearPodCreateFailed flips a True PodCreateFailed condition to False on
// the in-memory object (persisted by the caller's status write) and drops
// the refusal status message.
func (r *WorkspaceReconciler) clearPodCreateFailed(ws *v1.Workspace) {
	for i := range ws.Status.Conditions {
		c := &ws.Status.Conditions[i]
		if c.Type == v1.WorkspaceConditionPodCreateFailed && c.Status == "True" {
			r.setCondition(ws, v1.WorkspaceConditionPodCreateFailed, "False", "PodCreated", "workspace pod created")
			if strings.HasPrefix(ws.Status.Message, "pod creation refused: ") {
				ws.Status.Message = ""
			}
			return
		}
	}
}

// podBuildFailedStatusPrefix leads Status.Message for a recorded
// PodBuildFailed (clearPodBuildFailed keys on it).
const podBuildFailedStatusPrefix = "pod build failed: "

// recordPodBuildFailed surfaces a deterministic pod-build configuration
// error (podBuildConfigError) on the workspace — PodBuildFailed=True,
// Reason ConfigurationError, the error verbatim (bounded) — and PARKS:
// no enterRecovery, no RequeueAfter. Retrying cannot help until the spec
// changes (a watch event) or the controller restarts with a different
// configuration (2026-12-27 57d76dfa: a pi workspace on a sidecar-off
// controller hit RecoveryExhausted and retried every 5 minutes forever,
// while the API answered every session with workspace_timeout).
//
// A workspace already in recovery from the pre-fix behavior converges
// here too: its recovery state is cleared on the first pass, so it stops
// cycling.
//
// Parked-state discipline (recordPodCreateRefused): an identical
// standing record writes nothing (unless statusDirty: the caller changed
// other status fields in memory that must persist) — every status Update fires a watch
// event and the Workspace watch has no predicate, so an unchanged write
// would hot-loop.
func (r *WorkspaceReconciler) recordPodBuildFailed(ctx context.Context, ws *v1.Workspace, cause error, statusDirty bool) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	msg := cause.Error()
	if len(msg) > podCreateFailedMessageMax {
		msg = msg[:podCreateFailedMessageMax]
	}
	statusMsg := podBuildFailedStatusPrefix + msg
	inRecovery := ws.Status.ConsecutiveFailures > 0 || ws.Status.LastFailureClass != "" || hasCondition(ws, v1.WorkspaceConditionRecoveryExhausted)
	if !statusDirty && !inRecovery && ws.Status.Message == statusMsg {
		for _, c := range ws.Status.Conditions {
			if c.Type == v1.WorkspaceConditionPodBuildFailed && c.Status == "True" && c.Reason == v1.ReasonPodBuildConfigurationError && c.Message == msg {
				return ctrl.Result{}, nil
			}
		}
	}
	logger.Info("Workspace pod cannot be built with this controller's configuration; surfacing on status and parking (no retry until the spec or controller configuration changes)", "message", msg)
	r.setCondition(ws, v1.WorkspaceConditionPodBuildFailed, "True", v1.ReasonPodBuildConfigurationError, msg)
	ws.Status.Message = statusMsg
	endsRecoveryEpisode := ws.Status.ConsecutiveFailures > 0
	clearRecoveryState(ws)
	if err := r.Status().Update(ctx, ws); err != nil {
		recordStatusUpdateConflictOnError("handleCreating_pod_build_failed", err)
		return ctrl.Result{}, err
	}
	if endsRecoveryEpisode {
		// The recovery episode ends here (parked, not recovering): keep
		// the in-recovery gauge balanced with enterRecovery's Inc. AFTER
		// the write (enterRecovery's own ordering): a conflicted write
		// re-reads ConsecutiveFailures > 0 next pass and must not Dec twice.
		metrics.WorkspacesInRecovery.Dec()
	}
	if r.Recorder != nil {
		r.Recorder.Eventf(ws, corev1.EventTypeWarning, string(v1.ReasonPodBuildConfigurationError), "%s", msg)
	}
	return ctrl.Result{}, nil
}

// clearPodBuildFailed flips a True PodBuildFailed condition to False on
// the in-memory object (persisted by the caller's status write) and drops
// the build-failure status message. Reports whether it changed anything.
func (r *WorkspaceReconciler) clearPodBuildFailed(ws *v1.Workspace) bool {
	for i := range ws.Status.Conditions {
		c := &ws.Status.Conditions[i]
		if c.Type == v1.WorkspaceConditionPodBuildFailed && c.Status == "True" {
			r.setCondition(ws, v1.WorkspaceConditionPodBuildFailed, "False", "PodBuilt", "workspace pod built")
			if strings.HasPrefix(ws.Status.Message, podBuildFailedStatusPrefix) {
				ws.Status.Message = ""
			}
			return true
		}
	}
	return false
}

// recordVolumeNotProvisioned handles buildPod's errPVCNameUnset (finding
// L7): the workspace reached Creating with no PVC recorded — e.g.
// suspended in Pending before the PVC step, or restored from a status
// that lost the PVC name. Building would mount claimName "", which the
// apiserver refuses forever. Surface VolumeNotProvisioned=True and send
// the workspace back to Pending, whose ensurePVC converges the PVC (an
// existing PVC is adopted, a missing one created) before Creating runs
// again. Status fields the caller changed in memory (the restart
// generation bookkeeping) ride the same write.
func (r *WorkspaceReconciler) recordVolumeNotProvisioned(ctx context.Context, ws *v1.Workspace) (ctrl.Result, error) {
	log.FromContext(ctx).Info("Workspace has no PVC recorded; refusing to build a pod with an empty claimName and returning to Pending to provision it")
	r.setCondition(ws, v1.WorkspaceConditionVolumeNotProvisioned, "True", v1.ReasonPVCNameUnset, errPVCNameUnset.Error())
	workspacePhaseTransitions.WithLabelValues(string(v1.WorkspacePhaseCreating), string(v1.WorkspacePhasePending)).Inc()
	ws.Status.Phase = v1.WorkspacePhasePending
	if err := r.Status().Update(ctx, ws); err != nil {
		recordStatusUpdateConflictOnError("handleCreating_volume_not_provisioned", err)
		return ctrl.Result{}, err
	}
	return ctrl.Result{Requeue: true}, nil
}

// clearVolumeNotProvisioned flips a True VolumeNotProvisioned condition to
// False on the in-memory object (persisted by the caller's status write).
func (r *WorkspaceReconciler) clearVolumeNotProvisioned(ws *v1.Workspace) {
	for _, c := range ws.Status.Conditions {
		if c.Type == v1.WorkspaceConditionVolumeNotProvisioned && c.Status == "True" {
			r.setCondition(ws, v1.WorkspaceConditionVolumeNotProvisioned, "False", "PodBuilt", "workspace pod built with its PVC")
			return
		}
	}
}

// hasCondition reports whether ws carries a condition of condType.
func hasCondition(ws *v1.Workspace, condType v1.WorkspaceConditionType) bool {
	for _, c := range ws.Status.Conditions {
		if c.Type == condType {
			return true
		}
	}
	return false
}
