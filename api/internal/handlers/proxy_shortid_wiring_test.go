// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// shortIDSeamIndex is a SessionIndexService fake for the registration
// seam's wiring pins: Register RECORDS the call (the wiring is the
// assertion) and returns a stable minted-looking id per session.
type shortIDSeamIndex struct {
	mu         sync.Mutex
	registered []string
	births     []string
	minted     map[string]string
	counts     map[string]int
}

func (s *shortIDSeamIndex) CountTopLevelSessions(_ context.Context, _ string) (int, error) {
	return 0, nil
}

func newShortIDSeamIndex() *shortIDSeamIndex {
	return &shortIDSeamIndex{minted: map[string]string{}, counts: map[string]int{}}
}

// Observe models the registry's update-only phrase read over rows that
// exist (the backfill fixture's rows): the phrase, filling a NULL one.
func (s *shortIDSeamIndex) Observe(_ context.Context, _, sessionID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.registered = append(s.registered, sessionID)
	if id, ok := s.minted[sessionID]; ok {
		return id
	}
	id := "oc-" + ("00000000" + sessionID)[len(sessionID):]
	if len(id) > 11 {
		id = id[:11]
	}
	s.minted[sessionID] = id
	return id
}

// Create / Reap: the ID1 registry seams. Create is recorded separately
// (births), so a pin can assert an observation path never births.
func (s *shortIDSeamIndex) Create(ctx context.Context, workspaceID, sessionID string, _ types.SessionBirth) (string, error) {
	s.mu.Lock()
	s.births = append(s.births, sessionID)
	s.mu.Unlock()
	return s.Observe(ctx, workspaceID, sessionID), nil
}
func (s *shortIDSeamIndex) Reap(ctx context.Context, workspaceID, sessionID string) error {
	return s.DeleteSession(ctx, workspaceID, sessionID)
}

// ResolveShortID: the #1817 piece-3 read-only seam — returns a minted id
// if present (LRU-hit shape), else "" (no mint).
func (s *shortIDSeamIndex) ResolveShortID(_ string, sessionID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.minted[sessionID]
}

func (s *shortIDSeamIndex) registerCalls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.registered...)
}

func (s *shortIDSeamIndex) RecordMessage(_, _, _ string, _ time.Time) {}
func (s *shortIDSeamIndex) ListByWorkspace(_ context.Context, _ string) ([]types.SessionListItem, error) {
	return nil, nil
}
func (s *shortIDSeamIndex) DeleteByWorkspace(_ context.Context, _ string) error { return nil }
func (s *shortIDSeamIndex) TombstoneSession(ctx context.Context, workspaceID, sessionID string) error {
	return s.DeleteSession(ctx, workspaceID, sessionID)
}
func (s *shortIDSeamIndex) CleanTombstoned(_ context.Context, _ string) (int64, error) { return 0, nil }
func (s *shortIDSeamIndex) DeleteSession(_ context.Context, _, _ string) error         { return nil }
func (s *shortIDSeamIndex) UpsertTitle(_ context.Context, _, _, _ string) error        { return nil }
func (s *shortIDSeamIndex) RebuildMessageCount(_ context.Context, _, sessionID string, count int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.counts[sessionID] = count
	return nil
}
func (s *shortIDSeamIndex) UpsertParent(_ context.Context, _, _, _ string) error { return nil }
func (s *shortIDSeamIndex) UpsertContextUsed(_ context.Context, _, _ string, _ int64) error {
	return nil
}
func (s *shortIDSeamIndex) UpdateLastSeen(_ context.Context, _, _ string) error      { return nil }
func (s *shortIDSeamIndex) SetArchived(_ context.Context, _, _ string, _ bool) error { return nil }
func (s *shortIDSeamIndex) IsArchived(_ context.Context, _, _ string) (bool, error) {
	return false, nil
}
func (s *shortIDSeamIndex) Start() error { return nil }
func (s *shortIDSeamIndex) Stop() error  { return nil }

// TestBackfillShortIDs_MintsNullRowsWithinBudget pins the convergence
// sweep's short-id half: NULL rows are registered, already-registered
// rows are untouched, and the per-pass budget bounds the mint count
// (design 0066 §4.2; review r1 missing test 2).
func TestBackfillShortIDs_MintsNullRowsWithinBudget(t *testing.T) {
	h := newProxyHandlerForAdapterTest(t)
	si := newShortIDSeamIndex()
	h.sessionIndex = si

	rows := make([]types.SessionListItem, 0, shortIDBackfillBudget+5)
	for i := 0; i < shortIDBackfillBudget+5; i++ {
		rows = append(rows, types.SessionListItem{ID: "ses_null_" + string(rune('a'+i))})
	}
	// Two rows already carry a short id — must not be re-registered.
	rows[0].ShortID = "oc-aaaaaaaa"
	rows[1].ShortID = "oc-bbbbbbbb"

	h.backfillShortIDs(context.Background(), "ws-1", rows)

	calls := si.registerCalls()
	require.Len(t, calls, shortIDBackfillBudget, "the per-pass budget must bound the mint count")
	assert.NotContains(t, calls, rows[0].ID, "already-short-id'd rows are skipped")
}

// TestRebuildMessageCounts_IsUpdateOnly is the ID1 pin for the
// MESSAGE-COUNT shape: a drifted count is an update-only observation —
// it neither births (Create) nor registers (Observe) before the write.
func TestRebuildMessageCounts_IsUpdateOnly(t *testing.T) {
	h := newProxyHandlerForAdapterTest(t)
	si := newShortIDSeamIndex()
	h.sessionIndex = si
	h.adapter = &mockAdapter{
		countMessagesFn: func(_ context.Context, _, _, _ string) (int, error) {
			return 7, nil // drifted from the indexed 1
		},
	}

	rows := []types.SessionListItem{{ID: "ses_cnt_1", InternalID: "ses_cnt_1", MessageCount: 1}}
	h.rebuildMessageCounts(context.Background(), "ws-1", rows, map[string]bool{"ses_cnt_1": true})

	assert.Empty(t, si.registerCalls(), "the count rebuild needs no identity read")
	assert.Empty(t, si.births, "the count rebuild never births a row")
	assert.Equal(t, 7, si.counts["ses_cnt_1"], "the count rebuild itself still ran")
}
