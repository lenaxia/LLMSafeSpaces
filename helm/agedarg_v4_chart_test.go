// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package chart_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAgedArgV4_EnvChartOwnedDefaults (#2141 v4): the v4 env set
// (render voice, head caps, scrub) must be CHART-OWNED with the fleet
// defaults on the llm-relay-router Deployment — the same drift-kill
// rationale as the window env: unowned out-of-band kubectl entries
// survive every helm apply because env lists merge BY NAME.
func TestAgedArgV4_EnvChartOwnedDefaults(t *testing.T) {
	docs := helmTemplate(t, "") // default values
	found := false
	for _, d := range findDocs(t, docs, "Deployment") {
		if docName(t, d) != "llm-relay-router" {
			continue
		}
		env := podEnv(t, d)
		assert.Equal(t, "user", env["BYO_AGED_ARG_RENDER_VOICE"],
			"voice default is user (legacy bullets reproduce the #2141 fabricated-transcript class)")
		assert.Equal(t, "480", env["BYO_AGED_ARG_RESULT_HEAD_CHARS"])
		assert.Equal(t, "640", env["BYO_AGED_ARG_ARGS_HEAD_CHARS"])
		assert.Equal(t, "true", env["BYO_AGED_ARG_SCRUB_FABRICATED"],
			"the scrub is on by default — it breaks the self-amplification loop")
		found = true
	}
	require.True(t, found, "llm-relay-router Deployment must render on default values")
}

// TestAgedArgV4_OverridesRenderExactly: legal operator overrides
// render as exact strings — every voice, uncapped heads (-1), caps,
// scrub off. Explicit values, never `default`-piped (helm treats 0 as
// falsy; 0 is a legal cap meaning "render the head marker only").
func TestAgedArgV4_OverridesRenderExactly(t *testing.T) {
	for _, tc := range []struct {
		name   string
		values string
		envKey string
		want   string
	}{
		{"voice sentinel", "relayOnlyKeyDelivery:\n  enabled: true\n  router:\n    agedArgRenderVoice: sentinel\n", "BYO_AGED_ARG_RENDER_VOICE", "sentinel"},
		{"voice legacy explicit", "relayOnlyKeyDelivery:\n  enabled: true\n  router:\n    agedArgRenderVoice: legacy\n", "BYO_AGED_ARG_RENDER_VOICE", "legacy"},
		{"head cap 0 is legal", "relayOnlyKeyDelivery:\n  enabled: true\n  router:\n    agedArgResultHeadChars: 0\n", "BYO_AGED_ARG_RESULT_HEAD_CHARS", "0"},
		{"head cap uncapped", "relayOnlyKeyDelivery:\n  enabled: true\n  router:\n    agedArgResultHeadChars: -1\n", "BYO_AGED_ARG_RESULT_HEAD_CHARS", "-1"},
		{"head cap exponential string", "relayOnlyKeyDelivery:\n  enabled: true\n  router:\n    agedArgArgsHeadChars: \"3e2\"\n", "BYO_AGED_ARG_ARGS_HEAD_CHARS", "300"},
		{"scrub off", "relayOnlyKeyDelivery:\n  enabled: true\n  router:\n    agedArgScrubFabricated: false\n", "BYO_AGED_ARG_SCRUB_FABRICATED", "false"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			docs := helmTemplate(t, tc.values)
			for _, d := range findDocs(t, docs, "Deployment") {
				if docName(t, d) != "llm-relay-router" {
					continue
				}
				assert.Equal(t, tc.want, podEnv(t, d)[tc.envKey])
			}
		})
	}
}

// TestAgedArgV4_GarbageFailsRender: drift and misconfiguration must
// fail the render LOUDLY (sprig's float64 maps garbage to 0; helm's
// toString would stringify a non-bool into a silent runtime fallback —
// the #2142 r0 truncation lesson applied to every v4 knob). An unknown
// voice must NEVER render as legacy (the poison shape).
func TestAgedArgV4_GarbageFailsRender(t *testing.T) {
	for _, tc := range []struct {
		name   string
		values string
	}{
		{"voice garbage", "relayOnlyKeyDelivery:\n  enabled: true\n  router:\n    agedArgRenderVoice: banana\n"},
		{"head cap garbage string", "relayOnlyKeyDelivery:\n  enabled: true\n  router:\n    agedArgResultHeadChars: banana\n"},
		{"head cap fractional", "relayOnlyKeyDelivery:\n  enabled: true\n  router:\n    agedArgResultHeadChars: 0.4\n"},
		{"head cap tiny exponent truncates to zero", "relayOnlyKeyDelivery:\n  enabled: true\n  router:\n    agedArgResultHeadChars: \"1e-30\"\n"},
		{"head cap below -1", "relayOnlyKeyDelivery:\n  enabled: true\n  router:\n    agedArgArgsHeadChars: -2\n"},
		{"scrub non-bool", "relayOnlyKeyDelivery:\n  enabled: true\n  router:\n    agedArgScrubFabricated: banana\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := helmTemplateErr(t, tc.values)
			require.Error(t, err, "garbage must fail the render loudly: %s", tc.name)
			assert.Contains(t, err.Error(), "must be")
		})
	}
}
