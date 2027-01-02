# Server-authoritative turn lifecycle: abort authority, one outcome taxonomy, pending input that survives restarts

**Status:** implemented (PR-1 to PR-5, 2026-12-27/28), as amended by A1–A3 and W1/W2 below.
Model of record: `spec/tla/TurnLifecycle.tla` (`MC_TurnLifecycle.cfg` checks this note as
amended; `Design_TurnLifecycle.cfg` checks it as first written and is expected to fail).

> **Provenance (2026-12-31).** Design 0081 was written on 2026-12-27 in cluster thread 220 and
> implemented straight from there. It was never committed, but code, the TLA+ models and the
> worklogs cite it by number and section (`spec/tla/TurnLifecycle.tla:3`,
> `pkg/session/turnfailure.go`, `pkg/agent/opencode/translate.go`, worklogs 1502–1568). This
> file puts it in the repo (story `tsk-skilled-trinket-folds`, weekly code dive 2026-12-31 F9).
> It is put together from what the repo and PRs record about it: PR #2560's body, the
> TurnLifecycle module header and its `spec/tla/README.md` section, and the PR-1 to PR-5
> worklogs. Section numbers (§3A, §3B, §3C), invariant ids (I-A1, I-A2, I-B1, I-C1, L-C2),
> mechanism ids (C1–C5) and PR numbers keep the meanings those citations give them. Where the
> original wording isn't recoverable, this file says what was built and checked, not what the
> first draft said. `design/0082` took the next number because 0081 was already cited (its
> numbering note).

---

## 1. Incident

On 2026-12-26, session `rational-abbey-wiggles` (workspace `091fa3f6`) showed "Session was
interrupted while waiting for your input" and then "Turn failed: generation produced no content
(empty assistant turn)" about 2 s after the user answered an agent question (worklog 1502):

- the question tool completed with the answer at 20:49:03.77 PT, and the next step started;
- at 20:49:06.005 the **browser** posted `…/sessions/rational-abbey-wiggles/abort`;
- the step ended with `content:[]` and `error:{type:"aborted"}`.

Three faults overlapped:

1. **A client decided the session was stuck.** `ChatPage.tsx`'s auto-abort fired on a cached
   history (staleTime 10 s) that still showed the question running while the fold said BUSY
   with no pending input. Every answered question opened that window.
2. **The outcome was lost in translation.** The v2 store's `error` record (an abort) was
   dropped, so the turn rendered as "empty assistant turn". The same label covered a
   credential failure the same day (#2534).
3. **Pending input lived only in harness memory.** A question or permission was held only in
   opencode's ask registry. Any harness or pod restart (env/credential reload, OOM, drain,
   graceful delete, Spot move) lost it, the reseed rebuilt the projection from the empty
   registry, the card vanished, and an answer was dropped silently.

## 2. Principle

**agentd is the authority over a session's turn.** A client view may be arbitrarily stale, so
no client decides that a session is stuck, and no client's stop can land on a turn the client
didn't see. Every terminal turn carries exactly one outcome from a closed vocabulary, end to
end. Pending input is durable state that agentd owns, not a harness-memory artifact.

## 3. Protocol

### 3A. Abort authority

- **The client auto-abort is deleted** (PR-3's first slice, #2544). The client never infers
  "stuck".
- **agentd keeps a per-session revision** (`rev`), bumped by every event it projects for the
  session (step start/end, ask, answer, status change, admission, recovery), and a per-turn
  identity. Both are published on `SessionSnapshot` (`revision`, `turn_seq`) and stamped on
  emitted events (`Event.session_turn_seq`).
- **`InterruptAction{reason, if_turn_seq, if_revision}`** with
  `InterruptReason ∈ {USER, SYSTEM_STUCK_INPUT, SYSTEM_RESTART, ADMIN}`:
  - **USER** carries `if_turn` and executes only if the in-flight turn is `if_turn`. Otherwise
    it is refused `stale_turn` (the API answers 409; the UI says "That turn had already
    finished, so nothing was stopped"). An empty body, the explicit Force Stop, stays an
    unconditional user stop.
  - **SYSTEM_STUCK_INPUT** is issued only by agentd's lost-input reaper (§3C C3), never over
    the Act surface. It carries the revision the reaper observed and executes only if, under
    the session lock: `rev = if_rev`, status BUSY, no pending input, a **live** harness
    registry read shows no ask, and the tail part is a running question/permission.
  - **ADMIN** (and the board aborter) are unconditional by design and outside I-A1.
- **Invariants:**
  - **I-A1** `NoAbortOfLiveInput`: no system interrupt executes while the harness holds a live
    ask.
  - **I-A2** `NoStaleUserAbort`: a user interrupt never stops a turn other than its `if_turn`.

### 3B. One turn-outcome taxonomy

Every ended turn has exactly one terminal outcome, carried as `Error.code` on the existing
`Error{code,message}` envelope through every hop (harness translation → agentd → ABI → API →
frontend). There is no proto change. The vocabulary (`pkg/session/turnfailure.go`
`TurnOutcomeCodes`, shared fixture `pkg/session/testdata/turn_outcomes.json`):

| Code | Meaning | Who stamps it |
|---|---|---|
| (none) | completed | |
| `provider_error` | a provider error was observed; its verbatim reason rides | translation |
| `empty_completion` | zero parts, **no** error record, no abort | translation |
| `aborted` | a user stop | translation (the harness abort record) |
| `aborted_system` | the platform cut the turn (restart, OOM, the reaper) | agentd only |
| `interrupted_awaiting_input` | the turn ended with its question unanswered; the ask stays answerable | agentd only |

(`provider_policy_refusal` was added to the same table later.)

- **I-B1** `OutcomeFidelity`: every ended turn has exactly one outcome, and
  `empty_completion` occurs only when there was no content and nothing else was observed.
  "Empty assistant turn" is never the label for an outcome whose record was lost.
- **Field-loss audit:** every harness wire struct gets a decode-completeness test. Each key is
  either modeled or a documented drop (`TestV2StoreWire_EveryKeyModeledOrDocumentedDrop`).
- Translation never infers *who* aborted. Only agentd's interrupt/restart ledger knows that, so
  a harness `aborted` record stays `aborted` unless agentd stamps it `aborted_system`.
- The frontend renders one table (`frontend/src/lib/turnOutcome.ts`), with a label and a
  recovery hint per code.

### 3C. Pending input survives restarts

- **C1 Durable asks.** agentd persists every ask it projects (by event fold or by store seed)
  atomically with projecting it (`cmd/workspace-agentd/sessionstate/asks.go`,
  `pending-asks.json` on the workspace PVC, temp + fsync + rename). A torn or unreadable file
  degrades loudly to an empty, working store and never wedges boot.
- **C2 Reconcile on every generation change** (boot, harness restart). A durable ask missing
  from the fresh registry becomes **recovered**, unless agentd's own evidence (the asking tool
  part shows `completed`) says it was answered. A recovered ask is still pending and still
  answerable. The orphaned tool part is settled, the turn ends `interrupted_awaiting_input`,
  and the session is no longer BUSY. A synthetic absence-resolve (the lease diff,
  resolve-by-absence) never deletes a durable ask. Fail toward re-showing: a failed evidence
  read keeps the ask.
- **C3 Lost-input reaper.** agentd itself (never a client) detects a session stuck on input
  agentd never saw: two sweeps see the same stuck state, with a sweep interval between them.
  It then issues `SYSTEM_STUCK_INPUT` with the observed revision (§3A) and re-presents the
  tail tool's question as a recovered ask.
- **C4 Answer-resume.** Answering a recovered ask is never forwarded to the harness that lost
  it. agentd delivers **one** resume prompt that carries the question and the answer, with the
  idempotent inbox id `msg_answer_<id>`, so a second tab or a retry dedupes in the harness.
- **C5** (deferred): a deferred restart that waits for live asks. With C1/C2 an env/credential
  restart that proceeds is survivable, so this wasn't built.
- **#1732** (existing): a turn cut by a restart is re-prompted once, unless the user
  re-engaged after the cut.
- **Invariants:**
  - **I-C1** `InputNeverSilentlyLost`: a projected, unanswered ask is always pending, as
    `live` or `recovered`.
  - **L-C2** `RecoveredInputProgress`: answering a recovered ask leads to its resume.

## 4. Amendments

### 4.1 A1–A3: the gaps TLC found in 0081 as written (#2560)

Model-checking this note as written (`Design_TurnLifecycle.cfg`) holds I-A1, I-A2, I-B1 and I-C1
but finds three gaps. Each amendment is in the lane config and implemented (worklog 1554):

| Gap | Violated | Trace | Amendment |
|---|---|---|---|
| G1 | `NoDoubleResume` (added) | ask → restart → reconcile (recovered, `interrupted_awaiting_input`) → #1732 resumes the turn **without the answer** → answer → answer-resume: the turn is resumed twice | **A1:** #1732 does not resume a turn that ended `interrupted_awaiting_input`; that turn's resume belongs to the answer (`turnResumeSupervisor.awaitingInput` = `Authority.HasDurableAsk`) |
| G2 | L-C2 `RecoveredInputProgress` | recovered ask answered (row deleted, resume queued in memory) → restart → no resume, ever | **A2:** answering marks the durable row `answered` (with the answer text) **before** the resume. The row is deleted only when the resume is admitted, and every reseed re-drives it; `msg_answer_<id>` makes the re-drive idempotent (`askStore.markAnswered`, `redriveAnsweredResumes`) |
| G3 | `AskBecomesAnswerable`, `NoStuckBusy` (added) | the harness drops a durable ask without a generation change agentd observes → BUSY forever, with the ask shown but not answerable (C2 doesn't run; C3 excluded durable asks) | **A3:** the reaper also recovers a **durable** ask missing from the live registry across two sweeps; the precondition then requires the live read to show no ask, rather than no pending input (`reapLostAsks`: N=2 gathers spanning ≥10 s, ask ≥30 s old, not `completed` in the store) |

The ask age check in A3 answers the model's R2 note: without the sweep interval, a question still
registering is reaped. The model relies on registration finishing within one sweep interval,
and a tail-part age check removes that timing dependency.

### 4.2 W1/W2: the PR-3 check/abort window (#2572)

PR-3 as first built checked the interrupt precondition under `a.mu`, released it, then called
the harness abort, and named the user's turn by a count of folded busy→idle edges.
`PR3_TurnLifecycle.cfg` fails `NoStaleUserAbort`, `SysActsOnCheckedState` and `NoDoubleResume`:

- **W1 admission lock.** A conditional interrupt (and the reaper) holds the session admission
  lock from its check until the harness abort returns, so no turn can start in the window. The
  system interrupt re-presents only if the revision (and reseed epoch and turn id) is still the
  one it checked. The production wait is bounded (`InterruptLockWait`, 3 s).
- **W2 per-turn identity.** `if_turn` changes on every new turn: `turnID` is bumped at each
  turn **admission** (busy rising, or a user message start while already busy, i.e. a prompt
  queued at a step boundary), never at idle. The live opencode 2.5.1 store showed 17 of 117
  turns with no idle record before the next prompt.

### 4.3 Every restart is observed (#2596, #2627)

C2 runs only on a generation change agentd sees. Keying generations on (child PID, in-process
restart epoch) missed a whole-container restart (an OOM kill takes the supervisor down too),
leaving the session BUSY with nothing running. The supervisor's per-boot id now rides every
status read, and the cut turn ends `aborted_system` (`NEG_RestartUnobserved.cfg` pins the old
signal as a `NoStuckBusy` counterexample).

### 4.4 Outside the model: the stop latch and the post-Stop resume hold

A USER stop that times out on the admission lock is latched, and the next turn to go busy is
aborted once. That is an owner-directed exception to I-A2, limited to a turn started by input
sent before the stop. Every USER stop also holds #1732 off for 10 minutes
(`sessionstate/stop_intent.go`, tsk-spatial-coach-picnics). See `spec/tla/README.md`,
TurnLifecycle, "Outside the model".

## 5. Delivery

| Slice | Scope | PR |
|---|---|---|
| §3A first slice | delete the client auto-abort | #2544 (worklog 1502) |
| PR-1 | decode the v2 message `error` record | #2547 (worklog 1504) |
| PR-2 | the §3B outcome taxonomy, end to end, plus the field-loss audit | #2558 (worklog 1516) |
| PR-3 | the §3A interrupt precondition (ABI, agentd, API, frontend), with W1/W2 | #2559 (worklog 1533) |
| PR-4 | §3C durable asks, reconcile, reaper, answer-resume, with A1–A3 | #2563 (worklog 1554) |
| PR-5 | a transient boot answer never latches a 2.x harness V1 (asks were never projected) | #2550 (worklog 1503) |
| model | `SessionTurnLifecycle.tla` (abstract fix) | #2545 |
| model | `TurnLifecycle.tla`: this note, A1–A3 | #2560 |
| model | `TurnLifecycle.tla`: the PR-3 window, W1/W2 | #2572 |
| follow-up | OOM mid-turn: `aborted_system`, busy cleared, restart counted | #2627 (#2596, worklog 1568) |

PR-3 and PR-4 waited for `TurnLifecycle.tla` to pass TLC.

## 6. Verification

`spec/tla/README.md`, section "TurnLifecycle.tla", is the record: the property table (with
the 0081 ids), the as-designed and PR-3-as-built counterexamples, the born-red mutations
R1–R4, the action → code map and the bounds. `MC_TurnLifecycle.cfg` runs in the CI lane
(`spec/tla/models.tsv`).

## 7. Not in scope

- C5 (a restart deferred while asks are live).
- The pi harness leg: its asks are re-surfaced, but answering a recovered pi ask is
  NotSupported rather than resumed.
- The session-level `ERROR` event: a session notice, not a turn outcome.
