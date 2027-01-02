// Package post2537 is the pre2537 reduction with #2537 applied: every
// presence read reached from a held transaction rides it (txQ{tx}).
// Nothing may be flagged.
package post2537

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// --- store.go: the Queryer abstraction -----------------------------------

type Queryer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

type poolQ struct{ p *pgxpool.Pool }

func (q poolQ) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) { // want Exec:"acquires"
	return q.p.Exec(ctx, sql, args...)
}
func (q poolQ) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) { // want Query:"acquires"
	return q.p.Query(ctx, sql, args...)
}
func (q poolQ) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row { // want QueryRow:"acquires"
	return q.p.QueryRow(ctx, sql, args...)
}

type txQ struct{ t pgx.Tx }

func (q txQ) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return q.t.Exec(ctx, sql, args...)
}
func (q txQ) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return q.t.Query(ctx, sql, args...)
}
func (q txQ) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return q.t.QueryRow(ctx, sql, args...)
}

type Store struct{ pool *pgxpool.Pool }

// PresenceStore wraps the SAME pool as Store (NewService wires both
// over one boardPool).
type PresenceStore struct{ pool *pgxpool.Pool }

type Service struct {
	store    *Store
	presence *PresenceStore
}

func (s *Service) q() Queryer { return poolQ{s.store.pool} }

// --- shortid / session_index ---------------------------------------------

type PhraseQueryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func LookupSessionIDByPhrase(ctx context.Context, q PhraseQueryer, ws, phrase string) (string, error) { // want LookupSessionIDByPhrase:"queries-via-params\\[1\\]"
	var id string
	err := q.QueryRow(ctx, `SELECT session_id FROM session_index WHERE workspace_id=$1 AND short_id=$2`, ws, phrase).Scan(&id)
	return id, err
}

// --- presence.go (pre-fix: pool-bound reads) -------------------------------

func (s *PresenceStore) ChannelState(ctx context.Context, ws string) (bool, error) { // want ChannelState:"acquires"
	return s.ChannelStateQ(ctx, poolQ{s.pool}, ws)
}

func (s *PresenceStore) ChannelStateQ(ctx context.Context, q Queryer, ws string) (bool, error) { // want ChannelStateQ:"queries-via-params\\[1\\]"
	var stale bool
	err := q.QueryRow(ctx, `SELECT last_beat_at < now() FROM presence_channels WHERE workspace_id=$1`, ws).Scan(&stale)
	return stale, err
}

func (s *PresenceStore) RowForAssignee(ctx context.Context, ws, assignee string) (bool, error) { // want RowForAssignee:"acquires"
	return s.RowForAssigneeQ(ctx, poolQ{s.pool}, ws, assignee)
}

func (s *PresenceStore) RowForAssigneeQ(ctx context.Context, q Queryer, ws, assignee string) (bool, error) { // want RowForAssigneeQ:"queries-via-params\\[1\\]"
	raw, err := LookupSessionIDByPhrase(ctx, q, ws, assignee)
	if err != nil {
		return false, err
	}
	var ok bool
	err = q.QueryRow(ctx, `SELECT true FROM session_presence WHERE session_id=$1`, raw).Scan(&ok)
	return ok, err
}

// --- ladder_v3.go (pre-fix) ------------------------------------------------

type victim struct{ ws, assignee string }

func (s *Service) ladderV3Active(ctx context.Context, ws string) bool {
	return s.ladderV3ActiveQ(ctx, s.q(), ws)
}

func (s *Service) ladderV3ActiveQ(ctx context.Context, q Queryer, ws string) bool {
	stale, err := s.presence.ChannelStateQ(ctx, q, ws)
	return err == nil && !stale
}

func (s *Service) presenceConsultQ(ctx context.Context, q Queryer, ws string, assignees []string) int {
	rows, err := q.Query(ctx, `SELECT 1 FROM session_presence WHERE workspace_id=$1`, ws)
	if err != nil {
		return 0
	}
	defer rows.Close()
	return len(assignees)
}

func (s *Service) ladderV3PartitionQ(ctx context.Context, q Queryer, victims []victim) map[string]bool {
	out := map[string]bool{}
	for _, v := range victims {
		out[v.ws] = s.ladderV3ActiveQ(ctx, q, v.ws)
		_ = s.presenceConsultQ(ctx, q, v.ws, []string{v.assignee})
	}
	return out
}

func (s *Service) stalePresenceChannelsQ(ctx context.Context, q Queryer, victims []victim) map[string]bool {
	out := map[string]bool{}
	for _, v := range victims {
		stale, err := s.presence.ChannelStateQ(ctx, q, v.ws)
		out[v.ws] = err == nil && stale
	}
	return out
}

func (s *Service) busyBeltRowVeto(ctx context.Context, q Queryer, v victim) bool {
	ok, err := s.presence.RowForAssigneeQ(ctx, q, v.ws, v.assignee)
	return err == nil && ok
}

func (s *Service) decideVictimV2(ctx context.Context, q Queryer, v victim, busy bool) {
	if busy {
		_ = s.busyBeltRowVeto(ctx, q, v)
	}
}

// --- reconciler.go (pre-fix) -----------------------------------------------

func (s *Service) rc1Reclaims(ctx context.Context) (int, error) {
	tx, err := s.store.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var victims []victim
	rows, err := tx.Query(ctx, `SELECT ws, assignee FROM tasks`)
	if err != nil {
		return 0, err
	}
	rows.Close()

	if staleCh := s.stalePresenceChannelsQ(ctx, txQ{tx}, victims); len(staleCh) > 0 {
		victims = victims[:0]
	}
	v3 := s.ladderV3PartitionQ(ctx, txQ{tx}, victims)
	for _, v := range victims {
		if v3[v.ws] {
			continue
		}
		s.decideVictimV2(ctx, txQ{tx}, v, true)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	// Post-commit: the delivery moved OUT of the transaction (#2129) —
	// a fresh acquire here is fine.
	s.deliverLadderNudges(ctx, victims)
	return len(victims), nil
}

func (s *Service) deliverLadderNudges(ctx context.Context, victims []victim) {
	for _, v := range victims {
		go func(v victim) { _ = s.stampLadderNudgeTx(ctx, v) }(v)
	}
}

// nudgeOrdinalAnchorTx is shared by stampLadderNudgeTx and
// stampQuietWakeTx: ONE site, both lanes.
func (s *Service) nudgeOrdinalAnchorTx(ctx context.Context, tx pgx.Tx, ws string) *int64 {
	if !s.ladderV3ActiveQ(ctx, txQ{tx}, ws) {
		return nil
	}
	var a *int64
	_ = tx.QueryRow(ctx, `SELECT max(turn_seq) FROM session_presence WHERE workspace_id=$1`, ws).Scan(&a)
	return a
}

func (s *Service) stampLadderNudgeTx(ctx context.Context, v victim) bool {
	tx, err := s.store.pool.Begin(ctx)
	if err != nil {
		return false
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Handing the live tx to a function with a pgx.Tx parameter: the
	// finding is reported once, at the callee's root site above.
	anchor := s.nudgeOrdinalAnchorTx(ctx, tx, v.ws)
	if _, err := tx.Exec(ctx, `UPDATE tasks SET nudge_anchor=$1`, anchor); err != nil {
		return false
	}
	return tx.Commit(ctx) == nil
}

func (s *Service) stampQuietWakeTx(ctx context.Context, v victim) bool {
	tx, err := s.store.pool.Begin(ctx)
	if err != nil {
		return false
	}
	defer func() { _ = tx.Rollback(ctx) }()
	anchor := s.nudgeOrdinalAnchorTx(ctx, tx, v.ws)
	if _, err := tx.Exec(ctx, `UPDATE tasks SET quiet_anchor=$1`, anchor); err != nil {
		return false
	}
	return tx.Commit(ctx) == nil
}
