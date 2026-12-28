// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app_test

// Settings audit S6 wiring pins. The engine, webhook and settings tests
// all pass with their settings seam nil (each falls back to the
// historical constant), so the production wiring in app.go's New() needs
// its own pin — the same source-scan philosophy as
// workflow_scheduler_wiring_test.go (constructing App needs a cluster).

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
)

// compositeHasField reports whether a composite literal whose type text
// is typeName sets field to the identifier value.
func compositeHasField(t *testing.T, f *ast.File, typeName, field, value string) bool {
	t.Helper()
	found := false
	ast.Inspect(f, func(n ast.Node) bool {
		cl, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		sel, ok := cl.Type.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != typeName {
			return true
		}
		for _, el := range cl.Elts {
			kv, ok := el.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			k, _ := kv.Key.(*ast.Ident)
			v, _ := kv.Value.(*ast.Ident)
			if k != nil && v != nil && k.Name == field && v.Name == value {
				found = true
			}
		}
		return true
	})
	return found
}

func parseAppGo(t *testing.T) (*ast.File, string) {
	t.Helper()
	raw, err := os.ReadFile("app.go")
	if err != nil {
		t.Skipf("app.go not readable from test cwd: %v", err)
	}
	f, err := parser.ParseFile(token.NewFileSet(), "app.go", raw, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	return f, string(raw)
}

func TestWorkflowEngine_SettingsWired(t *testing.T) {
	f, _ := parseAppGo(t)
	for _, typ := range []string{"Reconciler", "Scheduler"} {
		if !compositeHasField(t, f, typ, "Settings", "instanceSettings") {
			t.Errorf("app.go: the apiwf.%s literal must set Settings: instanceSettings — without it "+
				"workflows.workspaceActivationTimeoutSec / maxRunDurationSec are inert again (settings audit F12)", typ)
		}
	}
}

func TestWebhookReceiver_RateSettingsWired(t *testing.T) {
	_, src := parseAppGo(t)
	if !strings.Contains(src, "webhookReceiverHandler.SetRateChecker(svc.GetRateLimiter(), instanceSettings)") {
		t.Error("app.go must pass instanceSettings to the webhook receiver — triggers.webhookRateLimitPerSec is read per delivery (settings audit F12)")
	}
}

// The email projection must be unconditional: gating it on Helm having
// set a value is what left email.* editable-but-inert (F13).
func TestEmailSettings_ProjectedUnconditionally(t *testing.T) {
	_, src := parseAppGo(t)
	at := strings.Index(src, `"email.provider":    cfg.Email.Provider,`)
	if at == -1 {
		t.Fatal("app.go: email.* SetHelmOverrides projection not found")
	}
	window := src[max(0, at-400):at]
	if strings.Contains(window, "if cfg.Email.") {
		t.Error("app.go: the email.* projection must not be conditional on Helm values (settings audit F13)")
	}
}
