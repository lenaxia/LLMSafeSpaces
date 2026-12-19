// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_session_hung_wake_test.go — the D6 wake adapter's mapping pins
// (the review round 0's correctness finding): the handlers-side seam's
// outcome translation must be the HONEST log line's contract —
// Published ⇔ the store's publish truth, never a resolve-only truth.
// The store's SQL behaviors (claim resolution, the window dedup, the
// no-claim no-op) are the BoardSuite's (pkg/board/session_hung_
// integration_test.go); these pins own the ADAPTER.

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/handlers"
	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// fakeSessionHungRecorder is the store seam fake.
type fakeSessionHungRecorder struct {
	calls     int
	workspace string
	in        board.SessionHungIn
	out       board.SessionHungOutcome
	err       error
}

func (f *fakeSessionHungRecorder) RecordSessionHung(_ context.Context, workspaceID string, in board.SessionHungIn) (board.SessionHungOutcome, error) {
	f.calls++
	f.workspace = workspaceID
	f.in = in
	return f.out, f.err
}

// TestSessionHungWaker_MapsPublishTruth: Published ⇔ the store's Acted —
// the DEDUP re-record (Acted=false, identity still resolved) must NOT
// surface as Published=true, or the handler logs "manager wake
// published" for a wake that landed nowhere (the cross-replica path is
// real: per-replica sweep cooldowns are in-memory, the window bucket is
// shared). RED against the round-0 mapping (Acted=true on the dedup
// arm): the reviewer's finding.
func TestSessionHungWaker_MapsPublishTruth(t *testing.T) {
	t.Run("a published wake rides its story identity", func(t *testing.T) {
		fake := &fakeSessionHungRecorder{out: board.SessionHungOutcome{
			Acted: true, TaskID: "task-uuid", ShortID: "tsk-amber-falcon-glides", ProjectID: "prj-uuid",
		}}
		out, err := newSessionHungWaker(fake).WakeSessionHung(context.Background(), "ws-1", handlers.SessionHungWake{
			SessionID: "ses-x", OldestBusySeconds: 7354, LastProgressSeconds: 7388,
		})
		require.NoError(t, err)
		assert.True(t, out.Published)
		assert.Equal(t, "tsk-amber-falcon-glides", out.StoryShortID, "the wake names the story")
		assert.Equal(t, "ses-x", fake.in.SessionID, "the session identity rides the store input")
		assert.Equal(t, 7354, fake.in.OldestBusySeconds, "the hang metrics ride the store input")
		assert.Equal(t, "ws-1", fake.workspace)
	})

	t.Run("a dedup re-record is NOT published (the lying-log guard)", func(t *testing.T) {
		fake := &fakeSessionHungRecorder{out: board.SessionHungOutcome{
			Acted: false, TaskID: "task-uuid", ShortID: "tsk-amber-falcon-glides", ProjectID: "prj-uuid",
		}}
		out, err := newSessionHungWaker(fake).WakeSessionHung(context.Background(), "ws-1", handlers.SessionHungWake{
			SessionID: "ses-x", OldestBusySeconds: 7354,
		})
		require.NoError(t, err)
		assert.False(t, out.Published, "a dedup re-record published nothing — the handler must not log 'published'")
		assert.Equal(t, "tsk-amber-falcon-glides", out.StoryShortID, "the identity resolved either way")
	})

	t.Run("a no-claim session is not published either", func(t *testing.T) {
		fake := &fakeSessionHungRecorder{out: board.SessionHungOutcome{}}
		out, err := newSessionHungWaker(fake).WakeSessionHung(context.Background(), "ws-1", handlers.SessionHungWake{SessionID: "ses-x"})
		require.NoError(t, err)
		assert.False(t, out.Published)
		assert.Empty(t, out.StoryShortID)
	})

	t.Run("a store failure surfaces verbatim (the handler degrades to the notify-only log)", func(t *testing.T) {
		fake := &fakeSessionHungRecorder{err: errors.New("db down")}
		_, err := newSessionHungWaker(fake).WakeSessionHung(context.Background(), "ws-1", handlers.SessionHungWake{SessionID: "ses-x"})
		require.Error(t, err)
	})
}
