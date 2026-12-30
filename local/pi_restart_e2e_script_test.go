// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package local_test

// pi_restart_e2e_script_test.go — structural pins for the pi
// end-to-end lane's payload (local/pi-restart-e2e.sh,
// tsk-crimson-tanker-endures). The script is CI glue on a real kind
// cluster; what is pinnable here is the row structure the lane exists
// for: the DEFAULT offer (no settings seeding), the sidecar topology,
// a real turn against the mock upstream, the pod restart with a new
// UID, the SAME session surviving and taking a second turn.

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const piRestartScript = "../local/pi-restart-e2e.sh"

func TestPiRestartE2EScript_BashSyntax(t *testing.T) {
	bash := requireBash(t)
	out, err := exec.Command(bash, "-n", piRestartScript).CombinedOutput()
	require.NoError(t, err, "bash -n must parse the pi-restart script: %s", string(out))
}

func TestPiRestartE2EScript_Rows(t *testing.T) {
	raw, err := os.ReadFile(piRestartScript)
	require.NoError(t, err)
	src := string(raw)
	for _, pin := range []struct{ needle, why string }{
		{"api GET /harnesses", "P0 reads the catalog: pi must be offered by default"},
		{`.buildable == true`, "P0 asserts the catalog reports pi buildable on the sidecar topology (#2660 buildability)"},
		{`llmsafespaces-controller-harnesses`, "P0 asserts the controller published its verdicts (the API fails open without them)"},
		{`.pi.buildable == true`, "P0 asserts the controller's own verdict for pi"},
		{`'harness':'pi'`, "P1 creates the workspace with the create-time pi bind"},
		{`select(.restartPolicy == "Always")`, "P1 asserts the agentd native sidecar topology"},
		{`AGENTD_HARNESS`, "P1 asserts the pod is wired to the pi harness"},
		{"create_stub_credential", "P2 binds an openai_compatible credential to the mock"},
		{"app.kubernetes.io/component: relay-router", "the mock rides the relay-router egress allow (sandbox egress blocks RFC1918)"},
		{`send_turn "${SID}" "${MARKER1}"`, "P3 sends turn 1"},
		{`kc delete pod "${POD1}"`, "P4 restarts the workspace pod"},
		{`"${UID2}" != "${UID1}"`, "P4 proves the pod was rebuilt (new UID), not merely still running"},
		{`/workspaces/${WS_ID}/sessions"`, "P5 asserts the session is still listed"},
		{`wait_history "${SID}" "${MARKER1}" 120`, "P5 asserts turn 1 survived in history"},
		{`send_turn "${SID}" "${MARKER2}"`, "P6 sends turn 2 on the SAME session"},
		{`reply=${MARKER2}`, "P6 asserts the mock served turn 2 (the reply came from the upstream)"},
	} {
		assert.Contains(t, src, pin.needle, pin.why)
	}
	assert.NotContains(t, src, "INSERT INTO instance_settings",
		"the lane must not seed harness.enabled: the [opencode, pi] default must offer pi by itself")
	assert.Less(t, strings.Index(src, `kc delete pod "${POD1}"`), strings.Index(src, `send_turn "${SID}" "${MARKER2}"`),
		"turn 2 must come after the restart")
}

// piRestartSmokeEnv arms the shared shims' pi-restart surfaces
// (SMOKE_PI_RESTART_STATE) plus the pi-chat models/model arms the P2
// convergence loop reads, with fixed turn markers the shims answer.
func piRestartSmokeEnv(t *testing.T, extra map[string]string) map[string]string {
	t.Helper()
	st := t.TempDir()
	env := map[string]string{
		"SMOKE_PI_RESTART_STATE": st,
		"SMOKE_PI_CHAT_STATE":    st,
		"SMOKE_PI_CHAT_MODEL":    "mock-pi-model",
		"MARKER1":                "PIONESMOKE",
		"MARKER2":                "PITWOSMOKE",
		// Every ${VAR:-default} knob the script reads is pinned to its
		// default: runScriptUnderShims inherits os.Environ(), and an
		// ambient MODEL (exported on some runners) sent P2 hunting for
		// a model the shims never list (review r2 of #2647).
		"MODEL":             "mock-pi-model",
		"SLUG":              "mockpi",
		"WS_NAME":           "pi-restart-e2e",
		"MOCK_NAME":         "mock-llm-pi",
		"PORTFWD_PORT":      "18097",
		"RUNTIME_REF":       "ghcr.io/lenaxia/llmsafespaces/runtime-base:ci",
		"RUNTIME_IMAGE_REF": "ghcr.io/lenaxia/llmsafespaces/runtime-base:ci",
		"ACTIVE_TIMEOUT_S":  "420",
		"TURN_TIMEOUT_S":    "180",
		"API_TIMEOUT_S":     "30",
	}
	for k, v := range extra {
		env[k] = v
	}
	return env
}

// TestPiRestartE2EScript_ExecuteSmoke runs the REAL script under the
// shared shims (README-LLM.md's ExecuteSmoke mandate: needle pins cannot
// catch a runtime death). Green: every row P0–P6 executes to the final
// verdict line. Red: a controller that publishes pi unbuildable dies at
// P0, and a pod that is never rebuilt (same UID) dies at P4, so the
// rows are real gates and not pass-through.
func TestPiRestartE2EScript_ExecuteSmoke(t *testing.T) {
	requireBash(t)
	const script = "pi-restart-e2e.sh"
	const green = "pi-restart e2e: P0–P6 green"

	t.Run("green traversal P0-P6", func(t *testing.T) {
		combined, exitVal := runScriptUnderShims(t, script, "Active", piRestartSmokeEnv(t, nil))
		assertSmokeTraversal(t, script, combined, exitVal, "✗", green)
		require.Equal(t, 0, exitVal, smokeTail(combined))
		for _, row := range []string{
			"catalog offers pi (enabled by default, buildable)",
			"controller verdicts:",
			"AGENTD_HARNESS=pi on [agentd]",
			"turn 1 replied PIONESMOKE",
			"pod rebuilt: pod-smoke-0 (uid uid-2 ≠ uid-1)",
			"history still carries PIONESMOKE",
			"turn 2 replied PITWOSMOKE",
		} {
			assert.Contains(t, combined, row)
		}
	})

	t.Run("controller reports pi unbuildable dies at P0", func(t *testing.T) {
		combined, exitVal := runScriptUnderShims(t, script, "Active", piRestartSmokeEnv(t, map[string]string{
			"SMOKE_PI_RESTART_VERDICTS": `{"opencode":{"buildable":true},"pi":{"buildable":false,"reason":"sidecar topology off"}}`,
		}))
		assertSmokeTraversal(t, script, combined, exitVal, "✗", green)
		require.NotEqual(t, 0, exitVal)
		assert.Contains(t, combined, "the controller reports pi unbuildable on the sidecar topology")
		assert.NotContains(t, combined, "P1 — create a pi workspace")
	})

	t.Run("pod never rebuilt dies at P4", func(t *testing.T) {
		combined, exitVal := runScriptUnderShims(t, script, "Active", piRestartSmokeEnv(t, map[string]string{
			"SMOKE_PI_RESTART_SAME_UID": "1",
			"ACTIVE_TIMEOUT_S":          "9",
		}))
		assertSmokeTraversal(t, script, combined, exitVal, "✗", green)
		require.NotEqual(t, 0, exitVal)
		assert.Contains(t, combined, "the workspace pod was not rebuilt to Running/Active")
		assert.NotContains(t, combined, "P5 — the session survives")
	})
}
