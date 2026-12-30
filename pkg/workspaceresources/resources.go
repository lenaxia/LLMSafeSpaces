// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package workspaceresources is the ONE computation of a workspace
// container's requests and limits (explicit maximum, else limit == request),
// shared by the controller's pod builder and the API's admission
// pre-check — so the API can refuse a spec the namespace LimitRange
// would refuse at pod create, with the same numbers the controller would
// build (2026-12-27 e845e1d1: a 4-CPU limit against a 2-CPU LimitRange
// max was refused only at pod create, invisibly). #2548 removed the hidden
// 4x burst; the rule here mirrors it exactly.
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
)

// Compute returns the workspace container's resource requirements (#2548):
// the request is the guaranteed amount (the spec's when set and parseable,
// else the default); the limit is the explicit maximum when it parses, else
// the request (Guaranteed QoS). A maximum below the request clamps the
// request down to it.
func Compute(r *v1.ResourceRequirements) corev1.ResourceRequirements {
	cpuReq, memReq := resource.MustParse(DefaultCPU), resource.MustParse(DefaultMemory)
	var cpuLimit, memoryLimit string
	if r != nil {
		if q, err := resource.ParseQuantity(r.CPU); r.CPU != "" && err == nil {
			cpuReq = q
		}
		if q, err := resource.ParseQuantity(r.Memory); r.Memory != "" && err == nil {
			memReq = q
		}
		cpuLimit, memoryLimit = r.CPULimit, r.MemoryLimit
	}
	cpuReq, cpuLim := ExplicitLimit(cpuReq, cpuLimit)
	memReq, memLim := ExplicitLimit(memReq, memoryLimit)
	return corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceCPU: cpuReq, corev1.ResourceMemory: memReq},
		Limits:   corev1.ResourceList{corev1.ResourceCPU: cpuLim, corev1.ResourceMemory: memLim},
	}
}

// ExplicitLimit resolves one resource's (request, limit) pair: the stated
// limit when it parses, else limit == request. A limit below the request
// clamps the request down to it.
func ExplicitLimit(req resource.Quantity, limit string) (resource.Quantity, resource.Quantity) {
	lim := req.DeepCopy()
	if limit != "" {
		if q, err := resource.ParseQuantity(limit); err == nil {
			lim = q
		}
	}
	if lim.Cmp(req) < 0 {
		req = lim.DeepCopy()
	}
	return req, lim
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
