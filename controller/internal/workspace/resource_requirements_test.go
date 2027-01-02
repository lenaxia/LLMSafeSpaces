package workspace

import (
	"testing"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

func assertQuantityEqual(t *testing.T, expected string, actual resource.Quantity) {
	t.Helper()
	exp := resource.MustParse(expected)
	if exp.Cmp(actual) != 0 {
		t.Errorf("expected %s, got %s", exp.String(), actual.String())
	}
}

// Explicit limits (design 0083_2026-12-27_explicit-workspace-limits): a CR
// stating nothing gets the CRD default request and limit == request —
// never a hidden multiple.
func TestResourceRequirements_NoResources_GuaranteedAtCRDDefaults(t *testing.T) {
	ws := &v1.Workspace{}
	rr := resourceRequirementsFor(ws)

	assertQuantityEqual(t, "500m", rr.Requests[corev1.ResourceCPU])
	assertQuantityEqual(t, "512Mi", rr.Requests[corev1.ResourceMemory])
	assertQuantityEqual(t, "500m", rr.Limits[corev1.ResourceCPU])
	assertQuantityEqual(t, "512Mi", rr.Limits[corev1.ResourceMemory])

	// Ephemeral storage is intentionally NOT set on the pod — see
	// resourceRequirementsFor docstring. Assert it stays absent so the
	// pod inherits node defaults / kubelet eviction behavior.
	if _, ok := rr.Requests[corev1.ResourceEphemeralStorage]; ok {
		t.Error("ephemeral-storage must not be present in Requests")
	}
	if _, ok := rr.Limits[corev1.ResourceEphemeralStorage]; ok {
		t.Error("ephemeral-storage must not be present in Limits")
	}
}

func TestResourceRequirements_CustomRequestEmptyLimit(t *testing.T) {
	ws := &v1.Workspace{
		Spec: v1.WorkspaceSpec{
			Resources: &v1.ResourceRequirements{
				CPU:    "1000m",
				Memory: "1Gi",
			},
		},
	}
	rr := resourceRequirementsFor(ws)

	assertQuantityEqual(t, "1000m", rr.Requests[corev1.ResourceCPU])
	assertQuantityEqual(t, "1Gi", rr.Requests[corev1.ResourceMemory])
	// No stated maximum → limit == request (no derived burst).
	assertQuantityEqual(t, "1000m", rr.Limits[corev1.ResourceCPU])
	assertQuantityEqual(t, "1Gi", rr.Limits[corev1.ResourceMemory])
}

// The owner-decision defaults the API writes into every new CR render
// verbatim: 2Gi/16Gi memory, 500m/4 CPU.
func TestResourceRequirements_OwnerDefaultsRenderVerbatim(t *testing.T) {
	ws := &v1.Workspace{Spec: v1.WorkspaceSpec{Resources: &v1.ResourceRequirements{
		CPU: "500m", CPULimit: "4.0", Memory: "2Gi", MemoryLimit: "16Gi",
	}}}
	rr := resourceRequirementsFor(ws)
	assertQuantityEqual(t, "500m", rr.Requests[corev1.ResourceCPU])
	assertQuantityEqual(t, "4", rr.Limits[corev1.ResourceCPU])
	assertQuantityEqual(t, "2Gi", rr.Requests[corev1.ResourceMemory])
	assertQuantityEqual(t, "16Gi", rr.Limits[corev1.ResourceMemory])
}

// A limit below its request (webhook bypassed) clamps the request down so
// the kubelet does not reject the pod.
func TestResourceRequirements_LimitBelowRequest_ClampsRequest(t *testing.T) {
	ws := &v1.Workspace{Spec: v1.WorkspaceSpec{Resources: &v1.ResourceRequirements{
		CPU: "2000m", CPULimit: "1000m", Memory: "8Gi", MemoryLimit: "4Gi",
	}}}
	rr := resourceRequirementsFor(ws)
	assertQuantityEqual(t, "1000m", rr.Requests[corev1.ResourceCPU])
	assertQuantityEqual(t, "1000m", rr.Limits[corev1.ResourceCPU])
	assertQuantityEqual(t, "4Gi", rr.Requests[corev1.ResourceMemory])
	assertQuantityEqual(t, "4Gi", rr.Limits[corev1.ResourceMemory])
}

func TestResourceRequirements_CustomBoth(t *testing.T) {
	ws := &v1.Workspace{
		Spec: v1.WorkspaceSpec{
			Resources: &v1.ResourceRequirements{
				CPU:         "500m",
				Memory:      "512Mi",
				CPULimit:    "1000m",
				MemoryLimit: "1Gi",
			},
		},
	}
	rr := resourceRequirementsFor(ws)

	assertQuantityEqual(t, "500m", rr.Requests[corev1.ResourceCPU])
	assertQuantityEqual(t, "512Mi", rr.Requests[corev1.ResourceMemory])
	assertQuantityEqual(t, "1000m", rr.Limits[corev1.ResourceCPU])
	assertQuantityEqual(t, "1Gi", rr.Limits[corev1.ResourceMemory])
}

func TestResourceRequirements_LimitEqualsRequest_Allowed(t *testing.T) {
	ws := &v1.Workspace{
		Spec: v1.WorkspaceSpec{
			Resources: &v1.ResourceRequirements{
				CPU:         "500m",
				Memory:      "512Mi",
				CPULimit:    "500m",
				MemoryLimit: "512Mi",
			},
		},
	}
	rr := resourceRequirementsFor(ws)

	// Guaranteed QoS: limit = request
	assertQuantityEqual(t, "500m", rr.Limits[corev1.ResourceCPU])
	assertQuantityEqual(t, "512Mi", rr.Limits[corev1.ResourceMemory])
}

func TestResourceRequirements_EmptyRequestCustomLimit(t *testing.T) {
	ws := &v1.Workspace{
		Spec: v1.WorkspaceSpec{
			Resources: &v1.ResourceRequirements{
				MemoryLimit: "4Gi",
				CPULimit:    "4000m",
			},
		},
	}
	rr := resourceRequirementsFor(ws)

	// Request uses defaults, limit uses custom
	assertQuantityEqual(t, "500m", rr.Requests[corev1.ResourceCPU])
	assertQuantityEqual(t, "512Mi", rr.Requests[corev1.ResourceMemory])
	assertQuantityEqual(t, "4000m", rr.Limits[corev1.ResourceCPU])
	assertQuantityEqual(t, "4Gi", rr.Limits[corev1.ResourceMemory])
}

func TestResourceRequirements_InvalidCPU_FallsBackToDefault(t *testing.T) {
	ws := &v1.Workspace{
		Spec: v1.WorkspaceSpec{
			Resources: &v1.ResourceRequirements{
				CPU: "not-a-quantity",
			},
		},
	}
	rr := resourceRequirementsFor(ws)

	// Falls back to the CRD default request; no limit stated → == request.
	assertQuantityEqual(t, "500m", rr.Requests[corev1.ResourceCPU])
	assertQuantityEqual(t, "500m", rr.Limits[corev1.ResourceCPU])
}

func TestResourceRequirements_InvalidLimit_FallsBackToRequest(t *testing.T) {
	ws := &v1.Workspace{
		Spec: v1.WorkspaceSpec{
			Resources: &v1.ResourceRequirements{
				CPU:      "1000m",
				CPULimit: "not-valid",
			},
		},
	}
	rr := resourceRequirementsFor(ws)

	// Request is valid; an unparseable limit is no stated maximum → == request.
	assertQuantityEqual(t, "1000m", rr.Requests[corev1.ResourceCPU])
	assertQuantityEqual(t, "1000m", rr.Limits[corev1.ResourceCPU])
}
