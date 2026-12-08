// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// turn_resume_v2_test.go — the 2.x arms of #1732's turn-resume
// supervisor (the 2.4.5 port, #2238 consumer 3/4), pinned to the
// EMPIRICALLY RESOLVED wire contract (the real 2.4.5 binary's tap +
// persistent-severance probe): the severed provider stream is
// session.step.failed with a PROVIDER-class error (mid-turn — the
// binary retries it internally; the supervisor neither fires nor
// stamps the error clock, or it would double-fire the turn / poison
// the loss resume); the PERSISTENT cut's terminus is
// session.execution.failed — the outcome-typed infra loss that FIRES
// the resume; execution.interrupted {reason: user} is the first-class
// abort marker (the error clock, never a resume); session.inbox.
// enqueued user items stamp the takeover clock; step.ended finish
// "unknown" remains the V1-shaped enum leg. The prompter's 2.x inbox
// arm (POST /api/session/:id/prompt, queue delivery, the msg_-prefixed
// idempotent resume id) is pinned below. The V1 arms stay pinned
// untouched by turn_resume_1732_test.go — one supervisor, both
// taxonomies, ONE budget (dual-stack parity).

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// The 2.x feed fixtures — the real capture vocabulary
// (testdata/sse_events_2_4_5_asks_live.jsonl shapes), synthetic ids.
const (
	// v2UserPrompt is the user-takeover clock's stamp: a user prompt's
	// inbox admission (item.type "user").
	v2UserPrompt = `{"type":"session.inbox.enqueued","data":{"inboxID":"msg_1","sessionID":"ses_a","item":{"type":"user","payload":{"text":"continue please"},"delivery":"steer"}}}`

	// v2Cut is the V1-shaped enum leg: the step terminal with finish
	// "unknown" (the SAME finish vocabulary V1's assistant message
	// carried — kept for any provider shape that surfaces it;
	// unobserved on real 2.4.5, where the finish-less stream fails
	// the step instead).
	v2Cut = `{"type":"session.step.ended","data":{"sessionID":"ses_a","assistantMessageID":"msg_7","finish":"unknown"}}`
	// v2Stop is the clean end (the happy-path fixture's last round).
	v2Stop = `{"type":"session.step.ended","data":{"sessionID":"ses_a","assistantMessageID":"msg_8","finish":"stop"}}`
	// v2StepFail is the ABORT-signature step terminal ("aborted" — the
	// user-abort burst's step companion, spike capture seq 12): it
	// stamps the error clock like its execution.interrupted verdict.
	v2StepFail = `{"type":"session.step.failed","data":{"sessionID":"ses_a","assistantMessageID":"msg_9","error":{"type":"aborted","message":"Aborted"}}}`
	// v2StepProviderFail is the EMPIRICAL severed-stream step terminal
	// (the real 2.4.5 tap): a PROVIDER-class error — mid-turn, the
	// binary retries it internally; the supervisor neither fires nor
	// stamps the error clock.
	v2StepProviderFail = `{"type":"session.step.failed","data":{"sessionID":"ses_a","assistantMessageID":"msg_5","error":{"type":"provider.invalid-output","message":"OpenAI Chat stream ended without finish_reason","status":200}}}`
	// v2ExecAbort is the FIRST-CLASS user-abort marker (V1 needed the
	// MessageAbortedError heuristic; 2.x says it outright).
	v2ExecAbort = `{"type":"session.execution.interrupted","data":{"sessionID":"ses_a","reason":"user"}}`
	// v2ExecFail is the PERSISTENT-severance terminus (the probe): the
	// outcome-typed infra loss — the resume's 2.x trigger (V1's
	// assistant finish "unknown" twin, per the parity table's row).
	v2ExecFail = `{"type":"session.execution.failed","data":{"sessionID":"ses_a","error":{"type":"provider.invalid-output","message":"OpenAI Chat stream ended without finish_reason","status":200}}}`
	// v2ExecOK is the clean turn-end verdict — never an abort marker,
	// never a loss (a transient cut the binary's retry HEALED ends
	// here: the non-interference contract).
	v2ExecOK = `{"type":"session.execution.succeeded","data":{"sessionID":"ses_a"}}`
)

// feedV2 drives 2.x frames through the supervisor the way the tracker
// does: (env.Type, env.Data) — the sseEnvelope.payload() payload
// normalization (V1 properties, 2.x data).
func feedV2(t *testing.T, s *turnResumeSupervisor, frames ...string) {
	t.Helper()
	for _, raw := range frames {
		var env struct {
			Type string          `json:"type"`
			Data json.RawMessage `json:"data"`
		}
		require.NoError(t, json.Unmarshal([]byte(raw), &env))
		s.Observe(env.Type, env.Data)
	}
}

// ids snapshots the idempotency ids the fake prompter's fires carried.
func (f *fakeResumePrompter) ids() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.resumeIDs...)
}

func TestV2TurnResume_FinishUnknownFiresOneResumeWithIdempotentID(t *testing.T) {
	p := &fakeResumePrompter{}
	s := newTurnResumeSupervisor(p)
	feedV2(t, s, v2UserPrompt, v2Cut)
	assert.Equal(t, 1, p.count("ses_a"),
		"2.x finish-unknown with no abort marker must fire exactly one resume")
	require.Len(t, p.ids(), 1)
	assert.Equal(t, "msg_resume_7", p.ids()[0],
		"the resume id derives from the interrupted turn's assistant message (msg_7)")

	// The re-drive: the SAME interrupted turn re-observed past the
	// cooldown (SSE replay after reconnect, a restarted supervisor
	// re-classifying) re-fires with the SAME id — the 2.x inbox then
	// dedupes server-side. Deterministic by input, not by instance.
	now := time.Now()
	s.now = func() time.Time { return now }
	feedV2(t, s, v2Cut)
	assert.Equal(t, 1, p.count("ses_a"), "within cooldown the budget holds (no second fire)")
	now = now.Add(ResumeCooldown + time.Second)
	s.now = func() time.Time { return now }
	feedV2(t, s, v2Cut)
	assert.Equal(t, 2, p.count("ses_a"), "past cooldown the re-drive re-fires")
	require.Len(t, p.ids(), 2)
	assert.Equal(t, "msg_resume_7", p.ids()[1],
		"the re-drive carries the SAME idempotent id — the inbox's dedupe key")
}

func TestV2TurnResume_UserAbortNeverResumes(t *testing.T) {
	p := &fakeResumePrompter{}
	s := newTurnResumeSupervisor(p)
	// The #1722-proven order, 2.x-first-class: the interrupt verdict
	// lands before the step terminal.
	feedV2(t, s, v2UserPrompt, v2ExecAbort, v2Cut)
	assert.Equal(t, 0, p.count("ses_a"),
		"a user-interrupted turn must NEVER auto-resume (execution.interrupted is the abort marker)")
	// The abort verdict also recency-blocks a LATER loss turn (V1's
	// session.error rule twin — an abort marker within the window
	// means the human is actively steering).
	feedV2(t, s, v2ExecFail)
	assert.Equal(t, 0, p.count("ses_a"),
		"an execution.failed within the abort recency window stays blocked")
}

func TestV2TurnResume_AbortSignatureStepFailedStampsErrorClock(t *testing.T) {
	p := &fakeResumePrompter{}
	s := newTurnResumeSupervisor(p)
	// The abort burst's step companion ("aborted" error type) stamps
	// the error clock — the later finish-unknown terminal is
	// recency-blocked, exactly as V1's MessageAbortedError was.
	feedV2(t, s, v2StepFail, v2Cut)
	assert.Equal(t, 0, p.count("ses_a"),
		"an abort-signature step.failed (the interrupted burst's companion) blocks the resume")
}

func TestV2TurnResume_ProviderStepFailedIsMidTurnNonInterference(t *testing.T) {
	// The EMPIRICAL transient-severance shape (the real-binary tap):
	// the severed stream fails the step with a provider-class error;
	// the binary retries it internally and the turn COMPLETES — the
	// supervisor must not double-prompt, and the provider-class
	// step.failed must not stamp the error clock (the recency window
	// spans the whole ~85s retry storm — a stamp would poison the
	// persistent-cut resume that follows).
	p := &fakeResumePrompter{}
	s := newTurnResumeSupervisor(p)
	feedV2(t, s, v2UserPrompt, v2StepProviderFail, v2Stop, v2ExecOK)
	assert.Equal(t, 0, p.count("ses_a"),
		"the binary's own retry owns a provider-class step.failed — zero supervisor re-prompts (double-fire guard)")
	// Non-poisoning: the NEXT turn's terminal failure still resumes.
	feedV2(t, s, v2ExecFail)
	assert.Equal(t, 1, p.count("ses_a"),
		"the provider-class step.failed did not stamp the error clock — the later loss still fires")
}

func TestV2TurnResume_PersistentCutFiresOnExecutionFailedWithLedgerID(t *testing.T) {
	// The PERSISTENT-severance shape (the probe): the retries exhaust,
	// the turn terminates session.execution.failed — the outcome-typed
	// infra loss (V1's finish-unknown twin) — and the resume fires with
	// the idempotency id derived from the interrupted turn's LAST step
	// terminal (the assistant-message ledger).
	p := &fakeResumePrompter{}
	s := newTurnResumeSupervisor(p)
	feedV2(t, s, v2UserPrompt, v2StepProviderFail, v2ExecFail)
	assert.Equal(t, 1, p.count("ses_a"),
		"the persistent cut's execution.failed terminal must fire the resume")
	require.Len(t, p.ids(), 1)
	assert.Equal(t, "msg_resume_5", p.ids()[0],
		"the resume id derives from the interrupted turn's last assistant message (msg_5 — the step-terminal ledger)")
}

func TestV2TurnResume_ExecutionFailedWithoutLedgerFiresWithServerID(t *testing.T) {
	// An execution.failed with NO prior step terminal (no message
	// identity observed): the resume still fires — the id is empty and
	// the 2.x arm omits it, the server assigns one; the in-memory
	// budget still bounds fires.
	p := &fakeResumePrompter{}
	s := newTurnResumeSupervisor(p)
	feedV2(t, s, v2ExecFail)
	assert.Equal(t, 1, p.count("ses_a"))
	require.Len(t, p.ids(), 1)
	assert.Empty(t, p.ids()[0])
	// The enum leg after it: cooldown-suppressed (one budget).
	feedV2(t, s, v2Cut)
	assert.Equal(t, 1, p.count("ses_a"), "within cooldown the budget holds")
}

func TestV2TurnResume_CleanTurnNeverResumes(t *testing.T) {
	p := &fakeResumePrompter{}
	s := newTurnResumeSupervisor(p)
	feedV2(t, s, v2UserPrompt, v2Stop, v2ExecOK)
	assert.Equal(t, 0, p.count("ses_a"),
		"finish stop is a clean end — nothing to resume")
}

func TestV2TurnResume_CleanVerdictDoesNotPoisonLaterLoss(t *testing.T) {
	p := &fakeResumePrompter{}
	s := newTurnResumeSupervisor(p)
	feedV2(t, s, v2ExecOK, v2Cut)
	assert.Equal(t, 1, p.count("ses_a"),
		"execution.succeeded never stamps the error clock — a later infra cut still resumes")
}

func TestV2TurnResume_LiveCapturesNeverMisfire(t *testing.T) {
	// The real 2.4.5 captures replayed through the production feed
	// contract (payload normalization): the happy turn and the
	// asks+interrupt capture carry NO roll-classified loss — every
	// terminal is clean (stop/tool-calls) or user-aborted. A V2 arm
	// that classified a clean step.ended as interrupted, or missed the
	// abort markers, would misfire here.
	p := &fakeResumePrompter{}
	s := newTurnResumeSupervisor(p)
	for _, fixture := range []string{
		"../../pkg/agent/opencode/testdata/sse_events_2_4_5_live.jsonl",
		"../../pkg/agent/opencode/testdata/sse_events_2_4_5_asks_live.jsonl",
	} {
		raw, err := os.ReadFile(fixture)
		require.NoError(t, err, "fixture %s", fixture)
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			line = strings.TrimSpace(strings.TrimPrefix(line, "data: "))
			if line == "" {
				continue
			}
			var env struct {
				Type string          `json:"type"`
				Data json.RawMessage `json:"data"`
			}
			if err := json.Unmarshal([]byte(line), &env); err != nil {
				t.Fatalf("fixture line undecodable: %v — %s", err, line)
			}
			s.Observe(env.Type, env.Data)
		}
	}
	assert.Equal(t, 0, len(p.promts),
		"the live captures contain no roll-classified loss — zero resumes")
}

func TestV2TurnResume_InboxUserAdmissionStampsTakeoverClock(t *testing.T) {
	// The takeover clock's 2.x stamp: a user prompt's admission AFTER
	// an interruption cancels that interruption's pending resume —
	// observable through the error-recency sibling rule: the admitted
	// prompt's own resumed turn getting cut AGAIN is a FRESH loss
	// (eligible), while the inbox parser itself is pinned at the wire
	// seam (TestV2Parsers_PropsFeed). Here: admission + a cut that
	// predates nothing — the fire lands, proving the admission did not
	// poison the clock for the NEWER interruption.
	p := &fakeResumePrompter{}
	s := newTurnResumeSupervisor(p)
	feedV2(t, s, v2UserPrompt, v2Cut)
	assert.Equal(t, 1, p.count("ses_a"))
}

// ---------------------------------------------------------------------------
// The prompter's 2.x inbox arm (the wire)
// ---------------------------------------------------------------------------

func TestResumeTurnV2_InboxPromptWire(t *testing.T) {
	var gotPath, gotBody, gotUser, gotPass string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		gotUser, gotPass, _ = r.BasicAuth()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"id":"msg_resume_7","sessionID":"ses_a","type":"user"}}`))
	}))
	pinAgentAddr(t, srv)
	c := (&OpenCodeClient{password: "pw", client: srv.Client()}).withServerGeneration(true)

	err := c.ResumeTurn(context.Background(), "ses_a", "msg_resume_7", TurnResumeText)
	require.NoError(t, err)

	assert.Equal(t, "/api/session/ses_a/prompt", gotPath, "the 2.x prompt route")
	require.JSONEq(t,
		`{"text":"`+TurnResumeText+`","delivery":"queue","id":"msg_resume_7"}`,
		gotBody,
		"flat body: the audit text, QUEUE delivery (the queue-at-boundary replacement), the idempotent resume id")
	assert.Equal(t, agentd.AuthUsername, gotUser)
	assert.Equal(t, "pw", gotPass)
}

func TestResumeTurnV2_NoIDOmitsTheField(t *testing.T) {
	var gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		_, _ = w.Write([]byte(`{"data":{"id":"msg_x","sessionID":"ses_a","type":"user"}}`))
	}))
	pinAgentAddr(t, srv)
	c := (&OpenCodeClient{password: "pw", client: srv.Client()}).withServerGeneration(true)

	// A V1-shaped call (no message identity): the id is omitted, the
	// server assigns one — the in-memory budget still bounds fires.
	err := c.ResumeTurn(context.Background(), "ses_a", "", TurnResumeText)
	require.NoError(t, err)
	require.JSONEq(t, `{"text":"`+TurnResumeText+`","delivery":"queue"}`, gotBody,
		"empty resume id: no id field — never an empty-string id")
}

func TestResumeTurnV2_RefusalSurfacesTypedError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":{"type":"ConflictError","message":"id belongs to another session"}}`))
	}))
	pinAgentAddr(t, srv)
	c := (&OpenCodeClient{password: "pw", client: srv.Client()}).withServerGeneration(true)

	err := c.ResumeTurn(context.Background(), "ses_a", "msg_resume_7", TurnResumeText)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "/api/session/ses_a/prompt")
	assert.Contains(t, err.Error(), "409")
}

func TestResumeTurnV1_ArmUnchangedOnUnpinnedClient(t *testing.T) {
	// Dual-stack parity, the wire leg: the zero-value pin (unknown
	// generation — the mixed-fleet rollback posture) drives the V1
	// route byte-identically: POST /session/:id/message with the parts
	// body, resumeID IGNORED.
	var gotPath, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		_, _ = w.Write([]byte(`{}`))
	}))
	pinAgentAddr(t, srv)
	c := &OpenCodeClient{password: "pw", client: srv.Client()}

	err := c.ResumeTurn(context.Background(), "ses_a", "msg_resume_7", TurnResumeText)
	require.NoError(t, err)
	assert.Equal(t, "/session/ses_a/message", gotPath, "the V1 route, unchanged")
	require.JSONEq(t, `{"parts":[{"type":"text","text":"`+TurnResumeText+`"}]}`, gotBody,
		"the V1 body, unchanged — the resume id never reaches the V1 wire")
}
