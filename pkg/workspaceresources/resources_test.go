package workspaceresources

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

func lr(maxCPU, maxMem string) corev1.LimitRange {
	return corev1.LimitRange{
		ObjectMeta: metav1.ObjectMeta{Name: "workspace-defaults"},
		Spec: corev1.LimitRangeSpec{Limits: []corev1.LimitRangeItem{{
			Type: corev1.LimitTypeContainer,
			Max:  corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(maxCPU), corev1.ResourceMemory: resource.MustParse(maxMem)},
		}}},
	}
}

func TestCompute_GuaranteedAndExplicitMaximum(t *testing.T) {
	got := Compute(&v1.ResourceRequirements{CPU: "1", Memory: "4Gi"})
	if c := got.Limits[corev1.ResourceCPU]; c.Cmp(resource.MustParse("1")) != 0 {
		t.Fatalf("cpu limit = %s, want 1 (no maximum: limit == request, #2548)", c.String())
	}
	got = Compute(&v1.ResourceRequirements{CPU: "1", CPULimit: "2"})
	if c := got.Limits[corev1.ResourceCPU]; c.Cmp(resource.MustParse("2")) != 0 {
		t.Fatalf("explicit cpu limit = %s, want 2", c.String())
	}
	got = Compute(&v1.ResourceRequirements{CPU: "2", CPULimit: "1"})
	if c := got.Requests[corev1.ResourceCPU]; c.Cmp(resource.MustParse("1")) != 0 {
		t.Fatalf("a maximum below the request clamps the request: %s", c.String())
	}
	got = Compute(nil)
	if c := got.Requests[corev1.ResourceCPU]; c.Cmp(resource.MustParse(DefaultCPU)) != 0 {
		t.Fatalf("default cpu request = %s", c.String())
	}
}

// The 2026-12-27 e845e1d1 shape: a 4-CPU limit against a 2-CPU max.
func TestCheckLimitRanges_IncidentShape(t *testing.T) {
	v := CheckLimitRanges(Compute(&v1.ResourceRequirements{CPU: "1", CPULimit: "4", Memory: "1Gi"}), []corev1.LimitRange{lr("2", "16Gi")})
	if v == nil {
		t.Fatal("a 4-CPU limit against a 2-CPU LimitRange max must be a violation")
	}
	if !strings.Contains(v.Error(), "maximum cpu usage per Container is 2, but limit is 4") || v.LimitRange != "workspace-defaults" {
		t.Fatalf("violation text must name the cap and the computed limit: %q", v.Error())
	}
}

func TestCheckLimitRanges_Table(t *testing.T) {
	ratio := corev1.LimitRange{ObjectMeta: metav1.ObjectMeta{Name: "ratio"}, Spec: corev1.LimitRangeSpec{Limits: []corev1.LimitRangeItem{{
		Type: corev1.LimitTypeContainer, MaxLimitRequestRatio: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2")},
	}}}}
	minLR := corev1.LimitRange{ObjectMeta: metav1.ObjectMeta{Name: "min"}, Spec: corev1.LimitRangeSpec{Limits: []corev1.LimitRangeItem{{
		Type: corev1.LimitTypeContainer, Min: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("1Gi")},
	}}}}
	podType := corev1.LimitRange{ObjectMeta: metav1.ObjectMeta{Name: "pod"}, Spec: corev1.LimitRangeSpec{Limits: []corev1.LimitRangeItem{{
		Type: corev1.LimitTypePod, Max: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")},
	}}}}
	cases := []struct {
		name   string
		res    *v1.ResourceRequirements
		ranges []corev1.LimitRange
		want   string // "" = no violation
	}{
		{"within max", &v1.ResourceRequirements{CPU: "1", Memory: "4Gi"}, []corev1.LimitRange{lr("8", "16Gi")}, ""},
		{"memory over max", &v1.ResourceRequirements{CPU: "500m", Memory: "8Gi", MemoryLimit: "32Gi"}, []corev1.LimitRange{lr("8", "16Gi")}, "maximum memory usage per Container is 16Gi, but limit is 32Gi"},
		{"ratio over", &v1.ResourceRequirements{CPU: "1", CPULimit: "4"}, []corev1.LimitRange{ratio}, "cpu max limit to request ratio per Container is 2"},
		{"under min", &v1.ResourceRequirements{Memory: "512Mi"}, []corev1.LimitRange{minLR}, "minimum memory usage per Container is 1Gi, but request is 512Mi"},
		{"pod-type item ignored", &v1.ResourceRequirements{CPU: "1"}, []corev1.LimitRange{podType}, ""},
		{"no ranges", &v1.ResourceRequirements{CPU: "4"}, nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := CheckLimitRanges(Compute(tc.res), tc.ranges)
			if tc.want == "" {
				if v != nil {
					t.Fatalf("want no violation, got %v", v)
				}
				return
			}
			if v == nil || !strings.Contains(v.Error(), tc.want) {
				t.Fatalf("want %q, got %v", tc.want, v)
			}
		})
	}
}
