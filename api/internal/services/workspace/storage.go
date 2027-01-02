// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"errors"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"

	apierrors "github.com/lenaxia/llmsafespaces/api/internal/errors"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// Online storage grow (PATCH /workspaces/:id {storageSize}).
//
// The API writes spec.storage.size on the Workspace CR and the
// workspaces.storage_size column (metering's input); the controller
// patches the PVC request up (reconcilePVCSize) and the CSI resizer +
// kubelet grow the volume and the filesystem without a pod restart. The
// size is grow-only and bounded by the effective cap: the platform cap
// (Helm webhooks.maxWorkspaceStorageGi) clamped to the workspace
// namespace's PersistentVolumeClaim LimitRange max, read at validation
// time — so a grow the LimitRanger would refuse at the PVC is refused
// here with a clear 422 instead.

const (
	storageCapSourcePlatform   = "platform"
	storageCapSourceLimitRange = "limitRange"
	bytesPerGi                 = int64(1) << 30
)

// storageCap is the effective ceiling on spec.storage.size. Bytes == 0
// means uncapped.
type storageCap struct {
	Bytes      int64
	Source     string
	LimitRange string
}

// Gi is the cap in whole GiB (floored) for display; 0 = uncapped.
func (c storageCap) Gi() int64 { return c.Bytes / bytesPerGi }

func (c storageCap) exceededBy(q resource.Quantity) bool {
	return c.Bytes > 0 && q.Value() > c.Bytes
}

func (c storageCap) describe() string {
	if c.Source == storageCapSourceLimitRange {
		return fmt.Sprintf("the namespace LimitRange %q max (%s)", c.LimitRange, resource.NewQuantity(c.Bytes, resource.BinarySI).String())
	}
	return fmt.Sprintf("the platform maximum (%d Gi, webhooks.maxWorkspaceStorageGi)", c.Gi())
}

func (s *Service) platformStorageCap() storageCap {
	if s.config == nil || s.config.MaxStorageGi <= 0 {
		return storageCap{}
	}
	return storageCap{Bytes: s.config.MaxStorageGi * bytesPerGi, Source: storageCapSourcePlatform}
}

// limitRangeStorageCap lowers base to the smallest PersistentVolumeClaim
// max.storage across the LimitRanges.
func limitRangeStorageCap(base storageCap, items []corev1.LimitRange) storageCap {
	out := base
	for _, lr := range items {
		for _, item := range lr.Spec.Limits {
			if item.Type != corev1.LimitTypePersistentVolumeClaim {
				continue
			}
			maxQ, ok := item.Max[corev1.ResourceStorage]
			if !ok {
				continue
			}
			if b := maxQ.Value(); out.Bytes == 0 || b < out.Bytes {
				out = storageCap{Bytes: b, Source: storageCapSourceLimitRange, LimitRange: lr.Name}
			}
		}
	}
	return out
}

// effectiveStorageCap reads the namespace's LimitRanges now (no caching:
// an operator edit applies to the next request). A read failure is
// returned; callers choose fail-open or fail-closed.
func (s *Service) effectiveStorageCap(ctx context.Context) (storageCap, error) {
	base := s.platformStorageCap()
	if s.limitRanges == nil {
		return base, nil
	}
	items, err := s.limitRanges(ctx, s.config.Namespace)
	if err != nil {
		return base, err
	}
	return limitRangeStorageCap(base, items), nil
}

func storageCapError(size string, c storageCap) *apierrors.APIError {
	return &apierrors.APIError{
		Type: apierrors.ErrorTypeValidation,
		Code: "storage_exceeds_cap",
		Message: fmt.Sprintf("storage size %s exceeds %s — choose %dGi or less, or ask an operator to raise the cap",
			size, c.describe(), c.Gi()),
		Details: map[string]interface{}{"field": "storageSize", "maxStorageGi": c.Gi(), "source": c.Source, "limitRange": c.LimitRange},
	}
}

// checkCreateStorageCap bounds a create's size by the effective cap. The
// LimitRange read fails OPEN (the create path's LimitRange pre-check
// posture): the platform cap still applies and the PVC admission remains
// the backstop.
func (s *Service) checkCreateStorageCap(ctx context.Context, size string) error {
	q, err := resource.ParseQuantity(size)
	if err != nil {
		return apierrors.NewValidationError(fmt.Sprintf("storage size %q is not a valid quantity", size),
			map[string]interface{}{"field": "storageSize"}, err)
	}
	c, err := s.effectiveStorageCap(ctx)
	if err != nil {
		s.logger.Warn("storage LimitRange read failed; create bounded by the platform cap only", "error", err.Error())
	}
	if c.exceededBy(q) {
		return storageCapError(size, c)
	}
	return nil
}

// storageCapGi is the effective cap for display surfaces (0 when
// uncapped); a LimitRange read failure falls back to the platform cap.
func (s *Service) storageCapGi(ctx context.Context) int64 {
	c, _ := s.effectiveStorageCap(ctx)
	return c.Gi()
}

// UpdateWorkspace is PATCH /workspaces/:id. Today its one field is
// storageSize: an online, grow-only volume grow. Owner or org admin.
func (s *Service) UpdateWorkspace(ctx context.Context, userID, workspaceID string, req types.UpdateWorkspaceRequest) (*types.WorkspaceStorageResult, error) {
	start := time.Now()
	defer func() {
		if s.metricsService != nil {
			s.metricsService.RecordRequest("UpdateWorkspace", "", 0, time.Since(start), 0)
		}
	}()
	if err := s.verifyOwner(ctx, userID, workspaceID); err != nil {
		return nil, err
	}
	if req.StorageSize == nil {
		return nil, apierrors.NewValidationError("storageSize is required",
			map[string]interface{}{"field": "storageSize"}, fmt.Errorf("empty workspace update"))
	}
	size := *req.StorageSize
	if !storageSizeRegex.MatchString(size) {
		return nil, apierrors.NewValidationError(
			fmt.Sprintf("storage size %q must match format <positive-int>(Gi|Mi)", size),
			map[string]interface{}{"field": "storageSize"}, fmt.Errorf("storageSize format invalid"))
	}
	want := resource.MustParse(size)

	capNow, err := s.effectiveStorageCap(ctx)
	if err != nil {
		s.logger.Error("Failed to read the namespace LimitRanges for a storage grow", err, "workspaceID", workspaceID)
		return nil, apierrors.NewServiceUnavailableError("storage_cap_unavailable",
			"the storage cap (namespace LimitRange) could not be read; retry shortly", err)
	}
	if capNow.exceededBy(want) {
		return nil, storageCapError(size, capNow)
	}

	var previous string
	err = retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		wsClient, err := s.workspaceCRDClient()
		if err != nil {
			return err
		}
		crd, err := wsClient.Get(ctx, workspaceID, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if crd.Status.Phase == v1.WorkspacePhaseTerminating || crd.Status.Phase == v1.WorkspacePhaseTerminated {
			return apierrors.NewConflictError("workspace", workspaceID,
				fmt.Errorf("cannot resize storage of a workspace in phase %q", crd.Status.Phase))
		}
		previous = crd.Spec.Storage.Size
		cur, perr := resource.ParseQuantity(previous)
		if perr == nil {
			switch want.Cmp(cur) {
			case -1:
				return &apierrors.APIError{
					Type:    apierrors.ErrorTypeValidation,
					Code:    "storage_shrink_refused",
					Message: fmt.Sprintf("storage size %s is below the current %s — workspace storage grows but never shrinks", size, previous),
					Details: map[string]interface{}{"field": "storageSize", "current": previous},
				}
			case 0:
				return nil
			}
		}
		crd.Spec.Storage.Size = size
		_, err = wsClient.Update(ctx, crd)
		return err
	})
	if err != nil {
		var apiErr *apierrors.APIError
		if errors.As(err, &apiErr) {
			return nil, apiErr
		}
		if refusal := s.admissionRefusal("storage resize", err); refusal != nil {
			return nil, refusal
		}
		s.logger.Error("Failed to grow workspace storage", err, "workspaceID", workspaceID)
		return nil, apierrors.NewInternalError("workspace_storage_resize_failed", err)
	}

	// Written on every success (the no-op included) so a column left stale
	// by an out-of-band grow converges on the next PATCH.
	if err := s.dbService.UpdateWorkspace(ctx, workspaceID, types.WorkspaceUpdates{StorageSize: &size}); err != nil {
		s.logger.Error("Workspace CR grown but the storage_size column update failed", err, "workspaceID", workspaceID, "storageSize", size)
		return nil, apierrors.NewInternalError("workspace_storage_column_update_failed", err)
	}

	s.auditStorageGrow(ctx, userID, workspaceID, previous, size)
	return &types.WorkspaceStorageResult{
		StorageSize:         size,
		PreviousStorageSize: previous,
		MaxStorageGi:        capNow.Gi(),
		MaxStorageSource:    capNow.Source,
		Online:              true,
	}, nil
}

func (s *Service) auditStorageGrow(ctx context.Context, userID, workspaceID, before, after string) {
	s.logger.Info("workspace_storage_updated", "workspaceID", workspaceID, "userID", userID, "before", before, "after", after)
	if s.auditLogger == nil || before == after {
		return
	}
	var orgID *string
	if meta, ok := types.WorkspaceMetaFromCtx(ctx); ok && meta.ID == workspaceID {
		orgID = meta.OrgID
	} else if meta, err := s.ResolveWorkspace(ctx, workspaceID); err == nil && meta != nil {
		orgID = meta.OrgID
	}
	domain := "admin"
	if orgID != nil && *orgID != "" {
		domain = "org"
	}
	meta := map[string]any{"before": before, "after": after, "online": true}
	if err := s.auditLogger.LogAuditEvent(ctx, domain, userID, "workspace.storage.update", workspaceID, orgID, meta); err != nil {
		s.logger.Warn("audit log emission failed", "action", "workspace.storage.update", "workspaceID", workspaceID, "error", err.Error())
	}
}
