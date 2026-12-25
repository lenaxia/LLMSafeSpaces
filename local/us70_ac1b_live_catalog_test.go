// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package local_test

// us70_ac1b_live_catalog_test.go — born-red pin for the e2e-nightly
// test-stage red of 2026-12-23/12-24 (runs 51384336140/51625545452),
// step "Run secret-delivery e2e rows", cell `local/us-70-secret-delivery-e2e.sh`
// AC-1b (registry_admits "ac1b-stub" "stub-model-1" 120).
//
// The failure: the row created its stub credential with an unreachable
// baseURL (http://127.0.0.1:9/v1) on the PRE-#1575 premise that "the
// enricher's /models fetch fails and the allowlist render is the model
// source". #1575 (2026-10-06, r2/r3) replaced that contract: a
// custom-endpoint credential's model is delivered iff the provider's
// LIVE CATALOG vouches for it — no synthesis on fetch failure (the
// enricher logs its degrade and leaves the provider with an EMPTY
// model list; pkg/secrets/injection.go applyModelAllowlist: "a stored
// list would SUPPRESS the pod-side fetch"). The registry therefore
// could never admit stub-model-1 and the row died on every nightly
// since 2026-10-06 (observed live 11-14→12-24 across the
// 1.18.15/1.18.35/2.4.5/2.5.1 pins). The fix ports the row (and AC-1c,
// whose stub carried the same stale premise) to the live-catalog
// contract: the shared mock-llm upstream serves GET /v1/models
// vouching for every allowlisted id. Ground truth 2026-12-25 (sandbox,
// live opencode 2.5.1 serve): a config-fed provider block IS admitted
// by GET /api/model once the config carries the model.

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"
)

const us70DeliveryScriptPath = "us-70-secret-delivery-e2e.sh"

func mustReadUs70Delivery(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(us70DeliveryScriptPath)
	if err != nil {
		t.Fatalf("read %s: %v", us70DeliveryScriptPath, err)
	}
	return string(raw)
}

// TestUS70AC1bStubUsesALiveCatalog pins the #1575 port: every registry
// row's stub credential must point at the reachable mock upstream whose
// catalog vouches for its allowlisted id — never the pre-#1575
// unreachable-stub premise (which deterministically starves the
// registry).
func TestUS70AC1bStubUsesALiveCatalog(t *testing.T) {
	script := mustReadUs70Delivery(t)

	for _, row := range []struct{ slug, model string }{
		{"ac1b-stub", "stub-model-1"},
		{"ac1c-stub", "late-model-1"},
		{"ac1d-stub", "mock-model-1"},
	} {
		re := regexp.MustCompile(`create_stub_credential "` + row.slug + `" "` + regexp.QuoteMeta(row.model) + `" "http://mock-llm\.\$\{NS\}\.svc/v1"`)
		if !re.MatchString(script) {
			t.Fatalf("row %s must create its credential against the reachable mock-llm catalog (create_stub_credential %q %q \"http://mock-llm.${NS}.svc/v1\") — under the #1575 live-catalog contract an unreachable stub leaves the provider with an empty model list and the registry can never admit %s", row.slug, row.slug, row.model, row.model)
		}
	}
	// The unreachable stub must not return as CODE (comments describing
	// the historical premise are fine): strip `#` comments before the
	// assertion.
	var code strings.Builder
	for _, line := range strings.Split(script, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") {
			continue
		}
		code.WriteString(line + "\n")
	}
	if strings.Contains(code.String(), "127.0.0.1:9") {
		t.Fatalf("the unreachable 127.0.0.1:9 stub baseURL must not return as code — it is the exact cell that made AC-1b red on every nightly since 2026-10-06 (the pre-#1575 synthesis premise)")
	}
}

// TestUS70MockCatalogVouchesEveryRegistryModel executes the embedded
// mock serve.py for real (python3) and pins that its GET /v1/models
// catalog vouches for EVERY id the registry rows allowlist — the
// enricher fetches exactly this endpoint pod-side.
func TestUS70MockCatalogVouchesEveryRegistryModel(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available")
	}
	script := mustReadUs70Delivery(t)

	// Extract the serve.py block from the YAML heredoc (4-space indent).
	m := regexp.MustCompile(`(?m)^  serve\.py: \|\n((?:    .*\n|\n)+?)---\n`).FindStringSubmatch(script)
	if m == nil {
		t.Fatalf("mock-llm configmap's serve.py block not found in %s", us70DeliveryScriptPath)
	}
	var b strings.Builder
	for _, line := range strings.Split(m[1], "\n") {
		b.WriteString(strings.TrimPrefix(line, "    ") + "\n")
	}
	tmp := t.TempDir() + "/serve.py"
	if err := os.WriteFile(tmp, []byte(b.String()), 0o644); err != nil {
		t.Fatalf("write extracted serve.py: %v", err)
	}

	cmd := exec.Command(py, tmp)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start serve.py: %v", err)
	}
	defer func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() }()

	// Poll the /v1/models catalog the enricher fetches ({baseURL}/models
	// with baseURL http://mock-llm.../v1 → /v1/models).
	var body []byte
	for i := 0; i < 30; i++ {
		out, err := exec.Command("curl", "-sfm", "2", "http://127.0.0.1:8080/v1/models").Output()
		if err == nil {
			body = out
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if body == nil {
		t.Fatalf("the mock's catalog endpoint never answered GET /v1/models — the mock handled POST only until the 2026-12-25 triage; without this handler the enricher's fetch fails and no registry row can pass")
	}

	for _, id := range []string{"stub-model-1", "mock-model-1", "late-model-1"} {
		if !strings.Contains(string(body), `"`+id+`"`) {
			t.Fatalf("the mock catalog must vouch for %q (a registry row allowlists it); got: %s", id, body)
		}
	}
}

// TestUS70MockDeploysBeforeAC1b pins the ordering move: the shared mock
// upstream must deploy BEFORE the AC-1b row (AC-1b binds its credential
// cold, then the pod's enricher fetches the catalog at startup), and
// the AC-1d section must not re-apply it (one apply, one rollout gate).
func TestUS70MockDeploysBeforeAC1b(t *testing.T) {
	script := mustReadUs70Delivery(t)

	mockApply := strings.Index(script, "<<'MOCK'")
	ac1b := strings.Index(script, `log "AC-1b — llm-provider credential bound before Active`)
	if mockApply < 0 || ac1b < 0 {
		t.Fatalf("mock apply (%d) or AC-1b row (%d) not found", mockApply, ac1b)
	}
	if mockApply > ac1b {
		t.Fatalf("the mock-llm upstream must deploy BEFORE the AC-1b row — AC-1b's pod boot fetches the live catalog at startup; a late deploy starves the fetch")
	}
	if strings.Count(script, "<<'MOCK'") != 1 {
		t.Fatalf("the mock upstream must be applied exactly once (got %d) — the AC-1d duplicate was moved, not copied", strings.Count(script, "<<'MOCK'"))
	}
	if !strings.Contains(script, "rollout status deployment/mock-llm") {
		t.Fatalf("the moved mock apply lost its rollout-status gate")
	}
}
