// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_session_live_source_test.go — the chain reconcile's live-process
// adapter pins (resume_reconcile.go's SessionLiveSource, the 2026-12-15
// dispatch-starvation fix):
//
//   - the ACTIVE-set mapping: the wsstate ACTIVE set IS the live answer
//     (admission + TTL + the boot-epoch converge pass — a refresh-killed
//     session's stale entry is cleared by evidence, never vouched);
//   - the DARK leg: a Ping failure (Redis outage) answers an ERROR, never
//     an empty set — an outage must not read fleet-wide "no session is
//     alive" or the reconcile would mass-depose live claims (the
//     suspend-source honesty rule's mirror);
//   - the unwired leg: a nil store accessor answers dark too (the arm's
//     nil-seam inert contract sits upstream).
//
// The fake embeds wsstate.Store so the adapter's two consults (Ping +
// GetActiveSessions) are the only reachable surface.
import (
	"context"
	"errors"
	"testing"

	"github.com/lenaxia/llmsafespaces/api/internal/services/wsstate"
)

type fakeLiveStore struct {
	wsstate.Store // embedded: only Ping/GetActiveSessions are consulted
	pingErr       error
	active        map[string][]string
}

func (f *fakeLiveStore) Ping(_ context.Context) error { return f.pingErr }

func (f *fakeLiveStore) GetActiveSessions(_ context.Context, workspaceID string) []string {
	return f.active[workspaceID]
}

func TestBoardSessionLiveSource_ActiveSetMapping(t *testing.T) {
	st := &fakeLiveStore{active: map[string][]string{
		"ws-live": {"sess-a", "sess-b"},
		"ws-dead": {}, // the refresh killed every session: the set is empty — the honest answer
	}}
	src := newBoardSessionLiveSource(func() wsstate.Store { return st })

	live, err := src.LiveSessions(context.Background(), "ws-live")
	if err != nil {
		t.Fatalf("healthy store must not answer dark: %v", err)
	}
	if !live["sess-a"] || !live["sess-b"] {
		t.Fatalf("active set mapping lost sessions: %v", live)
	}

	live, err = src.LiveSessions(context.Background(), "ws-dead")
	if err != nil {
		t.Fatalf("healthy store must not answer dark: %v", err)
	}
	if len(live) != 0 {
		t.Fatalf("an empty ACTIVE set is the honest empty answer, got %v", live)
	}
}

func TestBoardSessionLiveSource_DarkLegOnError(t *testing.T) {
	st := &fakeLiveStore{pingErr: errors.New("redis: connection refused"),
		active: map[string][]string{"ws-a": {"sess-a"}}}
	src := newBoardSessionLiveSource(func() wsstate.Store { return st })

	live, err := src.LiveSessions(context.Background(), "ws-a")
	if err == nil {
		t.Fatalf("a Ping failure MUST answer dark (an outage must never read fleet-wide 'no session is alive'), got %v", live)
	}
	if live != nil {
		t.Fatalf("a dark leg carries no answer the arm could reap on, got %v", live)
	}
}

func TestBoardSessionLiveSource_UnwiredLegIsDark(t *testing.T) {
	// No accessor at all.
	src := newBoardSessionLiveSource(nil)
	if _, err := src.LiveSessions(context.Background(), "ws-a"); err == nil {
		t.Fatal("an unwired leg is dark, never an empty set")
	}
	// An accessor that answers nil (pre-Start wiring).
	srcNil := newBoardSessionLiveSource(func() wsstate.Store { return nil })
	if _, err := srcNil.LiveSessions(context.Background(), "ws-a"); err == nil {
		t.Fatal("a nil store is dark, never an empty set")
	}
}
