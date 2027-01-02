--------------------------- MODULE GenerationBreaker ---------------------------
(***************************************************************************
 * A TLA+ model of the LLMSafeSpaces empty-turn circuit breaker's POLICY —
 * the agentd-side detection fold and the platform-side cause-class-to-
 * policy map that decides a tripped claim's fate. This is the formal leg
 * of the 2026-12-14 incident class — IC-1 (empty turns) of
 * docs/harness-behavior-contract.md, restated under the doc's
 * never-silence meta-contract (B0: silence is itself the failure): the
 * breaker POLICY itself (#2313's counter + #2335's cause-class map) is
 * the completing contract the behavior rows cite only through their
 * decision pins, and its guarantees are this module's three pins — no
 * unclassified turn; the parking precedes the terminus; the
 * cooldown/escalate ladder terminates.
 *
 * THE INCIDENT (2026-12-13/14, the empty-turn wave — the class IC-1 pins
 * as "empty turns" under the never-silence meta-contract B0, the breaker
 * POLICY unexercised): an exhausted gateway (the relay's 429
 * "No deployments available for selected model, Try again in 300
 * seconds", earlier the FreeUsageLimitError) turned worker generations
 * into consecutive ZERO-PART assistant turns — four in a row, sub-second,
 * even answering lease nudges with blanks. The session surface rendered
 * them completed-empty, so the board saw only LEASE-QUIET: the re-claim
 * ladder (the wedge) burned an attempt per re-claim and FOUR STORIES
 * FAILED WITH EMPTY OVERLAYS — the terminus (000050: attempts
 * exhaustion / the lease-wedge verdict) reached with nothing on the
 * board but silence, the cause visible only in the sidecar logs.
 *
 * THE WEDGE INTERACTION: an empty turn is invisible to the platform —
 * it renews no lease and mints no part — so the wedge ladder re-claims
 * the "quiet" claim while the worker keeps emitting blanks. The breaker
 * is the counter-arm to that loop: detection counts what the wedge
 * cannot see (the per-session streak of zero-part turns, #2313), and
 * the policy map (#2335, the breaker's cause-class delta — the charter's
 * "#2315 contract" citation resolves to this delta) routes the trip:
 *
 *   retryable (a capacity 429 WITH a Retry-After signal — the
 *       incident's own "Try again in 300 seconds") on the FIRST episode
 *       -> COOLDOWN: the ReportThrottle-shaped requeue — backlog, the
 *       provider's window on the task, the claim's attempt increment
 *       ROLLED BACK (attempts preserved), the engine re-claims after
 *       the window.
 *   persistent (exhaustion RECURRING after a cooldown episode — a prior
 *       generation_unhealthy event exists), unresolvable (a bad model/
 *       config id — a cooldown cannot fix it; production classifies it
 *       spawn_refusal, which lands in the record path's escalate default
 *       arm), and unknown (everything else: the bare quota-429, 5xx,
 *       the silent empty completion, and — added 2026-12-26 from a live
 *       observation on the llmsafespaces EKS cluster — a missing-
 *       credential provider error; see Verbatim's "auth_credential" entry)
 *       -> ESCALATE: the pending_input park (origin provider_unhealthy)
 *       with the typed condition "provider/generation unhealthy: <cause>"
 *       as the wait reason — the claim lifecycle SUSPENDS (depose
 *       refuses, the re-claim ladder finds no candidate), attempts STOP
 *       BURNING, and the manager's pending_input exits (resume /
 *       requeue) remain the only ways forward.
 *
 * WHAT THE MODEL PROVES (all TLC-checked, complete state space):
 *
 *   SAFETY
 *     NoUnclassifiedTurn      every zero-part turn increments the counter
 *                             AND carries a cause from the closed class
 *                             vocabulary — the classifier is total over
 *                             the observed universe; a turn is never lost
 *                             unclassified (no silent overflow at the
 *                             classification step).
 *     NoSilentOverflow        the counter never reaches the trip threshold
 *                             un-resolved: the threshold crossing applies
 *                             the policy map in the SAME step (the model's
 *                             abstraction of the at-least-once report —
 *                             the report is sub-second, the ladder's poll
 *                             is not), so a live episode never silently
 *                             accumulates past the trip point.
 *     TerminusPrecededByPolicy
 *                             the parking precedes the terminus: the
 *                             `failed` terminus (attempts exhaustion /
 *                             the wedge verdict) is unreachable on an
 *                             episode whose counter crossed the threshold
 *                             — once the breaker sees exhaustion, its
 *                             policy (park or cooldown) resolves the
 *                             episode BEFORE any further burn can reach
 *                             the terminus. The terminus fires only on
 *                             episodes still below the trip threshold
 *                             (the plain-hang class — the D6/lane-4
 *                             machinery's jurisdiction, modeled here as
 *                             the wedge ladder's own budget).
 *     CooldownOnce            the cooldown exit fires AT MOST ONCE per
 *                             task; it ledgered an episode (prior >= 1),
 *                             so the second acted trip escalates — the
 *                             cooldown/escalate ladder terminates (no
 *                             infinite cooldown loop).
 *     ParkedWaitsOnUser       a parked row always carries its typed
 *                             cause (the escalation's diagnosis — never
 *                             a bare park).
 *     ParkSuspendsBurn        a parked row's attempt count is FROZEN —
 *                             the claim lifecycle suspension the breaker
 *                             exists to buy ("attempts stop burning the
 *                             moment the breaker escalates").
 *
 *   LIVENESS (under WF on the system actions; the environment — gateway
 *   degrade/heal, the wedge ladder's burns, the manager's park exits —
 *   is unfair, so it can delay but never force a bad outcome)
 *     CooldownReleases        a cooldown window is bounded (<= MaxWindow)
 *                             and the clock is fair — the window always
 *                             releases: the cooldown is a pause, never a
 *                             dead end.
 *     BacklogResumes          a backlogged row (the cooldown requeue's
 *                             own product — "a healthy cause-class
 *                             eventually resumes") always exits the
 *                             backlog: the engine re-claims it, or the
 *                             ladder's own refusal terminalizes it. The
 *                             platform's guarantee is that the claim
 *                             LIFECYCLE resumes; whether the work is
 *                             healthy after the resume is the gateway's,
 *                             not the board's.
 *     ClaimedProgress         a claimed row always eventually exits the
 *                             claimed state — the breaker's policies
 *                             never wedge a claim in place.
 *     ExhaustionTerminates    from a second-episode claimed state under
 *                             an exhausted gateway, the row eventually
 *                             parks (the escalation), completes (the
 *                             gateway healed), or terminuses (the
 *                             wedge's own budget) — under persistent
 *                             exhaustion the ESCALATION is the terminus:
 *                             the park, never an infinite cooldown loop.
 *
 * MODELING CHOICES (each a documented abstraction, not a shortcut):
 *   - ONE row, ONE session: the breaker is per-session and the policy
 *     per-task; the project slot cooldown and the multi-row pool are the
 *     SprintBoard.tla lane.
 *   - The trip is ATOMIC with the threshold-crossing observation (the
 *     breaker fold, the report, and the platform's policy application
 *     are one step). The production report is best-effort with an
 *     at-least-once re-fire (a failed POST re-arms; the next observation
 *     re-reports; the platform arm is idempotent per claim episode —
 *     a re-trip is an ON CONFLICT no-op). The atomic fold is the honest
 *     cadence abstraction (report sub-second, poll is not); the re-fire
 *     discipline is pinned by the production decision pins
 *     (board_generation_breaker_test.go), and mutation M3 below sketches
 *     what dropping it would cost.
 *   - The streak is EPISODE-SCOPED: a parts-bearing turn, a policy
 *     application, or a new claim episode re-arms it. The platform's
 *     observable is identical to the per-session streak that persists
 *     across re-claims (one acted report per episode either way — the
 *     re-fire contract's whole point); the absolute count rides the
 *     ledger payload only.
 *   - The `failed` terminus is reachable here ONLY through the wedge
 *     ladder's own budget (the plain-hang path with zero empty turns, or
 *     a post-requeue refusal) — the reviewer-verdict ladder is
 *     SprintBoard.tla's lane. Its reachability is what makes
 *     TerminusPrecededByPolicy meaningful: the terminus EXISTS in the
 *     model, and the breaker's policy still precedes it on every
 *     exhausted episode.
 *   - The manager's park exits (ResumePark / RequeuePark) are unfair —
 *     a pending_input row waits for a human and the lease ladder freezes
 *     around it BY DESIGN; no liveness property claims a park resolves.
 *
 * BORN-RED MUTATIONS (each verified RED by a TLC run, then reverted —
 * the property has teeth):
 *   M0  the breaker's platform arm absent (the pre-#2313 system): the
 *       crossing applies NO policy — the streak grows unboundedly and
 *       the wedge ladder burns through to the terminus WITH the episode
 *       unresolved — NoSilentOverflow and TerminusPrecededByPolicy both
 *       RED: the incident's four failed-with-empty-overlays stories,
 *       reproduced.
 *   M1  the silent-empty class dropped from the classifier (falls to the
 *       OTHER arm): the incident's silent shape is lost unclassified —
 *       NoUnclassifiedTurn RED.
 *   M2  the cooldown arm loses its first-episode guard (the map's
 *       cooldown->escalate override deleted): a recurring retryable 429
 *       cooldown-loops forever — CooldownOnce RED (the infinite cooldown
 *       loop the ladder exists to preclude).
 *   M3  (described, pinned in production) the report-failure re-fire
 *       dropped: a lost report strands the episode below the platform —
 *       in this model the atomic fold hides the loss; in production the
 *       re-fire pins (board_generation_breaker_test.go) carry the class.
 *   M4  the park without its typed cause (waitCause' = "none"):
 *       ParkedWaitsOnUser RED.
 *   M5  the wedge burn not refusing parked rows (the lifecycle
 *       suspension dropped): attempts burn under the park —
 *       ParkSuspendsBurn RED.
 *
 * STATE SPACE (MC_GenerationBreaker.cfg): TripThreshold=3 (the AC's
 * default, production's LLMSAFESPACES_BOARD_EMPTYTURNBREAKERTHRESHOLD),
 * MaxAttempts=2, MaxWindow=2 (the tick-quantized Retry-After windows —
 * production parses the provider's own seconds and caps at 1h), MaxDegrades=1
 * (the bounded-gateway premise: one exhaustion window per behavior, the
 * lostIds-style environment bound that keeps the exploration complete),
 * StateConstraint now <= 8 /\ prior <= 2. Every action fires (the
 * coverage profile is recorded in README.md); the exploration is
 * COMPLETE over the bound.
 *
 * Production sources: cmd/workspace-agentd/board_generation_breaker.go
 * (the detection fold), pkg/board/generation_health.go (the record path
 * and ClassifyGenerationCause), #2313 + #2335, IC-1 + B0 of
 * docs/harness-behavior-contract.md.
 ***************************************************************************)

EXTENDS Naturals

CONSTANTS TripThreshold,   \* the empty-turn trip threshold (production default 3)
          MaxAttempts,     \* the modeled wedge ladder's attempt cap — a state-space
                           \* bound in the sibling SprintBoard.tla's shape; production's
                           \* default AttemptsCap is 3 (pkg/board/board.go:260), and the
                           \* properties verified green at 3 — cap-insensitive
          MaxWindow,       \* the tick-quantized Retry-After cap (production: 1h)
          MaxDegrades      \* the bounded-gateway premise: exhaustion windows per behavior

Verbatim ==
    { "cap429_300",     \* the incident's own verbatim: 429 + "Try again in 300 seconds"
      "cap429_45",      \* the Retry-After echo in prose: "retry-after: 45"
      "quota429",       \* the bare quota-429 with no hint (the sibling fails fast;
                        \*   one that reaches this map already escaped bounded retry)
      "err5xx",         \* the upstream 5xx
      "silent_empty",   \* the 200-with-empty-body — NO error text at all (the
                        \*   incident's silent shape: some gateways answer an
                        \*   exhausted backend with a 200 and an empty body)
      "auth_credential", \* the live 2026-12-26 observation: "Missing auth
                        \*   credential: value" tripped the breaker on the
                        \*   llmsafespaces EKS cluster (workspace
                        \*   091fa3f6-e81c-4cbc-93c4-ce2eeb7ef707) — opencode's
                        \*   own Bedrock/IRSA credential resolution failing on a
                        \*   fresh, directly-typed turn (not a resume). Confirmed
                        \*   against generationUnresolvableMarkers and the "429"/
                        \*   "rate limit"/"too many requests" checks in
                        \*   pkg/board/generation_health.go: this verbatim string
                        \*   matches NEITHER, so production classifies it "unknown"
                        \*   today — the same bucket as silent_empty. This entry
                        \*   mirrors that; it does NOT give auth failures their own
                        \*   policy (that's an open product question, not decided
                        \*   here — see the module header)
      "unresolvable",   \* the bad model/config id (a cooldown cannot fix it)
      "refusal429" }    \* a provider POLICY refusal wrapped in a 429 + retry-after
                        \*   shape (2026-12-27 aacdc929 class): permanent for the
                        \*   request, so never a cooldown retry

CauseClass == { "retryable", "unresolvable", "unknown" }

PlusNone == CauseClass \cup { "none" }

\* The classifier's error vocabulary: the arm a turn falls into when NO
\* arm of the map claims it. Over the closed Verbatim set this value is
\* UNREACHABLE — that unreachability IS the no-silent-overflow content
\* (production's map is total by its own ELSE->unknown; the model keeps
\* the distinction so the lost-turn mutation is VISIBLE).
Unclassified == "unclassified"

RowState == { "backlog", "claimed", "parked", "done", "failed" }

\* Class(v) — the cause-class classification, mirroring
\* ClassifyGenerationCause's order: unresolvable OUTRANKS (a bad id with
\* a retry hint is still a bad id); a provider policy refusal outranks the
\* capacity arm (a refusal with a retry hint is still a refusal: unknown,
\* escalated, never cooled down); only a capacity 429 WITH a Retry-After
\* signal is retryable; everything else — the bare quota-429, the 5xx, the
\* silent empty completion — is unknown. TOTAL over Verbatim by
\* construction; the OTHER arm is the model's error vocabulary.
Class(v) ==
    CASE v = "unresolvable" -> "unresolvable"
      [] v = "refusal429"   -> "unknown"
      [] v = "cap429_300"   -> "retryable"
      [] v = "cap429_45"    -> "retryable"
      [] v = "quota429"     -> "unknown"
      [] v = "err5xx"       -> "unknown"
      [] v = "silent_empty" -> "unknown"
      [] v = "auth_credential" -> "unknown"
      [] OTHER              -> Unclassified

\* Window(v) — the tick-quantized Retry-After window the classifier
\* extracts (production: the provider's own seconds, capped at 1h — here
\* capped at MaxWindow ticks). Only the retryable class carries one.
Window(v) == IF v = "cap429_300" THEN MaxWindow ELSE 1

-----------------------------------------------------------------------------

VARIABLES gw,             \* the gateway's health: "up" | "down" — "down" turns
                          \* every generation into a zero-part turn (the
                          \* exhausted backend; the bounded environment)
          degradesLeft,   \* the degrade budget (the lostIds-style environment
                          \* bound that keeps the state space finite)
          row,            \* the story row's lifecycle cell: "backlog" (requeued,
                          \* cooldown may hold it), "claimed" (in_progress, a live
                          \* claim), "parked" (in_progress + pending_input: the
                          \* breaker's escalation park), "done", "failed"
          attempts,       \* the claim counter (the ladder's burn budget — claims
                          \* AND wedge re-claims each consume one)
          streak,         \* THE EMPTY-TURN COUNTER: consecutive zero-part turns
                          \* of the session (episode-scoped — see the header)
          lastClass,      \* the classified cause the live episode carries
          cooldownUntil,  \* the task's cooldown_until (0 = none) — written by the
                          \* cooldown arm, honored by the engine's claim
          cdTaken,        \* the cooldown-exit counter (<= 1: CooldownOnce)
          prior,          \* prior generation_unhealthy episodes for the task (the
                          \* ledger count the persistence rule reads; capped at 2
                          \* in the model — deeper manager re-drives re-park with
                          \* no new ledger entry)
          waitCause,      \* the parked row's typed condition class (the escalation
                          \* carries its own diagnosis)
          parkedAt,       \* the attempt count frozen at park time (the lifecycle
                          \* suspension ParkSuspendsBurn checks)
          now             \* the clock (the cooldown's release)

vars == << gw, degradesLeft, row, attempts, streak, lastClass,
           cooldownUntil, cdTaken, prior, waitCause, parkedAt, now >>

-----------------------------------------------------------------------------

Init == /\ gw           = "up"
        /\ degradesLeft = MaxDegrades
        /\ row          = "backlog"
        /\ attempts     = 0
        /\ streak       = 0
        /\ lastClass    = "none"
        /\ cooldownUntil = 0
        /\ cdTaken      = 0
        /\ prior        = 0
        /\ waitCause    = "none"
        /\ parkedAt     = 0
        /\ now          = 0

\* --- the environment (UNFAIR: it may delay, never force) ------------------

\* The gateway degrades (an exhaustion window opens — the incident's
\* relay 429 wave). Bounded: MaxDegrades windows per behavior.
Degrade == /\ gw = "up"
           /\ degradesLeft > 0
           /\ gw'           = "down"
           /\ degradesLeft' = degradesLeft - 1
           /\ UNCHANGED << row, attempts, streak, lastClass, cooldownUntil,
                            cdTaken, prior, waitCause, parkedAt, now >>

\* The gateway heals (the provider recovers — the healthy cause-class's
\* world). Unfair: persistent exhaustion is the behaviors where this
\* never fires.
Heal == /\ gw = "down"
        /\ gw' = "up"
        /\ UNCHANGED << degradesLeft, row, attempts, streak, lastClass, cooldownUntil,
                         cdTaken, prior, waitCause, parkedAt, now >>

\* The clock: the cooldown's release (Tick IS the release mechanism —
\* the window is bounded, so fairness on Tick releases every window).
Tick == /\ now' = now + 1
        /\ UNCHANGED << gw, degradesLeft, row, attempts, streak, lastClass,
                         cooldownUntil, cdTaken, prior, waitCause, parkedAt >>

\* --- the engine (FAIR: the dispatch poll cannot stall) --------------------

\* The engine's claim poll: a released backlog row is claimed (a fresh
\* episode — the counter re-arms), or, at the attempt cap, the ladder's
\* REFUSAL TERMINUS fires (attempts exhaustion lands `failed` — the
\* escalation ladder's own 000050, out of the breaker's jurisdiction).
EngineClaim == /\ row = "backlog"
               /\ cooldownUntil <= now
               /\ IF attempts < MaxAttempts
                  THEN /\ row'       = "claimed"
                       /\ attempts'  = attempts + 1
                       /\ streak'    = 0            \* a fresh claim episode re-arms the counter
                       /\ lastClass' = "none"
                       /\ UNCHANGED << gw, degradesLeft, cooldownUntil, cdTaken,
                                        prior, waitCause, parkedAt, now >>
                  ELSE /\ row' = "failed"          \* the refusal terminus (000050)
                       /\ UNCHANGED << gw, degradesLeft, attempts, streak, lastClass,
                                        cooldownUntil, cdTaken, prior, waitCause,
                                        parkedAt, now >>

\* --- the worker's turns (FAIR: a claimed session keeps turning) -----------

\* A ZERO-PART turn under the exhausted gateway: the counter increments,
\* the turn carries its classified cause, and a threshold CROSSING fires
\* the breaker — the cause-class-to-policy map applies IN THE SAME STEP
\* (the model's atomic report; see the header). This is the whole
\* detection + policy contract in one action:
\*   - every zero-part turn increments the counter (no lost turns);
\*   - every zero-part turn carries a cause (the classifier is total —
\*     the silent empty completion classifies "unknown", never lost);
\*   - the crossing applies the map: retryable AND first episode ->
\*     the cooldown requeue (backlog + window + the claim's attempt
\*     increment ROLLED BACK); persistent, unresolvable, or unknown ->
\*     the pending_input park with the typed cause (the lifecycle
\*     suspends, the burn freezes).
EmptyTurn == /\ row = "claimed"
             /\ gw = "down"
             /\ \E v \in Verbatim :
                   LET cl      == Class(v)
                       crossed == (streak + 1) % TripThreshold = 0
                   IN /\ streak'    = IF crossed THEN 0 ELSE streak + 1
                      /\ lastClass' = cl
                      /\ IF crossed
                         THEN /\ IF cl = "retryable" /\ prior = 0
                                 THEN /\ row'          = "backlog"     \* the ReportThrottle requeue
                                      /\ attempts'     = attempts - 1 \* the claim's increment rolls back
                                      /\ cooldownUntil' = now + Window(v)
                                      /\ cdTaken'      = cdTaken + 1
                                      /\ prior'        = prior + 1    \* the episode ledgered
                                      /\ UNCHANGED << gw, degradesLeft, waitCause, parkedAt, now >>
                                 ELSE /\ row'       = "parked"        \* the escalation park
                                      /\ waitCause' = cl               \* the typed condition's class
                                      /\ parkedAt'  = attempts         \* the burn freezes HERE
                                      /\ prior'     = IF prior < 2 THEN prior + 1 ELSE prior
                                      /\ UNCHANGED << gw, degradesLeft, attempts, cooldownUntil,
                                                       cdTaken, now >>
                         ELSE /\ UNCHANGED << gw, degradesLeft, row, attempts, cooldownUntil,
                                               cdTaken, prior, waitCause, parkedAt, now >>

\* A PARTS-BEARING turn (the gateway healthy): the streak resets, the
\* breaker re-arms — the episode is over, no report fires.
HealthyTurn == /\ row       = "claimed"
               /\ gw        = "up"
               /\ streak'    = 0
               /\ lastClass' = "none"
               /\ UNCHANGED << gw, degradesLeft, row, attempts, cooldownUntil,
                                cdTaken, prior, waitCause, parkedAt, now >>

\* The story delivered (a healthy claimed worker finishes — the model's
\* abstraction of the whole downstream review lane).
Complete == /\ row = "claimed"
            /\ gw  = "up"
            /\ row' = "done"
            /\ UNCHANGED << gw, degradesLeft, attempts, streak, lastClass,
                             cooldownUntil, cdTaken, prior, waitCause, parkedAt, now >>

\* --- the wedge ladder (UNFAIR: the poll's timing is the platform's) -------

\* THE WEDGE (the incident's burn loop): an empty turn renews no lease
\* and mints no part, so the re-claim ladder sees the claim as
\* lease-quiet and RE-CLAIMS it — the re-claim CONSUMES AN ATTEMPT
\* (attempts is the claim counter). The SESSION persists across the
\* ladder's re-claims, so the empty-turn counter does NOT reset here —
\* the blanks keep counting across the burn (the load-bearing choice
\* that lets the breaker's crossing outrun the ladder's budget).
WedgeReclaim == /\ row      = "claimed"
                /\ attempts < MaxAttempts
                /\ attempts' = attempts + 1
                /\ UNCHANGED << row, gw, degradesLeft, streak, lastClass, cooldownUntil,
                                 cdTaken, prior, waitCause, parkedAt, now >>

\* The wedge verdict: a re-claim attempted at the attempt cap — the
\* failure terminus (000050: attempts exhaustion / the lease-wedge
\* verdict). TerminusPrecededByPolicy pins that this fires only on
\* episodes whose counter never crossed the threshold — the breaker's
\* policy always got there first on an exhausted episode.
WedgeTerminus == /\ row      = "claimed"
                 /\ attempts = MaxAttempts
                 /\ row'      = "failed"
                 /\ UNCHANGED << attempts, gw, degradesLeft, streak, lastClass, cooldownUntil,
                                  cdTaken, prior, waitCause, parkedAt, now >>

\* --- the manager's pending_input exits (UNFAIR: a human's move) -----------

\* The resume: the park's pending_input exit back to the live claim —
\* the held claim re-drives (attempts unchanged: the park froze the
\* lifecycle, the resume un-freezes it).
ResumePark == /\ row        = "parked"
              /\ row'        = "claimed"
              /\ waitCause'  = "none"
              /\ parkedAt'   = 0
              /\ UNCHANGED << gw, degradesLeft, attempts, streak, lastClass,
                               cooldownUntil, cdTaken, prior, now >>

\* The requeue: the park's other exit — back to the pool (attempts
\* preserved; the engine's own poll arbitrates from here, including the
\* refusal terminus for a twice-burned row).
RequeuePark == /\ row        = "parked"
               /\ row'        = "backlog"
               /\ waitCause'  = "none"
               /\ parkedAt'   = 0
               /\ UNCHANGED << gw, degradesLeft, attempts, streak, lastClass,
                                cooldownUntil, cdTaken, prior, now >>

Next == \/ Degrade
        \/ Heal
        \/ Tick
        \/ EngineClaim
        \/ EmptyTurn
        \/ HealthyTurn
        \/ Complete
        \/ WedgeReclaim
        \/ WedgeTerminus
        \/ ResumePark
        \/ RequeuePark

-----------------------------------------------------------------------------

(************************ SAFETY ********************************************)

TypeOK == /\ gw \in {"up", "down"}
          /\ degradesLeft \in 0..MaxDegrades
          /\ row \in RowState
          /\ attempts \in 0..MaxAttempts
          /\ streak \in Nat
          /\ lastClass \in PlusNone \cup {Unclassified}
          /\ cooldownUntil \in Nat
          /\ cdTaken \in Nat
          /\ prior \in Nat
          /\ waitCause \in PlusNone
          /\ parkedAt \in 0..MaxAttempts
          /\ now \in Nat

\* PIN 1 — NO UNCLASSIFIED TURN: every zero-part turn carries a
\* cause from the closed vocabulary; a live episode (streak > 0) always
\* carries its classified cause; and the classifier is total over the
\* observed universe (the OTHER arm never fires). Mutation M1 (the
\* silent-empty arm dropped) turns the first silent empty turn into
\* lastClass = "unclassified" and this RED.
NoUnclassifiedTurn == /\ lastClass # Unclassified
                      /\ (streak > 0 => lastClass # "none")
                      /\ \A v \in Verbatim : Class(v) # Unclassified

\* PIN 1b — A POLICY REFUSAL IS NEVER RETRYABLE (2026-12-27 aacdc929):
\* a provider policy refusal is permanent for the request, so the map
\* never sends it down the cooldown arm, whatever 429/retry-after shape
\* wraps it. Mutation M7 (the refusal arm deleted, so "refusal429" falls
\* into the capacity arm as retryable) turns this RED.
PolicyRefusalNeverRetried == Class("refusal429") # "retryable"

\* NO SILENT OVERFLOW at the counter: the streak never reaches the trip
\* threshold un-resolved — every crossing is met by the policy map in the
\* same step. Mutation M0 (the platform arm absent) grows the streak past
\* the threshold and this RED.
NoSilentOverflow == streak < TripThreshold

\* PIN 2 — THE PARKING PRECEDES THE TERMINUS: the `failed`
\* terminus (the wedge verdict / the refusal) never fires on an episode
\* whose counter crossed the threshold — once the breaker sees
\* exhaustion, its policy (park or cooldown) resolves the episode in-step,
\* BEFORE any further burn can reach the terminus. The terminus fires only
\* on episodes still below the trip threshold (the plain-hang class). This
\* is "the breaker parks before the platform starves". Mutation M0 RED:
\* the pre-breaker burn loop reaches the terminus with the episode
\* unresolved — the incident's four failed-with-empty-overlays stories.
TerminusPrecededByPolicy == row = "failed" => streak < TripThreshold

\* PIN 3 (safety half) — the cooldown exit fires AT MOST ONCE
\* per task, and its episode is ledgered (prior >= 1) — so the SECOND
\* acted trip escalates (the map's cooldown->escalate override): the
\* cooldown/escalate ladder terminates. Mutation M2 (the override
\* deleted) lets a recurring retryable 429 take the cooldown arm again —
\* cdTaken = 2 and this RED (the infinite cooldown loop).
CooldownOnce == /\ cdTaken <= 1
                /\ (cdTaken = 1 => prior >= 1)

\* The escalation carries its own diagnosis: a parked row always holds
\* the typed condition's class — never a bare park. Mutation M4 RED.
ParkedWaitsOnUser == row = "parked" => waitCause \in CauseClass

\* The lifecycle suspension: a parked row's attempt count is FROZEN at
\* the park-time value — "attempts stop burning the moment the breaker
\* escalates" (depose refuses; the re-claim ladder finds no candidate).
\* Mutation M5 (a burn allowed from parked) RED.
ParkSuspendsBurn == row = "parked" => attempts = parkedAt

-----------------------------------------------------------------------------

(************************ LIVENESS ******************************************)

\* The system's cadence is fair: the clock ticks, a claimed session keeps
\* turning, the dispatch poll keeps polling, healthy work completes. The
\* ENVIRONMENT is unfair — the gateway may stay down forever (persistent
\* exhaustion), the wedge ladder may burn whenever it likes, the manager
\* may never answer a park — so it can delay every outcome but never
\* force a bad one.
Fairness == /\ WF_vars(Tick)
            /\ WF_vars(EmptyTurn)
            /\ WF_vars(HealthyTurn)
            /\ WF_vars(EngineClaim)
            /\ WF_vars(Complete)

\* The cooldown is a PAUSE, never a dead end: the window is bounded
\* (<= MaxWindow by construction) and the clock is fair, so every live
\* window releases.
CooldownReleases == []( (row = "backlog" /\ cooldownUntil > now) => <> (cooldownUntil <= now) )

\* PIN 3 (liveness half), the resume leg — "a healthy
\* cause-class eventually resumes": the cooldown requeue's own product, a
\* backlogged row, always exits the backlog — the engine re-claims it
\* (the lifecycle resumes), or the ladder's own refusal terminalizes it.
\* The cooldown never strands the row.
BacklogResumes == []( row = "backlog" => <> (row # "backlog") )

\* The breaker's policies never wedge a claim: a claimed row always
\* eventually exits the claimed state — the crossing's policy (backlog or
\* park), the completed delivery, or the wedge's own terminus.
ClaimedProgress == []( row = "claimed" => <> (row # "claimed") )

\* The termination leg — under persistent exhaustion the ESCALATION
\* terminates: from a second-episode claimed state under the exhausted
\* gateway (cdTaken = 1: the cooldown episode already burned), the row
\* eventually parks (the map's escalate arm — the second trip cannot
\* cooldown again), completes (the gateway healed), or terminuses (the
\* wedge's own budget). The NO INFINITE COOLDOWN LOOP content: the
\* claimed state cannot cycle through cooldowns forever — the second
\* acted trip is always the park.
ExhaustionTerminates ==
    []( (row = "claimed" /\ gw = "down" /\ cdTaken = 1) =>
        <> (row = "parked" \/ row = "done" \/ row = "failed") )

-----------------------------------------------------------------------------

StateConstraint == now <= 8 /\ prior <= 2

Spec == Init /\ [][Next]_vars /\ Fairness

=============================================================================
