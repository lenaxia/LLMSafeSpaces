// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package settings

import (
	"context"
	"encoding/json"
	"errors"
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

// tsk-crimson-tanker-endures (owner directive 2026-12-28: "pi
// supported by default"): the UNSET default offers pi; the registry
// Key and the schema def agree.
func TestHarnessEnabled_UnsetDefaultIsOpencodeAndPi(t *testing.T) {
	want := []string{"opencode", "pi"}
	if got, _ := KeyHarnessEnabled.Default().([]string); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("KeyHarnessEnabled default = %v, want %v", KeyHarnessEnabled.Default(), want)
	}
	if got, _ := harnessDef(t).Default.([]string); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("schema harness.enabled default = %v, want %v", harnessDef(t).Default, want)
	}
	// Read through the service with nothing stored: the default is served.
	svc := NewInstanceService(newMockStore(), nil)
	got, err := svc.GetStrings(context.Background(), KeyHarnessEnabled.Name())
	if err != nil {
		t.Fatalf("GetStrings: %v", err)
	}
	if strings.Join(got, ",") != "opencode,pi" {
		t.Fatalf("unset harness.enabled reads %v, want [opencode pi]", got)
	}
}

// An explicitly stored value is the operator's: Seed never rewrites it
// — not even when it holds the OLD default (the operator who withdrew
// pi with harness_enabled_set ["opencode"]).
func TestHarnessEnabled_SeedKeepsExplicitlyStoredValues(t *testing.T) {
	for _, stored := range []string{`["opencode"]`, `["opencode","pi"]`, `["pi","opencode"]`} {
		store := newMockSeedStore()
		store.data[KeyHarnessEnabled.Name()] = json.RawMessage(stored)
		store.touched = map[string]bool{KeyHarnessEnabled.Name(): true}
		res, err := Seed(context.Background(), store, nil)
		if err != nil {
			t.Fatalf("Seed: %v", err)
		}
		if got := string(store.data[KeyHarnessEnabled.Name()]); got != stored {
			t.Errorf("explicit %s rewritten to %s", stored, got)
		}
		if res.Upgraded != 0 {
			t.Errorf("explicit %s: Upgraded = %d, want 0", stored, res.Upgraded)
		}
	}
}

// The never-edited seed of the PREVIOUS default (["opencode"], seeded
// at first boot by Seed itself) is the unset default in all but
// storage: Seed upgrades it to the new default. Any other untouched
// value is left alone.
func TestHarnessEnabled_SeedUpgradesUntouchedOldDefault(t *testing.T) {
	store := newMockSeedStore()
	store.data[KeyHarnessEnabled.Name()] = json.RawMessage(`["opencode"]`)
	res, err := Seed(context.Background(), store, nil)
	if err != nil {
		t.Fatalf("Seed: %v", err)
	}
	var got []string
	if err := json.Unmarshal(store.data[KeyHarnessEnabled.Name()], &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if strings.Join(got, ",") != "opencode,pi" {
		t.Fatalf("untouched old-default seed = %v, want upgraded to [opencode pi]", got)
	}
	if res.Upgraded != 1 {
		t.Fatalf("Upgraded = %d, want 1", res.Upgraded)
	}

	// An untouched row holding something that was never a default stays.
	store = newMockSeedStore()
	store.data[KeyHarnessEnabled.Name()] = json.RawMessage(`["pi"]`)
	if _, err := Seed(context.Background(), store, nil); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	if got := string(store.data[KeyHarnessEnabled.Name()]); got != `["pi"]` {
		t.Fatalf("non-default untouched value rewritten to %s", got)
	}
}

func TestSeed_UpgradeErrorFailsSeed(t *testing.T) {
	store := newMockSeedStore()
	store.data[KeyHarnessEnabled.Name()] = json.RawMessage(`["opencode"]`)
	store.upgradeErr = errors.New("boom")
	if _, err := Seed(context.Background(), store, nil); err == nil {
		t.Fatal("Seed must surface the store's upgrade error")
	}
}
