// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package settings

import "testing"

// S8 (settings audit F22, 05 §6 #6): the env-only quota knobs
// LLMSAFESPACES_MAX_WORKSPACES_PER_USER and UPLOAD_MAX_BYTES /
// UPLOAD_TIMEOUT_MS become instance settings. These pins hold the key
// names, types, defaults (the old env defaults: unset = unlimited, 25 MiB,
// 5 min) and bounds the consumers rely on.
func TestInstanceSettings_PromotedEnvKeys(t *testing.T) {
	idx := InstanceSettingIndex()
	cases := []struct {
		keyName  string
		typedKey Key
		def      int
		min, max int
	}{
		{"workspace.maxWorkspacesPerUser", KeyWorkspaceMaxWorkspacesPerUser, 0, 0, 10000},
		{"uploads.maxBytes", KeyUploadsMaxBytes, 25 << 20, 1024, 1 << 30},
		{"uploads.timeoutMs", KeyUploadsTimeoutMs, 300000, 1000, 3600000},
	}
	for _, c := range cases {
		t.Run(c.keyName, func(t *testing.T) {
			def, ok := idx[c.keyName]
			if !ok {
				t.Fatalf("%q missing from InstanceSettings()", c.keyName)
			}
			if def.Type != TypeInt || def.Tier != 2 {
				t.Fatalf("type/tier = %v/%d, want int/2", def.Type, def.Tier)
			}
			if def.Default != c.def {
				t.Errorf("schema default = %v, want %d", def.Default, c.def)
			}
			if def.Min == nil || *def.Min != c.min || def.Max == nil || *def.Max != c.max {
				t.Errorf("bounds = %v..%v, want %d..%d", def.Min, def.Max, c.min, c.max)
			}
			if c.typedKey.Name() != c.keyName || c.typedKey.Default() != c.def {
				t.Errorf("typed key = %q/%v, want %q/%d", c.typedKey.Name(), c.typedKey.Default(), c.keyName, c.def)
			}
			if !IsKnown(c.keyName) {
				t.Errorf("%q not registered in KnownKeys", c.keyName)
			}
			if err := Validate(def, c.max+1); err == nil {
				t.Errorf("value above max must be rejected")
			}
			if err := Validate(def, c.min-1); err == nil {
				t.Errorf("value below min must be rejected")
			}
		})
	}
}
