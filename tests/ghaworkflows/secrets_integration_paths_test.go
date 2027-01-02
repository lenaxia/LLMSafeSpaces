// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package ghaworkflows

// secrets_integration_paths_test.go — pins for the secrets-integration.yml
// path gate (coverage audit 01-matrix.md §2.3, story S10 / gap 9). The
// gate used to be an inline regex that skipped the lane for a PR touching
// only the MCP auto-apply handler, pkg/mcp or pkg/types, so the
// MCPStoreIntegrationSuite (the #2562 surface) never ran on those PRs.
// hack/secrets-integration-paths.sh is EXECUTED here against file lists,
// so the decisions below are observed behavior.

import (
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func runPathGate(t *testing.T, files ...string) string {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	root := repoRoot(t)
	cmd := exec.Command("bash", filepath.Join(root, "hack/secrets-integration-paths.sh"))
	cmd.Dir = root
	cmd.Stdin = strings.NewReader(strings.Join(files, "\n"))
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("secrets-integration-paths.sh failed: %v\n%s", err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

func TestSecretsIntegrationPathGate_Decisions(t *testing.T) {
	cases := []struct {
		name  string
		files []string
		want  string
	}{
		// AC3 of S10: the MCP handler alone must run the lane.
		{"mcp handler only", []string{"api/internal/handlers/mcp_servers.go"}, "true"},
		{"pkg/mcp", []string{"pkg/mcp/server.go"}, "true"},
		{"pkg/types (ResolveMCPAutoApplyTarget)", []string{"pkg/types/mcp.go"}, "true"},
		// Rule 2: not in the static list, but imports pkg/secrets.
		{"pg-store handler by import", []string{"api/internal/handlers/secrets.go"}, "true"},
		{"pg-store handler by database/sql", []string{"api/internal/handlers/usage.go"}, "true"},
		// #2649: pinned by TestIntegrationRouterRunScope over PgOrgStore, no PG import.
		{"invitations handler (static)", []string{"api/internal/handlers/invitations.go"}, "true"},
		{"run-scope router pin", []string{"api/internal/server/router_run_scope_integration_test.go"}, "true"},
		{"pre-existing prefix", []string{"pkg/board/engine.go"}, "true"},
		// Audit L4 / S11: TestIntegration_OrphanedRunningRunIsRecovered and the
		// two-replica cron claim suite live here.
		{"workflow reconciler (L4 orphan sweep)", []string{"api/internal/workflows/engine.go"}, "true"},
		// S9 / gap 8: the keyrewrap CAS suite runs in this lane.
		{"keyrewrap service", []string{"api/internal/services/keyrewrap/service.go"}, "true"},
		// Story CF1: the config-plane manifest builder's PG suite.
		{"config plane builder", []string{"api/internal/services/configplanesvc/builder.go"}, "true"},
		{"config plane manifest type", []string{"pkg/configplane/manifest.go"}, "true"},
		{"the gate script itself", []string{"hack/secrets-integration-paths.sh"}, "true"},
		{"the workflow itself", []string{".github/workflows/secrets-integration.yml"}, "true"},
		{"empty diff runs", nil, "true"},
		// Negatives: these must keep skipping, or the gate is just "always".
		{"docs only", []string{"docs/README.md"}, "false"},
		{"handler with no PG store", []string{"api/internal/handlers/dev_preview.go"}, "false"},
		{"deleted handler (not on disk)", []string{"api/internal/handlers/no_such_handler_xyz.go"}, "false"},
		{"frontend only", []string{"frontend/src/App.tsx"}, "false"},
		{"mixed list, one hit", []string{"docs/README.md", "api/internal/handlers/mcp_servers.go"}, "true"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := runPathGate(t, tc.files...); got != tc.want {
				t.Fatalf("files %q: gate=%q, want %q", tc.files, got, tc.want)
			}
		})
	}
}

// Every handler that imports a PG-backed store package must trigger the
// lane. The import set is parsed with go/parser, independently of the
// script's grep, so a drift between "what calls a PG store" and the gate
// fails here.
func TestSecretsIntegrationPathGate_EveryPGStoreHandlerRunsTheLane(t *testing.T) {
	root := repoRoot(t)
	pgPkgs := []string{
		"github.com/lenaxia/llmsafespaces/pkg/secrets",
		"github.com/lenaxia/llmsafespaces/pkg/board",
		"github.com/lenaxia/llmsafespaces/pkg/workflows",
		"github.com/lenaxia/llmsafespaces/api/internal/services/database",
		"github.com/lenaxia/llmsafespaces/api/internal/services/passkey",
		"github.com/lenaxia/llmsafespaces/api/internal/services/sessionindex",
		"github.com/lenaxia/llmsafespaces/api/internal/services/usagestream",
		"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/buildsvc",
		"github.com/jackc/pgx/v5",
		"database/sql",
	}
	matches := func(imp string) bool {
		for _, p := range pgPkgs {
			if imp == p || strings.HasPrefix(imp, p+"/") {
				return true
			}
		}
		return false
	}
	paths, err := filepath.Glob(filepath.Join(root, "api/internal/handlers/*.go"))
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, p := range paths {
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", p, err)
		}
		pg := false
		for _, is := range f.Imports {
			v, _ := strconv.Unquote(is.Path.Value)
			if matches(v) {
				pg = true
				break
			}
		}
		if !pg {
			continue
		}
		checked++
		rel, _ := filepath.Rel(root, p)
		if got := runPathGate(t, rel); got != "true" {
			t.Errorf("%s imports a PG-backed store but the secrets-integration gate skips it", rel)
		}
	}
	if checked < 20 {
		t.Fatalf("only %d PG-store handlers found; the scan is broken", checked)
	}
}

// The workflow must call the script (not a stale inline regex) and run
// the MCP store suite verbosely, by name, exactly once.
func TestSecretsIntegrationWorkflow_WiresGateAndMCPSuite(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(repoRoot(t), ".github/workflows/secrets-integration.yml"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if !strings.Contains(s, "| bash hack/secrets-integration-paths.sh") {
		t.Error("changes job does not pipe the diff into hack/secrets-integration-paths.sh")
	}
	if strings.Contains(s, "grep -qE") {
		t.Error("an inline grep path filter is back in the workflow; keep the rules in the script")
	}
	if !strings.Contains(s, "-v -run '^TestMCPStoreIntegrationSuite$'") {
		t.Error("no verbose, named MCPStoreIntegrationSuite step")
	}
	// S9 / gap 8: the keyrewrap CAS race pins ran in no lane.
	// The step must stay -tags=integration (the pins are build-tagged) and
	// -v (the evidence is each pin's PASS line by name).
	if !regexp.MustCompile(`go test [^\n]*-tags=integration \\\n\s*-count=1 -v \\\n\s*\./api/internal/services/keyrewrap/\.\.\.`).MatchString(s) {
		t.Error("no verbose -tags=integration step runs the keyrewrap suite (CAS race pins)")
	}
	// Same for the rotate-kek step: the L2 pin
	// TestIntegration_Rotate_ConcurrentCredentialUpdateNotLost must be
	// visible by name.
	if !regexp.MustCompile(`go test [^\n]*-tags=integration \\\n\s*-count=1 -v \\\n\s*\./cmd/rotate-kek/\.\.\.`).MatchString(s) {
		t.Error("no verbose -tags=integration step runs the rotate-kek suite (L2 pin)")
	}
	if !strings.Contains(s, "-skip '^TestMCPStoreIntegrationSuite$'") {
		t.Error("the pkg/secrets package run must skip the MCP suite (it runs in its own step)")
	}
}
