---- MODULE HarnessOffer_TTrace_1798458905 ----
EXTENDS Sequences, TLCExt, Toolbox, HarnessOffer, Naturals, TLC, HarnessOffer_TEConstants

_expression ==
    LET HarnessOffer_TEExpression == INSTANCE HarnessOffer_TEExpression
    IN HarnessOffer_TEExpression!expression
----

_trace ==
    LET HarnessOffer_TETrace == INSTANCE HarnessOffer_TETrace
    IN HarnessOffer_TETrace!trace
----

_inv ==
    ~(
        TLCGet("level") = Len(_TETrace)
        /\
        sidecar = (FALSE)
        /\
        harness = ((w1 :> "pi" @@ w2 :> "none"))
        /\
        state = ((w1 :> "refusedController" @@ w2 :> "absent"))
        /\
        piImage = (FALSE)
        /\
        adminTouched = (FALSE)
        /\
        enabled = ({"opencode", "pi"})
    )
----

_init ==
    /\ state = _TETrace[1].state
    /\ adminTouched = _TETrace[1].adminTouched
    /\ harness = _TETrace[1].harness
    /\ sidecar = _TETrace[1].sidecar
    /\ piImage = _TETrace[1].piImage
    /\ enabled = _TETrace[1].enabled
----

_next ==
    /\ \E i,j \in DOMAIN _TETrace:
        /\ \/ /\ j = i + 1
              /\ i = TLCGet("level")
        /\ state  = _TETrace[i].state
        /\ state' = _TETrace[j].state
        /\ adminTouched  = _TETrace[i].adminTouched
        /\ adminTouched' = _TETrace[j].adminTouched
        /\ harness  = _TETrace[i].harness
        /\ harness' = _TETrace[j].harness
        /\ sidecar  = _TETrace[i].sidecar
        /\ sidecar' = _TETrace[j].sidecar
        /\ piImage  = _TETrace[i].piImage
        /\ piImage' = _TETrace[j].piImage
        /\ enabled  = _TETrace[i].enabled
        /\ enabled' = _TETrace[j].enabled

\* Uncomment the ASSUME below to write the states of the error trace
\* to the given file in Json format. Note that you can pass any tuple
\* to `JsonSerialize`. For example, a sub-sequence of _TETrace.
    \* ASSUME
    \*     LET J == INSTANCE Json
    \*         IN J!JsonSerialize("HarnessOffer_TTrace_1798458905.json", _TETrace)

=============================================================================

 Note that you can extract this module `HarnessOffer_TEExpression`
  to a dedicated file to reuse `expression` (the module in the 
  dedicated `HarnessOffer_TEExpression.tla` file takes precedence 
  over the module `HarnessOffer_TEExpression` below).

---- MODULE HarnessOffer_TEExpression ----
EXTENDS Sequences, TLCExt, Toolbox, HarnessOffer, Naturals, TLC, HarnessOffer_TEConstants

expression == 
    [
        \* To hide variables of the `HarnessOffer` spec from the error trace,
        \* remove the variables below.  The trace will be written in the order
        \* of the fields of this record.
        state |-> state
        ,adminTouched |-> adminTouched
        ,harness |-> harness
        ,sidecar |-> sidecar
        ,piImage |-> piImage
        ,enabled |-> enabled
        
        \* Put additional constant-, state-, and action-level expressions here:
        \* ,_stateNumber |-> _TEPosition
        \* ,_stateUnchanged |-> state = state'
        
        \* Format the `state` variable as Json value.
        \* ,_stateJson |->
        \*     LET J == INSTANCE Json
        \*     IN J!ToJson(state)
        
        \* Lastly, you may build expressions over arbitrary sets of states by
        \* leveraging the _TETrace operator.  For example, this is how to
        \* count the number of times a spec variable changed up to the current
        \* state in the trace.
        \* ,_stateModCount |->
        \*     LET F[s \in DOMAIN _TETrace] ==
        \*         IF s = 1 THEN 0
        \*         ELSE IF _TETrace[s].state # _TETrace[s-1].state
        \*             THEN 1 + F[s-1] ELSE F[s-1]
        \*     IN F[_TEPosition - 1]
    ]

=============================================================================



Parsing and semantic processing can take forever if the trace below is long.
 In this case, it is advised to uncomment the module below to deserialize the
 trace from a generated binary file.

\*
\*---- MODULE HarnessOffer_TETrace ----
\*EXTENDS IOUtils, HarnessOffer, TLC, HarnessOffer_TEConstants
\*
\*trace == IODeserialize("HarnessOffer_TTrace_1798458905.bin", TRUE)
\*
\*=============================================================================
\*

---- MODULE HarnessOffer_TETrace ----
EXTENDS HarnessOffer, TLC, HarnessOffer_TEConstants

trace == 
    <<
    ([sidecar |-> FALSE,harness |-> (w1 :> "none" @@ w2 :> "none"),state |-> (w1 :> "absent" @@ w2 :> "absent"),piImage |-> FALSE,adminTouched |-> FALSE,enabled |-> {"opencode", "pi"}]),
    ([sidecar |-> FALSE,harness |-> (w1 :> "pi" @@ w2 :> "none"),state |-> (w1 :> "accepted" @@ w2 :> "absent"),piImage |-> FALSE,adminTouched |-> FALSE,enabled |-> {"opencode", "pi"}]),
    ([sidecar |-> FALSE,harness |-> (w1 :> "pi" @@ w2 :> "none"),state |-> (w1 :> "refusedController" @@ w2 :> "absent"),piImage |-> FALSE,adminTouched |-> FALSE,enabled |-> {"opencode", "pi"}])
    >>
----


=============================================================================

---- MODULE HarnessOffer_TEConstants ----
EXTENDS HarnessOffer

CONSTANTS w1, w2

=============================================================================

---- CONFIG HarnessOffer_TTrace_1798458905 ----
CONSTANTS
    Workspaces = { w1 , w2 }
    ApiChecksDeliverability = FALSE
    w1 = w1
    w2 = w2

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
\* Generated on Mon Dec 28 11:55:05 UTC 2026