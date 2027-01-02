// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_wake_restore_test.go — the wake-to-restored-session contract's
// pins (the 2026-12-16 dead-session-claim-holder leg, deliverable 3):
// a wake whose target is restored-but-not-running either RESUMES it
// (restore-from-PVC via the activator, then deliver) or fails LOUDLY
// with the resume remediation — never the bare not-found.

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// fakeRestoreSender records resolves/sends (errs scripts Send's
// outcome in order, the last repeating; resolves always succeed — the
// post-resume resolve is the recovery path's own first step).
type fakeRestoreSender struct {
	errs     []error
	resolves int
	sends    int
	bodies   []string
}

func (f *fakeRestoreSender) nextErr() error {
	if len(f.errs) == 0 {
		return nil
	}
	e := f.errs[0]
	if len(f.errs) > 1 {
		f.errs = f.errs[1:]
	}
	return e
}

func (f *fakeRestoreSender) ResolveSessionRef(_ context.Context, _, _ string) (string, error) {
	f.resolves++
	return "ses_raw", nil
}

func (f *fakeRestoreSender) Send(_ context.Context, _, _, _, text string, _ session.SendOpts) (*session.Message, error) {
	f.sends++
	f.bodies = append(f.bodies, text)
	if err := f.nextErr(); err != nil {
		return nil, err
	}
	return &session.Message{}, nil
}

func (f *fakeRestoreSender) Abort(_ context.Context, _, _, _ string) error   { return nil }
func (f *fakeRestoreSender) Release(_ context.Context, _, _, _ string) error { return nil }

type fakeRestoreActivator struct {
	calls  int
	err    error
	lastTo time.Duration
}

func (f *fakeRestoreActivator) EnsureActive(_ context.Context, _ string, timeout time.Duration) (string, error) {
	f.calls++
	f.lastTo = timeout
	if f.err != nil {
		return "", f.err
	}
	return "10.0.0.1", nil
}

func suspendedPhases(ws string) boardWorkspacePhases {
	return func() map[string]string {
		return map[string]string{ws: string(v1.WorkspacePhaseSuspended)}
	}
}

func activePhases(ws string) boardWorkspacePhases {
	return func() map[string]string {
		return map[string]string{ws: string(v1.WorkspacePhaseActive)}
	}
}

var errBareNotFound = agent.ErrSessionNotFound

// The core contract: a not-found delivery on a RUNNING workspace — the
// compute-refresh class — fails LOUDLY with the restored truth and both
// remediations, and the typed not-found verdict CHAINS through the wrap
// (every downstream errors.Is holds).
func TestWakeRestorer_NotFoundOnRunningWorkspaceIsLoudWithRemediation(t *testing.T) {
	sender := &fakeRestoreSender{}
	restorer := newBoardWakeRestorer(activePhases("ws-a"), nil)
	err := restorer.recoverNudge(context.Background(), "lease nudge", sender,
		"user", "ws-a", "ses-gone", "the sentinel", errBareNotFound)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "indexed-but-not-running", "the restored truth is on the error")
	assert.Contains(t, err.Error(), "RESTORED", "the restored class is named")
	assert.Contains(t, err.Error(), "resume the workspace", "remediation 1: resume")
	assert.Contains(t, err.Error(), "re-arm the claim", "remediation 2: re-arm")
	assert.True(t, errors.Is(err, agent.ErrSessionNotFound), "the typed verdict chains through the wrap")
	assert.Equal(t, 0, sender.sends, "no blind re-send on a running workspace's not-found")
}

// The typed HTTP verdict — isProvablyDeadSession's SECOND provably-dead
// shape (the V1 wire's 404/410, the HTTPStatusError) — CHAINS through
// the LOUD wrap too: boardWakeLoudError wraps unconditionally (%w), so
// every downstream errors.As holds, not just the sentinel not-found.
func TestWakeRestorer_HttpStatusVerdictChainsThroughLoudWrap(t *testing.T) {
	restorer := newBoardWakeRestorer(activePhases("ws-http"), nil)
	err := restorer.recoverNudge(context.Background(), "lease nudge", &fakeRestoreSender{},
		"user", "ws-http", "ses-teared", "the sentinel",
		&agent.HTTPStatusError{Op: "send", Status: 404, Body: `{"error":"session not found"}`})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "indexed-but-not-running", "the restored truth is on the error")
	assert.Contains(t, err.Error(), "resume the workspace", "the remediation is on the error")
	var httpErr *agent.HTTPStatusError
	require.True(t, errors.As(err, &httpErr), "the typed 404/410 verdict chains through the wrap (errors.As)")
	assert.Equal(t, 404, httpErr.Status, "the verdict's status survives the wrap")
	assert.ErrorIs(t, err, agent.ErrHTTPStatus, "the typed-verdict sentinel chains too")
}

// A session-registry miss (absent or tombstoned phrase) is provably dead
// but NOT a restored session: the remediation names the miss and never
// claims "indexed-but-not-running", and the typed miss chains through.
func TestWakeRestorer_PhraseMissRemediationNamesTheMiss(t *testing.T) {
	restorer := newBoardWakeRestorer(activePhases("ws-miss"), nil)
	sender := &fakeRestoreSender{}
	err := restorer.recoverNudge(context.Background(), "lease nudge", sender,
		"user", "ws-miss", "ses-tomb", "the sentinel",
		&boardSessionRefMissError{phrase: "ses-tomb", workspaceID: "ws-miss"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not in the session index", "the miss is named")
	assert.NotContains(t, err.Error(), "indexed-but-not-running", "a registry miss is not a restored session")
	assert.Contains(t, err.Error(), "re-arm the claim", "the remediation is on the error")
	var miss *boardSessionRefMissError
	assert.True(t, errors.As(err, &miss), "the typed miss chains through the wrap")
	assert.True(t, isProvablyDeadSession(err), "still provably dead")
	assert.Equal(t, 0, sender.sends, "no re-send on a registry miss")
}

// The resume leg: a suspended workspace's wake RESUMES it
// (restore-from-PVC) and delivers — success is the wake landing.
func TestWakeRestorer_SuspendedWorkspaceResumesThenDelivers(t *testing.T) {
	sender := &fakeRestoreSender{}
	activator := &fakeRestoreActivator{}
	restorer := newBoardWakeRestorer(suspendedPhases("ws-b"), activator)
	err := restorer.recoverNudge(context.Background(), "lease nudge", sender,
		"user", "ws-b", "ses-persisted", "the sentinel", errBareNotFound)
	require.NoError(t, err, "resume-to-deliver success is the wake landing")
	assert.Equal(t, 1, activator.calls, "exactly one restore-from-PVC attempt")
	assert.Equal(t, boardWakeResumeBudget, activator.lastTo, "the resume is budget-bounded")
	assert.Equal(t, 1, sender.sends, "exactly one post-resume delivery")
	assert.Equal(t, []string{"the sentinel"}, sender.bodies, "the SAME sentinel lands (not a re-compose)")
}

// The resume leg's failure modes are LOUD with what WAS attempted: a
// failed resume names the resume; a resumed-but-still-failing delivery
// names both.
func TestWakeRestorer_ResumeFailuresAreLoud(t *testing.T) {
	// The resume itself fails.
	sender := &fakeRestoreSender{}
	activator := &fakeRestoreActivator{err: errors.New("pod never became ready")}
	restorer := newBoardWakeRestorer(suspendedPhases("ws-c"), activator)
	err := restorer.recoverNudge(context.Background(), "lease nudge", sender,
		"user", "ws-c", "ses-persisted", "the sentinel", errBareNotFound)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "resume-to-deliver attempt FAILED", "the resume was attempted and named")
	assert.Contains(t, err.Error(), "pod never became ready", "the resume's own cause rides")
	assert.Contains(t, err.Error(), "re-arm the claim", "the remediation is present")

	// The resume lands but the delivery still fails.
	sender2 := &fakeRestoreSender{errs: []error{errBareNotFound}}
	activator2 := &fakeRestoreActivator{}
	restorer2 := newBoardWakeRestorer(suspendedPhases("ws-d"), activator2)
	err2 := restorer2.recoverNudge(context.Background(), "lease nudge", sender2,
		"user", "ws-d", "ses-persisted", "the sentinel", errBareNotFound)
	require.Error(t, err2)
	assert.Contains(t, err2.Error(), "WAS resumed", "the resume succeeded and is named")
	assert.Contains(t, err2.Error(), "restored-but-unreachable", "the honest verdict after the failed re-delivery")
	assert.True(t, strings.Contains(err2.Error(), "re-arm the claim"), "the remediation is present")
}

// Ambiguous failures pass through UNCHANGED — the engine's
// undecidable-delivery contract keys on them; the restorer must not
// speculate a resume on a timeout, and a nil restorer (the unwired
// seam) is pure passthrough.
func TestWakeRestorer_AmbiguousAndNilPassThrough(t *testing.T) {
	ambiguous := errors.New("connection refused while a pod restarts")
	sender := &fakeRestoreSender{}
	restorer := newBoardWakeRestorer(activePhases("ws-e"), &fakeRestoreActivator{})
	err := restorer.recoverNudge(context.Background(), "lease nudge", sender,
		"user", "ws-e", "ses-x", "the sentinel", ambiguous)
	require.Error(t, err)
	assert.Equal(t, ambiguous.Error(), err.Error(), "ambiguous stays ambiguous")

	var nilRestorer *boardWakeRestorer
	err2 := nilRestorer.recoverNudge(context.Background(), "lease nudge", sender,
		"user", "ws-e", "ses-x", "the sentinel", ambiguous)
	assert.Equal(t, ambiguous.Error(), err2.Error(), "nil restorer = passthrough")
}
