# Worklog — #2597: the nightly's hidden red rows, classified and fixed

Lane: `tsk-modest-sailboat-restricts` (coverage audit S4 follow-up; epic "Real-stack e2e follow-ups").
The 4-month-red e2e-nightly had hidden every downstream step. The all-steps probe
52152397089 listed these red rows: pi-chat, dev-preview, automation #1410/#1729/#1452/#1455/#1812/#1417,
and the relay drills (never run, because they are gated on us-70).

## Method
I used throwaway probe branches (`throwaway/2597-rows-probe`) with every step set to `continue-on-error`,
the drills ungated from us70, and a **separate concurrency group** so a probe never cancels the scheduled lane.
Each row was classified from probe evidence, then fixed, then re-probed:
52320186377 → 52340665920 → 52360472787.

## Classification
| Row | Class | Root cause |
|---|---|---|
| pi-chat | test + **product** | agentd is a native sidecar (initContainers); the containers-only AGENTD_HARNESS scan died silently under `set -e`. Once fixed, the seam gate is red: #2676 (product, owner triage). |
| dev-preview | test | `pkill -f` matched its own `sh -c` line (exit 143); `wait_new_pod`/`pod_uid` were used before definition; a fixture readiness race (curl exit 7). |
| #1410 | test | the `jq '.f // empty'` false-swallow (R4d/R10/R11c); R10's patch predates #2295; R10 read `.actionResult`, but the drain writes `.result`. **Green** in probes 2 and 3. |
| #1729 | test | the seed inserted a workspace for a user missing from `users`. **Green.** |
| #1452 | test + **product** | it read webhook creates with bare `.id` (the response is wrapped); `captureMode:"errors"` is invalid. Remaining red: #2677 (routine retry on opencode 2.x → 409). |
| #1455 | test + **product** | the echo pod lacked the full relay-router egress labels. Product: `loadSecretsEnv` never parsed the `export NAME='v'` format, so `{{secrets.*}}` never resolved (#2678, **fixed here**; green in probe 3). |
| #1812 | test | a non-UUID WS_BASE, an invalid bash expansion, and `.sessions` read from an array response. **Green.** |
| #1417 | test + **product** | waited for a nonexistent `Ready` phase; shared WS_BASE; missing egress labels; the mock served no `/models` catalog (#1575); bare `.id`; a target-less routine. Remaining red: #2677. |
| relay-only drill | test | `cycle_pod` never proved a fresh pod. **Green** in probes 2 and 3. |
| rogue sweep | **product** | security-class finding on the relay-only path — reported to the orchestrator out of band (not detailed here). |
| M2 fallback | test premise | the deleted handoff Secret is re-staged in the same second (probe-3 diag), so the "tear" never holds. Needs owner input on the right tear. |

## Product fixes in this PR
- **#2673**: PostgreSQL 22P02 (malformed uuid) is mapped to not-found at every trigger store-call helper:
  the path ids, the body `workflowId`/`workspaceId` (review r0), and the public hook receiver.
  The mapping happens on the error, not by pre-parsing the id, so the store stays the single authority on id shape.
  Fakes with non-UUID fixture ids keep working.
- **#2678**: `loadSecretsEnv` decodes with `scanShellquoteExports`, the grammar of the file's only writer.
  The unit fixtures previously used a format no producer emits; they now use the real writer.

Every pin was checked in both directions: it fails with the fix reverted and passes with it restored.

## Static pins
`local/e2e_harness_static_pins_2597_test.go` covers a non-UUID WS_BASE, `wait_phase` on a phase the CRD does not have,
and a bare `.id` read of a webhook create. It fails on the pre-fix scripts. The smoke shims now model the real cluster
(agentd only in initContainers, the `Active` phase).

## Not done / follow-ups
- dev-preview `0062-D` (the agentd restart arm) always skips in sidecar topology, because the agentd image is `FROM scratch`
  and has no `kill`. That needs a different restart mechanism.
- us-70 AC-1b and local/test.sh are fixed by #2521, which is still open; J3 is #2596; AC-1e has its own story.
- us-1500 SR-6 went red (502) in probe 3 only. It is not one of the #2597 rows, so treat it as a flake candidate.
