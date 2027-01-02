// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

// harness_buildability.go — the API half of "never offer a harness the
// controller cannot build" (2026-12-27 57d76dfa: pi was offered through
// harness.enabled while the controller ran without the agentd sidecar;
// every pi workspace failed at pod build). The controller publishes its
// verdicts in the llmsafespaces-controller-harnesses ConfigMap
// (workspace namespace); the API hides unbuildable harnesses from the
// offer, marks them in the catalog, and refuses (422) enabling, creating
// with, or binding one. Every read FAILS OPEN (the #2568 LimitRange
// pre-check rule): the controller's PodBuildFailed condition still
// surfaces a real refusal.

import (
	"context"
	"encoding/json"
	"fmt"

	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	apierrors "github.com/lenaxia/llmsafespaces/api/internal/errors"
	"github.com/lenaxia/llmsafespaces/pkg/settings"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// HarnessBuildabilityReader reads the controller's harness buildability
// verdicts. A nil map with a nil error means none are published (an
// older controller): every known harness then counts as buildable.
type HarnessBuildabilityReader func(ctx context.Context, namespace string) (map[string]types.HarnessBuildability, error)

// SetHarnessBuildabilityReader wires the verdict read (nil = disabled).
func (s *Service) SetHarnessBuildabilityReader(r HarnessBuildabilityReader) {
	s.harnessBuildability = r
}

// ClientsetHarnessBuildabilityReader is the production reader over a
// clientset (RBAC: configmaps get on that one name in the workspace
// namespace).
func ClientsetHarnessBuildabilityReader(cs kubernetes.Interface) HarnessBuildabilityReader {
	return func(ctx context.Context, namespace string) (map[string]types.HarnessBuildability, error) {
		cm, err := cs.CoreV1().ConfigMaps(namespace).Get(ctx, types.HarnessBuildabilityConfigMapName, metav1.GetOptions{})
		if k8serrors.IsNotFound(err) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		raw, ok := cm.Data[types.HarnessBuildabilityConfigMapKey]
		if !ok {
			return nil, nil
		}
		out := map[string]types.HarnessBuildability{}
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			return nil, fmt.Errorf("decode %s/%s: %w", namespace, types.HarnessBuildabilityConfigMapName, err)
		}
		return out, nil
	}
}

// harnessBuildVerdicts returns the controller's verdicts, or nil when
// none apply. Fail-open on a read error, with a Warn.
func (s *Service) harnessBuildVerdicts(ctx context.Context) map[string]types.HarnessBuildability {
	if s.harnessBuildability == nil {
		return nil
	}
	ns := ""
	if s.config != nil {
		ns = s.config.Namespace
	}
	v, err := s.harnessBuildability(ctx, ns)
	if err != nil {
		countHarnessBuildabilityReadFallback()
		s.logger.Warn("harness buildability read failed; treating every harness as buildable (the controller surfaces any pod-build failure)", "error", err.Error())
		return nil
	}
	return v
}

// unbuildableReason is the reason the controller cannot build harness h,
// or "" when it can (or when no verdicts are published). A published map
// without h means the controller has no delivery for it.
func unbuildableReason(verdicts map[string]types.HarnessBuildability, h string) string {
	if verdicts == nil {
		return ""
	}
	v, ok := verdicts[h]
	if !ok {
		return fmt.Sprintf("the controller has no delivery configured for harness %q", h)
	}
	if v.Buildable {
		return ""
	}
	if v.Reason == "" {
		return fmt.Sprintf("the controller reports it cannot build harness %q", h)
	}
	return v.Reason
}

// NewHarnessUnbuildableError is the 422 for creating with or binding a
// harness the controller cannot build; the message names the missing
// prerequisite (the controller's own words).
func NewHarnessUnbuildableError(harness, reason string) *apierrors.APIError {
	return &apierrors.APIError{
		Type:    apierrors.ErrorTypeValidation,
		Code:    "workspace_harness_unbuildable",
		Message: fmt.Sprintf("harness %q cannot be used on this platform: %s", harness, reason),
		Details: map[string]interface{}{"field": "harness", "harness": harness, "reason": reason},
	}
}

// HarnessEnabledValidator is the save-time check for harness.enabled.
// Both the admin settings PUT and the harness_enabled_set path go
// through InstanceService.Set, which runs it: enabling a harness the
// controller cannot build is rejected (ErrValueRejected → 422) naming
// the missing prerequisite. Fail-open on a verdict read error.
func (s *Service) HarnessEnabledValidator() settings.ValueValidator {
	return func(ctx context.Context, value any) error {
		var list []string
		switch v := value.(type) {
		case []string:
			list = v
		case []any:
			for _, it := range v {
				if h, ok := it.(string); ok {
					list = append(list, h)
				}
			}
		}
		verdicts := s.harnessBuildVerdicts(ctx)
		for _, h := range list {
			if reason := unbuildableReason(verdicts, h); reason != "" {
				return fmt.Errorf("%w: harness %q cannot be enabled: %s", settings.ErrValueRejected, h, reason)
			}
		}
		return nil
	}
}
