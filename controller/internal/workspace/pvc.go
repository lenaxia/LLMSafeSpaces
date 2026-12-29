package workspace

import (
	"context"
	"time"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

func (r *WorkspaceReconciler) isPVCStale(pvc *corev1.PersistentVolumeClaim, workspace *v1.Workspace) bool {
	if !pvc.DeletionTimestamp.IsZero() {
		return true
	}
	if len(pvc.OwnerReferences) > 0 {
		for _, owner := range pvc.OwnerReferences {
			if owner.UID == workspace.UID {
				return false
			}
		}
		return true
	}
	return false
}

// workspacePVCName is the deterministic name of a workspace's PVC.
func workspacePVCName(workspaceName string) string {
	return "workspace-" + workspaceName
}

// pendingTimedOut reports an unbound PVC past pendingPhaseTimeout. The
// clock starts at creation, or at the resume (ResumedAt) when a
// workspace suspended before its PVC existed provisions it on resume
// (finding L7) — not days earlier at creation.
func (r *WorkspaceReconciler) pendingTimedOut(workspace *v1.Workspace) bool {
	anchor := workspace.CreationTimestamp
	if ra := workspace.Status.ResumedAt; ra != nil && ra.After(anchor.Time) {
		anchor = *ra
	}
	return !anchor.IsZero() && time.Since(anchor.Time) > pendingPhaseTimeout
}

func (r *WorkspaceReconciler) pvcUsesWaitForFirstConsumer(ctx context.Context, pvc *corev1.PersistentVolumeClaim) bool {
	scName := ""
	if pvc.Spec.StorageClassName != nil {
		scName = *pvc.Spec.StorageClassName
	}
	if scName == "" {
		return false
	}
	sc := &storagev1.StorageClass{}
	if err := r.directReader().Get(ctx, types.NamespacedName{Name: scName}, sc); err != nil {
		return false
	}
	if sc.VolumeBindingMode == nil {
		return false
	}
	return *sc.VolumeBindingMode == storagev1.VolumeBindingWaitForFirstConsumer
}

func (r *WorkspaceReconciler) buildPVC(workspace *v1.Workspace, pvcName string) *corev1.PersistentVolumeClaim {
	storageSize := resource.MustParse(workspace.Spec.Storage.Size)
	accessMode := corev1.ReadWriteOnce
	if workspace.Spec.Storage.AccessMode == "ReadWriteMany" {
		accessMode = corev1.ReadWriteMany
	}
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      pvcName,
			Namespace: workspace.Namespace,
			Labels: map[string]string{
				LabelApp:       AppName,
				LabelComponent: ComponentWorkspace,
				LabelWorkspace: workspace.Name,
			},
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{accessMode},
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceStorage: storageSize},
			},
		},
	}
	if workspace.Spec.Storage.StorageClassName != "" {
		pvc.Spec.StorageClassName = &workspace.Spec.Storage.StorageClassName
	}
	return pvc
}

// --- Pod building ---
