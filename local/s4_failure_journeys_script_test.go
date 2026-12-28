// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package local_test

// s4_failure_journeys_script_test.go — static and executed pins for
// local/s4-failure-journeys-e2e.sh (coverage audit S4, gap 3). The
// journeys themselves run only on a kind cluster (e2e-nightly). These pins
// hold three things in CI on every PR:
//   - the five named rows, and the USER-VISIBLE error text each one
//     asserts (an HTTP code alone never passes a row);
//   - the mock upstream's behavior table, extracted and executed live;
//   - the nightly wiring: the armed step and the install's tenant-quota
//     webhook value in lockstep with the script's S4_TENANT_MEM_MI.

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"
)

const s4JourneysScript = "s4-failure-journeys-e2e.sh"

func readS4Script(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(s4JourneysScript)
	if err != nil {
		t.Fatalf("read %s: %v", s4JourneysScript, err)
	}
	return string(raw)
}

// s4RowBody returns the body of the row function jN() { … } up to the next
// top-level function or section rule.
func s4RowBody(t *testing.T, script, fn string) string {
	t.Helper()
	start := strings.Index(script, "\n"+fn+"() {\n")
	if start < 0 {
		t.Fatalf("row function %s() not found", fn)
	}
	rest := script[start+1:]
	end := strings.Index(rest, "\n}\n")
	if end < 0 {
		t.Fatalf("row function %s() not terminated", fn)
	}
	return rest[:end]
}

func TestS4Journeys_FiveNamedRowsAssertUserVisibleState(t *testing.T) {
	script := readS4Script(t)
	rows := map[string][]string{
		// J1: the status message + condition the user reads, and the
		// session open's explanatory 422. Not a 60s hang then a bare 500.
		"j1": {`"pod creation refused: "*`, `select(.type=="PodCreateFailed")`, `would exceed limit`, `workspace_pod_refused`, `J1 PASS`},
		// J2: the quota error text + limit, and the list that did not grow.
		"j2": {`"workspace quota exceeded"`, `"${limit}" == "1"`, `"${list_total}" == "1"`, `J2 PASS`},
		// J3: the OOM precondition, the interrupted turn's error to its
		// sender, and recovery the user can see (Active + a fresh reply).
		"j3": {`OOMKilled`, `/sessions/${sid}/prompt`, `last_assistant_error "${ws}" "${sid}"`, `"${st}" != "busy"`, `wait_phase "${ws}" Active`, `MOCK-TURN-OK`, `J3 PASS`},
		// J4: provider_error carrying the upstream text; a hung provider
		// ended by the deadline with NO user action as provider_timeout
		// within the budget (#2585, J4b); and a hung provider the user
		// aborts first ends as "aborted" with an idle session (J4c).
		"j4": {`"provider_error"`, `*"S4-UPSTREAM-503"*`, `"provider_timeout"`, `*"Timed out waiting for response headers"*`, `S4_DEADLINE_BUDGET_S`, `"aborted"`, `"idle"`, `/abort`, `J4 PASS`},
		// J5: the refusal text on every action, no list leak, A's workspace intact.
		"j5": {`*"workspace access denied"*`, `"403"`, `DELETE /workspaces/${a_ws}`, `sessions/new`, `J5 PASS`},
	}
	for fn, needles := range rows {
		body := s4RowBody(t, script, fn)
		for _, n := range needles {
			if !strings.Contains(body, n) {
				t.Errorf("%s() must assert %q — each journey asserts the user-visible error state, not an HTTP code alone", fn, n)
			}
		}
	}
	if !strings.Contains(script, `S4_ROWS="${S4_ROWS:-J1 J2 J3 J4 J5}"`) {
		t.Errorf("the default row set must be all five journeys")
	}
}

// TestS4Journeys_RowFailuresPropagate pins the runner: each row runs in a
// subshell (so a die inside it aborts only that row). The subshell must
// exit non-zero when the row recorded a failure. Without that, row_fail
// inside the subshell would be lost and the script would exit 0 on a
// failed row. That would be a silent green, the exact class S4 exists to
// end.
func TestS4Journeys_RowFailuresPropagate(t *testing.T) {
	script := readS4Script(t)
	if !strings.Contains(script, `( failures=(); trap 'j2_restore' EXIT; "${row,,}"; (( ${#failures[@]} == 0 )) )`) {
		t.Fatalf("the row runner must reset failures in the subshell and exit non-zero when the row recorded one")
	}
	if !regexp.MustCompile(`if \(\( \$\{#failures\[@\]\} > 0 \)\); then\n[^\n]*\n\s+exit 1`).MatchString(script) {
		t.Fatalf("the script must exit 1 when any row failed")
	}

	// Execute the runner shape itself: a row that records a failure
	// without dying, and a row that dies, must both surface.
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	prog := `set -euo pipefail
failures=()
row_fail() { failures+=("$1"); }
die() { exit 1; }
j2_restore() { :; }
j1() { row_fail J1 soft; }
j2() { die; }
j3() { :; }
for row in J1 J2 J3; do
  if ! ( failures=(); trap 'j2_restore' EXIT; "${row,,}"; (( ${#failures[@]} == 0 )) ); then
    failures+=("${row}")
  fi
done
echo "${failures[*]}"`
	out, err := exec.Command(bash, "-c", prog).CombinedOutput()
	if err != nil {
		t.Fatalf("runner shape: %v: %s", err, out)
	}
	if got := strings.TrimSpace(string(out)); got != "J1 J2" {
		t.Fatalf("runner must report the soft-failed and the dying row (want \"J1 J2\"), got %q", got)
	}
}

// TestS4Journeys_MockUpstreamBehaviorTable extracts the embedded serve.py
// and executes it, so the behavior the rows depend on is observed.
func TestS4Journeys_MockUpstreamBehaviorTable(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available")
	}
	script := readS4Script(t)
	m := regexp.MustCompile(`(?m)^  serve\.py: \|\n((?:    .*\n|\n)+?)---\n`).FindStringSubmatch(script)
	if m == nil {
		t.Fatalf("mock-llm-s4 serve.py block not found")
	}
	var b strings.Builder
	for _, line := range strings.Split(m[1], "\n") {
		b.WriteString(strings.TrimPrefix(line, "    ") + "\n")
	}
	src := strings.Replace(b.String(), `("0.0.0.0", 8080)`, `("127.0.0.1", 18711)`, 1)
	src = strings.ReplaceAll(src, "time.sleep(90)", "time.sleep(0)")
	path := t.TempDir() + "/serve.py"
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(py, path)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start mock: %v", err)
	}
	defer func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() }()

	base := "http://127.0.0.1:18711/v1"
	client := &http.Client{Timeout: 3 * time.Second}
	var models []byte
	for i := 0; i < 50; i++ {
		resp, err := client.Get(base + "/models")
		if err == nil {
			models, _ = io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	for _, id := range []string{"s4-ok", "s4-5xx", "s4-hang", "s4-slow"} {
		if !strings.Contains(string(models), `"`+id+`"`) {
			t.Errorf("the live catalog must vouch for %q (else the registry never admits it): %s", id, models)
		}
	}
	post := func(model string) (int, string) {
		body := `{"model":"` + model + `","messages":[{"role":"user","content":"x"}]}`
		resp, err := client.Post(base+"/chat/completions", "application/json", strings.NewReader(body))
		if err != nil {
			return 0, err.Error()
		}
		defer func() { _ = resp.Body.Close() }()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(raw)
	}
	if code, body := post("s4-5xx"); code != 503 || !strings.Contains(body, "S4-UPSTREAM-503") {
		t.Errorf("s4-5xx must answer 503 with the S4-UPSTREAM-503 text J4a asserts verbatim; got %d %s", code, body)
	} else {
		var e struct {
			Error struct{ Message string } `json:"error"`
		}
		if json.Unmarshal([]byte(body), &e) != nil || e.Error.Message == "" {
			t.Errorf("the 503 body must be OpenAI-shaped {error:{message}} so the SDK surfaces the text: %s", body)
		}
	}
	for _, model := range []string{"s4-ok", "s4-slow"} {
		if code, body := post(model); code != 200 || !strings.Contains(body, "MOCK-TURN-OK") {
			t.Errorf("%s must answer 200 MOCK-TURN-OK; got %d %s", model, code, body)
		}
	}
	// #2585: the streaming s4-slow (J3's in-flight window) must send its
	// headers at once, so the nightly's first-token deadline never ends
	// it; the content still arrives.
	{
		body := `{"model":"s4-slow","stream":true,"messages":[{"role":"user","content":"x"}]}`
		resp, err := client.Post(base+"/chat/completions", "application/json", strings.NewReader(body))
		if err != nil {
			t.Errorf("streaming s4-slow: %v", err)
		} else {
			raw, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" || !strings.Contains(string(raw), "MOCK-TURN-OK") || !strings.Contains(string(raw), "[DONE]") {
				t.Errorf("streaming s4-slow must answer an SSE stream with MOCK-TURN-OK; got %d %q %s", resp.StatusCode, resp.Header.Get("Content-Type"), raw)
			}
		}
	}
	// s4-hang must not answer within the client timeout.
	if code, _ := post("s4-hang"); code != 0 {
		t.Errorf("s4-hang must hold the call (no response); got HTTP %d", code)
	}
}

// ghCancelledFn is GitHub's status function (British spelling), built by
// concatenation so the repo's misspell auto-fixer leaves it intact.
const ghCancelledFn = "cance" + "lled()"

func TestS4Journeys_NightlyWiring(t *testing.T) {
	raw, err := os.ReadFile("../.github/workflows/e2e-nightly.yml")
	if err != nil {
		t.Fatal(err)
	}
	wf := string(raw)
	i := strings.Index(wf, "id: s4-journeys")
	if i < 0 {
		t.Fatalf("e2e-nightly.yml has no s4-journeys step")
	}
	step := wf[i:]
	if j := strings.Index(step, "\n      - name:"); j > 0 {
		step = step[:j]
	}
	for _, want := range []string{
		"if: ${{ !" + ghCancelledFn + " && steps.helm-install.outcome == 'success' }}",
		"run: bash local/s4-failure-journeys-e2e.sh",
		"S4_TENANT_MEM_MI: 32768",
		"S4_FIRST_TOKEN_S: 30",
	} {
		if !strings.Contains(step, want) {
			t.Errorf("s4-journeys step missing %q", want)
		}
	}
	// #2585: J4b's deadline runs against the install's first-token bound,
	// in lockstep with S4_FIRST_TOKEN_S; the stall bound stays above the
	// streaming s4-slow's 90s gap (J3).
	for _, want := range []string{"--set controller.providerDeadlines.firstTokenSeconds=30", "--set controller.providerDeadlines.stallSeconds=120"} {
		if !strings.Contains(wf, want) {
			t.Errorf("the nightly install must set %q (J4b's provider deadline)", want)
		}
	}
	if !strings.Contains(wf, "--set webhooks.tenantQuota.maxMemoryMiPerTenant=32768") {
		t.Errorf("the nightly install must enable the tenant-quota pod webhook at 32768Mi (J1's admission refusal), in lockstep with S4_TENANT_MEM_MI")
	}
}

// TestS4Journeys_ExecuteSmoke runs the REAL script under the house's
// deterministic curl/kubectl/sleep shims (local/e2e_smoke_helpers_test.go).
// It must traverse the harness setup and every row boundary to its own
// verdict gate with no runtime-abort signature. This catches the
// unbound-variable, command-not-found and pre-row deaths that the needle
// pins above cannot see.
func TestS4Journeys_ExecuteSmoke(t *testing.T) {
	if testing.Short() {
		t.Skip("execution smoke spawns shim processes")
	}
	combined, exitVal := runScriptUnderShims(t, s4JourneysScript, "Active", map[string]string{
		"HARNESS_PASSWORD": "smoke-pw-0000",
	})
	assertSmokeTraversal(t, s4JourneysScript, combined, exitVal, "failing row(s)", "all rows passed")
	for _, reached := range []string{
		"S4 failure journeys: harness setup",
		"mock-llm-s4 upstream deployed",
		"s4-mock provider credential ready",
		"J1 — workspace pod refused at admission",
		"J2 — workspace-limit exceeded on create",
		"J3 — the workspace container is OOM-killed mid-turn",
		"J4 — the provider fails",
		"J5 — user B acts on user A's workspace",
		"S4 failure journeys:",
	} {
		if !strings.Contains(combined, reached) {
			t.Fatalf("died before [%s], a runtime death the needles cannot catch:\n%s", reached, smokeTail(combined))
		}
	}
}

// TestS4Journeys_WorkspaceIDCanonical: ws_id keeps WS_BASE's first 32
// chars and appends a 4-digit suffix. The workspaces.id column is uuid,
// so the base must be a canonical UUID. It must also be assigned BEFORE
// the lib is sourced, because the lib's own default would shadow a later
// ${WS_BASE:-…} (the first probe's collision with the us70 suite).
func TestS4Journeys_WorkspaceIDCanonical(t *testing.T) {
	script := readS4Script(t)
	m := regexp.MustCompile(`(?m)^WS_BASE="\$\{WS_BASE:-([0-9a-f-]+)\}"$`).FindStringSubmatchIndex(script)
	if m == nil {
		t.Fatalf("WS_BASE default assignment not found")
	}
	base := script[m[2]:m[3]]
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`).MatchString(base) {
		t.Fatalf("WS_BASE %q must be a canonical UUID", base)
	}
	if base == "e2e5d000-0000-4000-8000-000000000000" {
		t.Fatalf("WS_BASE must differ from the us70 suite's default (shared cluster)")
	}
	if src := strings.Index(script, `source "${SCRIPT_DIR}/lib/us70-common.sh"`); src < 0 || m[0] > src {
		t.Fatalf("WS_BASE must be assigned BEFORE sourcing us70-common.sh (the lib's default shadows a later :- default)")
	}
}
