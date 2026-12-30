# CI — event delivery

**Purpose.** The record of a CI fault class: pull-request pushes that
never got CI runs because the hosting provider dropped the push event.
It holds the evidence, the audit showing the repository's own workflow
config is not the cause, and the mitigations (manual re-dispatch, the
run watchdog).

**When to read.** When a pushed pull-request head shows no CI checks at
all (not failing, not pending, absent), before concluding CI is broken
or re-pushing in a loop.

**Files, in reading order:**

1. `ci-event-delivery.md`: the evidence register, the config audit, the
   tracing method, and the mitigation inventory.
