---- MODULE WorkspaceOrchestrator_TTrace_1798603020 ----
EXTENDS Sequences, TLCExt, Toolbox, WorkspaceOrchestrator_TEConstants, Naturals, TLC, WorkspaceOrchestrator

_expression ==
    LET WorkspaceOrchestrator_TEExpression == INSTANCE WorkspaceOrchestrator_TEExpression
    IN WorkspaceOrchestrator_TEExpression!expression
----

_trace ==
    LET WorkspaceOrchestrator_TETrace == INSTANCE WorkspaceOrchestrator_TETrace
    IN WorkspaceOrchestrator_TETrace!trace
----

_prop ==
    ~<>[](
        harnessHas = ((u1 :> TRUE @@ b1 :> FALSE @@ p1 :> FALSE @@ p2 :> FALSE @@ p3 :> FALSE))
        /\
        archived = ((u1 :> FALSE @@ b1 :> FALSE @@ p1 :> FALSE @@ p2 :> FALSE @@ p3 :> FALSE))
        /\
        freshNext = ("nos")
        /\
        env = (2)
        /\
        probe = ("unknown")
        /\
        ptr = ("pending")
        /\
        status = ((u1 :> "gone" @@ b1 :> "none" @@ p1 :> "none" @@ p2 :> "gone" @@ p3 :> "none"))
    )
----

_init ==
    /\ harnessHas = _TETrace[1].harnessHas
    /\ probe = _TETrace[1].probe
    /\ env = _TETrace[1].env
    /\ ptr = _TETrace[1].ptr
    /\ status = _TETrace[1].status
    /\ freshNext = _TETrace[1].freshNext
    /\ archived = _TETrace[1].archived
----

_next ==
    /\ \E i,j \in DOMAIN _TETrace:
        /\ \/ /\ j = i + 1
              /\ i = TLCGet("level")
        /\ harnessHas  = _TETrace[i].harnessHas
        /\ harnessHas' = _TETrace[j].harnessHas
        /\ probe  = _TETrace[i].probe
        /\ probe' = _TETrace[j].probe
        /\ env  = _TETrace[i].env
        /\ env' = _TETrace[j].env
        /\ ptr  = _TETrace[i].ptr
        /\ ptr' = _TETrace[j].ptr
        /\ status  = _TETrace[i].status
        /\ status' = _TETrace[j].status
        /\ freshNext  = _TETrace[i].freshNext
        /\ freshNext' = _TETrace[j].freshNext
        /\ archived  = _TETrace[i].archived
        /\ archived' = _TETrace[j].archived

\* Uncomment the ASSUME below to write the states of the error trace
\* to the given file in Json format. Note that you can pass any tuple
\* to `JsonSerialize`. For example, a sub-sequence of _TETrace.
    \* ASSUME
    \*     LET J == INSTANCE Json
    \*         IN J!JsonSerialize("WorkspaceOrchestrator_TTrace_1798603020.json", _TETrace)

=============================================================================

 Note that you can extract this module `WorkspaceOrchestrator_TEExpression`
  to a dedicated file to reuse `expression` (the module in the 
  dedicated `WorkspaceOrchestrator_TEExpression.tla` file takes precedence 
  over the module `WorkspaceOrchestrator_TEExpression` below).

---- MODULE WorkspaceOrchestrator_TEExpression ----
EXTENDS Sequences, TLCExt, Toolbox, WorkspaceOrchestrator_TEConstants, Naturals, TLC, WorkspaceOrchestrator

expression == 
    [
        \* To hide variables of the `WorkspaceOrchestrator` spec from the error trace,
        \* remove the variables below.  The trace will be written in the order
        \* of the fields of this record.
        harnessHas |-> harnessHas
        ,probe |-> probe
        ,env |-> env
        ,ptr |-> ptr
        ,status |-> status
        ,freshNext |-> freshNext
        ,archived |-> archived
        
        \* Put additional constant-, state-, and action-level expressions here:
        \* ,_stateNumber |-> _TEPosition
        \* ,_harnessHasUnchanged |-> harnessHas = harnessHas'
        
        \* Format the `harnessHas` variable as Json value.
        \* ,_harnessHasJson |->
        \*     LET J == INSTANCE Json
        \*     IN J!ToJson(harnessHas)
        
        \* Lastly, you may build expressions over arbitrary sets of states by
        \* leveraging the _TETrace operator.  For example, this is how to
        \* count the number of times a spec variable changed up to the current
        \* state in the trace.
        \* ,_harnessHasModCount |->
        \*     LET F[s \in DOMAIN _TETrace] ==
        \*         IF s = 1 THEN 0
        \*         ELSE IF _TETrace[s].harnessHas # _TETrace[s-1].harnessHas
        \*             THEN 1 + F[s-1] ELSE F[s-1]
        \*     IN F[_TEPosition - 1]
    ]

=============================================================================



Parsing and semantic processing can take forever if the trace below is long.
 In this case, it is advised to uncomment the module below to deserialize the
 trace from a generated binary file.

\*
\*---- MODULE WorkspaceOrchestrator_TETrace ----
\*EXTENDS IOUtils, WorkspaceOrchestrator_TEConstants, TLC, WorkspaceOrchestrator
\*
\*trace == IODeserialize("WorkspaceOrchestrator_TTrace_1798603020.bin", TRUE)
\*
\*=============================================================================
\*

---- MODULE WorkspaceOrchestrator_TETrace ----
EXTENDS WorkspaceOrchestrator_TEConstants, TLC, WorkspaceOrchestrator

trace == 
    <<
    ([harnessHas |-> (u1 :> TRUE @@ b1 :> FALSE @@ p1 :> FALSE @@ p2 :> FALSE @@ p3 :> FALSE),archived |-> (u1 :> FALSE @@ b1 :> FALSE @@ p1 :> FALSE @@ p2 :> FALSE @@ p3 :> FALSE),freshNext |-> "nos",env |-> 0,probe |-> "unknown",ptr |-> "none",status |-> (u1 :> "live" @@ b1 :> "none" @@ p1 :> "none" @@ p2 :> "none" @@ p3 :> "none")]),
    ([harnessHas |-> (u1 :> TRUE @@ b1 :> FALSE @@ p1 :> FALSE @@ p2 :> FALSE @@ p3 :> FALSE),archived |-> (u1 :> FALSE @@ b1 :> FALSE @@ p1 :> FALSE @@ p2 :> FALSE @@ p3 :> FALSE),freshNext |-> "nos",env |-> 0,probe |-> "unknown",ptr |-> u1,status |-> (u1 :> "live" @@ b1 :> "none" @@ p1 :> "none" @@ p2 :> "none" @@ p3 :> "none")]),
    ([harnessHas |-> (u1 :> TRUE @@ b1 :> FALSE @@ p1 :> FALSE @@ p2 :> TRUE @@ p3 :> FALSE),archived |-> (u1 :> FALSE @@ b1 :> FALSE @@ p1 :> FALSE @@ p2 :> FALSE @@ p3 :> FALSE),freshNext |-> "nos",env |-> 1,probe |-> "unknown",ptr |-> p2,status |-> (u1 :> "gone" @@ b1 :> "none" @@ p1 :> "none" @@ p2 :> "live" @@ p3 :> "none")]),
    ([harnessHas |-> (u1 :> TRUE @@ b1 :> FALSE @@ p1 :> FALSE @@ p2 :> FALSE @@ p3 :> FALSE),archived |-> (u1 :> FALSE @@ b1 :> FALSE @@ p1 :> FALSE @@ p2 :> FALSE @@ p3 :> FALSE),freshNext |-> "nos",env |-> 2,probe |-> "unknown",ptr |-> p2,status |-> (u1 :> "gone" @@ b1 :> "none" @@ p1 :> "none" @@ p2 :> "live" @@ p3 :> "none")]),
    ([harnessHas |-> (u1 :> TRUE @@ b1 :> FALSE @@ p1 :> FALSE @@ p2 :> FALSE @@ p3 :> FALSE),archived |-> (u1 :> FALSE @@ b1 :> FALSE @@ p1 :> FALSE @@ p2 :> FALSE @@ p3 :> FALSE),freshNext |-> "nos",env |-> 2,probe |-> "gone",ptr |-> p2,status |-> (u1 :> "gone" @@ b1 :> "none" @@ p1 :> "none" @@ p2 :> "live" @@ p3 :> "none")]),
    ([harnessHas |-> (u1 :> TRUE @@ b1 :> FALSE @@ p1 :> FALSE @@ p2 :> FALSE @@ p3 :> FALSE),archived |-> (u1 :> FALSE @@ b1 :> FALSE @@ p1 :> FALSE @@ p2 :> FALSE @@ p3 :> FALSE),freshNext |-> "nos",env |-> 2,probe |-> "unknown",ptr |-> "pending",status |-> (u1 :> "gone" @@ b1 :> "none" @@ p1 :> "none" @@ p2 :> "live" @@ p3 :> "none")]),
    ([harnessHas |-> (u1 :> TRUE @@ b1 :> FALSE @@ p1 :> FALSE @@ p2 :> FALSE @@ p3 :> FALSE),archived |-> (u1 :> FALSE @@ b1 :> FALSE @@ p1 :> FALSE @@ p2 :> FALSE @@ p3 :> FALSE),freshNext |-> "nos",env |-> 2,probe |-> "unknown",ptr |-> "pending",status |-> (u1 :> "gone" @@ b1 :> "none" @@ p1 :> "none" @@ p2 :> "gone" @@ p3 :> "none")])
    >>
----


=============================================================================

---- MODULE WorkspaceOrchestrator_TEConstants ----
EXTENDS WorkspaceOrchestrator

CONSTANTS u1, b1, p1, p2, p3

=============================================================================

---- CONFIG WorkspaceOrchestrator_TTrace_1798603020 ----
CONSTANTS
    UserIds = { u1 , b1 }
    ProvIds = { p1 , p2 , p3 }
    BoardIds = { b1 }
    MaxEnv = 2
    DeleteGuard = TRUE
    FreshOrdered = TRUE
    CleanupGuard = TRUE
    EligibleGuard = TRUE
    HealOnlyGone = TRUE
    ProvisionFair = FALSE
    u1 = u1
    p1 = p1
    p3 = p3
    b1 = b1
    p2 = p2

PROPERTY
    _prop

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
\* Generated on Wed Dec 30 03:57:01 UTC 2026