# Worklog — topology loop-set parity guard (#2688 Gap 2, tsk-salted-signal-mines)

## Objective
A `-short` unit test that fails when a loop is started in one agentd topology
(single-container `main()`, sidecar-opencode, sidecar-pi) but not another,
unless `topologyLoopExceptions` carries an entry with a reason. This is the
guard that would have caught the 2026-12-29 P0 (#2688): the opencode sidecar
never started `startBoardPresencePublisher`.

## Seam decision
Gap 1 (#2694, the shared authority-loop table) has not landed, so the loop
sets are built by a `go/ast` walk of the entry points
(`cmd/workspace-agentd/topology_loop_parity_test.go`). No boot, about 60 ms.

## Assumptions and how each was validated
| Assumption | Validation |
|---|---|
| Loop starters follow a naming convention (`start*/maybeStart*/run*/watch*/install*`, or `*Loop/*Start/*Sweeper/*Poller/*Watchdog/*Trimmer`). | The printed loop sets were checked by hand against `main()`, `runSidecarCommand`, `armSidecarAuthorityLoops`, the pi wiring and the notifier/eventbus helpers. Event hooks (`on*`, e.g. `onOpencodeGenerationStart`) are excluded: they react to a boundary and start nothing. |
| Wiring is reached through `arm*`/`wire*`/`build*Deps` helpers and `*LoopStarters` tables. | The walk descends into them; table fields count only where invoked (`l.publisher(ctx, a)` under `!piWorkspace`). |
| `piWorkspace` branches decide the sidecar leg. | `if piWorkspace` / `if !piWorkspace` resolved per topology, including inside helpers whose parameter has the same name. |
| Methods can be loop starters. | Review r1 found `stager.startStagingSweeper` (sidecar-only, method) unseen by r0. The walk now records method **calls** (not method values such as `legacyScrub.runOnce`). One exception row was added. A scope grep found no other method-call starter in the walked code. |
| `main()`'s subcommand dispatch is not single-container mode. | Prologue `if` blocks ending in `os.Exit` are skipped. |

## Red demos
- CI: draft PR #2697 (commit `5ac01830f`, never merged) replaces the sidecar
  table's `publisher: startBoardPresencePublisher` with a no-op. Its
  `Test (-short, with coverage)` job failed on `TestTopologyLoopParity`:
  https://github.com/lenaxia/LLMSafeSpaces/actions/runs/52464110794/job/162419283631
- In the suite: `TestTopologyLoopParity_RedWithoutSidecarPresencePublisher`
  (publisher dropped from the table AST) and `TestTopologyLoopParity_SeesMethodStarters`
  (exception row removed → flagged; `stager.startStagingSweeper` call deleted →
  stale exception; a method value is not a start).
- Local mutation: deleting the `stager.startStagingSweeper` call in
  `sidecar_mode.go` turns `TestTopologyLoopParity` red
  (`startStagingSweeper: exception for a loop no topology starts`).

## Known gaps (listed, not hidden)
`boardPressureLoop`, `startRelayLiveness`, `startBootTurnReplay` are
single-only and carry **KNOWN GAP (#2694)** reasons.
