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
  `already_merged`). If a PR is recorded but its merge state can't be
  read (no host installed, or a host error), the resume **fails
  closed** with `GuardMergeStateUnknown` (409 `merge_state_unknown`).
  A merged answer outranks an unknown one. Either way the story stays
  paused, and a `resume_held_pr` audit event records the PR, which
  record matched, `merge_state`, and the URL or reason.
- `ResumeOptions{Rerun}` is the explicit re-run. It skips the check, and
  the `resume_task` event records `rerun: true`. It is wired through the
  REST body, the pod seam, the external MCP and agentd
  `board_resume_story` (`rerun`), the Go SDK (`ResumeTaskRerun`), the
  TypeScript SDK and OpenAPI. The frontend error catalogue gains
  `already_merged` and `merge_state_unknown`.
- Cases where today's behaviour is kept (the board never guesses):
  - no PR record;
  - every recorded PR answered open;
  - a live held claim;
  - epic and project resume.

## Close-as-done

The sibling story's manual close (tsk-outland-dune-sweeps, PR #2802) has
not landed on main, so the hold leaves the story paused with a reason
instead of closing it. Once #2802 lands, the manager closes the held
story with the manual close.

## No PR host in production: fail closed (review round 1)

`api/internal/app/app.go` does not install `WithPRDriftSource` (RC2 drift
is dark in production too). The first cut treated "no host" as "resume
as before", which left story 28's path open in production. Review
(senior-sequoia-leaves) failed it. The hold now fails closed whenever a
PR is recorded and its merge state can't be read, so in production
every pooled resume of a story with a PR record holds as
`merge_state_unknown`, open PRs included, until a host is wired.
`rerun: true` is the way through. The stories that hold are exactly
the ones that may have landed work. `TestResumeMerged_NoHostRecordedPRHeldFailClosed`
runs story 28's path on a service with no host installed.

Wiring a production host is a separate change and stays a follow-up: it
needs repo and credential config, and it would also turn on RC2. With
a host, open PRs resume and only merged or unanswerable ones hold.

## Model

`spec/tla/ResumeDispatch.tla` checks `HoldSound`, `HoldNeedsRecord` and
`HeldStaysParked` in two configs:

- `MC_ResumeDispatch`: with a host, 2,704 distinct.
- `MC_ResumeDispatchNoHost`: no host, 3,136 distinct.

Both counterexample regressions reproduce story 28's trace
(Claim → Record → Merge → Pause → Lapse → Resume):

- `NEG_ResumeNoMergedCheck`: the check removed.
- `NEG_ResumeNoHostFailOpen`: no host, with an unreadable merge state
  letting the resume through (the first cut).

## Tests

`pkg/board/resume_merged_integration_test.go` (PG suite, both pools)
covers:

- a merged tag holds the story and the pool serves nothing;
- `rerun` dispatches it;
- no record resumes as today (the host is never asked);
- an open PR resumes;
- a host error holds fail-closed, and `rerun` overrides it;
- a merged PR outranks an unanswerable one;
- story 28's path with no PR host installed holds fail-closed, while a
  story with no record still resumes;
- the salvage PR is found;
- the wait reference on a lapsed claim is found;
- a live claim continues;
- a failed wait-record read (failpoint `resume.wait_record`) refuses the
  resume before any mutation: still paused, no `resume_task` event, the
  pool serves nothing; once the read recovers, the resume goes through.
  Born red: with the read error swallowed (warn-and-proceed) the test
  fails.

`pkg/board/resume_merged_test.go` unit-tests the salvage-PR parser and
the pool predicate. The MCP table gains a `rerun` case.
