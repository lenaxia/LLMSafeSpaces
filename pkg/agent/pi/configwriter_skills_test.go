// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// WithPlatformSkillPaths (tsk-feral-canal-covers): every settings.json
// render lists the platform skill dir in pi's `skills` key (settings.md
// Resources: "Skill files or directories"), merged with whatever the
// user listed there.

const testSkillsDir = "/sandbox-runtime/skills"

func renderedSettings(t *testing.T, dir string) map[string]json.RawMessage {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	require.NoError(t, err)
	var settings map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &settings))
	return settings
}

func TestConfigWriter_PlatformSkillPaths_FreshRender(t *testing.T) {
	dir := t.TempDir()
	_, err := NewConfigWriter(dir, WithPlatformSkillPaths(testSkillsDir)).Apply(agent.AgentConfigInput{})
	require.NoError(t, err)

	var skills []string
	require.NoError(t, json.Unmarshal(renderedSettings(t, dir)["skills"], &skills))
	assert.Equal(t, []string{testSkillsDir}, skills)
}

func TestConfigWriter_PlatformSkillPaths_MergesUserEntriesWithoutDuplicates(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "settings.json"),
		[]byte(`{"skills":["~/my-skills","`+testSkillsDir+`"]}`), 0o600))

	for range 2 { // a second writer lifetime must not duplicate the entry
		_, err := NewConfigWriter(dir, WithPlatformSkillPaths(testSkillsDir)).Apply(agent.AgentConfigInput{})
		require.NoError(t, err)
	}
	var skills []string
	require.NoError(t, json.Unmarshal(renderedSettings(t, dir)["skills"], &skills))
	assert.Equal(t, []string{"~/my-skills", testSkillsDir}, skills, "the user's entries stay, ours appears once")
}

func TestConfigWriter_PlatformSkillPaths_LeavesForeignShapeAlone(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"skills":"not-a-list"}`), 0o600))

	_, err := NewConfigWriter(dir, WithPlatformSkillPaths(testSkillsDir)).Apply(agent.AgentConfigInput{})
	require.NoError(t, err)
	assert.JSONEq(t, `"not-a-list"`, string(renderedSettings(t, dir)["skills"]))
}

func TestConfigWriter_NoPlatformSkillPaths_NoSkillsKey(t *testing.T) {
	dir := t.TempDir()
	_, err := NewConfigWriter(dir).Apply(agent.AgentConfigInput{})
	require.NoError(t, err)
	assert.NotContains(t, renderedSettings(t, dir), "skills")
}
