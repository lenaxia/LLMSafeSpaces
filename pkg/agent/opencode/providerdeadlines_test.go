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
