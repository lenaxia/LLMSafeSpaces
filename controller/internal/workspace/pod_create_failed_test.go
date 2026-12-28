package workspace

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// The 2026-12-27 e845e1d1 incident: the namespace LimitRange refused the
// workspace pod ("maximum cpu usage per Container is 2, but limit is 4");
// the controller returned the error and requeued, nothing reached the
// workspace status, the stale HarnessBindingPending/"waiting for harness
// selection" message stayed, and the API's create-wait timed out with a
// generic workspace_timeout while the UI showed "Creating".
const limitRangeRefusal = `maximum cpu usage per Container is 2, but limit is 4`

func refusePods(msg string) interceptor.Funcs {
	return interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if _, isPod := obj.(*corev1.Pod); isPod {
				return apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, obj.GetName(), errorString(msg))
			}
			return c.Create(ctx, obj, opts...)
		},
	}
}

type errorString string

func (e errorString) Error() string { return string(e) }

func TestReconcile_Creating_PodRefusedByAdmission_SurfacesPodCreateFailed(t *testing.T) {
	ws := makeWorkspace("ws-refused", "default", v1.WorkspacePhaseCreating)
	ws.Status.PVCName = "workspace-ws-refused"
	ws.Spec.Harness = v1.HarnessOpencode
	// The stale parked state from before the bind.
	ws.Status.Conditions = append(ws.Status.Conditions, v1.WorkspaceCondition{
		Type: v1.WorkspaceConditionHarnessBindingPending, Status: "True", Reason: "HarnessUnbound",
		Message: "waiting for harness selection", LastTransitionTime: metav1.Now(),
	})
	ws.Status.Message = "waiting for harness selection"
	pvc := makeBoundPVC("workspace-ws-refused", "default", ws.UID)
	pwSecret := makePasswordSecret("ws-refused", "default")
	rte := &v1.RuntimeEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "python-3.11"},
		Spec:       v1.RuntimeEnvironmentSpec{Image: "ghcr.io/test/python:3.11", Language: "python", Version: "3.11"},
	}
	r, _ := reconcilerWithInterceptor(t, refusePods(limitRangeRefusal), ws, pvc, pwSecret, rte)

	result, err := r.Reconcile(context.Background(), reqFor("ws-refused", "default"))
	require.NoError(t, err, "an admission refusal is surfaced on status, not returned as a hot-retried error")
	assert.Equal(t, podCreateRefusedRequeue, result.RequeueAfter)

	got := &v1.Workspace{}
	require.NoError(t, r.Get(context.Background(), types.NamespacedName{Name: "ws-refused", Namespace: "default"}, got))
	var pcf, hbp *v1.WorkspaceCondition
	for i := range got.Status.Conditions {
		switch got.Status.Conditions[i].Type {
		case v1.WorkspaceConditionPodCreateFailed:
			pcf = &got.Status.Conditions[i]
		case v1.WorkspaceConditionHarnessBindingPending:
			hbp = &got.Status.Conditions[i]
		}
	}
	require.NotNil(t, pcf, "PodCreateFailed must be persisted on the workspace status")
	assert.Equal(t, "True", pcf.Status)
	assert.Equal(t, "Forbidden", pcf.Reason)
	assert.Contains(t, pcf.Message, limitRangeRefusal, "the apiserver's own words ride verbatim")
	assert.Contains(t, got.Status.Message, limitRangeRefusal)
	require.NotNil(t, hbp)
	assert.Equal(t, "False", hbp.Status, "the stale harness-pending condition is cleared once the harness is set")
	assert.NotEqual(t, "waiting for harness selection", got.Status.Message)
}

func TestReconcile_Creating_PodCreateAfterRefusal_ClearsPodCreateFailed(t *testing.T) {
	ws := makeWorkspace("ws-fixed", "default", v1.WorkspacePhaseCreating)
	ws.Status.PVCName = "workspace-ws-fixed"
	ws.Status.Conditions = append(ws.Status.Conditions, v1.WorkspaceCondition{
		Type: v1.WorkspaceConditionPodCreateFailed, Status: "True", Reason: "Forbidden",
		Message: limitRangeRefusal, LastTransitionTime: metav1.Now(),
	})
	ws.Status.Message = "pod creation refused: " + limitRangeRefusal
	pvc := makeBoundPVC("workspace-ws-fixed", "default", ws.UID)
	pwSecret := makePasswordSecret("ws-fixed", "default")
	rte := &v1.RuntimeEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "python-3.11"},
		Spec:       v1.RuntimeEnvironmentSpec{Image: "ghcr.io/test/python:3.11", Language: "python", Version: "3.11"},
	}
	r := reconcilerFor(t, ws, pvc, pwSecret, rte)
	_, err := r.Reconcile(context.Background(), reqFor("ws-fixed", "default"))
	require.NoError(t, err)
	got := &v1.Workspace{}
	require.NoError(t, r.Get(context.Background(), types.NamespacedName{Name: "ws-fixed", Namespace: "default"}, got))
	for _, c := range got.Status.Conditions {
		if c.Type == v1.WorkspaceConditionPodCreateFailed {
			assert.Equal(t, "False", c.Status, "a successful pod create clears the refusal")
		}
	}
	assert.NotContains(t, got.Status.Message, "pod creation refused")
}

// Review r1 (#2568): every Status().Update bumps resourceVersion and fires
// a watch event; with no predicate on the Workspace watch, an identical
// refusal write re-enqueued at once (reconcile → refused create →
// identical write → event → reconcile), so RequeueAfter never governed.
// A second pass over the same refusal must write nothing and still park.
func TestReconcile_Creating_PodRefused_SecondPassWritesNoStatus(t *testing.T) {
	ws := makeWorkspace("ws-refused2", "default", v1.WorkspacePhaseCreating)
	ws.Status.PVCName = "workspace-ws-refused2"
	ws.Spec.Harness = v1.HarnessOpencode
	pvc := makeBoundPVC("workspace-ws-refused2", "default", ws.UID)
	pwSecret := makePasswordSecret("ws-refused2", "default")
	rte := &v1.RuntimeEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "python-3.11"},
		Spec:       v1.RuntimeEnvironmentSpec{Image: "ghcr.io/test/python:3.11", Language: "python", Version: "3.11"},
	}
	writes := 0
	funcs := refusePods(limitRangeRefusal)
	funcs.SubResourceUpdate = func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
		if _, ok := obj.(*v1.Workspace); ok && sub == "status" {
			writes++
		}
		return c.SubResource(sub).Update(ctx, obj, opts...)
	}
	r, _ := reconcilerWithInterceptor(t, funcs, ws, pvc, pwSecret, rte)

	_, err := r.Reconcile(context.Background(), reqFor("ws-refused2", "default"))
	require.NoError(t, err)
	require.Positive(t, writes, "the first pass surfaces the refusal")

	writes = 0
	result, err := r.Reconcile(context.Background(), reqFor("ws-refused2", "default"))
	require.NoError(t, err)
	assert.Equal(t, 0, writes, "an unchanged refusal must not be re-written (each write re-enqueues the key)")
	assert.Equal(t, podCreateRefusedRequeue, result.RequeueAfter, "the parked refusal still requeues on its own pacing")
}
