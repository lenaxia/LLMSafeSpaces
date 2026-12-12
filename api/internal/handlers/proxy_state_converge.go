// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// proxy_state_converge.go — tsk-sober-column-masks: the busy-state
// CONVERGENCE passes (the owner directive of 2026-12-12: an OOM kill
// must reset session busy state — no residual activity, regardless of
// restart path).
//
// #2288's heal made correctness depend on the boot-relative grace: an
// entry anchored INSIDE the 10-minute attach window before a pod boot
// is kept by a FIXED cutoff (podBoot-10m never re-arms as the pod
// ages), so a restart mid-episode latches the busy badge until the
// Redis TTL — and a settle-lost entry on a steady boot is kept FOREVER
// by the absent pass (its post-boot anchor is always after the fixed
// cutoff). Two passes close the residue:
//
//   - BOOT/RECONNECT RECONCILE (observePodBootEpoch + the
//     convergeOnBootEpoch pass): every AUTHORITATIVE statusz report the
//     reconciler processes is compared against the workspace's
//     recorded agentd boot epoch (UptimeSeconds — the same epoch
//     healAbsentActiveSessions compares against; a same-process uptime
//     is monotone, so a decrease beyond the jitter floor is a NEW
//     process). The memory is wsstate-backed (Redis in production), so
//     it survives an API-replica restart — a replica coming up after a
//     workspace-pod OOM still observes the flip. On the flip, an
//     immediate convergence pass runs for that workspace: entries whose
//     anchor predates the NEW boot are re-derived from the LIVE report
//     — busy only if the session's process is present in the current
//     statusz cell set, otherwise cleared through the ONE clear
//     discipline (clearStaleActiveSession: remove + session.status=idle
//     publication). The watcher's agent-restart callback
//     (onAgentRestart) triggers the same fetch IMMEDIATELY when the
//     controller mirrors a supervisor-detected restart — the push leg;
//     the reconciler tick (≤ one interval) is the pull leg that covers
//     every other restart path (OOM container kill, graceful restart).
//
//   - PERIODIC SYNC: the state reconciler's tick (configurable via
//     LSS_STATE_RECONCILE_INTERVAL, default 60s) converges every Active
//     workspace's activeSess against the report the tick itself
//     fetches — independent of any event flow. The report-age arm of
//     healAbsentActiveSessions (proxy_events.go) bounds a stalled
//     pipeline's damage to one interval: a settle-lost phantom whose
//     evidence ages past the grace clears even without a boot flip.

import (
	"context"
	"fmt"
	"time"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"

	agentd "github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// bootConvergeGrace is the boot pass's shrunk attach grace — the
// recorded decision (10m → 2m). The epoch flip itself proves the busy
// flip predates the new boot, so the only residual risks the window
// must absorb are: (a) the outbox-redelivery attach gap — a message
// accepted pre-death whose delivery is spawning a child on the new
// process (statusz cannot know the session for a few seconds; the
// entry's old anchor reads pre-boot); (b) cross-replica clock skew on
// the anchor stamp (the stamp is one API replica's wall clock, the
// epoch comparison is this replica's). Both are seconds-scale; 2
// minutes covers each with 5x margin while cutting the post-restart
// residue window from 10 minutes (or forever, for an anchor inside the
// fixed #2288 cutoff) to one epoch observation.
//
// Auto-resume safety (why shrinking is sound): a cleared entry that
// the resumed turn re-admits simply RE-ANCHORS — CheckAndAddActiveSession
// re-stamps the episode (the store's live-turn discipline), and a live
// resumed turn is present in the new boot's cell set, so the boot pass
// re-derives it busy and never flips it idle. Pinned by
// TestBootEpochConverge_ClearedEntryReAdmitsAndReAnchors and
// TestBootEpochConverge_LiveResumedTurnStaysBusy.
//
// The full 10-minute grace (phantomHealAttachGrace) is UNCHANGED for
// the epoch-steady periodic pass — the pinned #2288 boot-window
// posture; only a PROVEN epoch flip (a monotone uptime that went
// backwards) earns the shrink.
var bootConvergeGrace = 2 * time.Minute

// bootEpochJitterSeconds is the floor an uptime must decrease by to
// read as a new process. A same-process uptime is monotone between any
// two observations and integer-second truncated (±1); two concurrent
// fetches can land in adjacent seconds. 2 is conservative for both.
const bootEpochJitterSeconds = 2

// observePodBootEpoch records the workspace's agentd boot epoch from an
// AUTHORITATIVE statusz report and reports whether the report proves a
// NEW boot (the epoch flipped): true exactly when the observed
// UptimeSeconds decreased beyond the jitter floor versus the last
// recorded observation. The FIRST observation (no recorded epoch) is
// the baseline — a fresh memory must not read its own cold start as a
// pod flip.
//
// The memory is STORE-BACKED (wsstate), not per-replica, so it SURVIVES
// an API-replica restart: a replica that comes up after a workspace
// pod OOM reads the PRE-RESTART replica's epoch and still observes the
// flip — the missed-flip class that would otherwise latch an in-grace
// pre-boot anchor with no convergence path (the flip is the only
// evidence strong enough to clear inside the #2288 boot-window grace).
// The residual is bounded and honest: no recorded epoch AT ALL (the
// 24h TTL expired, or the first observation of a workspace's life)
// baselines, and an in-grace pre-boot anchor then converges only
// through the busy hash's own 30-minute TTL — never worse than the
// pre-fix behavior, never unbounded.
//
// Callers observe ONLY on authoritative reports (healthy + sessions_ok):
// a guarded report neither consumes the flip nor runs the pass — the
// flip stays pending for the next authoritative observation (the
// epoch comparison is against the last AUTHORITATIVE uptime, which a
// guarded report leaves untouched). Concurrent observations of the
// same flip may both report true — benign: the pass is idempotent
// (clearing a cleared entry no-ops; the double idle publication is
// transition-keyed downstream).
func (h *ProxyHandler) observePodBootEpoch(ctx context.Context, workspaceID string, uptimeSeconds int) bool {
	prev, had := h.state().GetLastObservedUptime(ctx, workspaceID)
	h.state().SetLastObservedUptime(ctx, workspaceID, uptimeSeconds)
	if !had {
		return false
	}
	return uptimeSeconds < prev-bootEpochJitterSeconds
}

// convergeOnBootEpoch is the immediate convergence pass for a PROVEN
// boot-epoch flip (the owner's "status reset on restart"): entries
// whose busy anchor predates the NEW boot are re-derived from the live
// report — busy only if the session's process is present in the
// current statusz cell set; otherwise cleared. The guards are the
// heal's never-worse posture: an unhealthy pod or a non-authoritative
// session list reads UNKNOWN, never as an empty truth; an unrecorded
// anchor (zero time) reads UNKNOWN and is kept. Entries present in the
// report are kept busy here — the present-but-idle clear in the same
// reconcile owns reported-idle sessions (one clear discipline, no
// second path).
func (h *ProxyHandler) convergeOnBootEpoch(ctx context.Context, workspaceID string, statusz agentd.StatuszResponse, reported map[string]bool) {
	if !statusz.Healthy {
		return
	}
	// #1848 r0 finding 4: a 200 whose session listing FAILED is not an
	// authoritative empty set. Absent (older pods) reads ok.
	if statusz.SessionsOK != nil && !*statusz.SessionsOK {
		return
	}
	stamps := h.activeSessionBusySince(ctx, workspaceID)
	if len(stamps) == 0 {
		return
	}
	podBoot := time.Now().Add(-time.Duration(statusz.UptimeSeconds) * time.Second)
	cutoff := podBoot.Add(-bootConvergeGrace)
	for sid, since := range stamps {
		if reported[sid] {
			continue // re-derived busy: the live cell set carries the process
		}
		if since.IsZero() {
			continue // no anchor recorded: unknown, keep (never worse)
		}
		if since.After(cutoff) {
			// Not proven pre-boot (clock-skew/attach window): the
			// periodic pass owns it once the evidence ages.
			continue
		}
		h.clearStaleActiveSession(ctx, workspaceID, sid, fmt.Sprintf(
			"boot-epoch converge: agentd restarted (pod boot %s); the session is absent from the new boot's statusz and its busy anchor %s predates the boot",
			podBoot.UTC().Format(time.RFC3339), since.UTC().Format(time.RFC3339)))
	}
}

// triggerBootConverge is the push leg of the boot reconcile: the
// watcher just observed a supervisor-detected agent restart (the
// controller mirrored it into the CRD), so the epoch flip is in flight
// RIGHT NOW — fetch statusz and run the convergence pass immediately
// instead of waiting for the reconciler tick. The epoch comparison
// inside the pass is the truth; this trigger only pulls the
// observation forward. Fire-and-forget: the callback must never block
// the watch stream, and the reconciler tick remains the backstop.
func (h *ProxyHandler) triggerBootConverge(workspace *v1.Workspace) {
	if workspace == nil || workspace.Status.Phase != phaseActive || workspace.Status.PodIP == "" {
		return
	}
	wid, podIP := workspace.Name, workspace.Status.PodIP
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		pw, err := h.getPassword(ctx, wid)
		if err != nil {
			h.logger.Debug("boot converge trigger: password unavailable, deferring to the reconciler tick",
				"workspaceID", wid, "error", err)
			return
		}
		h.reconcileSessionState(wid, podIP, pw)
	}()
}
