// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

import (
	"os"
	"strings"
	"testing"

	k8sfake "k8s.io/client-go/kubernetes/fake"

	"github.com/lenaxia/llmsafespaces/api/internal/handlers"
)

// TestPodAutomationHandler_RefresherWired guards the workspace
// self-refresh delegation surface the same way the #407 logger guard
// guards observability (the TestPodWorkspaceRenameHandler_LoggerWired
// precedent, round-0 review finding 2): app.go constructs
// PodAutomationHandler and must install the workspace refresher in the
// same breath — a route whose delegation is unwired answers 503, and
// every handler-level test was blind to the deletion (they wire their
// own refresher). The construction + wiring pair is the unit under
// guard; the exact app.New sequence needs PostgreSQL/Redis.
func TestPodAutomationHandler_RefresherWired(t *testing.T) {
	fakeClientset := k8sfake.NewSimpleClientset()
	dbSvc := &fakeAppDBLookup{}

	h := handlers.NewPodAutomationHandlerFromClientset(
		fakeClientset, dbSvc,
		handlers.NewUserTriggersHandler(nil, nil, nil),
		handlers.NewUserWorkflowsHandler(nil, nil),
		"test-namespace",
	)
	if h.HasWorkspaceRefresher() {
		t.Fatalf("freshly-constructed PodAutomationHandler must not claim a refresher before SetWorkspaceRefresher is called")
	}
	h.SetWorkspaceRefresher(handlers.FailClosedRefresher{})
	if !h.HasWorkspaceRefresher() {
		t.Fatalf("SetWorkspaceRefresher must populate the handler's refresher — unwired, POST /internal/v1/automation/workspace/refresh answers 503 in production")
	}
}

// TestPodAutomationRefresherWiredInAppSource is the source-presence
// twin (the fsaudit_wiring_pin_test.go mechanics): the app.go wiring
// block — service delegation on the happy path, FailClosedRefresher on
// the broken-wiring path — must exist beside the handler construction.
// Deleting the block compiles and passes every handler test; this pin
// reddens instead.
func TestPodAutomationRefresherWiredInAppSource(t *testing.T) {
	raw, err := os.ReadFile("app.go")
	if err != nil {
		t.Fatalf("read app.go: %v", err)
	}
	src := string(raw)

	// The construction must exist…
	if !strings.Contains(src, "podAutomationHandler = handlers.NewPodAutomationHandlerFromClientset(") {
		t.Fatal("PodAutomationHandler construction missing from app.go")
	}
	// …AND the refresher wiring must exist beside it (construction
	// alone leaves the refresh route 503-unwired).
	if !strings.Contains(src, "podAutomationHandler.SetWorkspaceRefresher(wsSvc)") {
		t.Fatal("podAutomationHandler.SetWorkspaceRefresher(wsSvc) missing from app.go — POST /internal/v1/automation/workspace/refresh would answer 503 in production (round-0 review finding 2)")
	}
	// …AND the fail-closed fallback must exist for broken service
	// wiring (the rename path's posture: the route never silently
	// vanishes — it 500s loudly).
	if !strings.Contains(src, "podAutomationHandler.SetWorkspaceRefresher(handlers.FailClosedRefresher{})") {
		t.Fatal("the FailClosedRefresher fallback missing from app.go — broken workspace-service wiring would leave the refresh route silently 503 instead of failing loudly (the rename path's fail-closed posture)")
	}
}
