// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// constrained_pool_suite_integration_test.go — test-audit S2 (gap 1):
// the WHOLE BoardSuite battery (ladder v2/v3, quiet-wake, rc1, kill,
// wedge, pressure …) re-run against a board pool capped at
// MaxConns=2, with a double-acquire detector on the pool.
//
// Why: TestBoardSuite builds its pool at pgxpool defaults
// (max(4, NumCPU)), and #2535 shipped because no general test ran pool-
// constrained — the born-red NudgePoolDeadlockSuite covers the four
// #2537 sites with purpose-built fixtures, but nothing re-ran the
// ordinary battery where a FIFTH site would live.
//
// Why a detector as well as the cap: MaxConns=2 alone only catches the
// fan-out shape (N goroutines each holding a Begin() and waiting on a
// second slot). A single goroutine holding one transaction and
// acquiring ONE more connection — rc1Reclaims' three #2537 sites —
// fits in 2 connections and would pass; it deadlocks in production only
// once concurrent sweeps/handlers fill the pool. The detector makes
// that shape deterministic: any connection acquired by a goroutine that
// already holds an open engine transaction on the same pool is a
// violation, reported at the end of the test with the acquiring stack.
package board_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/suite"
)

// constrainedPoolMaxConns is the story's bound: below every fan-out
// width the engine uses (boardNudgeDeliveryConcurrency = 8) and the
// smallest pool on which one held transaction plus one extra acquire
// still fits — so a hang here is the fan-out shape and a detector
// violation is the single-goroutine shape.
const constrainedPoolMaxConns = 2

// TestBoardSuiteConstrainedPool runs every BoardSuite test over a
// MaxConns=2 board pool with the double-acquire detector armed.
func TestBoardSuiteConstrainedPool(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://postgres:testpass@localhost:5433/llmsafespaces_test?sslmode=disable"
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Skipf("Skipping PG integration test: %v", err)
	}
	cfg.MaxConns = constrainedPoolMaxConns
	det := newAcquireDetector()
	cfg.ConnConfig.Tracer = det
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Skipf("Skipping PG integration test: %v", err)
	}
	if err := pool.Ping(context.Background()); err != nil {
		t.Skipf("Skipping PG integration test: %v", err)
	}
	defer pool.Close()
	s := newBoardSuite(pool)
	s.acq = det
	suite.Run(t, s)
}

// acquireDetector is a pgx tracer (QueryTracer + pgxpool
// AcquireTracer/ReleaseTracer) that records, per connection, whether it
// is inside a transaction begun by ENGINE code and which goroutine
// holds it; an acquire started by that goroutine while the transaction
// is open is the #2535 double-acquire.
type acquireDetector struct {
	mu         sync.Mutex
	inTx       map[*pgx.Conn]uint64 // conn → goroutine holding an engine tx on it
	violations []string
	seen       map[string]bool
}

func newAcquireDetector() *acquireDetector {
	return &acquireDetector{inTx: map[*pgx.Conn]uint64{}, seen: map[string]bool{}}
}

// reset clears per-test state (SetupTest).
func (d *acquireDetector) reset() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.inTx = map[*pgx.Conn]uint64{}
	d.violations = nil
	d.seen = map[string]bool{}
}

func (d *acquireDetector) take() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := d.violations
	d.violations = nil
	return out
}

func (d *acquireDetector) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	sql := strings.ToLower(strings.TrimSpace(data.SQL))
	switch {
	case strings.HasPrefix(sql, "begin"):
		if calledFromTestCode() {
			// A test holding its own transaction while it drives the
			// engine is the test's choice, not an engine double-acquire.
			return ctx
		}
		d.mu.Lock()
		d.inTx[conn] = goid()
		d.mu.Unlock()
	case sql == "commit" || sql == "rollback":
		d.mu.Lock()
		delete(d.inTx, conn)
		d.mu.Unlock()
	}
	return ctx
}

func (d *acquireDetector) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (d *acquireDetector) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	if calledFromTestCode() {
		// The acquire is the TEST's own (a failpoint armFn injecting a
		// concurrent writer, a fake seam): the race fixtures do this on
		// purpose, on the engine's goroutine.
		return ctx
	}
	g := goid()
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, holder := range d.inTx {
		if holder != g {
			continue
		}
		site := boardFrames()
		if !d.seen[site] {
			d.seen[site] = true
			d.violations = append(d.violations, site)
			// Also say so NOW: when the pool is already full this
			// acquire never returns (the #2535 hang itself), so
			// TearDownTest never runs — the log must still name the site.
			fmt.Fprintf(os.Stderr, "board-pool double-acquire (#2535 class) — acquire site:\n\t\t%s\n", site)
		}
		break
	}
	return ctx
}

func (d *acquireDetector) TraceAcquireEnd(context.Context, *pgxpool.Pool, pgxpool.TraceAcquireEndData) {
}

func (d *acquireDetector) TraceRelease(_ *pgxpool.Pool, data pgxpool.TraceReleaseData) {
	d.mu.Lock()
	delete(d.inTx, data.Conn)
	d.mu.Unlock()
}

// goid parses the current goroutine's id from its stack header
// ("goroutine 123 [running]:"). Test-only.
func goid() uint64 {
	var buf [64]byte
	b := buf[:runtime.Stack(buf[:], false)]
	b = bytes.TrimPrefix(b, []byte("goroutine "))
	if i := bytes.IndexByte(b, ' '); i > 0 {
		b = b[:i]
	}
	id, _ := strconv.ParseUint(string(b), 10, 64)
	return id
}

// calledFromTestCode: the first frame outside pgx is a _test.go file.
func calledFromTestCode() bool {
	pcs := make([]uintptr, 32)
	n := runtime.Callers(3, pcs)
	frames := runtime.CallersFrames(pcs[:n])
	for {
		f, more := frames.Next()
		if !strings.Contains(f.Function, "github.com/jackc/pgx") {
			return strings.HasSuffix(f.File, "_test.go")
		}
		if !more {
			return false
		}
	}
}

// boardFrames renders the acquiring stack's pkg/board production
// frames (function + file:line), innermost first — the chain from the
// held transaction to the second acquire.
func boardFrames() string {
	pcs := make([]uintptr, 64)
	n := runtime.Callers(3, pcs)
	frames := runtime.CallersFrames(pcs[:n])
	var parts []string
	for {
		f, more := frames.Next()
		if strings.Contains(f.Function, "llmsafespaces/pkg/board.") && !strings.HasSuffix(f.File, "_test.go") {
			file := f.File
			if i := strings.Index(file, "pkg/board/"); i >= 0 {
				file = file[i:]
			}
			fn := f.Function[strings.LastIndex(f.Function, "/")+1:]
			parts = append(parts, fmt.Sprintf("%s (%s:%d)", fn, file, f.Line))
		}
		if !more {
			break
		}
	}
	if len(parts) == 0 {
		return "(no pkg/board frame)"
	}
	return strings.Join(parts, "\n\t\t← ")
}

// assertNoDoubleAcquire is BoardSuite's TearDownTest hook when the
// detector is armed.
func (s *BoardSuite) assertNoDoubleAcquire() {
	if s.acq == nil {
		return
	}
	for _, v := range s.acq.take() {
		s.Fail("board-pool double-acquire (#2535 class)",
			"a goroutine holding an open engine transaction acquired a SECOND connection from the same pool "+
				"(MaxConns=%d constrained suite). Ride the held transaction (txQ{tx}) instead. Acquire site:\n\t\t%s",
			constrainedPoolMaxConns, v)
	}
}
