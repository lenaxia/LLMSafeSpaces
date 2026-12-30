// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// Shell (pi's `bash` tool) is enabled by default on pi workspaces. pi
// has no permission system, so the only way the platform could disable
// shell is through the rendered tool selection. These pins resolve the
// delivered settings.json's `defaultTools` exactly the way the pinned pi
// does and assert `bash` survives.

// piBuiltinDefaultTools is DEFAULT_TOOL_NAMES in pi v1.10.0
// (packages/coding-agent/src/core/settings-manager.ts).
var piBuiltinDefaultTools = []string{"read", "bash", "edit", "write"}

func piIsToolModifier(entry string) bool {
	return strings.HasPrefix(entry, "+") || strings.HasPrefix(entry, "-")
}

// piResolveDefaultTools ports pi v1.10.0's resolveDefaultTools +
// applyToolModifiers: plain names replace the built-in selection, then
// +name adds and -name removes, in list order.
func piResolveDefaultTools(entries []string) []string {
	var plain []string
	for _, e := range entries {
		if !piIsToolModifier(e) {
			plain = append(plain, e)
		}
	}
	base := piBuiltinDefaultTools
	if len(plain) > 0 || len(entries) == 0 {
		base = plain
	}
	tools := append([]string(nil), base...)
	for _, e := range entries {
		if !piIsToolModifier(e) {
			continue
		}
		name := e[1:]
		idx := -1
		for i, t := range tools {
			if t == name {
				idx = i
				break
			}
		}
		switch {
		case strings.HasPrefix(e, "+") && idx == -1 && name != "":
			tools = append(tools, name)
		case strings.HasPrefix(e, "-") && idx != -1:
			tools = append(tools[:idx], tools[idx+1:]...)
		}
	}
	return tools
}

func TestPiResolveDefaultTools_PortMatchesUpstreamSemantics(t *testing.T) {
	for _, tc := range []struct {
		name    string
		entries []string
		want    []string
	}{
		{"modifiers keep the built-ins", []string{"+web_search"}, []string{"read", "bash", "edit", "write", "web_search"}},
		{"a removal drops bash", []string{"-bash"}, []string{"read", "edit", "write"}},
		{"plain names replace the built-ins", []string{"read", "grep"}, []string{"read", "grep"}},
		{"an empty list means no tools", []string{}, nil},
		{"a duplicate add is a no-op", []string{"+bash"}, []string{"read", "bash", "edit", "write"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, piResolveDefaultTools(tc.entries))
		})
	}
}

func TestConfigWriter_DefaultToolsKeepShell(t *testing.T) {
	dir := t.TempDir()
	_, err := NewConfigWriter(dir).Apply(agent.AgentConfigInput{})
	require.NoError(t, err)

	data, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	require.NoError(t, err)
	var settings struct {
		DefaultTools []string `json:"defaultTools"`
	}
	require.NoError(t, json.Unmarshal(data, &settings))
	require.NotNil(t, settings.DefaultTools, "the platform render carries a defaultTools selection")

	for _, e := range settings.DefaultTools {
		assert.True(t, strings.HasPrefix(e, "+"),
			"every platform default entry is an additive +name modifier; a plain name would replace pi's built-ins and drop bash (got %q)", e)
	}
	assert.Contains(t, piResolveDefaultTools(settings.DefaultTools), "bash",
		"the resolved pi tool selection must include bash: shell is allowed by default")
}

func TestWebAccessDefaultTools_NeverRemovesShell(t *testing.T) {
	assert.NotContains(t, webAccessDefaultTools, "-bash")
	assert.Contains(t, piResolveDefaultTools(webAccessDefaultTools), "bash")
}
