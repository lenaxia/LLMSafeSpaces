// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// seam_routing_test.go — the statusz seam-routing block's born-red
// pins (#2192, epic #2164 Am. 10 — the pi-epic audit's headline gap):
//
//   - BOTH harness wirings render a fully-routed block (a false
//     baseline would fail the nightly e2e forever);
//   - every leg flips INDEPENDENTLY when its own seam regresses —
//     the block is the e2e's gate, so a leg stuck green would
//     silently un-gate the nightly (each regression shape below is
//     the documented failure class of that seam's #2164 incident);
//   - BOTH statusz branches (pi store-rendered, opencode
//     deep-introspection) carry the block in their JSON.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
	opencode "github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// seamShapedProviders is the seam block's neutral provider set — the
// #2193-shape twin of the opencode-formatted JSON bytes this suite
// used before the refactor (acme: custom endpoint with a model list;
// the model-source legs resolve "acme/acme-large" against it).
func seamShapedProviders() []agent.ProviderEntry {
	return []agent.ProviderEntry{
		{
			ID:      "acme",
			APIKey:  "sk-acme",
			BaseURL: "https://acme.example/v1",
			Models: []agent.ProviderModelEntry{
				{ID: "acme-large", Name: "Acme Large", ContextLimit: 200000, OutputLimit: 64000},
			},
		},
	}
}

// seamTestPiWriter builds the runtime pi writer over a temp agent dir
// with the model source applied (the boot chain's landed shape).
func seamTestPiWriter(t *testing.T, model string) *pi.ConfigWriter {
	t.Helper()
	w := pi.NewConfigWriter(t.TempDir())
	in := agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{Providers: seamShapedProviders()},
	}
	if model != "" {
		m := agent.ModelSelection(model)
		in.Model = &m
	}
	_, err := w.Apply(in)
	require.NoError(t, err)
	return w
}

// seamTestAuthority builds a minimal REAL authority (the mount the
// authority leg certifies — never a fake boolean).
func seamTestAuthority(t *testing.T) *sessionstate.Authority {
	t.Helper()
	a, err := sessionstate.New(sessionstate.Config{
		PlatformDir: t.TempDir(),
		Parser:      &opencode.ABITranslator{},
		Passwords:   []string{"pw"},
		FastCursor:  true,
	})
	require.NoError(t, err)
	return a
}

// assertBlockRouted asserts the block's AND-gate: every leg routed,
// Routed true, harness as reported.
func assertBlockRouted(t *testing.T, r *agentd.SeamRoutingReport, harness string) {
	t.Helper()
	require.NotNil(t, r)
	assert.Equal(t, harness, r.Harness)
	assert.True(t, r.Authority.Routed, "authority leg: %s", r.Authority.Detail)
	assert.True(t, r.Models.Routed, "models leg: %s", r.Models.Detail)
	assert.True(t, r.Config.Routed, "config leg: %s", r.Config.Detail)
	assert.True(t, r.MCP.Routed, "mcp leg: %s", r.MCP.Detail)
	assert.True(t, r.Reload.Routed, "reload leg: %s", r.Reload.Detail)
	assert.True(t, r.Routed, "the block's AND-gate must be green when every leg is")
}

// TestSeamRouting_AllLegsRouted_PiWiring — the real pi-shaped facts:
// runtime pi writer with a resolved model, a mounted authority, the
// reload route wired to the pi arm, the seam client constructed by
// the ONE selection point under AGENTD_HARNESS=pi.
func TestSeamRouting_AllLegsRouted_PiWiring(t *testing.T) {
	t.Setenv("AGENTD_HARNESS", "pi")
	w := seamTestPiWriter(t, "acme/acme-large")
	authority := seamTestAuthority(t)
	recordReloadSeamArm(mustReloadArm(t, "pi"))
	deps := serverDeps{
		harnessName:        "pi",
		agentConfigWriter:  w,
		stateAuthority:     authority,
		ledgerInFlight:     authority.InFlightDeliveries,
		password:           "pw",
		stateAuthorityGate: func(h http.Handler) http.Handler { return h },
	}
	r := buildSeamRoutingReport(deps, configLandedReport(w, "pi"))
	assertBlockRouted(t, r, "pi")
	// The legs carry their seam's evidence, not just booleans.
	assert.Contains(t, r.Models.Detail, "acme/acme-large")
	assert.Contains(t, r.MCP.Detail, "pi")
	assert.Contains(t, r.Reload.Detail, "pi")
}

// TestSeamRouting_AllLegsRouted_OpencodeWiring — the opencode arm of
// the same block (the mixed-fleet default: AGENTD_HARNESS absent,
// opencode writer, Epic-69 authority, opencode reload arm).
func TestSeamRouting_AllLegsRouted_OpencodeWiring(t *testing.T) {
	w := opencode.NewConfigWriter(filepath.Join(t.TempDir(), "agent-config.json"))
	m := agent.ModelSelection("acme/acme-large")
	_, err := w.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{Providers: seamShapedProviders()},
		Model:     &m,
	})
	require.NoError(t, err)
	authority := seamTestAuthority(t)
	recordReloadSeamArm(mustReloadArm(t, ""))
	deps := serverDeps{
		agentConfigWriter: w,
		stateAuthority:    authority,
		password:          "pw",
	}
	r := buildSeamRoutingReport(deps, configLandedReport(w, "opencode"))
	assertBlockRouted(t, r, "opencode")
}

// TestSeamRouting_EachLegFlipsIndependently — THE born-red pin: each
// regression shape below is its seam's documented #2164 failure
// class; exactly one leg flips red per regression (never a
// collateral flip — independence is what makes the block a locator,
// not just an alarm), and the AND-gate follows.
func TestSeamRouting_EachLegFlipsIndependently(t *testing.T) {
	t.Setenv("AGENTD_HARNESS", "pi")
	piWriter := seamTestPiWriter(t, "acme/acme-large")
	modellessWriter := seamTestPiWriter(t, "")
	authority := seamTestAuthority(t)
	landed := configLandedReport(piWriter, "pi")

	type legName struct{ authority, models, config, mcp, reload bool }
	legs := func(r *agentd.SeamRoutingReport) legName {
		return legName{r.Authority.Routed, r.Models.Routed, r.Config.Routed, r.MCP.Routed, r.Reload.Routed}
	}

	t.Run("authority-unmounted (the pre-#2165 pi branch: every ABI op 404'd)", func(t *testing.T) {
		recordReloadSeamArm(mustReloadArm(t, "pi"))
		deps := serverDeps{harnessName: "pi", agentConfigWriter: piWriter, password: "pw"}
		r := buildSeamRoutingReport(deps, landed)
		assert.Equal(t, legName{false, true, true, true, true}, legs(r), "exactly the authority leg flips: %+v", r)
		assert.False(t, r.Routed)
	})

	t.Run("models-unrouted (the opencode-shaped boot write: model:unknown)", func(t *testing.T) {
		recordReloadSeamArm(mustReloadArm(t, "pi"))
		deps := serverDeps{harnessName: "pi", agentConfigWriter: modellessWriter, stateAuthority: authority, password: "pw"}
		r := buildSeamRoutingReport(deps, configLandedReport(modellessWriter, "pi"))
		assert.Equal(t, legName{true, false, true, true, true}, legs(r), "exactly the models leg flips: %+v", r)
		assert.False(t, r.Routed)
	})

	t.Run("config-torn (the restart-between-writes tear)", func(t *testing.T) {
		recordReloadSeamArm(mustReloadArm(t, "pi"))
		deps := serverDeps{harnessName: "pi", agentConfigWriter: piWriter, stateAuthority: authority, password: "pw"}
		torn := &agentd.ConfigLandedReport{Harness: "pi", Torn: []string{"settings.json"}}
		r := buildSeamRoutingReport(deps, torn)
		assert.Equal(t, legName{true, true, false, true, true}, legs(r), "exactly the config leg flips: %+v", r)
		assert.False(t, r.Routed)
	})

	t.Run("mcp-seam-wrong-arm (the opencode loopback against the pi bridge: every call 404'd)", func(t *testing.T) {
		// The pre-#2175 shape, driven at the leg: the opencode arm
		// constructed where a pi pod's seam must select the pi arm.
		wrongArm := opencode.NewLoopbackClient("http://127.0.0.1:4096", "pw")
		leg := mcpSeamLeg(wrongArm, "pi")
		assert.False(t, leg.Routed)
		assert.Contains(t, leg.Detail, "opencode")
		assert.Contains(t, leg.Detail, "pi")
		// And the pi arm through the ONE selection point stays green.
		recordReloadSeamArm(mustReloadArm(t, "pi"))
		deps := serverDeps{harnessName: "pi", agentConfigWriter: piWriter, stateAuthority: authority, password: "pw"}
		r := buildSeamRoutingReport(deps, landed)
		assert.True(t, r.MCP.Routed)
	})

	t.Run("reload-seam-wrong-arm (the hardcoded key: the wrong-harness dispose probe)", func(t *testing.T) {
		// A pi pod whose reload route was wired with the opencode
		// key — the pre-#2174 shape the leg must name.
		wrong := reloadSeamLeg(mustReloadArm(t, ""), "pi")
		assert.False(t, wrong.Routed)
		assert.Contains(t, wrong.Detail, "opencode")
		// And the unwired route (arm never recorded) is red too.
		unwired := reloadSeamLeg("", "pi")
		assert.False(t, unwired.Routed)
		// The report-level flip: same deps, only the recorded arm
		// regressed — exactly the reload leg goes red.
		recordReloadSeamArm(mustReloadArm(t, ""))
		deps := serverDeps{harnessName: "pi", agentConfigWriter: piWriter, stateAuthority: authority, password: "pw"}
		r := buildSeamRoutingReport(deps, landed)
		assert.Equal(t, legName{true, true, true, true, false}, legs(r), "exactly the reload leg flips: %+v", r)
		assert.False(t, r.Routed)
	})
}

// TestStatuszRendersSeamRoutingBlock_PiBranch — the pi statusz branch
// (store-rendered) carries the block in its JSON.
func TestStatuszRendersSeamRoutingBlock_PiBranch(t *testing.T) {
	t.Setenv("AGENTD_HARNESS", "pi")
	w := seamTestPiWriter(t, "acme/acme-large")
	recordReloadSeamArm(mustReloadArm(t, "pi"))
	store := &harnessStatusStore{}
	store.store(harnessStatusSnapshot{AgentVersion: "1.7.0"})
	deps := serverDeps{
		harnessStatus:     store,
		healthCache:       newHealthzCache(),
		startedAt:         time.Now(),
		harnessName:       "pi",
		agentConfigWriter: w,
		stateAuthority:    seamTestAuthority(t),
		password:          "pw",
	}
	h := buildPiStatuszHandler(deps,
		func() *agentd.ConfigLandedReport { return configLandedReport(w, "pi") },
		func() *agentd.SeamRoutingReport { return buildSeamRoutingReport(deps, configLandedReport(w, "pi")) })

	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, "/v1/statusz", nil))
	require.Equal(t, http.StatusOK, rec.Code)

	var resp struct {
		AgentType   string                    `json:"agent_type"`
		SeamRouting *agentd.SeamRoutingReport `json:"seam_routing"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Equal(t, "pi", resp.AgentType)
	assertBlockRouted(t, resp.SeamRouting, "pi")
}

// TestStatuszRendersSeamRoutingBlock_OpencodeBranch — the opencode
// statusz branch (deep introspection) carries the block in its JSON.
func TestStatuszRendersSeamRoutingBlock_OpencodeBranch(t *testing.T) {
	opencodeSrv := newOpenCodeTestServer()
	t.Cleanup(opencodeSrv.Close)
	client, cache, tracker := newStatuszTestFixture(t, opencodeSrv)

	w := opencode.NewConfigWriter(filepath.Join(t.TempDir(), "agent-config.json"))
	m := agent.ModelSelection("acme/acme-large")
	_, err := w.Apply(agent.AgentConfigInput{
		Providers: &agent.AgentProvidersChange{Providers: seamShapedProviders()},
		Model:     &m,
	})
	require.NoError(t, err)
	recordReloadSeamArm(mustReloadArm(t, ""))
	authority := seamTestAuthority(t)

	deps := serverDeps{agentConfigWriter: w, stateAuthority: authority, password: "pw"}
	handler := buildStatuszHandler(client, cache, tracker, nil, newMemoryPressureMonitor(),
		time.Now(), "", defaultSysMetrics(), nil, nil, nil, nil,
		func() *agentd.ConfigLandedReport { return configLandedReport(w, "opencode") },
		func() *agentd.SeamRoutingReport {
			return buildSeamRoutingReport(deps, configLandedReport(w, "opencode"))
		})

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/statusz", nil))
	require.Equal(t, http.StatusOK, rec.Code)

	var resp struct {
		AgentType   string                    `json:"agent_type"`
		SeamRouting *agentd.SeamRoutingReport `json:"seam_routing"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Equal(t, "opencode", resp.AgentType)
	assertBlockRouted(t, resp.SeamRouting, "opencode")
}

// mustReloadArm is the test seam for reloadArmFor's two-value shape:
// the wiring pins exercise known harness keys, where resolution
// cannot fail.
func mustReloadArm(t *testing.T, harness string) string {
	t.Helper()
	arm, err := reloadArmFor(harness)
	if err != nil {
		t.Fatalf("reloadArmFor(%q): %v", harness, err)
	}
	return arm
}
