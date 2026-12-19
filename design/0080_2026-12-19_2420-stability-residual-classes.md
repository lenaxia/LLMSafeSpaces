# Platform stability: the residual gap — the six evidence-backed classes mapped to files, repos, and lanes (issue #2420)

**Status:** design & scoping (2026-12-19). Story `tsk-valiant-rift-mines` (PRELIM GATE — every
lane story on the epic depends on this doc), epic "#2420 Platform stability residual gap — the
six open classes closed at the root", project `#2420 Platform stability residual gap`.
Requirement: issue [#2420](https://github.com/lenaxia/llmsafespaces/issues/2420) — the
evidence-backed classes still open after the 0.44.51–.55 trains.
**Companions (compose, never contradict):** `docs/testing/bug-to-pin-procedure.md` (#2416 —
the born-red pin discipline every pin in §3 follows), `design/0067_2026-10-15_task-board.md`
(the board's semantics of record — the ladder arms §1.2/§1.4 hang from),
`design/0072_2026-10-29_workspace-event-bus.md` (S4 lease-event plane),
`design/0073_2026-12-03_lease-ladder-v3.md` (the v3 decision rungs),
`design/0077_2026-12-13_board-model-hierarchy.md` (the model hierarchy the spawn-stamp pin
§3.5 rides), issue #1505 (the force semantics the refresh turn-cut §6 amends, owner
pre-approved), PR #2391 (the wake-cadence vehicle — closed unmerged; §1.4 is its reconcile).
**Code anchors verified against `ffe345110` (origin/main, 2026-12-19).**
**Claim grades:** per #2416 §1 — **MEASURED** (observed, pointer given), **CODE** (verified
in-tree, file:line), **INFERRED** (reasoning from measured facts, marked). The issue body in
§0 is quoted verbatim and is MEASURED provenance for every class.

---

## 0. The issue's context, verbatim

Issue #2420, "Platform stability: the residual gap — the evidence-backed classes still open
after the 0.44.51–.55 trains" (OPEN), body as filed:

> ## Context
>
> The 0.44.51–.55 trains closed a large share of the platform-stability classes documented
> during the #2307/#2309 window: the subscription wake **semantics** (#2332), the
> hung-worker escalation wake (#2380), the resume-time lease reconcile (#2402), the zombie
> sweep's 2.x reads (#2392/#2393), the pi-fleet bounds (#2409), the idle-suspend board veto
> (#2399), and the TLA+ models that now *prove* several of these classes
> (#2384/#2396/#2405/#2398, CI-enforced since #2401).
>
> This issue tracks the residue: the evidence-backed classes with **no landed fix**, verified
> by a zero-hit grep across `2a692dbaa..ffe345110` (Dec 16–19).
>
> ## The open classes
>
> - [ ] **1. Build-cache EmptyDir evictions kill pods mid-work** — observed first-hand in
>   this workspace during the 0.44.48–.51 window (pods killed while lanes ran; the work
>   survives on PVC, the in-flight turns do not). No fix or claim anywhere in the landing
>   range. Fix shape: persistent-cache mount or eviction-safe cache strategy + a pin per the
>   #2416 procedure.
> - [ ] **2. Liveness-renewal plane failures (#2043/#2128 class)** — the renewal plane still
>   drops renewals under load; zero commits reference the class. Fix shape: the renewal
>   path's retry/backoff + the failure-mode pin.
> - [ ] **3. litellm auth storms via traefik ingress (unattributed principal)** — observed
>   during the model-hierarchy probe window; the storming principal is still unidentified.
>   Fix shape: attribute the principal (ingress log correlation), then rate-limit or fix the
>   credential churn at its source.
> - [ ] **4. Wake cadence — automatic delivery to idle sessions still fails** — the
>   semantics landed (#2332, #2380) but the **cadence fix (#2391) sits open**, semantically
>   conflicted against main's evolved config struct. The telling evidence is in the lane's
>   own worklog (tsk-windy-cyclone-weeds): *"the orchestrator MANUAL WAKE resumed the
>   stalled turn mid-leg"* — automatic delivery only works when a human pushes it. Unblocks
>   on the owner reconciling the config conflict.
> - [ ] **5. Stillborn spawns — the class is only fixed on the pi leg** — #2348
>   (v0.44.49/.50) fixed the pi config-links/lock-file root cause, and the flash
>   project-tier attach was probe-validated (tsk-valued-recital-wiggles), but: the glm-5.3
>   project-tier attach was never re-validated post-fix; the spawn-side model-stamp
>   verification on fresh workers never ran (no spawns since Dec 17). Fix shape: a
>   re-validation lane per harness leg + the model-stamp check as a permanent pin.
> - [ ] **6. The refresh turn-cut (#1505 force semantics)** — in-flight turns are cut by
>   design at workspace refresh; two orchestrator turns died mid-POC on Dec 17 (the refresh
>   receipt warns of it, and the auto-resume re-drives found nothing to emit). By design ≠
>   free: the loss is silent at the turn boundary. Fix shape: a bounded turn-drain grace
>   before the cut, or a resume-replay of the last in-flight instruction.
>
> ## The meta-gap
>
> The adopted orphan `restart-resilience` (`prj-crimson-radar-endures`, adopted via #2309's
> `board_adopt_project`) carries **9 backlog lanes that target exactly these classes**: the
> self-scoped `refresh_workspace` tool, session activity provenance, the post-restart resume
> nudge, the dead-child busy cell, the resume-nudge read contract, disk-pressure notice
> freshness, worker session hygiene, the hung health-pass reap bound, and the SSE
> phantom-busy attach. They have sat in backlog since adoption — the planned fixes for items
> 1/5/6's neighborhood are written but not chartered. A formal model proving a class is not
> a fix.
>
> ## Acceptance
>
> Each checkbox closes with a named fix + a permanent pin or model per the bug-to-pin
> procedure (#2416) — no skipped pin, no weakened assertion. The wake-cadence item closes
> with #2391's merge.

---

## 1. The class mechanisms

### 1.1 Class 1 — Build-cache EmptyDir evictions kill pods mid-work

**Mechanism.** The workspace pod's Go build economy lives on a **disk-backed emptyDir with
an 8Gi SizeLimit** (`controller/internal/workspace/pod_builder.go`, the `build-cache` volume
+ the two SubPath mounts at `/sandbox-cache/go-build` and `/sandbox-cache/gotmp`;
`GOCACHE`/`GOTMPDIR` point there via `platformBaseEnv`,
`controller/internal/workspace/platform_env.go:75-76`). The volume comment states the trade
explicitly: *"8Gi SizeLimit bounds it per pod; exceeding it evicts the pod, which is the
correct failure mode for a cache that dies with the pod anyway"* (CODE:
`pod_builder.go`, the `build-cache` volume literal). The trade has two kill paths:

1. **Per-volume eviction** — a lane that inflates `GOCACHE` past the 8Gi bound makes the pod
   an eviction candidate **while the pod is mid-turn**: kubelet evicts, the container dies,
   the in-flight turn produces no turn-end frame. **MEASURED** (issue #2420: pods killed
   while lanes ran during the 0.44.48–.51 window; the work survives on the PVC, the
   in-flight turns do not).
2. **Node-pressure eviction** — the emptyDir consumes **node** disk (it is not PVC-backed),
   so sustained concurrent Go lanes push the node toward kubelet's disk-pressure thresholds;
   kubelet's node-pressure eviction then kills pods (this pod and possibly neighbors)
   regardless of per-pod politeness. **INFERRED** from the CODE facts (disk-backed emptyDir;
   the doc record `docs/operator/storage.md` "Why ephemeral-storage limits are not set"
   explicitly counts the build-cache emptyDir as a node-disk consumer).

The residual gap is not the cache economy itself (#1758's PVC-fill fix was real — the
55%→93%-in-minutes PVC fill it stopped was the worse failure) but the **failure mode at the
boundary**: cache growth is *regenerable* state, yet its eviction kills *irreplaceable*
state (the live turn). No commit in `2a692dbaa..ffe345110` touches the class (**MEASURED**:
the issue's zero-hit grep). The fix shape (issue-quoted): a **persistent-cache mount or an
eviction-safe cache strategy** + a pin per #2416. §6.0 of the fix lanes must also note the
compose with class 6: every eviction kill is a `#1505`-shaped cut without a receipt — the
resume-replay design (§6) is the loss-repair backstop for exactly this neighborhood.

### 1.2 Class 2 — Liveness-renewal plane failures (the #2043/#2128 class)

**Mechanism.** The ladder's renewal plane has two landed correctness layers — #2043's
two-clock split (`last_renewed_at` vs worker-anchored `last_progress_at`, the
heartbeat-lapse arm) and #2128's fresh-due-mark write-time belt (`applyRenewTx`'s
`NOT(...)` predicate, `pkg/board/reconciler.go:2892-2940`, `DueMarkObservationLagMs`
default 1000 ms; probe B on v0.44.20: park 05:23:13.2 → due-mark 05:23:13.5 → sweep renewed
05:23:13.887, +45 m, no nudge). Both are **decision-correctness** fixes. What no commit
touches (**MEASURED**: issue #2420's zero-hit grep across the landing range) is the
**transport/availability** plane underneath them: renewals still get **dropped under load**.
The two concrete drop seams (**CODE** anchors):

1. **Whole-sweep transaction abort.** `rc1Reclaims` runs the entire sweep — every victim's
   decide+write — inside **one** transaction (`pkg/board/reconciler.go:597-602`: `tx` opened
   at the top, `defer tx.Rollback`), and the write half propagates the first renewal error
   straight up (`reconciler.go:921-924`, `return 0, rerr`). One failed `applyRenewTx` (lock
   contention, statement timeout, connection drop) aborts the pass — **every** renewal,
   nudge, and reclaim decision in that sweep is discarded. The next sweep re-decides
   (self-healing), but under sustained PG contention passes fail repeatedly, the effective
   renewal rate drops, and leases lapse spuriously. There is no retry, no backoff, no
   typed counter: the failure is a log line. **INFERRED** (the load-coupling) from the
   CODE shape + the sandbox's own shared-DB pollution diagnosis precedent (worklog 1441's
   gates leg: flaky first-run shapes that reproduced on a pristine `origin/main` worktree
   and vanished on clean-state reruns of both trees — "shared-DB pollution from this
   sandbox's earlier deadlocked runs, not this change").
2. **Evidence-consult failure degrades to evidence-absence.** The decision arms consult the
   presence/liveness/busy sources (`AssigneeQuietSource`, `AssigneeBusySource`,
   `AssigneeLivenessSource` — `pkg/board/{quiet.go,busy.go,liveness.go}`; the
   `AssigneeLiveSource` seam joins them with lane W's re-land); the house posture is
   nil/unknown = inert or unknown-quiet-never-alerts (#2047 fail-toward-silence,
   #1685). Under load a degraded consult (relay stall, Redis stall, hub backlog) reads as
   **no evidence**, which routes the victim to the quiet arms — a healthy mid-turn worker
   gets nudged, and a sentinel-carrying one can wedge. **INFERRED** from the CODE posture;
   the issue's "drops renewals under load" is the MEASURED observation the fix must answer.

Fix shape (issue-quoted): **the renewal path's retry/backoff + the failure-mode pin** — a
failed renewal write or consult must DEFER the victim (re-decide next sweep with evidence
re-consulted), never read as evidence-absence; bounded retry with backoff; the failure
observable in the S4 vocabulary (`renewSource`/`reclaimReason`) and a counter.

### 1.3 Class 3 — litellm auth storms via traefik ingress (unattributed principal)

**Mechanism.** The litellm route is `ai.${SECRET_DEV_DOMAIN}` on the traefik ingress
(**CODE**: `talos-ops-prod/kubernetes/apps/home/localai/litellm/helm-release.yaml:787-815`,
`traefik.ingress.kubernetes.io/router.middlewares: networking-chain-authelia@kubernetescrd`).
The chain is `middlewares-rate-limit (500 avg / 1000 burst)` + `middlewares-secure-headers` +
`middlewares-authelia` forwardAuth (`talos-ops-prod/kubernetes/apps/networking/traefik/middlewares/middlewares-chains.yaml`;
`middlewares.yaml:73-79,135-150`) — authelia's `authResponseHeaders`
(`Remote-User`/`Remote-Name`/`Remote-Email`/`Remote-Groups`) put the principal's identity on
the request at the ingress. Three facts make the storm **unattributable** anyway:

1. **The ingress access logs drop headers by policy.** traefik accessLog is enabled (json)
   but the plan-03 discipline pins `fields.headers` to drop —
   `talos-ops-prod/kubernetes/apps/networking/traefik/app/helm-release.yaml:60-66`
   (*"plan 03: never retain request headers/cookies in logs"*). The identity headers never
   reach the logs, so "ingress log correlation" cannot attribute from them. **CODE.**
2. **In-cluster traffic bypasses the ingress entirely.** In-cluster callers hit the
   LoadBalancer service directly — the key rotator's own `LITELLM_BASE` is
   `http://litellm.home.svc.cluster.local:4000` (`talos-ops-prod/kubernetes/apps/home/localai/litellm/rotator/script.yaml`),
   and workspace pods' provider traffic rides the in-cluster relay/paths, not the
   `ai.` host. No authelia, no rate-limit middleware, no identity headers — nothing to
   correlate. **CODE.**
3. **litellm-side attribution keys on the API key, not the human.** SpendLogs and the
   budget machinery key spend/auth on the virtual key; a storming *credential* is visible,
   the storming *principal* behind it is not — and the credential churn surface (the
   rotator's dual-key windows, `rotator/script.yaml`'s generate→handoff→cutover→retire
   cycle; `docs/litellm-key-rotation-runbook.md`) widens the ambiguity during rotation.
   **CODE** (surface map) + **MEASURED** (issue #2420: observed during the model-hierarchy
   probe window; the storming principal is still unidentified).

Fix shape (issue-quoted): **attribute the principal first** — correlation must use
identity-bearing sources that survive the header-drop policy: authelia's own request log
(it records the authenticated user per request, independent of traefik's header policy) and
litellm's SpendLogs keyed to the calling key — then **rate-limit or fix the credential
churn at its source** (a per-caller virtual key on the `ai.` route, or an in-cluster
middleware arm for the bypassed service path).

### 1.4 Class 4 — Wake cadence: automatic delivery to idle sessions still fails (#2391)

**Mechanism.** The wake *semantics* landed (#2332 the one-wake-set, #2380 the hung-worker
escalation), but the **cadence** fix — the quiet-threshold wake that wakes turn-idle claim
holders independently of the lease TTL — sits **closed-unmerged**. The facts:

- **The 2026-12-16 starvation incident** (PR #2391 body, **MEASURED**): seven worker
  sessions completed turns and went idle 13–28 minutes; every wake arm the board owns keyed
  on lease-DUE rows, so the 24 h lease-TTL change (0.44.50) had silently stretched the nudge
  cadence to one day.
- **The manual-wake finding** (the charter's named citation, **MEASURED**): the
  tsk-windy-cyclone-weeds lane's record leg — *"the orchestrator MANUAL WAKE resumed the
  stalled turn mid-leg (the wake mechanism works first-hand worker-side)"* (branch commit
  `ce13cca1a`, the session-26 leg); PR #2391's body carries the same finding: *"The
  orchestrator manually woke four — the turns resumed immediately (the wake delivery itself
  works)."* Automatic delivery works only when a human pushes it.
- **The fix exists but is not on main.** The content lives on branch
  `fix/wake-cadence-live-session-truth` (commits `7cb9c7f53`, `56452d64a`, `706af5ed3`):
  `pkg/board/quiet_wake.go` (310 lines), `pkg/board/live.go`, `api/internal/app/board_live_source.go`,
  `api/internal/app/board_wake_restore.go`, plus the config knobs (`EngineConfig.QuietWakeThreshold`,
  `api/internal/config/config.go` `QuietWakeSeconds` + `LLMSAFESPACES_BOARD_QUIETWAKESECONDS`,
  default 900 s, ≤0 disables — the born-red control). **CODE** (branch tree).
- **The vehicle closed on a false premise.** PR #2391 was closed 2026-12-19T22:39Z as "the
  landed vehicle — the content is ON MAIN (commit 7cb9c7f53 … verified in main's history)".
  That verification is **wrong**: `7cb9c7f53` is NOT an ancestor of main
  (`git merge-base --is-ancestor 7cb9c7f53 main` → not-ancestor; the commit is reachable
  only from the fix branch), and `QuietWakeThreshold`/`quiet_wake` grep **zero** hits on
  main's `pkg/`+`api/` (**CODE**, verified this audit). The issue's premise stands: the
  cadence fix is not landed.
- **The semantic conflict is real.** The branch forked main at `016706ce1` (#2403, Dec 17).
  Since then main's config struct evolved in exactly the branch's edit neighborhoods:
  `api/internal/config/config.go` gained `DueMarkObservationLagMs` (#2128),
  `ResumeReconcileGraceSeconds` (#2402), `PresenceV2`, `LadderV3`, `WorkerCap` (#2265) —
  and `pkg/board/reconciler.go` gained the #2402 resume-reconcile arms. The branch's diff
  (`config.go +14`, `reconciler.go ±129`, `service.go`, `board.go`) no longer applies
  cleanly against main's evolved struct — **the reconcile is semantic, not textual**: the
  quiet-wake arm must compose with the #2402 resume-reconcile and the #2128 belt on the
  post-#2417 main. **CODE** (both trees).

Fix shape: **re-land the branch content onto current main** (the config-struct reconcile +
the compose re-verification), then close item 4 with **#2391's re-land merge** (the issue's
own acceptance: "The wake-cadence item closes with #2391's merge") + the runtime-validation
pin the PR close itself flagged as open (the AUTOMATIC delivery cadence never verified
post-landing; only the manual wake is proven).

### 1.5 Class 5 — Stillborn spawns: the class is only fixed on the pi leg

**Mechanism.** The #2348 incident (0.44.47: every pi-harness pod lost its model dropdown —
`fs.protected_symlinks` denied uid-1000 reads through uid-2000-owned config links in the
world-writable-sticky `/pi-agent`) was fixed in two trains (**MEASURED**, the CHANGELOG +
   git history): **v0.44.49** — the uid-1000-owned config links (`41fe1daba`, PR #2349) and
   **v0.44.50** — the r2 pi lock-file fix, the /tmp-discipline target dir (`6d043d895`, PR
   #2352). The residual gap is
the **verification boundary**, not the root cause:

1. **The flash leg's attach was probe-validated; the glm-5.3 leg was not.** The
   project-tier model attach (design 0077 §11.1) was probe-validated for
   `thekaocloud/glm-5.3-flash` — verdict **MATCH** end-to-end through the R4 spawn path
   (**MEASURED**: `probe-2307-model-tier/tsk-valued-recital-wiggles-observed-model.md`:
   session metadata `Name: glm-5.3-flash`, `Provider ID: thekaocloud`; row
   `resolvedModel` source `project`). The non-flash `glm-5.3` project-tier attach was
   **never re-validated post-fix** (**MEASURED**: issue #2420).
2. **The spawn-side model-stamp verification never ran.** The spawn-side gate exists
   (`cmd/workspace-agentd/model_preflight.go` — the three legs: (a) the writer's
   model-source report, (b) the resolution warning marker, (c) the IMAGE-catalog probe, the
   A8-twin `model_catalog_failed` refusal posture) — but it validates *config-vs-image*,
   and no fresh worker spawn has happened since Dec 17 to exercise even it (**MEASURED**:
   issue #2420, "no spawns since Dec 17"). The *stamp* half — does the spawned session's
   actually-booted model match the story row's `resolvedModel` stamp — has **no permanent
   pin anywhere**; the only instance of that check is the one-off probe procedure itself.

Fix shape (issue-quoted): **a re-validation lane per harness leg** (pi + opencode, flash and
non-flash refs) **+ the model-stamp check as a permanent pin** (the probe becomes a born-red
tier-1/2 pin per §3.5).

### 1.6 Class 6 — The refresh turn-cut (#1505 force semantics)

**Mechanism.** The refresh-compute path is the force path by binding owner decision
(#1505): the user-initiated refresh bypasses the #761 session drain and deletes the pod
immediately; the UI warning is the consent; **"In-flight turns die by design on force"** is
the documented endpoint contract. Post-#1507 the suspend path is a *bounded graceful
termination, not a session-completion wait* (**CODE**:
`controller/internal/workspace/phase_suspend.go:93-110` — *"NO busy-session gate on the
suspend path … the pod is deleted either way … Busy sessions are NOT saved by waiting"*):
pod deletion → kubelet SIGTERM → agentd's serial shutdown (**CODE**:
`cmd/workspace-agentd/main.go:749` `runShutdown` — HTTP drain 25 s → bg wait 5 s → harness
child SIGTERM→SIGKILL), hard-cut bounded by `terminationGracePeriodSeconds` 660 s
(**CODE**: `helm/values.yaml:94`, the #1507 knob). Nothing in the shutdown chain attempts a
**turn-level** drain — the child is killed ~35 s in whatever the generation is doing.

The loss is silent because the landed auto-resume cannot see this cut:
`cmd/workspace-agentd/turn_resume.go` (#1732 leg A2) classifies infra loss from a **turn-end
frame** (finish `"unknown"` with no `session.error` = roll-classified, re-prompt ONCE,
`TurnResumeText`, the 2.x `msg_resume_<id>` idempotent inbox dedup). A pod-death cut
produces **no turn-end frame** — the classifier's process dies with the pod — so on the new
pod there is nothing to classify and nothing to emit. **MEASURED** (issue #2420): two
orchestrator turns died mid-POC on Dec 17; *"the refresh receipt warns of it, and the
auto-resume re-drives found nothing to emit."* The receipt itself is honest about the cut
and over-promising about the recovery (**CODE**: `cmd/workspace-agentd/refresh_workspace.go`
— `Detail`: "in-flight turns are cut by design (#1505 force semantics …)";
`Resume`: "Your session resumes on your next message; #2222's turn-resume re-drives an
interrupted turn" — the promise #2420 shows is not kept for this class). By design ≠ free:
the loss is silent at the turn boundary. §6 develops the two candidate fix designs and
recommends one.

---

## 2. The file map — the exact files/repos each fix touches

Repo A = `llmsafespaces` (this repo), repo B = `talos-ops-prod`. The charter's "helm/ chart
workspace-pod templates" resolves precisely: the helm chart carries the **Workspace CRD**
(`helm/crds/workspace.yaml`) and the controller deployment; the workspace **pod spec** is
rendered by the controller's pod builder (`controller/internal/workspace/pod_builder.go`) —
that Go builder *is* the workspace-pod template. Chart-level knobs follow the landed
board-knob pattern (`helm/templates/api-deployment.yaml` env render + `helm/values.yaml`
default + a `helm/board_*_chart_test.go` pin — the `resumeReconcileGraceSeconds` precedent).

| Class | Repo | Files |
|---|---|---|
| **1 — build-cache eviction** | A | `controller/internal/workspace/pod_builder.go` (the `build-cache` volume + mounts), `controller/internal/workspace/platform_env.go` (GOCACHE/GOTMPDIR), `controller/internal/workspace/build_cache_test.go` (existing pins to extend), **new** in-pod cache-prune arm if the eviction-safe strategy is chosen (the agentd/runtime side, `pkg/agent/` mount consumers), `helm/values.yaml` (+ `helm/templates/controller-deployment.yaml` if a controller knob is introduced), `helm/build_cache_chart_test.go` (new, the chart pin), `docs/operator/storage.md` (the decision record amendment) |
| **2 — renewal retry/backoff** | A | `pkg/board/reconciler.go` (`rc1Reclaims` sweep tx shape, the write half's error arm at `:922`, the consult-failure arms), `pkg/board/engine.go` (retry/backoff budget, knob lattice), `pkg/board/quiet.go`/`busy.go`/`liveness.go` (consult failure typing), `pkg/board/service.go` (seam wiring), **only if** a runtime knob is wanted: `api/internal/config/config.go` + `helm/templates/api-deployment.yaml` + `helm/values.yaml` (see §4's serialization rule — the compile-time-default posture avoids the file entirely, the #2043 v1 precedent), the S4 plane `pkg/board/lease_events.go` (failure reason vocabulary), **new** `pkg/board/renewal_retry_integration_test.go` |
| **3 — auth-storm attribution** | B | `kubernetes/apps/home/localai/litellm/helm-release.yaml` (the `ai.` ingress annotations — add the per-caller virtual-key/PR-auth middleware; litellm config for SpendLogs keying), `kubernetes/apps/home/localai/litellm/rotator/script.yaml` (the churn window's audit leg), `kubernetes/apps/networking/traefik/middlewares/middlewares.yaml` (+ `middlewares-chains.yaml`) — a new rate-limit/whitelist middleware for the `ai.` route and/or the in-cluster service path, `docs/litellm-key-rotation-runbook.md` (the correlation runbook: authelia log ↔ SpendLogs join), `docs/rotation-tool-runbook.md` (the churn-window alerting leg). Repo A: **none required** for attribution; optional follow-up if the storming principal is a workspace leg: the relay's per-principal key surface (`helm/templates/llm-relay-router.yaml` quota knobs already per-workspace) |
| **4 — wake cadence (#2391 re-land)** | A | from the branch: `pkg/board/quiet_wake.go` (new), `pkg/board/live.go` (new), `pkg/board/board.go` (`EngineConfig.QuietWakeThreshold` + `quietWakeThresholdOrDefault`), `pkg/board/reconciler.go` (the arm's call sites), `pkg/board/reads.go`, `pkg/board/rows.go`, `pkg/board/service.go`, `pkg/board/ladder_metrics.go`, `api/internal/app/board_live_source.go` (new), `api/internal/app/board_wake_restore.go` (new), `api/internal/app/board_liveness.go`, `api/internal/app/app.go` (wiring), **`api/internal/config/config.go` — the serialization point** (`QuietWakeSeconds` + `LLMSAFESPACES_BOARD_QUIETWAKESECONDS`, reconciled into main's evolved Board struct), `api/internal/config/config_test.go`, `api/internal/handlers/proxy_connections.go` (the branch's touch), `helm/templates/api-deployment.yaml` + `helm/values.yaml` + **new** `helm/board_quiet_wake_chart_test.go` (the chart pin — the `resumeReconcileGraceSeconds` precedent), `sdks/openapi.yaml` (`assigneeLiveState`), the branch's worklog `worklogs/1427_2026-12-16_quiet-wake-cadence-live-session-truth.md` (restore on the re-land — it is absent from main), `CHANGELOG.md` |
| **5 — spawn/stamp re-validation + pin** | A | `cmd/workspace-agentd/model_preflight.go` (leg (c) extension: the stamped-ref comparison), the pin file **new** `pkg/board/model_stamp_pin_test.go` or the agentd-side integration pin (see §3.5), `pkg/board/reads.go` (row `resolvedModel` read for the pin), the probe artifacts `probe-2307-model-tier/` pattern (the re-validation runbook leg), `docs/automation/workflow-patterns/` or the sprint-board-patterns doc (the re-validation lane charter template) |
| **6 — refresh turn-cut (resume-replay, §6)** | A | `cmd/workspace-agentd/refresh_workspace.go` (the restart marker's pending-turn hint at DECISION time — `writeAgentRefreshRestartMarkers` extension), `cmd/workspace-agentd/turn_resume.go` (the boot-replay pass riding the existing ONE-bounded-resume + `msg_resume_` idempotency), `cmd/workspace-agentd/boot_harness.go` (the boot-time sweep call site), `cmd/workspace-agentd/sessionstate/` (the transcript's dangling-instruction read), **new** `cmd/workspace-agentd/turn_resume_boot_replay_test.go`, `helm/values.yaml` only if the replay budget becomes a knob (recommendation: it does NOT — reuse the #1732 budget constants, no new knob), **no controller change, no api/internal/config change** under the recommended design (Design A would additionally touch `controller/internal/workspace/phase_suspend.go` + `pod_builder.go`'s termination budget — recorded in §6 for the rejected arm) |

The meta-gap (issue §"The meta-gap"): the orphan `prj-crimson-radar-endures` (`restart-resilience`,
adopted via #2309 `board_adopt_project`) holds 9 backlog lanes — verified live this audit
(board_list): `tsk-rugged-porcupine-seizes` (refresh_workspace self-scoped tool),
`tsk-savvy-sequoia-invokes` (session activity provenance), `tsk-rich-quadrant-sweeps`
(post-restart resume nudge), `tsk-rested-chevron-waits` (dead-child busy cell),
`tsk-insular-pheasant-prosper` (resume-nudge read contract), `tsk-lacy-stockade-mows`
(disk-pressure notice freshness, #2291), `tsk-smooth-vestibule-kicks` (worker session
hygiene), `tsk-primal-rodeo-mines` (hung health-pass reap bound), `tsk-early-podium-feels`
(SSE phantom-busy attach). Note: `tsk-rugged-porcupine-seizes`' tool already exists on main
(`cmd/workspace-agentd/refresh_workspace.go`) while its row sits in backlog — the lane
re-charter must reconcile row-vs-tree before re-drive (§5.6's criterion 0). These lanes
compose with (not duplicate) this doc's lanes: §4 orders them behind the six.

---

## 3. The pin map — born-red pins per the #2416 bug-to-pin procedure

Every pin: named, its file, what reddens it, its tier (#2416 §2 Q3) and its born-red
pre-fix posture. Family prefix `TestPin_*`; the mutation/stash-rerun proof per #2416 §3;
ledgers per #2416 §4. **No skipped pin, no weakened assertion** (the issue's acceptance).

### 3.1 Class 1 pins

- **`TestPin_BC_EvictionSafeCacheStrategyKeepsPodAlive`** — file:
  `controller/internal/workspace/build_cache_test.go` (extends the landed
  `TestGoCacheEconomy_*` family). Tier 1. Reddens against: the current pod spec — a pod
  whose cache usage crosses the 8Gi bound with no prune arm is evictable mid-turn (the pin
  asserts the chosen strategy — persistent mount or prune — makes the pod's kill path
  unreachable from cache growth alone). Born-red demonstrated by rendering the current
  pod_builder spec (the strategy absent) and asserting the pin's invariant fails.
- **`TestPin_BC_CachePruneBoundsBeforeEviction`** (if the eviction-safe strategy is chosen)
  — file: `controller/internal/workspace/build_cache_test.go` (or the agentd-side prune
  arm's own file). Tier 1. Reddens against: no prune arm — cache growth unbounded until
  SizeLimit eviction. Asserts the prune keeps usage under the bound (the eviction never
  fires from cache growth), and the prune is bounded/serialized (no unbounded IO).
- **Chart pin: `TestPin_BC_BuildCacheChartSurface`** — file:
  `helm/build_cache_chart_test.go` (new). Tier 1 (chart render). Reddens against: a values
  knob that never reaches the controller (the `resumeReconcileGraceSeconds` r1 finding's
  chart arm: the documented lever is dead if the value never renders).
- **`TestPin_BC_EvictionCutCarriesResumeMarker`** (the class-6 compose) — file:
  `cmd/workspace-agentd/turn_resume_boot_replay_test.go`. Tier 1. Reddens against: any
  pod-death cut (eviction included) leaving no replayable record. Asserts the eviction-shaped
  cut (no graceful shutdown, no turn-end frame) still replays once on boot (the §6 design's
  backstop) — this pin is shared with §3.6.

### 3.2 Class 2 pins

- **`TestPin_RP_RenewalWriteFailureDefersNotWedges`** — file:
  `pkg/board/renewal_retry_integration_test.go` (new; `-tags integration`). Tier 1
  (PG-gated leg, CI's Postgres service). Reddens against: current `rc1Reclaims` — a faulted
  renewal write aborts the sweep and the pass's decisions drop silently. Asserts: a renewal
  write failure marks the victim DEFERRED (re-decided next sweep, evidence re-consulted),
  never escalates the row (no nudge, no wedge, no attempt burn from a *transport* failure),
  and emits the typed failure counter/reason.
- **`TestPin_RP_ConsultFailureNeverReadsAsQuiet`** — file:
  `pkg/board/renewal_retry_integration_test.go`. Tier 1. Reddens against: the current
  fail-toward-silence degradation (a faulted presence/quiet/busy consult reads as
  evidence-absence → quiet arms). Asserts: an *error* (typed failure) from the consult arms
  the defer posture — only *honest absence* (a real nil) takes the quiet arms. The #2047
  "unknown quiet never alerts" boundary is asserted unchanged (the distinction: unknown ≠
  error ≠ quiet).
- **`TestPin_RP_RetryBackoffBounded`** — file: `pkg/board/renewal_retry_integration_test.go`.
  Tier 1. Reddens against: no retry exists. Asserts the retry budget is bounded with
  backoff (no per-sweep storm — the quiet-wake re-wake cadence discipline), and the budget
  exhaustion surfaces in the S4 vocabulary (`renewSource`/reclaim reason) rather than
  vanishing.
- **Pin: `TestPin_RP_SweepAbortCounterObservable`** — file:
  `pkg/board/renewal_retry_integration_test.go` (or `ladder_metrics.go`'s test file). Tier 1.
  Reddens against: the abort is a bare log line. Asserts the whole-sweep abort increments a
  published counter (the #2100-R4 auditability precedent: renewals are one-per-expiry, so
  the counter is rate-bounded).

### 3.3 Class 3 pins (talos-ops-prod — config/runbook pins)

- **Pin: the `ai.` route carries a rate-limit + attribution middleware** — file:
  `talos-ops-prod/kubernetes/apps/networking/traefik/middlewares/` (the chain under test)
  validated by the repo's flux/kustomize test lane (`talos-ops-prod/tests/`). Reddens
  against: the current chain (authelia only, no principal-scoped limit on the route). The
  assertion shape: the route's middleware list contains the rate-limit + the per-caller
  key middleware (the phase-2 arm lands only after attribution names the principal —
  phase 1's pin is the *attribution runbook* leg below).
- **Pin (runbook): the attribution join is documented and exercised** — file:
  `talos-ops-prod/docs/litellm-key-rotation-runbook.md` (the authelia-log ↔ SpendLogs
  correlation procedure + the header-drop constraint stated so no future lane re-learns
  it). Reddens (docs gate: the repo's docs checks) against: a runbook without the join or
  with the header-based correlation the policy forbids.
- **Pin (config): SpendLogs carries the calling key on every logged request** — file:
  `talos-ops-prod/kubernetes/apps/home/localai/litellm/helm-release.yaml` (the litellm
  config), validated in the repo's test lane. Reddens against: logging posture that drops
  the key identity (the attribution's data source).

### 3.4 Class 4 pins (the #2391 re-land carries the branch's pins + the runtime arm)

- The branch's born-red pins, carried verbatim onto the re-land (branch tree, **CODE**):
  `TestPin_QW_A_24hLeaseQuietHolderNudgedBornRed` (the arm disabled = the starvation world
  delivers nothing; armed = exactly ONE continue sentinel, `Reason=quiet_wake`, lease
  untouched, stage unmoved), `QW-B`..`QW-F` (the guards, ownership split, re-wake cadence,
  suspension skip, dead-claim reclaim with the LOUD cause), the app-side compose/restorer/
  live-source truth-table pins — files: `pkg/board/quiet_wake_integration_test.go`,
  `api/internal/app/board_quiet_wake_compose_test.go`, `api/internal/app/board_wake_restore_test.go`,
  `api/internal/app/board_live_source_test.go`.
- **`TestPin_QW_2391Reconcile_ComposesWithResumeReconcile`** (new on the re-land) — file:
  `pkg/board/quiet_wake_integration_test.go`. Tier 1. Reddens against: a re-land that
  double-arms with #2402's resume-time reconcile (the compose contract: the quiet wake's
  failed-delivery reclaim re-arms dead-session claims mid-run; the resume-time reconcile
  reaps refresh-ghost leases at resume — the two arms must stay independent, no
  coordination, no double sentinel on one row).
- **`TestPin_QW_ReconciledConfigStruct_DefaultsHold`** (new on the re-land) — file:
  `api/internal/config/config_test.go`. Tier 1. Reddens against: the semantic conflict
  itself — the re-land's `QuietWakeSeconds` must hold main's evolved Board struct intact
  (`DueMarkObservationLagMs`, `ResumeReconcileGraceSeconds`, `PresenceV2`, `LadderV3`,
  `WorkerCap` defaults byte-stable) and the env override (`LLMSAFESPACES_BOARD_QUIETWAKESECONDS`)
  must reach the engine (the chart arm below covers the render).
- **Chart pin: `TestPin_QW_QuietWakeChartSurface`** — file: `helm/board_quiet_wake_chart_test.go`
  (new, the `resumeReconcileGraceSeconds` precedent). Tier 1. Reddens against: the env var
  never rendering / the disable lever dead.
- **`TestPin_QW_AutomaticDeliveryCadence_Runtime`** (the gap the PR close flagged) — file:
  `pkg/board/quiet_wake_integration_test.go` (the tier-1 approximation) + the pod-e2e lane
  as the tier gap comment. Reddens against: automatic-only delivery (no manual wake) of a
  15-min-quiet claim holder within one threshold interval — the manual-wake finding's
  automatic counterpart, asserted so "automatic delivery only works when a human pushes it"
  can never be true again unnoticed.

### 3.5 Class 5 pins

- **`TestPin_MS_SpawnedSessionModelMatchesRowStamp`** — file: the agentd-side spawn-path
  integration pin (new, beside `model_preflight.go`'s tests in `cmd/workspace-agentd/`),
  with the board-side read pinned in `pkg/board/model_stamp_pin_test.go` (new) if the
  comparison runs board-side. Tier 1 (tier-2/pod-e2e gap comment: the real harness boot).
  Reddens against: a spawned session booting a model that differs from the story row's
  `resolvedModel` stamp without a loud refusal (today: nothing compares the two; the probe
  was a one-off human procedure). Asserts: the mismatch is the A8-twin typed refusal
  (`agentd.IsModelRefusalCode` family) surfaced on the story wait_reason, never a
  born-doomed session.
- **`TestPin_MS_ImageCatalogLeg_StampExtension`** — file: `cmd/workspace-agentd/`
  (the `model_preflight.go` test family). Tier 1. Reddens against: leg (c) validating only
  the config-carried ref — the pin extends it to the stamped ref so a project-tier override
  the image cannot serve fails the spawn loudly (the #2348 neighborhood's permanent guard).
- **The re-validation lane's evidence pins (MEASURED, not test pins):** per harness leg
  (pi, opencode) × model ref (flash, glm-5.3), the probe record lands in
  `probe-2307-model-tier/` with the session-metadata verbatim block (the
  `tsk-valued-recital-wiggles` record shape). The lane is not done until all four cells
  carry a MATCH or a filed deviation.

### 3.6 Class 6 pins (the resume-replay design, §6's recommendation)

- **`TestPin_RR_RefreshCutReplaysOnce`** — file: `cmd/workspace-agentd/turn_resume_boot_replay_test.go`
  (new). Tier 1 (pod-e2e gap comment: the real refresh mid-turn). Reddens against: current
  main — a refresh-cut turn leaves no replay (the Dec-17 POC loss, asserted as the born-red
  posture). Asserts: the new pod's boot re-drives the dangling instruction EXACTLY ONCE
  (the `msg_resume_` idempotency dedup; a supervisor restart re-observing the same
  dangling instruction re-POSTs the same id and the inbox dedupes).
- **`TestPin_RR_ReplayMarker_AtDecisionTime`** — file: `cmd/workspace-agentd/refresh_workspace.go`'s
  test family. Tier 1. Reddens against: a marker written at completion time (the M3
  ruling's failure). Asserts the pending-turn hint rides the DECISION-time atomic arm cycle
  (arm+marker one critical section — the landed ordering pin's extension).
- **`TestPin_RR_UserReengagement_NeverReplayed`** — file: `cmd/workspace-agentd/turn_resume_boot_replay_test.go`.
  Tier 1. Reddens against: replaying over a session the user already re-engaged (the #1732
  user-takeover clock, boot-time form). Asserts the boot replay honors the takeover guard
  verbatim.
- **`TestPin_RR_ReplayIsAuditable`** — file: `cmd/workspace-agentd/turn_resume_boot_replay_test.go`.
  Tier 1. Reddens against: a silent re-drive. Asserts the replay lands as the user-visible
  `TurnResumeText` (the owner's amendment: infra-loss never masquerades as silent user
  action) and the budget/cooldown counters record it.
- **`TestPin_RR_ReceiptResumeText_Kept`** — file: `cmd/workspace-agentd/refresh_workspace.go`'s
  test family. Tier 1. Reddens against: the receipt promising a re-drive that cannot fire
  (today's over-promise). Asserts the receipt's `Resume` text and the actual replay behavior
  agree (the promise the #2420 evidence caught broken).
- Design A's rejected-arm pin set (recorded for the decision trail, NOT landed):
  the #1505 forced-vs-drained controller matrix (forced+busy → deletes; org-idle-suspend+busy
  → still drains) and the turn-drain budget pins — files:
  `controller/internal/workspace/phase_suspend.go`'s test family, `pod_builder_test.go`.
  The §6 recommendation lands Design B; if the owner amends toward A, this set is the born-red
  starting point and §3.6's RR pins still apply to A's overflow case (A does not remove the
  replay need — the >T_drain cut still loses the turn silently without B).

---

## 4. The lane order and the conflicts to avoid

### 4.1 The order

1. **Lane W ("wake"): the #2391 re-land/reconcile** — class 4's fix body. FIRST, because it
   owns the serialization point (below) and unblocks the wake-cadence runtime validation
   (issue item 4's own acceptance: closes with #2391's merge).
2. **Lane C ("cache"): class 1** — the build-cache eviction safety. Parallel-safe with W
   (disjoint packages: controller + helm vs pkg/board + api); cheap root-kill that stops the
   pod-death churn that pollutes classes 5/6's runtime evidence.
3. **Lane R ("renewal"): class 2** — the renewal retry/backoff. After W if it needs a
   config knob (see 4.2); compile-time-default posture (the #2043 v1 precedent) lets it run
   parallel with W — the doc's default posture for this lane is **compile-time default**, so
   it queues only on `pkg/board/reconciler.go` behind W.
4. **Lane T ("turn"): class 6** — the refresh turn-cut resume-replay (§6). Code is disjoint
   from W/R (agentd-side); the runtime validation is cleaner after C lands (fewer eviction
   cuts masquerading as refresh cuts). Start allowed in parallel; validation gates last.
5. **Lane S ("spawn"): class 5** — the per-harness re-validation + the stamp pin. The pin
   can land anytime; the re-validation probes need live spawns on a stabilized platform —
   after W–T land, so the probes exercise the fixed platform and their evidence is not
   confounded by open classes 1/2/4.
6. **Lane A ("attribution"): class 3** — talos-ops-prod only, independent repo, no code
   conflicts with A's lanes at all. Phase 1 (attribution: runbook + log correlation +
   SpendLogs keying) runs immediately in parallel with everything; phase 2 (rate-limit
   placement / churn fix) gates on phase 1's named principal.
7. **Lane M ("meta"): the orphan re-charter** — the 9 backlog lanes of
   `prj-crimson-radar-endures` re-chartered against this doc's map (the issue's meta-gap).
   Runs last per-lane: each re-charter depends on which of the six lanes already closed the
   neighborhood (e.g. `tsk-rugged-porcupine-seizes` needs the row-vs-tree reconcile before
   any re-drive; `tsk-rich-quadrant-sweeps` composes with lane T's replay).

### 4.2 The conflicts to avoid

- **`api/internal/config/config.go` is the serialization point** (the charter's named
  conflict): lane W's reconcile rewrites the Board struct neighborhood the branch's hunks
  target, on top of main's post-fork evolution (`DueMarkObservationLagMs` #2128,
  `ResumeReconcileGraceSeconds` #2402, `PresenceV2`, `LadderV3`, `WorkerCap` #2265). **Every
  other lane that would add a knob to that file queues behind lane W.** Lane R's default
  posture (compile-time engine constants, the #2043 v1 precedent) avoids the file entirely;
  lane T's recommended design adds no knob; lane C's knob is a controller/deployment value,
  not a Board-struct field. If any lane must open the file before W merges, it re-bases on
  W's branch — never stacks independently.
- **`pkg/board/reconciler.go`**: lane W (the quiet-wake arm call sites) and lane R (the
  retry/defer arms) both touch it. Serialize R after W's merge; the compose pin
  (`TestPin_QW_2391Reconcile_ComposesWithResumeReconcile`) is W's deliverable and R must not
  regress it (R's pins run with W's in the same integration suite).
- **`helm/values.yaml` / `helm/templates/api-deployment.yaml`**: lane W (the
  `quietWakeSeconds` env render) and lane C (a controller value, different section) —
  same files, trivial-union risk only; coordinate the CHANGELOG `[Unreleased]` placement
  (the #2391 rebase note's discipline: single top `[Unreleased]`, entries below it) and the
  chart-test naming (`board_*`/`build_cache_*` distinct).
- **`cmd/workspace-agentd`**: lane T and lane S both touch agentd files but disjoint ones
  (`refresh_workspace.go`/`turn_resume.go`/`boot_harness.go` vs `model_preflight.go`/the
  manager tools). The package is ONE suite — the shared-PG/heavy-suite contention trap
  (#2416 §5: "one suite at a time") applies: no concurrent full-suite runs from two lanes;
  serial or isolated-DB.
- **CHANGELOG + worklog numbering**: every lane — explicit paths only (#2416 §4 trap), the
  bot-assigned worklog numbers (repolint gate), the `[Unreleased]` single-header discipline.
- **talos-ops-prod**: lane A is the only writer; no A-repo conflict, but the flux sync
  discipline (the repo's own runbooks) and the never-self-merge review loop apply identically.

---

## 5. The per-lane acceptance criteria

Every lane: TDD born-red per #2416 §3, ledgers per §4, gates green, PR Refs #2420,
AI reviewer to APPROVED — **never self-merge**. A lane implementer needs nothing beyond
this doc + their charter.

**Lane W (the #2391 re-land — class 4).**
- [ ] The branch content (`7cb9c7f53`..`706af5ed3`) re-lands onto current main with the
  config-struct reconcile: `api/internal/config/config.go`'s Board struct carries
  `QuietWakeSeconds` beside main's evolved fields with all pre-existing defaults
  byte-stable; `TestPin_QW_ReconciledConfigStruct_DefaultsHold` born-red→green.
- [ ] The full branch pin set (QW-A..QW-F, the compose/restorer/live-source pins) green on
  the rebased head; the compose pin with #2402 green.
- [ ] The chart surface: `helm/templates/api-deployment.yaml` renders
  `LLMSAFESPACES_BOARD_QUIETWAKESECONDS` from `.Values.board`; the chart pin green; the
  disable lever (`<=0`) reaches the engine.
- [ ] The runtime arm: `TestPin_QW_AutomaticDeliveryCadence_Runtime` green (tier-1) with the
  pod-e2e gap comment filed.
- [ ] The worklog `worklogs/1427_2026-12-16_quiet-wake-cadence-live-session-truth.md`
  restored on the re-land; CHANGELOG entry; PR Refs #2420; reviewer APPROVED; **merge
  closes issue item 4** (the issue's acceptance wording).
- [ ] The PR body records the audit correction: the vehicle-close's "content on main" claim
  was false (not-ancestor + zero-grep evidence cited).

**Lane C (build-cache eviction safety — class 1).**
- [ ] The chosen strategy (persistent mount vs prune arm) implemented in
  `controller/internal/workspace/pod_builder.go` (+ the prune arm's runtime side if chosen);
  `TestPin_BC_EvictionSafeCacheStrategyKeepsPodAlive` born-red→green.
- [ ] If prune: `TestPin_BC_CachePruneBoundsBeforeEviction` green (bounded, serialized,
  under-the-bound invariant).
- [ ] Chart/value surfaces render (if a knob); `TestPin_BC_BuildCacheChartSurface` green.
- [ ] `docs/operator/storage.md` decision record amended (the #1758 trade superseded with
  the new trade + its rationale).
- [ ] The class-6 compose pin (`TestPin_BC_EvictionCutCarriesResumeMarker`) green once lane
  T's replay lands (or the shared pin assigned to T with C asserting the eviction posture).

**Lane R (renewal retry/backoff — class 2).**
- [ ] The renewal write failure → DEFER (not wedge, not evidence-absence):
  `TestPin_RP_RenewalWriteFailureDefersNotWedges` born-red→green.
- [ ] The consult failure typing: `TestPin_RP_ConsultFailureNeverReadsAsQuiet` green (error
  ≠ unknown ≠ quiet; #2047 boundary asserted unchanged).
- [ ] The bounded retry/backoff: `TestPin_RP_RetryBackoffBounded` green (no storm; budget
  exhaustion visible in the S4 vocabulary).
- [ ] The sweep-abort counter: `TestPin_RP_SweepAbortCounterObservable` green.
- [ ] No knob added to `api/internal/config/config.go` unless lane W has merged (the
  serialization rule) — the default posture is compile-time engine constants, stated in the
  PR body.

**Lane T (refresh turn-cut resume-replay — class 6, §6's recommendation).**
- [ ] The DECISION-time marker extension: the pending-turn hint rides the atomic arm cycle;
  `TestPin_RR_ReplayMarker_AtDecisionTime` green.
- [ ] The boot replay pass: `TestPin_RR_RefreshCutReplaysOnce` born-red→green (exactly one
  re-drive; the `msg_resume_` dedup; restart-stable id derivation).
- [ ] The guards: `TestPin_RR_UserReengagement_NeverReplayed` green; `TestPin_RR_ReplayIsAuditable`
  green (user-visible `TurnResumeText`, budget/cooldown recorded).
- [ ] The receipt truth: `TestPin_RR_ReceiptResumeText_Kept` green (the `Resume` text and
  the behavior agree).
- [ ] No controller change, no `api/internal/config` change (the §6 recommendation's
  boundary), stated in the PR body; the Design-A overflow note recorded.
- [ ] PR Refs #2420; reviewer APPROVED; never self-merge.

**Lane S (spawn/stamp re-validation + pin — class 5).**
- [ ] `TestPin_MS_SpawnedSessionModelMatchesRowStamp` born-red→green (the mismatch is the
  typed A8-twin refusal on the story wait_reason, never a born-doomed session).
- [ ] The leg-(c) stamp extension: `TestPin_MS_ImageCatalogLeg_StampExtension` green.
- [ ] The four re-validation cells (pi/opencode × flash/glm-5.3) each carry a MATCH-or-deviation
  record in `probe-2307-model-tier/` (the `tsk-valued-recital-wiggles` record shape), run
  on the post-W/C/R/T platform.
- [ ] The probe procedure referenced as the pin's runbook source (the one-off → permanent
  conversion stated in the PR body).

**Lane A (auth-storm attribution — class 3, talos-ops-prod).**
- [ ] Phase 1: the attribution join documented in `docs/litellm-key-rotation-runbook.md`
  (authelia request log ↔ litellm SpendLogs, keyed on time+path+calling key; the
  header-drop constraint stated); the SpendLogs-carrying-key config pin green in the repo's
  test lane.
- [ ] The storming principal identified or the correlation window armed (the phase-2 gate).
- [ ] Phase 2 (gated): the rate-limit/per-caller-key middleware on the `ai.` route and/or
  the in-cluster path, the churn-window alert leg on the rotator; the middleware pin green.
- [ ] talos-ops-prod PR with the same review discipline (APPROVED, never self-merge).

**Lane M (the orphan re-charter — the meta-gap).**
- [ ] Each of the 9 backlog rows re-chartered with: its neighborhood's lane outcome (closed
  by W/C/R/T/S/A — the row closes as a duplicate; or still open — the row re-scoped against
  §2's file map), and `tsk-rugged-porcupine-seizes`' row-vs-tree discrepancy reconciled
  first (the tool exists on main).
- [ ] No new code in lane M itself — it is a chartering lane; its PRs are board/docs ops
  only.

---

## 6. The refresh turn-cut — the two candidate designs and the recommendation

The owner has **pre-approved changing the #1505 by-design behavior** for this item. The two
candidates:

### 6.1 Design A — bounded turn-drain grace before the cut

At the refresh fire, give the in-flight turn a bounded budget to settle before the pod dies:
the agentd shutdown (or the controller's Suspending phase) detects a streaming generation
and holds the harness child alive up to `T_drain` (bounded well inside the existing 660 s
`terminationGracePeriodSeconds` — the current shutdown self-finishes in ~35 s and leaves the
budget unused), letting the turn-end frame land; the cut then proceeds exactly as #1505
specifies. The turn either completes (no loss — the #1732 classifier sees a normal finish)
or the budget expires (the cut, now with the marker recording the pending turn).

- **Touches:** `cmd/workspace-agentd/main.go` (`runShutdown`), `turn_resume.go`'s budget
  seam, `controller/internal/workspace/phase_suspend.go` (if the grace is controller-held),
  `pod_builder.go` (only if the termination budget changes), new pins (§3.6's Design-A set).
- **Pros:** the loss is prevented (not repaired) for turns that settle in time; no replay
  machinery; the transcript never carries a re-prompt.
- **Cons:** it re-fights #1505's root cause — **multi-agent pods never idle** (the binding
  decision's own words) and the #1507 record shows what waiting buys: busy flapped forever,
  `Suspending` hung 1 h+, and the gate was removed. A bounded timer narrows but keeps the
  hang: every refresh pays `min(T_drain, generation-remainder)` of latency — in this
  workspace orchestrator legs are multi-minute, so the common case pays the full budget for
  nothing. The `>T_drain` case **still loses the turn silently** unless the replay
  machinery exists anyway — A alone does not close the class, it narrows it.

### 6.2 Design B — resume-replay of the last in-flight instruction

Keep the cut exactly as today (force immediacy preserved, zero added latency). Repair the
**loss** instead of preventing the **cut**:

1. **Capture (DECISION time):** extend the restart marker that
   `refresh_workspace.go`'s `writeAgentRefreshRestartMarkers` already writes at decision
   time inside the atomic arm cycle ("a marker written at completion time is lost exactly
   when it is needed most" — the M3 ruling, landed) with the **pending-turn hint**: the
   calling session's id + the in-flight instruction's identity from the sessionstate
   authority (the last user message with no assistant turn after it — the transcript is
   PVC-persisted truth).
2. **Replay (boot time):** on the new pod, the agentd runs a boot-time sweep over
   claim-holder sessions whose transcript ends with a dangling user instruction (or whose
   marker names a pending turn) and re-drives it **once** through the #1732-A2 seam:
   `ResumeTurn` (V1 `POST /session/:id/message`; 2.x `POST /api/session/:id/prompt` with
   the idempotent `msg_resume_<id>` inbox id derived from the interrupted turn's message) —
   the same ONE-bounded-resume budget, cooldown, user-takeover guard, and auditable
   `TurnResumeText` (owner amendment: never masquerade as silent user action). The 2.x
   inbox dedups server-side: a supervisor restart re-observing the same dangling
   instruction re-POSTs the same id — one replay per lost turn, durable.
3. **The replay budget is #1732's, not a new knob** — no `api/internal/config` change, no
   controller change, no new helm surface.

- **Pros:** closes the **class**, not one edge — every pod-death cut (refresh force, the
  class-1 eviction kills, the compute-refresh class) gets the same once-only repair; builds
  only on landed, pinned, wire-proven seams (#1732-A2's classification asymmetry + idempotent
  re-drive, the M3 DECISION-time marker, the PVC transcript truth); the by-design change is
  the smallest that answers the owner's pre-approval: **the cut stays, the silence goes**.
- **Cons:** a generation that produced nothing still re-runs the instruction from its start
  (the instruction is the durable unit, not the partial output — that is the design's
  honest boundary, stated in the pin comments); the replay adds one user-visible message
  per lost turn (by design — auditability).

### 6.3 Recommendation: **Design B — resume-replay**

Rationale: (1) **A does not close the class** — the `>T_drain` case still loses the turn
silently, so B's machinery is needed regardless; landing A first buys a latency tax on
every refresh (the common case is a mid-generation orchestrator leg) to narrow a hole B
closes entirely. (2) **The #1505/#1507 record rules the drain out**: the binding owner
decision chose force *because* the drain never finds quiet on multi-agent pods, and the
post-#1507 code comment states the conclusion verbatim — *"Busy sessions are NOT saved by
waiting … Waiting provided no value and unbounded the latency."* A bounded timer is that
conclusion with a ceiling; B keeps the ceiling-free force semantics intact and repairs the
only thing that is actually by-accident: the silence. (3) **B composes, it does not
compete**: every seam it touches is landed and pinned (the #1732 ONE-bounded-resume + the
2.x idempotent inbox dedup; the M3 DECISION-time marker cycle in `refresh_workspace.go`;
the sessionstate transcript truth on PVC), so the new code is one boot-time sweep + one
marker field — the smallest diff on the smallest surface, with the born-red pin set of §3.6
as its contract. (4) The owner pre-approval is spent exactly where #2420 asks: *"By design
≠ free: the loss is silent at the turn boundary"* — B makes the boundary **loud and
recoverable** without touching the by-design cut itself.

If the owner amends toward A at review: A's pin set (§3.6's recorded Design-A block) is the
born-red starting point, and §3.6's RR pins still land — A's overflow case needs the replay
too, and the two designs compose (A narrows, B repairs what A cannot).

---

## 7. Traceability

- Issue #2420 — this doc's §0 (verbatim), §1–§6 (the six classes' fix designs).
- #2043 (two-clock split), #2128 (fresh-due-mark belt) — class 2's landed boundary; the
  class-2 lane composes with, never reopens, them.
- tsk-windy-cyclone-weeds — class 4's manual-wake finding (branch leg `ce13cca1a`; PR #2391
  body); the branch is the re-land's source tree.
- #1505 (force semantics, owner binding), #1507 (the gate removal record),
  #761 (the original drain gate) — class 6's boundary; §6 amends only the silence.
- #2348 + v0.44.49 (`41fe1daba`, #2349) + v0.44.50 (`6d043d895`, #2352) — class 5's fix
  boundary
  (talos-ops-prod roll history); `probe-2307-model-tier/tsk-valued-recital-wiggles-observed-model.md`
  — the flash leg's MATCH.
- #2416 (`docs/testing/bug-to-pin-procedure.md`) — every pin in §3: tier, born-red proof,
  ledgers, gates.
- #2391 — the serialization point's vehicle; §1.4 records the audit correction (closed
  unmerged; content not on main; the reconcile is semantic).
- prj-crimson-radar-endures — §2's meta-gap map; lane M re-charters its 9 rows.
