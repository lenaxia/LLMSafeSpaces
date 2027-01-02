---------------------------- MODULE KeyRotation ----------------------------
(***************************************************************************)
(* KEK rotation and DEK re-wrap (coverage audit 01-matrix.md §7.2 M4,      *)
(* story S9 / gap 8).                                                       *)
(*                                                                          *)
(* Code:                                                                    *)
(*   cmd/rotate-kek (store.go UpdateRotationRow) +                          *)
(*     pkg/secrets/rotation.go RotateTable   -- the operator's rotator      *)
(*   api/internal/services/keyrewrap/service.go processRow                  *)
(*     -- the login-independent re-wrap reconciler, one per API replica     *)
(*   pkg/secrets/{root_key,key_service}.go   -- the (multi-key) provider    *)
(*   helm/KEK-ROTATION.md                    -- the operator runbook        *)
(*                                                                          *)
(* One abstraction: a wrapped row is a record                               *)
(*   [val |-> plaintext generation, kek |-> wrapping KEK, n |-> nonce].     *)
(* AES-GCM's random nonce makes every write's ciphertext distinct, so the   *)
(* nonce is the ciphertext's identity: a compare-and-swap on the listed     *)
(* ciphertext is "row = the listed record" here. A credential update by the *)
(* live API bumps val; nothing else may change it.                          *)
(*                                                                          *)
(* KEKs:                                                                    *)
(*   k0  a legacy KEK no provider mounts any more (the June-era row of the  *)
(*       2026-08-28 incident): unwrappable by the provider, the DEK is      *)
(*       still recoverable from the warm cache, which is keyrewrap's job.   *)
(*   k1  the current KEK, rotated away from.                                *)
(*   k2  the new KEK (unborn until the operator opens the window).          *)
(*                                                                          *)
(* Defences, one constant each (the NEG_*.cfg configs switch ONE off):      *)
(*   DestroyGuard  runbook step 5 -> 6/7: the old KEK is destroyed only     *)
(*                 once no row is still wrapped under it                    *)
(*   CASRewrap     keyrewrap's CompareAndSwapWrappedDEK                     *)
(*   CASRotate     rotate-kek's UpdateRotationRow CAS (audit L2, #2583)     *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets

CONSTANTS Rows,          \* user_keys / credential rows
          Legacy,        \* the one row still wrapped under k0
          Rewrappers,    \* concurrent keyrewrap instances (API replicas)
          MaxWrites,     \* API credential updates per row
          RetainTTL,     \* retained-wrap lifetime in ticks (30 days)
          DestroyGuard, CASRewrap, CASRotate

ASSUME Legacy \in Rows /\ MaxWrites \in Nat /\ RetainTTL \in Nat \ {0}
ASSUME DestroyGuard \in BOOLEAN /\ CASRewrap \in BOOLEAN /\ CASRotate \in BOOLEAN

KEKs      == {"k0", "k1", "k2"}
KStates   == {"legacy", "active", "retiring", "destroyed", "unborn"}
NoneRec   == [val |-> 0, kek |-> "none", n |-> 0]
Mounted   == {"active", "retiring"}   \* the multi-key provider's key set
\* TLC cannot compare a string with a record, so "absent" is a record too.
Idle      == [busy |-> FALSE, r |-> Legacy, exp |-> NoneRec, wk |-> "none"]
NoRetain  == [kek |-> "none", ttl |-> 0]

VARIABLES kekState,   \* KEK -> KStates
          row,        \* the stored wrap of each row
          latest,     \* ghost: the plaintext generation the API last wrote
          nextNonce,  \* fresh-ciphertext counter
          writes,     \* API writes so far, per row
          rot,        \* rotator's listed snapshot per row (NoneRec = none)
          rw,         \* keyrewrap instance -> [busy, r, exp, wk] (Idle = none)
          retained,   \* W10 retained previous wrap: [kek, ttl] (NoRetain = none)
          wins        \* ghost: successful keyrewrap CAS writes [r, exp, w]

vars == <<kekState, row, latest, nextNonce, writes, rot, rw, retained, wins>>

IsRec(x) == /\ DOMAIN x = {"val", "kek", "n"}
             /\ x.val \in 0..MaxWrites /\ x.kek \in KEKs /\ x.n \in Nat

ActiveKEK == CHOOSE k \in KEKs : kekState[k] = "active"

TypeOK ==
  /\ kekState \in [KEKs -> KStates]
  /\ Cardinality({k \in KEKs : kekState[k] = "active"}) = 1
  /\ DOMAIN row = Rows /\ \A r \in Rows : IsRec(row[r])
  /\ latest \in [Rows -> 0..MaxWrites]
  /\ writes \in [Rows -> 0..MaxWrites]
  /\ nextNonce \in Nat
  /\ \A r \in Rows : rot[r] = NoneRec \/ IsRec(rot[r])
  /\ \A w \in Rewrappers : rw[w] = Idle \/ (rw[w].busy /\ rw[w].r \in Rows /\ IsRec(rw[w].exp) /\ rw[w].wk \in KEKs)
  /\ \A r \in Rows : retained[r] = NoRetain \/ (retained[r].kek \in KEKs /\ retained[r].ttl \in 0..RetainTTL)

\* One legacy row (under k0), the rest under k1. Initial nonce 0: every
\* later write takes a fresh nonce >= 1, so a CAS can tell them apart.
Init ==
  /\ kekState = [k \in KEKs |-> CASE k = "k0" -> "legacy"
                                  [] k = "k1" -> "active"
                                  [] OTHER    -> "unborn"]
  /\ row = [r \in Rows |-> [val |-> 0, kek |-> IF r = Legacy THEN "k0" ELSE "k1", n |-> 0]]
  /\ latest = [r \in Rows |-> 0]
  /\ nextNonce = 1
  /\ writes = [r \in Rows |-> 0]
  /\ rot = [r \in Rows |-> NoneRec]
  /\ rw = [w \in Rewrappers |-> Idle]
  /\ retained = [r \in Rows |-> NoRetain]
  /\ wins = {}

---------------------------------------------------------------------------
(* The live API: a credential update re-encrypts under the KEK its        *)
(* provider writes with (the active one).                                  *)
ApiWrite(r) ==
  /\ writes[r] < MaxWrites
  /\ writes' = [writes EXCEPT ![r] = @ + 1]
  /\ latest' = [latest EXCEPT ![r] = @ + 1]
  /\ row' = [row EXCEPT ![r] = [val |-> latest[r] + 1, kek |-> ActiveKEK, n |-> nextNonce]]
  /\ nextNonce' = nextNonce + 1
  /\ UNCHANGED <<kekState, rot, rw, retained, wins>>

(* Operator: runbook step 3, mount old + new; new encrypts use k2. The    *)
(* chart redeploy restarts the API pods, so an in-flight keyrewrap pass   *)
(* of a pre-window pod dies with it.                                       *)
OpenWindow ==
  /\ kekState["k1"] = "active" /\ kekState["k2"] = "unborn"
  /\ kekState' = [kekState EXCEPT !["k1"] = "retiring", !["k2"] = "active"]
  /\ rw' = [w \in Rewrappers |-> Idle]
  /\ UNCHANGED <<row, latest, nextNonce, writes, rot, retained, wins>>

(* Operator: runbook steps 6/7, remove and destroy the old KEK. The       *)
(* guard is step 5's check (key_version = target on every row).           *)
DestroyOld ==
  /\ kekState["k1"] = "retiring"
  /\ DestroyGuard => \A r \in Rows : row[r].kek # "k1"
  /\ kekState' = [kekState EXCEPT !["k1"] = "destroyed"]
  /\ UNCHANGED <<row, latest, nextNonce, writes, rot, rw, retained, wins>>

---------------------------------------------------------------------------
(* rotate-kek: RotateTable lists rows below the target version that the   *)
(* old provider decrypts (k1), decrypts, re-encrypts under k2, writes.    *)
(* A failed CAS counts the row failed; a plain re-run lists it again.     *)
RotList(r) ==
  /\ kekState["k2"] = "active"
  /\ rot[r] = NoneRec
  /\ row[r].kek = "k1"
  /\ rot' = [rot EXCEPT ![r] = row[r]]
  /\ UNCHANGED <<kekState, row, latest, nextNonce, writes, rw, retained, wins>>

RotRewrap(r) ==
  /\ rot[r] # NoneRec
  /\ rot' = [rot EXCEPT ![r] = NoneRec]
  /\ IF ~CASRotate \/ row[r] = rot[r]
       THEN /\ row' = [row EXCEPT ![r] = [val |-> rot[r].val, kek |-> "k2", n |-> nextNonce]]
            /\ nextNonce' = nextNonce + 1
       ELSE UNCHANGED <<row, nextNonce>>   \* ErrRotationRowChanged
  /\ UNCHANGED <<kekState, latest, writes, rw, retained, wins>>

---------------------------------------------------------------------------
(* keyrewrap processRow: a row the provider cannot unwrap (legacy KEK) is *)
(* healed from the warm-cache DEK: re-wrapped under the instance's active *)
(* KEK (fixed at list time: a replica may still run the pre-window        *)
(* provider), the previous wrap retained for RetainTTL, then a CAS write. *)
RwList(w, r) ==
  /\ rw[w] = Idle
  /\ kekState[row[r].kek] = "legacy"
  /\ rw' = [rw EXCEPT ![w] = [busy |-> TRUE, r |-> r, exp |-> row[r], wk |-> ActiveKEK]]
  /\ UNCHANGED <<kekState, row, latest, nextNonce, writes, rot, retained, wins>>

RwCAS(w) ==
  /\ rw[w] # Idle
  /\ LET r == rw[w].r
         e == rw[w].exp
     IN /\ IF ~CASRewrap \/ row[r] = e
             THEN /\ row' = [row EXCEPT ![r] = [val |-> e.val, kek |-> rw[w].wk, n |-> nextNonce]]
                  /\ nextNonce' = nextNonce + 1
                  /\ retained' = [retained EXCEPT ![r] = [kek |-> rw[w].wk, ttl |-> RetainTTL]]
                  /\ wins' = wins \cup {[r |-> r, exp |-> e, w |-> w]}
             ELSE UNCHANGED <<row, nextNonce, retained, wins>>  \* cas_lost
  /\ rw' = [rw EXCEPT ![w] = Idle]
  /\ UNCHANGED <<kekState, latest, writes, rot>>

(* Time passes for the 30-day retention; every pass's                     *)
(* DeleteExpiredRetainedWraps NULLs expired retained columns.             *)
Tick ==
  /\ \E r \in Rows : retained[r] # NoRetain /\ retained[r].ttl > 0
  /\ retained' = [r \in Rows |->
                   IF retained[r] # NoRetain /\ retained[r].ttl > 0
                     THEN [retained[r] EXCEPT !.ttl = @ - 1]
                     ELSE retained[r]]
  /\ UNCHANGED <<kekState, row, latest, nextNonce, writes, rot, rw, wins>>

Cleanup(r) ==
  /\ retained[r] # NoRetain /\ retained[r].ttl = 0
  /\ retained' = [retained EXCEPT ![r] = NoRetain]
  /\ UNCHANGED <<kekState, row, latest, nextNonce, writes, rot, rw, wins>>

Next ==
  \/ \E r \in Rows : ApiWrite(r) \/ RotList(r) \/ RotRewrap(r) \/ Cleanup(r)
  \/ OpenWindow \/ DestroyOld \/ Tick
  \/ \E w \in Rewrappers : RwCAS(w) \/ \E r \in Rows : RwList(w, r)

Fairness ==
  /\ WF_vars(OpenWindow)
  /\ \A r \in Rows : WF_vars(RotList(r)) /\ WF_vars(RotRewrap(r)) /\ WF_vars(Cleanup(r))
  /\ \A w \in Rewrappers : WF_vars(RwCAS(w)) /\ WF_vars(\E r \in Rows : RwList(w, r))
  /\ WF_vars(Tick)

Spec == Init /\ [][Next]_vars /\ Fairness

\* The nonce is already bounded by the actions (API writes <= MaxWrites per
\* row; a row is rotated off k1 and healed off k0 a bounded number of
\* times). The constraint is a tripwire, never a pruner: the lane's
\* max_prunes allowance pins that it does not fire.
StateConstraint == nextNonce <= 30

---------------------------------------------------------------------------
(* Safety.                                                                 *)

\* Every stored DEK can be unwrapped: by a mounted KEK, or (legacy) via the
\* warm-cache recovery keyrewrap runs. A destroyed KEK unwraps nothing.
EveryDEKDecryptable ==
  \A r \in Rows : kekState[row[r].kek] \in Mounted \cup {"legacy"}

\* Two concurrent re-wraps of the same listed wrap: at most one commits
\* (TestCompareAndSwapWrappedDEK_ConcurrentRaceExactlyOneWins); a stale
\* expected value never commits (..._StaleExpectedLoses), which with unique
\* nonces is the same statement.
CASNoLostUpdate ==
  \A a, b \in wins : (a.r = b.r /\ a.exp = b.exp) => a.w = b.w

\* No re-wrap ever replaces the plaintext the API last wrote (audit L2:
\* TestIntegration_Rotate_ConcurrentCredentialUpdateNotLost).
NoLostUpdate ==
  \A r \in Rows : row[r].val = latest[r]

\* A destroyed KEK wraps no row.
NoDestroyWhileReferenced ==
  \A k \in KEKs : kekState[k] = "destroyed" => \A r \in Rows : row[r].kek # k

(* Liveness.                                                               *)

\* Every row ends up wrapped under the new KEK (WF on the rotator and on
\* keyrewrap: a legacy row is healed first, then rotated).
RotationCompletes == <>(\A r \in Rows : row[r].kek = "k2")

\* Every retained wrap is eventually cleaned up (W10's 30-day box).
RetainedWrapsExpire == \A r \in Rows : (retained[r] # NoRetain) ~> (retained[r] = NoRetain)

=============================================================================
