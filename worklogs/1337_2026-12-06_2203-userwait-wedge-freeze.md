# Worklog: #2203 — the wait-freeze contract vs the whole sweep: F1 fix (the wedge-through-a-declared-wait)

Task `tsk-salted-sturgeon-slogs` (epic: Board reliability round 3 — lease
ladder v3 implementation; the F1 fix + the re-soak story). Branch
`fix/2203-userwait-wedge-freeze` (ISOLATED WORKTREE
`/workspace/2203-userwait-wedge-wt`). This lane is Phase 1 — the fix; Phase 2
(the re-soak on an activated fleet) rides the post-merge operator sequence at
the end.

## The defect (the soak's F1, reconstructed to the code that took each step)

The first v3 soak (lane 4, tsk-pristine-mosaic-puzzles) failed its hard gate
with ONE wedge: the soak worker's own row, wedged at 20:10:58Z through the
user-wait it declared at 19:25:38Z
(`reports/evidence/tsk-pristine-mosaic-puzzles/soak-review.md`, M2). The
review's finding F1 named the class ("the wedge verdict path does not respect
`pending_input`/user-waits") — the reconstruction shows the wait never reached
the wedge arm intact:

1. **19:25:38** — the worker declares `board_wait{waitOn=user}` on the claim
   (the designed advance-or-declare exit for a time-gated soak): the row
   carries `pending_input=true`, `pending_origin='worker'`, `wait_on='user'`,
   a documented reason.
2. **~19:25:50** (the next sweep) — the `pendingCoupling` RESUME half
   (`pkg/board/reconciler.go`, #2127) scans `pending_input AND
   pending_origin='worker'`, consults the harness ask registry, and reads NO
   asks — correctly: a declared wait waits on the OWNER, not on a question or
   permission ask the registry can see. Pre-fix, "no asks" was the resume
   condition, with NO wait-reason guard on the exit (the stage half got its
   declared-reason guard in #2127 r2 — `TestPin_2127_DeclaredReasonNotClobbered`
   — the resume half never did). The resume write CLEARS
   `pending_input`/`wait_on`/`wait_reason` and re-arms the lease by
   `LeaseDuration` (default 2700s): 19:25:38 + 45m = the ~20:10:50 lapse —
   the soak review's own "reclaimed-as-wedged 45 minutes into a documented
   owner-wait" arithmetic, which is this arm's lease re-arm, identified.
3. **19:34:50** — the row is now an ordinary unflagged in_progress row with a
   due/lapsing lease: the rc1 quiet arms dispatch one further nudge (the
   counter tick the review saw; delivered to an idle session, never answered).
   The stamp's `GREATEST(lease, now()+window)` keeps the resume's 20:10:50
   lease.
4. **20:10:50→20:10:58** — the lease lapses; the next sweep scans the row
   (unflagged, lapsed, live sentinel, no post-sentinel heartbeat); the v2
   silence verdict (`decideVictimV2`'s default arm) issues `ladderWedge`;
   the write fails the row: `stage=failed`, `pending_origin='escalated'`,
   claim cleared. M2's false wedge — a DECLARED owner-question landed in a
   wedge.

The victims scan (`WHERE t.stage='in_progress' AND NOT t.pending_input`) was
never the hole — the wait was destroyed upstream, in a sweep arm that had no
business touching it. Two structural lessons: (a) a freeze predicate held at
the SCAN is only as good as every writer that can clear the flag between
scans; (b) a coupling built to resume its own parks needs the discriminator
(the composer's reason prefix — the SINGLE definition the stage arm already
shares) on BOTH its writes, not just the one a review round happened to
redden.

## The fix (four writes, one contract)

**The wait's exit is the advance-or-declare contract** — a declared user-wait
is immune to the wedge clock; the row sits until the wait resolves or the
manager moves it.

1. **The root cause — the resume half's prefix guard** (reconciler.go,
   `pendingCoupling`): the resume write gains `AND wait_reason LIKE
   pendingWaitReasonPrefix||'%'` — the coupling resumes ONLY the parks it
   staged itself (the composer's prefix, the same key the stage arm's refresh
   leg guards with). A DECLARED wait (worker-authored prose) and the alias's
   reason-less flag (`wait_reason` NULL — `NULL LIKE anything` is NULL, never
   matched) are never the coupling's to clear. The F2 ask-loop escalation on
   the resume side gains the same predicate (a declared wait is an owner
   question already; the stage side's eligibility carried the guard).
2. **The verdict-site belt** (the fix story's charter, literal): the
   `ladderWedge` write's WHERE gains `AND NOT pending_input` — the verdict
   re-checks the row's wait state at the site that owns the verdict. The
   scan's FOR UPDATE makes the belt structural rather than load-bearing in
   today's topology (a flagged row cannot be a scanned victim); the #2129
   post-scan write class (the nudge stamp) is exactly the seam class the belt
   future-proofs, and a guard miss converges by the wait's own exits: no
   wedge, no counter, no event. Both graphs share this write (v3 decisions
   land in the same `ladderWedge` case).
3. **The freeze's nudge arm**: `stampLadderNudgeTx`'s stamp gains `AND NOT
   pending_input` — a wait declared between the sweep's commit and the
   post-commit stamp is never overridden by a sentinel (no slot, no delivery;
   the row lapses to the next sweep, which excludes it).
4. **The reclaim half of the same contract** ("no nudge, no reclaim while a
   human is awaited" — the soak review's words): `reclaimFailedNudgeTx`'s
   write gains `AND NOT pending_input`.

No behavior change beyond the contract: the #2127 ask-based stage/resume
lifecycle (the coupling's own parks) is untouched — pinned green both sides.

## Born-red verification (the discipline: red first, then the fix)

Pins: `pkg/board/wait_freeze_2203_test.go` (integration, PG-harness — local
zonky PG16 on :5433 rebuilt fresh, the 133 .up.sql migrations applied via
psql, `TEST_DATABASE_URL`):

- **2203-A** (`TestPin_2203A_DeclaredWaitSurvivesTheCouplingSweep`): a
  declared wait survives a FULL sweep (rc1 AND the coupling) over a quiet ask
  registry. RED pre-fix: `Resumes=1`, the flag/wait_on/reason destroyed.
- **2203-B** (`TestPin_2203B_DeclaredWaitExpiredNudgeClockNeverWedges`) —
  the charter's born-red pin: a declared user-wait with an EXPIRED nudge
  clock (live unanswered sentinel 10m old, last heartbeat before it, lease
  lapsed — the v2 silence verdict's exact input) does NOT wedge across
  repeated full sweeps: no wedge event, no reclaim, no resume, no sentinel
  dispatched, stage kept, claim kept, no failure overlay. RED pre-fix —
  the production chain end to end (sweep #1's coupling destroys the wait,
  sweep #2's rc1 lands the wedge: observed `stage=failed`,
  `pending_input=false`, claim cleared, the resume event minted). The
  control leg (same row shape, no wait) still wedges — the verdict
  machinery is intact, only its reach over waiting rows is gone.
- **2203-C** (`TestPin_2203C_CouplingParkStillAutoResumes`, no-regression):
  the coupling's OWN park (composed reason) still auto-resumes when the asks
  resolve — flag cleared in place, lease re-armed (the #2127 contract,
  narrowed to its own parks).
- **2203-D** (`TestPin_2203D_AliasFlagNotCouplingResumable`, the boundary):
  the alias's reason-less flag (worker's `move_stage(toStage=pending_input)`,
  `wait_reason` NULL) is not coupling-resumable either — it waits for the
  enumerated exits.

Full battery on the fixed tree: `go build ./...`, `go vet ./...`,
`make fmt-check` clean; the FULL pkg/board integration suite green
(99.587s, every PG-harness pin — the 2043/2044/2100/2124/2127/2129/
kill-test families all hold); the plain unit suite green.

## Scope discipline (what this lane deliberately does NOT touch)

- The wedge verdict machinery itself (the silence predicate, the #2044
  budget, the evidence prose) — unchanged; the control legs pin that.
- The v3 arms (`decideV3`, the scans, the escalate/defer writes) — the v3
  victims scan already excludes pending_input; the shared wedge write now
  belts it.
- The persona re-arm pass's in_review writes (`rc1PersonaClaims`) — a
  DIFFERENT lifecycle (persona claims), scan-protected
  (`personaRearmCandidatesSQL`'s `NOT t.pending_input`); noted as adjacent
  follow-up territory (the same write-belt discipline would fit), not
  smuggled into this fix.
- The wedge/escalation counters' workspace/task labels — soak finding F3,
  owned by the re-soak instrumentation (Phase 2's review surface), not this
  fix.

## Post-merge sequence (Phase 2 — the re-soak, the operator legs this story carries)

Per the lane-4 handoff (florid-trinket-leaves) and the story's charter, in
order — nothing here runs before the fix deploys:

1. **v0.44.28 release prep** — the #2202 pattern: the [Unreleased] entry
   moves under `## [0.44.28] - <date>`, `helm/Chart.yaml` appVersion bumps
   (chart version only if `helm/` changed; `TestChart_AppVersion_MatchesLatestRelease`
   + `make repolint` gate it); the orchestrator cuts the tag; release.yml.
2. **The ops bump** — the #2950 pattern: GitRepository `ref.tag` + the four
   image tags + the three delivery digests from the run's Merge
   (Agentd|Opencode|Pi) Manifest canonical prints, each digest-GET verified,
   `./local/release-preflight.sh` P1-P4 PASS, the orchestrator merges.
3. **FORCE ROLL** — the OWNER's directive, recorded here: ONCE, this fleet,
   only AFTER the fix deploys (forceRoll on unfixed code re-fails M2 on the
   same bug) — the agentd update-policy path that force-restarts every
   workspace pod. This is the activation method decision (the story's
   option (a)); the activation timeline is recorded beside the counters.
4. **The re-soak window** — opens on the ACTIVATED fleet:
   `scripts/soak-review.sh` (r2-hardened) snapshots at window start AND end
   (refresh `snapshots/pod-ips.txt` after the roll), `review <from> <to>`.
   Evidence lands in `reports/evidence/tsk-salted-sturgeon-slogs/`. The
   three metrics must be NON-VACUOUS this time (the first soak's M1/M3 were
   vacuous — zero activation; the presence leg needs the rolled fleet).
   M2 (zero false-wedge escalations) is the hard gate — the fix verified in
   production.
5. **The v1 retirement decision** — re-decided on the re-soak's evidence
   (owner go/no-go recorded in the evidence dir); the current record stands
   at NO-GO/HOLD. Nothing deletes before a GO.

## Review round r1 — the discriminator is reserved at the verb (CLOSED)

The AI review (CHANGES_REQUESTED at head `c473f4f86`) found one finding,
the robustness gap that survives adversarial review: the resume guard's
discriminator — `wait_reason LIKE 'worker session holds%'` — was
FORGEABLE worker prose. `validateWaitReason` ran only the length cap +
placeholder scan, so a declared `board_wait{waitOn=user}` reason
beginning with the composer's phrasing passed verbatim, and the first
quiet-registry sweep would have treated that DECLARED wait as a
coupling park: flag cleared, dress destroyed, lease re-armed — the
#2203 defect class resurrected through one imitable prefix. The
composer's dress is worker-visible (stored on the row, served by
board_health/reads), so the collision required no adversary — only an
LLM echoing observed platform phrasing. (The review also noted a
sibling fix attempt on the issue thread had designed exactly this
reservation — "DeclareWait refuses a declared reason carrying the
platform prefix" — that attempt's push failed and no branch/PR exists;
the idea is right regardless of its origin.)

**The fix** (`pkg/board/wait.go`): `validateWaitReason` refuses a
reason carrying `pendingWaitReasonPrefix` — the reserved-namespace
discipline. The verb is the only writer that could forge the key; with
it refused, the prefix stays the SINGLE key telling the coupling's own
parks from declared waits, unforgeable at rest.

**Pins**: 2203-E (`TestPin_2203_DeclaredReasonCannotCarryTheCouplingPrefix`)
— a declared reason beginning with the platform prefix refuses at the
verb edge (GuardInput, no row change, no dress) for BOTH wait classes
(the event-wait's reason rides the row too); the worker's own reworded
prose passes. 2203-F
(`TestPin_2203_ExhaustedBudgetDeclaredWaitNotAskLoopEscalated`) — the
review's second ask: a declared wait on an EXHAUSTED ask-episode budget
(the resume-side F2 arm's reach, previously un-pinned) is never
ask-loop-escalated out of its wait — the row sits with its claim and
dress; the control leg (the coupling's OWN park, composed prefix) still
escalates — the F2 arm intact over its own parks.

Full battery re-verified on the round-1 tree: build/vet/fmt-check
clean; the FULL pkg/board integration suite green (79.8s).

## Files

- `pkg/board/reconciler.go` — the four write guards (resume half + F2
  escalate predicate, wedge verdict belt, nudge stamp, failed-nudge
  reclaim).
- `pkg/board/wait.go` — review round 1: the composer's prefix is a
  reserved namespace; `validateWaitReason` refuses a declared reason
  carrying it.
- `pkg/board/wait_freeze_2203_test.go` (NEW) — the six born-red pins.
- `CHANGELOG.md` — the [Unreleased] entry.
- `COORDINATE.md` — this lane's row.
- This worklog.
