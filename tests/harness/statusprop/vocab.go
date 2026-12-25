// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package statusprop

// vocab.go — the suite's harness-blind contract vocabulary: the turn
// phases (the matrix's second axis), the lifecycle edges (the first),
// and the D9 status-fold table the suite asserts against the REAL
// authority fold.
//
// THE TWO PLANES, named precisely (the #2151 lane-6 ruling this suite
// must not blur):
//
//   - The RAW-STATUS plane ("has the harness declared the turn
//     ended?") — busy/retry/error/compacting all mean a turn is in
//     flight, only idle declares it ended — is owned by
//     cmd/workspace-agentd's sessionStatusTable and pinned THERE
//     (TestPin_D9_OneBusyAnswerPerStatusValue). This suite never
//     re-answers that plane.
//
//   - The EVENT-FOLD plane (the authority's #1574 derived busy over
//     contract events — the plane THIS suite drives) folds each ABI
//     status/event value to ONE busy answer, and every surface the
//     truth carries (SessionView.Status, .Busy, .BusyComponents) must
//     give THE SAME answer for the same value — three vocabularies
//     with opposite answers for one session is exactly the D9 incident
//     shape. The table below is that fold's answers, asserted live
//     through the real machinery (TestHarnessStatusPropagationEdges_D9StatusFold),
//     not re-declared for any harness.

import (
	"fmt"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// Phase is the matrix's second axis: the turn phase a session carries
// AT the lifecycle edge (and, for the restore edge, the phase the
// restored session is driven to).
type Phase string

const (
	// PhaseBusy — a turn is in flight (live turn activity).
	PhaseBusy Phase = "busy"
	// PhaseSettled — the turn ended against the settle witness (idle
	// declared, response projectable).
	PhaseSettled Phase = "settled"
	// PhaseFailed — the turn failed TYPED (B2: never silence, never a
	// completed-empty turn).
	PhaseFailed Phase = "failed"
)

// String renders the phase for leg names and dumps.
func (p Phase) String() string { return string(p) }

// Edge is the matrix's first axis: the lifecycle edge under test.
type Edge string

const (
	EdgeSpawn   Edge = "spawn"
	EdgeRestore Edge = "restore"
	// EdgeRestart is harness process death mid-turn + the documented
	// boot recovery (B7's pod-restart edge at the suite's composition).
	EdgeRestart Edge = "restart"
	// EdgeReclaim is the board claim re-drive mid-chain (B7) — at the
	// suite's composition, the authority's evidence pass re-reading the
	// lapsed claim's store truth (the claim-token guard's "re-read").
	EdgeReclaim Edge = "re-claim"
	// EdgeUpgrade is the harness-upgrade generation boundary (B7).
	EdgeUpgrade Edge = "upgrade"
	// EdgeConcurrent is the charter's sixth lifecycle edge: two live
	// sessions on ONE harness at the same time. The edge has no phase
	// axis of its own — it drives sessions in DIFFERENT phases
	// simultaneously and asserts each truth row answers its OWN phase
	// (one session's truth bleeding into another session's projection
	// is the 2026-12-14 pod-wide delivery ledger's pollution class at
	// the truth read). It runs as the dedicated concurrent leg
	// (concurrent.go), not a matrix cell: the 15-cell matrix is B3's
	// edge×phase contract; concurrency is the rows' ISOLATION contract
	// on top of it — both ride the same ONE implementation over the
	// handle.
	EdgeConcurrent Edge = "concurrent"
	// EdgeScript labels the fake's own scripted awaits (a breach there
	// names the script's edge context, never a lifecycle edge).
	EdgeScript Edge = "script"
)

// String renders the edge for leg names and dumps.
func (e Edge) String() string { return string(e) }

// statusFold is one ABI status value's ONE busy answer on the event-
// fold plane — the answer every truth surface must give.
type statusFold struct {
	status abiv1.SessionStatus
	// liveTurn is the busy answer.
	liveTurn bool
	// evidenceNeutral marks a value that is evidence EITHER WAY: it
	// never marks busy AND never clears a live busy mark (wire drift is
	// not a turn declaration — the D9 ruling, both directions).
	evidenceNeutral bool
}

// abiStatusFoldTable is the D9 vocabulary at the event-fold plane —
// the answers the REAL authority fold is asserted to give (one per
// value, across every surface).
//
//	BUSY / COMPACTING — live turn activity (a compaction turn is a
//	turn, #1602; the projection marks busy on both).
//	ERROR — the turn's failure landed: the fold ends the turn exactly
//	as IDLE does (projection.go's r5-finding-1 ruling — the snapshot's
//	busy override must not report BUSY forever), and the failure stays
//	TYPED in the stream (B2's plane). Note this is the EVENT-fold
//	plane's answer; the raw-status plane's tracker floor holds `error`
//	as PRE-idle until idle evidence lands (the conservative posture) —
//	different input planes, each with its ONE answer, each pinned where
//	it lives.
//	IDLE — the turn ended (the ONLY settle-declaring value).
//	UNSPECIFIED / UNKNOWN — evidence neutral: never busy evidence,
//	never settle evidence.
var abiStatusFoldTable = []statusFold{
	{status: abiv1.SessionStatus_SESSION_STATUS_BUSY, liveTurn: true},
	{status: abiv1.SessionStatus_SESSION_STATUS_COMPACTING, liveTurn: true},
	{status: abiv1.SessionStatus_SESSION_STATUS_ERROR, liveTurn: false},
	{status: abiv1.SessionStatus_SESSION_STATUS_IDLE, liveTurn: false},
	{status: abiv1.SessionStatus_SESSION_STATUS_UNKNOWN, liveTurn: false, evidenceNeutral: true},
	{status: abiv1.SessionStatus_SESSION_STATUS_UNSPECIFIED, liveTurn: false, evidenceNeutral: true},
}

// statusIdleABI is the fold's settle-declaring value (the ONLY idle
// declaration — B3's vocabulary).
var statusIdleABI = abiv1.SessionStatus_SESSION_STATUS_IDLE

// abiStatusName renders one ABI status value for leg names and dumps
// (the proto enum's short name).
func abiStatusName(s abiv1.SessionStatus) string {
	name, ok := abiv1.SessionStatus_name[int32(s)] //nolint:gosec // G115: enum values are in range
	if !ok || name == "" {
		return fmt.Sprintf("SESSION_STATUS(%d)", int32(s)) //nolint:gosec // G115: enum values are in range
	}
	return name
}
