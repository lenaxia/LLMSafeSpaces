---- MODULE SessionPropagation_TTrace_1798630088 ----
EXTENDS Sequences, TLCExt, Toolbox, Naturals, TLC, SessionPropagation

_expression ==
    LET SessionPropagation_TEExpression == INSTANCE SessionPropagation_TEExpression
    IN SessionPropagation_TEExpression!expression
----

_trace ==
    LET SessionPropagation_TETrace == INSTANCE SessionPropagation_TETrace
    IN SessionPropagation_TETrace!trace
----

_inv ==
    ~(
        TLCGet("level") = Len(_TETrace)
        /\
        generation = (0)
        /\
        ledger = ({[key |-> 1, state |-> "delivered", gen |-> 0]})
        /\
        lostIds = ({})
        /\
        torn = ({})
        /\
        applyLog = (<<>>)
        /\
        streamUp = (TRUE)
        /\
        feBusy = (FALSE)
        /\
        pending = ({})
        /\
        delivered = ({})
        /\
        qPending = (<<>>)
        /\
        tearsLeft = (1)
        /\
        aggBusy = (FALSE)
        /\
        restartsLeft = (1)
        /\
        nextId = (0)
        /\
        emitted = ({})
        /\
        armed = (FALSE)
        /\
        admittedPairs = ({[key |-> 1, gen |-> 0]})
        /\
        nextMsg = (1)
        /\
        qSeq = (2)
        /\
        landLog = (<<[key |-> 1, gen |-> 0, seq |-> 1], [key |-> 1, gen |-> 0, seq |-> 2]>>)
        /\
        childBusy = (FALSE)
        /\
        consumedIds = ({})
        /\
        ackedIds = ({})
    )
----

_init ==
    /\ childBusy = _TETrace[1].childBusy
    /\ feBusy = _TETrace[1].feBusy
    /\ restartsLeft = _TETrace[1].restartsLeft
    /\ emitted = _TETrace[1].emitted
    /\ qSeq = _TETrace[1].qSeq
    /\ delivered = _TETrace[1].delivered
    /\ admittedPairs = _TETrace[1].admittedPairs
    /\ nextId = _TETrace[1].nextId
    /\ pending = _TETrace[1].pending
    /\ tearsLeft = _TETrace[1].tearsLeft
    /\ aggBusy = _TETrace[1].aggBusy
    /\ armed = _TETrace[1].armed
    /\ generation = _TETrace[1].generation
    /\ applyLog = _TETrace[1].applyLog
    /\ landLog = _TETrace[1].landLog
    /\ lostIds = _TETrace[1].lostIds
    /\ streamUp = _TETrace[1].streamUp
    /\ qPending = _TETrace[1].qPending
    /\ consumedIds = _TETrace[1].consumedIds
    /\ ackedIds = _TETrace[1].ackedIds
    /\ torn = _TETrace[1].torn
    /\ ledger = _TETrace[1].ledger
    /\ nextMsg = _TETrace[1].nextMsg
----

_next ==
    /\ \E i,j \in DOMAIN _TETrace:
        /\ \/ /\ j = i + 1
              /\ i = TLCGet("level")
        /\ childBusy  = _TETrace[i].childBusy
        /\ childBusy' = _TETrace[j].childBusy
        /\ feBusy  = _TETrace[i].feBusy
        /\ feBusy' = _TETrace[j].feBusy
        /\ restartsLeft  = _TETrace[i].restartsLeft
        /\ restartsLeft' = _TETrace[j].restartsLeft
        /\ emitted  = _TETrace[i].emitted
        /\ emitted' = _TETrace[j].emitted
        /\ qSeq  = _TETrace[i].qSeq
        /\ qSeq' = _TETrace[j].qSeq
        /\ delivered  = _TETrace[i].delivered
        /\ delivered' = _TETrace[j].delivered
        /\ admittedPairs  = _TETrace[i].admittedPairs
        /\ admittedPairs' = _TETrace[j].admittedPairs
        /\ nextId  = _TETrace[i].nextId
        /\ nextId' = _TETrace[j].nextId
        /\ pending  = _TETrace[i].pending
        /\ pending' = _TETrace[j].pending
        /\ tearsLeft  = _TETrace[i].tearsLeft
        /\ tearsLeft' = _TETrace[j].tearsLeft
        /\ aggBusy  = _TETrace[i].aggBusy
        /\ aggBusy' = _TETrace[j].aggBusy
        /\ armed  = _TETrace[i].armed
        /\ armed' = _TETrace[j].armed
        /\ generation  = _TETrace[i].generation
        /\ generation' = _TETrace[j].generation
        /\ applyLog  = _TETrace[i].applyLog
        /\ applyLog' = _TETrace[j].applyLog
        /\ landLog  = _TETrace[i].landLog
        /\ landLog' = _TETrace[j].landLog
        /\ lostIds  = _TETrace[i].lostIds
        /\ lostIds' = _TETrace[j].lostIds
        /\ streamUp  = _TETrace[i].streamUp
        /\ streamUp' = _TETrace[j].streamUp
        /\ qPending  = _TETrace[i].qPending
        /\ qPending' = _TETrace[j].qPending
        /\ consumedIds  = _TETrace[i].consumedIds
        /\ consumedIds' = _TETrace[j].consumedIds
        /\ ackedIds  = _TETrace[i].ackedIds
        /\ ackedIds' = _TETrace[j].ackedIds
        /\ torn  = _TETrace[i].torn
        /\ torn' = _TETrace[j].torn
        /\ ledger  = _TETrace[i].ledger
        /\ ledger' = _TETrace[j].ledger
        /\ nextMsg  = _TETrace[i].nextMsg
        /\ nextMsg' = _TETrace[j].nextMsg

\* Uncomment the ASSUME below to write the states of the error trace
\* to the given file in Json format. Note that you can pass any tuple
\* to `JsonSerialize`. For example, a sub-sequence of _TETrace.
    \* ASSUME
    \*     LET J == INSTANCE Json
    \*         IN J!JsonSerialize("SessionPropagation_TTrace_1798630088.json", _TETrace)

=============================================================================

 Note that you can extract this module `SessionPropagation_TEExpression`
  to a dedicated file to reuse `expression` (the module in the 
  dedicated `SessionPropagation_TEExpression.tla` file takes precedence 
  over the module `SessionPropagation_TEExpression` below).

---- MODULE SessionPropagation_TEExpression ----
EXTENDS Sequences, TLCExt, Toolbox, Naturals, TLC, SessionPropagation

expression == 
    [
        \* To hide variables of the `SessionPropagation` spec from the error trace,
        \* remove the variables below.  The trace will be written in the order
        \* of the fields of this record.
        childBusy |-> childBusy
        ,feBusy |-> feBusy
        ,restartsLeft |-> restartsLeft
        ,emitted |-> emitted
        ,qSeq |-> qSeq
        ,delivered |-> delivered
        ,admittedPairs |-> admittedPairs
        ,nextId |-> nextId
        ,pending |-> pending
        ,tearsLeft |-> tearsLeft
        ,aggBusy |-> aggBusy
        ,armed |-> armed
        ,generation |-> generation
        ,applyLog |-> applyLog
        ,landLog |-> landLog
        ,lostIds |-> lostIds
        ,streamUp |-> streamUp
        ,qPending |-> qPending
        ,consumedIds |-> consumedIds
        ,ackedIds |-> ackedIds
        ,torn |-> torn
        ,ledger |-> ledger
        ,nextMsg |-> nextMsg
        
        \* Put additional constant-, state-, and action-level expressions here:
        \* ,_stateNumber |-> _TEPosition
        \* ,_childBusyUnchanged |-> childBusy = childBusy'
        
        \* Format the `childBusy` variable as Json value.
        \* ,_childBusyJson |->
        \*     LET J == INSTANCE Json
        \*     IN J!ToJson(childBusy)
        
        \* Lastly, you may build expressions over arbitrary sets of states by
        \* leveraging the _TETrace operator.  For example, this is how to
        \* count the number of times a spec variable changed up to the current
        \* state in the trace.
        \* ,_childBusyModCount |->
        \*     LET F[s \in DOMAIN _TETrace] ==
        \*         IF s = 1 THEN 0
        \*         ELSE IF _TETrace[s].childBusy # _TETrace[s-1].childBusy
        \*             THEN 1 + F[s-1] ELSE F[s-1]
        \*     IN F[_TEPosition - 1]
    ]

=============================================================================



Parsing and semantic processing can take forever if the trace below is long.
 In this case, it is advised to uncomment the module below to deserialize the
 trace from a generated binary file.

\*
\*---- MODULE SessionPropagation_TETrace ----
\*EXTENDS IOUtils, TLC, SessionPropagation
\*
\*trace == IODeserialize("SessionPropagation_TTrace_1798630088.bin", TRUE)
\*
\*=============================================================================
\*

---- MODULE SessionPropagation_TETrace ----
EXTENDS TLC, SessionPropagation

trace == 
    <<
    ([generation |-> 0,ledger |-> {},lostIds |-> {},torn |-> {},applyLog |-> <<>>,streamUp |-> TRUE,feBusy |-> FALSE,pending |-> {},delivered |-> {},qPending |-> <<>>,tearsLeft |-> 1,aggBusy |-> FALSE,restartsLeft |-> 1,nextId |-> 0,emitted |-> {},armed |-> FALSE,admittedPairs |-> {},nextMsg |-> 0,qSeq |-> 0,landLog |-> <<>>,childBusy |-> FALSE,consumedIds |-> {},ackedIds |-> {}]),
    ([generation |-> 0,ledger |-> {},lostIds |-> {},torn |-> {},applyLog |-> <<>>,streamUp |-> TRUE,feBusy |-> FALSE,pending |-> {},delivered |-> {},qPending |-> <<>>,tearsLeft |-> 1,aggBusy |-> TRUE,restartsLeft |-> 1,nextId |-> 0,emitted |-> {},armed |-> FALSE,admittedPairs |-> {},nextMsg |-> 0,qSeq |-> 0,landLog |-> <<>>,childBusy |-> TRUE,consumedIds |-> {},ackedIds |-> {}]),
    ([generation |-> 0,ledger |-> {[key |-> 1, state |-> "queued", gen |-> 0]},lostIds |-> {},torn |-> {},applyLog |-> <<>>,streamUp |-> TRUE,feBusy |-> FALSE,pending |-> {},delivered |-> {},qPending |-> <<[key |-> 1, seq |-> 1]>>,tearsLeft |-> 1,aggBusy |-> TRUE,restartsLeft |-> 1,nextId |-> 0,emitted |-> {},armed |-> FALSE,admittedPairs |-> {[key |-> 1, gen |-> 0]},nextMsg |-> 1,qSeq |-> 1,landLog |-> <<>>,childBusy |-> TRUE,consumedIds |-> {},ackedIds |-> {}]),
    ([generation |-> 0,ledger |-> {[key |-> 1, state |-> "queued", gen |-> 0]},lostIds |-> {},torn |-> {},applyLog |-> <<>>,streamUp |-> TRUE,feBusy |-> FALSE,pending |-> {},delivered |-> {},qPending |-> <<[key |-> 1, seq |-> 1], [key |-> 1, seq |-> 2]>>,tearsLeft |-> 1,aggBusy |-> TRUE,restartsLeft |-> 1,nextId |-> 0,emitted |-> {},armed |-> FALSE,admittedPairs |-> {[key |-> 1, gen |-> 0]},nextMsg |-> 1,qSeq |-> 2,landLog |-> <<>>,childBusy |-> TRUE,consumedIds |-> {},ackedIds |-> {}]),
    ([generation |-> 0,ledger |-> {[key |-> 1, state |-> "delivered", gen |-> 0]},lostIds |-> {},torn |-> {},applyLog |-> <<>>,streamUp |-> TRUE,feBusy |-> FALSE,pending |-> {},delivered |-> {},qPending |-> <<>>,tearsLeft |-> 1,aggBusy |-> FALSE,restartsLeft |-> 1,nextId |-> 0,emitted |-> {},armed |-> FALSE,admittedPairs |-> {[key |-> 1, gen |-> 0]},nextMsg |-> 1,qSeq |-> 2,landLog |-> <<[key |-> 1, gen |-> 0, seq |-> 1], [key |-> 1, gen |-> 0, seq |-> 2]>>,childBusy |-> FALSE,consumedIds |-> {},ackedIds |-> {}])
    >>
----


=============================================================================

---- CONFIG SessionPropagation_TTrace_1798630088 ----
CONSTANTS
    KeyedDedupe = FALSE
    BumpResetsLedger = TRUE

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
\* Generated on Wed Dec 30 11:28:09 UTC 2026