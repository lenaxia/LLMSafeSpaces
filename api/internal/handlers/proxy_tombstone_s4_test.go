// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// Session anti-entropy S4: the delete-effects tail's durable tombstone,
// driven through the REAL sessionindex.Service (mock DB below it).
//   - the register LRU is evicted on delete: a same-replica Register
//     after the delete reaches the DB (where the tombstone refuses it)
//     instead of answering the cached phrase with no row behind it;
//   - the `deleted` clear stays phrase-keyed: the phrase is captured
//     before the eviction;
//   - a tombstone fault is returned and no `deleted` clear is published.

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/mocks"
	"github.com/lenaxia/llmsafespaces/api/internal/services/eventbroker"
	"github.com/lenaxia/llmsafespaces/api/internal/services/sessionindex"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

func newS4Handler(t *testing.T, db *mocks.MockDatabaseService) (*ProxyHandler, *sessionindex.Service, *eventbroker.Subscriber) {
	t.Helper()
	env := newTestEnvWithBackend(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	idx := sessionindex.New(db, nil)
	env.handler.SetSessionIndex(idx)
	broker := eventbroker.NewUserEventBroker()
	env.handler.SetUserBrokerForTest(broker)
	sub, err := broker.SubscribeWorkspace("ws-1")
	require.NoError(t, err)
	t.Cleanup(func() { broker.UnsubscribeWorkspace("ws-1", sub) })
	return env.handler, idx, sub
}

func TestS4_PropagateSessionDeleted_EvictsLRUAndKeepsPhraseKeyedClear(t *testing.T) {
	const harnessID, phrase = "ses_s4_lru", "quiet-heron-sings"
	db := &mocks.MockDatabaseService{}
	db.On("EnsureSessionRegistered", mock.Anything, "ws-1", harnessID, mock.Anything).Return(phrase, nil).Once()
	db.On("ListSessionIndex", mock.Anything, "ws-1").Return([]types.SessionListItem{{InternalID: harnessID, ID: phrase, ShortID: phrase}}, nil)
	db.On("TombstoneSessionTree", mock.Anything, "ws-1", harnessID).Return([]string{harnessID}, nil)
	h, idx, sub := newS4Handler(t, db)

	created, err := idx.Create(context.Background(), "ws-1", harnessID, types.SessionBirth{Evidence: types.SessionEvidenceCreated, Harness: "opencode"})
	require.NoError(t, err)
	require.Equal(t, phrase, created)
	require.Equal(t, phrase, idx.ResolveShortID("ws-1", harnessID), "pre-state: the LRU holds the phrase")

	require.NoError(t, h.PropagateSessionDeleted(context.Background(), "ws-1", harnessID))

	select {
	case evt := <-sub.Ch:
		assert.Equal(t, "deleted", evt.Status)
		assert.Equal(t, phrase, evt.SessionID, "the clear is phrase-keyed although the LRU was evicted")
	case <-time.After(3 * time.Second):
		t.Fatal("no deleted clear published")
	}

	assert.Empty(t, idx.ResolveShortID("ws-1", harnessID), "the register LRU was evicted on delete")
	// The next Create reaches the DB, where the durable tombstone
	// refuses it: no phrase, no false success.
	db.On("EnsureSessionRegistered", mock.Anything, "ws-1", harnessID, mock.Anything).Return("", types.ErrSessionTombstoned).Once()
	again, err := idx.Create(context.Background(), "ws-1", harnessID, types.SessionBirth{Evidence: types.SessionEvidenceCreated, Harness: "opencode"})
	assert.ErrorIs(t, err, types.ErrSessionTombstoned)
	assert.Empty(t, again)
	db.AssertNumberOfCalls(t, "EnsureSessionRegistered", 2)
}

func TestS4_PropagateSessionDeleted_TombstoneFaultIsReturned(t *testing.T) {
	const harnessID = "ses_s4_fault"
	db := &mocks.MockDatabaseService{}
	db.On("ListSessionIndex", mock.Anything, "ws-1").Return([]types.SessionListItem{}, nil)
	fault := errors.New("connection reset by peer")
	db.On("TombstoneSessionTree", mock.Anything, "ws-1", harnessID).Return(nil, fault)
	h, _, sub := newS4Handler(t, db)

	err := h.PropagateSessionDeleted(context.Background(), "ws-1", harnessID)
	require.ErrorIs(t, err, fault, "the effects-tail DB fault reaches the caller")

	select {
	case evt := <-sub.Ch:
		t.Fatalf("a failed delete must not broadcast %q", evt.Status)
	case <-time.After(200 * time.Millisecond):
	}
}
