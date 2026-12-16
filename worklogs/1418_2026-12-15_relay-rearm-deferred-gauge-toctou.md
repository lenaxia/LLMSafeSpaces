# cmd/workspace-agentd: TestRelayRearm_NoStackBehindDeferredKill — the deferred-restart gauge's grace-window limbo (a real TOCTOU bug, not a timing flake)

- **Task**: tsk-junior-nickel-pricks
- **Date**: 2026-12-15
- **Worker**: upland-windmill-wounds
- **Status**: fixed (code + deterministic pin); post-fix main ledger **3/3 consecutive `Test (-short, with coverage)` greens banked** (§7a) — AC2's CI leg complete; the completion leg is §7d

## 1. Provenance: same Go code, different outcome

| run | head | result |
|---|---|---|
| **49621248421** | `cc9403689` (2026-12-15) | **green** — every job success, incl. `Test (-short, with coverage)` |
| **49645494131** | `7c07f13f6` (2026-12-15 21:05Z, "docs(readme): the front door (#2355)") | **RED** — `Test (-short, with coverage)` job 152903851128 |

Between the two run heads main's first-parent chain lands exactly two commits — `a5395f6a8` (chore/repolint worklog numbering) and `7c07f13f6` (docs/readme #2355) — and the diff touches **zero `*.go` files**:

```
git diff --stat cc9403689 7c07f13f6 -- '*.go'   → (empty)
```

Byte-identical Go code, red vs green → not a diff regression. (Contrast with the S8-3 precedent, tsk-sappy-council-endures, fixed by `cc9403689` itself: same same-code-red geometry.)

Verbatim fail block (job 152903851128):

```
--- FAIL: TestRelayRearm_NoStackBehindDeferredKill (2.14s)
    relay_rearm_test.go:309:
        Error Trace:    cmd/workspace-agentd/relay_rearm_test.go:309
        Error:          Condition never satisfied
        Messages:       gauge must clear when the deferred restart fires
```

**Downstream visibility note** (the tsk-wayward-whistle-sweeps worklog 1406, "Post-merge re-verification (2026-12-15)" section, filed this task): the run's `SDK Integration (live API canaries)` job was **SKIPPED** (not red) downstream of the Test failure — a job-level glance must not read that skip as a canary regression.

## 2. Mechanism: the tick-loop TOCTOU that parks the gauge in the grace window

The failing job's log (zap timestamps, real time) shows the full arc around the FAIL line:

```
secrets.go:350  "session-aware restart: deferring restart until idle (maintenance window), sessions are busy"
                busySessions:["ses_gate"] stallBound:600s          ← ts 1797368984.755 — this test's deferred goroutine spawns
secrets.go:432  "session-aware restart: all busy sessions stalled — interrupting turns before force restart"
                stalledSessions:[]  graceWindow:5s                 ← ts 1797368984.896 — FORCE PATH WITH AN EMPTY STALLED LIST
secrets.go:449  "force restart canceled by shutdown during grace window"   ← ts 1797368986.897 — exactly 2.001s later
--- FAIL: TestRelayRearm_NoStackBehindDeferredKill (2.14s)
```

`stalledSessions:[]` is the tell: the force path fired with **nothing to force**. The exact race, in `runDeferred`'s tick loop (`cmd/workspace-agentd/secrets.go`, pre-fix):

1. Tick fires; read #1 `source.anyBusyOrUnknown()` (secrets.go:382) → **true** (`ses_gate` still busy).
2. Between read #1 and read #2, `tracker.set("ses_gate", "idle")` commits (relay_rearm_test.go:308). Normally this window is ~100ns wide; on a loaded, coverage-instrumented runner the decision goroutine can be preempted inside it, widening it to milliseconds — the CI-grade starvation that made the one-in-many-runs fire.
3. Read #2 `source.busyPartitions(cfg.StallBound)` (secrets.go:388) → **(nil, nil)** — `busyPartitions` only partitions `status == "busy"` entries, and the session is now idle.
4. `len(progressing) > 0` is false, and there was **no guard for an empty stalled list** → fall-through into `forceInterruptRestart(ctx, proc, stalled=[], cfg)`.
5. `forceInterruptRestart` logs the misleading "all busy sessions stalled" warn with `stalledSessions:[]`, no-ops the (empty) interrupt loop, then parks in `select { <-ctx.Done() | <-grace.C }` for `defaultInterruptGrace = 5s` (secrets.go:97) — **holding the `deferredRestarts` gauge the whole time, doing nothing**.
6. The pin's `require.Eventually(!anyRestartDeferred(), 2s, 5ms)` (relay_rearm_test.go:309) expires at 2.0s → FAIL (test total 2.14s).
7. Test cleanup's `defer deferredCancel()` fires → `ctx.Done()` wins the grace select → "force restart canceled by shutdown during grace window" (secrets.go:449) at +2.001s → the gauge clears only post-mortem.

**This is a real bug on the gauge-clear path, not merely a flake.** The deferral's own termination condition (all sessions idle — the thing it waits for) converted into a 5-second grace-window limbo, and on the shutdown-during-grace path the restart is canceled entirely even though the reason for deferral had already vanished. In production: a credential-apply restart that should apply within `pollInterval` of the last session going idle instead sits out 5s (or is lost at shutdown). The code already documents and handles the sibling TOCTOU — the pre-decision `anyBusyOrUnknown` → `listBusy` race (secrets.go:340-359, "will restart on next poll tick — no permanent stall") — but the tick loop's `busyPartitions` path had no matching guard: an empty partition pair can ONLY be the race (an honest source reporting busy must partition that busy set), so the fall-through was pure misclassification.

## 3. Fix

`cmd/workspace-agentd/secrets.go` (`runDeferred`): guard the force path —

```go
if len(stalled) == 0 {
    // TOCTOU (the tick-loop twin of the listBusy branch above): ...
    continue
}
forceInterruptRestart(ctx, proc, stalled, cfg)
```

Same resolution as the documented sibling: the next poll tick observes idle and restarts within `pollInterval` — no permanent stall, no grace limbo, gauge cleared by the goroutine's own defer.

## 4. The deterministic repro lever (documented, no wall-clock dependence)

`TestDeferSeam_IdleRaceNeverEntersGraceLimbo` (`cmd/workspace-agentd/deferral_seam_test.go`) scripts the exact interleaved observation the CI log proves occurred: a `racingIdleSource` whose first two `anyBusyOrUnknown()` answers are "busy" (the pre-decision read + tick-1 read #1) while its `busyPartitions()` always answers **(nil, nil)** (read #2 always sees the settled idle tracker). The inconsistency is scripted at the `deferBusySource` seam — the #1576-sanctioned swappable seam, same home as the #1532/#1664 de-flake history — so the test needs no scheduling luck:

- **pre-fix (fix stashed): FAIL at 2.00s** — the goroutine enters the force path, sits the full 5s `defaultInterruptGrace`, gauge held past the 2s gauge-clear budget (mirrors the CI red's 2.14s).
- **post-fix: PASS at 0.01s** — (nil, nil) → continue → next tick observes idle → restart fires, gauge clears.

Demonstrated locally both ways (`git stash push -- cmd/workspace-agentd/secrets.go` → red → pop → green).

**Natural-shape stress attempts (honest record)**: a throwaway harness toggling the REAL tracker busy→idle across 4000 tight cycles found 0 limbos, both under 8 CPU spinners on the 64-core sandbox and under `GOMAXPROCS=1` — the natural window is ~100ns without CI-grade starvation, consistent with the one-fire-in-many-runs CI geometry. The scripted seam observation is therefore the documented lever; the CI log itself is the natural-load evidence.

## 5. Residual determinism

Post-fix, once the tracker reports idle, no code path can hold the gauge past a tick: the only gauge-holding paths left are (a) genuinely busy sessions (legitimate deferral) and (b) the force path with `stalled > 0` — unreachable for this test's 600s `StallBound`. The pin's 2s gauge-clear budget now has ~40ms of work to do (two 20ms ticks).

## 6. Tests Run

- `go test ./cmd/workspace-agentd/ -run 'TestDeferSeam_IdleRaceNeverEntersGraceLimbo' -count=1 -v` — PASS 0.01s (post-fix); with the fix stashed — FAIL 2.00s (pre-fix, deterministic)
- `go test ./cmd/workspace-agentd/ -run 'TestDeferSeam|TestRelayRearm|TestAnyRestartDeferred|TestSessionAwareRestart|TestPendingApply|TestInterrupt|TestForceRestart|TestMakeSessionAware' -count=1` — ok 7.0s
- same slice with `-race` — ok 8.5s
- `go test ./cmd/workspace-agentd/ -run 'TestRestart|TestCredRestartGate|TestHealthz|TestReload' -count=1` — ok 6.0s
- full package `-short` — green except six pre-existing environment-dependent `TestPiRefreshEnv*`/`TestPiSupervisor_SetSpawnEnvStores`/`TestPiChildCmd_*` failures (the sandbox leaks pod env vars — `GH_TOKEN`, `KUBERNETES_*` — into the child env the tests assert sanitized; reproduce identically with the fix stashed; green on CI's clean runners, e.g. run 49645494131's own `-short` job passed them)
- `go vet ./cmd/workspace-agentd/` — clean
- `gh api repos/lenaxia/llmsafespaces/actions/jobs/152903851128/logs` — the fail block + the secrets.go:350/432/449 interleaving quoted above

## 7. Post-fix main CI ledger + 2026-12-16 re-verification (in_review leg)

### 7a. The post-fix ledger — consecutive `Test (-short, with coverage)` greens on main

The pin lives in the [CI] workflow's `Test (-short, with coverage)` job; the AC's "≥3 consecutive post-fix main runs" counts that job's greens across the post-fix main chain, exactly as the S8-3 precedent ledger did (worklog 1413/1415: consecutive suite-job greens spanning the fix head and later docs heads). Banked so far:

| # | head | run | job | result |
|---|---|---|---|---|
| 1 | `f2a4a686b` (test: #2348's class-level nets, #2353) | **49672118028** | **153013370049** | **success** (23:41:49Z → 00:01:31Z) |
| 2 | `bbf8fad87` (this fix, #2361) | **49669528856** | **153078002099** | **success** (01:42:01Z → 01:59:08Z) |
| 3 | `6aa8a7971` (the evidence leg, #2362's merge head) | **49702322601** | **153102567420** | **success** (02:32:11Z → 02:52:10Z) |

Two heads in the post-fix chain produced **no [CI] run at all** — `f9f83fd92` and `8a23c9975` are the repolint numbering-bot commits carrying `[skip ci]`, which GitHub's native skip directive applies to push-triggered workflows (their check-runs confirm: no CI checks, only Numbering Gate/Envtest/gremlins). A skipped run executes nothing, so it neither greens nor reddens the ledger — it does not break the consecutive chain (same reading as the precedent: "consecutive greens of the suite job across the post-fix chain"). The 3rd green landed exactly where predicted: at the #2362 merge head — docs-only heads run the full Test job on main too (`0ac953ea4`, a docs(worklog) head, went green at run **49659512206**). Row 3's package line is the direct A/B against the red: `ok github.com/lenaxia/llmsafespaces/cmd/workspace-agentd 584.075s` — the same package, same suite shape that FAILed `582.990s` at run 49645494131 @ `7c07f13f6`. Runner contention is heavy tonight (run 49669528856's Test job queued 2h40m before starting), so the ledger cites job ids, not run conclusions alone.

### 7b. Fresh A/B lever re-verification (2026-12-16, merged tree)

The §4/§6 A/B was re-run this session against the **merged** tree, with one recipe correction: §6's "fix stashed" phrasing described the uncommitted-fix worktree; on main, where the fix IS the committed head, the pre-fix shape is reproduced by checking out the parent's `secrets.go` —

```
git checkout bbf8fad87^ -- cmd/workspace-agentd/secrets.go   # 0 occurrences of the len(stalled)==0 guard
→ TestDeferSeam_IdleRaceNeverEntersGraceLimbo: FAIL 2.00s
    deferral_seam_test.go:311: Condition never satisfied
    "the raced-idle deferral applies on the next tick — never a grace-window limbo holding the gauge"
git checkout bbf8fad87 -- cmd/workspace-agentd/secrets.go    # restore; tree clean
→ TestDeferSeam_IdleRaceNeverEntersGraceLimbo: PASS 0.01s
```

Same two-outcome determinism as §4, now proven on the merged head: the scripted seam observation reddens the pre-fix shape and greens the post-fix shape, no scheduling luck involved.

### 7c. The pin itself, post-fix, locally

`go test ./cmd/workspace-agentd/ -run 'TestRelayRearm_NoStackBehindDeferredKill' -count=3 -v` — **PASS ×3** (0.16s each; the 2.14s CI budget now has ~40ms of work to do, per §5).

### 7d. The completion leg (2026-12-16, the 3rd green banked — AC2 done)

PR #2362 merged at 02:31Z as `6aa8a7971`; the [CI] run **49702322601** fired at the merge head and its `Test (-short, with coverage)` job (**153102567420**) went **success** (02:32:11Z → 02:52:10Z) — ledger row 3, AC2's "≥3 consecutive post-fix main runs" satisfied. Re-verified fresh this session on the merged main tree:

- pin ×3: `TestRelayRearm_NoStackBehindDeferredKill -count=3` — PASS ×3 (0.17s/0.16s/0.16s);
- A/B lever both legs on the merged tree: `git checkout bbf8fad87^ -- cmd/workspace-agentd/secrets.go` (guard count 0) → `TestDeferSeam_IdleRaceNeverEntersGraceLimbo` **FAIL 2.00s** (deterministic red, the pre-fix shape); restore `bbf8fad87`'s secrets.go → **PASS 0.02s** (guard present); tree clean after;
- row 3's own job log: `ok github.com/lenaxia/llmsafespaces/cmd/workspace-agentd 584.075s` — the pin's package green on the same runner class that went red pre-fix.

The ledger chain for the record: `bbf8fad87` → (`f9f83fd92` skip) → `f2a4a686b` → (`8a23c9975` skip) → `6aa8a7971` — three suite-job greens spanning the fix head and the later docs heads, with the skip-ci heads executing nothing in between.
