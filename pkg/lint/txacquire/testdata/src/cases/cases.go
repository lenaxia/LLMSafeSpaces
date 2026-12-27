// Package cases pins the analyzer's region and summary rules one shape
// at a time.
package cases

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Queryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

type poolQ struct{ p *pgxpool.Pool }

func (q poolQ) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row { // want QueryRow:"acquires"
	return q.p.QueryRow(ctx, sql, args...)
}

type txQ struct{ t pgx.Tx }

func (q txQ) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return q.t.QueryRow(ctx, sql, args...)
}

type S struct{ pool *pgxpool.Pool }

func (s *S) q() Queryer { return poolQ{s.pool} }

func (s *S) read(ctx context.Context, q Queryer) {
	var n int
	_ = q.QueryRow(ctx, `SELECT 1`).Scan(&n)
}

func (s *S) commitPublishing(ctx context.Context, tx pgx.Tx) error {
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.publish(ctx) // post-commit inside the helper: not live
	return nil
}

func (s *S) publish(ctx context.Context) { _, _ = s.pool.Exec(ctx, `NOTIFY board`) }

// Direct pool use inside the region.
func (s *S) direct(ctx context.Context) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	_, _ = s.pool.Exec(ctx, `SELECT 1`) // want `pool acquire while pgx.Tx tx \(begun at line \d+\) is live: pool\.Exec`
	_, _ = tx.Exec(ctx, `SELECT 1`)
	return tx.Commit(ctx)
}

// A pool-backed Queryer handed to a Queryer parameter inside the region
// is flagged; the tx-backed one is not.
func (s *S) queryerArg(ctx context.Context) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	s.read(ctx, s.q()) // want `\(\*S\)\.read \(pool-backed s\.q\(\) as a Queryer\)`
	q := s.q()
	s.read(ctx, q) // want `\(\*S\)\.read \(pool-backed q as a Queryer\)`
	s.read(ctx, txQ{tx})
	return tx.Commit(ctx)
}

// An error-branch Rollback ends liveness only inside its branch.
func (s *S) errorBranch(ctx context.Context, bad bool) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	if bad {
		_ = tx.Rollback(ctx)
		s.publish(ctx) // rolled back here: not live
		return nil
	}
	s.publish(ctx) // want `\(\*S\)\.publish → pool\.Exec`
	return tx.Commit(ctx)
}

// A helper that commits its pgx.Tx parameter ends the region; both
// if/else arms ending it ends it for what follows.
func (s *S) helperCommit(ctx context.Context, flip bool) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	if flip {
		if err := s.commitPublishing(ctx, tx); err != nil {
			return err
		}
	} else {
		if err := tx.Commit(ctx); err != nil {
			return err
		}
	}
	s.publish(ctx) // post-commit on both arms: not live
	return nil
}

// Only one arm commits: still live after the if.
func (s *S) oneArmCommit(ctx context.Context, flip bool) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	if flip {
		_ = tx.Commit(ctx)
	}
	s.publish(ctx) // want `\(\*S\)\.publish → pool\.Exec`
	return tx.Commit(ctx)
}

// A closure with a pgx.Tx parameter is a region of its own.
func (s *S) callback(ctx context.Context, run func(func(pgx.Tx) error) error) error {
	return run(func(tx pgx.Tx) error {
		_ = s.pool.QueryRow(ctx, `SELECT 1`) // want `pool acquire while pgx.Tx parameter tx is live: pool\.QueryRow`
		return nil
	})
}

// A goroutine started inside the region still competes for the pool
// while this transaction holds its connection.
func (s *S) goroutine(ctx context.Context) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	go func() {
		s.publish(ctx) // want `\(\*S\)\.publish → pool\.Exec`
	}()
	return tx.Commit(ctx)
}

// The waiver needs a reason.
func (s *S) waived(ctx context.Context) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	//txacquire:allow the audit pool is a separate pool in production (fixture)
	s.publish(ctx)
	//txacquire:allow
	s.publish(ctx) // want `\(\*S\)\.publish → pool\.Exec`
	return tx.Commit(ctx)
}

// A live tx handed to a pgx.Tx parameter: the callee's own region
// reports its acquire (once, at the root), the caller site does not.
func (s *S) txParamHelper(ctx context.Context, tx pgx.Tx) {
	s.publish(ctx) // want `pool acquire while pgx.Tx parameter tx is live: \(\*S\)\.publish → pool\.Exec`
}

func (s *S) handsTxToTxParam(ctx context.Context) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	s.txParamHelper(ctx, tx)
	return tx.Commit(ctx)
}

// A live tx handed to a NON-pgx.Tx parameter opens no region in the
// callee, so the acquiring call is reported at the caller site.
func (s *S) anyParamHelper(ctx context.Context, _ any) {
	s.publish(ctx)
}

func (s *S) handsTxToAnyParam(ctx context.Context) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	s.anyParamHelper(ctx, tx) // want `pool acquire while pgx.Tx tx \(begun at line \d+\) is live: \(\*S\)\.anyParamHelper → \(\*S\)\.publish → pool\.Exec`
	return tx.Commit(ctx)
}

// No transaction: nothing to flag.
func (s *S) noTx(ctx context.Context) {
	s.publish(ctx)
	s.read(ctx, s.q())
}
