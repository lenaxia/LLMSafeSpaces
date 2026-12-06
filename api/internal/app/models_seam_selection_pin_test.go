// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// models_seam_selection_pin_test.go — the ONE-selection-point grep pin
// (#2164 scope 2, acceptance 2; the AgentConfigWriter ruling —
// pkg/agent/agentconfig.go, "analogous to registering a database
// driver" — cited on the PR). The pre-#2164 bug WAS a call-site
// construction: app.go's models wiring built
// agentoc.NewWorkspaceClient directly, so a pi pod's catalog read was
// an opencode GET /provider against the pi bridge (404). The pin
// greps the API's non-test sources so future drift fails HERE, at
// test time.
//
// SCOPE (the parent review's [Am. 1] — binding): this pin covers the
// seam THIS story fixes — the API-side models/handler client. The
// pin as originally worded ("no call site constructs the concrete
// harness client") would go red on landing day over sites this story
// does not touch:
//   - the pod-side MCP seam client (cmd/workspace-agentd/
//     mcp_tools.go:58, 18 sites) — #2175's selection point
//     (seam_client.go), a SEPARATE scope;
//   - the reload status-checker factories (#2174's
//     agentoc.NewClient sites — landed since as
//     api/internal/app/status_checker_factory.go, that scope's own
//     selection point);
//   - test sources (handlers/models_test.go builds a WorkspaceClient
//     as its test double — the pin excludes _test.go by design).
//
// Pinned, precisely: across api/internal/app and
// api/internal/handlers NON-TEST sources, the concrete ModelClient
// arms are constructed at exactly one place —
// models_client_factory.go (the selection point):
//   - `agentoc.NewWorkspaceClient(` — the opencode arm;
//   - `agentpi.NewModelsClient(` — the pi arm.

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"
)

// modelsSeamPinSources walks the API's app and handlers packages'
// non-test .go files (the seam's blast radius).
func modelsSeamPinSources(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, dir := range []string{".", "../handlers"} {
		entries, err := os.ReadDir(dir)
		require.NoError(t, err, "read %s", dir)
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || filepath.Ext(name) != ".go" {
				continue
			}
			if len(name) > 8 && name[len(name)-8:] == "_test.go" {
				continue
			}
			b, err := os.ReadFile(filepath.Join(dir, name)) //nolint:gosec // package-local source
			require.NoError(t, err)
			out[name] = string(b)
		}
	}
	return out
}

func modelsSeamPinCount(t *testing.T, srcs map[string]string, pattern string) (int, []string) {
	t.Helper()
	re := regexp.MustCompile(pattern)
	total := 0
	var files []string
	for name, body := range srcs {
		n := len(re.FindAllString(body, -1))
		if n > 0 {
			total += n
			files = append(files, name)
		}
	}
	return total, files
}

func TestModelsSeamSelectionPoint_IsOne(t *testing.T) {
	srcs := modelsSeamPinSources(t)

	// The opencode arm: pre-#2164 this construction lived in app.go's
	// models wiring (the call-site anti-pattern the ruling indicts).
	total, files := modelsSeamPinCount(t, srcs, `agentoc\.NewWorkspaceClient\(`)
	require.Equal(t, 1, total, "the opencode ModelClient arm must be constructed at exactly ONE selection point; found in %v", files)
	require.Equal(t, []string{"models_client_factory.go"}, files, "the selection point is models_client_factory.go")

	// The pi arm: same rule.
	total, files = modelsSeamPinCount(t, srcs, `agentpi\.NewModelsClient\(`)
	require.Equal(t, 1, total, "the pi ModelClient arm must be constructed at exactly ONE selection point; found in %v", files)
	require.Equal(t, []string{"models_client_factory.go"}, files)
}
