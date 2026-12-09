---- MODULE SprintBoardMut2_TTrace_1796838671 ----
EXTENDS Sequences, TLCExt, Toolbox, Naturals, TLC, SprintBoardMut2

_expression ==
    LET SprintBoardMut2_TEExpression == INSTANCE SprintBoardMut2_TEExpression
    IN SprintBoardMut2_TEExpression!expression
----

_trace ==
    LET SprintBoardMut2_TETrace == INSTANCE SprintBoardMut2_TETrace
    IN SprintBoardMut2_TETrace!trace
----

_inv ==
    ~(
        TLCGet("level") = Len(_TETrace)
        /\
        crit = (<<<<FALSE, FALSE>>, <<FALSE, FALSE>>, <<FALSE, FALSE>>>>)
        /\
        evidence = (<<FALSE, FALSE, FALSE>>)
        /\
        stage = (<<"done", "backlog", "backlog">>)
        /\
        nextToken = (2)
        /\
        now = (0)
        /\
        cooldown = (<<0, 0, 0>>)
        /\
        claim = (<<[holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0]>>)
        /\
        attempts = (<<1, 0, 0>>)
    )
----

_init ==
    /\ now = _TETrace[1].now
    /\ cooldown = _TETrace[1].cooldown
    /\ claim = _TETrace[1].claim
    /\ attempts = _TETrace[1].attempts
    /\ crit = _TETrace[1].crit
    /\ evidence = _TETrace[1].evidence
    /\ nextToken = _TETrace[1].nextToken
    /\ stage = _TETrace[1].stage
----

_next ==
    /\ \E i,j \in DOMAIN _TETrace:
        /\ \/ /\ j = i + 1
              /\ i = TLCGet("level")
        /\ now  = _TETrace[i].now
        /\ now' = _TETrace[j].now
        /\ cooldown  = _TETrace[i].cooldown
        /\ cooldown' = _TETrace[j].cooldown
        /\ claim  = _TETrace[i].claim
        /\ claim' = _TETrace[j].claim
        /\ attempts  = _TETrace[i].attempts
        /\ attempts' = _TETrace[j].attempts
        /\ crit  = _TETrace[i].crit
        /\ crit' = _TETrace[j].crit
        /\ evidence  = _TETrace[i].evidence
        /\ evidence' = _TETrace[j].evidence
        /\ nextToken  = _TETrace[i].nextToken
        /\ nextToken' = _TETrace[j].nextToken
        /\ stage  = _TETrace[i].stage
        /\ stage' = _TETrace[j].stage

\* Uncomment the ASSUME below to write the states of the error trace
\* to the given file in Json format. Note that you can pass any tuple
\* to `JsonSerialize`. For example, a sub-sequence of _TETrace.
    \* ASSUME
    \*     LET J == INSTANCE Json
    \*         IN J!JsonSerialize("SprintBoardMut2_TTrace_1796838671.json", _TETrace)

=============================================================================

 Note that you can extract this module `SprintBoardMut2_TEExpression`
  to a dedicated file to reuse `expression` (the module in the 
  dedicated `SprintBoardMut2_TEExpression.tla` file takes precedence 
  over the module `SprintBoardMut2_TEExpression` below).

---- MODULE SprintBoardMut2_TEExpression ----
EXTENDS Sequences, TLCExt, Toolbox, Naturals, TLC, SprintBoardMut2

expression == 
    [
        \* To hide variables of the `SprintBoardMut2` spec from the error trace,
        \* remove the variables below.  The trace will be written in the order
        \* of the fields of this record.
        now |-> now
        ,cooldown |-> cooldown
        ,claim |-> claim
        ,attempts |-> attempts
        ,crit |-> crit
        ,evidence |-> evidence
        ,nextToken |-> nextToken
        ,stage |-> stage
        
        \* Put additional constant-, state-, and action-level expressions here:
        \* ,_stateNumber |-> _TEPosition
        \* ,_nowUnchanged |-> now = now'
        
        \* Format the `now` variable as Json value.
        \* ,_nowJson |->
        \*     LET J == INSTANCE Json
        \*     IN J!ToJson(now)
        
        \* Lastly, you may build expressions over arbitrary sets of states by
        \* leveraging the _TETrace operator.  For example, this is how to
        \* count the number of times a spec variable changed up to the current
        \* state in the trace.
        \* ,_nowModCount |->
        \*     LET F[s \in DOMAIN _TETrace] ==
        \*         IF s = 1 THEN 0
        \*         ELSE IF _TETrace[s].now # _TETrace[s-1].now
        \*             THEN 1 + F[s-1] ELSE F[s-1]
        \*     IN F[_TEPosition - 1]
    ]

=============================================================================



Parsing and semantic processing can take forever if the trace below is long.
 In this case, it is advised to uncomment the module below to deserialize the
 trace from a generated binary file.

\*
\*---- MODULE SprintBoardMut2_TETrace ----
\*EXTENDS IOUtils, TLC, SprintBoardMut2
\*
\*trace == IODeserialize("SprintBoardMut2_TTrace_1796838671.bin", TRUE)
\*
\*=============================================================================
\*

---- MODULE SprintBoardMut2_TETrace ----
EXTENDS TLC, SprintBoardMut2

trace == 
    <<
    ([crit |-> <<<<FALSE, FALSE>>, <<FALSE, FALSE>>, <<FALSE, FALSE>>>>,evidence |-> <<FALSE, FALSE, FALSE>>,stage |-> <<"backlog", "backlog", "backlog">>,nextToken |-> 0,now |-> 0,cooldown |-> <<0, 0, 0>>,claim |-> <<[holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0]>>,attempts |-> <<0, 0, 0>>]),
    ([crit |-> <<<<FALSE, FALSE>>, <<FALSE, FALSE>>, <<FALSE, FALSE>>>>,evidence |-> <<FALSE, FALSE, FALSE>>,stage |-> <<"in_progress", "backlog", "backlog">>,nextToken |-> 1,now |-> 0,cooldown |-> <<0, 0, 0>>,claim |-> <<[holder |-> 1, token |-> 1, role |-> "implementer", expiry |-> 3], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0]>>,attempts |-> <<1, 0, 0>>]),
    ([crit |-> <<<<FALSE, FALSE>>, <<FALSE, FALSE>>, <<FALSE, FALSE>>>>,evidence |-> <<FALSE, FALSE, FALSE>>,stage |-> <<"in_review", "backlog", "backlog">>,nextToken |-> 1,now |-> 0,cooldown |-> <<0, 0, 0>>,claim |-> <<[holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0]>>,attempts |-> <<1, 0, 0>>]),
    ([crit |-> <<<<FALSE, FALSE>>, <<FALSE, FALSE>>, <<FALSE, FALSE>>>>,evidence |-> <<FALSE, FALSE, FALSE>>,stage |-> <<"in_review", "backlog", "backlog">>,nextToken |-> 2,now |-> 0,cooldown |-> <<0, 0, 0>>,claim |-> <<[holder |-> 1, token |-> 2, role |-> "reviewer", expiry |-> 3], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0]>>,attempts |-> <<1, 0, 0>>]),
    ([crit |-> <<<<FALSE, FALSE>>, <<FALSE, FALSE>>, <<FALSE, FALSE>>>>,evidence |-> <<FALSE, FALSE, FALSE>>,stage |-> <<"done", "backlog", "backlog">>,nextToken |-> 2,now |-> 0,cooldown |-> <<0, 0, 0>>,claim |-> <<[holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0], [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0]>>,attempts |-> <<1, 0, 0>>])
    >>
----


=============================================================================

---- CONFIG SprintBoardMut2_TTrace_1796838671 ----
CONSTANTS
    NStories = 3
    NWorkers = 1
    NCrit = 2
    LeaseTime = 3
    MaxAttempts = 2
    Cooldown = 2

INVARIANT
    _inv

CHECK_DEADLOCK
    \* CHECK_DEADLOCK off because of PROPERTY or INVARIANT above.
    FALSE

INIT
    _init

NEXT
    _next

CONSTANT
    _TETrace <- _trace

ALIAS
    _expression
=============================================================================
\* Generated on Wed Dec 09 17:51:12 UTC 2026