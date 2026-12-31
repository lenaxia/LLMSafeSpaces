// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// waitingStructural lists every structural gate; its first entry is
// taskWaitingGate's single answer (waiting_on's byte compatibility).
func TestWaitingStructural_ListsEveryGateFirstIsTheLegacyAnswer(t *testing.T) {
	now := time.Now()
	later := now.Add(time.Hour)
	task := &Task{Stage: StageBacklog, Kind: TaskKindStory, CooldownUntil: &later}
	p := &Project{Status: ProjectArchived, Paused: true, SlotCooldownUntil: &later}

	shaped, reasons := waitingStructural(task, p, EpicDraft, now)
	assert.True(t, shaped)
	codes := make([]string, len(reasons))
	for i, r := range reasons {
		codes[i] = r.Code
	}
	assert.Equal(t, []string{WaitingProjectInactive, WaitingProjectPaused, WaitingEpicDraft,
		WaitingCooldown, WaitingSlotCooldown}, codes)

	eligible, code, detail := taskWaitingGate(task, p, EpicDraft, now)
	assert.False(t, eligible)
	assert.Equal(t, reasons[0].Code, code)
	assert.Equal(t, reasons[0].Detail, detail)

	task.Stage = StageInProgress
	shaped, reasons = waitingStructural(task, p, EpicDraft, now)
	assert.False(t, shaped)
	assert.Empty(t, reasons)
}

func TestWaitingReasons_HolderNaming(t *testing.T) {
	cs := ConcurrencyState{UserAtCap: true, GlobalAtCap: true,
		Counts: ConcurrencyCounts{UserInFlight: 12, GlobalInFlight: 64}}
	got := capReasons(cs, 12, 64,
		[]waitingHolder{{"091fa3f6", 11}, {"aacdc929", 1}},
		25, 25, []waitingHolder{{"Board admission", 20}, {"Coverage", 5}}, true)
	assert.Equal(t, []WaitingReason{
		{WaitingConcurrencyLimit, "owner at 12/12: 091fa3f6 ×11, aacdc929 ×1 (per-user claim cap, counted across all the owner's workspaces)"},
		{WaitingConcurrencyLimit, "instance at 64/64 (per-instance claim cap)"},
		{WaitingWorkerCap, "workspace fleet 25/25: Board admission ×20, Coverage ×5"},
	}, got)

	assert.Empty(t, capReasons(ConcurrencyState{}, 12, 64, nil, 24, 25, nil, true))
	assert.Empty(t, capReasons(ConcurrencyState{}, 12, 64, nil, 0, 25, nil, false),
		"a failed fleet census renders no reason")

	r, ok := projectSlotsReason(1, []string{"tsk-a"})
	assert.True(t, ok)
	assert.Equal(t, WaitingReason{WaitingProjectSlots, "project at 1/1: tsk-a"}, r)
	_, ok = projectSlotsReason(2, []string{"tsk-a"})
	assert.False(t, ok)

	many := make([]waitingHolder, 10)
	for i := range many {
		many[i] = waitingHolder{name: string(rune('a' + i)), n: 1}
	}
	assert.Equal(t, "a, b, c, d, e, f, g, h, +2 more", formatHolders(many, false))
	assert.Equal(t, "091fa3f6", shortWorkspace("091fa3f6-0000-0000-0000-000000000000"))
}
