// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"fmt"

	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"

	apierrors "github.com/lenaxia/llmsafespaces/api/internal/errors"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	"github.com/lenaxia/llmsafespaces/pkg/settings"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// apply_defaults.go — settings audit S2 / F3 (tsk-gusty-shanty-upholds).
//
// workspace.autoSuspend.{enabled,idleTimeoutMinutes},
// workspace.ttlDaysAfterSuspended and workspace.defaultResources.{cpu,memory}
// are COPIED into a workspace's CR at create (applyWorkspaceDefaults) and
// nothing re-reads them, so changing a setting never reached the existing
// fleet. ApplyDefaultsToExistingWorkspaces is the admin's explicit "apply
// current defaults to existing workspaces" action.
//
// Deliberate boundaries:
//   - Spec only, no recycle. Auto-suspend and TTL are read by the controller
//     on its next reconcile (the Update itself triggers one), so they take
//     effect immediately. CPU/memory are read only when a pod is BUILT, so
//     they apply at the workspace's next pod start (resume or refresh) —
//     a fleet-wide restart would kill every in-flight turn.
//   - Storage class, security level and max sessions are NOT touched:
//     the PVC's class is immutable (F9) and the rest are outside S2.
//   - Settings are read ONCE, up front; an unreadable setting aborts before
//     any write — never stamp a fallback onto the whole fleet.
//   - Per-workspace failures are collected, not fatal: one denied write
//     must not leave the rest of the fleet on stale defaults.

// workspaceDefaultsSnapshot is the settings read once per apply run.
type workspaceDefaultsSnapshot struct {
	autoSuspendEnabled bool
	idleTimeoutSeconds int64
	ttlSeconds         int64
	cpu                string
	memory             string
}

func (s *Service) readWorkspaceDefaultsSnapshot(ctx context.Context) (*workspaceDefaultsSnapshot, error) {
	enabled, err := s.instanceSettings.GetBool(ctx, settings.KeyWorkspaceAutoSuspendEnabled.Name())
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", settings.KeyWorkspaceAutoSuspendEnabled.Name(), err)
	}
	minutes, err := s.instanceSettings.GetInt(ctx, settings.KeyWorkspaceAutoSuspendIdleTimeout.Name())
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", settings.KeyWorkspaceAutoSuspendIdleTimeout.Name(), err)
	}
	if minutes <= 0 {
		return nil, fmt.Errorf("%s is %d; must be positive", settings.KeyWorkspaceAutoSuspendIdleTimeout.Name(), minutes)
	}
	days, err := s.instanceSettings.GetInt(ctx, settings.KeyWorkspaceTTLDaysAfterSuspended.Name())
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", settings.KeyWorkspaceTTLDaysAfterSuspended.Name(), err)
	}
	if days < 0 {
		days = 0
	}
	cpu, err := s.instanceSettings.GetString(ctx, settings.KeyWorkspaceDefaultResourcesCPU.Name())
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", settings.KeyWorkspaceDefaultResourcesCPU.Name(), err)
	}
	mem, err := s.instanceSettings.GetString(ctx, settings.KeyWorkspaceDefaultResourcesMemory.Name())
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", settings.KeyWorkspaceDefaultResourcesMemory.Name(), err)
	}
	return &workspaceDefaultsSnapshot{
		autoSuspendEnabled: enabled,
		idleTimeoutSeconds: int64(minutes) * 60,
		ttlSeconds:         int64(days) * 86400,
		cpu:                cpu,
		memory:             mem,
	}, nil
}

// stamp writes the snapshot onto crd and reports whether anything changed.
func (d *workspaceDefaultsSnapshot) stamp(crd *v1.Workspace) bool {
	changed := false
	if a := crd.Spec.AutoSuspend; a == nil || a.Enabled != d.autoSuspendEnabled || a.IdleTimeoutSeconds != d.idleTimeoutSeconds {
		crd.Spec.AutoSuspend = &v1.WorkspaceAutoSuspend{Enabled: d.autoSuspendEnabled, IdleTimeoutSeconds: d.idleTimeoutSeconds}
		changed = true
	}
	if crd.Spec.TTLSecondsAfterSuspended != d.ttlSeconds {
		crd.Spec.TTLSecondsAfterSuspended = d.ttlSeconds
		changed = true
	}
	// Empty cpu/memory (no platform opinion) leaves the workspace's value
	// alone — the same rule reapplyComputeDefaults follows.
	if d.cpu != "" || d.memory != "" {
		if crd.Spec.Resources == nil {
			crd.Spec.Resources = &v1.ResourceRequirements{}
			changed = true
		}
		if d.cpu != "" && crd.Spec.Resources.CPU != d.cpu {
			crd.Spec.Resources.CPU = d.cpu
			changed = true
		}
		if d.memory != "" && crd.Spec.Resources.Memory != d.memory {
			crd.Spec.Resources.Memory = d.memory
			changed = true
		}
	}
	return changed
}

func isTerminalForDefaults(ws *v1.Workspace) bool {
	return ws.DeletionTimestamp != nil ||
		ws.Status.Phase == v1.WorkspacePhaseTerminating ||
		ws.Status.Phase == v1.WorkspacePhaseTerminated
}

type applyOutcome int

const (
	applyUpdated applyOutcome = iota
	applyUnchanged
	applySkipped
)

// ApplyDefaultsToExistingWorkspaces re-stamps the current instance defaults
// for auto-suspend, TTL and CPU/memory onto every non-terminal workspace.
// Admin-only (POST /api/v1/admin/workspaces/apply-defaults).
func (s *Service) ApplyDefaultsToExistingWorkspaces(ctx context.Context) (*types.ApplyWorkspaceDefaultsResult, error) {
	if s.instanceSettings == nil {
		return nil, apierrors.NewServiceUnavailableError("settings_unavailable",
			"instance settings are not configured", fmt.Errorf("instance settings service is nil"))
	}
	snap, err := s.readWorkspaceDefaultsSnapshot(ctx)
	if err != nil {
		return nil, apierrors.NewInternalError("settings_read_failed", err)
	}

	wsClient, err := s.workspaceCRDClient()
	if err != nil {
		return nil, apierrors.NewInternalError("workspace_list_failed", err)
	}
	list, err := wsClient.List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, apierrors.NewInternalError("workspace_list_failed", err)
	}

	res := &types.ApplyWorkspaceDefaultsResult{
		Failed: []types.ApplyWorkspaceDefaultsFailure{},
		Applied: types.AppliedWorkspaceDefaults{
			AutoSuspendEnabled:       snap.autoSuspendEnabled,
			IdleTimeoutSeconds:       snap.idleTimeoutSeconds,
			TTLSecondsAfterSuspended: snap.ttlSeconds,
			CPU:                      snap.cpu,
			Memory:                   snap.memory,
		},
	}
	for i := range list.Items {
		item := &list.Items[i]
		if isTerminalForDefaults(item) {
			res.Skipped++
			continue
		}
		outcome, err := s.applyDefaultsToOne(ctx, item.Name, snap)
		if err != nil {
			s.logger.Error("apply-defaults: workspace write failed", err, "workspaceID", item.Name)
			res.Failed = append(res.Failed, types.ApplyWorkspaceDefaultsFailure{WorkspaceID: item.Name, Error: err.Error()})
			continue
		}
		switch outcome {
		case applyUpdated:
			res.Updated++
		case applyUnchanged:
			res.Unchanged++
		case applySkipped:
			res.Skipped++
		}
	}

	s.logger.Info("apply-defaults: instance defaults re-stamped onto existing workspaces",
		"updated", res.Updated, "unchanged", res.Unchanged, "skipped", res.Skipped, "failed", len(res.Failed),
		"autoSuspendEnabled", snap.autoSuspendEnabled, "idleTimeoutSeconds", snap.idleTimeoutSeconds,
		"ttlSeconds", snap.ttlSeconds, "cpu", snap.cpu, "memory", snap.memory)
	return res, nil
}

// applyDefaultsToOne is the conflict-retried GET-mutate-UPDATE for one
// workspace (the RefreshWorkspaceCompute shape): a concurrent writer (the
// controller, the activity tracker) bumping resourceVersion retries from a
// fresh read; a workspace that turned terminal or vanished is skipped.
func (s *Service) applyDefaultsToOne(ctx context.Context, name string, snap *workspaceDefaultsSnapshot) (applyOutcome, error) {
	outcome := applyUnchanged
	err := retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		wsClient, err := s.workspaceCRDClient()
		if err != nil {
			return err
		}
		fresh, err := wsClient.Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			if k8serrors.IsNotFound(err) {
				outcome = applySkipped
				return nil
			}
			return err
		}
		if isTerminalForDefaults(fresh) {
			outcome = applySkipped
			return nil
		}
		if !snap.stamp(fresh) {
			outcome = applyUnchanged
			return nil
		}
		if _, err := wsClient.Update(ctx, fresh); err != nil {
			return err
		}
		outcome = applyUpdated
		return nil
	})
	return outcome, err
}
