// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package repolint

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// authzFixtureRouter mimics router.go's registration shapes: a Group
// chain through a local, a helper taking *gin.RouterGroup, a sibling
// block reusing the short name `g` for a different group, an Any, and a
// Handle over a method range.
const authzFixtureRouter = `package server

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

const hookPath = "/api/v1/hooks/:id"

func NewRouter() *gin.Engine {
	router := gin.New()
	ws := router.Group("/api/v1/workspaces")
	ws.POST("", nil)
	id := ws.Group("/:id")
	registerWorkspaceRoutes(id)
	if true {
		g := router.Group("/api/v1/me/workflows")
		g.PUT("/:id", nil)
	}
	if true {
		g := router.Group("/api/v1/me/triggers")
		g.DELETE("/:id", nil)
	}
	router.Group("/api/v1/admin/debug", nil).Any("/*path", nil)
	for _, m := range []string{http.MethodGet, http.MethodPost} {
		router.Handle(m, hookPath, nil)
	}
	return router
}

func registerWorkspaceRoutes(idGroup *gin.RouterGroup) {
	idGroup.PATCH("/resources", nil)
	idGroup.GET("/status", nil)
}
`

func writeAuthzFixture(t *testing.T, router, matrix string) string {
	t.Helper()
	root := t.TempDir()
	for rel, body := range map[string]string{AuthzRouterFile: router, AuthzMatrixFile: matrix} {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

const authzFixtureMatrix = "# METHOD\tPATH\tCLASS\tPIN\tNOTE\n" +
	"POST\t/api/v1/workspaces\tauthed\t-\n" +
	"PATCH\t/api/v1/workspaces/:id/resources\tworkspace\t-\n" +
	"PUT\t/api/v1/me/workflows/:id\thandler-scoped\tgap\tscoped in the workflows store\n" +
	"DELETE\t/api/v1/me/triggers/:id\thandler-scoped\tgap\tscoped in the triggers store\n" +
	"POST\t/api/v1/admin/debug/*path\tplatform-admin\t-\n" +
	"PUT\t/api/v1/admin/debug/*path\tplatform-admin\t-\n" +
	"PATCH\t/api/v1/admin/debug/*path\tplatform-admin\t-\n" +
	"DELETE\t/api/v1/admin/debug/*path\tplatform-admin\t-\n" +
	"POST\t/api/v1/hooks/:id\tcredential\t-\twebhook signature\n"

func TestStaticRoutes_ResolvesRouterShapes(t *testing.T) {
	routes, unresolved, err := StaticRoutes("router.go", []byte(authzFixtureRouter))
	if err != nil {
		t.Fatal(err)
	}
	if len(unresolved) != 0 {
		t.Fatalf("unresolved: %v", unresolved)
	}
	got := map[string]bool{}
	for _, r := range routes {
		got[r.Key()] = true
	}
	for _, want := range []string{
		"POST /api/v1/workspaces",
		"PATCH /api/v1/workspaces/:id/resources",
		"GET /api/v1/workspaces/:id/status",
		"PUT /api/v1/me/workflows/:id",
		"DELETE /api/v1/me/triggers/:id",
		"TRACE /api/v1/admin/debug/*path",
		"POST /api/v1/hooks/:id",
		"GET /api/v1/hooks/:id",
	} {
		if !got[want] {
			t.Errorf("missing %s (got %v)", want, got)
		}
	}
	// The sibling-block `g` must not cross-multiply.
	for _, bogus := range []string{"PUT /api/v1/me/triggers/:id", "DELETE /api/v1/me/workflows/:id"} {
		if got[bogus] {
			t.Errorf("resolver invented %s", bogus)
		}
	}
}

func TestAuthzMatrixCheck_FixtureIsClean(t *testing.T) {
	rep, err := AuthzMatrixCheck(writeAuthzFixture(t, authzFixtureRouter, authzFixtureMatrix))
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK() {
		t.Fatalf("want clean, got:\n%s", rep.String())
	}
	if rep.Routes != 9 || rep.Gaps != 2 {
		t.Fatalf("routes=%d gaps=%d, want 9/2", rep.Routes, rep.Gaps)
	}
}

// TestAuthzMatrixCheck_NewRouteWithoutRowFails is the S5 AC1 pin: adding
// a mutating route to the router without a matrix row reddens the gate.
func TestAuthzMatrixCheck_NewRouteWithoutRowFails(t *testing.T) {
	router := strings.Replace(authzFixtureRouter,
		`idGroup.PATCH("/resources", nil)`,
		`idGroup.PATCH("/resources", nil)
	idGroup.POST("/delete-everything", nil)`, 1)
	rep, err := AuthzMatrixCheck(writeAuthzFixture(t, router, authzFixtureMatrix))
	if err != nil {
		t.Fatal(err)
	}
	if rep.OK() || len(rep.Missing) != 1 || !strings.Contains(rep.Missing[0], "POST /api/v1/workspaces/:id/delete-everything") {
		t.Fatalf("want exactly the new route missing, got:\n%s", rep.String())
	}
	if !strings.Contains(rep.String(), AuthzMatrixFile) {
		t.Fatalf("the failure must name the matrix file:\n%s", rep.String())
	}
}

func TestAuthzMatrixCheck_StaleAndInvalidRows(t *testing.T) {
	matrix := authzFixtureMatrix +
		"POST\t/api/v1/gone\tauthed\t-\n" + // stale
		"POST\t/api/v1/workspaces\tauthed\t-\n" // duplicate
	matrix = strings.Replace(matrix, "PATCH\t/api/v1/workspaces/:id/resources\tworkspace", "PATCH\t/api/v1/workspaces/:id/resources\tauthed", 1)                                    // weaker than its mount
	matrix = strings.Replace(matrix, "POST\t/api/v1/hooks/:id\tcredential\t-\twebhook signature", "POST\t/api/v1/hooks/:id\tcredential\t-", 1)                                      // unjustified
	matrix = strings.Replace(matrix, "DELETE\t/api/v1/me/triggers/:id\thandler-scoped\tgap\tscoped in the triggers store", "DELETE\t/api/v1/me/triggers/:id\thandler-scoped\t-", 1) // no pin
	matrix = strings.Replace(matrix, "PUT\t/api/v1/me/workflows/:id\thandler-scoped\tgap", "PUT\t/api/v1/me/workflows/:id\thandler-scoped\tapi/x_test.go:TestNope", 1)              // missing pin file
	rep, err := AuthzMatrixCheck(writeAuthzFixture(t, authzFixtureRouter, matrix))
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Stale) != 1 || !strings.Contains(rep.Stale[0], "/api/v1/gone") {
		t.Errorf("stale: %v", rep.Stale)
	}
	joined := strings.Join(rep.Invalid, "\n")
	for _, want := range []string{"duplicate", "must be class workspace", "must justify", "needs a PIN", "PIN file api/x_test.go not found"} {
		if !strings.Contains(joined, want) {
			t.Errorf("invalid rows missing %q:\n%s", want, joined)
		}
	}
}

func TestAuthzMatrixCheck_UnresolvableRegistrationFails(t *testing.T) {
	router := strings.Replace(authzFixtureRouter, `ws.POST("", nil)`, `ws.POST(dynamicPath(), nil)`, 1)
	rep, err := AuthzMatrixCheck(writeAuthzFixture(t, router, authzFixtureMatrix))
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Unresolved) != 1 || !strings.Contains(rep.Unresolved[0], "non-literal route path") {
		t.Fatalf("want one unresolved registration, got %v", rep.Unresolved)
	}
}

// TestAuthzMatrixCheck_RepoIsClean runs the gate against this repository.
func TestAuthzMatrixCheck_RepoIsClean(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	rep, err := AuthzMatrixCheck(root)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK() {
		t.Fatalf("%s", rep.String())
	}
}
