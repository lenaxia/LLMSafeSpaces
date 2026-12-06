# Wire the dead deliveryLedger.compact() — bound the delivery WAL (#2194, pi audit F4)

2026-12-06 · branch `fix/2194-wire-ledger-compaction` · task tsk-outland-pheasant-stencils · PR #2200

## §1 The finding

`deliveryLedger.compact()` (sessionstate/ledger.go) had correct semantics
(terminal rows past retention dropped, format header preserved,
tmp+rename, fsync) and ZERO production callers — tests only. The
delivery WAL grew for a pod's lifetime; boot replay was O(file);
long-lived pods paid linearly-slowing boots. Directly relevant to the
80% PVC.

## §2 The wiring

The sweep rides the authority's existing background loop set — the
#1311 reconcile watchdog's tick (both single-container and sidecar
modes start it already): every evaluation is a cheap in-memory probe
(`rowCount()` O(1) + an O(rows) `compactable()` scan only when due),
due daily or at the 8192-row floor; the tmp+fsync+rename rewrite runs
only when a terminal row is actually past retention.

- Retention 24h + daily evaluation ⇒ terminal outcomes live 24–48h
  (the audit's band); in-flight rows are never retention-bound.
- The WAL's steady size is in-flight + in-retention rows — the
  boot-replay bound.
- Observability: `llmsafespaces_ledger_compact_rows_total` /
  `..._compact_failures_total` + `Metrics().DeliveryCompact{Rows,Fails}`.

## §3 The review rounds (AI reviewer, until APPROVED)

- **r0** (three findings, all fixed in 97bc45e9):
  - `compact()` deleted droppable rows from `l.rows` BEFORE the rewrite
    was durable — a mid-rewrite failure (ENOSPC/EIO, the near-full-PVC
    shape) lost rows in memory while the WAL kept them; the next sweep's
    probe found nothing, stamped the daily clock, and dedupe misses let
    redeliveries re-admit terminal entries. Now the doomed keys are
    collected and deleted only after the rename succeeds, pinned by
    `TestDeliveryLedger_CompactAtomicity` (injected rename failure).
  - The failure path had zero coverage — `TestDeliveryCompactSweep_-
    FailureRetriesNextPass` faults the tmp open (pre-created directory),
    asserts `stats.Err`, the fails counter, the untouched WAL, and the
    unstamped clock (the retry fires inside the cadence window).
  - `walRowLines` counted whitespace tokens, not lines.
- **r1** (one robustness fix): the post-swap reopen could fail
  (EMFILE/EROFS) AFTER the swap — returning an error there would claim
  "failed rewrite, WAL untouched" while `l.file` stayed on the unlinked
  old inode, silently detaching every later acked append from the
  durable WAL. Fix: the tmp handle IS the new WAL — swap it in directly
  (O_APPEND, offset at end-of-data, `l.mu` serializes writes), drop the
  reopen; the atomicity pin gained a post-swap append leg (a fresh
  ledger replays an entry appended after the swap).

## §4 The born-red pins

- `TestDeliveryCompactSweep_BornRedPin`: aged terminal row + recent
  terminal + live row → the next sweep compacts; the reopened WAL (the
  boot replay's input) carries only the recent set.
- `TestSessionStateWatchdog_CompactsDeliveryWAL` (wiring, package
  main): a delivery lands admitted through the real wire op, the store
  evidence turn-ends it on the reconcile leg, and the same loop's
  compaction leg drops it — the WAL file returns to the format header
  alone.
- Cadence gate, row-floor arm, and the no-ledger noop round out the
  sweep's own contract.

## §5 Verification

`go build ./...`, `go vet ./cmd/workspace-agentd/...`, `make fmt-check`
clean; sessionstate package green under `-race` (43s) incl. the five
new pins + the two pre-existing compaction pins unchanged; the two
`TestSupervisePiSubprocess_*` failures in the agentd package
pre-exist on clean main (verified at origin/main 53a68b8ac —
environmental, 60s timeouts), and the "Origin plugin freeze pin" CI
job fails identically on main's own latest run.
