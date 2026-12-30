---- MODULE TurnLifecycle_TTrace_1798630085 ----
EXTENDS Sequences, TLCExt, Toolbox, Naturals, TLC, TurnLifecycle

_expression ==
    LET TurnLifecycle_TEExpression == INSTANCE TurnLifecycle_TEExpression
    IN TurnLifecycle_TEExpression!expression
----

_trace ==
    LET TurnLifecycle_TETrace == INSTANCE TurnLifecycle_TETrace
    IN TurnLifecycle_TETrace!trace
----

_inv ==
    ~(
        TLCGet("level") = Len(_TETrace)
        /\
        registering = (FALSE)
        /\
        pending = (FALSE)
        /\
        killLive = (FALSE)
        /\
        hs = ("gen")
        /\
        resumes = (<<2, 0, 0>>)
        /\
        infraDue = (FALSE)
        /\
        seen = (99)
        /\
        durable = ("none")
        /\
        view = ([busy |-> TRUE, pending |-> TRUE, seq |-> 0, turn |-> 1])
        /\
        drops = (1)
        /\
        armStop = (0)
        /\
        infraFor = (0)
        /\
        stopReq = ([t |-> 0, s |-> 0])
        /\
        ticked = (FALSE)
        /\
        ansWait = (0)
        /\
        reg = (FALSE)
        /\
        genChanged = (FALSE)
        /\
        engagedAfter = (1)
        /\
        sysWrong = (TRUE)
        /\
        recTurn = (1)
        /\
        busy = (TRUE)
        /\
        seq = (2)
        /\
        outcome = (<<"interrupted_awaiting_input", "interrupted_awaiting_input", "none">>)
        /\
        prompts = (1)
        /\
        askOpen = (FALSE)
        /\
        rev = (9)
        /\
        answerDue = (FALSE)
        /\
        armSysTurn = (0)
        /\
        dupOutcome = (FALSE)
        /\
        restarts = (1)
        /\
        armSysRev = (99)
        /\
        armSys = (FALSE)
        /\
        inflight = (3)
        /\
        tailOpen = (FALSE)
        /\
        nextTurn = (3)
        /\
        asks = (1)
        /\
        parts = (FALSE)
        /\
        staleStop = (FALSE)
    )
----

_init ==
    /\ seq = _TETrace[1].seq
    /\ tailOpen = _TETrace[1].tailOpen
    /\ askOpen = _TETrace[1].askOpen
    /\ durable = _TETrace[1].durable
    /\ infraDue = _TETrace[1].infraDue
    /\ registering = _TETrace[1].registering
    /\ ticked = _TETrace[1].ticked
    /\ outcome = _TETrace[1].outcome
    /\ parts = _TETrace[1].parts
    /\ recTurn = _TETrace[1].recTurn
    /\ answerDue = _TETrace[1].answerDue
    /\ view = _TETrace[1].view
    /\ drops = _TETrace[1].drops
    /\ armSysTurn = _TETrace[1].armSysTurn
    /\ pending = _TETrace[1].pending
    /\ reg = _TETrace[1].reg
    /\ asks = _TETrace[1].asks
    /\ inflight = _TETrace[1].inflight
    /\ prompts = _TETrace[1].prompts
    /\ rev = _TETrace[1].rev
    /\ resumes = _TETrace[1].resumes
    /\ killLive = _TETrace[1].killLive
    /\ ansWait = _TETrace[1].ansWait
    /\ armSysRev = _TETrace[1].armSysRev
    /\ infraFor = _TETrace[1].infraFor
    /\ hs = _TETrace[1].hs
    /\ restarts = _TETrace[1].restarts
    /\ dupOutcome = _TETrace[1].dupOutcome
    /\ staleStop = _TETrace[1].staleStop
    /\ genChanged = _TETrace[1].genChanged
    /\ nextTurn = _TETrace[1].nextTurn
    /\ engagedAfter = _TETrace[1].engagedAfter
    /\ armStop = _TETrace[1].armStop
    /\ armSys = _TETrace[1].armSys
    /\ busy = _TETrace[1].busy
    /\ seen = _TETrace[1].seen
    /\ sysWrong = _TETrace[1].sysWrong
    /\ stopReq = _TETrace[1].stopReq
----

_next ==
    /\ \E i,j \in DOMAIN _TETrace:
        /\ \/ /\ j = i + 1
              /\ i = TLCGet("level")
        /\ seq  = _TETrace[i].seq
        /\ seq' = _TETrace[j].seq
        /\ tailOpen  = _TETrace[i].tailOpen
        /\ tailOpen' = _TETrace[j].tailOpen
        /\ askOpen  = _TETrace[i].askOpen
        /\ askOpen' = _TETrace[j].askOpen
        /\ durable  = _TETrace[i].durable
        /\ durable' = _TETrace[j].durable
        /\ infraDue  = _TETrace[i].infraDue
        /\ infraDue' = _TETrace[j].infraDue
        /\ registering  = _TETrace[i].registering
        /\ registering' = _TETrace[j].registering
        /\ ticked  = _TETrace[i].ticked
        /\ ticked' = _TETrace[j].ticked
        /\ outcome  = _TETrace[i].outcome
        /\ outcome' = _TETrace[j].outcome
        /\ parts  = _TETrace[i].parts
        /\ parts' = _TETrace[j].parts
        /\ recTurn  = _TETrace[i].recTurn
        /\ recTurn' = _TETrace[j].recTurn
        /\ answerDue  = _TETrace[i].answerDue
        /\ answerDue' = _TETrace[j].answerDue
        /\ view  = _TETrace[i].view
        /\ view' = _TETrace[j].view
        /\ drops  = _TETrace[i].drops
        /\ drops' = _TETrace[j].drops
        /\ armSysTurn  = _TETrace[i].armSysTurn
        /\ armSysTurn' = _TETrace[j].armSysTurn
        /\ pending  = _TETrace[i].pending
        /\ pending' = _TETrace[j].pending
        /\ reg  = _TETrace[i].reg
        /\ reg' = _TETrace[j].reg
        /\ asks  = _TETrace[i].asks
        /\ asks' = _TETrace[j].asks
        /\ inflight  = _TETrace[i].inflight
        /\ inflight' = _TETrace[j].inflight
        /\ prompts  = _TETrace[i].prompts
        /\ prompts' = _TETrace[j].prompts
        /\ rev  = _TETrace[i].rev
        /\ rev' = _TETrace[j].rev
        /\ resumes  = _TETrace[i].resumes
        /\ resumes' = _TETrace[j].resumes
        /\ killLive  = _TETrace[i].killLive
        /\ killLive' = _TETrace[j].killLive
        /\ ansWait  = _TETrace[i].ansWait
        /\ ansWait' = _TETrace[j].ansWait
        /\ armSysRev  = _TETrace[i].armSysRev
        /\ armSysRev' = _TETrace[j].armSysRev
        /\ infraFor  = _TETrace[i].infraFor
        /\ infraFor' = _TETrace[j].infraFor
        /\ hs  = _TETrace[i].hs
        /\ hs' = _TETrace[j].hs
        /\ restarts  = _TETrace[i].restarts
        /\ restarts' = _TETrace[j].restarts
        /\ dupOutcome  = _TETrace[i].dupOutcome
        /\ dupOutcome' = _TETrace[j].dupOutcome
        /\ staleStop  = _TETrace[i].staleStop
        /\ staleStop' = _TETrace[j].staleStop
        /\ genChanged  = _TETrace[i].genChanged
        /\ genChanged' = _TETrace[j].genChanged
        /\ nextTurn  = _TETrace[i].nextTurn
        /\ nextTurn' = _TETrace[j].nextTurn
        /\ engagedAfter  = _TETrace[i].engagedAfter
        /\ engagedAfter' = _TETrace[j].engagedAfter
        /\ armStop  = _TETrace[i].armStop
        /\ armStop' = _TETrace[j].armStop
        /\ armSys  = _TETrace[i].armSys
        /\ armSys' = _TETrace[j].armSys
        /\ busy  = _TETrace[i].busy
        /\ busy' = _TETrace[j].busy
        /\ seen  = _TETrace[i].seen
        /\ seen' = _TETrace[j].seen
        /\ sysWrong  = _TETrace[i].sysWrong
        /\ sysWrong' = _TETrace[j].sysWrong
        /\ stopReq  = _TETrace[i].stopReq
        /\ stopReq' = _TETrace[j].stopReq

\* Uncomment the ASSUME below to write the states of the error trace
\* to the given file in Json format. Note that you can pass any tuple
\* to `JsonSerialize`. For example, a sub-sequence of _TETrace.
    \* ASSUME
    \*     LET J == INSTANCE Json
    \*         IN J!JsonSerialize("TurnLifecycle_TTrace_1798630085.json", _TETrace)

=============================================================================

 Note that you can extract this module `TurnLifecycle_TEExpression`
  to a dedicated file to reuse `expression` (the module in the 
  dedicated `TurnLifecycle_TEExpression.tla` file takes precedence 
  over the module `TurnLifecycle_TEExpression` below).

---- MODULE TurnLifecycle_TEExpression ----
EXTENDS Sequences, TLCExt, Toolbox, Naturals, TLC, TurnLifecycle

expression == 
    [
        \* To hide variables of the `TurnLifecycle` spec from the error trace,
        \* remove the variables below.  The trace will be written in the order
        \* of the fields of this record.
        seq |-> seq
        ,tailOpen |-> tailOpen
        ,askOpen |-> askOpen
        ,durable |-> durable
        ,infraDue |-> infraDue
        ,registering |-> registering
        ,ticked |-> ticked
        ,outcome |-> outcome
        ,parts |-> parts
        ,recTurn |-> recTurn
        ,answerDue |-> answerDue
        ,view |-> view
        ,drops |-> drops
        ,armSysTurn |-> armSysTurn
        ,pending |-> pending
        ,reg |-> reg
        ,asks |-> asks
        ,inflight |-> inflight
        ,prompts |-> prompts
        ,rev |-> rev
        ,resumes |-> resumes
        ,killLive |-> killLive
        ,ansWait |-> ansWait
        ,armSysRev |-> armSysRev
        ,infraFor |-> infraFor
        ,hs |-> hs
        ,restarts |-> restarts
        ,dupOutcome |-> dupOutcome
        ,staleStop |-> staleStop
        ,genChanged |-> genChanged
        ,nextTurn |-> nextTurn
        ,engagedAfter |-> engagedAfter
        ,armStop |-> armStop
        ,armSys |-> armSys
        ,busy |-> busy
        ,seen |-> seen
        ,sysWrong |-> sysWrong
        ,stopReq |-> stopReq
        
        \* Put additional constant-, state-, and action-level expressions here:
        \* ,_stateNumber |-> _TEPosition
        \* ,_seqUnchanged |-> seq = seq'
        
        \* Format the `seq` variable as Json value.
        \* ,_seqJson |->
        \*     LET J == INSTANCE Json
        \*     IN J!ToJson(seq)
        
        \* Lastly, you may build expressions over arbitrary sets of states by
        \* leveraging the _TETrace operator.  For example, this is how to
        \* count the number of times a spec variable changed up to the current
        \* state in the trace.
        \* ,_seqModCount |->
        \*     LET F[s \in DOMAIN _TETrace] ==
        \*         IF s = 1 THEN 0
        \*         ELSE IF _TETrace[s].seq # _TETrace[s-1].seq
        \*             THEN 1 + F[s-1] ELSE F[s-1]
        \*     IN F[_TEPosition - 1]
    ]

=============================================================================



Parsing and semantic processing can take forever if the trace below is long.
 In this case, it is advised to uncomment the module below to deserialize the
 trace from a generated binary file.

\*
\*---- MODULE TurnLifecycle_TETrace ----
\*EXTENDS IOUtils, TLC, TurnLifecycle
\*
\*trace == IODeserialize("TurnLifecycle_TTrace_1798630085.bin", TRUE)
\*
\*=============================================================================
\*

---- MODULE TurnLifecycle_TETrace ----
EXTENDS TLC, TurnLifecycle

trace == 
    <<
    ([registering |-> FALSE,pending |-> FALSE,killLive |-> FALSE,hs |-> "idle",resumes |-> <<0, 0, 0>>,infraDue |-> FALSE,seen |-> 99,durable |-> "none",view |-> [busy |-> FALSE, pending |-> FALSE, seq |-> 0, turn |-> 0],drops |-> 0,armStop |-> 0,infraFor |-> 0,stopReq |-> [t |-> 0, s |-> 0],ticked |-> FALSE,ansWait |-> 0,reg |-> FALSE,genChanged |-> FALSE,engagedAfter |-> 0,sysWrong |-> FALSE,recTurn |-> 0,busy |-> FALSE,seq |-> 0,outcome |-> <<"none", "none", "none">>,prompts |-> 0,askOpen |-> FALSE,rev |-> 0,answerDue |-> FALSE,armSysTurn |-> 0,dupOutcome |-> FALSE,restarts |-> 0,armSysRev |-> 99,armSys |-> FALSE,inflight |-> 0,tailOpen |-> FALSE,nextTurn |-> 0,asks |-> 0,parts |-> FALSE,staleStop |-> FALSE]),
    ([registering |-> FALSE,pending |-> FALSE,killLive |-> FALSE,hs |-> "gen",resumes |-> <<0, 0, 0>>,infraDue |-> FALSE,seen |-> 99,durable |-> "none",view |-> [busy |-> FALSE, pending |-> FALSE, seq |-> 0, turn |-> 0],drops |-> 0,armStop |-> 0,infraFor |-> 0,stopReq |-> [t |-> 0, s |-> 0],ticked |-> FALSE,ansWait |-> 0,reg |-> FALSE,genChanged |-> FALSE,engagedAfter |-> 0,sysWrong |-> FALSE,recTurn |-> 0,busy |-> TRUE,seq |-> 0,outcome |-> <<"none", "none", "none">>,prompts |-> 1,askOpen |-> FALSE,rev |-> 1,answerDue |-> FALSE,armSysTurn |-> 0,dupOutcome |-> FALSE,restarts |-> 0,armSysRev |-> 99,armSys |-> FALSE,inflight |-> 1,tailOpen |-> FALSE,nextTurn |-> 1,asks |-> 0,parts |-> FALSE,staleStop |-> FALSE]),
    ([registering |-> TRUE,pending |-> FALSE,killLive |-> FALSE,hs |-> "ask",resumes |-> <<0, 0, 0>>,infraDue |-> FALSE,seen |-> 99,durable |-> "none",view |-> [busy |-> FALSE, pending |-> FALSE, seq |-> 0, turn |-> 0],drops |-> 0,armStop |-> 0,infraFor |-> 0,stopReq |-> [t |-> 0, s |-> 0],ticked |-> FALSE,ansWait |-> 0,reg |-> FALSE,genChanged |-> FALSE,engagedAfter |-> 0,sysWrong |-> FALSE,recTurn |-> 0,busy |-> TRUE,seq |-> 0,outcome |-> <<"none", "none", "none">>,prompts |-> 1,askOpen |-> FALSE,rev |-> 2,answerDue |-> FALSE,armSysTurn |-> 0,dupOutcome |-> FALSE,restarts |-> 0,armSysRev |-> 99,armSys |-> FALSE,inflight |-> 1,tailOpen |-> TRUE,nextTurn |-> 1,asks |-> 1,parts |-> FALSE,staleStop |-> FALSE]),
    ([registering |-> FALSE,pending |-> TRUE,killLive |-> FALSE,hs |-> "ask",resumes |-> <<0, 0, 0>>,infraDue |-> FALSE,seen |-> 99,durable |-> "live",view |-> [busy |-> FALSE, pending |-> FALSE, seq |-> 0, turn |-> 0],drops |-> 0,armStop |-> 0,infraFor |-> 0,stopReq |-> [t |-> 0, s |-> 0],ticked |-> FALSE,ansWait |-> 0,reg |-> TRUE,genChanged |-> FALSE,engagedAfter |-> 0,sysWrong |-> FALSE,recTurn |-> 0,busy |-> TRUE,seq |-> 0,outcome |-> <<"none", "none", "none">>,prompts |-> 1,askOpen |-> TRUE,rev |-> 3,answerDue |-> FALSE,armSysTurn |-> 0,dupOutcome |-> FALSE,restarts |-> 0,armSysRev |-> 99,armSys |-> FALSE,inflight |-> 1,tailOpen |-> TRUE,nextTurn |-> 1,asks |-> 1,parts |-> FALSE,staleStop |-> FALSE]),
    ([registering |-> FALSE,pending |-> TRUE,killLive |-> FALSE,hs |-> "ask",resumes |-> <<0, 0, 0>>,infraDue |-> FALSE,seen |-> 99,durable |-> "live",view |-> [busy |-> TRUE, pending |-> TRUE, seq |-> 0, turn |-> 1],drops |-> 0,armStop |-> 0,infraFor |-> 0,stopReq |-> [t |-> 0, s |-> 0],ticked |-> FALSE,ansWait |-> 0,reg |-> TRUE,genChanged |-> FALSE,engagedAfter |-> 0,sysWrong |-> FALSE,recTurn |-> 0,busy |-> TRUE,seq |-> 0,outcome |-> <<"none", "none", "none">>,prompts |-> 1,askOpen |-> TRUE,rev |-> 3,answerDue |-> FALSE,armSysTurn |-> 0,dupOutcome |-> FALSE,restarts |-> 0,armSysRev |-> 99,armSys |-> FALSE,inflight |-> 1,tailOpen |-> TRUE,nextTurn |-> 1,asks |-> 1,parts |-> FALSE,staleStop |-> FALSE]),
    ([registering |-> FALSE,pending |-> TRUE,killLive |-> FALSE,hs |-> "ask",resumes |-> <<0, 0, 0>>,infraDue |-> FALSE,seen |-> 99,durable |-> "live",view |-> [busy |-> TRUE, pending |-> TRUE, seq |-> 0, turn |-> 1],drops |-> 1,armStop |-> 0,infraFor |-> 0,stopReq |-> [t |-> 0, s |-> 0],ticked |-> FALSE,ansWait |-> 0,reg |-> FALSE,genChanged |-> FALSE,engagedAfter |-> 0,sysWrong |-> FALSE,recTurn |-> 0,busy |-> TRUE,seq |-> 0,outcome |-> <<"none", "none", "none">>,prompts |-> 1,askOpen |-> TRUE,rev |-> 3,answerDue |-> FALSE,armSysTurn |-> 0,dupOutcome |-> FALSE,restarts |-> 0,armSysRev |-> 99,armSys |-> FALSE,inflight |-> 1,tailOpen |-> TRUE,nextTurn |-> 1,asks |-> 1,parts |-> FALSE,staleStop |-> FALSE]),
    ([registering |-> FALSE,pending |-> TRUE,killLive |-> FALSE,hs |-> "ask",resumes |-> <<0, 0, 0>>,infraDue |-> FALSE,seen |-> 3,durable |-> "live",view |-> [busy |-> TRUE, pending |-> TRUE, seq |-> 0, turn |-> 1],drops |-> 1,armStop |-> 0,infraFor |-> 0,stopReq |-> [t |-> 0, s |-> 0],ticked |-> FALSE,ansWait |-> 0,reg |-> FALSE,genChanged |-> FALSE,engagedAfter |-> 0,sysWrong |-> FALSE,recTurn |-> 0,busy |-> TRUE,seq |-> 0,outcome |-> <<"none", "none", "none">>,prompts |-> 1,askOpen |-> TRUE,rev |-> 3,answerDue |-> FALSE,armSysTurn |-> 0,dupOutcome |-> FALSE,restarts |-> 0,armSysRev |-> 99,armSys |-> FALSE,inflight |-> 1,tailOpen |-> TRUE,nextTurn |-> 1,asks |-> 1,parts |-> FALSE,staleStop |-> FALSE]),
    ([registering |-> FALSE,pending |-> TRUE,killLive |-> FALSE,hs |-> "ask",resumes |-> <<0, 0, 0>>,infraDue |-> FALSE,seen |-> 3,durable |-> "live",view |-> [busy |-> TRUE, pending |-> TRUE, seq |-> 0, turn |-> 1],drops |-> 1,armStop |-> 0,infraFor |-> 0,stopReq |-> [t |-> 0, s |-> 0],ticked |-> TRUE,ansWait |-> 0,reg |-> FALSE,genChanged |-> FALSE,engagedAfter |-> 0,sysWrong |-> FALSE,recTurn |-> 0,busy |-> TRUE,seq |-> 0,outcome |-> <<"none", "none", "none">>,prompts |-> 1,askOpen |-> TRUE,rev |-> 3,answerDue |-> FALSE,armSysTurn |-> 0,dupOutcome |-> FALSE,restarts |-> 0,armSysRev |-> 99,armSys |-> FALSE,inflight |-> 1,tailOpen |-> TRUE,nextTurn |-> 1,asks |-> 1,parts |-> FALSE,staleStop |-> FALSE]),
    ([registering |-> FALSE,pending |-> TRUE,killLive |-> FALSE,hs |-> "ask",resumes |-> <<0, 0, 0>>,infraDue |-> FALSE,seen |-> 99,durable |-> "live",view |-> [busy |-> TRUE, pending |-> TRUE, seq |-> 0, turn |-> 1],drops |-> 1,armStop |-> 0,infraFor |-> 0,stopReq |-> [t |-> 0, s |-> 0],ticked |-> FALSE,ansWait |-> 0,reg |-> FALSE,genChanged |-> FALSE,engagedAfter |-> 0,sysWrong |-> FALSE,recTurn |-> 0,busy |-> TRUE,seq |-> 0,outcome |-> <<"none", "none", "none">>,prompts |-> 1,askOpen |-> TRUE,rev |-> 3,answerDue |-> FALSE,armSysTurn |-> 1,dupOutcome |-> FALSE,restarts |-> 0,armSysRev |-> 3,armSys |-> TRUE,inflight |-> 1,tailOpen |-> TRUE,nextTurn |-> 1,asks |-> 1,parts |-> FALSE,staleStop |-> FALSE]),
    ([registering |-> FALSE,pending |-> TRUE,killLive |-> FALSE,hs |-> "idle",resumes |-> <<0, 0, 0>>,infraDue |-> FALSE,seen |-> 99,durable |-> "live",view |-> [busy |-> TRUE, pending |-> TRUE, seq |-> 0, turn |-> 1],drops |-> 1,armStop |-> 0,infraFor |-> 0,stopReq |-> [t |-> 0, s |-> 0],ticked |-> FALSE,ansWait |-> 0,reg |-> FALSE,genChanged |-> TRUE,engagedAfter |-> 0,sysWrong |-> FALSE,recTurn |-> 0,busy |-> TRUE,seq |-> 0,outcome |-> <<"none", "none", "none">>,prompts |-> 1,askOpen |-> TRUE,rev |-> 3,answerDue |-> FALSE,armSysTurn |-> 1,dupOutcome |-> FALSE,restarts |-> 1,armSysRev |-> 3,armSys |-> TRUE,inflight |-> 1,tailOpen |-> TRUE,nextTurn |-> 1,asks |-> 1,parts |-> FALSE,staleStop |-> FALSE]),
    ([registering |-> FALSE,pending |-> TRUE,killLive |-> FALSE,hs |-> "idle",resumes |-> <<0, 0, 0>>,infraDue |-> FALSE,seen |-> 99,durable |-> "recovered",view |-> [busy |-> TRUE, pending |-> TRUE, seq |-> 0, turn |-> 1],drops |-> 1,armStop |-> 0,infraFor |-> 0,stopReq |-> [t |-> 0, s |-> 0],ticked |-> FALSE,ansWait |-> 0,reg |-> FALSE,genChanged |-> FALSE,engagedAfter |-> 0,sysWrong |-> FALSE,recTurn |-> 1,busy |-> FALSE,seq |-> 1,outcome |-> <<"interrupted_awaiting_input", "none", "none">>,prompts |-> 1,askOpen |-> TRUE,rev |-> 4,answerDue |-> FALSE,armSysTurn |-> 1,dupOutcome |-> FALSE,restarts |-> 1,armSysRev |-> 3,armSys |-> TRUE,inflight |-> 0,tailOpen |-> FALSE,nextTurn |-> 1,asks |-> 1,parts |-> FALSE,staleStop |-> FALSE]),
    ([registering |-> FALSE,pending |-> FALSE,killLive |-> FALSE,hs |-> "idle",resumes |-> <<0, 0, 0>>,infraDue |-> FALSE,seen |-> 99,durable |-> "answered",view |-> [busy |-> TRUE, pending |-> TRUE, seq |-> 0, turn |-> 1],drops |-> 1,armStop |-> 0,infraFor |-> 0,stopReq |-> [t |-> 0, s |-> 0],ticked |-> FALSE,ansWait |-> 1,reg |-> FALSE,genChanged |-> FALSE,engagedAfter |-> 1,sysWrong |-> FALSE,recTurn |-> 1,busy |-> FALSE,seq |-> 1,outcome |-> <<"interrupted_awaiting_input", "none", "none">>,prompts |-> 1,askOpen |-> FALSE,rev |-> 5,answerDue |-> FALSE,armSysTurn |-> 1,dupOutcome |-> FALSE,restarts |-> 1,armSysRev |-> 3,armSys |-> TRUE,inflight |-> 0,tailOpen |-> FALSE,nextTurn |-> 1,asks |-> 1,parts |-> FALSE,staleStop |-> FALSE]),
    ([registering |-> FALSE,pending |-> FALSE,killLive |-> FALSE,hs |-> "gen",resumes |-> <<1, 0, 0>>,infraDue |-> FALSE,seen |-> 99,durable |-> "none",view |-> [busy |-> TRUE, pending |-> TRUE, seq |-> 0, turn |-> 1],drops |-> 1,armStop |-> 0,infraFor |-> 0,stopReq |-> [t |-> 0, s |-> 0],ticked |-> FALSE,ansWait |-> 0,reg |-> FALSE,genChanged |-> FALSE,engagedAfter |-> 1,sysWrong |-> FALSE,recTurn |-> 1,busy |-> TRUE,seq |-> 1,outcome |-> <<"interrupted_awaiting_input", "none", "none">>,prompts |-> 1,askOpen |-> FALSE,rev |-> 6,answerDue |-> FALSE,armSysTurn |-> 1,dupOutcome |-> FALSE,restarts |-> 1,armSysRev |-> 3,armSys |-> TRUE,inflight |-> 2,tailOpen |-> FALSE,nextTurn |-> 2,asks |-> 1,parts |-> FALSE,staleStop |-> FALSE]),
    ([registering |-> FALSE,pending |-> TRUE,killLive |-> FALSE,hs |-> "idle",resumes |-> <<1, 0, 0>>,infraDue |-> FALSE,seen |-> 99,durable |-> "recovered",view |-> [busy |-> TRUE, pending |-> TRUE, seq |-> 0, turn |-> 1],drops |-> 1,armStop |-> 0,infraFor |-> 0,stopReq |-> [t |-> 0, s |-> 0],ticked |-> FALSE,ansWait |-> 0,reg |-> FALSE,genChanged |-> FALSE,engagedAfter |-> 1,sysWrong |-> TRUE,recTurn |-> 1,busy |-> FALSE,seq |-> 2,outcome |-> <<"interrupted_awaiting_input", "interrupted_awaiting_input", "none">>,prompts |-> 1,askOpen |-> TRUE,rev |-> 7,answerDue |-> FALSE,armSysTurn |-> 0,dupOutcome |-> FALSE,restarts |-> 1,armSysRev |-> 99,armSys |-> FALSE,inflight |-> 0,tailOpen |-> FALSE,nextTurn |-> 2,asks |-> 1,parts |-> FALSE,staleStop |-> FALSE]),
    ([registering |-> FALSE,pending |-> FALSE,killLive |-> FALSE,hs |-> "idle",resumes |-> <<1, 0, 0>>,infraDue |-> FALSE,seen |-> 99,durable |-> "answered",view |-> [busy |-> TRUE, pending |-> TRUE, seq |-> 0, turn |-> 1],drops |-> 1,armStop |-> 0,infraFor |-> 0,stopReq |-> [t |-> 0, s |-> 0],ticked |-> FALSE,ansWait |-> 1,reg |-> FALSE,genChanged |-> FALSE,engagedAfter |-> 1,sysWrong |-> TRUE,recTurn |-> 1,busy |-> FALSE,seq |-> 2,outcome |-> <<"interrupted_awaiting_input", "interrupted_awaiting_input", "none">>,prompts |-> 1,askOpen |-> FALSE,rev |-> 8,answerDue |-> FALSE,armSysTurn |-> 0,dupOutcome |-> FALSE,restarts |-> 1,armSysRev |-> 99,armSys |-> FALSE,inflight |-> 0,tailOpen |-> FALSE,nextTurn |-> 2,asks |-> 1,parts |-> FALSE,staleStop |-> FALSE]),
    ([registering |-> FALSE,pending |-> FALSE,killLive |-> FALSE,hs |-> "gen",resumes |-> <<2, 0, 0>>,infraDue |-> FALSE,seen |-> 99,durable |-> "none",view |-> [busy |-> TRUE, pending |-> TRUE, seq |-> 0, turn |-> 1],drops |-> 1,armStop |-> 0,infraFor |-> 0,stopReq |-> [t |-> 0, s |-> 0],ticked |-> FALSE,ansWait |-> 0,reg |-> FALSE,genChanged |-> FALSE,engagedAfter |-> 1,sysWrong |-> TRUE,recTurn |-> 1,busy |-> TRUE,seq |-> 2,outcome |-> <<"interrupted_awaiting_input", "interrupted_awaiting_input", "none">>,prompts |-> 1,askOpen |-> FALSE,rev |-> 9,answerDue |-> FALSE,armSysTurn |-> 0,dupOutcome |-> FALSE,restarts |-> 1,armSysRev |-> 99,armSys |-> FALSE,inflight |-> 3,tailOpen |-> FALSE,nextTurn |-> 3,asks |-> 1,parts |-> FALSE,staleStop |-> FALSE])
    >>
----


=============================================================================

---- CONFIG TurnLifecycle_TTrace_1798630085 ----
CONSTANTS
    Variant = "amended"
    MaxPrompts = 2
    MaxTurns = 3
    MaxAsks = 1
    MaxRestarts = 2
    MaxDrops = 1
    Atomic = FALSE
    AdmissionLock = FALSE
    Identity = "turn_seq"
    QueueNoIdle = TRUE
    RestartSignal = "boot_id"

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
\* Generated on Wed Dec 30 11:28:08 UTC 2026