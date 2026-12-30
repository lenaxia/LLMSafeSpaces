// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	sec "github.com/lenaxia/llmsafespaces/pkg/secrets"
)

// tsk-gilded-harvest-notices: a pi workspace on Bedrock Claude Opus 5.5
// showed a 128k total context. The seeded IRSA credential carried bare
// model IDs, the pi models.json entry rendered no contextWindow, and pi
// defaulted it to 128000.

// A credential seeded before the platform table existed (bare IDs) still
// reaches the harness with the model's declared window.
func TestProviderEntriesFromStaged_IRSABedrockDeclaresWindow(t *testing.T) {
	staged := []sec.LLMProviderData{
		{
			Kind: "bedrock", Slug: "amazon-bedrock", IsIRSABacked: true, Region: "us-west-2",
			Models: []sec.LLMModelConfig{{ID: "global.anthropic.claude-opus-5-5"}, {ID: "us.openai.gpt-6.3-astra"}},
		},
		{
			Kind: "openai_compatible", Slug: "acme", APIKey: "sk", BaseURL: "https://acme.test/v1",
			Models: []sec.LLMModelConfig{{ID: "anthropic.claude-opus-5-5"}},
		},
	}
	entries := providerEntriesFromStaged(staged)
	require.Len(t, entries, 2)

	opus := entries[0].Models[0]
	assert.Equal(t, "Claude Opus 5.5 (Global)", opus.Name)
	assert.Equal(t, 1_000_000, opus.ContextLimit)
	assert.Equal(t, 128_000, opus.OutputLimit)
	require.NotNil(t, opus.Attachment)
	assert.True(t, *opus.Attachment)

	undeclared := entries[0].Models[1]
	assert.Zero(t, undeclared.ContextLimit, "a model the table does not declare stays undeclared — no guessed limit")

	other := entries[1].Models[0]
	assert.Zero(t, other.ContextLimit, "only the IRSA Bedrock credential is enriched; a custom endpoint keeps its own declarations")
	assert.Empty(t, other.Name)
}

// The chain the incident broke, end to end on the pi view: staged IRSA
// credential → interchange entries → pi ConfigWriter → models.json.
func TestPiView_BedrockOpus_ModelsJSONContextWindow(t *testing.T) {
	t.Setenv("AGENTD_HARNESS", "pi")
	staged := []sec.LLMProviderData{{
		Kind: "bedrock", Slug: "amazon-bedrock", IsIRSABacked: true, Region: "us-west-2",
		Models: []sec.LLMModelConfig{{ID: "us.anthropic.claude-opus-5-5"}},
	}}
	entries, err := providerInterchangeEntries(staged, os.Getenv)
	require.NoError(t, err)

	dir := t.TempDir()
	w := pi.NewConfigWriter(dir)
	_, err = w.Apply(agent.AgentConfigInput{Providers: &agent.AgentProvidersChange{Providers: entries}})
	require.NoError(t, err)

	raw, err := os.ReadFile(filepath.Join(dir, "models.json"))
	require.NoError(t, err)
	var doc struct {
		Providers map[string]struct {
			Models []struct {
				ID            string   `json:"id"`
				Name          string   `json:"name"`
				ContextWindow int      `json:"contextWindow"`
				MaxTokens     int      `json:"maxTokens"`
				Input         []string `json:"input"`
			} `json:"models"`
		} `json:"providers"`
	}
	require.NoError(t, json.Unmarshal(raw, &doc))
	models := doc.Providers["amazon-bedrock"].Models
	require.Len(t, models, 1)
	assert.Equal(t, "us.anthropic.claude-opus-5-5", models[0].ID)
	assert.Equal(t, "Claude Opus 5.5 (US)", models[0].Name)
	assert.Equal(t, 1_000_000, models[0].ContextWindow, "pi would default an absent contextWindow to 128000")
	assert.Equal(t, 128_000, models[0].MaxTokens)
	assert.Equal(t, []string{"text", "image"}, models[0].Input)
}

// The UI's total (CR status.contextTotal) is statusz context.TotalTokens,
// which is pi's reported contextWindow — a 1M window must pass through.
func TestPiStateSnapshot_OpusWindowTotalTokens(t *testing.T) {
	agg := newPiStateAggregator()
	now := time.Date(2026, 12, 29, 19, 0, 0, 0, time.UTC)
	s := agg.cell("s-opus")
	s.applyStatePoll(json.RawMessage(`{
		"sessionId":"s-opus","isStreaming":false,
		"model":{"id":"us.anthropic.claude-opus-5-5","provider":"amazon-bedrock","contextWindow":1000000}}`), now)
	s.applyStatsPoll(json.RawMessage(`{
		"tokens":{"input":10,"output":5,"cacheRead":0,"cacheWrite":0},
		"contextUsage":{"tokens":15,"contextWindow":1000000}}`))

	snap := agg.Snapshot(now)
	require.NotNil(t, snap.Context)
	assert.Equal(t, int64(1_000_000), snap.Context.TotalTokens)
	resp := piStatuszResponse(snap, true, now, nil, nil, nil)
	require.NotNil(t, resp.Context)
	assert.Equal(t, int64(1_000_000), resp.Context.TotalTokens)
}

func TestEnsurePiAgentStateLinks(t *testing.T) {
	agentDir, stateDir := t.TempDir(), t.TempDir()
	link := filepath.Join(agentDir, "npm")
	target := filepath.Join(stateDir, "npm")

	t.Run("fresh: links npm onto the state dir", func(t *testing.T) {
		require.NoError(t, ensurePiAgentStateLinks(agentDir, stateDir))
		dest, err := os.Readlink(link)
		require.NoError(t, err)
		assert.Equal(t, target, dest)
		require.NoError(t, os.WriteFile(filepath.Join(link, "package.json"), []byte("{}"), 0o644))
		_, err = os.Stat(filepath.Join(target, "package.json"))
		assert.NoError(t, err, "writes through the link land on the state dir")
	})

	t.Run("idempotent: a correct link is kept with its contents", func(t *testing.T) {
		require.NoError(t, ensurePiAgentStateLinks(agentDir, stateDir))
		_, err := os.Stat(filepath.Join(target, "package.json"))
		assert.NoError(t, err)
	})

	t.Run("a tmpfs install that predates the link is replaced", func(t *testing.T) {
		require.NoError(t, os.Remove(link))
		require.NoError(t, os.MkdirAll(filepath.Join(link, "node_modules"), 0o755))
		require.NoError(t, ensurePiAgentStateLinks(agentDir, stateDir))
		dest, err := os.Readlink(link)
		require.NoError(t, err)
		assert.Equal(t, target, dest)
	})

	t.Run("a stale link is repointed", func(t *testing.T) {
		require.NoError(t, os.Remove(link))
		require.NoError(t, os.Symlink(t.TempDir(), link))
		require.NoError(t, ensurePiAgentStateLinks(agentDir, stateDir))
		dest, err := os.Readlink(link)
		require.NoError(t, err)
		assert.Equal(t, target, dest)
	})

	t.Run("no state dir declared: no relocation", func(t *testing.T) {
		other := t.TempDir()
		require.NoError(t, ensurePiAgentStateLinks(other, ""))
		_, err := os.Lstat(filepath.Join(other, "npm"))
		assert.True(t, errors.Is(err, os.ErrNotExist))
	})
}

func TestPiAgentDirWarning(t *testing.T) {
	const mib = 1 << 20
	full := func(string) (uint64, uint64, error) { return 32 * mib, 32 * mib, nil }
	roomy := func(string) (uint64, uint64, error) { return 2 * mib, 32 * mib, nil }
	broken := func(string) (uint64, uint64, error) { return 0, 0, errors.New("statfs") }

	line := piAgentDirWarning("/pi-agent", full)
	require.NotEmpty(t, line, "a full agent dir must be named, never silent")
	assert.True(t, strings.Contains(line, "/pi-agent") && strings.Contains(line, "100% full"), line)
	assert.Empty(t, piAgentDirWarning("/pi-agent", roomy))
	assert.Empty(t, piAgentDirWarning("/pi-agent", broken))
	assert.Empty(t, piAgentDirWarning("", full))

	used, total, err := piAgentDirUsage(t.TempDir())
	require.NoError(t, err)
	assert.Positive(t, total)
	assert.LessOrEqual(t, used, total)
}

// The fail-loud surface itself: the REAL pi statusz handler probes the
// agent dir the controller declared (LLMSAFESPACES_PI_AGENT_DIR), appends
// the near-full line to Warnings and sets the gauge; below the threshold
// it stays silent.
func TestPiStatusz_AgentDirWarningSurfaces(t *testing.T) {
	agentDir := t.TempDir()
	t.Setenv(piAgentDirEnv, agentDir)
	const mib = 1 << 20

	serve := func(t *testing.T, used uint64) agentd.StatuszResponse {
		t.Helper()
		var probed string
		deps := serverDeps{
			harnessStatus: &harnessStatusStore{},
			healthCache:   newHealthzCache(),
			startedAt:     time.Now(),
			piAgentDirUsage: func(dir string) (uint64, uint64, error) {
				probed = dir
				return used, 32 * mib, nil
			},
		}
		rec := httptest.NewRecorder()
		buildPiStatuszHandler(deps, nil, nil)(rec, httptest.NewRequest(http.MethodGet, "/v1/statusz", nil))
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, agentDir, probed, "the handler probes the declared agent dir")
		var resp agentd.StatuszResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		return resp
	}

	t.Run("full: warning line + gauge", func(t *testing.T) {
		resp := serve(t, 32*mib)
		var line string
		for _, w := range resp.Warnings {
			if strings.Contains(w, "pi agent dir") {
				line = w
			}
		}
		require.NotEmpty(t, line, "a full agent dir must be named on statusz: %v", resp.Warnings)
		assert.Contains(t, line, agentDir)
		assert.Contains(t, line, "100% full")
		assert.InDelta(t, 1.0, testutil.ToFloat64(piAgentDirUsedRatio), 1e-9)
	})

	t.Run("roomy: no warning, gauge tracks", func(t *testing.T) {
		resp := serve(t, 8*mib)
		for _, w := range resp.Warnings {
			assert.NotContains(t, w, "pi agent dir")
		}
		assert.InDelta(t, 0.25, testutil.ToFloat64(piAgentDirUsedRatio), 1e-9)
	})
}
