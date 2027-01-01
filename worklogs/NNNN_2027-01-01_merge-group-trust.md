# Worklog: merge_group trust for the self-hosted runners

**Date:** 2027-01-01
**Session:** Decide how merge-queue runs resolve the trusted runs-on expression
**Status:** Complete

---

## Objective

#2770 added `merge_group` triggers ahead of enabling the merge queue. Work
out how the shared trusted `runs-on` expression resolves for `merge_group`
and for the push to main after a queued merge, and make it safe.

---

## Work Completed

### Analysis

- **No error.** Every `github.event.pull_request.*` reference is behind
  `github.event_name == 'pull_request' &&`, and a missing field is null, so
  the expression stays valid on `merge_group`.
- **The old rule trusted `merge_group` by actor.** Queue runs and the push to
  main after a queued merge are attributed to `github-merge-queue[bot]`, which
  was not allowlisted, so in practice they resolved to hosted. But the rule
  would have trusted a merge group whose actor happened to be allowlisted.
- **Can fork code reach a merge group? Yes.** The repo is public with forking
  allowed, and the committed ruleset (`docs/ci/merge-queue-ruleset.json`)
  needs 1 approving review with no code-owner or author restriction. So an
  approved fork PR can be queued.
- **Can `runs-on` check every PR author in the group? No.** The
  `merge_group` payload carries head/base SHA and ref and the head commit,
  but not the PRs or their authors.

### Change

- `hack/ci-trusted-actor.sh`:
  - `merge_group` is removed from the actor-checked events, so it is never
    trusted.
  - `github-merge-queue[bot]` is added to `TRUSTED_ACTORS`, so the push to
    main after a queued merge is trusted. That runs main's code.
  - Expressions re-synced into every workflow.
- `tests/ghaworkflows/self_hosted_runners_test.go`:
  - Trust-table rows: `merge_group` resolves to hosted for the queue bot, the
    owner, a trusted bot and an untrusted actor. A push by
    `github-merge-queue[bot]` resolves to self-hosted.
  - Mutations, each caught by a row: re-admit `merge_group` with the actor
    check; trust it unconditionally; drop the queue bot from the allowlist.
  - The pinned allowlist is updated.
- `docs/ci/self-hosted-runners.md`: trust table updated.

---

## Key Decisions

- Merge-queue runs stay hosted until the event can be tied to trusted PR
  authors. That is the cost of taking fork PRs.

---

## Blockers

None.

---

## Tests Run

- `go test ./tests/ghaworkflows/`: every self-hosted test passes, including
  the trust table and mutations. The remaining failures are environment-only
  locally, plus the #2824 TLA pin that is already on main.

---

## Next Steps

- If the queue is ever limited to trusted authors (a ruleset or a
  required-reviewer rule), reconsider trusting `merge_group`.

---

## Files Modified

- `hack/ci-trusted-actor.sh`
- `.github/workflows/*` (synced expression copies)
- `tests/ghaworkflows/self_hosted_runners_test.go`
- `docs/ci/self-hosted-runners.md`
- `CHANGELOG.md`
