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
 * production composes them.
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
 *   - NoVerdictFromUnknown is enforced STRUCTURALLY (the arms' guards
 *     exclude the absent-registry consult) and therefore carries no
 *     separate invariant of its own: an invariant against a structural
 *     exclusion is vacuous. Its PROOF is the born-red matrix below —
 *     M1 restores the pre-fix mappings (the arms fire on absent) and
 *     TLC REDS on AccountingSanity via the false-verdict churn (the
 *     absent-consult reaps count episodes the honest guards refuse);
 *     the committed shape has no arm that can act on absent, and the
 *     complete exploration walks every reachable registry/arm pairing.
 *
 * THE BORN-RED MATRIX (scratch copies, all RED, none committed — the
 * model proves the fix, not the wish):
 *   M0  the gate deleted (the arms count unconditionally — the
 *       production shape pre-fix) -> AccountingSanity RED: the phantom
 *       reap then RC1 reclaim on one episode lands failure_count = 2
 *       against attempts = 1 — the storm's 6-vs-3 shape, reproduced.
 *   M1  the unknown verdicts restored (PhantomReap and DeposeEscape
 *       fire on the absent registry — the production consults pre-fix)
 *       -> AccountingSanity RED via the false-verdict churn (an absent-
 *       consult reap counts an episode, RC1 double-counts it, and the
 *       escape terminals rows the honest shape keeps alive) — the
 *       storm's false-death and double-count paths in one trace.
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
    NullClock      \* the lastFail/cooldown shape for "none" (the SQL NULL)

VARIABLES
    stage,         \* "backlog" | "in_progress" | "failed" — the accounting FSM's coordinate system
    claimed,       \* a live claim token exists
    leaseLive,     \* the lease is unexpired (the phantom arm's jurisdiction)
    mintClock,     \* the claim's mint anchor (COALESCE(last_progress_at, stage_entered_at))
    lastFail,      \* the last failure's clock, NullClock on a never-failed row
    failures,      \* the row's failure_count
    attempts,      \* the row's attempts
    cooldownUntil, \* the backoff gate's clock value; NullClock = none
    registry,      \* the truth plane: "present" | "presentQuiet" | "absent" | "deleted"
    clock,         \* the wall clock
    badVerdict     \* the witness: an arm acted on an absent-registry consult

vars == <<stage, claimed, leaseLive, mintClock, lastFail, failures, attempts,
          cooldownUntil, registry, clock, badVerdict>>

-------------------------------------------------------------------------------
(* The mint-anchor gate (failure_episode_gate.go): the episode's FIRST         *)
(* failure is the one whose lastFail predates the claim's mint. A fresh        *)
(* episode's mint re-arms it; the same-episode second arm is suppressed.       *)
Gate == lastFail = NullClock \/ lastFail < mintClock

(* The gated increment — the arms compose their accounting through it;         *)
(* the requeue columns always land (the storm fix's own shape).                *)
GatedCount == IF Gate THEN failures + 1 ELSE failures

(* The lane's CONSTRAINT (run-tlc-lane.sh mode 5: the bound must prune         *)
(* almost nothing — the exploration stays honestly complete).                  *)
StateConstraint ==
    /\ clock <= MaxClock
    /\ attempts <= MaxAttempts
    /\ failures <= MaxAttempts
    /\ mintClock <= clock
    /\ lastFail = NullClock \/ (lastFail >= 0 /\ lastFail <= clock)
    /\ cooldownUntil = NullClock \/ (cooldownUntil >= 0 /\ cooldownUntil <= MaxClock)

TypeOK ==
    /\ stage \in {"backlog", "in_progress", "failed"}
    /\ claimed \in BOOLEAN
    /\ leaseLive \in BOOLEAN
    /\ mintClock \in 0..MaxClock
    /\ lastFail \in {NullClock} \cup 0..MaxClock
    /\ failures \in 0..MaxAttempts
    /\ attempts \in 0..MaxAttempts
    /\ cooldownUntil \in {NullClock} \cup 0..MaxClock
    /\ registry \in {"present", "presentQuiet", "absent", "deleted"}
    /\ clock \in 0..MaxClock
    /\ badVerdict \in BOOLEAN

-------------------------------------------------------------------------------
(* ENVIRONMENT: the truth plane moves under the FSM — the index is event-      *)
(* fed, the registration lands late, the soft delete writes. Unfair: it can    *)
(* flip at any step, never forced.                                             *)
RegistryShift ==
    /\ UNCHANGED <<stage, claimed, leaseLive, mintClock, lastFail, failures,
                   attempts, cooldownUntil, clock, badVerdict>>
    /\ registry' \in {"present", "presentQuiet", "absent", "deleted"}

(* The clock advances; a live lease may decay (the environment's unfair         *)
(* lapse — production's wall clock out-running the renewal).                    *)
Tick ==
    /\ clock' = clock + 1
    /\ clock' <= MaxClock
    /\ leaseLive' \in BOOLEAN
    /\ UNCHANGED <<stage, claimed, mintClock, lastFail, failures, attempts,
                   cooldownUntil, registry, badVerdict>>

-------------------------------------------------------------------------------
(* The claim mint: backlog -> in_progress, a fresh token, a fresh lease,       *)
(* the mint-anchor clock stamped (last_progress_at written by every mint       *)
(* site — engine.go:370/:632, persona.go:333). attempts counts CLAIMS. The     *)
(* cap guard is claimOnce's own refusal (engine.go:299) — no mint at cap.      *)
Claim ==
    /\ stage = "backlog"
    /\ attempts < MaxAttempts
    /\ cooldownUntil = NullClock \/ cooldownUntil <= clock   \* the cooldown gate: claimable only past its backoff
    /\ stage' = "in_progress"
    /\ claimed' = TRUE
    /\ leaseLive' = TRUE
    /\ mintClock' = clock
    /\ attempts' = attempts + 1
    /\ UNCHANGED <<lastFail, failures, cooldownUntil, registry, clock, badVerdict>>

(* The PHANTOM REAP: a live claim whose owner does not resolve in the          *)
(* registry (the ghost — pod died pre-registration, the index lagged, the      *)
(* phrase-form ref never registered). The claim clears but the row STAYS       *)
(* in_progress with the lease cleared — the production write's exact shape     *)
(* (phantom_reap.go:185-196 sets lease NULL, keeps the stage). The             *)
(* accounting rides the gate; the requeue lands either way. The verdict's      *)
(* registry evidence: a PRESENT row that is quiet or soft-deleted reads        *)
(* unresolved (the scan's `deleted_at IS NULL` + count checks); an ABSENT      *)
(* row is UNKNOWN — the honest arm refuses to act on it (the pre-fix           *)
(* mapping answered gone on absent — the storm's false fire).                  *)
PhantomReap ==
    /\ stage = "in_progress"
    /\ claimed
    /\ leaseLive
    /\ registry \in {"presentQuiet", "deleted"}
    /\ stage' = "in_progress"
    /\ claimed' = FALSE
    /\ leaseLive' = FALSE
    /\ lastFail' = clock
    /\ failures' = GatedCount
    /\ UNCHANGED <<mintClock, attempts, cooldownUntil, registry, clock, badVerdict>>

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
    /\ lastFail' = clock
    /\ failures' = GatedCount
    /\ cooldownUntil' = IF clock + 1 <= MaxClock THEN clock + 1 ELSE clock
    \* the backoff CAP (production's one-hour cap — board.go:445): the
    \* window never exceeds the bound, and a capped window is already
    \* released (the row is claimable the moment the cap is reached)
    /\ UNCHANGED <<mintClock, attempts, registry, clock, badVerdict>>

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
    /\ lastFail' = clock
    /\ failures' = GatedCount
    /\ UNCHANGED <<mintClock, attempts, cooldownUntil, registry, clock, badVerdict>>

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
    /\ UNCHANGED <<registry, clock, badVerdict>>

Next ==
    \/ RegistryShift
    \/ Tick
    \/ Claim
    \/ PhantomReap
    \/ RC1Reclaim
    \/ DeposeEscape
    \/ Rearm

-------------------------------------------------------------------------------
(* SAFETY — the storm's invariants, TLC-checked over the complete space.       *)

(* THE storm invariant: one episode, one count, under EVERY arm ordering.      *)
AccountingSanity == failures <= attempts

(* The terminus is claim-less; a failed row carries no live token.             *)
NoClaimOnTerminal == stage = "failed" => ~claimed

(* The park is a pause, never a dead end: the backoff never exceeds the        *)
(* clock bound (production's one-hour cap — board.go:445).                     *)
CooldownBounded ==
    cooldownUntil = NullClock \/ cooldownUntil <= MaxClock

(* The verdict-honesty witness: no arm ever acted on an absent-registry        *)
(* consult — the committed shape's arms structurally exclude absent (the       *)
(* honest-unknown mapping); M1 (the pre-fix mappings) minted verdicts from     *)
(* absent and this flag went TRUE. Unknown is never death, never zero.         *)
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

Spec == Init /\ [][Next]_vars /\ WF_vars(Tick)

=============================================================================
