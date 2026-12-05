# 0073 lane 0 — the flag-independent truth fixes (D3 honest render + D1-belt)

**Story:** tsk-thematic-sapling-paints (epic "Board reliability round 3 — lease ladder v3
implementation"). **Design:** issue #2151's phase-1 state-audit findings **D3** and
**D1-belt** — two small mechanical fixes, both start now, **no flag dependency** (the lane
is option-independent: everything here is on by construction, no `board.ladderV3` read, no
publisher requirement, stacked on nothing).

## D3 — the honest never-folded render

`healthEventChannel` (pkg/board/reads.go) saturates when no claim in the perimeter has any
recorded fold: `time.Since(zero-Time)` is maxDuration, so the line rendered
`last_fold_age_seconds: 9.22e9` — **exactly** the mystery int64-max value the audit verified
(`9.223372036854776e+09`, reproduced born-red below). The map is API-process-local and
restart-lossy, FIFO-capped at 8192 (`boardTurnEndFoldEntries`, board_due_mark.go) — so a
quiet board, a fresh API process, and an evicted key all painted the same fabricated
292-year age.

**The fix:** when the freshest fold is zero, the line renders
`last_fold_age_seconds: null` + `never_folded: true` — "no evidence", never a number.
`HealthEventChannel.LastFoldAgeSeconds` is `*float64` (nil exactly when `NeverFolded` — one
render contract, never set apart). The verdict is untouched: a never-folded claim still
counts `stale_claims` and still reads DEGRADED (#2118 AC4's honest input — visibility,
never a verdict change). No other consumer of the field exists (repo-wide sweep: engine,
frontend, SDKs, specs — only the #2100 integration pin read it, updated).

**The PARKED-state ruling (considered, decided):** a parked idle worker produces no
turn-ends, so its claim reads degraded by design — the audit's steady-state false-alarm
question. Lane 0's answer: the DISTINCT STATE is the data-level `never_folded` flag ("no
evidence" vs "old evidence"); a verdict-layer split (degraded-vs-parked) is deferred to the
verdict layer — `board_list`/`board_read` already surface the row's `paused` flag, and a
health-line verdict duplicate of it would be a second truth source. The flag is the seam a
later lane may split on.

## D1-belt — the #2132 immortal latch made mortal (until v3 demotes it)

The derived-busy map `g.derived` (api/internal/services/usagestream/consumer.go) records the
last `GetSnapshot` consult per session; a **stale-true entry keeps the gate open forever**:
an open gate never reconnects, so the onState seed rebuild (the only mortality path) never
runs, and the ladder's wedge verdict keeps reading `DerivedBusy=true` for a worker whose
turn ended frames ago. The v3 demotion (lanes 2-5) is the real cure; this belt is the
interim.

**The fix:** every derived entry now carries its consult stamp (`derivedBusy{busy, at}`).
Wherever the idle-drop decision consults `g.derived` — the fold's all-idle publication
(onState's OR) AND the watchdog's drop tick (the silent-stream latch shape: a latched gate
publishes nothing, so onState never fires again) — the belt runs first: a derived-true
entry older than `DerivedBusyTTL` (default 2m, Config knob) **renews nothing**. Each stale
entry is re-consulted at the authority: fresh `busy=true` **renews** (the #1602
silent-tool-run posture survives, now with a bounded trust window), fresh `busy=false`
**flips** the entry, and a failed consult **clears** it (mortality on every arm — the
failure posture differs from the emission path's fail-open deliberately: the gate latch's
bug IS immortality). `busyNow` re-derives from `foldBusy || anyDerivedTrue` (the fold's own
last answer is now kept on the gate, so the watchdog path recomputes without a new
publication); `DerivedBusy`'s doc claim that staleness is "bounded by the gate's own
lifecycle" is finally true.

## Born-red evidence (both pins, run against the pre-fix tree)

- **P-D3 zero-folds** — `TestPin_2151_D3_ZeroFoldsRendersNullNeverFolded`:
  `last_fold_age_seconds=9.223372036854776e+09 … the honest render is null + never_folded`
  (the audit's exact value).
- **P-D3 eviction** — `TestPin_2151_D3_EvictedFoldKeyRendersNeverFolded`: red on the
  missing `never_folded` key pre-fix; post-fix the 8192-flood leg answers null/true.
- **P-D1-belt** — a temporary probe (deleted before commit) armed the latch through real
  paths (authority busy=true consult, harness intermediate idle, then the authority flips
  idle with no frame folding) and asserted the gate drops: `the immortal latch — gate still
  open with a stale-true derived entry and the authority answering idle` — RED pre-fix,
  exactly the #2132 shape.

Post-fix, the committed pins (api/internal/app/board_2151_lane0_pins_test.go,
api/internal/services/usagestream/consumer_latch_belt_test.go) run green: the D3 pair, the
2100 pin's new never-folded leg, the belt's five legs (stale-renews-nothing + the flip is
observable pre-drop; failed-consult clears; live tool run RENEWS and the gate holds; fresh
entry does not thrash; the default TTL is armed by New with no opt-in).

## Process notes

- `board_heartbeat` at the start of every turn; three lease nudges answered first-action
  (heartbeat, then work continued — no restart, no re-claim).
- Verification by fresh reads: every pin run re-read its own output; the pkg/board
  integration suite's full pass was exit-code checked after output truncation hid the
  per-test lines (the targeted `-run` re-run pinned the event-channel leg green).
- `go build ./...` clean; `go vet ./...` clean; `make fmt-check` clean (one gofmt
  realignment on the new struct fields); `make repolint` clean (worklog 1320, next free on
  main); test sweep green: api/internal/app (47s, DB-backed pins included — Postgres 16
  provisioned locally on :5433 for the born-red/green cycle), pkg/board (+integration
  tag), usagestream, handlers.
- Lane base: `origin/main` — no open 2151-lane PR touches these files (lane 1's rows.go
  hunk is `SweepResult`, a different region).

## Review round 0 (CHANGES_REQUESTED → fixed on the r1 head)

One validated finding, `belt-derived-delete-toctou` (robustness): the belt's
failed-consult delete was unconditional over a map that mutates while the consult is in
flight — a concurrent `consultBusy` renewal (onEvent's flip legs) or a reconnect's seed
rebuild could land fresher truth between the belt's scan and its delete, and the failing
consult then wiped it: `busyNow` flips false, the settle window drops a MID-TURN gate
(the file's own stuck-busy aggravator), and the wedge verdict's `DerivedBusy` degrades to
unknown. Exactly the failure clustering the reviewer named (consult failures cluster on
slow pods — when stream-goroutine consults also stall).

**The fix:** compare-and-delete under `g.mu` — the delete fires only when the entry is
STILL the scanned stale-true one (`busy && age >= DerivedBusyTTL` at delete time). A
renewed entry (fresh stamp) survives; a flipped entry survives (false entries hold
nothing); a seed-rebuilt map's fresh entries survive. **The pin**
(`TestPin_2151_D1Belt_FailedConsultSparesRenewedEntry`, deterministic via the fake's new
consult entry hook): the belt's re-consult parks inside GetSnapshot; the test renews the
entry mid-flight; the consult then fails; the entry must survive and the gate must hold.
Born-red discipline held twice here: the pin's first cut asserted the PRE-delete state
(the poll raced ahead of the belt's post-consult work — it passed against the unguarded
tree), caught by the unguard-check re-run, rebuilt with a consultFails barrier + sampled
survival + a recovery step (the authority returns busy=true, so later ticks renew
honestly). Verified: unguarded tree → RED (`the renewed entry survives …` fails at the
first sample); guarded tree → GREEN; full usagestream suite `-race` green.
