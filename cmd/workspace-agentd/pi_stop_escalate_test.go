// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// pi_stop_escalate_test.go — tsk-ember-pelican-supports: Stop and Force
// Stop on a pi session whose child does not answer its RPC channel.
//
// The pins run the production sidecar wiring (piAuthorityFixture: the
// authority, the actor, the pi seam, the bridge and the per-session
// policy over real fake-pi child processes). The child is wedged with
// the fake's .wedge-on-<cmd> marker: it stops reading stdin and stays
// alive, the shape of a child blocked inside a tool call.

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
)

// piStopFastEscalation shortens the stop bound (the production env
// knob, read at seam construction) and the kill's SIGTERM grace.
func piStopFastEscalation(t *testing.T) {
	t.Helper()
	t.Setenv(envPiStopEscalate, "1")
	prev := piKillTermGrace
	piKillTermGrace = 300 * time.Millisecond
	t.Cleanup(func() { piKillTermGrace = prev })
}

// piStopAct issues one Act interrupt and returns the status and body.
func piStopAct(t *testing.T, base, pw, sid string, interrupt map[string]any) (int, map[string]any) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"sessionId": sid, "interrupt": interrupt})
	require.NoError(t, err)
	req, err := http.NewRequest(http.MethodPost, base+"/llmsafespaces.abi.v1.HarnessABIService/Act", bytes.NewReader(body))
	require.NoError(t, err)
	req.SetBasicAuth("opencode", pw)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

func piStopOutcome(res map[string]any) string {
	ir, _ := res["interrupt"].(map[string]any)
	o, _ := ir["outcome"].(string)
	return o
}

func piStopBoots(fixture, sid string) int {
	return len(piFakeLines(filepath.Join(fixture, "boot", sid+".boot")))
}

// piProcAlive reports whether pid runs (a zombie is not running).
func piProcAlive(pid int) bool {
	b, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat")) //nolint:gosec // test
	if err != nil {
		return false
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	return i >= 0 && len(s) > i+2 && s[i+2] != 'Z' && syscall.Kill(pid, 0) == nil
}

// Stop on a session whose child ignores the abort: within the bound the
// child is killed, the turn is reported KILLED, the drained queue lands
// in the fresh child, every queued message is delivered afterwards in
// order exactly once, and auto-resume stays off.
func TestPiStop_ChildIgnoresAbort_EscalatesToKill_QueueDelivered(t *testing.T) {
	piStopFastEscalation(t)
	piAdmitterTimeoutBudget = 300 * time.Millisecond
	t.Cleanup(func() { piAdmitterTimeoutBudget = 0 })
	dupDeliveryFastHeld(t)
	authority, _, fixture, _ := piAuthorityFixture(t)
	base := piAuthServe(t, authority, nil)
	const pw = "pi-auth-pin-pw"
	sid := "stopwedged"
	piAuthSessionFile(t, fixture, sid)

	msgs := []string{"Continue", "status", "also check CI"}
	entries := piAbortQueueDuringLongTurn(t, base, pw, fixture, sid, msgs)
	require.Equal(t, 1, piStopBoots(fixture, sid))

	piFakeWriteFile(filepath.Join(fixture, "script"), sid+".wedge-on-abort", "1")
	start := time.Now()
	code, res := piStopAct(t, base, pw, sid, map[string]any{"reason": "INTERRUPT_REASON_USER"})
	elapsed := time.Since(start)
	require.Equal(t, http.StatusOK, code, "%v", res)
	require.Equal(t, "INTERRUPT_OUTCOME_KILLED", piStopOutcome(res), "the stop says it killed the agent process")
	require.GreaterOrEqual(t, elapsed, time.Second, "the cooperative abort gets the whole bound first")
	require.Less(t, elapsed, 10*time.Second, "the kill lands right after the bound")

	require.Equal(t, 2, piStopBoots(fixture, sid), "a fresh child resumed the session file")
	require.Equal(t, len(msgs), piAbortCountCmds(fixture, sid, "follow_up"), "every drained message is re-queued into the fresh child once")
	for _, e := range entries {
		dupDeliveryRequireHeld(t, base, pw, e, 1)
	}
	require.True(t, authority.UserStopHold(sid, "test"), "the stop latch holds auto-resume off for the killed turn")
	require.EqualValues(t, 1, authority.StopOutcomes()[sessionstate.StopOutcomeEscalatedKill])
	before := testutil.ToFloat64(sessionStateMetrics.stopRequests.WithLabelValues(sessionstate.StopOutcomeEscalatedKill))
	recordSessionStateMetrics("ws-stop-escalate-"+strconv.FormatInt(time.Now().UnixNano(), 10), authority)
	require.Equal(t, before+1, testutil.ToFloat64(sessionStateMetrics.stopRequests.WithLabelValues(sessionstate.StopOutcomeEscalatedKill)),
		"agentd_stop_requests_total{outcome=escalated_kill} counts the kill")

	piAbortRequireDeliveredInOrderOnce(t, base, pw, fixture, sid, msgs, entries)
	require.Equal(t, len(msgs), piAuthCountPrompts(t, fixture, sid), "no held re-drive re-prompted a message the fresh child held")
}

// The child reads nothing (not even the first clear_queue): nothing can
// be drained, the kill still lands, and the held ledger rows re-prompt
// the fresh child — the messages are delivered, in order, once.
func TestPiStop_ChildIgnoresEveryRPC_KilledAndHeldRowsRedeliver(t *testing.T) {
	piStopFastEscalation(t)
	piAdmitterTimeoutBudget = 300 * time.Millisecond
	t.Cleanup(func() { piAdmitterTimeoutBudget = 0 })
	dupDeliveryFastHeld(t)
	authority, _, fixture, _ := piAuthorityFixture(t)
	base := piAuthServe(t, authority, nil)
	const pw = "pi-auth-pin-pw"
	sid := "stopdeaf"
	piAuthSessionFile(t, fixture, sid)

	entries := piAbortQueueDuringLongTurn(t, base, pw, fixture, sid, []string{"status"})

	piFakeWriteFile(filepath.Join(fixture, "script"), sid+".wedge-on-clear_queue", "1")
	code, res := piStopAct(t, base, pw, sid, map[string]any{"reason": "INTERRUPT_REASON_USER"})
	require.Equal(t, http.StatusOK, code, "%v", res)
	require.Equal(t, "INTERRUPT_OUTCOME_KILLED", piStopOutcome(res))

	require.Eventually(t, func() bool { return piAuthCountPrompts(t, fixture, sid) == 2 },
		20*time.Second, 50*time.Millisecond, "the held row re-prompts the fresh child")
	piAbortRequireDeliveredInOrderOnce(t, base, pw, fixture, sid, []string{"status"}, entries)
}

// Force Stop kills at once: no cooperative abort reaches the child,
// the bound is not waited out, and the queue still survives.
func TestPiForceStop_KillsImmediately_QueueDelivered(t *testing.T) {
	piStopFastEscalation(t)
	piAdmitterTimeoutBudget = 300 * time.Millisecond
	t.Cleanup(func() { piAdmitterTimeoutBudget = 0 })
	dupDeliveryFastHeld(t)
	authority, _, fixture, _ := piAuthorityFixture(t)
	base := piAuthServe(t, authority, nil)
	const pw = "pi-auth-pin-pw"
	sid := "forcestop"
	piAuthSessionFile(t, fixture, sid)

	msgs := []string{"Continue", "status"}
	entries := piAbortQueueDuringLongTurn(t, base, pw, fixture, sid, msgs)

	start := time.Now()
	code, res := piStopAct(t, base, pw, sid, map[string]any{"reason": "INTERRUPT_REASON_USER", "force": true})
	require.Equal(t, http.StatusOK, code, "%v", res)
	require.Equal(t, "INTERRUPT_OUTCOME_KILLED", piStopOutcome(res))
	require.Less(t, time.Since(start), time.Second, "force does not wait for the stop bound")
	require.Zero(t, piAbortCountCmds(fixture, sid, "abort"), "force skips the cooperative abort")
	require.Equal(t, 2, piStopBoots(fixture, sid))
	require.True(t, authority.UserStopHold(sid, "test"))

	piAbortRequireDeliveredInOrderOnce(t, base, pw, fixture, sid, msgs, entries)
	require.Equal(t, len(msgs), piAuthCountPrompts(t, fixture, sid))
}

// The wedge is a tool call: the child is blocked while a tool process
// it started runs. The kill takes the tool process with it, the
// synchronous send waiting on the turn's settle returns, and agentd's
// live registry (the projection and the bridge's harness status) stops
// reporting the turn.
func TestPiStop_WedgedInToolCall_ToolProcessKilled_RegistryCleared(t *testing.T) {
	piStopFastEscalation(t)
	authority, _, fixture, _ := piAuthorityFixture(t)
	base := piAuthServe(t, authority, nil)
	const pw = "pi-auth-pin-pw"
	sid := "stoptool"
	piAuthSessionFile(t, fixture, sid)
	// The turn starts and never settles; the prompt starts a long tool
	// process; the child then ignores its RPC channel.
	piFakeWriteFile(filepath.Join(fixture, "script"), sid+".script", `{"type":"agent_start"}`+"\n")
	piFakeWriteFile(filepath.Join(fixture, "script"), sid+".sleeper", "1")

	sendDone := make(chan struct{})
	go func() {
		defer close(sendDone)
		_, _ = piAuthAct(t, base, pw, sid, "run the long tool")
	}()
	pidFile := filepath.Join(fixture, "script", sid+".sleeper-pid")
	require.Eventually(t, func() bool { return piFakeReadFile(pidFile) != "" }, 10*time.Second, 20*time.Millisecond)
	sleeper, err := strconv.Atoi(strings.TrimSpace(piFakeReadFile(pidFile)))
	require.NoError(t, err)
	require.True(t, piProcAlive(sleeper))
	require.Eventually(t, func() bool {
		v := authority.State().Sessions[sid]
		return v != nil && v.Busy
	}, 10*time.Second, 20*time.Millisecond, "the turn is live in agentd's registry")

	piFakeWriteFile(filepath.Join(fixture, "script"), sid+".wedge-on-clear_queue", "1")
	code, res := piStopAct(t, base, pw, sid, map[string]any{"reason": "INTERRUPT_REASON_USER"})
	require.Equal(t, http.StatusOK, code, "%v", res)
	require.Equal(t, "INTERRUPT_OUTCOME_KILLED", piStopOutcome(res))

	require.Eventually(t, func() bool { return !piProcAlive(sleeper) }, 5*time.Second, 20*time.Millisecond,
		"the tool process the wedged child started dies with it")
	select {
	case <-sendDone:
	case <-time.After(10 * time.Second):
		t.Fatal("the send waiting on the killed turn's settle never returned")
	}
	require.Eventually(t, func() bool {
		v := authority.State().Sessions[sid]
		return v == nil || !v.Busy
	}, 5*time.Second, 20*time.Millisecond, "agentd's registry no longer reports the killed turn")

	bridgeURL, _ := agentAddrAtomic.Load().(string)
	req := newBridgeRPCRequest(t, pw, http.MethodGet, bridgeURL+"/v1/pi/status", "")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	require.NotContains(t, string(raw), `"`+sid+`":"busy"`, "the harness status no longer reports the turn: %s", raw)
	require.True(t, authority.UserStopHold(sid, "test"))
}

// A Stop the child answers is a plain abort: no kill.
func TestPiStop_HealthyChild_AbortedNotKilled(t *testing.T) {
	piStopFastEscalation(t)
	piAdmitterTimeoutBudget = 300 * time.Millisecond
	t.Cleanup(func() { piAdmitterTimeoutBudget = 0 })
	dupDeliveryFastHeld(t)
	authority, _, fixture, _ := piAuthorityFixture(t)
	base := piAuthServe(t, authority, nil)
	const pw = "pi-auth-pin-pw"
	sid := "stophealthy"
	piAuthSessionFile(t, fixture, sid)
	entries := piAbortQueueDuringLongTurn(t, base, pw, fixture, sid, []string{"status"})

	code, res := piStopAct(t, base, pw, sid, map[string]any{"reason": "INTERRUPT_REASON_USER"})
	require.Equal(t, http.StatusOK, code, "%v", res)
	require.Equal(t, "INTERRUPT_OUTCOME_ABORTED", piStopOutcome(res))
	require.Equal(t, 1, piStopBoots(fixture, sid), "the child was not killed")
	require.EqualValues(t, 1, authority.StopOutcomes()[sessionstate.StopOutcomeApplied])
	piAbortRequireDeliveredInOrderOnce(t, base, pw, fixture, sid, []string{"status"}, entries)
}

// The bridge's kill route is idempotent: a session with no live child
// answers killed=false.
func TestPiBridgeKill_NoLiveChild_Idempotent(t *testing.T) {
	_, _, _, _ = piAuthorityFixture(t)
	bridgeURL, _ := agentAddrAtomic.Load().(string)
	req := newBridgeRPCRequest(t, "pi-auth-pin-pw", http.MethodPost, bridgeURL+"/v1/pi/sessions/nochild/kill", "{}")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode, string(raw))
	require.JSONEq(t, `{"ok":true,"sessionID":"nochild","killed":false}`, string(raw))
}

// The child answers the abort but its turn never settles (the bridge
// aggregator still reports it busy): at the bound the idle check fails
// and the child is killed. The idle check reads the aggregator, never
// the child.
func TestPiStop_AbortAnsweredTurnStillBusy_KilledAtBound(t *testing.T) {
	piStopFastEscalation(t)
	authority, _, fixture, _ := piAuthorityFixture(t)
	base := piAuthServe(t, authority, nil)
	const pw = "pi-auth-pin-pw"
	sid := "stopbusy"
	piAuthSessionFile(t, fixture, sid)
	piFakeWriteFile(filepath.Join(fixture, "script"), sid+".script", `{"type":"agent_start"}`+"\n")

	sendDone := make(chan struct{})
	go func() {
		defer close(sendDone)
		_, _ = piAuthAct(t, base, pw, sid, "a turn that never settles")
	}()
	require.Eventually(t, func() bool {
		v := authority.State().Sessions[sid]
		return v != nil && v.Busy
	}, 10*time.Second, 20*time.Millisecond)

	start := time.Now()
	code, res := piStopAct(t, base, pw, sid, map[string]any{"reason": "INTERRUPT_REASON_USER"})
	require.Equal(t, http.StatusOK, code, "%v", res)
	require.Equal(t, "INTERRUPT_OUTCOME_KILLED", piStopOutcome(res))
	require.GreaterOrEqual(t, time.Since(start), time.Second, "the idle check waits out the bound first")
	require.Equal(t, 1, piAbortCountCmds(fixture, sid, "abort"), "the cooperative abort was tried")
	require.Zero(t, piAbortCountCmds(fixture, sid, "get_state"), "the idle check never addresses the child")
	select {
	case <-sendDone:
	case <-time.After(10 * time.Second):
		t.Fatal("the send waiting on the killed turn never returned")
	}
}
