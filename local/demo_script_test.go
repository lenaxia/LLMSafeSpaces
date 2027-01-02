// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package local_test

// demo_script_test.go — structure pins for local/demo.sh (issue #2305,
// Phase 0 "make demo"), same philosophy as s5_kind_script_test.go and
// dev_preview_script_test.go: the script is CI glue on a real kind
// cluster; what is pinnable deterministically without one is the
// structure past failures actually broke — the phase order, the
// bootstrap delegation (env passthrough + the frontend values override
// riding the SAME helm install), the reuse-not-reimplementation of
// test.sh's suspend/resume persistence assertion, and a browser URL
// derived from what the chart actually exposes (verified against
// helm/templates/frontend-service.yaml, not invented).

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
)

const demoScript = "demo.sh"

func mustReadDemo(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(raw)
}

func TestDemoScript_BashSyntax(t *testing.T) {
	bash := requireBash(t)
	out, err := exec.Command(bash, "-n", demoScript).CombinedOutput()
	if err != nil {
		t.Fatalf("bash -n failed: %v: %s", err, out)
	}
}

// TestDemoScript_PhaseOrder pins the charter's phase order: prerequisites
// → idempotent bootstrap with the frontend enabled → workspace + chat →
// the surfaced persistence moment → the printed browser URL + teardown
// hint. A phase collapsing into another (or the URL printing before the
// moment) is exactly the demo-shaped regression this file exists for.
func TestDemoScript_PhaseOrder(t *testing.T) {
	src := mustReadDemo(t, demoScript)
	phases := []string{
		`log "Phase 0/4 — prerequisite checks"`,
		`log "Phase 1/4 — bootstrap (delegating to local/bootstrap.sh, frontend enabled)"`,
		`log "Phase 2/4 — demo workspace + one real chat exchange (delegating to local/test.sh)"`,
		`log "Phase 3/4 — THE MOMENT: suspend → resume → it remembers"`,
		`log "Phase 4/4 — the browser URL (port-forward of what the install exposes)"`,
	}
	last := -1
	for _, p := range phases {
		i := strings.Index(src, p)
		if i < 0 {
			t.Fatalf("phase log line missing or reworded: %q", p)
		}
		if i <= last {
			t.Fatalf("phases out of order: %q at %d after %d", p, i, last)
		}
		last = i
	}
	// The moment banner and the final URL block must come after their
	// phase log lines (the surfacing, not the log line, is the deliverable).
	moment := strings.Index(src, "THE MOMENT — suspend → resume → it remembers")
	url := strings.Index(src, `Browser URL:`)
	if moment < 0 || url < 0 || moment > url {
		t.Fatalf("the moment banner must precede the printed browser URL (moment=%d url=%d)", moment, url)
	}
}

// TestDemoScript_Prerequisites pins Phase 0's four named prerequisites.
func TestDemoScript_Prerequisites(t *testing.T) {
	src := mustReadDemo(t, demoScript)
	if !strings.Contains(src, "for cmd in docker kind kubectl helm") {
		t.Fatal("phase 0 must check docker, kind, kubectl, helm in its command loop")
	}
	if !strings.Contains(src, "die \"$cmd not found in PATH") {
		t.Fatal("a missing prerequisite must die loudly (bootstrap.sh's convention)")
	}
}

// TestDemoScript_WorkspaceNameIsUUID pins the demo workspace default
// against test.sh's own contract: the workspace name MUST be a UUID (the
// API casts it to Postgres uuid; test.sh seeds the metadata row with the
// same string under ON_ERROR_STOP). A "demo"-flavored default that does
// not parse as a UUID dies mid-Phase-2 — review round 1's finding 1.
func TestDemoScript_WorkspaceNameIsUUID(t *testing.T) {
	src := mustReadDemo(t, demoScript)
	m := regexp.MustCompile(`DEMO_WORKSPACE_NAME="\$\{WORKSPACE_NAME:-(.*)\}"`).FindStringSubmatch(src)
	if m == nil {
		t.Fatal("DEMO_WORKSPACE_NAME default not found in the expected form")
	}
	if _, err := uuid.Parse(m[1]); err != nil {
		t.Fatalf("demo workspace default %q must be a valid UUID (test.sh seeds it as workspaces.id): %v", m[1], err)
	}
}

// TestDemoScript_BootstrapDelegation pins the delegation contract: the
// demo RUNS local/bootstrap.sh (no parallel re-implementation), passes
// the documented env through (cluster identity + every SKIP_*), and the
// frontend enablement rides the SAME helm install through bootstrap's
// HELM_EXTRA_ARGS hook — so a bootstrap re-run can never flip the
// frontend back off mid-demo.
func TestDemoScript_BootstrapDelegation(t *testing.T) {
	src := mustReadDemo(t, demoScript)
	delegation := `bash "${SCRIPT_DIR}/bootstrap.sh"`
	if !strings.Contains(src, delegation) {
		t.Fatalf("demo must delegate bootstrap to %q", delegation)
	}
	for _, passthrough := range []string{
		`CLUSTER_NAME="${CLUSTER_NAME}"`,
		`IMAGE_TAG="${IMAGE_TAG}"`,
		`SKIP_BUILD="${SKIP_BUILD:-0}"`,
		`SKIP_CERT_MANAGER="${SKIP_CERT_MANAGER:-0}"`,
		`SKIP_DEPS="${SKIP_DEPS:-0}"`,
		`SKIP_RUNTIME_BUILD="${SKIP_RUNTIME_BUILD:-0}"`,
		`HELM_EXTRA_ARGS="${DEMO_HELM_ARGS}"`,
	} {
		if !strings.Contains(src, passthrough) {
			t.Errorf("bootstrap delegation lost env passthrough: %s", passthrough)
		}
	}
	// The hook side must exist too: bootstrap.sh's helm upgrade appends
	// HELM_EXTRA_ARGS verbatim.
	bootstrap := mustReadDemo(t, "bootstrap.sh")
	if !strings.Contains(bootstrap, `${HELM_EXTRA_ARGS:+${HELM_EXTRA_ARGS}}`) {
		t.Error("bootstrap.sh must append HELM_EXTRA_ARGS to the phase-6 helm install (the demo's delegation hook)")
	}
}

// TestDemoScript_FrontendValuesOverride pins the demo's values override.
// Since S8 the chart ships frontend.enabled=true, but local/bootstrap.sh
// opts out (it builds no frontend image), so the demo's override must
// still re-enable it AFTER bootstrap's opt-out (later --set wins).
func TestDemoScript_FrontendValuesOverride(t *testing.T) {
	src := mustReadDemo(t, demoScript)
	for _, pin := range []string{
		"--set frontend.enabled=true",
		"--set frontend.image.repository=llmsafespaces/frontend",
		"--set frontend.image.tag=${IMAGE_TAG}",
		"--set frontend.apiBaseUrl=http://localhost:${DEMO_API_PORT}/api/v1",
		"--set api.config.security.allowedOrigins[0]=http://localhost:${DEMO_FRONTEND_PORT}",
		"--set api.config.security.allowCredentials=true",
		"--set terminal.allowedOrigins[0]=http://localhost:${DEMO_FRONTEND_PORT}",
	} {
		if !strings.Contains(src, pin) {
			t.Errorf("demo lost its frontend values override: %s", pin)
		}
	}
	// S8: the chart default is ON; bootstrap opts out BEFORE the
	// HELM_EXTRA_ARGS hook, so the demo's re-enable wins.
	values := mustReadDemo(t, filepath.Join("..", "helm", "values.yaml"))
	if regexp.MustCompile(`(?m)^frontend:\n  enabled: true`).FindString(values) == "" {
		t.Error("helm/values.yaml must ship frontend.enabled=true (S8, settings audit 05 §5.1)")
	}
	boot := mustReadDemo(t, filepath.Join("..", "local", "bootstrap.sh"))
	optOut := strings.Index(boot, `--set "frontend.enabled=false" \`)
	hook := strings.Index(boot, "${HELM_EXTRA_ARGS:+${HELM_EXTRA_ARGS}}")
	if optOut < 0 || hook < 0 || optOut > hook {
		t.Error("local/bootstrap.sh must opt out of the frontend BEFORE the HELM_EXTRA_ARGS hook (so the demo's --set frontend.enabled=true wins)")
	}
}

// TestDemoScript_FrontendBuildContext pins the frontend image build's
// context: the frontend/ directory (the Dockerfile COPYs package.json
// from the context root and no package.json exists at the repo root) —
// the same shape CI builds with (context: ./frontend). A repo-root
// context fails the COPY and Phase 1 dies before bootstrap ever runs
// (review round 1's finding 2).
func TestDemoScript_FrontendBuildContext(t *testing.T) {
	src := mustReadDemo(t, demoScript)
	build := regexp.MustCompile(`(?s)docker build .*?-t "\$\{FRONTEND_IMAGE\}" "([^"]+)"`).FindStringSubmatch(src)
	if build == nil {
		t.Fatal("demo's frontend docker build line not found in the expected form")
	}
	if !strings.HasSuffix(build[1], "/frontend") {
		t.Fatalf("frontend build context must be the frontend/ directory (the Dockerfile COPYs package.json from the context root), got %q", build[1])
	}
	// And that context must agree with how CI builds the same image —
	// drift on either side is a build that works in one place only.
	ci, err := os.ReadFile(filepath.Join("..", ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(ci), "context: ./frontend") {
		t.Error("ci.yml must build the frontend with context ./frontend — the demo's context pin depends on the agreement")
	}
}

// TestDemoScript_ReusesTestShNotReimplements pins the reuse contract:
// the workspace + chat + suspend/resume arc is delegated to local/test.sh,
// and the demo's surfacing greps match test.sh's actual ok-lines (drift
// on either side — demo re-implementing the arc, or test.sh rewording an
// ok-line — fails here). The demo must not patch workspaces itself.
func TestDemoScript_ReusesTestShNotReimplements(t *testing.T) {
	src := mustReadDemo(t, demoScript)
	if !strings.Contains(src, `bash "${SCRIPT_DIR}/test.sh" 2>&1 | tee "${DEMO_LOG}"`) {
		t.Fatal("demo must delegate the workspace/chat/suspend/resume arc to local/test.sh, teeing the transcript")
	}
	if strings.Contains(src, "patch workspace") {
		t.Error("demo must not patch workspaces itself — test.sh owns the suspend/resume assertions")
	}

	testSh := mustReadDemo(t, "test.sh")
	// Every pattern the demo greps out of the transcript must be a real
	// ok-line in test.sh (the step-8 assertion included).
	for _, pat := range []string{
		"Workspace reached phase=Active",
		"created session via API proxy",
		"prompt round-trip: assistant replied",
		"Workspace suspended after",
		"Workspace pod deleted after",
		"Workspace back to Active after",
		// THE MOMENT: test.sh's step-8 assertion, surfaced not re-run.
		"session history persisted across suspend/resume",
	} {
		if !strings.Contains(src, `grep -m1 "`+pat+`"`) {
			t.Errorf("demo must surface test.sh's %q line from the transcript", pat)
		}
		if !strings.Contains(testSh, pat) {
			t.Errorf("surfaced pattern %q no longer matches test.sh — the contract drifted", pat)
		}
	}
}

// TestDemoScript_BrowserURLFromChartExposure pins that the printed URL
// is derived from what the install actually exposes: the frontend
// Service the chart creates (llmsafespaces-frontend, ClusterIP, Service
// port 80 → container 8080) and the API Service (port 8080) — checked
// against the templates, not invented.
func TestDemoScript_BrowserURLFromChartExposure(t *testing.T) {
	src := mustReadDemo(t, demoScript)

	feSvc := mustReadDemo(t, filepath.Join("..", "helm", "templates", "frontend-service.yaml"))
	if !strings.Contains(feSvc, `{{ include "llmsafespaces.fullname" . }}-frontend`) {
		t.Fatal("frontend-service.yaml must name the Service <fullname>-frontend (the demo's forward target)")
	}
	if !strings.Contains(feSvc, "port: 80") {
		t.Fatal("frontend Service must expose port 80 (the demo forwards local:80)")
	}
	for _, pin := range []string{
		`"svc/${RELEASE_NAME}-frontend" "${DEMO_FRONTEND_PORT}:80"`,
		`"svc/${RELEASE_NAME}-api" "${DEMO_API_PORT}:8080"`,
		`http://localhost:${DEMO_FRONTEND_PORT}`,
	} {
		if !strings.Contains(src, pin) {
			t.Errorf("demo's forward/URL shape drifted from the chart's exposure: %s", pin)
		}
	}
	// RELEASE_NAME must match bootstrap.sh's (the rendered Service name
	// is <release>-frontend on BOTH sides of the delegation).
	bootstrap := mustReadDemo(t, "bootstrap.sh")
	if !strings.Contains(bootstrap, `RELEASE_NAME="llmsafespaces"`) ||
		!strings.Contains(src, `RELEASE_NAME="llmsafespaces"`) {
		t.Error("demo and bootstrap must agree on RELEASE_NAME (the forwarded Service name renders from it)")
	}
}

// TestDemoScript_PortDefaultsDontCollideWithTestSh pins the deliberate
// port split: test.sh owns 18080 (it starts AND kills its own forward
// there); the demo's browser-facing API forward must default elsewhere
// or the two fight for the bind.
func TestDemoScript_PortDefaultsDontCollideWithTestSh(t *testing.T) {
	src := mustReadDemo(t, demoScript)
	testSh := mustReadDemo(t, "test.sh")
	demoAPI := regexp.MustCompile(`DEMO_API_PORT="\$\{DEMO_API_PORT:-(\d+)\}"`).FindStringSubmatch(src)
	testAPI := regexp.MustCompile(`PORTFWD_PORT="\$\{PORTFWD_PORT:-(\d+)\}"`).FindStringSubmatch(testSh)
	if demoAPI == nil || testAPI == nil {
		t.Fatal("port defaults not found in the expected form")
	}
	if demoAPI[1] == testAPI[1] {
		t.Fatalf("DEMO_API_PORT default %s collides with test.sh's PORTFWD_PORT %s — the forwards fight for the bind", demoAPI[1], testAPI[1])
	}
}

// TestDemoScript_IdempotencyGuards pins the re-run convergence: the
// cluster-exists guard (bootstrap's own shape), the stale-forward kill
// before a new forward, the SKIP_FRONTEND_BUILD image reuse, and the
// --stop-forwards lifecycle.
func TestDemoScript_IdempotencyGuards(t *testing.T) {
	src := mustReadDemo(t, demoScript)
	for _, pin := range []string{
		`if kind get clusters 2>&1 | grep -qx "${CLUSTER_NAME}"; then`,
		`stop_stale_forward "${pidfile}"`,
		`SKIP_FRONTEND_BUILD:-0`,
		`[ "${1:-}" = "--stop-forwards" ]`,
	} {
		if !strings.Contains(src, pin) {
			t.Errorf("demo lost an idempotency guard: %s", pin)
		}
	}
}

// TestDemoScript_StopForwardsKillsStalePid executes the REAL
// --stop-forwards path against a live sleep process recorded in the
// pidfile — the only demo leg runnable without a cluster, and the one
// every re-run and teardown depends on.
func TestDemoScript_StopForwardsKillsStalePid(t *testing.T) {
	bash := requireBash(t)
	dir := t.TempDir()
	pfDir := filepath.Join(dir, "llmsafespaces-demo")
	if err := os.MkdirAll(pfDir, 0o755); err != nil {
		t.Fatal(err)
	}

	sleep := exec.Command("sleep", "30")
	if err := sleep.Start(); err != nil {
		t.Skipf("could not start a sleeper: %v", err)
	}
	defer func() { _ = sleep.Process.Kill() }()

	pidfile := filepath.Join(pfDir, "frontend.pf.pid")
	if err := os.WriteFile(pidfile, []byte(strconv.Itoa(sleep.Process.Pid)), 0o644); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(bash, demoScript, "--stop-forwards")
	cmd.Env = append(os.Environ(), "TMPDIR="+dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("--stop-forwards failed: %v: %s", err, out)
	}

	// The sleeper must be dead (kill -0 fails) and the pidfile removed.
	if err := sleep.Wait(); err == nil {
		t.Fatalf("stale forward pid %d survived --stop-forwards", sleep.Process.Pid)
	}
	if _, err := os.Stat(pidfile); !os.IsNotExist(err) {
		t.Errorf("pidfile must be removed after --stop-forwards (still there: %v)", err)
	}
}

// TestDemoScript_TeardownReference pins the ending: the demo prints the
// teardown command (make demo-teardown) and the manual equivalents.
func TestDemoScript_TeardownReference(t *testing.T) {
	src := mustReadDemo(t, demoScript)
	for _, pin := range []string{
		"make demo-teardown",
		"--stop-forwards",
		"./local/teardown.sh",
	} {
		if !strings.Contains(src, pin) {
			t.Errorf("demo must point at its teardown path: %s", pin)
		}
	}
}

// TestDemoScript_MakefileTargets pins the entry point: `make demo` runs
// local/demo.sh, `make demo-teardown` stops the forwards and delegates
// the cluster removal to local/teardown.sh, both .PHONY.
func TestDemoScript_MakefileTargets(t *testing.T) {
	mk := mustReadDemo(t, filepath.Join("..", "Makefile"))
	for _, pin := range []string{
		"demo:\n\tbash local/demo.sh",
		"demo-teardown:\n\tbash local/demo.sh --stop-forwards\n\tbash local/teardown.sh",
	} {
		if !strings.Contains(mk, pin) {
			t.Errorf("Makefile target drifted: %q", strings.ReplaceAll(pin, "\n\t", " "))
		}
	}
	ph := func() string {
		i := strings.Index(mk, ".PHONY:")
		if i < 0 {
			t.Fatal("Makefile .PHONY directive not found")
		}
		end := strings.Index(mk[i:], "\n\n")
		if end < 0 {
			end = len(mk)
		} else {
			end = i + end
		}
		return mk[i:end]
	}()
	words := map[string]bool{}
	for _, w := range strings.Fields(strings.ReplaceAll(ph, "\\", " ")) {
		words[strings.TrimPrefix(w, ".PHONY:")] = true
	}
	for _, target := range []string{"demo", "demo-teardown"} {
		if !words[target] {
			t.Errorf("Makefile .PHONY must list %s", target)
		}
	}
}

// TestBootstrapScript_SkipBuildCarriesDeliveryPins pins the SKIP_BUILD
// re-run contract: phase 6 --sets the digest-pinned delivery refs on
// every install, so a skip can neither leave them unbound (the pre-fix
// unbound-variable abort under set -u) nor reset them empty (an
// unpinned install) — it must carry them from the release's own values
// and die loudly when no release exists yet. SKIP_* passthrough from
// the demo is only honest if this leg actually works.
func TestBootstrapScript_SkipBuildCarriesDeliveryPins(t *testing.T) {
	bootstrap := mustReadDemo(t, "bootstrap.sh")
	for _, pin := range []string{
		`helm --kube-context "kind-${CLUSTER_NAME}" get values "${RELEASE_NAME}" -n "${NS}" -o json`,
		`die "SKIP_BUILD=1 needs an existing release to carry the delivery pins from — re-run without SKIP_BUILD"`,
		`command -v python3 >/dev/null 2>&1 ||`,
		`die "python3 not found in PATH (SKIP_BUILD needs it to carry the delivery pins). Install it and re-run."`,
		`AGENTD_REF=$(delivery_pin agentdDelivery image)`,
		`OPENCODE_REF=$(delivery_pin opencodeDelivery image)`,
		`PI_REF=$(delivery_pin piDelivery image)`,
		`[ -n "${_pin}" ] || die "release values carry no delivery pin — re-run without SKIP_BUILD"`,
	} {
		if !strings.Contains(bootstrap, pin) {
			t.Errorf("bootstrap's SKIP_BUILD leg lost its pin carry-forward: %s", pin)
		}
	}
}

// TestBootstrapScript_SkipBuildPinExtraction executes the REAL
// delivery_pin extraction from bootstrap.sh against release-shaped JSON
// (the only part of the SKIP_BUILD leg runnable without a cluster):
// present pins come through verbatim, absent ones read empty so the
// guard loop's die fires — never a garbage ref.
func TestBootstrapScript_SkipBuildPinExtraction(t *testing.T) {
	bash := requireBash(t)
	bootstrap := mustReadDemo(t, "bootstrap.sh")
	start := strings.Index(bootstrap, "delivery_pin() {")
	end := strings.Index(bootstrap, "AGENTD_REF=$(delivery_pin agentdDelivery image)")
	if start < 0 || end < 0 || end < start {
		t.Fatal("delivery_pin extraction not found in bootstrap.sh — did the SKIP_BUILD leg change shape?")
	}
	fn := bootstrap[start:end]

	release := `{"controller":{"piDelivery":{"image":"localhost:5001/llmsafespaces/pi:dev@sha256:1","binarySHA256Amd64":"aabb"}}}`
	script := "RELEASE_VALUES=" + shQuote(release) + "\n" + fn + "\n" +
		`echo "pi_ref=$(delivery_pin piDelivery image) pi_sha=$(delivery_pin piDelivery binarySHA256Amd64) agentd=$(delivery_pin agentdDelivery image)"` + "\n"
	out, err := exec.Command(bash, "-c", script).CombinedOutput()
	if err != nil {
		t.Fatalf("delivery_pin execution failed: %v: %s", err, out)
	}
	want := "pi_ref=localhost:5001/llmsafespaces/pi:dev@sha256:1 pi_sha=aabb agentd="
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("delivery_pin output drifted:\n got: %s\nwant: %s", strings.TrimSpace(string(out)), want)
	}
}
