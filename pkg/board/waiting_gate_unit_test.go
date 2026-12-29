// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

import (
	"strings"
	"testing"
	"time"
)

// TestTaskWaitingGate_NamesTheStructuralGate (2026-12-28, workspace
// aacdc929): a ready story the claim predicates exclude structurally
// must read the gate that excludes it, never a cap it never reaches.
// Pre-fix every such row read concurrency_limit once the owner's cap
// saturated, and a row still inside its own retry cooldown read as
// ready (the inverted comparison).
func TestTaskWaitingGate_NamesTheStructuralGate(t *testing.T) {
	now := time.Date(2026, 12, 28, 5, 0, 0, 0, time.UTC)
	future := now.Add(10 * time.Minute)
	past := now.Add(-10 * time.Minute)
	active := func() *Project { return &Project{Status: ProjectActive} }
	ready := func() *Task { return &Task{Stage: StageBacklog, Kind: "story"} }

	cases := []struct {
		name     string
		task     func() *Task
		proj     func() *Project
		epic     string
		eligible bool
		code     string
	}{
		{"claimable", ready, active, EpicActive, true, ""},
		{"draft epic", ready, active, EpicDraft, false, WaitingEpicDraft},
		{"paused epic", ready, active, EpicPaused, false, WaitingEpicPaused},
		{"completed epic", ready, active, EpicCompleted, false, WaitingEpicInactive},
		{"paused project", ready, func() *Project { p := active(); p.Paused = true; return p }, EpicActive, false, WaitingProjectPaused},
		{"archived project", ready, func() *Project { return &Project{Status: ProjectArchived} }, EpicActive, false, WaitingProjectInactive},
		{"project gate outranks epic gate", ready, func() *Project { p := active(); p.Paused = true; return p }, EpicDraft, false, WaitingProjectPaused},
		{"row cooldown in the future", func() *Task { x := ready(); x.CooldownUntil = &future; return x }, active, EpicActive, false, WaitingCooldown},
		{"row cooldown elapsed", func() *Task { x := ready(); x.CooldownUntil = &past; return x }, active, EpicActive, true, ""},
		{"slot cooldown in the future", ready, func() *Project { p := active(); p.SlotCooldownUntil = &future; return p }, EpicActive, false, WaitingSlotCooldown},
		{"slot cooldown elapsed", ready, func() *Project { p := active(); p.SlotCooldownUntil = &past; return p }, EpicActive, true, ""},
		{"epic read failed degrades to eligible", ready, active, "", true, ""},
		{"blocked row: no note", func() *Task { x := ready(); x.IsBlocked = true; return x }, active, EpicDraft, false, ""},
		{"paused row: no note", func() *Task { x := ready(); x.Paused = true; return x }, active, EpicActive, false, ""},
		{"pending_input row: no note", func() *Task { x := ready(); x.PendingInput = true; return x }, active, EpicActive, false, ""},
		{"in_progress row: no note", func() *Task { x := ready(); x.Stage = StageInProgress; return x }, active, EpicActive, false, ""},
		{"wrap-up row: no note", func() *Task { x := ready(); x.Kind = TaskKindWrapup; return x }, active, EpicActive, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			eligible, code, detail := taskWaitingGate(tc.task(), tc.proj(), tc.epic, now)
			if eligible != tc.eligible || code != tc.code {
				t.Fatalf("taskWaitingGate = (%v, %q), want (%v, %q)", eligible, code, tc.eligible, tc.code)
			}
			if (code == "") != (detail == "") {
				t.Fatalf("a code carries a detail and only a code does: code=%q detail=%q", code, detail)
			}
		})
	}
}

// TestConcurrencyWaiting_NamesTheCapAndItsNumbers: the read edge names
// which cap is saturated and the live-claim count behind it.
func TestConcurrencyWaiting_NamesTheCapAndItsNumbers(t *testing.T) {
	code, detail := concurrencyWaiting(ConcurrencyState{UserAtCap: true, Counts: ConcurrencyCounts{UserInFlight: 8, GlobalInFlight: 9}}, 8, 64)
	if code != "concurrency_limit" || !strings.Contains(detail, "per-user claim cap: 8 live claims of cap 8") {
		t.Fatalf("user cap: got (%q, %q)", code, detail)
	}
	code, detail = concurrencyWaiting(ConcurrencyState{GlobalAtCap: true, Counts: ConcurrencyCounts{UserInFlight: 1, GlobalInFlight: 64}}, 8, 64)
	if code != "concurrency_limit" || !strings.Contains(detail, "per-instance claim cap: 64 live claims of cap 64") {
		t.Fatalf("global cap: got (%q, %q)", code, detail)
	}
	if code, detail = concurrencyWaiting(ConcurrencyState{}, 8, 64); code != "" || detail != "" {
		t.Fatalf("no cap saturated: got (%q, %q)", code, detail)
	}
}

// TestClaimCapCensus_UsesTheSlotOccupancyPredicate is the source-level
// pin: the cap census counts with the SAME fragment the slot gate and
// board_health count with, for both the owner and the instance. Pre-fix
// it counted every stage='in_progress' row, so pending_input parks and
// lapsed leases held cap seats the slot gate called free.
func TestClaimCapCensus_UsesTheSlotOccupancyPredicate(t *testing.T) {
	if n := strings.Count(claimCapCensusSQL, slotOccupancyWhere); n != 2 {
		t.Fatalf("claimCapCensusSQL embeds slotOccupancyWhere %d times, want 2 (owner + instance)", n)
	}
	for _, frag := range []string{"claim_token IS NOT NULL", "lease_expires_at >= now()", "NOT pending_input"} {
		if !strings.Contains(slotOccupancyWhere, frag) {
			t.Fatalf("slotOccupancyWhere lost %q — the census would count parked or lapsed rows again", frag)
		}
	}
}
