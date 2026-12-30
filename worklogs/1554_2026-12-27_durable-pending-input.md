# Worklog: Pending input survives restarts (design 0081 §3C, PR-4)

**Date:** 2026-12-27
**Session:** agentd persists every ask it projects, re-surfaces the ones a restart lost, and answering one resumes the session.
**Status:** Complete. This implements `spec/tla/SessionTurnLifecycle.tla`'s (#2545) `PendingInputNotLost` and `NoStuckBusy` legs; mutation M4 (no persistence) is RED in the model.

---

## Objective

A question or permission lives only in the harness's memory (opencode's ask registry). Every harness or pod restart lost it:
- deferred `env_secrets_changed` (2026-12-26 8:12 PM PT);
- credential reload;
- OOM;
- drain/restartGeneration;
- graceful delete;
- Spot moves.

The reseed rebuilt the projection from the empty registry, so the card vanished, and an answer to it was dropped silently (`resolveByAbsence`).

---

## Work Completed

- **`sessionstate/asks.go`** is the durable ask store: `pending-asks.json` beside the seq cursor on the workspace PVC, written atomically with temp + rename.
  - It records each projected ask, whether it arrived by event fold or by store seed.
  - A torn file degrades loudly to empty and never wedges boot.
- **Recovery at every reseed** (boot and generation change):
  - durable asks the fresh registry doesn't hold are candidates;
  - agentd's own evidence (`AskToolFinished`: the asking tool part **completed**) separates an answered ask, whose resolution event was missed, from a lost one. An answered ask is forgotten, never resurrected. "Errored" never counts as answered, because the zombie sweep settles orphaned parts to error;
  - the kept asks are re-projected as seq-assigned `INPUT_REQUEST` events with `metadata["llmsafespaces.recovered"]` (the first-asked time), so every client and every API replica renders the card again.
- **The lease diff never absence-resolves a recovered ask.** Absent from the live registry is exactly what a restart looks like.
- **Answering a recovered ask** (`actAnswer`): it's never forwarded to the harness that lost it.
  - `AnswerResumer` (wired to `OpenCodeClient.ResumeTurn`) delivers ONE resume prompt with the idempotent id `msg_answer_<id>`, so a second tab or a retry dedupes in the harness inbox. The prompt carries the question and the answer.
  - The ask is then resolved and forgotten.
  - Only a re-surfaced ask resumes. A same-generation harness 404 (a stale second click, the #2127 deny bound, an expired ask) keeps the S6 resolve-by-absence semantics.
- **What deletes a durable ask:** a harness-attested resolution, agentd's own completed answer path, a user stop (it abandons the turn's asks), or the reseed's evidence. A synthetic absence-resolve (the lease diff, resolveByAbsence) never does.
- **Verified on the real opencode v2.5.1 binary** (a local throwaway run: a mock provider asks a `question`, opencode is stopped and restarted on the same data dir, with an SSE tap on `/api/event`):

  | Stop | `/api/form` after restart | Event at shutdown | Asking tool part in the store |
  |---|---|---|---|
  | SIGTERM (graceful) | empty | none (no `form.cancelled` or `form.replied`) | `error {type:aborted, "Interaction cancelled because the location shut down"}` |
  | SIGKILL (OOM) | empty | none | `running` |

  - No resolution event fires, so the durable ask is never forgotten.
  - Neither part state is `completed`, so the evidence check re-surfaces the ask in both shapes.
  - This is binary behavior: re-check it on each opencode bump.

---

## Key Decisions

- **Evidence over revision.** Per the model's M1, a revision alone can't tell "answered" from "lost", so the recovery reads the asking tool part's status from the harness store.
- **Fail toward re-showing.** A failed evidence read keeps the ask: a duplicate card is recoverable, a lost question isn't.
- **Shipped later in this PR** (superseding an earlier version of this list): the lost-input reaper (`reapLostAsks`, TurnLifecycle A3, with W1 from #2572), and the `interrupted_awaiting_input` outcome on the re-surfaced ask (`RecoveredOutcomeMetadataKey`, detail `lost_input_recovered` or `harness_restart`).
- **Not in this PR:**
  - **A deferred restart waiting for live asks (C5).** With recovery, an env/credential restart that proceeds is survivable.
  - **Stamping `aborted_system` / `interrupted_awaiting_input` on the assistant MESSAGE itself.** That needs the agentd interrupt/restart ledger (follow-up).
  - **The pi leg.** It wires neither seam: its asks are re-surfaced, and answering one is NotSupported rather than dropped.

---

## Blockers

None.

---

## Tests Run

- **Updated:** `TestProjection_QuestionPermissionLifecycle`'s reseed step now expects the lost ask (pm1) re-surfaced as recovered alongside store truth, and never the harness-resolved one (q1). This is the intended contract change.

- **New `sessionstate/asks_internal_test.go`:**
  - a harness restart re-surfaces the lost ask with the marker, and the lease diff keeps it;
  - an agentd restart (a new authority over the same directory) re-surfaces it from the durable store;
  - answering a recovered ask resumes once with the idempotent id, the prompt carries the question and answer, the harness is never called, and the ask is resolved and forgotten;
  - an answered ask (tool part completed) isn't resurrected;
  - a user stop abandons the asks.
- **Born-red:** with re-surfacing neutralized, the first three fail. They pass with the fix.
- `go test -short -race -timeout 900s ./cmd/workspace-agentd/...`: see the PR.

---

## TurnLifecycle.tla (#2560) amendments A1–A3

Thread 221's model of design 0081 found three gaps (G1–G3) that #2545 doesn't cover. All three amendments are implemented, each with a test that fails without it:

| Gap | Property | Amendment | Code | Test (red without it) |
|---|---|---|---|---|
| G1 | NoDoubleResume | **A1:** the #1732 auto-resume skips a turn whose session holds an unresolved durable ask (it ended INTERRUPTED_AWAITING_INPUT; the answer resumes it) | `turnResumeSupervisor.awaitingInput` = `Authority.HasDurableAsk` (main + sidecar) | `TestTurnResume_SkipsATurnThatEndedAwaitingInput` (plus `…StillResumesWhenNoAskIsPending`) |
| G2 | L-C2 RecoveredInputProgress | **A2:** a recovered ask's answer is persisted (`answerText`) BEFORE the resume, and the row stays until the resume is admitted. Every reseed, including a fresh process's boot, re-drives it with the idempotent `msg_answer_<id>` | `askStore.markAnswered`, `redriveAnsweredResumes` (deferred in `Reseed`) | `TestAsks_AnswerSurvivesAnAgentdRestartBeforeTheResumeIsAdmitted` |
| G3 | AskBecomesAnswerable, NoStuckBusy | **A3:** the lost-input reaper on the lease gather. It acts on a durable ask the live registry lacks across N=2 consecutive gathers spanning at least 10s, with the ask at least 30s old (the tail-part-age check, so a question still registering is never reaped), and not shown COMPLETED in the harness store. agentd stops a BUSY stuck turn with its own `SYSTEM_STUCK_INPUT` interrupt, guarded by the revision it observed (I-A1), then re-surfaces the ask as recovered. A harness 404 on a durable ask is now answered by resuming, while a reject still abandons it | `reapLostAsks` (lease.go → asks.go); the `actAnswer` 404 arm | `TestAsks_ReaperRecoversAnAskTheHarnessDroppedWithoutARestart`; `TestAsks_ReaperNeverReapsAnAskStillRegistering` (the age guard, the model's R2) |

## TurnLifecycle.tla #2572 (check-then-act): reaper W1

The reaper holds the session admission lock (TryLock; a session mid-admission is skipped until the next gather) from its re-check, through the harness abort, to the re-present. It re-presents only if, under the lock, the ask is still durable, unanswered and not recovered, no reseed ran (`reseedEpoch`), and no new turn started (`turnID`, from PR-3's W2). That closes 221's trace: the reaper check passes, a restart lands, the reconcile re-presents the ask, the user answers, the answer-resume starts, and a late reaper abort plus re-present would bring back the answered ask.

- Test: `TestAsks_ReaperDoesNotActAfterAReseedInsideItsWindow`. Written while local Go runs were on hold, so CI is its first run; its fails-without-the-fix check is still to be done.

## Review r3 fixes (each test verified red without its fix)

- The recovered-answer resume and the reseed re-drive ride the answer deadline budget, with the same typed retryable DeadlineExceeded and `answerBudgetExceeded` count as the forward path: `TestAct_AnswerRecovered_SlowResumerSurfacesBudgetDeadline`.
- `persist` fsyncs the temp file before the rename and the directory after it (the cursor.go discipline): `TestAsks_PersistSyncsBeforeRename`.
- An unreadable store file degrades to a functional empty store, like a torn one, never a nil store: `TestAsks_UnreadableStoreFileKeepsTheStoreFunctional`, `TestAsks_TornFileDegradesToEmptyAndBoots`.
- Recovery's unhappy shapes: an evidence-read error keeps the ask; a session gone from the seeds forgets it: `TestAsks_RecoveryEvidence_UnhappyShapes`.
- The outcome counters ride the metrics snapshot and export as `llmsafespaces_durable_asks_total{outcome}`: `TestAsks_OutcomeCountersRideTheMetricsSnapshot`.
- The reaper W1 window test (`TestAsks_ReaperDoesNotActAfterAReseedInsideItsWindow`) is now verified red with the under-lock re-check removed.

## Review r4 fixes (each test verified red without its fix)

- The recovered-answer resume and its re-drive take the session admission lock (bounded by the answer budget; past it the answer is refused retryable and not recorded). The reaper holds the same lock from its re-check through its abort, so its abort can never land on the turn an answer just resumed: `TestAsks_ReaperAbortDoesNotKillAResumedTurn`.
- `AskToolFinished` read the asking tool part by its PART id, but an ask's ToolRef carries the CALL id (V1: `prt_…` vs the call id), so the part was never found and every answered ask would have been re-surfaced. The closure is now `askToolFinishedFrom` and matches the call id: `TestAskToolFinished_ReadsTheAskingToolPartByCallID`, driven through the fake harness store (completed → answered; running or error → lost; empty ref or missing message → no evidence).

## Review r5

The recovered answer re-checks the ask under the admission lock (TurnLifecycle's `AnswerRecovered` is enabled only while the ask is durably recovered). A stop that retires the asks while the answer waits for the lock wins, and the late answer is refused with FailedPrecondition instead of resuming the stopped session: `TestAsks_AnswerAfterAStopRetiredTheAskNeverResumes`, which fails without the re-check.

## Review r6

A user stop drops the session's OPEN asks but keeps an answered row whose resume was not yet admitted, matching TurnLifecycle's `UserKill` (which preserves `durable = "answered"`) and the `RecoveredInputProgress` liveness: the committed answer is re-driven at the next reseed. `TestAsks_StopAfterAnUnadmittedAnswerStillDelivers`, which fails without the fix.

**Stacking:** this branch now builds on PR-3 (#2559), which supplies the revision and `InterruptAction{reason, if_revision}`.

---

## Next Steps

- The agentd interrupt/restart ledger, to stamp `aborted_system` / `interrupted_awaiting_input`.
- A frontend "asked before a restart" note on a recovered card.

---

## Files Modified

- `cmd/workspace-agentd/sessionstate/asks.go` (new), `asks_internal_test.go` (new)
- `cmd/workspace-agentd/sessionstate/{authority,projection,lease,actions}.go`
- `cmd/workspace-agentd/sessionstate_wiring.go`
- `worklogs/1554_2026-12-27_durable-pending-input.md`
