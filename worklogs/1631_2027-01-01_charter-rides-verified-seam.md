# Worklog — the detached charter rides the verified seam client (tsk-rugged-railroad-wounds)

PR #2835. On the self-hosted CI runners,
`TestPin_MS_V2Generation_FreshSpawnStampVerification` failed in run
53171693333 (job 164655528529, PR #2590) at `model_stamp_pin_test.go:400`:
rowSeq=3, promptSeq=1, so a charter `POST /api/session/ses_1/prompt` was
served before the stamp verification's `GET /api/session/ses_1`. The story
asked whether agentd can send a board worker's charter before it verifies
the model stamp.

## Objective

1. Trace the spawn path (model apply, stamp verification, charter) on
   opencode 1.x/2.x and pi, and decide whether the charter can get ahead of
   the verification.
2. If it can, fix the ordering in agentd with bounded waits only.
3. Make the pin deterministic: fake-side sync points, plus a negative check.
4. Prove it: `-count=200 -race` at default GOMAXPROCS, at `GOMAXPROCS=2`,
   and under a starved CPU.

## Finding

- **Within one spawn the order was already strict.** `execAgentNode` runs
  the model apply (`SessionSetModel`) and the verification
  (`SessionModelStamp`) synchronously on the request goroutine. There is no
  async verify and no retry loop around them. A failed verification writes
  `model_apply_failed` and returns before the board-worker arm launches the
  detached charter. pi goes through the same seam calls in the same order.
- **Across spawns, the charter could land on another harness.**
  `dispatchAgentMessageDetached` called `seamClientWithPassword(password)`
  when its goroutine started. That reads `getAgentAddr()` and the 2.x
  generation latch at that moment. So a goroutine that started late sent its
  charter to whatever harness the process pointed at by then.
  - In CI, every fake names its session `ses_1`, so the previous subtest's
    charter landed on the next subtest's fake. It arrived at served index 1,
    before that fake's own apply (index 2). The synchronous path cannot
    produce that order.
  - On a pod, a spawn that straddles the boot latch flip (V1 to V2) could
    verify on one generation client and send its charter on the other. This
    is the real product bug.

## Decisions

- One seam client per spawn (`spawnSeam`) carries the apply, the
  verification, the detached charter, and the synchronous DAG send. The
  detached delivery takes that client as a parameter and never re-resolves
  it.
- `startBoardWorkerCharter` is the only place the charter is launched, and
  it is reached only after a green verdict. `charterLaunchHook`
  (`atomic.Pointer`, nil in production) lets the tests see a launch
  synchronously.
- No new waits. The charter keeps its 2 h bound. The fake's row gate is
  capped by `rowGateBound` (10 s), so a test that never releases it fails
  instead of hanging.
- The pin is now causal, not positional. The fake holds the verification's
  row read open. While it is held, the pin asserts no charter launch, no
  charter on the wire, and no spawn answer. Charters are attributed by the
  dispatch's dedupe key, and the fake records whether the row read had been
  answered when each charter arrived.
- Negative checks:
  - `TestPin_MS_V2Generation_ChartersAfterVerification_MutantNegative`
    runs the production helpers with the charter launched first, and
    reddens on every run by construction.
  - `TestPin_MS_DetachedCharter_RidesTheVerifiedHarness` re-points the
    process at a second harness before the launch; the charter must still
    land on the verified one.
  - `scripts/model_stamp_order_mutation_matrix.sh` builds four real product
    mutants.
- Review round 0: the matrix counted any non-zero `go test` exit as RED, so
  a mutant that failed to build would have looked like evidence. It now
  counts RED only when the log carries a `--- FAIL: TestPin_MS_` assertion.
  Any other failure is reported as `NO ASSERTION` and fails the matrix, and
  every run keeps its own log. `scripts/model_stamp_order_mutation_matrix_script_test.go`
  pins this: it runs the real script with a stub `go`, and it reddens on the
  pre-fix script.

## Tests run

All soak runs used a prebuilt `go test -c -race` binary, running the four
ordering pins with `-test.count=200` on a 16-core host.

| run | setup | result |
| --- | --- | --- |
| A | default GOMAXPROCS, cores 1–15 | 800/800 pass (306 s) |
| B | `GOMAXPROCS=2`, cores 1–15 | 800/800 pass (303 s) |
| C | `GOMAXPROCS=1`, `taskset -c 0`, 6 busy-loop hogs pinned to the same core | 800/800 pass (364 s) |

Mutation matrix at COUNT=20:

- M1 (charter before the apply): RED 20/20
- M2 (charter between the apply and the verification): RED 20/20
- M3 (charter after a failed verification): RED 20/20
- M4 (lazy harness resolution, the root cause): RED 20/20

Spot-checked that M1 and M4 fail on the intended assertions.

## Files modified

- `cmd/workspace-agentd/workflow_execute.go`: `spawnSeam`,
  `startBoardWorkerCharter`, `charterLaunchHook`, and the seam-parameterized
  apply, verify, and detached delivery.
- `cmd/workspace-agentd/workflow_agent_node_model_test.go`: fake sync
  points (row gate, charter arrivals, `promptArrived`), the launch probe,
  and `charterOrderViolations`.
- `cmd/workspace-agentd/model_stamp_pin_test.go`: the deterministic
  positive pin, no-launch assertions on every refusal subtest, the mutant
  negative, and the harness-bound root-cause pin.
- `cmd/workspace-agentd/charter_dispatch_metrics_test.go`: the new
  `dispatchAgentMessageDetached` signature.
- `scripts/model_stamp_order_mutation_matrix.sh` and
  `scripts/model_stamp_order_mutation_matrix_script_test.go`.
- `CHANGELOG.md`.
