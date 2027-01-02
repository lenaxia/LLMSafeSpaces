package workspace

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// Explicit workspace limits — the legacy-limits migration
// (design 0083_2026-12-27_explicit-workspace-limits §3).

const migrationNS = "llmsafespaces"

func legacyWS(name string, res *v1.ResourceRequirements) *v1.Workspace {
	ws := makeWorkspace(name, "default", v1.WorkspacePhaseSuspended)
	ws.Spec.Resources = res
	return ws
}

func newBackfill(t *testing.T, c client.Client) *LegacyLimitsBackfill {
	t.Helper()
	return &LegacyLimitsBackfill{Client: c, Reader: c, Namespace: migrationNS,
		Caps: ResourceCaps{MaxCPUMillicores: 16000, MaxMemoryMi: 65536}}
}

func getWS(ctx context.Context, t *testing.T, c client.Client, name string) *v1.Workspace {
	t.Helper()
	ws := &v1.Workspace{}
	require.NoError(t, c.Get(ctx, types.NamespacedName{Namespace: "default", Name: name}, ws))
	return ws
}

func TestBackfilledLegacyResources_ReproducesPreviousEffectiveLimit(t *testing.T) {
	caps := ResourceCaps{MaxCPUMillicores: 16000, MaxMemoryMi: 65536}
	cases := []struct {
		name string
		in   *v1.ResourceRequirements
		want v1.ResourceRequirements
	}{
		// The owner's live fleet: memory 4Gi (DB setting) → it ran at 16Gi.
		{"owner 4Gi CR keeps 16Gi", &v1.ResourceRequirements{CPU: "500m", Memory: "4Gi"},
			v1.ResourceRequirements{CPU: "500m", CPULimit: "2000m", Memory: "4Gi", MemoryLimit: "16Gi"}},
		{"old schema default 1Gi keeps 4Gi", &v1.ResourceRequirements{CPU: "500m", Memory: "1Gi"},
			v1.ResourceRequirements{CPU: "500m", CPULimit: "2000m", Memory: "1Gi", MemoryLimit: "4Gi"}},
		{"nil resources get CRD defaults made explicit", nil,
			v1.ResourceRequirements{CPU: "500m", CPULimit: "2000m", Memory: "512Mi", MemoryLimit: "2Gi"}},
		{"stated limits are kept", &v1.ResourceRequirements{CPU: "1.0", CPULimit: "1.5", Memory: "2Gi"},
			v1.ResourceRequirements{CPU: "1.0", CPULimit: "1.5", Memory: "2Gi", MemoryLimit: "8Gi"}},
		{"decimal cpu request", &v1.ResourceRequirements{CPU: "1.5", Memory: "768Mi"},
			v1.ResourceRequirements{CPU: "1.5", CPULimit: "6000m", Memory: "768Mi", MemoryLimit: "3Gi"}},
		// Caps now bound the effective limit; the old derived one escaped them.
		{"derived limit above cap clamps to cap", &v1.ResourceRequirements{CPU: "8.0", Memory: "32Gi"},
			v1.ResourceRequirements{CPU: "8.0", CPULimit: "16000m", Memory: "32Gi", MemoryLimit: "64Gi"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := BackfilledLegacyResources(tc.in, caps)
			assert.Equal(t, tc.want, *got)
		})
	}
	// Uncapped: pure legacy factor.
	got := BackfilledLegacyResources(&v1.ResourceRequirements{CPU: "8.0", Memory: "32Gi"}, ResourceCaps{})
	assert.Equal(t, "32000m", got.CPULimit)
	assert.Equal(t, "128Gi", got.MemoryLimit)
}

// THE acceptance test for the migration: an existing CR without a limit
// keeps its previous effective limit across the migration AND the next
// pod build — reconcile through Creating and read the persisted pod.
func legacy4GiReconciler(t *testing.T, name string) (*WorkspaceReconciler, *v1.Workspace, *LegacyLimitsBackfill, types.NamespacedName) {
	t.Helper()
	ws := makeWorkspace(name, "default", v1.WorkspacePhasePending)
	ws.Spec.Resources = &v1.ResourceRequirements{CPU: "500m", Memory: "4Gi"} // pre-change API CR
	pvc := makeBoundPVC("workspace-"+ws.Name, ws.Namespace, ws.UID)
	pwSecret := makePasswordSecret(ws.Name, ws.Namespace)
	rte := &v1.RuntimeEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "python-3.11"},
		Spec:       v1.RuntimeEnvironmentSpec{Image: "ghcr.io/test/python:3.11", Language: "python", Version: "3.11"},
	}
	r := reconcilerFor(t, ws, pvc, pwSecret, rte)
	r.APIServiceURL = "http://test-api.e2e:8080"
	b := newBackfill(t, r.Client)
	r.ExplicitLimitsReady = b.Done
	r.LegacyLimitsCaps = b.Caps
	return r, ws, b, types.NamespacedName{Name: podName(ws.Name, string(ws.UID)), Namespace: ws.Namespace}
}

func assert4GiOver16GiPod(t *testing.T, pod *corev1.Pod) {
	t.Helper()
	main := pod.Spec.Containers[0]
	assertQuantityEqual(t, "4Gi", main.Resources.Requests[corev1.ResourceMemory])
	assertQuantityEqual(t, "16Gi", main.Resources.Limits[corev1.ResourceMemory])
	assertQuantityEqual(t, "500m", main.Resources.Requests[corev1.ResourceCPU])
	assertQuantityEqual(t, "2", main.Resources.Limits[corev1.ResourceCPU])
}

// Path 1 — the migration runnable reached the CR first (marker recorded):
// the pod is built from the backfilled CR.
func TestLegacyLimitsBackfill_ExistingCRKeepsPreviousEffectiveLimit(t *testing.T) {
	r, ws, b, podKey := legacy4GiReconciler(t, "ws-legacy-4gi")
	ctx := context.Background()

	done, err := b.runOnce(ctx)
	require.NoError(t, err)
	require.True(t, done)
	b.done.Store(true)
	got := getWS(t.Context(), t, r.Client, ws.Name)
	assert.Equal(t, "16Gi", got.Spec.Resources.MemoryLimit)
	assert.Equal(t, "2000m", got.Spec.Resources.CPULimit)

	// Next pod build: same effective limit the CR ran with before (4 × 4Gi).
	pod := &corev1.Pod{}
	for i := 0; i < 3 && apierrors.IsNotFound(r.Get(ctx, podKey, pod)); i++ {
		_, err = r.Reconcile(ctx, reqFor(ws.Name, ws.Namespace))
		require.NoError(t, err)
	}
	require.NoError(t, r.Get(ctx, podKey, pod))
	assert4GiOver16GiPod(t, pod)
}

// Path 2 — the CR starts while the migration is still open (first pass
// done or not, settle window running): the Creating phase backfills it
// inline instead of stalling until the final pass (CI LC-K1: a start
// waited the whole 5-minute settle window). No pod is ever built from the
// un-migrated CR, and the pod is 4Gi / 16Gi.
func TestLegacyLimitsBackfill_StartDuringOpenMigration_BackfillsInlineNoStall(t *testing.T) {
	r, ws, b, podKey := legacy4GiReconciler(t, "ws-legacy-4gi-inline")
	ctx := context.Background()
	require.False(t, b.Done())

	_, err := r.Reconcile(ctx, reqFor(ws.Name, ws.Namespace))
	require.NoError(t, err) // Pending → Creating
	res, err := r.Reconcile(ctx, reqFor(ws.Name, ws.Namespace))
	require.NoError(t, err)
	assert.True(t, res.Requeue, "inline backfill requeues immediately (no settle-window stall)")
	assert.Zero(t, res.RequeueAfter)
	pod := &corev1.Pod{}
	require.True(t, apierrors.IsNotFound(r.Get(ctx, podKey, pod)), "no pod may be built from an un-migrated CR")
	got := getWS(t.Context(), t, r.Client, ws.Name).Spec.Resources
	assert.Equal(t, v1.ResourceRequirements{CPU: "500m", CPULimit: "2000m", Memory: "4Gi", MemoryLimit: "16Gi"}, *got)

	_, err = r.Reconcile(ctx, reqFor(ws.Name, ws.Namespace))
	require.NoError(t, err)
	require.NoError(t, r.Get(ctx, podKey, pod))
	assert4GiOver16GiPod(t, pod)
	assert.False(t, b.Done(), "the inline path does not close the migration; the runnable does")
}

func TestLegacyLimitsBackfill_MigratesOnlyLimitlessAndRecordsMarker(t *testing.T) {
	explicit := legacyWS("ws-explicit", &v1.ResourceRequirements{CPU: "500m", CPULimit: "4.0", Memory: "2Gi", MemoryLimit: "16Gi"})
	legacy := legacyWS("ws-legacy", &v1.ResourceRequirements{CPU: "1000m", Memory: "1Gi"})
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(explicit, legacy).Build()
	b := newBackfill(t, c)

	done, err := b.runOnce(context.Background())
	require.NoError(t, err)
	require.True(t, done)

	assert.Equal(t, "16Gi", getWS(t.Context(), t, c, "ws-explicit").Spec.Resources.MemoryLimit, "explicit CR untouched")
	assert.Equal(t, "4.0", getWS(t.Context(), t, c, "ws-explicit").Spec.Resources.CPULimit, "explicit CR untouched")
	l := getWS(t.Context(), t, c, "ws-legacy").Spec.Resources
	assert.Equal(t, "4000m", l.CPULimit)
	assert.Equal(t, "4Gi", l.MemoryLimit)

	cm := &corev1.ConfigMap{}
	require.NoError(t, c.Get(context.Background(), types.NamespacedName{Namespace: migrationNS, Name: LimitsMigrationConfigMap}, cm))
	assert.Contains(t, cm.Data[LimitsMigrationKey], "migrated=1")
}

// ONE-TIME: once the marker is recorded, a later start never treats a
// limitless CR (e.g. a kubectl CR created after the migration) as legacy.
func TestLegacyLimitsBackfill_MarkerMakesItOneTime(t *testing.T) {
	marker := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: migrationNS, Name: LimitsMigrationConfigMap},
		Data:       map[string]string{LimitsMigrationKey: "done 2026-12-27T00:00:00Z migrated=3 skipped=0"},
	}
	postMigration := legacyWS("ws-kubectl-new", &v1.ResourceRequirements{CPU: "500m", Memory: "1Gi"})
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(marker, postMigration).Build()
	b := newBackfill(t, c)

	require.NoError(t, b.Start(context.Background()))
	assert.True(t, b.Done())
	got := getWS(t.Context(), t, c, "ws-kubectl-new").Spec.Resources
	assert.Empty(t, got.MemoryLimit, "post-migration limitless CR must not be backfilled")
	assert.Empty(t, got.CPULimit)
	// It renders with the single permanent rule: limit == request.
	rr := resourceRequirementsFor(getWS(t.Context(), t, c, "ws-kubectl-new"))
	assertQuantityEqual(t, "1Gi", rr.Limits[corev1.ResourceMemory])
}

// An existing marker ConfigMap without the key is updated in place.
func TestLegacyLimitsBackfill_UpdatesExistingMarkerConfigMap(t *testing.T) {
	marker := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: migrationNS, Name: LimitsMigrationConfigMap},
		Data:       map[string]string{"some-other-migration": "done"},
	}
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(marker).Build()
	done, err := newBackfill(t, c).runOnce(context.Background())
	require.NoError(t, err)
	require.True(t, done)
	cm := &corev1.ConfigMap{}
	require.NoError(t, c.Get(context.Background(), types.NamespacedName{Namespace: migrationNS, Name: LimitsMigrationConfigMap}, cm))
	assert.Equal(t, "done", cm.Data["some-other-migration"])
	assert.Contains(t, cm.Data[LimitsMigrationKey], "migrated=0")
}

// Transient failures (apiserver hiccup) leave the migration incomplete:
// no marker, gate stays closed, the next pass retries.
func TestLegacyLimitsBackfill_TransientFailureRetriesWithoutMarker(t *testing.T) {
	legacy := legacyWS("ws-legacy", &v1.ResourceRequirements{CPU: "500m", Memory: "1Gi"})
	fail := true
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(legacy).
		WithInterceptorFuncs(interceptor.Funcs{Update: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			if _, ok := obj.(*v1.Workspace); ok && fail {
				return apierrors.NewServiceUnavailable("apiserver hiccup")
			}
			return cl.Update(ctx, obj, opts...)
		}}).Build()
	b := newBackfill(t, c)

	done, err := b.runOnce(context.Background())
	require.Error(t, err)
	assert.False(t, done)
	cm := &corev1.ConfigMap{}
	assert.True(t, apierrors.IsNotFound(c.Get(context.Background(), types.NamespacedName{Namespace: migrationNS, Name: LimitsMigrationConfigMap}, cm)),
		"no marker after a transient failure")

	fail = false
	done, err = b.runOnce(context.Background())
	require.NoError(t, err)
	assert.True(t, done)
	assert.Equal(t, "4Gi", getWS(t.Context(), t, c, "ws-legacy").Spec.Resources.MemoryLimit)
}

// A CR admission refuses to update (Forbidden) cannot be migrated by any
// retry: it is skipped loudly and the migration still completes.
func TestLegacyLimitsBackfill_PermanentDenialIsSkipped(t *testing.T) {
	denied := legacyWS("ws-denied", &v1.ResourceRequirements{CPU: "500m", Memory: "1Gi"})
	ok := legacyWS("ws-ok", &v1.ResourceRequirements{CPU: "500m", Memory: "1Gi"})
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(denied, ok).
		WithInterceptorFuncs(interceptor.Funcs{Update: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			if obj.GetName() == "ws-denied" {
				return apierrors.NewForbidden(schema.GroupResource{Group: "llmsafespaces.dev", Resource: "workspaces"}, "ws-denied", nil)
			}
			return cl.Update(ctx, obj, opts...)
		}}).Build()
	done, err := newBackfill(t, c).runOnce(context.Background())
	require.NoError(t, err)
	assert.True(t, done)
	assert.Empty(t, getWS(t.Context(), t, c, "ws-denied").Spec.Resources.MemoryLimit)
	assert.Equal(t, "4Gi", getWS(t.Context(), t, c, "ws-ok").Spec.Resources.MemoryLimit)
	cm := &corev1.ConfigMap{}
	require.NoError(t, c.Get(context.Background(), types.NamespacedName{Namespace: migrationNS, Name: LimitsMigrationConfigMap}, cm))
	assert.Contains(t, cm.Data[LimitsMigrationKey], "skipped=1")
}

// The inline backfill never touches a CR that states its limits, never
// runs when no migration is wired or once it is complete, and mirrors the
// runnable's error handling (permanent denial = proceed, other = retry).
func TestBackfillLegacyLimitsInline(t *testing.T) {
	ctx := context.Background()
	limitless := legacyWS("a", &v1.ResourceRequirements{CPU: "500m", Memory: "1Gi"})
	explicit := legacyWS("b", &v1.ResourceRequirements{CPU: "500m", CPULimit: "4.0", Memory: "2Gi", MemoryLimit: "16Gi"})
	var patchErr error
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(limitless, explicit).
		WithInterceptorFuncs(interceptor.Funcs{Patch: func(ctx context.Context, cl client.WithWatch, obj client.Object, p client.Patch, opts ...client.PatchOption) error {
			if patchErr != nil {
				return patchErr
			}
			return cl.Patch(ctx, obj, p, opts...)
		}}).Build()
	r := &WorkspaceReconciler{Client: c, LegacyLimitsCaps: ResourceCaps{MaxCPUMillicores: 16000, MaxMemoryMi: 65536}}

	requeue, err := r.backfillLegacyLimitsInline(ctx, limitless)
	require.NoError(t, err)
	assert.False(t, requeue, "nil ExplicitLimitsReady = no migration wired")
	assert.Empty(t, getWS(ctx, t, c, "a").Spec.Resources.MemoryLimit)

	r.ExplicitLimitsReady = func() bool { return true }
	requeue, err = r.backfillLegacyLimitsInline(ctx, limitless)
	require.NoError(t, err)
	assert.False(t, requeue, "completed migration: limitless CR keeps limit == request")
	assert.Empty(t, getWS(ctx, t, c, "a").Spec.Resources.MemoryLimit)

	r.ExplicitLimitsReady = func() bool { return false }
	requeue, err = r.backfillLegacyLimitsInline(ctx, explicit)
	require.NoError(t, err)
	assert.False(t, requeue, "explicit CRs are never touched")

	patchErr = apierrors.NewForbidden(schema.GroupResource{Group: "llmsafespaces.dev", Resource: "workspaces"}, "a", nil)
	requeue, err = r.backfillLegacyLimitsInline(ctx, getWS(ctx, t, c, "a"))
	require.NoError(t, err)
	assert.False(t, requeue, "permanent denial: build proceeds (mirrors the runnable's skip)")

	patchErr = apierrors.NewConflict(schema.GroupResource{Group: "llmsafespaces.dev", Resource: "workspaces"}, "a", nil)
	requeue, err = r.backfillLegacyLimitsInline(ctx, getWS(ctx, t, c, "a"))
	require.NoError(t, err)
	assert.True(t, requeue, "conflict: requeue and re-read")

	patchErr = apierrors.NewServiceUnavailable("apiserver hiccup")
	_, err = r.backfillLegacyLimitsInline(ctx, getWS(ctx, t, c, "a"))
	require.Error(t, err, "transient: returned for backoff retry")

	patchErr = nil
	requeue, err = r.backfillLegacyLimitsInline(ctx, getWS(ctx, t, c, "a"))
	require.NoError(t, err)
	assert.True(t, requeue)
	assert.Equal(t, v1.ResourceRequirements{CPU: "500m", CPULimit: "2000m", Memory: "1Gi", MemoryLimit: "4Gi"}, *getWS(ctx, t, c, "a").Spec.Resources)
}

// API → CRD → controller contract (acceptance criterion 1): the fixture
// is the exact spec.resources the API's CreateWorkspace writes with the
// schema defaults — the API side pins it in
// api/internal/services/workspace/explicit_limits_test.go
// (TestCreateWorkspace_DefaultsMatchControllerContractFixture). Here the
// same fixture is reconciled through Creating into a persisted pod.
func reconcileContractFixture(t *testing.T, file, name string) corev1.Container {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "pkg", "apis", "llmsafespaces", "v1", "testdata", "contracts", file))
	require.NoError(t, err)
	var res v1.ResourceRequirements
	require.NoError(t, json.Unmarshal(raw, &res))
	ws := makeWorkspace(name, "default", v1.WorkspacePhasePending)
	ws.Spec.Resources = &res
	_, pod := reconcileToCreatingPod(t, ws, "http://test-api.e2e:8080")
	return pod.Spec.Containers[0]
}

func TestE2E_Reconcile_APIDefaultCreateFixture_RendersOwnerDefaults(t *testing.T) {
	main := reconcileContractFixture(t, "api-default-create-resources.json", "ws-api-default")
	assertQuantityEqual(t, "2Gi", main.Resources.Requests[corev1.ResourceMemory])
	assertQuantityEqual(t, "16Gi", main.Resources.Limits[corev1.ResourceMemory])
	assertQuantityEqual(t, "500m", main.Resources.Requests[corev1.ResourceCPU])
	assertQuantityEqual(t, "4", main.Resources.Limits[corev1.ResourceCPU])
	gomax, ok := envValue(main.Env, "GOMAXPROCS")
	require.True(t, ok)
	assert.Equal(t, "4", gomax)
}

// Live deployment (owner, 2026-12-27): DB memory=4Gi, no saved
// memoryLimit → the API writes 4Gi/16Gi (TestCreateWorkspace_OwnerDBMemory4Gi_NoSavedLimit
// pins the same fixture) → the pod is exactly what the 4x derivation gave
// before: 4Gi request / 16Gi limit.
func TestE2E_Reconcile_APIOwnerDB4GiFixture_Renders4GiOver16Gi(t *testing.T) {
	main := reconcileContractFixture(t, "api-owner-db-4gi-create-resources.json", "ws-api-owner-4gi")
	assertQuantityEqual(t, "4Gi", main.Resources.Requests[corev1.ResourceMemory])
	assertQuantityEqual(t, "16Gi", main.Resources.Limits[corev1.ResourceMemory])
	assertQuantityEqual(t, "500m", main.Resources.Requests[corev1.ResourceCPU])
	assertQuantityEqual(t, "4", main.Resources.Limits[corev1.ResourceCPU])
}

// Rolling-upgrade race: an old API replica (pre-explicit-limits) can still
// create a limitless CR AFTER the first pass. The settle window keeps the
// migration open (inline backfill armed for limitless CRs, no marker) until a final
// pass has backfilled such stragglers too.
func TestLegacyLimitsBackfill_SettleWindowCatchesRolloutStragglers(t *testing.T) {
	early := legacyWS("ws-early", &v1.ResourceRequirements{CPU: "500m", Memory: "4Gi"})
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(early).Build()
	b := newBackfill(t, c)
	settle := make(chan struct{})
	b.settleWait = func(ctx context.Context) bool {
		// First pass is done: the early CR is migrated, the migration is still open.
		assert.Equal(t, "16Gi", getWS(ctx, t, c, "ws-early").Spec.Resources.MemoryLimit)
		assert.False(t, b.Done(), "the migration must stay open during the settle window")
		cm := &corev1.ConfigMap{}
		assert.True(t, apierrors.IsNotFound(c.Get(ctx, types.NamespacedName{Namespace: migrationNS, Name: LimitsMigrationConfigMap}, cm)),
			"no marker before the final pass")
		// An old API replica creates a limitless CR mid-rollout.
		require.NoError(t, c.Create(ctx, legacyWS("ws-straggler", &v1.ResourceRequirements{CPU: "500m", Memory: "4Gi"})))
		close(settle)
		return true
	}
	require.NoError(t, b.Start(context.Background()))
	<-settle
	assert.True(t, b.Done())
	assert.Equal(t, "16Gi", getWS(t.Context(), t, c, "ws-straggler").Spec.Resources.MemoryLimit,
		"a CR an old API replica wrote during the rollout keeps the 4x limit it would have run with")
	cm := &corev1.ConfigMap{}
	require.NoError(t, c.Get(context.Background(), types.NamespacedName{Namespace: migrationNS, Name: LimitsMigrationConfigMap}, cm))
	assert.Contains(t, cm.Data[LimitsMigrationKey], "migrated=2")
}

// Cancellation during the settle window returns cleanly without a marker
// (the next leader start reruns the whole migration).
func TestLegacyLimitsBackfill_CancelDuringSettle_NoMarker(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(legacyWS("ws-a", &v1.ResourceRequirements{CPU: "500m", Memory: "1Gi"})).Build()
	b := newBackfill(t, c)
	b.SettleWindow = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	b.settleWait = nil
	go func() {
		assert.Eventually(t, func() bool { return getWS(t.Context(), t, c, "ws-a").Spec.Resources.MemoryLimit == "4Gi" }, 5*time.Second, 10*time.Millisecond)
		cancel()
	}()
	require.NoError(t, b.Start(ctx))
	assert.False(t, b.Done())
	cm := &corev1.ConfigMap{}
	assert.True(t, apierrors.IsNotFound(c.Get(context.Background(), types.NamespacedName{Namespace: migrationNS, Name: LimitsMigrationConfigMap}, cm)))
}
