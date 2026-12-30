---- MODULE FailureAccounting_TTrace_1798630097 ----
EXTENDS FailureAccounting, Sequences, TLCExt, Toolbox, Naturals, TLC

_expression ==
    LET FailureAccounting_TEExpression == INSTANCE FailureAccounting_TEExpression
    IN FailureAccounting_TEExpression!expression
----

_trace ==
    LET FailureAccounting_TETrace == INSTANCE FailureAccounting_TETrace
    IN FailureAccounting_TETrace!trace
----

_inv ==
    ~(
        TLCGet("level") = Len(_TETrace)
        /\
        registry = ("presentQuiet")
        /\
        cooldownUntil = (3)
        /\
        failures = (1)
        /\
        leaseLive = (FALSE)
        /\
        answered = (FALSE)
        /\
        claimed = (FALSE)
        /\
        lastFail = (2)
        /\
        verdictMints = (0)
        /\
        clock = (2)
        /\
        mintClock = (2)
        /\
        badVerdict = (FALSE)
        /\
        stage = ("in_progress")
        /\
        attempts = (1)
    )
----

_init ==
    /\ failures = _TETrace[1].failures
    /\ registry = _TETrace[1].registry
    /\ cooldownUntil = _TETrace[1].cooldownUntil
    /\ mintClock = _TETrace[1].mintClock
    /\ badVerdict = _TETrace[1].badVerdict
    /\ attempts = _TETrace[1].attempts
    /\ leaseLive = _TETrace[1].leaseLive
    /\ lastFail = _TETrace[1].lastFail
    /\ answered = _TETrace[1].answered
    /\ claimed = _TETrace[1].claimed
    /\ stage = _TETrace[1].stage
    /\ verdictMints = _TETrace[1].verdictMints
    /\ clock = _TETrace[1].clock
----

_next ==
    /\ \E i,j \in DOMAIN _TETrace:
        /\ \/ /\ j = i + 1
              /\ i = TLCGet("level")
        /\ failures  = _TETrace[i].failures
        /\ failures' = _TETrace[j].failures
        /\ registry  = _TETrace[i].registry
        /\ registry' = _TETrace[j].registry
        /\ cooldownUntil  = _TETrace[i].cooldownUntil
        /\ cooldownUntil' = _TETrace[j].cooldownUntil
        /\ mintClock  = _TETrace[i].mintClock
        /\ mintClock' = _TETrace[j].mintClock
        /\ badVerdict  = _TETrace[i].badVerdict
        /\ badVerdict' = _TETrace[j].badVerdict
        /\ attempts  = _TETrace[i].attempts
        /\ attempts' = _TETrace[j].attempts
        /\ leaseLive  = _TETrace[i].leaseLive
        /\ leaseLive' = _TETrace[j].leaseLive
        /\ lastFail  = _TETrace[i].lastFail
        /\ lastFail' = _TETrace[j].lastFail
        /\ answered  = _TETrace[i].answered
        /\ answered' = _TETrace[j].answered
        /\ claimed  = _TETrace[i].claimed
        /\ claimed' = _TETrace[j].claimed
        /\ stage  = _TETrace[i].stage
        /\ stage' = _TETrace[j].stage
        /\ verdictMints  = _TETrace[i].verdictMints
        /\ verdictMints' = _TETrace[j].verdictMints
        /\ clock  = _TETrace[i].clock
        /\ clock' = _TETrace[j].clock

\* Uncomment the ASSUME below to write the states of the error trace
\* to the given file in Json format. Note that you can pass any tuple
\* to `JsonSerialize`. For example, a sub-sequence of _TETrace.
    \* ASSUME
    \*     LET J == INSTANCE Json
    \*         IN J!JsonSerialize("FailureAccounting_TTrace_1798630097.json", _TETrace)

=============================================================================

 Note that you can extract this module `FailureAccounting_TEExpression`
  to a dedicated file to reuse `expression` (the module in the 
  dedicated `FailureAccounting_TEExpression.tla` file takes precedence 
  over the module `FailureAccounting_TEExpression` below).

---- MODULE FailureAccounting_TEExpression ----
EXTENDS FailureAccounting, Sequences, TLCExt, Toolbox, Naturals, TLC

expression == 
    [
        \* To hide variables of the `FailureAccounting` spec from the error trace,
        \* remove the variables below.  The trace will be written in the order
        \* of the fields of this record.
        failures |-> failures
        ,registry |-> registry
        ,cooldownUntil |-> cooldownUntil
        ,mintClock |-> mintClock
        ,badVerdict |-> badVerdict
        ,attempts |-> attempts
        ,leaseLive |-> leaseLive
        ,lastFail |-> lastFail
        ,answered |-> answered
        ,claimed |-> claimed
        ,stage |-> stage
        ,verdictMints |-> verdictMints
        ,clock |-> clock
        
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
\*---- MODULE FailureAccounting_TETrace ----
\*EXTENDS FailureAccounting, IOUtils, TLC
\*
\*trace == IODeserialize("FailureAccounting_TTrace_1798630097.bin", TRUE)
\*
\*=============================================================================
\*

---- MODULE FailureAccounting_TETrace ----
EXTENDS FailureAccounting, TLC

trace == 
    <<
    ([registry |-> "presentQuiet",cooldownUntil |-> 99,failures |-> 0,leaseLive |-> FALSE,answered |-> FALSE,claimed |-> FALSE,lastFail |-> 99,verdictMints |-> 0,clock |-> 0,mintClock |-> 0,badVerdict |-> FALSE,stage |-> "backlog",attempts |-> 0]),
    ([registry |-> "presentQuiet",cooldownUntil |-> 99,failures |-> 0,leaseLive |-> FALSE,answered |-> FALSE,claimed |-> FALSE,lastFail |-> 99,verdictMints |-> 0,clock |-> 1,mintClock |-> 0,badVerdict |-> FALSE,stage |-> "backlog",attempts |-> 0]),
    ([registry |-> "presentQuiet",cooldownUntil |-> 99,failures |-> 0,leaseLive |-> FALSE,answered |-> FALSE,claimed |-> FALSE,lastFail |-> 99,verdictMints |-> 0,clock |-> 2,mintClock |-> 0,badVerdict |-> FALSE,stage |-> "backlog",attempts |-> 0]),
    ([registry |-> "presentQuiet",cooldownUntil |-> 99,failures |-> 0,leaseLive |-> TRUE,answered |-> FALSE,claimed |-> TRUE,lastFail |-> 99,verdictMints |-> 0,clock |-> 2,mintClock |-> 2,badVerdict |-> FALSE,stage |-> "in_progress",attempts |-> 1]),
    ([registry |-> "presentQuiet",cooldownUntil |-> 3,failures |-> 1,leaseLive |-> FALSE,answered |-> FALSE,claimed |-> FALSE,lastFail |-> 2,verdictMints |-> 0,clock |-> 2,mintClock |-> 2,badVerdict |-> FALSE,stage |-> "in_progress",attempts |-> 1])
    >>
----


=============================================================================

---- CONFIG FailureAccounting_TTrace_1798630097 ----
CONSTANTS
    MaxClock = 2
    MaxAttempts = 3
    NullClock = 99
    EpisodeGate = TRUE
    HonestVerdict = TRUE
    BackoffCap = FALSE
    AnsweredExempt = TRUE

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
\* Generated on Wed Dec 30 11:28:18 UTC 2026