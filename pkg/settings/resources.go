// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package settings

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Explicit workspace resources (design NNNN_2026-12-27_explicit-workspace-limits).
//
// A workspace has two numbers per resource:
//   - the GUARANTEED value (Kubernetes request) — what the scheduler and
//     the tenant quota pack by, and what kubelet eviction ranks against;
//   - the MAXIMUM value (Kubernetes limit) — the most the workspace can
//     use before CPU throttling / the OOM killer.
//
// Both are written explicitly into every Workspace CR by the API. There is
// no derived limit anywhere (the controller's hidden 4x burst factor was
// deleted); the packing ratio is simply limit ÷ request and is shown to
// the admin.
//
// The arithmetic here mirrors controller/internal/webhooks
// parseCPUMillis/parseMemoryMi exactly (same patterns, same rounding) so
// a value the API accepts is a value the webhook accepts.

var (
	cpuQuantityRe    = regexp.MustCompile(CPUQuantityPattern)
	memoryQuantityRe = regexp.MustCompile(`^([1-9][0-9]*)(Ki|Mi|Gi)$`)
)

// WorkspaceResources is the four-value resource model of a workspace.
// Values are Kubernetes quantity strings in the settings patterns'
// accept-set (CPUQuantityPattern / MemoryQuantityPattern).
type WorkspaceResources struct {
	CPU         string `json:"cpu"`
	CPULimit    string `json:"cpuLimit"`
	Memory      string `json:"memory"`
	MemoryLimit string `json:"memoryLimit"`
}

// ResourceCaps are the cluster maxima (Helm webhooks.maxWorkspaceCPUMillicores
// / webhooks.maxWorkspaceMemoryMi). Zero means uncapped. The same values are
// enforced by the controller's validating webhook; the API checks them first
// so callers get a clear 4xx instead of an opaque admission denial.
type ResourceCaps struct {
	MaxCPUMillicores int64 `json:"maxCPUMillicores"`
	MaxMemoryMi      int64 `json:"maxMemoryMi"`
}

// ResourceError is a field-scoped resource validation failure.
type ResourceError struct {
	Field   string
	Message string
}

func (e *ResourceError) Error() string { return e.Message }

// CPUMillis parses a CPU quantity in the settings accept-set to
// millicores. Plain integers ("4") are rejected, matching the CRD and
// webhook patterns — write "4.0" or "4000m".
func CPUMillis(s string) (int64, error) {
	if !cpuQuantityRe.MatchString(s) {
		return 0, fmt.Errorf("cpu %q is invalid: use millicores (500m) or decimal cores (1.0, 0.5)", s)
	}
	if n, ok := strings.CutSuffix(s, "m"); ok {
		v, err := strconv.ParseInt(n, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("cpu %q is invalid: %w", s, err)
		}
		return v, nil
	}
	whole, frac, _ := strings.Cut(s, ".")
	w, err := strconv.ParseInt(whole, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("cpu %q is invalid: %w", s, err)
	}
	if len(frac) > 3 {
		frac = frac[:3]
	}
	for len(frac) < 3 {
		frac += "0"
	}
	f, err := strconv.ParseInt(frac, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("cpu %q is invalid: %w", s, err)
	}
	return w*1000 + f, nil
}

// MemoryMi parses a memory quantity in the settings accept-set to MiB,
// rounding Ki up (mirrors the webhook's parseMemoryMi).
func MemoryMi(s string) (int64, error) {
	m := memoryQuantityRe.FindStringSubmatch(s)
	if m == nil {
		return 0, fmt.Errorf("memory %q is invalid: use a positive integer with Ki, Mi or Gi (e.g. 512Mi, 2Gi)", s)
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("memory %q is invalid: %w", s, err)
	}
	switch m[2] {
	case "Ki":
		return max((n+1023)/1024, 1), nil
	case "Gi":
		return n * 1024, nil
	default:
		return n, nil
	}
}

// ValidateWorkspaceResources checks the four-value model: every value is
// present and well-formed, each maximum is >= its guarantee, and nothing
// exceeds the cluster caps. The first failure is returned as a
// *ResourceError naming the offending field (cpu|cpuLimit|memory|memoryLimit).
func ValidateWorkspaceResources(r WorkspaceResources, caps ResourceCaps) error {
	type cpuField struct{ name, label, val string }
	cpuVals := map[string]int64{}
	for _, f := range []cpuField{{"cpu", "guaranteed CPU", r.CPU}, {"cpuLimit", "maximum CPU", r.CPULimit}} {
		if f.val == "" {
			return &ResourceError{Field: f.name, Message: fmt.Sprintf("%s (%s) is required", f.label, f.name)}
		}
		v, err := CPUMillis(f.val)
		if err != nil {
			return &ResourceError{Field: f.name, Message: fmt.Sprintf("%s (%s): %v", f.label, f.name, err)}
		}
		if caps.MaxCPUMillicores > 0 && v > caps.MaxCPUMillicores {
			return &ResourceError{Field: f.name, Message: fmt.Sprintf(
				"%s %s (%dm) exceeds the cluster maximum %dm (webhooks.maxWorkspaceCPUMillicores)",
				f.label, f.val, v, caps.MaxCPUMillicores)}
		}
		cpuVals[f.name] = v
	}
	memVals := map[string]int64{}
	for _, f := range []cpuField{{"memory", "guaranteed memory", r.Memory}, {"memoryLimit", "maximum memory", r.MemoryLimit}} {
		if f.val == "" {
			return &ResourceError{Field: f.name, Message: fmt.Sprintf("%s (%s) is required", f.label, f.name)}
		}
		v, err := MemoryMi(f.val)
		if err != nil {
			return &ResourceError{Field: f.name, Message: fmt.Sprintf("%s (%s): %v", f.label, f.name, err)}
		}
		if caps.MaxMemoryMi > 0 && v > caps.MaxMemoryMi {
			return &ResourceError{Field: f.name, Message: fmt.Sprintf(
				"%s %s (%dMi) exceeds the cluster maximum %dMi (webhooks.maxWorkspaceMemoryMi)",
				f.label, f.val, v, caps.MaxMemoryMi)}
		}
		memVals[f.name] = v
	}
	if cpuVals["cpuLimit"] < cpuVals["cpu"] {
		return &ResourceError{Field: "cpuLimit", Message: fmt.Sprintf(
			"maximum CPU %s must be >= guaranteed CPU %s", r.CPULimit, r.CPU)}
	}
	if memVals["memoryLimit"] < memVals["memory"] {
		return &ResourceError{Field: "memoryLimit", Message: fmt.Sprintf(
			"maximum memory %s must be >= guaranteed memory %s", r.MemoryLimit, r.Memory)}
	}
	return nil
}

// resourceSettingField maps each resource setting key to its model field.
func resourceSettingField(key string) (func(*WorkspaceResources) *string, bool) {
	switch key {
	case KeyWorkspaceDefaultResourcesCPU.Name():
		return func(r *WorkspaceResources) *string { return &r.CPU }, true
	case KeyWorkspaceDefaultResourcesCPULimit.Name():
		return func(r *WorkspaceResources) *string { return &r.CPULimit }, true
	case KeyWorkspaceDefaultResourcesMemory.Name():
		return func(r *WorkspaceResources) *string { return &r.Memory }, true
	case KeyWorkspaceDefaultResourcesMemoryLimit.Name():
		return func(r *WorkspaceResources) *string { return &r.MemoryLimit }, true
	}
	return nil, false
}

// SetResourceCaps installs the cluster caps (from the API config, which
// Helm sources from webhooks.maxWorkspace*). Saves of the resource
// defaults above a cap are refused, so an admin cannot save a default
// that would make every workspace create fail.
func (s *InstanceService) SetResourceCaps(caps ResourceCaps) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.resourceCaps = caps
}

// ResourceCaps returns the configured cluster caps (zero = uncapped).
func (s *InstanceService) ResourceCaps() ResourceCaps {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.resourceCaps
}

// DefaultWorkspaceResources returns the effective instance defaults for
// all four resource values (helm > DB > schema per key).
func (s *InstanceService) DefaultWorkspaceResources(ctx context.Context) (WorkspaceResources, error) {
	var r WorkspaceResources
	for _, key := range []string{
		KeyWorkspaceDefaultResourcesCPU.Name(), KeyWorkspaceDefaultResourcesCPULimit.Name(),
		KeyWorkspaceDefaultResourcesMemory.Name(), KeyWorkspaceDefaultResourcesMemoryLimit.Name(),
	} {
		v, err := s.GetString(ctx, key)
		if err != nil {
			return WorkspaceResources{}, err
		}
		field, _ := resourceSettingField(key)
		*field(&r) = v
	}
	return r, nil
}

// validateResourcePair is the cross-key check run by Set for the four
// resource keys: the candidate value combined with the other three
// effective values must form a valid model (limit >= request, caps).
// To raise a guarantee above the current maximum, raise the maximum
// first (and vice versa when lowering).
func (s *InstanceService) validateResourcePair(ctx context.Context, key string, value any) error {
	field, ok := resourceSettingField(key)
	if !ok {
		return nil
	}
	str, ok := value.(string)
	if !ok {
		return nil // type error already reported by Validate
	}
	current, err := s.DefaultWorkspaceResources(ctx)
	if err != nil {
		return fmt.Errorf("key %q: read current resource defaults: %w", key, err)
	}
	*field(&current) = str
	if err := ValidateWorkspaceResources(current, s.ResourceCaps()); err != nil {
		return fmt.Errorf("key %q: %w", key, err)
	}
	return nil
}
