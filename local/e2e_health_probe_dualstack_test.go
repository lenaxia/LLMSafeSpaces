// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package local_test

// e2e_health_probe_dualstack_test.go — born-red pin for the e2e-nightly
// test-stage red of 2026-12-23/12-24 (runs 51384336140/51625545452),
// step "Run e2e test suite", cell `local/test.sh` Test 5/9.
//
// The failure: the opencode 2.4.5 → 2.5.1 automated bump (#2350, merged
// 2026-12-23 11:01 UTC — the 16:39 UTC nightly was the first run against
// it) deleted the V1 GET /global/health route. 2.x's web-app HTML
// catch-all answers the dead route with the SPA shell — a 200 that is
// NOT a health verdict — so the probe's `*healthy*true*` case never
// matched and the step died with "opencode serve did not respond
// healthy" on every 2.5.1 nightly. The platform's supervisor already
// speaks the right surface (cmd/workspace-agentd/client.go IsHealthy,
// the 2.4.5 port #2238): 2.x verdict = GET /api/info, 200 + strict
// JSON with a non-empty version; V1 verdict = GET /global/health,
// {"healthy":true,...}. The script must mirror that dual-stack
// dispatch — the bump gate (#2269) covers the Adapter/seam surface and
// cannot see this script, so the pin lives here.

import (
	"os"
	"strings"
	"testing"
)

func mustReadTestSh(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(testShScript)
	if err != nil {
		t.Fatalf("read %s: %v", testShScript, err)
	}
	return string(raw)
}

// TestTestShHealthProbeHasThe2xInfoArm pins the 2.x health verdict arm:
// the probe must attempt GET /api/info (authed) and accept a
// strict-decodable version string as healthy. Born red before the fix —
// the probe only spoke the V1 /global/health route, which 2.x deleted.
func TestTestShHealthProbeHasThe2xInfoArm(t *testing.T) {
	script := mustReadTestSh(t)

	const infoArm = "http://127.0.0.1:4096/api/info"
	if !strings.Contains(script, infoArm) {
		t.Fatalf("test.sh's opencode health probe never asks GET /api/info — the 2.x health verdict (client.go isHealthyV2). On an opencode 2.x pin /global/health is deleted and the web-app HTML catch-all answers it (a 200 that is NOT healthy), so the row dies on every 2.x nightly: %s", infoArm)
	}
	if !strings.Contains(script, `.version // empty`) {
		t.Fatalf("the /api/info verdict must decode a strict version string (jq '.version // empty'), mirroring client.go's decodeStrict — an HTML catch-all body must never read as healthy")
	}
}

// TestTestShHealthProbeKeepsTheV1Arm pins the mixed-fleet arm: the V1
// /global/health JSON verdict stays for 1.x-pinned binaries (the
// 1.18.35 rollback posture; the supervisor's IsHealthy keeps the
// byte-identical V1 arm too).
func TestTestShHealthProbeKeepsTheV1Arm(t *testing.T) {
	script := mustReadTestSh(t)

	if !strings.Contains(script, "http://127.0.0.1:4096/global/health") {
		t.Fatalf("test.sh's health probe dropped the V1 /global/health arm — the mixed-fleet posture (1.x pins answer /global/health, not /api/info) must stay green")
	}
}

// TestTestShHealthProbe2xArmBeforeV1 pins the dispatch order: the 2.x
// /api/info attempt must precede the V1 fallback so a 2.x server is
// never asked the dead route first (which would only burn a warn + a
// log dump), and the failure die names the dual-stack.
func TestTestShHealthProbe2xArmBeforeV1(t *testing.T) {
	script := mustReadTestSh(t)

	infoIdx := strings.Index(script, "http://127.0.0.1:4096/api/info")
	v1Idx := strings.Index(script, "http://127.0.0.1:4096/global/health")
	if infoIdx < 0 || v1Idx < 0 {
		t.Fatalf("both health arms must exist (info=%d, v1=%d)", infoIdx, v1Idx)
	}
	if infoIdx > v1Idx {
		t.Fatalf("the 2.x /api/info arm must be attempted BEFORE the V1 /global/health fallback (mirror client.go IsHealthy's generation dispatch)")
	}
	const dieMsg = "neither the 2.x /api/info verdict nor the V1 /global/health JSON"
	if !strings.Contains(script, dieMsg) {
		t.Fatalf("the probe's die message must name both verdicts so the next red run is diagnosable from the log alone: %q", dieMsg)
	}
}
