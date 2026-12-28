// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package configplanesvc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/lenaxia/llmsafespaces/pkg/configplane"
)

// pgQuerier is the subset of *pgxpool.Pool the store uses.
type pgQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// PgStore persists manifests in workspace_config_manifests (migration
// 000072): one row per workspace, the revision plus the entries
// (present and the retained removed records).
type PgStore struct{ db pgQuerier }

// NewPgStore constructs the Postgres store.
func NewPgStore(db pgQuerier) *PgStore { return &PgStore{db: db} }

var _ Store = (*PgStore)(nil)

// Load implements Store.
func (s *PgStore) Load(ctx context.Context, workspaceID string) (*configplane.Manifest, error) {
	var rev int64
	var raw []byte
	err := s.db.QueryRow(ctx,
		`SELECT rev, entries FROM workspace_config_manifests WHERE workspace_id = $1`,
		workspaceID).Scan(&rev, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	m := &configplane.Manifest{WorkspaceID: workspaceID, Rev: uint64(rev)} //nolint:gosec // rev > 0 by CHECK
	if err := json.Unmarshal(raw, &m.Entries); err != nil {
		return nil, fmt.Errorf("decode manifest entries: %w", err)
	}
	return m, nil
}

// Save implements Store with a compare-and-set on the revision: the
// first build inserts (ON CONFLICT → conflict), later builds update
// only while the stored revision is still prevRev.
func (s *PgStore) Save(ctx context.Context, m configplane.Manifest, prevRev uint64) error {
	entries := m.Entries
	if entries == nil {
		entries = []configplane.Entry{}
	}
	raw, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	var tag pgconn.CommandTag
	if prevRev == 0 {
		tag, err = s.db.Exec(ctx, `
			INSERT INTO workspace_config_manifests (workspace_id, rev, entries, updated_at)
			VALUES ($1, $2, $3, now())
			ON CONFLICT (workspace_id) DO NOTHING`,
			m.WorkspaceID, int64(m.Rev), raw) //nolint:gosec // revisions stay far below 2^63
	} else {
		tag, err = s.db.Exec(ctx, `
			UPDATE workspace_config_manifests
			SET rev = $2, entries = $3, updated_at = now()
			WHERE workspace_id = $1 AND rev = $4`,
			m.WorkspaceID, int64(m.Rev), raw, int64(prevRev)) //nolint:gosec // revisions stay far below 2^63
	}
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrConflict
	}
	return nil
}
