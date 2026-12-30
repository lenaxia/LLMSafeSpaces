// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package local_test

// Shared machinery for the harness-execution smokes (the class of
// runtime defect source-text needles cannot catch — #1474 rounds 4-6):
// deterministic curl/kubectl/sleep shims and a runner asserting the
// script traverses to its verdict gate without runtime-abort signatures
// and without leaking the one-time webhook secret.

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const smokeCurlShim = `#!/usr/bin/env bash
# Deterministic response surface: -o/-w honored like real curl.
method="GET"; wfmt=""; path=""; outfile=""
prev=""
for a in "$@"; do
  case "${prev}" in
    -X) method="${a}" ;;
    -w) wfmt="${a}" ;;
    -o) outfile="${a}" ;;
  esac
  case "${a}" in http://*) path="${a}" ;; esac
  prev="${a}"
done
# Call-shape observability (the pi-chat credential-row lock): every
# invocation appends "METHOD path" to SMOKE_CURL_TRACE when armed
# (off unless a test arms it — the SMOKE_KC_TRACE pattern).
printf '%s %s\n' "${method}" "${path}" >> "${SMOKE_CURL_TRACE:-/dev/null}"
body='{"id":"smoke","trigger":{"id":"smoke"},"name":"x","enabled":false,"nextFireAt":"2026-10-01T03:00:00Z","consecutiveFailures":1,"fires":[],"runs":[]}'
code=200
case "${path}" in
  */livez) body="ok" ;;
  */hooks/*) code=202 ;;
  */runs) [[ "${method}" == "POST" ]] && code=202 ;;
  */rotate-secret) body='{"webhookSecret":"whsec_smoke","webhookUrl":"/api/v1/hooks/smoke"}' ;;
  */auth/login) body='{"token":"smoke-token"}' ;;
  */auth/me) body='{"user":{"id":"smoke-owner"}}' ;;
  # The pi-chat gate's statusz surface: a green five-leg block (the
  # #2192 pi-chat e2e reads it as its precondition). No other script
  # reaches a pod's statusz.
  */v1/statusz) body='{"agent_type":"pi","seam_routing":{"harness":"pi","routed":true,"authority":{"routed":true},"models":{"routed":true},"config":{"routed":true},"mcp":{"routed":true},"reload":{"routed":true}}}' ;;
  # The pi-chat R3 convergence + R4 stream surfaces (review r2:
  # finding 1 + 2's pins — the poll must parse the REAL flat shape
  # and the PUT must RETRY, never die, on delivery lag). State-armed
  # via SMOKE_PI_CHAT_STATE (a dir the test seeds); inert for every
  # other script. GET /workspaces/:id/models answers the REAL
  # annotated flat shape ({"models":[{id,providerID,...}]} — what
  # models_handler.go actually renders, never all/data grouping),
  # EMPTY for the first SMOKE_PI_CHAT_MODELS_DELAY polls (the async
  # bind delivery), then listing SMOKE_PI_CHAT_MODEL; PUT
  # /workspaces/:id/model answers SetModel's live-catalog 400 ("model
  # not found in workspace catalog") for the first
  # SMOKE_PI_CHAT_PUT_400S attempts, then its 200 shape. The SSE arm
  # answers real event lines (the R4 stream row's ^data: grep) — only
  # this script reaches /session-events.
  */workspaces/smoke/models)
    if [[ -n "${SMOKE_PI_CHAT_STATE:-}" ]]; then
      gets=$(( $(cat "${SMOKE_PI_CHAT_STATE}/models-gets" 2>/dev/null || echo 0) + 1 ))
      printf '%s' "${gets}" > "${SMOKE_PI_CHAT_STATE}/models-gets"
      if (( gets > ${SMOKE_PI_CHAT_MODELS_DELAY:-0} )); then
        body="{\"models\":[{\"id\":\"${SMOKE_PI_CHAT_MODEL}\",\"providerID\":\"litellm\",\"name\":\"${SMOKE_PI_CHAT_MODEL}\",\"enabled\":true}],\"currentModel\":\"\",\"currentModelProviderID\":\"\"}"
      else
        body='{"models":[],"currentModel":"","currentModelProviderID":""}'
      fi
    fi
    ;;
  */workspaces/smoke/model)
    if [[ -n "${SMOKE_PI_CHAT_STATE:-}" && "${method}" == "PUT" ]]; then
      puts=$(( $(cat "${SMOKE_PI_CHAT_STATE}/model-puts" 2>/dev/null || echo 0) + 1 ))
      printf '%s' "${puts}" > "${SMOKE_PI_CHAT_STATE}/model-puts"
      if (( puts <= ${SMOKE_PI_CHAT_PUT_400S:-0} )); then
        code=400
        body='{"error":"model not found in workspace catalog"}'
      else
        body="{\"model\":\"litellm/${SMOKE_PI_CHAT_MODEL}\",\"persistedModel\":\"litellm/${SMOKE_PI_CHAT_MODEL}\",\"applied\":true}"
      fi
    fi
    ;;
  # The pi-restart e2e surfaces (tsk-crimson-tanker-endures), armed by
  # SMOKE_PI_RESTART_STATE only: the default catalog offering pi
  # buildable, the session list, and a history carrying both turn
  # markers. Inert for every other script.
  */harnesses)
    [[ -n "${SMOKE_PI_RESTART_STATE:-}" ]] && body='{"enabled":["opencode","pi"],"harnesses":[{"id":"opencode","enabled":true,"locked":true,"buildable":true},{"id":"pi","enabled":true,"locked":false,"buildable":true}]}'
    ;;
  */workspaces/smoke/sessions)
    [[ -n "${SMOKE_PI_RESTART_STATE:-}" ]] && body='[{"id":"smoke"}]'
    ;;
  */workspaces/smoke/sessions/smoke/message)
    if [[ -n "${SMOKE_PI_RESTART_STATE:-}" ]]; then
      body="[{\"role\":\"assistant\",\"parts\":[{\"type\":\"text\",\"text\":\"${MARKER1}\"},{\"type\":\"text\",\"text\":\"${MARKER2}\"}]}]"
      [[ "${method}" == "POST" ]] && code=200
    fi
    ;;
  */session-events) body=$'data: {"type":"session.event","event":{"type":"message.part.updated","kind":"text"}}\n\ndata: {"type":"session.event","event":{"type":"turn.completed"}}\n\n' ;;
  *)
    [[ "${method}" == "POST" ]] && code=201
    ;;
esac
if [[ -n "${outfile}" ]]; then
  printf '%s' "${body}" > "${outfile}"
fi
if [[ -n "${wfmt}" ]]; then
  # The harness passes -w '\n%{http_code}' as literal backslash-n (real
  # curl expands it); match the literal, emit a real newline.
  if [[ "${wfmt}" == '\n%{http_code}' ]]; then
    [[ -z "${outfile}" ]] && printf '%s\n' "${body}"
    printf '%s' "${code}"
  elif [[ "${wfmt}" == *'%{http_code}'* ]]; then
    printf '%s' "${code}"
  else
    [[ -z "${outfile}" ]] && printf '%s' "${body}"
  fi
else
  [[ -z "${outfile}" ]] && printf '%s' "${body}"
fi
exit 0
`

const smokeKubectlShim = `#!/usr/bin/env bash
# Satisfies the harness's kubectl surface: phase polls answer
# SMOKE_PHASE_ANSWER, the postgres-pod lookup answers a name, secret
# reads answer base64("smoke-pwd"), the workspace pod resolves, the
# in-pod registry exec answers 1417's hardcoded mock admission, and
# the rest no-op. (Auth shapes pinned by us70-common's seed_session,
# registry_admits, pod_of.) Every invocation appends to
# SMOKE_KC_TRACE when set (off unless a test arms it).
printf '%s\n' "$*" >> "${SMOKE_KC_TRACE:-/dev/null}"
# Drain stdin for -f - invocations: the REAL kubectl consumes it, and a
# shim that exits without reading lets the script's heredoc writer hit
# EPIPE/SIGPIPE (exit 141) when scheduling loses the race — pipefail then
# kills the script before its verdict gate (CI flake, 2026-11-10).
for a in "$@"; do
  if [[ "${a}" == "-" ]]; then cat >/dev/null; break; fi
done
# The pi-restart e2e surfaces (tsk-crimson-tanker-endures), armed by
# SMOKE_PI_RESTART_STATE only (a dir): the controller's verdict
# ConfigMap, a pod JSON with the agentd native sidecar wired
# AGENTD_HARNESS=pi, a pod UID that changes once "delete pod" ran, pod
# phase Running, and mock logs carrying both turn markers.
# SMOKE_PI_RESTART_VERDICTS overrides the published verdicts.
if [[ -n "${SMOKE_PI_RESTART_STATE:-}" ]]; then
  args=" $* "
  case "${args}" in
    *" delete pod "*) : > "${SMOKE_PI_RESTART_STATE}/deleted"; exit 0 ;;
    *"harnesses\.json"*)
      verdicts='{"opencode":{"buildable":true},"pi":{"buildable":true}}'
      printf '%s' "${SMOKE_PI_RESTART_VERDICTS:-${verdicts}}"; exit 0 ;;
    *"{.metadata.uid}"*)
      # SMOKE_PI_RESTART_SAME_UID pins P4's must-fail: a pod that was
      # never rebuilt keeps its UID.
      if [[ -e "${SMOKE_PI_RESTART_STATE}/deleted" && -z "${SMOKE_PI_RESTART_SAME_UID:-}" ]]; then printf 'uid-2'; else printf 'uid-1'; fi
      exit 0 ;;
    *" get pod "*"{.status.phase}"*) printf 'Running'; exit 0 ;;
    *" get pod "*" -o json "*)
      printf '{"spec":{"initContainers":[{"name":"agentd","restartPolicy":"Always","env":[{"name":"AGENTD_HARNESS","value":"pi"}]}],"containers":[{"name":"workspace","env":[]}]}}'
      exit 0 ;;
    *" logs "*) printf 'reply=%s\nreply=%s\n' "${MARKER1:-}" "${MARKER2:-}"; exit 0 ;;
  esac
fi
for a in "$@"; do
  case "${a}" in
    jsonpath='{.status.phase}'*) printf '%s\n' "${SMOKE_PHASE_ANSWER:-Active}"; exit 0 ;;
    jsonpath='{.status.podName}'*) printf 'pod-smoke-0\n'; exit 0 ;;
    jsonpath='{.items[0].metadata.name}'*) printf 'postgres-smoke-0\n'; exit 0 ;;
    # secret reads: base64("smoke-pwd") — empty output would leave PG_PWD
    # unset (base64 -d of "" succeeds, so the || default never fires).
    jsonpath='{.status.secretsDelivery.spawnedRev}'*) printf '1:smoke:manifest\n'; exit 0 ;;
    jsonpath='{.spec.containers[0].name}'*) printf 'workspace\n'; exit 0 ;;
    # The us-68 sidecar gate's combined both-lists probe (#1456): answer
    # with the nightly's actual mode — an agentd native sidecar present.
    jsonpath='{.spec.containers[*].name} {.spec.initContainers[*].name}'*) printf 'workspace agentd\n'; exit 0 ;;
    # The pi-chat e2e's born-red env check (#2192 R1): the agentd
    # container's AGENTD_HARNESS value — the controller wires it =pi
    # only on pi workspaces. agentd is a NATIVE sidecar (initContainers,
    # restartPolicy Always), so only a scan that covers initContainers
    # sees it; a containers-only scan answers the real cluster's shape
    # (workspace, no harness env) — the #2597 silent death (probe
    # 52152397089) must stay reproducible here.
    jsonpath='{range .spec.initContainers'*'AGENTD_HARNESS'*) printf 'platform-init=\nagentd=pi\nworkspace=\n'; exit 0 ;;
    jsonpath='{range .spec.containers'*'AGENTD_HARNESS'*) printf 'workspace=\n'; exit 0 ;;
    jsonpath='{.data.'*) printf 'c21va2UtcHdk\n'; exit 0 ;;
  esac
done
for a in "$@"; do
  # seed_session's psql exec: rc-0 silence (its INSERT checks rc only).
  [[ "${a}" == "psql" ]] && exit 0
done
for a in "$@"; do
  # registry_admits' in-pod exec: 1417's hardcoded mock slug/model pair.
  if [[ "${a}" == "exec" ]]; then
    printf '{"data":[{"providerID":"mock1417","id":"mock-1417-model"}]}'
    exit 0
  fi
done
exit 0
`

// writeSmokeShims materializes the curl/kubectl/sleep shims into dir.
// (Phase answers flow via SMOKE_PHASE_ANSWER env in runScriptUnderShims.)
func writeSmokeShims(t *testing.T, dir string) {
	t.Helper()
	shims := map[string]string{
		"curl":    smokeCurlShim,
		"kubectl": smokeKubectlShim,
		"sleep":   "#!/usr/bin/env bash\nexit 0\n",
	}
	for name, body := range shims {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755))
	}
}

// runScriptUnderShims executes one harness script with the shims on
// PATH (fast wait budgets, phase answer) and returns the combined
// output plus the exit value. It does NOT assert — callers assert
// their script's own gate markers.
func runScriptUnderShims(t *testing.T, script, phaseAnswer string, extraEnv map[string]string) (string, int) {
	t.Helper()
	shimDir := t.TempDir()
	writeSmokeShims(t, shimDir)

	cmd := exec.Command("bash", script)
	env := append(os.Environ(),
		"PATH="+shimDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"SMOKE_PHASE_ANSWER="+phaseAnswer,
		"FIRE_WAIT_S=1", "RUN_WAIT_S=1", "R4_WAIT_S=1",
	)
	for k, v := range extraEnv {
		env = append(env, k+"="+v)
	}
	cmd.Env = env
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	done := make(chan struct{})
	var exitVal int
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s: %v", script, err)
	}
	go func() {
		err := cmd.Wait()
		if err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				exitVal = ee.ExitCode()
			} else {
				exitVal = -1
			}
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(180 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("%s did not terminate within 180s (hung poll loop?)", script)
	}
	return out.String(), exitVal
}

// assertSmokeTraversal is the shared verdict: the script reached ITS
// gate (fail marker with non-zero exit, or green marker with zero),
// with no runtime-abort signatures and no webhook-secret leakage.
func assertSmokeTraversal(t *testing.T, script, combined string, exitVal int, failMarker, greenMarker string) {
	t.Helper()
	failed := strings.Contains(combined, failMarker) && exitVal != 0
	green := strings.Contains(combined, greenMarker) && exitVal == 0
	if !failed && !green {
		t.Fatalf("%s never reached its verdict gate (exit=%d):\n%s", script, exitVal, smokeTail(combined))
	}
	for _, banned := range []string{"unbound variable", "command not found", "permission denied", "substitution"} {
		if strings.Contains(combined, banned) {
			t.Fatalf("%s: runtime abort signature %q found:\n%s", script, banned, smokeTail(combined))
		}
	}
	// Credential hygiene (#1474 r5 finding 3's class, pinned): the
	// one-time webhook secret never reaches the log.
	if strings.Contains(combined, "whsec_") {
		t.Fatalf("%s: webhook secret material leaked into script output:\n%s", script, smokeTail(combined))
	}
}

func smokeTail(s string) string {
	lines := strings.Split(s, "\n")
	if len(lines) > 25 {
		lines = lines[len(lines)-25:]
	}
	return strings.Join(lines, "\n")
}
