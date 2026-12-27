// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package workspaceresources is the ONE computation of a workspace
// container's requests and limits (explicit, else request × BurstFactor),
// shared by the controller's pod builder and the API's admission
// pre-check — so the API can refuse a spec the namespace LimitRange
// would refuse at pod create, with the same numbers the controller would
// build (2026-12-27 e845e1d1: a 1-CPU request × 4 = 4 CPU limit against
// a 2-CPU LimitRange max was refused only at pod create, invisibly).
package workspaceresources

import (
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

const (
	// DefaultCPU / DefaultMemory are the request defaults when the spec
	// leaves them empty.
	DefaultCPU    = "500m"
	DefaultMemory = "512Mi"
	// BurstFactor is the limit multiplier when no explicit limit is set.
	BurstFactor = 4
)

// Compute returns the workspace container's resource requirements:
// explicit request/limit when set and parseable, else the defaults and
// request × BurstFactor.
func Compute(r *v1.ResourceRequirements) corev1.ResourceRequirements {
	cpu, memory, cpuLimit, memoryLimit := DefaultCPU, DefaultMemory, "", ""
	if r != nil {
		if r.CPU != "" {
			cpu = r.CPU
		}
		if r.Memory != "" {
			memory = r.Memory
		}
		cpuLimit, memoryLimit = r.CPULimit, r.MemoryLimit
	}
	parseOrDefault := func(s, fallback string) resource.Quantity {
		if q, err := resource.ParseQuantity(s); err == nil {
			return q
		}
		return resource.MustParse(fallback)
	}
	cpuReq := parseOrDefault(cpu, DefaultCPU)
	memReq := parseOrDefault(memory, DefaultMemory)
	limitOr := func(explicit string, req resource.Quantity) resource.Quantity {
		if explicit != "" {
			if q, err := resource.ParseQuantity(explicit); err == nil {
				return q
			}
		}
		return MultiplyQuantity(req, BurstFactor)
	}
	return corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceCPU: cpuReq, corev1.ResourceMemory: memReq},
		Limits: corev1.ResourceList{
			corev1.ResourceCPU:    limitOr(cpuLimit, cpuReq),
			corev1.ResourceMemory: limitOr(memoryLimit, memReq),
		},
	}
}

// MultiplyQuantity scales q by factor, keeping its format.
func MultiplyQuantity(q resource.Quantity, factor int64) resource.Quantity {
	if q.Format == resource.DecimalSI {
		return *resource.NewMilliQuantity(q.MilliValue()*factor, resource.DecimalSI)
	}
	return *resource.NewQuantity(q.Value()*factor, q.Format)
}

// LimitRangeViolation names every way reqs breaks a Container-type
// LimitRange item (max, min, maxLimitRequestRatio), in the apiserver's own
// vocabulary so the user can act on it.
type LimitRangeViolation struct {
	LimitRange string
	Problems   []string
}

func (v *LimitRangeViolation) Error() string {
	return fmt.Sprintf("workspace resources exceed the namespace LimitRange %q: %s", v.LimitRange, strings.Join(v.Problems, "; "))
}

// CheckLimitRanges returns the first LimitRange the container
// requirements violate, or nil. Only Container-type items apply (the
// workspace container's own requests/limits).
func CheckLimitRanges(reqs corev1.ResourceRequirements, ranges []corev1.LimitRange) *LimitRangeViolation {
	for _, lr := range ranges {
		var problems []string
		for _, item := range lr.Spec.Limits {
			if item.Type != corev1.LimitTypeContainer {
				continue
			}
			for _, res := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
				lim, hasLim := reqs.Limits[res]
				req, hasReq := reqs.Requests[res]
				if max, ok := item.Max[res]; ok && hasLim && lim.Cmp(max) > 0 {
					problems = append(problems, fmt.Sprintf("maximum %s usage per Container is %s, but limit is %s", res, max.String(), lim.String()))
				}
				if min, ok := item.Min[res]; ok && hasReq && req.Cmp(min) < 0 {
					problems = append(problems, fmt.Sprintf("minimum %s usage per Container is %s, but request is %s", res, min.String(), req.String()))
				}
				if ratio, ok := item.MaxLimitRequestRatio[res]; ok && hasLim && hasReq && req.MilliValue() > 0 {
					got := float64(lim.MilliValue()) / float64(req.MilliValue())
					if got > float64(ratio.MilliValue())/1000.0 {
						problems = append(problems, fmt.Sprintf("%s max limit to request ratio per Container is %s, but provided ratio is %.6f", res, ratio.String(), got))
					}
				}
			}
		}
		if len(problems) > 0 {
			return &LimitRangeViolation{LimitRange: lr.Name, Problems: problems}
		}
	}
	return nil
}
