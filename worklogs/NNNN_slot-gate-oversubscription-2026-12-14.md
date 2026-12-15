# Worklog: the board slot gate — in_use never exceeds worker_slots (claim-time hard gate, parked-slot release, lease-liveness, story-pause candidacy)

**Date:** 2026-12-14
**Task:** tsk-fragrant-textile-loses
**Branch:** `fix/board-slot-gate-oversubscription` (from `origin/main`, rebased onto 78f9a8217)
**Worktree:** `/workspace/wt-slot-gate`
**Status:** Complete — full board unit + integration suites green on real PostgreSQL 16.4 (local, zonky portable binaries; the sandbox has no docker/PG service), born-red demonstrated for every pin family. The core ruling + findings 1–2 shipped as PR #2339 (merged, release 0.44.47); the 2026-12-14 afternoon findings 3–5 (review-lane lease hold, terminal-mint predicates, phantom reap) ride the SAME branch as the follow-up commit/PR on the moved tip — see §8–§9.

---

## Objective

Owner ruling 2026-12-13 (the orchestrator's board_health evidence): `prj-heavy-mint-pearls` reported **5 in_use / 2 worker_slots** while six leases were live — one of them a pending_input story whose lease had expired **12 hours** earlier yet stayed counted. The same window minted claims past the gate as multiple re-armed stories and a lapsed user-wait re-claim contested the freed slots. Consequence: unbounded worker concurrency (7 busy sessions against configured capacity 3), cgroup memory-ceiling pressure (`memory.events max=7150` hits, zero OOM), gateway load spikes — the conditions that produced the day's 429 starvation waves.

Deliverables: (1) claim-time slot gate, enforced under contention; (2) pending_input leases release the slot (default (a)); (3) reviewer-spawn slot semantics decided + documented; (4) slot-gate violations surface as a typed `board_health` condition; plus the two 2026-12-14 live-validation findings: pod-restart session-restore claim resurrection, and story-pause claim candidacy.

## §1 The one arithmetic (`pkg/board/slots.go`, new)

Everything keys off ONE occupancy definition, stated once and consumed everywhere:

- **Project slot occupancy** (`slotOccupancyWhere`): `stage='in_progress' AND claim_token IS NOT NULL AND lease_expires_at >= now() AND NOT pending_input`. Story claims only.
- **Workspace fleet occupancy** (`fleetOccupancyWhere`): the same release rules over `stage IN ('in_progress','in_review')` — stories AND reviewers.
- **Ruling restorations:** `worker_slots` is a claim-time HARD gate again (supersedes design 0076 §4.2's preference downgrade); pending_input releases the slot (default (a), claim retained logically — RC1 skips parked rows so the wait's claim cannot wall-clock-reclaim); a lapsed lease never occupies; reviewer claims are fleet members, never slot members (deliverable 3 decided: `worker_slots` dials story-worker concurrency).

## §2 Enforcement at every mint site

1. **claimOnce (drive + every re-arm wave)** — the gate rides `eligibleProjectsSQL` as a hard WHERE predicate (was: the leading ORDER BY preference tier). The workspace advisory lock + project row lock make count-then-mint atomic fleet-wide: the re-arm wave serializes through the gate, it cannot bypass it.
2. **TaskStart (manual lever)** — same predicate in its locked project SELECT; over-cap is a loud 409. The named-task lock became SKIP LOCKED (slots.go lock discipline: an advisory-lock holder never blocks on rows).
3. **exitPendingReclaim (pending resume)** — gated via `storyClaimGateTx`; blocked ⇒ the backlog branch (the human exit lands, the flag clears, the row parks ready, the drive re-claims when a slot frees).
4. **bounceTx (review bounce)** — gated via `storyClaimGateTx`; blocked ⇒ loud refusal (the reviewer's directive is never silently swallowed; the row stays in_review with its reviewer claim).
5. **rc2Reentries (drift re-entry)** — gated via `storyClaimGateTx`; blocked ⇒ skip this sweep (the persona re-arm's own shape).

## §3 Surfacing (deliverable 4)

`Health.SlotGate` — a typed condition on every `board_health` snapshot: `{ok, violations[]}` where `ok:true` + empty violations is the only healthy shape. `healthProjectSlots` (the panel's `project_slots.in_use`) consumes the SAME fragment the gate counts with, so the panel cannot drift from the gate; a violation is a loud typed regression. The MCP `board_health` tool passes the payload through — the field rides the wire by construction.

## §4 The 2026-12-14 live findings

**(1) Pod-restart session-restore resurrection.** The supervisor re-adopted pre-restart sessions and their claims — stories held 3–4 simultaneous claims including dead sessions from the prior pod. Board-side decomposition:
- *re-armed stories:* already safe — every worker write is claim-token-guarded and the fresh claim minted a fresh token.
- *lapsed leases:* NOT safe — the heartbeat response arm asked only nudge-armed + token-match and pushed a **lapsed** lease out; worse, its advisory arrival record (no liveness guard) would hand the ladder's response rung (`hbAfterNudge` keys on `last_heartbeat_at > nudged_at`) false evidence and resurrect through the reconciler's renewal belt.

**Fix (stage.go Heartbeat):** the response arm requires `lease_expires_at >= now()` (renewals extend live leases only); the advisory arrival records on a live lease OR on a sentinel-less lapsed row (harmless — no renewal rung consumes a bare heartbeat, and the RC-B back-fill belt keys on that channel — pinned by `TestPin_StampExhaustionRunsUnstampedUntilBackfill`, which caught my first too-strict draft), but refuses loudly under an ARMED sentinel on a lapsed row. The restored session's honest answer is the claim-token guard: "the claim lapsed — re-read". The platform's own observation-driven deferrals (#2100 observed-active) keep their reviewed semantics — this closes the WORKER-CHANNEL vector only. Ruling documented in slots.go.

**(2) Story-pause candidacy.** `board_pause_story` did not prevent a new claim minting afterwards. The drive's candidate predicate and TaskStart's pre-flight already carry the pause gate; the holes were:
- **rc2 closed-unmerged drift re-entry mint** — minted a fresh `in_progress` claim for a paused story (and drift-done moved a paused story). Fix: the loop-head skips paused rows; each arm re-checks `effectivePausedTx` at write time (epic/project pause included); the mint carries `AND NOT paused` (the resolve→mint race close).
- **TaskStart under-lock re-check** — carried stage/blocked/pending_input but not paused. Fix: `cur.Paused` refuses under the row lock; a new `taskstart.pre_tx` fault seam holds the resolve→mint window open for the born-red pin.
- **dispatchDrive workspace-scan EXISTS** — lacked `NOT t3.paused` (drive honesty; wasted pokes, no mint — fixed while owning the file).

## §5 Tests (TDD, born-red verified by stash-arithmetic)

`pkg/board/slot_gate_test.go` (new, wip commit, born-red against the pre-ruling engine):
- `TestSlotGate_BurstRearmWaveOnlyClaimsFreeSlots` — N stories re-armed simultaneously race the freed slots; only ≤slots mint; health sampled during the burst never reports `in_use > worker_slots`.
- `TestSlotGate_PendingInputReleasesSlotAndReclaimsThroughTheGate` — the park frees the slot AT ONCE; the expired lease stays uncounted and unreclaimed (RC1 skips parked rows); the resume re-claims through the gate (blocked ⇒ backlog park; freed ⇒ fresh token).
- `TestSlotGate_ExpiredLeaseNeverCounted` — the lapsed claim's slot frees instantly, serves the next story, and RC1 still reclaims on cadence.
- `TestSlotGate_ReviewerClaimsAreNotProjectSlots` — the reviewer decision pinned both ways (not a slot; IS fleet).
- `TestSlotGate_BounceRespectsTheGate`, `TestSlotGate_ViolationIsALoudTypedCondition`.

`pkg/board/slot_gate_live_pins_test.go` (new, this commit, born-red via `git stash` of the source fixes — all four fail on the pre-fix tree, pass post-fix):
- `TestSlotGate_PausedStoryDriftReentryMintsNothing` — the paused story mints nothing; the unpaused sibling re-entries in the SAME sweep (the control proves the skip is the pause).
- `TestSlotGate_PausedStoryTaskStartRefusesUnderTheRowLock` — failpoint-held race window: pause lands post-resolve, pre-tx; the mint refuses (GuardPaused), no token, no lease.
- `TestSlotGate_PausedStoryDriveNeverClaims` — the charter's candidacy AC.
- `TestSlotGate_LapsedLeaseHeartbeatNeverResurrects` — lapsed + sentinel-armed heartbeat: GuardError, lease stays lapsed, sentinel stays armed, no arrival record.
- `TestSlotGate_LapsedLeaseAdvisoryHeartbeatRefuses` — the sentinel-armed refusal + the lapsed-bare-arrival control (records, never extends) + the live-lease control.

## §6 Gates run (local PostgreSQL 16.4 at 127.0.0.1:5499, all 66 migrations applied)

- `go build ./...` + `go vet ./pkg/board/` + `gofmt` clean; `make fmt-check` green.
- `pkg/board` unit suite green; **full `pkg/board` integration suite green (143.9s)** including every pre-existing lease/ladder/stamp/drift/pause pin family.
- `pkg/...` unit suites green; `api/...` unit suites green.
- `cmd/workspace-agentd`: the 8 failures are the DOCUMENTED pre-existing pi-subprocess/env class — verified byte-identical on the unmodified tree (stash-verified; the sandbox's real `GH_TOKEN` leaks into the derived-env assertions; `TestSupervisePiSubprocess_*` timeout class) — the same classification three prior lanes recorded (see COORDINATE.md rows for #2324/#2327/#2328).
- Note: the sandbox has no docker/PG service; a portable PostgreSQL 16.4 (zonky embedded binaries) was booted at `/tmp` to run the BoardSuite for real — first-class evidence, not skips.

## §8 The 2026-12-14 afternoon live findings (3–5) — this session's extension

**(3) The review lane holds its lease (no timer terminal in review).** `board_wait` refuses from in_review ("enters a wait from in_progress only"), so NOTHING holds or renews the lease while a row sits in review awaiting its wrapup-reviewer — and the lease-wedge verdict terminalized tsk-sober-roast-tints: PR merged, reviewer-APPROVED, criterion met=true — failed purely on lease bookkeeping at 10:56:10Z, then auto-re-queued. Decomposition of the lane's actual lease feeders:
- The wedge's victims scan keys `stage='in_progress'` — an in_review row was NEVER a ladder victim (already pinned by the ladder_v3 suite; re-verified).
- The reviewer persona claim's spawn-stamp re-arms the lease on dispatch; the reviewer's own heartbeats renew it; the persona lapse pass converges a dead reviewer with #1813 accounting + the re-arm mint (which re-arms the lease again).
- The one timer-feeder LEFT in the lane: the BOUNCE re-claim minted for a PROVABLY dead implementer — a fail verdict bouncing to a session the pod restart killed is a workerless claim nobody can serve; its lease lapses through the full ladder and the row wedge-terminalizes on the timer (the production shape).

**Fix:** the bounce now consults the platform's own death evidence (`bounceImplementerGone`, stage.go): the session_index's durable death mark (#1882 — checked for BOTH identity forms: the raw harness id and the phrase; a death-marked phrase still resolves through `LookupSessionIDByPhrase`, so the raw id is checked directly) and #2124's `AssigneeDeathSource` record seam. A provably dead target falls back to the fresh-implementer spawn arm (`bounceTx` with "") — a BORN-ALIVE worker serves the re-claim. An UNREGISTERED ref (no row at all) is NOT dead (#1663: resolution never makes an id unaddressable; #1959 legacy retain semantics keep their pinned shape); a consult error degrades to not-dead. Result: a story that reached in_review with its deliverable merged has NO path to a timer terminal — it is unclaimed in_review until its reviewer claims it (lease held per above).

**(4) A terminal row never mints a worker (dispatch raced settlement).** A fresh slot mint landed 2m36s AFTER the row settled done (11:39:11Z done, claim minted 11:41:47Z, session spawned, verified, closed with zero writes — benign but wasteful). Fix: EVERY claim-mint write now carries its legal source-stage predicate — `claimOnce`'s grant and `TaskStart`'s mint carry `stage='backlog'`, `bounceTx` carries `stage='in_review'` (and refuses paused), `exitPendingReclaim` carries `NOT IN ('done','failed')`, the persona re-arm and drift re-entry mints carry `stage='in_review'` — so a done/failed row is unmintable BY PREDICATE, however fresh the queue entry. The candidate SELECT's FOR UPDATE row lock remains the serialization; the predicates are the statement-level statement of the same invariant (documented in slots.go's terminal-mint ruling). A raced miss is quiet-deferred in the escalation arm (never an error, never a mint) and server-arbitrated 409 in the manual lever.

**(5) Claim-ledger integrity: the phantom reap.** A working verify-and-close session held charter token 8af7… while the row's LIVE claim token read 25ec… (attempt 2, lease live) — and the live claim's owning session did not resolve in the session index. The fully-verified worker could not write its own in_review handoff (409 claim_token on worker AND manager routes), stalling a merged-PR close for a lease lifetime. The class: every existing lease arm (ladder, RC1, persona lapse) keys on LAPSE — a claim that is still live but whose owner is a GHOST (restart re-adoption, an unregistered spawn stamp) is invisible to all of them: it holds its slot, holds claim authority, and blocks the real worker until the lease wall-clocks out.

**Fix (`pkg/board/phantom_reap.go`, NEW):** the reconciler's phantom-reap arm runs in the sweep's RC1 lease family (unlocked-scan + per-row guarded-write discipline): a LIVE claim (`lease_expires_at >= now()`, non-null assignee) whose owning session does not resolve in the session index — no live row for EITHER identity form — and no fresh presence row vouching it, is a PHANTOM and is reaped DEPOSE-OR-LAPSE with the honest resolution (no live owner ⇒ the lapse): claim cleared (token, lease, assignee, persona — the #1832 corpse-identity rule), #1813 accounting (failure_count+1, backoff — a reap/re-mint loop hits the attempts cap exactly like a dead-persona loop), the `reclaim` event with `ReclaimReasonPhantomOwner`, the lease-plane S4 event, and the `board_phantom_reaps_total` counter (the restart-pollution class is invisible unless the reap is counted). Jurisdiction: LIVE claims only — a lapsed phantom is RC1's ordinary reclaim (no second writer); pending_input rows are skipped (the park owns the episode; the resume re-claim mints fresh regardless and parks slot-free under the ruling); frozen workspaces are skipped (the suspension freeze owns the episode). The mint→spawn→stamp→register window is grace-protected (`PhantomReapGrace`, default 5m — the stamp's retry budget is ~700ms; the supervisor's registration rides the spawn's effects) and a fresh presence row vouches the owner alive. The row converges through the ordinary machinery: RC1 reclaims the tokenless row, the drive re-claims it THROUGH the slot gate — the production recovery's own shape, minus the wasted lease lifetime.

### §8 Pins (born-red, stash-verified against the pre-fix tree)

`pkg/board/slot_gate_review_pins_test.go` (NEW):
- `TestSlotGate_PhantomClaimReapedAndRowReconverges` — finding 5's mint shape: live claim, ghost owner → reaped the sweep after the grace (#1813 counted, event landed), then RC1 reclaim → gate-passing re-claim with a fresh token (the blockage ends in sweeps, not lease lifetimes).
- `TestSlotGate_PhantomReapControls` — the five never-reap legs: a resolving owner (the registry vouches), a fresh mint (the grace), a fresh presence row (the liveness vouch), a parked row (the park owns the episode, claim retained), an expired lease (RC1's jurisdiction — the arms do not overlap).
- `TestSlotGate_ReviewBounceOnDeadImplementerSpawnsFreshWorker` — finding 3's wedge-feeder close: a fail verdict bouncing to a death-marked implementer spawns the fresh worker (born-alive identity stamps the mint, no corpse identity, no re-dispatch turn consumed).
- `TestSlotGate_ReviewBounceOnUnregisteredImplementerRedispatches` — the control: no registry row at all ⇒ #1959 legacy re-dispatch semantics (unregistered ≠ dead).
- `TestSlotGate_TerminalRowNeverMintsAWorker` — finding 4's contract at the public levers: a done row is invisible to the drive (no candidate, no spawn) and refuses task_start loud (GuardStage); the terminal stage and zero claim survive both attempts.

`pkg/board/slot_gate_internal_pins_test.go` (NEW, in-package — bounceTx is unexported):
- `TestSlotGate_BounceTxRefusesTerminalRowMint` — the primitive's own contract: a done row never takes the bounce re-claim (GuardStage; terminal stage and zero claim survive) — holds for every FUTURE caller, whatever the caller believed.
- `TestSlotGate_BounceTxMintsFromInReview` — the control: the legal source stage mints exactly the #1959 shape (fresh token+lease, identity stamped IN the mint, attempts untouched).

## §9 Gates re-run (final session, on the moved tip de1ad63be / 0.44.50)

- The branch was rebased onto the moved origin/main tip (de1ad63be — the #2339 merge itself, the four release trains 0.44.47→0.44.50, the breaker delta, the model-PATCH lane, the gocyclo suppression, the lint/pin scopes; the findings-3–5 patch applied CLEANLY onto it — main's engine.go spawnAfter heal and stage.go nolint sit in different regions). PR #2339 had merged (squash bc6745f0d) WITHOUT the findings 3–5 — they were uncommitted working-tree state at merge time; this session re-based them and lands them as the follow-up commit on this branch, a NEW PR (the branch remote is force-updated from the stale pre-merge tip; the old commits are merged content, verified byte-identical: `git diff b01a44753 bc6745f0d -- pkg/board/` empty).
- Fresh PostgreSQL 16.4 (zonky portable binaries surviving at /tmp/pginstall) booted at 127.0.0.1:5499, `llmsafespaces_test` created, all 67 migrations applied fresh (golang-migrate 4.19.1, library-built runner — no CLI binary in the sandbox).
- `go build ./...`, `go vet ./pkg/board/`, `gofmt` clean; `make fmt-check` green.
- `pkg/board` unit suite green (no-tag run); all 16 `TestSlotGate*` pins green by name (verbose list in the PR evidence).
- **Full `pkg/board` integration suite green (143.4s, zero skips, zero fails)** — BoardSuite + every in-package integration pin family, including the three new slot-gate pin files and every pre-existing lease/ladder/stamp/drift/pause/bounce pin.
- `pkg/...` and `api/...` unit suites green.

## §10 Not done / handed off

- The `hack/tmpmigrate_main.go` scratch migrator (build-tag `tmpmigrate`) stays OUT of the commit.
- The churn that produced the production burst (re-arm wave + user-wait re-claim) is bounded HERE at the board layer; the pod memory-ceiling pressure is the #2265 M3 admission family's jurisdiction (unchanged).
- Reviewer-spawn semantics DECIDED (fleet-not-slot) and pinned; if the owner re-rules slot membership for reviewers, slots.go is the ONE place the arithmetic changes.
- The phantom-reap grace default (5m) is a code default like DeadClaimGrace; if production's spawn→register window proves longer, `PhantomReapGrace` is the single dial.
- The dispatch-race and claim-token findings' chassis (the terminal-mint predicates, the phantom reap) are board-side closes; the supervisor's re-adopt-then-reassert behavior itself is the runtime lane's jurisdiction (unchanged here).

## §11 Review round 1 on PR #2356 (2026-12-15) — the grace proxy rides the mint clock

The reviewer's round-0 verdict (request-changes, 2026-12-15T17:42:01Z) landed two findings on the phantom-reap arm; both verified against the tree and fixed.

**(1) robustness — `rearm-mint-stale-grace-proxy` (the real one).** The PR body claimed "every mint site refreshes `stage_entered_at`, so the mint-age proxy is exact". FALSE: the persona re-arm (`personaClaimSQL`, persona.go) mints IN PLACE on a row already in_review — it writes `last_progress_at=now()` but never touches `stage_entered_at` — and `writeAssigneeStamp` stamps only assignee+lease. The phantom scan's grace predicate measured from the ORIGINAL in_review entry: routinely far past the 5m grace in production, so a sweep landing inside a just-re-armed reviewer claim's stamp→register window (assignee stamped at spawn, registration riding the session's own activity — exactly the window the grace exists to cover) reaped a HEALTHY claim: failure_count+1, cooldown, the fresh reviewer's charter dead, a wasted spawn. Secondary path: the config-removed arm clears the claim but not the assignee, so the re-arm's preserved stale assignee read as phantom on the next sweep.

**Fix:** the mint-age proxy now rides the CLAIM-MINT clock — `COALESCE(t.last_progress_at, t.stage_entered_at)` in the phantom scan's grace predicate (phantom_reap.go). `last_progress_at` is written by EVERY mint site (engine grant, manual start, bounce, pending resume, persona re-arm, drift re-entry) and by nothing else, so the proxy is exact; `stage_entered_at` stays as the pre-epoch fallback only. Rationale documented at the scan, in the header bullet, and on `PhantomReapGrace` (board.go); the sibling `stamp_lag` anchor comment (stamp.go) corrected — stage_entered_at is written by every STAGE-MOVING mint, and the persona re-arm's in-place mint is the explicit exception (the known stamp_lag wart for re-armed reviewer claims, now stated).

**Pin (born-red, stash-verified): `TestSlotGate_RearmMintNeverReapedStaleStageEntry`** — the TRUE re-arm shape: a real in_review row with a configured reviewer persona, stage entry aged 1h (the production shape), the actual reconciler lapse (#1947) → `clearTaskBackoff` → re-arm mint (in-place; `last_progress_at=now()`, `stage_entered_at` untouched) with a stamping spawner (per-spawn unique identities — the mirror of windowSpawner's window arm), owner stamped-but-unregistered. The re-arm sweep itself reports ZERO phantom reaps and the claim survives its own stamp→register window; the control ages the mint clock past the grace — the same shape is honestly reaped (#1813 accounting, claim cleared). Born-red: on the pre-fix tree the re-arm sweep reaped the healthy claim (`PhantomReaps=1`, claim cleared) — the exact production shape the reviewer flagged. The helper `ageMintAndRefreshLease` now ages BOTH mint clocks (the proxy rides `last_progress_at`; the existing reap pins keep their semantics).

**(2) style — the guarded-write comment overstated the re-checked predicates.** phantom_reap.go claimed the write re-checks "EVERY predicate the scan saw"; the write re-checks only the claim-identity subset (stage, pending_input, claim token, assignee, lease liveness). The comment now names the subset and states the scan-only predicates (mint-age grace, session-index vouch, presence vouch) are not re-checked in the write — the scan→write sub-window is the sweep's own milliseconds, and a vouch landing there is the boundary race the grace already tolerates at its edge.

**Gates re-run (2026-12-15, on the review-findings head):** `go build ./...`, `go vet ./pkg/board/`, `gofmt` clean; `make fmt-check` exit 0; pkg/board unit suite green; ALL 17 `TestSlotGate*` pins green (the 16 prior + the new proxy pin); **full pkg/board integration suite green (173.0s, real PostgreSQL 16.4 at 127.0.0.1:5499, 67 migrations)**.
