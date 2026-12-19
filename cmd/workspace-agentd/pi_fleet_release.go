// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// pi_fleet_release.go — the release-on-archive wiring: the pod-side
// leg #2265 M1 built (the bridge's POST /v1/pi/sessions/{id}/release,
// design 0076 §3.5) finally has a caller for the USER/AGENT archive
// flow (tsk-heavy-igloo-speeds).
//
// THE GAP (charter, verified by grep on the 0.44.38 tree): the board's
// terminal auto-archive calls the platform-side release leg
// (api/internal/app/board_archive.go — the ONE caller of
// HarnessRouter.Release), but the Archive handler the agentd MCP
// session_archive tool drives (api/internal/handlers/
// pod_session_archive.go) only sets the DB marker + publishes
// SessionArchived to the proxy — nothing in the sidecar ever calls the
// bridge's release endpoint. An archived session's child keeps its
// ~88-110 MiB RSS until the next pod restart.
//
// THE WIRING: the sidecar's pi branch installs archivedReleaseHook —
// each archived id rides the loopback transport's Release (the same
// bridge the event pump's no-attach subscribe uses). A periodic loop
// (default 60s) fetches the platform's archived set (the existing
// fetchArchivedSessionSet seam — pod-identity auth, silent degrade)
// and hands EVERY archived id to the hook each pass: releasing is
// idempotent bridge-side (an unknown/stopped session succeeds), so the
// full-set-every-pass shape is self-healing — a failed release (bridge
// restarting) retries on the next tick without diff state, and the
// reconnect storm at pod boot converges within one interval.
//
// Constraint (#1627, the reversible contract): the release is NEVER
// destructive — the bridge's handleSessionRelease stops the child and
// keeps the .jsonl; the SSE stream stays open (the hub fans out from
// the aggregator, which needs no child for reads); history stays
// viewable; unarchive + a new prompt re-attaches on demand.
//
// Opencode sidecars install NO hook: the loop stays unwired there (the
// opencode class has no per-session processes — Release is the
// documented no-op; starting the fetch loop would be pure platform
// traffic with nothing to release).

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/agentd/delivery"
	"go.uber.org/zap"
)

const (
	// envPiArchivedReleaseSeconds bounds how long an archived session
	// can hold its pod-side child before the loop releases it. Default
	// 60s (the platform's marker is set the moment the archive lands;
	// the loop is the flag's arrival at the pod).
	envPiArchivedReleaseSeconds = "LLMSAFESPACES_PI_ARCHIVED_RELEASE_SECONDS"

	piDefaultArchivedReleaseInterval = 60 * time.Second
)

// archivedReleaseHook releases the listed sessions' pod-side children.
// Installed exactly once at the sidecar's pi harness branch; nil (the
// opencode arm, tests) makes the loop inert.
var archivedReleaseHook func(ctx context.Context, sessionIDs []string)

// setArchivedReleaseHook installs the hook (the pi branch's wiring;
// construction-time only — same discipline as the aggregator's tap).
func setArchivedReleaseHook(hook func(ctx context.Context, sessionIDs []string)) {
	archivedReleaseHook = hook
}

// piArchivedReleaseInterval resolves the loop's interval from env
// (malformed → default; the supervisor's boot-on-bad-env posture).
func piArchivedReleaseInterval(getenv func(string) string) time.Duration {
	if v := getenv(envPiArchivedReleaseSeconds); v != "" {
		if d, ok := piSecondsKnob(v); ok {
			return d
		}
	}
	return piDefaultArchivedReleaseInterval
}

// runArchivedReleaseLoop drives releaseArchivedSetOnce until ctx ends.
// Quiet failure per tick (an unreachable platform must not log-storm —
// the fetch seam's own silent-degrade posture); the next tick retries.
func runArchivedReleaseLoop(ctx context.Context, log *zap.Logger) {
	if archivedReleaseHook == nil {
		return // no hook installed: the loop would fetch for nothing
	}
	interval := piArchivedReleaseInterval(os.Getenv)
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			releaseArchivedSetOnce(ctx, log)
		}
	}
}

// piArchivedSetURLPath is the user-mux path serving the platform's
// archived session set — the C2 supervisor-direct pull's source end.
const piArchivedSetURLPath = "/v1/pi/archived-set"

// archivedSetHandler serves GET /v1/pi/archived-set on the user mux:
// the platform's archived session set straight from the shared cache
// (archivedSessionSet's refresh/throttle window — the fleet-release
// loop and this endpoint share one fetch budget). Auth: the §D1 Basic
// pair (the §D1 carve-out credential class — the supervisor presents
// OPENCODE_SERVER_PASSWORD; the API pod may also hit it).
func archivedSetHandler(password, controlPlanePassword string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !checkBasicAuthAny(r, controlPlanePassword, password) {
			rejectUnauthorized(w)
			return
		}
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		set := archivedSessionSet(r.Context())
		ids := make([]string, 0, len(set))
		for id, archived := range set {
			if archived {
				ids = append(ids, id)
			}
		}
		sort.Strings(ids)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ids)
	}
}

// releaseArchivedDirect is the C2 supervisor-direct leg (healthPass):
// pull the archived set from the user mux and release each id THROUGH
// THE POLICY — no bridge round-trip. The incident's deadlock: the
// sidecar loop's releases route through this container's bridge mux,
// which starves under exactly the saturation the releases exist to
// relieve (115 archived children, every release POST timing out, the
// fleet frozen at the limit while the re-attach storm refilled it).
// The direct leg releases from the process that owns the children; the
// sidecar loop remains the platform-visible leg it always was — both
// legs are idempotent (a bridge release of an unknown/stopped session
// succeeds; a policy Release of a map miss is a no-op).
//
// Single-flight: the pass runs DETACHED (the graceful ladder is
// blocking per child and must never stall the health pass's HealthPoll
// — the wedge detector rides it); a pass already draining suppresses
// the next pull.
func (sup *piSupervisor) releaseArchivedDirect(ctx context.Context) {
	if !sup.archivedDirect.CompareAndSwap(false, true) {
		return // a drain is already running
	}
	go func() {
		defer sup.archivedDirect.Store(false)
		ids, ok := sup.pullArchivedSet(ctx)
		if !ok || len(ids) == 0 {
			return
		}
		var wg sync.WaitGroup
		for _, id := range ids {
			wg.Add(1)
			go func(id string) {
				defer wg.Done()
				sup.policy.Release(id)
			}(id)
		}
		wg.Wait()
		sup.log.Info("supervise-pi: archived-set release pass (supervisor-direct)",
			zap.Int("archived", len(ids)),
			zap.Int("children_live", sup.agg.liveChildren()))
	}()
}

// pullArchivedSet fetches the archived ids from the user mux (the
// spawn-env pull's §D1 address/credential machinery, bounded by the
// pull attempt budget). ok=false degrades silently: single-container
// mode without a serving mux, the sidecar mid-boot, or a wiring bug
// (unauthorized) — the sidecar loop remains the leg it always was.
func (sup *piSupervisor) pullArchivedSet(ctx context.Context) ([]string, bool) {
	_, attempt := delivery.PullBudgets()
	pullCtx, cancel := context.WithTimeout(ctx, attempt)
	defer cancel()
	req, err := http.NewRequestWithContext(pullCtx, http.MethodGet,
		"http://"+delivery.SpawnEnvPullAddr()+piArchivedSetURLPath, nil)
	if err != nil {
		return nil, false
	}
	if cred := delivery.SupervisorSpawnCredential(); cred != "" {
		req.SetBasicAuth(agentd.AuthUsername, cred)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, false
	}
	var ids []string
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&ids); err != nil {
		return nil, false
	}
	return ids, true
}

// releaseArchivedSetOnce fetches the workspace's archived set and
// hands every id to the hook. Best-effort and detached from any tool
// call: the releases ride a bounded context and a failure logs at
// Debug (the idempotent next pass retries; the idle reap sweep is the
// belt). Returns the count released (the pins' observable).
func releaseArchivedSetOnce(ctx context.Context, log *zap.Logger) int {
	hook := archivedReleaseHook
	if hook == nil {
		return 0
	}
	fetched := fetchArchivedSessionSet(ctx)
	if fetched == nil {
		return 0 // platform unreachable/degraded — silent by design
	}
	ids := make([]string, 0, len(fetched))
	for id, archived := range fetched {
		if archived {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return 0
	}
	// Bounded, detached: a slow bridge release (the graceful ladder
	// waits for an in-flight turn) must never hold the loop's tick.
	rc, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	hook(rc, ids)
	if log != nil {
		log.Info("pi fleet release: archived-set pass",
			zap.Int("archived", len(ids)))
	}
	return len(ids)
}

// installPiArchivedRelease wires the sidecar's release hook over the
// pi authority seam (sidecar_mode.go's pi branch): each archived id
// rides the seam's loopback transport Release — POST
// /v1/pi/sessions/{id}/release on the supervise-pi bridge. Failures
// log at Warn and never propagate (the marker stands platform-side;
// the next pass retries, the idle reap is the belt).
func installPiArchivedRelease(seam *piAuthoritySeam) func(ctx context.Context, sessionIDs []string) {
	return func(ctx context.Context, sessionIDs []string) {
		if seam == nil || seam.transport == nil {
			return
		}
		for _, id := range sessionIDs {
			if id == "" {
				continue
			}
			if err := seam.transport.Release(ctx, "", "", id); err != nil && seam.log != nil {
				seam.log.Warn("pi fleet release: bridge release failed (next pass retries)",
					zap.String("session", id), zap.Error(err))
			}
		}
	}
}
