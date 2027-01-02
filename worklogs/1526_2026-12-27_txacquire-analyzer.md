# txacquire: a lint gate for the #2535 double-acquire class

Task: tsk-suave-textile-paints (test-audit S2, gap 1). Source: test-audit
`01-matrix.md` §4 ("#2535 should have been caught by … a static check (no pool
acquire while a tx from that pool is held)").

## What

- `pkg/lint/txacquire`: a go/analysis analyzer. It flags any call that takes a
  pgxpool connection (pool.Query/QueryRow/Exec/Begin/…, directly, transitively
  through same-package or fact-exported functions, or by handing a pool-backed
  Queryer such as `s.q()` to a parameter the callee queries through) while a
  `pgx.Tx` begun from a pool is still live. Liveness follows statement order:
  from the Begin assignment up to the commit/rollback (including helpers that
  commit their `pgx.Tx` parameter, such as `commitPublishing`, and if/else arms
  that both commit). Functions and closures with a `pgx.Tx` parameter are live
  for the whole body. The waiver is `//txacquire:allow <reason>`, and the reason
  is mandatory.
- `cmd/txacquirelint` + `make txacquire-lint` (`-test=false ./...`), a new Lint
  job step in `ci.yml`.
- Fixtures (`analysistest`): `pre2537` reduces pkg/board at `2231dbc53^` and
  must flag all four sites #2537 fixed. `post2537` is the same code with the
  fix applied and must be clean. `cases` pins each region/summary rule.

## Findings on main (fixed here)

On main the analyzer reported three more instances of the same class. Each one
was a read over `s.q()` (a second board-pool connection) made while a board
transaction was held:

1. `mintWrapUpTx` → `projectFor` → `resolveProject(s.q())`
2. `mintWrapUpTx` → `wrapUpReviewerForProject` → `effectiveConfigForProject` →
   `userBoardConfigOverride` / `decodeProjectOverrides` (`s.q()`)
3. `moveStageTx`'s bounce arm → `bounceImplementerGone` →
   `LookupSessionIDByPhrase(s.q())` plus a `s.q().QueryRow`

Fix: Queryer-taking forms (`projectForQ`, `wrapUpReviewerForProjectQ`,
`effectiveConfigForProjectQ`, `userBoardConfigOverrideQ`,
`decodeProjectOverridesQ`). The pool-bound originals stay as thin wrappers
because they have pool-bound callers. `bounceImplementerGone` has a single
caller, so it gained the `q` parameter directly. The in-tx call sites pass
`txQ{tx}`.

## Evidence

- On the real pre-#2537 tree (`git worktree add … 2231dbc53^`), the analyzer
  flags `reconciler.go:916` (stalePresenceChannels), `:970` (ladderV3Partition),
  `:1032` (decideVictimV2 → busyBeltRowVeto → RowForAssignee) and `:3353`
  (nudgeOrdinalAnchorTx → ladderV3Active), plus the three above.
- On this branch, `make txacquire-lint` is clean (~30s for the whole repo).
