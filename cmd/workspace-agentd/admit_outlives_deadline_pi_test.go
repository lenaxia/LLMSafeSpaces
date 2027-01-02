// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/stretchr/testify/require"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// admit_outlives_deadline_pi_test.go — tsk-rested-sodium-pricks (the
// 2026-12-30 23:16 PT incident, workspace 9e2704ef): pi accepted a
// prompt and started its turn, the synchronous settle wait outlived
// the admission deadline, and the admission was reported as a failure.
// Each re-drive's oracle read queued behind the running turn and failed
// closed, the ladder exhausted, the row went FAILED (the outbox read
// "transient delivery failure: context deadline exceeded"), and the
// turn ran on for 27 minutes with no live ledger row behind it.

func piCountCmds(fixture, sid, prefix string) int {
	n := 0
	for _, l := range piFakeLines(filepath.Join(fixture, "cmds", sid+".cmds")) {
		if strings.HasPrefix(l, prefix) {
			n++
		}
	}
	return n
}

// TestPiAdmitOutlivingAdmissionDeadlineIsDeliveredAndSupervised drives a
// fake pi turn that never settles under a 600ms admission deadline:
//   - the row is ADMITTED (delivered), never FAILED;
//   - the turn stays tracked: the session is busy in the projection and
//     the ledger counts the row in flight (the set the stall checks and
//     the in-flight watchdog read);
//   - a turn-conditional user Stop lands on the live turn (the admission
//     lock is free once the delivery is recorded);
//   - nothing re-prompts: one prompt on the child; the outbox's re-POST
//     of the same (entry, attempt) and its re-arm at attempt+1 both
//     resolve to the delivered row.
func TestPiAdmitOutlivingAdmissionDeadlineIsDeliveredAndSupervised(t *testing.T) {
	piAdmitterTimeoutBudget = 600 * time.Millisecond
	t.Cleanup(func() { piAdmitterTimeoutBudget = 0 })
	authority, _, fixture, _ := piAuthorityFixture(t)
	base := piAuthServe(t, authority, nil)

	sid := "pinlongturn1"
	piAuthSessionFile(t, fixture, sid)
	// The long turn: agent_start and no settle — the run outlives the
	// admission deadline by as long as the test runs.
	piFakeWriteFile(filepath.Join(fixture, "script"), sid+".script", `{"type":"agent_start"}`+"\n")

	code, state := piAuthDeliver(t, base, "pi-auth-pin-pw", sid, "entry-long", 1)
	require.Equal(t, 200, code)
	require.Equal(t, "LEDGER_STATE_LEDGERED", state)

	// The incident's read shape: once the turn runs, pi answers
	// get_entries only after it, so every RPC transcript read fails.
	require.Eventually(t, func() bool { return piCountCmds(fixture, sid, "prompt") == 1 },
		10*time.Second, 20*time.Millisecond, "the prompt must reach the child")
	piFakeWriteFile(filepath.Join(fixture, "entries"), sid+".entriesfail", "1000")

	// Delivered once pi accepted it — not after the turn settles.
	require.Eventually(t, func() bool {
		_, st := piAuthLedgerStatus(t, base, "pi-auth-pin-pw", "entry-long", 1)
		return st == "LEDGER_STATE_ADMITTED" || st == "LEDGER_STATE_PROMOTED"
	}, 10*time.Second, 50*time.Millisecond, "a prompt pi accepted must be recorded as delivered when the settle wait outlives the admission deadline")

	// Past the deadline and the whole retry ladder (~6s of backoffs
	// pre-fix): still delivered, never failed, never re-prompted.
	time.Sleep(3 * time.Second)
	_, st := piAuthLedgerStatus(t, base, "pi-auth-pin-pw", "entry-long", 1)
	require.Contains(t, []string{"LEDGER_STATE_ADMITTED", "LEDGER_STATE_PROMOTED"}, st, "the delivered row must not flip to failed")
	require.Equal(t, 1, piCountCmds(fixture, sid, "prompt"), "one delivery, one prompt: no re-drive re-prompted the running turn")

	// Tracked: the turn is live in the projection, and the row is in
	// the ledger's in-flight set.
	var turn int64
	require.Eventually(t, func() bool {
		snap, err := authority.GetSnapshot(context.Background(), connect.NewRequest(&abiv1.GetSnapshotRequest{SessionId: sid}))
		if err != nil || !snap.Msg.GetBusy().GetBusy() {
			return false
		}
		turn = snap.Msg.GetTurnSeq()
		return turn > 0
	}, 10*time.Second, 50*time.Millisecond, "the turn that outlived the admission deadline must stay live in the projection")
	if st == "LEDGER_STATE_ADMITTED" {
		require.EqualValues(t, 1, authority.InFlightDeliveries(), "the admitted row stays in the ledger's in-flight set")
	}

	// The outbox's retry of the same (entry, attempt) dedupes: no
	// second row, no second prompt.
	code, state = piAuthDeliver(t, base, "pi-auth-pin-pw", sid, "entry-long", 1)
	require.Equal(t, 200, code)
	require.Contains(t, []string{"LEDGER_STATE_ADMITTED", "LEDGER_STATE_PROMOTED"}, state)

	// The outbox's re-arm at attempt+1 (its FAILED re-arm, or the
	// fail-open re-POST of an unreadable prior status) resolves to the
	// delivered attempt-1 row: admitted, no second prompt.
	code, _ = piAuthDeliver(t, base, "pi-auth-pin-pw", sid, "entry-long", 2)
	require.Equal(t, 200, code)
	require.Eventually(t, func() bool {
		_, st := piAuthLedgerStatus(t, base, "pi-auth-pin-pw", "entry-long", 2)
		return st == "LEDGER_STATE_ADMITTED" || st == "LEDGER_STATE_PROMOTED"
	}, 10*time.Second, 50*time.Millisecond, "a re-armed attempt of a delivered message dedupes onto the delivered row")
	require.Equal(t, 1, piCountCmds(fixture, sid, "prompt"), "the re-arm must not run the message a second time")

	// Stoppable: the user's turn-conditional Stop takes the free
	// admission lock and aborts the live turn (not latched, not 502).
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, err := authority.Act(ctx, connect.NewRequest(&abiv1.ActionRequest{
		SessionId: sid,
		Action: &abiv1.ActionRequest_Interrupt{Interrupt: &abiv1.InterruptAction{
			Reason:    abiv1.InterruptReason_INTERRUPT_REASON_USER,
			IfTurnSeq: &turn,
		}},
	}))
	require.NoError(t, err, "Stop must land on the turn that outlived the admission deadline")
	require.Eventually(t, func() bool { return piCountCmds(fixture, sid, "abort") > 0 },
		10*time.Second, 50*time.Millisecond, "the Stop's abort must reach the pi child")
	require.Equal(t, 1, piCountCmds(fixture, sid, "prompt"), "still one prompt after the Stop")
}
