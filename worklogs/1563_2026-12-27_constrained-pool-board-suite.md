# Constrained-pool BoardSuite + mass-lapse chaos (test-audit S2, gap 1)

Task: tsk-suave-textile-paints. Source: test-audit `01-matrix.md` §3.2-1, §3.3,
§4 (#2535 row), and §5 rank 1.

## What

- `TestBoardSuiteConstrainedPool` (`pkg/board/constrained_pool_suite_integration_test.go`)
  reruns the whole `BoardSuite` (ladder v2/v3, quiet-wake, rc1, kill, wedge,
  pressure) over a board pool with `MaxConns=2`. The pool carries a pgx tracer
  that detects double acquires. The tracer records which goroutine holds an open
  engine transaction on each connection. If that goroutine acquires another
  connection, `TearDownTest` fails and prints the pkg/board frames of the
  acquiring stack. Transactions and acquires made by test code are ignored,
  because failpoint `armFn` race fixtures inject concurrent writers on purpose.
  - Why the detector is needed on top of the cap: one goroutine holding one
    transaction plus one more acquire fits in 2 connections. That is the shape
    of rc1Reclaims' three #2537 sites. Under the cap alone it passes, and it
    deadlocks in production only once other callers fill the pool.
- `TestIntegrationBoardMassLapseChaos` (`api/internal/server/board_mass_lapse_chaos_integration_test.go`)
  covers three pod-loss shapes: sessions gone with a fresh channel (the v3 nudge
  fan-out), a stale channel (the rc1 freeze consult), and the v2 busy belt.
  - In every shape, 8 workers lose their pod at once: all leases are aged in one
    statement. The sweep then repeats, re-lapsing all 8 each time.
  - The production router and the reconciler share one `MaxConns=4` pool.
  - Every board REST route, read from `r.Routes()`, is probed in rounds during
    the sweeps. Each request must answer within 2s and must not return a 5xx
    that the quiet baseline did not.
- CI:
  - `secrets-integration.yml` runs both tests in their own `-v` steps. The general
    pkg/board step skips the constrained suite.
  - `ci.yml`'s board leg now runs `TestNudgePoolDeadlockSuite` on every PR. It
    used to be path-gated to secrets-integration only.
- This PR carries the same three board fixes as the txacquire PR (mintWrapUpTx,
  wrap-up reviewer config, bounceImplementerGone). The detector would otherwise
  flag those live sites, so the change does not depend on the other PR. The
  hunks are identical, so whichever PR merges second rebases cleanly.
