package workspace

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// Legacy-limits migration (design NNNN_2026-12-27_explicit-workspace-limits §3).
//
// Before explicit workspace limits, the pod builder derived every
// workspace's limit as a hidden 4x of its request whenever the CR had no
// spec.resources.{cpuLimit,memoryLimit} — which was every API-created CR.
// That derivation is gone: the pod builder now reads limits from the CR
// and treats a missing limit as limit == request. Without a migration,
// every pre-existing workspace would SHRINK to Guaranteed QoS (a 4Gi
// workspace from a 16Gi ceiling to 4Gi) on its next restart.
//
// The migration is a ONE-TIME backfill: on the first leader start of a
// controller carrying this code it writes, into every existing Workspace
// CR that lacks a limit, the limit that CR was already running with
// (legacyDerivedLimitFactor x its effective request), clamped to the
// cluster cap (webhooks.maxWorkspace*: caps now bound the EFFECTIVE limit,
// the old derived one escaped them). It then records completion in a
// marker ConfigMap so later starts never re-run it — a kubectl CR created
// after the migration without a limit is NOT treated as legacy; it gets
// the single permanent rule (limit == request).
//
// The migration runs a first pass at leader start, stays open for a settle
// window (an old API replica can still create a limitless CR during the
// Helm rollout), then runs a final pass and writes the marker. Until then,
// the Creating phase backfills any CR that still lacks a limit inline,
// before building its pod (backfillLegacyLimitsInline), so no pod is ever
// built from an un-migrated CR and no start waits for the settle window.
// CRs that carry limits are never touched. This file (and the gate) is deleted once every deployment has
// recorded the marker — it is migration code, not a second limit path.

const (
	// LegacyDefaultCPURequest / LegacyDefaultMemoryRequest are the CRD
	// kubebuilder defaults for spec.resources.{cpu,memory}
	// (helm/crds/workspace.yaml) — the request a CR without one gets.
	LegacyDefaultCPURequest    = "500m"
	LegacyDefaultMemoryRequest = "512Mi"

	// legacyDerivedLimitFactor reproduces the deleted pod-builder burst
	// factor ONLY to compute the limit an existing CR was already running
	// with. Nothing outside this one-time migration uses it.
	legacyDerivedLimitFactor = 4

	// LimitsMigrationConfigMap is the marker ConfigMap (controller
	// namespace) recording that the backfill completed.
	LimitsMigrationConfigMap = "llmsafespaces-controller-migrations"
	// LimitsMigrationKey is the marker's data key.
	LimitsMigrationKey = "explicit-workspace-limits"

	limitsBackfillRetryInterval = 15 * time.Second
	// limitsBackfillSettleWindow outlasts a Helm rollout of the API
	// Deployment (old replicas drain within terminationGracePeriod).
	limitsBackfillSettleWindow = 5 * time.Minute
)

// ResourceCaps are the cluster maxima the controller's webhook enforces
// (--max-workspace-cpu-millicores / --max-workspace-memory-mi; 0 = none).
type ResourceCaps struct {
	MaxCPUMillicores int64
	MaxMemoryMi      int64
}

// LegacyLimitsBackfillConfig wires the migration from SetupControllers.
// The zero value disables it (unit/envtest wiring that never ran the
// legacy derivation): no runnable and no Creating-phase gate.
type LegacyLimitsBackfillConfig struct {
	Enabled bool
	// Namespace holds the marker ConfigMap (the controller's namespace).
	Namespace string
	Caps      ResourceCaps
}

// LegacyLimitsBackfill is the leader-elected manager.Runnable that runs
// the one-time migration.
type LegacyLimitsBackfill struct {
	Client client.Client
	// Reader reads the marker uncached (a cached ConfigMap Get would
	// start a namespace-wide ConfigMap informer the RBAC does not grant).
	Reader    client.Reader
	Namespace string
	Caps      ResourceCaps
	// RetryInterval between passes that hit transient errors (0 = 15s).
	RetryInterval time.Duration
	// SettleWindow is how long the migration stays open after the first
	// complete pass before the final pass + marker (0 = 5m). During a Helm
	// upgrade an old API replica can still create a limitless CR after
	// the first pass; the final pass backfills those stragglers too.
	SettleWindow time.Duration

	// settleWait is a test seam replacing the SettleWindow sleep; it
	// returns false when the context ended.
	settleWait func(ctx context.Context) bool

	done     atomic.Bool
	migrated int
	skipped  int
}

// NeedLeaderElection reports true: only the leader migrates (the leader is also the
// only replica that reconciles, so the gate and the pass share a process).
func (b *LegacyLimitsBackfill) NeedLeaderElection() bool { return true }

// Done reports whether the migration has completed (marker present).
func (b *LegacyLimitsBackfill) Done() bool { return b.done.Load() }

// Start runs the migration: a first pass (retried until free of
// transient failures), the settle window, then a final pass that also
// records the marker. It never returns an error (a Runnable error stops
// the manager); it returns nil when ctx is canceled, leaving the marker
// unwritten so the next leader start reruns the whole migration.
func (b *LegacyLimitsBackfill) Start(ctx context.Context) error {
	logger := log.FromContext(ctx).WithName("legacy-limits-backfill")
	interval := b.RetryInterval
	if interval <= 0 {
		interval = limitsBackfillRetryInterval
	}
	sleep := func(d time.Duration) bool {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(d):
			return true
		}
	}

	recorded, err := b.markerRecorded(ctx)
	for err != nil {
		logger.Info("explicit-limits backfill: marker unreadable; retrying", "error", err.Error(), "retryIn", interval)
		if !sleep(interval) {
			return nil
		}
		recorded, err = b.markerRecorded(ctx)
	}
	if recorded {
		b.done.Store(true)
		return nil
	}

	for err := b.pass(ctx); err != nil; err = b.pass(ctx) {
		logger.Info("explicit-limits backfill: first pass incomplete; retrying", "error", err.Error(), "retryIn", interval)
		if !sleep(interval) {
			return nil
		}
	}

	wait := b.settleWait
	if wait == nil {
		settle := b.SettleWindow
		if settle <= 0 {
			settle = limitsBackfillSettleWindow
		}
		wait = func(context.Context) bool { return sleep(settle) }
	}
	logger.Info("explicit-limits backfill: first pass complete; settling before the final pass", "migrated", b.migrated, "skipped", b.skipped)
	if !wait(ctx) {
		return nil
	}

	for {
		done, err := b.runOnce(ctx)
		if done {
			b.done.Store(true)
			return nil
		}
		logger.Info("explicit-limits backfill: final pass incomplete; retrying", "error", fmt.Sprint(err), "retryIn", interval)
		if !sleep(interval) {
			return nil
		}
	}
}

// runOnce performs one pass and, when it is free of transient failures,
// records the marker. done=true means the marker is (now) present.
func (b *LegacyLimitsBackfill) runOnce(ctx context.Context) (bool, error) {
	recorded, err := b.markerRecorded(ctx)
	if err != nil {
		return false, err
	}
	if recorded {
		return true, nil
	}
	if err := b.pass(ctx); err != nil {
		return false, err
	}
	if err := b.recordMarker(ctx); err != nil {
		return false, err
	}
	log.FromContext(ctx).WithName("legacy-limits-backfill").Info("explicit-limits backfill complete", "migrated", b.migrated, "skipped", b.skipped)
	return true, nil
}

func (b *LegacyLimitsBackfill) markerKey() types.NamespacedName {
	return types.NamespacedName{Namespace: b.Namespace, Name: LimitsMigrationConfigMap}
}

// markerRecorded reports whether a previous run completed the migration.
func (b *LegacyLimitsBackfill) markerRecorded(ctx context.Context) (bool, error) {
	marker := &corev1.ConfigMap{}
	if err := b.Reader.Get(ctx, b.markerKey(), marker); err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("read migration marker: %w", err)
	}
	if v := marker.Data[LimitsMigrationKey]; v != "" {
		log.FromContext(ctx).WithName("legacy-limits-backfill").Info("explicit-limits backfill already recorded; skipping", "marker", v)
		return true, nil
	}
	return false, nil
}

// pass backfills every CR still lacking a limit. A non-nil error means at
// least one CR failed transiently (the pass must be retried).
func (b *LegacyLimitsBackfill) pass(ctx context.Context) error {
	logger := log.FromContext(ctx).WithName("legacy-limits-backfill")
	list := &v1.WorkspaceList{}
	if err := b.Client.List(ctx, list); err != nil {
		return fmt.Errorf("list workspaces: %w", err)
	}
	transient := 0
	for i := range list.Items {
		ws := &list.Items[i]
		if !LacksExplicitLimits(ws) {
			continue
		}
		err := retry.RetryOnConflict(retry.DefaultBackoff, func() error {
			fresh := &v1.Workspace{}
			if err := b.Client.Get(ctx, client.ObjectKeyFromObject(ws), fresh); err != nil {
				return err
			}
			if !LacksExplicitLimits(fresh) {
				return nil
			}
			fresh.Spec.Resources = BackfilledLegacyResources(fresh.Spec.Resources, b.Caps)
			return b.Client.Update(ctx, fresh)
		})
		switch {
		case err == nil:
			b.migrated++
			logger.Info("backfilled explicit limits", "workspace", ws.Name, "namespace", ws.Namespace)
		case apierrors.IsNotFound(err):
			// Deleted mid-pass: nothing to migrate.
		case apierrors.IsForbidden(err) || apierrors.IsInvalid(err):
			// Admission/validation refuses ANY update of this CR (e.g. it
			// violates a policy tightened after it was created). No retry
			// can succeed; it keeps the permanent rule (limit == request)
			// on its next restart. Loud so the operator can fix the CR.
			b.skipped++
			logger.Error(err, "explicit-limits backfill refused for workspace; it will run with limit == request until fixed",
				"workspace", ws.Name, "namespace", ws.Namespace)
		default:
			transient++
			logger.Error(err, "explicit-limits backfill failed for workspace (will retry)", "workspace", ws.Name, "namespace", ws.Namespace)
		}
	}
	if transient > 0 {
		return fmt.Errorf("%d workspace(s) failed transiently", transient)
	}
	return nil
}

// recordMarker writes the completion stamp into the marker ConfigMap,
// creating it or adding the key to an existing one.
func (b *LegacyLimitsBackfill) recordMarker(ctx context.Context) error {
	stamp := fmt.Sprintf("done %s migrated=%d skipped=%d", time.Now().UTC().Format(time.RFC3339), b.migrated, b.skipped)
	marker := &corev1.ConfigMap{}
	err := b.Reader.Get(ctx, b.markerKey(), marker)
	switch {
	case apierrors.IsNotFound(err):
		marker = &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: LimitsMigrationConfigMap, Namespace: b.Namespace},
			Data:       map[string]string{LimitsMigrationKey: stamp},
		}
		if err := b.Client.Create(ctx, marker); err != nil {
			return fmt.Errorf("record migration marker: %w", err)
		}
	case err != nil:
		return fmt.Errorf("read migration marker: %w", err)
	default:
		if marker.Data == nil {
			marker.Data = map[string]string{}
		}
		marker.Data[LimitsMigrationKey] = stamp
		if err := b.Client.Update(ctx, marker); err != nil {
			return fmt.Errorf("record migration marker: %w", err)
		}
	}
	return nil
}

// LacksExplicitLimits reports whether a CR is missing either limit.
func LacksExplicitLimits(ws *v1.Workspace) bool {
	r := ws.Spec.Resources
	return r == nil || r.CPULimit == "" || r.MemoryLimit == ""
}

// BackfilledLegacyResources returns the resources a legacy CR gets: every
// missing request is made explicit at the CRD default it was already
// receiving, and every missing limit is set to the limit the deleted
// derivation gave it (legacyDerivedLimitFactor x effective request),
// clamped to the cap but never below the request. Stated values are kept.
func BackfilledLegacyResources(in *v1.ResourceRequirements, caps ResourceCaps) *v1.ResourceRequirements {
	out := &v1.ResourceRequirements{}
	if in != nil {
		*out = *in
	}
	if out.CPU == "" {
		out.CPU = LegacyDefaultCPURequest
	}
	if out.Memory == "" {
		out.Memory = LegacyDefaultMemoryRequest
	}
	if out.CPULimit == "" {
		req := parseOr(out.CPU, LegacyDefaultCPURequest)
		milli := req.MilliValue() * legacyDerivedLimitFactor
		if caps.MaxCPUMillicores > 0 && milli > caps.MaxCPUMillicores {
			milli = max(caps.MaxCPUMillicores, req.MilliValue())
		}
		out.CPULimit = fmt.Sprintf("%dm", milli)
	}
	if out.MemoryLimit == "" {
		req := parseOr(out.Memory, LegacyDefaultMemoryRequest)
		bytes := req.Value() * legacyDerivedLimitFactor
		if capBytes := caps.MaxMemoryMi << 20; caps.MaxMemoryMi > 0 && bytes > capBytes {
			bytes = max(capBytes, req.Value())
		}
		out.MemoryLimit = formatBinaryMemory(bytes)
	}
	return out
}

func parseOr(s, fallback string) resource.Quantity {
	if q, err := resource.ParseQuantity(s); err == nil {
		return q
	}
	return resource.MustParse(fallback)
}

// formatBinaryMemory renders bytes in the CRD memory pattern
// (^[1-9][0-9]*(Ki|Mi|Gi)$), choosing the largest exact unit and rounding
// sub-Ki remainders up (never shrinking the limit).
func formatBinaryMemory(bytes int64) string {
	const ki, mi, gi = int64(1) << 10, int64(1) << 20, int64(1) << 30
	switch {
	case bytes >= gi && bytes%gi == 0:
		return fmt.Sprintf("%dGi", bytes/gi)
	case bytes >= mi && bytes%mi == 0:
		return fmt.Sprintf("%dMi", bytes/mi)
	default:
		return fmt.Sprintf("%dKi", max((bytes+ki-1)/ki, 1))
	}
}

// backfillLegacyLimitsInline is the Creating-phase guard: while the
// migration is open, a CR without a limit must not get a pod built at
// limit == request. Instead of waiting for the runnable's final pass
// (up to the whole settle window — a stalled start, the LC-K1 CI
// symptom), the reconciler writes the SAME legacy backfill into the CR
// itself and requeues; the next reconcile builds the pod from the
// migrated CR. Semantics are identical to the runnable's pass (a
// limitless CR seen while the migration is open is legacy), only
// without the delay. Returns requeue=true when it wrote the CR.
//
// A permanent admission refusal (Forbidden/Invalid) mirrors the
// runnable's skip: logged loudly, the build proceeds at limit == request.
// A conflict requeues; any other error is returned (backoff retry).
func (r *WorkspaceReconciler) backfillLegacyLimitsInline(ctx context.Context, ws *v1.Workspace) (bool, error) {
	if r.ExplicitLimitsReady == nil || r.ExplicitLimitsReady() || !LacksExplicitLimits(ws) {
		return false, nil
	}
	logger := log.FromContext(ctx).WithName("legacy-limits-backfill")
	migrated := ws.DeepCopy()
	patch := client.MergeFrom(ws.DeepCopy())
	migrated.Spec.Resources = BackfilledLegacyResources(migrated.Spec.Resources, r.LegacyLimitsCaps)
	err := r.Patch(ctx, migrated, patch)
	switch {
	case err == nil:
		logger.Info("backfilled explicit limits before the pod build", "workspace", ws.Name, "namespace", ws.Namespace)
		return true, nil
	case apierrors.IsConflict(err):
		return true, nil
	case apierrors.IsForbidden(err) || apierrors.IsInvalid(err):
		logger.Error(err, "explicit-limits backfill refused for workspace; it will run with limit == request until fixed",
			"workspace", ws.Name, "namespace", ws.Namespace)
		return false, nil
	default:
		return false, fmt.Errorf("backfill explicit limits: %w", err)
	}
}
