// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package ssereconnect

// oom_mid_turn_2596_test.go — #2596, the J3 failure journey
// (local/s4-failure-journeys-e2e.sh) on the REAL harness: the workspace
// container is OOM-killed mid-turn. kubelet's memory.oom.group kills
// the whole container, so opencode dies by SIGKILL with the provider
// call in flight and never writes the turn end. This arm reproduces
// exactly that against the real binary: the async prompt (the SPA's
// path) is admitted, the provider (the stub relay) holds the call open,
// the harness process is SIGKILLed, and a second harness boots over the
// SAME state root (the PVC). The asserted contract is what the user
// sees after the restart:
//
//   - the session is not busy (before the fix: busy forever — the 2.x
//     row keeps time.busy > time.idle for a turn no process runs);
//   - the transcript's newest assistant message carries the typed
//     ABORTED_SYSTEM outcome (before the fix: the turn silently
//     vanished — only the user's prompt, no reply, no error);
//   - the prompt is kept exactly once, and a fresh turn on the same
//     session answers (recovery).
//
// Gate: the real harness binary only (the stub relay is the provider;
// no LLM_* credentials are consulted).

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/session"
	"github.com/lenaxia/llmsafespaces/tests/harness/localspawn"
	"github.com/lenaxia/llmsafespaces/tests/harness/stubrelay"
)

const oomGate = "j3-oom-mid-turn"

func TestOOMKillMidTurn_TurnEndsAbortedSystem_2596(t *testing.T) {
	requireStubRelayLane(t, "#2596 OOM-kill mid-turn")
	if testing.Short() {
		t.Skip("SKIP (typed, loud): the stub-relay arms spawn a real harness process — the -short wall stays the mocked lanes")
	}

	// The provider holds the gated call open (keepalives, no deltas):
	// the J3 mock upstream's 90s hold, made unbounded.
	s := stubrelay.Start(t, stubrelay.HoldOpen(oomGate))
	stubCredentials(t, s)
	stateRoot := t.TempDir() // the PVC: both generations ride it
	spawn1 := localspawn.OpenCodeWithConfigDir(t, stateRoot)
	if !spawn1.Generation2 {
		t.Skipf("SKIP (typed, loud): the #2596 arm pins the 2.x store's row + idle-record shapes; the resolved binary is %s", spawn1.Version)
	}
	ad1 := opencode.NewAdapter(
		func(context.Context, string) (string, error) { return spawn1.Password, nil },
		tearPodResolver("127.0.0.1"), zap.NewNop(), opencode.WithAdapterPort(spawn1.Port))

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	const userID, wsID = "oom-2596", "ws-oom-2596"
	sess, err := ad1.CreateSession(ctx, userID, wsID, "the #2596 OOM-mid-turn arm")
	require.NoError(t, err)
	sid := sess.ID

	prompt := fmt.Sprintf("Reply with one line. marker=%s", oomGate)
	_, err = ad1.SendAsync(ctx, userID, wsID, sid, prompt, session.SendOpts{DedupKey: "oom-2596-turn-1"})
	require.NoError(t, err, "the async prompt (the SPA's path) must be admitted")
	require.Eventually(t, func() bool { return s.CallsFor(oomGate) >= 1 }, 30*time.Second, 100*time.Millisecond,
		"the provider call must be in flight before the kill")
	before, err := ad1.GetSession(ctx, userID, wsID, sid)
	require.NoError(t, err)
	require.Equal(t, session.StatusBusy, before.Status, "precondition: the turn is running")

	// THE KILL: SIGKILL, no graceful ladder — what memory.oom.group does.
	spawn1.Kill()
	t.Logf("#2596 arm: harness pid=%d SIGKILLed mid-turn", spawn1.Pid())

	// The container restarts: a new harness over the same state root.
	spawn2 := localspawn.OpenCodeWithConfigDir(t, stateRoot)
	ad2 := opencode.NewAdapter(
		func(context.Context, string) (string, error) { return spawn2.Password, nil },
		tearPodResolver("127.0.0.1"), zap.NewNop(), opencode.WithAdapterPort(spawn2.Port))

	// (a) busy clears.
	var after *session.Session
	require.Eventually(t, func() bool {
		cur, gerr := ad2.GetSession(ctx, userID, wsID, sid)
		if gerr != nil || cur == nil {
			return false
		}
		after = cur
		return true
	}, 45*time.Second, 500*time.Millisecond, "the revived harness must serve the session")
	assert.Equal(t, session.StatusIdle, after.Status,
		"after the kill no process runs the turn: the session must not read busy (the J3 'busy forever')")
	list, err := ad2.ListSessions(ctx, userID, wsID)
	require.NoError(t, err)
	for _, row := range list {
		if row.ID == sid {
			assert.Equal(t, session.StatusIdle, row.Status, "the sidebar list must agree")
		}
	}

	// (b) the turn ends with a typed outcome the user can see.
	hist, err := ad2.GetHistory(ctx, userID, wsID, sid)
	require.NoError(t, err)
	logTranscript(t, "after the restart", hist)
	var lastAssistant *session.Message
	prompts := 0
	for i := range hist {
		if hist[i].Type == session.MessageAssistant {
			lastAssistant = &hist[i]
		}
		if hist[i].Type == session.MessageUser {
			for _, p := range hist[i].Parts {
				if strings.Contains(p.Text, oomGate) {
					prompts++
				}
			}
		}
	}
	assert.Equal(t, 1, prompts, "the interrupted prompt is kept exactly once")
	require.NotNil(t, lastAssistant, "the interrupted turn must not silently vanish: an assistant record carries its outcome")
	require.NotNil(t, lastAssistant.Error, "the interrupted turn's assistant record must carry an error")
	assert.Equal(t, session.ErrCodeAbortedSystem, lastAssistant.Error.Code)
	assert.Equal(t, session.InterruptedTurnReason, lastAssistant.Error.Message)

	// (c) recovery: a fresh turn on the same session answers.
	// The provider recovers too (the J3 mock's s4-ok model): a HoldOpen
	// script holds EVERY call, gated or not, so swap it for a success.
	s.SetScript(stubrelay.SuccessScript("RECOVERED-2596"))
	msg, err := ad2.Send(ctx, userID, wsID, sid, "Reply with one line: after the restart.",
		session.SendOpts{DedupKey: "oom-2596-turn-2"})
	require.NoError(t, err, "the same session must answer a fresh turn after the restart")
	require.NotNil(t, msg)
	require.Eventually(t, func() bool {
		cur, gerr := ad2.GetSession(ctx, userID, wsID, sid)
		return gerr == nil && cur != nil && cur.Status == session.StatusIdle
	}, 30*time.Second, 500*time.Millisecond, "the fresh turn settles idle")
	if h2, herr := ad2.GetHistory(ctx, userID, wsID, sid); herr == nil {
		logTranscript(t, "after the fresh turn", h2)
	}
}

func logTranscript(t *testing.T, when string, msgs []session.Message) {
	t.Helper()
	for _, m := range msgs {
		var parts strings.Builder
		for _, p := range m.Parts {
			fmt.Fprintf(&parts, " [%s:%q]", p.Type, clipRunesForLog(p.Text, 50))
		}
		errMark := ""
		if m.Error != nil {
			errMark = fmt.Sprintf(" ERROR{%s: %s}", m.Error.Code, clipRunesForLog(m.Error.Message, 60))
		}
		t.Logf("#2596 transcript (%s): %s id=%s%s%s", when, m.Type, m.ID, parts.String(), errMark)
	}
}
