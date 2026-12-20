// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// boot_harness_test.go — the #2167 seam's own pins.
//
// The born-red acceptance (issue #2167): a fresh pi boot materializing
// a batch writes models.json/settings.json/auth.json/mcp.json/
// APPEND_SYSTEM.md under the pi agent dir and does NOT write
// agent-config.json — the pi writer's shape lands where pi reads it.
// The opencode arm's parity is pinned by the pre-existing materialize
// corpus (byte-identical delegation) plus the branch-free source pin
// (boot_harness_branch_pin_test.go).

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	opencode "github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	agentdsecrets "github.com/lenaxia/llmsafespaces/pkg/agentd/secrets"
	sec "github.com/lenaxia/llmsafespaces/pkg/secrets"
)

// piMaterializeFixture isolates the materialize paths and wires the pi
// harness env, mirroring the production sidecar boot (AGENTD_HARNESS=pi
// + LLMSAFESPACES_PI_AGENT_DIR on the shared volume).
func piMaterializeFixture(t *testing.T, agentDir string) string {
	t.Helper()
	dir := t.TempDir()
	from := filepath.Join(dir, "secrets.json")
	require.NoError(t, os.WriteFile(from, []byte(`{"entries":[
		{"secretID":"c1","version":1,"type":"llm-provider","name":"thekaocloud",
		 "value":"{\"kind\":\"openai_compatible\",\"slug\":\"thekaocloud\",\"apiKey\":\"sk-k\",\"baseURL\":\"https://kao.example/v1\",\"models\":[{\"id\":\"glm-5.3\",\"label\":\"GLM 5.3\",\"contextLimit\":200000,\"outputLimit\":64000}]}"},
		{"secretID":"c2","version":1,"type":"llm-provider","name":"anthropic",
		 "value":"{\"kind\":\"anthropic\",\"slug\":\"anthropic\",\"apiKey\":\"sk-ant\"}"},
		{"secretID":"c3","version":1,"type":"mcp-server","name":"opengist","metadata":{"transport":"http","url":"https://mcp.example/abc","command":"","args":[],"timeoutMs":5000},"plaintext":"{\"env\":{},\"headers\":{}}"}
	]}`), 0o600))
	// The workspace default model (the API's workspace-config.json,
	// sibling of the batch) — qualified form.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "workspace-config.json"),
		[]byte(`{"defaultModel":"thekaocloud/glm-5.3"}`), 0o600))

	t.Setenv("LLMSAFESPACES_SECRETS_ENV_PATH", filepath.Join(dir, "secrets-env"))
	t.Setenv("LLMSAFESPACES_AGENT_CONFIG_PATH", filepath.Join(dir, "agent-config.json"))
	t.Setenv("LLMSAFESPACES_SECRETS_BASE_DIR", filepath.Join(dir, "secrets-base"))
	t.Setenv("LLMSAFESPACES_SSH_DIR", filepath.Join(dir, "ssh"))
	t.Setenv("LLMSAFESPACES_GIT_CREDS_PATH", filepath.Join(dir, "git-credentials"))
	t.Setenv("HOME", dir)
	t.Setenv("XDG_DATA_HOME", "")
	// The harness key + the shared pi agent dir — the sidecar env the
	// controller wires on pi pods (agentd_sidecar.go).
	t.Setenv("AGENTD_HARNESS", "pi")
	t.Setenv("LLMSAFESPACES_PI_AGENT_DIR", agentDir)
	// No relay URL: this pin is the credential+model surface (the relay
	// arm has its own pin below).
	t.Setenv("INFERENCE_RELAY_BASEURL", "")
	// The admin prompt side-car (bootstrap output).
	promptPath := filepath.Join(dir, "admin-prompt.txt")
	require.NoError(t, os.WriteFile(promptPath, []byte("You are running inside an LLMSafeSpaces workspace."), 0o640))
	t.Setenv("LLMSAFESPACES_ADMIN_PROMPT_PATH", promptPath)
	return from
}

// TestMaterializePi_BootChainLandsWherePiReads is the BORN-RED pin
// (#2167 acceptance 1): on AGENTD_HARNESS=pi, the materialize write
// stage writes the full pi config surface under the pi agent dir and
// never writes opencode's agent-config.json.
func TestMaterializePi_BootChainLandsWherePiReads(t *testing.T) {
	agentDir := t.TempDir()
	from := piMaterializeFixture(t, agentDir)

	var stderrBuf bytes.Buffer
	code := runMaterializeCommand([]string{"--from", from}, nil, &stderrBuf)
	require.Equal(t, 0, code, "pi materialize must succeed; stderr=%s", stderrBuf.String())

	// The five files pi reads — all present under the agent dir.
	for _, name := range []string{"models.json", "auth.json", "mcp.json", "settings.json", "APPEND_SYSTEM.md"} {
		assert.FileExists(t, filepath.Join(agentDir, name), "%s must land under the pi agent dir", name)
	}

	// models.json: the custom-endpoint provider with its credential and
	// model list (the pi writer's Providers rendering of the formatted
	// opencode-shape payload).
	var modelsDoc struct {
		Providers map[string]struct {
			BaseURL string `json:"baseUrl"`
			API     string `json:"api"`
			APIKey  string `json:"apiKey"`
			Models  []struct {
				ID string `json:"id"`
			} `json:"models"`
		} `json:"providers"`
	}
	raw, err := os.ReadFile(filepath.Join(agentDir, "models.json"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &modelsDoc))
	prov, ok := modelsDoc.Providers["thekaocloud"]
	require.True(t, ok, "the staged provider must land in models.json: %s", raw)
	assert.Equal(t, "https://kao.example/v1", prov.BaseURL)
	assert.Equal(t, "sk-k", prov.APIKey, "the credential rides models.json apiKey (custom endpoint)")
	assert.Equal(t, "openai-completions", prov.API)
	require.Len(t, prov.Models, 1)
	assert.Equal(t, "glm-5.3", prov.Models[0].ID)

	// mcp.json: the staged MCP server in pi's mcpServers shape.
	var mcpDoc struct {
		MCPServers map[string]struct {
			URL     string `json:"url"`
			Timeout int    `json:"timeout"`
		} `json:"mcpServers"`
	}
	raw, err = os.ReadFile(filepath.Join(agentDir, "mcp.json"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &mcpDoc))
	require.Contains(t, mcpDoc.MCPServers, "opengist", "the staged MCP server lands in pi's mcp.json: %s", raw)
	assert.Equal(t, "https://mcp.example/abc", mcpDoc.MCPServers["opengist"].URL)
	assert.Equal(t, 5, mcpDoc.MCPServers["opengist"].Timeout, "timeoutMs converts to pi's integer seconds (ceil)")

	// auth.json: the FIRST-PARTY provider's credential (baseURL empty —
	// pi's catalog knows the provider; only the key is missing).
	var authDoc map[string]struct {
		Type string `json:"type"`
		Key  string `json:"key"`
	}
	raw, err = os.ReadFile(filepath.Join(agentDir, "auth.json"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &authDoc))
	require.Contains(t, authDoc, "anthropic", "the first-party credential lands in pi's auth.json: %s", raw)
	assert.Equal(t, "api_key", authDoc["anthropic"].Type)
	assert.Equal(t, "sk-ant", authDoc["anthropic"].Key)

	// settings.json: the default model RESOLVED (the acceptance's
	// get_state-reports-the-model substrate — pi reads
	// defaultProvider/defaultModel at child spawn).
	var settings map[string]json.RawMessage
	raw, err = os.ReadFile(filepath.Join(agentDir, "settings.json"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &settings))
	assert.JSONEq(t, `"thekaocloud"`, string(settings["defaultProvider"]))
	assert.JSONEq(t, `"glm-5.3"`, string(settings["defaultModel"]))

	// APPEND_SYSTEM.md: the admin prompt (the platform system prompt).
	prompt, err := os.ReadFile(filepath.Join(agentDir, "APPEND_SYSTEM.md"))
	require.NoError(t, err)
	assert.Equal(t, "You are running inside an LLMSafeSpaces workspace.", string(prompt))

	// The parity pin's negative half: NO opencode-shaped write. The
	// legacy agent-config.json target (still env-wired to a temp path)
	// must stay ABSENT — a pi pod never writes it.
	assert.NoFileExists(t, filepath.Join(os.Getenv("LLMSAFESPACES_AGENT_CONFIG_PATH")),
		"a pi materialize must never write opencode's agent-config.json")
	// The opencode auth-store merge must not run either (Am. 3a: pi
	// credentials land via the writer's models/auth rendering).
	assert.NoFileExists(t, filepath.Join(os.Getenv("HOME"), ".local", "opencode", "auth.json"),
		"a pi materialize must never write the opencode auth store")
}

// TestMaterializePi_RelayArmLandsInModelsJSON pins the pi pre-boot
// relay arm: the free-models catalog + INFERENCE_RELAY_BASEURL render
// the relay provider entry under the pi agent dir — and
// updateAuthJSONForRelay must NOT run (the pi writer owns
// credentials; there is no opencode auth.json).
func TestMaterializePi_RelayArmLandsInModelsJSON(t *testing.T) {
	dir := t.TempDir()
	agentDir := t.TempDir()
	from := piMaterializeFixture(t, agentDir)

	// The zero-credential shape (the relay audience): an empty batch
	// with the catalog + relay URL wired.
	require.NoError(t, os.WriteFile(from, []byte(`{"entries":[]}`), 0o600))
	freeModels := filepath.Join(dir, "free-models.json")
	require.NoError(t, os.WriteFile(freeModels, []byte(`{"models":[
		{"id":"glm-5-free","name":"GLM 5 Free","context_limit":200000,"output_limit":64000}
	]}`), 0o600))
	t.Setenv("LLMSAFESPACES_FREE_MODELS_PATH", freeModels)
	t.Setenv("INFERENCE_RELAY_BASEURL", "https://relay.example.test/v1/secret-path")

	var stderrBuf bytes.Buffer
	code := runMaterializeCommand([]string{"--from", from}, nil, &stderrBuf)
	require.Equal(t, 0, code, "zero-credential pi materialize must succeed; stderr=%s", stderrBuf.String())
	require.Contains(t, stderrBuf.String(), "outcome=applied", "the relay apply is observable: %s", stderrBuf.String())

	raw, err := os.ReadFile(filepath.Join(agentDir, "models.json"))
	require.NoError(t, err)
	var modelsDoc struct {
		Providers map[string]struct {
			BaseURL string `json:"baseUrl"`
			Models  []struct {
				ID string `json:"id"`
			} `json:"models"`
		} `json:"providers"`
	}
	require.NoError(t, json.Unmarshal(raw, &modelsDoc))
	relay, ok := modelsDoc.Providers["opencode-relay"]
	require.True(t, ok, "the relay entry must land in models.json: %s", raw)
	assert.Equal(t, "https://relay.example.test/v1/secret-path", relay.BaseURL)
	require.Len(t, relay.Models, 1)
	assert.Equal(t, "glm-5-free", relay.Models[0].ID)

	// The negative half of the relay pin: no opencode auth.json write.
	assert.NoFileExists(t, filepath.Join(os.Getenv("HOME"), ".local", "opencode", "auth.json"),
		"the pi pre-boot relay must not run updateAuthJSONForRelay")
}

// TestNewRuntimeBootConfigWriter_HarnessKeyed pins the runtime
// construction: pi env → the pi writer (a *pi.ConfigWriter behind the
// seam); opencode env (absent key) → the opencode writer — and a pi
// boot constructs NO opencode writer, so ensureBootAgentConfig's
// stamp never writes agent-config.json on a pi pod.
func TestNewRuntimeBootConfigWriter_HarnessKeyed(t *testing.T) {
	dir := t.TempDir()
	agentDir := t.TempDir()
	t.Setenv("LLMSAFESPACES_AGENT_CONFIG_PATH", filepath.Join(dir, "agent-config.json"))
	t.Setenv("LLMSAFESPACES_ADMIN_PROMPT_PATH", filepath.Join(dir, "admin-prompt.txt"))
	t.Setenv("LLMSAFESPACES_ALLOWED_DIRS_PATH", filepath.Join(dir, "allowed-dirs.json"))
	t.Setenv("LLMSAFESPACES_AGENT_ROLES_PATH", filepath.Join(dir, "agent-roles.json"))

	t.Run("absent key = opencode (byte-identical default)", func(t *testing.T) {
		t.Setenv("AGENTD_HARNESS", "")
		w, wErr := newRuntimeBootConfigWriter(os.Getenv, "pw")
		require.NoError(t, wErr)
		_, ok := w.(*opencode.ConfigWriter)
		assert.True(t, ok, "absent AGENTD_HARNESS must construct the opencode writer")
		assert.FileExists(t, filepath.Join(dir, "agent-config.json"),
			"the opencode arm stamps agent-config.json at construction (the #857 boot stamp)")
	})

	t.Run("pi key = pi writer, no agent-config.json", func(t *testing.T) {
		t.Setenv("AGENTD_HARNESS", "pi")
		t.Setenv("LLMSAFESPACES_PI_AGENT_DIR", agentDir)
		// A fresh dir so the opencode stamp from the sibling subtest
		// cannot mask the absence.
		cfgPath := filepath.Join(t.TempDir(), "agent-config.json")
		t.Setenv("LLMSAFESPACES_AGENT_CONFIG_PATH", cfgPath)
		w, wErr := newRuntimeBootConfigWriter(os.Getenv, "pw")
		require.NoError(t, wErr)
		_, ok := w.(*pi.ConfigWriter)
		assert.True(t, ok, "AGENTD_HARNESS=pi must construct the pi writer")
		assert.NoFileExists(t, cfgPath,
			"a pi boot constructs no opencode writer — agent-config.json is never written on a pi pod")
		assert.DirExists(t, agentDir, "the pi boot stamp creates the agent dir")
	})
}

// TestNewRelayInjectorKit_HarnessKeyed pins the injector kit: the
// opencode kit keeps the HTTP probe trio; the pi kit reads the catalog
// file and owns no opencode auth surface.
func TestNewRelayInjectorKit_HarnessKeyed(t *testing.T) {
	ctx := context.Background()

	t.Run("opencode kit probes opencode HTTP", func(t *testing.T) {
		t.Setenv("AGENTD_HARNESS", "")
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// The opencode /provider shape with one connected free model.
			_, _ = w.Write([]byte(`{"connected":["opencode"],"all":[{"id":"opencode","models":{"glm-free":{"id":"glm-free","name":"GLM Free","cost":{"input":0,"output":0},"limit":{"context":128000,"output":32000}}}}]}`))
		}))
		defer srv.Close()
		kit, kitErr := newRelayInjectorKit(os.Getenv)
		require.NoError(t, kitErr)
		models, err := kit.FetchFreeModels(ctx, srv.URL, "pw")
		require.NoError(t, err)
		require.Len(t, models, 1)
		assert.Equal(t, "glm-free", models[0].ID)

		// The opencode auth update + bypass are the legacy trio (the
		// update writes the opencode-relay entry; the bypass reads the
		// same file — absent there, so no skip).
		authPath := filepath.Join(t.TempDir(), "auth.json")
		require.NoError(t, kit.UpdateAuth(authPath))
		assert.FileExists(t, authPath, "the opencode arm writes the opencode-relay auth entry")
		skip, _ := kit.SkipRelayReport(authPath)
		assert.False(t, skip)
	})

	t.Run("pi kit reads the catalog file, never the HTTP probe", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("AGENTD_HARNESS", "pi")
		t.Setenv("LLMSAFESPACES_FREE_MODELS_PATH", filepath.Join(dir, "free-models.json"))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "free-models.json"),
			[]byte(`{"models":[{"id":"glm-5-free","name":"GLM 5 Free","context_limit":200000,"output_limit":64000}]}`), 0o600))

		kit, kitErr := newRelayInjectorKit(os.Getenv)
		require.NoError(t, kitErr)
		// baseURL points at a server that would FAIL any opencode-shaped
		// probe (the pi bridge 404s GET /provider): the pi kit must not
		// touch it.
		var probed bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			probed = true
			http.NotFound(w, r)
		}))
		defer srv.Close()
		models, err := kit.FetchFreeModels(ctx, srv.URL, "pw")
		require.NoError(t, err)
		require.Len(t, models, 1)
		assert.Equal(t, "glm-5-free", models[0].ID)
		assert.False(t, probed, "the pi kit must never dial the opencode HTTP probe")

		// Auth update + bypass are no-ops on the pi arm.
		require.NoError(t, kit.UpdateAuth(filepath.Join(dir, "auth.json")))
		assert.NoFileExists(t, filepath.Join(dir, "auth.json"),
			"the pi auth update must not write an opencode auth.json")
		skip, reason := kit.SkipRelayReport(filepath.Join(dir, "auth.json"))
		assert.False(t, skip)
		assert.Empty(t, reason)
	})
}

// TestNewCredentialStager_HarnessKeyed pins Am. 3a: the pi arm is a
// silent no-op (never the recurring 404 warn-noise the opencode HTTP
// call produced on pi pods); the opencode arm returns a live stager
// (its PUT behavior is pinned by pkg/agent/opencode's own
// StageCredentials tests — the seam-level pin is the ROUTING).
func TestNewCredentialStager_HarnessKeyed(t *testing.T) {
	t.Run("pi arm is a silent no-op", func(t *testing.T) {
		t.Setenv("AGENTD_HARNESS", "pi")
		stage := newCredentialStager(os.Getenv, "pw", nil)
		require.NoError(t, stage(context.Background(), nil))
	})

	t.Run("opencode arm returns a live stager", func(t *testing.T) {
		t.Setenv("AGENTD_HARNESS", "")
		stage := newCredentialStager(os.Getenv, "pw", nil)
		require.NotNil(t, stage, "absent AGENTD_HARNESS = the opencode arm")
	})
}

// --- provider interchange entries (#2193) ---------------------------------
//
// The Providers seam carries agent-neutral entries; the interchange
// VIEW — which staged credentials the arm's writer receives — is
// harness-keyed at providerInterchangeEntries, the ONE selection point
// the harness-keyed formatter used to occupy.

// stagedProviderSet is the three-shape staged fixture: a custom
// endpoint with a declared model list (incl. the image-input tri-state)
// and a default model, a first-party credential, and an
// auth-store-delivered zen credential.
func stagedProviderSet() []sec.LLMProviderData {
	attachment := true
	return []sec.LLMProviderData{
		{
			Kind: "openai_compatible", Slug: "acme", APIKey: "sk-acme", BaseURL: "https://api.acme.test/v1",
			Models: []sec.LLMModelConfig{
				{ID: "acme-large", Label: "Acme Large", ContextLimit: 200000, OutputLimit: 32000},
				{ID: "acme-vision", Label: "Acme Vision", Attachment: &attachment},
			},
			Default: "acme/acme-large",
		},
		{Kind: "anthropic", Slug: "anthropic", APIKey: "sk-ant"},
		{Kind: "opencode", Slug: "opencode", APIKey: "sk-zen"},
	}
}

func TestProviderInterchangeEntries_HarnessKeyedViews(t *testing.T) {
	staged := stagedProviderSet()

	t.Run("pi view carries the full set (zen included)", func(t *testing.T) {
		t.Setenv("AGENTD_HARNESS", "pi")
		entries, err := providerInterchangeEntries(staged, os.Getenv)
		require.NoError(t, err)
		require.Len(t, entries, 3, "the pi writer delivers first-party keys through the entries — zen rides along")
		assert.Equal(t, "opencode", entries[2].ID)
		assert.Equal(t, "sk-zen", entries[2].APIKey)
	})

	t.Run("opencode view drops the auth-store-delivered zen credential", func(t *testing.T) {
		t.Setenv("AGENTD_HARNESS", "")
		entries, err := providerInterchangeEntries(staged, os.Getenv)
		require.NoError(t, err)
		require.Len(t, entries, 2)
		for _, e := range entries {
			assert.NotEqual(t, "opencode", e.ID, "zen credentials reach opencode via the auth-store merge, never the provider map")
		}
		// Field-mapping pins: the staged vocabulary becomes the seam's.
		acme := entries[0]
		assert.Equal(t, "acme", acme.ID)
		assert.Equal(t, "sk-acme", acme.APIKey)
		assert.Equal(t, "https://api.acme.test/v1", acme.BaseURL)
		require.Len(t, acme.Models, 2)
		assert.Equal(t, "acme-large", acme.Models[0].ID)
		assert.Equal(t, "Acme Large", acme.Models[0].Name)
		assert.Equal(t, 200000, acme.Models[0].ContextLimit)
		assert.Equal(t, 32000, acme.Models[0].OutputLimit)
		require.NotNil(t, acme.Models[1].Attachment, "the attachment tri-state rides per model")
		assert.True(t, *acme.Models[1].Attachment)
	})

	t.Run("default first-wins over the KEPT entries only", func(t *testing.T) {
		t.Setenv("AGENTD_HARNESS", "")
		// A zen credential declaring a default FIRST: the opencode view
		// drops it, so a kept provider's default wins.
		zenFirst := append([]sec.LLMProviderData{{
			Kind: "opencode", Slug: "opencode", APIKey: "sk-zen", Default: "opencode/glm-5",
		}}, stagedProviderSet()...)
		entries, ocErr := providerInterchangeEntries(zenFirst, os.Getenv)
		require.NoError(t, ocErr)
		assert.Equal(t, "acme/acme-large", firstDefaultModel(entries),
			"a skipped zen credential's declared default cannot win")

		t.Setenv("AGENTD_HARNESS", "pi")
		piEntries, piErr := providerInterchangeEntries(zenFirst, os.Getenv)
		require.NoError(t, piErr)
		assert.Equal(t, "opencode/glm-5", firstDefaultModel(piEntries),
			"the pi view keeps the zen entry — its declared default wins first-wins")
	})
}

// TestProviderEntriesFromStaged_IRSAFieldsPassThrough pins that
// providerEntriesFromStaged (the one harness-agnostic conversion both
// the opencode and pi views call) carries IsIRSABacked and Region
// straight through from the staged LLMProviderData onto the seam's
// agent.ProviderEntry, for both harness views — since the conversion
// itself does not branch on IsIRSABacked (bedrock-irsa-design-sketch.md
// §5.4: the IRSA fact is a credential-shape concern, not a harness-
// selection concern).
func TestProviderEntriesFromStaged_IRSAFieldsPassThrough(t *testing.T) {
	staged := []sec.LLMProviderData{
		{
			Kind: "bedrock", Slug: "amazon-bedrock", IsIRSABacked: true, Region: "us-west-2",
			Models: []sec.LLMModelConfig{{ID: "us.anthropic.claude-sonnet-4-6"}},
		},
	}
	for _, harness := range []string{"", "pi"} {
		t.Run("harness="+harness, func(t *testing.T) {
			t.Setenv("AGENTD_HARNESS", harness)
			entries, err := providerInterchangeEntries(staged, os.Getenv)
			require.NoError(t, err)
			require.Len(t, entries, 1)
			assert.True(t, entries[0].IsIRSABacked)
			assert.Equal(t, "us-west-2", entries[0].Region)
			assert.Empty(t, entries[0].APIKey)
			assert.Empty(t, entries[0].BaseURL)
		})
	}
}

func TestProviderInterchangeEntries_NilVsEmptyContract(t *testing.T) {
	t.Run("nothing staged: nil on both arms (the no-op)", func(t *testing.T) {
		for _, harness := range []string{"", "pi"} {
			t.Run("harness="+harness, func(t *testing.T) {
				t.Setenv("AGENTD_HARNESS", harness)
				nilEntries, nilErr := providerInterchangeEntries(nil, os.Getenv)
				require.NoError(t, nilErr)
				assert.Nil(t, nilEntries)
				emptyEntries, emptyErr := providerInterchangeEntries([]sec.LLMProviderData{}, os.Getenv)
				require.NoError(t, emptyErr)
				assert.Nil(t, emptyEntries)
			})
		}
	})

	t.Run("all-zen staged: opencode gets the EMPTY clear payload, pi the entries", func(t *testing.T) {
		allZen := []sec.LLMProviderData{{Kind: "opencode", Slug: "opencode", APIKey: "sk-zen"}}
		t.Setenv("AGENTD_HARNESS", "")
		entries, ocErr := providerInterchangeEntries(allZen, os.Getenv)
		require.NoError(t, ocErr)
		require.NotNil(t, entries, "staged-but-all-filtered is the CLEAR payload (non-nil empty), never the nil no-op")
		assert.Empty(t, entries)

		t.Setenv("AGENTD_HARNESS", "pi")
		piEntries, piErr := providerInterchangeEntries(allZen, os.Getenv)
		require.NoError(t, piErr)
		require.Len(t, piEntries, 1, "pi has no zen-skip — the paying user's key rides the writer")
	})
}

// TestConfigLandedReport_Surface pins the Am. 3b statusz derivation:
// a writer implementing agent.ConfigLandedReporter renders its state;
// one that does not reports unknown, never unhealthy.
func TestConfigLandedReport_Surface(t *testing.T) {
	t.Run("reporting writer", func(t *testing.T) {
		w := pi.NewConfigWriter(t.TempDir())
		rep := configLandedReport(w, "pi")
		require.NotNil(t, rep)
		assert.Equal(t, "pi", rep.Harness)
		assert.False(t, rep.Landed, "no render yet — nothing to certify")
		assert.NotEmpty(t, rep.Reason)
	})
	t.Run("non-reporting writer", func(t *testing.T) {
		rep := configLandedReport(nonReportingWriter{}, "opencode")
		require.NotNil(t, rep)
		assert.False(t, rep.Landed)
		assert.Equal(t, "opencode", rep.Harness)
		assert.Contains(t, rep.Reason, "no landed state")
	})
}

type nonReportingWriter struct{}

func (nonReportingWriter) Apply(agent.AgentConfigInput) (bool, error) { return false, nil }
func (nonReportingWriter) HasRelay() bool                             { return false }

// TestApplySecretsBatch_PiStageCredentialsNoop pins the Am. 3a wiring
// end-to-end at the pipeline level: with a pi stager, a batch carrying
// llm-provider entries stages via the writer (no HTTP dial, no warn).
func TestApplySecretsBatch_PiStageCredentialsNoop(t *testing.T) {
	agentDir := t.TempDir()
	from := piMaterializeFixture(t, agentDir)
	bf, err := agentdsecrets.LoadBatchFile(from)
	require.NoError(t, err)

	cfg := loadMaterializeConfig()
	w := pi.NewConfigWriter(agentDir, pi.WithAdminPromptPath(effectiveAdminPromptPath()))

	outcome, aErr := applySecretsBatch(context.Background(), cfg, applySecretsDeps{
		AgentConfigWriter: w,
		// The pi arm of the credential stager (the seam
		// wireHTTPServers installs on pi pods).
		StageCredentials: newCredentialStager(os.Getenv, "pw", nil),
		// A non-empty password proves the skip comes from the pi ARM,
		// not from a missing batch entry (the batch carries one
		// llm-provider, pinned by the fixture).
		OpencodePassword: "pw",
	}, bf.Secrets, bf.Revision)
	require.Nil(t, aErr, "pi apply must succeed")
	require.NotNil(t, outcome.result)

	// The writer landed the provider set where pi reads it.
	raw, err := os.ReadFile(filepath.Join(agentDir, "models.json"))
	require.NoError(t, err)
	assert.Contains(t, string(raw), "thekaocloud", "the pi writer carries the staged providers")
}

// TestPiStatusz_ConfigLandedBlock pins the Am. 3b statusz surface
// end-to-end: the pi statusz handler renders the
// config:landed-where-read block off the runtime writer, and a torn
// render is visible there (the operator's detection surface).
func TestPiStatusz_ConfigLandedBlock(t *testing.T) {
	agentDir := t.TempDir()
	w := pi.NewConfigWriter(agentDir)
	model := agent.ModelSelection("acme/acme-large")
	_, err := w.Apply(agent.AgentConfigInput{
		Providers:   &agent.AgentProvidersChange{Providers: agentShapedConfigEntries()},
		Model:       &model,
		AdminPrompt: &agent.AdminPromptChange{Text: "platform prompt"},
	})
	require.NoError(t, err)

	store := &harnessStatusStore{}
	store.store(harnessStatusSnapshot{AgentVersion: "1.7.0"})
	deps := serverDeps{
		harnessStatus:     store,
		healthCache:       newHealthzCache(),
		startedAt:         time.Now(),
		agentConfigWriter: w,
	}
	h := buildPiStatuszHandler(deps, func() *agentd.ConfigLandedReport {
		return configLandedReport(w, "pi")
	}, nil)

	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, "/v1/statusz", nil))
	require.Equal(t, http.StatusOK, rec.Code)

	var resp struct {
		AgentType    string                     `json:"agent_type"`
		ConfigLanded *agentd.ConfigLandedReport `json:"config_landed"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Equal(t, "pi", resp.AgentType)
	require.NotNil(t, resp.ConfigLanded, "the landed block must render")
	assert.True(t, resp.ConfigLanded.Landed)
	assert.Equal(t, "pi", resp.ConfigLanded.Harness)
	assert.Equal(t, agentDir, resp.ConfigLanded.Location)

	// Tear it: the block flips, naming the torn file (the detection
	// surface — Am. 3b's "a torn-revision config must be detectable").
	require.NoError(t, os.WriteFile(filepath.Join(agentDir, "settings.json"),
		[]byte(`{"defaultModel":"stale"}`), 0o640))
	rec = httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, "/v1/statusz", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	resp.ConfigLanded = nil
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.NotNil(t, resp.ConfigLanded)
	assert.False(t, resp.ConfigLanded.Landed)
	assert.Equal(t, []string{"settings.json"}, resp.ConfigLanded.Torn)
}

// agentShapedConfigEntries renders a minimal neutral provider entry
// set (the seam's carrier since #2193 — the pi writer renders its own
// format from these; no sibling arm's output is parsed).
func agentShapedConfigEntries() []agent.ProviderEntry {
	return []agent.ProviderEntry{{
		ID:      "acme",
		APIKey:  "sk-acme",
		BaseURL: "https://acme.example/v1",
		Models:  []agent.ProviderModelEntry{{ID: "acme-large", Name: "Acme Large", ContextLimit: 200000, OutputLimit: 64000}},
	}}
}

// TestStatuszOpencode_ConfigLandedBlock pins the opencode branch of
// the Am. 3b surface: the deep-introspection statusz renders the
// landed block off the runtime writer (present+parseable = landed).
func TestStatuszOpencode_ConfigLandedBlock(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agent-config.json")
	w := opencode.NewConfigWriter(path)
	_, err := w.Apply(agent.AgentConfigInput{})
	require.NoError(t, err)

	opencodeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/global/health":
			_ = json.NewEncoder(w).Encode(map[string]any{"healthy": true, "version": "2.0.0"})
		case "/provider":
			_ = json.NewEncoder(w).Encode(map[string]any{"connected": []string{"opencode"}})
		case "/config/providers":
			_ = json.NewEncoder(w).Encode(map[string]any{"providers": []any{}})
		default:
			_ = json.NewEncoder(w).Encode([]any{})
		}
	}))
	defer opencodeSrv.Close()
	client, cache, tracker := newStatuszTestFixture(t, opencodeSrv)

	handler := buildStatuszHandler(client, cache, tracker, nil, newMemoryPressureMonitor(),
		time.Now(), "", defaultSysMetrics(), nil, nil, nil, nil,
		func() *agentd.ConfigLandedReport { return configLandedReport(w, "opencode") }, nil)

	rec := httptest.NewRecorder()
	handler(rec, httptest.NewRequest(http.MethodGet, "/v1/statusz", nil))
	require.Equal(t, http.StatusOK, rec.Code)

	var resp struct {
		AgentType    string                     `json:"agent_type"`
		ConfigLanded *agentd.ConfigLandedReport `json:"config_landed"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Equal(t, "opencode", resp.AgentType)
	require.NotNil(t, resp.ConfigLanded, "the opencode statusz must carry the landed block")
	assert.True(t, resp.ConfigLanded.Landed)
	assert.Equal(t, path, resp.ConfigLanded.Location)
}

// TestMaterializePi_PersonalOpencodeKeySkipsRelay pins review r1's
// merge-gating finding: a staged personal opencode-zen key
// (kind=opencode, slug=opencode) must produce the SAME boot behavior
// on a pi pod as on an opencode pod — the relay is bypassed (no
// opencode-relay entry in models.json, no needless shared-fleet
// traffic), and the credential itself lands in the pi agent dir's
// auth.json in the exact {"opencode": key} shape the bypass predicate
// (shouldSkipRelay) keys on.
func TestMaterializePi_PersonalOpencodeKeySkipsRelay(t *testing.T) {
	dir := t.TempDir()
	agentDir := t.TempDir()
	from := piMaterializeFixture(t, agentDir)
	// Replace the batch: a personal zen key only (the paying user).
	require.NoError(t, os.WriteFile(from, []byte(`{"entries":[
		{"secretID":"c1","version":1,"type":"llm-provider","name":"opencode",
		 "value":"{\"kind\":\"opencode\",\"slug\":\"opencode\",\"apiKey\":\"sk-personal-zen\"}"}
	]}`), 0o600))
	freeModels := filepath.Join(dir, "free-models.json")
	require.NoError(t, os.WriteFile(freeModels, []byte(`{"models":[
		{"id":"glm-5-free","name":"GLM 5 Free","context_limit":200000,"output_limit":64000}
	]}`), 0o600))
	t.Setenv("LLMSAFESPACES_FREE_MODELS_PATH", freeModels)
	t.Setenv("INFERENCE_RELAY_BASEURL", "https://relay.example.test/v1/secret-path")

	var stderrBuf bytes.Buffer
	code := runMaterializeCommand([]string{"--from", from}, nil, &stderrBuf)
	require.Equal(t, 0, code, "materialize must succeed; stderr=%s", stderrBuf.String())
	require.Contains(t, stderrBuf.String(), "outcome=skipped_personal_key",
		"the bypass outcome is observable: %s", stderrBuf.String())

	// The credential itself lands where pi reads it — the interchange
	// formatter carried the zen credential, the pi writer rendered it.
	var authDoc map[string]struct {
		Type string `json:"type"`
		Key  string `json:"key"`
	}
	raw, err := os.ReadFile(filepath.Join(agentDir, "auth.json"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &authDoc))
	require.Contains(t, authDoc, "opencode", "the zen credential lands in the pi auth.json: %s", raw)
	assert.Equal(t, "sk-personal-zen", authDoc["opencode"].Key)

	// The bypass: no relay entry anywhere in models.json.
	raw, err = os.ReadFile(filepath.Join(agentDir, "models.json"))
	if err == nil {
		assert.NotContains(t, string(raw), "opencode-relay",
			"a paying user's pi pod must not interpose the relay fleet")
	} else {
		assert.True(t, os.IsNotExist(err), "models.json absent is the no-provider bypass state")
	}

	// And the runtime kit's bypass fires on the same signal (the pi
	// auth.json — never the opencode auth-store path).
	t.Setenv("AGENTD_HARNESS", "pi")
	kit, kitErr := newRelayInjectorKit(os.Getenv)
	require.NoError(t, kitErr)
	skip, reason := kit.SkipRelayReport(filepath.Join(dir, "unused-opencode-auth.json"))
	assert.True(t, skip, "the pi kit bypass reads the rendered pi auth.json")
	assert.Contains(t, reason, "personal opencode API key")
}
