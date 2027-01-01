# Resume: a story whose recorded PR merged is not re-dispatched

2027-01-01 · branch `fix/resume-merged-pr` · tsk-fallow-dune-slogs

Owner report, thread 149.

## Problem

Story 28 got a fresh worker after its work had merged. The story was
paused, its lease lapsed while it was paused (LAPSE accounting), and the
sweep requeued it to backlog, where the paused flag parked it.
`ResumeTask` (`pkg/board/pause.go`) cleared the flag, so the row went
back into the claim pool (`candidateSQL`, `pkg/board/engine.go`) and the
next claim started a new worker on work that had already landed.

## Change

- `pkg/board/resume_merged.go`: before the pause lifts on a row that
  would go back to the pool (backlog, or `in_progress` with a lapsed or
  NULL lease; never wrap-ups), the board reads the story's recorded PRs,
  in this order:
  1. the `pr:N` tag;
  2. the salvage pointer's PR (`123`, `#123`, or a `…/pull/123` URL);
  3. the latest `wait_declared` event with a `pr_merged`/`ci_green`
     condition.

  It then asks the PR host (`PRDriftSource`) about each one. If one is
  merged, the resume refuses with `GuardAlreadyMerged` (409
  `already_merged`), the story stays paused, and a
  `resume_held_merged` audit event records the PR, which record matched,
  and its URL.
- `ResumeOptions{Rerun}` is the explicit re-run. It skips the check, and
  the `resume_task` event records `rerun: true`. It is wired through the
  REST body, the pod seam, the external MCP and agentd
  `board_resume_story` (`rerun`), the Go SDK (`ResumeTaskRerun`), the
  TypeScript SDK and OpenAPI. The frontend error catalogue gains
  `already_merged`.
- Cases where today's behaviour is kept (the board never guesses):
  - no PR record;
  - no PR host installed;
  - a host error (logged);
  - a live held claim;
  - epic and project resume.

## Close-as-done

The sibling story's manual close (tsk-outland-dune-sweeps, PR #2802) has
not landed on main, so the hold leaves the story paused with a reason
instead of closing it. Once #2802 lands, the manager closes the held
story with the manual close.

## Known gap: no PR host in production

`api/internal/app/app.go` does not install `WithPRDriftSource` (RC2 drift
is dark in production too). Until a git-host source is wired, the check
cannot see a merge in production and every resume behaves as before.
The PG tests exercise the check through the fixture host. Wiring a
production host is a separate change: it needs repo and credential
config, and it would also turn on RC2.

## Model

`spec/tla/ResumeDispatch.tla` (`MC_ResumeDispatch`, 2,704 distinct):
`HoldSound`, `HoldNeedsRecord`, `HeldStaysParked`. The counterexample
regression `NEG_ResumeNoMergedCheck` (the check removed) reproduces
story 28's trace: Claim → Record → Merge → Pause → Lapse → Resume.

## Tests

`pkg/board/resume_merged_integration_test.go` (PG suite, both pools)
covers:

- a merged tag holds the story and the pool serves nothing;
- `rerun` dispatches it;
- no record resumes as today (the host is never asked);
- open or unknown PRs resume;
- the salvage PR is found;
- the wait reference on a lapsed claim is found;
- a live claim continues.

`pkg/board/resume_merged_test.go` unit-tests the salvage-PR parser and
the pool predicate. The MCP table gains a `rerun` case.
