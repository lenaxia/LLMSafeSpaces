// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/configdelivery"
)

// Compile-time assertion: *ConfigWriter satisfies the seam.
var _ agent.AgentConfigWriter = (*ConfigWriter)(nil)

// newTestWriter constructs a writer over a fresh agent dir. The marker
// defaults INSIDE the dir, so per-test dirs keep marker assertions
// isolated with no override needed.
func newTestWriter(t *testing.T) (*ConfigWriter, string) {
	t.Helper()
	dir := t.TempDir()
	return NewConfigWriter(dir), dir
}

func readJSON(t *testing.T, path string) map[string]json.RawMessage {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err, "read %s", filepath.Base(path))
	var m map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &m), "parse %s", filepath.Base(path))
	return m
}

// readModelsProviders reads models.json and returns the inner providers
// map (models.json's top level is {$schema, providers}).
func readModelsProviders(t *testing.T, dir string) map[string]json.RawMessage {
	t.Helper()
	models := readJSON(t, filepath.Join(dir, "models.json"))
	var providers map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(models["providers"], &providers))
	return providers
}

// readMCPServers reads mcp.json and returns the inner mcpServers map.
func readMCPServers(t *testing.T, dir string) map[string]json.RawMessage {
	t.Helper()
	mcp := readJSON(t, filepath.Join(dir, "mcp.json"))
	var servers map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(mcp["mcpServers"], &servers))
	return servers
}

// agentShapedProviders is the seam's neutral provider entries — the
// staged-set twin of the FormatOpenCodeConfig-style bytes this suite
// used before #2193 (acme: custom endpoint with a model list incl. an
// image-input model; anthropic: first-party credential). The anthropic
// Default mirrors the old payload's embedded "model" key: the pi
// conversion must IGNORE it (the Model source owns selection).
func agentShapedProviders() []agent.ProviderEntry {
	imageInput := true
	return []agent.ProviderEntry{
		{
			ID:      "acme",
			APIKey:  "sk-acme",
			BaseURL: "https://api.acme.test/v1",
			Models: []agent.ProviderModelEntry{
				{ID: "acme-large", Name: "Acme Large", ContextLimit: 200000, OutputLimit: 32000},
				{ID: "acme-vision", Name: "Acme Vision", Attachment: &imageInput},
			},
		},
		{ID: "anthropic", APIKey: "sk-ant-test", Default: "anthropic/claude-sonnet-5"},
	}
}

func testRelay() *agent.RelayState {
	return &agent.RelayState{
		URL: "https://relay.example.test/v1",
		Models: []agent.RelayModel{
			{ID: "glm-5-free", Name: "GLM-5 Free", ContextLimit: 200000, OutputLimit: 100000},
			{ID: "glm-5-air-free", Name: "GLM-5 Air Free", ContextLimit: 128000, OutputLimit: 64000},
		},
	}
}

// --- restartRequired matrix (the hot-reload seam) -----------------------

func TestApply_HotVsRestartMatrix(t *testing.T) {
	dynamicKeys := []string{
		"!cat /sandbox-runtime/rt/relay-token",
		"${RELAY_TOKEN}",
		"$RELAY_TOKEN",
	}

	t.Run("relay with dynamic credential key returns false", func(t *testing.T) {
		for _, key := range dynamicKeys {
			dir := t.TempDir()
			w := NewConfigWriter(dir,
				WithRelayAPIKey(key),
				WithModelResolutionWarningPath(filepath.Join(dir, modelResolutionWarningFile)))
			restart, err := w.Apply(agent.AgentConfigInput{Relay: testRelay()})
			require.NoError(t, err)
			assert.False(t, restart, "relay via %q must be restart-free (models.json commands re-run per request, models.md)", key)
			assert.True(t, w.HasRelay())
		}
	})

	t.Run("relay with literal key returns true", func(t *testing.T) {
		w, _ := newTestWriter(t)
		restart, err := w.Apply(agent.AgentConfigInput{Relay: testRelay()}) // default apiKey "public"
		require.NoError(t, err)
		assert.True(t, restart, "literal apiKey is file-carried — reload needs a restart")
	})

	t.Run("relay clear returns true", func(t *testing.T) {
		w, _ := newTestWriter(t)
		_, err := w.Apply(agent.AgentConfigInput{Relay: testRelay()})
		require.NoError(t, err)
		restart, err := w.Apply(agent.AgentConfigInput{Relay: &agent.RelayState{}})
		require.NoError(t, err)
		assert.True(t, restart, "clearing the relay removes the provider entry")
		assert.False(t, w.HasRelay())
	})

	t.Run("auth.json-keyed sources return true", func(t *testing.T) {
		// Providers land in auth.json (type api_key) — process-lifetime
		// credential caching (providers.md) → restart-bounded.
		w, _ := newTestWriter(t)
		restart, err := w.Apply(agent.AgentConfigInput{Providers: &agent.AgentProvidersChange{Providers: agentShapedProviders()}})
		require.NoError(t, err)
		assert.True(t, restart)

		w2, _ := newTestWriter(t)
		_, err = w2.Apply(agent.AgentConfigInput{Providers: &agent.AgentProvidersChange{Providers: agentShapedProviders()}})
		require.NoError(t, err)
		model := agent.ModelSelection("acme/acme-large")
		restart, err = w2.Apply(agent.AgentConfigInput{Model: &model})
		require.NoError(t, err)
		assert.True(t, restart, "settings.json default model is startup-read")

		w3, _ := newTestWriter(t)
		restart, err = w3.Apply(agent.AgentConfigInput{MCPServers: &agent.MCPServerChange{Servers: []agent.MCPServerEntry{{
			Name: "docs", Transport: "http", URL: "https://docs.example.test/mcp",
		}}}})
		require.NoError(t, err)
		assert.True(t, restart, "mcp.json is startup-read")

		w4, _ := newTestWriter(t)
		restart, err = w4.Apply(agent.AgentConfigInput{AdminPrompt: &agent.AdminPromptChange{Text: "prompt"}})
		require.NoError(t, err)
		assert.True(t, restart, "APPEND_SYSTEM.md is loaded at session build")
	})

	t.Run("combined relay-dynamic plus providers still true", func(t *testing.T) {
		dir := t.TempDir()
		w := NewConfigWriter(dir,
			WithRelayAPIKey("!cat /sandbox-runtime/rt/relay-token"),
			WithModelResolutionWarningPath(filepath.Join(dir, modelResolutionWarningFile)))
		restart, err := w.Apply(agent.AgentConfigInput{
			Relay:     testRelay(),
			Providers: &agent.AgentProvidersChange{Providers: agentShapedProviders()},
		})
		require.NoError(t, err)
		assert.True(t, restart, "the OR includes the auth.json-keyed provider source")
	})

	t.Run("AllowedDirs-only apply is dropped and restart-free", func(t *testing.T) {
		w, dir := newTestWriter(t)
		restart, err := w.Apply(agent.AgentConfigInput{AllowedDirs: &agent.AllowedDirsChange{Dirs: []string{"/tmp/*"}}})
		require.NoError(t, err)
		assert.False(t, restart, "no pi-native permission surface — nothing restart-bounded changed")
		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		// #2167 Am. 3b: the render manifest is platform bookkeeping (pi
		// never reads it), as is the model-resolution marker — a dropped
		// source renders no pi-READABLE file FOR ITS OWN SOURCE SET. The
		// #2464 web-access default is the one deliberate exception: the
		// always-on platform default lands settings.json even with no
		// Apply source (a fresh dir's delivered default is the point) —
		// and it must carry ONLY the static default keys, proving the
		// dropped source contributed nothing.
		var piFiles []string
		for _, e := range entries {
			if e.Name() == renderManifestFile || e.Name() == modelResolutionWarningFile {
				continue
			}
			piFiles = append(piFiles, e.Name())
		}
		assert.Equal(t, []string{"settings.json"}, piFiles,
			"a dropped source renders nothing pi-readable beyond the #2464 always-on web-access default")
		settings := readJSON(t, filepath.Join(dir, "settings.json"))
		assert.Contains(t, settings, "packages", "the always-on default is present")
		assert.Contains(t, settings, "defaultTools")
		assert.NotContains(t, settings, "defaultProvider", "the dropped source contributed no model selection")
		assert.NotContains(t, settings, "defaultModel")
	})

	t.Run("empty input is a restart-free no-op", func(t *testing.T) {
		w, _ := newTestWriter(t)
		restart, err := w.Apply(agent.AgentConfigInput{})
		require.NoError(t, err)
		assert.False(t, restart)
	})
}

// --- provider rendering from the opencode-formatted source --------------

func TestApply_Providers_OpencodeShape(t *testing.T) {
	w, dir := newTestWriter(t)
	restart, err := w.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{Providers: agentShapedProviders()},
	})
	require.NoError(t, err)
	assert.True(t, restart)

	t.Run("custom endpoint lands in models.json", func(t *testing.T) {
		providers := readModelsProviders(t, dir)
		require.Contains(t, providers, "acme")
		var acme struct {
			BaseURL string `json:"baseUrl"`
			API     string `json:"api"`
			APIKey  string `json:"apiKey"`
			Models  []struct {
				ID            string   `json:"id"`
				Name          string   `json:"name"`
				ContextWindow int      `json:"contextWindow"`
				MaxTokens     int      `json:"maxTokens"`
				Input         []string `json:"input"`
			} `json:"models"`
		}
		require.NoError(t, json.Unmarshal(providers["acme"], &acme))
		assert.Equal(t, "https://api.acme.test/v1", acme.BaseURL)
		assert.Equal(t, "openai-completions", acme.API)
		assert.Equal(t, "sk-acme", acme.APIKey)
		require.Len(t, acme.Models, 2)
		assert.Equal(t, "acme-large", acme.Models[0].ID)
		assert.Equal(t, 200000, acme.Models[0].ContextWindow)
		assert.Equal(t, 32000, acme.Models[0].MaxTokens)
		assert.Equal(t, "acme-vision", acme.Models[1].ID)
		assert.Equal(t, []string{"text", "image"}, acme.Models[1].Input, "attachment declaration maps to pi input")
		_, hasAnthropic := providers["anthropic"]
		assert.False(t, hasAnthropic, "first-party provider contributes no models.json entry (no declared list)")
	})

	t.Run("first-party key lands in auth.json", func(t *testing.T) {
		auth := readJSON(t, filepath.Join(dir, "auth.json"))
		require.Contains(t, auth, "anthropic")
		var entry struct {
			Type string `json:"type"`
			Key  string `json:"key"`
		}
		require.NoError(t, json.Unmarshal(auth["anthropic"], &entry))
		assert.Equal(t, "api_key", entry.Type)
		assert.Equal(t, "sk-ant-test", entry.Key)
	})

	t.Run("embedded model key in formatted bytes is ignored", func(t *testing.T) {
		// No Model source applied → nothing writer-owned in settings.json;
		// absent (or key-less) both prove the formatter's model key did
		// not leak into the selection.
		if data, readErr := os.ReadFile(filepath.Join(dir, "settings.json")); readErr == nil {
			var settings map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(data, &settings))
			assert.NotContains(t, settings, "defaultProvider", "the Model source owns selection, not the formatter bytes")
			assert.NotContains(t, settings, "defaultModel")
		}
	})
}

// TestApply_ProviderEntries_HalfLimitPair pins the pi arm's per-field
// limit semantics for half-declared pairs: the seam carries ContextLimit
// and OutputLimit as independent declarations (they descend from the
// independent ModelContextLimits/ModelOutputLimits maps,
// pkg/secrets/injection.go), and models.json renders each under its own
// omitempty — a context-only pair renders "contextWindow" and NO
// "maxTokens" key, an output-only pair the mirror. The demolished
// opencode-formatter→parse pipeline dropped half pairs entirely (the
// formatter's both-or-omit "limit" rule); that drop was a foreign-format
// artifact, not pi semantics — pi's own typed-source precedent (the
// Relay source, the same providerSourceModel → modelJSON path) has
// always passed limits through per-field. Pointer decode: nil pins the
// key ABSENT, not present-as-zero.
func TestApply_ProviderEntries_HalfLimitPair(t *testing.T) {
	w, dir := newTestWriter(t)
	_, err := w.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{
			Providers: []agent.ProviderEntry{{
				ID:      "acme",
				APIKey:  "sk-acme",
				BaseURL: "https://api.acme.test/v1",
				Models: []agent.ProviderModelEntry{
					{ID: "context-only", Name: "Context Only", ContextLimit: 100},
					{ID: "output-only", Name: "Output Only", OutputLimit: 50},
				},
			}},
		},
	})
	require.NoError(t, err)

	providers := readModelsProviders(t, dir)
	require.Contains(t, providers, "acme")
	var acme struct {
		Models []struct {
			ID            string `json:"id"`
			ContextWindow *int   `json:"contextWindow"`
			MaxTokens     *int   `json:"maxTokens"`
		} `json:"models"`
	}
	require.NoError(t, json.Unmarshal(providers["acme"], &acme))
	require.Len(t, acme.Models, 2)

	contextOnly, outputOnly := acme.Models[0], acme.Models[1]
	require.Equal(t, "context-only", contextOnly.ID)
	require.NotNil(t, contextOnly.ContextWindow, "declared context limit renders contextWindow")
	assert.Equal(t, 100, *contextOnly.ContextWindow)
	assert.Nil(t, contextOnly.MaxTokens, "undeclared output limit renders no maxTokens key")

	require.Equal(t, "output-only", outputOnly.ID)
	require.NotNil(t, outputOnly.MaxTokens, "declared output limit renders maxTokens")
	assert.Equal(t, 50, *outputOnly.MaxTokens)
	assert.Nil(t, outputOnly.ContextWindow, "undeclared context limit renders no contextWindow key")
}

// TestApply_IRSABackedProvider_NoAuthEntryModelsOnly pins the
// Bedrock-via-IRSA render for the pi harness (bedrock-irsa-design-sketch.md
// §5.3): an IsIRSABacked entry (APIKey=="", BaseURL=="") must render NO
// auth.json entry (the pod's own AWS identity is the credential — there
// is nothing to write) and a models.json entry carrying only the
// declared Models claim list, no apiKey/baseUrl fields. The design doc
// flagged this as "incidental... should be pinned with a test, not left
// as an accident of current behavior" — this test is that pin. If a
// future providersFromAgentEntries change starts rendering apiKey:""
// or an auth.json entry for an IRSA-backed credential, this test fails.
func TestApply_IRSABackedProvider_NoAuthEntryModelsOnly(t *testing.T) {
	w, dir := newTestWriter(t)
	_, err := w.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{
			Providers: []agent.ProviderEntry{{
				ID:           "amazon-bedrock",
				IsIRSABacked: true,
				Region:       "us-west-2",
				Models: []agent.ProviderModelEntry{
					{ID: "us.anthropic.claude-sonnet-4-6"},
					{ID: "us.anthropic.claude-opus-4-8"},
				},
			}},
		},
	})
	require.NoError(t, err)

	providers := readModelsProviders(t, dir)
	require.Contains(t, providers, "amazon-bedrock")
	var bedrock struct {
		BaseURL string `json:"baseUrl,omitempty"`
		APIKey  string `json:"apiKey,omitempty"`
		Models  []struct {
			ID string `json:"id"`
		} `json:"models"`
	}
	require.NoError(t, json.Unmarshal(providers["amazon-bedrock"], &bedrock))
	assert.Empty(t, bedrock.BaseURL, "an IRSA-backed entry must never render baseUrl")
	assert.Empty(t, bedrock.APIKey, "an IRSA-backed entry must never render apiKey")
	require.Len(t, bedrock.Models, 2)
	gotIDs := []string{bedrock.Models[0].ID, bedrock.Models[1].ID}
	assert.ElementsMatch(t, []string{"us.anthropic.claude-sonnet-4-6", "us.anthropic.claude-opus-4-8"}, gotIDs)

	// auth.json must carry NO entry for this provider — there is no
	// secret to store (buildAuthJSON skips on APIKey=="").
	authPath := filepath.Join(dir, "auth.json")
	if _, statErr := os.Stat(authPath); statErr == nil {
		auth := readJSON(t, authPath)
		assert.NotContains(t, auth, "amazon-bedrock", "no auth.json entry for an IRSA-backed credential")
	}
	// Note: pi's providerConfigEntry has no region field (confirmed in
	// the design doc §5.3) — Region does not reach models.json today.
	// This is the pi-side half of the still-open "does pi have native
	// Bedrock support" question (§5.2); flagged, not silently worked
	// around.
}

// --- relay rendering -----------------------------------------------------

func TestApply_Relay_RendersProviderEntry(t *testing.T) {
	w, dir := newTestWriter(t)
	_, err := w.Apply(agent.AgentConfigInput{Relay: testRelay()})
	require.NoError(t, err)
	assert.True(t, w.HasRelay())

	providers := readModelsProviders(t, dir)
	require.Contains(t, providers, "opencode-relay")
	var relay struct {
		BaseURL string `json:"baseUrl"`
		API     string `json:"api"`
		APIKey  string `json:"apiKey"`
		Models  []struct {
			ID            string `json:"id"`
			ContextWindow int    `json:"contextWindow"`
			MaxTokens     int    `json:"maxTokens"`
		} `json:"models"`
	}
	require.NoError(t, json.Unmarshal(providers["opencode-relay"], &relay))
	assert.Equal(t, "https://relay.example.test/v1", relay.BaseURL)
	assert.Equal(t, "openai-completions", relay.API)
	assert.Equal(t, "public", relay.APIKey, "opencode relay parity: the anonymous dummy key")
	require.Len(t, relay.Models, 2)
	assert.Equal(t, "glm-5-air-free", relay.Models[0].ID, "models sorted for deterministic renders")
	assert.Equal(t, 200000, relay.Models[1].ContextWindow)
}

func TestApply_RelayIDInProviderEntries_DoesNotCollide(t *testing.T) {
	// An entry carrying the relay provider id (e.g. one a caller
	// mistakenly built from a merged provider map) must not produce a
	// second relay entry — the Relay source owns that id exclusively.
	w, dir := newTestWriter(t)
	_, err := w.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{
			Providers: []agent.ProviderEntry{{ID: "opencode-relay", APIKey: "stale", BaseURL: "https://stale.test"}},
		},
		Relay: testRelay(),
	})
	require.NoError(t, err)
	providers := readModelsProviders(t, dir)
	var relay struct {
		BaseURL string `json:"baseUrl"`
		APIKey  string `json:"apiKey"`
	}
	require.NoError(t, json.Unmarshal(providers["opencode-relay"], &relay))
	assert.Equal(t, "https://relay.example.test/v1", relay.BaseURL, "the Relay source owns the relay entry")
}

// --- MCP rendering -------------------------------------------------------

func TestApply_MCPServers_ShapeAndTimeoutConversion(t *testing.T) {
	w, dir := newTestWriter(t)
	_, err := w.Apply(agent.AgentConfigInput{MCPServers: &agent.MCPServerChange{Servers: []agent.MCPServerEntry{
		{
			Name: "docs", Transport: "http", URL: "https://docs.example.test/mcp",
			Headers: map[string]string{"Authorization": "Bearer tok"}, TimeoutMs: 2500,
		},
		{
			Name: "filesystem", Transport: "stdio", Command: "npx",
			Args: []string{"-y", "@modelcontextprotocol/server-filesystem", "."},
			Env:  map[string]string{"CI": "1"}, TimeoutMs: 1,
		},
		{
			// sse has no pi transport; rendered as a URL entry pi itself
			// reports+skips (mcp.md: "sse is rejected").
			Name: "legacysse", Transport: "sse", URL: "https://old.example.test/sse",
		},
	}}})
	require.NoError(t, err)

	servers := readMCPServers(t, dir)
	require.Len(t, servers, 3)

	var docs struct {
		URL     string            `json:"url"`
		Headers map[string]string `json:"headers"`
		Timeout int               `json:"timeout"`
	}
	require.NoError(t, json.Unmarshal(servers["docs"], &docs))
	assert.Equal(t, "https://docs.example.test/mcp", docs.URL)
	assert.Equal(t, map[string]string{"Authorization": "Bearer tok"}, docs.Headers)
	assert.Equal(t, 3, docs.Timeout, "2500ms ceils to 3 seconds")

	var fs struct {
		Command string            `json:"command"`
		Args    []string          `json:"args"`
		Env     map[string]string `json:"env"`
		Timeout int               `json:"timeout"`
	}
	require.NoError(t, json.Unmarshal(servers["filesystem"], &fs))
	assert.Equal(t, "npx", fs.Command)
	assert.Equal(t, []string{"-y", "@modelcontextprotocol/server-filesystem", "."}, fs.Args)
	assert.Equal(t, map[string]string{"CI": "1"}, fs.Env)
	assert.Equal(t, 1, fs.Timeout, "1ms keeps a 1s floor")

	var sse struct {
		URL string `json:"url"`
	}
	require.NoError(t, json.Unmarshal(servers["legacysse"], &sse))
	assert.Equal(t, "https://old.example.test/sse", sse.URL)
}

func TestApply_MCPClear_RemovesFile(t *testing.T) {
	w, dir := newTestWriter(t)
	_, err := w.Apply(agent.AgentConfigInput{MCPServers: &agent.MCPServerChange{Servers: []agent.MCPServerEntry{
		{Name: "docs", Transport: "http", URL: "https://docs.example.test/mcp"},
	}}})
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(dir, "mcp.json"))

	_, err = w.Apply(agent.AgentConfigInput{MCPServers: &agent.MCPServerChange{}})
	require.NoError(t, err)
	assert.NoFileExists(t, filepath.Join(dir, "mcp.json"), "a cleared source removes the file — absence is pi's default")
}

// --- admin prompt --------------------------------------------------------

func TestApply_AdminPrompt_AppendSystemOnly(t *testing.T) {
	w, dir := newTestWriter(t)
	_, err := w.Apply(agent.AgentConfigInput{AdminPrompt: &agent.AdminPromptChange{Text: "platform prompt\n"}})
	require.NoError(t, err)

	got, err := os.ReadFile(filepath.Join(dir, "APPEND_SYSTEM.md"))
	require.NoError(t, err)
	assert.Equal(t, "platform prompt\n", string(got))
	assert.NoFileExists(t, filepath.Join(dir, "SYSTEM.md"), "SYSTEM.md replaces pi's own prompt — never written by the platform")

	_, err = w.Apply(agent.AgentConfigInput{AdminPrompt: &agent.AdminPromptChange{}})
	require.NoError(t, err)
	assert.NoFileExists(t, filepath.Join(dir, "APPEND_SYSTEM.md"), "cleared prompt removes the file")
}

func TestNewConfigWriter_AdminPromptPath(t *testing.T) {
	promptDir := t.TempDir()
	promptPath := filepath.Join(promptDir, "admin-prompt.md")
	require.NoError(t, os.WriteFile(promptPath, []byte("side-car prompt"), 0o640))

	dir := t.TempDir()
	w := NewConfigWriter(dir,
		WithAdminPromptPath(promptPath),
		WithModelResolutionWarningPath(filepath.Join(dir, modelResolutionWarningFile)))
	_, err := w.Apply(agent.AgentConfigInput{})
	require.NoError(t, err)
	got, err := os.ReadFile(filepath.Join(dir, "APPEND_SYSTEM.md"))
	require.NoError(t, err)
	assert.Equal(t, "side-car prompt", string(got))
}

// --- model resolution warning parity ------------------------------------

// TestApply_SurvivesUnwritableAgentDirParent pins the 2026-12-05 pi
// incident: with the agent dir mounted at a volume root (the controller
// topology /pi-agent), the marker's beside-the-dir default targeted the
// read-only container root — EVERY Apply (boot normalize and every
// secrets resync) failed at the final marker step, the pod never gained
// models.json/settings.json, and pi answered every command with
// success=false. The default must keep the marker inside the agent dir
// (as writable as the config files themselves), never its parent.
func TestApply_SurvivesUnwritableAgentDirParent(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "pi-agent")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	stale := filepath.Join(parent, modelResolutionWarningFile)
	require.NoError(t, os.WriteFile(stale, []byte("{}"), 0o644))
	require.NoError(t, os.Chmod(parent, 0o555))
	// Skip on roots — chmod bits are ignored when running as root (the
	// beside-dir removal then succeeds and the pin passes trivially).
	if os.Geteuid() == 0 {
		t.Skip("running as root — chmod bits ineffective, cannot test marker remove failure")
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })

	w := NewConfigWriter(dir)
	_, err := w.Apply(agent.AgentConfigInput{})
	require.NoError(t, err, "Apply must not depend on the agent dir's parent being writable")
}

// TestConfigWriter_MarkerDefaultsInsideAgentDir pins the default marker
// coordinate: <agent-dir>/model-resolution-warning.json — beside-path
// overrides exist for callers that colocate it elsewhere. The marker
// rides the INHERITED-source carve-out shape (a claimed unresolvable
// selection fails the render outright — tsk-cloven-loggia-thirsts), so
// the pin seeds settings.json with a stale default the render drops.
func TestConfigWriter_MarkerDefaultsInsideAgentDir(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "pi-agent")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "settings.json"),
		[]byte(`{"defaultProvider":"ghost-provider","defaultModel":"ghost-model"}`), 0o640))

	w := NewConfigWriter(dir)
	_, err := w.Apply(agent.AgentConfigInput{})
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(dir, modelResolutionWarningFile),
		"the unresolvable-model marker defaults INSIDE the agent dir")
	assert.NoFileExists(t, filepath.Join(parent, modelResolutionWarningFile), "nothing may be written beside the agent dir by default")
}

func TestApply_ModelResolutionWarningParity(t *testing.T) {
	w, dir := newTestWriter(t)
	markerPath := filepath.Join(dir, modelResolutionWarningFile)

	t.Run("unresolvable claimed model fails loud — the omission path is gone", func(t *testing.T) {
		model := agent.ModelSelection("ghost-provider/ghost-model")
		_, err := w.Apply(agent.AgentConfigInput{Model: &model})
		require.Error(t, err,
			"tsk-cloven-loggia-thirsts: an unresolvable claim fails the render — apply must NOT succeed with the selection omitted")
		var typed *agent.UnresolvedModelError
		require.True(t, errors.As(err, &typed), "typed render error, got %T: %v", err, err)
		assert.Equal(t, "ghost-provider/ghost-model", typed.Model)

		// The failed render wrote nothing: with no other sources
		// settings.json is absent — never a default-less file minted by
		// a silently-degraded apply.
		assert.NoFileExists(t, filepath.Join(dir, "settings.json"))
	})

	t.Run("flat relay model qualifies and clears the stale marker", func(t *testing.T) {
		model := agent.ModelSelection("glm-5-free")
		_, err := w.Apply(agent.AgentConfigInput{
			Relay: testRelay(),
			Model: &model,
		})
		require.NoError(t, err)
		assert.True(t, w.HasRelay())

		settings := readJSON(t, filepath.Join(dir, "settings.json"))
		assert.Equal(t, `"opencode-relay"`, string(settings["defaultProvider"]))
		assert.Equal(t, `"glm-5-free"`, string(settings["defaultModel"]))
		assert.NoFileExists(t, markerPath, "resolved selection clears the marker")
	})

	t.Run("allowlisted provider must claim the model", func(t *testing.T) {
		model := agent.ModelSelection("acme/not-in-list")
		_, err := w.Apply(agent.AgentConfigInput{
			Providers: &agent.AgentProvidersChange{Providers: agentShapedProviders()},
			Model:     &model,
		})
		require.Error(t, err, "provider existence alone must not pass a stale qualified default — the unclaimed claim fails loud (tsk-cloven-loggia-thirsts)")
		var typed *agent.UnresolvedModelError
		require.True(t, errors.As(err, &typed))
		assert.Equal(t, "acme/not-in-list", typed.Model)
		assert.Contains(t, err.Error(), "acme/acme-large", "the error names the provider's allowlist")
	})

	t.Run("first-party provider existence stands", func(t *testing.T) {
		model := agent.ModelSelection("anthropic/claude-sonnet-5")
		_, err := w.Apply(agent.AgentConfigInput{
			Providers: &agent.AgentProvidersChange{Providers: agentShapedProviders()},
			Model:     &model,
		})
		require.NoError(t, err)
		settings := readJSON(t, filepath.Join(dir, "settings.json"))
		assert.Equal(t, `"anthropic"`, string(settings["defaultProvider"]), "no config-side allowlist to verify against — existence stands")
		assert.Equal(t, `"claude-sonnet-5"`, string(settings["defaultModel"]))
		assert.NoFileExists(t, markerPath)
	})

	t.Run("cleared model removes the marker", func(t *testing.T) {
		model := agent.ModelSelection("")
		_, err := w.Apply(agent.AgentConfigInput{Model: &model})
		require.NoError(t, err)
		assert.NoFileExists(t, markerPath)
	})
}

// --- partial-update preservation (the existing-caller contract) ---------

func TestApply_PartialUpdates_PreserveOtherSources(t *testing.T) {
	w, dir := newTestWriter(t)

	// secrets pipeline shape: providers + MCP first
	_, err := w.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{Providers: agentShapedProviders()},
		MCPServers: &agent.MCPServerChange{Servers: []agent.MCPServerEntry{
			{Name: "docs", Transport: "http", URL: "https://docs.example.test/mcp"},
		}},
	})
	require.NoError(t, err)

	// relay injector shape: relay only — providers, model and MCP must
	// survive (the writer is the state holder).
	_, err = w.Apply(agent.AgentConfigInput{Relay: testRelay()})
	require.NoError(t, err)

	// model last
	model := agent.ModelSelection("acme/acme-large")
	_, err = w.Apply(agent.AgentConfigInput{Model: &model})
	require.NoError(t, err)

	providers := readModelsProviders(t, dir)
	assert.Contains(t, providers, "acme", "provider source survives the relay-only apply")
	assert.Contains(t, providers, "opencode-relay")

	auth := readJSON(t, filepath.Join(dir, "auth.json"))
	assert.Contains(t, auth, "anthropic")

	servers := readMCPServers(t, dir)
	assert.Contains(t, servers, "docs")

	settings := readJSON(t, filepath.Join(dir, "settings.json"))
	assert.Contains(t, settings, "defaultProvider")
}

func TestApply_ProvidersClear_DropsProviderArtifacts(t *testing.T) {
	w, dir := newTestWriter(t)
	_, err := w.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{Providers: agentShapedProviders()},
	})
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(dir, "models.json"))
	require.FileExists(t, filepath.Join(dir, "auth.json"))

	_, err = w.Apply(agent.AgentConfigInput{Providers: &agent.AgentProvidersChange{}})
	require.NoError(t, err)
	assert.NoFileExists(t, filepath.Join(dir, "models.json"))
	assert.NoFileExists(t, filepath.Join(dir, "auth.json"))
}

// --- construction over pre-existing state (pre-boot flows) --------------

func TestNewConfigWriter_HasRelayShortCircuitFromDisk(t *testing.T) {
	// The pre-boot relay path: a prior writer lifetime wrote the relay
	// entry; a fresh writer over the same dir must report HasRelay()
	// without any Apply (opencode Phase D cold-start parity).
	w1, dir := newTestWriter(t)
	_, err := w1.Apply(agent.AgentConfigInput{Relay: testRelay()})
	require.NoError(t, err)

	w2 := NewConfigWriter(dir, WithModelResolutionWarningPath(filepath.Join(dir, modelResolutionWarningFile)))
	assert.True(t, w2.HasRelay(), "relay block discovered on disk short-circuits the in-pod injector")

	// Providers seeded from disk survive a relay-only apply on the new
	// writer (pre-boot relay over materialize-written providers).
	w3, dir3 := newTestWriter(t)
	_, err = w3.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{Providers: agentShapedProviders()},
	})
	require.NoError(t, err)
	w4 := NewConfigWriter(dir3, WithModelResolutionWarningPath(filepath.Join(dir3, modelResolutionWarningFile)))
	_, err = w4.Apply(agent.AgentConfigInput{Relay: testRelay()})
	require.NoError(t, err)
	providers := readModelsProviders(t, dir3)
	assert.Contains(t, providers, "acme", "providers seeded from disk survive the pre-boot relay apply")
	assert.Contains(t, providers, "opencode-relay")
}

func TestNewConfigWriter_PreservesForeignState(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, modelResolutionWarningFile)

	// pi-owned auth.json credential (e.g. /login OAuth) and settings the
	// writer never wrote; user-staged mcp.json.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "auth.json"),
		[]byte(`{"github":{"type":"oauth","access_token":"gho_x"}}`), 0o660))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "settings.json"),
		[]byte(`{"theme":"dark","defaultModel":"stale/model"}`), 0o640))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "mcp.json"),
		[]byte(`{"mcpServers":{"user-staged":{"command":"uvx","args":["tools-mcp"]}}}`), 0o640))

	w := NewConfigWriter(dir, WithModelResolutionWarningPath(marker))
	model := agent.ModelSelection("acme/acme-large")
	_, err := w.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{Providers: agentShapedProviders()},
		Model:     &model,
	})
	require.NoError(t, err)

	auth := readJSON(t, filepath.Join(dir, "auth.json"))
	assert.Contains(t, auth, "github", "pi-owned OAuth credential preserved verbatim")
	assert.Contains(t, auth, "anthropic")

	settings := readJSON(t, filepath.Join(dir, "settings.json"))
	assert.Equal(t, `"dark"`, string(settings["theme"]), "unrelated settings preserved")
	assert.Equal(t, `"acme"`, string(settings["defaultProvider"]), "writer owns the model keys")
	assert.NotContains(t, settings, "stale", "construction strips writer-owned keys from the captured copy")

	servers := readMCPServers(t, dir)
	assert.Contains(t, servers, "user-staged", "on-disk MCP section re-emitted while no staged source supersedes it")

	// A staged MCP source is authoritative over the captured section.
	_, err = w.Apply(agent.AgentConfigInput{MCPServers: &agent.MCPServerChange{Servers: []agent.MCPServerEntry{
		{Name: "docs", Transport: "http", URL: "https://docs.example.test/mcp"},
	}}})
	require.NoError(t, err)
	servers = readMCPServers(t, dir)
	assert.Contains(t, servers, "docs")
	assert.NotContains(t, servers, "user-staged")
}

func TestNewConfigWriter_CorruptOwnedFilesLeftAlone(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "auth.json"), []byte(`{not json`), 0o660))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{not json`), 0o640))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "mcp.json"), []byte(`{not json`), 0o640))

	w := NewConfigWriter(dir, WithModelResolutionWarningPath(filepath.Join(dir, modelResolutionWarningFile)))
	_, err := w.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{Providers: agentShapedProviders()},
	})
	require.NoError(t, err)

	for name, want := range map[string]string{
		"auth.json":     `{not json`,
		"settings.json": `{not json`,
		"mcp.json":      `{not json`,
	} {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		require.NoError(t, err, name)
		assert.Equal(t, want, string(raw), "an unparseable pi/user-owned %s is never clobbered", name)
	}
}

// --- restart round-trip regressions (review round 2: the load path must
// be the inverse of the render path) ------------------------------------

func TestRoundTrip_FirstPartyProviderWithModels_KeepsCredential(t *testing.T) {
	// C1: a first-party provider WITH a declared model list renders a
	// models-only models.json entry (its credential rides auth.json) —
	// a writer restart must not lose that credential.
	entries := []agent.ProviderEntry{{
		ID:     "anthropic",
		APIKey: "sk-ant-first-party",
		Models: []agent.ProviderModelEntry{{ID: "claude-sonnet-5", Name: "Claude Sonnet 5"}},
	}}
	dir := t.TempDir()
	w := NewConfigWriter(dir, WithModelResolutionWarningPath(filepath.Join(dir, modelResolutionWarningFile)))
	_, err := w.Apply(agent.AgentConfigInput{Providers: &agent.AgentProvidersChange{Providers: entries}})
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(dir, "auth.json"))

	w2 := NewConfigWriter(dir, WithModelResolutionWarningPath(filepath.Join(dir, modelResolutionWarningFile)))
	_, err = w2.Apply(agent.AgentConfigInput{})
	require.NoError(t, err)

	auth := readJSON(t, filepath.Join(dir, "auth.json"))
	require.Contains(t, auth, "anthropic", "credential survives the restart")
	var entry struct {
		Type string `json:"type"`
		Key  string `json:"key"`
	}
	require.NoError(t, json.Unmarshal(auth["anthropic"], &entry))
	assert.Equal(t, authTypeAPIKey, entry.Type)
	assert.Equal(t, "sk-ant-first-party", entry.Key)

	// The models-only entry survives too (idempotent provider surface).
	providers := readModelsProviders(t, dir)
	require.Contains(t, providers, "anthropic")
}

func TestRoundTrip_FirstPartyNoModels_CredentialDeletableAfterRestart(t *testing.T) {
	// C4: a first-party provider with NO declared model list renders
	// nothing in models.json — after a restart its auth.json entry must
	// still be removable by a Providers clear (not preserved forever as
	// an undeletable foreign extra).
	dir := t.TempDir()
	w := NewConfigWriter(dir, WithModelResolutionWarningPath(filepath.Join(dir, modelResolutionWarningFile)))
	_, err := w.Apply(agent.AgentConfigInput{Providers: &agent.AgentProvidersChange{Providers: agentShapedProviders()}})
	require.NoError(t, err) // includes first-party anthropic, no model list
	require.FileExists(t, filepath.Join(dir, "auth.json"))

	// Restart, then clear the provider source.
	w2 := NewConfigWriter(dir, WithModelResolutionWarningPath(filepath.Join(dir, modelResolutionWarningFile)))
	_, err = w2.Apply(agent.AgentConfigInput{Providers: &agent.AgentProvidersChange{}})
	require.NoError(t, err)

	authRaw, err := os.ReadFile(filepath.Join(dir, "auth.json"))
	absent := os.IsNotExist(err)
	if !absent {
		require.NoError(t, err)
		var auth map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(authRaw, &auth))
		assert.NotContains(t, auth, "anthropic", "stale platform credential must be deletable across a restart")
	}
}

func TestRoundTrip_PiNativeAPIField_Preserved(t *testing.T) {
	// C2: a pi-native provider declaring a non-openai protocol keeps it
	// on render AND across a restart. #2193 re-pointed the pin at its
	// real authority: the DISK capture (loadExistingModels over
	// models.json) — the seam's neutral entries carry no pi-native
	// protocol discriminator, so user-authored pi config round-trips
	// through the writer's own load path, never through the seam.
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "models.json"),
		[]byte(`{"$schema":"https://pi.dev/schemas/models.schema.json","providers":{"acme-anthropic":{"baseUrl":"https://api.acme.test","api":"anthropic-messages","apiKey":"sk-x","models":[{"id":"acme-claude"}]}}}`), 0o640))
	w := NewConfigWriter(dir, WithModelResolutionWarningPath(filepath.Join(dir, modelResolutionWarningFile)))
	_, err := w.Apply(agent.AgentConfigInput{}) // boot normalize: re-render from the captured source
	require.NoError(t, err)

	providers := readModelsProviders(t, dir)
	var entry struct {
		API string `json:"api"`
	}
	require.NoError(t, json.Unmarshal(providers["acme-anthropic"], &entry))
	assert.Equal(t, "anthropic-messages", entry.API, "declared api wins over the openai-completions default")

	// Restart round-trip preserves it.
	w2 := NewConfigWriter(dir, WithModelResolutionWarningPath(filepath.Join(dir, modelResolutionWarningFile)))
	_, err = w2.Apply(agent.AgentConfigInput{})
	require.NoError(t, err)
	providers = readModelsProviders(t, dir)
	require.NoError(t, json.Unmarshal(providers["acme-anthropic"], &entry))
	assert.Equal(t, "anthropic-messages", entry.API, "api field survives the restart")
}

func TestRoundTrip_FirstPartyStartupModelSelection_Survives(t *testing.T) {
	// C3: a settings.json-persisted selection targeting a first-party
	// provider must survive a writer restart without a spurious
	// model-resolution warning (the 2026-08-16 incident class, triggered
	// by the writer's own lifecycle in review round 1).
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "settings.json"),
		[]byte(`{"defaultProvider":"anthropic","defaultModel":"claude-sonnet-5"}`), 0o640))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "auth.json"),
		[]byte(`{"anthropic":{"type":"api_key","key":"sk-ant-first-party"}}`), 0o660))

	w := NewConfigWriter(dir, WithModelResolutionWarningPath(filepath.Join(dir, modelResolutionWarningFile)))
	_, err := w.Apply(agent.AgentConfigInput{}) // boot normalize
	require.NoError(t, err)

	settings := readJSON(t, filepath.Join(dir, "settings.json"))
	assert.Equal(t, `"anthropic"`, string(settings["defaultProvider"]), "selection survives the restart")
	assert.Equal(t, `"claude-sonnet-5"`, string(settings["defaultModel"]))
	assert.NoFileExists(t, filepath.Join(dir, modelResolutionWarningFile), "no spurious unresolvable-model marker")
}

func TestRoundTrip_CorruptMCPFile_ExplicitStagingTakesOwnership(t *testing.T) {
	// C5 complement: the leave-alone rule protects against deletion, but
	// an explicitly staged MCPServers source must still be able to write.
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "mcp.json"), []byte(`{not json`), 0o640))

	w := NewConfigWriter(dir, WithModelResolutionWarningPath(filepath.Join(dir, modelResolutionWarningFile)))
	_, err := w.Apply(agent.AgentConfigInput{}) // boot normalize: leaves the corrupt file alone
	require.NoError(t, err)
	raw, err := os.ReadFile(filepath.Join(dir, "mcp.json"))
	require.NoError(t, err)
	assert.Equal(t, `{not json`, string(raw))

	_, err = w.Apply(agent.AgentConfigInput{MCPServers: &agent.MCPServerChange{Servers: []agent.MCPServerEntry{
		{Name: "docs", Transport: "http", URL: "https://docs.example.test/mcp"},
	}}})
	require.NoError(t, err)
	servers := readMCPServers(t, dir)
	assert.Contains(t, servers, "docs", "explicit staging takes ownership of the file")
}

func TestApply_FailedStagedMCPApply_RollbackKeepsLeaveAloneContract(t *testing.T) {
	// N1 (round-2 review) as reshaped by the 2026-12-13 per-entry
	// fail-soft doctrine: a staged MCPServers Apply whose render
	// CONFLICTS on one entry no longer fails the whole render — the
	// other entries land (the incident's whole point: one poisoned
	// file must not starve them). The leave-alone contract keeps its
	// real guard: an unparseable user-owned file is never implicitly
	// deleted — only an EXPLICIT staged source supersedes it, and that
	// staging is exactly what lands here. The pin asserts the new
	// shape: the blocked models.json is a TYPED conflict (surfaced,
	// retried), mcp.json lands the staged servers, and the sources
	// stay merged so the retry converges instead of starving.
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "mcp.json"), []byte(`{not json`), 0o640))

	w := NewConfigWriter(dir, WithModelResolutionWarningPath(filepath.Join(dir, modelResolutionWarningFile)))

	// Force a mid-render conflict AFTER the MCP source merge: block the
	// first file managed by applyFile (models.json) with a NON-EMPTY
	// directory — neither the fileRemove (ENOTEMPTY) nor an atomic
	// rename onto it can succeed — so the staged Apply conflicts on
	// models.json with the sources already updated.
	require.NoError(t, os.Mkdir(filepath.Join(dir, "models.json"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "models.json", "blocker"), []byte("x"), 0o640))
	_, err := w.Apply(agent.AgentConfigInput{MCPServers: &agent.MCPServerChange{Servers: []agent.MCPServerEntry{
		{Name: "docs", Transport: "http", URL: "https://docs.example.test/mcp"},
	}}})
	require.Error(t, err, "the blocked models.json path must surface as a typed conflict")
	require.ErrorIs(t, err, agent.ErrConfigEntryConflict,
		"per-entry write refusals are typed, never a raw render error")
	var conflictErr *agent.ConfigApplyError
	require.ErrorAs(t, err, &conflictErr)
	require.Len(t, conflictErr.Conflicts, 1)
	assert.Equal(t, "models.json", conflictErr.Conflicts[0].File)
	assert.Equal(t, agent.ConfigConflictWriteFailed, conflictErr.Conflicts[0].Reason)

	// Fail-soft: the staged mcp.json landed despite models.json being
	// blocked — the poisoned entry starved nothing.
	servers := readMCPServers(t, dir)
	assert.Contains(t, servers, "docs", "a conflicting entry must not starve the other entries' apply")

	// Unblock and run ANY later Apply (boot normalize is the floor):
	// the sources stayed merged, so the retry converges models.json.
	require.NoError(t, os.RemoveAll(filepath.Join(dir, "models.json")))
	_, err = w.Apply(agent.AgentConfigInput{})
	require.NoError(t, err)
	assert.NoFileExists(t, filepath.Join(dir, "models.json"),
		"the conflicted entry converges on the retry (sources are not rolled back on per-entry conflicts)")
}

func TestRoundTrip_DegenerateAndAnnotatedAPIKeyEntries_PreservedVerbatim(t *testing.T) {
	// O2/O3 (round-2 review): the writer adopts auth.json entries it
	// could itself have rendered — EXACTLY {"type":"api_key","key":non-
	// empty} and nothing else. A degenerate empty-key entry and an
	// annotated api_key entry (extra fields) are foreign: preserved
	// byte-verbatim across restarts, never adopted, never dropped.
	dir := t.TempDir()
	original := `{
  "annotated": {
    "type": "api_key",
    "key": "sk-annotated",
    "note": "hand-written by the user"
  },
  "degenerate": {
    "type": "api_key",
    "key": ""
  },
  "github": {
    "type": "oauth",
    "access_token": "gho_x"
  }
}`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "auth.json"), []byte(original), 0o660))

	w := NewConfigWriter(dir, WithModelResolutionWarningPath(filepath.Join(dir, modelResolutionWarningFile)))
	_, err := w.Apply(agent.AgentConfigInput{})
	require.NoError(t, err)

	// All three survive (degenerate included — the writer re-emits the
	// captured extra verbatim, it does not tidy foreign bytes).
	got, err := os.ReadFile(filepath.Join(dir, "auth.json"))
	require.NoError(t, err)
	assert.JSONEq(t, original, string(got), "foreign api_key-shaped entries are preserved, not adopted or dropped")
}

// --- concurrency ---------------------------------------------------------

func TestApply_ConcurrentAppliesSerialize(t *testing.T) {
	w, _ := newTestWriter(t)
	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			var err error
			if i%2 == 0 {
				_, err = w.Apply(agent.AgentConfigInput{Relay: testRelay()})
			} else {
				_, err = w.Apply(agent.AgentConfigInput{Providers: &agent.AgentProvidersChange{Providers: agentShapedProviders()}})
			}
			if err != nil {
				errs <- fmt.Errorf("apply %d: %w", i, err)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

// TestConfigWriter_LoadExisting_SeedsFromTargetsInFarmMode pins the
// writer's READ coordinate in farm mode (the 0.44.47 models incident's
// second half): the targets, never the links. A writer constructed
// where NO link exists at the harness path (the deferred sidecar's
// shape — or a foreign-uid link this process cannot follow) still
// seeds its sources from the rendered targets; the pre-fix accessor
// routing read the harness path and seeded EMPTY, so the next render
// (the boot stamp) wiped the live config.
func TestConfigWriter_LoadExisting_SeedsFromTargetsInFarmMode(t *testing.T) {
	dir := t.TempDir()
	harness := filepath.Join(dir, "pi-agent")
	target := filepath.Join(dir, "targets")
	require.NoError(t, os.MkdirAll(harness, 0o1777))
	require.NoError(t, os.MkdirAll(target, 0o770))

	// The rendered farm state (the sidecar's output): a relay entry
	// with models + a settings default.
	require.NoError(t, os.WriteFile(filepath.Join(target, "models.json"),
		[]byte(`{"providers":{"opencode-relay":{"baseUrl":"http://relay","api":"openai-completions","apiKey":"public","models":[{"id":"glm-5-free"}]}}}`), 0o640))
	require.NoError(t, os.WriteFile(filepath.Join(target, "settings.json"),
		[]byte(`{"defaultProvider":"opencode-relay","defaultModel":"glm-5-free"}`), 0o640))

	store := configdelivery.NewStore(harness, target, nil)
	store.DeferLinkCreation() // the sidecar's shape: no link ever exists
	w := NewConfigWriter(harness, WithConfigStore(store))

	// The seeding came from the TARGETS (no link exists at the harness
	// path — the old accessor routing would have found nothing):
	assert.True(t, w.HasRelay(),
		"the relay entry from the target-side models.json seeds the writer — the read coordinate is the target, never the link")
	assert.Equal(t, "opencode-relay/glm-5-free", w.model,
		"the settings.json default seeds the model selection (the qualified form)")
	assert.True(t, w.modelFromDisk, "the selection is marked disk-seeded — an explicit Apply still overrides")

	// The round-trip: an Apply re-renders onto the targets from those
	// sources — the live config survives writer re-construction.
	_, err := w.Apply(agent.AgentConfigInput{})
	require.NoError(t, err)
	data, err := os.ReadFile(filepath.Join(target, "models.json"))
	require.NoError(t, err)
	assert.Contains(t, string(data), "opencode-relay",
		"the re-render preserves the seeded provider — no empty-source wipe")
}
