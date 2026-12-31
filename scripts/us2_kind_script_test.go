// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package scripts_test

// us2_kind_script_test.go — regression harness for
// scripts/us2-kind-integration.sh (design 0051 L3).
//
// The script is CI glue executing a real kind cluster; mocking docker/kind
// to "unit test" its internals would test the mocks, not the script. What
// IS pinnable deterministically, and what past failures actually broke:
//
//   - bash syntax validity (bash -n);
//   - the STRUCTURE of the wiring the two production incidents regressed:
//     run 32404366824 — the digest splice dropped the "@" separator;
//     run 32407515619 — image-only agentdDelivery made the controller
//     resolve pins from inside its pod (localhost:5001 unresolvable) and
//     the EXIT-trap teardown deleted the cluster before diagnostics.
//
// So: the agentd reference must be tag@sha256, BOTH binarySHA256 flags
// must be passed together (the both-or-neither controller contract — the
// validation itself is pinned in controller's TestAgentdOverlay_* suite),
// teardown must be success-gated, and setup_diagnostics must exist and be
// wired to the helm failure path.
//
// The controller-side both-or-neither contract lives at
// controller/internal/workspace/agentd_overlay_test.go
// (TestAgentdOverlay_Validation) — not duplicated here.

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const scriptPath = "us2-kind-integration.sh"

func scriptSource(t *testing.T) string {
	t.Helper()
	_, thisFile, _, _ := runtime.Caller(0)
	data, err := os.ReadFile(filepath.Join(filepath.Dir(thisFile), scriptPath))
	require.NoError(t, err, "script must exist beside this test")
	return string(data)
}

// TestUS2KindScript_BashSyntax: the script must parse under bash — the
// cheapest possible gate against glue rot between executions (the
// workflow only runs weekly).
func TestUS2KindScript_BashSyntax(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not on PATH")
	}
	_, thisFile, _, _ := runtime.Caller(0)
	//nolint:gosec // fixed script path beside this test, constant argv
	out, err := exec.Command("bash", "-n", filepath.Join(filepath.Dir(thisFile), scriptPath)).CombinedOutput()
	require.NoError(t, err, "bash -n must parse: %s", out)
}

// TestUS2KindScript_DigestReferenceWellFormed: the constructed agentd
// reference must splice the digest with an "@" separator — the run
// 32404366824 regression (`:cisha256:…` — missing @ — silently produced
// an unpullable reference).
func TestUS2KindScript_DigestReferenceWellFormed(t *testing.T) {
	src := scriptSource(t)
	require.Regexp(t, regexp.MustCompile(`AGENTD_REF="\$REG/llmsafespaces/agentd:ci@\$\{AGENTD_REF##\*@\}"`),
		src, "digest splice must keep the '@' separator (run 32404366824)")
}

// TestUS2KindScript_BinaryPinsPassedTogether: BOTH binarySHA256 flags at
// the helm call site — the run 32407515619 fix (image-only makes the
// controller query the registry from inside its pod, where the local
// registry hostname does not resolve). Both-or-neither is the controller
// startup contract; passing one alone fails validation and boots nothing.
func TestUS2KindScript_BinaryPinsPassedTogether(t *testing.T) {
	src := scriptSource(t)
	amd64 := strings.Contains(src, `--set "controller.agentdDelivery.binarySHA256Amd64=${BINARY_SHA}"`)
	arm64 := strings.Contains(src, `--set "controller.agentdDelivery.binarySHA256Arm64=${BINARY_SHA}"`)
	require.True(t, amd64 && arm64,
		"both binary sha pins must be passed together (run 32407515619; both-or-neither validation)")
}

// TestUS2KindScript_TeardownSuccessGated: the finish trap must delete the
// cluster ONLY on success (or explicit --keep) — deleting on failure
// destroyed the evidence the diagnostics steps exist to collect (run
// 32407515619's blind diagnostics).
func TestUS2KindScript_TeardownSuccessGated(t *testing.T) {
	src := scriptSource(t)
	require.Contains(t, src, `if [ "$KEEP" -ne 1 ] && [ "$fails" -eq 0 ] && [ "$code" -eq 0 ]; then`,
		"teardown must be gated on success + no fails + not --keep")
}

// TestUS2KindScript_DiagnosticsWiredToHelmFailure: setup_diagnostics must
// exist and run on the helm failure path while the cluster is still up.
func TestUS2KindScript_DiagnosticsWiredToHelmFailure(t *testing.T) {
	src := scriptSource(t)
	require.Contains(t, src, "setup_diagnostics() {", "diagnostics function must be defined")
	require.Contains(t, src, `|| { setup_diagnostics; exit 1; }`,
		"helm failure must invoke in-script diagnostics before exiting")
}

// TestUS2KindScript_Step1MigrationChecks: the step-1 (platform-init)
// migration checks must survive glue rot the same way — the workflow runs
// weekly, and a check silently renamed or deleted is a check that stopped
// guarding (the K1 revision followed the 2026-08-25 incident; losing it
// back to `credential-setup` would re-pin the pre-migration world).
func TestUS2KindScript_Step1MigrationChecks(t *testing.T) {
	src := scriptSource(t)
	require.Contains(t, src, `select(.name=="platform-init")`,
		"K1 must order on platform-init (step-1 world), not credential-setup")
	require.Contains(t, src, `pass K9 "platform-init=`,
		"K9 (subcommand form + symlink farm) must be present")
	require.Contains(t, src, `fail K10 "pod did not recreate+Ready`,
		"K10 (resumed legacy PVC) must be present")
	require.Contains(t, src, `pass K11 "sidecar restarted`,
		"K11 (sidecar-restart idempotency of the boot secrets pull) must be present")
	// K11 must keep its teeth under US-70.2's conditional pull: no retry
	// loop on restart, a last-good keep, and the batch file untouched.
	for _, want := range []string{
		`CURR_RETRY=$(printf '%s\n' "$CURR_LOG" | grep -c '^bootstrap: fetch attempt'`,
		`[ "${CURR_KEEP:-0}" -eq 1 ]`,
		`[ "$BATCH_ID_AFTER" = "$BATCH_ID_BEFORE" ]`,
	} {
		require.Contains(t, src, want, "K11 assertion dropped: %s", want)
	}
	require.Contains(t, src, `pass K3-secrets-env "materialized env secret`,
		"K3 must check the secrets-env cross-uid mode (K3-secrets-env)")
	require.Contains(t, src, `pass K12 "main=[overlay supervise-opencode]`,
		"K12 (supervisor Command bypass + relocated env) must be present")
	require.Contains(t, src, `pass K13 "degraded base`,
		"K13 (degraded-base boots clean — the incident-class regression) must be present")
	// K16 (2026-12-28 sidecar cgroup canary): the sidecar's board
	// resource-pressure reporter must read the WORKSPACE container's
	// memory via the control socket, compared against the workspace
	// container's own memory.max — never a non-zero-only check.
	require.Contains(t, src, `pass K16 "sidecar resource-pressure reads the workspace cgroup`,
		"K16 (sidecar resource-pressure reads real workspace memory) must be present")
	for _, want := range []string{
		`grep '"source":"control_socket"'`,
		`WS_MAX_OK=$([ "$K16_LIMIT" = "$WS_MAX" ] && echo yes || echo no)`,
		`[ "${K16_UNREADABLE:-0}" -eq 0 ]`,
	} {
		require.Contains(t, src, want, "K16 assertion dropped: %s", want)
	}
}

// K15 (the 2026-12-27 canary): the single-container→sidecar flip over a
// legacy PVC must be exercised for real — chart flipped OFF before the
// workspace exists, legacy state planted at the pre-fix modes, flipped
// ON, and the authority's routed bit asserted (not just pod Ready, which
// the failed canary also reached).
func TestUS2KindScript_K15LegacyFlip(t *testing.T) {
	src := scriptSource(t)
	for _, want := range []string{
		`flip_sidecar false`,
		`chmod 600 /platform/seq-cursor`,
		`flip_sidecar true`,
		`.seam_routing.authority.routed`,
		`pass K15 "legacy single-container PVC flipped to sidecar`,
		`pass K15-rollback`,
	} {
		require.Contains(t, src, want)
	}
	require.Less(t, strings.Index(src, `flip_sidecar false`), strings.Index(src, `chmod 600 /platform/seq-cursor`),
		"the legacy state must be planted while the chart is in single-container mode")
}

// K15-presence (the 2026-12-29 P0, #2688): pod Ready / BootReady /
// authority.routed all stayed green while the opencode sidecar published
// no board presence. The check must assert the API-side truth for BOTH
// harnesses: the channel row names THE pod, and the claim renewed through
// the ladder (a deferral on live-worker evidence, or a nudge answered)
// with no channel_down freeze and no reclaim/wedge — "lease moved" alone
// is satisfied by the spawn's assignee stamp and proves nothing. The agentd_ref lever must reach only the agentd build.
func TestUS2KindScript_K15PresenceBothHarnesses(t *testing.T) {
	src := scriptSource(t)
	for _, want := range []string{
		`k15_presence_check K15-presence-opencode`,
		`k15_presence_check K15-presence-pi`,
		`[ "$inst" = "$pod" ]`,
		`/internal/v1/automation/board/tasks/heartbeat`,
		`action='presence_freeze' OR payload->>'source'='channel_down'`,
		`action IN ('reclaim','wedge')`,
		`if [ "$lease_mode" = renew ] && [ -n "$via" ] && [ "${freezes:-1}" = "0" ] && [ "${bad:-1}" = "0" ]; then`,
		`k15_presence_check K15-presence-opencode "e2e015a0-0000-4000-8000-000000000001" opencode renew`,
		`'pre-flip-single-container'`,
		`-f "$AGENTD_CTX/cmd/workspace-agentd/Dockerfile"`,
	} {
		require.Contains(t, src, want)
	}
	require.Less(t, strings.Index(src, `pass K15-rollback`), strings.Index(src, `k15_presence_check K15-presence-opencode`),
		"K15-presence runs after the flip (and after every controller-lean check)")
	require.Equal(t, 1, strings.Count(src, `/Dockerfile" -t`), "only the agentd image builds from the override context")
}

// --- behavioral regression: the binary-extraction block ----------------------
//
// extractBlock pulls the sentinel-marked block VERBATIM out of the script;
// runBlock executes those exact lines under a stubbed PATH. This is the
// red/green regression for run 32412056256 (silent set -e death) and for
// the scratch-image no-command docker create that caused it: the stub
// mimics docker's real behavior — `create` FAILS when an entrypoint-less
// image gets no command arg. Remove the `no-start` arg or the guards and
// these tests go red exactly the way CI did.

func extractBlock(t *testing.T) string {
	t.Helper()
	src := scriptSource(t)
	const begin, end = ">>> extract-binary-sha", "<<< extract-binary-sha"
	var lines []string
	inBlock := false
	for _, line := range strings.Split(src, "\n") {
		switch {
		case strings.Contains(line, begin):
			inBlock = true // marker sits at END of its comment line — start AFTER it
			continue
		case strings.Contains(line, end):
			return strings.Join(lines, "\n")
		case inBlock:
			lines = append(lines, line)
		}
	}
	require.Fail(t, "sentinels missing or unbalanced", "need both %q and %q", begin, end)
	return ""
}

// runBlock executes the extracted block with: a stub docker whose create
// rejects no-command invocations (and whose cp/rm succeed or fail per
// mode), a stub sha256sum, REG/TMPDIR set, and a log() function. Returns
// combined output and exit code.
func runBlock(t *testing.T, block, dockerMode, shaOut string, shaRC int) (string, int) {
	t.Helper()
	stubDir := t.TempDir()
	dockerStub := "#!/bin/sh\n" +
		"case \"$1\" in\n" +
		"  create)\n" +
		"    # Mimic docker: entrypoint-less image + no command arg → fail.\n" +
		"    case \"$#\" in 2) echo 'docker: no command specified' >&2; exit 1;; esac\n" +
		"    [ \"" + dockerMode + "\" = create-fail ] && { echo 'docker: simulated create failure' >&2; exit 1; }\n" +
		"    echo stub-cid; exit 0;;\n" +
		"  cp)\n" +
		"    [ \"" + dockerMode + "\" = cp-fail ] && exit 1\n" +
		"    echo fake-binary >\"$TMPDIR/workspace-agentd\"; exit 0;;\n" +
		"  rm) exit 0;;\n" +
		"esac\nexit 0\n"
	require.NoError(t, os.WriteFile(stubDir+"/docker", []byte(dockerStub), 0o755))
	shaStub := "#!/bin/sh\ncat <<'EOF'\n" + shaOut + "\nEOF\nexit " + strconv.Itoa(shaRC) + "\n"
	require.NoError(t, os.WriteFile(stubDir+"/sha256sum", []byte(shaStub), 0o755))

	out, err := exec.Command("bash", "-c", "set -euo pipefail\n"+
		"PATH=\""+stubDir+":$PATH\"\n"+
		"REG=localhost:5001/llmsafespaces\n"+
		"TMPDIR=\""+stubDir+"\"\n"+
		"log() { echo \"[log] $*\"; }\n"+
		block).CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		code = -1
	}
	return string(out), code
}

// TestUS2KindScript_ExtractBlock_HappyPath: with the script's real
// invocation (command arg present, tools succeeding) the hash is logged.
func TestUS2KindScript_ExtractBlock_HappyPath(t *testing.T) {
	out, code := runBlock(t, extractBlock(t), "ok", "deadbeef  file", 0)
	require.Equal(t, 0, code, "output: %s", out)
	require.Contains(t, out, "[log] agentd binary sha256 (amd64): deadbeef", out)
}

// TestUS2KindScript_ExtractBlock_NoCommandArgIsTheRegression: if the
// `no-start` arg is removed (the pre-fix line), the stub's create fails
// the way real docker did — and the block must DIE LOUDLY (message +
// nonzero exit), not silently. Simulates the pre-fix line by rewriting
// the create invocation, proving the guard is what converts the failure
// into a diagnosable one.
func TestUS2KindScript_ExtractBlock_NoCommandArgIsTheRegression(t *testing.T) {
	block := strings.Replace(extractBlock(t), `" no-start 2>/dev/null)`, `" 2>/dev/null)`, 1)
	require.NotEqual(t, extractBlock(t), block, "rewrite must apply (no-start arg present in script)")
	out, code := runBlock(t, block, "ok", "deadbeef  file", 0)
	require.NotEqual(t, 0, code, "no-command create must fail: %s", out)
	require.Contains(t, out, "[log] docker create failed for binary extraction",
		"the guard must print its message — silent death is the run-32412056256 regression; got: %s", out)
}

// TestUS2KindScript_ExtractBlock_CreateFailureLoud: explicit create
// failure surfaces the message (the guard, independent of the arg).
func TestUS2KindScript_ExtractBlock_CreateFailureLoud(t *testing.T) {
	out, code := runBlock(t, extractBlock(t), "create-fail", "x  y", 0)
	require.Equal(t, 1, code, "output: %s", out)
	require.Contains(t, out, "[log] docker create failed for binary extraction", out)
}

// TestUS2KindScript_ExtractBlock_CpFailureLoud: cp failure prints its
// message (the path that also rm's the cid).
func TestUS2KindScript_ExtractBlock_CpFailureLoud(t *testing.T) {
	out, code := runBlock(t, extractBlock(t), "cp-fail", "x  y", 0)
	require.Equal(t, 1, code, "output: %s", out)
	require.Contains(t, out, "[log] docker cp failed to extract agentd binary", out)
}

// TestUS2KindScript_ExtractBlock_EmptyHashRejected: a sha256sum that
// yields nothing (missing file) is rejected with the hash message, not
// an empty pin.
func TestUS2KindScript_ExtractBlock_EmptyHashRejected(t *testing.T) {
	out, code := runBlock(t, extractBlock(t), "ok", "", 1)
	require.Equal(t, 1, code, "output: %s", out)
	require.Contains(t, out, "[log] sha256sum failed on extracted binary", out)
}

// TestUS2KindScript_SocketReadNotTruncated: the control socket answers
// one JSON reply and closes, and the `status` reply outgrew a 400-byte
// read cap, which cut it mid-object and failed K5 on every run (the
// reply carried a valid child_pid). The read must stay far above the
// reply size.
func TestUS2KindScript_SocketReadNotTruncated(t *testing.T) {
	src := scriptSource(t)
	require.NotContains(t, src, "head -c 400 <&3", "socket_json must not truncate the control-socket reply")
	require.Contains(t, src, "head -c 65536 <&3", "socket_json reads the whole reply (bounded only against a misbehaving peer)")
}

// TestUS2KindScript_K3SecretsEnvPredicate runs the script's own
// k3_env_verdict function: only "640 2000 1000" passes. An absent file, a
// wrong mode, a wrong owner uid and a wrong group must all fail. The old
// check accepted "absent" and ran stat in the FROM-scratch agentd image,
// so it never inspected the file.
func TestUS2KindScript_K3SecretsEnvPredicate(t *testing.T) {
	src := scriptSource(t)
	start := strings.Index(src, "k3_env_verdict() {")
	require.GreaterOrEqual(t, start, 0, "k3_env_verdict must be defined")
	end := strings.Index(src[start:], "\n}\n")
	require.Greater(t, end, 0)
	fn := src[start : start+end+3]
	cases := map[string]string{
		"640 2000 1000": "ok",
		"absent":        "bad",
		"644 2000 1000": "bad",
		"600 2000 1000": "bad",
		"640 1000 1000": "bad",
		"640 0 1000":    "bad",
		"640 2000 2000": "bad",
		"":              "bad",
	}
	for in, want := range cases {
		out, err := exec.Command("bash", "-c", fn+`k3_env_verdict "$1"`, "_", in).Output()
		require.NoError(t, err, "input %q", in)
		assert.Equal(t, want, strings.TrimSpace(string(out)), "input %q", in)
	}
	// The check must not regress to the scratch image, nor accept absent.
	require.NotContains(t, src, `-c agentd -- stat`, "agentd image is FROM scratch: stat there always fails")
	require.Contains(t, src, `--subresource=ephemeralcontainers`, "K3-secrets-env inspects from a debug container on the real mount")
	require.Contains(t, src, `pass K3-selftest`, "the red/green self-test must stay")
	// Under set -euo pipefail an unguarded kubectl failure in this block
	// would abort the lane before K8 and lose every later verdict.
	for _, guarded := range []string{
		`WS_IMAGE=$(jq_field '.spec.containers[0].image') || WS_IMAGE=""`,
		`| .command[0] // empty') || SC_BIN=""`,
		`| .value] | .[0] // empty') || SC_BATCH=""`,
		`>/dev/null 2>&1 || rc=$?`,
		`| .state.running.startedAt // empty") || K3_UP=""`,
		`chmod 0640 $K3_BATCH" >/dev/null 2>&1 || true`,
		`k3_dbg "chmod 0644 $K3_ENV" >/dev/null 2>&1 || true`,
		`k3_dbg "rm -f $K3_ENV" >/dev/null 2>&1 || true`,
		`if [ -n "$SC_BATCH" ]; then k3_materialize "$SC_BATCH" >/dev/null || true; fi`,
	} {
		require.Contains(t, src, guarded, "K3 block statement must stay errexit-guarded")
	}
}

// TestUS2KindScript_K15PiConfigSeamPredicate runs the script's own
// k15pi_verdict (tsk-scenic-factory-loses): the canary's torn-render
// statusz must FAIL, a routed config seam on the protected_symlinks
// shape must PASS, and the precondition (node protected_symlinks=1,
// uid-1000 links) is enforced so the leg cannot go green on a node
// where the bug class cannot occur.
func TestUS2KindScript_K15PiConfigSeamPredicate(t *testing.T) {
	src := scriptSource(t)
	start := strings.Index(src, "k15pi_verdict() {")
	require.GreaterOrEqual(t, start, 0, "k15pi_verdict must be defined")
	end := strings.Index(src[start:], "\n}\n")
	require.Greater(t, end, 0)
	fn := src[start : start+end+3]
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not installed")
	}
	const (
		noModel = `"models":{"routed":false,"detail":"no model source (the boot chain's model leg never landed — settings.json carries no default)"}`
		routed  = `{"providers_configured":0,"seam_routing":{"config":{"routed":true,"detail":"config landed at /pi-agent"},` + noModel + `}}`
		canary  = `{"providers_configured":0,"seam_routing":{"config":{"routed":false,"detail":"torn render: [auth.json mcp.json models.json settings.json]"},` + noModel + `}}`
	)
	cases := []struct {
		name, body, psym, owner, want string
	}{
		{"routed", routed, "1", "1000", "ok:"},
		{"canary torn render", canary, "1", "1000", "bad:config"},
		{"no statusz", "", "1", "1000", "bad:config"},
		{"protected_symlinks off", routed, "0", "1000", "bad:precondition"},
		{"sidecar-owned links", routed, "1", "2000", "bad:precondition"},
		{"unknown models detail", `{"seam_routing":{"config":{"routed":true},"models":{"routed":false,"detail":"model source \"x\" does not resolve"}}}`, "1", "1000", "bad:models"},
		{"providers without model", `{"providers_configured":2,"seam_routing":{"config":{"routed":true},` + noModel + `}}`, "1", "1000", "bad:providers_configured"},
	}
	for _, c := range cases {
		out, err := exec.Command("bash", "-c", fn+`k15pi_verdict "$1" "$2" "$3"`, "_", c.body, c.psym, c.owner).Output()
		require.NoError(t, err, c.name)
		assert.True(t, strings.HasPrefix(strings.TrimSpace(string(out)), c.want), "%s: got %q", c.name, out)
	}
	require.Contains(t, src, "harness: pi", "K15-pi runs a pi workspace")
	require.Contains(t, src, `pass K15-pi "pi sidecar config seam routed`)
}
