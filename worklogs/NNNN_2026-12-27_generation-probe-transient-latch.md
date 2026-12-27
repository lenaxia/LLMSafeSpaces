# Worklog: The generation probe latched a 2.x server as V1 for the process lifetime

**Date:** 2026-12-27
**Session:** Design 0081 PR-5. Workspace `e845e1d1`, session `crimson-persimmon-rambles`: a `question` rendered as raw "[Tool: question] Input: {...}" text with no card, and the session was blocked. The same pod also logged presence publication 400s.
**Status:** Complete

---

## Objective

Find why a live 2.x question never became pending input, fix that class, and fix the presence 400s on the same pod.

---

## Work Completed

### Live evidence (pod `e845e1d1-93e2-452a-90d2-5333965f4d43-3158d13f`, 2026-12-26 PT)

| Time | Evidence | Source |
|---|---|---|
| 21:23:19 | `opencode started`, then in the **same second** `opencode server generation resolved: 1.x (V1 routes — the mixed-fleet posture)` | agentd log |
| 21:23:19 onward | Every few seconds: `decode session/status: invalid character '<'`, `readyz refresh failed … '<'`, `failed to fetch connected providers … '<'` | agentd log |
| 21:32 | `/api/info` returns `{"version":"2.5.1",…}` (JSON); `/question`, `/session`, `/global/health` return the HTML web shell; `/api/form` lists a live `frm_2b5fa7619001…` for `ses_d4a0af363ffe…` | opencode, probed in the pod |
| 21:25 onward | `presence: publication chunk failed … status 400 … presence row state outside vocabulary`, 30 times in 40 minutes | agentd log |

### Root cause 1: a transient boot answer latched for the process lifetime

`probeServerGeneration` treated **any** non-200, and any 200 without a JSON version, as a definitive "not 2.x". `pinServerGenerationWhenKnown` latched the first definitive answer and never probed again. The fold's ask-surface pin (`ocAskGeneration.v2`) did the same.

A 2.x server that answers its boot window with a 5xx or the HTML shell got latched V1. Every arm then took V1 routes against 2.5.1 and read the HTML shell:
- the `/event` SSE;
- `/session/status`;
- `/question`;
- `/global/health`.

The `form.created` event was therefore never seen, no ask was ever projected, and the frontend fell back to rendering the tool part as raw text.

### Root cause 2: a presence row with an empty state poisoned the whole publication

`newSessionRecord` leaves `PresenceState` empty, and only the fold's transition accounting sets it. A record created by a path that skips that accounting (on this pod, every session, because the V1 latch delivered no events) published state `""`. The board writer validates the whole chunk and refused it with a 400, so **no** session's presence ever landed.

### The changes

- `probeServerGeneration`: a 5xx is **indefinite**, the harness's own boot window, and never a verdict.
- `pinServerGenerationWhenKnown`:
  - 2.x JSON latches at once;
  - V1 evidence must hold, unbroken, for `generationV1Confirm` (10s) before V1 latches;
  - an indefinite answer resets the V1 clock.
- `reverifyServerGenerationWhileV1`: a V1 or unresolved latch is re-probed every 30s for the life of the process, and flips the client and the process latch to 2.x as soon as `/api/info` answers versioned JSON. `main` and `sidecar_mode` now run `resolveServerGeneration`, which is the boot resolution followed by the lifetime re-verify.
- `ocAskGeneration.v2`:
  - converges when the process latch is 2.x;
  - 2.x is the only final verdict;
  - V1 evidence is held and re-probed at most every 30s.
- `presenceRowLocked` (new) is the ONE row builder behind both the production publisher (`publicationBatchLocked`) and the diagnostics snapshot (`collectPresenceLocked`). An unaccounted record publishes `unknown` with state_since = now, the boot rule's honest shape, and never a state outside the vocabulary. The publisher's dirty/republish checks compare the rendered state.

---

## Key Decisions

- **V1 is still supported.** A real 1.x server answers the HTML shell steadily, so it still latches V1 after 10s. It just isn't trusted on a single answer.
- **The re-verify flip uses the existing mid-flight flip contract.** That's the boot window's own: every arm reads the generation per call (`serverGenerationV2()`, `gen.v2(ctx)`, and the process latch at seam construction).
- **The presence fix is in the shared row builder, not at record creation.** Both publication surfaces render through it, so no future record-creation path (for example `RegisterDeliverySession` before a first harness event) can reintroduce the 400.

---

## Blockers

None. The live pod stays V1-latched until its agentd restarts. Its pending form can be answered through opencode's own `POST /api/session/:sid/form/:id/reply`, the same call agentd's answer path makes.

---

## Tests Run

- **Review round 1** (AI reviewer, CHANGES_REQUESTED, all four fixed): the publisher path missed the presence mapping, the pin was on the diagnostics surface, the test boot window raced the poll cadence (now wall-clock based), and three comment blocks were stale.

- **New pins**, all red against origin/main and verified by swapping the fixed files out in a scratch copy:
  - `TestProbeServerGeneration_5xxIsNotAVerdict`;
  - `TestPinServerGeneration_BootWindowHTMLThen2xLatches2x`;
  - `TestPinServerGeneration_BootWindow503Then2xLatches2x`;
  - `TestOCAskGeneration_V1EvidenceIsReprobed`;
  - `TestPublicationBatch_UnaccountedRecordPublishesUnknown`, driven through `PresencePassForTest` against a recording sink (the rows that reach the wire), plus the snapshot twin;
  - `TestResolveServerGeneration_V1LatchReverifiesTo2x`, which is new behavior (the function didn't exist).
- The existing `TestMain_*` generation pins pass unchanged, including "1.x HTML shell latches V1" under the shortened test tunables.
- `go test -short -race -timeout 900s ./cmd/workspace-agentd/...`: see the PR.

---

## Next Steps

- Design 0081 PR-4: a question tool running with no projected ask is re-presented from the tool input (the lost-input reaper). That covers this raw-text shape, whatever the cause.

---

## Files Modified

- `cmd/workspace-agentd/server_generation.go`
- `cmd/workspace-agentd/sessionstate_wiring.go`
- `cmd/workspace-agentd/main.go`
- `cmd/workspace-agentd/sidecar_mode.go`
- `cmd/workspace-agentd/server_generation_test.go`
- `cmd/workspace-agentd/sessionstate/presence.go`
- `cmd/workspace-agentd/sessionstate/presence_unaccounted_internal_test.go` (new)
- `worklogs/NNNN_2026-12-27_generation-probe-transient-latch.md`
