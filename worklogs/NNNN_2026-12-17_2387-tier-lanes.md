# Worklog: the harness-behavior tier lanes, leg 1 (#2387)

The REV-2 contract's §6 names three run tiers and a lane task
(`tsk-ivory-musket-generates`) to wire them. This landing is the
lane's FIRST leg: the tier-1 battery as a named make target + the
`tests/harness/` suite home with its placement + construction
discipline documented.

## What lands

1. **`make harness-behavior-tier1`** — the §6 tier-1 column as ONE
   named gate: the per-behavior mocked pin families in their owning
   packages (B1: the 2257 admission-redelivery + the 2118 usagestream
   lane pins + provider-429 exhaustion; B2: turnfailure; B3: the D9
   vocab matrix + busy-settle 1722; B6: the eventbroker
   message-integrity + user-broker ring family; B7: the pi turntail
   taxonomy + the sessionstate reseed family + the parity gates + the
   third-harness embedding proof). Verified first-name-true: every
   `-run` pattern matched real pins on this head (the first draft
   matched nothing on three legs — a named gate that runs nothing is
   the silent-green class; fixed before landing, all legs green).
2. **`tests/harness/README.md`** — the suite home: the four queued
   real-LLM suites (B3/B4/B5/B6, their stories), the tier-2/3
   discipline (SKIP-flagged per leg on absent `LLM_*` credentials with
   the skip NAMING the flag — governance rule 5; the budget caps from
   the #2387 posted decision failing loudly), and the construction
   notes: the wiring precedent (the agentd e2e envs), the importable
   pieces, and the rule that per-harness doubles are the ADAPTERS'
   domain (export from `pkg/agent/{pi,opencode}`), never suite-local
   fakes — the ONE-implementation rule's spirit.

## Deliberately not done here

- The tier-2/3 targets + the nightly workflow + the release-gate
  wiring — they land WITH the first real suite (a target with nothing
  to run is not a lane).
- The suites themselves (B3/B4/B5/B6) — charters, each with born-red
  legs; the fleet's board carries them as their stories.

## The state of "Rev-2 done and proven"

- The contract: landed (REV-2, #2389).
- The TLA+ protocol proofs: SprintBoard landed (#2384, TLC 30,103
  states first-hand); SessionProp + GenerationBreaker extensions in
  the fleet's queue.
- Tier-1 (mocked): now a named battery, green.
- The live incident class: the workers-stopping root cause fixed,
  released in v0.44.52, verified live (the sweep completes on the oc
  2.4.5 fleet).
- Remaining: the four real-LLM suites + the tier-2/3 lanes — the
  charters above.

## The r1 round (the review's findings folded)

The r0 review caught a half-dead pattern — `TestMessageIntegrity`
matched no test on this head (the §6-named file's test is
`TestSSEReplayOrdering`), so the B6 leg stayed green on its other
alternative while silently skipping the message-integrity family: the
silent-partial-green class, subtler than the r0 fix (the empty-match
legs were VISIBLE as `[no tests to run]`; a half-match is invisible).
Folded:

1. The B6 pattern re-pointed to `TestSSEReplayOrdering|TestUserBroker`
   — mechanically verified: `-v` shows the named test PASSING in the
   leg's own output.
2. The two unwired §6 families added as legs (the advisory): B5's
   compact-arm pins (`TestSeamClient_CompactionCapable|…SessionSummarize|…CompactRidesTheSlowDoer`,
   7 pins) and B8's CountMessages cursor-walk convergence pins
   (`TestAdapter_CountMessages`, 4 pins) — the battery now covers the
   full §6 tier-1 column's Go families.
3. `-timeout 600s` on every leg (the README-LLM hard rule).
