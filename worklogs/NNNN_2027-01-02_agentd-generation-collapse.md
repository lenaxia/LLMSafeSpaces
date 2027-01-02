# Worklog: collapse agentd's opencode generation branches (PR 3)

Story `tsk-daring-council-greets`, PR 3 (#2842), stacked on PR 1 (#2837),
which made `serverGenerationV2` / `ocAskGeneration.v2` constant true and
refuses opencode 1.x at boot.

## Decisions

- Every generation branch keeps its 2.x body byte-for-byte and loses the
  V1 branch; `*V2`-suffixed helpers keep their names (no rename churn).
- `refuseUnsupportedServerGeneration` / `probeServerGeneration` stay: they
  are the boot 1.x refusal, not a dispatch.
- The 429 reserve (`Admission429Budget`, `policy429`) stays so the
  delivery deadline is unchanged; the 2.x admitter never retries a 429,
  so the reserve is now idle (commented).
- `fetchFreeModels` (the relay injector) still hand-rolled the deleted 1.x
  `GET /provider`; on 2.x that route is the HTML shell, so the relay never
  injected (review r1). It now reads `GET /api/provider` (opencode loaded)
  and `GET /api/model` (free = every cost tier's input is 0), with the
  relay tests on the 2.x routes.
- `tests/harness/localspawn/localspawn.go`: comment + `PromptCount`
  wiring only (the boot-evidence note named the deleted latch).

## Deleted tests (1.x only)

`admitter_v1_mcp_test.go`, `admitter_mcp_e2e_test.go`, the admitter V1-path
and V1 429-loop rows, the actor's V1 route rows
(`LegacyFormsUnchanged`, `SessionVerbs_WireShapes` V1 half,
`CreateSession_TranslatesFixture`, `Send_TranslatesFixture`,
`DeleteSession_NotFoundTyped`), the three `TestPresenceTail_V1_*`,
`TestZombieSweepLivePod`, `TestBootCredentialSweep_NotV2SendsNothing`,
`turn_resume_1732_integration_test.go` (real-binary 1.x routes → 405; the
2.x severance twins cover it).

## Known leftovers

- `fetchSessionPromptTokens` (fillGaps) reads a 1.x-only route: 0 on 2.x.
- `PatchSessionPart` (zombie settle) has no 2.x route: counted
  `patch_failed`.
- The 1.x event arms in `turn_resume.go` / the tracker sit behind type
  switches a 2.x frame never matches.

## Tests run

`go build`, `go vet` (both tag sets), gofmt, golangci-lint, repolint;
`go test ./cmd/workspace-agentd/` (env -i; the pi-supervisor port-4099 and
parity-gate rows are sandbox-only failures) and `-tags integration`
against a real 2.5.1 binary; `-tags integration ./tests/harness/...`.
