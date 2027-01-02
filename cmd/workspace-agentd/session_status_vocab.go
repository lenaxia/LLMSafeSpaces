// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// session_status_vocab.go — issue #2151 lane 6 (phase-1 state audit
// finding D9): the ONE table-driven state mapping for the harness's
// raw /session/status values. The #1574 definition discipline the
// projection already has (deriveBusyComponents: one busy definition,
// computed once, served to every view — "two definitions of busy is
// how the #1573 tracker/projection divergence happened; this is the
// only one") applied to the raw-status plane: the mapping is defined
// here once and every surface that classifies a live registry value
// reads it —
//
//   - the statusz registry floor (session_tracker.go
//     applyRegistryFloorLocked — #1672),
//   - the tracker's own SSE session.status marks
//     (handleSessionStatus),
//   - the sessionstate authority's live-turn seeds
//     (sessionstate_wiring.go — the #1722 settle gate),
//   - MCP session_metadata's busy flag and every other MCP busy
//     classification (mcp_tools.go),
//   - the 0073 presence row's state mapping (the pi leg,
//     board_presence_publisher.go).
//
// Before this table the surfaces answered the same session with three
// vocabularies: the floor counted busy/retry/error/compacting as
// live, session_metadata counted busy/retry, and the presence row
// counted busy only — a harness session in `error` read BUSY on the
// statusz floor and NOT-busy on session_metadata, two agentd surfaces
// with opposite answers for one session (D9).
//
// THE MAPPING DECISION (the lane's ruling, pinned by P-D9): a raw
// status value is live turn activity — busy — iff the harness has NOT
// declared the turn ended. Only "idle" declares a turn ended. busy
// (streaming), retry (backoff inside a running turn — the turn
// resumes, it did not fail), error (a turn tearing down: the #1722
// wire observation has the abort's clear burst as session.error THEN
// session.status idle ~30ms apart — error is PRE-idle, and the mark
// it leaves must survive until idle evidence lands, exactly the
// conservative posture the tracker marks and the settle gate already
// held), and compacting (a compaction turn is a turn) all mean a turn
// is in flight. A value the table does not know is never busy
// evidence — the registry knowing nothing is not a turn declaration
// either way (an UNREADABLE registry never reaches the table: both
// floor and seeds handle read failure conservatively before this
// mapping is consulted).
//
// This is the raw-status plane's answer — "has the harness declared
// the turn ended?" — and deliberately NOT the projection's #1574
// derived busy (streaming ∥ in-flight parts ∥ queue depth, the
// #1578 errored-session veto included), which folds event evidence
// rather than reading the registry. The two compose where they meet
// (the floor respects the #1574 pending-ask carve-out; the settle
// clears only against authority idle proof), but each is the single
// definition for its own input plane.
type sessionStatusClass struct {
	// liveTurn is the ONE busy answer every surface must give for
	// this raw /session/status value.
	liveTurn bool
}

// sessionStatusTable is THE mapping — one row per raw /session/status
// value the harness vocabulary defines. P-D9 pins both its content
// (the answers are the decision) and its consumption (every surface
// reads it): the pin drives the statusz floor, MCP session_metadata,
// and the presence row per row and asserts one answer.
//
// "running" is the 2.x presence word: the seam's 2.x registry arm
// (GET /api/session/active) carries the entry's type verbatim, and a
// present entry is a live turn. Without this row session_metadata
// answered busy:false for every running session on a 2.x pod
// (tsk-fossil-trinket-cheers).
var sessionStatusTable = map[string]sessionStatusClass{
	"busy":       {liveTurn: true},
	"running":    {liveTurn: true},
	"retry":      {liveTurn: true},
	"error":      {liveTurn: true},
	"compacting": {liveTurn: true},
	"idle":       {liveTurn: false},
}

// sessionStatusSaysBusy classifies one raw /session/status value with
// the lane-6 table — the single raw-status busy vocabulary. Unknown
// values (and the empty/absent entry) are not live: wire drift is
// never busy evidence.
func sessionStatusSaysBusy(status string) bool {
	return sessionStatusTable[status].liveTurn
}
