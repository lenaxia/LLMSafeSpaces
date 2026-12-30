// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app_test

// Production wiring pin for the org leg of the /me/runs/:runId owner
// check (PR #2649, review r1 test-integrity finding). The handler's
// org leg fails closed when no checker is wired: an unwired
// WorkflowsHandler answers 404 for every org-owned run, admins
// included. No handler or router test can see a dropped wiring (they
// construct their own handler), so app.go is pinned here: the user
// workflows handler, the one the /me/runs routes are mounted on, must
// get SetOrgAdminChecker(pgOrgStore) inside its nil guard.

import (
	"context"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/lenaxia/llmsafespaces/api/internal/services/database"
)

// The production checker must stay the Postgres org store (whose
// IsOrgAdmin is exercised against real Postgres by
// server.TestIntegrationRouterRunScope).
var _ interface {
	IsOrgAdmin(ctx context.Context, orgID, userID string) (bool, error)
} = (*database.PgOrgStore)(nil)

func TestRunScope_OrgAdminCheckerWired(t *testing.T) {
	raw, err := os.ReadFile("app.go")
	if err != nil {
		t.Fatalf("app.go not readable from test cwd: %v", err)
	}
	// Drop comment lines so a commented-out call cannot satisfy the pin.
	var code []string
	for _, l := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "//") {
			continue
		}
		code = append(code, l)
	}
	src := strings.Join(code, "\n")

	const call = "userWorkflowsHandler.SetOrgAdminChecker(pgOrgStore)"
	if n := strings.Count(src, call); n != 1 {
		t.Fatalf("app.go: want exactly one %q, found %d: the /me/runs org leg fails closed (404 for org admins) without it", call, n)
	}
	// It must sit inside the userWorkflowsHandler nil guard that follows
	// pgOrgStore's construction (the deferred-injection block).
	const guard = "if userWorkflowsHandler != nil {"
	at := strings.Index(src, call)
	g := strings.LastIndex(src[:at], guard)
	if g == -1 {
		t.Fatalf("app.go: %q is not inside %q", call, guard)
	}
	if strings.Contains(src[g:at], "\n\t\t}\n") {
		t.Fatalf("app.go: %q is not inside the %q block it follows", call, guard)
	}
	if !strings.Contains(src[:g], "pgOrgStore") {
		t.Fatal("app.go: the SetOrgAdminChecker block must come after pgOrgStore is built")
	}
	// The handler wired is the one the /me/runs routes are mounted on.
	if !regexp.MustCompile(`\bUserWorkflowsHandler:\s+userWorkflowsHandler,`).MatchString(src) {
		t.Fatal("app.go: userWorkflowsHandler must be the RouterConfig.UserWorkflowsHandler (the /me/runs routes' handler)")
	}
}
