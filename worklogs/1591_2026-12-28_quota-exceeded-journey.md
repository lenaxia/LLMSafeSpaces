# Worklog: quota-exceeded Playwright journey + chat quota error (coverage audit S11)

**Date:** 2026-12-28
**Session:** Board task `tsk-quixotic-outpost-rambles` (coverage audit S11, gap 10).
**Status:** Complete

## Objective

The audit found no quota-exceeded journey (`raw/frontend-e2e.md` §2b). The proxy's usage-quota gate (`checkProxyQuota`) refuses a send with 429 `{"error":"quota exceeded","event_type":...}`.

## Finding

`useChatStream` treated every 429 as the active-session cap:
- `AtCapBanner` showed "Session limit reached — retrying in 60s".
- At zero it called `clearAtCap`, which only hides the banner; nothing is re-sent.

So a user out of quota was told the wrong cause and promised a retry that never came. The fail-closed 503 (`quota check unavailable, please retry`) also surfaced as "The agent is not responding".

## Work Completed

- `useChatStream`: a 429 with `error == "quota exceeded"` sets a chat error naming the quota ("Usage quota reached (LLM token limit). Messages can't be sent until your quota resets. …") and no at-cap banner. The quota-check 503 is named. `ApiError.event_type` was added to the type.
- Unit tests: `llm_tokens`, `llm_request` and no event type each give a quota error, no at-cap state and one send. The 503 quota check is named.
- `tests/e2e/quota-exceeded.spec.ts` (route-mocked, the `queue-resend.spec.ts` setup):
  - a quota 429 shows the quota error and no session-limit banner;
  - after 2s it is still visible and exactly one prompt was sent;
  - it can be dismissed;
  - contrast case: the active-session 429 still shows "Session limit reached".

## Tests Run

- `vitest run src/hooks/useChatStream.test.ts`: 41/41 pass. `eslint` on the changed files: clean.
- Playwright was not run locally, because no browsers are installed and pod memory was above the 12 GB gate. The PR's CI `frontend-test` job is the evidence, plus a throwaway revert run (linked on the PR).
