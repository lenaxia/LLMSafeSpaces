// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package local_test

// e2e_health_probe_test.go — born-red pin for the e2e-nightly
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
// speaks the right surface (cmd/workspace-agentd/client.go IsHealthy):
// GET /api/info, 200 + strict JSON with a non-empty version. The script
// must mirror it — the bump gate (#2269) covers the Adapter/seam surface
// and cannot see this script, so the pin lives here. (The 1.x
// /global/health fallback went with opencode 1.x support.)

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

// TestTestShHealthProbeHasNo1xArm pins the 2.x-only probe: opencode 1.x
// is unsupported (agentd refuses it at boot), so the /global/health
// fallback must not come back — on 2.x that route is the HTML catch-all.
func TestTestShHealthProbeHasNo1xArm(t *testing.T) {
	script := mustReadTestSh(t)

	if strings.Contains(script, "http://127.0.0.1:4096/global/health") {
		t.Fatalf("test.sh's health probe asks the 1.x /global/health route again — opencode 1.x is unsupported; GET /api/info is the only verdict")
	}
}
