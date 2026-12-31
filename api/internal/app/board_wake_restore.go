// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_wake_restore.go — the wake-to-restored-session contract (the
// 2026-12-16 dead-session-claim-holder leg, deliverable 3): a board
// wake whose target session is restored-but-not-running (PVC-persisted
// metadata, no attested live process) either RESUMES it
// (restore-from-PVC via the workspace activator, then deliver) or
// fails LOUDLY with the resume remediation — NEVER the bare
// "session not found" that stranded the 2026-12-16 incident's three
// claim rows.
//
// The class the evidence named: send_message to a dead-but-indexed
// session returned the bare not-found — every surface (the log line,
// the reclaim audit, the operator's read) carried no truth about WHY
// (the session index still resolved the assignee; only the pod-side
// process was gone). The nudger's failure path now classifies the
// delivery outcome against the live-vs-restored truth
// (board_live_source.go) and either:
//
//   - the workspace is Suspending/Suspended (POSITIVE evidence only —
//     the freeze source's own honesty rule): resume it through the
//     SAME activator seam the spawner/salvage use (restore-from-PVC,
//     ~13–19s measured), then deliver ONCE. Success is the wake
//     landing in the resumed session; failure falls through to the
//     LOUD wrap with the resume attempt recorded.
//   - the delivery failed not-found (the provably-dead class) with
//     the workspace running: the session is indexed-but-not-running —
//     the LOUD wrap carries the restored truth + the two remediations
//     (resume the workspace, or re-arm the claim — the engine's
//     delivery-failure reclaim performs the re-arm).
//   - anything else (timeouts, 5xx, a pod restarting): the error
//     passes through UNCHANGED — ambiguous stays ambiguous (the
//     engine's undecidable-delivery contract keys on it).
//
// The engine treats every returned error as undecidable → the
// delivery-failure reclaim (reclaimFailedNudgeTx): the verbatim LOUD
// cause rides the reclaim audit row (boundedCause), so the trail —
// not just a warn log — carries why the claim ended.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// boardWakeResumeBudget bounds one restore-from-PVC resume attempt
// (the measured suspend→resume is ~13–19s; 90s is the observability
// margin — a stalled resume fails LOUDLY here rather than hanging the
// detached delivery goroutine, whose own budget is boardV1DeliveryBudget).
const boardWakeResumeBudget = 90 * time.Second

// boardWakeResumedSendBudget bounds ONE direct send after a successful
// resume (a resumed pod's agentd answers within the ~2s hygiene; the
// margin covers cold image pulls the resume leg may pay).
const boardWakeResumedSendBudget = 60 * time.Second

// boardWorkspaceActivator is the resume seam (the spawner/salvage
// activator's EnsureActive — narrow, test-injectable).
type boardWorkspaceActivator interface {
	EnsureActive(ctx context.Context, workspaceID string, timeout time.Duration) (podIP string, err error)
}

// boardWakeRestorer carries the wake-recovery legs. nil phases (the
// watcher unseen) or a nil activator degrade to pass-through: the
// wake fails exactly as it did (loudly wrapped when not-found), never
// a speculative resume.
type boardWakeRestorer struct {
	phases    boardWorkspacePhases
	activator boardWorkspaceActivator
}

func newBoardWakeRestorer(phases boardWorkspacePhases, activator boardWorkspaceActivator) *boardWakeRestorer {
	return &boardWakeRestorer{phases: phases, activator: activator}
}

// recoverNudge is the nudger's classify-on-failure leg. err is the
// FIRST delivery attempt's outcome; text is the sentinel to (re)deliver
// (the caller's composed, enveloped message — re-sent verbatim, so the
// original origin and queuedAt survive the resume-to-deliver leg).
//
//lsp:prompt-sink text
func (r *boardWakeRestorer) recoverNudge(ctx context.Context, what string, sender boardV1Sender,
	userID, workspaceID, sessionID, text string, err error) error {
	if err == nil || r == nil {
		return err
	}
	suspended := r.workspaceSuspended(workspaceID)
	if suspended && r.activator != nil {
		// The resume leg: restore-from-PVC, then deliver once. The
		// resume is the wake's OWN remediation — a suspended
		// workspace's claim holder is PVC-persisted, and the resumed
		// pod's harness may attach the session straight off the
		// transcript.
		podIP, rerr := r.activator.EnsureActive(ctx, workspaceID, boardWakeResumeBudget)
		if rerr != nil {
			return boardWakeLoudError(sessionID, fmt.Sprintf(
				"the workspace is suspended and the resume-to-deliver attempt FAILED (restore-from-PVC did not complete in %s): resume the workspace manually or re-arm the claim — the claim was released; resume error: %v",
				boardWakeResumeBudget, rerr), err)
		}
		slog.InfoContext(ctx, "board wake: workspace resumed for the wake delivery (restore-from-PVC)",
			"what", what, "workspace", workspaceID, "session", sessionID, "pod_ip", podIP)
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), boardWakeResumedSendBudget)
		defer cancel()
		raw, rerr := sender.ResolveSessionRef(sctx, workspaceID, sessionID)
		if rerr == nil {
			_, rerr = sender.Send(sctx, userID, workspaceID, raw, text, session.SendOpts{})
		}
		if rerr == nil {
			return nil // the wake landed in the resumed session
		}
		return boardWakeLoudError(sessionID, fmt.Sprintf(
			"the workspace WAS resumed (restore-from-PVC completed) but the delivery still failed — the session is restored-but-unreachable: re-arm the claim (the claim was released); resumed-send error: %v",
			rerr), rerr)
	}
	if isProvablyDeadSession(err) {
		// The bare-not-found kill: the remediation text replaces the
		// incident's unexplained verdict. The engine's reclaim (the
		// re-arm) carries this verbatim on the audit row.
		remediation := "the session is indexed-but-not-running (RESTORED — PVC-persisted metadata, no attested live process): resume the workspace (restore-from-PVC) and re-send, or re-arm the claim"
		var miss *boardSessionRefMissError
		if errors.As(err, &miss) {
			// A registry miss is not a restored session: no session_index
			// row (absent or tombstoned) means there is nothing to resume.
			remediation = "the session is not in the session index (absent or deleted — nothing to resume): re-arm the claim"
		} else if suspended {
			// Suspended but no activator wired (the degraded posture):
			// still loud, still truthful about what was attempted.
			remediation = "the workspace is suspended and no resume seam is wired: resume the workspace manually or re-arm the claim"
		}
		return boardWakeLoudError(sessionID, remediation, err)
	}
	return err // ambiguous stays ambiguous — the engine's own contract
}

// workspaceSuspended answers from the phase cache (POSITIVE evidence
// only — an unseen workspace is never suspended, the freeze source's
// honesty rule).
func (r *boardWakeRestorer) workspaceSuspended(workspaceID string) bool {
	if r == nil || r.phases == nil || workspaceID == "" {
		return false
	}
	all := r.phases()
	if all == nil {
		return false
	}
	switch all[workspaceID] {
	case string(v1.WorkspacePhaseSuspending), string(v1.WorkspacePhaseSuspended):
		return true
	}
	return false
}

// boardWakeLoudError wraps a wake-delivery failure with the
// restored-session truth and the resume remediation — the contract
// the evidence demanded ("never the bare not-found"). The wrap carries
// the original error UNCONDITIONALLY (%w) so every downstream
// classification chains through it — errors.Is for the sentinel
// not-found AND errors.As for every other typed verdict (the V1 wire's
// HTTPStatusError 404/410 — isProvablyDeadSession's second
// provably-dead shape included).
func boardWakeLoudError(sessionID, remediation string, cause error) error {
	if cause == nil {
		return nil
	}
	return fmt.Errorf("board wake: session %s could not be woken — %s (cause: %w)", sessionID, remediation, cause)
}
