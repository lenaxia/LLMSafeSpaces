// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/secrets"
)

// US-65.1 abstraction: AgentConfigWriter.Apply seam on the opencode
// ConfigWriter. Platform code holds an agent.AgentConfigWriter
// (interface) and calls Apply(input) → (restartRequired, err). The
// concrete opencode implementation lives here.
//
// These tests verify the Apply method:
//   - Translates each non-nil input field into the corresponding
//     SetX + Rebuild call.
//   - Always returns restartRequired=true (opencode does not
//     hot-reload).
//   - Preserves writer state across partial-update calls (the
//     unchanged sources survive).
//   - Satisfies the agent.AgentConfigWriter interface.

// Compile-time assertion: *ConfigWriter satisfies the interface.
var _ agent.AgentConfigWriter = (*ConfigWriter)(nil)

func TestApply_NilInput_NoOpReturnsRestartTrue(t *testing.T) {
	// A zero-value AgentConfigInput updates no sources but still
	// returns restartRequired=true. opencode's writer cannot tell
	// whether anything actually changed without re-rendering, so it
	// always restarts. Platform code is expected to skip Apply when
	// it has nothing to update — but the interface is honest about
	// the implementation's behavior when called regardless.
	dir := t.TempDir()
	path := filepath.Join(dir, "agent-config.json")
	w := newTestWriter(t, path)

	restart, err := w.Apply(agent.AgentConfigInput{})
	require.NoError(t, err)
	assert.True(t, restart, "opencode implementation always requires restart")
}

func TestApply_ProvidersOnly_RendersProviderMap(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agent-config.json")
	w := newTestWriter(t, path)

	restart, err := w.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{Providers: []agent.ProviderEntry{{ID: "openai", APIKey: "sk-test"}}},
	})
	require.NoError(t, err)
	assert.True(t, restart)

	written, err := os.ReadFile(path)
	require.NoError(t, err)
	var cfg map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(written, &cfg))
	require.Contains(t, cfg, "provider")
	var providers map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(cfg["provider"], &providers))
	assert.Contains(t, providers, "openai")
}

func TestApply_RelayOnly_RendersRelayProvider(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agent-config.json")
	w := newTestWriter(t, path)

	restart, err := w.Apply(agent.AgentConfigInput{
		Relay: &agent.RelayState{
			URL:    "https://relay.example.test/path",
			Models: []agent.RelayModel{{ID: "glm-5-free", Name: "GLM-5 Free", ContextLimit: 200000, OutputLimit: 100000}},
		},
	})
	require.NoError(t, err)
	assert.True(t, restart)
	assert.True(t, w.HasRelay(), "HasRelay must return true after Apply with non-empty relay URL")

	written, err := os.ReadFile(path)
	require.NoError(t, err)
	var cfg struct {
		Provider          map[string]json.RawMessage `json:"provider"`
		DisabledProviders []string                   `json:"disabled_providers"`
	}
	require.NoError(t, json.Unmarshal(written, &cfg))
	assert.Contains(t, cfg.Provider, "opencode-relay")
	assert.Contains(t, cfg.DisabledProviders, "opencode")
}

func TestApply_RelayClear_DropsRelaySource(t *testing.T) {
	// Apply with &RelayState{} (empty URL) clears the relay source.
	// Distinct from nil = leave unchanged.
	dir := t.TempDir()
	path := filepath.Join(dir, "agent-config.json")
	w := newTestWriter(t, path)

	// Seed relay first.
	_, err := w.Apply(agent.AgentConfigInput{
		Relay: &agent.RelayState{URL: "https://relay.example.test", Models: []agent.RelayModel{{ID: "m"}}},
	})
	require.NoError(t, err)
	require.True(t, w.HasRelay())

	// Clear it.
	_, err = w.Apply(agent.AgentConfigInput{Relay: &agent.RelayState{}})
	require.NoError(t, err)
	assert.False(t, w.HasRelay(), "HasRelay must return false after clear")

	written, err := os.ReadFile(path)
	require.NoError(t, err)
	var cfg struct {
		Provider          map[string]json.RawMessage `json:"provider"`
		DisabledProviders []string                   `json:"disabled_providers"`
	}
	require.NoError(t, json.Unmarshal(written, &cfg))
	_, hasRelay := cfg.Provider["opencode-relay"]
	assert.False(t, hasRelay, "opencode-relay provider must be absent after clear")
	assert.Empty(t, cfg.DisabledProviders, "disabled_providers must be empty after clear")
}

// TestApply_IRSABackedProvider_RendersRegionOnlyNoCredentials pins the
// Bedrock-via-IRSA render (bedrock-irsa-design-sketch.md §2): an
// IsIRSABacked ProviderEntry must render options.region only — no
// apiKey, no baseURL — matching opencode's built-in amazon-bedrock
// provider's AWS-SDK-default-credential-chain resolution (confirmed:
// github.com/anomalyco/opencode#31147).
func TestApply_IRSABackedProvider_RendersRegionOnlyNoCredentials(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agent-config.json")
	w := newTestWriter(t, path)

	_, err := w.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{Providers: []agent.ProviderEntry{
			{
				ID:           "amazon-bedrock",
				IsIRSABacked: true,
				Region:       "us-west-2",
				Models: []agent.ProviderModelEntry{
					{ID: "us.anthropic.claude-sonnet-4-6"},
				},
			},
		}},
	})
	require.NoError(t, err)

	written, err := os.ReadFile(path)
	require.NoError(t, err)
	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(written, &raw))
	var providers map[string]map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw["provider"], &providers))
	entry, ok := providers["amazon-bedrock"]
	require.True(t, ok, "bedrock-irsa provider entry must be present")

	var options map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(entry["options"], &options))
	assert.NotContains(t, options, "apiKey", "an IRSA-backed entry must never render apiKey")
	assert.NotContains(t, options, "baseURL", "an IRSA-backed entry must never render baseURL")
	var region string
	require.NoError(t, json.Unmarshal(options["region"], &region))
	assert.Equal(t, "us-west-2", region)
}

func TestApply_ModelOnly_RendersModel(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agent-config.json")
	w := newTestWriter(t, path)

	// The model claim must resolve against the rendered provider set
	// (tsk-cloven-loggia-thirsts): stage the first-party provider whose
	// existence the resolution stands on.
	model := agent.ModelSelection("openai/gpt-4o")
	restart, err := w.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{Providers: []agent.ProviderEntry{
			{ID: "openai", APIKey: "sk-test"},
		}},
		Model: &model,
	})
	require.NoError(t, err)
	assert.True(t, restart)

	written, err := os.ReadFile(path)
	require.NoError(t, err)
	var cfg struct {
		Model string `json:"model"`
	}
	require.NoError(t, json.Unmarshal(written, &cfg))
	assert.Equal(t, "openai/gpt-4o", cfg.Model)
}

func TestApply_MCPServersOnly_RendersMcpSection(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agent-config.json")
	w := newTestWriter(t, path)

	restart, err := w.Apply(agent.AgentConfigInput{
		MCPServers: &agent.MCPServerChange{
			Servers: []agent.MCPServerEntry{{
				Name: "wiki", Transport: "http", URL: "https://wiki.example.com/mcp",
			}},
		},
	})
	require.NoError(t, err)
	assert.True(t, restart)

	written, err := os.ReadFile(path)
	require.NoError(t, err)
	var cfg map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(written, &cfg))
	mcpRaw, ok := cfg["mcp"]
	require.True(t, ok, "mcp section must be present")
	var mcp map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(mcpRaw, &mcp))
	assert.Contains(t, mcp, "wiki")
}

func TestApply_MCPServersClear_DropsMcpSection(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agent-config.json")
	w := newTestWriter(t, path)

	_, err := w.Apply(agent.AgentConfigInput{
		MCPServers: &agent.MCPServerChange{
			Servers: []agent.MCPServerEntry{{Name: "wiki", Transport: "http", URL: "https://wiki.example.com/mcp"}},
		},
	})
	require.NoError(t, err)

	_, err = w.Apply(agent.AgentConfigInput{MCPServers: &agent.MCPServerChange{}})
	require.NoError(t, err)

	written, err := os.ReadFile(path)
	require.NoError(t, err)
	var cfg map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(written, &cfg))
	_, hasMCP := cfg["mcp"]
	assert.False(t, hasMCP, "mcp section must be absent after clear")
}

func TestApply_PartialUpdate_PreservesUnchangedSources(t *testing.T) {
	// Load-bearing: a partial Apply (one source) preserves the other
	// sources already on the writer. This is the property that lets
	// each platform caller update only the source it knows about.
	dir := t.TempDir()
	path := filepath.Join(dir, "agent-config.json")
	w := newTestWriter(t, path)

	// Apply providers.
	_, err := w.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{Providers: []agent.ProviderEntry{{ID: "openai", APIKey: "sk-test"}}},
	})
	require.NoError(t, err)

	// Apply model — providers must survive.
	model := agent.ModelSelection("openai/gpt-4o")
	_, err = w.Apply(agent.AgentConfigInput{Model: &model})
	require.NoError(t, err)

	// Apply relay — providers + model must survive.
	_, err = w.Apply(agent.AgentConfigInput{
		Relay: &agent.RelayState{URL: "https://relay.example.test", Models: []agent.RelayModel{{ID: "m1"}}},
	})
	require.NoError(t, err)

	written, err := os.ReadFile(path)
	require.NoError(t, err)
	var cfg struct {
		Provider          map[string]json.RawMessage `json:"provider"`
		Model             string                     `json:"model"`
		DisabledProviders []string                   `json:"disabled_providers"`
	}
	require.NoError(t, json.Unmarshal(written, &cfg))
	assert.Contains(t, cfg.Provider, "openai", "providers from earlier Apply must survive")
	assert.Contains(t, cfg.Provider, "opencode-relay", "relay from latest Apply must be present")
	assert.Equal(t, "openai/gpt-4o", cfg.Model, "model from middle Apply must survive")
	assert.Contains(t, cfg.DisabledProviders, "opencode")
}

func TestApply_ProvidersClear_DropsProviderMap(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agent-config.json")
	w := newTestWriter(t, path)

	_, err := w.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{
			Providers: []agent.ProviderEntry{{ID: "openai", APIKey: "sk-test"}},
		},
	})
	require.NoError(t, err)

	_, err = w.Apply(agent.AgentConfigInput{Providers: &agent.AgentProvidersChange{}})
	require.NoError(t, err)

	written, err := os.ReadFile(path)
	require.NoError(t, err)
	var cfg map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(written, &cfg))
	_, hasProvider := cfg["provider"]
	assert.False(t, hasProvider, "provider section must be absent after clear")
}

func TestApply_ConcurrentCallsSerialize(t *testing.T) {
	// Apply is thread-safe. Concurrent calls must not corrupt the
	// file or interleave merges. Mirrors TestConfigWriter_ConcurrentRebuild.
	dir := t.TempDir()
	path := filepath.Join(dir, "agent-config.json")
	w := newTestWriter(t, path)

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 20; i++ {
			_, _ = w.Apply(agent.AgentConfigInput{
				Providers: &agent.AgentProvidersChange{
					Providers: []agent.ProviderEntry{{ID: "p" + string(rune('A'+i)), APIKey: "k"}},
				},
			})
		}
	}()
	for i := 0; i < 20; i++ {
		model := agent.ModelSelection("openai/m" + string(rune('A'+i)))
		_, _ = w.Apply(agent.AgentConfigInput{Model: &model})
	}
	<-done

	written, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.True(t, json.Valid(written), "file must be valid JSON after concurrent Apply calls")
}

// TestApply_AtomicAcrossSources (Rule 11 F1 regression) verifies that
// Apply holds the writer's mutex across the entire source-update + write
// cycle. Without atomicity, two concurrent Apply calls updating
// DIFFERENT sources can interleave: caller A's SetProviders release the
// lock, caller B's SetRelay acquires+releases, then A's Rebuild runs and
// persists A's providers + B's relay — but B's subsequent Rebuild
// persists the same. Both callers think their update succeeded; the file
// ends up consistent only by accident.
//
// The atomicity contract makes the outcome deterministic: each Apply
// either fully applies its input or fails; the final state is exactly
// the inputs of the last-completing Apply, merged onto prior state.
//
// Assertion strength (PR #713 review follow-up): a pure `json.Valid`
// check is too weak — every individual rebuildLocked() write is itself
// atomic (temp-file + rename) and would produce valid JSON even if the
// source-update interleaved. To truly pin atomicity, the test must also
// verify the final file contains BOTH a provider entry (from an even
// goroutine) AND a relay entry (from an odd goroutine) — proving no
// source group was silently dropped by interleaving.
func TestApply_AtomicAcrossSources(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agent-config.json")
	w := newTestWriter(t, path)

	const goroutines = 50
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for i := 0; i < goroutines; i++ {
		go func(n int) {
			defer wg.Done()
			in := agent.AgentConfigInput{}
			// Even-numbered goroutines update providers; odd update
			// relay. The two source groups are disjoint — if Apply
			// is atomic, the final file must contain BOTH a provider
			// from the last even goroutine AND a relay from the last
			// odd goroutine.
			if n%2 == 0 {
				in.Providers = &agent.AgentProvidersChange{
					Providers: []agent.ProviderEntry{{ID: "p" + string(rune('A'+n%26)), APIKey: "k"}},
				}
			} else {
				in.Relay = &agent.RelayState{
					URL:    "https://relay.example.test",
					Models: []agent.RelayModel{{ID: "m" + string(rune('A'+n%26))}},
				}
			}
			_, _ = w.Apply(in)
		}(i)
	}
	wg.Wait()

	written, err := os.ReadFile(path)
	require.NoError(t, err)
	require.True(t, json.Valid(written), "file must be valid JSON — Apply must serialize, not interleave half-merged states")

	// Strong assertion: BOTH source groups must be present. If Apply
	// were not atomic, the last writer would persist its source and
	// (potentially) a stale version of the other source — but under
	// the F1 interleaving scenario, one source group could be dropped
	// entirely. Asserting both are present closes that gap.
	var cfg struct {
		Provider          map[string]json.RawMessage `json:"provider"`
		DisabledProviders []string                   `json:"disabled_providers"`
	}
	require.NoError(t, json.Unmarshal(written, &cfg), "final config must parse")

	require.NotEmpty(t, cfg.Provider, "provider source must be present (one even goroutine wrote it)")
	hasProviderEntry := false
	for k := range cfg.Provider {
		if strings.HasPrefix(k, "p") {
			hasProviderEntry = true
			break
		}
	}
	require.True(t, hasProviderEntry,
		"at least one p* provider must be present — proves even-goroutine Apply succeeded atomically")

	_, hasRelay := cfg.Provider["opencode-relay"]
	require.True(t, hasRelay,
		"opencode-relay must be present — proves odd-goroutine Apply succeeded atomically and was not dropped by interleaving")
	require.Contains(t, cfg.DisabledProviders, "opencode",
		"disabled_providers must contain opencode — set by every relay Apply, proving relay source survived")
}

func TestApply_AtomicWrite(t *testing.T) {
	// Apply must use temp-file + rename so readers never observe a
	// partial write. Verified by checking the directory contains no
	// leftover .tmp files after Apply.
	dir := t.TempDir()
	path := filepath.Join(dir, "agent-config.json")
	w := newTestWriter(t, path)

	_, err := w.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{
			Providers: []agent.ProviderEntry{{ID: "openai", APIKey: "sk-test"}},
		},
	})
	require.NoError(t, err)

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	var files []string
	for _, e := range entries {
		files = append(files, e.Name())
	}
	require.Len(t, files, 1, "only agent-config.json should exist, no temp files")
	assert.Contains(t, files[0], "agent-config.json")
}

func TestApply_ExistingSettersStillWork(t *testing.T) {
	// Backward compatibility: existing exported setters continue to
	// work unchanged. They are NOT in the interface but stay as
	// implementation methods so this PR doesn't force every test to
	// migrate at once.
	dir := t.TempDir()
	path := filepath.Join(dir, "agent-config.json")
	w := newTestWriter(t, path)

	require.NoError(t, w.SetProviders([]agent.ProviderEntry{{ID: "openai", APIKey: "sk-test"}}))
	w.SetModel("openai/gpt-4o")
	require.NoError(t, w.Rebuild())

	// Subsequent Apply on the same writer should see the existing state.
	restart, err := w.Apply(agent.AgentConfigInput{
		Relay: &agent.RelayState{URL: "https://relay.example.test", Models: []agent.RelayModel{{ID: "m1"}}},
	})
	require.NoError(t, err)
	assert.True(t, restart)

	written, err := os.ReadFile(path)
	require.NoError(t, err)
	var cfg struct {
		Provider map[string]json.RawMessage `json:"provider"`
		Model    string                     `json:"model"`
	}
	require.NoError(t, json.Unmarshal(written, &cfg))
	assert.Contains(t, cfg.Provider, "openai", "provider from SetProviders must survive")
	assert.Contains(t, cfg.Provider, "opencode-relay", "relay from Apply must be added")
	assert.Equal(t, "openai/gpt-4o", cfg.Model, "model from SetModel must survive")
}

// --- Apply error paths (review follow-up on PR #713) -----------------------
//
// The original two paths: malformed provider JSON → setProvidersLocked
// failure, and write failure → rebuildLocked failure. #2193 removed the
// first: the Providers source now arrives as typed agent.ProviderEntry
// values, so there is no foreign-format byte parse left to fail — the
// entries render is infallible by construction. The write-failure path
// (rebuildLocked + rollback) remains the one error-propagation pin.

func TestApply_WriteFailure_ReturnsErrorNoRestart(t *testing.T) {
	// rebuildLocked writes via atomicRenameWrite to w.path. Pointing
	// the writer at a path inside a read-only directory makes the
	// rename fail. The error must surface wrapped and restartRequired
	// must be false.
	readonlyDir := t.TempDir()
	// Create a subdirectory and remove its write bit so file creation
	// inside it fails.
	targetDir := filepath.Join(readonlyDir, "noread")
	require.NoError(t, os.Mkdir(targetDir, 0o555)) // r-x for all, no w

	// Skip on roots — chmod bits are ignored when running as root.
	if os.Geteuid() == 0 {
		t.Skip("running as root — chmod bits ineffective, cannot test write failure")
	}

	path := filepath.Join(targetDir, "agent-config.json")
	w := newTestWriter(t, path)

	restart, err := w.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{
			Providers: []agent.ProviderEntry{{ID: "openai", APIKey: "sk-test"}},
		},
	})
	require.Error(t, err)
	assert.False(t, restart, "failed Apply must not signal restart")
	// 2026-12-13 fail-soft doctrine: the refused write is the TYPED
	// per-entry conflict (errors.Is ErrConfigEntryConflict — the
	// batch caller's partial-failure branch), carrying the entry name
	// and the cross-uid/unwritable class instead of a raw rename
	// error. The message pin keeps the rebuild-context requirement as
	// the typed surface: the error must name the entry and the class.
	assert.ErrorIs(t, err, agent.ErrConfigEntryConflict,
		"a refused write must ride out as the typed per-entry conflict")
	assert.Contains(t, err.Error(), "agent-config.json", "error must name the conflicted entry")
	assert.Contains(t, err.Error(), string(agent.ConfigConflictCrossUID), "error must carry the conflict class")
	var conflictErr *agent.ConfigApplyError
	assert.ErrorAs(t, err, &conflictErr)
	assert.NotEmpty(t, w.ConfigApplyConflicts(), "the refused write must be surfaced, never silent")
}

// TestApply_ProviderEntries_ByteParityWithFormatter pins #2193's
// render-parity requirement: the runtime Apply (neutral entries →
// setProvidersLocked's own-format render) produces a BYTE-IDENTICAL
// agent-config.json to the boot flow — the materialize subcommand's
// FlushProviders writes the formatter's bytes to disk, then agentd
// constructs the writer over that file (loadExisting captures the
// provider map) and Rebuild re-renders.
//
// The pin empirically proves two parities at once: the entries render
// matches the formatter's staged-data render (same opencodeProvider
// structs, same rules — npm⇔BaseURL, omitempty options, the
// both-or-omit limit pair, the attachment tri-state, last-wins
// duplicate ids), and rebuildLocked's compact + re-marshal makes the
// STORED whitespace irrelevant (indented formatter bytes and compact
// entry render converge to identical output).
func TestApply_ProviderEntries_ByteParityWithFormatter(t *testing.T) {
	attachment := true
	staged := []secrets.LLMProviderData{
		{
			Kind: "openai_compatible", Slug: "acme", APIKey: "sk-acme", BaseURL: "https://api.acme.test/v1",
			Models: []secrets.LLMModelConfig{
				{ID: "acme-large", Label: "Acme Large", ContextLimit: 200000, OutputLimit: 32000},
				{ID: "acme-vision", Label: "Acme Vision", Attachment: &attachment},
				{ID: "acme-partial", Label: "Partial Limit", ContextLimit: 100}, // both-or-omit: no limit block
			},
			Default: "acme/acme-large",
		},
		{Kind: "anthropic", Slug: "anthropic", APIKey: "sk-ant"},
		// Duplicate slug: the formatter's map render is last-wins.
		{Kind: "openai_compatible", Slug: "acme", APIKey: "sk-acme-2", BaseURL: "https://api2.acme.test/v1"},
	}
	formatted, err := FormatOpenCodeConfig(staged)
	require.NoError(t, err)

	// Boot flow: flushed formatter bytes → writer constructed over them.
	dirA := t.TempDir()
	pathA := filepath.Join(dirA, "agent-config.json")
	require.NoError(t, os.WriteFile(pathA, formatted, 0o640))
	wA := NewConfigWriter(pathA)
	require.NoError(t, wA.Rebuild())

	// Runtime flow: the same staged set as neutral entries (the
	// platform's providerEntriesFromStaged mapping) → Apply.
	dirB := t.TempDir()
	pathB := filepath.Join(dirB, "agent-config.json")
	wB := newTestWriter(t, pathB)
	entries := []agent.ProviderEntry{
		{
			ID: "acme", APIKey: "sk-acme", BaseURL: "https://api.acme.test/v1", Default: "acme/acme-large",
			Models: []agent.ProviderModelEntry{
				{ID: "acme-large", Name: "Acme Large", ContextLimit: 200000, OutputLimit: 32000},
				{ID: "acme-vision", Name: "Acme Vision", Attachment: &attachment},
				{ID: "acme-partial", Name: "Partial Limit", ContextLimit: 100},
			},
		},
		{ID: "anthropic", APIKey: "sk-ant"},
		{ID: "acme", APIKey: "sk-acme-2", BaseURL: "https://api2.acme.test/v1"},
	}
	// The model source: the boot flow captured the formatter's
	// embedded first-wins default from disk; the runtime flow gets it
	// as its own Model source (the writer's provider render never
	// captures it).
	model := agent.ModelSelection("acme/acme-large")
	_, err = wB.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{Providers: entries},
		Model:     &model,
	})
	require.NoError(t, err)

	gotA, err := os.ReadFile(pathA)
	require.NoError(t, err)
	gotB, err := os.ReadFile(pathB)
	require.NoError(t, err)
	assert.Equal(t, string(gotA), string(gotB),
		"boot (formatter bytes → loadExisting → Rebuild) and runtime (entries → Apply) must render byte-identical agent-config.json")

	// And the shared render rules are visible in the bytes: last-wins
	// duplicate id, the model key, npm on both custom endpoints.
	var cfg map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(gotB, &cfg))
	assert.Contains(t, cfg, "model")
	assert.Contains(t, string(cfg["provider"]), "sk-acme-2")
	assert.NotContains(t, string(cfg["provider"]), "sk-acme\"")
}
