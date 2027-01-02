// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionindex

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/mocks"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// orphanDB is a database service that also implements the S5 orphan store.
type orphanDB struct {
	mocks.MockDatabaseService
	calls []string
}

func (o *orphanDB) ListSessionOrphanState(_ context.Context, ws string) (map[string]types.SessionOrphanState, error) {
	o.calls = append(o.calls, "state:"+ws)
	return map[string]types.SessionOrphanState{"ses_a": {Confirmations: 1}}, nil
}

func (o *orphanDB) RecordSessionOrphanConfirmation(_ context.Context, ws, sid string, threshold int) (bool, error) {
	o.calls = append(o.calls, "record:"+ws+"/"+sid)
	return threshold == 1, nil
}

func (o *orphanDB) ClearSessionOrphan(_ context.Context, ws, sid string) error {
	o.calls = append(o.calls, "clear:"+ws+"/"+sid)
	return nil
}

func (o *orphanDB) ListOrphanedSessions(_ context.Context, ws string) ([]types.SessionListItem, error) {
	o.calls = append(o.calls, "list:"+ws)
	now := time.Now()
	return []types.SessionListItem{{ID: "ses_a", InternalID: "ses_a", OrphanedAt: &now}}, nil
}

func TestOrphanStore_Delegates(t *testing.T) {
	db := &orphanDB{}
	svc := New(db, nil)
	ctx := context.Background()

	st, err := svc.ListSessionOrphanState(ctx, "ws-1")
	require.NoError(t, err)
	assert.Equal(t, 1, st["ses_a"].Confirmations)
	orphaned, err := svc.RecordSessionOrphanConfirmation(ctx, "ws-1", "ses_a", 1)
	require.NoError(t, err)
	assert.True(t, orphaned)
	require.NoError(t, svc.ClearSessionOrphan(ctx, "ws-1", "ses_a"))
	rows, err := svc.ListOrphanedSessions(ctx, "ws-1")
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, []string{"state:ws-1", "record:ws-1/ses_a", "clear:ws-1/ses_a", "list:ws-1"}, db.calls)
}

func TestOrphanStore_UnavailableWithoutBackingStore(t *testing.T) {
	svc := New(&mocks.MockDatabaseService{}, nil)
	ctx := context.Background()
	_, err := svc.ListSessionOrphanState(ctx, "ws-1")
	require.ErrorIs(t, err, ErrOrphanStoreUnavailable)
	_, err = svc.RecordSessionOrphanConfirmation(ctx, "ws-1", "s", 2)
	require.ErrorIs(t, err, ErrOrphanStoreUnavailable)
	require.ErrorIs(t, svc.ClearSessionOrphan(ctx, "ws-1", "s"), ErrOrphanStoreUnavailable)
	_, err = svc.ListOrphanedSessions(ctx, "ws-1")
	require.ErrorIs(t, err, ErrOrphanStoreUnavailable)
}
