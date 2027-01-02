// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// turn_resume_stop_hold_test.go — tsk-spatial-coach-picnics: both
// turn-resume supervisors stand down while a user's Stop holds the
// session (a latched stop, or any user Stop inside the post-Stop
// window). The 2026-12-30 incident: a Stop refused 502 while a turn was
// being admitted, then the pi supervisor auto-resumed four seconds
// later into a 2 h 45 min turn.

import (
	"context"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

type fakeStopHold struct {
	mu   sync.Mutex
	held bool
	asks int
}

func (f *fakeStopHold) hold(string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asks++
	return f.held
}

func (f *fakeStopHold) set(held bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.held = held
}

// pi: an interrupted tail under a user-stop hold is never resumed, and
// the tail the user stopped stays settled after the window ends (only a
// new write re-classifies it).
func TestPiTurnResume_UserStopHoldSuppressesAndSettlesTheStoppedTail(t *testing.T) {
	sid := "pinstophold1"
	mtime := time.Date(2026, 12, 7, 19, 0, 1, 0, time.UTC)
	stub := &piTurnResumeStub{
		sessionID:  sid,
		modifiedAt: mtime,
		fileBody: `{"type":"session","id":"` + sid + `","timestamp":"2026-12-07T19:00:00Z"}` + "\n" +
			`{"type":"message","id":"u1","parentId":null,"timestamp":"2026-12-07T19:00:01Z","message":{"role":"user","content":[{"type":"text","text":"the ask"}]}}` + "\n",
	}
	sup, clock := piTurnResumeStubRig(t, stub, time.Date(2026, 12, 7, 19, 0, 31, 0, time.UTC))
	hold := &fakeStopHold{held: true}
	sup.userStopHold = hold.hold
	ctx := context.Background()

	require.True(t, sup.Scan(ctx))
	require.Zero(t, stub.hits(), "a user Stop holds auto-resume off: no prompt")
	require.Positive(t, hold.asks)

	// The window ends; the file has not changed — the stopped tail
	// must not be resurrected.
	hold.set(false)
	clock.Advance(time.Minute)
	require.True(t, sup.Scan(ctx))
	require.Zero(t, stub.hits(), "the tail the user stopped stays settled once the hold lets go")

	// A new write (a new turn the user started, then cut) re-classifies.
	stub.mu.Lock()
	stub.modifiedAt = mtime.Add(time.Minute)
	stub.mu.Unlock()
	require.True(t, sup.Scan(ctx))
	require.Positive(t, stub.hits(), "a later interrupted turn is resumable again")
}

// pi, end to end over the production authority: a user Stop through the
// Act surface holds the real supervisor off an interrupted tail.
func TestPiTurnResume_UserStopThroughActHoldsTheResume(t *testing.T) {
	sid := "pinstophold2"
	resumer, authority, base, fixture := piTurnResumeRig(t, sid, "")
	piTurnResumeKillMidTurn(t, fixture, sid, "the original ask")
	resumer.userStopHold = func(s string) bool { return authority.UserStopHold(s, "pi") }

	client := piAuthEventsClient(t, base, "pi-resume-pw")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// The Force Stop's harness abort may fail on the dead child; the
	// stop is remembered either way.
	_, _ = client.Act(ctx, connect.NewRequest(&abiv1.ActionRequest{
		SessionId: sid,
		Action:    &abiv1.ActionRequest_Interrupt{Interrupt: &abiv1.InterruptAction{Reason: abiv1.InterruptReason_INTERRUPT_REASON_USER}},
	}))

	require.True(t, resumer.Scan(ctx))
	time.Sleep(200 * time.Millisecond)
	require.Zero(t, piTurnResumeCountText(t, fixture, sid, TurnResumeText),
		"auto-resume must never start a turn right after the user's Stop")
}

// opencode parity: the same hole (a Stop refused while a turn was being
// admitted lands no abort marker, so the error clock never sees it) and
// the same gate.
func TestTurnResume_UserStopHoldSuppressesOpencodeResume(t *testing.T) {
	p := &fakeResumePrompter{}
	s := newTurnResumeSupervisor(p)
	s.credResolver = &fakeCredentialResolver{failUntil: 0}
	hold := &fakeStopHold{held: true}
	s.userStopHold = hold.hold
	turnEventFeed(t, s, evUserMsg1732, evCut1732)
	assert.Equal(t, 0, p.count("ses_a"), "a roll-classified loss under a user-stop hold must not resume")

	// Without the hold the next interrupted turn resumes as before.
	hold.set(false)
	turnEventFeed(t, s, evUserMsg1732, evCut1732)
	assert.Equal(t, 1, p.count("ses_a"))
}
