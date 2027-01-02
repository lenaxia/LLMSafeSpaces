// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package repolint

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// DeletedSymbolsReport lists resurrected references to deleted symbols:
// the US-70.5 secret-delivery demolition (issue #1209) and the dead
// parallel auth/validation middleware (tsk-arctic-cipher-notices).
type DeletedSymbolsReport struct {
	Violations []string
}

func (r DeletedSymbolsReport) OK() bool { return len(r.Violations) == 0 }

func (r DeletedSymbolsReport) String() string {
	if r.OK() {
		return "ok: no references to deleted symbols"
	}
	var b strings.Builder
	b.WriteString("references to deleted symbols present (demolition gate). US-70.5 / issue #1209 replacements: BuildWorkspaceBatch/GetCachedDEKForUser/applySecretsBatch/resync-secrets. Dead middleware-package auth/validation replacements: services.GetAuth().AuthMiddleware()/OptionalAuthMiddleware(), AdminGuard, OrgMemberGuard/OrgAdminGuard, WorkspaceAccessMiddleware, handler-side ShouldBindJSON + bindingErrorMessage:\n")
	for _, v := range r.Violations {
		fmt.Fprintf(&b, "  - %s\n", v)
	}
	b.WriteString("historical worklogs/ and design/ are exempt. If a symbol is genuinely needed again, remove it from deletedSymbols or deletedSymbolPatterns in deleted_symbols.go in the same change.\n")
	return b.String()
}

// deletedSymbols are the exact identifiers and artifacts the demolition
// removed. Anchored to specific names: the literal string
// "reload-secrets" legitimately survives for the API-side manual-resync
// route and the resync naming, so only the deleted pod-side identifiers
// are pinned.
var deletedSymbols = []string{
	"InjectSecrets",
	"InjectSessionlessSecrets",
	"InjectSecretsForPodBootstrap",
	"rehydrateDEKFromJWTSession",
	"GetDEKForUser",
	"secretautopush",
	"UserCredsPresent",
	"last-reload-secrets",
	"writeReloadSecretsCache",
	"loadReloadSecretsCache",
	"reloadSecretsHandler",
	"pushInitialSpawnEnv",
}

// deletedSymbolPattern pins a deleted identifier whose bare name is too
// generic for deletedSymbols' substring match (AuthMiddleware is also the
// live auth-service method). under, when set, scopes the pin to files
// below that repo-relative directory.
type deletedSymbolPattern struct {
	name  string
	re    *regexp.Regexp
	under string
}

// deletedSymbolPatterns: the unwired middleware-package auth/validation
// stack (auth.go, validation.go). Production auth is the auth service's
// AuthMiddleware()/OptionalAuthMiddleware() plus the guard middlewares;
// the deleted copy had its own skip-path list and a permission model
// (RequirePermissions) that nothing enforced.
var deletedSymbolPatterns = []deletedSymbolPattern{
	{name: "middleware.AuthMiddleware", re: regexp.MustCompile(`\bmiddleware\.AuthMiddleware\b`)},
	{name: "middleware.AuthConfig", re: regexp.MustCompile(`\bmiddleware\.AuthConfig\b`)},
	{name: "func AuthMiddleware", re: regexp.MustCompile(`\bfunc AuthMiddleware\(`), under: "api/internal/middleware"},
	{name: "type AuthConfig", re: regexp.MustCompile(`\btype AuthConfig\b`), under: "api/internal/middleware"},
	{name: "extractToken", re: regexp.MustCompile(`\bextractToken\b`), under: "api/internal/middleware"},
	{name: "AuthorizationMiddleware", re: regexp.MustCompile(`\bAuthorizationMiddleware\b`)},
	{name: "RequirePermissions", re: regexp.MustCompile(`\bRequirePermissions\b`)},
	{name: "DefaultAuthConfig", re: regexp.MustCompile(`\bDefaultAuthConfig\b`)},
	{name: "shouldSkipAuth", re: regexp.MustCompile(`\bshouldSkipAuth\b`)},
	{name: "authMethodForToken", re: regexp.MustCompile(`\bauthMethodForToken\b`)},
	{name: "ValidationMiddleware", re: regexp.MustCompile(`\bValidationMiddleware\b`)},
	{name: "ValidateRequest", re: regexp.MustCompile(`\bValidateRequest\b`)},
	{name: "ValidationConfig", re: regexp.MustCompile(`\bValidationConfig\b`)},
	{name: "DefaultValidationConfig", re: regexp.MustCompile(`\bDefaultValidationConfig\b`)},
	{name: "getValidationErrorMessage", re: regexp.MustCompile(`\bgetValidationErrorMessage\b`)},
	{name: "validateQueryParams", re: regexp.MustCompile(`\bvalidateQueryParams\b`)},
	{name: "validatePathParams", re: regexp.MustCompile(`\bvalidatePathParams\b`)},
	{name: "validateNoHTML", re: regexp.MustCompile(`\bvalidateNoHTML\b`)},
	{name: "validateAlphanumSpace", re: regexp.MustCompile(`\bvalidateAlphanumSpace\b`)},
	{name: "validateISO8601", re: regexp.MustCompile(`\bvalidateISO8601\b`)},
}

// deletedSymbolsExemptDirs are historical-record trees: worklog and
// design prose name deleted symbols by design and never compile.
var deletedSymbolsExemptDirs = []string{
	"worklogs",
	"design",
}

// deletedSymbolsExemptSuffixes are the pin list itself — this check
// and its test necessarily name every deleted symbol exactly once, in
// the one audited place that defines the gate. Suffix-matched so the
// check works from any walk root.
var deletedSymbolsExemptSuffixes = []string{
	"repolint/deleted_symbols.go",
	"repolint/deleted_symbols_test.go",
}

// deletedSymbolPatternsAny is the union of deletedSymbolPatterns: one
// pass per file instead of one per pattern on the common clean path.
var deletedSymbolPatternsAny = func() *regexp.Regexp {
	alts := make([]string, len(deletedSymbolPatterns))
	for i, p := range deletedSymbolPatterns {
		alts[i] = p.re.String()
	}
	return regexp.MustCompile(strings.Join(alts, "|"))
}()

// DeletedSymbolsCheck fails when any non-historical .go file references
// a deleted symbol. This is the mechanical guard against the
// stale-branch-merge resurrection mode (the c9c68684 precedent the
// ForbiddenPaths check was built for) applied to identifiers instead of
// paths.
func DeletedSymbolsCheck(root string) (DeletedSymbolsReport, error) {
	var violations []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "vendor" || name == "node_modules" {
				return filepath.SkipDir
			}
			for _, ex := range deletedSymbolsExemptDirs {
				if name == ex {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		data, rErr := os.ReadFile(path) //nolint:gosec // G122: repo-rooted lint scan (same trust domain as event_literal.go's read)
		if rErr != nil {
			return rErr
		}
		rel, rErr := filepath.Rel(root, path)
		if rErr != nil {
			return rErr
		}
		rel = filepath.ToSlash(rel)
		for _, ex := range deletedSymbolsExemptSuffixes {
			if strings.HasSuffix(rel, ex) {
				return nil
			}
		}
		for _, sym := range deletedSymbols {
			if strings.Contains(string(data), sym) {
				violations = append(violations, fmt.Sprintf("%s: %s", rel, sym))
			}
		}
		if !deletedSymbolPatternsAny.Match(data) {
			return nil
		}
		for _, p := range deletedSymbolPatterns {
			if p.under != "" && !strings.HasPrefix(rel, p.under+"/") {
				continue
			}
			if p.re.Match(data) {
				violations = append(violations, fmt.Sprintf("%s: %s", rel, p.name))
			}
		}
		return nil
	})
	if err != nil {
		return DeletedSymbolsReport{}, fmt.Errorf("walk %s: %w", root, err)
	}
	return DeletedSymbolsReport{Violations: violations}, nil
}
