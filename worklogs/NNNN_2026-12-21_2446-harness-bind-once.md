# NNNN_2026-12-21_2446-harness-bind-once

## Session: the bind-once harness picker binds through the not-ready gate — store-and-apply holds the choice; the picker renders the phase pre-emptively (#2446, scope-corrected lane)

**Trigger:** issue #2446's corrected body — the Sidebar's first-session harness
picker can open while the workspace's phase is `Creating`; the submit dies at
the API's gate with `{"error": "workspace not ready"}` (503), the harness
choice is LOST, and the parked-unbound workspace stays stuck unbound ("waiting
for harness selection") forever. Owner's spec: store-and-apply PREFERRED (the
bind accepts the choice while Creating — types.ts:169's parked-unbound state
machine holds it; the pod creation carries it when ready); the gate variant is
the fallback only if the API cannot accept early binds. This lane is the
bind-once PICKER, NOT the general selection flow.

## The deep-dive verdict: the API CAN accept early binds — the gate was the only blocker

The service tier ALREADY implements store-and-apply:
`EnsureSession` (workspace_service.go:1784) settles the harness BEFORE the pod
wait — `resolveSessionHarness` (harness_binding.go:478) writes `spec.harness`
on a born-unbound workspace (the parked-unbound record holds the choice, the
bind-verify + marker discipline intact), which releases Creating to build the
pod; `waitForWorkspaceActive` then owns the readiness wait (Creating is an
explicit "will wait" arm). The bind is durable INDEPENDENT of the session
outcome — a later create-failure leaves the chosen binding in place, which is
the documented convergence.

The route tier (`workspaceSessionsNewHandler` →
`EnforceMaxActiveSessionsOnCreate`) never let the request REACH that service:
its shared adapter resolve (`resolveWorkspaceForAdapter`) writes the not-ready
503 whenever `phase != Active || PodIP == ""` and the route returned. On a
parked-unbound workspace that is a retry-forever TRAP: the only thing that can
make the workspace ready is the gated call's own bind. (The gate arrived with
the storm fix's creation-path enforcement — #2433 — which is why the picker's
E2E path regressed.)

## The fix (two tiers, store-and-apply kept)

### API — the creation resolve is readiness-aware (`proxy_adapter_crosscutting.go`, `proxy.go`)

New `resolveWorkspaceForCreation`: the adapter resolve's CRD fetch (the shared
`workspaceFromContextOrFetch` extraction — 400/500/404 shapes byte-identical)
with ONE deliberate difference: the not-ready arm does NOT write the 503 — it
returns the workspace with `ready=false`. `EnforceMaxActiveSessionsOnCreate`
keeps the storm fix's enforcement intact and phase-honest: the MaxActiveSessions
cap counts the SAME tracked active set regardless of phase (at cap on a
not-ready workspace → the loud 429, EnsureSession never called — a refresh-
compute recreate leaving tracked sessions behind is exactly that shape), and a
not-ready workspace now REACHES EnsureSession (bind → the service's wait).
Ready-path behavior is unchanged (the cap 429, the connection-limit 429, the
pass). The adapter resolve itself is untouched — every proxied route keeps the
503 Retry-After posture.

### Frontend — the picker renders the phase pre-emptively (`HarnessPickerDialog.tsx`, `Sidebar.tsx`)

`HarnessPickerDialog` gains `phase?: string` (the listing's phase, wired from
`WorkspaceGroup`): when the workspace is not Active, the dialog states the
store-and-apply promise where the choice happens, BEFORE the submit —
`data-testid="harness-picker-phase"`, `data-phase={phase}`, role="status":
"Workspace is Creating — your choice binds now and applies when the workspace
is ready." While the bind is in flight the same element carries the
parked-unbound vocabulary ("Binding your harness — waiting for the
workspace…"); on a failure it reverts to the phase text beside the D3 inline
error class. Absent/Active renders nothing. The a11y discipline (#2021)
carries: a polite live region, no chrome on ready workspaces.

## The born-red pins (per #2416 — both redden on the pre-fix tree, first-hand)

- **The lost-choice shape (API)** — `router_sessions_new_readybind_test.go`:
  the parked-unbound fixture (Phase Creating, PodIP empty, the unbound marker)
  POSTs `{"harness":"pi"}`. Pre-fix: 503, `EnsureSession` never called — the
  choice lost. Post-fix: 200, `EnsureSession` called with "pi", exactly one
  JSON body. Plus the omitted-harness default-bind arm (board workers ride the
  same pass-through) and the not-ready-at-cap 429 contrast (the enforcement
  did NOT get dropped). The superseded `TestSessionsNew_NotReadyRefuses503`
  tombstoned in place — it pinned the defect's own shape.
- **The missing-indicator shape (frontend)** — `Sidebar.harness.test.tsx` +
  `HarnessPickerDialog.test.tsx`: the picker on the Creating fixture renders
  the phase element pre-submit (pre-fix: no phase surface anywhere — born-red
  4 red assertions across the two files; the two negative-space "no
  indicator on Active/absent-phase" pins are green-by-design on the pre-fix
  tree since the element never existed — the pre-fix run's fifth failure was
  the test helper's own unmount bug, not a pin); the pending window keeps
  the dialog open with the bind-wait
  vocabulary and the chosen option intact (the choice in flight, never
  silently dropped); Active/absent-phase renders no indicator.

## The verification posture

Both pin tiers run red on the pristine pre-fix tree, then green post-fix;
`go build ./api/...` + gofmt clean; the full frontend suite + typecheck ride
the verification worktree (this worktree had a concurrent foreign writer from
the aborted over-broad lane — the PR commit carries ONLY this lane's files,
explicitly named).
