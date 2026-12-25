# Worklog 2026-12-17 — the resume-time lease reconcile: the lease→session→claim-token chain (tsk-open-moonlight-strolls)

Task: tsk-open-moonlight-strolls — the 2026-12-15 dispatch-starvation fix lane
(the 8-hour dispatch starvation + suspend). Branch: `fix/resume-time-lease-reconcile`
(worktree `/workspace/wt-resume-reconcile`, off origin/main @ df5841bb8; rebased to the
tip before the work started — main moved one commit during orientation, fetched and
fast-forwarded).

## The diagnosis (AMENDED ORDER: DIAGNOSE-FIRST — the charter's mechanism was a hypothesis)

The charter hypothesized "stale leases holding slots"; the orchestrator amendment
contradicted it with one observation (15:1x: slots 1/2 — a FREE slot — while ready rows
sat unclaimed for hours) and ordered reproduce/instrument first, fix the CONFIRMED
mechanism, with the resume reconcile a candidate only if confirmed. The diagnosis
CONFIRMED the stale-lease mechanism AND found the amplifier that explains the
contradiction. All of this is now pinned in `pkg/board/resume_reconcile_integration_test.go`
(the born-red reproduction — the incident verbatim, every step asserted):

1. **The ladder is lapse-keyed.** `rc1Reclaims`' victim scan reads
   `lease_expires_at < now()` (reconciler.go). A ghost claim — a session killed by the
   compute refresh with its LIVE 24h lease still on the row — is invisible to every
   quiet/nudge/wedge arm. No sentinel was ever armed against the incident's ghosts.
2. **The phantom reap's vouch is session-EXISTENCE.** `session_index` is control-plane
   Postgres: its rows PERSIST across a pod recreation (nothing deletes them on refresh),
   and the harness store's boot reseed re-attests every historical session — so a
   refresh-killed session still "resolves" and the reap declines. This is precisely the
   charter's warning ("a restored session may satisfy a naive existence check while its
   claims are stale"). The presence leg cannot save it either: the boot reseed publishes
   unknown/idle beats for every historical session from the SAME live agentd, so a fresh
   non-working row attests the POD, never the SESSION (sessionstate authority reseed
   hydrates from store truth — cmd/workspace-agentd/sessionstate/authority.go).
3. **The slot gate counted the ghosts.** `slotOccupancyWhere` counts
   `lease_expires_at >= now()` (slots.go): the ghosts occupied both heavy-mint slots for
   the lease lifetime and the dispatch drive quiet-no-minted every 30s sweep.
4. **THE AMPLIFIER (the 15:1x contradiction, explained).** The induced idleness fired the
   idle-suspend heuristic. While suspended: `dispatchDrive` SKIPS the workspace,
   `claimOnce` quiet-no-grants, the freeze RENEWS the ghost leases forever
   (freezeLeaseSQL — they never lapse), and the phantom reap SKIPS frozen workspaces.
   Zero mints regardless of free slots — the 1/2 observation is the suspension's
   fingerprint, not a second mechanism. The suspension did not cause the starvation;
   it entombed it.
5. **A compute refresh does NOT suspend.** The controller's restart-generation recycle
   walks Active → Creating (phase_active.go) — never Suspending/Suspended — so the board
   does not freeze during the refresh itself; the ghosts held their slots through the
   refresh window by mechanism 2+3 alone, and the suspension arrived later on the
   induced idleness.

The TLA+ model (tsk-merry-reservoir-loses, #2384) had pinned this class as M2
(claim → RefreshKill → suspend → Resume-without-reap → zero mints forever); the
reproduction is that counterexample, live, in the integration suite.

## The fix — match the CHAIN, not session-existence

`pkg/board/resume_reconcile.go` (NEW) — the lease→session→claim-token chain reconcile,
running in the sweep AFTER the phantom reap and BEFORE the pending coupling + dispatch
drive (reap, then feed — the starved window must never re-open):

- **The scan**: live claims (in_progress/in_review, token, live lease, non-pending,
  un-nudged — an ARMED sentinel is the ladder's episode, no second writer) whose
  assignee shows NO live-process evidence:
  - not a FRESH presence row in a WORKING state (mid_turn/suspended_ask — a turn
    attestation IS a live process, the #2100 ruling), and
  - not in the workspace's LIVE session set (`SessionLiveSource` — the pod's own
    process registry; the production adapter reads the wsstate ACTIVE set:
    admission on live contact + the auto-recovery TTL + the boot-epoch converge pass
    that clears a proven-restarted pod's stale entries).
- **Session-index existence is deliberately NOT evidence** — that is the vouch the
  incident defeated. Fresh idle/unknown presence beats are likewise not evidence (the
  reseed publishes them for ghosts).
- **The grace**: `ResumeReconcileGrace` (default 5m, `DefaultEngineConfig`), riding the
  claim-mint clock (`last_progress_at` — the phantom arm's standardized proxy; the
  persona re-arm's in-place mint makes stage_entered_at unusable). It covers the
  mint→spawn→stamp→register window AND the resume boot window (pod start + session
  restore + first wake contact).
- **The reap** is the phantom-reap shape verbatim (unlocked scan, guarded write
  re-checking the claim-identity subset, #1813 accounting + failure backoff cooldown,
  the `stale_lease_owner` reclaim event + lease event, `board_stale_lease_reaps_total`),
  then the row converges through the ordinary machinery (RC1 reclaim → drive re-claim
  through the gate).
- **The resume edge (deliverable 1+3)**: the arm tracks the frozen set across sweeps
  (the reconciler's own memory, the watermark's class) and logs each frozen→running
  transition ("workspace resumed — the chain reconcile runs before the dispatch
  re-opens") with the reaped leases (session, story, mint age, failure count) and the
  POST-RECONCILE SLOT STATE per affected workspace (the gate's own
  `slotOccupancyWhere` arithmetic per project — the proof the gate re-opened, in the
  log). The periodic reconcile runs the same chain check on the ordinary cadence — the
  plain-refresh class (no suspension at all) converges in sweeps, not lease lifetimes.
- **Ordering (deliverable 2)**: structural — the arm is a sweep phase before
  `pendingCoupling` + `dispatchDrive`; the pin asserts the first post-resume sweep both
  reaps AND mints (the same `Sweep` call carries `ResumeReaps > 0` and
  `Dispatched > 0`).
- **Safety valves (pinned)**: `ResumeReconcileGrace <= 0` disables the arm entirely
  (the born-red control — the disabled posture IS the starved window); a nil live leg
  is inert (never false-reap publisher-off deployments); an ERROR from the live leg is
  DARK — no reap rides it (an outage must never read fleet-wide "no session is alive";
  the suspend source's "a broken source must not freeze the fleet" mirror); a live
  session (the quiet-wake class — turn-idle but wakeable) is never reaped; a fresh
  working-presence row vouches independently of the live set.

**The live leg needed outage visibility**: `wsstate.Store.GetActiveSessions` swallows
backend errors (an outage is indistinguishable from an empty set at that seam), so the
Store interface gains `Ping(ctx) error` (RedisStore: `client.Ping`; InMemoryStore: nil)
and the adapter gates on it — dark reads as an ERROR upstream, never as an empty fleet.

**Production wiring**: `board.WithSessionLiveSource(newBoardSessionLiveSource(
resolverHost.State))` in app.go's spawnOpts (before both the Service and the
Reconciler constructions — the accessor closure reads the FINAL store at call time,
so the late Redis swap is picked up).

## The pins (pkg/board/resume_reconcile_integration_test.go — all green, PG integration)

- `TestResumeReconcile_RefreshStarvationBornRed_ThenUnstarves` — THE INCIDENT VERBATIM:
  two long-lease claims + registered live sessions + a ready waiter; the refresh (rows
  persist, live set empties); the starved window with the arm DISABLED (grace 0): four
  sweeps, zero reaps, zero mints, the waiter still backlog (the born-red — the
  disabled posture is the pre-fix world); the suspend amplifier: a slot FREED
  (ghost-a delivered pre-refresh → in_review claim-less, slots 1/2) and STILL zero
  mints while frozen (the 1/2 contradiction reproduced); the resume with the arm
  ENABLED: the reap lands and the dispatch re-opens — claims mint the sweep the reap
  landed (`ResumeReaps > 0` ∧ `Dispatched > 0` in one Sweep), the ghosts re-claim
  through the gate, and the spawner log shows the fresh workers.
- `TestResumeReconcile_PeriodicChainCheckReapsGhost` — the plain-refresh class, no
  suspension ever: the ghost converges on the ordinary cadence (reap → RC1 reclaim →
  drive re-claim), the audit trail carries `stale_lease_owner`.
- `TestResumeReconcile_RestoredLiveSessionVouched` — a LIVE session's claim is never
  reaped (the quiet-wake class), and a fresh mid_turn presence row vouches a session
  outside the live set (the freeze's clean-resume property holds).
- `TestResumeReconcile_ArmedSentinelSkipped` — an armed sentinel is the ladder's
  episode; the chain reconcile never touches it.
- `TestResumeReconcile_DarkLiveLegSkipsReaps` — a live-leg error is DARK: no reaps,
  the claim holds, the next sweep retries.
- `TestResumeReconcile_InertPostures` — nil live leg and disabled grace: the arm is
  exactly the phantom reap's behavior (byte-identical inert postures).
- `TestResumeReconcile_ObservabilityLogs` — the reap log names the SESSION, the STORY,
  and the MINT AGE; the resume reconcile logs the post-reconcile slot state
  (`slot_<project>` / `slots_<project>` keys) — deliverable 3.
- `TestResumeReconcile_ComposesWithSuspendVeto_ExternalSuspendCarriesPendingWork` —
  the composition: an external suspend legitimately carrying pending work (the veto
  lane's reachable-with-backlog shape) still converges at resume — reap before feed,
  the backlog mints after the reap (no starvation, the starved window never re-opens).

App-side: `board_session_live_source_test.go` — the ACTIVE-set mapping, the dark leg
on a Ping failure (an ERROR, never an empty fleet), and the unwired-is-dark arm.

## Gates

- `go build ./...`, `go vet ./pkg/board/... ./api/...` clean; gofmt clean.
- `go test ./pkg/board/` (unit) — green; `./api/internal/services/wsstate/...`,
  `./api/internal/handlers/`, `./api/internal/app/` — green.
- PG integration `./pkg/board/` — FULL suite green on this branch (181s, one run;
  the sandbox showed a flaky first run whose failure shapes — adopt/2128E
  "no rows in result set" — reproduced on a pristine origin/main worktree
  (/tmp/board-baseline) and vanished on clean-state reruns of BOTH trees: shared-DB
  pollution from this sandbox's earlier deadlocked runs, not this change. My lane's
  8 pins green on every run.)

## Composition ledger

- **tsk-fuzzy-whistle-recants (the suspend veto)**: the veto stops the idle heuristic
  from suspending a board with pending work; the external-suspend shape legitimately
  carries a backlog, and THIS lane owns its resume edge (the composition pin). With
  both: a refresh cannot starve the dispatcher NOR suspend a workspace with pending
  work — and if a suspension still lands (manual/maintenance), its resume reaps the
  ghosts before the dispatch re-opens.
- **tsk-windy-cyclone-weeds (the quiet wake, unmerged at this writing)**: the wake
  nudges turn-idle LIVE claim holders; the delivery-failure reclaim converges
  dead-claim holders whose sessions fail the wake. THIS lane converges the ghosts the
  wake can never reach (no live process to wake) and never touches a session the wake
  can reach (the live set vouches). The derivation's live-vs-restored truth (their
  `board_live_source.go`) reads the same wsstate ACTIVE set this lane consults.
- **tsk-merry-reservoir-loses (#2384, the TLA model)**: M2's counterexample
  (RefreshKill → suspend → Resume-without-reap → zero mints) is the shape this lane
  eliminates; the `Resume` action's reap-before-dispatch is now implemented as the
  sweep's phase order, asserted in the born-red pin.

## Notes

- The suite's `claimRegistered` helper (test-side): the pre-refresh world registers
  the spawned sessions — the supervisor's registration rides the spawn's effects —
  which is ALSO what makes the incident possible (the registry keeps resolving a dead
  session). The register-then-never-unregister fixture is the incident's poison,
  deliberately.
- The `wsstate.Store` interface gained `Ping` — no test fakes implement the interface
  outside the two stores (verified: all server tests use the real InMemoryStore), so
  the interface addition broke nothing.
- Hand off at APPROVED — never self-merge (README-LLM.md Rule 0b git identity: the
  agentic-actor-coder GitHub App, JWT → installations → access token → push).

## Adoption leg (2026-12-19, the orphaned-PR adoption lane)

The authoring session went offline with the PR at review round 0 (CHANGES_REQUESTED,
head 9001a67). Adopted: merged origin/main (0.44.54 tip) — conflicts resolved:
COORDINATE.md (main's #2408 merged-PR record row kept verbatim + this lane's
tsk-open-moonlight-strolls re-handoff row appended after it); CHANGELOG.md
auto-merged correctly (main's 0.44.53/0.44.54 sections on top, this PR's entry
beneath under [Unreleased]).

### Review round 0 remediation (both findings)

- **prod-grace-unwired-arm-disabled (correctness, the blocker)** — implemented the
  named fix cost: `cfg.Board.ResumeReconcileGraceSeconds` (mapstructure
  `resumeReconcileGraceSeconds`, the DueMarkObservationLagMs precedent) with the
  loader default 300 (`v.SetDefault("board.resumeReconcileGraceSeconds", 300)`) +
  the `LLMSAFESPACES_BOARD_RESUMERECONCILEGRACESECONDS` env override (the
  applyBoardEnvOverrides leg) + the helm/values.yaml knob (default 300, <=0 the
  born-red disable lever) + the `boardEngineConfigOf` mapping + the wiring pin
  `TestBoardEngineConfig_ResumeReconcileGraceWired` (the DeadClaimGraceWired
  precedent) + the production-literal pin
  `TestConfig_Board_ResumeReconcileGrace_ProductionLiteral` (Load default 300; env
  400 arms; env 0 reaches the disabled posture verbatim through viper's
  AutomaticEnv; config-file `resumeReconcileGraceSeconds: 0` the born-red control).
  The false comment claim ("Production arms the 5m default through
  DefaultEngineConfig") corrected on both `resumeReconcileGraceOrDefault` and the
  `EngineConfig.ResumeReconcileGrace` field doc: production arms through the
  config loader; DefaultEngineConfig remains the test/hand-built helper. Verified:
  `envInt` still rejects non-positive values on the manual path (the
  TestBoardEnvOverrides_R6 convention, extended with the new knob); the real Load
  path's AutomaticEnv applies raw values, so env <=0 IS the disable lever
  (asserted).
- **slot-log-fleet-wide-reaped-attr (style)** — the write loop now threads a
  per-workspace reap counter (`wsReaped`) into `logResumeSlotState`, so each
  affected workspace's slot-state line carries its OWN reap count (the sweep-wide
  counter was stamped on every line) and only workspaces whose reap LANDED log the
  slot state (a scan hit whose guarded write raced is converged by them, not
  touched). The "(reaped OR resumed)" comment aligned to the implemented
  reaped-only scope, stated explicitly.

Local verification: go build ./... clean; go test ./pkg/board/ + ./api/internal/config/ +
./api/internal/app/ green (full suites, not just the new pins); go vet -tags
integration ./pkg/board/ clean; gofmt clean.

### Review round 1 remediation (both findings)

- **helm-resume-reconcile-grace-unrendered (correctness)** — the values.yaml knob
  documented the disable lever while NO template rendered
  `LLMSAFESPACES_BOARD_RESUMERECONCILEGRACESECONDS` (the #2265-M2 silent-no-op
  class): the env pair added to `helm/templates/api-deployment.yaml` (the
  DUEMARKOBSERVATIONLAGMS sibling, `dig "resumeReconcileGraceSeconds" 300
  .Values.board`) + the render pins
  `TestBoardResumeReconcileGrace_ChartDefaultRenders` (default 300 renders) and
  `_OverridesThread` (the 0 override threads chart → env — the emergency-off
  lever is live, born-green-verified both arms).
- **resume-log-sweep-wide-reaps (style, advisory)** — `resumedWorkspace` carries
  the per-workspace `reaps` count; the reconciler's resume-edge log now logs the
  workspace's OWN reap count (a resumed workspace that reaped nothing logs 0,
  never the sweep's fleet-wide counter — the same honesty rule the slot-state
  fix applied).

Local verification: helm render pins green (both arms); pkg/board +
api/internal/config full suites green; TestBoardEngineConfig green; go build
./... clean; gofmt clean.

## Post-merge verification leg (2026-12-25 — the lane's closure record)

**PR #2402 MERGED** into main @ `4cf1cda7a` on 2026-12-19T09:44:03Z (the operator's
merge; the review ledger closed with 3× APPROVED after 2× CHANGES_REQUESTED — rounds
recorded above). The salvage pointer carried into this session named an unrelated
worklog branch (`docs/opencode-245-worklog-final` @ 8b4bdb06d) — verified against the
remotes and superseded: the lane's pushed state lived on `fix/resume-time-lease-reconcile`
(app-push @ 9001a678e = PR head; origin branch carried the later main-merge), and the
review-r1 follow-up was already ON the merged head. Nothing was redone.

Verification re-run FIRST-HAND on the current main tip (`b8544d7fa`, a fresh detached
worktree, a clean scratch Postgres 15 on :5433, all 69 up-migrations applied in order):

- The lane's 8 PG integration pins — `TestBoardSuite/TestResumeReconcile_{RefreshStarvationBornRed_ThenUnstarves,
  RestoredLiveSessionVouched, PeriodicChainCheckReapsGhost, DarkLiveLegSkipsReaps,
  ArmedSentinelSkipped, InertPostures, ComposesWithSuspendVeto_ExternalSuspendCarriesPendingWork,
  ObservabilityLogs}` — ALL GREEN on main (11.3s).
- The FULL `pkg/board` PG integration suite — GREEN (1029 tests, 151.2s). A first
  full-suite run FAILED; the clean-state rerun went green with zero lane files touched —
  the same shared-DB pollution flake class the branch-phase run documented (adopt/2128E
  "no rows" shapes), dispositioned identically (sandbox artifact, not the change).
- The deploy-chain wiring pins — `TestBoardEngineConfig_ResumeReconcileGraceWired`
  (app), `TestConfig_Board_ResumeReconcileGrace_ProductionLiteral` (the loader's 300
  default + the 400 env override + the 0 disable), `TestBoardEnvOverrides_R6` (+ its
  invalid-ignored variant) — ALL GREEN on main.
- `api/internal/services/wsstate` (the `Ping` outage-visibility addition) — GREEN.

Composition status on main: the quiet-wake lane's reconciliation takeover leg
(tsk-profound-trinket-prosper, #2428 — the successor to tsk-windy-cyclone-weeds' #2391,
per #2428's own title) landed AFTER this merge and rebased onto this lane's evolved
config struct (its own words: "the #2391 reconciliation rebase onto main's evolved config
struct") — the composition
holds in the shipped tree: the wake reaches live-idle holders, this arm reaps the ghosts
no wake can reach, and both ride the same sweep. The full board suite going green at the
tip with both lanes present is the post-merge composition evidence.

Honest record: the PR head's check run had one failing gate — "SDK Integration (live API
canaries)" (run 50468620273, 1m52s) — 37 other checks green; the operator merged with
that status visible. The failed-step log FETCHES and names the root cause verbatim:
`FAIL create-ws: no error: llmsafespaces: 429 login failed` — a live-provider 429 rate
limit on login during the create-ws canary step, the known live-canary noise class; zero
lane surface (nothing in this lane's pkg/board, wsstate, or config surface participates
in the login/create-ws path). CORRECTION (review r0, finding canary-log-fetchable): the
closure record originally marked this log as un-fetchable — wrong at record time; the
root cause STRENGTHENS the disposition, so it is now cited in full.

The lane is CLOSED: delivered, reviewed to APPROVED, merged, and re-verified on main.

