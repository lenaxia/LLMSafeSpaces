# Operational triggers — running one for real

A trigger that fires once in a demo and a trigger that fires every
fifteen minutes for a month are different things. Four rules for the
second kind.

## Long runs are allowed; shorter is easier to reason about

Nothing forbids a fire whose gate or agent leg runs for a long time.
A short fire is easier to reason about, though: it finishes before the
next one is due, its `trigger_fires` entry tells the whole story, and a
failure is cheap to retry on the next interval. If a fire needs real
work, keep the gate small and let the agent leg or a workflow carry the
work, or split the job across fires with a marker file
(`gate-script-patterns.md`, pattern 3).

## Triggers survive pod restarts; processes a handler starts do not

The trigger is platform state. Its schedule, its gate script and its
fire audit outlive this pod: a suspended, rescheduled or restarted
workspace keeps firing. Anything a handler STARTS inside the pod does
not survive: a background process, a `nohup` server, a watcher loop
or a child it forgot to wait for dies with the pod and is never
restarted. Every fire starts from scratch. Keep state in files under
`/workspace` (the persistent volume) and re-derive everything else on
each fire. Never assume an earlier fire left something running.

## Do not hard-code platform-internal paths

Handlers and prompts should name only paths you own: your files under
`/workspace`, and the documented pod paths the tool descriptions
point at. Platform-internal paths (runtime sockets, credential files,
config staging dirs, other `/sandbox-runtime/...` internals) are
implementation details and may move in any release; a trigger that
reads them breaks without warning. If you need something the platform
holds, use the platform tool or API for it. These docs live at
`/sandbox-runtime/docs/`; reading them is fine, depending on their
layout from a gate script is not.

## A trigger should not delete itself

Do not call `trigger_delete` on the firing trigger from its own agent
leg, and do not write a gate that tries to remove it. A self-deleting
trigger erases the fire audit you would use to find out what happened,
and it races the fire still in flight. For one-shot or "until done"
work, return `proceed=false` once the work is done (a marker file
records it), or disable the trigger with `trigger_update`
(`enabled: false`) and let a person or an orchestrator delete it
later.
