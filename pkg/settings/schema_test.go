// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package settings

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
)

func TestSchemaVersion(t *testing.T) {
	if SchemaVersion < 1 {
		t.Errorf("SchemaVersion must be >= 1, got %d", SchemaVersion)
	}
}

func TestInstanceSettings_AllHaveTier2(t *testing.T) {
	for _, def := range InstanceSettings() {
		if def.Tier != 2 {
			t.Errorf("instance setting %q has tier %d, expected 2", def.Key, def.Tier)
		}
	}
}

func TestUserSettings_AllHaveTier3(t *testing.T) {
	for _, def := range UserSettings() {
		if def.Tier != 3 {
			t.Errorf("user setting %q has tier %d, expected 3", def.Key, def.Tier)
		}
	}
}

func TestInstanceSettings_UniqueKeys(t *testing.T) {
	seen := make(map[string]bool)
	for _, def := range InstanceSettings() {
		if seen[def.Key] {
			t.Errorf("duplicate instance setting key: %q", def.Key)
		}
		seen[def.Key] = true
	}
}

func TestUserSettings_UniqueKeys(t *testing.T) {
	seen := make(map[string]bool)
	for _, def := range UserSettings() {
		if seen[def.Key] {
			t.Errorf("duplicate user setting key: %q", def.Key)
		}
		seen[def.Key] = true
	}
}

func TestAllSettings_NoKeyOverlap(t *testing.T) {
	seen := make(map[string]bool)
	for _, def := range AllSettings() {
		if seen[def.Key] {
			t.Errorf("key %q appears in both instance and user settings", def.Key)
		}
		seen[def.Key] = true
	}
}

func TestInstanceSettings_DefaultsPassValidation(t *testing.T) {
	for _, def := range InstanceSettings() {
		if err := Validate(def, def.Default); err != nil {
			t.Errorf("instance setting %q default fails validation: %v", def.Key, err)
		}
	}
}

func TestUserSettings_DefaultsPassValidation(t *testing.T) {
	for _, def := range UserSettings() {
		if err := Validate(def, def.Default); err != nil {
			t.Errorf("user setting %q default fails validation: %v", def.Key, err)
		}
	}
}

func TestAllSettings_HaveRequiredFields(t *testing.T) {
	for _, def := range AllSettings() {
		if def.Key == "" {
			t.Error("setting with empty key")
		}
		if def.Type == "" {
			t.Errorf("setting %q has empty type", def.Key)
		}
		if def.Category == "" {
			t.Errorf("setting %q has empty category", def.Key)
		}
		if def.Label == "" {
			t.Errorf("setting %q has empty label", def.Key)
		}
		if def.Description == "" {
			t.Errorf("setting %q has empty description", def.Key)
		}
		if def.Default == nil {
			t.Errorf("setting %q has nil default", def.Key)
		}
	}
}

func TestInstanceSettingIndex(t *testing.T) {
	idx := InstanceSettingIndex()
	if len(idx) != len(InstanceSettings()) {
		t.Errorf("index has %d entries, expected %d", len(idx), len(InstanceSettings()))
	}
	def, ok := idx["auth.registrationEnabled"]
	if !ok {
		t.Fatal("auth.registrationEnabled not in index")
	}
	if def.Type != TypeBool {
		t.Errorf("expected TypeBool, got %v", def.Type)
	}
}

// TestInstanceSetting_AllowedExternalDirectories pins the contract for the
// workspace.allowedExternalDirectories setting: it exists, is TypeStrings,
// defaults to ["/tmp/*"] only (NOT /sandbox-cfg/* — that emptyDir holds
// plaintext credential files the agent must never silently read), and is
// registered in KnownKeys so the typed constant and schema agree.
func TestInstanceSetting_AllowedExternalDirectories(t *testing.T) {
	idx := InstanceSettingIndex()
	def, ok := idx["workspace.allowedExternalDirectories"]
	if !ok {
		t.Fatal("workspace.allowedExternalDirectories missing from InstanceSettings")
	}
	if def.Type != TypeStrings {
		t.Errorf("expected TypeStrings, got %v", def.Type)
	}
	got, ok := def.Default.([]string)
	if !ok {
		t.Fatalf("expected []string default, got %T", def.Default)
	}
	if len(got) != 1 || got[0] != "/tmp/*" {
		t.Errorf("expected default [/tmp/*], got %v", got)
	}
	if !IsKnown("workspace.allowedExternalDirectories") {
		t.Error("workspace.allowedExternalDirectories not registered in KnownKeys")
	}
	if KeyWorkspaceAllowedExternalDirs.Name() != "workspace.allowedExternalDirectories" {
		t.Errorf("typed key name mismatch: %q", KeyWorkspaceAllowedExternalDirs.Name())
	}
	// Sanity: /sandbox-cfg/* must NOT be in the default (credential path).
	for _, p := range got {
		if strings.HasPrefix(p, "/sandbox-cfg") {
			t.Errorf("default must not include credential path %q", p)
		}
	}
}

// TestInstanceSettings_WorkflowTriggerKeys pins the contract for the 8 Epic 64
// instance settings: each must be present in InstanceSettings() (reachable via
// InstanceService get/set — the bug PR #656 review caught was that they were
// registered in KnownKeys only), must be registered in KnownKeys (typed constant
// and schema agree), and the typed Key constant name must match the schema key.
// This is the regression test for the "registered but unreachable" bug class.
func TestInstanceSettings_WorkflowTriggerKeys(t *testing.T) {
	idx := InstanceSettingIndex()
	pairs := []struct {
		keyName  string
		typedKey Key
		typ      SettingType
		def      any
	}{
		{"workflows.maxPerUser", KeyWorkflowsMaxPerUser, TypeInt, 50},
		{"workflows.maxPerOrg", KeyWorkflowsMaxPerOrg, TypeInt, 200},
		{"workflows.maxRunDurationSec", KeyWorkflowsMaxRunDurationSec, TypeInt, 3600},
		{"workflows.workspaceActivationTimeoutSec", KeyWorkflowsWorkspaceActivationSec, TypeInt, 120},
		{"triggers.maxPerUser", KeyTriggersMaxPerUser, TypeInt, 20},
		{"triggers.cronMinIntervalSec", KeyTriggersCronMinIntervalSec, TypeInt, 60},
		{"triggers.webhookRateLimitPerSec", KeyTriggersWebhookRateLimitPerSec, TypeInt, 10},
	}
	for _, p := range pairs {
		t.Run(p.keyName, func(t *testing.T) {
			def, ok := idx[p.keyName]
			if !ok {
				t.Fatalf("%q missing from InstanceSettings() — InstanceService.Get/Set will reject as unknown", p.keyName)
			}
			if def.Type != p.typ {
				t.Errorf("type = %v, want %v", def.Type, p.typ)
			}
			if def.Tier != 2 {
				t.Errorf("tier = %d, want 2 (instance)", def.Tier)
			}
			if !IsKnown(p.keyName) {
				t.Errorf("%q not registered in KnownKeys (typed constant drift)", p.keyName)
			}
			if p.typedKey.Name() != p.keyName {
				t.Errorf("typed key name = %q, want %q", p.typedKey.Name(), p.keyName)
			}
			if p.typedKey.Default() != p.def {
				t.Errorf("typed key default = %v, want %v", p.typedKey.Default(), p.def)
			}
		})
	}
}

// TestInstanceSetting_TriggersMaxPerOrg (settings-audit F1): the org trigger
// quota key read by TriggersHandler.checkQuota must be declared, or
// InstanceService.get rejects it and every POST /orgs/:id/triggers is a 500.
// Shape mirrors triggers.maxPerUser / workflows.maxPerOrg: TypeInt, Min 0
// (0 = unlimited), Category Triggers.
// TestInstanceSetting_BoardOwnerReserve pins design 0082 S4a's setting:
// one seat by default (owner decision §12 item 2), 0 disables, and the
// policy enum carries `hierarchical` (the reserve's policy).
func TestInstanceSetting_BoardOwnerReserve(t *testing.T) {
	def, ok := InstanceSettingIndex()["board.ownerReserve"]
	if !ok {
		t.Fatal("board.ownerReserve missing from InstanceSettings()")
	}
	if def.Tier != 2 || def.Type != TypeInt || def.Category != "Board" {
		t.Errorf("tier/type/category = %d/%v/%q, want 2/int/Board", def.Tier, def.Type, def.Category)
	}
	if def.Default != 1 || KeyBoardOwnerReserve.Default() != 1 {
		t.Errorf("default = %v (key %v), want 1", def.Default, KeyBoardOwnerReserve.Default())
	}
	if err := Validate(def, 0); err != nil {
		t.Errorf("0 (disabled) must validate: %v", err)
	}
	if err := Validate(def, -1); err == nil {
		t.Error("-1 must be rejected")
	}
	pol := InstanceSettingIndex()["board.admissionPolicy"]
	if !reflect.DeepEqual(pol.Enum, []string{"legacy", "flat", "hierarchical"}) || pol.Default != "legacy" {
		t.Errorf("board.admissionPolicy enum/default = %v/%v, want [legacy flat hierarchical]/legacy", pol.Enum, pol.Default)
	}
}

func TestInstanceSetting_TriggersMaxPerOrg(t *testing.T) {
	def, ok := InstanceSettingIndex()["triggers.maxPerOrg"]
	if !ok {
		t.Fatal("triggers.maxPerOrg missing from InstanceSettings() — InstanceService rejects it as unknown")
	}
	if def.Tier != 2 || def.Type != TypeInt || def.Category != "Triggers" {
		t.Errorf("tier/type/category = %d/%v/%q, want 2/int/Triggers", def.Tier, def.Type, def.Category)
	}
	if def.Default != 100 {
		t.Errorf("default = %v, want 100", def.Default)
	}
	if def.Min == nil || *def.Min != 0 {
		t.Errorf("min = %v, want 0 (0 = unlimited)", def.Min)
	}
	if def.Max == nil || *def.Max < 100 {
		t.Errorf("max = %v, want a bound >= the default", def.Max)
	}
	if err := Validate(def, 0); err != nil {
		t.Errorf("0 (unlimited) must validate: %v", err)
	}
	if err := Validate(def, -1); err == nil {
		t.Error("-1 must be rejected")
	}
	if !IsKnown("triggers.maxPerOrg") {
		t.Error("triggers.maxPerOrg not registered in KnownKeys")
	}
}

// TestInstanceSettings_DevPreviewKeys pins the contract for the 3 Epic 66
// instance settings: each must be present in InstanceSettings() (reachable via
// InstanceService get/set), must be registered in KnownKeys (typed constant
// and schema agree), and the typed Key constant name/default must match the
// schema entry. Regression test for issue #946: the keys were originally
// registered in KnownKeys only, so the kill-switch read at app boot failed
// with "unknown instance setting key", the error was swallowed, and every
// stock deployment booted with dev preview hard-disabled with no admin UI
// switch and no remediation path.
func TestInstanceSettings_DevPreviewKeys(t *testing.T) {
	idx := InstanceSettingIndex()
	pairs := []struct {
		keyName  string
		typedKey Key
		typ      SettingType
		def      any
	}{
		{"devPreview.enabled", KeyDevPreviewEnabled, TypeBool, true},
		{"devPreview.maxResponseBytes", KeyDevPreviewMaxResponseBytes, TypeInt, 52428800},
		{"devPreview.maxConnsPerWorkspace", KeyDevPreviewMaxConnsPerWorkspace, TypeInt, 50},
	}
	for _, p := range pairs {
		t.Run(p.keyName, func(t *testing.T) {
			def, ok := idx[p.keyName]
			if !ok {
				t.Fatalf("%q missing from InstanceSettings() — InstanceService.Get/Set will reject as unknown", p.keyName)
			}
			if def.Type != p.typ {
				t.Errorf("type = %v, want %v", def.Type, p.typ)
			}
			if def.Tier != 2 {
				t.Errorf("tier = %d, want 2 (instance)", def.Tier)
			}
			if !IsKnown(p.keyName) {
				t.Errorf("%q not registered in KnownKeys (typed constant drift)", p.keyName)
			}
			if p.typedKey.Name() != p.keyName {
				t.Errorf("typed key name = %q, want %q", p.typedKey.Name(), p.keyName)
			}
			if p.typedKey.Default() != p.def {
				t.Errorf("typed key default = %v, want %v", p.typedKey.Default(), p.def)
			}
			if def.Default != p.def {
				t.Errorf("schema default = %v, want %v", def.Default, p.def)
			}
		})
	}
}

func TestUserSettingIndex(t *testing.T) {
	idx := UserSettingIndex()
	if len(idx) != len(UserSettings()) {
		t.Errorf("index has %d entries, expected %d", len(idx), len(UserSettings()))
	}
	def, ok := idx["theme"]
	if !ok {
		t.Fatal("theme not in index")
	}
	if def.Type != TypeEnum {
		t.Errorf("expected TypeEnum, got %v", def.Type)
	}
}

// TestSendOnEnterDefaultFalse pins the Composer's send-key behavior contract.
// The frontend Composer reads this default via useUserSetting("sendOnEnter", false),
// and the schema default is the source of truth served to the admin UI. A silent
// flip back to true would reintroduce "Enter sends" as the default — breaking
// the desktop newline-first UX shipped in the composer-enter-history PR (#504).
// This test fails loudly if a future change reverts the default.
func TestSendOnEnterDefaultFalse(t *testing.T) {
	idx := UserSettingIndex()
	def, ok := idx["sendOnEnter"]
	if !ok {
		t.Fatal("sendOnEnter missing from UserSettings")
	}
	if def.Type != TypeBool {
		t.Fatalf("sendOnEnter type = %v, want TypeBool", def.Type)
	}
	if def.Default != false {
		t.Errorf("sendOnEnter default = %v, want false (desktop Enter is newline by default; Ctrl/Cmd+Enter sends)", def.Default)
	}
}

// TestComposerDrawerOpenEnum pins the composer options-drawer preference
// (Epic 68 D12). The frontend reads it via useUserSetting("composerDrawerOpen", "auto"):
// "auto" expands on desktop and collapses on mobile (media-query-aware default),
// "open"/"collapsed" are the persisted explicit overrides. The enum keeps the
// unset state distinguishable from an explicit choice, which a bool cannot.
func TestComposerDrawerOpenEnum(t *testing.T) {
	idx := UserSettingIndex()
	def, ok := idx["composerDrawerOpen"]
	if !ok {
		t.Fatal("composerDrawerOpen missing from UserSettings")
	}
	if def.Type != TypeEnum {
		t.Fatalf("composerDrawerOpen type = %v, want TypeEnum", def.Type)
	}
	if !reflect.DeepEqual(def.Enum, []string{"auto", "open", "collapsed"}) {
		t.Errorf("composerDrawerOpen enum = %v, want [auto open collapsed]", def.Enum)
	}
	if def.Default != "auto" {
		t.Errorf("composerDrawerOpen default = %v, want auto", def.Default)
	}
	if err := Validate(def, "collapsed"); err != nil {
		t.Errorf("collapsed rejected: %v", err)
	}
	if err := Validate(def, "bogus"); err == nil {
		t.Error("bogus value accepted")
	}
}

func TestValidate_Bool_Happy(t *testing.T) {
	def := SettingDef{Key: "test", Type: TypeBool, Default: true}
	if err := Validate(def, true); err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	if err := Validate(def, false); err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestValidate_Bool_WrongType(t *testing.T) {
	def := SettingDef{Key: "test", Type: TypeBool, Default: true}
	if err := Validate(def, "true"); err == nil {
		t.Error("expected error for string value on bool setting")
	}
	if err := Validate(def, 1); err == nil {
		t.Error("expected error for int value on bool setting")
	}
}

func TestValidate_Int_Happy(t *testing.T) {
	def := SettingDef{Key: "test", Type: TypeInt, Default: 5, Min: intPtr(1), Max: intPtr(100)}
	if err := Validate(def, 50); err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	if err := Validate(def, 1); err != nil {
		t.Errorf("unexpected error for min boundary: %v", err)
	}
	if err := Validate(def, 100); err != nil {
		t.Errorf("unexpected error for max boundary: %v", err)
	}
}

func TestValidate_Int_BelowMin(t *testing.T) {
	def := SettingDef{Key: "test", Type: TypeInt, Default: 5, Min: intPtr(1), Max: intPtr(100)}
	if err := Validate(def, 0); err == nil {
		t.Error("expected error for value below min")
	}
}

func TestValidate_Int_AboveMax(t *testing.T) {
	def := SettingDef{Key: "test", Type: TypeInt, Default: 5, Min: intPtr(1), Max: intPtr(100)}
	if err := Validate(def, 101); err == nil {
		t.Error("expected error for value above max")
	}
}

func TestValidate_Int_WrongType(t *testing.T) {
	def := SettingDef{Key: "test", Type: TypeInt, Default: 5}
	if err := Validate(def, "5"); err == nil {
		t.Error("expected error for string value on int setting")
	}
}

func TestValidate_Int_Float64FromJSON(t *testing.T) {
	def := SettingDef{Key: "test", Type: TypeInt, Default: 5, Min: intPtr(1), Max: intPtr(100)}
	// JSON unmarshals numbers as float64
	if err := Validate(def, float64(50)); err != nil {
		t.Errorf("unexpected error for float64(50): %v", err)
	}
	// Non-integer float64 should fail
	if err := Validate(def, 5.5); err == nil {
		t.Error("expected error for non-integer float64")
	}
}

func TestValidate_String_Happy(t *testing.T) {
	def := SettingDef{Key: "test", Type: TypeString, Default: "1Gi", Pattern: `^[0-9]+(Gi|Mi)$`}
	if err := Validate(def, "1Gi"); err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	if err := Validate(def, "512Mi"); err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestValidate_String_PatternMismatch(t *testing.T) {
	def := SettingDef{Key: "test", Type: TypeString, Default: "1Gi", Pattern: `^[0-9]+(Gi|Mi)$`}
	if err := Validate(def, "invalid"); err == nil {
		t.Error("expected error for pattern mismatch")
	}
}

func TestValidate_String_NoPattern(t *testing.T) {
	def := SettingDef{Key: "test", Type: TypeString, Default: ""}
	if err := Validate(def, "anything goes"); err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestValidate_String_WrongType(t *testing.T) {
	def := SettingDef{Key: "test", Type: TypeString, Default: ""}
	if err := Validate(def, 123); err == nil {
		t.Error("expected error for int value on string setting")
	}
}

func TestValidate_Enum_Happy(t *testing.T) {
	def := SettingDef{Key: "test", Type: TypeEnum, Default: "a", Enum: []string{"a", "b", "c"}}
	if err := Validate(def, "a"); err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	if err := Validate(def, "c"); err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestValidate_Enum_InvalidValue(t *testing.T) {
	def := SettingDef{Key: "test", Type: TypeEnum, Default: "a", Enum: []string{"a", "b", "c"}}
	if err := Validate(def, "d"); err == nil {
		t.Error("expected error for invalid enum value")
	}
}

func TestValidate_Enum_WrongType(t *testing.T) {
	def := SettingDef{Key: "test", Type: TypeEnum, Default: "a", Enum: []string{"a", "b"}}
	if err := Validate(def, 1); err == nil {
		t.Error("expected error for int value on enum setting")
	}
}

func TestValidate_Strings_Happy(t *testing.T) {
	def := SettingDef{Key: "test", Type: TypeStrings, Default: []string{}}
	if err := Validate(def, []string{"a", "b"}); err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	if err := Validate(def, []string{}); err != nil {
		t.Errorf("unexpected error for empty slice: %v", err)
	}
}

func TestValidate_Strings_AnySliceFromJSON(t *testing.T) {
	def := SettingDef{Key: "test", Type: TypeStrings, Default: []string{}}
	// JSON unmarshals to []interface{}
	if err := Validate(def, []any{"a", "b"}); err != nil {
		t.Errorf("unexpected error for []any: %v", err)
	}
}

func TestValidate_Strings_AnySliceWithNonString(t *testing.T) {
	def := SettingDef{Key: "test", Type: TypeStrings, Default: []string{}}
	if err := Validate(def, []any{"a", 123}); err == nil {
		t.Error("expected error for non-string element in []any")
	}
}

func TestValidate_Strings_WrongType(t *testing.T) {
	def := SettingDef{Key: "test", Type: TypeStrings, Default: []string{}}
	if err := Validate(def, "not a slice"); err == nil {
		t.Error("expected error for string value on strings setting")
	}
}

func TestValidate_UnknownType(t *testing.T) {
	def := SettingDef{Key: "test", Type: "unknown", Default: "x"}
	if err := Validate(def, "x"); err == nil {
		t.Error("expected error for unknown type")
	}
}

// ---------------------------------------------------------------------------
// Resource-quantity validation (regression tests for the "8gi" bug)
// ---------------------------------------------------------------------------
//
// Background: an admin saved `workspace.defaultResources.memory = "8gi"`
// (lowercase "gi") via the admin settings UI. The setting had no Pattern,
// so the value was accepted into the database. On the next workspace
// creation, the API service piped the lowercase value into the
// Workspace CRD's spec.resources.memory, which the validating webhook
// rejected with the cryptic message:
//
//   spec.resources.memory "8gi": memory "8gi" does not match ^[0-9]+(Ki|Mi|Gi)$
//
// User-visible: the "Create workspace" button stopped working for
// every user, with an internal_error toast that didn't say what was
// wrong. Diagnosis required tracing all the way to the webhook.
//
// Root cause: the schema in pkg/settings/schema.go declared the
// `workspace.defaultResources.{cpu,memory}` settings with no Pattern,
// so any string the admin typed was accepted at save time. The
// constraint was discovered eight code paths downstream.
//
// Fix: every setting that ends up as a Kubernetes Quantity-shaped
// field on the Workspace CRD must declare a Pattern that matches the
// CRD/webhook regex. These tests pin that contract.

// Pattern source-of-truth verification. The canonical patterns live
// in pkg/settings/quantity_patterns.go and are referenced by:
//
//   - The settings schema (pkg/settings/schema.go) — verified here.
//   - The validating webhook (controller/internal/webhooks/workspace_webhook.go)
//     — verified by TestWebhookRegexAcceptsSameInputsAsSettingsPattern
//     in that package, which imports this package's constants and
//     probes both regexes with the same inputs.
//
// Together they ensure that anything the admin can save through the
// settings UI will also pass the webhook. The original bug ("8gi"
// passes settings, fails webhook) cannot recur as long as both tests
// pass.

// resourceQuantitySettings are the keys that end up on a CRD as a
// Kubernetes Quantity. Each MUST declare a Pattern sourced from the
// canonical pkg/settings constants. If you add a new resource setting
// (e.g. workspace.defaultResources.ephemeralStorage) add it here so
// the contract is enforced.
var resourceQuantitySettings = map[string]string{
	"workspace.defaultResources.memory":      MemoryQuantityPattern,
	"workspace.defaultResources.cpu":         CPUQuantityPattern,
	"workspace.defaultResources.memoryLimit": MemoryQuantityPattern,
	"workspace.defaultResources.cpuLimit":    CPUQuantityPattern,
	"workspace.defaultStorageSize":           StorageQuantityPattern,
}

func TestInstanceSettings_ResourceQuantitiesHavePatterns(t *testing.T) {
	idx := InstanceSettingIndex()
	for key, expected := range resourceQuantitySettings {
		def, ok := idx[key]
		if !ok {
			t.Errorf("setting %q in resourceQuantitySettings but not in InstanceSettings", key)
			continue
		}
		if def.Pattern == "" {
			t.Errorf("setting %q has no Pattern; admins can save invalid values "+
				"that the validating webhook will reject at workspace-create time. "+
				"Expected pattern %q.", key, expected)
		}
	}
}

func TestInstanceSettings_ResourcePatternsUseCanonicalConstants(t *testing.T) {
	// Drift guard A (schema ↔ canonical): the schema must reference
	// the constants from quantity_patterns.go, not literal strings.
	// If a developer changes either the canonical constant or the
	// schema pattern in isolation, this test fires.
	//
	// Drift guard B (canonical ↔ webhook) is enforced in the
	// webhook's own test file by importing this package's constants
	// and asserting the webhook's regex variables accept the same
	// set of inputs.
	idx := InstanceSettingIndex()
	for key, expected := range resourceQuantitySettings {
		def, ok := idx[key]
		if !ok {
			continue // covered by TestInstanceSettings_ResourceQuantitiesHavePatterns
		}
		if def.Pattern != expected {
			t.Errorf("setting %q pattern %q does not equal canonical constant %q. "+
				"Use the constant from pkg/settings/quantity_patterns.go directly so the "+
				"webhook, schema, and frontend all share one source of truth.",
				key, def.Pattern, expected)
		}
	}
}

func TestValidate_Memory_RejectsLowercaseUnit(t *testing.T) {
	// Direct regression test for the "8gi" bug. The setting Validate
	// path must reject lowercase unit suffixes — they're not valid
	// Kubernetes Quantity strings and the apiserver/webhook rejects
	// them downstream.
	idx := InstanceSettingIndex()
	def, ok := idx["workspace.defaultResources.memory"]
	if !ok {
		t.Fatal("workspace.defaultResources.memory missing from InstanceSettings")
	}
	if def.Pattern == "" {
		t.Fatal("workspace.defaultResources.memory has no Pattern (covered by " +
			"TestInstanceSettings_ResourceQuantitiesHavePatterns; " +
			"this test cannot proceed without the fix)")
	}

	rejected := []string{
		"8gi",    // the actual bug
		"8GB",    // common mistake; not a k8s suffix
		"8 Gi",   // whitespace
		"8.5Gi",  // floating point not allowed by k8s memory suffixes
		"8gib",   // lowercase, full word
		"banana", // anything goes when there's no pattern
		"",       // empty string accepted by no-pattern; should not be saved as a default
		"-1Gi",   // negative
		"8",      // bare number, no unit
		// Zero-magnitude values are rejected by the webhook's
		// parseMemoryMi (which requires n >= 1) but a naive regex
		// `^[0-9]+(Ki|Mi|Gi)$` accepts them. Same failure class as
		// the original "8gi" bug: passes settings, breaks workspace
		// creation. The schema pattern must reject them too.
		"0Gi",
		"0Mi",
		"0Ki",
		"00Gi", // leading zeros — "[1-9][0-9]*" rejects
	}
	for _, v := range rejected {
		if err := Validate(def, v); err == nil {
			t.Errorf("Validate accepted invalid memory value %q; webhook will reject "+
				"it later, breaking workspace creation for every user", v)
		}
	}

	accepted := []string{"512Mi", "1Gi", "8Gi", "16Gi", "1024Ki"}
	for _, v := range accepted {
		if err := Validate(def, v); err != nil {
			t.Errorf("Validate rejected valid memory value %q: %v", v, err)
		}
	}
}

func TestValidate_CPU_RejectsBogusValues(t *testing.T) {
	idx := InstanceSettingIndex()
	def, ok := idx["workspace.defaultResources.cpu"]
	if !ok {
		t.Fatal("workspace.defaultResources.cpu missing from InstanceSettings")
	}
	if def.Pattern == "" {
		t.Fatal("workspace.defaultResources.cpu has no Pattern")
	}

	rejected := []string{
		"banana",
		"1 core",
		"1000M", // capital M is not millicores
		"",
		"-500m",
		"100%",
		// Zero-magnitude values: closes the parallel gap that the
		// memory/storage tightening missed. Webhook's parseCPUMillis
		// has no n<1 check (unlike parseMemoryMi/storageSizeGi), so
		// "0m" and "0.0" would parse to 0 millicores and reach
		// Kubernetes apiserver, which rejects requests.cpu == 0 with
		// a less-helpful error than our admission webhook.
		"0m",
		"0.0",
		"0.00",
		"0",  // bare 0
		"0.", // dot but no fractional digits
	}
	for _, v := range rejected {
		if err := Validate(def, v); err == nil {
			t.Errorf("Validate accepted invalid CPU value %q", v)
		}
	}

	accepted := []string{
		"500m", "1000m", "1.0", "0.5", "16.0",
		// Edge cases that look zero-ish but aren't:
		"0.001", // 1 millicore expressed as decimal
		"1m",    // smallest millicore
	}
	for _, v := range accepted {
		if err := Validate(def, v); err != nil {
			t.Errorf("Validate rejected valid CPU value %q: %v", v, err)
		}
	}
}

func TestValidate_StorageSize_RejectsBogusValues(t *testing.T) {
	idx := InstanceSettingIndex()
	def, ok := idx["workspace.defaultStorageSize"]
	if !ok {
		t.Fatal("workspace.defaultStorageSize missing from InstanceSettings")
	}
	// Pattern was already present pre-fix; treat this as a drift guard.
	// Zero-magnitude values added because the webhook's storageSizeGi
	// rejects n < 1.
	rejected := []string{"15gi", "15Ti", "15GB", "banana", "", "-1Gi", "0Gi", "0Mi"}
	for _, v := range rejected {
		if err := Validate(def, v); err == nil {
			t.Errorf("Validate accepted invalid storage value %q", v)
		}
	}
	accepted := []string{"15Gi", "100Gi", "1024Mi"}
	for _, v := range accepted {
		if err := Validate(def, v); err != nil {
			t.Errorf("Validate rejected valid storage value %q: %v", v, err)
		}
	}
}

// --- Key-reader walker (F1/F17: a read without a schema key) ---------------
//
// TestInstanceSettingReaders_AllKeysInSchema enumerates every key passed to an
// instance-settings getter (GetBool/GetInt/GetString/GetStrings with the
// (ctx, key) arity) in non-test Go code outside pkg/settings, and fails on any
// key missing from InstanceSettingIndex(). InstanceService.get rejects such a
// key at runtime ("unknown instance setting key"), so every request on that
// path fails — the triggers.maxPerOrg 500 (F1) and the devPreview.* hard
// disable (#946) were both this class.
//
// Arity is the discriminator: InstanceService getters take (ctx, key);
// UserService getters take (ctx, userID, key); gin's Context.GetString takes
// (key). Only 2-argument calls are instance reads.
//
// The key argument is resolved syntactically:
//   - a string literal;
//   - <settingsImport>.KeyX.Name(), via the KeyX = register(Key{"…", …})
//     lines in registry.go;
//   - an identifier: every assignment to it in the enclosing function, else
//     a package-level string const/var, else — when it is a parameter of the
//     enclosing function — the matching argument at every same-package call
//     site of that function (name + arity match).
//
// Any key argument the walker cannot resolve FAILS the test (never silently
// skipped), so a new indirection form must be taught here rather than escape
// the check.
func TestInstanceSettingReaders_AllKeysInSchema(t *testing.T) {
	root := settingsRepoRoot(t)
	reads, unresolved := walkInstanceSettingReads(t, root)

	for _, u := range unresolved {
		t.Errorf("unresolved instance-setting key argument at %s — teach walkInstanceSettingReads this form", u)
	}

	idx := InstanceSettingIndex()
	for _, r := range reads {
		if _, ok := idx[r.key]; !ok {
			t.Errorf("%s reads instance setting %q, which is not in InstanceSettings() — InstanceService.get returns \"unknown instance setting key\" for it", r.pos, r.key)
		}
	}

	// Non-vacuity: the walker must see the known reader shapes, or a broken
	// walk (wrong root, parse filter too tight) would pass trivially.
	seen := map[string]bool{}
	for _, r := range reads {
		seen[r.key] = true
	}
	for _, want := range []string{
		"triggers.maxPerUser",                  // identifier assigned in-function (triggers.go checkQuota)
		"triggers.maxPerOrg",                   // same — the F1 key
		"workflows.maxPerOrg",                  // parameter resolved through call sites (workflows.go)
		"mcp.allowOrgAdminServers",             // string literal (mcp_servers.go)
		"credentials.bedrockEnabled",           // package-level const (bedrockEnabledSettingKey)
		"workspace.maxActiveWorkspacesPerUser", // settings.KeyX.Name()
	} {
		if !seen[want] {
			t.Errorf("walker did not observe a read of %q — the walk is incomplete", want)
		}
	}
	if len(reads) < 30 {
		t.Errorf("walker found only %d instance-setting reads; expected at least 30 — the walk is incomplete", len(reads))
	}
}

// TestInstanceSettingReaders_WalkerDetectsPhantoms proves the walker resolves
// each indirection form and reports phantom keys and unresolvable arguments,
// on a synthetic package (so the guard is shown to bite, not just to pass).
func TestInstanceSettingReaders_WalkerDetectsPhantoms(t *testing.T) {
	dir := t.TempDir()
	src := `package fixture

import (
	"context"

	st "github.com/lenaxia/llmsafespaces/pkg/settings"
)

type getter interface {
	GetInt(ctx context.Context, key string) (int, error)
	GetBool(ctx context.Context, key string) (bool, error)
	GetString(ctx context.Context, key string) (string, error)
}

const constKey = "phantom.const"

func lit(g getter)   { g.GetBool(context.Background(), "phantom.literal") }
func typed(g getter) { g.GetInt(context.Background(), st.KeyTriggersMaxPerUser.Name()) }
func local(g getter, org bool) {
	k := "triggers.maxPerUser"
	if org {
		k = "phantom.local"
	}
	g.GetInt(context.Background(), k)
}
func viaConst(g getter) { g.GetString(context.Background(), constKey) }
func param(g getter, key string) { g.GetInt(context.Background(), key) }
func callers(g getter) { param(g, "phantom.param") }
func dynamic(g getter, m map[string]string) { g.GetInt(context.Background(), m["x"]) }
func orphanParam(g getter, key string) { g.GetBool(context.Background(), key) }
func userRead(u interface{ GetString(context.Context, string, string) (string, error) }) {
	u.GetString(context.Background(), "user-1", "phantom.user.ignored")
}
`
	if err := os.WriteFile(filepath.Join(dir, "fixture.go"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	reads, unresolved := walkInstanceSettingReads(t, dir)

	got := map[string]bool{}
	for _, r := range reads {
		got[r.key] = true
	}
	for _, want := range []string{"phantom.literal", "triggers.maxPerUser", "phantom.local", "phantom.const", "phantom.param"} {
		if !got[want] {
			t.Errorf("walker missed key %q (reads=%v)", want, reads)
		}
	}
	if got["phantom.user.ignored"] {
		t.Error("walker treated a 3-arg UserService read as an instance read")
	}
	if len(unresolved) != 2 {
		t.Errorf("want 2 unresolved arguments (map index, parameter with no callers), got %d: %v", len(unresolved), unresolved)
	}
}

type instanceSettingRead struct {
	key string
	pos string
}

var instanceGetterNames = map[string]bool{"GetBool": true, "GetInt": true, "GetString": true, "GetStrings": true}

const settingsImportPath = "github.com/lenaxia/llmsafespaces/pkg/settings"

// settingsRepoRoot returns the repository root (two levels above pkg/settings).
func settingsRepoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil || !strings.Contains(string(data), "module github.com/lenaxia/llmsafespaces\n") {
		t.Fatalf("%s is not the llmsafespaces repo root (go.mod: %v)", root, err)
	}
	return root
}

// typedKeyNames parses registry.go for `KeyX = register(Key{"name", …})` and
// returns KeyX → name.
func typedKeyNames(t *testing.T) map[string]string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "registry.go", nil, 0)
	if err != nil {
		t.Fatalf("parse registry.go: %v", err)
	}
	out := map[string]string{}
	ast.Inspect(f, func(n ast.Node) bool {
		vs, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		for i, name := range vs.Names {
			if i >= len(vs.Values) {
				break
			}
			call, ok := vs.Values[i].(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				continue
			}
			if fn, ok := call.Fun.(*ast.Ident); !ok || fn.Name != "register" {
				continue
			}
			lit, ok := call.Args[0].(*ast.CompositeLit)
			if !ok || len(lit.Elts) == 0 {
				continue
			}
			if s, ok := stringLit(lit.Elts[0]); ok {
				out[name.Name] = s
			}
		}
		return true
	})
	if len(out) == 0 {
		t.Fatal("no register(Key{\"…\", …}) typed keys found in registry.go")
	}
	return out
}

func stringLit(e ast.Expr) (string, bool) {
	bl, ok := e.(*ast.BasicLit)
	if !ok || bl.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(bl.Value)
	return s, err == nil
}

type walkPkg struct {
	fset    *token.FileSet
	files   []*ast.File
	consts  map[string][]ast.Expr      // package-level const/var name → value exprs
	funcs   map[string][]*ast.FuncDecl // func/method name → decls
	callers map[string][]*ast.CallExpr // callee name → call sites
}

// walkInstanceSettingReads walks every non-test .go file under root (skipping
// pkg/settings itself, vendor, node_modules, testdata and dot-dirs) and
// returns each resolved instance-setting read plus the positions of key
// arguments it could not resolve.
func walkInstanceSettingReads(t *testing.T, root string) ([]instanceSettingRead, []string) {
	t.Helper()
	typed := typedKeyNames(t)
	selfDir := filepath.Join(root, "pkg", "settings")

	pkgs := map[string]*walkPkg{}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if path != root && (strings.HasPrefix(name, ".") || name == "vendor" || name == "node_modules" || name == "testdata") {
				return filepath.SkipDir
			}
			if path == selfDir {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		dir := filepath.Dir(path)
		p := pkgs[dir]
		if p == nil {
			p = &walkPkg{fset: token.NewFileSet(), consts: map[string][]ast.Expr{}, funcs: map[string][]*ast.FuncDecl{}, callers: map[string][]*ast.CallExpr{}}
			pkgs[dir] = p
		}
		f, perr := parser.ParseFile(p.fset, path, nil, parser.SkipObjectResolution)
		if perr != nil {
			return fmt.Errorf("parse %s: %w", path, perr)
		}
		p.files = append(p.files, f)
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}

	var reads []instanceSettingRead
	var unresolved []string
	for _, p := range pkgs {
		p.index()
		for _, f := range p.files {
			settingsAlias := importAlias(f, settingsImportPath)
			for _, decl := range f.Decls {
				fd, _ := decl.(*ast.FuncDecl)
				ast.Inspect(decl, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok || len(call.Args) != 2 {
						return true
					}
					sel, ok := call.Fun.(*ast.SelectorExpr)
					if !ok || !instanceGetterNames[sel.Sel.Name] {
						return true
					}
					keys, ok := p.resolve(call.Args[1], fd, settingsAlias, typed, 0)
					pos := relPos(root, p.fset.Position(call.Pos()))
					if !ok {
						unresolved = append(unresolved, pos)
						return true
					}
					for _, k := range keys {
						reads = append(reads, instanceSettingRead{key: k, pos: pos})
					}
					return true
				})
			}
		}
	}
	sort.Slice(reads, func(i, j int) bool { return reads[i].pos < reads[j].pos })
	sort.Strings(unresolved)
	return reads, unresolved
}

func relPos(root string, p token.Position) string {
	if rel, err := filepath.Rel(root, p.Filename); err == nil {
		return fmt.Sprintf("%s:%d", rel, p.Line)
	}
	return p.String()
}

func importAlias(f *ast.File, path string) string {
	for _, imp := range f.Imports {
		if s, _ := strconv.Unquote(imp.Path.Value); s == path {
			if imp.Name != nil {
				return imp.Name.Name
			}
			return filepath.Base(path)
		}
	}
	return ""
}

func (p *walkPkg) index() {
	for _, f := range p.files {
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.GenDecl:
				if d.Tok != token.CONST && d.Tok != token.VAR {
					continue
				}
				for _, spec := range d.Specs {
					vs := spec.(*ast.ValueSpec)
					for i, n := range vs.Names {
						if i < len(vs.Values) {
							p.consts[n.Name] = append(p.consts[n.Name], vs.Values[i])
						}
					}
				}
			case *ast.FuncDecl:
				p.funcs[d.Name.Name] = append(p.funcs[d.Name.Name], d)
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			switch fn := call.Fun.(type) {
			case *ast.Ident:
				p.callers[fn.Name] = append(p.callers[fn.Name], call)
			case *ast.SelectorExpr:
				p.callers[fn.Sel.Name] = append(p.callers[fn.Sel.Name], call)
			}
			return true
		})
	}
}

// resolve returns every string value expr can take, or ok=false when any
// path through it is not statically resolvable.
func (p *walkPkg) resolve(expr ast.Expr, fd *ast.FuncDecl, settingsAlias string, typed map[string]string, depth int) ([]string, bool) {
	if depth > 4 {
		return nil, false
	}
	if s, ok := stringLit(expr); ok {
		return []string{s}, true
	}
	switch e := expr.(type) {
	case *ast.ParenExpr:
		return p.resolve(e.X, fd, settingsAlias, typed, depth+1)
	case *ast.CallExpr:
		// <settingsAlias>.KeyX.Name()
		sel, ok := e.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Name" || len(e.Args) != 0 {
			return nil, false
		}
		inner, ok := sel.X.(*ast.SelectorExpr)
		if !ok {
			return nil, false
		}
		pkgIdent, ok := inner.X.(*ast.Ident)
		if !ok || settingsAlias == "" || pkgIdent.Name != settingsAlias {
			return nil, false
		}
		name, ok := typed[inner.Sel.Name]
		if !ok {
			return nil, false
		}
		return []string{name}, true
	case *ast.Ident:
		return p.resolveIdent(e.Name, fd, settingsAlias, typed, depth)
	}
	return nil, false
}

func (p *walkPkg) resolveIdent(name string, fd *ast.FuncDecl, settingsAlias string, typed map[string]string, depth int) ([]string, bool) {
	if fd != nil && fd.Body != nil {
		// 1. Assignments inside the enclosing function.
		var exprs []ast.Expr
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			switch s := n.(type) {
			case *ast.AssignStmt:
				for i, lhs := range s.Lhs {
					if id, ok := lhs.(*ast.Ident); ok && id.Name == name {
						if len(s.Rhs) == len(s.Lhs) {
							exprs = append(exprs, s.Rhs[i])
						} else {
							exprs = append(exprs, nil) // multi-value assignment: unresolvable
						}
					}
				}
			case *ast.ValueSpec:
				for i, id := range s.Names {
					if id.Name == name && i < len(s.Values) {
						exprs = append(exprs, s.Values[i])
					}
				}
			}
			return true
		})
		if len(exprs) > 0 {
			var out []string
			for _, x := range exprs {
				if x == nil {
					return nil, false
				}
				vals, ok := p.resolve(x, fd, settingsAlias, typed, depth+1)
				if !ok {
					return nil, false
				}
				out = append(out, vals...)
			}
			return out, true
		}
		// 2. A parameter: resolve the argument at every same-package call site.
		if idx, ok := paramIndex(fd, name); ok {
			arity := paramCount(fd)
			var out []string
			for _, call := range p.callers[fd.Name.Name] {
				if len(call.Args) != arity {
					continue
				}
				caller := p.enclosingFunc(call)
				vals, ok := p.resolve(call.Args[idx], caller, settingsAlias, typed, depth+1)
				if !ok {
					return nil, false
				}
				out = append(out, vals...)
			}
			return out, len(out) > 0
		}
	}
	// 3. A package-level const/var.
	if vals, ok := p.consts[name]; ok && len(vals) == 1 {
		return p.resolve(vals[0], nil, settingsAlias, typed, depth+1)
	}
	return nil, false
}

func paramIndex(fd *ast.FuncDecl, name string) (int, bool) {
	i := 0
	for _, field := range fd.Type.Params.List {
		if len(field.Names) == 0 {
			i++
			continue
		}
		for _, n := range field.Names {
			if n.Name == name {
				return i, true
			}
			i++
		}
	}
	return 0, false
}

func paramCount(fd *ast.FuncDecl) int {
	n := 0
	for _, field := range fd.Type.Params.List {
		if len(field.Names) == 0 {
			n++
		} else {
			n += len(field.Names)
		}
	}
	return n
}

func (p *walkPkg) enclosingFunc(call *ast.CallExpr) *ast.FuncDecl {
	for _, f := range p.files {
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if ok && fd.Body != nil && fd.Pos() <= call.Pos() && call.End() <= fd.End() {
				return fd
			}
		}
	}
	return nil
}

// TestRegistry_DefaultsMatchSchema (F17): every typed Key in KnownKeys must be
// declared in InstanceSettings() with the same default and a section equal to
// the key's first dotted segment. The registry had drifted (a phantom
// rateLimiting.defaultWindow; rateLimiting.enabled false vs true;
// auth.lockoutAttempts 0 vs 5; …), so Key.Default() lied about what
// InstanceService.get returns for an unset key.
func TestRegistry_DefaultsMatchSchema(t *testing.T) {
	idx := InstanceSettingIndex()
	for name, k := range KnownKeys {
		def, ok := idx[name]
		if !ok {
			t.Errorf("registry key %q is not declared in InstanceSettings() — InstanceService rejects it", name)
			continue
		}
		if !reflect.DeepEqual(k.Default(), def.Default) {
			t.Errorf("registry default for %q = %#v, schema default = %#v", name, k.Default(), def.Default)
		}
		if want := strings.SplitN(name, ".", 2)[0]; k.Section() != want {
			t.Errorf("registry section for %q = %q, want %q", name, k.Section(), want)
		}
	}
	// Reverse direction: KnownKeys claims to be the complete registry, so
	// every instance setting must have a typed key.
	for _, def := range InstanceSettings() {
		if !IsKnown(def.Key) {
			t.Errorf("schema key %q has no typed Key in registry.go", def.Key)
		}
	}
	if len(KnownKeys) != len(InstanceSettings()) {
		t.Errorf("KnownKeys has %d entries, InstanceSettings() has %d", len(KnownKeys), len(InstanceSettings()))
	}
}

// TestRegistry_NoDefaultWindowPhantom pins the removal of the registry-only
// rateLimiting.defaultWindow key (a duplicate of rateLimiting.windowMinutes
// with no reader).
func TestRegistry_NoDefaultWindowPhantom(t *testing.T) {
	if IsKnown("rateLimiting.defaultWindow") {
		t.Error("rateLimiting.defaultWindow is still registered in KnownKeys")
	}
	if _, ok := InstanceSettingIndex()["rateLimiting.defaultWindow"]; ok {
		t.Error("rateLimiting.defaultWindow must not be in the schema")
	}
}

// TestInstanceSettings_AutoSuspendDescriptionsAreTruthful pins settings
// audit S2 (F3, F11): the auto-suspend and TTL keys are copied into a
// workspace at CREATE and reach existing workspaces only via the admin
// apply-defaults action — the descriptions must say so (the old copy,
// "Global auto-suspend", said the opposite) — and the TTL key must say it
// deletes the workspace volume (the old "Auto-delete after suspend" did not
// say what is deleted).
func TestInstanceSettings_AutoSuspendDescriptionsAreTruthful(t *testing.T) {
	idx := InstanceSettingIndex()
	const scope = "Default for new workspaces; use Apply defaults for existing ones"
	for _, key := range []string{
		"workspace.autoSuspend.enabled",
		"workspace.autoSuspend.idleTimeoutMinutes",
		"workspace.ttlDaysAfterSuspended",
	} {
		def, ok := idx[key]
		if !ok {
			t.Fatalf("%s missing from the schema", key)
		}
		if !strings.Contains(def.Description, scope) {
			t.Errorf("%s description %q must state %q", key, def.Description, scope)
		}
		if strings.Contains(strings.ToLower(def.Description), "global") {
			t.Errorf("%s description %q must not claim to be global", key, def.Description)
		}
	}
	ttl := idx["workspace.ttlDaysAfterSuspended"].Description
	if !strings.Contains(ttl, "deletes the workspace volume") {
		t.Errorf("ttlDaysAfterSuspended description %q must state it deletes the workspace volume", ttl)
	}
	if !strings.Contains(ttl, "board") {
		t.Errorf("ttlDaysAfterSuspended description %q must state the pending-board-work hold", ttl)
	}
}
