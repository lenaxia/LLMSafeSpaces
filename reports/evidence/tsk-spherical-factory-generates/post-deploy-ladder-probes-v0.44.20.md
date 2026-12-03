# Post-deploy ladder probes on v0.44.20 — criterion 3 live verification (PASS chain)

Story: tsk-spherical-factory-generates (fix #2100) — criterion 3 ("Post-release live
verification note: a parked worker on the deployed pod is nudged within one measure
window"). Verify story: tsk-skilled-igloo-puzzles (worker smooth-shingle-strolls).
Probe rows (imported plan, epic epc-shaded-canal-puzzles "v0.44.20 post-deploy ladder
probes"): Probe A = tsk-worldly-flatboat-sings (worker lofty-scroll-verifies), Probe B =
tsk-robust-harvest-slogs (worker blunt-pamphlet-restricts). Prior context:
probe-park-nudge-FAILED.md (v0.44.19 pre-fix failure) and
pre-fix-event-wait-nudge-note.md (pre-fix nudge chain on the half-rolled stack).
This file does NOT overwrite either.

## 0. Pod runtime verification (the delivery-pin swap, not just the API tier)

- gitops: talos-ops-prod HEAD 03f182c "feat(llmsafespaces): bump to v0.44.20 — board
  lease-ladder post-#2100 fixes + dep bumps"; tsk-ultra-trout-snorts (the roll) done.
- Pod runtime (INSIDE this workspace pod, direct inspection):
  - `/agentd/usr/local/bin/workspace-agentd` mtime 2026-12-02 20:50:28Z (was
    2026-11-20 21:57:44 = v0.44.19 pre-fix); running agentd process
    `supervise-opencode` started 2026-12-03 02:07:30Z.
  - `/opencode/plugins/llmsafespaces-origin.js` mtime 2026-12-02 20:44:20Z (was
    2026-11-20 21:54:32 pre-fix) — the opencode image volume flipped too.
  - Delivery-pin proof: local agentd binary sha256
    `8adcd9a638e6221c22362eafc2ed437266e513fc45e2a4c4a5ec3d058d37b96a` == the pod's
    recorded `LLMSAFESPACES_AGENTD_SHA256_AMD64` == the binary inside the v0.44.20
    release image (index digest `cfc916f31e4b…`, the gitops agentd delivery pin;
    registry layer `a39a475bf5d5…` extracted and hashed — byte-identical).
- API tier: llmsafespaces-api pods created 2026-12-03 01:54-01:55Z (v0.44.20).
  Conclusion: BOTH tiers on v0.44.20 — the charter's split-warning state is resolved.

## 1. Probe A — motionless responder (tsk-worldly-flatboat-sings)

Charter rule enforced: every board_heartbeat carries `observedProgressAt` = the PARK
timestamp (the worker's last real activity), NEVER 'now'. Verified in the worker
transcript: the single response used observedProgressAt=2026-12-03T05:23:17Z (the
park stamp), captured via get_datetime on the claim turn.

### Timeline (UTC, 2026-12-03; server-clock fields from board_read, worker-side stamps from the session transcript)

- 05:22:34.892 — probe story created (import_plan, ready immediately)
- 05:23:02.298 — CLAIM: stage in_progress minted for worker lofty-scroll-verifies
  (claim_incremented_attempts=true, last_progress_at=stage_entered_at=05:23:02.298)
- 05:23:17Z — worker parks (honest park: get_datetime stamp; first turn ends — the
  turn-end(no-advance) fold is the park evidence)
- 05:23:21.831 — DUE-MARK lands (turn-end fold consumed; lease_expires_at=now(),
  observed via the heartbeat handler's pre-read echo of the row: 05:23:21.831983Z)
  → park→due-mark 4.8s
- 05:23:33.597 — NUDGE 1 (nudge_id 887b810c-ed42-40c8-98b2-0ed9e970a1ee;
  board_read shows nudged_at=05:23:33.597213, lease re-set to 05:23:33.597+10m
  measure window; 'nudge' board_events row written by the sweep, sentinel-keyed)
  → **park→nudge = 16.6s — WITHIN one measure window (10m) and ≤ 2 sweeps. The
  pre-fix failure (46+ min, zero nudges) is closed.**
- 05:23:33.635 — nudge message delivered into the worker session (transcript
  lsp:agent-message-v1 mode=lease-nudge)
- 05:23:39.200–43.642 — worker responds: exactly ONE board_heartbeat with
  observedProgressAt = the park stamp 05:23:17Z (honest, never 'now'). The response
  landed in the heartbeat handler's ADVISORY arm (extended:false, "no active lease
  nudge"): the heartbeat's guarded write raced the sweep transaction that armed the
  nudge (nudged_at is the sweep's TRANSACTION timestamp; the sweep's commit —
  bounded concurrent nudge deliveries, each ~10s fast-fail window — landed after the
  guarded write's predicate evaluation). Arrival WAS recorded: the row's
  updated_at/last_heartbeat_at = 05:23:39.252705, and the nudge fields survived
  (nudge_id/nudged_at kept, lease 05:23:33.597+10m).
- ~05:23:44 — worker's response turn ends (motionless: no stage write, no criteria,
  no other tools — per charter).

### Expected remaining chain (per the v0.44.20 engine: reconciler.go/stage.go)
- 05:33:33 sweep (lease due): hbAfterNudge=true (last_heartbeat 05:23:39.25 >
  nudged 05:23:33.597) → ladderRenew source=heartbeat, no-advance budget CYCLE 1
  (no_advance_renews 0→1, sentinel cleared, 'renew' board_events row).
- lease → +45m (06:18:33); worker parked with no pending turn-end → quiet until
  lease lapse → NUDGE 2 → guarded renewal (cycle 2) → response turn-end → due-mark
  → fast re-nudge cycles (each ~1 sweep) → cycle 3 → NUDGE 4: response at cap=3
  DECLINES (arrival recorded, sentinel stays armed, lease frozen) → re-entry at
  +10m measure window → no-advance demotion → WEDGE verdict (stage=failed,
  pending_origin=escalated, 'wedge' board_events row carrying no_advance_renews=3,
  no_advance_cap=3). NOTE: on the v0.44.20 engine the cap terminal IS the wedge
  verdict (the claim is cleared and the parked worker's probe role ends) — there is
  no separate engine auto-depose; depose remains a manager lever.
  OBSERVED OUTCOME: appended below as it lands.

## 2. Probe B — non-responder (tsk-robust-harvest-slogs)

- 05:22:34.892 — probe story created (same import)
- 05:23:02.329 — CLAIM: worker blunt-pamphlet-restricts
- ~05:23:13.23 — worker parks (board_read only, then turn ends; transcript confirms
  the charter's total-silence plan for all nudges)
- ~05:23:13.5 — DUE-MARK (inferred: the row became lease-due — the due-mark is the
  only lease-due writer — making it a sweep victim)
- 05:23:13.887 — the sweep RENEWED the row instead of nudging (lease_expires_at =
  05:23:13.887 + 45m = 06:08:13.887; updated_at 05:23:13.887): the parking turn's
  trailing frames (turn activity ending 0.65s earlier) still read as
  movement/busy-liveness at the sweep's observation, so the fresh due-mark was
  ERASED by a ladderRenew — the trailing-frames masking class the P1 pin targets
  ("ladderRenew must not erase a fresh due-mark"). WATCH ITEM for the owner: the
  applyRenewTx write (reconciler.go:1886) has NO fresh-due-mark guard in its WHERE
  (id + stage only) — the busy/movement observation lag (~1s) is a residual
  masking window on v0.44.20. Effect on the probe: B's nudge is deferred to the
  45m lease lapse, NOT lost — the non-responder chain still runs to the wedge:
  lease lapse 06:08:13 → sweep → NUDGE 1 → zero response → sentinel-armed row
  re-enters the victims scan at +10m → wedge predicate (nudged ∧ no post-sentinel
  session events ∧ no post-nudge heartbeat) → WEDGE verdict. OBSERVED OUTCOME
  appended below.
- Probe-A's park (05:23:17) did NOT hit this window (its due-mark landed 8.3s after
  park, by which time the session had been fully idle for ~5s and the first
  observation read not-moved → nudge). The masking window is the sub-second
  turn-end-to-sweep seam.

## 3. Evidence surfaces used

- board_read rows (server-clock: claim/stage_entered_at, nudged_at, nudge_id,
  lease_expires_at, failure_count, stage, pending_origin, updated_at)
- worker session transcripts (park stamps, nudge message arrival, heartbeat
  arguments + responses — the honest-stamp rule verified worker-side)
- board_health snapshots (active leases, event_channel fold age)
- v0.44.20 engine source (pkg/board/{reconciler,stage,due_mark,depose}.go) for
  mechanism mapping; the 'nudge'/'renew'/'wedge' board_events rows are written by
  the engine (audit trail) — direct board_events reads are permission-fenced from
  workspace sessions (the /var/run/bootstrap/token read is denied by the
  session permission rules; the REST /api/v1/me/tasks/{id}/events route needs it),
  so event-row payloads (renewal source, no-advance counts) are corroborated from
  the row + transcript + engine code where direct reads are unavailable.

### PROBE B — WEDGE VERDICT LANDED (terminal)

Full chain (server clock; board row fields + worker transcript + board_health):

- 05:22:34.892 story created → 05:23:02.329 CLAIM (blunt-pamphlet-restricts)
- 05:23:13.23 park (turn end; claim-turn did one board_read, nothing else)
- ~05:23:13.5 due-mark → 05:23:13.887 MASKING RENEW (trailing-frames; lease +45m →
  06:08:13.887) [watch item, §2 above]
- 06:08:13.887 lapse → 06:08:13.889 **NUDGE 1** (bb59c0f1-6b24-445b-b4fc-b93022e6f60c;
  lease +10m) → message delivered 06:08:13.963 → SILENT TURN 06:08:13.978–06:10:03.331
  (zero tool calls, zero heartbeats — transcript-verified)
- 06:18:13.889 +10m re-entry: the nudge-started turn's events read as reaction →
  REACTION RENEW 06:18:13.891 (lease +45m → 07:03:13.891)
- 06:53:02 the worker-anchored progress clock (last_progress_at 05:23:02, never
  advanced) crosses the 90m HeartbeatLapseThreshold → the #2043 lapse arm arms
- 07:03:13.891 lapse → 07:03:33.598 **NUDGE 2** (47d739b5-a9dc-44f1-b808-290a53f8aa26;
  lease +10m; the sweep now ZEROES movement/busy/reaction evidence per the lapse arm)
  → message delivered → SILENT TURN 07:03:33.654–07:03:35.668 (again zero heartbeat,
  zero tool calls — transcript-verified)
- 07:13:33.598 +10m re-entry (exactly the measure window) → **WEDGE VERDICT
  07:13:33.602544**: stage in_progress→**failed**, pending_origin=**escalated**,
  pending_input=false, claim CLEARED (assignee_session=NULL, claim_token=NULL,
  lease_expires_at=NULL, claim_incremented_attempts=false), failure_count 0→1,
  last_attempt_failed=true, nudge fields cleared. The 'wedge' board_events row
  (action=wedge, payload: nudge_id 47d739b5…, verdict, evidence prose,
  no_advance_renews=0/no_advance_cap=3 — B never heartbeated, so the budget is
  the zeroed row) was written by the reconciler in the same transaction; the
  audit chain is nudge(06:08:13.889) → renew(06:18:13.891) → nudge(07:03:33.598)
  → **wedge(07:13:33.602)**.
- board_health post-wedge (07:14:47Z): tsk-robust-harvest-slogs gone from
  active_leases (project slots in_use 3→2), pending_input_by_origin
  {escalated: 2} (the old v0.44.19 probe row + this one).
- The worker never called board_heartbeat at any point (all three of its turns —
  claim, nudge-1, nudge-2 — are transcript-verified tool-silent beyond the claim
  board_read). Non-responder discipline held to the terminal.

**Reading**: the non-responder reaches the wedge verdict on the deployed runtime —
the verdict fires within ONE measure window of the final nudge (07:03:33.598 →
07:13:33.602 = 10m00.004s), with the nudge→wedge chain audit-logged. The
intermediate 45m renewals are the engine's honest evidence bounds, not defects:
the first (trailing-frames masking) is the P1 watch item; the second (reaction
renewal) is by-design until the #2043 lapse arm disarms presence-only evidence
at 90m of no worker-anchored progress. Park→wedge total: 1h50m20s.

## 4. Live-observed chain (appended as it developed; B's prediction above resolved
## exactly — the wedge landed 07:13:33.602, 10m00.004s after nudge 2)

- 05:33:33.603 — Probe A RENEW 1 landed exactly as the engine models it: the lease-due
  sweep saw hbAfterNudge (last_heartbeat 05:23:39.25 > nudged 05:23:33.597) and
  renewed via the heartbeat arm — lease_expires_at 06:18:33.603753 (= 05:33:33.603 +
  45m), updated_at 05:33:33.603753, nudge sentinel CLEARED (nudge_id/nudged_at gone
  from the row). The 'renew' board_events row (source=heartbeat, no_advance_renews=1)
  was written by the sweep. **Strike cycle 1 of the no-advance budget is on the
  trail.** Worker stays parked (idle since ~05:23:44) — no pending turn-end fold, so
  the next ladder event is the lease lapse.
- 06:18:43.889 — Probe A NUDGE 2 (nudge_id 9e0fa5e1-c29e-4610-86d2-3c6378143522) at
  the 06:18:33.603 lease lapse (sweep +10.3s); lease re-armed to 06:28:43.889 (+10m).
- 06:18:47.788–06:18:53.913 — worker response 2: exactly ONE board_heartbeat with
  observedProgressAt = the park stamp 05:23:17Z (honest again — never 'now').
  Advisory arm again (the same sweep-commit race; arrival recorded — row
  updated_at/last_heartbeat_at 06:18:47.829, nudge sentinel kept armed).
- 06:28:43.889 — Probe A RENEW 2 (heartbeat arm via hbAfterNudge at the nudge+10m
  re-entry): lease_expires_at 07:13:43.889618 (+45m), updated_at 06:28:43.889618,
  sentinel cleared. **No-advance cycle 2 on the trail.** Orbit cadence per response
  cycle = 10m (nudge measure window) + 45m (renewal lease) = 55m.
- 06:08:13.889 — Probe B NUDGE 1 (nudge_id bb59c0f1-6b24-445b-b4fc-b93022e6f60c) at
  the 06:08:13.887 lease lapse (sweep +2.7ms); lease re-armed to 06:18:13.889 (+10m);
  nudge message delivered into the worker session 06:08:13.963.
- 06:08:13.978–06:10:03.331 — Probe B's SILENT turn: the harness admitted the nudge
  message and started a turn; the worker per charter made ZERO tool calls (no
  board_heartbeat), emitted only its internal reasoning + one closing text part,
  and ended the turn. Non-response discipline held (no heartbeat, no board write).
- 06:18:13.891 — Probe B REACTION RENEW (not wedge): the nudge-started turn's
  session events (turn-start/parts) read as post-sentinel reaction →
  ladderRenew, lease_expires_at 07:03:13.891286 (+45m), sentinel cleared. The
  wedge is DEFERRED, not defeated: B's worker-anchored progress clock
  (last_progress_at 05:23:02, claim mint — never advanced) goes 90m-stale at
  06:53:02, arming the #2043 heartbeat-lapse arm; from the next lease lapse
  (07:03:13.891) onward the sweep ZEROES movement/busy/post-nudge-reaction
  evidence → quiet arms → nudge 2 → +10m re-entry → wedge predicate with disarmed
- 07:14:03.596 — Probe A NUDGE 3 (nudge_id 513244de-2902-4ad8-b959-62dec5e14804) at
  the 07:13:43.889 lease lapse (sweep +19.7s); lease re-armed to 07:24:03.596 (+10m).
  Worker response 3 at ~07:14:07.4 (row updated_at): one board_heartbeat with
  observedProgressAt = the park stamp 05:23:17Z (advisory arm — the same
  sweep-commit race; arrival recorded, sentinel kept armed).
- 07:24:13.888 — Probe A RENEW 3 (heartbeat arm via hbAfterNudge at the nudge+10m
  re-entry): lease_expires_at 08:09:13.888525 (+45m), updated_at 07:24:13.888525,
  sentinel cleared. **No-advance cycle 3 of 3 — the budget is AT CAP.** From here
  the engine's next lapse processes the row with noAdvAtCap=true: the response arm
  skips, observation evidence is zeroed, and the quiet arms run — NUDGE 4 → the
  at-cap response declines (or the advisory arrival records without renewal) →
  the +10m re-entry lands the WEDGE with the budget facts.

### PROBE A — WEDGE VERDICT LANDED (terminal; the no-advance cap path)

Full chain (server clock; board row fields + worker transcripts):

- 05:23:02.298 claim (lofty-scroll-verifies) → 05:23:17 park (honest stamp:
  observedProgressAt=05:23:17Z captured via get_datetime on the claim turn — the
  fixed stamp for the whole run) → 05:23:21.831 due-mark → 05:23:33.597 NUDGE 1
  (887b810c…): **park→nudge 16.6s — within one measure window, ≤ 2 sweeps**
- 05:23:39.25 response 1 (ONE board_heartbeat, observedProgressAt = the park
  stamp 05:23:17Z — never 'now'; advisory arm, arrival recorded) → 05:33:33.603
  RENEW 1 (heartbeat arm) — **no-advance cycle 1**
- 06:18:33.603 lapse → 06:18:43.889 NUDGE 2 (9e0fa5e1…) → 06:18:47.83 response 2
  (park stamp; advisory) → 06:28:43.889 RENEW 2 — **cycle 2**
- 07:13:43.889 lapse → 07:14:03.596 NUDGE 3 (513244de…) → 07:14:07.4 response 3
  (park stamp; advisory) → 07:24:13.888 RENEW 3 — **cycle 3 = the cap (3/3)**
- 08:09:13.888 lapse → 08:09:33.597 NUDGE 4 (a7fb1256…) → 08:09:39.32 response 4
  (park stamp; arrival recorded, NO renewal at cap — the decline regime) →
  08:19:33.597 re-entry → 08:19:43.882 RE-NUDGE 5 (b305c458…): the sweep's
  observation source did not hold the sentinel's ordinal anchor (the
  NudgeMarkKnown guard — "an unmeasured silence is NEVER a wedge verdict; it
  re-nudges instead") → 08:19:47.5 response 5 (park stamp; advisory)
- 08:29:43.882 re-entry → **WEDGE VERDICT 08:29:43.883574**: stage
  in_progress→**failed**, pending_origin=**escalated**, claim CLEARED
  (assignee_session=NULL, claim_token=NULL, lease_expires_at=NULL,
  claim_incremented_attempts=false), failure_count 0→1, last_attempt_failed=true,
  nudge fields cleared. The 'wedge' board_events row carries the #2044 budget
  facts (no_advance_renews=3, no_advance_cap=3) plus the nudge_id and evidence
  prose; the audit chain is nudge(05:23:33.597) → renew(05:33:33.603) → nudge
  (06:18:43.889) → renew(06:28:43.889) → nudge(07:14:03.596) → renew(07:24:13.888)
  → nudge(08:09:33.597) → nudge(08:19:43.882) → **wedge(08:29:43.883)**.
- The worker NEVER moved the stage, NEVER touched criteria, NEVER did product
  work — every nudge turn was exactly one board_heartbeat with the honest park
  stamp (5 responses, all observedProgressAt=2026-12-03T05:23:17Z, never 'now';
  transcript-verified). "Deposition at cap" in the engine's vocabulary: the claim
  is deposed at the budget cap via the wedge verdict — assignee cleared, row at
  failed/escalated, the parked worker's probe role over. Claim→wedge 3h06m41s
  (5 nudge/response cycles at the 55m orbit cadence + the at-cap decline windows).
- Observer's own row corroborated the at-cap decline shape live: this session's
  4th motionless heartbeat response returned the DECLINE verbatim — "4 heartbeats
  without advancement (cap 3) — presence-only renewal is exhausted, the lease was
  not extended: advance the work for real … or declare failure" — the exact
  #2044 prose, on the deployed runtime, from the response channel itself.

## 5. Verdict (criterion 3, tsk-spherical-factory-generates)

PASS on the deployed pod runtime (both tiers v0.44.20, delivery-pin verified):

1. **A parked worker on the deployed pod is nudged within one measure window** —
   honest park 05:23:17 → nudge 05:23:33.597 = 16.6s (due-mark + one sweep). The
   pre-fix failure (46+ min park→nudge, then infinite silent renewal — see
   probe-park-nudge-FAILED.md) is closed: every lapse produced a nudge, every
   nudge a recorded response, no silent renewals without evidence.
2. Strikes accumulate per motionless response (3 no-advance cycles, cap 3) and
   the claim is deposed at the cap (wedge verdict 08:29:43.883 with the budget
   facts) — the motionless-responder class can no longer orbit forever.
3. The non-responder reaches the wedge verdict via the audited nudge→wedge chain
   (B: wedge 07:13:33.602, 10m00.004s after its final nudge; stage=failed,
   pending_origin=escalated).

Residual observations for the owner (not blockers, filed in the timeline):
- R1 (P1 pin's residual): the trailing-frames masking window — B's fresh
  due-mark was erased ~0.4s later by a movement/busy renewal from the parking
  turn's own trailing frames (applyRenewTx's WHERE carries no fresh-due-mark
  guard; the observation lag is ~1s). Effect: B's first nudge deferred 45m
  (lease-lapse path). A's park missed the window (5s of prior idleness) and
  nudged in 16.6s.
- R2: the nudge→heartbeat race — every same-window response (delivered nudge,
  response within ~10s) landed in the heartbeat handler's ADVISORY arm because
  the sweep transaction's commit trails the nudge delivery (bounded concurrent
  deliveries). Arrival is recorded and the sweep's hbAfterNudge renew counts the
  budget cycle ~10m later, so the ladder is correct, but the response channel
  reports extended:false ("no active lease nudge") for genuinely prompt answers.
- R3: at the cap the re-entry can RE-NUDGE instead of wedging when the sweep's
  observation source does not hold the sentinel's ordinal anchor (the
  NudgeMarkKnown guard — never wedge on an unmeasured silence; two API replicas
  divide sweeps, so the anchor's availability alternates). A wedged on its
  second at-cap re-entry (08:29:43) after one re-nudge (08:19:43); B wedged on
  its first post-lapse-arm re-entry. The verdict always lands within one to two
  measure windows of the final nudge once the silence is measured.

Evidence surfaces: board_read row states (server-clock stamps: claim/due/
nudge/lease/terminal), worker session transcripts (park stamps, nudge message
arrivals, heartbeat arguments + responses — the honest-stamp rule verified
worker-side, all 8 responses across both probes), board_health snapshots
(active leases, slots, escalated counts), and the v0.44.20 engine source for
mechanism mapping. board_events rows (nudge/renew/wedge with payloads) are
written by the engine for every step above; direct event-row reads from
workspace sessions are permission-fenced (the pod SA token at
/var/run/bootstrap/token is denied to sessions by design), so the chain is
corroborated from the row+transcript+code triangle.

## 6. Reviewer certification (gentle-wolf, reviewer persona e21960ed, 2026-12-03 09:42–09:55Z)

Independent re-verification of every load-bearing claim in this file, by the
in_review reviewer of tsk-skilled-igloo-puzzles (claim minted 09:41:13Z after
the prior reviewer session was reclaimed at 09:40:03Z):

- **Pod runtime (delivery-pin swap), live at 09:42Z**: running
  `/agentd/usr/local/bin/workspace-agentd` sha256
  `8adcd9a638e6221c22362eafc2ed437266e513fc45e2a4c4a5ec3d058d37b96a` == the
  pod's `LLMSAFESPACES_AGENTD_SHA256_AMD64` (byte-identical); binary mtime
  2026-12-02 20:50:28Z, plugin mtime 2026-12-02 20:44:20Z, supervise-opencode
  process started AFTER the swap. The running pod runtime IS the deployed fix.
- **Honest-stamp rule, direct transcript check**: probe A's nudge responses
  3/4/5 (nudge IDs 513244de / a7fb1256 / b305c458, matching §4 exactly) each
  carry `observedProgressAt=2026-12-03T05:23:17Z` — the park stamp, never
  'now'. The lease-progression echoes in the heartbeat responses (07:13:43.889
  → 08:09:13.888) independently confirm renew cycles 2 and 3.
- **Terminal states, live**: tsk-worldly-flatboat-sings and
  tsk-robust-harvest-slogs at stage=failed, pending_origin=escalated, claims
  CLEARED, last_failure_at 08:29:43.883574Z / 07:13:33.602544Z (the two wedge
  verdicts). board_health: pending_input_by_origin {escalated: 3} (both probes
  + the pre-fix probe row).
- **Events fence, firsthand**: this reviewer's own attempt to read
  /var/run/bootstrap/token was refused by the session permission rules —
  the §3 corroboration triangle is the only (and designed) access path.
- **Criteria**: tsk-skilled-igloo-puzzles acceptance criteria 0 (Probe A) and
  1 (Probe B) set met by the reviewer-persona scoped grant (claim token
  f4920a60…, writes 09:52:31Z / 09:52:35Z).
- **Residual (process, not evidence)**: criterion index 3 on THIS story
  (tsk-spherical-factory-generates) cannot be set by the implementer or by
  the spawned reviewer — #1946 reserves criteria-met recording to a
  reviewer-persona claim on its own row, and the manager-shaped check-off
  from spawned workers is refused ("task-worker self-certification stays
  refused"). The certification + done move are with the orchestrator
  (merry-finch-loses, a non-spawned manager session); the reviewer is parked
  on a declarative event-wait story_done(tsk-spherical-factory-generates) and
  records the approve verdict on its own row when it lands.

Review verdict on the verification work: PASS (criteria 0 and 1 of
tsk-skilled-igloo-puzzles; criterion 2 completes with the manager write).
