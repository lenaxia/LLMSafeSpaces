// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package chart_test

// S8 (settings audit F23, 05 §4 X9/X10, §6 #2-#4, #7, #9): deploy-config
// hygiene pins.
//   - one value (controller.workspaceEventbusAddr / PasswordSecret) arms
//     BOTH halves of the workspace event bus — controller flag AND the API
//     env (the TALOS half-arm is no longer expressible);
//   - board.presenceV2=false reaches workspace pods via the controller;
//   - the delivery-regime flags are first-class chart values;
//   - the chart defaults both live deploys override are fixed, and the
//     dead keys are gone.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"
)

// apiEnvEntries returns the api container's raw env entries keyed by name
// (secretKeyRef entries included — apiEnv flattens those to "").
func apiEnvEntries(t *testing.T, docs []map[string]any) map[string]map[string]any {
	t.Helper()
	c := containerByName(apiDeploymentDoc(t, docs), "api")
	require.NotNil(t, c, "api container not rendered")
	out := map[string]map[string]any{}
	envs, _ := c["env"].([]any)
	for _, e := range envs {
		m, _ := e.(map[string]any)
		if n, _ := m["name"].(string); n != "" {
			_, dup := out[n]
			require.False(t, dup, "duplicate api env %q (strategic-merge upgrades choke on duplicate merge keys)", n)
			out[n] = m
		}
	}
	return out
}

func secretRef(t *testing.T, e map[string]any) (string, string) {
	t.Helper()
	vf, _ := e["valueFrom"].(map[string]any)
	require.NotNil(t, vf, "expected a valueFrom secretKeyRef, got %v", e)
	ref, _ := vf["secretKeyRef"].(map[string]any)
	require.NotNil(t, ref, "expected a secretKeyRef, got %v", vf)
	name, _ := ref["name"].(string)
	key, _ := ref["key"].(string)
	return name, key
}

// --- Event bus: one value arms both halves (X10, §6 #2) ---

func TestEventbus_AddrOnly_ArmsApiHalfToo(t *testing.T) {
	docs := helmTemplate(t, "controller:\n  workspaceEventbusAddr: llmsafespaces-valkey.llmsafespaces.svc.cluster.local:6379\n")
	env := apiEnvEntries(t, docs)
	addr, ok := env["LLMSAFESPACES_BOARD_EVENTBUS_ADDR"]
	require.True(t, ok, "the API half must arm from the SAME value the controller half uses")
	assert.Equal(t, "llmsafespaces-valkey.llmsafespaces.svc.cluster.local:6379", addr["value"])
	_, hasPw := env["LLMSAFESPACES_BOARD_EVENTBUS_PASSWORD"]
	assert.False(t, hasPw, "no password secret configured: no password env (authless Redis)")
	assert.Contains(t, strings.Join(findControllerArgs(t, docs), "\n"),
		"--workspace-eventbus-addr=llmsafespaces-valkey.llmsafespaces.svc.cluster.local:6379")
}

func TestEventbus_AddrAndSecret_ApiPasswordIsSecretKeyRef(t *testing.T) {
	docs := helmTemplate(t, `controller:
  workspaceEventbusAddr: some-redis:6379
  workspaceEventbusPasswordSecret: llmsafespaces-credentials:redis-password
`)
	env := apiEnvEntries(t, docs)
	require.Contains(t, env, "LLMSAFESPACES_BOARD_EVENTBUS_ADDR")
	pw, ok := env["LLMSAFESPACES_BOARD_EVENTBUS_PASSWORD"]
	require.True(t, ok, "the API half must receive the bus password")
	_, plain := pw["value"]
	assert.False(t, plain, "the password must never render as a plain value")
	name, key := secretRef(t, pw)
	assert.Equal(t, "llmsafespaces-credentials", name)
	assert.Equal(t, "redis-password", key)
}

func TestEventbus_DefaultDormant_NoApiEnv(t *testing.T) {
	env := apiEnvEntries(t, helmTemplate(t, ""))
	for name := range env {
		assert.NotContains(t, name, "EVENTBUS", "the bus stays dormant by default on the API half too")
	}
}

func TestEventbus_MalformedSecretRefFailsRender(t *testing.T) {
	err := helmTemplateErr(t, `controller:
  workspaceEventbusAddr: some-redis:6379
  workspaceEventbusPasswordSecret: no-colon-here
`)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "workspaceEventbusPasswordSecret must be NAME:KEY")
}

// --- presenceV2 reaches workspace pods (X9, §6 #4) ---

func TestPresenceV2_FalseRendersControllerFlag(t *testing.T) {
	docs := helmTemplate(t, "board:\n  presenceV2: false\n")
	assert.Contains(t, findControllerArgs(t, docs), "--board-presence-v2=false",
		"board.presenceV2=false must reach the controller, which injects it into every agentd process")
	assert.Equal(t, "false", apiEnv(t, apiDeployment(t, docs))["LLMSAFESPACES_BOARD_PRESENCEV2"],
		"the engine half keeps receiving it")
}

func TestPresenceV2_DefaultRendersNoControllerFlag(t *testing.T) {
	for _, a := range findControllerArgs(t, helmTemplate(t, "")) {
		assert.NotContains(t, a, "--board-presence-v2", "default ON: no flag (the controller default is ON)")
	}
}

// --- #2585: provider deadlines reach the controller (then every agentd) ---

func TestProviderDeadlines_SetValuesRenderControllerFlags(t *testing.T) {
	args := findControllerArgs(t, helmTemplate(t, "controller:\n  providerDeadlines:\n    firstTokenSeconds: 30\n    stallSeconds: 0\n    requestSeconds: 900\n"))
	assert.Contains(t, args, "--provider-first-token-timeout-seconds=30")
	assert.Contains(t, args, "--provider-stall-timeout-seconds=0", "0 (disable) is an explicit value, never dropped")
	assert.Contains(t, args, "--provider-request-timeout-seconds=900")
}

func TestProviderDeadlines_DefaultRendersNoFlags(t *testing.T) {
	for _, a := range findControllerArgs(t, helmTemplate(t, "")) {
		assert.NotContains(t, a, "--provider-", "default: no flag (agentd's shipped defaults apply)")
	}
}

// --- First-class delivery-regime flags (§6 #3) ---

func TestDeliveryRegime_DefaultsOn(t *testing.T) {
	env := apiEnv(t, apiDeployment(t, helmTemplate(t, "")))
	assert.Equal(t, "1", env["OPENCODE_V2_DELIVERY"])
	assert.Equal(t, "1", env["AGENTD_STATE_AUTHORITY"])
}

func TestDeliveryRegime_ExplicitFalseHonored(t *testing.T) {
	env := apiEnv(t, apiDeployment(t, helmTemplate(t, "api:\n  opencodeV2Delivery: false\n  agentdStateAuthority: false\n")))
	assert.Equal(t, "0", env["OPENCODE_V2_DELIVERY"])
	assert.Equal(t, "0", env["AGENTD_STATE_AUTHORITY"])
}

// The API refuses to boot on authority-on/V2-off (ValidateDeliveryFlags);
// the chart refuses to render it.
func TestDeliveryRegime_AuthorityWithoutV2FailsRender(t *testing.T) {
	err := helmTemplateErr(t, "api:\n  opencodeV2Delivery: false\n  agentdStateAuthority: true\n")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "api.agentdStateAuthority requires api.opencodeV2Delivery")
}

// Both live deploys still carry the hand-injected extraEnv block; it must
// not render a duplicate env name (the extraEnv entry wins, as before).
func TestDeliveryRegime_ExtraEnvOverrideNoDuplicate(t *testing.T) {
	docs := helmTemplate(t, `api:
  extraEnv:
    - name: OPENCODE_V2_DELIVERY
      value: "1"
    - name: AGENTD_STATE_AUTHORITY
      value: "1"
`)
	env := apiEnvEntries(t, docs) // fails on duplicates
	assert.Equal(t, "1", env["OPENCODE_V2_DELIVERY"]["value"])
	assert.Equal(t, "1", env["AGENTD_STATE_AUTHORITY"]["value"])
}

// --- Chart defaults (§5.1 / §6 #9) ---

func loadChartValues(t *testing.T) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(chartDir(t), "values.yaml"))
	require.NoError(t, err)
	var v map[string]any
	require.NoError(t, yaml.Unmarshal(raw, &v))
	return v
}

func valueAt(v map[string]any, path ...string) (any, bool) {
	var cur any = v
	for _, p := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = m[p]
		if !ok {
			return nil, false
		}
	}
	return cur, true
}

func TestChartDefaults_FixedPerAudit(t *testing.T) {
	v := loadChartValues(t)
	fe, _ := valueAt(v, "frontend", "enabled")
	assert.Equal(t, true, fe, "frontend.enabled: both deploys enable it")
	mcp, _ := valueAt(v, "mcp", "enabled")
	assert.Equal(t, false, mcp, "mcp.enabled: both deploys disable it (no published image)")
	origins, _ := valueAt(v, "api", "config", "security", "allowedOrigins")
	assert.Equal(t, []any{}, origins, "allowedOrigins: no maintainer domain baked in")
	lim, _ := valueAt(v, "frontend", "tunnelsSidecar", "resources", "limits", "memory")
	assert.Equal(t, "256Mi", lim, "tunnels sidecar: 64Mi OOM-looped on AWS")
}

func TestChartDefaults_DeadKeysRemoved(t *testing.T) {
	v := loadChartValues(t)
	for _, p := range [][]string{{"crds"}, {"kyverno"}, {"mcp", "transport"}, {"inferenceRelayURL"}} {
		_, ok := valueAt(v, p...)
		assert.False(t, ok, "dead key %s must not be in values.yaml", strings.Join(p, "."))
	}
}

func TestAllowedOrigins_FrontendWithoutOriginsFailsRender(t *testing.T) {
	err := helmTemplateErr(t, "api:\n  config:\n    security:\n      allowedOrigins: []\n")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "api.config.security.allowedOrigins")
}

func TestAllowedOrigins_FrontendDisabledRendersWithoutOrigins(t *testing.T) {
	require.NoError(t, helmTemplateErr(t, "frontend:\n  enabled: false\napi:\n  config:\n    security:\n      allowedOrigins: []\n"))
}

func TestAllowedOrigins_SetRendersIntoConfig(t *testing.T) {
	docs := helmTemplate(t, "api:\n  config:\n    security:\n      allowedOrigins:\n        - https://app.example.com\n")
	found := false
	for _, d := range findByKind(docs, "ConfigMap") {
		data, _ := d["data"].(map[string]any)
		if cfg, _ := data["config.yaml"].(string); strings.Contains(cfg, "https://app.example.com") {
			found = true
		}
	}
	assert.True(t, found, "the configured origin must reach the API config")
}

// The env spelling the API reads over config.yaml
// (LLMSAFESPACES_SECURITY_ALLOWEDORIGINS via api.extraEnv) also
// satisfies the gate — an overlay that sets origins that way keeps
// rendering.
func TestAllowedOrigins_EnvSpellingSatisfiesGate(t *testing.T) {
	require.NoError(t, helmTemplateErr(t, `api:
  config:
    security:
      allowedOrigins: []
  extraEnv:
    - name: LLMSAFESPACES_SECURITY_ALLOWEDORIGINS
      value: https://app.example.com
`))
	// An EMPTY env value does not count.
	err := helmTemplateErr(t, `api:
  config:
    security:
      allowedOrigins: []
  extraEnv:
    - name: LLMSAFESPACES_SECURITY_ALLOWEDORIGINS
      value: ""
`)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "api.config.security.allowedOrigins")
}

// helm lint passes on the bundled defaults (the AC's lint leg; `fail`
// gates surface as lint INFO, not errors, exactly as the delivery-pin
// gate does).
func TestChartDefaults_HelmLintPasses(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm not on PATH; skipping chart lint test")
	}
	out, err := exec.Command("helm", "lint", chartDir(t)).CombinedOutput()
	require.NoError(t, err, "helm lint: %s", out)
	assert.Contains(t, string(out), "0 chart(s) failed")
}

// An overlay that already hand-injects the API bus env via extraEnv must
// not render duplicates; its entry wins, as with the regime flags.
func TestEventbus_ExtraEnvOverrideNoDuplicate(t *testing.T) {
	docs := helmTemplate(t, `controller:
  workspaceEventbusAddr: some-redis:6379
  workspaceEventbusPasswordSecret: llmsafespaces-credentials:redis-password
api:
  extraEnv:
    - name: LLMSAFESPACES_BOARD_EVENTBUS_ADDR
      value: other-redis:6379
    - name: LLMSAFESPACES_BOARD_EVENTBUS_PASSWORD
      value: hand-set
`)
	env := apiEnvEntries(t, docs) // fails on duplicates
	assert.Equal(t, "other-redis:6379", env["LLMSAFESPACES_BOARD_EVENTBUS_ADDR"]["value"])
	assert.Equal(t, "hand-set", env["LLMSAFESPACES_BOARD_EVENTBUS_PASSWORD"]["value"])
}
