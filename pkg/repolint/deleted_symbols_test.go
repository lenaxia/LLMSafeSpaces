// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package repolint

import (
	"os"
	"path/filepath"
	"testing"
)

// TestDeletedSymbolsCheck_CleanTree: no .go file references a deleted
// symbol → OK.
func TestDeletedSymbolsCheck_CleanTree(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "pkg", "x"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pkg", "x", "a.go"), []byte("package x\n// GetDEKServerSide is fine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rep, err := DeletedSymbolsCheck(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK() {
		t.Fatalf("expected clean tree, got:\n%s", rep.String())
	}
}

// TestDeletedSymbolsCheck_DetectsResurrection: a .go file naming a
// deleted symbol is reported; worklogs/ and design/ are exempt.
func TestDeletedSymbolsCheck_DetectsResurrection(t *testing.T) {
	dir := t.TempDir()
	for _, sub := range []string{"api", "worklogs", "design"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "api", "a.go"), []byte("package api\n// reloadSecretsHandler came back\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "worklogs", "w.go"), []byte("package worklogs\n// GetDEKForUser history\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "design", "d.go"), []byte("package design\n// secretautopush history\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	rep, err := DeletedSymbolsCheck(dir)
	if err != nil {
		t.Fatal(err)
	}
	if rep.OK() {
		t.Fatal("expected the api/ resurrection to be reported")
	}
	if len(rep.Violations) != 1 || rep.Violations[0] != filepath.Join("api", "a.go")+": reloadSecretsHandler" {
		t.Fatalf("expected exactly the api violation, got %v", rep.Violations)
	}
}

// TestDeletedSymbolsCheck_RepoTree is the live pin: the repository
// itself must stay grep-clean (the #1209 demolition gate).
func TestDeletedSymbolsCheck_RepoTree(t *testing.T) {
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	rep, err := DeletedSymbolsCheck(root)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK() {
		t.Fatalf("US-70.5 demolition gate violated:\n%s", rep.String())
	}
}

// TestDeletedSymbolsCheck_DeadAuthValidationMiddleware: re-adding the
// deleted middleware-package auth/validation stack is reported, while the
// live auth-service AuthMiddleware()/OptionalAuthMiddleware() methods and
// the pkg/types AuthConfig wire type stay clean.
func TestDeletedSymbolsCheck_DeadAuthValidationMiddleware(t *testing.T) {
	cases := []struct {
		name string
		path string
		src  string
		want string // "" = no violation
	}{
		{"package-level AuthMiddleware decl", "api/internal/middleware/auth.go", "package middleware\nfunc AuthMiddleware(a, l any) {}\n", "func AuthMiddleware"},
		{"AuthConfig type decl", "api/internal/middleware/auth.go", "package middleware\ntype AuthConfig struct{}\n", "type AuthConfig"},
		{"qualified AuthMiddleware call", "api/internal/server/r.go", "package server\nvar _ = middleware.AuthMiddleware(nil, nil)\n", "middleware.AuthMiddleware"},
		{"RequirePermissions", "api/internal/server/r.go", "package server\nvar _ = middleware.RequirePermissions(\"admin:read\")\n", "RequirePermissions"},
		{"AuthorizationMiddleware", "api/internal/middleware/authz.go", "package middleware\nfunc AuthorizationMiddleware() {}\n", "AuthorizationMiddleware"},
		{"ValidationMiddleware", "api/internal/middleware/v.go", "package middleware\nfunc ValidationMiddleware() {}\n", "ValidationMiddleware"},
		{"ValidateRequest", "api/internal/middleware/v.go", "package middleware\nfunc ValidateRequest() {}\n", "ValidateRequest"},
		{"live service method", "api/internal/services/auth/auth.go", "package auth\nfunc (s *Service) AuthMiddleware() {}\nfunc (s *Service) OptionalAuthMiddleware() {}\nfunc (s *Service) extractToken() {}\n", ""},
		{"live router call", "api/internal/server/router.go", "package server\nvar _ = services.GetAuth().AuthMiddleware()\n", ""},
		{"pkg/types AuthConfig", "pkg/types/auth.go", "package types\ntype AuthConfig struct{}\n", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			full := filepath.Join(dir, filepath.FromSlash(tc.path))
			if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(tc.src), 0o600); err != nil {
				t.Fatal(err)
			}
			rep, err := DeletedSymbolsCheck(dir)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == "" {
				if !rep.OK() {
					t.Fatalf("expected clean, got %v", rep.Violations)
				}
				return
			}
			want := tc.path + ": " + tc.want
			for _, v := range rep.Violations {
				if v == want {
					return
				}
			}
			t.Fatalf("expected violation %q, got %v", want, rep.Violations)
		})
	}
}

// TestDeletedSymbolsCheck_APITree pins the api/ tree, where the dead
// middleware-package auth/validation stack lived.
func TestDeletedSymbolsCheck_APITree(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "api")); err != nil {
		t.Skipf("api tree not present: %v", err)
	}
	rep, err := DeletedSymbolsCheck(root)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK() {
		t.Fatalf("deleted-symbols gate violated:\n%s", rep.String())
	}
}
