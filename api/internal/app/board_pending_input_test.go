// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

import (
	"context"
	"errors"
	"testing"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/board"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// board_pending_input_test.go — #2127 production-source pins: the
// PendingInputSource the board reconciler's pendingCoupling consults is
// the harness's LIVE ask registry read through the same adapter the
// REST question/permission lists ride, PHRASE-resolved the same way
// every board worker comms seam resolves (the #1959c discipline), and
// scoped to the row's workspace. Its answers compose the automatic
// user-wait the row surfaces in board_health waiting[].

// pendingListerAdapter is the adapter fake for the source: only
// ListPending is exercised (the null-embed makes every other method a
// panic — the #1959c wiring-test discipline).
type pendingListerAdapter struct {
	agent.Adapter
	pending []session.InputRequest
	err     error
	calls   int
}

func (a *pendingListerAdapter) ListPending(_ context.Context, _, _ string, _ string) ([]session.InputRequest, error) {
	a.calls++
	return a.pending, a.err
}

func TestBoardPendingInputSource_PhraseResolvedAndKindCounted(t *testing.T) {
	adapter := &pendingListerAdapter{pending: []session.InputRequest{
		{ID: "per_1", SessionID: "ses_worker", Kind: session.InputPermission, Permission: "bash"},
		{ID: "que_1", SessionID: "ses_worker", Kind: session.InputQuestion},
		{ID: "per_other", SessionID: "ses_other", Kind: session.InputPermission},
	}}
	lookup := func(_ context.Context, workspaceID, phrase string) (string, error) {
		if workspaceID != "ws-1" {
			t.Fatalf("lookup scoped to the row's workspace, got %q", workspaceID)
		}
		if phrase != "pallid-geyser-exhales" {
			t.Fatalf("phrase passed verbatim (normalized), got %q", phrase)
		}
		return "ses_worker", nil
	}
	src := newBoardPendingInputSource(adapter, lookup)

	st, err := src.PendingInput(context.Background(), "ws-1", "Pallid-Geyser-Exhales")
	if err != nil {
		t.Fatalf("PendingInput: %v", err)
	}
	if !st.HasPendingInput {
		t.Fatalf("worker ask reported absent: %+v", st)
	}
	if st.PendingPermissions != 1 || st.PendingQuestions != 1 {
		t.Fatalf("kind counts wrong (other sessions' asks must not leak): %+v", st)
	}
	if adapter.calls != 1 {
		t.Fatalf("one registry read per consult, got %d", adapter.calls)
	}
}

func TestBoardPendingInputSource_RawRefSkipsLookup(t *testing.T) {
	adapter := &pendingListerAdapter{pending: []session.InputRequest{
		{ID: "per_2", SessionID: "ses_raw", Kind: session.InputPermission},
	}}
	lookup := func(_ context.Context, _, _ string) (string, error) {
		t.Fatal("a raw assignee must not consult the phrase registry")
		return "", nil
	}
	src := newBoardPendingInputSource(adapter, lookup)

	st, err := src.PendingInput(context.Background(), "ws-1", "ses_raw")
	if err != nil {
		t.Fatalf("PendingInput: %v", err)
	}
	if !st.HasPendingInput || st.PendingPermissions != 1 {
		t.Fatalf("raw-ref consult wrong: %+v", st)
	}
}

func TestBoardPendingInputSource_UnresolvablePhraseIsEmptyNoError(t *testing.T) {
	adapter := &pendingListerAdapter{}
	lookup := func(_ context.Context, _, _ string) (string, error) { return "", nil }
	src := newBoardPendingInputSource(adapter, lookup)

	// A reaped/archived assignee holds no ask: the answer is a clean
	// empty (the coupling's resume arm clears a stale flag on it), never
	// an error that would pin the flag forever.
	st, err := src.PendingInput(context.Background(), "ws-1", "gone-phrase-wanders")
	if err != nil {
		t.Fatalf("unresolvable phrase must be a clean miss, got %v", err)
	}
	if st.HasPendingInput {
		t.Fatalf("no session, no pending: %+v", st)
	}
}

func TestBoardPendingInputSource_RegistryErrorPropagates(t *testing.T) {
	adapter := &pendingListerAdapter{err: errors.New("pod unreachable")}
	src := newBoardPendingInputSource(adapter, func(_ context.Context, _, _ string) (string, error) { return "ses_worker", nil })

	// A registry-read failure propagates: the coupling treats an error
	// as unknown (skips BOTH arms — never an authoritative empty that
	// would un-flag a genuinely-waiting row).
	if _, err := src.PendingInput(context.Background(), "ws-1", "pallid-geyser-exhales"); err == nil {
		t.Fatal("adapter failure must surface as an error, never as empty")
	}
}

func TestBoardPendingInputSource_NoMatchingAskIsEmpty(t *testing.T) {
	adapter := &pendingListerAdapter{pending: []session.InputRequest{
		{ID: "per_other", SessionID: "ses_other", Kind: session.InputPermission},
	}}
	src := newBoardPendingInputSource(adapter, func(_ context.Context, _, _ string) (string, error) { return "ses_worker", nil })

	st, err := src.PendingInput(context.Background(), "ws-1", "pallid-geyser-exhales")
	if err != nil {
		t.Fatalf("PendingInput: %v", err)
	}
	if st.HasPendingInput || st.PendingPermissions != 0 || st.PendingQuestions != 0 {
		t.Fatalf("another session's ask leaked into the answer: %+v", st)
	}
}

// TestBoardPendingInputSource_SatisfiesTheSeam: compile-level — the
// production source is a board.PendingInputSource (the reconciler
// consumes the interface, the app wires the closure).
var _ board.PendingInputSource = board.NewAdapterPendingInputSource(nil, nil) // the compile-level pin: the constructor answers the interface
