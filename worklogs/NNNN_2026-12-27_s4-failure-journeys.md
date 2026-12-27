# S4 failure journeys (coverage audit gap 3)

Task: tsk-scenic-whistle-mines. Source: `test-audit/01-matrix.md` §8 S4,
matrix rows 2 and 3 ("no refused-pod / ImagePull / OOM / CrashLoop e2e",
"no 403-on-core-action").

## What

`local/s4-failure-journeys-e2e.sh` adds five independent rows on the real
kind stack. The script is wired into `e2e-nightly.yml` as the armed step
`s4-journeys`, which needs install success only. It joins the
`armedSteps` set in `us72_nightly_lane_hardening_test.go`.

| Row | Fault | User-visible assertion |
|---|---|---|
| J1 | tenant-quota pod webhook (`webhooks.tenantQuota.maxMemoryMiPerTenant=32768`, now set by the nightly install) refuses a workspace that requests 33792Mi | `GET /workspaces/{id}/status`: `message` starts with "pod creation refused: " and `PodCreateFailed=True` carries "would exceed limit 32768Mi". `sessions/new` returns 422 `workspace_pod_refused` |
| J2 | `workspace.maxWorkspacesPerUser=1` via the admin settings API (restored to 0 on exit) | the second create returns 429 `{"error":"workspace quota exceeded","limit":1}`, and the user's list total stays 1 |
| J3 | memory hog (`head -c 4G /dev/zero \| tail`) in the workspace container while a 90s turn is in flight; memory limit 1Gi | precondition `lastState.terminated.reason=OOMKilled`. The interrupted send returns an error body or message error, not MOCK-TURN-OK. Phase returns to Active and the same session answers a fresh turn |
| J4a | mock answers 503 on every call | assistant `error.code=provider_error`, with "S4-UPSTREAM-503: upstream overloaded" verbatim |
| J4b | mock accepts and never answers | the session shows busy. The user's abort ends the turn with error `aborted`, the session goes idle, and a fresh turn succeeds |
| J5 | user B acts on user A's workspace (GET, DELETE, sessions/new, status) | each call returns 403 with "workspace access denied". B's list does not contain A's workspace, and A still reads it after B's DELETE |

The mock (`mock-llm-s4`) picks its behavior from the requested model id.
Its `/v1/models` catalog lists all four ids, as #1575 requires (the
enricher delivers only models the live catalog vouches for).

## Ground truth behind J4 (opencode 2.5.1, run first-hand in the sandbox)

- **Persistent 503:** opencode retries 11 times over about 89s
  (backoff 2, 4, 8, 12, then about 10s). Then the assistant message and
  the idle item carry `error{type:"provider.internal", message:<upstream
  text>}`. The platform maps this to `provider_error`
  (`translateV2MessageError`).
- **Hung upstream:** no assistant message and no error after 9+ minutes.
  Neither opencode nor the platform has a deadline. J4b therefore pins
  the user's way out (abort), and the missing deadline is filed as a
  product gap. It is not asserted as passing.

## Dependencies and known reds

- J1's user-visible surface (`PodCreateFailed`, 422
  `workspace_pod_refused`) lands with #2568. On a controller without it,
  J1 is red by design: phase stays at Creating with nothing said, and
  `sessions/new` hangs for 60s then returns a bare 500.
- J3 asserts that the interrupted turn reports an error. Whether the
  platform does this after a whole-container OOM (the supervisor's
  restart counter resets with the container) is confirmed only by the
  first nightly run. If it is red, that is a product gap to file, not a
  test to relax.

## Verification

- `local/s4_failure_journeys_script_test.go` checks:
  - the per-row user-visible needles;
  - the row runner's failure propagation, executed in bash: a soft-failed
    row and a dying row both surface;
  - the mock's behavior table, extracted and executed live (503 body
    text, the ok and slow replies, hang holds);
  - the nightly wiring and the webhook value, in lockstep with
    `S4_TENANT_MEM_MI`.
- `go test ./local/` passes. `bash -n` passes on the script.
