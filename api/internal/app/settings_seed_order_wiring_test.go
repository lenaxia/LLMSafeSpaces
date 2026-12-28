// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app_test

// Review of #2647 (robustness): the boot must seed instance settings
// BEFORE loading the 60s-TTL cache, or the SupersededDefaults upgrade
// (harness.enabled [opencode] -> [opencode, pi]) is served stale on the
// upgrade boot. settings.SeedThenLoad owns that order and is
// born-red-tested in pkg/settings (TestSeedThenLoad_CacheSeesUpgradedDefault);
// this pins that app.go boots through it and never calls the cache's
// Start() on its own (the pre-fix order). Source scan: constructing App
// needs a cluster.

import (
	"go/ast"
	"testing"
)

func TestBoot_SettingsSeedThenLoadWiring(t *testing.T) {
	f, _ := parseAppGo(t)
	seedThenLoad, bareStart, bareSeed := 0, 0, 0
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		switch x := sel.X.(type) {
		case *ast.Ident:
			if x.Name == "settings" && sel.Sel.Name == "SeedThenLoad" {
				seedThenLoad++
			}
			if x.Name == "settings" && sel.Sel.Name == "Seed" {
				bareSeed++
			}
		case *ast.SelectorExpr:
			if x.Sel.Name == "instanceSettings" && sel.Sel.Name == "Start" {
				bareStart++
			}
		}
		return true
	})
	if seedThenLoad != 1 {
		t.Errorf("app.go calls settings.SeedThenLoad %d times, want 1", seedThenLoad)
	}
	if bareStart != 0 || bareSeed != 0 {
		t.Errorf("app.go calls instanceSettings.Start() %d / settings.Seed %d times directly; boot must go through settings.SeedThenLoad (seed before cache load)", bareStart, bareSeed)
	}
}
