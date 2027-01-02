// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"

	apierrors "github.com/lenaxia/llmsafespaces/api/internal/errors"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	"github.com/lenaxia/llmsafespaces/pkg/settings"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// Explicit workspace limits (design NNNN_2026-12-27_explicit-workspace-limits).
//
// Every Workspace CR the API writes carries all four resource values —
// guaranteed (request) and maximum (limit) for CPU and memory. The values
// come from the instance defaults on create / refresh compute, or from a
// per-workspace resize (PATCH /workspaces/:id/resources). Every write is
// validated here against limit >= request and the cluster caps
// (Helm webhooks.maxWorkspace{CPUMillicores,MemoryMi}, threaded into the
// API config) so callers get a clear 422 naming the field — never the
// opaque webhook denial the CRD write would otherwise surface as a 500.

// AuditLogger records audit events (PgOrgStore implements it). Optional:
// nil disables audit rows, the structured log line is always emitted.
type AuditLogger interface {
	LogAuditEvent(ctx context.Context, domain, actorID, action, targetID string, orgID *string, metadata map[string]any) error
}

// SetAuditLogger installs the audit writer for resource resizes.
func (s *Service) SetAuditLogger(a AuditLogger) { s.auditLogger = a }

// resourceCaps returns the cluster caps from the service config.
func (s *Service) resourceCaps() settings.ResourceCaps {
	if s.config == nil {
		return settings.ResourceCaps{}
	}
	return settings.ResourceCaps{MaxCPUMillicores: s.config.MaxCPUMillicores, MaxMemoryMi: s.config.MaxMemoryMi}
}

func toCRDResources(r settings.WorkspaceResources) *v1.ResourceRequirements {
	return &v1.ResourceRequirements{CPU: r.CPU, CPULimit: r.CPULimit, Memory: r.Memory, MemoryLimit: r.MemoryLimit}
}

func fromCRDResources(r *v1.ResourceRequirements) settings.WorkspaceResources {
	if r == nil {
		return settings.WorkspaceResources{}
	}
	return settings.WorkspaceResources{CPU: r.CPU, CPULimit: r.CPULimit, Memory: r.Memory, MemoryLimit: r.MemoryLimit}
}

func toResourceValues(r settings.WorkspaceResources) types.WorkspaceResourceValues {
	return types.WorkspaceResourceValues{CPU: r.CPU, CPULimit: r.CPULimit, Memory: r.Memory, MemoryLimit: r.MemoryLimit}
}

// validateWorkspaceResources maps a model violation to a 422 naming the
// field. source tells the caller where the bad value came from.
func (s *Service) validateWorkspaceResources(r settings.WorkspaceResources, source string) error {
	err := settings.ValidateWorkspaceResources(r, s.resourceCaps())
	if err == nil {
		return nil
	}
	field := ""
	var re *settings.ResourceError
	if errors.As(err, &re) {
		field = re.Field
	}
	return apierrors.NewValidationError(
		fmt.Sprintf("%s: %s", source, err.Error()),
		map[string]interface{}{"field": field, "maxCPUMillicores": s.resourceCaps().MaxCPUMillicores, "maxMemoryMi": s.resourceCaps().MaxMemoryMi},
		nil, // the message already carries the cause; wrapping would print it twice
	)
}

// defaultResources reads and validates the instance defaults. ok=false
// (nil error) means the settings service is not wired (tests/dev); the
// CR then carries no resources and the controller's CRD-default rule
// applies.
func (s *Service) defaultResources(ctx context.Context) (settings.WorkspaceResources, bool, error) {
	if s.instanceSettings == nil {
		return settings.WorkspaceResources{}, false, nil
	}
	r, err := s.instanceSettings.DefaultWorkspaceResources(ctx)
	if err != nil {
		return settings.WorkspaceResources{}, false, apierrors.NewInternalError("resource_defaults_unavailable", err)
	}
	if err := s.validateWorkspaceResources(r, "the instance resource defaults are invalid (an admin must fix workspace.defaultResources.*)"); err != nil {
		return settings.WorkspaceResources{}, false, err
	}
	return r, true, nil
}

// GetWorkspaceResources is GET /workspaces/:id/resources.
func (s *Service) GetWorkspaceResources(ctx context.Context, userID, workspaceID string) (*types.WorkspaceResourcesResult, error) {
	if err := s.verifyOwner(ctx, userID, workspaceID); err != nil {
		return nil, err
	}
	wsClient, err := s.workspaceCRDClient()
	if err != nil {
		return nil, apierrors.NewInternalError("workspace_client_failed", err)
	}
	crd, err := wsClient.Get(ctx, workspaceID, metav1.GetOptions{})
	if err != nil {
		return nil, apierrors.NewInternalError("workspace_get_failed", err)
	}
	return s.resourcesResult(ctx, crd), nil
}

func (s *Service) resourcesResult(ctx context.Context, crd *v1.Workspace) *types.WorkspaceResourcesResult {
	caps := s.resourceCaps()
	out := &types.WorkspaceResourcesResult{
		Resources:        toResourceValues(fromCRDResources(crd.Spec.Resources)),
		Custom:           crd.Annotations[v1.AnnotationCustomResources] == "true",
		MaxCPUMillicores: caps.MaxCPUMillicores,
		MaxMemoryMi:      caps.MaxMemoryMi,
		AppliesOnRestart: true,
	}
	if s.instanceSettings != nil {
		if d, err := s.instanceSettings.DefaultWorkspaceResources(ctx); err == nil {
			out.Defaults = toResourceValues(d)
		}
	}
	return out
}

// UpdateWorkspaceResources is PATCH /workspaces/:id/resources: the owner
// (or org admin) resizes one workspace. The CR is updated in place and the
// running pod is NOT restarted — the new values apply on the next pod
// rebuild (restart, refresh compute, or resume). Bounded by limit >=
// request and the cluster caps (422), audit-logged.
func (s *Service) UpdateWorkspaceResources(ctx context.Context, userID, workspaceID string, req types.UpdateWorkspaceResourcesRequest) (*types.WorkspaceResourcesResult, error) {
	start := time.Now()
	defer func() {
		if s.metricsService != nil {
			s.metricsService.RecordRequest("UpdateWorkspaceResources", "", 0, time.Since(start), 0)
		}
	}()

	if err := s.verifyOwner(ctx, userID, workspaceID); err != nil {
		return nil, err
	}
	anyField := req.CPU != nil || req.CPULimit != nil || req.Memory != nil || req.MemoryLimit != nil
	if req.ResetToDefaults && anyField {
		return nil, apierrors.NewValidationError("resetToDefaults cannot be combined with explicit resource values",
			map[string]interface{}{"field": "resetToDefaults"}, fmt.Errorf("conflicting resize request"))
	}
	if !req.ResetToDefaults && !anyField {
		return nil, apierrors.NewValidationError("at least one of cpu, cpuLimit, memory, memoryLimit (or resetToDefaults) is required",
			map[string]interface{}{"field": "body"}, fmt.Errorf("empty resize request"))
	}

	var defaults settings.WorkspaceResources
	if req.ResetToDefaults {
		d, ok, err := s.defaultResources(ctx)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, apierrors.NewServiceUnavailableError("resource_defaults_unavailable",
				"instance resource defaults are not available", fmt.Errorf("instance settings not wired"))
		}
		defaults = d
	}

	var before, after settings.WorkspaceResources
	var updated *v1.Workspace
	err := retry.RetryOnConflict(retry.DefaultBackoff, func() error {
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
				fmt.Errorf("cannot resize workspace in phase %q", crd.Status.Phase))
		}
		before = fromCRDResources(crd.Spec.Resources)
		if req.ResetToDefaults {
			after = defaults
		} else {
			after = before
			// A legacy CR may lack values; fill gaps from the defaults so
			// the written model is always complete and explicit.
			if d, ok, _ := s.defaultResources(ctx); ok {
				fillEmpty(&after, d)
			}
			setIf(&after.CPU, req.CPU)
			setIf(&after.CPULimit, req.CPULimit)
			setIf(&after.Memory, req.Memory)
			setIf(&after.MemoryLimit, req.MemoryLimit)
		}
		if err := s.validateWorkspaceResources(after, "invalid workspace resources"); err != nil {
			return err
		}
		crd.Spec.Resources = mergeResources(crd.Spec.Resources, after)
		if crd.Annotations == nil {
			crd.Annotations = map[string]string{}
		}
		if req.ResetToDefaults {
			delete(crd.Annotations, v1.AnnotationCustomResources)
		} else {
			crd.Annotations[v1.AnnotationCustomResources] = "true"
		}
		updated, err = wsClient.Update(ctx, crd)
		return err
	})
	if err != nil {
		var apiErr *apierrors.APIError
		if errors.As(err, &apiErr) {
			return nil, apiErr
		}
		if refusal := s.admissionRefusal("resize", err); refusal != nil {
			return nil, refusal
		}
		s.logger.Error("Failed to resize workspace resources", err, "workspaceID", workspaceID)
		return nil, apierrors.NewInternalError("workspace_resize_failed", err)
	}

	s.auditResize(ctx, userID, workspaceID, before, after, req.ResetToDefaults)
	return s.resourcesResult(ctx, updated), nil
}

func (s *Service) auditResize(ctx context.Context, userID, workspaceID string, before, after settings.WorkspaceResources, reset bool) {
	s.logger.Info("workspace_resources_updated",
		"workspaceID", workspaceID, "userID", userID, "reset", reset,
		"before", fmt.Sprintf("%+v", before), "after", fmt.Sprintf("%+v", after))
	if s.auditLogger == nil {
		return
	}
	var orgID *string
	if meta, ok := types.WorkspaceMetaFromCtx(ctx); ok && meta.ID == workspaceID {
		orgID = meta.OrgID
	} else if meta, err := s.ResolveWorkspace(ctx, workspaceID); err == nil && meta != nil {
		orgID = meta.OrgID
	}
	// audit_log_domain_chk allows billing/secrets/admin/org: org-scoped
	// workspaces land in the org's audit log, personal ones in the
	// platform-admin log (capacity is a platform concern).
	domain := "admin"
	if orgID != nil && *orgID != "" {
		domain = "org"
	}
	meta := map[string]any{
		"before": before, "after": after, "resetToDefaults": reset, "appliesOnRestart": true,
	}
	if err := s.auditLogger.LogAuditEvent(ctx, domain, userID, "workspace.resources.update", workspaceID, orgID, meta); err != nil {
		s.logger.Warn("audit log emission failed", "action", "workspace.resources.update", "workspaceID", workspaceID, "error", err.Error())
	}
}

func setIf(dst *string, v *string) {
	if v != nil {
		*dst = *v
	}
}

func fillEmpty(dst *settings.WorkspaceResources, d settings.WorkspaceResources) {
	for _, p := range []struct{ dst, src *string }{
		{&dst.CPU, &d.CPU}, {&dst.CPULimit, &d.CPULimit}, {&dst.Memory, &d.Memory}, {&dst.MemoryLimit, &d.MemoryLimit},
	} {
		if *p.dst == "" {
			*p.dst = *p.src
		}
	}
}

// sizedAboveDefaults reports whether any resource value the CR carries is
// larger than the matching instance default — a workspace that was sized
// up (by kubectl, an operator, or a resize that predates the
// AnnotationCustomResources marker) rather than one sitting on the
// defaults. Refresh compute must never shrink such a workspace
// (tsk-level-keystone-wiggles). Empty values are gaps, not sizes. A value
// that does not parse counts as above the defaults: when the size cannot
// be read, keeping it is the safe verdict.
func sizedAboveDefaults(cur *v1.ResourceRequirements, d settings.WorkspaceResources) bool {
	if cur == nil {
		return false
	}
	for _, p := range [][2]string{
		{cur.CPU, d.CPU}, {cur.CPULimit, d.CPULimit}, {cur.Memory, d.Memory}, {cur.MemoryLimit, d.MemoryLimit},
	} {
		if p[0] == "" {
			continue
		}
		have, err := resource.ParseQuantity(p[0])
		if err != nil {
			return true
		}
		if p[1] == "" {
			continue
		}
		want, err := resource.ParseQuantity(p[1])
		if err != nil {
			return true
		}
		if have.Cmp(want) > 0 {
			return true
		}
	}
	return false
}

// mergeResources writes the four values while preserving the CR's other
// resource fields (cpuPinning).
func mergeResources(cur *v1.ResourceRequirements, r settings.WorkspaceResources) *v1.ResourceRequirements {
	out := toCRDResources(r)
	if cur != nil {
		out.CPUPinning = cur.CPUPinning
	}
	return out
}

// admissionRefusal maps a CR write the cluster refused on admission or
// schema validation to a 422 carrying the refusal's own reason. The API
// pre-validates against its copy of the caps; if the admission webhook
// still refuses (its caps changed ahead of the API's during a Helm
// rollout) create, refresh and resize all answer a clear 422 instead of
// an opaque 500. Returns nil for anything else — in particular an RBAC
// Forbidden (the API's own ServiceAccount lacking a verb) is a server
// fault and stays a 500.
func (s *Service) admissionRefusal(op string, err error) *apierrors.APIError {
	isAdmission := k8serrors.IsForbidden(err) && strings.Contains(err.Error(), "admission webhook")
	if !isAdmission && !k8serrors.IsInvalid(err) {
		return nil
	}
	caps := s.resourceCaps()
	return apierrors.NewValidationError("the cluster refused the workspace "+op+": "+err.Error(),
		map[string]interface{}{"maxCPUMillicores": caps.MaxCPUMillicores, "maxMemoryMi": caps.MaxMemoryMi}, nil)
}
