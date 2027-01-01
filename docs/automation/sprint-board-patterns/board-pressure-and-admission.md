# Board pressure and admission — why ready stories wait, and what to do
<!-- pattern: slug=board-pressure-and-admission; doc=board; use-case=mechanics; nodes=none; wiring=none -->
Description: How the Sprint Board's workspace pressure gate defers new claims when the pod runs short of CPU, memory, or disk, where that shows, the notices the manager receives, and how to reopen admission.

## The gate

Every new claim into a workspace — a story claim, a re-claim, a reviewer
spawn — first asks the workspace's **pressure gate**. The pod reports its
CPU, memory, and disk use every ~30s. The gate **defers** new claims while:

- CPU, memory, or disk is at or above 90% (each reopens only below its exit
  mark: CPU 75%, memory 80%, disk 85% — hysteresis, so a pod on the
  boundary does not flap);
- available memory is below the spawn-admission floor (min(15% of the
  limit, 8 GiB)); it reopens above floor + 25% of the limit;
- the pod cannot read its own memory (a blind reporter never counts as
  "no pressure").

Deferral is quiet for the story: it stays ready, no attempt burns, and
in-flight claims are **held** (a starved worker is never read as wedged).
The board announces an episode once the gate has deferred continuously for
about a minute, and clears it once admission has stayed open for two
minutes (an episode lasts at least five).

## Where it shows

- `board_health` carries a top-level **`pressure`** block: `active`,
  `deferring`, `since`, `deferring_seconds`, `cpu_pct` / `memory_pct` /
  `disk_pct`, `reasons`, `gated` (what is refused), `reopen_when` (the
  threshold per resource), `top_consumers` (disk), and
  `deferring_workspaces`. The healthy shape is `active: false,
  deferring: false`.
- `board_list`'s project row and every story read carry the same state
  (`pressure`, `waiting_on`).
- Operators: the alert `LLMSafeSpacesBoardPressureGateDeferring` fires
  when a workspace's gate has deferred for more than 10 minutes.

## The notices

The workspace's **manager lane** — every session holding a
`subscribe_board` edge on a project **or an epic** in that workspace's
projects — receives a board wake, whatever its events filter:

| Wake | When |
| --- | --- |
| `backpressure_started` | the episode starts (within a couple of minutes of the gate deferring) |
| `backpressure_continuing` | at most every 30 min while it lasts |
| `backpressure_cleared` | the gate lifts — admission reopened |

One wake per session per notice, even when it watches several epics.
Story-only watches do not receive it. The wake's detail names the
reasons, what is gated, the **reopen threshold**, and — for disk — the
**top space consumers** on the workspace volume (the largest entries
directly under `/workspace` and `/tmp`, measured by the pod while disk is
at or above its exit mark; "partial" means the measurement hit its budget
and the sizes are lower bounds).

## What to do

1. Read the notice (or the `pressure` block of `board_health`): which
   resource, and the reopen threshold.
2. **Disk:** free space under the listed paths — stale worktrees, build
   caches, scratch output under `/tmp`. The gate reopens by itself once
   disk drops below its exit mark (85%); nothing needs re-arming.
3. **CPU / memory:** do not add lanes. Lower the project's worker slots
   (`board_update_project`) or pause a project (`board_project_pause`)
   until the pod recovers.
4. Do not depose or fail slow workers during an episode: their leases are
   held on purpose, and lease aging resumes after the lift.
5. Ready stories are claimed on the next drive after the lift — no
   re-filing, no re-arming.
