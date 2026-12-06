// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package local_test

// pi_chat_e2e_script_test.go — structural pins for the born-red
// pi-chat e2e (local/pi-chat-e2e.sh, #2192 / epic #2164 Am. 10), the
// issue_1342_e2e_script_test.go philosophy: the script is CI glue on
// a real kind cluster; what is pinnable deterministically is the
// structure past failures actually broke — bash syntax, the nightly
// registration, the BLOCK GATE (the e2e's whole reason to exist: it
// must gate on the five-leg seam-routing block BEFORE any chat row
// and fail loudly naming the seam), and the absent-LLM-creds loud
// skip that keeps the nightly green without silently retiring the
// rows.

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const piChatScript = "../local/pi-chat-e2e.sh"

func TestPiChatE2EScript_BashSyntax(t *testing.T) {
	raw, err := os.ReadFile(piChatScript)
	require.NoError(t, err)
	assert.NotEmpty(t, raw)
	bash := requireBash(t)
	out, err := exec.Command(bash, "-n", piChatScript).CombinedOutput()
	require.NoError(t, err, "bash -n must parse the pi-chat script: %s", string(out))
}

// TestPiChatE2EScript_BlockGatePresent pins the gate's structure: the
// chat rows must never run against an un-gated pod — the script reads
// statusz, asserts agent_type=pi, walks all five legs, and names the
// failing seam (a silent-skip regression would turn the epic's only
// end-to-end row into a no-op).
func TestPiChatE2EScript_BlockGatePresent(t *testing.T) {
	raw, err := os.ReadFile(piChatScript)
	require.NoError(t, err)
	src := string(raw)

	for _, pin := range []struct{ needle, why string }{
		{"/v1/statusz", "the gate must read the pod's statusz (the block's surface)"},
		{"seam_routing", "the gate must read the seam_routing block (not just agent_type)"},
		{`legs = ["authority", "models", "config", "mcp", "reload"]`, "the gate must walk ALL FIVE legs"},
		{"GATE-FAIL", "a red block must fail LOUDLY (GATE-FAIL), never a silent skip"},
		{"agent_type", "the gate must assert the pod reports agent_type=pi"},
		{"workspace-pw-", "the gate reads the admin bearer from the pod's password secret"},
		{"AGENTD_HARNESS=pi", "the wiring check: the controller's env wiring is asserted directly"},
		{"POST /provider-credentials", "the credential row must use the REAL user flow (review r1: the workspace-scoped PUT never existed)"},
		{"/bind/${WS_ID}", "the credential row must bind the credential to the workspace"},
		{"/session-events", "the stream leg: SSE events observed live during the turn"},
		{"/message", "the deliver leg: the synchronous V1 turn"},
		{"reply with exactly:", "the history leg keys on the assistant's bare-marker echo (us-63 discipline)"},
		{"SKIP: LLM_BASE_URL / LLM_API_KEY / LLM_MODEL", "the absent-creds skip must be loud and name the keys"},
	} {
		assert.Contains(t, src, pin.needle, pin.why)
	}
}

// TestPiChatE2EWorkflowRegistered pins the rail: the nightly builds
// and deploys the pi delivery artifacts — this step is the test leg
// that rides them.
func TestPiChatE2EWorkflowRegistered(t *testing.T) {
	raw, err := os.ReadFile("../.github/workflows/e2e-nightly.yml")
	require.NoError(t, err)
	src := string(raw)

	require.Contains(t, src, "local/pi-chat-e2e.sh",
		"the pi-chat e2e script must be registered in the nightly workflow")

	start := strings.Index(src, "Run the born-red pi-chat e2e")
	require.Greater(t, start, 0, "the pi-chat step must exist in the nightly workflow")
	end := strings.Index(src[start:], "\n      - name: ")
	step := src[start : start+end]

	// The LLM creds must reach the step (the #1342 lesson: a gate on an
	// env var nothing populates at that scope skips every run).
	for _, pin := range []struct{ needle, why string }{
		{"LLM_API_KEY: ${{ secrets.LLM_API_KEY }}", "the step must wire the secret into its env"},
		{"LLM_BASE_URL: ${{ secrets.LLM_BASE_URL }}", "the base URL secret too (the provider cfg needs it)"},
		{"bash local/pi-chat-e2e.sh", "the guarded path must still run the script when creds are present"},
	} {
		assert.Contains(t, step, pin.needle, pin.why)
	}
}

// TestPiChatE2EScript_GateExecutes runs the REAL block-gate python
// with fabricated statusz bodies: a RED block must exit non-zero and
// name the failing seam (the nightly fails loudly); a green block
// passes; an agentd WITHOUT the block (mixed fleet) is refused
// loudly, never chatted through — the born-red pin at the glue level.
func TestPiChatE2EScript_GateExecutes(t *testing.T) {
	bash := requireBash(t)
	raw, err := os.ReadFile(piChatScript)
	require.NoError(t, err)
	src := string(raw)

	start := strings.Index(src, "STATUSZ=$(curl -sfm 10")
	require.Greater(t, start, 0, "the statusz fetch must exist in the script")
	gateSrc := src[start:]
	// The python block-gate (R2's verdict logic), extracted from the
	// heredoc and run as a file — running the heredoc inline through
	// bash -c would break on the embedded quotes.
	gate := regexp.MustCompile(`(?s)python3 - <<'PYEOF'[^\n]*\n(.*?)\nPYEOF`).FindStringSubmatch(gateSrc)
	require.NotEmpty(t, gate[1], "the python block-gate not found")
	gateFile := filepath.Join(t.TempDir(), "gate.py")
	require.NoError(t, os.WriteFile(gateFile, []byte(gate[1]), 0o600))

	runGate := func(statusz string) (string, error) {
		out, err := exec.Command(bash, "-c",
			"set -u; export STATUSZ_JSON='"+statusz+"'; python3 "+gateFile+" 2>&1; echo EXIT:$?").CombinedOutput()
		return string(out), err
	}

	red := `{"agent_type":"pi","seam_routing":{"harness":"pi","routed":false,` +
		`"authority":{"routed":true},"models":{"routed":false,"detail":"no model source"},` +
		`"config":{"routed":true},"mcp":{"routed":true},"reload":{"routed":true}}}`
	out, _ := runGate(red)
	assert.Contains(t, out, "EXIT:1", "the red-block gate must exit non-zero (a broken seam fails the nightly)")
	assert.Contains(t, out, "models: routed=False", "the gate must NAME the failing seam (got: %s)", out)

	green := `{"agent_type":"pi","seam_routing":{"harness":"pi","routed":true,` +
		`"authority":{"routed":true},"models":{"routed":true},"config":{"routed":true},` +
		`"mcp":{"routed":true},"reload":{"routed":true}}}`
	out, _ = runGate(green)
	assert.Contains(t, out, "EXIT:0", "the green-block gate must pass (got: %s)", out)

	noblock := `{"agent_type":"pi"}`
	out, _ = runGate(noblock)
	assert.Contains(t, out, "NO seam_routing block",
		"an agentd without the block (mixed fleet) must be refused loudly, never chatted through")
}

// TestPiChatE2EWorkflow_BareModelDefault pins review r1's robustness
// finding: the step's LLM_MODEL fallback is a BARE model id — the
// script composes the provider itself (the credential slug, the
// selection, the message modelID); a qualified fallback (the
// graceful-restart suite's contract) would double the provider and
// false-red the nightly once creds are restored.
func TestPiChatE2EWorkflow_BareModelDefault(t *testing.T) {
	raw, err := os.ReadFile("../.github/workflows/e2e-nightly.yml")
	require.NoError(t, err)
	src := string(raw)
	start := strings.Index(src, "Run the born-red pi-chat e2e")
	require.Greater(t, start, 0, "the pi-chat step must exist in the nightly workflow")
	end := strings.Index(src[start:], "\n      - name: ")
	step := src[start : start+end]

	m := regexp.MustCompile(`LLM_MODEL: \$\{\{ vars\.E2E_LLM_MODEL \|\| '([^']+)' \}\}`).FindStringSubmatch(step)
	require.NotEmpty(t, m, "the step must default LLM_MODEL with a vars fallback")
	assert.NotContains(t, m[1], "/",
		"the LLM_MODEL default must be a BARE model id (the script composes the provider; a qualified default doubles it)")
}

// TestPiChatE2EScript_ExecuteSmoke — review r1's test-integrity
// finding (README rule:14, the never-executable class that hid
// #1474/#1452/#1455 and finding pi-chat-e2e-credentials-route-404):
// the REAL script under the shared shims to a pinned-depth row
// verdict. Under the shims the picker poll never converges (the
// generic curl surface answers no catalog), so the script's death
// point is the R3 picker row — PAST the credential row, whose call
// shape is what the review demanded locked: the trace must show the
// real user flow (POST /provider-credentials + /bind/ + PUT /model)
// and never the dead workspace-scoped credential route.
func TestPiChatE2EScript_ExecuteSmoke(t *testing.T) {
	if testing.Short() {
		t.Skip("execution smoke spawns ~hundreds of shim processes")
	}
	traceFile := filepath.Join(t.TempDir(), "curl-trace")
	combined, exitVal := runScriptUnderShims(t, "pi-chat-e2e.sh", "Active", map[string]string{
		"LLM_BASE_URL":     "http://smoke-llm.example.test/v1",
		"LLM_API_KEY":      "sk-smoke",
		"LLM_MODEL":        "smoke-model",
		"SMOKE_CURL_TRACE": traceFile,
	})
	assertSmokeTraversal(t, "pi-chat-e2e.sh", combined, exitVal, "✗", "")
	if !strings.Contains(combined, "the models picker never listed smoke-model") {
		t.Fatalf("died before the pinned R3 picker depth (the credential row must be traversed first):\n%s", smokeTail(combined))
	}

	trace, err := os.ReadFile(traceFile)
	require.NoError(t, err, "the curl trace must exist (SMOKE_CURL_TRACE armed)")
	calls := string(trace)
	assert.Contains(t, calls, "POST http://127.0.0.1:", "the trace must record POSTs (the shim's trace arm)")
	assert.Contains(t, calls, "/api/v1/provider-credentials\n",
		"the credential row must use the REAL user-credential route (review r1: the workspace-scoped PUT never existed)")
	assert.Contains(t, calls, "/bind/",
		"the credential row must bind the credential to the workspace")
	assert.Contains(t, calls, "/api/v1/workspaces/smoke/model",
		"the model selection row must use the REAL route")
	assert.NotContains(t, calls, "/workspaces/smoke/credentials",
		"the workspace-scoped credential route (review r1 finding 1 — it never existed) must never be called")
}
