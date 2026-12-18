// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_live_source.go — the production AssigneeLiveSource (the
// 2026-12-16 dead-session-claim-holder leg, deliverable 2): the
// boardLivenessHub's read-edge answer to "is this assignee session
// LIVE (wakeable), RESTORED-but-not-running (PVC-persisted), or
// gone?" — the same resolveRefs identity leg the busy/quiet reads
// ride, sampled WITHOUT any sweep state (the seams' purity contract).
//
// The derivation, per resolved ref, POSITIVE evidence only (the
// liveness seam's honesty discipline — absence of evidence never
// decodes as life, and a missing/degraded consult renders UNKNOWN,
// never a fabricated label):
//
//   - the index row is tombstoned (deleted_at) → gone (the
//     #1850/1882 verdict, not a judgment call);
//   - the workspace is Suspending/Suspended (the watcher's phase
//     cache — the freeze source's own set) → restored: the pod is
//     torn down, the sessions are PVC-persisted metadata until
//     resume; a wake must resume-or-fail-LOUD (the nudger's
//     resume leg);
//   - the derived-busy truth holds (busyFn) → live: a mid-turn
//     attestation IS a live process (the 2026-10-29 ruling);
//   - the session is in the wsstate ACTIVE set → live: admission
//     + 30m auto-recovery TTL + the boot-epoch converge pass
//     (proxy_state_converge.go: a proven-restarted pod's stale
//     entries are cleared from the new statusz) make the set the
//     platform's operational "this session has a live process"
//     memory. The known fault window: a live-but-idle session
//     past the TTL with no boot-epoch proof reads restored —
//     honest (no live evidence), and the quiet wake's DELIVERY,
//     not the label, is the contract that matters;
//   - otherwise (indexed, workspace running, no live evidence) →
//     restored: the session's identity persists but nothing
//     attests a live process — the compute-refresh class.
//
// Absent from the answer map = UNKNOWN: the ref did not resolve (a
// degraded identity read, an unindexed session) or the live legs are
// unwired. Unknown never alerts and never labels (quiet.go's fail-
// toward-silence posture, verbatim).

import (
	"context"
	"log/slog"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// boardWorkspacePhases answers the phase cache's per-workspace map
// (the proxy handler's GetAllKnownPhases — nil-safe before the
// watcher starts; an unseen workspace is never suspended, the freeze
// source's own honesty rule).
type boardWorkspacePhases func() map[string]string

// boardActiveSessions answers the workspace's wsstate ACTIVE set (one
// Redis SMEMBERS per distinct workspace per read; the boot-epoch
// converge pass keeps the set honest across pod restarts).
type boardActiveSessions func(ctx context.Context, workspaceID string) map[string]bool

// SetLiveLegs wires the live derivation's two platform legs (app.go,
// once, before the first read — the busyFn late-binding posture:
// construction order stays free). Either leg may be nil; a nil leg is
// honest absence (suspends nothing, attests nothing live).
func (h *boardLivenessHub) SetLiveLegs(phases boardWorkspacePhases, active boardActiveSessions) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.livePhases = phases
	h.liveActive = active
}

// LiveAssignees implements board.AssigneeLiveSource. The answer map
// carries ONLY the resolved refs, keyed by the ref exactly as passed
// (raw harness id or phrase — the identity leg resolves both).
func (h *boardLivenessHub) LiveAssignees(ctx context.Context, refs []string) map[string]string {
	out := make(map[string]string, len(refs))
	if h == nil || len(refs) == 0 {
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, boardObserveBudget)
	defer cancel()

	arefs := make([]board.AssigneeRef, 0, len(refs))
	for _, r := range refs {
		if r != "" {
			arefs = append(arefs, board.AssigneeRef{SessionID: r})
		}
	}
	if len(arefs) == 0 {
		return out
	}
	rows, err := h.resolveRefs(ctx, arefs)
	if err != nil {
		// Degraded identity resolve: NO ref is labeled (unknown — the
		// safe direction), loudly. The surface degrades for this read
		// only; the next read retries one cheap query.
		slog.WarnContext(ctx, "board: live-surface resolve degraded this read (all unknown)",
			"refs", len(arefs), "err", err.Error())
		return out
	}

	legs := h.liveLegs()
	// ONE consult per call, never per row (the polled read path's N+1
	// rule): the suspension set is ONE phase-map pass over the whole
	// cluster, and the ACTIVE set is ONE Redis SMEMBERS per DISTINCT
	// workspace (the per-call cache below) — a 50-row feed pays one of
	// each per workspace, not fifty.
	suspended := legs.suspendSet()
	activeCache := make(map[string]map[string]bool)
	for _, row := range rows {
		if state, labeled := legs.classify(ctx, h, row, suspended, activeCache); labeled {
			out[row.ref] = state
		}
	}
	return out
}

// liveLegs snapshots the derivation's platform legs (one read per
// live call — the seams' call hygiene: the phase cache is an in-memory
// read; the ACTIVE set is one Redis SMEMBERS per distinct workspace
// PER CALL, cached by the caller).
func (h *boardLivenessHub) liveLegs() boardLiveLegs {
	h.mu.Lock()
	defer h.mu.Unlock()
	return boardLiveLegs{phases: h.livePhases, active: h.liveActive}
}

type boardLiveLegs struct {
	phases boardWorkspacePhases
	active boardActiveSessions
}

// suspendSet answers the suspension set from the phase cache (nil legs
// or an unseen workspace suspend nothing — the freeze source's own
// honesty rule).
func (l boardLiveLegs) suspendSet() map[string]bool {
	if l.phases == nil {
		return nil
	}
	all := l.phases()
	if all == nil {
		return nil
	}
	set := make(map[string]bool, 2)
	for id, phase := range all {
		switch phase {
		case string(v1.WorkspacePhaseSuspending), string(v1.WorkspacePhaseSuspended):
			set[id] = true
		}
	}
	return set
}

// classify answers one resolved row's live state (labeled=false =
// UNKNOWN — the row is absent from the answer map, never a fabricated
// label). POSITIVE evidence only, in precedence order: tombstoned →
// gone; unindexed → unknown; suspended → restored; busy → live; ACTIVE
// set → live; else → restored (indexed, workspace running, no live
// evidence — the compute-refresh class). The consults arrive PRE-
// RESOLVED (the suspended set + the per-call ACTIVE-set cache): the
// per-row N+1 is LiveAssignees's problem, solved once per call there —
// classify consults the cache, never the platform legs directly.
func (l boardLiveLegs) classify(ctx context.Context, h *boardLivenessHub, row sessionIndexRow, suspended map[string]bool, activeCache map[string]map[string]bool) (string, bool) {
	if row.deleted {
		return board.AssigneeLiveStateGone, true
	}
	if !row.present {
		return "", false // unindexed: unknown (never a fabricated label)
	}
	if suspended[row.workspaceID] {
		// The pod is torn down; the session is PVC-persisted
		// metadata until resume (the resume-to-wake class).
		return board.AssigneeLiveStateRestored, true
	}
	if h.busyFn != nil {
		if busy, known := h.busyFn(row.workspaceID, row.rawID); known && busy {
			return board.AssigneeLiveStateLive, true // mid-turn: a live process attested
		}
	}
	if l.active != nil {
		set, cached := activeCache[row.workspaceID]
		if !cached {
			set = l.active(ctx, row.workspaceID)
			activeCache[row.workspaceID] = set
		}
		if set[row.rawID] || (row.phrase != "" && set[row.phrase]) {
			return board.AssigneeLiveStateLive, true
		}
	}
	// Indexed, workspace running, NO live evidence: the
	// compute-refresh class — restored, resumable, not blind-
	// wakeable.
	return board.AssigneeLiveStateRestored, true
}
