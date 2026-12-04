# #2124: dead-claim grace loop, spawn-death failed-fire record, loud escalation

2026-12-03 · branch `fix/2124-dead-claim-grace-loop` · issue #2124
(live evidence: workspace 6a15f9c5, project prj-vivid-rodeo-paints, story
tsk-marble-sushi-squeals — five dead claimants on one story, a
provably-dead claimant holding a re-extended lease, an escalated row
unfed for 9 days)

## §1 The incident, in three symptoms

- **Symptom 1 — workers die at spawn and vanish silently.** The
  claim-then-spawn leg dies (provider 429 at boot — the raw
  `APIError 429: "No deployments available"` sits in a dead worker's
  record), leaving NO failed-fire record and NO board event: the claim
  just sits until lease lapse. Four of five claimants died within
  minutes of claiming (2–8 messages, zero board writes).
- **Symptom 2 — the grace loop.** A provably-dead claimant (session
  record gone — `session_metadata`/`session_read` answer not-found)
  holds its claim past expiry: the nudge arm re-extends the lease, the
  momentary wake re-extends it again, and `board_depose_story` refuses
  with 409 `claim_live` ("the lease has not lapsed") minutes after the
  original expiry — indefinitely. The manual workaround was
  `abort_session` + waiting out the sweep.
- **Symptom 3 — escalation is silent.** The attempts-exhausted row
  lands stage `failed` / `pending_origin=escalated` (000050's correct
  terminus) and surfaces ONLY as `pending_input_by_origin: {escalated:
  1}` — one number, no rows. A story sat escalated-and-unfed 9 days.

## §2 The three fixes

### (1) The failed-fire record (`pkg/board/spawn_fire.go`)

One event class, `spawn_failed`, two legs:

- **Immediate** (`engine.go` spawnSync): the spawner returning an error
  mints the event in the claim's own aftermath — id
  `engine:spawn_failed:<task>:<claimToken>`, payload carrying the
  provider error verbatim (the 429 evidence). Idempotent per claim
  episode; best-effort (WARN on failure — the audit row must never
  fail the spawn path).
- **Sweep** (`reconciler.go` spawnFireScan, FIRST in the sweep): every
  claimed in_progress row past the dead-claim grace is consulted —
  record GONE (the new death seam) or ZERO turns (the existing
  turn-evidence seam; a live quiet worker always shows the charter's
  message in the counter, so positive-zero is the boot-death
  signature) mints id
  `reconciler:spawn_failed:<task>:<claimToken>`. "Within one sweep" of
  the death becoming observable; idempotent (the id rides the CLAIM
  TOKEN, so the wake-loop's re-extension cannot double-mint).

The event is a RECORD, never a state change: the claim still sits, the
ladder still owns convergence (R9: a spawn failure never revokes the
claim). New `board_spawn_fires_failed_total` counter
(ladder_metrics.go); `SweepResult.failed_spawns` carries the per-sweep
count.

### (2) The bounded dead-claim escape (`pkg/board/depose.go`)

New seam `AssigneeDeathSource` (the provably-dead consult: row absent
or soft-deleted = gone; error = unknown = never death) — wired at
`api/internal/app/board_death.go` over `session_index`, deliberately
narrower than the liveness adapter's honesty mapping (row-absent is
NO-evidence there because the index can lag; HERE it is the answer,
with the grace bound as the lag cover).

Depose's new GUARD 0: a provably-dead claimant past the mint-anchored
bound — `stage_entered_at + LeaseDuration + DeadClaimGrace` — beats
BOTH live guards, and the requeue's write-side predicate gains the
escape flag (`$4::bool OR lease expired`). The bound anchors at the
claim MINT (the one timestamp re-extension cannot move), so:

- a FRESH claim keeps its full grace (index lag / spawn latency can
  never escape-depose it — pinned);
- an OLD claim whose assignee provably died is deposable NOW, whatever
  the re-extended lease reads;
- consult error, record present, or seam inert → today's refusal,
  byte-identical (pinned ×3 arms).

The depose audit event records `dead_claim_escape: true` — the escape
is attributable, never silent. The zombie-with-record class (the
#2132 stale-busy orbit) is NOT this lane's dead class: the
heartbeat-lapse arm (#2043) and the wedge verdict own it.

### (3) Loud escalation (`pkg/board/reads.go` healthWaiting)

Every ESCALATED row (stage `failed`, pending_origin `escalated`) rides
the health snapshot's Waiting list on BOTH surfaces (owner perimeter +
workspace-scoped agent surface): `wait_on` renders `escalated`, the
reason names the rearm exit (`board_rearm_story`), and `since` = the
escalate event's timestamp. Column semantics untouched —
`pending_input` stays false (000050 owns candidacy); this is the read
surface. The `PendingInputByOrigin` count keeps carrying it too.

## §3 Config

`DeadClaimGrace` (engine config, default 5m, `<=0` clamps at use) —
deploy surface `board.deadClaimGraceSeconds` (config loader default
300, env `LLMSAFESPACES_BOARD_DEADCLAIMGRACESECONDS`, helm values +
api-deployment env mirror).

## §4 Pins (born-red: 5 behavior pins RED on the stub tree, guard pins green)

- `TestSpawnFire_SpawnerErrorMintsFailedFireEvent` — the immediate
  leg; the claim still sits in_progress (the event is a record).
- `TestSpawnFire_SweepMintsFailedFireWhenSessionRecordGone` — one
  event within one sweep; re-sweep + re-extension still exactly one
  (deterministic id).
- `TestSpawnFire_SweepZeroTurnEvidenceArms` — the never-turned row
  fires; the turned-quiet row does not.
- `TestSpawnFire_ScanInertAndGraceBounded` — inside the grace nothing
  mints; nil-seam reconciler mints nothing (the inert contract).
- `TestDepose_DeadClaimEscapeDeposesPastExpiryAndGrace` — the
  re-extended lease + stale-movement observation lose to the escape;
  full requeue/pointer/directive/audit parity with the lapsed depose;
  the event says `dead_claim_escape`.
- `TestDepose_DeadClaimEscapeBoundIsReal` — fresh claim, consult
  error, record present, inert seam: every arm refuses claim_live,
  nothing written.
- `TestHealthLoudEscalation_EscalatedRowInWaitingSurfaces` — both
  surfaces carry the row with wait_on `escalated`, the rearm reason,
  the escalate-event since; user-wait rows unchanged; plain claimed
  rows in neither list; the count surface unchanged.

## §5 Surfaces touched

`pkg/board/{spawn_fire.go (NEW), engine.go, reconciler.go, depose.go,
reads.go, board.go, rows.go, service.go, ladder_metrics.go}`,
`pkg/board/spawn_fire_2124_integration_test.go (NEW)`,
`api/internal/app/{board_death.go (NEW), app.go}`,
`api/internal/config/config.go (+config_test.go parity)`,
`cmd/workspace-agentd/mcp_server.go` + `pkg/mcp/board_tools.go`
(description mirrors), `sdks/openapi.yaml` (BoardHealthWait.wait_on
enum + descriptions), `helm/{values.yaml,templates/api-deployment.yaml}`,
`docs/api/mcp.md`, `CHANGELOG.md`, this worklog, `COORDINATE.md`.

## §6 AI review round 1 (github-actions, 2026-12-03 — CHANGES_REQUESTED; folded)

- **correctness** — the sweep leg counted scan passes, not minted
  episodes: `recordSpawnFailedEvents` now returns the MINTED count
  (the `evt.ID != ""` gate — the ON CONFLICT DO NOTHING replay is
  inert) and `spawnFireScan` increments `spawnFiresFailed` per mint
  only. `TestSpawnFire_SweepMintsFailedFireWhenSessionRecordGone`
  pins `FailedSpawns==1` on the minting sweep and `FailedSpawns==0`
  + a flat `board.SpawnFiresFailedCounter()` on the re-sweep: one
  stuck grace-loop claimant can no longer inflate the
  provider-eating-boots scrape every sweep.
- **test-integrity** — the config parity fixtures were dead struct
  fields: `TestBoardEnvOverrides_R6` sets/asserts
  `LLMSAFESPACES_BOARD_DEADCLAIMGRACESECONDS=450`, and
  `TestBoardEnvOverrides_R6_InvalidIgnored` carries the `-1` arm
  against a 300 base.
- **docs-truth** — the claimed helm surfaces now exist:
  `helm/values.yaml` `board.deadClaimGraceSeconds: 300` and the
  `LLMSAFESPACES_BOARD_DEADCLAIMGRACESECONDS` mirror in
  `helm/templates/api-deployment.yaml` (the `nudgeMeasureWindowSeconds`
  pattern), plus this lane's `COORDINATE.md` row.
- **lint** — the r0 test shape tripped contextcheck (seed/claim
  helpers called from nested ctx-carrying closures):
  `TestDepose_DeadClaimEscapeBoundIsReal` now runs the sequential
  ctx-less `s.Run` house shape — golangci-lint v2.13.1 clean
  (0 issues).

Gates (this fold, dedicated PG on :5437): `go build ./...`;
`go vet` (+ `-tags integration`); gofmt clean; config unit tests
green; the full pkg/board integration suite green (148s — all seven
#2124 pins PASS).

## §7 AI review round 2 (github-actions, 2026-12-04 — one new finding, folded)

r1's three folds verified fixed by the reviewer. New finding: the
knob's config→engine wiring was missing — the sole production
`board.EngineConfig` literal (app.go) never read
`cfg.Board.DeadClaimGraceSeconds`, so the documented
`board.deadClaimGraceSeconds` surface (loader/env/helm) was inert
and every deploy rode the engine's built-in 5m default. Fold:

- the literal is extracted into `boardEngineConfigOf(cfg)` (app.go)
  and now maps `DeadClaimGrace:
  time.Duration(cfg.Board.DeadClaimGraceSeconds) * time.Second`
  (the engine's `deadClaimGraceOrDefault` keeps the <=0 clamp);
- the wiring pin `TestBoardEngineConfig_DeadClaimGraceWired`
  (board_wiring_test.go) holds the struct→engine leg (450s arms the
  escape; 0 passes through to the engine default) — the env→struct
  leg stays pinned in config's `TestBoardEnvOverrides_R6`.

Note: the r1 push hit a #1844 delivery fault (GitHub dropped the
synchronize event — no CI runs, no review fire); recovered via the
review workflow's dispatch path + an admitted `/review` comment, per
the watchdog's levers.

## §8 Main fold (2026-12-04, the in_review bounce's blocker)

main moved under the lane (#2138 design docs + the repolint numbering
commits, carrying #2128's fresh-due-mark guard into the board
engine/config/helm surfaces). Merge resolved keep-both on every
conflict (all adjacent-insertion unions with #2128's knobs):
EngineConfig gains both DeadClaimGrace and DueMarkObservationLag,
config/helm carry both knobs and env mirrors, and the app wiring maps
both in boardEngineConfigOf. Gates on the folded head: go build;
go vet (+ integration tags); make fmt-check; golangci-lint 0
issues; config + wiring pins green; the full board integration suite
on the dedicated PG (port 5437).
