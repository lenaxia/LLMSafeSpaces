# Worklog: Remove the client auto-abort (it killed live turns right after an answer)

**Date:** 2026-12-27
**Session:** Root-causing the "Session was interrupted while waiting for your input" banner and the "Turn failed: generation produced no content" failure in session rational-abbey-wiggles. This PR is the first slice of design 0081 §3A: delete the frontend auto-abort.
**Status:** Complete

---

## Objective

The user saw "Session was interrupted while waiting for your input…" and "Turn failed: generation produced no content (empty assistant turn)" about 2 seconds after answering an agent question. This PR finds the cause and removes the client-side destructive decision that produced it.

---

## Work Completed

### Live evidence (workspace `091fa3f6`, opencode session `ses_d517bb4a7ffexaedDHQhrp0AJ3`, times in PT on 2026-12-26)

| Time | Evidence | Source |
|---|---|---|
| 20:47:33.9 | An assistant step asks a `question` | opencode `GET /api/session/:id/message` in the pod (v2 store) |
| 20:49:03.77 | The question tool completes with the user's answer | the same store (`state.time.completed`) |
| 20:49:04.26 | The next step `msg_2b5d4aef9…` starts | the same store |
| 20:49:06.005 | `POST /api/v1/workspaces/091fa3f6…/sessions/rational-abbey-wiggles/abort` from the iPhone, request_id `3384cde8…` | API log (Loki), frontend tunnel-sidecar log |
| 20:49:06.08 | The step ends with `content:[]` and `error:{type:"aborted","message":"Step interrupted"}`; the idle record reads `outcome:"interrupted"` | the v2 store |

agentd logs no abort at that time, and the pod had 0 restarts since 19:42. The abort came from the browser.

### Root cause

`ChatPage.tsx`'s auto-abort effect armed when all of these held:
- the cached history's last assistant message had a `question` or `permission` tool in state "running";
- the fold said BUSY;
- the fold's `pendingInputs` and the provider prompt store were empty;
- a snapshot had been received after mount.

After a 1.5s dwell it called `abortSession` and showed the banner. Answering a question produces exactly that state: the input leaves the fold, the resumed turn is BUSY, and the cached history (staleTime 10s) still shows the tool running. Every answered question opened that window, and a slow history refetch (mobile) let the timer fire. Only a send reset the dwell. Worklog 0753 fixed earlier races in the same effect, and this is the recurrence that design 0081 treats as a class: the client must never decide that a session is stuck.

### The change

- Deleted the auto-abort effect, its refs (dwell anchor, last history, mount stamp, snapshot stamp, has-aborted flag), the `sessionWasInterrupted` state and its banner, and the send path's anchor reset.
- A session that is really stuck on lost input now waits for the user's Stop until agentd's revision-guarded lost-input reaper lands (design 0081 §3C, PR-4).

---

## Key Decisions

- **Pure removal, no gating.** Any client-side "stuck" verdict reads a view that can be stale, so the decision moves to agentd (design 0081 §3A). The cost: a session whose question really was lost to a harness restart stays BUSY until the user presses Stop, and that's accepted until PR-4.
- **The other client aborts are left for PR-3:** the composer Stop, Force Stop and the Sidebar abort are user-initiated. PR-3 adds the `if_turn_id`/`if_revision` precondition to them.

---

## Blockers

None.

---

## Tests Run

- `npx vitest run src/pages/ChatPage.reconnect.test.tsx`: 4/4 pass. The pins:
  - stuck-looking question: no abort;
  - stuck-looking permission: no abort;
  - the incident shape, a just-answered question whose cached history is running but whose server history is completed: no abort.

  Against origin/main's `ChatPage.tsx` all three fail (abort called). That's the born-red check, run by swapping the file in a scratch copy.
- `npx vitest run` (the full frontend suite): see the PR.
- `npx tsc --noEmit`: clean. `npx eslint` on the touched files: clean.

---

## Next Steps

- PR-1: decode the v2 message `error` record (aborted → the abort marker, other types → the verbatim provider error).
- PR-2: the outcome taxonomy, end to end (design 0081 §3B).
- PR-3 (rest): the server-authoritative interrupt precondition.
- PR-4: durable asks, the lost-input reaper, and answer-to-resume. PR-3 and PR-4 wait for the TLA+ model `TurnLifecycle.tla` to pass TLC.

---

## Files Modified

- `frontend/src/pages/ChatPage.tsx`
- `frontend/src/pages/ChatPage.reconnect.test.tsx`
- `worklogs/1502_2026-12-27_remove-client-auto-abort.md`
