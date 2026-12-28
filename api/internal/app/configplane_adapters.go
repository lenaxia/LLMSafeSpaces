// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

import (
	"context"
	"fmt"

	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/lenaxia/llmsafespaces/api/internal/services/configplanesvc"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	"github.com/lenaxia/llmsafespaces/pkg/configplane"
)

// k8sConfigPlaneWorkspaces resolves config-plane scopes against the
// Workspace CRs directly (never the watcher cache — design §2.5: scopes
// come from the authority). Only Active CRs are returned: a suspended
// pod pulls its whole desired state at boot.
type k8sConfigPlaneWorkspaces struct {
	lister workspaceCRDListerClient
	getter workspaceCRDGetter
}

var _ configplanesvc.Workspaces = (*k8sConfigPlaneWorkspaces)(nil)

func configPlaneRef(ws *v1.Workspace) configplanesvc.WorkspaceRef {
	return configplanesvc.WorkspaceRef{
		WorkspaceID: ws.Name,
		OwnerUserID: ws.Spec.Owner.UserID,
		OrgID:       ws.Spec.Owner.OrgID,
	}
}

func (w *k8sConfigPlaneWorkspaces) ListActive(ctx context.Context) ([]configplanesvc.WorkspaceRef, error) {
	var out []configplanesvc.WorkspaceRef
	opts := metav1.ListOptions{Limit: activeWorkspaceListPageSize}
	for {
		list, err := w.lister.List(ctx, opts)
		if err != nil {
			return nil, fmt.Errorf("list workspaces: %w", err)
		}
		for i := range list.Items {
			if list.Items[i].Status.Phase == v1.WorkspacePhaseActive {
				out = append(out, configPlaneRef(&list.Items[i]))
			}
		}
		if list.Continue == "" {
			return out, nil
		}
		opts.Continue = list.Continue
	}
}

func (w *k8sConfigPlaneWorkspaces) GetActive(ctx context.Context, id string) (configplanesvc.WorkspaceRef, bool, error) {
	ws, err := w.getter.GetWorkspace(ctx, id)
	if k8serrors.IsNotFound(err) {
		return configplanesvc.WorkspaceRef{}, false, nil
	}
	if err != nil {
		return configplanesvc.WorkspaceRef{}, false, err
	}
	if ws.Status.Phase != v1.WorkspacePhaseActive {
		return configplanesvc.WorkspaceRef{}, false, nil
	}
	return configPlaneRef(ws), true, nil
}

// configPlanePodNotifier adapts the shared agentpush notify closure.
type configPlanePodNotifier func(ctx context.Context, userID, workspaceID string) error

func (f configPlanePodNotifier) Notify(ctx context.Context, userID, workspaceID string) error {
	return f(ctx, userID, workspaceID)
}

// configPlaneNotifier returns fo as a configplane.Notifier, or a nil
// interface when fo is nil (a typed-nil *FanOut must not reach the
// router, which treats any non-nil Notifier as wired).
func configPlaneNotifier(fo *configplanesvc.FanOut) configplane.Notifier {
	if fo == nil {
		return nil
	}
	return fo
}
