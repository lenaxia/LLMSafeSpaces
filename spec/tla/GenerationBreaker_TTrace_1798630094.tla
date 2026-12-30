---- MODULE GenerationBreaker_TTrace_1798630094 ----
EXTENDS Sequences, TLCExt, Toolbox, Naturals, TLC, GenerationBreaker

_expression ==
    LET GenerationBreaker_TEExpression == INSTANCE GenerationBreaker_TEExpression
    IN GenerationBreaker_TEExpression!expression
----

_trace ==
    LET GenerationBreaker_TETrace == INSTANCE GenerationBreaker_TETrace
    IN GenerationBreaker_TETrace!trace
----

_inv ==
    ~(
        TLCGet("level") = Len(_TETrace)
        /\
        gw = ("down")
        /\
        lastClass = ("retryable")
        /\
        cooldownUntil = (0)
        /\
        waitCause = ("none")
        /\
        prior = (0)
        /\
        parkedAt = (0)
        /\
        now = (0)
        /\
        row = ("claimed")
        /\
        streak = (3)
        /\
        degradesLeft = (0)
        /\
        cdTaken = (0)
        /\
        attempts = (1)
    )
----

_init ==
    /\ prior = _TETrace[1].prior
    /\ parkedAt = _TETrace[1].parkedAt
    /\ now = _TETrace[1].now
    /\ degradesLeft = _TETrace[1].degradesLeft
    /\ row = _TETrace[1].row
    /\ cooldownUntil = _TETrace[1].cooldownUntil
    /\ gw = _TETrace[1].gw
    /\ streak = _TETrace[1].streak
    /\ attempts = _TETrace[1].attempts
    /\ waitCause = _TETrace[1].waitCause
    /\ lastClass = _TETrace[1].lastClass
    /\ cdTaken = _TETrace[1].cdTaken
----

_next ==
    /\ \E i,j \in DOMAIN _TETrace:
        /\ \/ /\ j = i + 1
              /\ i = TLCGet("level")
        /\ prior  = _TETrace[i].prior
        /\ prior' = _TETrace[j].prior
        /\ parkedAt  = _TETrace[i].parkedAt
        /\ parkedAt' = _TETrace[j].parkedAt
        /\ now  = _TETrace[i].now
        /\ now' = _TETrace[j].now
        /\ degradesLeft  = _TETrace[i].degradesLeft
        /\ degradesLeft' = _TETrace[j].degradesLeft
        /\ row  = _TETrace[i].row
        /\ row' = _TETrace[j].row
        /\ cooldownUntil  = _TETrace[i].cooldownUntil
        /\ cooldownUntil' = _TETrace[j].cooldownUntil
        /\ gw  = _TETrace[i].gw
        /\ gw' = _TETrace[j].gw
        /\ streak  = _TETrace[i].streak
        /\ streak' = _TETrace[j].streak
        /\ attempts  = _TETrace[i].attempts
        /\ attempts' = _TETrace[j].attempts
        /\ waitCause  = _TETrace[i].waitCause
        /\ waitCause' = _TETrace[j].waitCause
        /\ lastClass  = _TETrace[i].lastClass
        /\ lastClass' = _TETrace[j].lastClass
        /\ cdTaken  = _TETrace[i].cdTaken
        /\ cdTaken' = _TETrace[j].cdTaken

\* Uncomment the ASSUME below to write the states of the error trace
\* to the given file in Json format. Note that you can pass any tuple
\* to `JsonSerialize`. For example, a sub-sequence of _TETrace.
    \* ASSUME
    \*     LET J == INSTANCE Json
    \*         IN J!JsonSerialize("GenerationBreaker_TTrace_1798630094.json", _TETrace)

=============================================================================

 Note that you can extract this module `GenerationBreaker_TEExpression`
  to a dedicated file to reuse `expression` (the module in the 
  dedicated `GenerationBreaker_TEExpression.tla` file takes precedence 
  over the module `GenerationBreaker_TEExpression` below).

---- MODULE GenerationBreaker_TEExpression ----
EXTENDS Sequences, TLCExt, Toolbox, Naturals, TLC, GenerationBreaker

expression == 
    [
        \* To hide variables of the `GenerationBreaker` spec from the error trace,
        \* remove the variables below.  The trace will be written in the order
        \* of the fields of this record.
        prior |-> prior
        ,parkedAt |-> parkedAt
        ,now |-> now
        ,degradesLeft |-> degradesLeft
        ,row |-> row
        ,cooldownUntil |-> cooldownUntil
        ,gw |-> gw
        ,streak |-> streak
        ,attempts |-> attempts
        ,waitCause |-> waitCause
        ,lastClass |-> lastClass
        ,cdTaken |-> cdTaken
        
        \* Put additional constant-, state-, and action-level expressions here:
        \* ,_stateNumber |-> _TEPosition
        \* ,_priorUnchanged |-> prior = prior'
        
        \* Format the `prior` variable as Json value.
        \* ,_priorJson |->
        \*     LET J == INSTANCE Json
        \*     IN J!ToJson(prior)
        
        \* Lastly, you may build expressions over arbitrary sets of states by
        \* leveraging the _TETrace operator.  For example, this is how to
        \* count the number of times a spec variable changed up to the current
        \* state in the trace.
        \* ,_priorModCount |->
        \*     LET F[s \in DOMAIN _TETrace] ==
        \*         IF s = 1 THEN 0
        \*         ELSE IF _TETrace[s].prior # _TETrace[s-1].prior
        \*             THEN 1 + F[s-1] ELSE F[s-1]
        \*     IN F[_TEPosition - 1]
    ]

=============================================================================



Parsing and semantic processing can take forever if the trace below is long.
 In this case, it is advised to uncomment the module below to deserialize the
 trace from a generated binary file.

\*
\*---- MODULE GenerationBreaker_TETrace ----
\*EXTENDS IOUtils, TLC, GenerationBreaker
\*
\*trace == IODeserialize("GenerationBreaker_TTrace_1798630094.bin", TRUE)
\*
\*=============================================================================
\*

---- MODULE GenerationBreaker_TETrace ----
EXTENDS TLC, GenerationBreaker

trace == 
    <<
    ([gw |-> "up",lastClass |-> "none",cooldownUntil |-> 0,waitCause |-> "none",prior |-> 0,parkedAt |-> 0,now |-> 0,row |-> "backlog",streak |-> 0,degradesLeft |-> 1,cdTaken |-> 0,attempts |-> 0]),
    ([gw |-> "up",lastClass |-> "none",cooldownUntil |-> 0,waitCause |-> "none",prior |-> 0,parkedAt |-> 0,now |-> 0,row |-> "claimed",streak |-> 0,degradesLeft |-> 1,cdTaken |-> 0,attempts |-> 1]),
    ([gw |-> "down",lastClass |-> "none",cooldownUntil |-> 0,waitCause |-> "none",prior |-> 0,parkedAt |-> 0,now |-> 0,row |-> "claimed",streak |-> 0,degradesLeft |-> 0,cdTaken |-> 0,attempts |-> 1]),
    ([gw |-> "down",lastClass |-> "retryable",cooldownUntil |-> 0,waitCause |-> "none",prior |-> 0,parkedAt |-> 0,now |-> 0,row |-> "claimed",streak |-> 1,degradesLeft |-> 0,cdTaken |-> 0,attempts |-> 1]),
    ([gw |-> "down",lastClass |-> "retryable",cooldownUntil |-> 0,waitCause |-> "none",prior |-> 0,parkedAt |-> 0,now |-> 0,row |-> "claimed",streak |-> 2,degradesLeft |-> 0,cdTaken |-> 0,attempts |-> 1]),
    ([gw |-> "down",lastClass |-> "retryable",cooldownUntil |-> 0,waitCause |-> "none",prior |-> 0,parkedAt |-> 0,now |-> 0,row |-> "claimed",streak |-> 3,degradesLeft |-> 0,cdTaken |-> 0,attempts |-> 1])
    >>
----


=============================================================================

---- CONFIG GenerationBreaker_TTrace_1798630094 ----
CONSTANTS
    TripThreshold = 3
    MaxAttempts = 2
    MaxWindow = 2
    MaxDegrades = 1
    SilentEmptyArm = TRUE
    BreakerArm = FALSE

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
\* Generated on Wed Dec 30 11:28:15 UTC 2026