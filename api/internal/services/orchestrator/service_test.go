// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// fakeBackend is an in-memory pointer store with per-session eligibility.
type fakeBackend struct {
	mu         sync.Mutex
	ptr        Pointer
	note       string
	missing    bool
	getErr     error
	ineligible map[string]string // session -> reason
	known      map[string]bool   // live index rows (id or short id "short-"+id)
	tombstoned map[string]bool
	candidate  string
	role       string
	casCalls   int
	// beforeCAS lets a test move the pointer between read and CAS.
	beforeCAS func()
}

func newFake() *fakeBackend {
	return &fakeBackend{ineligible: map[string]string{}, known: map[string]bool{}, tombstoned: map[string]bool{}}
}

func (f *fakeBackend) Get(context.Context, string) (State, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.missing {
		return State{}, ErrWorkspaceNotFound
	}
	if f.getErr != nil {
		return State{}, f.getErr
	}
	return State{Pointer: f.ptr, Note: f.note}, nil
}

func (f *fakeBackend) CAS(_ context.Context, _ string, expected, next Pointer, note string) (bool, Pointer, error) {
	if f.beforeCAS != nil {
		hook := f.beforeCAS
		f.beforeCAS = nil
		hook()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.casCalls++
	if f.ptr != expected {
		return false, f.ptr, nil
	}
	f.ptr, f.note = next, note
	return true, next, nil
}

func (f *fakeBackend) ResolveSession(_ context.Context, _, ref string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.known[ref] {
		return ref, nil
	}
	if len(ref) > 6 && ref[:6] == "short-" && f.known[ref[6:]] {
		return ref[6:], nil
	}
	return "", nil
}

func (f *fakeBackend) Ineligible(_ context.Context, _, sid string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r, ok := f.ineligible[sid]; ok {
		return r, nil
	}
	if !f.known[sid] {
		return ReasonNotFound, nil
	}
	return "", nil
}

func (f *fakeBackend) MostRecentEligible(context.Context, string) (string, error) {
	return f.candidate, nil
}

func (f *fakeBackend) WorkspaceRoleSlug(context.Context, string) (string, error) { return f.role, nil }

func (f *fakeBackend) IsTombstoned(_ context.Context, _, sid string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tombstoned[sid], nil
}

type fakeProvisioner struct {
	n     int
	err   error
	calls int
	// onCall observes the pointer at provision time (ordering checks).
	onCall func()
}

func (p *fakeProvisioner) provision(context.Context, string) (string, error) {
	p.calls++
	if p.onCall != nil {
		p.onCall()
	}
	if p.err != nil {
		return "", p.err
	}
	p.n++
	return fmt.Sprintf("ses_fresh_%d", p.n), nil
}

const ws = "ws-1"

func codeOf(t *testing.T, err error) string {
	t.Helper()
	var oe *Error
	require.ErrorAs(t, err, &oe)
	return oe.Code()
}

// --- creation and backfill -------------------------------------------------

func TestConverge_NewWorkspacePendingProvisionsAndCASes(t *testing.T) {
	f := newFake()
	f.ptr = PendingPointer
	p := &fakeProvisioner{}
	s := New(f, p.provision, nil)

	out, err := s.Converge(context.Background(), ws)
	require.NoError(t, err)
	assert.Equal(t, OutcomeProvisioned, out)
	assert.Equal(t, SessionPointer("ses_fresh_1"), f.ptr)
	assert.Equal(t, NoteProvisioned, f.note)

	// Idempotent: a set pointer never provisions again.
	out, err = s.Converge(context.Background(), ws)
	require.NoError(t, err)
	assert.Equal(t, OutcomeNoop, out)
	assert.Equal(t, 1, p.calls)
}

func TestConverge_FailedProvisionStaysPendingAndRetries(t *testing.T) {
	f := newFake()
	f.ptr = PendingPointer
	p := &fakeProvisioner{err: errors.New("harness unreachable")}
	s := New(f, p.provision, nil)

	out, err := s.Converge(context.Background(), ws)
	require.Error(t, err)
	assert.Equal(t, OutcomePending, out)
	assert.True(t, f.ptr.IsPending(), "a failed provision leaves pending (NEG_NoProvisionRetry's defense)")

	p.err = nil
	out, err = s.Converge(context.Background(), ws)
	require.NoError(t, err)
	assert.Equal(t, OutcomeProvisioned, out)
	assert.Equal(t, "ses_fresh_1", f.ptr.SessionID())
}

func TestConverge_BackfillDesignatesMostRecentEligibleWhenRoleIsOrchestrator(t *testing.T) {
	f := newFake()
	f.role = board.OrchestratorRoleSlug
	f.candidate = "ses_current_orch"
	p := &fakeProvisioner{}
	s := New(f, p.provision, nil)

	out, err := s.Converge(context.Background(), ws)
	require.NoError(t, err)
	assert.Equal(t, OutcomeDesignated, out)
	assert.Equal(t, SessionPointer("ses_current_orch"), f.ptr)
	assert.Equal(t, NoteDesignated, f.note)
	assert.Zero(t, p.calls, "designating never provisions")
}

func TestConverge_BackfillProvisionsWhenNoEligibleSession(t *testing.T) {
	f := newFake()
	f.role = board.OrchestratorRoleSlug
	p := &fakeProvisioner{}
	s := New(f, p.provision, nil)

	out, err := s.Converge(context.Background(), ws)
	require.NoError(t, err)
	assert.Equal(t, OutcomeProvisioned, out)
	assert.Equal(t, "ses_fresh_1", f.ptr.SessionID())
}

func TestConverge_BackfillProvisionsWhenRoleIsNotOrchestrator(t *testing.T) {
	f := newFake()
	f.role = "" // no workspace role: no session is "using the Orchestrator role"
	f.candidate = "ses_plain"
	p := &fakeProvisioner{}
	s := New(f, p.provision, nil)

	out, err := s.Converge(context.Background(), ws)
	require.NoError(t, err)
	assert.Equal(t, OutcomeProvisioned, out)
	assert.Equal(t, "ses_fresh_1", f.ptr.SessionID())
}

func TestConverge_DesignatedPointerIsNeverReplaced(t *testing.T) {
	f := newFake()
	f.ptr = SessionPointer("ses_orch")
	p := &fakeProvisioner{}
	s := New(f, p.provision, func(context.Context, string, string) Verdict { return Present })

	for i := 0; i < 3; i++ {
		out, err := s.Converge(context.Background(), ws)
		require.NoError(t, err)
		assert.Equal(t, OutcomeNoop, out)
	}
	assert.Zero(t, p.calls)
	assert.Zero(t, f.casCalls)
}

// --- heal -------------------------------------------------------------------

func TestConverge_HealsOnDefinitiveLossOnly(t *testing.T) {
	f := newFake()
	f.ptr = SessionPointer("ses_orch")
	p := &fakeProvisioner{}
	verdict := Indeterminate
	s := New(f, p.provision, func(context.Context, string, string) Verdict { return verdict })
	s.ProbeEvery = 0

	out, err := s.Converge(context.Background(), ws)
	require.NoError(t, err)
	assert.Equal(t, OutcomeNoop, out, "an indeterminate probe never heals (NEG_HealOnIndeterminate's defense)")
	assert.Equal(t, "ses_orch", f.ptr.SessionID())
	assert.Zero(t, p.calls)

	verdict = Gone
	out, err = s.Converge(context.Background(), ws)
	require.NoError(t, err)
	assert.Equal(t, OutcomeHealing, out)
	assert.Equal(t, "ses_fresh_1", f.ptr.SessionID())
	assert.Equal(t, NoteHealed, f.note)
}

func TestConverge_HealsATombstonedPointer(t *testing.T) {
	f := newFake()
	f.ptr = SessionPointer("ses_orch")
	f.tombstoned["ses_orch"] = true
	p := &fakeProvisioner{}
	s := New(f, p.provision, nil)

	out, err := s.Converge(context.Background(), ws)
	require.NoError(t, err)
	assert.Equal(t, OutcomeHealing, out)
	assert.Equal(t, "ses_fresh_1", f.ptr.SessionID())
}

// --- designation ------------------------------------------------------------

func TestSet_MovesThePointerAndRefusesIneligible(t *testing.T) {
	f := newFake()
	f.ptr = SessionPointer("ses_a")
	f.known["ses_a"], f.known["ses_b"], f.known["ses_worker"] = true, true, true
	f.ineligible["ses_worker"] = ReasonBoard
	s := New(f, nil, nil)
	ctx := context.Background()

	require.NoError(t, s.Set(ctx, ws, "ses_b", ""))
	assert.Equal(t, "ses_b", f.ptr.SessionID())
	assert.Equal(t, NoteMoved, f.note)

	require.NoError(t, s.Set(ctx, ws, "ses_b", ""), "setting the current value is a no-op")

	err := s.Set(ctx, ws, "ses_worker", "")
	assert.Equal(t, "orchestrator_ineligible", codeOf(t, err))
	var oe *Error
	require.ErrorAs(t, err, &oe)
	assert.Equal(t, ReasonBoard, oe.Reason)
	assert.Equal(t, "ses_b", f.ptr.SessionID(), "a refused designation never moves the pointer (NEG_DesignateBoardSession's defense)")
}

func TestSet_ExpectedMismatchAndLostCASAre409Changed(t *testing.T) {
	f := newFake()
	f.ptr = SessionPointer("ses_a")
	f.known["ses_a"], f.known["ses_b"], f.known["ses_c"] = true, true, true
	s := New(f, nil, nil)
	ctx := context.Background()

	err := s.Set(ctx, ws, "ses_b", "ses_zzz")
	assert.Equal(t, "orchestrator_changed", codeOf(t, err))

	// A concurrent writer moves the pointer between the read and the CAS.
	f.beforeCAS = func() { f.ptr = SessionPointer("ses_c") }
	err = s.Set(ctx, ws, "ses_b", "")
	assert.Equal(t, "orchestrator_changed", codeOf(t, err))
	var oe *Error
	require.ErrorAs(t, err, &oe)
	assert.Equal(t, "ses_c", oe.Current)
	assert.Equal(t, "ses_c", f.ptr.SessionID())
}

// --- the guarded delete / archive --------------------------------------------

func TestGuardRemoval_NonOrchestratorNeedsNoDecision(t *testing.T) {
	f := newFake()
	f.ptr = SessionPointer("ses_orch")
	s := New(f, nil, nil)
	require.NoError(t, s.GuardRemoval(context.Background(), ws, "ses_other", Decision{}))
	assert.Zero(t, f.casCalls)
}

func TestGuardRemoval_OrchestratorWithoutDecisionIs409(t *testing.T) {
	f := newFake()
	f.ptr = SessionPointer("ses_orch")
	s := New(f, nil, nil)
	err := s.GuardRemoval(context.Background(), ws, "ses_orch", Decision{})
	assert.Equal(t, "orchestrator_delete_needs_decision", codeOf(t, err))
	assert.Equal(t, "ses_orch", f.ptr.SessionID(), "NEG_DeleteWithoutSuccessor's defense: the pointer never dangles")
}

func TestGuardRemoval_SuccessorMovesTheRoleFirst(t *testing.T) {
	f := newFake()
	f.ptr = SessionPointer("ses_orch")
	f.known["ses_orch"], f.known["ses_next"] = true, true
	s := New(f, nil, nil)

	require.NoError(t, s.GuardRemoval(context.Background(), ws, "ses_orch", Decision{Successor: "short-ses_next"}))
	assert.Equal(t, "ses_next", f.ptr.SessionID(), "a short-id successor resolves to the harness id")

	// The successor must be eligible and must not be the removed session.
	f.ptr = SessionPointer("ses_orch")
	f.known["ses_kid"] = true
	f.ineligible["ses_kid"] = ReasonChild
	err := s.GuardRemoval(context.Background(), ws, "ses_orch", Decision{Successor: "ses_kid"})
	assert.Equal(t, "orchestrator_ineligible", codeOf(t, err))
	err = s.GuardRemoval(context.Background(), ws, "ses_orch", Decision{Successor: "ses_orch"})
	assert.Equal(t, "orchestrator_ineligible", codeOf(t, err))
	err = s.GuardRemoval(context.Background(), ws, "ses_orch", Decision{Successor: "ses_unknown"})
	assert.Equal(t, "orchestrator_ineligible", codeOf(t, err))
	assert.Equal(t, "ses_orch", f.ptr.SessionID())
}

func TestGuardRemoval_ReplaceFreshProvisionsThenCASesBeforeTheRemoval(t *testing.T) {
	f := newFake()
	f.ptr = SessionPointer("ses_orch")
	p := &fakeProvisioner{}
	p.onCall = func() {
		assert.Equal(t, "ses_orch", f.ptr.SessionID(), "the old orchestrator is still designated while the new one is created")
	}
	s := New(f, p.provision, nil)

	require.NoError(t, s.GuardRemoval(context.Background(), ws, "ses_orch", Decision{ReplaceFresh: true}))
	assert.Equal(t, "ses_fresh_1", f.ptr.SessionID(), "create → CAS happen before the caller deletes (NEG_FreshDeletesFirst's defense)")
	assert.Equal(t, NoteReplaced, f.note)
}

func TestGuardRemoval_ReplaceFreshFailureRefusesTheRemoval(t *testing.T) {
	f := newFake()
	f.ptr = SessionPointer("ses_orch")
	p := &fakeProvisioner{err: errors.New("pod down")}
	s := New(f, p.provision, nil)

	err := s.GuardRemoval(context.Background(), ws, "ses_orch", Decision{ReplaceFresh: true})
	assert.Equal(t, "orchestrator_provision_failed", codeOf(t, err))
	assert.Equal(t, "ses_orch", f.ptr.SessionID(), "the old orchestrator stays")
}

// --- the cleanup guard ----------------------------------------------------------

func TestIsOrchestrator_MatchesIDAndShortIDAndFailsClosed(t *testing.T) {
	f := newFake()
	f.ptr = SessionPointer("ses_orch")
	f.known["ses_orch"] = true
	s := New(f, nil, nil)
	ctx := context.Background()

	assert.True(t, s.IsOrchestrator(ctx, ws, "ses_orch"))
	assert.True(t, s.IsOrchestrator(ctx, ws, "short-ses_orch"))
	assert.False(t, s.IsOrchestrator(ctx, ws, "ses_other"))

	f.ptr = PendingPointer
	assert.False(t, s.IsOrchestrator(ctx, ws, "ses_orch"))

	f.getErr = errors.New("db down")
	assert.True(t, s.IsOrchestrator(ctx, ws, "ses_other"), "an unreadable pointer protects every session this pass")

	f.getErr, f.missing = nil, true
	assert.False(t, s.IsOrchestrator(ctx, ws, "ses_orch"), "a deleted workspace protects nothing")

	var nilSvc *Service
	assert.False(t, nilSvc.IsOrchestrator(ctx, ws, "ses_orch"))
}

func (f *fakeBackend) ShortIDOf(context.Context, string, string) (string, error) { return "", nil }
