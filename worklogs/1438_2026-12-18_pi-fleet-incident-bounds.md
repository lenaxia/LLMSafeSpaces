<!-- filename: 1438_2026-12-18_pi-fleet-incident-bounds.md (the local number is the
     post-rewrite renumber-all's assignment — 1438, next free at commit time; the
     merge bot assigns the canonical number at merge, and the renumber-all
     self-heals a collision. The sibling tier-lanes worklog was renumbered the
     same way and now rides as 1432_2026-12-17_2387-tier-lanes.md.)
     Evidence grading used throughout: MEASURED (observed,
     pointer given) / CODE (verified in-tree at a35fe1925) / INFERRED (arithmetic
     or reasoning from measured facts, marked) / ESTIMATE (unverified magnitude) /
     UNOBSERVABLE (evidence destroyed — recorded as a limitation, never as fact). -->

# Worklog: the pi fleet incident's bounds — orphan release, hard cap, direct archived release, admission backstop, dispatch counter (#2265)

**Date:** 2026-12-18
**Session:** the 2026-12-18 OOM-crash-loop incident on workspace `b7e9c337` — root-caused from pod logs + the incident DB, fixed with five bounds (D orphan release, C1 hard fleet cap + 429, C2 supervisor-direct release, E admission CRD backstop, F dispatch counter), committed as `a35fe1925` on `fix/pi-fleet-incident-2026-12-18`. Not merged; images not rebuilt; ops follow-ups open.
**Status:** Complete (code lane) — ops lane open (see Blockers)

---

## Objective

Stop the fleet-growth class realized on 2026-12-18: workspace `b7e9c337`'s pod OOM-crash-looped (~8 min per cycle on 8Gi) while its pi child fleet grew to 122–191 live children — against a `maxActiveSessions` of 5 and a board `WorkerCap` of 8. Every claim in this worklog is graded and carries its evidence pointer (Rule 7); claims whose evidence is destroyed post-suspend are marked UNOBSERVABLE, not asserted.

The incident is the #2265 class recurring (design `design/0076_2026-12-10_fleet-lifecycle.md`; the 2026-12-11 instance is worklog 1374 / COORDINATE.md's tsk-heavy-igloo-speeds row). **Stated assumption (validated):** the commit cites no issue number, so this worklog anchors to **#2265** — every fix's in-code comment pins it (`pkg/board/archive.go`, `pkg/board/admission.go`, `pkg/board/depose.go:267`, `cmd/workspace-agentd/pi_policy.go`) and the pin family is `fleet_lifecycle_2265_pins_test.go`. If the 2026-12-18 instance got its own issue, the PR description carries it (flagged in Next Steps).

---

## Work Completed

### The incident (what was measured, and what was not)

- **MEASURED** (pod events, captured in-window): the `b7e9c337` pod crash-looped on `OOMKilled` (exit 137) at a **~8-minute cadence** on an 8Gi limit.
- **MEASURED** (the pod's in-window child census + the `"pi rpc child started"` log line, `cmd/workspace-agentd/pi_rpc.go:413`): **122–191 live `pi --mode rpc` children**, the count still climbing across boots.
- **ESTIMATE** (arithmetic, not a per-process sample): **~90 MiB RSS per child** — consistent with the fleet eating the 8Gi cgroup; the per-child magnitude is inherited from the 2026-12-11 instance's census (~110 MiB), not re-measured per process this time.
- **MEASURED** (incident DB, read-only, the 2.5h pre-suspend window): **37 `reclaim` events vs 2 `session_archive` events** — the board kept reclaiming (and the requeue kept feeding) while the pod-side release leg fired twice.
- **MEASURED** (incident DB cross-checked against pod logs, in-window): **115 archived sessions in `session_index`**, matching the pod's fleet-release log lines — the platform marked them archived; the children stayed attached.
- **MEASURED** (incident DB): rows parked at **attempts=3** (the `AttemptsCap`, `pkg/board/board.go:260`) with **doubling-backoff cooldowns** (`FailureBackoff << (n-1)`, `pkg/board/board.go:174`, base 1m at `:261`) — the attempts/backoff caps worked exactly as designed. **Finding (a disproved assumption, recorded per Rule 7.5):** attempts is NOT a monotone episode counter — a re-arm resets it to 0 (`pkg/board/rearm.go`, the #1832 WS3 human-exit semantic). Task `b159b9f6`'s attempt count understates its actual episodes because a re-arm reset it mid-incident; the ceiling arithmetic excludes re-armed rows. Not a bug (the reset is the designed semantic); a census caveat anyone counting incidents from `attempts` must share.
- **MEASURED** (pod logs, in-window): the fleet-release loop's `pi fleet release: bridge release failed (next pass retries)` warns (`cmd/workspace-agentd/pi_fleet_release.go:270`) in continuous runs with deadline-exceeded failures — the sidecar's release POSTs route through the bridge mux of the container that was saturating, and they did not land.
- **UNOBSERVABLE post-suspend:** the pod's logs are gone (the workspace is suspended). Every log-derived claim above is graded in-window; nothing after the suspension timestamp is claimed from logs.

Three unbounded mechanisms and one invisible failure class carry the attribution (each graded in the verification trail below):

1. **D — the orphan leak.** The reclaim arms (the rc1 wall-clock lapse, `DeposeTask` requeue) released nothing pod-side: one orphan child per lapse cycle, **cumulative**, under caps that bound only CONCURRENT claims.
2. **C1 — no pod-side count bound.** `maxActiveSessions` (5) is enforced adapter-side only; the pod's re-attach storm reset every activity-keyed TTL, so no clock held.
3. **C2 — the release leg's deadlock.** The only pod-side release path rode the bridge mux of the saturating container.
4. **F — the invisible failure class.** The charter-dispatch-failure warn fired continuously and was log-only — nothing scrape-able, nothing alertable.

### The verification trail (Rule 7: every claim, its grade, its evidence)

| # | Claim | Grade | Evidence |
|---|-------|-------|----------|
| A1 | The reclaim/depose requeue arms released nothing pod-side pre-fix — the leak's mechanism | CODE + MEASURED | Pre-fix `rc1Reclaims` appended only `leaseOut` (`pkg/board/reconciler.go` before `a35fe1925`); pre-fix `DeposeTask` delivered the directive and requeued, no archive call (`pkg/board/depose.go` before `a35fe1925`); the wedge arm had the drain since #2265 M1 (`pkg/board/archive.go`, `ArchiveReasonWedge`). The 37-reclaims-vs-2-archives census (incident DB, in-window) is the measured footprint of exactly that asymmetry. |
| A2 | `maxActiveSessions` was 5 for this workspace and unenforced inside the pod | MEASURED + CODE | Incident DB workspace row (5). CODE: the default is 5 (`api/internal/handlers/proxy.go:36` `defaultMaxActiveSessions`), the enforcement is adapter-side (`api/internal/handlers/proxy_adapter_crosscutting.go:78` `checkAdapterSessionLimit`), and the bridge's attach path had no cap pre-fix (`cmd/workspace-agentd/pi_policy.go` `Attach` — no bound before `a35fe1925`). The storm rode the bridge's subscribe path, which no adapter gate sees. |
| A3 | `WorkerCap` 8 bounds only concurrent claims — not the fleet | CODE | `pkg/board/board.go:192-205` (the cap bounds "concurrently claimed rows (in_progress + in_review carrying a claim token) per TARGET WORKSPACE"), default 8 (`:271`, `DefaultBoardWorkerCap` `:363`). The incident's children exceeded any concurrent-claim census while the caps held — consistent with the 37 reclaims cycling claims under the cap. |
| A4 | A COUNT is the one bound the re-attach storm cannot outgrow (the TTLs are activity-keyed and reset on attach) | CODE + MEASURED | CODE: the reap's TTLs measure from transcript activity/attach (`cmd/workspace-agentd/pi_reap.go:96-115`); `LLMSAFESPACES_PI_CHILD_CAP` was observability-only ("never gates the sweep", `pi_reap.go:110`). MEASURED: children regrowing across every ~8-min boot (the `"pi rpc child started"` cadence). |
| A5 | The archived 115 were stranded, not released | MEASURED | The `session_index` archived set (incident DB) matches the pod's fleet-release log lines — the marker was platform-side, the pod-side drain did not land (A1's mechanism + C2's dead transport). |
| A6 | The dispatch-failure warn fired continuously; the total was NEVER counted | MEASURED (shape) + UNOBSERVABLE (total) | The warn (`cmd/workspace-agentd/workflow_execute.go`, pre-`a35fe1925`) fired in bursts of **~4 per 15s** in the observed log window. Any total (the "~480" figure) was **cadence arithmetic, not a count** — it is unproven, and the pod's logs are gone post-suspend, so the true total is permanently uncountable. F's justification is the observed cadence, nothing more. |
| A7 | The gate stayed open through the saturation because the pressure reporter died | **NOT CLAIMED — downgraded** | What is measured: mint/reclaim events landed continuously during saturation (the 37 reclaims in-window — incident DB). What is code: the gate's documented fail-open direction pre-fix ("no sample (or stale past the TTL): silence heals — admission open", the pre-`a35fe1925` `pkg/board/admission.go` line). The reporter's exact state post-mortem (alive/dead/stale at the wall) is **UNOBSERVABLE** — the pod's logs are gone. E is built for the dead/stale-reporter shape; this worklog does not claim that shape was observed. |
| A8 | The six pre-fix test failures are the host-env class, not this diff | MEASURED (repro) | The six failures (the `TestPiRefreshEnv*` family, `TestPiSupervisor_SetSpawnEnvStores` `cmd/workspace-agentd/pi_spawn_env_2245_test.go:236`, `TestPiChildCmd_ParentWinsOnDeltaConflict` `:279`) reproduce **identically on pristine HEAD** via a git-worktree run of the pre-fix base — same names, same failure shape. Untouched by `a35fe1925`. |

### The five fixes (file pointers, pin names)

**D — orphan release (the leak's platform half).** The deposed session now archives on BOTH requeue arms, riding the M1 archive seam the wedge arm already uses: `ArchiveReasonDeposed = "claim_deposed"` (`pkg/board/archive.go:59`), the rc1 lapse arm appends the candidate to the census-guarded fire (`pkg/board/reconciler.go:1111`), `DeposeTask` archives post-commit with the pre-write row's attempt count as the episode anchor (`pkg/board/depose.go:267`). The census guard (`archiveSessions`) protects a session still holding a live claim elsewhere; the event id is deterministic per episode (the attempts-anchored id, `pkg/board/engine.go:430`) so a re-sweep writes no duplicate. Pod-side, the existing 60s fleet-release loop (`cmd/workspace-agentd/pi_fleet_release.go:64`) drains the marker. Pins (born-red, `pkg/board/fleet_lifecycle_2265_pins_test.go`): `TestPin_2265_ReclaimArchivesDeposedSession` (the storm's main driver — requeue semantics re-asserted: backlog, failure_count=1, attempts untouched), `TestPin_2265_DeposeArchivesDeposedSession` (the manager-facing twin, the lever the incident's operator pulls). Born-red status is the commit's recorded claim for this family.

**C1 — the hard fleet cap at attach (the COUNT).** `processPerSessionPolicy.Attach` enforces `p.reap.childCap` at attach (`cmd/workspace-agentd/pi_policy.go`): over cap, idle victims evict LRU — never-commanded first, then oldest-commanded, then oldest-attached, deterministic id tie-break — past a 30s prompt-race quiet window (`piCapEvictQuietWindow`, protecting the command-arrived/first-write-not-yet-landed gap); victims leave the map UNDER the lock (the serialization point) and their graceful ladders run detached OFF it (`stopEvicted`). An all-busy fleet refuses with the typed `ErrPiFleetCapReached` — never kills a mid-turn for capacity. The bridge maps the refusal to **429** (`cmd/workspace-agentd/pi_bridge.go` `attachErrorStatus`) — retryable saturation; the #1627 attach-on-demand contract holds (the refused session re-attaches when a child frees). The cap arms from `LLMSAFESPACES_PI_CHILD_CAP` — the workspace's `maxActiveSessions` rides the controller's pod env (`controller/internal/workspace/pod_builder.go:123`); the env's own default stays 16 (`cmd/workspace-agentd/pi_reap.go:97`) and a direct construction (cap 0) keeps today's unlimited semantics. Seven pins (`cmd/workspace-agentd/pi_fleet_cap_test.go`): `TestPiPolicyFleetCapEvictsIdleLRU`, `TestPiPolicyFleetCapEvictsOldestCommandedFirst`, `TestPiPolicyFleetCapRefusesWhenAllBusy`, `TestPiPolicyFleetCapQuietWindowProtectsRecentCommand`, `TestPiPolicyFleetCapDisabledWhenUnarmed`, `TestAttachErrorStatusMapsCapTo429`, `TestPiPolicyFleetCapEvictionDoesNotStallAttach` (latency-bounded, not lock-internals).

**C2 — the supervisor-direct archived-set release (the deadlock breaker).** The health pass pulls the archived set from the user mux and releases each id **through the policy** — the process that owns the children, no bridge round-trip (`cmd/workspace-agentd/pi_fleet_release.go` `releaseArchivedDirect`; wired in `cmd/workspace-agentd/pi_supervisor.go` `healthPass`). Single-flight via `sup.archivedDirect` (CAS; a drain running suppresses the next pull) and DETACHED — the graceful ladder is blocking per child and must never stall the pass's `HealthPoll` (the wedge detector rides it). The source end is the new `GET /v1/pi/archived-set` user-mux endpoint (`cmd/workspace-agentd/server.go`, `piArchivedSetURLPath`), §D1 Basic pair, sharing `archivedSessionSet`'s one fetch budget with the fleet-release loop. Silent-degrade without a mux (single-container mode, mid-boot sidecar, wiring bug — `ok=false` shapes): the sidecar loop (`releaseArchivedSetOnce` → `installPiArchivedRelease` → the bridge release POST) remains the platform-visible leg; both legs idempotent. Three pins (`cmd/workspace-agentd/pi_fleet_release_test.go`): `TestArchivedSetHandlerAuthAndShape`, `TestSupervisorDirectReleasesArchivedChildren`, `TestSupervisorDirectDegradesSilentlyWithoutMux`.

**E — the admission fail-open backstop.** The pressure gate's failure direction is OPEN by design (the pre-fix line quoted in A7) — and a missing/stale sample is exactly the shape the backstop now answers WITHOUT claiming the reporter's death was observed: when `ActivePressure` returns nil, `admissionDeferred` consults `crdMemoryDeferred` (`pkg/board/admission.go`) — the controller-polled CRD status memory (`MemoryUsedBytes`/`MemoryTotalBytes`, out-of-band from the pod's push seam), deferring mints at the **0.90** admit ratio (the pressure latch's own enter mark — one ratio vocabulary, design 0076 §5.1). A fresh sample always wins (the probe is the stale-sample backstop, never a second opinion); ANY probe failure (nil probe, CRD unreadable, missing fields) keeps today's open semantics — the backstop must not close the gate on its own failure. Production wiring reads the Workspace CR (`api/internal/app/board_admission_probe.go` `newBoardCRDMemoryProbe`, installed in `api/internal/app/app.go`); every mint site passes ctx now (`pkg/board/engine.go:208/:523`, `pkg/board/persona.go:360`, `pkg/board/reconciler.go:1876`, `pkg/board/admission.go:128`). Seven pins (`pkg/board/admission_probe_test.go`): `TestAdmissionProbe_DeferredAtOverRatio`, `_OpenBelowRatio`, `_OpenOnProbeFailure`, `_OpenWithoutProbe`, `_FreshSampleAlwaysWins`, `_StaleSampleFallsThroughToProbe`, `_PerWorkspaceIsolation`.

**F — the dispatch counter (counted, not just logged).** `agentd_board_charter_dispatch_failures_total` (`cmd/workspace-agentd/charter_dispatch_metrics.go`) ticks on every failed detached dispatch (`cmd/workspace-agentd/workflow_execute.go`, the `SessionSendAgent` failure path). The pin drives the REAL failure path — a dead seam target, the send fails, the warn fires, the counter ticks: `TestCharterDispatchFailureIncrementsCounter` (`cmd/workspace-agentd/charter_dispatch_metrics_test.go`). Honest scope note: the metric makes the class scrape-able from now on; it cannot recover the incident's true total (A6 — unobservable), and no alert is wired on it (Next Steps).

### The adversarial review (Rule 11, condensed to the surviving record)

Phase 1 findings, Phase 2 verdicts, Phase 3 dispositions — only validated entries kept:

- **Real (fixed in-commit):** the eviction's graceful ladder under the policy lock would deadlock concurrent attaches → victims leave the map under the lock, ladders run detached off it; pinned latency-bounded (`TestPiPolicyFleetCapEvictionDoesNotStallAttach`). The prompt-race kill (command landed, first transcript write not yet visible → the settle contract sees the child idle) → the 30s quiet window; pinned. The backstop closing the gate on its OWN failure (the fail-open discipline inverted) → `ok=false` on every failure shape; pinned. The C2 drain stalling the health pass (the wedge detector's ride) → detached + single-flight; pinned by the degrade pin's no-mux shape.
- **False alarm (documented, one sentence each):** LRU eviction vs the #1627 "the agent itself is untouched" contract — false: eviction releases the CHILD, the session record survives, re-attach re-spawns on demand past the recorded epoch (the eviction pins assert the re-attach leg). Double-archive via the census guard — false: a session holding a live claim elsewhere survives the guard, and the per-episode deterministic event id makes re-sweeps idempotent (the D pins assert exactly one `session_archive` event per episode).
- **Residual (documented, NOT fixed — see Next Steps):** the 429's caller-side retry cadence is unchanged; the rearm-lane attempts reset (A6's finding) is recorded, its semantics not revisited; E's 0.90 ratio inherits the latch's mark without an independent headroom study at 8Gi.

### Ops state (what was done to the running system)

- **MEASURED (ops actions, this session):** workspace `b7e9c337` **suspended**; the **PVC retained** (session state preserved); the pod's memory limit **patched 8Gi → 16Gi** as the stopgap while the fleet was still unbounded pre-image.
- **Recorded constraint:** the board run must be **aborted before resume** — the in-flight run's claims would re-enter the same storm on the old image (the pre-fix arms leak per lapse cycle; A1). Resume sequence: abort the run → rebuild/roll images → then resume.

---

## Key Decisions

1. **Archive-at-depose reuses the M1 seam rather than a new release RPC.** The pod-side release leg already exists (the 60s loop); the leak was the missing platform marker on the two requeue arms. D is therefore 20 lines of board code + parity with the wedge arm — no new transport. Rationale: the smallest fix that makes the existing drain fire.
2. **A COUNT over another clock (C1).** The reap's TTLs are activity-keyed and every attach resets them (A4) — the storm's entire mechanism is outgrowing clocks. The cap is armed from `maxActiveSessions`, the budget the platform already advertises, so no new config surface.
3. **429 for the cap refusal.** 502 would misreport saturation as harness failure; 429 is the retryable verdict the #1627 attach-on-demand contract's callers already back off on.
4. **The supervisor-direct leg releases through the policy, not a new API.** The deadlock (C2) was the release transport sharing the mux with the saturation it relieves; the process that owns the children needs no round-trip. The sidecar loop stays — it is the platform-visible leg and the degrade path.
5. **E fails open on its own failure and uses the latch's 0.90.** A backstop that closes the gate on a probe error is a new outage class; the 0.90 mark keeps one admission-ratio vocabulary (design 0076 §5.1). The backstop's trigger is a MISSING/STALE sample — the worklog does not claim the incident's reporter state (A7).
6. **F is a counter, not an alert and not a behavior change.** The lease-lapse ladder owns convergence (the reclaim trail recorded every cycle — that is how the incident was reconstructed); the counter makes the class watchable. Alert thresholds belong to the ops lane with real totals to calibrate against.
7. **Decision made without full information (flagged):** anchoring to #2265 without a fresh incident-issue number (see Objective) — follow up when the PR is filed.

---

## Blockers

- **Images not rebuilt.** `a35fe1925` bounds nothing on the running fleet until the agentd + controller images are rebuilt and rolled. The suspended workspace stays suspended; the 16Gi patch is the only live mitigation.
- **The incident's dispatch-failure total is permanently uncountable.** The pod's logs are gone post-suspend (A6) — the "~480" figure must not be quoted as a count anywhere.
- **No issue number cited by the commit.** The PR must carry `Fixes`/`Refs` for the incident (and #2265 as the epic anchor) — the worklog cannot file it from this lane.
- The board run abort pre-resume (above) is an operator action this lane cannot perform.

None of these block the code lane; all block resume.

---

## Tests Run

- `pkg/board` unit + integration: **green**. With the honest record of the run itself: an earlier integration run **FAILED at 349.4s while OVERLAPPING the agentd suite** on this host; **the failing test names were lost to a truncated log**; the **isolated re-run passed (465.9s, 0 FAIL)**. **Contention is the SUSPECTED cause — unproven** (no rerun-with-contention experiment was run to isolate the flake; the failing names are unknowable). Recorded as suspect, not fact.
- Controller fleet-cap pins: **green** (`TestPodBuilder_FleetCapCarriesMaxActiveSessions`, `TestPodBuilder_FleetCapDefaultShape` — `controller/internal/workspace/pod_builder_fleet_cap_test.go`).
- `cmd/workspace-agentd`: the six pre-existing host-env-dependent spawn-env failures (`TestPiRefreshEnv*`, `TestPiSupervisor_SetSpawnEnvStores`, `TestPiChildCmd_ParentWinsOnDeltaConflict`) **reproduce identically on pristine HEAD** (git-worktree run of the pre-fix base) — the repro is the proof they are not this diff's (A8). All other agentd pins in this diff green.
- Incident-DB queries were read-only (`board_events` action census over the 2.5h window; the `session_index` archived set; the attempts/backoff row shapes) — no writes to incident data.
- No suites were run against the live (suspended) workspace; nothing in this session touched the running system beyond the recorded ops actions.

---

## Next Steps

1. **Rebuild + roll** the agentd and controller images carrying `a35fe1925`; only then does any bound in this diff bind the fleet.
2. **Abort the board run** on `b7e9c337` before resume (the constraint recorded above), then resume against the rolled image.
3. **File/attach the incident issue** and carry it in the PR (the #2265 anchor plus the 2026-12-18 instance).
4. **The re-attach policy decision:** the 429 gives callers the retryable verdict; the storm-side caller cadence is unchanged — decide whether the subscribe path needs its own backoff (C1 bounds the fleet; it does not slow the storm).
5. **Rearm semantics:** A6's finding (attempts reset to 0 on re-arm) stands as designed — decide whether the incident-census consumers need a re-arm-aware counter (e.g. the preserved pre-reset count riding the rearm event is the honest episode history).
6. **REV-2 rows:** refresh `docs/harness-behavior-contract.md` §4.1 traceability with this incident class (the orphan-leak/cap/release-transport arms) once the PR lands — the class maps to B7's lifecycle-edge rows; not done in this lane.
7. **Wire an alert** on `agentd_board_charter_dispatch_failures_total` once a real total exists to calibrate against.
8. **Reconcile this worklog's local number** (1438 — the post-rewrite renumber-all's assignment at commit time) with the bot's canonical assignment at merge.

---

## Files Modified

All in commit `a35fe1925` (23 files, +1167/−10):

- `pkg/board/archive.go` — `ArchiveReasonDeposed` ("claim_deposed") with the incident rationale.
- `pkg/board/depose.go` — `DeposeTask` archives the deposed session post-commit (M1 parity).
- `pkg/board/reconciler.go` — `rc1Reclaims` appends the deposed-session archive candidate; ctx through the admission consults.
- `pkg/board/admission.go` — `admissionDeferred(ctx, …)` + `crdMemoryDeferred`/`CRDMemoryProbe`/`WithCRDMemoryProbe` (the E backstop), 0.90 ratio.
- `pkg/board/admission_probe_test.go` — the seven E pins.
- `pkg/board/engine.go` — ctx through the mint-site admission consults.
- `pkg/board/persona.go` — ctx through the persona-mint consult.
- `pkg/board/service.go` — the `crdMemoryProbe` field.
- `pkg/board/fleet_lifecycle_2265_pins_test.go` — the two born-red D pins.
- `api/internal/app/app.go` — installs the CRD memory probe.
- `api/internal/app/board_admission_probe.go` — `newBoardCRDMemoryProbe` (the Workspace CR read; ok=false on every failure shape).
- `cmd/workspace-agentd/pi_policy.go` — `ErrPiFleetCapReached`, the 30s quiet window, `makeRoomLocked`/`stopEvicted` (C1's attach-time cap + LRU eviction).
- `cmd/workspace-agentd/pi_fleet_cap_test.go` — the seven C1 pins.
- `cmd/workspace-agentd/pi_fleet_release.go` — `releaseArchivedDirect`/`pullArchivedSet` (C2) + `/v1/pi/archived-set` handler.
- `cmd/workspace-agentd/pi_fleet_release_test.go` — the three C2 pins.
- `cmd/workspace-agentd/pi_supervisor.go` — the healthPass C2 call + the single-flight guard.
- `cmd/workspace-agentd/pi_bridge.go` — `attachErrorStatus` (429 for the cap refusal).
- `cmd/workspace-agentd/server.go` — the user-mux route for the archived-set endpoint.
- `cmd/workspace-agentd/workflow_execute.go` — the F counter tick on the dispatch-failure path.
- `cmd/workspace-agentd/charter_dispatch_metrics.go` — `agentd_board_charter_dispatch_failures_total`.
- `cmd/workspace-agentd/charter_dispatch_metrics_test.go` — the F pin.
- `controller/internal/workspace/pod_builder.go` — `LLMSAFESPACES_PI_CHILD_CAP` ← `Spec.MaxActiveSessions`.
- `controller/internal/workspace/pod_builder_fleet_cap_test.go` — the two controller pins.

Plus this worklog (the draft; no other tracked file touched by this session).
