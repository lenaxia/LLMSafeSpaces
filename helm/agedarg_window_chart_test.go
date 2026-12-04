// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package chart_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAgedArgRecentToolCalls_EnvChartOwnedDefault (#2141): the
// BYO_AGED_ARG_RECENT_TOOL_CALLS env must be CHART-OWNED with default
// "2" on the llm-relay-router Deployment. Born-red on the pre-#2141
// chart: the env was absent entirely (production's out-of-band
// kubectl-set 0 drifted precisely because no chart entry owned the
// name — env lists merge BY NAME, so unowned live entries survive
// every helm apply; owning the name here is what makes the next apply
// overwrite the drift). Also born-red on a default regression: "2",
// never "0" — window 0 starves the model's context of real tool_calls
// emission examples and glm-5.3 pattern-continues the restructure's
// bullet format as fabricated text (the #2133/#2141 stall class).
func TestAgedArgRecentToolCalls_EnvChartOwnedDefault(t *testing.T) {
	docs := helmTemplate(t, "") // default values
	found := false
	for _, d := range findDocs(t, docs, "Deployment") {
		if docName(t, d) != "llm-relay-router" {
			continue
		}
		env := podEnv(t, d)
		v, ok := env["BYO_AGED_ARG_RECENT_TOOL_CALLS"]
		require.True(t, ok,
			"BYO_AGED_ARG_RECENT_TOOL_CALLS must render on the llm-relay-router Deployment — chart ownership is the #2141 env-drift kill")
		assert.Equal(t, "2", v,
			"the chart default is the #2141 validated window 2 (0 = the emission-starvation poison shape, never a default)")
		found = true
	}
	require.True(t, found, "llm-relay-router Deployment must render on default values")
}

// TestAgedArgRecentToolCalls_OverridesRenderExactly (#2141): operator
// overrides render as exact decimal strings — -1 (the documented kill
// switch), 0 (the legacy restructure-everything posture: an explicit
// operator choice, allowed but never default), and a positive window.
// Exact decimals matter: strconv.Atoi on the router side silently
// falls back on unparseable values. Only INTEGRAL numerics pass — see
// GarbageFailsRender for the fractional/truncating class.
func TestAgedArgRecentToolCalls_OverridesRenderExactly(t *testing.T) {
	for _, tc := range []struct {
		name   string
		values string
		want   string
	}{
		{"positive window", "relayOnlyKeyDelivery:\n  enabled: true\n  router:\n    agedArgRecentToolCalls: 4\n", "4"},
		{"kill switch -1", "relayOnlyKeyDelivery:\n  enabled: true\n  router:\n    agedArgRecentToolCalls: -1\n", "-1"},
		{"legacy zero explicit", "relayOnlyKeyDelivery:\n  enabled: true\n  router:\n    agedArgRecentToolCalls: 0\n", "0"},
		{"exponential string coerces", "relayOnlyKeyDelivery:\n  enabled: true\n  router:\n    agedArgRecentToolCalls: \"2e0\"\n", "2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			docs := helmTemplate(t, tc.values)
			for _, d := range findDocs(t, docs, "Deployment") {
				if docName(t, d) != "llm-relay-router" {
					continue
				}
				assert.Equal(t, tc.want, podEnv(t, d)["BYO_AGED_ARG_RECENT_TOOL_CALLS"])
			}
		})
	}
}

// TestAgedArgRecentToolCalls_GarbageFailsRender (#2141, r0 review):
// garbage, below-floor, and TRUNCATING fractional inputs must FAIL the
// render loudly — the fractional class ("0.4", "1e-30", "-0.5", "3.5")
// parses as numeric shape and int64-truncates to 0/3, which would
// silently land the #2141 poison posture (env "0") or a window the
// operator never wrote (r0 finding: validated by live helm renders on
// the first head). A silent value drifts the emission-starvation
// posture with no signal — the exact class the incident taught.
func TestAgedArgRecentToolCalls_GarbageFailsRender(t *testing.T) {
	for _, tc := range []struct {
		name   string
		values string
	}{
		{"garbage string", "relayOnlyKeyDelivery:\n  enabled: true\n  router:\n    agedArgRecentToolCalls: \"abc\"\n"},
		{"below kill switch", "relayOnlyKeyDelivery:\n  enabled: true\n  router:\n    agedArgRecentToolCalls: -2\n"},
		{"fractional truncates to poison zero", "relayOnlyKeyDelivery:\n  enabled: true\n  router:\n    agedArgRecentToolCalls: \"0.4\"\n"},
		{"tiny exponent truncates to zero", "relayOnlyKeyDelivery:\n  enabled: true\n  router:\n    agedArgRecentToolCalls: \"1e-30\"\n"},
		{"negative fractional truncates", "relayOnlyKeyDelivery:\n  enabled: true\n  router:\n    agedArgRecentToolCalls: -0.5\n"},
		{"non-integral decimal truncates", "relayOnlyKeyDelivery:\n  enabled: true\n  router:\n    agedArgRecentToolCalls: \"3.5\"\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Error(t, helmTemplateErr(t, tc.values),
				"render must fail for %s — a silent value would drift the #2141 posture", tc.name)
		})
	}
}
