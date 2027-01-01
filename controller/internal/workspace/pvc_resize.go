package workspace

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// reconcilePVCSize is the online storage grow: when spec.storage.size
// exceeds the PVC's request the request is patched up (the CSI resizer
// and kubelet grow the volume and filesystem without a pod restart); a
// spec below the request is ignored — a PVC never shrinks. The PVC's
// Resizing / FileSystemResizePending conditions are mirrored onto the
// Workspace and removed once the grow completes. A refused patch (a
// LimitRange max, a StorageClass without allowVolumeExpansion) is
// surfaced as Resizing=False/ResizeRefused and never blocks the phase
// machine. Status is written only when the mirrored conditions change.
func (r *WorkspaceReconciler) reconcilePVCSize(ctx context.Context, ws *v1.Workspace) error {
	switch ws.Status.Phase {
	case "", v1.WorkspacePhasePending, v1.WorkspacePhaseTerminating, v1.WorkspacePhaseTerminated:
		return nil
	}
	desired, err := resource.ParseQuantity(ws.Spec.Storage.Size)
	if err != nil {
		return nil
	}
	pvc := &corev1.PersistentVolumeClaim{}
	pvcName := fmt.Sprintf("workspace-%s", ws.Name)
	if err := r.Get(ctx, types.NamespacedName{Name: pvcName, Namespace: ws.Namespace}, pvc); err != nil {
		if errors.IsNotFound(err) {
			return nil
		}
		return err
	}
	if r.isPVCStale(pvc, ws) {
		return nil
	}

	before := resizeConditionSigs(ws)
	logger := log.FromContext(ctx)
	current := pvc.Spec.Resources.Requests[corev1.ResourceStorage]
	var refusal error
	switch cmp := desired.Cmp(current); {
	case cmp > 0:
		patch := client.MergeFrom(pvc.DeepCopy())
		if pvc.Spec.Resources.Requests == nil {
			pvc.Spec.Resources.Requests = corev1.ResourceList{}
		}
		pvc.Spec.Resources.Requests[corev1.ResourceStorage] = desired
		if err := r.Patch(ctx, pvc, patch); err != nil {
			refusal = err
			logger.Error(err, "PVC grow refused", "pvc", pvcName, "from", current.String(), "to", desired.String())
		} else {
			logger.Info("PVC grow requested", "pvc", pvcName, "from", current.String(), "to", desired.String())
			r.emitEvent(ws, corev1.EventTypeNormal, v1.ReasonResizeRequested,
				fmt.Sprintf("PVC %s request grown from %s to %s", pvcName, current.String(), desired.String()))
		}
	case cmp < 0:
		logger.V(1).Info("spec.storage.size below the PVC request; PVCs never shrink (ignored)",
			"pvc", pvcName, "spec", desired.String(), "request", current.String())
	}

	applyResizeConditions(ws, pvc, refusal)
	if resizeConditionSigs(ws) == before {
		return nil
	}
	if refusal != nil {
		r.emitEvent(ws, corev1.EventTypeWarning, v1.ReasonResizeRefused,
			fmt.Sprintf("PVC %s grow to %s refused: %v", pvcName, desired.String(), refusal))
	}
	return r.Status().Update(ctx, ws)
}

func (r *WorkspaceReconciler) emitEvent(ws *v1.Workspace, eventType, reason, message string) {
	if r.Recorder != nil {
		r.Recorder.Event(ws, eventType, reason, message)
	}
}

// applyResizeConditions derives the Workspace's grow conditions from the
// PVC (after any patch this pass) and the patch outcome.
func applyResizeConditions(ws *v1.Workspace, pvc *corev1.PersistentVolumeClaim, refusal error) {
	request := pvc.Spec.Resources.Requests[corev1.ResourceStorage]
	capacity, hasCapacity := pvc.Status.Capacity[corev1.ResourceStorage]
	resizing := pvcCondition(pvc, corev1.PersistentVolumeClaimResizing)
	fsPending := pvcCondition(pvc, corev1.PersistentVolumeClaimFileSystemResizePending)

	switch {
	case refusal != nil:
		setResizeCondition(ws, v1.WorkspaceConditionResizing, "False", v1.ReasonResizeRefused,
			fmt.Sprintf("the cluster refused growing the PVC to %s: %v", ws.Spec.Storage.Size, refusal))
	case resizing != nil:
		setResizeCondition(ws, v1.WorkspaceConditionResizing, "True", v1.ReasonResizeInProgress, resizing.Message)
	case hasCapacity && request.Cmp(capacity) > 0:
		setResizeCondition(ws, v1.WorkspaceConditionResizing, "True", v1.ReasonResizeRequested,
			fmt.Sprintf("PVC request %s exceeds capacity %s; waiting for the volume to grow", request.String(), capacity.String()))
	default:
		removeCondition(ws, v1.WorkspaceConditionResizing)
	}

	if fsPending != nil {
		setResizeCondition(ws, v1.WorkspaceConditionFileSystemResizePending, "True", v1.ReasonFileSystemResizePending, fsPending.Message)
	} else {
		removeCondition(ws, v1.WorkspaceConditionFileSystemResizePending)
	}
}

func pvcCondition(pvc *corev1.PersistentVolumeClaim, t corev1.PersistentVolumeClaimConditionType) *corev1.PersistentVolumeClaimCondition {
	for i := range pvc.Status.Conditions {
		if pvc.Status.Conditions[i].Type == t && pvc.Status.Conditions[i].Status == corev1.ConditionTrue {
			return &pvc.Status.Conditions[i]
		}
	}
	return nil
}

// setResizeCondition upserts a condition, keeping LastTransitionTime while
// status and reason are unchanged.
func setResizeCondition(ws *v1.Workspace, t v1.WorkspaceConditionType, status, reason, message string) {
	for _, c := range ws.Status.Conditions {
		if c.Type == t && c.Status == status && c.Reason == reason {
			if c.Message == message {
				return
			}
			c.Message = message
			ws.Status.Conditions = upsertWorkspaceCondition(ws.Status.Conditions, c)
			return
		}
	}
	ws.Status.Conditions = upsertWorkspaceCondition(ws.Status.Conditions, v1.WorkspaceCondition{
		Type: t, Status: status, Reason: reason, Message: message, LastTransitionTime: metav1.Now(),
	})
}

type resizeConditionSig struct {
	resizing, fsPending string
}

func resizeConditionSigs(ws *v1.Workspace) resizeConditionSig {
	var sig resizeConditionSig
	for _, c := range ws.Status.Conditions {
		s := c.Status + "|" + c.Reason + "|" + c.Message
		switch c.Type {
		case v1.WorkspaceConditionResizing:
			sig.resizing = s
		case v1.WorkspaceConditionFileSystemResizePending:
			sig.fsPending = s
		}
	}
	return sig
}
