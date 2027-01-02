---------------------------- MODULE TriggerFiring ----------------------------
(***************************************************************************)
(* Cron trigger firing and the workflow-run status machine (coverage audit *)
(* 01-matrix.md §7.2 M5, story S11 / gap 10).                               *)
(*                                                                          *)
(* Code:                                                                    *)
(*   pkg/workflows/store.go ClaimDueCronTriggers  -- FOR UPDATE SKIP LOCKED *)
(*     claim + next_fire_at advance + the L3 unfired-tick account, one tx   *)
(*   api/internal/workflows/engine.go Scheduler.tick / fireTrigger /        *)
(*     fireWorkflowTarget                -- the fire after the claim commit *)
(*   pkg/workflows/store.go CreateWorkflowRunWithFire -- fire row + run row *)
(*     in one tx, behind the single-in-flight partial unique index          *)
(*   pkg/workflows/store.go ClaimQueuedRuns       -- SKIP LOCKED run claim  *)
(*   api/internal/workflows/engine.go executeRun  -- the #1834 disabled-    *)
(*     trigger gate, the node loop, the terminal writes, failRun's breaker  *)
(*   api/internal/handlers/workflows.go CancelRun -- the cancel API         *)
(*                                                                          *)
(* Every API replica runs both a Scheduler and a Reconciler (no leader      *)
(* election). Time is a slot counter: slot s is due once now >= s. A        *)
(* replica crash drops its in-memory state (an open claim tx rolls back);   *)
(* the pod restarts at once.                                                *)
(*                                                                          *)
(* Defences, one constant each (the NEG_*.cfg configs switch ONE off):      *)
(*   RowLock         the claim's SELECT ... FOR UPDATE SKIP LOCKED          *)
(*   RunGuard        terminal run statuses are absorbing: every status      *)
(*                   write is UPDATE ... WHERE status NOT IN terminal       *)
(*                   (audit L1, #2587)                                      *)
(*   DisableGate     executeRun cancels a run whose trigger is disabled     *)
(*                   before it executes (#1834)                             *)
(*   AccountUnfired  the claim logs a skipped row for a previous tick that  *)
(*                   recorded no fire (audit L3, #2591)                     *)
(*   SweepOn         the stale-run sweep fails a running run orphaned by a  *)
(*                   dead replica (audit L4, #2590)                         *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets

CONSTANTS Replicas,      \* API replicas (each runs a Scheduler + Reconciler)
          NSlots,        \* cron slots in the bound
          Threshold,     \* the trigger's auto_disable_after
          MaxCrashes,    \* replica crashes in the bound
          RowLock, RunGuard, DisableGate, AccountUnfired, SweepOn

ASSUME NSlots \in Nat \ {0} /\ Threshold \in Nat \ {0} /\ MaxCrashes \in Nat
ASSUME RowLock \in BOOLEAN /\ RunGuard \in BOOLEAN
ASSUME DisableGate \in BOOLEAN /\ AccountUnfired \in BOOLEAN /\ SweepOn \in BOOLEAN

Slots    == 1..NSlots
MaxRuns  == NSlots * Cardinality(Replicas)
RunIds   == 1..MaxRuns
None     == "none"
Terminal == {"succeeded", "failed", "canceled"}
InFlight == {"queued", "running"}
RunSts   == {"none"} \cup InFlight \cup Terminal
\* The executor's in-memory view of a run it claimed.
ExSts    == {"none", "gate", "exec"}
SchPcs   == {"idle", "inTx", "claimed"}
Acct     == {"fired", "skipped"}   \* trigger_fires statuses for a tick

VARIABLES now,        \* the clock: slots 1..now are due
          next,       \* the trigger row's next_fire_at (a slot)
          lastFired,  \* the trigger row's last_fired_at (0 = never)
          enabled,    \* the trigger row's enabled flag
          failures,   \* consecutive_failures
          lock,       \* the trigger row lock (claim tx), or None
          sch,        \* replica -> [pc, slot, late]: its Scheduler
          st,         \* run id -> workflow_runs.status ("none" = no row)
          runSlot,    \* run id -> the tick that minted it
          owner,      \* run id -> the replica whose Reconciler claimed it
          ex,         \* run id -> the owner's in-memory executor state
          cancelReq,  \* run id -> a cancel API call between read and write
          nRuns,      \* runs minted so far
          acct,       \* slot -> trigger_fires statuses recorded for that tick
          claimed,    \* ghost: ticks a claim committed
          minted,     \* ghost: slot -> runs minted for that tick
          execOff,    \* ghost: a run started its nodes while disabled
          crashes

vars == <<now, next, lastFired, enabled, failures, lock, sch, st, runSlot,
          owner, ex, cancelReq, nRuns, acct, claimed, minted, execOff, crashes>>

SchIdle == [pc |-> "idle", slot |-> 0, late |-> FALSE]

TypeOK ==
  /\ now \in 0..NSlots /\ next \in 1..(NSlots + 1) /\ lastFired \in 0..NSlots
  /\ enabled \in BOOLEAN /\ failures \in 0..MaxRuns
  /\ lock \in Replicas \cup {None}
  /\ \A r \in Replicas : sch[r].pc \in SchPcs /\ sch[r].slot \in 0..NSlots /\ sch[r].late \in BOOLEAN
  /\ st \in [RunIds -> RunSts] /\ runSlot \in [RunIds -> 0..NSlots]
  /\ owner \in [RunIds -> Replicas \cup {None}] /\ ex \in [RunIds -> ExSts]
  /\ cancelReq \in [RunIds -> BOOLEAN] /\ nRuns \in 0..MaxRuns
  /\ acct \in [Slots -> SUBSET Acct] /\ claimed \subseteq Slots
  /\ minted \in [Slots -> 0..MaxRuns] /\ execOff \in BOOLEAN
  /\ crashes \in 0..MaxCrashes

Init ==
  /\ now = 0 /\ next = 1 /\ lastFired = 0
  /\ enabled = TRUE /\ failures = 0 /\ lock = None
  /\ sch = [r \in Replicas |-> SchIdle]
  /\ st = [i \in RunIds |-> "none"] /\ runSlot = [i \in RunIds |-> 0]
  /\ owner = [i \in RunIds |-> None] /\ ex = [i \in RunIds |-> "none"]
  /\ cancelReq = [i \in RunIds |-> FALSE] /\ nRuns = 0
  /\ acct = [s \in Slots |-> {}] /\ claimed = {}
  /\ minted = [s \in Slots |-> 0] /\ execOff = FALSE /\ crashes = 0

\* A status write: guarded (RunGuard) it is a no-op on a terminal row.
Write(i, s) == IF RunGuard /\ st[i] \in Terminal THEN st ELSE [st EXCEPT ![i] = s]

\* A trigger-row UPDATE (the breaker, the owner) waits for the claim tx's
\* row lock; without the lock there is nothing to wait for.
RowFree == ~RowLock \/ lock = None

---------------------------------------------------------------------------
(* Environment.                                                            *)

Tick ==
  /\ now < NSlots
  /\ now' = now + 1
  /\ UNCHANGED <<next, lastFired, enabled, failures, lock, sch, st, runSlot,
                 owner, ex, cancelReq, nRuns, acct, claimed, minted, execOff, crashes>>

\* The owner disables the trigger (PATCH enabled=false).
OwnerDisable ==
  /\ enabled /\ RowFree
  /\ enabled' = FALSE
  /\ UNCHANGED <<now, next, lastFired, failures, lock, sch, st, runSlot,
                 owner, ex, cancelReq, nRuns, acct, claimed, minted, execOff, crashes>>

\* A replica dies: an open claim tx rolls back (the row lock is released),
\* a committed-but-unfired claim is lost (L3), and every run its Reconciler
\* was executing is orphaned in 'running' (L4).
Crash(r) ==
  /\ crashes < MaxCrashes
  /\ crashes' = crashes + 1
  /\ sch' = [sch EXCEPT ![r] = SchIdle]
  /\ lock' = IF lock = r THEN None ELSE lock
  /\ ex' = [i \in RunIds |-> IF owner[i] = r THEN "none" ELSE ex[i]]
  /\ UNCHANGED <<now, next, lastFired, enabled, failures, st, runSlot,
                 owner, cancelReq, nRuns, acct, claimed, minted, execOff>>

---------------------------------------------------------------------------
(* Scheduler: ClaimDueCronTriggers, then fireTrigger.                      *)

\* The claim tx's SELECT: enabled, due, and (RowLock) not locked by a
\* sibling -- SKIP LOCKED skips it rather than blocking. Without the row
\* lock two replicas can both read the same next_fire_at. `late` is
\* fireTrigger's missed-tick check (more than one interval behind).
ClaimBegin(r) ==
  /\ sch[r].pc = "idle"
  /\ enabled /\ next <= now
  /\ RowLock => lock = None
  /\ lock' = IF RowLock THEN r ELSE lock
  /\ sch' = [sch EXCEPT ![r] = [pc |-> "inTx", slot |-> next, late |-> next < now]]
  /\ UNCHANGED <<now, next, lastFired, enabled, failures, st, runSlot,
                 owner, ex, cancelReq, nRuns, acct, claimed, minted, execOff, crashes>>

\* The claim tx commits: (AccountUnfired) a skipped tick_not_fired row for
\* the previous tick if it recorded no fire, then last_fired_at / next_fire_at
\* advance past now. The fire happens after this commit, outside the tx.
ClaimCommit(r) ==
  /\ sch[r].pc = "inTx"
  /\ acct' = IF AccountUnfired /\ lastFired # 0 /\ acct[lastFired] = {}
               THEN [acct EXCEPT ![lastFired] = {"skipped"}]
               ELSE acct
  /\ lastFired' = sch[r].slot
  /\ next' = now + 1
  /\ claimed' = claimed \cup {sch[r].slot}
  /\ lock' = IF lock = r THEN None ELSE lock
  /\ sch' = [sch EXCEPT ![r].pc = "claimed"]
  /\ UNCHANGED <<now, enabled, failures, st, runSlot, owner, ex, cancelReq,
                 nRuns, minted, execOff, crashes>>

\* fireTrigger / fireWorkflowTarget. A late tick logs skipped; a run already
\* in flight makes CreateWorkflowRunWithFire hit the single-in-flight index,
\* and the tx rolls back to a skipped already_running row; otherwise the
\* fire row and the queued run commit together (one tx).
Fire(r) ==
  /\ sch[r].pc = "claimed"
  /\ LET s == sch[r].slot
         i == nRuns + 1
     IN IF sch[r].late \/ \E j \in RunIds : st[j] \in InFlight
          THEN /\ acct' = [acct EXCEPT ![s] = @ \cup {"skipped"}]
               /\ UNCHANGED <<st, runSlot, nRuns, minted>>
          ELSE /\ acct' = [acct EXCEPT ![s] = @ \cup {"fired"}]
               /\ st' = [st EXCEPT ![i] = "queued"]
               /\ runSlot' = [runSlot EXCEPT ![i] = s]
               /\ nRuns' = i
               /\ minted' = [minted EXCEPT ![s] = @ + 1]
  /\ sch' = [sch EXCEPT ![r] = SchIdle]
  /\ UNCHANGED <<now, next, lastFired, enabled, failures, lock, owner, ex,
                 cancelReq, claimed, execOff, crashes>>

---------------------------------------------------------------------------
(* Reconciler: ClaimQueuedRuns, then executeRun.                           *)

\* UPDATE ... WHERE status = 'queued' ... FOR UPDATE SKIP LOCKED: one
\* replica wins the row.
ClaimRun(r, i) ==
  /\ st[i] = "queued"
  /\ st' = [st EXCEPT ![i] = "running"]
  /\ owner' = [owner EXCEPT ![i] = r]
  /\ ex' = [ex EXCEPT ![i] = "gate"]
  /\ UNCHANGED <<now, next, lastFired, enabled, failures, lock, sch, runSlot,
                 cancelReq, nRuns, acct, claimed, minted, execOff, crashes>>

\* executeRun's #1834 leg: GetTriggerByID, then a CONFIRMED disabled trigger
\* cancels the run before workspace activation. A disable after this read
\* does not stop a run that is already executing (by design).
Gate(i) ==
  /\ ex[i] = "gate"
  /\ IF DisableGate /\ ~enabled
       THEN /\ st' = Write(i, "canceled")
            /\ ex' = [ex EXCEPT ![i] = "none"]
            /\ UNCHANGED execOff
       ELSE /\ ex' = [ex EXCEPT ![i] = "exec"]
            /\ execOff' = (execOff \/ ~enabled)
            /\ UNCHANGED st
  /\ UNCHANGED <<now, next, lastFired, enabled, failures, lock, sch, runSlot,
                 owner, cancelReq, nRuns, acct, claimed, minted, crashes>>

\* The last node returns and the run is marked succeeded; the success leg
\* resets consecutive_failures. Guarded, a run canceled during the node
\* stays canceled and the late outcome's side effects are skipped (#2587).
Succeed(i) ==
  /\ ex[i] = "exec"
  /\ ex' = [ex EXCEPT ![i] = "none"]
  /\ st' = Write(i, "succeeded")
  /\ failures' = IF st'[i] = "succeeded" THEN 0 ELSE failures
  /\ UNCHANGED <<now, next, lastFired, enabled, lock, sch, runSlot, owner,
                 cancelReq, nRuns, acct, claimed, minted, execOff, crashes>>

\* The node fails: failRun marks the run failed and drives the breaker
\* (accountTriggerFailure: increment, disable at the threshold). The
\* increment and the disable are modelled as one step (see README).
FailRun(i) ==
  /\ ex[i] = "exec"
  /\ RowFree
  /\ ex' = [ex EXCEPT ![i] = "none"]
  /\ st' = Write(i, "failed")
  /\ IF st'[i] = "failed"
       THEN /\ failures' = failures + 1
            /\ enabled' = (enabled /\ failures + 1 < Threshold)
       ELSE UNCHANGED <<failures, enabled>>
  /\ UNCHANGED <<now, next, lastFired, lock, sch, runSlot, owner,
                 cancelReq, nRuns, acct, claimed, minted, execOff, crashes>>

\* The orphaned-run sweep (FailStaleRunningRuns, #2590): a running run
\* whose owner no longer holds it (the heartbeat lease lapsed with the
\* replica) is failed with api_restart. Its SQL is WHERE status='running'.
Sweep(i) ==
  /\ SweepOn
  /\ st[i] = "running" /\ ex[i] = "none"
  /\ st' = [st EXCEPT ![i] = "failed"]
  /\ UNCHANGED <<now, next, lastFired, enabled, failures, lock, sch, runSlot,
                 owner, ex, cancelReq, nRuns, acct, claimed, minted, execOff, crashes>>

---------------------------------------------------------------------------
(* The cancel API: GetWorkflowRun, a terminal check, then the write.       *)

CancelRead(i) ==
  /\ st[i] \in InFlight /\ ~cancelReq[i]
  /\ cancelReq' = [cancelReq EXCEPT ![i] = TRUE]
  /\ UNCHANGED <<now, next, lastFired, enabled, failures, lock, sch, st, runSlot,
                 owner, ex, nRuns, acct, claimed, minted, execOff, crashes>>

\* Guarded, a run that went terminal since the read answers 409.
CancelWrite(i) ==
  /\ cancelReq[i]
  /\ cancelReq' = [cancelReq EXCEPT ![i] = FALSE]
  /\ st' = Write(i, "canceled")
  /\ UNCHANGED <<now, next, lastFired, enabled, failures, lock, sch, runSlot,
                 owner, ex, nRuns, acct, claimed, minted, execOff, crashes>>

---------------------------------------------------------------------------

Next ==
  \/ Tick \/ OwnerDisable
  \/ \E r \in Replicas : Crash(r) \/ ClaimBegin(r) \/ ClaimCommit(r) \/ Fire(r)
                         \/ \E i \in RunIds : ClaimRun(r, i)
  \/ \E i \in RunIds : Gate(i) \/ Succeed(i) \/ FailRun(i) \/ Sweep(i)
                       \/ CancelRead(i) \/ CancelWrite(i)

\* The platform's own steps are weakly fair; the clock, the owner, the
\* cancel API and crashes are the environment (unfair).
Fairness ==
  /\ \A r \in Replicas : WF_vars(ClaimBegin(r)) /\ WF_vars(ClaimCommit(r)) /\ WF_vars(Fire(r))
  /\ \A i \in RunIds : /\ WF_vars(\E r \in Replicas : ClaimRun(r, i))
                       /\ WF_vars(Gate(i)) /\ WF_vars(Succeed(i) \/ FailRun(i))
                       /\ WF_vars(Sweep(i)) /\ WF_vars(CancelWrite(i))

Spec == Init /\ [][Next]_vars /\ Fairness

\* The actions already bound every counter (NSlots ticks, at most one run
\* per replica per tick). The constraint is a tripwire, never a pruner:
\* the lane's max_prunes allowance pins that it does not fire.
StateConstraint == nRuns <= MaxRuns

---------------------------------------------------------------------------
(* Safety.                                                                 *)

\* Two replicas never both mint a run for one cron tick
\* (TestIntegration_CronClaim_TwoReplicas_AtMostOncePerSlot).
AtMostOncePerSlot == \A s \in Slots : minted[s] <= 1

\* No run starts its nodes while its trigger is disabled. A fire can still
\* mint a queued run after a disable (the claim committed first); the
\* #1834 gate cancels it before it executes.
NoFireWhenDisabled == ~execOff

\* The breaker is open (the trigger disabled) once consecutive failures
\* reach the threshold, so the claim's enabled filter stops further ticks.
BreakerOpenBlocksFire == failures >= Threshold => ~enabled

\* No run row without its fire row (CreateWorkflowRunWithFire is one tx).
RunCreateAtomic == \A i \in RunIds : st[i] # "none" => "fired" \in acct[runSlot[i]]

\* Every claimed tick older than the latest claim has a trigger_fires row,
\* fired or skipped (audit L3, TestCronTick_ClaimedButNeverFired_IsAccounted).
CronTickAccounted == \A s \in claimed : s < lastFired => acct[s] # {}

\* Terminal run statuses are absorbing (audit L1,
\* TestRunStatus_CancelNotOverwrittenBySuccess / _StaleCancelAfterSuccess).
TerminalAbsorbing ==
  [][\A i \in RunIds : st[i] \in Terminal => st'[i] = st[i]]_vars

(* Liveness.                                                               *)

\* Every run reaches a terminal status, including one orphaned by a crash
\* (audit L4: the sweep, TestIntegration_OrphanedRunningRunIsRecovered).
RunEventuallyTerminal ==
  \A i \in RunIds : (st[i] \in InFlight) ~> (st[i] \in Terminal)

\* A due tick of an enabled trigger is eventually claimed (or the trigger
\* is disabled first).
DueEventuallyFires == (enabled /\ next <= now) ~> (~enabled \/ next > now)

=============================================================================
