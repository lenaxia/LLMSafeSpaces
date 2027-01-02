// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// admission.go — #2265 M3 (design 0076 §5): the memory guard, one consult
// shared by every claim-mint site. The verdict lives reporter-side in the
// existing pressure sample (PressureSample.SpawnDefer, computed with the
// min(15% × limit, 8 GiB) floor + hysteresis and pushed over the existing
// 30s seam — no new transport, no new endpoint); the engine's side is a
// field consult and a LOUD deferral:
//
//   - the guard is a quiet NO-MINT (the #1747 backpressure shape, never a
//     rejection): the row stays backlog, unclaimed, attempts unchanged —
//     the deferral is a scheduling decision, not a story state. No stage,
//     no flag, no overlay: the guard lives entirely in the claim path.
//   - the deferral is NEVER silent (the charter's hard rule): every
//     deferral decision at a mint site is one slog Warn line carrying the
//     workspace/project/task and the numbers, so "why is my board idle"
//     is answered from the logs.
//   - retry-later needs no new timer: the 30s sweep re-scans, every
//     terminal transition and unblock pokes the event-driven drive, and
//     the sample refreshes every 30s (worst case one sweep of staleness).
//   - silence heals (F5/F6): no sample, or a stale one (2m TTL), means
//     the guard is OPEN — the failure direction is always open, never
//     stuck-closed.
//
// The consult also folds the #1747 pressure latch (Pressured) in: a pod
// under 0.90 pressure defers admission exactly like one below the memory
// floor — one admission verdict per workspace, not two overlapping gates
// (§5.1: "the guard replaces the anonymous Pressured() check with the
// admission-aware consult").

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
)

// admissionDeferred consults the workspace's live pressure sample for
// SPAWN ADMISSION (every claim-mint site's one gate): the #1747 pressure
// latch (pod health — CPU/memory/disk at the 0.90-enter marks) OR the
// memory floor (SpawnDefer — "is there room for one more worker").
// deferred=false is the common case and consults nothing further; a
// deferred verdict carries the reason the mint site logs and (on the
// manual lever) surfaces.
//
// E (the 2026-12-18 incident's fail-open hole): a nil sample — the
// reporter dead or absent, exactly the incident's shape (the push seam
// starved first and the gate opened) — first consults the CRD memory
// probe (crdMemoryDeferred) before opening. A fresh sample always wins
// (the probe is the stale-sample backstop, never a second opinion).
//
// 2026-12-27: the DEBOUNCED board backpressure state (pressure_state.go)
// also defers while active — through its clear dwell — so "claims are
// gated" on the banner is true for the whole announced episode (the
// TLA+ model's NoMintUnderPressure). The raw consult is unchanged and
// shared with the state (rawAdmissionDeferred → sampleAdmissionVerdict).
func (s *Service) admissionDeferred(ctx context.Context, workspaceID string) (bool, string) {
	if deferred, reason, _ := s.rawAdmissionDeferred(ctx, workspaceID); deferred {
		return true, reason
	}
	if active, since := s.pressureActive(workspaceID); active {
		return true, "board backpressure clearing (active since " + since.UTC().Format(time.RFC3339) +
			"; the guard reads open — admission reopens after the clear dwell)"
	}
	return false, ""
}

// crdMemoryAdmitRatio is the fallback's admit mark — the pressure
// latch's own 0.90-enter mark (§5.1: one admission verdict per
// workspace, one ratio vocabulary).
const crdMemoryAdmitRatio = 0.90

// crdMemoryProbeBudget bounds the stale-sample backstop's CR read: the
// mint sites consult admissionDeferred while HOLDING the workspace's
// fleet advisory lock and open row-locked transactions (claimOnce's
// lock at engine.go, the stage/persona/sweep writes), and the CRD
// client is built with no client-side timeout of its own
// (pkg/kubernetes newLLMSafespacesV1Client: config.Timeout = 0). An
// unbounded probe under a degraded API server turns the fail-open
// backstop into a FAIL-HANG that stalls every mint for the workspace —
// the incident's starvation shape wearing a new costume. A deadline
// turns a hung GET into an ok=false verdict: the open semantics below.
const crdMemoryProbeBudget = 2 * time.Second

// CRDMemoryProbe reports the target workspace pod's cgroup memory from
// the controller-polled CRD status (MemoryUsedBytes/MemoryTotalBytes —
// out-of-band from the pod's own pressure reporter): used bytes, limit
// bytes, ok. ok=false on ANY failure (CRD unreadable, no memory
// fields) — the backstop must never close the gate on its own failure.
// The probe receives a ctx already bounded by crdMemoryProbeBudget;
// a transport that honors cancellation converts the budget into the
// ok=false fail-open verdict.
type CRDMemoryProbe func(ctx context.Context, workspaceID string) (usedBytes, totalBytes int64, ok bool)

// WithCRDMemoryProbe installs the fail-open backstop (E): consulted
// ONLY when the pressure sample is absent/stale. Production wires the
// API's Workspace CR read; tests construct the probe directly.
func WithCRDMemoryProbe(p CRDMemoryProbe) Option {
	return func(s *Service) { s.crdMemoryProbe = p }
}

// crdMemoryDeferred is the stale-sample backstop: a pod at/over the
// admit ratio defers with a LOUD reason (the charter's never-silent
// deferral discipline — the mint site's logAdmissionDeferral carries
// it). No probe, a probe miss, an unreadable ratio, or a probe that
// outlives crdMemoryProbeBudget keeps today's open semantics — the
// deadline is a fail-OPEN verdict, never a fail-closed one.
func (s *Service) crdMemoryDeferred(ctx context.Context, workspaceID string) (bool, string) {
	if s.crdMemoryProbe == nil {
		return false, ""
	}
	probeCtx, cancel := context.WithTimeout(ctx, crdMemoryProbeBudget)
	defer cancel()
	used, total, ok := s.crdMemoryProbe(probeCtx, workspaceID)
	if probeCtx.Err() != nil || !ok || total <= 0 {
		// The deadline fired (or the parent ctx died): the CR answer
		// is either absent or arrived too late to trust as fresh —
		// open, per the backstop's own discipline.
		return false, ""
	}
	if float64(used)/float64(total) < crdMemoryAdmitRatio {
		return false, ""
	}
	pct := int(float64(used) / float64(total) * 100) //nolint:gosec // G115: the ratio is 0..~1+; the int is display-only
	return true, fmt.Sprintf("pod memory at %d%% of limit (CRD status fallback — the pressure sample is absent/stale; the reporter may be starved)", pct)
}

// logAdmissionDeferral is the guard's NEVER-SILENT rule (#2265 M3, §5.4):
// one Warn line per deferral decision at the mint site, carrying the
// identifiers an operator needs when they ask why the board is idle.
// The task/project keys are best-effort — some sites defer before a
// candidate row is even locked (the drive-level consults) and pass "".
func (s *Service) logAdmissionDeferral(ctx context.Context, workspaceID, projectID, taskID, reason string) {
	slog.WarnContext(ctx, "board: claim mint deferred — spawn admission guard (the row stays backlog, attempts unchanged; the drive retries)",
		"workspace_id", workspaceID, "project_id", projectID, "task_id", taskID, "reason", reason)
}

// admissionDeferredForProject resolves the row's target workspace inside
// the caller's transaction and runs the consult (the in-transaction mint
// sites: the pending-input re-claim exit). An unresolvable workspace
// reads OPEN — the guard never starves a board on a lookup failure (the
// safe direction of every seam here).
func (s *Service) admissionDeferredForProject(ctx context.Context, tx pgx.Tx, projectID, taskID string) bool {
	var ws string
	if err := tx.QueryRow(ctx, `SELECT target_workspace_id::text FROM projects WHERE id=$1`, projectID).Scan(&ws); err != nil || ws == "" {
		return false
	}
	deferred, reason := s.admissionDeferred(ctx, ws)
	if deferred {
		s.logAdmissionDeferral(ctx, ws, projectID, taskID, reason)
	}
	return deferred
}
