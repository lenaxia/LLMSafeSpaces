# Worklog: #2245 — pi children receive env-class credentials (the spawn-env pull/push twin)

**Date:** 2026-12-08
**Related:** #2245 (this fix), #2226 (the file-class twin whose pattern this follows), #2240 (the belt fix this shares a delivery chain with), the live investigation (paste.thekao.cloud/mike/6dd53b01739f4a3aa3688dc83b8615e2, workspace 08d4585f)

---

## The defect (observed live)

Every pi child — including sessions spawned after the 0.44.33 rollout that landed file-class delivery — ran without the env-class credentials, while the agentd served them one authenticated localhost call away:

```
$ env | grep -c 'AGENTIC_ACTOR\|GH_TOKEN'      # my session
0
$ for p in <pi child pids>; do ... /proc/$p/environ ... done
env vars present = 0    # ×9, including the newest spawn
$ curl -u opencode:*** http://127.0.0.1:4097/v1/spawn-env
{"env":{"AGENTIC_ACTOR_CODER_APPID":"…","GH_TOKEN":"ghp_…"},"rev":"38:…"}
```

README-LLM.md's own convention instructs agents to read `AGENTIC_ACTOR_CODER_APPID` from the environment; no pi session could. During the #2240 investigation this session recovered the values by manually authenticating to the agentd's spawn-env endpoint — the workaround every pi session needed.

## Root cause

The env twin of pre-#2226's file gap. `piSupervisorProc.SetSpawnEnv` dropped the control-socket push ("deliberately NOT injected"), nothing ever pulled `/v1/spawn-env`, and `SpawnEnvState` returned the zero report ("the env family stays unclaimed") — a silent degrade hiding a dead delivery.

## The fix (the #2226 pattern, env class)

1. **The pull** (`refreshEnv`, riding `beforeSpawn` beside the files pull — every child build + self-heal (no boot pass: `SpawnedRev` must not claim a spawn that has not happened; the first pull lands with the first child build)): one bounded pull of `/v1/spawn-env` over the same §D1 seam and credential, folded into the in-memory last-good delta. A successful pull INCLUDING AN EMPTY DELTA becomes current (I12: absence is the delete — revocation without a restart); a failed pull keeps last-good and latches the typed reason; the next pass heals.
2. **The live provider** (`cfg.envProvider`, read at EVERY child build): the policies hold cfg by value, so the delta flows through a closure reading the supervisor's live state — a by-value copy can never serve a stale credential set. `piChildCmd` appends the pairs after the process env with the bridge-password guard (a pi child has no HTTP surface and must never see the workspace credential — the os.Environ filter's rule, extended to the provider path).
3. **The push** (`SetSpawnEnv` honored): the control-socket delta becomes the last-good set; the next build serves it, the next pull re-syncs. Env applies at process start — opencode's own contract semantics; no blanket child restart.
4. **Honest state** (`SpawnEnvState`): the env family is now claimed — `SpawnedRev` from the pull, `Degraded`/`Reason` when the last pull failed (never the silent zero report the issue was filed on).

## Born-red pins

- `TestPiRefreshEnv_AppliesDeltaToChildEnv` — the acceptance pin: the served delta reaches the child build's environment (was: zero vars in every child), sorted pairs, after the process env.
- `TestPiRefreshEnv_EmptyDeltaIsRevocation` — I12 on the pi arm.
- `TestPiRefreshEnv_FailureKeepsLastGoodAndDegrades` — loud degrade + typed reason + heal; the state reader reports both.
- `TestPiSupervisor_SetSpawnEnvStores` — the push contract: next child build serves the pushed set.
- `TestPiChildCmd_DropsBridgePasswordFromProvider` — the credential guard.

Born-red proof method: `git stash` of the implementation files → the pins cannot compile against the pre-fix tree (the delivery surface — `envProvider`, `refreshEnv`, the accepted push — did not exist); restored, all green. The live evidence (all pi children at 0 vars) is the runtime red.

## Tests run

- `go test ./cmd/workspace-agentd/ -count=1` — green except the two documented pre-existing `TestSupervisePiSubprocess` shutdown failures (sandbox signal handling; unrelated, previously verified identical on the pristine tree).
- `go test ./pkg/agentd/secrets/ -count=1` — green (the #2240 belt untouched by this diff).

## Next steps

- Deploy: once this ships, pi sessions inherit `GH_TOKEN`/`AGENTIC_ACTOR_CODER_APPID` at spawn — the manual-endpoint workaround retires.
- The env twin leaves no on-disk trace by design (design 0057 I7 — supervisor memory only).

## Files modified

- `cmd/workspace-agentd/pi_rpc.go` — `envProvider` on the spawn config + the guarded append in `piChildCmd`.
- `cmd/workspace-agentd/pi_supervisor.go` — env state, `refreshEnv`/`currentSpawnEnvPairs`/`setSpawnEnv`, the beforeSpawn composition, the wiring, the honored push, the honest `SpawnEnvState`.
- `cmd/workspace-agentd/pi_spawn_env_2245_test.go` — the five pins.
