// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package settings

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// harness_enabled_test.go — tsk-torrid-sapling-kicks: the PUT-time
// validation of harness.enabled. Before this change TypeStrings had no
// element vocabulary, so PUT /admin/settings/harness.enabled accepted
// ANY string list and EnabledHarnesses silently dropped unknown ids on
// read (a typo'd "pl" hid pi with no error anywhere).

func harnessDef(t *testing.T) SettingDef {
	t.Helper()
	def, ok := InstanceSettingIndex()[KeyHarnessEnabled.Name()]
	if !ok {
		t.Fatalf("%s missing from the instance schema", KeyHarnessEnabled.Name())
	}
	return def
}

// The schema carries the registry vocabulary (the admin UI and the
// MCP tools render the offer from it — no hand-spelled harness list).
func TestHarnessEnabled_SchemaCarriesRegistryVocabulary(t *testing.T) {
	def := harnessDef(t)
	want := agent.HarnessTypeNames()
	if strings.Join(def.Enum, ",") != strings.Join(want, ",") {
		t.Fatalf("harness.enabled Enum = %v, want the registry's %v", def.Enum, want)
	}
	if len(def.Locked) != 1 || def.Locked[0] != string(agent.AgentTypeOpenCode) {
		t.Fatalf("harness.enabled Locked = %v, want [opencode]", def.Locked)
	}
}

func TestHarnessEnabled_ValidateAcceptsRegistryIDs(t *testing.T) {
	def := harnessDef(t)
	for _, v := range []any{
		[]string{"opencode"},
		[]string{"opencode", "pi"},
		[]any{"opencode", "pi"},
		[]any{"pi"}, // opencode-less is normalized, not rejected (see below)
	} {
		if err := Validate(def, Normalize(def, v)); err != nil {
			t.Errorf("Validate(%v) = %v, want nil", v, err)
		}
	}
}

func TestHarnessEnabled_ValidateRejectsUnknownIDsNamingTheValidOnes(t *testing.T) {
	def := harnessDef(t)
	for _, v := range []any{
		[]any{"opencode", "pl"},
		[]any{"claude-code"},
		[]string{"opencode", "PI"}, // case matters: the CRD enum is exact
		[]any{"opencode", ""},
	} {
		err := Validate(def, Normalize(def, v))
		if err == nil {
			t.Errorf("Validate(%v) = nil, want an unknown-id rejection", v)
			continue
		}
		msg := err.Error()
		for _, h := range agent.HarnessTypeNames() {
			if !strings.Contains(msg, h) {
				t.Errorf("rejection %q does not name valid id %q", msg, h)
			}
		}
		if !strings.Contains(msg, "harness.enabled") {
			t.Errorf("rejection %q does not name the key", msg)
		}
	}
}

func TestHarnessEnabled_RejectionNamesEveryUnknownID(t *testing.T) {
	def := harnessDef(t)
	err := Validate(def, Normalize(def, []any{"foo", "opencode", "bar"}))
	if err == nil {
		t.Fatal("want rejection")
	}
	if !strings.Contains(err.Error(), `"foo"`) || !strings.Contains(err.Error(), `"bar"`) {
		t.Fatalf("rejection %q must name both unknown ids", err)
	}
}

func TestHarnessEnabled_NormalizeKeepsLockedAndCanonicalOrder(t *testing.T) {
	def := harnessDef(t)
	cases := []struct {
		in   any
		want string
	}{
		{[]any{"pi"}, "opencode,pi"},
		{[]any{"pi", "opencode"}, "opencode,pi"},
		{[]any{"pi", "pi", " opencode "}, "opencode,pi"},
		{[]string{}, "opencode"},
		{[]any{}, "opencode"},
	}
	for _, c := range cases {
		got, ok := Normalize(def, c.in).([]string)
		if !ok {
			t.Fatalf("Normalize(%v) = %T, want []string", c.in, Normalize(def, c.in))
		}
		if strings.Join(got, ",") != c.want {
			t.Errorf("Normalize(%v) = %v, want %s", c.in, got, c.want)
		}
	}
}

// Non-vocabulary TypeStrings settings are untouched (the allowed-dirs
// list is free-form by design).
func TestHarnessEnabled_FreeFormStringsUnaffected(t *testing.T) {
	def := InstanceSettingIndex()[KeyWorkspaceAllowedExternalDirs.Name()]
	in := []any{"/tmp/*", "/tmp/*", "/data/**"}
	if got := Normalize(def, in); len(got.([]any)) != 3 {
		t.Fatalf("free-form strings normalized: %v", got)
	}
	if err := Validate(def, in); err != nil {
		t.Fatalf("free-form strings rejected: %v", err)
	}
}

// The service-level round trip: Set rejects (nothing persisted), and
// an accepted write persists the normalized effective list.
func TestHarnessEnabled_InstanceServiceSetRoundTrip(t *testing.T) {
	store := newMockStore()
	svc := NewInstanceService(store, nil)
	ctx := context.Background()

	if err := svc.Set(ctx, KeyHarnessEnabled.Name(), []any{"opencode", "nope"}); err == nil {
		t.Fatal("Set accepted an unknown harness id")
	}
	if _, persisted := store.data[KeyHarnessEnabled.Name()]; persisted {
		t.Fatal("a rejected write reached the store")
	}

	if err := svc.Set(ctx, KeyHarnessEnabled.Name(), []any{"pi"}); err != nil {
		t.Fatalf("Set([pi]) = %v", err)
	}
	var stored []string
	if err := json.Unmarshal(store.data[KeyHarnessEnabled.Name()], &stored); err != nil {
		t.Fatal(err)
	}
	if strings.Join(stored, ",") != "opencode,pi" {
		t.Fatalf("stored %v, want the effective [opencode pi]", stored)
	}
	got, err := svc.GetStrings(ctx, KeyHarnessEnabled.Name())
	if err != nil || strings.Join(got, ",") != "opencode,pi" {
		t.Fatalf("GetStrings = %v, %v", got, err)
	}
}
