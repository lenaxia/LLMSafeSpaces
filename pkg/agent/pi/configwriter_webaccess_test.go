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

// The platform's web-access default (#2464): a fresh pi workspace's
// delivered settings.json carries the web-search + web-fetch tools
// ENABLED, so a fresh pi session searches and fetches out of the box —
// the opencode leg's parity (its /api/websearch surface is native to the
// pinned harness; pi v1.8.0 has NO built-in web tools, so the capability
// rides pi's own package mechanism, settings.json's `packages` key, with
// the tools named by `defaultTools`).
//
// Born-red pins (the #2416 discipline):
//   - the delivered default WITHOUT the tools reddens: a fresh agent
//     dir's render must carry the package + the tool activation keys
//     (pre-fix the render produced no settings.json at all);
//   - the hand-written-settings survival contract (#2348) holds: a user's
//     hand-written settings.json keys survive verbatim — the platform
//     default fills ONLY what the user has not set, never clobbers.

// TestConfigWriter_DefaultWebToolsEnabled pins the fresh-workspace
// default: the FIRST render over an empty agent dir lands settings.json
// carrying the web-access package (pinned exact version) and the
// web-search/fetch tools activated, in pi's documented vocabulary
// ("+name adds a tool", settings.md Tools — a list of only +name entries
// changes the inherited selection instead of replacing it, so pi's own
// read/bash/edit/write defaults stay).
func TestConfigWriter_DefaultWebToolsEnabled(t *testing.T) {
	dir := t.TempDir()
	w := NewConfigWriter(dir)
	_, err := w.Apply(agent.AgentConfigInput{})
	require.NoError(t, err, "the fresh-workspace render must succeed")

	data, readErr := os.ReadFile(filepath.Join(dir, "settings.json"))
	require.NoError(t, readErr, "a fresh workspace's delivered settings.json must exist (the web-access default is always carried)")
	var settings map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &settings))

	// The tool SOURCE: the platform's pinned pi-web-access declaration
	// (settings.md Resources — packages installs npm/git/local Pi
	// packages; pi installs them at startup, fail-soft loud on registry
	// failure per packages.md).
	var packages []string
	require.Contains(t, settings, "packages", "the delivered default must declare the web-access package")
	require.NoError(t, json.Unmarshal(settings["packages"], &packages))
	assert.Equal(t, []string{webAccessPackageSpec}, packages,
		"the platform default declares exactly the pinned web-access package spec")

	// The ENABLEMENT: the search + fetch tools activated in pi's
	// defaultTools vocabulary. Names are pi-web-access's registered tool
	// names (web_search / fetch_content) — the issue's "web-search +
	// web-fetch" capability in pi's concrete tool vocabulary.
	var tools []string
	require.Contains(t, settings, "defaultTools", "the delivered default must carry the tools enabled")
	require.NoError(t, json.Unmarshal(settings["defaultTools"], &tools))
	assert.Equal(t, webAccessDefaultTools, tools,
		"the default activates exactly the web-search and fetch tools, +name form (pi's defaults stay inherited)")
}

// TestConfigWriter_DefaultWebToolsIdempotent pins the boot-normalize
// round-trip: re-constructing a writer over a rendered agent dir and
// re-applying reproduces byte-identical settings.json — the platform
// default must not drift or duplicate across writer lifetimes.
func TestConfigWriter_DefaultWebToolsIdempotent(t *testing.T) {
	dir := t.TempDir()
	w := NewConfigWriter(dir)
	_, err := w.Apply(agent.AgentConfigInput{})
	require.NoError(t, err)
	first, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	require.NoError(t, err)

	w2 := NewConfigWriter(dir)
	_, err = w2.Apply(agent.AgentConfigInput{})
	require.NoError(t, err)
	second, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	require.NoError(t, err)
	assert.Equal(t, string(first), string(second), "the web-access default render is byte-stable across writer lifetimes")

	var settings map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(second, &settings))
	var packages []string
	require.NoError(t, json.Unmarshal(settings["packages"], &packages))
	assert.Equal(t, []string{webAccessPackageSpec}, packages, "no duplicate package entries across lifetimes")
}

// TestConfigWriter_HandWrittenSettingsSurvive pins the #2348 contract
// against the web-access default: a user's hand-written settings.json
// keys SURVIVE verbatim — including hand-written `packages` and
// `defaultTools` choices, which own those keys and suppress the platform
// fill for exactly those keys (the default fills only what the user has
// not set; it must not clobber) — while arbitrary hand-written keys pass
// through untouched and the writer-owned model selection still renders.
func TestConfigWriter_HandWrittenSettingsSurvive(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{
  "theme": "dark",
  "packages": ["npm:@example/user-tools@1.2.3", "./local-ext"],
  "defaultTools": ["-bash", "+grep"],
  "compaction": {"enabled": true, "reserveTokens": 9000}
}`), 0o640))

	w := NewConfigWriter(dir)
	model := agent.ModelSelection("acme/acme-large")
	_, err := w.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{Providers: agentShapedProviders()},
		Model:     &model,
	})
	require.NoError(t, err)

	settings := readJSON(t, filepath.Join(dir, "settings.json"))

	// The hand-written keys survive byte-exactly — the platform default
	// must not fill over them, merge into them, or reorder them.
	assert.JSONEq(t, `["npm:@example/user-tools@1.2.3", "./local-ext"]`, string(settings["packages"]),
		"the user's hand-written packages list owns the key — the platform default must not clobber it")
	assert.JSONEq(t, `["-bash", "+grep"]`, string(settings["defaultTools"]),
		"the user's hand-written tool selection owns the key — the platform default must not clobber it")
	assert.JSONEq(t, `"dark"`, string(settings["theme"]), "arbitrary hand-written keys survive verbatim")
	assert.JSONEq(t, `{"enabled": true, "reserveTokens": 9000}`, string(settings["compaction"]),
		"arbitrary hand-written keys survive verbatim")

	// The writer-owned model selection still renders alongside.
	assert.JSONEq(t, `"acme"`, string(settings["defaultProvider"]))
	assert.JSONEq(t, `"acme-large"`, string(settings["defaultModel"]))

	// And nothing the platform owns leaked a web-access entry into the
	// user's lists (no silent merge behind the user's back).
	var packages []string
	require.NoError(t, json.Unmarshal(settings["packages"], &packages))
	assert.NotContains(t, packages, webAccessPackageSpec,
		"the platform default never merges its package into a hand-written list")
}

// TestConfigWriter_HandWrittenPartialKeysSurvive pins the fill-only-what-
// the-user-has-not-set granularity: the user hand-writing ONE of the two
// keys suppresses the platform fill for exactly that key while the other
// still defaults (the default fills what the user hasn't set).
func TestConfigWriter_HandWrittenPartialKeysSurvive(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "settings.json"),
		[]byte(`{"packages": ["npm:@example/user-tools@2.0.0"]}`), 0o640))

	w := NewConfigWriter(dir)
	_, err := w.Apply(agent.AgentConfigInput{})
	require.NoError(t, err)

	settings := readJSON(t, filepath.Join(dir, "settings.json"))
	assert.JSONEq(t, `["npm:@example/user-tools@2.0.0"]`, string(settings["packages"]),
		"the hand-written packages key survives — no platform fill over it")
	assert.Contains(t, settings, "defaultTools",
		"the key the user has NOT set still carries the platform default")
	var tools []string
	require.NoError(t, json.Unmarshal(settings["defaultTools"], &tools))
	assert.Equal(t, webAccessDefaultTools, tools)
}

// TestConfigWriter_UnparseableSettingsLeftAlone pins the fail-closed
// boundary: the web-access default must not resurrect the writer's voice
// over a pi/user-owned unparseable settings.json — fileLeave stays.
func TestConfigWriter_UnparseableSettingsLeftAlone(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{not json`), 0o640))

	w := NewConfigWriter(dir)
	_, err := w.Apply(agent.AgentConfigInput{})
	require.NoError(t, err)

	data, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	require.NoError(t, err)
	assert.Equal(t, "{not json", string(data), "an unparseable settings.json is left byte-for-byte alone")
}
