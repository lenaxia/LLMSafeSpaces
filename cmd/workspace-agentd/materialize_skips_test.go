// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// materialize_skips_test.go — #2759: a batch entry the materializer
// skips (the headline case: an MCP server named "LiteLLM", outside the
// lowercase validation.ValidateSecretName charset) used to surface only
// in the init-container log. The materialize run now records the skip
// beside the secrets env file and healthz reports it — the structured
// materializeSkips field plus a warning line — so the controller can
// mirror it into the Workspace's SecretsDelivery surface.

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/agentd/secrets"
)

func skipFixture(t *testing.T) (*secrets.Materializer, string) {
	t.Helper()
	dir := t.TempDir()
	paths := secrets.Paths{
		Home:            filepath.Join(dir, "home"),
		SecretsBaseDir:  filepath.Join(dir, "rt", "secrets"),
		SSHDir:          filepath.Join(dir, "rt", "ssh"),
		AgentConfigPath: filepath.Join(dir, "agent-config.json"),
		SecretsEnvPath:  filepath.Join(dir, "secrets-env"),
		GitCredsPath:    filepath.Join(dir, "rt", "git-credentials"),
		StagingDir:      filepath.Join(dir, "staging"),
	}
	require.NoError(t, os.MkdirAll(paths.Home, 0o700))
	return &secrets.Materializer{FS: secrets.RealFS(), Paths: paths}, paths.SecretsEnvPath
}

func TestMaterializeSkips_InvalidMCPNameRecordedAndServedOnHealthz(t *testing.T) {
	m, envPath := skipFixture(t)
	res, err := m.Materialize([]secrets.Secret{
		{Type: "mcp-server", Name: "LiteLLM", Metadata: map[string]string{"transport": "http", "url": "https://mcp.example.com"}, Plaintext: "{}"},
		{Type: "mcp-server", Name: "litellm", Metadata: map[string]string{"transport": "http", "url": "https://mcp.example.com"}, Plaintext: "{}"},
	})
	require.NoError(t, err)
	_, skipped, _ := res.Counts()
	require.Equal(t, 1, skipped, "the mixed-case name is skipped by the materializer")

	marker := materializeSkipsPath(envPath)
	var stderr bytes.Buffer
	recordMaterializeSkips(marker, res, &stderr)
	assert.Empty(t, stderr.String())

	skips := readMaterializeSkips(marker)
	require.Len(t, skips, 1, "only the non-materialized entry is recorded")
	assert.Equal(t, "mcp-server", skips[0].Type)
	assert.Equal(t, "LiteLLM", skips[0].Name)
	assert.Equal(t, "skipped", skips[0].Outcome)
	assert.Contains(t, skips[0].Reason, "lowercase")

	t.Setenv("LLMSAFESPACES_SECRETS_ENV_PATH", envPath)
	rec := httptest.NewRecorder()
	healthzHandler(time.Now(), "", nil, nil, nil, nil, nil, nil, nil)(rec, httptest.NewRequest(http.MethodGet, "/v1/healthz", nil))
	var body agentd.HealthzResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.True(t, body.Healthy, "a skip is observability, never a liveness failure")
	require.Len(t, body.MaterializeSkips, 1)
	assert.Equal(t, "LiteLLM", body.MaterializeSkips[0].Name)
	var warned bool
	for _, w := range body.Warnings {
		if strings.Contains(w, "mcp-server/LiteLLM skipped") && strings.Contains(w, "lowercase") {
			warned = true
		}
	}
	assert.True(t, warned, "the skip renders a warning line: %v", body.Warnings)

	// Current-state semantics: a clean materialize clears the marker
	// (and so the healthz field).
	clean, err := m.Materialize([]secrets.Secret{
		{Type: "mcp-server", Name: "litellm", Metadata: map[string]string{"transport": "http", "url": "https://mcp.example.com"}, Plaintext: "{}"},
	})
	require.NoError(t, err)
	recordMaterializeSkips(marker, clean, &stderr)
	_, statErr := os.Stat(marker)
	assert.True(t, os.IsNotExist(statErr), "a clean materialize removes the marker")
	rec = httptest.NewRecorder()
	healthzHandler(time.Now(), "", nil, nil, nil, nil, nil, nil, nil)(rec, httptest.NewRequest(http.MethodGet, "/v1/healthz", nil))
	body = agentd.HealthzResponse{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Empty(t, body.MaterializeSkips)
}

// TestMaterializeSkips_BootMaterializeWritesMarker: the materialize
// subcommand (the init-container boot path — where the #2759 skip was
// pod-log-only) records the skip where healthz reads it.
func TestMaterializeSkips_BootMaterializeWritesMarker(t *testing.T) {
	code, dir := runMaterializeWithEnvelope(t, `[`+
		`{"type":"mcp-server","name":"LiteLLM","metadata":{"transport":"http","url":"https://mcp.example.com"},"plaintext":"{}"},`+
		`{"type":"env-secret","name":"db","metadata":{"var_name":"DB"},"plaintext":"v1"}]`)
	require.Equal(t, 0, code, "a skip never fails the boot")

	skips := readMaterializeSkips(materializeSkipsPath(filepath.Join(dir, "secrets-env")))
	require.Len(t, skips, 1)
	assert.Equal(t, "mcp-server", skips[0].Type)
	assert.Equal(t, "LiteLLM", skips[0].Name)
	assert.Equal(t, "skipped", skips[0].Outcome)
}

func TestMaterializeSkips_Bounded(t *testing.T) {
	res := &secrets.MaterializeResult{}
	for i := 0; i < maxMaterializeSkips+5; i++ {
		res.Results = append(res.Results, secrets.SecretResult{Type: "env-secret", Name: "x", Outcome: secrets.OutcomeSkipped, Reason: strings.Repeat("r", 1000)})
	}
	res.Results = append(res.Results, secrets.SecretResult{Type: "env-secret", Name: "ok", Outcome: secrets.OutcomeMaterialized})
	skips := materializeSkipsFrom(res)
	require.Len(t, skips, maxMaterializeSkips)
	assert.Len(t, []rune(skips[0].Reason), maxMaterializeSkipReason)
}

func TestMaterializeSkips_AbsentOrCorruptMarkerIsNoEvidence(t *testing.T) {
	dir := t.TempDir()
	assert.Nil(t, readMaterializeSkips(filepath.Join(dir, "absent")))
	bad := filepath.Join(dir, "bad")
	require.NoError(t, os.WriteFile(bad, []byte("{not json"), 0o600))
	assert.Nil(t, readMaterializeSkips(bad))
}

// TestApplyBatch_RecordsMaterializeSkips: the reload path
// (applySecretsBatch — the resync pull's pipeline) records the skip set
// where healthz reads it, and a later clean apply clears it.
func TestApplyBatch_RecordsMaterializeSkips(t *testing.T) {
	dir := t.TempDir()
	agentCfgPath := filepath.Join(dir, "agent-config.json")
	cfg := materializeConfig{
		secretsBaseDir:  filepath.Join(dir, "secrets"),
		sshDir:          filepath.Join(dir, ".ssh"),
		agentConfigPath: agentCfgPath,
		secretsEnvPath:  filepath.Join(dir, "env"),
		gitCredsPath:    filepath.Join(dir, ".git-credentials"),
		home:            dir,
	}
	deps := applySecretsDeps{OpencodePassword: "test-pw", AgentConfigWriter: opencode.NewConfigWriter(agentCfgPath)}
	apply := func(body string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/v1/apply-batch", strings.NewReader(body))
		req.Header.Set("Authorization", "Basic "+basicAuth("test-pw"))
		rec := httptest.NewRecorder()
		applyBatchHandler(cfg, deps)(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, "body=%s", rec.Body.String())
	}
	marker := materializeSkipsPath(cfg.secretsEnvPath)

	apply(`[{"type":"mcp-server","name":"LiteLLM","metadata":{"transport":"http","url":"https://mcp.example.com"},"plaintext":"{}"},` +
		`{"type":"env-secret","name":"db","metadata":{"var_name":"DB"},"plaintext":"v1"}]`)
	skips := readMaterializeSkips(marker)
	require.Len(t, skips, 1, "the reload apply records the skipped entry")
	assert.Equal(t, "mcp-server", skips[0].Type)
	assert.Equal(t, "LiteLLM", skips[0].Name)
	assert.Equal(t, "skipped", skips[0].Outcome)
	assert.Contains(t, skips[0].Reason, "lowercase")

	apply(`[{"type":"mcp-server","name":"litellm","metadata":{"transport":"http","url":"https://mcp.example.com"},"plaintext":"{}"}]`)
	assert.Nil(t, readMaterializeSkips(marker), "a clean apply clears the record")
	_, statErr := os.Stat(marker)
	assert.True(t, os.IsNotExist(statErr))
}
