---- MODULE SessionTurnLifecycle_TTrace_1798630060 ----
EXTENDS Sequences, SessionTurnLifecycle_TEConstants, TLCExt, Toolbox, SessionTurnLifecycle, Naturals, TLC

_expression ==
    LET SessionTurnLifecycle_TEExpression == INSTANCE SessionTurnLifecycle_TEExpression
    IN SessionTurnLifecycle_TEExpression!expression
----

_trace ==
    LET SessionTurnLifecycle_TETrace == INSTANCE SessionTurnLifecycle_TETrace
    IN SessionTurnLifecycle_TETrace!trace
----

_inv ==
    ~(
        TLCGet("level") = Len(_TETrace)
        /\
        apiRestarts = (0)
        /\
        rev = (2)
        /\
        answered = (TRUE)
        /\
        cause = ("aborted_system")
        /\
        killedLive = (FALSE)
        /\
        label = ("provider_error")
        /\
        restarts = (0)
        /\
        turns = (1)
        /\
        authPending = (FALSE)
        /\
        view = ((c1 :> [rev |-> 2, busy |-> TRUE, pending |-> FALSE, tool |-> TRUE] @@ c2 :> [rev |-> 0, busy |-> FALSE, pending |-> FALSE, tool |-> FALSE]))
        /\
        oc = ("idle")
        /\
        asked = (FALSE)
        /\
        resumeDue = (FALSE)
        /\
        abortReq = ((c1 :> [kind |-> "none", rev |-> 0] @@ c2 :> [kind |-> "none", rev |-> 0]))
        /\
        bannerLie = (TRUE)
        /\
        asks = (1)
        /\
        stored = (FALSE)
        /\
        authBusy = (FALSE)
        /\
        parts = (FALSE)
        /\
        badAutoAbort = (TRUE)
        /\
        autoFired = ((c1 :> TRUE @@ c2 :> FALSE))
        /\
        toolOpen = (FALSE)
    )
----

_init ==
    /\ cause = _TETrace[1].cause
    /\ killedLive = _TETrace[1].killedLive
    /\ resumeDue = _TETrace[1].resumeDue
    /\ oc = _TETrace[1].oc
    /\ bannerLie = _TETrace[1].bannerLie
    /\ parts = _TETrace[1].parts
    /\ asked = _TETrace[1].asked
    /\ view = _TETrace[1].view
    /\ badAutoAbort = _TETrace[1].badAutoAbort
    /\ asks = _TETrace[1].asks
    /\ stored = _TETrace[1].stored
    /\ rev = _TETrace[1].rev
    /\ authPending = _TETrace[1].authPending
    /\ turns = _TETrace[1].turns
    /\ apiRestarts = _TETrace[1].apiRestarts
    /\ abortReq = _TETrace[1].abortReq
    /\ autoFired = _TETrace[1].autoFired
    /\ restarts = _TETrace[1].restarts
    /\ authBusy = _TETrace[1].authBusy
    /\ label = _TETrace[1].label
    /\ answered = _TETrace[1].answered
    /\ toolOpen = _TETrace[1].toolOpen
----

_next ==
    /\ \E i,j \in DOMAIN _TETrace:
        /\ \/ /\ j = i + 1
              /\ i = TLCGet("level")
        /\ cause  = _TETrace[i].cause
        /\ cause' = _TETrace[j].cause
        /\ killedLive  = _TETrace[i].killedLive
        /\ killedLive' = _TETrace[j].killedLive
        /\ resumeDue  = _TETrace[i].resumeDue
        /\ resumeDue' = _TETrace[j].resumeDue
        /\ oc  = _TETrace[i].oc
        /\ oc' = _TETrace[j].oc
        /\ bannerLie  = _TETrace[i].bannerLie
        /\ bannerLie' = _TETrace[j].bannerLie
        /\ parts  = _TETrace[i].parts
        /\ parts' = _TETrace[j].parts
        /\ asked  = _TETrace[i].asked
        /\ asked' = _TETrace[j].asked
        /\ view  = _TETrace[i].view
        /\ view' = _TETrace[j].view
        /\ badAutoAbort  = _TETrace[i].badAutoAbort
        /\ badAutoAbort' = _TETrace[j].badAutoAbort
        /\ asks  = _TETrace[i].asks
        /\ asks' = _TETrace[j].asks
        /\ stored  = _TETrace[i].stored
        /\ stored' = _TETrace[j].stored
        /\ rev  = _TETrace[i].rev
        /\ rev' = _TETrace[j].rev
        /\ authPending  = _TETrace[i].authPending
        /\ authPending' = _TETrace[j].authPending
        /\ turns  = _TETrace[i].turns
        /\ turns' = _TETrace[j].turns
        /\ apiRestarts  = _TETrace[i].apiRestarts
        /\ apiRestarts' = _TETrace[j].apiRestarts
        /\ abortReq  = _TETrace[i].abortReq
        /\ abortReq' = _TETrace[j].abortReq
        /\ autoFired  = _TETrace[i].autoFired
        /\ autoFired' = _TETrace[j].autoFired
        /\ restarts  = _TETrace[i].restarts
        /\ restarts' = _TETrace[j].restarts
        /\ authBusy  = _TETrace[i].authBusy
        /\ authBusy' = _TETrace[j].authBusy
        /\ label  = _TETrace[i].label
        /\ label' = _TETrace[j].label
        /\ answered  = _TETrace[i].answered
        /\ answered' = _TETrace[j].answered
        /\ toolOpen  = _TETrace[i].toolOpen
        /\ toolOpen' = _TETrace[j].toolOpen

\* Uncomment the ASSUME below to write the states of the error trace
\* to the given file in Json format. Note that you can pass any tuple
\* to `JsonSerialize`. For example, a sub-sequence of _TETrace.
    \* ASSUME
    \*     LET J == INSTANCE Json
    \*         IN J!JsonSerialize("SessionTurnLifecycle_TTrace_1798630060.json", _TETrace)

=============================================================================

 Note that you can extract this module `SessionTurnLifecycle_TEExpression`
  to a dedicated file to reuse `expression` (the module in the 
  dedicated `SessionTurnLifecycle_TEExpression.tla` file takes precedence 
  over the module `SessionTurnLifecycle_TEExpression` below).

---- MODULE SessionTurnLifecycle_TEExpression ----
EXTENDS Sequences, SessionTurnLifecycle_TEConstants, TLCExt, Toolbox, SessionTurnLifecycle, Naturals, TLC

expression == 
    [
        \* To hide variables of the `SessionTurnLifecycle` spec from the error trace,
        \* remove the variables below.  The trace will be written in the order
        \* of the fields of this record.
        cause |-> cause
        ,killedLive |-> killedLive
        ,resumeDue |-> resumeDue
        ,oc |-> oc
        ,bannerLie |-> bannerLie
        ,parts |-> parts
        ,asked |-> asked
        ,view |-> view
        ,badAutoAbort |-> badAutoAbort
        ,asks |-> asks
        ,stored |-> stored
        ,rev |-> rev
        ,authPending |-> authPending
        ,turns |-> turns
        ,apiRestarts |-> apiRestarts
        ,abortReq |-> abortReq
        ,autoFired |-> autoFired
        ,restarts |-> restarts
        ,authBusy |-> authBusy
        ,label |-> label
        ,answered |-> answered
        ,toolOpen |-> toolOpen
        
        \* Put additional constant-, state-, and action-level expressions here:
        \* ,_stateNumber |-> _TEPosition
        \* ,_causeUnchanged |-> cause = cause'
        
        \* Format the `cause` variable as Json value.
        \* ,_causeJson |->
        \*     LET J == INSTANCE Json
        \*     IN J!ToJson(cause)
        
        \* Lastly, you may build expressions over arbitrary sets of states by
        \* leveraging the _TETrace operator.  For example, this is how to
        \* count the number of times a spec variable changed up to the current
        \* state in the trace.
        \* ,_causeModCount |->
        \*     LET F[s \in DOMAIN _TETrace] ==
        \*         IF s = 1 THEN 0
        \*         ELSE IF _TETrace[s].cause # _TETrace[s-1].cause
        \*             THEN 1 + F[s-1] ELSE F[s-1]
        \*     IN F[_TEPosition - 1]
    ]

=============================================================================



Parsing and semantic processing can take forever if the trace below is long.
 In this case, it is advised to uncomment the module below to deserialize the
 trace from a generated binary file.

\*
\*---- MODULE SessionTurnLifecycle_TETrace ----
\*EXTENDS IOUtils, SessionTurnLifecycle_TEConstants, SessionTurnLifecycle, TLC
\*
\*trace == IODeserialize("SessionTurnLifecycle_TTrace_1798630060.bin", TRUE)
\*
\*=============================================================================
\*

---- MODULE SessionTurnLifecycle_TETrace ----
EXTENDS SessionTurnLifecycle_TEConstants, SessionTurnLifecycle, TLC

trace == 
    <<
    ([apiRestarts |-> 0,rev |-> 0,answered |-> FALSE,cause |-> "none",killedLive |-> FALSE,label |-> "none",restarts |-> 0,turns |-> 0,authPending |-> FALSE,view |-> (c1 :> [rev |-> 0, busy |-> FALSE, pending |-> FALSE, tool |-> FALSE] @@ c2 :> [rev |-> 0, busy |-> FALSE, pending |-> FALSE, tool |-> FALSE]),oc |-> "idle",asked |-> FALSE,resumeDue |-> FALSE,abortReq |-> (c1 :> [kind |-> "none", rev |-> 0] @@ c2 :> [kind |-> "none", rev |-> 0]),bannerLie |-> FALSE,asks |-> 0,stored |-> FALSE,authBusy |-> FALSE,parts |-> FALSE,badAutoAbort |-> FALSE,autoFired |-> (c1 :> FALSE @@ c2 :> FALSE),toolOpen |-> FALSE]),
    ([apiRestarts |-> 0,rev |-> 0,answered |-> FALSE,cause |-> "none",killedLive |-> FALSE,label |-> "none",restarts |-> 0,turns |-> 1,authPending |-> FALSE,view |-> (c1 :> [rev |-> 0, busy |-> FALSE, pending |-> FALSE, tool |-> FALSE] @@ c2 :> [rev |-> 0, busy |-> FALSE, pending |-> FALSE, tool |-> FALSE]),oc |-> "gen",asked |-> FALSE,resumeDue |-> FALSE,abortReq |-> (c1 :> [kind |-> "none", rev |-> 0] @@ c2 :> [kind |-> "none", rev |-> 0]),bannerLie |-> FALSE,asks |-> 0,stored |-> FALSE,authBusy |-> TRUE,parts |-> FALSE,badAutoAbort |-> FALSE,autoFired |-> (c1 :> FALSE @@ c2 :> FALSE),toolOpen |-> FALSE]),
    ([apiRestarts |-> 0,rev |-> 1,answered |-> FALSE,cause |-> "none",killedLive |-> FALSE,label |-> "none",restarts |-> 0,turns |-> 1,authPending |-> TRUE,view |-> (c1 :> [rev |-> 0, busy |-> FALSE, pending |-> FALSE, tool |-> FALSE] @@ c2 :> [rev |-> 0, busy |-> FALSE, pending |-> FALSE, tool |-> FALSE]),oc |-> "ask",asked |-> TRUE,resumeDue |-> FALSE,abortReq |-> (c1 :> [kind |-> "none", rev |-> 0] @@ c2 :> [kind |-> "none", rev |-> 0]),bannerLie |-> FALSE,asks |-> 1,stored |-> FALSE,authBusy |-> TRUE,parts |-> FALSE,badAutoAbort |-> FALSE,autoFired |-> (c1 :> FALSE @@ c2 :> FALSE),toolOpen |-> TRUE]),
    ([apiRestarts |-> 0,rev |-> 1,answered |-> FALSE,cause |-> "none",killedLive |-> FALSE,label |-> "none",restarts |-> 0,turns |-> 1,authPending |-> TRUE,view |-> (c1 :> [rev |-> 1, busy |-> TRUE, pending |-> TRUE, tool |-> FALSE] @@ c2 :> [rev |-> 0, busy |-> FALSE, pending |-> FALSE, tool |-> FALSE]),oc |-> "ask",asked |-> TRUE,resumeDue |-> FALSE,abortReq |-> (c1 :> [kind |-> "none", rev |-> 0] @@ c2 :> [kind |-> "none", rev |-> 0]),bannerLie |-> FALSE,asks |-> 1,stored |-> FALSE,authBusy |-> TRUE,parts |-> FALSE,badAutoAbort |-> FALSE,autoFired |-> (c1 :> FALSE @@ c2 :> FALSE),toolOpen |-> TRUE]),
    ([apiRestarts |-> 0,rev |-> 1,answered |-> FALSE,cause |-> "none",killedLive |-> FALSE,label |-> "none",restarts |-> 0,turns |-> 1,authPending |-> TRUE,view |-> (c1 :> [rev |-> 1, busy |-> TRUE, pending |-> TRUE, tool |-> TRUE] @@ c2 :> [rev |-> 0, busy |-> FALSE, pending |-> FALSE, tool |-> FALSE]),oc |-> "ask",asked |-> TRUE,resumeDue |-> FALSE,abortReq |-> (c1 :> [kind |-> "none", rev |-> 0] @@ c2 :> [kind |-> "none", rev |-> 0]),bannerLie |-> FALSE,asks |-> 1,stored |-> FALSE,authBusy |-> TRUE,parts |-> FALSE,badAutoAbort |-> FALSE,autoFired |-> (c1 :> FALSE @@ c2 :> FALSE),toolOpen |-> TRUE]),
    ([apiRestarts |-> 0,rev |-> 2,answered |-> TRUE,cause |-> "none",killedLive |-> FALSE,label |-> "none",restarts |-> 0,turns |-> 1,authPending |-> FALSE,view |-> (c1 :> [rev |-> 1, busy |-> TRUE, pending |-> TRUE, tool |-> TRUE] @@ c2 :> [rev |-> 0, busy |-> FALSE, pending |-> FALSE, tool |-> FALSE]),oc |-> "gen",asked |-> FALSE,resumeDue |-> FALSE,abortReq |-> (c1 :> [kind |-> "none", rev |-> 0] @@ c2 :> [kind |-> "none", rev |-> 0]),bannerLie |-> FALSE,asks |-> 1,stored |-> FALSE,authBusy |-> TRUE,parts |-> FALSE,badAutoAbort |-> FALSE,autoFired |-> (c1 :> FALSE @@ c2 :> FALSE),toolOpen |-> FALSE]),
    ([apiRestarts |-> 0,rev |-> 2,answered |-> TRUE,cause |-> "none",killedLive |-> FALSE,label |-> "none",restarts |-> 0,turns |-> 1,authPending |-> FALSE,view |-> (c1 :> [rev |-> 2, busy |-> TRUE, pending |-> FALSE, tool |-> TRUE] @@ c2 :> [rev |-> 0, busy |-> FALSE, pending |-> FALSE, tool |-> FALSE]),oc |-> "gen",asked |-> FALSE,resumeDue |-> FALSE,abortReq |-> (c1 :> [kind |-> "none", rev |-> 0] @@ c2 :> [kind |-> "none", rev |-> 0]),bannerLie |-> FALSE,asks |-> 1,stored |-> FALSE,authBusy |-> TRUE,parts |-> FALSE,badAutoAbort |-> FALSE,autoFired |-> (c1 :> FALSE @@ c2 :> FALSE),toolOpen |-> FALSE]),
    ([apiRestarts |-> 0,rev |-> 2,answered |-> TRUE,cause |-> "none",killedLive |-> FALSE,label |-> "none",restarts |-> 0,turns |-> 1,authPending |-> FALSE,view |-> (c1 :> [rev |-> 2, busy |-> TRUE, pending |-> FALSE, tool |-> TRUE] @@ c2 :> [rev |-> 0, busy |-> FALSE, pending |-> FALSE, tool |-> FALSE]),oc |-> "gen",asked |-> FALSE,resumeDue |-> FALSE,abortReq |-> (c1 :> [kind |-> "auto", rev |-> 2] @@ c2 :> [kind |-> "none", rev |-> 0]),bannerLie |-> FALSE,asks |-> 1,stored |-> FALSE,authBusy |-> TRUE,parts |-> FALSE,badAutoAbort |-> FALSE,autoFired |-> (c1 :> TRUE @@ c2 :> FALSE),toolOpen |-> FALSE]),
    ([apiRestarts |-> 0,rev |-> 2,answered |-> TRUE,cause |-> "aborted_system",killedLive |-> FALSE,label |-> "provider_error",restarts |-> 0,turns |-> 1,authPending |-> FALSE,view |-> (c1 :> [rev |-> 2, busy |-> TRUE, pending |-> FALSE, tool |-> TRUE] @@ c2 :> [rev |-> 0, busy |-> FALSE, pending |-> FALSE, tool |-> FALSE]),oc |-> "idle",asked |-> FALSE,resumeDue |-> FALSE,abortReq |-> (c1 :> [kind |-> "none", rev |-> 0] @@ c2 :> [kind |-> "none", rev |-> 0]),bannerLie |-> TRUE,asks |-> 1,stored |-> FALSE,authBusy |-> FALSE,parts |-> FALSE,badAutoAbort |-> TRUE,autoFired |-> (c1 :> TRUE @@ c2 :> FALSE),toolOpen |-> FALSE])
    >>
----


=============================================================================

---- MODULE SessionTurnLifecycle_TEConstants ----
EXTENDS SessionTurnLifecycle

CONSTANTS c1, c2

=============================================================================

---- CONFIG SessionTurnLifecycle_TTrace_1798630060 ----
CONSTANTS
    Protocol = "buggy"
    Clients = { c1 , c2 }
    MaxTurns = 1
    MaxAsks = 1
    MaxRestarts = 1
    MaxApiRestarts = 1
    c1 = c1
    c2 = c2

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
\* Generated on Wed Dec 30 11:27:41 UTC 2026