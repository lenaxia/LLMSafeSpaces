// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package database

import (
	"context"
	"database/sql/driver"
	"errors"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// Session anti-entropy ID1: the six session_index observation legs are
// UPDATE-ONLY. Before ID1 each was an INSERT … ON CONFLICT DO UPDATE
// carrying a minted phrase (#1850), so any observation of an id with no
// row — a stale /seen URL, a foreign-harness id, a late event for a
// session whose row a reap removed — birthed a row (01-root-cause.md N4,
// the 55 hex rows' birth class). Now the only row birth is
// EnsureSessionRegistered behind the registry's Create; an observation of
// an unknown id writes nothing and answers ErrSessionUnknown, and of a
// tombstoned id ErrSessionTombstoned. These pins fail red against the
// pre-ID1 INSERT legs.

const observeMissQuery = `SELECT EXISTS (SELECT 1 FROM session_tombstones WHERE workspace_id = $1 AND session_id = $2),`

type observePin struct {
	name  string
	set   string // the UPDATE's SET prefix
	exec  func(s *Service) error
	binds func(ws, ses string) []driver.Value
}

func observePins() []observePin {
	at := time.Unix(1770000000, 0).UTC()
	return []observePin{
		{"UpsertSessionMessage", "UPDATE session_index SET last_message_at = $3,",
			func(s *Service) error { return s.UpsertSessionMessage(context.Background(), regWS, regLiveID, at) },
			func(ws, ses string) []driver.Value { return []driver.Value{ws, ses, at} }},
		{"UpsertSessionTitle", "UPDATE session_index SET title = $3",
			func(s *Service) error { return s.UpsertSessionTitle(context.Background(), regWS, regLiveID, "title") },
			func(ws, ses string) []driver.Value { return []driver.Value{ws, ses, "title"} }},
		{"UpsertSessionContextUsed", "UPDATE session_index SET context_used = $3",
			func(s *Service) error {
				return s.UpsertSessionContextUsed(context.Background(), regWS, regLiveID, 1234)
			},
			func(ws, ses string) []driver.Value { return []driver.Value{ws, ses, int64(1234)} }},
		{"UpsertSessionMessageCount", "UPDATE session_index SET message_count = $3",
			func(s *Service) error { return s.UpsertSessionMessageCount(context.Background(), regWS, regLiveID, 7) },
			func(ws, ses string) []driver.Value { return []driver.Value{ws, ses, 7} }},
		{"UpsertSessionParent", "UPDATE session_index SET parent_session_id = $3",
			func(s *Service) error {
				return s.UpsertSessionParent(context.Background(), regWS, regLiveID, "ses_parent")
			},
			func(ws, ses string) []driver.Value { return []driver.Value{ws, ses, "ses_parent"} }},
		{"UpdateSessionLastSeen", "UPDATE session_index SET last_seen_at = NOW()",
			func(s *Service) error { return s.UpdateSessionLastSeen(context.Background(), regWS, regLiveID) },
			func(ws, ses string) []driver.Value { return []driver.Value{ws, ses} }},
	}
}

// TestObserveLegs_ExistingRowIsAGatedUpdate: an observation of an
// existing row is one UPDATE, tombstone-gated in the same statement, and
// binds no phrase (no mint).
func TestObserveLegs_ExistingRowIsAGatedUpdate(t *testing.T) {
	for _, pin := range observePins() {
		t.Run(pin.name, func(t *testing.T) {
			s, mock, done := setupMockDB(t)
			defer done()
			mock.ExpectExec(regexp.QuoteMeta(pin.set) + `(.|\n)*` + regexp.QuoteMeta(sessionTombstoneGate)).
				WithArgs(pin.binds(regWS, regLiveID)...).
				WillReturnResult(sqlmock.NewResult(0, 1))

			require.NoError(t, pin.exec(s))
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

// TestObserveLegs_UnknownIdWritesNothing: no row and no tombstone — the
// UPDATE touches nothing, no INSERT follows, and the leg answers
// ErrSessionUnknown (the registry queues the id for its adopter).
func TestObserveLegs_UnknownIdWritesNothing(t *testing.T) {
	for _, pin := range observePins() {
		t.Run(pin.name, func(t *testing.T) {
			s, mock, done := setupMockDB(t)
			defer done()
			mock.ExpectExec(regexp.QuoteMeta(pin.set)).
				WithArgs(pin.binds(regWS, regLiveID)...).
				WillReturnResult(sqlmock.NewResult(0, 0))
			mock.ExpectQuery(regexp.QuoteMeta(observeMissQuery)).
				WithArgs(regWS, regLiveID).
				WillReturnRows(sqlmock.NewRows([]string{"t", "e"}).AddRow(false, false))

			assert.ErrorIs(t, pin.exec(s), types.ErrSessionUnknown)
			require.NoError(t, mock.ExpectationsWereMet(), "no INSERT may follow the refused observation")
		})
	}
}

// TestObserveLegs_TombstonedIdAnswersTombstoned: the gate refused the
// write of a deleted session.
func TestObserveLegs_TombstonedIdAnswersTombstoned(t *testing.T) {
	for _, pin := range observePins() {
		t.Run(pin.name, func(t *testing.T) {
			s, mock, done := setupMockDB(t)
			defer done()
			mock.ExpectExec(regexp.QuoteMeta(pin.set)).
				WithArgs(pin.binds(regWS, regLiveID)...).
				WillReturnResult(sqlmock.NewResult(0, 0))
			mock.ExpectQuery(regexp.QuoteMeta(observeMissQuery)).
				WithArgs(regWS, regLiveID).
				WillReturnRows(sqlmock.NewRows([]string{"t", "e"}).AddRow(true, false))

			assert.ErrorIs(t, pin.exec(s), types.ErrSessionTombstoned)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

// TestObserveLegs_NoOpOnExistingRowIsNil: zero rows touched but the row
// exists (the count rebuild's DISTINCT guard on an unchanged count) is a
// successful no-op.
func TestObserveLegs_NoOpOnExistingRowIsNil(t *testing.T) {
	s, mock, done := setupMockDB(t)
	defer done()
	mock.ExpectExec(regexp.QuoteMeta(`AND message_count IS DISTINCT FROM $3::integer`)).
		WithArgs(regWS, regLiveID, 507).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(regexp.QuoteMeta(observeMissQuery)).
		WithArgs(regWS, regLiveID).
		WillReturnRows(sqlmock.NewRows([]string{"t", "e"}).AddRow(false, true))

	require.NoError(t, s.UpsertSessionMessageCount(context.Background(), regWS, regLiveID, 507))
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestObserveLegs_DBErrorPropagates: a write fault surfaces, never a
// retry loop or a fallback INSERT.
func TestObserveLegs_DBErrorPropagates(t *testing.T) {
	s, mock, done := setupMockDB(t)
	defer done()
	mock.ExpectExec(regexp.QuoteMeta(`UPDATE session_index SET title = $3`)).
		WillReturnError(errors.New("connection refused"))

	err := s.UpsertSessionTitle(context.Background(), regWS, regLiveID, "t")
	require.Error(t, err)
	assert.NotErrorIs(t, err, types.ErrSessionUnknown)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestEnsureSessionPhrase_NeverInserts: the registry's Observe phrase read
// on an unknown id reads, classifies, and writes nothing.
func TestEnsureSessionPhrase_NeverInserts(t *testing.T) {
	s, mock, done := setupMockDB(t)
	defer done()
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT short_id FROM session_index`)).
		WithArgs(regWS, regLiveID).
		WillReturnRows(sqlmock.NewRows([]string{"short_id"}))
	mock.ExpectQuery(regexp.QuoteMeta(observeMissQuery)).
		WithArgs(regWS, regLiveID).
		WillReturnRows(sqlmock.NewRows([]string{"t", "e"}).AddRow(false, false))

	phrase, err := s.EnsureSessionPhrase(context.Background(), regWS, regLiveID)
	assert.ErrorIs(t, err, types.ErrSessionUnknown)
	assert.Empty(t, phrase)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestEnsureSessionRegistered_BirthCarriesParent: the registry's one
// birth statement writes the parent link (ID1, S7's birth half) — a
// subagent row is never top-level for even one write.
func TestEnsureSessionRegistered_BirthCarriesParent(t *testing.T) {
	s, mock, done := setupMockDB(t)
	defer done()
	mock.ExpectQuery(regexp.QuoteMeta(ledgerConsult1889)).
		WithArgs(regWS, "ses_child").
		WillReturnRows(sqlmock.NewRows([]string{"short_id"}).AddRow("amber-falcon-glides"))
	mock.ExpectExec(regexp.QuoteMeta(`INSERT INTO session_index (workspace_id, session_id, short_id, parent_session_id, message_count, updated_at)`)).
		WithArgs(regWS, "ses_child", "amber-falcon-glides", "ses_parent").
		WillReturnResult(sqlmock.NewResult(0, 1))

	phrase, err := s.EnsureSessionRegistered(context.Background(), regWS, "ses_child",
		types.SessionBirth{Evidence: types.SessionEvidenceProbed, Parent: "ses_parent"})
	require.NoError(t, err)
	assert.Equal(t, "amber-falcon-glides", phrase)
	require.NoError(t, mock.ExpectationsWereMet())
}
