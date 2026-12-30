// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// reconcileOwnerUserLabel converges the running pod's LabelOwnerUser onto
// ownerUserLabelValue(spec.owner) with an in-place metadata merge patch.
//
// Why in place: pod labels are mutable on a running pod (metadata only —
// kubelet does not restart containers), so pods built by a pre-label
// controller gain the label on their next Active reconcile without the
// workspace being recycled. buildPod stamps it on every new pod; this
// covers the pods that already exist at upgrade time.
//
// It also re-asserts the value: a drifted label (only a cluster principal
// with pods/patch can write one — tenants hold no Kubernetes API
// credential) is overwritten from spec, and a label the spec cannot
// justify (owner ID invalid as a label value) is removed — the selector
// fails closed.
//
// Failure is non-fatal: the label gates an additive grant, so a missed
// patch leaves the pod without the grant (closed), and the next reconcile
// retries. A workspace must never be recycled over it.
func (r *WorkspaceReconciler) reconcileOwnerUserLabel(ctx context.Context, workspace *v1.Workspace, pod *corev1.Pod) {
	desired := ownerUserLabelValue(workspace.Spec.Owner)
	current, present := pod.Labels[LabelOwnerUser]
	if desired == "" && !present {
		return
	}
	if desired != "" && present && current == desired {
		return
	}

	orig := pod.DeepCopy()
	if desired == "" {
		delete(pod.Labels, LabelOwnerUser)
	} else {
		if pod.Labels == nil {
			pod.Labels = map[string]string{}
		}
		pod.Labels[LabelOwnerUser] = desired
	}
	if err := r.Patch(ctx, pod, client.MergeFrom(orig)); err != nil {
		log.FromContext(ctx).Error(err, "Failed to reconcile owner-user pod label; retrying next reconcile",
			"pod", pod.Name, "label", LabelOwnerUser)
		return
	}
	log.FromContext(ctx).Info("Reconciled owner-user pod label in place (no restart)",
		"pod", pod.Name, "label", LabelOwnerUser, "removed", desired == "")
}
