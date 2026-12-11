# Worklog: the idle-child attach leak — the reap sweep + the archive-wired release (#2265's missing shrink legs)

**Date:** 2026-12-11
**Story:** tsk-heavy-igloo-speeds (project pi-fleet-memory, epic "The idle-child attach leak — bound the pi child fleet by subscription truth")
**Branch:** `fleet/idle-child-reap` from `origin/main` @ 750686bd3 (worktree `/workspace/lls-fleet-mem`)
**Status:** Complete — the two shrink legs (the idle reap sweep + the archive-wired release) + the fleet observability line, 12 pins (6 born-red via four in-place mutation runs, 6 guard/negative/wiring pins), full agentd suite matching the pristine base exactly, gofmt/vet clean. **Review round 1 landed** (the resumption below): the automated PR review's one merge-gating finding — the sweep's mid-pass race — remediated with the pre-release guard re-read + the born-red pin `TestIdleReap_MidPassCommandNotReaped`, plus two pre-existing -race hygiene folds in this PR's own new tests; every gate re-run.
**Evidence gist:** https://paste.thekao.cloud/mike/bdf38fe3610f49c3ad92da33b02e179e (this worklog + the pin/mutation/suite evidence; branch `fleet/idle-child-reap`)
**Resumed session:** the prior implementer (misty-verdict-covers) died mid-turn at 05:43 — a casualty of the incident this story fixes: three worker sessions died at 871M available while the attached-children count ran 54→155 and the fix sat half-landed in the worktree (its last command, the post-mutation `gofmt -w`, aborted mid-run). This session (07:24Z) reclaimed the story, verified the in-flight tree (code + pins + born-red mutations already complete), finished the interrupted gofmt, re-ran the pin families on the rebased head, executed a full-suite A/B against a pristine base worktree, and landed the docs/PR.

---

## Objective

Bound the pi child fleet by subscription truth — give the fleet the SHRINK legs #2265 never built (admission bounded the mint; nothing ever retired an attached child):

1. **The idle reap sweep** — the supervisor releases a child with no turn activity for a bounded, configurable TTL; re-attach on demand is existing bridge semantics (the #1627 reversible contract untouched).
2. **The archive-wired release** — the archive flag's arrival at the pod drives the bridge's release leg (the #2265 M1 endpoint, design 0076 §3.5 — built, never called on the user/agent archive path).
3. **The never-prompted grace** — a spawned child whose prompt never arrived releases after a grace window (same mechanism as the idle reap).
4. **Observability** — the child count vs the cap lands in statusz/healthz.

Constraints: #1627 (archive read-only, transcripts survive every path) holds; the v0.44.37 admission control + memory guard pins stay green (this story ADDS the missing release/reap, it does not re-litigate admission); `TestSupervisePiSubprocess`'s known sandbox-signal failures are unrelated.

## The live evidence (the incident, completing in real time while the fix was written)

This pod (pi workspace 08d4585f, v0.44.38, supervisor boot 2026-12-11 04:00) IS the incident — the story's charter measured 53 children at 04:46, and the arc completed while the fix sat in-tree:

| When (2026-12-11) | Observation |
|---|---|
| 04:00 | supervisor boot; **21 children within 90s** — the browser reconnect storm re-attaches the whole sidebar through the SSE default-attach |
| 04:40–04:42 | 21 more children re-attach |
| 04:46 | charter's measure: **53 live `pi --mode rpc` children**, ~110 MiB RSS each ≈ 5.8 GiB of the 8 GiB cgroup; only ~6 sessions ACTIVE; **47 of 53 children have NO transcript file** |
| 05:16:50 | the story chartered |
| 05:2x | the implementer's re-measure: 54 live children, ~88 MiB RSS avg ≈ 4.7 GiB — the same 47-without-transcript shape |
| 05:23 | attached-children count: **54** |
| **05:43** | **three worker sessions die mid-turn under the pressure** — including misty-verdict-covers, the story's own implementer (its final gofmt aborted; the worktree kept the code) |
| 07:05 | attached-children count: **155**; available memory **871M** |
| post-07:05 | the operator hand-releases **154 children** via the bridge's `POST /v1/pi/sessions/{id}/release` — the #2265 M1 release leg, driven BY HAND because nothing in the product drove it; memory recovers to **8.3G** |

The growth driver, observable in the released population: the children were mostly **transcript-less/stale sessions held by SSE subscribers** — exactly the two populations the reap sweep (never-prompted grace + idle TTL) and the archive-wired release retire. The operator's manual mitigation IS this story's mechanism, minus the wiring; the wiring is what this change lands.

## Root cause — three growth drivers, one missing shrink

1. **The SSE default-attach.** The bridge's `/v1/pi/sessions/{id}/events` attaches a child BY DEFAULT (`attach=0` is the opt-out — pi_bridge.go's own comment: "Attach so a session nobody prompted yet has a live child to prompt"). The sidecar's own event pump is no-attach (#2165), but every OTHER subscriber (the frontend's per-session streams, the subscriptions manager's pumps, chat replays) attaches and KEEPS a child; the reconnect storm at pod boot re-attaches the entire sidebar.
2. **Archive never releases the pod-side child.** The Archive handler the agentd MCP `session_archive` tool drives (api/internal/handlers/pod_session_archive.go) sets the DB marker + publishes SessionArchived to the proxy — but nothing in the sidecar called the bridge's release endpoint. The board's terminal auto-archive (#2265 M1) calls only the platform-side leg (api/internal/app/board_archive.go — the ONE caller of HarnessRouter.Release). An archived session's child held its ~88-110 MiB until the next pod restart.
3. **Never-prompted children are never reaped.** A `create_session` whose prompt never landed (board worker spawn churn, failed admissions) leaves a spawned child with no transcript, no turn, forever — 47 of the 53 at 04:46.

#2265 bounded ADMISSION (auto-archive + workspace cap + memory guard) — but the population regrew within minutes of every pod boot because nothing ever SHRANK the live fleet.

## The fix (19 files, +1461/−34; 4 new)

### The reap sweep — `cmd/workspace-agentd/pi_reap.go` (NEW, 207 l)

One pass per `healthPass` tick releases every attached child that satisfies ALL of:

- **NOT busy** — the aggregator's settle-contract busy truth (an in-flight turn is never reaped; `agent_settled` is the only idle transition — pi_state.go's recorded contract);
- **no recent command** — a command that arrived through the HANDLE (the bridge's rpc path: `supervisedPiChild.Call/CallRaw` → `noteExternalCommand`) within the idle TTL marks the child spoken-for. This is the **prompt-race guard**: between the prompt's arrival and its first transcript write the child is not yet busy and the transcript is not yet fresh — without this guard the sweep could reap a child mid-prompt. The supervisor's own health polls deliberately do NOT stamp it (they go straight to the child, never through the handle) or the fleet would never idle;
- **no transcript writes** — the session's persisted `.jsonl` mtime is older than the idle TTL (a never-written transcript means the prompt never arrived);
- **the never-prompted grace** — a child with NO transcript file is measured from its `attachedAt` (the map-entry moment, set once at Attach — a crash-respawn does NOT reset it, so a crash-looping never-prompted child still drains at grace) against the shorter grace window.

Release is the policy's existing leg: the rpc.md graceful ladder (stdin EOF first — an in-flight turn completes — then bounded grace, SIGTERM, SIGKILL); the transcript survives untouched; attach-on-demand re-spawns at the next rpc call. The single-process policy does not reap (ONE child by construction — bounded; the no-op is recorded on it).

Knobs (`reapConfigFromEnv`, malformed → default, boot-on-bad-env): `LLMSAFESPACES_PI_IDLE_REAP_SECONDS` (default 900), `LLMSAFESPACES_PI_NEVER_PROMPTED_GRACE_SECONDS` (default 300 — short enough that a storm's never-prompted fleet drains within minutes, long enough that any real subscribe-then-prompt flow never races it), `LLMSAFESPACES_PI_CHILD_CAP` (default 16, observability budget — never gates the sweep; the TTLs are the enforcement). **The zero value is unarmed** (`idleTTL 0`): direct constructions (the posture-test families) and any explicitly-disabled deployment keep today's semantics byte-identical; `newPiSupervisorFromEnv` arms it from the environment.

### The archive-wired release — `cmd/workspace-agentd/pi_fleet_release.go` (NEW, 150 l)

The sidecar's pi branch (sidecar_mode.go) installs `archivedReleaseHook` — each archived id rides the loopback transport's `Release` (the same bridge the event pump's no-attach subscribe uses: `POST /v1/pi/sessions/{id}/release`). A periodic loop (`LLMSAFESPACES_PI_ARCHIVED_RELEASE_SECONDS`, default 60s) fetches the platform's archived set (the existing `fetchArchivedSessionSet` seam — pod-identity auth, silent degrade) and hands **EVERY archived id to the hook each pass**: releasing is idempotent bridge-side (an unknown/stopped session succeeds), so the full-set-every-pass shape is self-healing — a failed release (bridge restarting) retries on the next tick without diff state, and the reconnect storm at pod boot converges within one interval. Releases ride a bounded, detached context (30s, `context.WithoutCancel`) so a slow graceful ladder never holds the tick.

The #1627 reversible contract holds on every path: the release is never destructive (the bridge's `handleSessionRelease` stops the child and KEEPS the `.jsonl`), the SSE stream stays open (the hub fans out from the aggregator, which needs no child for reads), history stays viewable, unarchive + a new prompt re-attaches on demand. Opencode sidecars install NO hook: the loop stays unwired there (no per-session processes — Release is the documented no-op; starting the fetch loop would be pure platform traffic).

### Observability — `PiChildFleet{live, cap}` (pkg/agentd/types.go)

The count-vs-cap line lands on healthz (`healthzHandler`'s new `piChildFleetSnapshot` — cached from the harness-status store's last poll, the US-22.1 no-I/O contract; nil on opencode pods and before the first poll — no evidence is not a fleet), statusz (`piStatuszResponse`), and the bridge's `handleStatus` (the same surface the API status checker reads). Never affects `Healthy` — a fleet over budget is a reap/admission question, never a liveness one. The incident's debuggability gap (53-vs-6 was a manual `ps` discovery; 54→155 was invisible until workers died) closes: `ChildrenLive` is the supervisor's live-process truth (`SetLive`), distinct from the session-row count statusz also renders (which includes persisted-but-unattached rows).

## The born-red pins (12) and the mutation runs (4)

`pi_reap_test.go` (7) — the sweep family, driven at the policy layer on the scripted-fixture rig:

| Pin | Proves |
|---|---|
| `TestIdleReap_DropsFleetToActiveSet` | **the charter's pin 1**: N attached children where N−1 go idle → after the TTL the child count drops to the active set |
| `TestIdleReap_BusyChildNeverReaped` | the settle-contract guard: a mid-turn child is never reaped |
| `TestIdleReap_FreshCommandGuard` | the prompt-race guard: a child commanded within the TTL stays (the prompt→first-write gap is covered) |
| `TestIdleReap_UnarmedZeroConfigKeepsSemantics` | the zero-value config is unarmed — direct constructions keep today's semantics |
| `TestReapConfigFromEnv` | the knobs resolve: defaults arm, explicit values honored, malformed falls back |
| `TestHealthPassDrivesReap` | the wiring: the supervisor's health pass drives the sweep |
| `TestReapObservability_BridgeStatusAndStatusz` | **the charter's pin 4**: live vs cap on the bridge status + statusz/healthz surfaces |

`pi_fleet_release_test.go` (5) — the release family:

| Pin | Proves |
|---|---|
| `TestArchivedSessionSSESubscriptionHoldsNoChild` | **the charter's pin 2**: subscribe → archive → child released, and the stream STAYS readable (#1627) |
| `TestReconnectStormDoesNotReattachArchivedAndNeverPrompted` | **the charter's pin 3**: the boot reconnect storm does not re-attach archived or never-prompted sessions (the survivors are exactly the spoken-for set) |
| `TestArchivedReleaseLoop_TicksAndReleases` | the loop wiring: a tick fetches the archived set and hands it to the hook |
| `TestArchivedReleaseHookNil_Inert` | no hook installed (the opencode arm) → the loop is inert, never fetches |
| `TestSidecarPiBranchWiresArchivedRelease` | the construction-site source-scan pin (the harness-no-switch pattern): BOTH the hook install and the loop start ride sidecar_mode.go's pi branch; the opencode arm carries neither |

**Mutation runs (each mechanism severed in place, its pins re-run RED, restored, re-verified green)** — all four run by the prior session at 05:41–05:42 and re-verified green after this session's rebase:

| Mutation | Neutered | Pins RED |
|---|---|---|
| M1 | the sweep (`ReapIdle` returns 0 unconditionally) | `IdleReap_DropsFleetToActiveSet`, `ReconnectStorm…`, `HealthPassDrivesReap` |
| M2 | the release hook (`installPiArchivedRelease` no-ops) | `ArchivedSessionSSESubscriptionHoldsNoChild`, `ReconnectStorm…`, `ArchivedReleaseLoop_TicksAndReleases` |
| M3 | the healthPass wiring (the sweep never driven) | `HealthPassDrivesReap` |
| M4 | the observability fields (`childrenLive`/`childCap` zeroed in the bridge status) | `ReapObservability_BridgeStatusAndStatusz`, `ReconnectStorm…` |

(The remaining six pins are the guards/negatives — their red side IS the mechanism's absence by construction: the unarmed/nil-inert pins assert today's semantics against the armed arms, and the source-scan pin fails the moment the wiring leaves the pi branch.)

## Suites + lint (A/B against the pristine base)

- **Pin families on the rebased head** (this session, `-count=1 -v`): **ok 4.009s** — all 12 pins green.
- **Full agentd suite, this branch** (`go test ./cmd/workspace-agentd/ -count=1 -timeout 20m`, serial, alone): **FAIL 593.429s — the base's identical 8 residuals plus ONE one-off**: `TestSupervisorSubprocess_SpawnPull_RecoveryAndLastGood` (4.28s, the opencode supervisor's spawn-pull recovery family — no file of this diff reaches it) passes **3/3 in isolation** on this branch (12.5s, `-count=3`); the identical one-off was dispositioned as a load flake by the #2252-pi lane on this same pod class (its COORDINATE row records the same test among "a first run's two extra one-offs … pass in isolation AND on the re-run"). No timeout; the parity gate and every touched-mechanism family green.
- **Full agentd suite, pristine base** (origin/main @ 750686bd3, isolated worktree /tmp/base-main, same pod, same command): **FAIL 590.733s** with exactly:
  - 6 × the runner-env GH_TOKEN family (`TestPiRefreshEnv_AppliesDeltaToChildEnv`, `_EmptyDeltaIsRevocation`, `_FailureKeepsLastGoodAndDegrades`, `_PasswordKeyExcludedFromDerivedRev`, `TestPiSupervisor_SetSpawnEnvStores`, `TestPiChildCmd_ParentWinsOnDeltaConflict`) — this session's sandbox carries the agent's own live `GH_TOKEN`; parent-wins correctly keeps it; CI runners pass (the #2261/#2265 lanes documented the same class);
  - 2 × the known `TestSupervisePiSubprocess_{GracefulShutdown,RepeatSignalExitsAtOnce}` sandbox-signal failures (the story's charter: ignore them).
- **Load-contamination ruled out**: one earlier full-suite attempt on this branch (run concurrently with `go vet ./cmd/...` and the `pkg/agent/...` family) additionally redden `TestControlSocketHarnessParityGate` and hit the 10m binary timeout — the parity gate passes in isolation on this branch (**PASS 7.15s**) and the base completed the same suite without either; both symptoms appear only when three heavy suites share this 2-CPU pod, and the base run above (serial, alone) carries neither.
- **Adjacent packages** (`go vet ./cmd/workspace-agentd/ ./pkg/agentd/`; `go test ./pkg/agentd/ ./pkg/agent/...`): vet clean; all ok (agentd, agent, opencode 21.971s, filediff, wire, **pi 0.489s**, systemnotices).
- `gofmt -l cmd/ pkg/` — **clean** (the interrupted 05:43 `gofmt -w` completed first thing this session); `go build ./cmd/... ./pkg/...` — clean.
- The v0.44.37 admission/memory-guard pins are untouched by this change (pkg/board family; no file in this diff reaches the engine's mint path).

## Design choices worth recording (the charter's "justify each choice" ask)

- **The sweep lives at the policy layer, not the bridge.** The policy owns the child map, the busy truth (via the aggregator), and the release leg; the bridge only brokers. A bridge-level sweep would need a second copy of every guard the policy already holds.
- **The transcript mtime is the idle truth** — the same persisted-file scan `ReconcileDir` and the single policy's `switch_session` use; no new state, no new wire, and a never-written transcript is directly observable (the 47-of-53 shape).
- **The health polls must not stamp the command clock** or the fleet would never idle — hence `noteExternalCommand` rides only the handle paths (`Call`/`CallRaw`), never `child.Call` direct.
- **Full-set-every-pass for the release loop** beats diff-tracking: the bridge release is idempotent, so no state machine exists to desync — a failed tick self-heals on the next, and the boot storm converges without boot-order assumptions.
- **The child cap is observability-only**: enforcement-by-kill would race live turns; the memory guard's admission gate stays the mint-side control, and the reap TTLs are the retire-side control — the cap makes both debuggable (the count-vs-cap line the operator lacked while watching 54→155).
- **#1627 preserved on every path**: release is the graceful ladder, never an unlink; the stream stays open from the aggregator; re-attach is one rpc call away.

## Review round 1 (the resumption — the automated PR review's one merge-gating finding)

The PR review landed after the first turn's push (commit `806176d54`), one **robustness** finding at `pi_reap.go:199`: `ReapIdle` snapshots the candidate set + `lastCommandAt` ONCE at pass start, takes the busy map once, then releases candidates sequentially with BLOCKING releases (the 10s graceful ladder) — a prompt or turn start arriving mid-pass for a not-yet-evaluated candidate is invisible to both guards, so the sweep can reap a child that was just commanded or just went busy. The window grows with fleet size (each release can hold ~15s; the 155-child storm drain is the incident-scale case).

**The fix — the pre-release guard re-read (`reapSpokenFor`):** every guard is re-read IMMEDIATELY before the release decision, under the policy lock, against the same child entry —

- **identity**: `reapCandidate` now carries the snapshotted `*supervisedPiChild`; the re-read verifies the map still holds THIS object (a mid-pass release+attach replaced the entry — the snapshot's clocks describe the OLD child, the new entry gets its own pass; a mid-pass release removed it — Release is not re-driven on stale evidence);
- **busy**: the aggregator's settle-contract truth, one cell read under the policy lock — the new `piStateAggregator.busySession(id)` single-cell accessor (the pass-start `busySessions()` map stays the cheap pre-filter);
- **lastCommand**: fresh `lastCommandTime()` — a command through the handle mid-pass stamps the child spoken-for before its first transcript write (the prompt-race guard, re-read; a stamp newer than the pass's `now` reads as a negative age — still spoken-for).

The race window shrinks from pass-duration to the µs between the re-read and `Release`'s own lock acquisition. Two supporting changes: the drain order is now **deterministic** (`slices.SortFunc` by session id — map iteration is random; the storm drain's release log stays diffable pass to pass), and the pass-start snapshot fields are documented as PRE-FILTERS (they still short-circuit the transcript `os.Stat` for obviously-active children; no lock is held across I/O).

**The pin — `TestIdleReap_MidPassCommandNotReaped` (born red, verified):** the first candidate's release blocks (its fake child lingers on stdin EOF — the new `PI_FAKE_EOF_DELAY_MS` fixture knob), and while the pass is parked in that release the later candidate is commanded through its handle mid-pass; the fresh guard re-read holds it. Born red exactly as the review predicted: pre-fix, `actual: 2` — the snapshot-only guards reaped the just-commanded child; green after the fix (the survivor stays counted AND still callable through its handle).

**Two pre-existing -race hygiene folds** (both reproduced on the round-1 head via `git stash` — not caused by the reap fix, but this PR's own new code, and the re-run gates must be green under `-race`):

1. `TestArchivedReleaseLoop_TicksAndReleases` never joined its loop goroutine: it could sit inside `releaseArchivedSetOnce` (reading the package hook) past the test's lifetime, racing the NEXT test's `setArchivedReleaseHook` write — the detector's cross-test finding, reproduced on the round-1 head. Fold: the test now cancels and joins the loop (no production change; the hook's write-once-at-construction discipline is untouched).
2. `TestReconnectStormDoesNotReattachArchivedAndNeverPrompted` under `-race`: **5/5 red on the round-1 head** — the active transcripts' freshness margin (idle 800ms) could not absorb the archived-set pass's two BLOCKING graceful-ladder teardowns plus the 450ms drain window under the race detector's slowdown. Fold: idle 800ms → 3s (the grace<idle relationship the 15m/5m production defaults hold is preserved; every assertion's mechanism unchanged).

**Gates re-run (this round):** `-race -count=1` battery over the reap/fleet-release/storm/wiring families — 3/3 **ok** (~19.5s each); full `go test ./cmd/workspace-agentd/ -count=1 -timeout 20m` — FAIL with **exactly the documented 8 residuals** (6 runner-env GH_TOKEN family — 5 pass under `env -u GH_TOKEN`, the 6th reproduced identically on the stashed round-1 head — + the 2 known `TestSupervisePiSubprocess` sandbox-signal failures), zero new failures, zero one-offs; `./pkg/agentd/...` + `./pkg/agent/pi/...` all ok; `gofmt -l` + `go vet` clean.

## Artifacts

- Branch `fleet/idle-child-reap` (from origin/main @ 750686bd3), pushed — commit 0f1bff9d2 (the mechanism) + this docs commit
- PR: https://github.com/lenaxia/LLMSafeSpaces/pull/2284
- Evidence gist: https://paste.thekao.cloud/mike/bdf38fe3610f49c3ad92da33b02e179e
- New files: `cmd/workspace-agentd/{pi_reap.go, pi_reap_test.go, pi_fleet_release.go, pi_fleet_release_test.go}`
- Modified (15): pi_policy.go, pi_state.go, pi_supervisor.go, pi_bridge.go, healthz.go, server.go, sidecar_mode.go, harness_driver.go, pkg/agentd/types.go + the six healthz-handler test call-site files (the new snapshot arg)
