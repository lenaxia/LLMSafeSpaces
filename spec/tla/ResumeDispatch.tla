---------------------------- MODULE ResumeDispatch ----------------------------
(***************************************************************************
 * The resume-time merged-PR hold (tsk-fallow-dune-slogs; owner report,
 * thread 149: story 28 got a fresh worker after its work had merged;
 * pkg/board/resume_merged.go, pause.go ResumeTask).
 *
 * A paused story whose lease lapsed sits in backlog, parked by the
 * paused flag. Resume lifts the flag and the row re-enters the FIFO
 * claim pool (candidateSQL, engine.go). If the story's work already
 * landed (its PR merged outside the board), that hands done-in-fact
 * work to a fresh worker. The hold: before the flag lifts, the
 * story's RECORDED PR (pr:N tag, salvage PR, pr_merged/ci_green wait
 * reference) is checked; merged -> the resume refuses and the story
 * stays paused, unless the manager passes the explicit rerun flag.
 * A recorded PR whose merge state cannot be read (no PR host installed
 * - today's production wiring - or a host error) holds FAIL-CLOSED: the
 * story stays paused with merge_state_unknown. A story with NO PR
 * record resumes as before (the board never guesses) - the model keeps
 * that gap visible: a story that landed without a record is dispatched,
 * exactly as today.
 *
 * SprintBoard.tla models claims but not the task-level pause; this
 * model abstracts everything but pause / lapse / resume / claim and the
 * two external facts (the PR is recorded; the PR is merged).
 *
 *   HoldSound       - a resume that lifts the pause of a pooled story
 *                     whose recorded PR is merged is always an explicit
 *                     rerun - with or without a PR host. Born-red:
 *                     NEG_ResumeNoMergedCheck (the check removed - the
 *                     pre-fix ResumeTask) and NEG_ResumeNoHostFailOpen
 *                     (no host, and an unreadable merge state lets the
 *                     resume through - the first cut of this fix, which
 *                     production's missing host made inert).
 *   HoldNeedsRecord - a hold is only ever raised on a recorded PR that
 *                     is merged or whose merge state is unreadable (no
 *                     record: today's behavior, never a guess).
 *   HeldStaysParked - a held story is never claimable unless rerun.
 *
 * The fail-closed arm's cost is visible too: with no host, an OPEN
 * recorded PR also holds (rerun is the way through) - the model allows
 * that; HoldNeedsRecord bounds it to recorded stories.
 *
 * Scope: the check runs at resume time against the host's answer then;
 * a PR that merges AFTER the resume (between resume and claim) is not
 * caught - Merge is enabled in every stage, and the properties judge
 * the resume step against the truth at that step.
 ***************************************************************************)

EXTENDS Naturals, FiniteSets

CONSTANTS NStories,
          HoldEnabled,   \* the resume-time merged-PR check (FALSE: NEG_ResumeNoMergedCheck)
          HostInstalled, \* a PR host answers merge state (FALSE: production today; a host error reads the same)
          FailClosed     \* an unreadable merge state holds (FALSE: NEG_ResumeNoHostFailOpen)

VARIABLES stage,     \* [Story -> {"backlog","working","done"}]
          paused,    \* [Story -> BOOLEAN] tasks.paused
          recorded,  \* [Story -> BOOLEAN] the board holds a PR record for it
          merged,    \* [Story -> BOOLEAN] the host says that work merged
          rerun,     \* [Story -> BOOLEAN] the last resume was an explicit rerun
          held       \* [Story -> BOOLEAN] a resume_held_merged refusal was recorded

vars == << stage, paused, recorded, merged, rerun, held >>

Story == 1..NStories

Init == /\ stage = [s \in Story |-> "backlog"]
        /\ paused = [s \in Story |-> FALSE]
        /\ recorded = [s \in Story |-> FALSE]
        /\ merged = [s \in Story |-> FALSE]
        /\ rerun = [s \in Story |-> FALSE]
        /\ held = [s \in Story |-> FALSE]

\* candidateSQL: backlog AND NOT paused.
Claim(s) == /\ stage[s] = "backlog" /\ ~paused[s]
            /\ stage' = [stage EXCEPT ![s] = "working"]
            /\ UNCHANGED << paused, recorded, merged, rerun, held >>

\* The worker opens its PR and the board records it (pr:N tag, the
\* event-wait reference, or a salvage pointer).
Record(s) == /\ stage[s] = "working" /\ ~recorded[s]
             /\ recorded' = [recorded EXCEPT ![s] = TRUE]
             /\ UNCHANGED << stage, paused, merged, rerun, held >>

\* The work lands outside the board (the manager merges). Enabled in
\* every non-done stage, recorded or not: a merge the board never
\* recorded is the documented no-record gap.
Merge(s) == /\ stage[s] # "done" /\ ~merged[s]
            /\ merged' = [merged EXCEPT ![s] = TRUE]
            /\ UNCHANGED << stage, paused, recorded, rerun, held >>

Pause(s) == /\ stage[s] # "done" /\ ~paused[s]
            /\ paused' = [paused EXCEPT ![s] = TRUE]
            /\ UNCHANGED << stage, recorded, merged, rerun, held >>

\* LAPSE accounting: a paused worker's lease lapses; the sweep requeues
\* the row to backlog where the flag parks it.
Lapse(s) == /\ stage[s] = "working" /\ paused[s]
            /\ stage' = [stage EXCEPT ![s] = "backlog"]
            /\ UNCHANGED << paused, recorded, merged, rerun, held >>

\* The check (resume_merged.go mergedPRHold): a recorded PR that the host
\* answers merged, or - no host - whose merge state is unreadable.
Unknowable == ~HostInstalled
Holds(s) == /\ HoldEnabled /\ recorded[s]
            /\ IF HostInstalled THEN merged[s] ELSE FailClosed

\* ResumeTask on a pooled (backlog) row. r = the explicit rerun flag.
Resume(s, r) == /\ paused[s] /\ stage[s] = "backlog"
                /\ IF ~r /\ Holds(s)
                   THEN /\ held' = [held EXCEPT ![s] = TRUE]   \* 409 already_merged, audited
                        /\ UNCHANGED << stage, paused, recorded, merged, rerun >>
                   ELSE /\ paused' = [paused EXCEPT ![s] = FALSE]
                        /\ rerun' = [rerun EXCEPT ![s] = r]
                        /\ UNCHANGED << stage, recorded, merged, held >>

\* A live held claim's resume just continues its session (no dispatch).
ResumeLive(s) == /\ paused[s] /\ stage[s] = "working"
                 /\ paused' = [paused EXCEPT ![s] = FALSE]
                 /\ UNCHANGED << stage, recorded, merged, rerun, held >>

\* The worker finishes; or the manager closes landed work as done.
Finish(s) == /\ stage[s] = "working" /\ ~paused[s]
             /\ stage' = [stage EXCEPT ![s] = "done"]
             /\ UNCHANGED << paused, recorded, merged, rerun, held >>
Close(s) == /\ stage[s] = "backlog" /\ merged[s]
            /\ stage' = [stage EXCEPT ![s] = "done"]
            /\ UNCHANGED << paused, recorded, merged, rerun, held >>

\* Every story done: stutter (no deadlock).
Terminated == /\ \A s \in Story : stage[s] = "done"
              /\ UNCHANGED vars

Next == \/ \E s \in Story :
             \/ Claim(s) \/ Record(s) \/ Merge(s) \/ Pause(s) \/ Lapse(s)
             \/ Resume(s, FALSE) \/ Resume(s, TRUE) \/ ResumeLive(s)
             \/ Finish(s) \/ Close(s)
        \/ Terminated

Spec == Init /\ [][Next]_vars

\* The lane requires a CONSTRAINT; the space is finite by construction,
\* so the bound is the stage domain itself (it prunes nothing).
StateConstraint == \A s \in Story : stage[s] \in {"backlog","working","done"}

TypeOK == /\ stage \in [Story -> {"backlog","working","done"}]
          /\ paused \in [Story -> BOOLEAN]
          /\ recorded \in [Story -> BOOLEAN]
          /\ merged \in [Story -> BOOLEAN]
          /\ rerun \in [Story -> BOOLEAN]
          /\ held \in [Story -> BOOLEAN]

\* A held story is parked (still paused) or was resumed by an explicit
\* rerun (or closed).
HeldStaysParked == \A s \in Story :
    (held[s] /\ stage[s] = "backlog" /\ ~paused[s]) => rerun[s]

\* The resume step that lifts a pooled story's pause never hands landed,
\* recorded work to the pool unless it is the explicit rerun.
HoldSound == [][\A s \in Story :
    (paused[s] /\ ~paused'[s] /\ stage[s] = "backlog" /\ recorded[s] /\ merged[s])
        => rerun'[s]]_vars

\* A hold is raised only on a recorded PR that is merged or unreadable.
HoldNeedsRecord == [][\A s \in Story :
    (~held[s] /\ held'[s]) => (recorded[s] /\ (merged[s] \/ Unknowable))]_vars

=============================================================================
