# Worklog: S4 failure journeys (coverage audit gap 3)

**Date:** 2026-12-27
**Session:** tsk-scenic-whistle-mines: five kind-backed failure journeys asserting user-visible error states
**Status:** In Progress (J3's transcript assertion awaits its first live verdict; J1 needs #2568)

---

## Objective

Each of the five failure journeys must exist as a named row and assert a
user-visible error state, not just an HTTP code. The five are: admission
refused, workspace limit, OOM mid-turn, provider 5xx/timeout, and
cross-user 403.

Source: the 2026-12-27 test-coverage audit, an out-of-repo working
document (`01-matrix.md`). Story S4 in its §8 closes gap 3, and the
evidence is its §3 matrix rows 2 and 3 ("no refused-pod / ImagePull /
OOM / CrashLoop e2e", "no 403-on-core-action").

---

## Work Completed

### The journeys script
`local/s4-failure-journeys-e2e.sh` adds five independent rows on the real
kind stack. It is wired into `e2e-nightly.yml` as the armed step
`s4-journeys`, which needs install success only, and joins `armedSteps`
in `us72_nightly_lane_hardening_test.go`.

| Row | Fault | User-visible assertion |
|---|---|---|
| J1 | tenant-quota pod webhook (`webhooks.tenantQuota.maxMemoryMiPerTenant=32768`, set by the nightly install) refuses a 33792Mi workspace | status `message` "pod creation refused: …" and `PodCreateFailed=True` carrying "would exceed limit 32768Mi". `sessions/new` returns 422 `workspace_pod_refused` |
| J2 | `workspace.maxWorkspacesPerUser=1` via the admin settings API (restored on exit) | 429 `{"error":"workspace quota exceeded","limit":1}`, and the list total stays 1 |
| J3 | memory hog in the workspace container during a 90s async (SPA-path) turn; 1Gi limit | `OOMKilled` precondition. The interrupted turn is marked failed in the transcript (assistant error, session not busy). Active again, and the same session answers a fresh turn |
| J4a | mock answers 503 on every call | assistant `error.code=provider_error` with "S4-UPSTREAM-503: upstream overloaded" verbatim |
| J4b | mock accepts and never answers | the session shows busy. The user's abort ends the turn as `aborted`, the session goes idle, and a fresh turn succeeds |
| J5 | user B on user A's workspace (GET, DELETE, sessions/new, status) | 403 "workspace access denied" on each. No list leak, and A's workspace survives B's DELETE |

### Ground truth behind J4 (opencode 2.5.1, run first-hand in the sandbox)
- **Persistent 503:** opencode retries 11 times over about 89s, then
  records `error{type:"provider.internal", message:<upstream text>}`,
  which the platform maps to `provider_error`.
- **Hung upstream:** nothing after 9+ minutes. Neither opencode nor the
  platform has a deadline (filed as #2585). J4b pins the abort way out.

### Live probes
- **Run 52139174435** (this PR + #2521 + #2568):
  - J1, J2 and J5 PASS.
  - J3 and J4 red. Causes: #2538's arm64 default (every pod Pending;
    fixed by #2592), plus two script bugs: `WS_BASE` was set after
    sourcing, and the credential id was cached inside a row subshell.
    Both are fixed.
- **Run 52145205491** (+ #2592):
  - J1, J2, J4 (a+b) and J5 PASS. J4a took 81s.
  - J3 red. The OOM landed mid-turn and the workspace recovered (a fresh
    turn answered), but the synchronous `/message` sender got no response
    within its whole 400s budget. J3 now drives the SPA's async path and
    asserts the transcript state. It logs the transcript tail and the
    status document on every run for diagnosis.

### Review round 1
- **ExecuteSmoke:** `TestS4Journeys_ExecuteSmoke` runs the real script
  under the house shims (`runScriptUnderShims` + `assertSmokeTraversal`),
  with depth markers for the setup, every row boundary and the verdict
  gate. Revert demonstration (scratch, restored): an unbound variable
  injected after the setup log turns it red ("never reached its verdict
  gate … unbound variable").
- `TestS4Journeys_WorkspaceIDCanonical`: `WS_BASE` must be a canonical
  UUID, distinct from the us70 base, and assigned before the source.
- Rows now print "Jn PASS" only when the row recorded no failure.
- The audit citation is reconciled (out-of-repo document; §8 S4 / §3
  rows 2–3).
- The stale "five" wording in the us72 pin is fixed.
- This worklog is on the template.

---

## Key Decisions

- **J1 uses the product's own tenant-quota pod webhook**, not a
  ResourceQuota. A `pods` quota would block every pod in the shared
  namespace.
- **J4b asserts the abort path, not a deadline.** No deadline exists
  (#2585). Asserting one would be forever-red; relaxing it would be
  dishonest.
- **J3 asserts the SPA-path transcript.** The SPA uses async prompt plus
  history, so that is the surface a user actually sees. The sync route's
  400s hang is diagnosed separately.
- **Rows run in subshells with their own failure lists.** The runner
  shape is executed by a pin.

---

## Blockers

- J1's user-visible surface lands with #2568. Without it, J1 is red by
  design.

---

## Tests Run

- `go test ./local/` passes, including `TestS4Journeys_*` (needles,
  executed runner, mock behavior table, ExecuteSmoke, canonical
  `WS_BASE`, nightly wiring) and `TestUS72LaneHardening_*`.
- `bash -n` passes. `go run ./cmd/repolint` passes.
- Live: the probe runs listed above.

---

## Next Steps

- Run the next probe and read J3's diagnostics. If the interrupted turn
  is not marked failed, file it as a product gap with the transcript
  evidence. Do not relax the row.
- Merge order: #2521 → #2592 → #2568 → this PR → #2586.

---

## Files Modified

- `local/s4-failure-journeys-e2e.sh` (new)
- `local/s4_failure_journeys_script_test.go` (new)
- `local/us72_nightly_lane_hardening_test.go`
- `.github/workflows/e2e-nightly.yml`
- `CHANGELOG.md`
- `worklogs/NNNN_2026-12-27_s4-failure-journeys.md` (new)
