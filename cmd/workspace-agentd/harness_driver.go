// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// harness_driver.go — the internal harness seam behind statusz
// busy/progress derivation (pi-scoping report §6 item 3, S5).
//
// Pre-S5 every harness-derived status fact was opencode-shaped by
// construction: the HTTP+SSE machinery (OpenCodeClient + the SSE
// tracker + the provider cache + refreshIsHealthyLoop) IS the opencode
// driver, wired inline. The seam keeps that machinery as the opencode
// implementation — unchanged, byte-identical output, the golden
// pod-spec diff's runtime twin — and adds the pi implementation over
// the supervise-pi state aggregator (S2's JSONL-RPC event pump, folded
// into the SAME parity shape).
//
// Two consumption topologies, one interface:
//
//   - IN-PROCESS (supervise-pi): the supervisor's own driver —
//     piSupervisor.HarnessStatus(), the aggregator snapshot directly.
//   - SIDECAR: the sidecar's poller — the snapshot crosses the
//     design-0051 control socket (method `harness_status`, the A.4
//     capability-typed posture) and lands in a cached store that
//     statusz/readyz/healthz read.
//
// opencode pods never construct a driver: AGENTD_HARNESS is absent
// (the controller wires it only for non-default harnesses — the
// mixed-fleet-compatible encoding), and absent = the existing inline
// opencode path, untouched.

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// envAgentdHarness carries the workspace's spec.harness into the
// agentd processes that need to branch on it (the sidecar's statusz
// derivation and boot config writer). Wired by the controller ONLY for
// non-default harnesses: absent = opencode, so a default pod's env —
// and every behavior keyed on it — is byte-identical pre/post-S5.
const envAgentdHarness = agentd.EnvAgentdHarness

// harnessFromEnv resolves the harness selector, defaulting to opencode.
func harnessFromEnv(getenv func(string) string) string {
	h := getenv(envAgentdHarness)
	if h == "" {
		return "opencode"
	}
	return h
}

// agentdHarnessType is the VALIDATED harness resolution (#2222 gap
// 1): harnessFromEnv's raw value checked against the ONE registry
// (pkg/agent/harness_registry.go). Pre-#2222 every branch keyed on
// the raw string failed OPEN to opencode — an unknown harness value
// (controller/agentd skew, a typo'd env) probed opencode-shaped
// routes: reloadArmFor sent instance-dispose to it, the zombie sweep
// armed its opencode store walk, the seam client answered
// opencode-loopback. The typed UnknownHarnessError is the
// fail-closed verdict every arm-selection site refuses on — never a
// wrong-shape probe.
//
// "" (the mixed-fleet encoding: the controller wires the env only
// for non-default harnesses) resolves to opencode — the DEFAULT is a
// known harness, distinct from an unknown value.
func agentdHarnessType(getenv func(string) string) (agent.AgentType, error) {
	h := harnessFromEnv(getenv)
	t := agent.AgentType(h)
	if !agent.IsKnownHarness(t) {
		return "", &agent.UnknownHarnessError{
			Harness: h,
			Site:    "agentd env " + envAgentdHarness,
		}
	}
	return t, nil
}

// harnessIsPi reports whether THIS process serves a pi workspace.
func harnessIsPi(getenv func(string) string) bool {
	return harnessFromEnv(getenv) == "pi"
}

// harnessStatusSource renders the statusz parity surface for a
// non-opencode harness (the S2 shape: sessions, busy ages, last
// progress, aggregate context — already agentd-typed). The opencode
// implementation is the existing inline statusz path; this interface
// exists for the drivers whose harness has no HTTP+SSE surface.
type harnessStatusSource interface {
	HarnessStatus() harnessStatusSnapshot
}

// harnessStatusStore is a cached, goroutine-safe snapshot holder: the
// sidecar's poller writes, statusz/readyz read. Zero value is an empty
// (never-fetched) store; readers treat empty as evidence-unavailable.
type harnessStatusStore struct {
	mu        sync.RWMutex
	snap      harnessStatusSnapshot
	fetchedAt time.Time
	ok        bool
}

func (s *harnessStatusStore) store(snap harnessStatusSnapshot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.snap = snap
	s.fetchedAt = time.Now()
	s.ok = true
}

// snapshot returns the last poll's result and whether one ever
// succeeded (ok=false ⇒ treat every field as unknown, never as zero).
func (s *harnessStatusStore) snapshot() (harnessStatusSnapshot, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.snap, s.ok
}

// harnessStatusPoller is the sidecar's pi driver carrier: the control
// socket address, the poll cadence, and the snapshot store the
// readiness loop (sidecar_pi.go runPiReadinessLoop — which ALSO
// maintains the healthz cache, why the loop is not a method here)
// writes and statusz/readyz read.
type harnessStatusPoller struct {
	addr  string
	store *harnessStatusStore
	every time.Duration
}

func newHarnessStatusPoller(addr string, every time.Duration) *harnessStatusPoller {
	if every <= 0 {
		every = 5 * time.Second
	}
	return &harnessStatusPoller{addr: addr, store: &harnessStatusStore{}, every: every}
}

// fetchHarnessStatus performs one control-socket `harness_status`
// round trip. One JSON request per TCP connection (the v1 socket
// contract); the response's result field carries the snapshot.
func fetchHarnessStatus(ctx context.Context, addr string) (harnessStatusSnapshot, error) {
	d := net.Dialer{}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return harnessStatusSnapshot{}, fmt.Errorf("harness_status dial %s: %w", addr, err)
	}
	defer func() { _ = conn.Close() }()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	} else {
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	}
	// The v1 socket contract (control_socket.go) rejects an id-less
	// request ("bad_request: missing id") — one request per connection,
	// so a fixed id satisfies the correlation field (the 2026-12-07
	// pi-busy incident: the poll answered bad_request on every pass and
	// statusz served sessions_ok:false forever, killing the API's
	// busy-snapshot reconciliation).
	req := controlRequest{V: intPtr(controlProtocolVersion), ID: int64Ptr(1), Method: "harness_status"}
	payload, err := json.Marshal(req)
	if err != nil {
		return harnessStatusSnapshot{}, err
	}
	if _, err := conn.Write(append(payload, '\n')); err != nil {
		return harnessStatusSnapshot{}, fmt.Errorf("harness_status write: %w", err)
	}
	var resp controlResponse
	dec := json.NewDecoder(conn)
	if err := dec.Decode(&resp); err != nil {
		return harnessStatusSnapshot{}, fmt.Errorf("harness_status decode: %w", err)
	}
	if resp.Error != nil {
		return harnessStatusSnapshot{}, fmt.Errorf("harness_status: %s: %s", resp.Error.Code, resp.Error.Message)
	}
	raw, err := json.Marshal(resp.Result)
	if err != nil {
		return harnessStatusSnapshot{}, err
	}
	var snap harnessStatusSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return harnessStatusSnapshot{}, fmt.Errorf("harness_status result decode: %w", err)
	}
	return snap, nil
}

func intPtr(i int) *int { return &i }

// int64Ptr boxes an int64 (the control request's id correlation field).
func int64Ptr(i int64) *int64 { return &i }

// piStatuszResponse renders the pi-harness statusz body — the same
// StatuszResponse shape the opencode path emits, sourced from the
// snapshot. Honest values only: pi has no provider-connectivity HTTP
// surface (models.json IS the config), so Connected/ProvidersConfigured
// report the providers OBSERVED IN USE — the distinct providers across
// the snapshot's sessions (pi connects per-turn; a provider that served
// a session this pod's life is connected truth). The 2026-12-07 false
// degradation: the empty list flipped the controller's deep-status
// gate (AgentHealthy=False, "no providers connected (configured=0,
// connected=[])") on EVERY healthy pi pod — the HealthBanner's regular
// false alarm. An idle pod with no sessions yet reports NONE
// (providers_configured=0, connected=[]): expected, not a degrade —
// the controller's pi gate (#2219, health.go) never reads the count,
// and the configured model surfaces on the models seam leg instead
// (tsk-scenic-factory-loses: the earlier "falls back to the configured
// default" wording described a fallback that was never built);
// readiness is the poll itself succeeding (a reachable supervisor with
// persisted sessions is the pi pod's serving state — busy children are
// healthy, not unready).
func piStatuszResponse(snap harnessStatusSnapshot, ok bool, startedAt time.Time, mem func() *agentd.MemoryUsage, cpu func() *agentd.CPUUsage, disk func() *agentd.DiskUsage) *agentd.StatuszResponse {
	resp := &agentd.StatuszResponse{
		Healthy:   ok,
		Ready:     ok,
		AgentType: "pi",
		// AgentVersion rides the snapshot when the supervisor knows it
		// (pi --version surfaced at boot); empty = unreported.
		AgentVersion:        snap.AgentVersion,
		Sessions:            snap.Sessions,
		SessionsActive:      snap.SessionsActive,
		SessionsOK:          &ok,
		OldestBusySeconds:   snap.OldestBusySeconds,
		BusyAges:            snap.BusyAges,
		LastProgressSeconds: snap.LastProgressSeconds,
		ActivityAges:        snap.ActivityAges,
		Context:             snap.Context,
		UptimeSeconds:       int(time.Since(startedAt).Seconds()),
	}
	// The child fleet line (pi_reap.go — the idle-child attach leak
	// fix): live children vs the declared budget. Served whenever the
	// snapshot crossed (ok), Cap 0 = no budget declared.
	if ok {
		resp.PiChildren = &agentd.PiChildFleet{Live: snap.ChildrenLive, Cap: snap.ChildCap}
	}
	// The observed-provider truth (see the doc comment): the distinct
	// providers across the snapshot's sessions; an empty snapshot
	// reports none.
	connected := piObservedProviders(snap)
	resp.Connected = connected
	resp.ProvidersConfigured = len(connected)
	// Am. 3b: the config:landed-where-read invariant — the caller
	// (buildPiStatuszHandler) fills it from the runtime pi writer;
	// nil here only in direct unit calls of this constructor.
	if mem != nil {
		resp.Memory = mem()
	}
	if cpu != nil {
		resp.CPU = cpu()
	}
	if disk != nil {
		resp.Disk = disk()
	}
	if resp.BusyAges == nil {
		resp.BusyAges = map[string]int{}
	}
	return resp
}

// piObservedProviders reports the distinct providers the snapshot's
// sessions actually use — pi's honest "connected" truth (providers
// dial per-turn; a provider that served a session is connected).
func piObservedProviders(snap harnessStatusSnapshot) []string {
	seen := map[string]struct{}{}
	var out []string
	for _, s := range snap.Sessions {
		if s.Model == "" {
			continue
		}
		// The session model rides the snapshot as "provider/model".
		if _, _, err := opencode.SplitModelRef(s.Model); err == nil {
			if p, _, ok := strings.Cut(s.Model, "/"); ok && p != "" {
				if _, dup := seen[p]; !dup {
					seen[p] = struct{}{}
					out = append(out, p)
				}
			}
		}
	}
	return out
}
