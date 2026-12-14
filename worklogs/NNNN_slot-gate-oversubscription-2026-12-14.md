# Worklog: the board slot gate — in_use never exceeds worker_slots (claim-time hard gate, parked-slot release, lease-liveness, story-pause candidacy)

**Date:** 2026-12-14
**Task:** tsk-fragrant-textile-loses
**Branch:** `fix/board-slot-gate-oversubscription` (from `origin/main`, rebased onto 78f9a8217)
**Worktree:** `/workspace/wt-slot-gate`
**Status:** Complete — full board unit + integration suites green on real PostgreSQL 16.4 (local, zonky portable binaries; the sandbox has no docker/PG service), born-red demonstrated for every pin family.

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

## §7 Not done / handed off

- The `hack/tmpmigrate_main.go` scratch migrator (build-tag `tmpmigrate`) stays OUT of the commit.
- The churn that produced the production burst (re-arm wave + user-wait re-claim) is bounded HERE at the board layer; the pod memory-ceiling pressure is the #2265 M3 admission family's jurisdiction (unchanged).
- Reviewer-spawn semantics DECIDED (fleet-not-slot) and pinned; if the owner re-rules slot membership for reviewers, slots.go is the ONE place the arithmetic changes.
