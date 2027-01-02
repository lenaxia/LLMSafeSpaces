// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstate_test

// presence_boot_turnstart_test.go — tsk-salted-shanty-stencils. The
// 2026-12-30 aacdc929 restart: the boot re-derivation published a
// suspended_ask row with NO turnStartedAt (a reseeded ask has no
// busy-mark, so busySince was zero); the board writer refused it as wire
// drift and, with it, the whole 50-row chunk — the workspace had no
// presence for ~2 minutes. The rule pinned here: a boot-derived
// mid_turn/suspended_ask row always carries turnStartedAt (the store's
// open-turn start when the fold never saw the turn begin), and with no
// clock at all it publishes the boot rule's unknown — never a row the
// writer refuses.

import (
	"errors"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// requireWriterAcceptable mirrors the board writer's turn-anchor rule
// (pkg/board/presence.go validatePresenceRow).
func requireWriterAcceptable(t *testing.T, rows []sessionstate.PresenceRow) {
	t.Helper()
	for _, r := range rows {
		if (r.State == sessionstate.PresenceStateMidTurn || r.State == sessionstate.PresenceStateSuspendedAsk) && r.TurnStartedAt == nil {
			t.Fatalf("session %s published %q without turnStartedAt — the board writer refuses this row", r.SessionID, r.State)
		}
	}
}

func seededAsk() *abiv1.InputRequest {
	return &abiv1.InputRequest{Id: "ask-1", SessionId: "s1", Kind: abiv1.InputKind_INPUT_KIND_QUESTION, Question: "continue?"}
}

func TestPresenceBoot_InterruptedTurnUnderAskCarriesTheStoreTurnStart(t *testing.T) {
	h := newPresenceHarness(t)
	promptAt := h.clock().Add(-20 * time.Minute).Truncate(time.Millisecond)
	h.store.setSeed("s1", sessionstate.SessionSeed{
		Status:        abiv1.SessionStatus_SESSION_STATUS_BUSY,
		PendingInputs: []*abiv1.InputRequest{seededAsk()},
	})
	h.store.setTail("s1", sessionstate.PresenceTail{Open: true, Messages: []sessionstate.PresenceTailMessage{
		tailMsg("user", promptAt.Add(-time.Hour).UnixMilli()),
		tailMsg("assistant", promptAt.Add(-59*time.Minute).UnixMilli(), doneTool(promptAt.Add(-59*time.Minute).UnixMilli())),
		tailMsg("idle", promptAt.Add(-58*time.Minute).UnixMilli()),
		tailMsg("user", promptAt.UnixMilli()),
		tailMsg("assistant", promptAt.Add(time.Minute).UnixMilli(),
			sessionstate.PresenceTailTool{Name: "question", Running: true, AtMs: promptAt.Add(time.Minute).UnixMilli()}),
	}})
	reseedBoot(t, h)
	h.presencePass()

	row := presenceRowNow(t, h, "s1")
	if row.State != sessionstate.PresenceStateSuspendedAsk {
		t.Fatalf("state %q, want suspended_ask (the reseeded ask)", row.State)
	}
	if row.TurnStartedAt == nil || !row.TurnStartedAt.Equal(promptAt) {
		t.Fatalf("turnStartedAt %v, want the interrupted turn's prompt %v", row.TurnStartedAt, promptAt)
	}
	requireWriterAcceptable(t, h.sink.rowsOf("s1"))
}

func TestPresenceBoot_AskWithNoTurnClockPublishesUnknownNotARefusedRow(t *testing.T) {
	h := newPresenceHarness(t)
	h.store.setSeed("s1", sessionstate.SessionSeed{
		Status:        abiv1.SessionStatus_SESSION_STATUS_IDLE,
		PendingInputs: []*abiv1.InputRequest{seededAsk()},
	})
	h.store.setErr("s1", errors.New("GET /session/s1/message: status 503"))
	reseedBoot(t, h)
	for i := 0; i < 6; i++ { // through the failed-read bound's degrade
		h.presencePass()
		h.advance(3 * time.Minute)
	}
	if m := h.a.Metrics(); m.PresenceRederiveDegraded != 1 {
		t.Fatalf("the failed reads must degrade (degraded=%d)", m.PresenceRederiveDegraded)
	}
	row := presenceRowNow(t, h, "s1")
	if row.State != sessionstate.PresenceStateUnknown {
		t.Fatalf("an ask with no turn clock: state %q, want the boot rule's unknown", row.State)
	}
	requireWriterAcceptable(t, h.sink.rowsOf("s1"))
}
