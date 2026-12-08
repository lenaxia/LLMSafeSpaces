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

---

## R2 (review round 2 — the I4 rev contract)

The reviewer's correctness finding: `refreshEnv` stored the sidecar's served `Rev` verbatim and `SpawnEnvState` reported it as `SpawnedRev` — the opposite of the documented I4 contract ("the supervisor derives spawned_rev from the delta IT applied — never from this Rev field"), with a downstream chain that certifies convergence (control socket → healthz → CRD `SecretsDelivery.SpawnedRev` → `classify()`).

**The fix (the opencode `composeChild` translation):**
- `refreshEnv` records only the served rev's ANCHOR PREFIX (`anchoredPrefix` — the `<seq>:<manifestHash>` identity); the content segment is a claim, never truth.
- The derived rev is computed at CHILD BUILD time: `cfg.envProvider` became `func(parent []string) []string` — `currentSpawnEnvFor` receives the assembled parent env, resolves the EFFECTIVE delta (`effectiveDelta` parity — parent-wins), renders the pairs, and records `anchoredSpawnRev(anchor, spawnDeltaRev(effective))`. A skewed served rev is ignored; parent-shadowed keys drop out of the rev; a push-only state (no build) claims no spawn; a failed pull never advances the rev.

**New pin:** `TestPiRefreshEnv_SkewedServedRevNotTrusted` (the `TestAdapterComposeChild_RecordsEffectiveRevNotServerRev` twin) — a deliberately-wrong served rev never reaches `SpawnedRev`, and a platform-shadowed key does not count into the effective revision. `TestPiRefreshEnv_AppliesDeltaToChildEnv` now asserts the derived-anchored form; `FailureKeepsLastGoodAndDegrades` asserts the rev describes the last build, not a failed pull.

Born-red: pre-fix the pins are un-compilable (the delivery surface and the provider signature did not exist); post-fix the full `cmd/workspace-agentd` suite is green except the two pre-existing `TestSupervisePiSubprocess` sandbox-signal failures (verified pre-existing at the parent, unrelated).

## R3 (review round 3 — the revocation rev)

The empty-delta early return in `currentSpawnEnvFor` skipped the rev recomputation the twin performs unconditionally: a correctly-revoked pi workspace would report a stale `SpawnedRev` over the revoked set forever (permanent seq divergence in the convergence chain). Fixed by composeChild parity — the `effectiveDelta`/`spawnDeltaRev` recomputation runs at every provider call, so the revocation build records `anchoredSpawnRev(anchor, spawnDeltaRev(nil))`. `TestPiRefreshEnv_EmptyDeltaIsRevocation` now asserts the derived empty rev (born-red: the pre-r3 early return leaves the stale claim).

## R4 (review round 4 — the boundary-parity over-claim)

The exec-boundary guard (piChildCmd drops `OPENCODE_SERVER_PASSWORD` pairs — a user-bound pair with that name passes the validation blocklists) was not mirrored into the rev derivation: the derived hash counted a pair the child never received. The twin avoids this structurally (its parent env carries the password, so parent-wins shadows it out of delivery AND rev); the pi parent deliberately filters the password, so the exclusion is now explicit on both sides — `delete(effective, "OPENCODE_SERVER_PASSWORD")` before the rev computation. Pinned by `TestPiRefreshEnv_PasswordKeyExcludedFromDerivedRev` (born-red: the pre-r4 rev over-claims). Also gofmt-clean at this head (the r4 advisory).
