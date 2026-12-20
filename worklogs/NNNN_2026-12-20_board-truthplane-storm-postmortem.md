# The 2026-12-20 pickup-starvation storm's post-mortem deliverable — the E2E battery, the truth-plane health line, the FailureAccounting model

2026-12-20 · branch `feat/board-truthplane-e2e` · PR #2430

## §1 The deliverable

The storm's own post-mortem, at every level it lived in (PR #2430, one commit on
8d87be293's test-integrity gate — the gate this PR is written to satisfy):

1. **The E2E over REAL wiring** (`api/internal/app/board_truthplane_e2e_integration_test.go`):
   the real sessionindex feed (`RecordMessage` → the drainer →
   `UpsertSessionMessage`, the production row-creating phrase-minting writer) over
   the real database service over the harness's Postgres; the real engine (claim,
   spawn-stamp); the real production consult adapters (`boardTurnEvidence` /
   `boardDeathSource`); the real reconciler sweep. Three legs: **feed** (a message
   event lands an index row; a registered, turned worker past grace mints
   NOTHING), **storm** (the feed dead — the b7e9c337 shape — the consults answer
   UNKNOWN, the scan mints NOTHING, the phantom→RC1 chain converges the row
   claimable with `failure_count ≤ attempts` across the whole replay), **surface**
   (the health line below).
2. **`Health.TruthPlane`** (`pkg/board`): the #2100 rule applied to the plane the
   verdicts consume — per-workspace index freshness judged against the LIVE
   claims; `NeverRegistered` (zero rows) split from stale (the feed stopped);
   `Degraded` exactly when claims are active AND the plane cannot answer them.
   15m bound (`boardTruthPlaneStaleAfter`); best-effort omit-on-error; the
   honest-null age contract. Before this line the blindness surfaced only as a
   WARN log nothing gated on — the storm ran 6+ hours before a human noticed.
3. **`FailureAccounting.tla`** (`spec/tla/`, the lane's 4th model): the
   per-episode accounting under the competing reclaim arms + the verdict honesty.
4. **The reviewer contract** (`.github/prompts/pr-review.md`): the TLA+
   unhappy-path rule amendment — a model that proves only the happy path is
   decoration.

## §2 First-hand verification

- **TLC, committed shape** (tla2tools @ /tmp/opencode/tla2tools.jar, the lane's
  invocation, scratch cwd): **304 distinct / 1,624 generated, complete (depth
  13), 0 errors** — the counts models.tsv documents, unchanged by the round-0
  guard correction below (the registry is a freely-flipping environment
  variable, so the reachable set is invariant to which witness arms which
  action; only the arm→witness mapping moved).
- **The e2e on the fixed tree**: all three legs green (local board-test-pg,
  localhost:5433).
- The neighbors: the health suite, the phrase-bounce production wiring, the
  #2425 pins, the static models.tsv/README contract pin.

## §3 The born-red evidence — first-hand, recorded

### §3.1 The e2e battery vs the pre-#2425 tree (rule:14)

Scratch tree: HEAD (30b73015d) + `git revert --no-commit 1024f3ab8` (the
#2425 fix reverted; the CHANGELOG/worklog conflicts resolved to HEAD; the
`scanFailedEvents` helper inlined — harness machinery, not the fix). The
battery's file present and UNMODIFIED. Result — leg B REDS at BOTH of its
storm pins:

- **the no-verdict pin**: the pre-fix scan minted a `spawn_failed` verdict
  from the unreachable consult (`reason=session_record_gone`,
  `surface=spawn_death_scan`) — the storm's false death from an ABSENT truth
  plane;
- **the accounting pin**: `failure_count=2` against `attempts=1` after the
  second sweep — the SAME episode counted twice (the gate deleted; the
  storm's live 6-vs-3 shape).

Leg A passes on the pre-fix tree (a REGISTERED, turned worker is answered
truthfully even by the pre-fix mappings — the false fire is the ABSENT shape,
which is exactly what leg B isolates); leg C is unreached behind leg B's reds.
The evidence is recorded in the test file's header (`BORN-RED EVIDENCE`).

### §3.2 The FailureAccounting born-red matrix (scratch copies, none committed)

| Run | Mutation | Result |
|---|---|---|
| committed | — (post-fix shape) | GREEN: 304/1,624, complete, 0 errors |
| **M0** | the gate deleted (`GatedCount == failures + 1`) | **AccountingSanity RED** (rc=12): claim(registry=absent) → PhantomReap (failures 0→1) → RC1Reclaim (failures 1→2) with attempts=1 — the storm's chain, on the ABSENT ghost |
| **M1** | the pre-fix VERDICT mappings restored (DeposeEscape widened to `{absent, deleted}` + the witness minted on the absent consult) | **NoVerdictFromUnknown RED** (rc=12): the absent-consult false fire terminals a row the truth plane never saw |
| M1 cross-run | M1 with `NoVerdictFromUnknown` removed from the cfg | AccountingSanity GREEN (444 distinct, complete, rc=0) — the gate is arm-agnostic; the accounting and verdict disciplines are independent |
| **M2** | both | **NoVerdictFromUnknown RED** (claim → Tick → DeposeEscape-on-absent) |
| M2 cross-run | M2 with `NoVerdictFromUnknown` removed from the cfg | **AccountingSanity RED** (claim → PhantomReap → RC1Reclaim, failures=2 vs attempts=1) — both paths red together |

M1's authored mutation is the VERDICT mapping only: the committed phantom arm's
action on the ABSENT registry is the ghost RECLAIM (production's own NOT EXISTS
shape) — a reclaim, never a verdict — so "restore the arms fire on absent" would
be a change to committed shape, not a restoration (the round-0 review's
correction, §4).

## §4 The round-0 review's corrections (applied)

- **The PhantomReap guard was inverted** (the round-0 correctness finding):
  the model fired on `{presentQuiet, deleted}` while production's phantom arm
  (`pkg/board/phantom_reap.go:146-153`) reaps owners whose session_index row
  is ABSENT (`NOT EXISTS … deleted_at IS NULL` — the never-registered ghost,
  the storm's exact precondition, which the e2e's own leg B pins at
  failures=1) and NEVER reaps a present-quiet owner (a live row resolves the
  owner). Fixed to `{"absent", "deleted"}`; the header's fidelity claim,
  the reclaim/verdict split (the phantom's absent-action is a RECLAIM, the
  verdict-shaped `DeposeEscape` structurally refuses absent), and M1's
  premise re-authored to match; the matrix re-run (§3.2); counts unchanged
  (§2).
- **The e2e born-red evidence recorded** (the round-0 test-integrity
  finding): §3.1 — the red run against the reverted tree, first-hand, now in
  the test file's header.
- **The worklog added** (this file; the round-0 rule:9 finding).
- **The dead `IsZero` disjunct dropped** (the round-0 rule:2 finding):
  `healthTruthPlane`'s query COALESCEs `max(updated_at)` to `'epoch'`, never
  the zero time; `neverRegistered` is the `rows == 0` check alone.

## §5 The scope note

The spawn-error class (the C1 fleet-cap / gateway 429 refusals burning
attempts at boot) is OUT of the model's scope — the provider-availability
retry budget (#2420 item 2) is a different lever. The tla2tools jar and the
M0/M1/M2 scratch copies stay uncommitted (the house born-red pattern).
