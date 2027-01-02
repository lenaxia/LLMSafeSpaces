// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstate_test

// deleted_session_test.go — pins the definitive not-found for a deleted
// session (tsk-remote-marigold-triumphs). On 9e2704ef, GetSnapshot for a
// deleted pi session answered IDLE: the record outlived the delete, so
// presence, the drain, the ghost cleanup and the UI kept treating the
// session as alive and idle. A delete now drops the record, presence
// publishes dead once, and GetSnapshot answers not_found (the contract
// opencode answers, #2703) — never a default IDLE.

import (
	"context"
	"errors"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/stretchr/testify/require"
)

func snapshotOf(t *testing.T, a *sessionstate.Authority, sid string) (*abiv1.SessionSnapshot, error) {
	t.Helper()
	res, err := a.GetSnapshot(context.Background(), connect.NewRequest(&abiv1.GetSnapshotRequest{SessionId: sid}))
	if err != nil {
		return nil, err
	}
	return res.Msg, nil
}

func requireNotFound(t *testing.T, err error, why string) {
	t.Helper()
	require.Error(t, err, why)
	var cerr *connect.Error
	require.True(t, errors.As(err, &cerr), "%s: want a connect error, got %v", why, err)
	require.Equal(t, connect.CodeNotFound, cerr.Code(), why)
}

func deleteSession(t *testing.T, a *sessionstate.Authority, sid string) error {
	t.Helper()
	_, err := a.Act(context.Background(), connect.NewRequest(&abiv1.ActionRequest{
		SessionId: sid,
		Action:    &abiv1.ActionRequest_DeleteSession{DeleteSession: &abiv1.DeleteSessionAction{}},
	}))
	return err
}

func TestGetSnapshot_DeletedSessionIsNotFound_IdleSessionStaysIdle(t *testing.T) {
	store := &mapStore{m: map[string]abiv1.SessionStatus{}}
	a := actionsAuthority(t, &recordingActor{}, allActions(), &recordingAdmitter{}, func(cfg *sessionstate.Config) {
		cfg.Store = store
	})
	live, gone := "pi-live-idle", "pi-552bfbd6"
	a.Ingest([]byte("idle " + live))
	a.Ingest([]byte("idle " + gone))

	snap, err := snapshotOf(t, a, gone)
	require.NoError(t, err)
	require.Equal(t, abiv1.SessionStatus_SESSION_STATUS_IDLE, snap.GetStatus(), "precondition: the session is idle before the delete")

	require.NoError(t, deleteSession(t, a, gone))

	_, err = snapshotOf(t, a, gone)
	requireNotFound(t, err, "a deleted session must answer not_found, never its last IDLE")

	snap, err = snapshotOf(t, a, live)
	require.NoError(t, err)
	require.Equal(t, abiv1.SessionStatus_SESSION_STATUS_IDLE, snap.GetStatus(), "an existing idle session still answers IDLE")

	// Nothing brings the deleted record back: a late harness event, a
	// delivery registration, or a reseed whose store read still lists it.
	a.Ingest([]byte("idle " + gone))
	a.Ingest([]byte("busy " + gone))
	a.RegisterDeliverySession(gone)
	store.m[gone] = abiv1.SessionStatus_SESSION_STATUS_IDLE
	store.m[live] = abiv1.SessionStatus_SESSION_STATUS_IDLE
	require.NoError(t, a.Reseed(context.Background(), sessionstate.ReseedReasonStallWake))
	_, err = snapshotOf(t, a, gone)
	requireNotFound(t, err, "a late event, delivery registration or reseed must not resurrect a deleted session")
	require.NotContains(t, a.State().Sessions, gone, "the deleted session must leave the projection")
}

func TestGetSnapshot_UnknownSessionIsNotFound(t *testing.T) {
	a := actionsAuthority(t, &recordingActor{}, allActions(), &recordingAdmitter{})
	_, err := snapshotOf(t, a, "never-existed")
	requireNotFound(t, err, "an id the authority never held must answer not_found")
}

// notFoundDeleteActor answers the harness's definitive not-found for
// every delete (the session was already gone harness-side).
type notFoundDeleteActor struct{ recordingActor }

func (n *notFoundDeleteActor) Act(ctx context.Context, sessionID string, req *abiv1.ActionRequest) (*abiv1.ActionResult, error) {
	if req.GetDeleteSession() != nil {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("session not found"))
	}
	return n.recordingActor.Act(ctx, sessionID, req)
}

func TestGetSnapshot_DeleteAnsweredNotFoundDropsRecord(t *testing.T) {
	a := actionsAuthority(t, &notFoundDeleteActor{}, allActions(), &recordingAdmitter{})
	sid := "pi-ghost"
	a.Ingest([]byte("idle " + sid))
	err := deleteSession(t, a, sid)
	requireNotFound(t, err, "the harness's not-found passes through to the caller")
	_, err = snapshotOf(t, a, sid)
	requireNotFound(t, err, "a delete the harness answered not_found for is definitive: the record goes")
}

func TestGetSnapshot_DeleteFailureKeepsRecord(t *testing.T) {
	failing := &failingDeleteActor{}
	a := actionsAuthority(t, failing, allActions(), &recordingAdmitter{})
	sid := "pi-still-here"
	a.Ingest([]byte("idle " + sid))
	require.Error(t, deleteSession(t, a, sid))
	snap, err := snapshotOf(t, a, sid)
	require.NoError(t, err, "an indeterminate delete failure is not a verdict: the record stays")
	require.Equal(t, abiv1.SessionStatus_SESSION_STATUS_IDLE, snap.GetStatus())
}

type failingDeleteActor struct{ recordingActor }

func (f *failingDeleteActor) Act(ctx context.Context, sessionID string, req *abiv1.ActionRequest) (*abiv1.ActionResult, error) {
	if req.GetDeleteSession() != nil {
		return nil, connect.NewError(connect.CodeUnavailable, errors.New("harness down"))
	}
	return f.recordingActor.Act(ctx, sessionID, req)
}

// Presence drops the row: the delete publishes dead exactly once and the
// row leaves the presence projection.
func TestPresence_DeletedSessionPublishesDeadOnce(t *testing.T) {
	h := newPresenceHarness(t, func(cfg *sessionstate.Config) {
		cfg.Actor = &recordingActor{}
		cfg.Capabilities = &abiv1.CapabilityReport{SupportedActions: allActions()}
	})
	sid := "pi-presence-del"
	h.store.setSeed(sid, sessionstate.SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	h.a.IngestForTest(presenceStatusEvent(sid, abiv1.SessionStatus_SESSION_STATUS_IDLE))
	h.presencePass()
	_, ok := rowOfSession(h.a.PresenceSnapshot(), sid)
	require.True(t, ok, "precondition: the idle session has a presence row")

	require.NoError(t, deleteSession(t, h.a, sid))
	h.presencePass()
	h.advance(100 * time.Millisecond)
	h.presencePass()

	dead := 0
	var last sessionstate.PresenceState
	for _, r := range h.sink.rowsOf(sid) {
		if r.State == sessionstate.PresenceStateDead {
			dead++
		}
		last = r.State
	}
	require.Equal(t, 1, dead, "the delete publishes dead exactly once")
	require.Equal(t, sessionstate.PresenceStateDead, last, "the last published state is dead, never idle")
	_, ok = rowOfSession(h.a.PresenceSnapshot(), sid)
	require.False(t, ok, "the deleted session's presence row is dropped")
}
