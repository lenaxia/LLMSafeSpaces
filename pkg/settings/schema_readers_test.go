// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package settings

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// TestInstanceSettings_EveryKeyHasAReader (settings audit S6 AC1, F12/F13/
// F16) is the reverse of TestInstanceSettingReaders_AllKeysInSchema: every
// Tier-2 key must be READ by non-test Go code outside pkg/settings. A key
// with no reader is a control that does nothing — the admin sets a run
// timeout, an output cap or a webhook rate and nothing enforces it.
//
// The one carve-out is a statically ReadOnly key (SettingDef.ReadOnly in
// the schema itself, not via SetHelmOverrides). Those are display
// projections of deploy config (email.*): their value is pinned from Helm at
// boot, PUT is refused with 409, and the consumer reads the deploy config
// directly. The carve-out is itself pinned below (each such key must be
// projected through SetHelmOverrides in non-test code), so it cannot turn
// into a hiding place for an inert editable key.
func TestInstanceSettings_EveryKeyHasAReader(t *testing.T) {
	root := settingsRepoRoot(t)
	reads, _ := walkInstanceSettingReads(t, root)
	read := walkTypedGetterReads(t, root)
	for _, r := range reads {
		read[r.key] = true
	}
	if !read["workspace.defaultStorageSize"] {
		t.Error("typed-getter walk did not see DefaultStorageSize(ctx) — the walk is incomplete")
	}
	var inert []string
	for _, def := range InstanceSettings() {
		if def.ReadOnly {
			continue
		}
		if !read[def.Key] {
			inert = append(inert, def.Key)
		}
	}
	sort.Strings(inert)
	for _, k := range inert {
		t.Errorf("instance setting %q has no non-test reader outside pkg/settings — wire it or delete it (with a migration removing stored rows)", k)
	}
}

// TestInstanceSettings_StaticReadOnlyKeysAreHelmProjected pins the carve-out
// above: a statically ReadOnly key is only legitimate when non-test code
// projects its value from deploy config through SetHelmOverrides (a map
// literal key at the call site). Otherwise the key would render read-only
// with nothing behind it.
func TestInstanceSettings_StaticReadOnlyKeysAreHelmProjected(t *testing.T) {
	projected := walkHelmOverrideKeys(t, settingsRepoRoot(t))
	var static []string
	for _, def := range InstanceSettings() {
		if def.ReadOnly {
			static = append(static, def.Key)
			if !projected[def.Key] {
				t.Errorf("%q is statically ReadOnly but no non-test SetHelmOverrides call projects it", def.Key)
			}
		}
	}
	// Non-vacuity: email.* are the static projections (F13).
	for _, want := range []string{"email.provider", "email.sesRegion", "email.fromAddress", "email.baseUrl"} {
		found := false
		for _, k := range static {
			found = found || k == want
		}
		if !found {
			t.Errorf("%q must be statically ReadOnly (Helm-only; settings audit F13)", want)
		}
	}
}

// TestInstanceSettings_InertKeysRemoved (F12, F16): the keys deleted rather
// than wired are gone from the schema and the registry.
//   - credentials.autoProvision: seeding is unconditional (auto-apply rules
//     replaced it); the toggle governed nothing.
//   - workspace.defaultSecurityLevel: only ever reached a metric label; the
//     isolation knob is the Helm runtimeClass (gVisor).
//   - workflows.maxNodeOutputBytes: node output is uncapped by design (ledger
//     item 7b removed the output_oversize error code; 3 MB outputs run live).
func TestInstanceSettings_InertKeysRemoved(t *testing.T) {
	idx := InstanceSettingIndex()
	for _, k := range []string{"credentials.autoProvision", "workspace.defaultSecurityLevel", "workflows.maxNodeOutputBytes"} {
		if _, ok := idx[k]; ok {
			t.Errorf("%q is still in InstanceSettings()", k)
		}
		if IsKnown(k) {
			t.Errorf("%q is still registered in KnownKeys", k)
		}
	}
}

// TestInstanceSettings_EmailKeysRefuseWrites (F13): email.* are Helm-only.
// PUT must be refused with ErrReadOnly (→ 409) even when Helm configured
// nothing, and Schema() must report them ReadOnly.
func TestInstanceSettings_EmailKeysRefuseWrites(t *testing.T) {
	svc := newTestInstanceService() // no SetHelmOverrides call at all
	for _, k := range []string{"email.provider", "email.sesRegion", "email.fromAddress", "email.baseUrl"} {
		if err := svc.Set(context.Background(), k, "ses"); !errors.Is(err, ErrReadOnly) {
			t.Errorf("Set(%q) = %v, want ErrReadOnly", k, err)
		}
	}
	for _, def := range svc.Schema() {
		if strings.HasPrefix(def.Key, "email.") && !def.ReadOnly {
			t.Errorf("Schema() reports %q editable", def.Key)
		}
	}
	// A non-email key stays writable (the static flag is per key).
	if err := svc.Set(context.Background(), "instance.motd", "hi"); err != nil {
		t.Errorf("Set(instance.motd) = %v, want nil", err)
	}
}

// TestInstanceSettings_EmailNoFalseRestartComment (F13): the schema comment
// claimed an API restart applies DB-stored email values; it never did.
func TestInstanceSettings_EmailNoFalseRestartComment(t *testing.T) {
	src, err := os.ReadFile("schema.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(src), "restart the API for the new provider") {
		t.Error("schema.go still carries the false email restart comment")
	}
}

// TestInstanceSettings_RequiresRestart (F14): exactly the keys read once at
// API boot carry RequiresRestart, so the admin UI can badge them.
func TestInstanceSettings_RequiresRestart(t *testing.T) {
	want := map[string]bool{
		"credentials.bedrockEnabled":      true, // ensureBedrockCredential, app.New only
		"devPreview.enabled":              true, // devPreviewConfigFromSettings, handler construction
		"devPreview.maxResponseBytes":     true,
		"devPreview.maxConnsPerWorkspace": true,
	}
	for _, def := range InstanceSettings() {
		if def.RequiresRestart != want[def.Key] {
			t.Errorf("%q RequiresRestart = %v, want %v", def.Key, def.RequiresRestart, want[def.Key])
		}
		if def.RequiresRestart && !strings.Contains(def.Description, "restart") {
			t.Errorf("%q requires a restart but its description does not say so: %q", def.Key, def.Description)
		}
	}
	raw, err := json.Marshal(InstanceSettingIndex()["devPreview.enabled"])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"requiresRestart":true`) {
		t.Errorf("RequiresRestart must serialize as requiresRestart: %s", raw)
	}
}

// TestInstanceSettings_RateLimitCopy (F15): under the default token_bucket
// strategy defaultLimit is a per-second refill rate per API replica, and
// windowMinutes only applies to the window strategies.
func TestInstanceSettings_RateLimitCopy(t *testing.T) {
	idx := InstanceSettingIndex()
	if d := idx["rateLimiting.defaultLimit"].Description; !strings.Contains(d, "per second per API replica") {
		t.Errorf("rateLimiting.defaultLimit description = %q", d)
	}
	if d := idx["rateLimiting.windowMinutes"].Description; !strings.Contains(d, "fixed_window") || !strings.Contains(d, "token_bucket") {
		t.Errorf("rateLimiting.windowMinutes description must say it applies only to the window strategies: %q", d)
	}
}

// TestSeed_SkipsStaticReadOnlyKeys: a Helm projection has no DB value, so
// the seed job must not (re)insert rows for it.
func TestSeed_SkipsStaticReadOnlyKeys(t *testing.T) {
	store := &seedRecorder{}
	if _, err := Seed(context.Background(), store, nil); err != nil {
		t.Fatal(err)
	}
	for _, k := range store.inserted {
		if strings.HasPrefix(k, "email.") {
			t.Errorf("Seed inserted a row for the Helm projection %q", k)
		}
	}
	if len(store.inserted) == 0 {
		t.Fatal("Seed inserted nothing — vacuous")
	}
}

type seedRecorder struct{ inserted []string }

func (s *seedRecorder) GetAllInstanceSettings(context.Context) (map[string]json.RawMessage, error) {
	return map[string]json.RawMessage{}, nil
}

func (s *seedRecorder) InsertInstanceSettingIfMissing(_ context.Context, key string, _ json.RawMessage) (bool, error) {
	s.inserted = append(s.inserted, key)
	return true, nil
}

func (s *seedRecorder) UpgradeUntouchedInstanceSetting(context.Context, string, json.RawMessage, json.RawMessage) (bool, error) {
	return false, nil
}

// walkHelmOverrideKeys returns every string-literal map key passed to a
// SetHelmOverrides(map[string]any{…}) call in non-test Go code outside
// pkg/settings.
func walkHelmOverrideKeys(t *testing.T, root string) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	selfDir := filepath.Join(root, "pkg", "settings")
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if path != root && (strings.HasPrefix(name, ".") || name == "vendor" || name == "node_modules" || name == "testdata" || path == selfDir) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, perr := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if perr != nil {
			return perr
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 1 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "SetHelmOverrides" {
				return true
			}
			lit, ok := call.Args[0].(*ast.CompositeLit)
			if !ok {
				return true
			}
			for _, el := range lit.Elts {
				if kv, ok := el.(*ast.KeyValueExpr); ok {
					if s, ok := stringLit(kv.Key); ok {
						out[s] = true
					}
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return out
}

// typedGetterKeys parses instance_service.go for the typed getters
// (`func (s *InstanceService) X(ctx) (…) { return s.GetY(ctx, KeyZ.Name()) }`)
// and returns method name → setting key, so a caller of s.X(ctx) outside
// pkg/settings counts as a reader of that key.
func typedGetterKeys(t *testing.T) map[string]string {
	t.Helper()
	typed := typedKeyNames(t)
	f, err := parser.ParseFile(token.NewFileSet(), "instance_service.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, decl := range f.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Recv == nil || fd.Body == nil || len(fd.Body.List) != 1 {
			continue
		}
		ret, ok := fd.Body.List[0].(*ast.ReturnStmt)
		if !ok || len(ret.Results) != 1 {
			continue
		}
		call, ok := ret.Results[0].(*ast.CallExpr)
		if !ok || len(call.Args) != 2 {
			continue
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); !ok || !instanceGetterNames[sel.Sel.Name] {
			continue
		}
		nameCall, ok := call.Args[1].(*ast.CallExpr)
		if !ok {
			continue
		}
		nsel, ok := nameCall.Fun.(*ast.SelectorExpr)
		if !ok || nsel.Sel.Name != "Name" {
			continue
		}
		if id, ok := nsel.X.(*ast.Ident); ok {
			if key, ok := typed[id.Name]; ok {
				out[fd.Name.Name] = key
			}
		}
	}
	if len(out) == 0 {
		t.Fatal("no typed getters found in instance_service.go")
	}
	return out
}

// aggregateGetterKeys are the typed getters that read SEVERAL keys and so
// do not fit typedGetterKeys' one-return-one-key shape. A caller outside
// pkg/settings of s.X(ctx) counts as a reader of every listed key; the list
// is pinned against the getter's behavior by
// TestInstanceSettings_AggregateGettersReadTheirKeys.
var aggregateGetterKeys = map[string][]string{
	// Explicit workspace limits (#2548): the workspace service reads all
	// four resource defaults through this one getter.
	"DefaultWorkspaceResources": {
		KeyWorkspaceDefaultResourcesCPU.Name(), KeyWorkspaceDefaultResourcesCPULimit.Name(),
		KeyWorkspaceDefaultResourcesMemory.Name(), KeyWorkspaceDefaultResourcesMemoryLimit.Name(),
	},
}

// TestInstanceSettings_AggregateGettersReadTheirKeys pins aggregateGetterKeys
// so the reader carve-out cannot drift from what the getter really reads:
// each listed key, set to a distinct value, must surface in the result.
func TestInstanceSettings_AggregateGettersReadTheirKeys(t *testing.T) {
	svc := newTestInstanceService()
	want := map[string]string{
		KeyWorkspaceDefaultResourcesCPU.Name():         "750m",
		KeyWorkspaceDefaultResourcesCPULimit.Name():    "3",
		KeyWorkspaceDefaultResourcesMemory.Name():      "3Gi",
		KeyWorkspaceDefaultResourcesMemoryLimit.Name(): "12Gi",
	}
	if len(want) != len(aggregateGetterKeys["DefaultWorkspaceResources"]) {
		t.Fatalf("aggregateGetterKeys[DefaultWorkspaceResources] lists %d keys, this pin covers %d",
			len(aggregateGetterKeys["DefaultWorkspaceResources"]), len(want))
	}
	svc.SetHelmOverrides(map[string]any{
		KeyWorkspaceDefaultResourcesCPU.Name():         want[KeyWorkspaceDefaultResourcesCPU.Name()],
		KeyWorkspaceDefaultResourcesCPULimit.Name():    want[KeyWorkspaceDefaultResourcesCPULimit.Name()],
		KeyWorkspaceDefaultResourcesMemory.Name():      want[KeyWorkspaceDefaultResourcesMemory.Name()],
		KeyWorkspaceDefaultResourcesMemoryLimit.Name(): want[KeyWorkspaceDefaultResourcesMemoryLimit.Name()],
	})
	r, err := svc.DefaultWorkspaceResources(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{
		KeyWorkspaceDefaultResourcesCPU.Name():         r.CPU,
		KeyWorkspaceDefaultResourcesCPULimit.Name():    r.CPULimit,
		KeyWorkspaceDefaultResourcesMemory.Name():      r.Memory,
		KeyWorkspaceDefaultResourcesMemoryLimit.Name(): r.MemoryLimit,
	}
	for _, k := range aggregateGetterKeys["DefaultWorkspaceResources"] {
		if got[k] != want[k] {
			t.Errorf("DefaultWorkspaceResources did not read %q: got %q, want %q", k, got[k], want[k])
		}
	}
}

// walkTypedGetterReads returns the keys read through a typed getter
// (one-argument call whose selector names a typed getter) in non-test Go
// code outside pkg/settings.
func walkTypedGetterReads(t *testing.T, root string) map[string]bool {
	t.Helper()
	getters := typedGetterKeys(t)
	out := map[string]bool{}
	selfDir := filepath.Join(root, "pkg", "settings")
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if path != root && (strings.HasPrefix(name, ".") || name == "vendor" || name == "node_modules" || name == "testdata" || path == selfDir) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, perr := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if perr != nil {
			return perr
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 1 {
				return true
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
				if key, ok := getters[sel.Sel.Name]; ok {
					out[key] = true
				}
				for _, key := range aggregateGetterKeys[sel.Sel.Name] {
					out[key] = true
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return out
}
