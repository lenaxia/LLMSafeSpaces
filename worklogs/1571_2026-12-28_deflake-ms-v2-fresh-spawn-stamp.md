# De-flake TestPin_MS_V2Generation_FreshSpawnStampVerification (the snapshot raced the detached message read)

2026-12-28 · branch `fix/ms-stamp-pin-flake` · task tsk-elder-inn-invokes
(incident: PR #2587's `Test (-short, with coverage)` red on attempts 1 and 2, green on attempt 3)

## §1 The incident

```
--- FAIL: .../opencode_2.x:_a_fresh_modeled_spawn_completes_—_the_row_surface_answers_pre-charter
    model_stamp_pin_test.go:374: Should not be: -1
    the detached delivery awaited its turn: [POST /api/session POST /api/session/ses_1/model GET /api/session/ses_1 POST /api/session/ses_1/prompt]
```

#2587 touches only `api/internal/workflows` and `api/internal/handlers/workflows*`,
so it can't reach this code path. On main (76d3d5433) the test passed 20/20 at
`-count=20` and 900/900 at `-count=300 -cpu=1,2,4` on an idle pod. That rules out
a main regression.

## §2 The race

`waitForCharter` returns as soon as the harness has recorded the charter's
`POST /api/session/ses_1/prompt`. The detached delivery's
`GET /api/session/ses_1/message` comes from `awaitTurnEndV2`. That is a separate
request, and the client sends it only after the prompt's response reaches it. The
test then took `h.served()` with no synchronisation. Under CI load (the whole
package running with coverage) the snapshot sometimes landed before the read.

A deterministic reproduction: a temporary 50ms sleep at the top of
`awaitTurnEndV2` (pkg/agent/opencode/loopback_v2.go) fails the subtest 10/10 with
the same served list as CI. With the fix applied, the same probe passes 10/10.

## §3 The fix (test synchronisation only; no assertion changed)

A new helper, `waitForServed`, waits (bounded at 5s) until the harness has served
`GET /api/session/ses_1/message`, and only then takes the snapshot. All the
ordering assertions are unchanged (apply < row < prompt, row < message read). If
the read never happens, the helper returns quietly and the existing `NotEqual -1`
assertion still fails with the served list.

Evidence: `go test -short -count=50 -run TestPin_MS_V2Generation_FreshSpawnStampVerification ./cmd/workspace-agentd/` passes.
