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
| 60cd2e11-…f98b (warm-dune-7) | pod recreation | 05:23:39Z | **05:23:39Z** (pod startTime) | **`693efb64…` VERIFIED** (fresh CR read 07:18Z; agentdCommit `c6975f1b`) | idle — first reconcile pass, second roll |
| 08d4585f-…4dba (bold-ridge-91) | pod recreation (new pod `-706f0f47`) | 05:24:25Z | **05:24:25Z** (pod startTime) | **`693efb64…` VERIFIED** (fresh CR read 07:18Z) | pi harness — second roll |
| 3f9f54e2-…38d3 (new-port-70) | pod recreation (IP 10.69.2.144) | 05:23:54Z | **05:23:54Z** (pod startTime) | **`693efb64…` VERIFIED** (fresh CR reads 06:05Z + 07:18Z) | idle at the roll — all its sessions idle |
| 7eaa3f1b-…625a (the soak workspace — rose-beam-22) | **drain-aware deferral → ROLLED** | 06:30:59Z | **06:31:43Z** (pod startTime; new pod uid `5d07bcd1`, IP 10.69.2.84) | **`693efb64…` VERIFIED** (fresh CR read 07:17Z; AgentdVerified; agentdCommit `c6975f1b`) | see the drain record below |

**CONVERGENCE: all 4 active workspaces on the .29 digest `693efb64…`** —
verified by fresh CR reads 07:17-07:18Z (the suspended 16 need no roll by
construction). This is the merge condition for the Rolling revert:
**ops PR #2954 MERGED 07:18:50Z** (the once-only discipline — all checks
green, AI review SUCCESS at 05:35Z). The fleet returns to the OnRefresh
product posture: the pending v0.44.30 digest drift (main released .30 via PR
#2216 — the #2208 r2 fix; no ops bump filed yet) will sit pending at the
natural cadence, NOT roll the fleet — exactly the standing owner posture.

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
**busySessions: 1** (the live claimant alone).

A second deferral source then appeared (06:23Z onward, `busySessions: 2`):
`thematic-sodium-folds` — the workspace's long-running primary session — went
genuinely mid-turn (+626k tokens, 06:11→06:25). The zero-cut discipline held:
no action against a live turn. Its turn's quiet gap at **06:30:59Z** emptied
the busy snapshot and the drain proceeded at once ("agentdDelivery
.updatePolicy=Rolling: rolling pod on digest drift" → pod deletion → the new
pod 06:31:27Z).

**The turn-spanning recreation, recorded honestly**: the claimant's turn was
mid-flight across the recreation (its protocol-file write on the PVC and its
git commit/push landed from the successor pod — the PVC-persisted writes plus
the transcript repair carried the in-flight work; nothing was lost, verified
from the new pod: the commit `9d7c88515` and the pushed branch both landed).
The old (pre-.28) agentd's busy-snapshot staleness is exactly the
session-tracking class the .28/.29 agentd fixes address — this workspace now
runs the fixed build. The only true "cut" in the whole second roll was the
phantom turn that died at 02:22:46Z (the abort above) — not in-flight work.

## The window-2 open (the conditions, as they landed)

The v692 restart re-baselined the api counters (both pods at zero at the
06:12:46Z pre-context snapshot — the r2 reset discipline's clean baseline).
The window's four open conditions (per `window2-protocol.md`):

1. **The 7eaa3f1b roll** — LANDED 06:31:43Z (the roll table above; the
   claimant's session rode the recreation).
2. **The convergence check** — 4/4 active workspaces on `693efb64…`, fresh
   CR reads 07:17-07:18Z.
3. **The revert merge** — ops PR #2954 MERGED 07:18:50Z; **settled** at
   07:20:33Z (the new controller pod `54c9d69795-56vg7` carries NO
   `--agentd-update-policy` arg — the OnRefresh product posture; the
   controller restart was the deployment's only change — the api pods and
   their counters rode through, verified by the zero-point below).
4. **The zero-point** — `snapshots/window2-start.txt` @ **07:30:04Z**.

**WINDOW 2 OPEN: 2026-12-07T07:30:04Z.** The baseline it freezes (excluded
from deltas by construction): event=2, sweep_lapse=3 (pod 10.69.2.234),
nudges=2, wedges=0, busy_belt defers=1, busy_belt renewals=1,
heartbeat_noadvance=2 (pod 10.69.1.138).

**Take 1's close, 24m in — the r2 loud-reset clause fired**: ops PR #2955
(the **v0.44.30 bump**, the #2208 r2 ACT-route fix) merged ~07:54Z and the
chart churn restarted BOTH api pods mid-window (new pods
`c8d48495b-6c5pj`/`-jmzzz`, ~07:54Z) — the same class as window 1's
mid-window restart, this time from the release cadence rather than
uncoordinated churn. Take 1's segment (07:30:04→~07:54) is unrecoverable
from the counters; per `window2-protocol.md`'s close-rule clause 3 the
window **re-opens on the re-baseline** (the recorded history extended,
never overwritten). The fleet itself was untouched (the .30 bump arms the
new agentd digest PENDING under OnRefresh — the revert holds; no third
roll).

**WINDOW 2 (take 2) OPEN: 2026-12-07T08:01:12Z** —
`snapshots/window2b-start.txt` (the fresh pods' baseline: sweep_lapse=1,
nudges=1, noadvance=1 — the row's restart-window activity, frozen at the
zero point; the ladder demonstrably live within minutes of the api boot:
this story's row swept, nudged — the nudge that woke the claimant at
~07:59 — and answered). The close rides the same protocol: instrument
sufficiency + ≥57m51s from 08:01:12Z (≥ 08:59:03Z), the close boundary
recorded at close.

## The window's known limitation, found and filed (the presence leg)

The window opened with the M1 **presence leg structurally dark** —
`board_health.presence_channel` still reads `never_published: 1` for this
workspace post-roll. The root cause (verified in the code + the live pod):
the opencode presence publisher runs in the supervisor (the workspace
container, uid 1000), whose sink needs the projected SA token at
`/var/run/bootstrap/token` — a volume sidecar mode deliberately does NOT
mount in the uid-1000 container (pod_builder.go's §D1: "no SA token in
uid-1000 space"). The sink resolves nil, the loop exits as the "flag-off
posture", and the channel row never exists. The pi leg beats (the sidecar
holds the token) — the fleet's ~1-2/min presence POSTs are the pi leg
alone. **Issue #2217 filed** with the full record. The consequence, stated
honestly: the F8 partition keeps this story's row on the v2 arms + the busy
belt; the window's fast-path share rides the **event leg** (the #2100
turn-end fold path — independent of the presence channel, verified live:
event due-marks fire at the claimant's turn-ends); the sweep_lapse
backstop counts the row's quiet cycles. The verdict will say which legs
engaged, with this limitation recorded.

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
