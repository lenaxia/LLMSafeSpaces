// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// mcp_seam_selection_pin_test.go — the ONE-selection-point grep pin
// (#2175 acceptance 2): the harness seam client is constructed at
// exactly one place. The AgentConfigWriter ruling ("analogous to
// registering a database driver", pkg/agent/agentconfig.go) forbids
// call-site constructions — the pre-#2175 bug WAS one
// (mcp_tools.go:58's unconditional opencode.NewLoopbackClient against
// the agent addr, 404-dead on pi pods). The pin greps the package's
// non-test sources so future drift fails HERE, at build/test time.
//
// What is pinned, precisely:
//   - `func seamClientWithPassword` is defined exactly once, in
//     seam_client.go (the selection point);
//   - `pi.NewLoopbackSeamClient` (the pi arm) is constructed exactly
//     once, in seam_client.go;
//   - the AGENT ADDR (the harness port :4096 — opencode serve on
//     opencode pods, the pi bridge on pi pods) is fed to
//     opencode.NewLoopbackClient in exactly one place: seam_client.go.
//     The platform-API constructions (podPlatformClient, mcpAutomation,
//     board_pressure's registry client, board_presence_publisher) are
//     harness-NEUTRAL clients against the platform API URL, never the
//     agent addr — out of this seam's scope by the parent review's own
//     scoping.

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"
)

// seamPinSources walks the package's non-test .go files.
func seamPinSources(t *testing.T) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(".")
	require.NoError(t, err)
	out := map[string]string{}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || filepath.Ext(name) != ".go" {
			continue
		}
		if len(name) > 8 && name[len(name)-8:] == "_test.go" {
			continue
		}
		b, err := os.ReadFile(name) //nolint:gosec // package-local source
		require.NoError(t, err)
		out[name] = string(b)
	}
	return out
}

// seamPinCount counts occurrences of a pattern across the sources,
// returning the total and the files that matched.
func seamPinCount(t *testing.T, srcs map[string]string, pattern string) (int, []string) {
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

func TestSeamClientSelectionPoint_IsOne(t *testing.T) {
	srcs := seamPinSources(t)

	total, files := seamPinCount(t, srcs, `func seamClientWithPassword\(`)
	require.Equal(t, 1, total, "seamClientWithPassword must be defined at exactly ONE selection point; found in %v", files)
	require.Equal(t, []string{"seam_client.go"}, files, "the selection point lives in seam_client.go")

	total, files = seamPinCount(t, srcs, `pi\.NewLoopbackSeamClient\(`)
	require.Equal(t, 1, total, "the pi seam arm must be constructed only at the selection point; found in %v", files)
	require.Equal(t, []string{"seam_client.go"}, files)

	// The agent addr is the harness port — reachable only through the
	// selection point. (Pre-#2175: mcp_tools.go:58 constructed
	// opencode.NewLoopbackClient(getAgentAddr()) directly — this pin's
	// red.)
	total, files = seamPinCount(t, srcs, `NewLoopbackClient\(getAgentAddr\(`)
	require.Equal(t, 1, total, "the agent addr (harness port) must feed opencode.NewLoopbackClient at exactly ONE place — the selection point; found in %v", files)
	require.Equal(t, []string{"seam_client.go"}, files)
}
