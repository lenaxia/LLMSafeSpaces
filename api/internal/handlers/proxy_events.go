// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	apitypes "github.com/lenaxia/llmsafespaces/api/internal/types"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

func (h *ProxyHandler) onPhaseChange(workspace *v1.Workspace) {
	phase := workspace.Status.Phase

	prior, hadPrior := h.state().GetPriorPhase(context.Background(), workspace.Name)
	h.state().SetPriorPhase(context.Background(), workspace.Name, string(phase))

	// D6 resolution on leaving Active: the sweep only watches Active
	// workspaces (the reconciler pre-filters), so this watch event is
	// the moment its resolution authority is lost. The hang cannot
	// outlive the pod (a resumed workspace has fresh agent state).
	// Honest bounds: a post-RESTART leave-Active still orphans to the
	// read-side heal (in-memory busyAlerts came back empty), and a
	// deleted-CR / watch-410 gap fires no callback at all (busyAlerts
	// entry leaks for process lifetime — bounded, one entry per
	// workspace). Seed calls (no prior) are no-ops — a restart
	// re-seeds Active phases only.
	if phase != phaseActive && hadPrior && string(prior) != string(phase) {
		if h.busyAlerted(workspace.Name) {
			h.resolveHungs(workspace.Name)
		}
		// #2047 review r2: the silent arm's subjects die with the pod
		// too — the gate above keys on the BUSY arm's map, so a
		// pure-silent workspace would otherwise fire nothing (badge
		// latched, row unresolved until the read-side heal, cooldown
		// entry leaked). Same honest bounds as above.
		h.resolveDepartedSilentWorkers(workspace.Name)
	}

	if h.userBroker != nil && workspace.Spec.Owner.UserID != "" {
		h.userBroker.RecordWorkspaceOwner(workspace.Name, workspace.Spec.Owner.UserID)
		h.userBroker.PublishToUser(workspace.Spec.Owner.UserID, apitypes.WorkspaceSSEEvent{
			Type:        "workspace.phase",
			WorkspaceID: workspace.Name,
			Phase:       string(phase),
		})
	}

	if h.meteringSvc != nil && workspace.Spec.Owner.UserID != "" {
		// RecordLifecycleEvent is called unconditionally — including on seed calls
		// (prior=="") that fire when the API restarts with already-Active workspaces.
		// Seed calls produce a phantom lifecycle record with from_phase="" and
		// to_phase="Active". This was a deliberate tradeoff: the alternative (guarding
		// with prior!="") silently drops Creating→Active events for workspaces that
		// transition while the API is restarting, which corrupts billing data worse than
		// a phantom record. The metering service is expected to handle from_phase="" as
		// a no-op or a restart-artifact marker.
		if err := h.meteringSvc.RecordLifecycleEvent(
			context.Background(),
			workspace.Name,
			workspace.Spec.Owner.UserID,
			types.OwnerTypeUser,
			prior,
			string(phase),
			workspace.Spec.SecurityLevel,
			time.Now(),
		); err != nil {
			h.logger.Error("Failed to record lifecycle event", err,
				"workspace_id", workspace.Name,
				"phase", string(phase),
			)
		}
	}

	if phase == phaseSuspending || phase == phaseSuspended || phase == phaseTerminating || phase == phaseTerminated {
		h.invalidateCaches(context.Background(), workspace.Name)
		h.UsageStream().Close(workspace.Name)
		if phase == phaseTerminated || phase == phaseTerminating {
			h.state().DeletePriorPhase(context.Background(), workspace.Name)

			if h.activityTracker != nil {
				h.activityTracker.Delete(workspace.Name)
			}
			// #1119 (from the #1211 F2 triage): a deleted Workspace CR
			// left orphaned outbox keys — no agent to verify against, no
			// queue UI to dismiss from, no expiry; the rows inflated the
			// outbox gauges forever. Terminal phases clean the residue
			// (idempotent — a missed sweep retries on the next one).
			if h.outbox != nil {
				wsName := workspace.Name
				go func() {
					sctx, cancel := context.WithTimeout(context.WithoutCancel(context.Background()), 15*time.Second)
					defer cancel()
					if n, err := h.outbox.CleanupWorkspace(sctx, wsName); err != nil {
						h.logger.Warn("outbox cleanup on termination failed", "error", err, "workspace_id", wsName)
					} else if n > 0 {
						h.logger.Info("outbox cleanup on termination removed keys", "count", n, "workspace_id", wsName)
					}
				}()
			}
		}
		return
	}

	if phase == v1.WorkspacePhaseFailed {
		h.invalidateCaches(context.Background(), workspace.Name)
		return
	}

	if phase == phaseActive {
		// hadPrior==false means this is the first invocation for this
		// workspace in the handler — either a seed call (workspace was
		// already Active on API restart) or a real transition from a
		// phase not yet seen by the handler (e.g. Creating→Active on a
		// new workspace whose Creating event arrived before the handler
		// was aware of it). prior != phaseActive means a real transition
		// into Active (e.g. Creating → Active, Resuming → Active).
		//
		// #902: arm on EVERY Active event, transition or not. Prior-phase
		// state is Redis-backed and survives API restarts, so the
		// post-restart seed used to take the no-transition path and skip
		// arming entirely; gates that later died (pod churn) had no
		// re-arm path. Open is an idempotent map check — arming when
		// already armed costs nothing, and it must NOT be preceded by
		// Close in the no-transition case or every activity-driven
		// status update would tear down a healthy gate.
		if !hadPrior || prior != string(phaseActive) {
			// Real transition (or first sighting): full cache reset +
			// a fresh tracker connection — the old one targets the
			// previous pod.
			h.invalidateCaches(context.Background(), workspace.Name)
			h.UsageStream().Close(workspace.Name)
			// Resume self-heal, part 1: an agent that was unreachable
			// (suspend, OOM, restart) is now reachable — re-arm outbox
			// entries parked as "delivery unverifiable" so the #987
			// verify-first path can confirm-and-remove them (or resume
			// bounded verification) instead of waiting for manual Retry.
			// Detached + bounded: phase handling must not block on Redis.
			// Gated on the adapter (the verify path's dependency).
			if h.outbox != nil {
				wsName := workspace.Name
				go func() {
					sctx, cancel := context.WithTimeout(context.WithoutCancel(context.Background()), 30*time.Second)
					defer cancel()
					if n, err := h.outbox.SweepWorkspaceUnverifiable(sctx, wsName); err != nil {
						h.logger.Warn("outbox unverifiable sweep failed", "error", err, "workspace_id", wsName)
					} else if n > 0 {
						h.logger.Info("outbox unverifiable sweep re-armed entries", "count", n, "workspace_id", wsName)
					}
				}()
			}
			// Resume self-heal, part 2 (#1316): re-verify the
			// workspace's parked error entries against the ledger on the
			// same transition — a resume is when an unreachable
			// (probe-failing) pod becomes reachable and stranded
			// admissions resolve. Gated on the terminus regime (the
			// probe is wired iff the ledger is the delivery truth
			// source) — deliberately independent of the adapter gate.
			if h.outbox != nil && h.agentdTerminus.Load() {
				wsName := workspace.Name
				go func() {
					sctx, cancel := context.WithTimeout(context.WithoutCancel(context.Background()), 30*time.Second)
					defer cancel()
					if n, err := h.outbox.SweepWorkspaceParkedErrors(sctx, wsName); err != nil {
						h.logger.Warn("outbox parked-error sweep failed", "error", err, "workspace_id", wsName)
					} else if n > 0 {
						h.logger.Info("outbox parked-error sweep recovered entries", "count", n, "workspace_id", wsName)
					}
				}()
			}
		} else {
			// No-transition update: only cached config (the original
			// else-branch semantics — do NOT nuke password/parent
			// caches on activity-driven status updates).
			h.state().InvalidateWorkspaceConfig(context.Background(), workspace.Name)
		}
	}
}

func (h *ProxyHandler) resolveRootSessionID(workspaceID, sessionID string) string {
	if h.sessionParents == nil || sessionID == "" {
		return sessionID
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return h.sessionParents.resolveRoot(ctx, workspaceID, sessionID)
}

// onAgentRestart (#1760) is the workspace watcher's restart callback:
// a changed supervisor restart stamp (the controller mirrored a
// watchdog restart into the CRD) publishes the agent_restarted platform
// event so an open chat shows a toast immediately. Payload rides Data
// per the agent_died convention (bare snake_case event type, map
// payload — pinned cross-lane ruling).
func (h *ProxyHandler) onAgentRestart(workspace *v1.Workspace) {
	// The boot-epoch converge trigger (tsk-sober-column-masks): the
	// supervisor just told us agentd restarted — pull statusz NOW and
	// run the convergence pass in the same breath (the epoch comparison
	// inside the pass is the truth; this only pulls the observation
	// forward from the reconciler tick). Runs before the broker guard
	// so a broker-less replica still converges.
	h.triggerBootConverge(workspace)
	if h.userBroker == nil {
		return
	}
	sup := workspace.Status.AgentSupervisor
	if sup == nil || sup.LastAgentRestart == nil {
		return
	}
	data := map[string]string{
		"reason":        sup.LastAgentRestart.Reason,
		"agentRestarts": strconv.Itoa(int(sup.AgentRestarts)),
	}
	if sup.LastAgentRestart.Verdict != "" {
		data["verdict"] = sup.LastAgentRestart.Verdict
	}
	if sup.LastAgentRestart.At != nil {
		data["at"] = sup.LastAgentRestart.At.UTC().Format(time.RFC3339)
	}
	h.userBroker.PublishToUser(workspace.Spec.Owner.UserID, apitypes.WorkspaceSSEEvent{
		Type:        "agent_restarted",
		WorkspaceID: workspace.Name,
		Data:        data,
	})
}

type queueUpdateData struct {
	Event     string `json:"event"`
	MessageID string `json:"messageID"`
	Error     string `json:"error,omitempty"`
}

func (h *ProxyHandler) publishQueueEvent(workspaceID, sessionID, event, messageID, errMsg string) {
	if h.userBroker == nil {
		return
	}
	data := queueUpdateData{
		Event:     event,
		MessageID: messageID,
	}
	if errMsg != "" {
		data.Error = errMsg
	}
	h.publishWorkspaceEvent(workspaceID, apitypes.WorkspaceSSEEvent{
		Type:      "queue.update",
		SessionID: sessionID,
		Data:      data,
	})
}

// reconcileSessionState runs on the state reconciler's tick. It queries
// /v1/statusz on the agentd admin port to get the current session
// states and reconciles stale activeSess entries: a session is idle in
// opencode (per statusz) but still marked active in our local activeSess map.
// This happens when opencode dies (OOM/SIGTERM) mid-stream — the
// session.status=idle event is never emitted, so onSessionIdle is never
// called, and our local map keeps the session marked busy forever. Without
// this fix, POST to a stuck session returns 409 Conflict indefinitely
// (until API restart). See incident report 2026-06-16 (sessions
// ses_13076538bffeYtLrhoZ2ccRM1E and ses_130c14344ffeVF52UQ6QGPmB0P stuck
// after pod OOMKill).
//
// (The old "wakes idle sessions with pending queue-delivered input
// stranded during a pod restart" duty — Epic 63 V2 — moved to the
// agentd-side wake+alert in outbox_terminus.go; this function's only
// remaining duty is the truth reconcile.)
//
// The ABSENT-entry pass (the phantom-busy heal,
// tsk-viridian-magnet-snorts): the loop above only ever examined
// sessions the pod REPORTS — so a dead-turn session the pod does not
// know was invisible to the healer forever. On pi pods, statusz's
// session list is the harness-status snapshot (the attached children's
// aggregator): a session whose turn died with the pod (OOM kill / mid-
// turn restart — the settle event never reaches the API) and whose
// child never re-attaches is ABSENT from the report, keeps its
// activeSess entry, and latches the user's busy badge indefinitely —
// the 2026-12-11 live incident's ≥6 hand-healed sessions. The heal
// clears those entries when the evidence is complete: pod healthy,
// session list authoritative, and the entry's busy-episode anchor
// (the admission stamp the wsstate store records) PREDATES the current
// pod boot beyond the attach grace — a turn whose busy flip predates
// the pod's boot cannot be running on it.
func (h *ProxyHandler) reconcileSessionState(workspaceID, podIP, password string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	url := fmt.Sprintf("http://%s:%d/v1/statusz", podIP, agentd.AgentdAdminPort) //nolint:gosec // G107: internal pod
	bearers := h.adminBearerCandidates(ctx, workspaceID, password)
	resp, err := GetWithBearers(ctx, h.httpClient, url, bearers)
	if err != nil {
		h.logger.Warn("reconcileSessionState: statusz unavailable", "workspaceID", workspaceID, "error", err)
		return
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		h.logger.Warn("reconcileSessionState: unexpected statusz status", "workspaceID", workspaceID, "status", resp.StatusCode)
		return
	}

	var statusz agentd.StatuszResponse
	// 1 MB cap mirrors the #801 fix (proxy_connections.go): statusz embeds
	// one entry per session in opencode's DB; >~55 sessions overflowed the
	// old 16 KB LimitReader, silently no-op'ing this reconcile (#892 D2 —
	// stale activeSess entries persisted client-side as phantom-busy).
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&statusz); err != nil {
		h.logger.Warn("reconcileSessionState: failed to decode statusz", "workspaceID", workspaceID, "error", err)
		return
	}
	// reportAt stamps when THIS report's truth was observed — the
	// periodic report-age arm's comparison clock (healAbsentActive
	// Sessions). Captured at decode completion, not fetch start, so a
	// slow body cannot flatter the report's freshness.
	reportAt := time.Now()

	reported := make(map[string]bool, len(statusz.Sessions))
	for _, sess := range statusz.Sessions {
		reported[sess.ID] = true
		if sess.Status != "idle" {
			continue
		}

		// Reconcile stale activeSess entries: opencode says idle, but our
		// local map says active. This is the OOM/SIGTERM case — clean up
		// regardless of whether there are queued messages.
		if h.isSessionActive(ctx, workspaceID, sess.ID) {
			h.clearStaleActiveSession(ctx, workspaceID, sess.ID,
				"session is idle in the pod's statusz but marked active locally")
		}
	}

	// The boot-epoch reconcile (tsk-sober-column-masks, scope 1): an
	// AUTHORITATIVE report is an epoch OBSERVATION — if agentd's process
	// boot flipped since the last authoritative one (a decrease in a
	// monotone uptime), the convergence pass runs NOW, in the same
	// breath, against this live report. The owner's reset-on-restart:
	// no residual busy between the flip and the next pass. The
	// authoritative gate is load-bearing: a guarded report (unhealthy
	// pod, failed session listing) must NOT consume the flip — the
	// epoch comparison stays against the last AUTHORITATIVE uptime, so
	// the flip remains pending for the next good report (the
	// guarded-flip-consumes-epoch review finding).
	authoritative := statusz.Healthy && (statusz.SessionsOK == nil || *statusz.SessionsOK)
	if authoritative && h.observePodBootEpoch(ctx, workspaceID, statusz.UptimeSeconds) {
		h.convergeOnBootEpoch(ctx, workspaceID, statusz, reported)
	}

	// The phantom-busy heal: entries ABSENT from the report are the
	// dead-turn class (see the function doc). healAbsentActiveSessions
	// owns the guards — an unhealthy pod or a non-authoritative session
	// list must read as "unknown", never as an empty truth that clears
	// live turns.
	h.healAbsentActiveSessions(ctx, workspaceID, statusz, reported, reportAt)
}

// phantomHealAttachGrace is the bounded window that protects a
// legitimately-live turn from the absent-entry heal (the boot/attach
// gap). The heal's condition is "the entry's busy anchor predates the
// current pod boot beyond this grace"; an entry stamped within the
// window before boot is KEPT. Three failure shapes the window absorbs:
//
//   - the boot/attach ordering gap: an outbox-accepted message whose
//     delivery is still spawning the child (statusz cannot know the
//     session yet) while the entry carries an old anchor from the
//     pre-boot episode — the residual race of re-admitting into an
//     uncleared phantom, bounded by the 60s reconciler tick;
//   - cross-replica clock skew on the anchor stamp (the stamp is one
//     API replica's wall clock; the boot age is another replica's);
//   - UptimeSeconds' coarse truncation at pod boot.
//
// 10 minutes sits between the reconciler tick (60s) and the D6
// hung-alert window (15m): long enough that a re-attaching fleet is
// settled, short enough that the phantom clears within ~11 minutes
// instead of forever. Var for the born-red pins.
var phantomHealAttachGrace = 10 * time.Minute

// healAbsentActiveSessions clears the workspace's activeSess entries
// that the pod's statusz report does not carry. No-op unless ALL of:
// the pod reports healthy, the session list is authoritative
// (sessions_ok — a failed listing is a measurement gap, not an empty
// set), and the entry's busy anchor predates the pod's current boot
// beyond the attach grace (a busy flip older than the pod cannot be
// running on it). Entries with no recorded anchor (the pre-migration
// window: the Redis set predates the parallel busy hash) are KEPT —
// the pre-fix behavior, never worse.
//
// The periodic report-age arm (tsk-sober-column-masks, scope 2): an
// anchor ON the current boot (post-boot) that has aged past the
// attach grace relative to THIS report's observation time also
// clears — the settle-lost phantom class (the turn was admitted on
// this boot, the settle event never reached the API, and the pod's
// live cell set does not carry the session). Pre-boot anchors inside
// the boot-window grace are EXCLUDED from the arm (the pinned #2288
// posture — only a PROVEN epoch flip may clear those, via the boot
// pass); the arm is what bounds a stalled event pipeline's residue to
// one interval of staleness instead of forever. A live turn never
// trips the arm: its process is present in the report (kept), and
// every re-admission re-stamps the anchor fresh.
func (h *ProxyHandler) healAbsentActiveSessions(ctx context.Context, workspaceID string, statusz agentd.StatuszResponse, reported map[string]bool, reportAt time.Time) {
	if !statusz.Healthy {
		return
	}
	// #1848 r0 finding 4, the same posture the busy-snapshot flight
	// holds: a 200 whose session listing FAILED is not an authoritative
	// empty set. Absent (older pods) reads ok — never worse than the
	// pre-signal behavior.
	if statusz.SessionsOK != nil && !*statusz.SessionsOK {
		return
	}
	stamps := h.activeSessionBusySince(ctx, workspaceID)
	if len(stamps) == 0 {
		return
	}
	// A turn whose busy flip predates the pod's boot cannot be running
	// on it: podBoot is the API's wall-clock reconstruction of the
	// pod's start (now - UptimeSeconds; the pod's own clock never
	// enters the comparison, so pod-side skew is irrelevant).
	podBoot := time.Now().Add(-time.Duration(statusz.UptimeSeconds) * time.Second)
	cutoff := podBoot.Add(-phantomHealAttachGrace)
	// The report-age arm's clock: an anchor at or before this read has
	// been absent from every report for the whole grace window.
	reportCutoff := reportAt.Add(-phantomHealAttachGrace)
	for sid, since := range stamps {
		if reported[sid] {
			continue // the pod knows it — the present-but-idle pass owns it
		}
		if since.IsZero() {
			continue // no anchor recorded: unknown, keep (never worse)
		}
		if since.After(cutoff) {
			// Boot-window-fresh (pre-boot anchor inside the grace) OR a
			// post-boot episode. Only the POST-boot arm applies here, and
			// only once the episode's evidence has aged past the grace
			// against this report: the settle-lost phantom. A young
			// post-boot anchor is the attach gap — held.
			if since.After(podBoot) && !since.After(reportCutoff) {
				h.clearStaleActiveSession(ctx, workspaceID, sid, fmt.Sprintf(
					"session is absent from the pod's statusz (healthy, session list ok); its busy anchor %s predates the report by the attach grace (settle-lost phantom)",
					since.UTC().Format(time.RFC3339)))
			}
			continue
		}
		h.clearStaleActiveSession(ctx, workspaceID, sid, fmt.Sprintf(
			"session is absent from the pod's statusz (healthy, session list ok) and its busy anchor %s predates the pod boot %s beyond the attach grace",
			since.UTC().Format(time.RFC3339), podBoot.UTC().Format(time.RFC3339)))
	}
}

// clearStaleActiveSession is the ONE clear discipline shared by the
// reconcile's two passes (present-but-idle and absent-phantom): drop
// the activeSess entry and publish session.status=idle so connected
// clients drop their busy indicator — without it, a browser showing
// the session keeps the badge until the next page reload. #786: the
// user-stream copy reaches tabs outside the workspace view (the
// provider's clear). #1817 piece 3: phrase-key the clear so it matches
// the phrase-keyed busy flip (the idle half of the pair).
func (h *ProxyHandler) clearStaleActiveSession(ctx context.Context, workspaceID, sessionID, reason string) {
	h.logger.Info("reconcileSessionState: clearing stale activeSess entry",
		"workspaceID", workspaceID, "sessionID", sessionID, "reason", reason)
	h.removeActiveSession(ctx, workspaceID, sessionID)
	if h.userBroker == nil {
		return
	}
	evt := apitypes.WorkspaceSSEEvent{
		Type:      "session.status",
		SessionID: sessionID,
		Status:    "idle",
	}
	h.translateSessionIDToPhrase(ctx, workspaceID, &evt)
	h.publishWorkspaceAndUserEvent(workspaceID, evt)
}
