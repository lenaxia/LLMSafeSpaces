// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// pi_queue_dismiss_test.go — tsk-windy-spectacle-speeds: a message the
// user dismisses while pi holds it in its own queue (sent during a long
// turn) must never run; the other queued messages keep their order and
// run exactly once. Before the fix nothing removed a message from pi's
// queue: the outbox dismissal only touched the platform outbox, so the
// message ran at the end of the turn anyway.

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
)

// piAuthActDismiss issues the dismiss_delivery Act op the API's queue
// Dismiss sends.
func piAuthActDismiss(t *testing.T, base, pw, sessionID, entryID string) (int, map[string]any) {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"sessionId":       sessionID,
		"dismissDelivery": map[string]any{"entryId": entryID},
	})
	require.NoError(t, err)
	req, err := http.NewRequest(http.MethodPost, base+"/llmsafespaces.abi.v1.HarnessABIService/Act", bytes.NewReader(body))
	require.NoError(t, err)
	req.SetBasicAuth("opencode", pw)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	out["_raw"] = string(raw)
	return resp.StatusCode, out
}

func dismissOutcome(res map[string]any) (string, bool) {
	d, _ := res["dismissDelivery"].(map[string]any)
	outcome, _ := d["outcome"].(string)
	removed, _ := d["removedFromHarnessQueue"].(bool)
	return outcome, removed
}

// TestPiDismiss_MessageInPisQueueNeverRuns_OthersKeepOrderExactlyOnce:
// three messages sent during a long turn are all in pi's queue (their
// rows held). Dismissing the middle one removes it from pi's queue and
// fails its row; a later Deliver of it is refused; at the turn boundary
// only the other two run, in order, once each.
func TestPiDismiss_MessageInPisQueueNeverRuns_OthersKeepOrderExactlyOnce(t *testing.T) {
	// Each held re-drive holds the session lock for its settle wait; the
	// stuck-admission bound is pinned in sessionstate's dismiss tests.
	piAdmitterTimeoutBudget = 300 * time.Millisecond
	t.Cleanup(func() { piAdmitterTimeoutBudget = 0 })
	dupDeliveryFastHeld(t)
	prevLock, prevAdm := sessionstate.DismissLockWait, sessionstate.DismissAdmissionWait
	sessionstate.DismissLockWait, sessionstate.DismissAdmissionWait = 300*time.Millisecond, 2*time.Second
	t.Cleanup(func() { sessionstate.DismissLockWait, sessionstate.DismissAdmissionWait = prevLock, prevAdm })

	authority, _, fixture, _ := piAuthorityFixture(t)
	base := piAuthServe(t, authority, nil)
	const pw = "pi-auth-pin-pw"
	sid := "dismissq"
	piAuthSessionFile(t, fixture, sid)

	msgs := []string{"first", "dismiss me", "third"}
	entries := piAbortQueueDuringLongTurn(t, base, pw, fixture, sid, msgs)

	start := time.Now()
	code, res := piAuthActDismiss(t, base, pw, sid, entries[1])
	elapsed := time.Since(start)
	require.Equal(t, http.StatusOK, code, "dismiss answers: %s", res["_raw"])
	outcome, removed := dismissOutcome(res)
	require.Equal(t, "DISMISS_OUTCOME_REMOVED", outcome)
	require.True(t, removed, "the copy pi held in its queue was removed")
	require.Less(t, elapsed, 10*time.Second, "the dismissal never waits out the stuck admission")

	_, st := piAuthLedgerStatus(t, base, pw, entries[1], 1)
	require.Equal(t, "LEDGER_STATE_FAILED", st, "the dismissed row fails (the outbox stops waiting on it)")
	code, st = piAuthDeliverText(t, base, pw, sid, entries[1], 2, msgs[1])
	require.Equal(t, 200, code)
	require.Equal(t, "LEDGER_STATE_FAILED", st, "a later Deliver of a dismissed entry is refused")

	dupDeliveryRequireHeld(t, base, pw, entries[0], 1)
	dupDeliveryRequireHeld(t, base, pw, entries[2], 1)
	dupDeliveryCloseQueuedWindow(t, fixture, sid)
	dupDeliveryWaitAdmitted(t, base, pw, entries[0], 1)
	dupDeliveryWaitAdmitted(t, base, pw, entries[2], 1)
	require.Equal(t, []string{"first", "third"}, piAuthUserEntryTexts(t, fixture, sid),
		"the dismissed message never runs; the others run in order, exactly once")
	time.Sleep(500 * time.Millisecond) // held re-drive passes: nothing re-prompts the dismissed message
	require.Equal(t, []string{"first", "third"}, piAuthUserEntryTexts(t, fixture, sid))
	require.Equal(t, len(msgs), piAuthCountPrompts(t, fixture, sid), "no re-drive re-prompted any message")
}

// TestPiDismiss_UnknownEntry_RefusesALaterDeliver: a dismissal that
// reaches agentd before the outbox's Deliver (the outbox entry was
// mid-POST) answers not-found and the Deliver that follows is refused.
func TestPiDismiss_UnknownEntry_RefusesALaterDeliver(t *testing.T) {
	authority, _, fixture, _ := piAuthorityFixture(t)
	base := piAuthServe(t, authority, nil)
	const pw = "pi-auth-pin-pw"
	sid := "dismissunknown"
	piAuthSessionFile(t, fixture, sid)

	code, res := piAuthActDismiss(t, base, pw, sid, "ob-never-sent")
	require.Equal(t, http.StatusOK, code, "%s", res["_raw"])
	outcome, _ := dismissOutcome(res)
	require.Equal(t, "DISMISS_OUTCOME_NOT_FOUND", outcome)

	code, st := piAuthDeliverText(t, base, pw, sid, "ob-never-sent", 1, "late")
	require.Equal(t, 200, code)
	require.Equal(t, "LEDGER_STATE_FAILED", st)
	time.Sleep(300 * time.Millisecond)
	require.Zero(t, piAuthCountPrompts(t, fixture, sid), "the dismissed entry never reaches pi")
}

// TestPiDismiss_AlreadyDelivered: an entry whose message already ran is
// reported as delivered, not silently "removed".
func TestPiDismiss_AlreadyDelivered(t *testing.T) {
	authority, _, fixture, _ := piAuthorityFixture(t)
	base := piAuthServe(t, authority, nil)
	const pw = "pi-auth-pin-pw"
	sid := "dismissdone"
	piAuthSessionFile(t, fixture, sid)

	code, _ := piAuthDeliverText(t, base, pw, sid, "ob-done", 1, "hello")
	require.Equal(t, 200, code)
	dupDeliveryWaitAdmitted(t, base, pw, "ob-done", 1)

	code, res := piAuthActDismiss(t, base, pw, sid, "ob-done")
	require.Equal(t, http.StatusOK, code, "%s", res["_raw"])
	outcome, _ := dismissOutcome(res)
	require.Equal(t, "DISMISS_OUTCOME_ALREADY_DELIVERED", outcome)
}

func TestPiQueuedTextMatches(t *testing.T) {
	require.True(t, piQueuedTextMatches("hi", "hi"))
	require.True(t, piQueuedTextMatches(piDiskNoticePrefix+"91% capacity.\n\nhi", "hi"))
	require.False(t, piQueuedTextMatches("other\n\nhi", "hi"))
	require.False(t, piQueuedTextMatches("hi there", "hi"))
}
