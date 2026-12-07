# Activation timeline — the re-soak's fleet activation (tsk-salted-sturgeon-slogs)

The activation method decision and its execution record, per the re-soak plan's
"the activation TIMELINE is recorded beside the counters".

## The decision chain

| When (UTC) | Event |
|---|---|
| 2026-12-06 (lane-4 handoff) | The owner's recorded directive: **forceRoll** — ONCE, this fleet, only after the fix deploys (the activation option (a); consent to cut in-flight turns declared by the setting itself) |
| 2026-12-07T00:54Z | The re-soak plan pre-registered (PR #2206): forceRoll pinned as the lever, with the fix-deployed gate |
| 2026-12-07T01:24Z | **v0.44.28 released** (tag 8c1e5e6efd, release run 47725218766) — the #2203 fix rides |
| 2026-12-07T01:37:33Z | Ops bump merged (ops PR #2951: GitRepository tag v0.44.28 + the four image tags + the three delivery digest pins, preflight P1-P4 PASS) |
| 2026-12-07T01:40:43Z | **Flux deploys HelmRelease v688** (UpgradeSucceeded; Ready 01:41:29Z) — the fix is LIVE on the api/controller; the drift arms fleet-wide (every workspace status: `Agentd Pending Digest: sha256:6bce0bde…`) |
| 2026-12-07T01:42:23Z | Pre-activation baseline snapshot (both fresh .28 api pods, all-zero counters — `snapshots/pre-activation-baseline.txt`) + pod-ips pinned (10.69.1.240 qspm5, 10.69.8.45 2wf2n — unchanged through the activation: the Rolling change touches the controller deployment only) |
| 2026-12-07T03:43Z | The activation ask declared (user-wait): forceRoll needs a cluster-side kubectl actor — no pod in the fleet can patch CRs (RBAC-scoped workspaces, read-only in-pod cluster access); the ask documents the patch loop + the strictly-safer Rolling alternative (a′) + the natural-cadence fallback (b) (`activation-ask.md`) |
| 2026-12-07T03:43:39Z | The review instrument merged (PR #2207 — SOAK_EVID_DIR + the four pin legs; the orchestrator's merge leg) |
| 2026-12-07T04:0xZ | **The owner's GO (relayed by the orchestrator): Option (a′) — Rolling-via-GitOps**, the strictly-safer substitute for the forceRoll directive: drain-aware (#761 — busy sessions defer, NO in-flight cuts), fully executable from inside the fleet. The Go covers the method substitution |
| 2026-12-07T04:09:39Z | **The activation PR merged** (ops PR #2952, 7bd1629e: `controller.agentdDelivery.updatePolicy: Rolling` — kubeconform, both Flux diffs, gitleaks green, AI review APPROVED) |
| 2026-12-07T04:12:20Z | **The Rolling controller is live** (new controller pod `llmsafespaces-controller-6bfcb794b7-cxz8p`; the .28 agentd binary pins resolved at startup) — the roll begins |
| 2026-12-07T04:22:01Z | **WINDOW START** (`snapshots/window-start.txt`) — the activation's completed portion + the drain-deferring remainder recorded below |

## The method record (for the verdict)

- **forceRoll (the recorded directive) was NOT abandoned lightly**: it is
  per-workspace-CRD-only (`spec.agentdDelivery.forceRoll`), with no API
  surface — its execution requires a cluster-side kubectl actor that no pod
  in this fleet can be (RBAC-scoped workspaces, read-only in-pod cluster
  access). The blocking question-tool ask (the previous claim's shape)
  never reached the owner and lapsed the claim — the ask was re-declared as
  a board user-wait (the #2203-safe channel).
- **Rolling (a′) is strictly within the consent envelope**: the owner's
  forceRoll directive declared consent to CUT in-flight turns; Rolling cuts
  nothing — it defers behind busy sessions (#761) and rolls idle workspaces
  immediately. The owner's explicit GO (relayed) blesses the substitution.
- **Once-only discipline**: the `updatePolicy: Rolling` key is REVERTED
  (deleted → OnRefresh, the product posture) once the deferred rolls
  complete. A stale Rolling would keep rolling the fleet on every future
  digest bump — the same discipline as clearing a stale forceRoll.

## The roll (as it landed)

| Workspace | Roll path | Roll start | Complete | Effective digest | Notes |
|---|---|---|---|---|---|
| 60cd2e11-…f98b (warm-dune-7) | pod recreation (new pod `-357939e7`) | 04:12:45Z | **04:13:13Z** (pod Running) | `6bce0bde…` (build 04:12:52Z) | idle — rolled in the first reconcile pass; `AgentdVerified`, Phase Active |
| 08d4585f-…4dba (bold-ridge-91) | **in-place overlay swap** (the #1724/#1746 lazy-delivery path — no pod recreation; supervisor restart, Restart Count 3) | 04:12:5xZ | **04:12:52Z** (agentd build time) | `6bce0bde…` | pi harness; `AgentdVersionStale=False` (version comparable now: build stamped) |
| 3f9f54e2-…38d3 | **DEFERRING** — drain-aware | 04:12:45Z | pending | (old) | "1 busy session(s), polling until idle or stalled" — a live worker turn; the drain polls ~10s; rolls at the turn boundary |
| 7eaa3f1b-…625a (the soak worker's own) | **DEFERRING** — drain-aware | 04:12:46Z | pending | (old) | "2 busy session(s)" — this story's live turn(s); rolls LAST by design (between turns — the zero-cut guarantee demonstrated on the soak worker itself) |

Suspended workspaces (16): no pods to roll — the drift applies at their next
natural resume (fresh pod = the .28 agentd by construction).

## The pre-window counter context (recorded, not window deltas)

- `board_ladder_wedges_total` 0→1 on pod 10.69.8.45 across the
  pre-window gap (01:42 baseline → 04:22 window start): **one pre-window
  wedge, unattributed** — the wedge counters carry no workspace/task labels
  (the first soak's finding F3; triage is per-event via the audit rows, which
  need DB access no pod has). **The #2203 fix's own live proof holds**: this
  story's row sat in a DECLARED USER-WAIT (03:43Z) through the whole gap —
  multiple full sweeps ran (the nudge/heartbeat-lapse counters ticked) and
  the row is INTACT (stage in_progress, claim kept, wait kept, no wedge, no
  failure overlay) — the exact class that wedged in the first soak
  (19:25→20:10) now survives. The window's M2 delta excludes the pre-window
  wedge by construction (the window-start snapshot is the zero point).
- `board_spawn_fires_failed_total` 0→1 on pod 10.69.8.45 in the same gap
  (a worker spawn attempt failed — recorded; per-event triage is DB-gated
  like the wedge).
- `board_ladder_nudges_total` 0→1 on pod 10.69.1.240 and
  `board_ladder_heartbeat_lapse_total` 0→1 on both pods in the gap — the
  ladder ran live sweeps over the wait (the freeze contract's
  both-arms-frozen behavior is what kept the row intact).

## The channel-fresh verification (post-roll)

- The two rolled workspaces run the .28 agentd with the presence publisher
  (default-on since 0.44.26): their channels publish. No
  `trigger="presence"` due-marks yet at window start — the presence leg
  lights up on the workspaces that carry CLAIMED rows (3f9f54e2's live
  worker + this story's row after its roll): the M1/M3 traffic accumulates
  in-window from exactly there.
- `board_health.presence_channel` (this board): `never_published: 1` — the
  soak worker's own channel, pre-roll (its row's consult stays v2-graph
  until its roll; the #2203 guards hold on both graphs).
- The v3 consult engages per-workspace under the F8 coverage gate as each
  rolled workspace's channel is observed fresh.

## The window

- **START: 2026-12-07T04:22:01Z** (`snapshots/window-start.txt`, both api
  pods, 16 board_ counter lines).
- **END: one release cycle** — the v0.44.29 release train is already on
  main (the race-flake fix PR #2210 + the prep PR #2211): the .29 ops bump
  is the natural boundary (the first soak's window closed at its next
  release's deploy), or the orchestrator's deliberate early close (recorded
  if used). The window-end snapshot lands at the boundary — BEFORE any .29
  api-pod restart (the r2 reset-clamp caveat stays a last resort, never the
  verdict's basis).
- The review: `scripts/soak-review.sh review window-start window-end` with
  `SOAK_EVID_DIR=reports/evidence/tsk-salted-sturgeon-slogs`.
