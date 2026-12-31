// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// pi_abort_requeue_test.go — tsk-level-seasoning-seizes: an owner
// message queued during a long pi turn must survive an abort and be
// delivered afterwards, in order, exactly once.
//
// The incident (workspace 9e2704ef, pi session 4301f5d5…, 2026-12-30):
// "status" was queued at 11:27, left the outbox by 12:17, and never
// reached the transcript; the 12:17:30 abort's drain re-queued only an
// older "Continue". The chain these pins close:
//
//   - The delivery ledger ADMITTED a pi row (and the outbox therefore
//     removed its entry) when pi had only QUEUED the message in the
//     child's memory: on the settle the Send waited for (an abort's
//     settle ends that wait while the message is still queued), or on
//     the bridge's deduped answer for a re-drive. From then on pi's
//     in-memory queue held the only copy.
//   - The abort's drain could miss a message that reached pi after the
//     drain (the unconditional interrupt never takes the admission
//     lock), and its re-queue ran on the caller's context and only
//     logged failures.
//   - After the abort the child is idle holding the re-queued messages,
//     and the idle reap or a crash dropped them.
//
// Fixed contract: a row is admitted only when pi persisted the user
// entry; until then it is HELD (ledgered, the outbox keeps its entry)
// and its re-drive re-prompts a child that lost it.

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// piAbortCountCmds counts one command type in the fake child's log.
func piAbortCountCmds(fixture, sid, cmd string) int {
	n := 0
	for _, l := range piFakeLines(filepath.Join(fixture, "cmds", sid+".cmds")) {
		if l == cmd || strings.HasPrefix(l, cmd+" ") {
			n++
		}
	}
	return n
}

// piAbortQueueDuringLongTurn opens the long turn's queued window and
// delivers each message through the outbox terminus shape; every row
// must be held (pi only queued them).
func piAbortQueueDuringLongTurn(t *testing.T, base, pw, fixture, sid string, msgs []string) []string {
	t.Helper()
	dupDeliveryArmQueuedWindow(t, fixture, sid)
	entries := make([]string, len(msgs))
	for i, m := range msgs {
		entries[i] = fmt.Sprintf("ob-%s-%d", sid, i)
		code, state := piAuthDeliverText(t, base, pw, sid, entries[i], 1, m)
		require.Equal(t, 200, code)
		require.Equal(t, "LEDGER_STATE_LEDGERED", state)
		// Each admission runs on its own goroutine: wait for this prompt
		// to reach pi's queue before sending the next, so the queue
		// order is the send order.
		want := i + 1
		require.Eventually(t, func() bool { return piAuthCountPrompts(t, fixture, sid) == want },
			20*time.Second, 20*time.Millisecond, "message %d must reach pi's queue before the next is sent", i)
	}
	for _, e := range entries {
		dupDeliveryRequireHeld(t, base, pw, e, 1)
	}
	require.Equal(t, len(msgs), piAuthCountPrompts(t, fixture, sid), "one prompt per queued message")
	return entries
}

// piAbortRequireDeliveredInOrderOnce closes the window (the next wake
// delivers pi's queue) and asserts every message landed exactly once,
// in order, and every row admitted.
func piAbortRequireDeliveredInOrderOnce(t *testing.T, base, pw, fixture, sid string, msgs, entries []string) {
	t.Helper()
	dupDeliveryCloseQueuedWindow(t, fixture, sid)
	for _, e := range entries {
		dupDeliveryWaitAdmitted(t, base, pw, e, 1)
	}
	require.Equal(t, msgs, piAuthUserEntryTexts(t, fixture, sid),
		"every queued message is delivered after the abort, in order, exactly once")
}

// TestPiAbort_ManyQueuedDuringLongTurn_DeliveredInOrderExactlyOnce:
// many owner messages queued during one long turn, then an abort.
func TestPiAbort_ManyQueuedDuringLongTurn_DeliveredInOrderExactlyOnce(t *testing.T) {
	piAdmitterTimeoutBudget = 300 * time.Millisecond
	t.Cleanup(func() { piAdmitterTimeoutBudget = 0 })
	dupDeliveryFastHeld(t)
	authority, seam, fixture, _ := piAuthorityFixture(t)
	base := piAuthServe(t, authority, nil)
	const pw = "pi-auth-pin-pw"
	sid := "abortmany"
	piAuthSessionFile(t, fixture, sid)

	msgs := []string{"Continue", "status", "also check CI", "then the PR", "and the board", "one more"}
	entries := piAbortQueueDuringLongTurn(t, base, pw, fixture, sid, msgs)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	require.NoError(t, seam.adapter.Abort(ctx, "", "", sid))
	require.Equal(t, len(msgs), piAbortCountCmds(fixture, sid, "follow_up"), "every drained message is re-queued once")
	for _, e := range entries {
		dupDeliveryRequireHeld(t, base, pw, e, 1)
	}

	piAbortRequireDeliveredInOrderOnce(t, base, pw, fixture, sid, msgs, entries)
	require.Equal(t, len(msgs), piAuthCountPrompts(t, fixture, sid), "no held re-drive re-prompted a message pi still held")
}

// TestPiAbort_SettleEndsQueuedSendWait_RowStaysHeld is the ack half of
// the abort racing a send: the admission's Send is waiting on the
// settle when the abort lands, and the abort's settle ends that wait
// with the message still in pi's queue. Pre-fix the row admitted
// there, with no user entry anywhere.
func TestPiAbort_SettleEndsQueuedSendWait_RowStaysHeld(t *testing.T) {
	piAdmitterTimeoutBudget = 20 * time.Second // the Send is still waiting when the abort lands
	t.Cleanup(func() { piAdmitterTimeoutBudget = 0 })
	dupDeliveryFastHeld(t)
	authority, seam, fixture, _ := piAuthorityFixture(t)
	base := piAuthServe(t, authority, nil)
	const pw = "pi-auth-pin-pw"
	sid := "abortrace"
	piAuthSessionFile(t, fixture, sid)
	dupDeliveryArmQueuedWindow(t, fixture, sid)

	code, state := piAuthDeliverText(t, base, pw, sid, "ob-race", 1, "status")
	require.Equal(t, 200, code)
	require.Equal(t, "LEDGER_STATE_LEDGERED", state)
	require.Eventually(t, func() bool { return piAuthCountPrompts(t, fixture, sid) == 1 },
		10*time.Second, 20*time.Millisecond, "the prompt reaches the child and is queued")

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	require.NoError(t, seam.adapter.Abort(ctx, "", "", sid))
	dupDeliveryRequireHeld(t, base, pw, "ob-race", 1)

	piAbortRequireDeliveredInOrderOnce(t, base, pw, fixture, sid, []string{"status"}, []string{"ob-race"})
}

// TestPiAbort_ChildRestartBetweenDrainAndRequeue: the child dies right
// after the abort, so the drained messages exist only in the adapter.
// The re-queue lands them in the new child, and the held re-drives
// dedupe against those copies (no duplicate) instead of re-prompting.
func TestPiAbort_ChildRestartBetweenDrainAndRequeue(t *testing.T) {
	piAdmitterTimeoutBudget = 300 * time.Millisecond
	t.Cleanup(func() { piAdmitterTimeoutBudget = 0 })
	dupDeliveryFastHeld(t)
	authority, seam, fixture, _ := piAuthorityFixture(t)
	base := piAuthServe(t, authority, nil)
	const pw = "pi-auth-pin-pw"
	sid := "abortrestart"
	piAuthSessionFile(t, fixture, sid)

	msgs := []string{"Continue", "status", "third"}
	entries := piAbortQueueDuringLongTurn(t, base, pw, fixture, sid, msgs)

	piFakeWriteFile(filepath.Join(fixture, "script"), sid+".suicide-after-abort", "1")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	require.NoError(t, seam.adapter.Abort(ctx, "", "", sid))
	for _, e := range entries {
		dupDeliveryRequireHeld(t, base, pw, e, 1)
	}

	piAbortRequireDeliveredInOrderOnce(t, base, pw, fixture, sid, msgs, entries)
	require.Equal(t, len(msgs), piAuthCountPrompts(t, fixture, sid),
		"the re-queued copies are the delivered ones: no held re-drive re-prompted them")
}

// TestPiAbortHold_PauseModeNeverLosesAMessage: the design 0082 MF-F
// pause-mode abort holds the drained messages (no re-queue). The rows
// stay held while paused, and the RESUME re-queue delivers them in
// order, exactly once.
func TestPiAbortHold_PauseModeNeverLosesAMessage(t *testing.T) {
	piAdmitterTimeoutBudget = 300 * time.Millisecond
	t.Cleanup(func() { piAdmitterTimeoutBudget = 0 })
	dupDeliveryFastHeld(t)
	authority, seam, fixture, _ := piAuthorityFixture(t)
	base := piAuthServe(t, authority, nil)
	const pw = "pi-auth-pin-pw"
	sid := "aborthold"
	piAuthSessionFile(t, fixture, sid)

	msgs := []string{"Continue", "status"}
	entries := piAbortQueueDuringLongTurn(t, base, pw, fixture, sid, msgs)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	held, err := seam.adapter.AbortHold(ctx, "", "", sid)
	require.NoError(t, err)
	require.Equal(t, msgs, held, "the pause-mode abort hands back every drained message, in order")
	require.Equal(t, 0, piAbortCountCmds(fixture, sid, "follow_up"), "a pause-mode abort re-queues nothing")
	for _, e := range entries {
		dupDeliveryRequireHeld(t, base, pw, e, 1)
	}
	require.Equal(t, len(msgs), piAuthCountPrompts(t, fixture, sid),
		"while paused the held rows are deduped, not re-prompted into the paused child")

	require.NoError(t, seam.adapter.Requeue(ctx, "", "", sid, held), "RESUME hands the held messages back")
	piAbortRequireDeliveredInOrderOnce(t, base, pw, fixture, sid, msgs, entries)
	require.Equal(t, len(msgs), piAuthCountPrompts(t, fixture, sid))
}

// TestPiQueuedMessage_ChildReleasedWhileQueued_IsRedelivered is the
// loss itself: the message sits queued in the child and the child goes
// away (a release here; a reap, an eviction or a crash alike) taking
// pi's in-memory queue with it. Pre-fix the row was already admitted
// and the outbox entry gone, so nothing redelivered it. Now the row is
// still held, and its re-drive re-prompts the new child.
func TestPiQueuedMessage_ChildReleasedWhileQueued_IsRedelivered(t *testing.T) {
	piAdmitterTimeoutBudget = 300 * time.Millisecond
	t.Cleanup(func() { piAdmitterTimeoutBudget = 0 })
	dupDeliveryFastHeld(t)
	authority, _, fixture, _ := piAuthorityFixture(t)
	base := piAuthServe(t, authority, nil)
	const pw = "pi-auth-pin-pw"
	sid := "queuedrelease"
	piAuthSessionFile(t, fixture, sid)

	entries := piAbortQueueDuringLongTurn(t, base, pw, fixture, sid, []string{"status"})

	bridgeURL, _ := agentAddrAtomic.Load().(string)
	req := newBridgeRPCRequest(t, pw, "POST", bridgeURL+"/v1/pi/sessions/"+sid+"/release", "{}")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	require.Eventually(t, func() bool { return piAuthCountPrompts(t, fixture, sid) == 2 },
		20*time.Second, 50*time.Millisecond, "the held row re-prompts the new child")
	piAbortRequireDeliveredInOrderOnce(t, base, pw, fixture, sid, []string{"status"}, entries)
}

// TestPiPauseModeAbort_OwnerMessageIsRedelivered: the shipped
// pause-mode abort (agent.WithPauseAbort, #2730) does not re-queue the
// drained input. An owner message must still not be lost: its ledger
// row stays held, the bridge releases the drained key after the grace,
// and the re-drive delivers it, exactly once.
func TestPiPauseModeAbort_OwnerMessageIsRedelivered(t *testing.T) {
	piAdmitterTimeoutBudget = 300 * time.Millisecond
	t.Cleanup(func() { piAdmitterTimeoutBudget = 0 })
	dupDeliveryFastHeld(t)
	prevGrace := bridgeDrainedRestoreGrace
	bridgeDrainedRestoreGrace = 300 * time.Millisecond
	t.Cleanup(func() { bridgeDrainedRestoreGrace = prevGrace })
	authority, seam, fixture, _ := piAuthorityFixture(t)
	base := piAuthServe(t, authority, nil)
	const pw = "pi-auth-pin-pw"
	sid := "pauseabort"
	piAuthSessionFile(t, fixture, sid)

	entries := piAbortQueueDuringLongTurn(t, base, pw, fixture, sid, []string{"status"})

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	require.NoError(t, seam.adapter.Abort(agent.WithPauseAbort(ctx), "", "", sid))
	require.Equal(t, 0, piAbortCountCmds(fixture, sid, "follow_up"), "the pause-mode abort re-queues nothing")

	require.Eventually(t, func() bool { return piAuthCountPrompts(t, fixture, sid) == 2 },
		20*time.Second, 50*time.Millisecond, "the held row re-prompts the drained owner message")
	dupDeliveryRequireHeld(t, base, pw, entries[0], 1)
	piAbortRequireDeliveredInOrderOnce(t, base, pw, fixture, sid, []string{"status"}, entries)
}
