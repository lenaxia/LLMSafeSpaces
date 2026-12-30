---- MODULE SprintBoard_TTrace_1798629730 ----
EXTENDS Sequences, TLCExt, SprintBoard_TEConstants, Toolbox, Naturals, TLC, SprintBoard

_expression ==
    LET SprintBoard_TEExpression == INSTANCE SprintBoard_TEExpression
    IN SprintBoard_TEExpression!expression
----

_trace ==
    LET SprintBoard_TETrace == INSTANCE SprintBoard_TETrace
    IN SprintBoard_TETrace!trace
----

_prop ==
    ~(([]<>(
            sessGone = (<<FALSE, TRUE, FALSE>>)
            /\
            failures = (<<0, 0, 0>>)
            /\
            answered = (<<"none", "none", "none">>)
            /\
            evidence = (<<TRUE, FALSE, FALSE>>)
            /\
            escalated = (<<FALSE, FALSE, FALSE>>)
            /\
            waitUntil = (<<0, 0, 0>>)
            /\
            pressured = (FALSE)
            /\
            suspended = (FALSE)
            /\
            stage = (<<"done", "in_progress", "backlog">>)
            /\
            crit = (<<<<TRUE, TRUE>>, <<FALSE, FALSE>>, <<FALSE, FALSE>>>>)
            /\
            nextToken = (4)
            /\
            now = (2)
            /\
            suspByHeuristic = (FALSE)
            /\
            cooldown = (<<0, 0, 0>>)
            /\
            working = (<<FALSE, FALSE, FALSE>>)
            /\
            claim = (<<[holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE], [holder |-> 1, token |-> 4, role |-> "implementer", expiry |-> 4, bounce |-> FALSE], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE]>>)
            /\
            slotInUse = (1)
            /\
            attempts = (<<1, 1, 0>>)
    ))/\([]<>(
            sessGone = (<<FALSE, TRUE, FALSE>>)
            /\
            failures = (<<0, 0, 0>>)
            /\
            answered = (<<"none", "none", "none">>)
            /\
            evidence = (<<TRUE, FALSE, FALSE>>)
            /\
            escalated = (<<FALSE, FALSE, FALSE>>)
            /\
            waitUntil = (<<0, 0, 0>>)
            /\
            pressured = (FALSE)
            /\
            suspended = (TRUE)
            /\
            stage = (<<"done", "in_progress", "backlog">>)
            /\
            crit = (<<<<TRUE, TRUE>>, <<FALSE, FALSE>>, <<FALSE, FALSE>>>>)
            /\
            nextToken = (4)
            /\
            now = (2)
            /\
            suspByHeuristic = (FALSE)
            /\
            cooldown = (<<0, 0, 0>>)
            /\
            working = (<<FALSE, FALSE, FALSE>>)
            /\
            claim = (<<[holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE], [holder |-> 1, token |-> 4, role |-> "implementer", expiry |-> 4, bounce |-> FALSE], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE]>>)
            /\
            slotInUse = (1)
            /\
            attempts = (<<1, 1, 0>>)
    )))
----

_init ==
    /\ failures = _TETrace[1].failures
    /\ suspended = _TETrace[1].suspended
    /\ attempts = _TETrace[1].attempts
    /\ nextToken = _TETrace[1].nextToken
    /\ slotInUse = _TETrace[1].slotInUse
    /\ stage = _TETrace[1].stage
    /\ now = _TETrace[1].now
    /\ cooldown = _TETrace[1].cooldown
    /\ suspByHeuristic = _TETrace[1].suspByHeuristic
    /\ crit = _TETrace[1].crit
    /\ pressured = _TETrace[1].pressured
    /\ waitUntil = _TETrace[1].waitUntil
    /\ working = _TETrace[1].working
    /\ escalated = _TETrace[1].escalated
    /\ claim = _TETrace[1].claim
    /\ sessGone = _TETrace[1].sessGone
    /\ answered = _TETrace[1].answered
    /\ evidence = _TETrace[1].evidence
----

_next ==
    /\ \E i,j \in DOMAIN _TETrace:
        /\ \/ /\ j = i + 1
              /\ i = TLCGet("level")
           \/ /\ i = _TTraceLassoEnd
              /\ j = _TTraceLassoStart
        /\ failures  = _TETrace[i].failures
        /\ failures' = _TETrace[j].failures
        /\ suspended  = _TETrace[i].suspended
        /\ suspended' = _TETrace[j].suspended
        /\ attempts  = _TETrace[i].attempts
        /\ attempts' = _TETrace[j].attempts
        /\ nextToken  = _TETrace[i].nextToken
        /\ nextToken' = _TETrace[j].nextToken
        /\ slotInUse  = _TETrace[i].slotInUse
        /\ slotInUse' = _TETrace[j].slotInUse
        /\ stage  = _TETrace[i].stage
        /\ stage' = _TETrace[j].stage
        /\ now  = _TETrace[i].now
        /\ now' = _TETrace[j].now
        /\ cooldown  = _TETrace[i].cooldown
        /\ cooldown' = _TETrace[j].cooldown
        /\ suspByHeuristic  = _TETrace[i].suspByHeuristic
        /\ suspByHeuristic' = _TETrace[j].suspByHeuristic
        /\ crit  = _TETrace[i].crit
        /\ crit' = _TETrace[j].crit
        /\ pressured  = _TETrace[i].pressured
        /\ pressured' = _TETrace[j].pressured
        /\ waitUntil  = _TETrace[i].waitUntil
        /\ waitUntil' = _TETrace[j].waitUntil
        /\ working  = _TETrace[i].working
        /\ working' = _TETrace[j].working
        /\ escalated  = _TETrace[i].escalated
        /\ escalated' = _TETrace[j].escalated
        /\ claim  = _TETrace[i].claim
        /\ claim' = _TETrace[j].claim
        /\ sessGone  = _TETrace[i].sessGone
        /\ sessGone' = _TETrace[j].sessGone
        /\ answered  = _TETrace[i].answered
        /\ answered' = _TETrace[j].answered
        /\ evidence  = _TETrace[i].evidence
        /\ evidence' = _TETrace[j].evidence

\* Uncomment the ASSUME below to write the states of the error trace
\* to the given file in Json format. Note that you can pass any tuple
\* to `JsonSerialize`. For example, a sub-sequence of _TETrace.
    \* ASSUME
    \*     LET J == INSTANCE Json
    \*         IN J!JsonSerialize("SprintBoard_TTrace_1798629730.json", _TETrace)


_view ==
    <<failures, suspended, attempts, nextToken, slotInUse, stage, now, cooldown, suspByHeuristic, crit, pressured, waitUntil, working, escalated, claim, sessGone, answered, evidence, IF TLCGet("level") = _TTraceLassoEnd + 1 THEN _TTraceLassoStart ELSE TLCGet("level")>>
=============================================================================

 Note that you can extract this module `SprintBoard_TEExpression`
  to a dedicated file to reuse `expression` (the module in the 
  dedicated `SprintBoard_TEExpression.tla` file takes precedence 
  over the module `SprintBoard_TEExpression` below).

---- MODULE SprintBoard_TEExpression ----
EXTENDS Sequences, TLCExt, SprintBoard_TEConstants, Toolbox, Naturals, TLC, SprintBoard

expression == 
    [
        \* To hide variables of the `SprintBoard` spec from the error trace,
        \* remove the variables below.  The trace will be written in the order
        \* of the fields of this record.
        failures |-> failures
        ,suspended |-> suspended
        ,attempts |-> attempts
        ,nextToken |-> nextToken
        ,slotInUse |-> slotInUse
        ,stage |-> stage
        ,now |-> now
        ,cooldown |-> cooldown
        ,suspByHeuristic |-> suspByHeuristic
        ,crit |-> crit
        ,pressured |-> pressured
        ,waitUntil |-> waitUntil
        ,working |-> working
        ,escalated |-> escalated
        ,claim |-> claim
        ,sessGone |-> sessGone
        ,answered |-> answered
        ,evidence |-> evidence
        
        \* Put additional constant-, state-, and action-level expressions here:
        \* ,_stateNumber |-> _TEPosition
        \* ,_failuresUnchanged |-> failures = failures'
        
        \* Format the `failures` variable as Json value.
        \* ,_failuresJson |->
        \*     LET J == INSTANCE Json
        \*     IN J!ToJson(failures)
        
        \* Lastly, you may build expressions over arbitrary sets of states by
        \* leveraging the _TETrace operator.  For example, this is how to
        \* count the number of times a spec variable changed up to the current
        \* state in the trace.
        \* ,_failuresModCount |->
        \*     LET F[s \in DOMAIN _TETrace] ==
        \*         IF s = 1 THEN 0
        \*         ELSE IF _TETrace[s].failures # _TETrace[s-1].failures
        \*             THEN 1 + F[s-1] ELSE F[s-1]
        \*     IN F[_TEPosition - 1]
    ]

=============================================================================



Parsing and semantic processing can take forever if the trace below is long.
 In this case, it is advised to uncomment the module below to deserialize the
 trace from a generated binary file.

\*
\*---- MODULE SprintBoard_TETrace ----
\*EXTENDS IOUtils, SprintBoard_TEConstants, TLC, SprintBoard
\*
\*trace == IODeserialize("SprintBoard_TTrace_1798629730.bin", TRUE)
\*
\*=============================================================================
\*

---- MODULE SprintBoard_TETrace ----
EXTENDS SprintBoard_TEConstants, TLC, SprintBoard

trace == 
    <<
    ([sessGone |-> <<FALSE, FALSE, FALSE>>,failures |-> <<0, 0, 0>>,answered |-> <<"none", "none", "none">>,evidence |-> <<FALSE, FALSE, FALSE>>,escalated |-> <<FALSE, FALSE, FALSE>>,waitUntil |-> <<0, 0, 0>>,pressured |-> FALSE,suspended |-> FALSE,stage |-> <<"backlog", "backlog", "backlog">>,crit |-> <<<<FALSE, FALSE>>, <<FALSE, FALSE>>, <<FALSE, FALSE>>>>,nextToken |-> 0,now |-> 0,suspByHeuristic |-> FALSE,cooldown |-> <<0, 0, 0>>,working |-> <<FALSE, FALSE, FALSE>>,claim |-> <<[holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE]>>,slotInUse |-> 0,attempts |-> <<0, 0, 0>>]),
    ([sessGone |-> <<FALSE, FALSE, FALSE>>,failures |-> <<0, 0, 0>>,answered |-> <<"none", "none", "none">>,evidence |-> <<FALSE, FALSE, FALSE>>,escalated |-> <<FALSE, FALSE, FALSE>>,waitUntil |-> <<0, 0, 0>>,pressured |-> FALSE,suspended |-> FALSE,stage |-> <<"backlog", "backlog", "backlog">>,crit |-> <<<<FALSE, FALSE>>, <<FALSE, FALSE>>, <<FALSE, FALSE>>>>,nextToken |-> 0,now |-> 1,suspByHeuristic |-> FALSE,cooldown |-> <<0, 0, 0>>,working |-> <<FALSE, FALSE, FALSE>>,claim |-> <<[holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE]>>,slotInUse |-> 0,attempts |-> <<0, 0, 0>>]),
    ([sessGone |-> <<FALSE, FALSE, FALSE>>,failures |-> <<0, 0, 0>>,answered |-> <<"none", "none", "none">>,evidence |-> <<FALSE, FALSE, FALSE>>,escalated |-> <<FALSE, FALSE, FALSE>>,waitUntil |-> <<0, 0, 0>>,pressured |-> FALSE,suspended |-> FALSE,stage |-> <<"backlog", "backlog", "backlog">>,crit |-> <<<<FALSE, FALSE>>, <<FALSE, FALSE>>, <<FALSE, FALSE>>>>,nextToken |-> 0,now |-> 2,suspByHeuristic |-> FALSE,cooldown |-> <<0, 0, 0>>,working |-> <<FALSE, FALSE, FALSE>>,claim |-> <<[holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE]>>,slotInUse |-> 0,attempts |-> <<0, 0, 0>>]),
    ([sessGone |-> <<FALSE, FALSE, FALSE>>,failures |-> <<0, 0, 0>>,answered |-> <<"none", "none", "none">>,evidence |-> <<FALSE, FALSE, FALSE>>,escalated |-> <<FALSE, FALSE, FALSE>>,waitUntil |-> <<0, 0, 0>>,pressured |-> FALSE,suspended |-> FALSE,stage |-> <<"in_progress", "backlog", "backlog">>,crit |-> <<<<FALSE, FALSE>>, <<FALSE, FALSE>>, <<FALSE, FALSE>>>>,nextToken |-> 1,now |-> 2,suspByHeuristic |-> FALSE,cooldown |-> <<0, 0, 0>>,working |-> <<FALSE, FALSE, FALSE>>,claim |-> <<[holder |-> 1, token |-> 1, role |-> "implementer", expiry |-> 4, bounce |-> FALSE], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE]>>,slotInUse |-> 1,attempts |-> <<1, 0, 0>>]),
    ([sessGone |-> <<FALSE, FALSE, FALSE>>,failures |-> <<0, 0, 0>>,answered |-> <<"none", "none", "none">>,evidence |-> <<FALSE, FALSE, FALSE>>,escalated |-> <<FALSE, FALSE, FALSE>>,waitUntil |-> <<0, 0, 0>>,pressured |-> FALSE,suspended |-> FALSE,stage |-> <<"in_review", "backlog", "backlog">>,crit |-> <<<<FALSE, FALSE>>, <<FALSE, FALSE>>, <<FALSE, FALSE>>>>,nextToken |-> 1,now |-> 2,suspByHeuristic |-> FALSE,cooldown |-> <<0, 0, 0>>,working |-> <<FALSE, FALSE, FALSE>>,claim |-> <<[holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE]>>,slotInUse |-> 0,attempts |-> <<1, 0, 0>>]),
    ([sessGone |-> <<FALSE, FALSE, FALSE>>,failures |-> <<0, 0, 0>>,answered |-> <<"none", "none", "none">>,evidence |-> <<FALSE, FALSE, FALSE>>,escalated |-> <<FALSE, FALSE, FALSE>>,waitUntil |-> <<0, 0, 0>>,pressured |-> FALSE,suspended |-> FALSE,stage |-> <<"in_review", "backlog", "backlog">>,crit |-> <<<<FALSE, FALSE>>, <<FALSE, FALSE>>, <<FALSE, FALSE>>>>,nextToken |-> 2,now |-> 2,suspByHeuristic |-> FALSE,cooldown |-> <<0, 0, 0>>,working |-> <<FALSE, FALSE, FALSE>>,claim |-> <<[holder |-> 1, token |-> 2, role |-> "reviewer", expiry |-> 4, bounce |-> FALSE], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE]>>,slotInUse |-> 0,attempts |-> <<1, 0, 0>>]),
    ([sessGone |-> <<TRUE, FALSE, FALSE>>,failures |-> <<0, 0, 0>>,answered |-> <<"none", "none", "none">>,evidence |-> <<FALSE, FALSE, FALSE>>,escalated |-> <<FALSE, FALSE, FALSE>>,waitUntil |-> <<0, 0, 0>>,pressured |-> FALSE,suspended |-> FALSE,stage |-> <<"in_review", "backlog", "backlog">>,crit |-> <<<<FALSE, FALSE>>, <<FALSE, FALSE>>, <<FALSE, FALSE>>>>,nextToken |-> 2,now |-> 2,suspByHeuristic |-> FALSE,cooldown |-> <<0, 0, 0>>,working |-> <<FALSE, FALSE, FALSE>>,claim |-> <<[holder |-> 1, token |-> 2, role |-> "reviewer", expiry |-> 4, bounce |-> FALSE], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE]>>,slotInUse |-> 0,attempts |-> <<1, 0, 0>>]),
    ([sessGone |-> <<FALSE, FALSE, FALSE>>,failures |-> <<1, 0, 0>>,answered |-> <<"none", "none", "none">>,evidence |-> <<FALSE, FALSE, FALSE>>,escalated |-> <<FALSE, FALSE, FALSE>>,waitUntil |-> <<0, 0, 0>>,pressured |-> FALSE,suspended |-> FALSE,stage |-> <<"in_review", "backlog", "backlog">>,crit |-> <<<<FALSE, FALSE>>, <<FALSE, FALSE>>, <<FALSE, FALSE>>>>,nextToken |-> 2,now |-> 2,suspByHeuristic |-> FALSE,cooldown |-> <<0, 0, 0>>,working |-> <<FALSE, FALSE, FALSE>>,claim |-> <<[holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE]>>,slotInUse |-> 0,attempts |-> <<1, 0, 0>>]),
    ([sessGone |-> <<FALSE, FALSE, FALSE>>,failures |-> <<1, 0, 0>>,answered |-> <<"none", "none", "none">>,evidence |-> <<FALSE, FALSE, FALSE>>,escalated |-> <<FALSE, FALSE, FALSE>>,waitUntil |-> <<0, 0, 0>>,pressured |-> FALSE,suspended |-> FALSE,stage |-> <<"in_review", "backlog", "backlog">>,crit |-> <<<<FALSE, FALSE>>, <<FALSE, FALSE>>, <<FALSE, FALSE>>>>,nextToken |-> 3,now |-> 2,suspByHeuristic |-> FALSE,cooldown |-> <<0, 0, 0>>,working |-> <<FALSE, FALSE, FALSE>>,claim |-> <<[holder |-> 1, token |-> 3, role |-> "reviewer", expiry |-> 4, bounce |-> FALSE], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE]>>,slotInUse |-> 0,attempts |-> <<1, 0, 0>>]),
    ([sessGone |-> <<FALSE, FALSE, FALSE>>,failures |-> <<1, 0, 0>>,answered |-> <<"none", "none", "none">>,evidence |-> <<FALSE, FALSE, FALSE>>,escalated |-> <<FALSE, FALSE, FALSE>>,waitUntil |-> <<0, 0, 0>>,pressured |-> FALSE,suspended |-> FALSE,stage |-> <<"in_review", "backlog", "backlog">>,crit |-> <<<<TRUE, FALSE>>, <<FALSE, FALSE>>, <<FALSE, FALSE>>>>,nextToken |-> 3,now |-> 2,suspByHeuristic |-> FALSE,cooldown |-> <<0, 0, 0>>,working |-> <<FALSE, FALSE, FALSE>>,claim |-> <<[holder |-> 1, token |-> 3, role |-> "reviewer", expiry |-> 4, bounce |-> FALSE], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE]>>,slotInUse |-> 0,attempts |-> <<1, 0, 0>>]),
    ([sessGone |-> <<FALSE, FALSE, FALSE>>,failures |-> <<1, 0, 0>>,answered |-> <<"none", "none", "none">>,evidence |-> <<TRUE, FALSE, FALSE>>,escalated |-> <<FALSE, FALSE, FALSE>>,waitUntil |-> <<0, 0, 0>>,pressured |-> FALSE,suspended |-> FALSE,stage |-> <<"in_review", "backlog", "backlog">>,crit |-> <<<<TRUE, FALSE>>, <<FALSE, FALSE>>, <<FALSE, FALSE>>>>,nextToken |-> 3,now |-> 2,suspByHeuristic |-> FALSE,cooldown |-> <<0, 0, 0>>,working |-> <<FALSE, FALSE, FALSE>>,claim |-> <<[holder |-> 1, token |-> 3, role |-> "reviewer", expiry |-> 4, bounce |-> FALSE], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE]>>,slotInUse |-> 0,attempts |-> <<1, 0, 0>>]),
    ([sessGone |-> <<FALSE, FALSE, FALSE>>,failures |-> <<1, 0, 0>>,answered |-> <<"none", "none", "none">>,evidence |-> <<TRUE, FALSE, FALSE>>,escalated |-> <<FALSE, FALSE, FALSE>>,waitUntil |-> <<0, 0, 0>>,pressured |-> FALSE,suspended |-> FALSE,stage |-> <<"in_review", "backlog", "backlog">>,crit |-> <<<<TRUE, TRUE>>, <<FALSE, FALSE>>, <<FALSE, FALSE>>>>,nextToken |-> 3,now |-> 2,suspByHeuristic |-> FALSE,cooldown |-> <<0, 0, 0>>,working |-> <<FALSE, FALSE, FALSE>>,claim |-> <<[holder |-> 1, token |-> 3, role |-> "reviewer", expiry |-> 4, bounce |-> FALSE], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE]>>,slotInUse |-> 0,attempts |-> <<1, 0, 0>>]),
    ([sessGone |-> <<FALSE, FALSE, FALSE>>,failures |-> <<0, 0, 0>>,answered |-> <<"none", "none", "none">>,evidence |-> <<TRUE, FALSE, FALSE>>,escalated |-> <<FALSE, FALSE, FALSE>>,waitUntil |-> <<0, 0, 0>>,pressured |-> FALSE,suspended |-> FALSE,stage |-> <<"done", "backlog", "backlog">>,crit |-> <<<<TRUE, TRUE>>, <<FALSE, FALSE>>, <<FALSE, FALSE>>>>,nextToken |-> 3,now |-> 2,suspByHeuristic |-> FALSE,cooldown |-> <<0, 0, 0>>,working |-> <<FALSE, FALSE, FALSE>>,claim |-> <<[holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE]>>,slotInUse |-> 0,attempts |-> <<1, 0, 0>>]),
    ([sessGone |-> <<FALSE, FALSE, FALSE>>,failures |-> <<0, 0, 0>>,answered |-> <<"none", "none", "none">>,evidence |-> <<TRUE, FALSE, FALSE>>,escalated |-> <<FALSE, FALSE, FALSE>>,waitUntil |-> <<0, 0, 0>>,pressured |-> FALSE,suspended |-> FALSE,stage |-> <<"done", "in_progress", "backlog">>,crit |-> <<<<TRUE, TRUE>>, <<FALSE, FALSE>>, <<FALSE, FALSE>>>>,nextToken |-> 4,now |-> 2,suspByHeuristic |-> FALSE,cooldown |-> <<0, 0, 0>>,working |-> <<FALSE, FALSE, FALSE>>,claim |-> <<[holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE], [holder |-> 1, token |-> 4, role |-> "implementer", expiry |-> 4, bounce |-> FALSE], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE]>>,slotInUse |-> 1,attempts |-> <<1, 1, 0>>]),
    ([sessGone |-> <<FALSE, TRUE, FALSE>>,failures |-> <<0, 0, 0>>,answered |-> <<"none", "none", "none">>,evidence |-> <<TRUE, FALSE, FALSE>>,escalated |-> <<FALSE, FALSE, FALSE>>,waitUntil |-> <<0, 0, 0>>,pressured |-> FALSE,suspended |-> FALSE,stage |-> <<"done", "in_progress", "backlog">>,crit |-> <<<<TRUE, TRUE>>, <<FALSE, FALSE>>, <<FALSE, FALSE>>>>,nextToken |-> 4,now |-> 2,suspByHeuristic |-> FALSE,cooldown |-> <<0, 0, 0>>,working |-> <<FALSE, FALSE, FALSE>>,claim |-> <<[holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE], [holder |-> 1, token |-> 4, role |-> "implementer", expiry |-> 4, bounce |-> FALSE], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE]>>,slotInUse |-> 1,attempts |-> <<1, 1, 0>>]),
    ([sessGone |-> <<FALSE, TRUE, FALSE>>,failures |-> <<0, 0, 0>>,answered |-> <<"none", "none", "none">>,evidence |-> <<TRUE, FALSE, FALSE>>,escalated |-> <<FALSE, FALSE, FALSE>>,waitUntil |-> <<0, 0, 0>>,pressured |-> FALSE,suspended |-> TRUE,stage |-> <<"done", "in_progress", "backlog">>,crit |-> <<<<TRUE, TRUE>>, <<FALSE, FALSE>>, <<FALSE, FALSE>>>>,nextToken |-> 4,now |-> 2,suspByHeuristic |-> FALSE,cooldown |-> <<0, 0, 0>>,working |-> <<FALSE, FALSE, FALSE>>,claim |-> <<[holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE], [holder |-> 1, token |-> 4, role |-> "implementer", expiry |-> 4, bounce |-> FALSE], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE]>>,slotInUse |-> 1,attempts |-> <<1, 1, 0>>]),
    ([sessGone |-> <<FALSE, TRUE, FALSE>>,failures |-> <<0, 0, 0>>,answered |-> <<"none", "none", "none">>,evidence |-> <<TRUE, FALSE, FALSE>>,escalated |-> <<FALSE, FALSE, FALSE>>,waitUntil |-> <<0, 0, 0>>,pressured |-> FALSE,suspended |-> FALSE,stage |-> <<"done", "in_progress", "backlog">>,crit |-> <<<<TRUE, TRUE>>, <<FALSE, FALSE>>, <<FALSE, FALSE>>>>,nextToken |-> 4,now |-> 2,suspByHeuristic |-> FALSE,cooldown |-> <<0, 0, 0>>,working |-> <<FALSE, FALSE, FALSE>>,claim |-> <<[holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE], [holder |-> 1, token |-> 4, role |-> "implementer", expiry |-> 4, bounce |-> FALSE], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0, bounce |-> FALSE]>>,slotInUse |-> 1,attempts |-> <<1, 1, 0>>])
    >>
----


=============================================================================

---- MODULE SprintBoard_TEConstants ----
EXTENDS SprintBoard

CONSTANTS _TTraceLassoStart, _TTraceLassoEnd

=============================================================================

---- CONFIG SprintBoard_TTrace_1798629730 ----
CONSTANTS
    NStories = 3
    NWorkers = 1
    NCrit = 2
    LeaseTime = 2
    MaxAttempts = 2
    Cooldown = 2
    WorkerSlots = 1
    MaxWait = 1
    EventWaitHold = TRUE
    EventWaitBounded = TRUE
    SessionActivityVeto = TRUE
    FreshClaimToken = TRUE
    SlotGate = TRUE
    ResumeReap = FALSE
    BounceSlotExempt = TRUE
    RefusedVerdictNoStrike = TRUE
_TTraceLassoStart = 16
_TTraceLassoEnd = 17

PROPERTY
    _prop

CHECK_DEADLOCK
    \* CHECK_DEADLOCK off because of PROPERTY or INVARIANT above.
    FALSE

INIT
    _init

NEXT
    _next

VIEW
    _view

CONSTANT
    _TETrace <- _trace

ALIAS
    _expression
=============================================================================
\* Generated on Wed Dec 30 11:22:14 UTC 2026