// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// live.go — the read edge's live-vs-restored session-truth seam (the
// 2026-12-16 dead-session-claim-holder leg, deliverable 2): the board
// assignee fields surface whether the row's assignee session is LIVE
// (wakeable — a live process will receive a wake) or RESTORED
// (PVC-persisted metadata but no live process — the compute-refresh
// class: the session index still resolves it, send_message fails with
// the bare not-found).
//
// The seam is the busy.go/quiet.go house pattern (POOR and PURE): one
// batched question per read — "for each assignee ref, is the session
// live, restored-but-not-running, or gone?" — no cursors, no sweep
// state. Nil = inert: every row renders unknown (the omitted field),
// the honest answer when the platform side cannot be asked.
//
// Answer honesty (the adapter side defines it; stated here for the
// wire): the three states are the platform's OPERATIONAL truth —
//
//   - live: there is positive evidence a live process would receive a
//     wake (mid-turn attestation or fresh activity under the current
//     pod);
//   - restored: the session's identity persists (the index row — the
//     PVC-persisted transcript) but no live process is attested: the
//     compute-refresh class. A wake to it may still RESUME it
//     (restore-from-PVC delivery) — the state means "not attested
//     running", never "provably dead";
//   - gone: the index row is tombstoned (deleted_at) — the #1850/1882
//     verdict, not a judgment call.
//
// Absent from the answer map = UNKNOWN (the ref never resolved —
// index lag, degraded consult): unknown never alerts and never
// labels. The wake behavior this surface feeds is the nudger's
// classify-on-failure legs (the resume-or-LOUD remediation) — the
// label is the truth surface, the wake contract does not depend on
// its freshness.

import (
	"context"
)

// AssigneeLive states (the wire vocabulary, the board row's
// assigneeLiveState field).
const (
	// AssigneeLiveStateLive — positive evidence a live process would
	// receive a wake.
	AssigneeLiveStateLive = "live"
	// AssigneeLiveStateRestored — PVC-persisted metadata (the index
	// row resolves) with NO attested live process: the compute-refresh
	// class. Resumable, not wakeable-blind.
	AssigneeLiveStateRestored = "restored"
	// AssigneeLiveStateGone — the index row is tombstoned.
	AssigneeLiveStateGone = "gone"
)

// AssigneeLiveSource answers "what is this assignee session's live
// state RIGHT NOW?" for the read edge (the truth surface). One
// batched call per read; the answer map carries ONLY the resolved
// refs (absent = unknown — never a fabricated state). Refs are the
// assignee values as displayed (raw harness id or #1756 phrase — the
// production adapter resolves both). Implementations must be cheap
// (in-memory consults after at most one identity resolve) and must
// NEVER mutate observation state: this query is not evidence for the
// lease ladder (the same purity as the busy/quiet seams).
type AssigneeLiveSource interface {
	LiveAssignees(ctx context.Context, refs []string) map[string]string
}

// WithLiveSource installs the live-vs-restored truth seam. Nil (or
// absent) is the inert posture: no row carries a live state — every
// claimed row renders the honest unknown, never a fabricated label.
func WithLiveSource(src AssigneeLiveSource) Option {
	return func(s *Service) { s.liveSrc = src }
}

// liveReportable is the live pass's eligibility gate: any claimed
// in_progress row with an assignee (the quiet pass's gate verbatim —
// the truth surface is exactly as wide as the quiet figure, the two
// surfaces an operator reads together).
func liveReportable(t *Task) bool {
	return t != nil &&
		t.Stage == StageInProgress &&
		t.assigneeIdentity() != ""
}

// decorateAssigneeLive is the read edge's live pass: collect the
// reportable rows' assignee refs, ask the seam ONE batched question,
// stamp AssigneeLiveState everywhere answered. Failure degrades to
// unknown (the omitted field), never an invented label. Called beside
// the busy/quiet decorate passes.
func (s *Service) decorateAssigneeLive(ctx context.Context, tasks ...*Task) {
	src := s.liveSrc
	if src == nil || len(tasks) == 0 {
		return // inert seam: unknown everywhere (the honest default)
	}
	eligible := make([]*Task, 0, len(tasks))
	refs := make([]string, 0, len(tasks))
	for _, t := range tasks {
		if t == nil {
			continue
		}
		t.AssigneeLiveState = "" // re-derived fresh every read
		if liveReportable(t) {
			eligible = append(eligible, t)
			refs = append(refs, t.assigneeIdentity())
		}
	}
	if len(refs) == 0 {
		return
	}
	answers := src.LiveAssignees(ctx, refs)
	if len(answers) == 0 {
		return
	}
	for _, t := range eligible {
		if state, ok := answers[t.assigneeIdentity()]; ok && state != "" {
			t.AssigneeLiveState = state
		}
	}
}
