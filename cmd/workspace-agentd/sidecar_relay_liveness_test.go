// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// sidecar_relay_liveness_test.go — tsk-savvy-javelin-recants: sidecar
// mode runs US-72.4 relay liveness through the shared authority-loop
// table. Before, the sidecar wired no monitor: healthz/readyz/statusz
// carried no relay slice and the controller's SecretsDelivery never saw
// a relay degrade or the applied relay revision.
//
// The degraded semantics pinned here (every topology):
//   - relay-only off / raw batch: relay slice present=false, no
//     warning, Healthy + Ready — an intentionally absent relay is never
//     a fault;
//   - relay-only on, healthy: present + reachable + applied revision;
//   - relay-only on, degraded: a degraded:<code> warning, Healthy and
//     Ready stay true (no liveness kill over the relay).

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	sec "github.com/lenaxia/llmsafespaces/pkg/secrets"
)

// TestSidecarRelayLiveness_WiredBeforeTheTableAndTheMuxes pins the
// sidecar call site: the monitor lands on deps BEFORE the table starts
// it and before wireHTTPServers builds healthz from deps (a later
// assignment would serve relay=nil forever), and carries no
// first-Present scrub hook (the sidecar's /workspace is read-only; the
// supervisor runs the scrub).
func TestSidecarRelayLiveness_WiredBeforeTheTableAndTheMuxes(t *testing.T) {
	body := entryFuncBody(t, "sidecar_mode.go", "runSidecarCommand")
	assign := strings.Index(body, "deps.relayLiveness = newRelayLivenessMonitor(bootstrapSecretsOutFromEnv(), nil)")
	table := strings.Index(body, "startAuthorityLoops(bgCtx, authorityLoopInputs{authority: sidecarAuthority, client: client, relayLiveness: deps.relayLiveness, wg: &bgWg}")
	muxes := strings.Index(body, "wireHTTPServers(bgCtx, &bgWg, deps)")
	require.GreaterOrEqual(t, assign, 0, "runSidecarCommand must wire the relay liveness monitor into deps")
	require.GreaterOrEqual(t, table, 0, "runSidecarCommand must hand deps.relayLiveness to the authority-loop table")
	require.Greater(t, table, assign, "the monitor must exist before the table starts it")
	require.Greater(t, muxes, assign, "healthz is built from deps: the monitor must be assigned first")
	require.NotContains(t, body, "newRelayLivenessMonitorWithHook",
		"no first-Present scrub in the sidecar: its /workspace is read-only (the supervisor scrubs)")
}

// relayOnlyStarters arms only the real relay liveness starter.
func relayOnlyStarters() authorityLoopStarters {
	return authorityLoopStarters{
		reseed:        func(context.Context, *sessionstate.Authority, sessionstate.ReseedReason) {},
		watchdog:      func(context.Context, string, *sessionstate.Authority, time.Duration) {},
		publisher:     func(context.Context, *sessionstate.Authority) {},
		zombieSweeper: func(context.Context, *OpenCodeClient) {},
		zombieArmed:   func() bool { return false },
		relayLiveness: startRelayLiveness,
	}
}

// bootSidecarRelay runs the sidecar wiring shape for real: deps carries
// the monitor, the table starts the production loop, and the healthz /
// readyz handlers are built from deps.
func bootSidecarRelay(t *testing.T, topo agentdTopology, batchPath string) serverDeps {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	t.Cleanup(func() { cancel(); wg.Wait() })
	deps := serverDeps{
		startedAt: time.Now(),
		healthCache: func() *healthzCache {
			c := newHealthzCache()
			c.snapshot.Store(&healthzCacheSnapshot{Initialized: true, Healthy: true})
			return c
		}(),
		cache: &providerCache{},
		gr:    newGateRecorder(time.Now(), agentdGateDurationSeconds, testLogger()),
	}
	deps.relayLiveness = newRelayLivenessMonitor(batchPath, &http.Client{Timeout: 500 * time.Millisecond})
	startAuthorityLoops(ctx, authorityLoopInputs{relayLiveness: deps.relayLiveness, wg: &wg}, topo, relayOnlyStarters())
	return deps
}

func scrapeHealthz(t *testing.T, deps serverDeps) agentd.HealthzResponse {
	t.Helper()
	rec := httptest.NewRecorder()
	healthzRoute(deps).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/healthz", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	var resp agentd.HealthzResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	return resp
}

func scrapeReadyz(t *testing.T, deps serverDeps) (int, agentd.ReadyzResponse) {
	t.Helper()
	rec := httptest.NewRecorder()
	buildReadyzHandler(deps, func() bool { return true }).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/readyz", nil))
	var resp agentd.ReadyzResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	return rec.Code, resp
}

// waitRelay waits for the loop's first evaluation to land.
func waitRelay(t *testing.T, deps serverDeps, cond func(*agentd.RelayHealth) bool) {
	t.Helper()
	require.Eventually(t, func() bool { return cond(deps.relayLiveness.snapshot()) },
		5*time.Second, 10*time.Millisecond)
}

func hasRelayWarning(ws []string) bool {
	for _, w := range ws {
		if strings.HasPrefix(w, "degraded:") {
			return true
		}
	}
	return false
}

var sidecarTopologies = []agentdTopology{topologySidecarOpencode, topologySidecarPi}

// TestSidecarRelayLiveness_IntentionallyOff: relay-only off (no batch,
// or a batch of raw entries only — also the migration-mode fallback)
// reports the slice with present=false and NO degrade, NO warning,
// Healthy and Ready. Zero router traffic.
func TestSidecarRelayLiveness_IntentionallyOff(t *testing.T) {
	for _, topo := range sidecarTopologies {
		t.Run(string(topo), func(t *testing.T) {
			router := newRelayTestRouter(t)
			dir := t.TempDir()
			path := filepath.Join(dir, "secrets.json")
			raw, err := json.Marshal(sec.Batch{Entries: []sec.BatchEntry{{
				SecretID: "c2", Type: sec.SecretTypeLLMProvider, Name: "aws-bedrock",
				Value: fmt.Sprintf(`{"kind":"bedrock","slug":"aws-bedrock","apiKey":%q}`, fakeRawKey),
			}}})
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(path, raw, 0o600))

			deps := bootSidecarRelay(t, topo, path)
			// The first tick runs immediately; absent leaves the zero
			// snapshot, so give the loop a beat before asserting.
			time.Sleep(50 * time.Millisecond)

			h := scrapeHealthz(t, deps)
			assert.True(t, h.Healthy)
			require.NotNil(t, h.Relay, "the sidecar now carries the relay slice")
			assert.False(t, h.Relay.Present)
			assert.Empty(t, h.Relay.DegradedReason)
			assert.Empty(t, h.Relay.AppliedRevision)
			assert.False(t, hasRelayWarning(h.Warnings), "an intentionally absent relay is never a warning")

			code, r := scrapeReadyz(t, deps)
			assert.Equal(t, http.StatusOK, code)
			assert.True(t, r.Ready)
			assert.Zero(t, router.sawAuth.Load(), "relay-only off: no probe traffic")
		})
	}
}

// TestSidecarRelayLiveness_OnHealthy: relay-only on, router serving —
// the slice reports present + reachable + the applied revision the
// controller's lineage conjunct reads.
func TestSidecarRelayLiveness_OnHealthy(t *testing.T) {
	for _, topo := range sidecarTopologies {
		t.Run(string(topo), func(t *testing.T) {
			router := newRelayTestRouter(t)
			path := writeRelayBatch(t, t.TempDir(), router.srv.URL, "rSIDE0001", futureRFC3339(t, time.Hour))

			deps := bootSidecarRelay(t, topo, path)
			waitRelay(t, deps, func(h *agentd.RelayHealth) bool { return h.Present && h.LastProbeAt != 0 })

			h := scrapeHealthz(t, deps)
			assert.True(t, h.Healthy)
			require.NotNil(t, h.Relay)
			assert.True(t, h.Relay.Present)
			assert.True(t, h.Relay.Reachable)
			assert.Empty(t, h.Relay.DegradedReason)
			assert.Equal(t, "rSIDE0001", h.Relay.AppliedRevision)
			assert.False(t, hasRelayWarning(h.Warnings))
			assert.Positive(t, router.sawAuth.Load())
		})
	}
}

// TestSidecarRelayLiveness_OnDegradedNeverFailsLiveness: relay-only on,
// router rejecting / expired token — the code surfaces (warning + slice,
// the SecretsDelivery feed) while Healthy and Ready stay true.
func TestSidecarRelayLiveness_OnDegradedNeverFailsLiveness(t *testing.T) {
	cases := map[string]struct {
		expires string
		reject  string
		want    string
	}{
		"credential_stale": {reject: "unauthorized", want: "credential_stale"},
		"scope_violation":  {reject: "scope_violation", want: "scope_violation"},
		"token_expired":    {want: relayDegradeTokenExpired},
	}
	for _, topo := range sidecarTopologies {
		for name, tc := range cases {
			t.Run(string(topo)+"/"+name, func(t *testing.T) {
				router := newRelayTestRouter(t)
				exp := futureRFC3339(t, time.Hour)
				if tc.want == relayDegradeTokenExpired {
					exp = time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
				}
				if tc.reject != "" {
					router.setReject(http.StatusForbidden, tc.reject)
				}
				path := writeRelayBatch(t, t.TempDir(), router.srv.URL, "rSIDE0002", exp)

				deps := bootSidecarRelay(t, topo, path)
				waitRelay(t, deps, func(h *agentd.RelayHealth) bool { return h.DegradedReason != "" })

				h := scrapeHealthz(t, deps)
				assert.True(t, h.Healthy, "a relay degrade must never fail liveness")
				require.NotNil(t, h.Relay)
				assert.True(t, h.Relay.Present)
				assert.False(t, h.Relay.Reachable)
				assert.Equal(t, tc.want, h.Relay.DegradedReason)
				assert.Contains(t, h.Warnings, "degraded:"+tc.want)

				code, r := scrapeReadyz(t, deps)
				assert.Equal(t, http.StatusOK, code, "a relay degrade never drops readiness")
				assert.True(t, r.Ready)
				require.NotNil(t, r.Relay)
				assert.Equal(t, tc.want, r.Relay.DegradedReason)
			})
		}
	}
}
