--------------------------- MODULE FailureAccounting ---------------------------
(***************************************************************************
 * A TLA+ model of the LLMSafeSpaces board's FAILURE-ACCOUNTING FSM — the
 * per-episode failure counter under its competing reclaim arms, and the
 * evidence consults that decide them. This is the formal leg of the
 * 2026-12-19/20 pickup-starvation storm's class — the board-consumption
 * twin of IC-4 (wedged busy-state) in docs/harness-behavior-contract.md:
 * B3's L3 arm owns "session_index matches the pod's truth" and its
 * degradation rule ("an UNREADABLE witness degrades conservatively");
 * this module formalizes the two disciplines the storm violated —
 *
 *   ACCOUNTING   a claim episode's failure counts EXACTLY ONCE: the
 *                reclaim arms (RC1's lapse reclaim, the phantom reap,
 *                the persona lapse, depose) compose their increments
 *                through the mint-anchor gate
 *                (failure_episode_gate.go: last_failure_at predates the
 *                claim's mint clock), so failure_count <= attempts is an
 *                INVARIANT under every arm interleaving.
 *   VERDICT      a consult that cannot answer never mints a verdict:
 *                an ABSENT registry row is UNKNOWN — never death, never
 *                zero (the honest mapping board_death.go /
 *                board_turn_evidence.go landed in the storm fix); only a
 *                PRESENT row answers (a soft-deleted row is provably
 *                gone; a present-and-quiet row is the stillborn
 *                trigger).
 *
 * THE STORM (2026-12-19 20:31Z–22:27Z and 2026-12-20 01:34–02:05Z, the
 * live evidence): the spawn-death scan minted 64 spawn_failed events in
 * 30 hours while the workers' turns ran and streamed — ses_d6f790ad's
 * session_index row held 112 messages against its zero_turn_evidence
 * verdict. Two unreachability mappings answered as VERDICTS: an absent
 * row read (0, nil) ("never indexed = never turned") and (true, nil)
 * ("no record = provably gone"); the stored refs were PHRASE-form
 * identities (session_index.short_id) the consults never actually looked
 * up. The verdicts drove the churn: rearm -> dispatch -> false death ->
 * phantom reap (the row STAYS in_progress with lease NULL) -> RC1's
 * lapse arm matches lease IS NULL next sweep -> the SAME episode counted
 * TWICE (the live 6-vs-3 shape: failure_count=6 against attempts=3) ->
 * the stories parked behind doubled backoff while the fleet saturated.
 * The two arms are the model's PhantomReap and RC1Reclaim, exactly as
 * production composes them — the phantom's ghost is the ABSENT owner
 * (the scan's NOT EXISTS arm, phantom_reap.go:146-153), the row the
 * storm's own e2e leg B replays.
 *
 * WHAT THE MODEL PROVES (all TLC-checked, complete state space):
 *
 *   SAFETY
 *     TypeOK                  the FSM's types hold at every state.
 *     AccountingSanity        failure_count <= attempts at every state,
 *                             under EVERY arm interleaving — the mint-
 *                             anchor gate counts an episode's FIRST
 *                             failure only; the requeue columns always
 *                             land. This is the invariant the storm
 *                             broke (the 6-vs-3 rows).
 *     NoClaimOnTerminal       a failed row holds no live claim — the
 *                             terminus is claim-less (SprintBoard's
 *                             NoClaimOnTerminal, restated in the
 *                             accounting coordinate system).
 *     CooldownBounded         a written cooldown never exceeds the
 *                             clock bound (the one-hour cap's shape —
 *                             the park is a pause, never a dead end).
 *
 *   LIVENESS (under WF on Tick — the clock is the only fairness the
 *   discipline needs; the environment stays unfair: the registry may
 *   flip at any step, the manager may never rearm)
 *     CooldownReleases        a cooldown window always releases: the
 *                             clock is fair, the window is bounded —
 *                             the row returns to claimable. The storm's
 *                             end state (parked, unclaimable, invisible)
 *                             is structurally unreachable.
 *
 * MODELING CHOICES (each a documented abstraction, not a shortcut):
 *   - ONE row, TWO arms: the accounting composition the storm lived in
 *     is the phantom-reap -> RC1 pair (the phantom clears a live
 *     ghost-owned claim and the row STAYS in_progress with lease NULL;
 *     RC1's lapse arm matches lease IS NULL the very next sweep). The
 *     persona-lapse and depose arms are the same gate composed at their
 *     own predicates — modeled here by the gate itself, not by four
 *     separate actions (the gate is the shared discipline; the arms'
 *     predicates differ, the accounting is one predicate).
 *   - The registry is an ENVIRONMENT variable with four states: present
 *     (a live row — the session registered and shows turns),
 *     presentQuiet (a present row with message_count 0 — the true
 *     stillborn shape), absent (no row: the event-fed index lagged, the
 *     session never registered, or the ref is the wrong identity form —
 *     the three are indistinguishable to the consult, which is the whole
 *     point), deleted (a soft-deleted row — the PROVABLE death). The
 *     environment may flip it nondeterministically between steps: the
 *     index is event-fed and the truth plane can move under the FSM.
 *   - The mint-anchor gate is the model's `Gate` operator, evaluated
 *     against the row's own lastFail and mintClock — the production
 *     gate's SQL CASE reads the row's own columns under the row lock;
 *     the model's atomic step is the same discipline (no scan-side
 *     snapshot to race).
 *   - The spawn-error class (the C1 fleet-cap / gateway 429 refusals
 *     burning attempts at boot) is OUT OF SCOPE — it is the
 *     provider-availability retry budget (#2420 item 2), a different
 *     lever; this module owns the accounting and verdict disciplines
 *     once a session is minted. A claim here always mints.
 *   - MaxAttempts = 3 is production's cap (pkg/board/board.go:278). The
 *     accounting properties are cap-insensitive (the gate compares the
 *     clocks, not the counters); the bound keeps TLC complete.
 *   - NoVerdictFromUnknown is enforced STRUCTURALLY (the VERDICT arm's
 *     guard excludes the absent-registry consult) and therefore carries
 *     no separate check of its own: an invariant against a structural
 *     exclusion is vacuous. The distinction that makes the exclusion
 *     honest: the PHANTOM'S action on an ABSENT registry is a RECLAIM
 *     — the ghost definition is the scan's own NOT EXISTS arm
 *     (phantom_reap.go:146-153: no live index row, no fresh presence —
 *     the storm's exact precondition, the e2e leg-B shape); the arm
 *     frees the claim and counts the episode through the gate, and it
 *     mints NO verdict. A DEATH VERDICT from an ABSENT registry is the
 *     storm's false fire, and no committed action does it: DeposeEscape,
 *     the module's only verdict-shaped terminal, fires on the provable
 *     "deleted" witness alone. The PROOF is the born-red matrix below —
 *     M1 restores the pre-fix VERDICT mappings (the death consult
 *     answers gone on absent) and TLC REDS on NoVerdictFromUnknown via
 *     the witness (the gate keeps AccountingSanity green under that
 *     churn — the accounting and verdict disciplines are independent;
 *     M0 owns the accounting's unhappy path); the complete exploration
 *     walks every reachable registry/arm pairing.
 *
 * THE 2026-12-29 EXTENSION — THE ANSWERED-CLAIM EXEMPTION
 * (tsk-salted-hurdle-covers; pkg/board/verdict_refusal.go). A reviewer
 * whose verdict was RECORDED but REFUSED (applied=false: the gated
 * (pre-requeue) bounce's refused:backpressure, the Done guard's refused approve, a
 * paused row) idled — its job was done — and the reclaim arms charged
 * the story a strike per reviewer, to the cap (tsk-dual-snorkel-covers:
 * 4 reaps in 23 min; tsk-wooden-nutmeg-stencils: escalated at 5). The
 * fix composes a SECOND gate beside the mint anchor into the arms that
 * can take an in_review claim (the phantom reap, the persona lapse, the
 * resume reconcile): a claim that ALREADY ANSWERED ends with NO
 * increment (failure_count, last_attempt_failed, last_failure_at all
 * kept; the arm's cooldown stays — a damped re-arm, not a strike). The
 * module gains the review stage the exemption lives in:
 *   ToReview       the forward exit (#1813 reset_overlay clears the
 *                  failure overlay) + the reviewer persona mint in the
 *                  same transaction (a non-attempt claim: verdictMints).
 *   RefuseVerdict  the recorded refusal: answered := TRUE (production:
 *                  the review_verdict event's claimRef = the live claim
 *                  token's hash — token-bound, so any re-mint voids it).
 *   Requeue        the applied fail verdict (owner decision 2026-12-30,
 *                  tsk-torrid-pulley-types): in_review -> backlog, the
 *                  reviewer claim ended, nothing minted, no strike; the
 *                  row is marked requeued and its NEXT claim (Claim)
 *                  consumes no attempt — a verdictMints episode
 *                  (SprintBoard's FailRequeue). (Was the #2720 Bounce:
 *                  in_review -> in_progress with a slot-gate-exempt
 *                  implementer claim.)
 *   PersonaLapse   the reviewer's lapsed lease (reconciler.go's persona
 *                  pass) — the mint-anchor gate + the answered gate.
 *   ResumeReap     the chain reconcile (resume_reconcile.go) — the
 *                  UNGATED first-writer arm, answered gate only; the
 *                  owner resolves in the registry but shows no process.
 *   ReviewerRearm  the persona re-arm (past cooldown, under the cap).
 * AccountingSanity is restated over EVERY claim episode — attempts
 * counts implementer claims, verdictMints the reviewer + requeued claims
 * (which consume no attempt): one episode, one count (production's
 * review rows routinely carry failure_count > attempts — the persona
 * lapse counts reviewer episodes; the pre-extension statement was the
 * implementer-only restriction of the same discipline).
 *   AnsweredNeverStrikes  no step raises failures on a row whose live
 *                         claim answered (born-red: NEG_AnsweredStrike,
 *                         AnsweredExempt = FALSE — the pre-fix arms; the
 *                         gate keeps AccountingSanity green under it: a
 *                         strike per reviewer EPISODE is still one count
 *                         per episode — the two disciplines are
 *                         independent, exactly as M0/M1 are).
 *
 * THE 2027-01-01 EXTENSION — THE PAUSED-ROW EXEMPTION
 * (tsk-fuzzy-rodeo-pricks; pkg/board/paused_lapse.go). The orchestrator
 * paused tsk-basic-okra-rockets before a planned workspace restart; its
 * lease lapsed while paused (pause.go: LAPSE, not freeze) and the ladder's
 * paused_lapse reclaim ran the ordinary #1813 write — failure_count 0 -> 1
 * and the implementer's session archived. A manager's park was billed to
 * the story. The module gains the pause flag and the session:
 *   Pause / Resume the manager's flag (the row, its epic or its project —
 *                  one effective bit here). Pause gates claim mints and
 *                  forward stage-writes: Claim, ReviewerRearm and
 *                  ToReview require ~paused.
 *   RC1Reclaim     on a PAUSED row is the NON-STRIKE release: backlog,
 *                  re-queued (the attempts-neutral, implementer-affinity
 *                  next claim), failures / lastFail / cooldown kept, the
 *                  session NOT archived. Unpaused, the ordinary lapse
 *                  archives the deposed session (the #2265 M1 parity).
 *   the reaper arms (PhantomReap, PersonaLapse, ResumeReap, DeposeEscape)
 *                  compose the same exemption through Exempt.
 *   Forgive        the manager's forgiveStrike: failures - 1 (never
 *                  below zero), the clock cleared at zero, the cooldown
 *                  released — every invariant still holds under it.
 *   PausedNeverStrikes    no step raises failures on a paused row
 *                         (born-red: NEG_PausedLapseStrike, PausedExempt
 *                         = FALSE — the pre-fix lapse write).
 *   PausedNeverArchives   no step archives a paused row's session
 *                         (born-red: NEG_PausedLapseArchives, the same
 *                         mutation — the pre-fix write drained it).
 *
 * THE BORN-RED MATRIX (scratch copies, all RED, none committed — the
 * model proves the fix, not the wish):
 *   M0  the gate deleted (the arms count unconditionally — the
 *       production shape pre-fix) -> AccountingSanity RED: the phantom
 *       reap then RC1 reclaim on one episode lands failure_count = 2
 *       against attempts = 1 — the storm's 6-vs-3 shape, reproduced.
 *   M1  the pre-fix VERDICT mappings restored (the death consult
 *       answers GONE on the ABSENT registry — DeposeEscape widened to
 *       fire on absent AND the witness minted; the phantom's
 *       absent-reap is the committed shape, not a mutation — it is a
 *       reclaim, never a verdict) -> NoVerdictFromUnknown RED: the
 *       absent-consult false fire terminals rows the truth plane never
 *       saw (the storm's 38 false deaths in 100 minutes). The gate
 *       keeps AccountingSanity green under the same churn — the two
 *       disciplines are independent, and M0 owns the accounting's.
 *   M2  both fixes deleted (the storm's exact code) -> both paths RED
 *       together; the churn is reachable end-to-end (rearm -> dispatch
 *       -> false death -> double count -> the cap with one healthy
 *       episode burned twice).
 * \* The matrix's run traces live in the PR description; the committed
 * \* module is the post-fix shape (M0/M1/M2 are scratch mutations).
***************************************************************************)
EXTENDS Naturals

CONSTANTS
    MaxClock,      \* the wall-clock bound (the CONSTRAINT keeps TLC complete)
    MaxAttempts,   \* production's cap: 3 (pkg/board/board.go:278)
    NullClock,     \* the lastFail/cooldown shape for "none" (the SQL NULL)
    AnsweredExempt, \* the answered-claim exemption is armed (FALSE = the pre-
                    \* 2026-12-29 arms: NEG_AnsweredStrike)
    PausedExempt    \* the paused-row exemption is armed (FALSE = the pre-
                    \* 2027-01-01 arms: NEG_PausedLapseStrike / NEG_PausedLapseArchives)

VARIABLES
    stage,         \* "backlog" | "in_progress" | "in_review" | "failed" — the accounting FSM's coordinate system
    claimed,       \* a live claim token exists
    leaseLive,     \* the lease is unexpired (the phantom arm's jurisdiction)
    mintClock,     \* the claim's mint anchor (COALESCE(last_progress_at, stage_entered_at))
    lastFail,      \* the last failure's clock, NullClock on a never-failed row
    failures,      \* the row's failure_count
    attempts,      \* the row's attempts
    cooldownUntil, \* the backoff gate's clock value; NullClock = none
    registry,      \* the truth plane: "present" | "presentQuiet" | "absent" | "deleted"
    clock,         \* the wall clock
    badVerdict,    \* the witness: a death VERDICT minted from an absent-registry consult
    answered,      \* the live (reviewer) claim's verdict was RECORDED but REFUSED (claimRef)
    verdictMints,  \* claim episodes that consume no attempt: reviewer mints + requeued-claim mints
    requeued,      \* tasks.requeued_at IS NOT NULL: a fail verdict (or a paused lapse) re-queued the row
    paused,        \* the EFFECTIVE pause (row, epic or project)
    archived       \* the row's last implementer/reviewer session was archived

vars == <<stage, claimed, leaseLive, mintClock, lastFail, failures, attempts,
          cooldownUntil, registry, clock, badVerdict, answered, verdictMints, requeued,
          paused, archived>>

-------------------------------------------------------------------------------
(* The mint-anchor gate (failure_episode_gate.go): the episode's FIRST         *)
(* failure is the one whose lastFail predates the claim's mint. A fresh        *)
(* episode's mint re-arms it; the same-episode second arm is suppressed.       *)
Gate == lastFail = NullClock \/ lastFail < mintClock

(* The gated increment — the arms compose their accounting through it;         *)
(* the requeue columns always land (the storm fix's own shape).                *)
GatedCount == IF Gate THEN failures + 1 ELSE failures

(* THE ANSWERED GATE (verdict_refusal.go, 2026-12-29): an arm taking a claim   *)
(* that already answered with a refused verdict counts nothing and keeps the   *)
(* failure clock — answeredFailureEpisodeCountSQL / answeredLastFailureAtSQL.  *)
(* 2027-01-01: the paused-row exemption composes into the same gate — a     *)
(* paused row's claim end is the park, never a strike (paused_lapse.go).      *)
PauseGate == PausedExempt /\ paused
Exempt == (AnsweredExempt /\ answered) \/ PauseGate
AnsweredGatedCount == IF Exempt THEN failures ELSE GatedCount
AnsweredLastFail   == IF Exempt THEN lastFail ELSE clock

(* The lane's CONSTRAINT (run-tlc-lane.sh mode 5: the bound must prune         *)
(* almost nothing — the exploration stays honestly complete).                  *)
StateConstraint ==
    /\ clock <= MaxClock
    /\ attempts <= MaxAttempts
    /\ failures <= MaxAttempts
    /\ verdictMints <= MaxAttempts
    /\ mintClock <= clock
    /\ lastFail = NullClock \/ (lastFail >= 0 /\ lastFail <= clock)
    /\ cooldownUntil = NullClock \/ (cooldownUntil >= 0 /\ cooldownUntil <= MaxClock)

TypeOK ==
    /\ stage \in {"backlog", "in_progress", "in_review", "failed"}
    /\ claimed \in BOOLEAN
    /\ leaseLive \in BOOLEAN
    /\ mintClock \in 0..MaxClock
    /\ lastFail \in {NullClock} \cup 0..MaxClock
    /\ failures \in 0..(2 * MaxAttempts)   \* attempts + verdictMints, each bounded by the cap
    /\ attempts \in 0..MaxAttempts
    /\ cooldownUntil \in {NullClock} \cup 0..MaxClock
    /\ registry \in {"present", "presentQuiet", "absent", "deleted"}
    /\ clock \in 0..MaxClock
    /\ badVerdict \in BOOLEAN
    /\ answered \in BOOLEAN
    /\ verdictMints \in 0..MaxAttempts
    /\ requeued \in BOOLEAN
    /\ paused \in BOOLEAN
    /\ archived \in BOOLEAN

-------------------------------------------------------------------------------
(* ENVIRONMENT: the truth plane moves under the FSM — the index is event-      *)
(* fed, the registration lands late, the soft delete writes. Unfair: it can    *)
(* flip at any step, never forced.                                             *)
RegistryShift ==
    /\ UNCHANGED <<stage, claimed, leaseLive, mintClock, lastFail, failures,
                   attempts, cooldownUntil, clock, badVerdict, answered, verdictMints, requeued, paused, archived>>
    /\ registry' \in {"present", "presentQuiet", "absent", "deleted"}

(* The clock advances; a live lease may decay (the environment's unfair         *)
(* lapse — production's wall clock out-running the renewal).                    *)
Tick ==
    /\ clock' = clock + 1
    /\ clock' <= MaxClock
    /\ leaseLive' \in BOOLEAN
    /\ UNCHANGED <<stage, claimed, mintClock, lastFail, failures, attempts,
                   cooldownUntil, registry, badVerdict, answered, verdictMints, requeued, paused, archived>>

(* THE MANAGER'S PAUSE / RESUME (pause.go): a flag, never a stage; the claim  *)
(* and its lease are untouched (the lease clock runs — Tick may lapse it).    *)
Pause ==
    /\ stage /= "failed"
    /\ ~paused
    /\ paused' = TRUE
    /\ UNCHANGED <<stage, claimed, leaseLive, mintClock, lastFail, failures, attempts,
                   cooldownUntil, registry, clock, badVerdict, answered, verdictMints, requeued, archived>>

Resume ==
    /\ paused
    /\ paused' = FALSE
    /\ UNCHANGED <<stage, claimed, leaseLive, mintClock, lastFail, failures, attempts,
                   cooldownUntil, registry, clock, badVerdict, answered, verdictMints, requeued, archived>>

-------------------------------------------------------------------------------
(* The claim mint: backlog -> in_progress, a fresh token, a fresh lease,       *)
(* the mint-anchor clock stamped (last_progress_at written by every mint       *)
(* site — engine.go:370/:632, persona.go:333). attempts counts CLAIMS. The     *)
(* cap guard is claimOnce's own refusal (engine.go:299) — no mint at cap.      *)
Claim ==
    /\ stage = "backlog"
    /\ ~paused                                              \* pause gates claim mints (candidateSQL: NOT paused)
    /\ cooldownUntil = NullClock \/ cooldownUntil <= clock   \* the cooldown gate: claimable only past its backoff
    /\ IF requeued
          \* a re-queued row's claim consumes NO attempt (claimMintSQL:
          \* claim_incremented_attempts = false) and is exempt from the
          \* attempts cap — the review-round cap bounds it (the model's
          \* proxy: verdictMints < MaxAttempts)
          THEN /\ verdictMints < MaxAttempts
               /\ verdictMints' = verdictMints + 1
               /\ UNCHANGED attempts
          ELSE /\ attempts < MaxAttempts
               /\ attempts' = attempts + 1
               /\ UNCHANGED verdictMints
    /\ requeued' = FALSE
    /\ stage' = "in_progress"
    /\ claimed' = TRUE
    /\ leaseLive' = TRUE
    /\ mintClock' = clock
    /\ answered' = FALSE
    \* the claim's session: a resumed implementer (affinity) or a fresh
    \* spawn — either way a live, unarchived session holds the claim
    /\ archived' = FALSE
    /\ UNCHANGED <<lastFail, failures, cooldownUntil, registry, clock, badVerdict, paused>>

(* The PHANTOM REAP: a live claim whose owner does not resolve in the          *)
(* registry — the ghost. The ghost definition is the scan's own NOT EXISTS     *)
(* arm (phantom_reap.go:146-153): an ABSENT row (never registered — the pod    *)
(* died pre-registration, the index lagged, the phrase-form ref never          *)
(* registered; the storm's exact precondition, the e2e leg-B shape) or a       *)
(* soft-DELETED row (deleted_at set) both fail to resolve the owner; a         *)
(* PRESENT row — quiet or turned — resolves it and the arm refuses. The        *)
(* claim clears but the row STAYS in_progress with the lease cleared — the     *)
(* production write's exact shape (phantom_reap.go:185-196 sets lease NULL,    *)
(* keeps the stage). The accounting rides the gate; the requeue lands either   *)
(* way. THIS IS A RECLAIM, NEVER A VERDICT: acting on the ABSENT witness       *)
(* frees a claim whose owner cannot be resolved — it mints no death verdict.  *)
(* The consult's honesty lives in the verdict-shaped arm (DeposeEscape): an    *)
(* ABSENT row answers UNKNOWN there and the escape stays closed (the pre-fix  *)
(* mapping answered gone on absent — the storm's false fire, M1's shape).      *)
(* 2026-12-29: the arm takes in_review (reviewer) claims too (its scan's      *)
(* stage IN ('in_progress','in_review')) and composes the answered gate.      *)
PhantomReap ==
    /\ stage \in {"in_progress", "in_review"}
    /\ claimed
    /\ leaseLive
    /\ registry \in {"absent", "deleted"}
    /\ stage' = stage
    /\ claimed' = FALSE
    /\ leaseLive' = FALSE
    /\ lastFail' = AnsweredLastFail
    /\ failures' = AnsweredGatedCount
    /\ answered' = FALSE
    /\ UNCHANGED <<mintClock, attempts, cooldownUntil, registry, clock, badVerdict, verdictMints, requeued, paused, archived>>

(* RC1's LAPSE RECLAIM: the lapsed-or-cleared claim requeues — the row          *)
(* returns to the claimable pool (reconciler.go's #1813 overlay: the lease      *)
(* lapse IS the attempt failure). The predicate matches lease NULL exactly      *)
(* as production's write does — the phantom's cleared row matches HERE, the     *)
(* storm's own chain. The gate suppresses the same-episode second count.        *)
RC1Reclaim ==
    /\ stage = "in_progress"
    /\ ~leaseLive
    /\ stage' = "backlog"
    /\ claimed' = FALSE
    /\ leaseLive' = FALSE
    /\ IF PauseGate
          \* 2027-01-01 (paused_lapse.go): the PAUSED lapse is the non-strike
          \* release — re-queued (attempts-neutral, implementer affinity),
          \* no count, no clock, no backoff, the session kept for resume
          THEN /\ requeued' = TRUE
               /\ UNCHANGED <<lastFail, failures, cooldownUntil, archived>>
          ELSE /\ lastFail' = clock
               /\ failures' = GatedCount
               /\ cooldownUntil' = IF clock + 1 <= MaxClock THEN clock + 1 ELSE clock
               \* the backoff CAP (production's one-hour cap — board.go:445): the
               \* window never exceeds the bound, and a capped window is already
               \* released (the row is claimable the moment the cap is reached)
               /\ archived' = TRUE   \* the deposed session drains (#2265 M1 parity)
               /\ UNCHANGED requeued
    /\ UNCHANGED <<mintClock, attempts, registry, clock, badVerdict, answered, verdictMints, paused>>

(* The DEAD-CLAIM ESCAPE (depose's guard 0): a PROVABLY-dead claimant — the     *)
(* registry row soft-DELETED (the deliberate write, the only provable death)    *)
(* — past the mint-anchored bound terminals the row. An ABSENT row answers      *)
(* UNKNOWN: the escape stays closed (unknown is never death — #2124's own       *)
(* contract; the pre-fix mapping terminalled live sessions here).               *)
DeposeEscape ==
    /\ stage = "in_progress"
    /\ claimed
    /\ registry = "deleted"
    /\ mintClock < clock    \* the mint-anchored expiry+grace bound elapsed
    /\ stage' = "failed"
    /\ claimed' = FALSE
    /\ leaseLive' = FALSE
    /\ lastFail' = IF PauseGate THEN lastFail ELSE clock
    /\ failures' = IF PauseGate THEN failures ELSE GatedCount
    /\ UNCHANGED <<mintClock, attempts, cooldownUntil, registry, clock, badVerdict, answered, verdictMints, requeued, paused, archived>>

(* The RE-ARM: the manager judgment — the fresh-exit semantic (rearm.go:       *)
(* attempts reset, the failure overlay cleared, the row back in the pool).     *)
Rearm ==
    /\ stage = "failed"
    /\ stage' = "backlog"
    /\ claimed' = FALSE
    /\ leaseLive' = FALSE
    /\ mintClock' = 0
    /\ lastFail' = NullClock
    /\ failures' = 0
    /\ attempts' = 0
    /\ cooldownUntil' = NullClock
    /\ answered' = FALSE
    /\ verdictMints' = 0
    /\ requeued' = FALSE
    /\ UNCHANGED <<registry, clock, badVerdict, paused, archived>>

-------------------------------------------------------------------------------
(* THE REVIEW STAGE (the 2026-12-29 extension — see the header).               *)

(* The forward exit + the reviewer persona mint, one transaction (stage.go):   *)
(* the implementer's turn completed — reset_overlay clears the failure count  *)
(* and clock — and the reviewer claim mints (no attempt consumed).             *)
ToReview ==
    /\ stage = "in_progress"
    /\ claimed
    /\ ~paused                 \* pause refuses forward stage-writes (409 task_paused)
    /\ verdictMints < MaxAttempts
    /\ stage' = "in_review"
    /\ claimed' = TRUE
    /\ leaseLive' = TRUE
    /\ mintClock' = clock
    /\ failures' = 0
    /\ lastFail' = NullClock
    /\ answered' = FALSE
    /\ verdictMints' = verdictMints + 1
    /\ UNCHANGED <<attempts, cooldownUntil, registry, clock, badVerdict, requeued, paused, archived>>

(* A verdict RECORDED with its transition REFUSED (applied=false — any code): *)
(* the row stays in_review, the reviewer claim stays live, and it is marked   *)
(* ANSWERED (the claimRef). The reviewer idles: its job is done.              *)
RefuseVerdict ==
    /\ stage = "in_review"
    /\ claimed
    /\ ~answered
    /\ answered' = TRUE
    /\ UNCHANGED <<stage, claimed, leaseLive, mintClock, lastFail, failures, attempts,
                   cooldownUntil, registry, clock, badVerdict, verdictMints, requeued, paused, archived>>

(* The APPLIED fail verdict (requeue.go): the reviewer claim ends and the   *)
(* row re-queues to backlog — nothing minted, no strike, attempts UNCHANGED  *)
(* (an iteration, never a ledger entry). The next Claim serves it.          *)
Requeue ==
    /\ stage = "in_review"
    /\ claimed
    /\ ~answered
    /\ stage' = "backlog"
    /\ claimed' = FALSE
    /\ leaseLive' = FALSE
    /\ requeued' = TRUE
    /\ UNCHANGED <<mintClock, lastFail, failures, attempts, cooldownUntil, registry, clock, badVerdict, answered, verdictMints, paused, archived>>

(* THE PERSONA LAPSE (reconciler.go rc1PersonaClaims, pass a): a reviewer     *)
(* claim whose lease lapsed — the mint-anchor gate AND the answered gate; the *)
(* row stays in_review behind the backoff (the re-arm owns the next claim).   *)
PersonaLapse ==
    /\ stage = "in_review"
    /\ claimed
    /\ ~leaseLive
    /\ claimed' = FALSE
    /\ lastFail' = AnsweredLastFail
    /\ failures' = AnsweredGatedCount
    /\ answered' = FALSE
    /\ cooldownUntil' = IF PauseGate THEN cooldownUntil          \* a paused reviewer parks no backoff
                        ELSE IF clock + 1 <= MaxClock THEN clock + 1 ELSE clock
    /\ UNCHANGED <<stage, leaseLive, mintClock, attempts, registry, clock, badVerdict, verdictMints, requeued, paused, archived>>

(* THE CHAIN RECONCILE (resume_reconcile.go): a live claim whose owner        *)
(* RESOLVES in the registry but shows no live process (the model's present   *)
(* registry with the live leg answering "not in the set" — the refresh-killed *)
(* class) is reaped. The census's UNGATED first-writer arm (the mint-anchor   *)
(* gate is not composed — failure_episode_gate.go's census), now with the     *)
(* answered gate (answeredFailureCountSQL). The row keeps its stage with the  *)
(* lease cleared (an in_progress row then meets RC1, whose gate suppresses    *)
(* the second count).                                                         *)
ResumeReap ==
    /\ stage \in {"in_progress", "in_review"}
    /\ claimed
    /\ leaseLive
    /\ registry \in {"present", "presentQuiet"}
    /\ claimed' = FALSE
    /\ leaseLive' = FALSE
    /\ lastFail' = AnsweredLastFail
    /\ failures' = IF Exempt THEN failures ELSE failures + 1
    /\ answered' = FALSE
    /\ cooldownUntil' = IF clock + 1 <= MaxClock THEN clock + 1 ELSE clock
    /\ UNCHANGED <<stage, mintClock, attempts, registry, clock, badVerdict, verdictMints, requeued, paused, archived>>

(* THE PERSONA RE-ARM (pass b): an unclaimed in_review row past its cooldown  *)
(* re-mints a fresh reviewer claim — under the cap (at the cap production     *)
(* escalates instead of minting).                                             *)
ReviewerRearm ==
    /\ stage = "in_review"
    /\ ~claimed
    /\ ~paused                 \* personaRearmCandidatesSQL: NOT paused
    /\ cooldownUntil = NullClock \/ cooldownUntil <= clock
    /\ failures < MaxAttempts
    /\ verdictMints < MaxAttempts
    /\ claimed' = TRUE
    /\ leaseLive' = TRUE
    /\ mintClock' = clock
    /\ answered' = FALSE
    /\ verdictMints' = verdictMints + 1
    /\ archived' = FALSE       \* a fresh reviewer session
    /\ UNCHANGED <<stage, lastFail, failures, attempts, cooldownUntil, registry, clock, badVerdict, requeued, paused>>

(* THE MANAGER'S FORGIVENESS (paused_lapse.go forgiveStrike): one recorded   *)
(* strike forgiven — never below zero; at zero the failure clock clears (the *)
(* last_attempt_failed == failure_count > 0 invariant); the backoff releases. *)
Forgive ==
    /\ failures > 0
    /\ failures' = failures - 1
    /\ lastFail' = IF failures - 1 = 0 THEN NullClock ELSE lastFail
    /\ cooldownUntil' = NullClock
    /\ UNCHANGED <<stage, claimed, leaseLive, mintClock, attempts, registry, clock, badVerdict,
                   answered, verdictMints, requeued, paused, archived>>

Next ==
    \/ RegistryShift
    \/ Tick
    \/ Claim
    \/ PhantomReap
    \/ RC1Reclaim
    \/ DeposeEscape
    \/ Rearm
    \/ ToReview
    \/ RefuseVerdict
    \/ Requeue
    \/ PersonaLapse
    \/ ResumeReap
    \/ ReviewerRearm
    \/ Pause
    \/ Resume
    \/ Forgive

-------------------------------------------------------------------------------
(* SAFETY — the storm's invariants, TLC-checked over the complete space.       *)

(* THE storm invariant: one episode, one count, under EVERY arm ordering.      *)
(* Episodes = implementer claims (attempts) + the claims that consume no       *)
(* attempt (verdictMints: reviewer + requeued-claim mints — the 2026-12-29/30 extensions; *)
(* with no review stage the statement is the original failures <= attempts).  *)
AccountingSanity == failures <= attempts + verdictMints

(* THE 2026-12-29 discipline: a claim that ANSWERED (a recorded-but-refused    *)
(* verdict) never costs the story a strike — no step raises failures on a row  *)
(* whose live claim answered. Born-red: NEG_AnsweredStrike.                    *)
AnsweredNeverStrikes == [][answered => failures' <= failures]_vars

(* THE 2027-01-01 discipline: parking a story never costs it a strike or its  *)
(* session — no step raises failures on a paused row, and no step archives a  *)
(* paused row's session. Born-red: NEG_PausedLapseStrike /                     *)
(* NEG_PausedLapseArchives (PausedExempt = FALSE — the pre-fix lapse write).   *)
PausedNeverStrikes == [][paused => failures' <= failures]_vars
PausedNeverArchives == [][paused => (archived' => archived)]_vars

(* The terminus is claim-less; a failed row carries no live token.             *)
NoClaimOnTerminal == stage = "failed" => ~claimed

(* The park is a pause, never a dead end: the backoff never exceeds the        *)
(* clock bound (production's one-hour cap — board.go:445).                     *)
CooldownBounded ==
    cooldownUntil = NullClock \/ cooldownUntil <= MaxClock

(* The verdict-honesty witness: no DEATH VERDICT was ever minted from an       *)
(* absent-registry consult — unknown is never death, never zero (the honest    *)
(* adapters' mapping). The committed shape mints none: the verdict-shaped arm  *)
(* (DeposeEscape) structurally excludes absent, and the phantom's ABSENT       *)
(* action is the ghost RECLAIM, not a verdict (the reclaim/verdict split is    *)
(* the modeling choice above). M1 (the pre-fix mappings) minted verdicts from  *)
(* absent and this flag went TRUE.                                             *)
NoVerdictFromUnknown == ~badVerdict

(* LIVENESS — under WF on Tick: the clock is fair, the window is bounded,      *)
(* so every cooldown releases. The environment stays unfair (the registry      *)
(* flips at any step; the manager may never rearm) — it can delay, never       *)
(* force a bad outcome.                                                        *)
CooldownReleases ==
    stage = "backlog" /\ cooldownUntil /= NullClock =>
        <>(clock >= cooldownUntil \/ stage /= "backlog")

Init ==
    /\ stage = "backlog"
    /\ claimed = FALSE
    /\ leaseLive = FALSE
    /\ mintClock = 0
    /\ lastFail = NullClock
    /\ failures = 0
    /\ attempts = 0
    /\ cooldownUntil = NullClock
    /\ registry \in {"present", "presentQuiet", "absent", "deleted"}
    /\ clock = 0
    /\ badVerdict = FALSE
    /\ answered = FALSE
    /\ verdictMints = 0
    /\ requeued = FALSE
    /\ paused = FALSE
    /\ archived = FALSE

Spec == Init /\ [][Next]_vars /\ WF_vars(Tick)

=============================================================================
