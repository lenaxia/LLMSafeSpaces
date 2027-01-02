package opencode

// #2585: the provider deadlines ride every provider block the writer
// emits, in the shape opencode's config schema accepts, and a changed
// knob takes effect on the next rebuild.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

func renderedProviderOptions(t *testing.T, path string) map[string]map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var cfg struct {
		Provider map[string]struct {
			Options map[string]any `json:"options"`
		} `json:"provider"`
	}
	require.NoError(t, json.Unmarshal(raw, &cfg))
	out := map[string]map[string]any{}
	for id, p := range cfg.Provider {
		out[id] = p.Options
	}
	return out
}

func TestProviderDeadlines_RenderedIntoEveryProviderBlock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent-config.json")
	w := NewConfigWriter(path, WithProviderDeadlines(ProviderDeadlines{
		FirstToken: 90 * time.Second, Stall: 2 * time.Minute, Request: 45 * time.Minute,
	}))
	require.NoError(t, w.SetProviders([]agent.ProviderEntry{
		{ID: "s4-mock", APIKey: "sk-x", BaseURL: "http://mock/v1", Models: []agent.ProviderModelEntry{{ID: "m"}}},
		{ID: "anthropic", APIKey: "sk-a"},
		{ID: "amazon-bedrock", IsIRSABacked: true, Region: "us-west-2"},
	}))
	w.SetRelay("https://relay.example.test/x", []RelayModel{{ID: "glm", Name: "GLM", ContextLimit: 1000, OutputLimit: 100}})
	require.NoError(t, w.Rebuild())
	assertMatchesOpencodeSchema(t, path)

	opts := renderedProviderOptions(t, path)
	for _, id := range []string{"s4-mock", "anthropic", "amazon-bedrock", "opencode-relay"} {
		o, ok := opts[id]
		require.True(t, ok, "provider %s not rendered", id)
		require.Equal(t, float64(90000), o["headerTimeout"], "%s headerTimeout (first-token deadline)", id)
		require.Equal(t, float64(120000), o["chunkTimeout"], "%s chunkTimeout (stall deadline)", id)
		require.Equal(t, float64(2700000), o["timeout"], "%s timeout (request total)", id)
	}
	// The credential fields are untouched.
	require.Equal(t, "sk-x", opts["s4-mock"]["apiKey"])
	require.Equal(t, "http://mock/v1", opts["s4-mock"]["baseURL"])
	require.Equal(t, "us-west-2", opts["amazon-bedrock"]["region"])
	require.Equal(t, "public", opts["opencode-relay"]["apiKey"])
}

// Blocks the boot materialize left on disk (no deadlines) gain them on
// the writer's first rebuild, and a changed knob overwrites a prior
// render rather than keeping the stale value.
func TestProviderDeadlines_CarriedOverBlocksAndKnobChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent-config.json")
	// A materialize-shaped file with a stale prior bound.
	require.NoError(t, os.WriteFile(path, []byte(`{"$schema":"https://opencode.ai/config.json","provider":{"p":{"npm":"@ai-sdk/openai-compatible","options":{"apiKey":"k","baseURL":"http://x/v1","headerTimeout":1}}}}`), 0o600))

	w := NewConfigWriter(path, WithProviderDeadlines(DefaultProviderDeadlines()))
	require.NoError(t, w.Rebuild())
	o := renderedProviderOptions(t, path)["p"]
	require.Equal(t, float64(DefaultProviderFirstTokenTimeout.Milliseconds()), o["headerTimeout"], "a stale prior value is overwritten")
	require.Equal(t, float64(DefaultProviderStallTimeout.Milliseconds()), o["chunkTimeout"])
	require.Equal(t, float64(DefaultProviderRequestTimeout.Milliseconds()), o["timeout"])
	require.Equal(t, "k", o["apiKey"])

	// The operator disables every bound: false where opencode accepts
	// it, chunkTimeout removed (2.5.1 has no false form for it).
	w2 := NewConfigWriter(path, WithProviderDeadlines(ProviderDeadlines{}))
	require.NoError(t, w2.Rebuild())
	assertMatchesOpencodeSchema(t, path)
	o = renderedProviderOptions(t, path)["p"]
	require.Equal(t, false, o["headerTimeout"])
	require.Equal(t, false, o["timeout"])
	_, has := o["chunkTimeout"]
	require.False(t, has, "a disabled stall bound is not rendered")
}

// Without the option the writer leaves provider options alone (the
// byte-parity pins with the boot formatter stay meaningful).
func TestProviderDeadlines_UnarmedWriterRendersNone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent-config.json")
	w := NewConfigWriter(path)
	require.NoError(t, w.SetProviders([]agent.ProviderEntry{{ID: "openai", APIKey: "sk"}}))
	require.NoError(t, w.Rebuild())
	o := renderedProviderOptions(t, path)["openai"]
	for _, k := range []string{"headerTimeout", "chunkTimeout", "timeout"} {
		_, has := o[k]
		require.False(t, has, "unarmed writer rendered %s", k)
	}
}

// #2631 review r1: the auth-store-delivered class (the zen credential,
// filtered out before the writer) renders no block of its own, so the
// armed writer adds a deadline-only "opencode" block. Real-binary proof
// that 2.5.1 honors it with the auth-store credential:
// provider_deadline_authstore_integration_test.go.
func TestProviderDeadlines_AuthStoreClassGetsDeadlineOnlyBlock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent-config.json")
	w := NewConfigWriter(path, WithProviderDeadlines(DefaultProviderDeadlines()))
	require.NoError(t, w.Rebuild()) // zen-only: nothing staged
	assertMatchesOpencodeSchema(t, path)
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var cfg struct {
		Provider map[string]json.RawMessage `json:"provider"`
	}
	require.NoError(t, json.Unmarshal(raw, &cfg))
	require.Contains(t, cfg.Provider, "opencode", "the auth-store class must carry the deadline")
	require.JSONEq(t, `{"options":{"headerTimeout":300000,"chunkTimeout":300000,"timeout":3600000}}`, string(cfg.Provider["opencode"]),
		"deadline-only: no credential, no catalog, no baseURL (the auth store and the built-in catalog stay authoritative)")

	// Alongside credential providers too (the writer cannot see whether a
	// zen credential is staged; the block is inert without one).
	require.NoError(t, w.SetProviders([]agent.ProviderEntry{{ID: "openai", APIKey: "sk"}}))
	require.NoError(t, w.Rebuild())
	opts := renderedProviderOptions(t, path)
	require.Contains(t, opts, "opencode")
	require.Equal(t, float64(300000), opts["openai"]["headerTimeout"])
}

func TestProviderDeadlines_AuthStoreBlockNotUnderRelayOrRealBlock(t *testing.T) {
	// Under a relay the built-in opencode provider is disabled: no block.
	path := filepath.Join(t.TempDir(), "agent-config.json")
	w := NewConfigWriter(path, WithProviderDeadlines(DefaultProviderDeadlines()))
	w.SetRelay("https://relay.example.test/x", []RelayModel{{ID: "glm", Name: "GLM", ContextLimit: 1000, OutputLimit: 100}})
	require.NoError(t, w.Rebuild())
	opts := renderedProviderOptions(t, path)
	require.NotContains(t, opts, "opencode")
	require.Contains(t, opts, "opencode-relay")

	// A real opencode block (a first-party opencode key with a model
	// allowlist) is stamped, never replaced.
	path2 := filepath.Join(t.TempDir(), "agent-config.json")
	w2 := NewConfigWriter(path2, WithProviderDeadlines(DefaultProviderDeadlines()))
	require.NoError(t, w2.SetProviders([]agent.ProviderEntry{{ID: "opencode", APIKey: "sk-oc", Models: []agent.ProviderModelEntry{{ID: "m"}}}}))
	require.NoError(t, w2.Rebuild())
	o := renderedProviderOptions(t, path2)["opencode"]
	require.Equal(t, "sk-oc", o["apiKey"])
	require.Equal(t, float64(300000), o["headerTimeout"])
}

// The deadline-only block is re-decided every render: carried over from
// disk it is dropped when a relay arrives, and an unarmed writer drops it.
// It never counts toward the model resolution (a selection with no
// rendered provider stays an UnresolvedModelError, as before).
func TestProviderDeadlines_AuthStoreBlockReDecidedAndNeverResolves(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent-config.json")
	w := NewConfigWriter(path, WithProviderDeadlines(DefaultProviderDeadlines()))
	require.NoError(t, w.Rebuild())
	require.Contains(t, renderedProviderOptions(t, path), "opencode")

	// A fresh writer loads the file (the block is now on disk), then a
	// relay arrives: the carried-over block is dropped.
	w2 := NewConfigWriter(path, WithProviderDeadlines(DefaultProviderDeadlines()))
	w2.SetRelay("https://relay.example.test/x", []RelayModel{{ID: "glm", Name: "GLM", ContextLimit: 1000, OutputLimit: 100}})
	require.NoError(t, w2.Rebuild())
	require.NotContains(t, renderedProviderOptions(t, path), "opencode")

	// The loaded relay persists across writers (still no block); an
	// unarmed writer over a file carrying the block drops it.
	require.NoError(t, NewConfigWriter(path, WithProviderDeadlines(DefaultProviderDeadlines())).Rebuild())
	require.NotContains(t, renderedProviderOptions(t, path), "opencode")
	pathU := filepath.Join(t.TempDir(), "agent-config.json")
	require.NoError(t, NewConfigWriter(pathU, WithProviderDeadlines(DefaultProviderDeadlines())).Rebuild())
	require.Contains(t, renderedProviderOptions(t, pathU), "opencode")
	require.NoError(t, NewConfigWriter(pathU).Rebuild())
	require.NotContains(t, renderedProviderOptions(t, pathU), "opencode")

	// Resolution ignores the block, on the render and on the
	// observability leg.
	path3 := filepath.Join(t.TempDir(), "agent-config.json")
	w3 := NewConfigWriter(path3, WithProviderDeadlines(DefaultProviderDeadlines()))
	require.NoError(t, w3.Rebuild())
	w4 := NewConfigWriter(path3, WithProviderDeadlines(DefaultProviderDeadlines()))
	w4.SetModel("opencode/some-zen-model")
	var unresolved *agent.UnresolvedModelError
	require.ErrorAs(t, w4.Rebuild(), &unresolved, "the deadline-only block must not make an unbacked selection resolve")
	require.False(t, w4.ModelSourceRouted().Routed)
}

func TestIsDeadlineOnlyBlock(t *testing.T) {
	for raw, want := range map[string]bool{
		`{"options":{"headerTimeout":1,"chunkTimeout":2,"timeout":false}}`: true,
		`{"options":{}}`: true,
		`{"options":{"headerTimeout":1,"apiKey":"k"}}`: false,
		`{"options":{"headerTimeout":1},"models":{}}`:  false,
		`{}`:          false,
		`"x"`:         false,
		`{"npm":"x"}`: false,
	} {
		require.Equal(t, want, isDeadlineOnlyBlock(json.RawMessage(raw)), raw)
	}
}
