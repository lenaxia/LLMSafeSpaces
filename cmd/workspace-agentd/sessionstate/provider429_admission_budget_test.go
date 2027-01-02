// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstate

// provider429_admission_budget_test.go — the driver-level provider-429
// budget pins (the admitter-retry-wait-3min-truncation finding, PR
// #2314 review r3, tsk-regal-rodeo-pricks).
//
// The finding: attemptAdmission's admission ctx (AdmitterTimeout unset
// ⇒ the #1313 3-minute default) truncated the provider-429 retry's
// instructed wait — the incident's flagship "Try again in 300 seconds"
// cannot fit inside a 3-minute window that attempt 1's synchronous POST
// already burned 30-120s of — so policy.Wait died mid-wait ("admit:
// retry wait aborted: context deadline exceeded") and the ladder
// re-drove into the same truncation: the retry never landed on the
// board-worker surface the incident lived on. The prior admitter pins
// were blind to this: they call Admit directly with a bare
// context.Background(), bypassing the driver's wrapper.
//
// These pins drive the REAL attemptAdmission (the real wrapper, the
// real 3m-class default) through an admitter that runs the REAL
// agent.SendWith429Retry loop with a deadline-observing fake clock: a
// wait longer than the deadline's remaining time returns the ctx error
// — exactly what the real sleepCtx's select would produce, made
// instantaneous.

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ocBudgetCapacity429 mirrors the incident's verbatim gateway text (the
// classifier's anchor — byte-identical to the adapter legs' pins).
const ocBudgetCapacity429 = `429 "No deployments available for selected model, Try again in 300 seconds"`

// budget429Admitter scripts ONE 429-with-instructed-wait then success
// through the REAL SendWith429Retry loop, and records the deadlines the
// admissions actually ran under.
type budget429Admitter struct {
	mu        sync.Mutex
	calls     int
	sends     int
	deadlines []time.Time
	// budget is what Admission429Budget reports (the reserve the driver
	// must widen the default window by).
	budget  time.Duration
	notices []string
}

func (f *budget429Admitter) Admission429Budget() time.Duration { return f.budget }

func (f *budget429Admitter) Admit(ctx context.Context, sessionID, messageID, text, model string, since time.Time) (string, error) {
	f.mu.Lock()
	f.calls++
	if dl, ok := ctx.Deadline(); ok {
		f.deadlines = append(f.deadlines, dl)
	}
	f.mu.Unlock()
	policy := &agent.Provider429Policy{
		MaxAttempts: 5,
		BackoffBase: 2 * time.Second,
		BackoffCap:  60 * time.Second,
		// The REAL wait's deadline coupling, simulated: sleepCtx BLOCKS
		// and selects ctx.Done — a wait longer than the deadline's
		// remaining time ends with DeadlineExceeded (the mid-wait abort
		// the finding pins). The fake renders that verdict instantaneous:
		// it must return the EXPLICIT sentinel — ctx.Err() itself is nil
		// while the deadline has not fired (the real wait's error only
		// materializes after the blocked select).
		Sleep: func(ctx context.Context, d time.Duration) error {
			if dl, ok := ctx.Deadline(); ok && time.Until(dl) < d {
				return context.DeadlineExceeded
			}
			return nil
		},
	}
	msg, err := agent.SendWith429Retry(ctx, policy, sessionID, func(_ string, p session.Part) {
		f.mu.Lock()
		f.notices = append(f.notices, p.Text)
		f.mu.Unlock()
	}, func() (*session.Message, error) {
		f.mu.Lock()
		f.sends++
		sends := f.sends
		f.mu.Unlock()
		if sends == 1 {
			return &session.Message{ID: "m_err", Error: &session.Error{Message: ocBudgetCapacity429}}, nil
		}
		return &session.Message{ID: "msg_budget_ok", Text: "the real answer"}, nil
	})
	if err != nil {
		return "", err // the mid-wait abort (or the send's own failure)
	}
	if msg.Error != nil {
		return "", fmt.Errorf("admit: %s", msg.Error.Message) // exhaustion shape
	}
	return msg.ID, nil
}

// TestAttemptAdmission_DefaultBudgetCovers429InstructedWait: with
// AdmitterTimeout UNSET (the production posture on both legs), the
// default admission budget must cover the 3-minute turn bound PLUS the
// admitter's 429 wait reserve — the instructed 300s wait lands INSIDE
// the deadline, the SAME request is re-issued, the notice rides, and
// the row resolves ADMITTED with the retry's message id.
func TestAttemptAdmission_DefaultBudgetCovers429InstructedWait(t *testing.T) {
	l := openLedgerForTest(t, ledgerPath(t))
	reserve := agent.Default429Policy().WorstCaseWaitBudget() // 4 × 600s = 40m
	adm := &budget429Admitter{budget: reserve}
	d := newDeliveryDriver(l, adm, Config{Passwords: []string{"pw"}}, nil) // AdmitterTimeout unset
	_, _, err := l.ledger("s1", "ob_e1", 1, []string{"proceed"}, "")
	require.NoError(t, err)

	require.True(t, admitDone(d.attemptAdmission("s1", "ob_e1", 1, "proceed", "")),
		"the instructed 300s wait must land INSIDE the default admission budget (3m + the 429 wait reserve) — a mid-wait abort re-drives the ladder into the same truncation (the finding)")

	adm.mu.Lock()
	defer adm.mu.Unlock()
	assert.Equal(t, 1, adm.calls, "ONE admission (the retry re-issues the request INSIDE the same Admit)")
	assert.Equal(t, 2, adm.sends, "the SAME request is re-issued once (send 1 = 429, send 2 = success)")
	require.Len(t, adm.deadlines, 1)
	remaining := time.Until(adm.deadlines[0])
	assert.Greater(t, remaining, reserve,
		"the admission's deadline must cover the 3-minute turn bound PLUS the reserve (the reserve added to the #1313 default)")
	require.Len(t, adm.notices, 1)
	assert.Equal(t, agent.NoticePart(1, 5, 300*time.Second, ocBudgetCapacity429).Text, adm.notices[0],
		"the normalized notice part rides the publisher during the wait")

	st, ok := l.status("ob_e1", 1)
	require.True(t, ok)
	assert.Equal(t, LedgerStateAdmitted, st.State)
	assert.Equal(t, "msg_budget_ok", st.MessageID, "the row resolves admitted with the retry's message id")
}

// TestAttemptAdmission_ExplicitAdmitterTimeoutStaysVerbatim: an
// EXPLICITLY set AdmitterTimeout is used verbatim — no reserve is
// silently added (the injectability discipline the hung-turn repros
// drive: the operator owns the whole window). An instructed wait larger
// than the explicit window aborts the admission loudly (the mid-wait
// abort, the ladder owns the re-drive) — by explicit choice, not by the
// code's default under-provisioning.
func TestAttemptAdmission_ExplicitAdmitterTimeoutStaysVerbatim(t *testing.T) {
	l := openLedgerForTest(t, ledgerPath(t))
	adm := &budget429Admitter{budget: 40 * time.Minute} // the reserve the admitter CLAIMS
	d := newDeliveryDriver(l, adm, Config{Passwords: []string{"pw"}, AdmitterTimeout: 2 * time.Minute}, nil)
	_, _, err := l.ledger("s1", "ob_e2", 1, []string{"proceed"}, "")
	require.NoError(t, err)

	assert.False(t, admitDone(d.attemptAdmission("s1", "ob_e2", 1, "proceed", "")),
		"the explicit 2-minute window stays verbatim — the instructed 300s wait does not fit and aborts, never silently widened")

	adm.mu.Lock()
	defer adm.mu.Unlock()
	assert.Equal(t, 1, adm.calls, "the mid-wait abort ends the admission (one attempt; the ladder owns the re-drive)")
	require.Len(t, adm.notices, 1, "the wait's notice still rode the publisher (the pause is visible even on abort)")
}

// TestAttemptAdmission_NoBudgeterKeepsPlainDefault: an admitter that
// does not run the 429 retry loop (no Admission429Budgeter) keeps the
// plain #1313 3-minute default — the reserve is opt-in by the seam,
// never invented for a plain admitter.
func TestAttemptAdmission_NoBudgeterKeepsPlainDefault(t *testing.T) {
	l := openLedgerForTest(t, ledgerPath(t))
	adm := &deadlineRecordingAdmitter{}
	d := newDeliveryDriver(l, adm, Config{Passwords: []string{"pw"}}, nil) // AdmitterTimeout unset
	_, _, err := l.ledger("s1", "ob_e3", 1, []string{"proceed"}, "")
	require.NoError(t, err)

	require.True(t, admitDone(d.attemptAdmission("s1", "ob_e3", 1, "proceed", "")))
	remaining := time.Until(adm.deadline(t))
	assert.Greater(t, remaining, 2*time.Minute, "a plain default")
	assert.LessOrEqual(t, remaining, 3*time.Minute, "no reserve invented for an admitter without the 429 loop")
}

// deadlineRecordingAdmitter records the ctx deadline its admission ran
// under (the no-Budgeter pin's probe).
type deadlineRecordingAdmitter struct {
	mu    sync.Mutex
	dl    time.Time
	has   bool
	calls int
}

func (f *deadlineRecordingAdmitter) Admit(ctx context.Context, sessionID, messageID, text, model string, since time.Time) (string, error) {
	f.mu.Lock()
	f.calls++
	if dl, ok := ctx.Deadline(); ok {
		f.dl, f.has = dl, true
	}
	f.mu.Unlock()
	return "msg_plain", nil
}

func (f *deadlineRecordingAdmitter) deadline(t *testing.T) time.Time {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	require.True(t, f.has, "the admission ctx carried a deadline")
	require.Equal(t, 1, f.calls, "exactly one admission")
	return f.dl
}

// admitDone keeps the pins on attemptAdmission's terminal verdict.
func admitDone(done, _ bool) bool { return done }
