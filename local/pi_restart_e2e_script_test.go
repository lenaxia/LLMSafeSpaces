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
