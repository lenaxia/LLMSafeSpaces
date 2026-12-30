# Triggers — gate scripts and running triggers

**Purpose.** How to write a trigger that behaves well for months: the
inline gate script (`script` on `trigger_create`) that decides, before
any LLM call, whether a fire proceeds, and the operational rules for a
trigger that keeps firing.

**When to read.** Before your first `trigger_create`, before adding or
changing a gate script, and when `trigger_fires` shows fires you did not
expect (skipped, failed, or auto-disabled).

**Files, in reading order:**

1. `gate-script-patterns.md`: external polling, conditional requests,
   marker-file dedup, failure posture (quiet on transient external
   errors, loud on your own bugs), self-contained prompts, and a full
   worked example.
2. `operational-triggers.md`: run length, what survives a pod restart,
   which paths to depend on, and why a trigger should not delete itself.

**Related:** `../workflows/idempotency-and-gates.md` covers re-fire
safety when the trigger fires a workflow instead of a routine.
