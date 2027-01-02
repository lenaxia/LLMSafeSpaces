// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package settings

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// Owner decision 2026-12-27 (explicit workspace limits): the defaults are
// guaranteed 2Gi / 500m, maximum 16Gi / 4 cores — overcommit stays, but
// it is now a visible pair of settings instead of a hidden 4x constant.
func TestInstanceSettings_ExplicitResourceDefaults(t *testing.T) {
	idx := InstanceSettingIndex()
	want := map[string]string{
		KeyWorkspaceDefaultResourcesMemory.Name():      "2Gi",
		KeyWorkspaceDefaultResourcesMemoryLimit.Name(): "16Gi",
		KeyWorkspaceDefaultResourcesCPU.Name():         "500m",
		KeyWorkspaceDefaultResourcesCPULimit.Name():    "4.0",
	}
	for key, def := range want {
		d, ok := idx[key]
		if !ok {
			t.Fatalf("setting %q missing from InstanceSettings", key)
		}
		if d.Default != def {
			t.Errorf("%s default = %v, want %q", key, d.Default, def)
		}
	}
}

// The labels must say what each value IS: the request is the guarantee
// the scheduler packs by; the limit is the most a workspace can use.
func TestInstanceSettings_ResourceLabelsAreTruthful(t *testing.T) {
	idx := InstanceSettingIndex()
	cases := map[string][]string{
		KeyWorkspaceDefaultResourcesMemory.Name():      {"Guaranteed memory", "scheduler packs by"},
		KeyWorkspaceDefaultResourcesCPU.Name():         {"Guaranteed CPU", "scheduler packs by"},
		KeyWorkspaceDefaultResourcesMemoryLimit.Name(): {"Maximum memory", "can use"},
		KeyWorkspaceDefaultResourcesCPULimit.Name():    {"Maximum CPU", "can use"},
	}
	for key, needles := range cases {
		d := idx[key]
		text := d.Label + " " + d.Description
		for _, n := range needles {
			if !strings.Contains(text, n) {
				t.Errorf("%s label/description %q missing %q", key, text, n)
			}
		}
		if strings.Contains(strings.ToLower(d.Label+d.Description), "4×") || strings.Contains(d.Description, "4x") {
			t.Errorf("%s still describes a derived 4x limit: %q", key, text)
		}
	}
	// The request keys must no longer be described as a limit.
	for _, key := range []string{KeyWorkspaceDefaultResourcesMemory.Name(), KeyWorkspaceDefaultResourcesCPU.Name()} {
		if strings.Contains(idx[key].Description, "limit (e.g.") {
			t.Errorf("%s description still calls the request a limit: %q", key, idx[key].Description)
		}
	}
}

func TestValidateWorkspaceResources_HappyPaths(t *testing.T) {
	caps := ResourceCaps{MaxCPUMillicores: 16000, MaxMemoryMi: 65536}
	cases := []WorkspaceResources{
		{CPU: "500m", CPULimit: "4.0", Memory: "2Gi", MemoryLimit: "16Gi"}, // owner defaults
		{CPU: "1.0", CPULimit: "1000m", Memory: "4Gi", MemoryLimit: "4Gi"}, // Guaranteed QoS (limit == request)
		{CPU: "16.0", CPULimit: "16000m", Memory: "64Gi", MemoryLimit: "65536Mi"},
		{CPU: "4.0", CPULimit: "4.0", Memory: "4Gi", MemoryLimit: "16Gi"}, // owner DB value 4Gi + default limit
	}
	for _, r := range cases {
		if err := ValidateWorkspaceResources(r, caps); err != nil {
			t.Errorf("ValidateWorkspaceResources(%+v) = %v, want nil", r, err)
		}
	}
	// Zero caps = uncapped.
	if err := ValidateWorkspaceResources(WorkspaceResources{CPU: "100.0", CPULimit: "200.0", Memory: "1024Gi", MemoryLimit: "2048Gi"}, ResourceCaps{}); err != nil {
		t.Errorf("uncapped validation failed: %v", err)
	}
}

func TestValidateWorkspaceResources_UnhappyPaths(t *testing.T) {
	caps := ResourceCaps{MaxCPUMillicores: 16000, MaxMemoryMi: 65536}
	cases := []struct {
		name  string
		r     WorkspaceResources
		field string
		frag  string
	}{
		{"memory limit below request", WorkspaceResources{CPU: "500m", CPULimit: "4.0", Memory: "8Gi", MemoryLimit: "4Gi"}, "memoryLimit", "must be >= guaranteed memory"},
		{"cpu limit below request", WorkspaceResources{CPU: "2.0", CPULimit: "1000m", Memory: "2Gi", MemoryLimit: "16Gi"}, "cpuLimit", "must be >= guaranteed CPU"},
		{"memory limit above cap", WorkspaceResources{CPU: "500m", CPULimit: "4.0", Memory: "2Gi", MemoryLimit: "128Gi"}, "memoryLimit", "exceeds the cluster maximum 65536Mi"},
		{"memory request above cap", WorkspaceResources{CPU: "500m", CPULimit: "4.0", Memory: "128Gi", MemoryLimit: "128Gi"}, "memory", "exceeds the cluster maximum"},
		{"cpu limit above cap", WorkspaceResources{CPU: "500m", CPULimit: "32.0", Memory: "2Gi", MemoryLimit: "16Gi"}, "cpuLimit", "exceeds the cluster maximum 16000m"},
		{"cpu request above cap", WorkspaceResources{CPU: "17.0", CPULimit: "17.0", Memory: "2Gi", MemoryLimit: "16Gi"}, "cpu", "exceeds the cluster maximum"},
		{"malformed memory", WorkspaceResources{CPU: "500m", CPULimit: "4.0", Memory: "2GB", MemoryLimit: "16Gi"}, "memory", "invalid"},
		{"malformed cpu limit", WorkspaceResources{CPU: "500m", CPULimit: "4", Memory: "2Gi", MemoryLimit: "16Gi"}, "cpuLimit", "invalid"},
		{"empty limit", WorkspaceResources{CPU: "500m", CPULimit: "4.0", Memory: "2Gi", MemoryLimit: ""}, "memoryLimit", "required"},
		{"empty request", WorkspaceResources{CPU: "", CPULimit: "4.0", Memory: "2Gi", MemoryLimit: "16Gi"}, "cpu", "required"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateWorkspaceResources(tc.r, caps)
			if err == nil {
				t.Fatalf("expected error for %+v", tc.r)
			}
			var re *ResourceError
			if !errors.As(err, &re) {
				t.Fatalf("error %v is not a *ResourceError", err)
			}
			if re.Field != tc.field {
				t.Errorf("field = %q, want %q (err %v)", re.Field, tc.field, err)
			}
			if !strings.Contains(err.Error(), tc.frag) {
				t.Errorf("error %q missing %q", err.Error(), tc.frag)
			}
		})
	}
}

func TestQuantityHelpers(t *testing.T) {
	for in, want := range map[string]int64{"500m": 500, "4.0": 4000, "0.5": 500, "1.25": 1250, "16000m": 16000} {
		got, err := CPUMillis(in)
		if err != nil || got != want {
			t.Errorf("CPUMillis(%q) = %d,%v want %d", in, got, err, want)
		}
	}
	for in, want := range map[string]int64{"2Gi": 2048, "512Mi": 512, "1Ki": 1, "16Gi": 16384} {
		got, err := MemoryMi(in)
		if err != nil || got != want {
			t.Errorf("MemoryMi(%q) = %d,%v want %d", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "4", "0m", "-1m", "abc"} {
		if _, err := CPUMillis(bad); err == nil {
			t.Errorf("CPUMillis(%q) should fail", bad)
		}
	}
	for _, bad := range []string{"", "2G", "0Gi", "1.5Gi"} {
		if _, err := MemoryMi(bad); err == nil {
			t.Errorf("MemoryMi(%q) should fail", bad)
		}
	}
}

// --- InstanceService cross-key validation (limit >= request, caps) ---

func TestInstanceService_Set_RejectsMemoryLimitBelowRequest(t *testing.T) {
	svc := newTestService(newMockStore())
	ctx := context.Background()
	// Request default is 2Gi: a 1Gi maximum is below the guarantee.
	err := svc.Set(ctx, KeyWorkspaceDefaultResourcesMemoryLimit.Name(), "1Gi")
	if err == nil || !strings.Contains(err.Error(), "must be >= guaranteed memory") {
		t.Fatalf("Set(memoryLimit=1Gi) = %v, want limit>=request rejection", err)
	}
	if got, _ := svc.GetString(ctx, KeyWorkspaceDefaultResourcesMemoryLimit.Name()); got != "16Gi" {
		t.Errorf("rejected write persisted: memoryLimit = %q", got)
	}
}

func TestInstanceService_Set_RejectsRequestAboveSavedLimit(t *testing.T) {
	svc := newTestService(newMockStore())
	ctx := context.Background()
	if err := svc.Set(ctx, KeyWorkspaceDefaultResourcesMemoryLimit.Name(), "8Gi"); err != nil {
		t.Fatalf("Set(memoryLimit=8Gi): %v", err)
	}
	err := svc.Set(ctx, KeyWorkspaceDefaultResourcesMemory.Name(), "12Gi")
	if err == nil || !strings.Contains(err.Error(), "must be >= guaranteed memory") {
		t.Fatalf("Set(memory=12Gi) with limit 8Gi = %v, want rejection", err)
	}
	// CPU: request above the 4-core default maximum.
	err = svc.Set(ctx, KeyWorkspaceDefaultResourcesCPU.Name(), "6.0")
	if err == nil || !strings.Contains(err.Error(), "must be >= guaranteed CPU") {
		t.Fatalf("Set(cpu=6.0) with default limit 4.0 = %v, want rejection", err)
	}
}

func TestInstanceService_Set_AcceptsConsistentPairs(t *testing.T) {
	svc := newTestService(newMockStore())
	ctx := context.Background()
	// Owner's live DB value: 4Gi guaranteed, default 16Gi maximum.
	if err := svc.Set(ctx, KeyWorkspaceDefaultResourcesMemory.Name(), "4Gi"); err != nil {
		t.Fatalf("Set(memory=4Gi): %v", err)
	}
	// Guaranteed QoS: limit == request is legal.
	if err := svc.Set(ctx, KeyWorkspaceDefaultResourcesMemoryLimit.Name(), "4Gi"); err != nil {
		t.Fatalf("Set(memoryLimit=4Gi): %v", err)
	}
	if err := svc.Set(ctx, KeyWorkspaceDefaultResourcesCPULimit.Name(), "2000m"); err != nil {
		t.Fatalf("Set(cpuLimit=2000m): %v", err)
	}
}

func TestInstanceService_Set_RejectsDefaultsAboveCaps(t *testing.T) {
	svc := newTestService(newMockStore())
	svc.SetResourceCaps(ResourceCaps{MaxCPUMillicores: 8000, MaxMemoryMi: 32768})
	ctx := context.Background()
	err := svc.Set(ctx, KeyWorkspaceDefaultResourcesMemoryLimit.Name(), "64Gi")
	if err == nil || !strings.Contains(err.Error(), "exceeds the cluster maximum 32768Mi") {
		t.Fatalf("Set(memoryLimit=64Gi) under 32768Mi cap = %v, want cap rejection", err)
	}
	err = svc.Set(ctx, KeyWorkspaceDefaultResourcesCPULimit.Name(), "16.0")
	if err == nil || !strings.Contains(err.Error(), "exceeds the cluster maximum 8000m") {
		t.Fatalf("Set(cpuLimit=16.0) under 8000m cap = %v, want cap rejection", err)
	}
	if err := svc.Set(ctx, KeyWorkspaceDefaultResourcesMemoryLimit.Name(), "32Gi"); err != nil {
		t.Fatalf("Set(memoryLimit=32Gi) at the cap: %v", err)
	}
}

func TestInstanceService_DefaultWorkspaceResources(t *testing.T) {
	store := newMockStore()
	svc := newTestService(store)
	ctx := context.Background()
	got, err := svc.DefaultWorkspaceResources(ctx)
	if err != nil {
		t.Fatalf("DefaultWorkspaceResources: %v", err)
	}
	want := WorkspaceResources{CPU: "500m", CPULimit: "4.0", Memory: "2Gi", MemoryLimit: "16Gi"}
	if got != want {
		t.Errorf("schema-default resources = %+v, want %+v", got, want)
	}
	// Owner's live state: memory=4Gi saved in the DB, no memoryLimit saved.
	if err := svc.Set(ctx, KeyWorkspaceDefaultResourcesMemory.Name(), "4Gi"); err != nil {
		t.Fatal(err)
	}
	got, _ = svc.DefaultWorkspaceResources(ctx)
	want = WorkspaceResources{CPU: "500m", CPULimit: "4.0", Memory: "4Gi", MemoryLimit: "16Gi"}
	if got != want {
		t.Errorf("DB memory=4Gi resources = %+v, want %+v", got, want)
	}
}
