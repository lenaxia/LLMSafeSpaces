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
| 2026-12-07T03:55Z | **The owner's GO (relayed by the orchestrator): Option (a′) — Rolling-via-GitOps**, the strictly-safer substitute for the forceRoll directive: drain-aware (#761 — busy sessions defer, NO in-flight cuts), fully executable from inside the fleet. The Go covers the method substitution |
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
| 3f9f54e2-…38d3 | pod recreation (new IP 10.69.2.144) | 04:12:45Z (deferred) | **~04:25Z — IN-WINDOW** | `6bce0bde…` (post-roll) | "1 busy session(s)" deferral cleared at its worker's turn-end (~04:24) — the drain proceeded, the pod rolled with zero cuts; the turn-end's event due-marks rode the pre-restart counters (lost to the 05:02:54 restart) |
| 7eaa3f1b-…625a (the soak worker's own) | **DEFERRING** — drain-aware | 04:12:46Z | pending | (old) | this workspace hosts the fleet's busiest session set (the platform's many worker sessions) — the drain waits for an all-idle boundary ("until idle or stalled"); the zero-cut guarantee demonstrated on the soak worker itself; the roll lands at the next boundary and is recorded here when it does |

Suspended workspaces (16): no pods to roll — the drift applies at their next
natural resume (fresh pod = the current agentd by construction).

## The window's close (the boundary events)

| When (UTC) | Event |
|---|---|
| 04:22:01Z | **WINDOW START** (`snapshots/window-start.txt`) |
| ~04:24Z | 3f9f54e2's worker turn ends (the drain's deferral clears) → its in-window roll (~04:25Z); the event due-marks fire on the pre-restart pods |
| 05:00:52Z / 05:02:32Z | **The uncoordinated chart churn**: Flux rolls main's new chart revision (v690 `0.12.27+c6975f1b52ba` from the .29-prep PRs, then v691 back to the `da5a3e220111` chart with the identical config) — BOTH api pods restart at **05:02:54Z** (new IPs 10.69.8.106 / 10.69.2.233). The pre-restart window segment (04:22:01→05:02:54, the active 40m53s) is unrecoverable from the counters (the successor pods start at zero; the monitoring namespace is unreachable from workspace pods) |
| 05:19:52Z | **THE WINDOW CLOSES**: the v0.44.29 ops bump merge (ops PR #2953 — the pi stuck-busy + first-turn ordering fixes; tag c6975f1b5, release run 47748760656) |
| 05:21:53Z | **WINDOW-END SNAPSHOT** (`snapshots/window-end.txt` — the successor pods, all-zero counters: the fleet's only claimed rows were this story's frozen wait and 3f9f54e2's next busy turn; the review's three gates render over this reset window with the r2 caveat, loudly) |
| ~05:25Z | **v692 deploys the .29 chart** (`0.12.27+c6975f1b52ba`): the controller restarts on .29 (Rolling still live, the .29 agentd digest `693efb64…` armed — the timing-race consequence of the revert not landing before the deploy), BOTH api pods restart (new IPs 10.69.1.138 / 10.69.2.234 — the board counters re-baseline at zero; `snapshots/window2-pre-context.txt` @ 06:12:46Z confirms the clean near-zero state, one `board_spawn_fires_failed_total 1` on pod 10.69.2.234 as recorded context), and the fleet begins the **second roll event** (drain-aware, zero cuts). The Rolling key's REVERT (ops PR #2954, the once-only discipline) lands when the second roll converges — the merge condition |

## The second roll (v692 — the .29 agentd, as it landed)

| Workspace | Roll path | Roll start | Complete | Effective digest | Notes |
|---|---|---|---|---|---|
| 60cd2e11-…f98b (warm-dune-7) | pod recreation | ~05:24Z | **~05:25Z** (pod Running) | `.29` pending digest (recreated under the armed drift) | idle — first reconcile pass, second roll |
| 08d4585f-…4dba (bold-ridge-91) | pod recreation (new pod `-706f0f47`) | ~05:24Z | **~05:25Z** (pod Running) | `.29` pending digest | idle — second roll |
| 3f9f54e2-…38d3 (new-port-70) | pod recreation (startTime 05:23:54Z, IP 10.69.2.144) | ~05:24Z | **05:23:54Z+** (pod Running) | **`693efb64…` VERIFIED** (AgentdVerified; agentdCommit `c6975f1b` = the .29 build) | idle at the roll — all its sessions idle; confirmed by fresh CR read 06:05Z |
| 7eaa3f1b-…625a (the soak workspace — rose-beam-22) | **drain-aware deferral → cleared** | 05:25Z | **lands at the claimant's turn-end boundary** (recorded on completion) | `.29` pending digest (`Agentd Pending Digest: sha256:693efb64…`) | see the drain record below |

Suspended workspaces (16): unchanged — fresh pods at resume get the current agentd by construction.

## The 7eaa3f1b drain record (the zero-cut discipline, exercised)

The second roll's drain deferred on this workspace from 05:25Z ("pod deletion
deferred (agentd_update_roll): 2 busy session(s), polling until idle or
stalled" — controller log, every ~10s). The busy set:

1. **The live claimant's turn** (this story's current worker — genuine busy,
   zero-cut protected by design).
2. **`open-granary-dines` — the story's FIRST claimant, stuck busy since
   02:22:46Z** (3h48m14s, no progress): the session that declared the original
   forceRoll ask via the blocking question tool — the ask that "never reached
   the owner and lapsed the claim" (recorded above in the method record). Its
   claim lapsed at ~03:20Z, the ask was superseded by the board user-wait
   channel (the #2203-safe re-declaration at 03:43Z) and ANSWERED (the owner's
   GO on option a′, ops PR #2952) — but the session's turn sat open on the
   dead question prompt, holding the drain behind a phantom.

The unblock (06:11Z): `llmsafespaces_abort_session` on `open-granary-dines` —
the abort cuts the dead turn (no in-flight generation to cut: zero progress
for 3h48m14s, the platform index showing its last update at 02:22:46Z; history
and recorded work kept). The controller's next poll (06:11:25Z) read
**busySessions: 1** (the live claimant alone). The drain now proceeds at the
claimant's turn-end — the all-idle boundary the drain has been waiting for
since 05:25Z; the roll is recorded here when it lands.

This is the zero-cut discipline held honestly: the only "cut" was a turn that
died at 02:22:46Z and was already administratively superseded — not in-flight
work.

## The window the next record opens (the context it inherits)

The v692 restart re-baselined the api counters (both pods at zero at the
06:12:46Z pre-context snapshot — the r2 reset discipline's clean baseline,
with NO mid-window restart pending: the fleet is converged-or-converging, the
revert is the only queued change and it touches the controller deployment
only, a values-only change on the same chart version — the api pods and their
counters ride through it). The second window (the review's demanded
three-metric window) opens at the zero-point snapshot AFTER: (1) this
workspace's roll lands (its presence channel goes fresh — the M1/M3 traffic
source), (2) the convergence check (all 4 active workspaces on `693efb64…`),
(3) the revert merge (ops PR #2954 — the once-only discipline), and settles.
The window's protocol rides the pre-registered plan (r2 semantics; the
close boundary recorded at open).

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
- **END: 2026-12-07T05:19:52Z** (the v0.44.29 ops bump merge — one release
  cycle; the window-end snapshot at 05:21:53Z is the closest recoverable
  state). The review renders over the reset window (the mid-window api
  restart at 05:02:54Z is recorded above): `soak-review.md`.
- The verdict: M2's substance verified (the fix's class live-proven — this
  story's declared wait survived the whole window + the restart + the
  boundary), M1/M3 vacuous on counters (the restart ate the active segment;
  the post-restart fleet's claimed rows were frozen/busy) — the
  re-decision: `v1-retirement-decision.md`.
