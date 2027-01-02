------------------------- MODULE SessionTurnLifecycle -------------------------
(***************************************************************************
 * A TLA+ model of one LLMSafeSpaces session's TURN LIFECYCLE across its
 * four layers: the opencode server (the harness that runs the turn), agentd
 * (the per-pod authority: its session projection, its store, and the
 * turn-resume supervisor), the API (stateless; it relays abort requests),
 * and one or more CLIENTS (frontend tabs or devices), each holding its own
 * possibly stale view of the session.
 *
 * It covers the turn's steps, questions/permissions (pending input), user
 * aborts, the frontend's auto-abort, provider outcomes, process restarts
 * (opencode-only, agentd/pod, API) and the per-layer translation of the
 * turn's terminal outcome into the label the user sees.
 *
 * WHY (2026-12-26, thread 220's live evidence):
 *   B1  The frontend aborted the session on its own (ChatPage.tsx, the
 *       stuck-session auto-abort effect). Its guard reads the client's
 *       CACHED history (a question tool still "running") together with the
 *       FOLD (BUSY, no pending input). The two arrive on different channels.
 *       After the user answers, the fold says BUSY/no-pending at once, but
 *       a slow history refetch still shows the question running. 1.5 s
 *       later the client POSTed abort on a healthy turn, and the banner
 *       "Session was interrupted while waiting for your input" appeared.
 *   B2  The abort was labeled a provider failure. opencode's v2 assistant
 *       message carries error {type: "aborted"}, but V2Message
 *       (pkg/agent/opencode/client_v2.go) has no Error field, so the
 *       translator saw a zero-part assistant message with no error and
 *       AttachTurnFailure (pkg/session/turnfailure.go) stamped it
 *       provider_error "generation produced no content (empty assistant
 *       turn)". An honest empty completion gets the same provider_error
 *       code, so the user cannot tell the two apart either.
 *   B3  Restarts interrupt turns: opencode-only (a deferred
 *       env_secrets_changed), agentd or pod (restartGeneration drain, OOM,
 *       arch change), and API pod moves (Spot rebalance). A pending
 *       question lives only in opencode's memory and is lost across them.
 *
 * ONE MODULE, TWO PROTOCOLS. The constant Protocol selects the code:
 *   "buggy"  the shipped protocol: the client-view-based auto-abort,
 *            applied by the server unconditionally; the outcome's error
 *            dropped in translation; pending input only in opencode memory.
 *   "fixed"  the protocol designed with thread 220:
 *            (1) the SERVER holds abort authority: the auto-abort request
 *                carries the client's observed revision, and agentd applies
 *                it only if the revision is current AND its own state shows
 *                the question tool open with no pending input;
 *            (2) the full terminal-outcome taxonomy (Outcomes below) is
 *                carried unchanged through every layer;
 *            (3) pending input is persisted in agentd's store and
 *                re-surfaced after any restart. Answering it resumes the
 *                turn.
 *            The client shows the interrupted banner only when the server
 *            reports that the abort was applied.
 * MC_SessionTurnLifecycle.cfg checks "fixed" in the CI lane (all green).
 * Buggy_SessionTurnLifecycle.cfg checks "buggy" outside the lane (it is
 * not an MC_*.cfg); TLC finds the counterexamples recorded in README.md.
 *
 * THE BORN-RED MATRIX (scratch mutations of the fixed protocol, none
 * committed; the traces are in README.md):
 *   M1  agentd's own evidence check removed (revision check kept)
 *       -> NoAbortAfterAnswer RED: the post-answer request carries the
 *       CURRENT revision, so a revision cannot tell "answered" from "lost".
 *   M2  the revision check removed (evidence check kept) -> GREEN within the
 *       bound: agentd re-evaluates its evidence at delivery. The revision
 *       only matters for an ABA history (lost -> re-surfaced -> lost), which
 *       the bound does not reach. It is kept as defense in depth.
 *   M3  the outcome taxonomy dropped (the buggy Translate)
 *       -> OutcomeMatchesCause RED (empty completion -> provider_error);
 *       run alone, LabelFidelity RED (user abort -> provider_error).
 *   M4  persistence removed (stored never set) -> PendingInputNotLost RED.
 *   M5  the banner also on the rejected path (.catch)
 *       -> OutcomeMatchesCause RED.
 *   PROBE  a witness raised on ANY applied auto-abort stays GREEN: under the
 *       fixed protocol agentd never applies one. The stuck state the client
 *       auto-abort exists for is unreachable once pending input is
 *       persisted, so the client-side auto-abort can be deleted.
 *
 * MODELING CHOICES (documented abstractions):
 *   - One session; turns, questions, restarts and API restarts are each
 *     bounded by a counter that the actions themselves guard. The
 *     CONSTRAINT therefore prunes nothing (prune count 0), and liveness
 *     is not distorted by pruned successors.
 *   - agentd tracks opencode's events synchronously while both processes
 *     live. The race in B1 is between the two CLIENT channels (fold
 *     snapshot vs history refetch), modeled as two independent actions.
 *     A missed or late update is a sync action that has not run yet, so
 *     "message loss or reorder" is the interleaving itself. The abort
 *     request is a message in flight (abortReq): it can be delayed past
 *     any number of steps, and an API restart drops it.
 *   - A pod restart or drain, an OOM kill, and an arch change all restart
 *     agentd together with its opencode child; they share AgentdRestart.
 *     An opencode-only restart (env_secrets_changed) keeps agentd and its
 *     projection running: OpencodeRestart.
 *   - The user always intends an explicit abort, so the fixed protocol
 *     applies a user abort without a revision check.
 ***************************************************************************)
EXTENDS Naturals

CONSTANTS
    Protocol,     \* "buggy" | "fixed"
    Clients,      \* the client tabs/devices (model values)
    MaxTurns,     \* prompts per run
    MaxAsks,      \* questions/permissions per run
    MaxRestarts,  \* opencode + agentd restarts per run
    MaxApiRestarts

Outcomes == {"completed", "aborted_user", "aborted_system",
             "interrupted_awaiting_input", "provider_error", "empty_completion"}
None == "none"
NoReq == [kind |-> "none", rev |-> 0]   \* the empty abort slot (records only, so TLC can compare)

VARIABLES
    oc,          \* opencode truth: "idle" | "gen" (a step running) | "ask" (blocked on a question)
    parts,       \* the current turn's assistant message has content
    toolOpen,    \* opencode's history shows a question tool part in state "running"
    authBusy,    \* agentd projection: the session is BUSY (what the fold reports)
    authPending, \* agentd projection: a pending input exists (fold pendingInputs non-empty)
    stored,      \* agentd store holds the pending input (fixed protocol only)
    rev,         \* agentd's per-session INPUT revision: bumped by every ask, answer and restart
                 \* (the changes that can make a client's "input lost" reading stale)
    resumeDue,   \* the turn-resume supervisor owes this turn one re-prompt
    cause,       \* the TRUE terminal cause of the last ended turn (or None)
    label,       \* the outcome label the user sees for it (or None)
    asked,       \* ghost: a question was asked and not answered, and its turn has not ended
    answered,    \* ghost: the current turn's latest question was answered
    view,        \* per client: [busy, pending, rev] from the fold, tool from the history refetch
    abortReq,    \* per client: NoReq, or the abort request in flight [kind, rev]
    autoFired,   \* per client: the auto-abort fired (hasAutoAbortedRef, once per mount)
    badAutoAbort,\* witness: an automatic abort was applied to a turn whose input was answered
    killedLive,  \* witness: an automatic abort was applied while opencode still held the question
    bannerLie,   \* witness: a client showed "interrupted while waiting for input" falsely
    turns, asks, restarts, apiRestarts

vars == <<oc, parts, toolOpen, authBusy, authPending, stored, rev, resumeDue,
          cause, label, asked, answered, view, abortReq, autoFired,
          badAutoAbort, killedLive, bannerLie, turns, asks, restarts, apiRestarts>>

Fixed == Protocol = "fixed"

-------------------------------------------------------------------------------
(* The outcome translation: opencode -> agentd -> API -> client.             *)
(* buggy: V2Message drops error{type:"aborted"}, so an aborted turn with no  *)
(* parts reaches AttachTurnFailure as a silent zero-part message and gets    *)
(* provider_error. An honest empty completion gets the same provider_error   *)
(* code. fixed: the outcome rides every layer unchanged.                     *)
Translate(o, hasParts) ==
    IF Fixed THEN o
    ELSE CASE o \in {"aborted_user", "aborted_system"} /\ ~hasParts -> "provider_error"
           [] o = "empty_completion"                               -> "provider_error"
           [] OTHER                                                -> o

(* End the running turn with outcome o (shared by finish and abort).        *)
EndTurn(o) ==
    /\ oc' = "idle"
    /\ authBusy' = FALSE
    /\ authPending' = FALSE
    /\ toolOpen' = FALSE
    /\ stored' = FALSE
    /\ resumeDue' = FALSE
    /\ asked' = FALSE
    /\ cause' = o
    /\ label' = Translate(o, parts)

StateConstraint ==
    /\ turns <= MaxTurns
    /\ asks <= MaxAsks
    /\ restarts <= MaxRestarts
    /\ apiRestarts <= MaxApiRestarts

MaxRev == 2 * MaxAsks + MaxRestarts

ViewT == [busy: BOOLEAN, pending: BOOLEAN, rev: 0..MaxRev, tool: BOOLEAN]
ReqT  == {NoReq} \cup [kind: {"user", "auto"}, rev: 0..MaxRev]

TypeOK ==
    /\ oc \in {"idle", "gen", "ask"}
    /\ parts \in BOOLEAN /\ toolOpen \in BOOLEAN
    /\ authBusy \in BOOLEAN /\ authPending \in BOOLEAN /\ stored \in BOOLEAN
    /\ rev \in 0..MaxRev
    /\ resumeDue \in BOOLEAN
    /\ cause \in Outcomes \cup {None}
    /\ label \in Outcomes \cup {None}
    /\ asked \in BOOLEAN /\ answered \in BOOLEAN
    /\ view \in [Clients -> ViewT]
    /\ abortReq \in [Clients -> ReqT]
    /\ autoFired \in [Clients -> BOOLEAN]
    /\ badAutoAbort \in BOOLEAN /\ killedLive \in BOOLEAN /\ bannerLie \in BOOLEAN

-------------------------------------------------------------------------------
(* THE TURN (opencode, mirrored synchronously by agentd's projection).       *)

Prompt ==
    /\ oc = "idle" /\ ~authBusy /\ ~authPending /\ ~resumeDue
    /\ turns < MaxTurns
    /\ oc' = "gen" /\ authBusy' = TRUE
    /\ parts' = FALSE /\ answered' = FALSE
    /\ cause' = None /\ label' = None
    /\ rev' = rev
    /\ turns' = turns + 1
    /\ UNCHANGED <<toolOpen, authPending, stored, resumeDue, asked, view,
                   abortReq, autoFired, badAutoAbort, killedLive, bannerLie, asks,
                   restarts, apiRestarts>>

Content ==
    /\ oc = "gen" /\ ~parts
    /\ parts' = TRUE
    /\ UNCHANGED <<oc, toolOpen, authBusy, authPending, stored, rev, resumeDue,
                   cause, label, asked, answered, view, abortReq, autoFired,
                   badAutoAbort, killedLive, bannerLie, turns, asks, restarts, apiRestarts>>

(* A question or permission tool is asked; fixed also persists it.          *)
Ask ==
    /\ oc = "gen" /\ asks < MaxAsks
    /\ oc' = "ask" /\ toolOpen' = TRUE /\ authPending' = TRUE
    /\ stored' = Fixed
    /\ asked' = TRUE /\ answered' = FALSE
    /\ rev' = rev + 1
    /\ asks' = asks + 1
    /\ UNCHANGED <<parts, authBusy, resumeDue, cause, label, view, abortReq,
                   autoFired, badAutoAbort, killedLive, bannerLie, turns, restarts, apiRestarts>>

(* The user answers from a client that shows the pending input. The answer  *)
(* reaches opencode if it still holds the question. In the fixed protocol a *)
(* persisted question whose opencode turn was interrupted is answered from  *)
(* agentd's store, and the answer resumes the turn.                         *)
Answer(c) ==
    /\ view[c].pending
    /\ \/ oc = "ask"
       \/ Fixed /\ oc = "idle" /\ stored /\ authPending
    /\ oc' = "gen" /\ authBusy' = TRUE
    /\ toolOpen' = FALSE /\ authPending' = FALSE /\ stored' = FALSE
    /\ asked' = FALSE /\ answered' = TRUE
    /\ rev' = rev + 1
    /\ IF oc = "idle" THEN cause' = None /\ label' = None
                      ELSE UNCHANGED <<cause, label>>
    /\ UNCHANGED <<parts, resumeDue, view, abortReq, autoFired, badAutoAbort, killedLive,
                   bannerLie, turns, asks, restarts, apiRestarts>>

(* The provider ends the step: content -> completed or provider_error; no   *)
(* content -> empty_completion or provider_error.                           *)
Finish ==
    /\ oc = "gen"
    /\ \E o \in IF parts THEN {"completed", "provider_error"}
                         ELSE {"empty_completion", "provider_error"} :
          EndTurn(o)
    /\ rev' = rev
    /\ UNCHANGED <<parts, answered, view, abortReq, autoFired, badAutoAbort, killedLive,
                   bannerLie, turns, asks, restarts, apiRestarts>>

(* turn_resume.go: one bounded re-prompt of a turn cut by a restart. Fair.  *)
Resume ==
    /\ resumeDue /\ oc = "idle"
    /\ oc' = "gen" /\ authBusy' = TRUE
    /\ resumeDue' = FALSE
    /\ rev' = rev
    /\ UNCHANGED <<parts, toolOpen, authPending, stored, cause, label, asked,
                   answered, view, abortReq, autoFired, badAutoAbort, killedLive, bannerLie,
                   turns, asks, restarts, apiRestarts>>

-------------------------------------------------------------------------------
(* RESTARTS.                                                                 *)

(* opencode-only restart (deferred env_secrets_changed). opencode's memory  *)
(* is gone: a running step is cut and a pending question is lost. agentd    *)
(* keeps running and its projection is not told. A cut step is owed one     *)
(* resume in both protocols (turn_resume.go). The fixed protocol            *)
(* re-surfaces a persisted question from the store and records the turn as  *)
(* interrupted_awaiting_input. The question is then answerable and the      *)
(* session is no longer BUSY.                                                *)
OpencodeRestart ==
    /\ restarts < MaxRestarts
    /\ restarts' = restarts + 1
    /\ oc' = "idle"
    /\ IF oc = "ask" /\ stored
         THEN /\ authBusy' = FALSE /\ authPending' = TRUE
              /\ cause' = "interrupted_awaiting_input"
              /\ label' = "interrupted_awaiting_input"
              /\ resumeDue' = FALSE
              /\ rev' = rev + 1
         ELSE /\ UNCHANGED <<authBusy, authPending, cause, label, rev>>
              /\ resumeDue' = (resumeDue \/ oc = "gen")
    /\ UNCHANGED <<parts, toolOpen, stored, asked, answered, view, abortReq,
                   autoFired, badAutoAbort, killedLive, bannerLie, turns, asks, apiRestarts>>

(* agentd or pod restart (restartGeneration drain, OOM, arch change): agentd *)
(* and its opencode child restart together. agentd reseeds its projection   *)
(* from the store on boot. The session is still BUSY in the store, but in   *)
(* the buggy protocol the store has no pending input, so the question is    *)
(* lost from the fold. Its tool part stays "running" in history. The fixed  *)
(* protocol reseeds the persisted question.                                 *)
AgentdRestart ==
    /\ restarts < MaxRestarts
    /\ restarts' = restarts + 1
    /\ oc' = "idle"
    /\ IF oc = "ask" /\ stored
         THEN /\ authBusy' = FALSE /\ authPending' = TRUE
              /\ cause' = "interrupted_awaiting_input"
              /\ label' = "interrupted_awaiting_input"
              /\ resumeDue' = FALSE
         ELSE /\ authPending' = (authPending /\ stored)
              /\ UNCHANGED <<authBusy, cause, label>>
              /\ resumeDue' = (resumeDue \/ oc = "gen")
    /\ rev' = rev + 1
    /\ UNCHANGED <<parts, toolOpen, stored, asked, answered, view, abortReq,
                   autoFired, badAutoAbort, killedLive, bannerLie, turns, asks, apiRestarts>>

(* API restart or pod move (Spot rebalance): the API is stateless. In-flight *)
(* requests are dropped. Clients reconnect and resync on their own actions. *)
ApiRestart ==
    /\ apiRestarts < MaxApiRestarts
    /\ apiRestarts' = apiRestarts + 1
    /\ abortReq' = [c \in Clients |-> NoReq]
    /\ UNCHANGED <<oc, parts, toolOpen, authBusy, authPending, stored, rev,
                   resumeDue, cause, label, asked, answered, view, autoFired,
                   badAutoAbort, killedLive, bannerLie, turns, asks, restarts>>

-------------------------------------------------------------------------------
(* CLIENTS: two independent channels into a client's view.                  *)

(* The fold snapshot / contract stream (status, pendingInputs, revision).   *)
FoldSync(c) ==
    /\ view' = [view EXCEPT ![c].busy = authBusy, ![c].pending = authPending,
                            ![c].rev = rev]
    /\ view[c] /= view'[c]
    /\ UNCHANGED <<oc, parts, toolOpen, authBusy, authPending, stored, rev,
                   resumeDue, cause, label, asked, answered, abortReq, autoFired,
                   badAutoAbort, killedLive, bannerLie, turns, asks, restarts, apiRestarts>>

(* The history refetch (react-query): the last assistant message's parts.   *)
Refetch(c) ==
    /\ view[c].tool /= toolOpen
    /\ view' = [view EXCEPT ![c].tool = toolOpen]
    /\ UNCHANGED <<oc, parts, toolOpen, authBusy, authPending, stored, rev,
                   resumeDue, cause, label, asked, answered, abortReq, autoFired,
                   badAutoAbort, killedLive, bannerLie, turns, asks, restarts, apiRestarts>>

(* The user presses Stop.                                                    *)
UserAbort(c) ==
    /\ view[c].busy /\ abortReq[c] = NoReq
    \* An explicit user abort is applied without a revision check, so the
    \* request carries none (rev 0 keeps the state space small).
    /\ abortReq' = [abortReq EXCEPT ![c] = [kind |-> "user", rev |-> 0]]
    /\ UNCHANGED <<oc, parts, toolOpen, authBusy, authPending, stored, rev,
                   resumeDue, cause, label, asked, answered, view, autoFired,
                   badAutoAbort, killedLive, bannerLie, turns, asks, restarts, apiRestarts>>

(* The stuck-session auto-abort (ChatPage.tsx): the cached history shows a  *)
(* question/permission tool running, the fold says BUSY, and the fold shows *)
(* no pending input. The 1.5 s dwell is the request's delay in flight.      *)
AutoAbort(c) ==
    /\ ~autoFired[c] /\ abortReq[c] = NoReq
    /\ view[c].tool /\ view[c].busy /\ ~view[c].pending
    /\ autoFired' = [autoFired EXCEPT ![c] = TRUE]
    /\ abortReq' = [abortReq EXCEPT ![c] = [kind |-> "auto", rev |-> view[c].rev]]
    /\ UNCHANGED <<oc, parts, toolOpen, authBusy, authPending, stored, rev,
                   resumeDue, cause, label, asked, answered, view, badAutoAbort, killedLive,
                   bannerLie, turns, asks, restarts, apiRestarts>>

(* The server's own evidence that the question was lost: the tool is open,  *)
(* no input is pending, nothing is generating, and the request's revision   *)
(* is current.                                                               *)
ServerSeesLostInput(r) ==
    /\ r.rev = rev
    /\ authBusy /\ toolOpen /\ ~authPending /\ oc /= "gen"

AbortApplies(r) ==
    /\ authBusy
    /\ IF Fixed /\ r.kind = "auto" THEN ServerSeesLostInput(r) ELSE TRUE

(* The abort request reaches agentd (via the API) and is applied or        *)
(* rejected. The buggy client shows the banner on BOTH the success and the  *)
(* error path (.then and .catch both call setSessionWasInterrupted(true)).  *)
(* The fixed client shows it only when the server applied the abort.       *)
DeliverAbort(c) ==
    LET r == abortReq[c]
        applied == AbortApplies(r)
        o == IF r.kind = "user" THEN "aborted_user"
             ELSE IF Fixed THEN "interrupted_awaiting_input" ELSE "aborted_system"
        inputLost == toolOpen /\ ~authPending /\ ~answered
    IN
    /\ r /= NoReq
    /\ abortReq' = [abortReq EXCEPT ![c] = NoReq]
    /\ IF applied
         THEN /\ EndTurn(o)
              /\ rev' = rev
              /\ badAutoAbort' = (badAutoAbort \/ (r.kind = "auto" /\ answered /\ oc = "gen"))
              /\ killedLive' = (killedLive \/ (r.kind = "auto" /\ oc = "ask"))
         ELSE /\ UNCHANGED <<oc, authBusy, authPending, toolOpen, stored,
                             resumeDue, asked, cause, label, rev, badAutoAbort,
                             killedLive>>
    /\ bannerLie' = (bannerLie \/
                       (r.kind = "auto" /\ (IF Fixed THEN applied ELSE TRUE)
                                         /\ ~(applied /\ inputLost)))
    /\ UNCHANGED <<parts, answered, view, autoFired, turns, asks, restarts,
                   apiRestarts>>

-------------------------------------------------------------------------------
Next ==
    \/ Prompt \/ Content \/ Ask \/ Finish \/ Resume
    \/ OpencodeRestart \/ AgentdRestart \/ ApiRestart
    \/ \E c \in Clients :
          Answer(c) \/ FoldSync(c) \/ Refetch(c) \/ UserAbort(c)
          \/ AutoAbort(c) \/ DeliverAbort(c)

Init ==
    /\ oc = "idle" /\ parts = FALSE /\ toolOpen = FALSE
    /\ authBusy = FALSE /\ authPending = FALSE /\ stored = FALSE
    /\ rev = 0 /\ resumeDue = FALSE
    /\ cause = None /\ label = None
    /\ asked = FALSE /\ answered = FALSE
    /\ view = [c \in Clients |-> [busy |-> FALSE, pending |-> FALSE, rev |-> 0, tool |-> FALSE]]
    /\ abortReq = [c \in Clients |-> NoReq]
    /\ autoFired = [c \in Clients |-> FALSE]
    /\ badAutoAbort = FALSE /\ killedLive = FALSE /\ bannerLie = FALSE
    /\ turns = 0 /\ asks = 0 /\ restarts = 0 /\ apiRestarts = 0

(* Fairness covers only the system's own progress:                         *)
(*   - the turn-resume supervisor eventually re-prompts;                    *)
(*   - opencode eventually ends a running step (a step neither hangs nor    *)
(*     blocks without a question);                                           *)
(*   - a request already in flight is eventually delivered, unless an API   *)
(*     restart drops it.                                                     *)
(* Users, clients (a tab may be closed) and restarts stay unfair: they may  *)
(* never act.                                                                *)
Spec == Init /\ [][Next]_vars /\ WF_vars(Resume) /\ WF_vars(Finish)
            /\ \A c \in Clients : WF_vars(DeliverAbort(c))

-------------------------------------------------------------------------------
(* SAFETY                                                                    *)

(* No automatic abort is ever applied to a turn whose input was answered    *)
(* (the turn is generating again on the answer).                            *)
NoAbortAfterAnswer == ~badAutoAbort

(* No automatic abort is ever applied while opencode still holds a live     *)
(* question: the auto-abort exists to clear a LOST question, never a live   *)
(* one.                                                                      *)
NoAutoAbortOfLiveInput == ~killedLive

(* A turn is labeled provider_error/empty only if the provider actually     *)
(* failed or returned empty.                                                 *)
LabelFidelity ==
    label \in {"provider_error", "empty_completion"} =>
        cause \in {"provider_error", "empty_completion"}

(* Every outcome the user sees matches the true cause: the turn label, and  *)
(* the "interrupted while waiting for your input" banner.                   *)
OutcomeMatchesCause == label = cause /\ ~bannerLie

(* Across any restart, a question that was asked and not answered (its turn *)
(* not ended) is still answerable: opencode holds it, or agentd's store     *)
(* re-surfaces it and an answer resumes the turn.                           *)
PendingInputNotLost ==
    asked => (authPending /\ (oc = "ask" \/ (Fixed /\ oc = "idle" /\ stored)))

(* LIVENESS                                                                  *)

(* The session is in a state the user can act on: not BUSY, generating, or  *)
(* showing a pending input.                                                  *)
Actionable == ~authBusy \/ oc = "gen" \/ (oc = "ask" /\ authPending)

(* No turn is stuck BUSY forever: every interrupted turn eventually reaches *)
(* a visible, actionable state (resumed, awaiting input, or ended).         *)
NoStuckBusy == []<>Actionable

=============================================================================
