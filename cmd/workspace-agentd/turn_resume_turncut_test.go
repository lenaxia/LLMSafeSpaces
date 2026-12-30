// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// turn_resume_turncut_test.go — tsk-vanilla-brochure-reviews: the boot
// replay re-drives every turn a restart interrupted exactly once,
// whatever the transcript's last role, keyed on the authority's durable
// in-flight turn record (sessionstate/turncut.go) — never a turn the
// user stopped. The 2026-12-30 aacdc929 shape: four sessions ended
// "aborted: Step interrupted" (an ASSISTANT tail) and the
// dangling-user-keyed replay skipped all of them.

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
)

// bootAuthority is one agentd process's session-state authority over the
// pod's PVC dir (every call is a new boot).
func bootAuthority(t *testing.T, dir string) *sessionstate.Authority {
	t.Helper()
	a, err := sessionstate.New(sessionstate.Config{
		PlatformDir: dir,
		Parser:      &opencode.ABITranslator{},
		Passwords:   []string{"pw"},
		Logger:      zap.NewNop(),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = a.Close() })
	return a
}

// foldTurnStart is a 2.x prompt admission + execution start through the
// production translator.
func foldTurnStart(a *sessionstate.Authority, sid, instruction string) {
	a.Ingest([]byte(`{"type":"session.inbox.enqueued","data":{"sessionID":"` + sid + `","inboxID":"` + instruction + `","item":{"type":"user","payload":{"text":"do the thing"}}}}`))
	a.Ingest([]byte(`{"type":"session.execution.started","data":{"sessionID":"` + sid + `"}}`))
}

// foldShutdownAbort is opencode 2.x's graceful-shutdown abort, as the
// harness emits it on SIGTERM, through the production translator:
// session.step.failed {aborted, "Step interrupted"}, then
// session.execution.interrupted.
func foldShutdownAbort(a *sessionstate.Authority, sid string) {
	a.Ingest([]byte(`{"type":"session.step.failed","data":{"sessionID":"` + sid + `","assistantMessageID":"msg_a2","error":{"type":"aborted","message":"Step interrupted"}}}`))
	a.Ingest([]byte(`{"type":"session.execution.interrupted","data":{"sessionID":"` + sid + `","reason":"user"}}`))
}

func turnCutReplayPass(t *testing.T, client *OpenCodeClient, a *sessionstate.Authority) {
	t.Helper()
	sup := newTurnResumeSupervisor(client)
	sup.credResolver = &fakeCredentialResolver{failUntil: 0}
	sup.turnCuts = turnCutJournalOf(a)
	require.NoError(t, runBootTurnReplay(context.Background(), client, PendingTurnHint{}, false, sup))
}

func TestPin_TurnCut_AssistantTailCutResumedOnce_StoppedNever_DoubleBootOnce(t *testing.T) {
	harness := newReplayFakeHarness()
	srv := harness.serve(t)
	client := v2TestClient(srv)
	setAgentAddr(srv.URL)
	t.Cleanup(func() { setAgentAddr("http://127.0.0.1:4096") })
	dir := t.TempDir()

	// The transcripts the cut left (newest first).
	harness.addSession("ses_cut", // cut mid-step after output started: an ASSISTANT tail
		fakeEvidenceRow{ID: "msg_a2", Role: "assistant", Finish: "error"},
		fakeEvidenceRow{ID: "msg_u1", Role: "user"},
	)
	harness.addSession("ses_killed", // SIGKILL mid-generation: the row never completed
		fakeEvidenceRow{ID: "msg_k2", Role: "assistant"},
		fakeEvidenceRow{ID: "msg_k1", Role: "user"},
	)
	harness.addSession("ses_stopped", // the user's Stop raced the admission: a dangling USER tail
		fakeEvidenceRow{ID: "msg_s1", Role: "user"},
	)
	harness.addSession("ses_done", // completed before the cut
		fakeEvidenceRow{ID: "msg_d2", Role: "assistant", Finish: "stop"},
		fakeEvidenceRow{ID: "msg_d1", Role: "user"},
	)
	origIDs := bootReplayWorkerIDs
	bootReplayWorkerIDs = func() []string { return []string{"ses_cut", "ses_killed", "ses_stopped", "ses_done"} }
	t.Cleanup(func() { bootReplayWorkerIDs = origIDs })

	// Boot 1: the turns run; the restart lands.
	a1 := bootAuthority(t, dir)
	foldTurnStart(a1, "ses_cut", "msg_u1")
	foldShutdownAbort(a1, "ses_cut")
	foldTurnStart(a1, "ses_killed", "msg_k1")
	a1.NoteUserStop("ses_stopped")
	foldTurnStart(a1, "ses_stopped", "msg_s1")
	foldTurnStart(a1, "ses_done", "msg_d1")
	// (ses_done's idle was lost with the process — the transcript's
	// settled finish is the guard.)

	// Boot 2.
	a2 := bootAuthority(t, dir)
	turnCutReplayPass(t, client, a2)

	cut := harness.firesFor("ses_cut")
	require.Len(t, cut, 1, "the assistant-tail turn the restart cut is resumed exactly once")
	assert.Equal(t, TurnResumeText, cut[0].Text, "the resume is the auditable 'not a user action' line")
	assert.Equal(t, "msg_resume_u1", cut[0].ResumeID, "the resume id derives from the cut turn's instruction")
	assert.Equal(t, 1, harness.fireCount("ses_killed"), "a turn running at the cut is resumed exactly once")
	assert.Equal(t, 0, harness.fireCount("ses_stopped"),
		"a turn the user stopped is never resumed — not by the record, not by the dangling-user sweep")
	assert.Equal(t, 0, harness.fireCount("ses_done"), "a turn that completed before the cut is not resumed")

	// Boot 3 (a double boot): nothing is resumed again.
	a3 := bootAuthority(t, dir)
	turnCutReplayPass(t, client, a3)
	assert.Equal(t, 1, harness.fireCount("ses_cut"), "a double boot still resumes the cut turn once")
	assert.Equal(t, 1, harness.fireCount("ses_killed"), "a double boot still resumes the killed turn once")
	assert.Equal(t, 0, harness.fireCount("ses_stopped"))
}

// The runtime #1732 path honors the same latch: a Stop latched on the
// turn suppresses the automatic resume an infra-loss verdict would fire.
func TestTurnCut_RuntimeResumeHonorsTheStopLatch(t *testing.T) {
	a := bootAuthority(t, t.TempDir())
	foldTurnStart(a, "ses_a", "msg_u1")
	a.NoteUserStop("ses_a")
	p := &fakeResumePrompter{}
	sup := newTurnResumeSupervisor(p)
	sup.credResolver = &fakeCredentialResolver{failUntil: 0}
	sup.turnCuts = turnCutJournalOf(a)
	sup.resumeWithIDCtx(context.Background(), "ses_a", "")
	assert.Zero(t, p.count("ses_a"), "a latched Stop is never overridden by an automatic resume")
}

// foldPiTurnStart / foldPiShutdownAbort are the pi pump's ABI shapes
// (sessionstate_pi_wiring.go): the user message, busy; then the aborted
// assistant message (pi translate.go: stopReason "aborted" → Error
// {aborted, "assistant turn aborted"}) and idle.
func foldPiTurnStart(a *sessionstate.Authority, sid, instruction string) {
	a.IngestForTest(&abiv1.Event{SessionId: sid, Type: abiv1.EventType_EVENT_TYPE_MESSAGE_START, MessageId: instruction,
		Message: &abiv1.Message{Id: instruction, SessionId: sid, Type: abiv1.MessageType_MESSAGE_TYPE_USER}})
	a.IngestForTest(&abiv1.Event{SessionId: sid, Type: abiv1.EventType_EVENT_TYPE_SESSION_STATUS, Status: abiv1.SessionStatus_SESSION_STATUS_BUSY})
}

func foldPiShutdownAbort(a *sessionstate.Authority, sid string) {
	a.IngestForTest(&abiv1.Event{SessionId: sid, Type: abiv1.EventType_EVENT_TYPE_MESSAGE_END, MessageId: "a1",
		Message: &abiv1.Message{Id: "a1", SessionId: sid, Type: abiv1.MessageType_MESSAGE_TYPE_ASSISTANT,
			Error: &abiv1.Error{Code: "aborted", Message: "assistant turn aborted"}}})
	a.IngestForTest(&abiv1.Event{SessionId: sid, Type: abiv1.EventType_EVENT_TYPE_SESSION_STATUS, Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
}

// The pi twin. pi writes the same durable marker for the cut's shutdown
// as for a user's Stop (an assistant entry with stopReason "aborted"),
// so the tail classifier alone skips the cut turn; the in-flight record
// re-drives it once, never the stopped one, and a double boot adds
// nothing.
func TestPin_TurnCut_Pi_AbortedTailCutResumedOnce_StoppedNever_DoubleBootOnce(t *testing.T) {
	fixture := t.TempDir()
	platform := filepath.Join(fixture, "platform")
	require.NoError(t, os.MkdirAll(platform, 0o770))

	// Boot 1: both turns run; the user stops one (racing its admission);
	// the restart's shutdown aborts the other.
	a1 := bootAuthority(t, platform)
	foldPiTurnStart(a1, "picut1", "u1")
	foldPiShutdownAbort(a1, "picut1")
	a1.NoteUserStop("pistop1")
	foldPiTurnStart(a1, "pistop1", "u1")
	require.NoError(t, a1.Close())

	// Boot 2: the sidecar over the same PVC.
	resumer, authority, _, _ := piTurnResumeRigAt(t, fixture, "picut1", "")
	piTurnResumePlantTail(t, fixture, "picut1",
		`{"type":"session","id":"picut1","timestamp":"`+time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)+`"}`+"\n"+
			`{"type":"message","id":"u1","parentId":null,"timestamp":"`+time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)+`","message":{"role":"user","content":[{"type":"text","text":"do the thing"}]}}`+"\n"+
			`{"type":"message","id":"a1","parentId":"u1","timestamp":"`+time.Now().UTC().Add(-50*time.Second).Format(time.RFC3339)+`","message":{"role":"assistant","stopReason":"aborted","content":[{"type":"text","text":"partial"}]}}`+"\n")
	piFakeWriteFile(filepath.Join(fixture, "persist"), "20251207T190001_pistop1.jsonl",
		`{"type":"session","id":"pistop1","timestamp":"`+time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)+`"}`+"\n"+
			`{"type":"message","id":"u1","parentId":null,"timestamp":"`+time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)+`","message":{"role":"user","content":[{"type":"text","text":"never mind"}]}}`+"\n")
	resumer.turnCuts = turnCutJournalOf(authority)

	ctx := context.Background()
	require.True(t, resumer.ReplayTurnCuts(ctx))
	require.True(t, resumer.Scan(ctx))
	require.Eventually(t, func() bool {
		return piTurnResumeCountText(t, fixture, "picut1", TurnResumeText) == 1
	}, 15*time.Second, 100*time.Millisecond, "the cut turn (an aborted assistant tail) is resumed exactly once")
	assert.Zero(t, piTurnResumeCountText(t, fixture, "pistop1", TurnResumeText),
		"the turn the user stopped is never resumed — not by the record, not by the tail scan")

	// Boot 3 (a double boot): a fresh supervisor over a fresh authority.
	a3 := bootAuthority(t, platform)
	again := newPiTurnResumeSupervisor(resumer.seam, "pi-resume-pw")
	again.credResolver = &fakeCredentialResolver{failUntil: 0}
	again.turnCuts = turnCutJournalOf(a3)
	require.True(t, again.ReplayTurnCuts(ctx))
	time.Sleep(200 * time.Millisecond)
	assert.Equal(t, 1, piTurnResumeCountText(t, fixture, "picut1", TurnResumeText),
		"a double boot still resumes the cut turn once")
	assert.Zero(t, piTurnResumeCountText(t, fixture, "pistop1", TurnResumeText))
}
