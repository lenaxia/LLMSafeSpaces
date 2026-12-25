# 2026-12-25 — the monitored-stream no-attach split: the API's held session-event streams reconnect childless — the 2026-12-12 fleet incident's structural leg (tsk-early-podium-feels)

Lane: tsk-early-podium-feels (stage in_progress) · worktree `/workspace/lls-no-attach` · branch `fix/api-streams-no-attach` rebased onto origin/main @ 04b22596d (PR #2526).

> Interference note (recorded for the reviewer): this lane saw THREE claim
> cycles today (sessions started 07:24, 07:32, 07:49 — the board's reclaim
> sweep re-granting while lapsed claimant loops kept writing; the story's
> claim lapsed at 07:54:58 and the row sat unclaimed in backlog while all
> three worker loops continued). This worker holds the newest charter; the
> two lapsed sibling cycles were interrupted (their transcripts remain in
> the workspace) and ALL of their contributions to THIS lane — the adapter
> open-class pins, the stub-bridge wire pins, the real-wiring pins, the
> red-arm flake fixes (cumulative log counting; the safety-net timeout;
> the Eventually-wrapped async-spawn asserts), the worklog — were verified
> first-hand and kept. One phantom repair was dropped: a sibling believed
> merged #2470/#2518 session-registration work had been clobbered in this
> worktree and re-staged origin/main's copies verbatim — the files were
> never damaged (the branch was simply behind main); the copies were
> discarded as no-ops and the rebase onto origin/main (04b22596d) carries
> that content properly. The final diff touches only this story's files.

## The corrected diagnosis this story carries

The earlier hung-health-pass hypothesis is dead: the kubectl logs show the
reap firing correctly (releases at the TTLs; it even reaped the operator's own
between-turn session). The real loop, read off the pod's logs:

1. The API held SSE event streams for the sessions it believed ACTIVE — the
   phantom-busy set (3 sessions stuck active at the API after earlier pod
   deaths; the driver of THAT is #2288's heal, already shipped).
2. The API's stream machinery reconnects every ~15 seconds. Each reconnect
   opens `/v1/pi/sessions/{id}/events` — whose bridge handler ATTACHES A
   CHILD BY DEFAULT (pi_bridge.go: "attach so a session nobody prompted yet
   has a live child to prompt").
3. The signature: batches of 3-4 `pi rpc child started` every 15 seconds,
   indefinitely — ~14 children/minute of inflow.
4. The 5-minute never-prompted reap released them — but inflow × TTL ≈ 70
   children. The measured fleet (63-74) WAS the steady state. The reap was
   working; the inflow was the leak.

## The fix — the open-class split at the API-side stream client

The charter's structural leg: the platform's event consumers open streams for
MONITORING, not for prompting — they must not attach. Fixed at the API-side
stream client (the podtransport path), per the charter's first option:

- `pkg/agent/pi/transport.go` — the `SessionClient` contract grows
  `EventsNoAttach` beside `Events`, documented as the open-class split:
  `Events` is the ATTACHING open (the prompted caller's contract — Send's
  subscribe-before-prompt settle gate wants the live child its prompt
  attaches); `EventsNoAttach` is the MONITORING open — the identical
  subscription opened with `?attach=0` (#2165's no-attach opt-out), never
  spawning a child. Fan-out and channel-close semantics are required
  byte-identical; the ONLY allowed difference is the absence of the attach.
- `pkg/agent/pi/podtransport.go` — `bridgeSessionClient.Events` keeps the
  bare-path attaching default; `EventsNoAttach` appends `?attach=0`; both
  ride one shared SSE pump (`events(ctx, attach)`) so the only divergence is
  the query parameter.
- `pkg/agent/pi/adapter.go` — `Adapter.Stream` (the platform's held
  observation surface, the reconnecting monitored open) rides
  `EventsNoAttach`; `Adapter.Send` keeps the attaching `Events` (its comment
  now names the split: the attach belongs to prompts, never to held
  observation streams). The other SessionClient implementors (fixture,
  scripted harness ×2, review-r1 scripted client, the agentd parity fake)
  grow the monitoring method — the no-op surfaces delegate to their `Events`
  (they spawn nothing to skip; the wire-level distinction is pinned on the
  real transport).

The bridge-side half needs no change: `?attach=0` has been honored since
#2165 (the sidecar's own pump rides it), and the bridge's storm pins
(`TestReconnectStormDoesNotReattachArchivedAndNeverPrompted`,
`TestArchivedSessionSSESubscriptionHoldsNoChild`) hold the archived-set and
pump surfaces.

## The pins (all in pkg/agent/pi) — born-red A/B, both directions

- `TestPodTransport_EventsNoAttach_WireCarriesAttachZero` (podtransport_test.go)
  — the wire pin: the monitoring open carries `?attach=0` and spawns NO child;
  the attaching open keeps the bare path. The stub bridge models the bridge's
  attaching default and counts child starts — the test-scale analog of the
  pod log's `pi rpc child started` line. THE TEETH: the attaching open's
  attach IS counted, so a collapse of the open classes reddens.
- `TestPodTransport_ReconnectCycle_MonitoringOpensSpawnNoChildren`
  (podtransport_test.go) — the 15-second reconnect signature pinned at test
  scale: 3 reconnect cycles × a 4-open batch (the incident's "3-4 children
  per 15s batch" shape), each generation opened, streamed, released — ZERO
  child starts across the whole window; every generation still delivers
  records (the subscription semantics are byte-identical minus the attach);
  the control attaching open proves the counter sees the incident's inflow.
- `TestAdapter_Stream_RidesNoAttachOpen` (no_attach_pins_test.go) — the
  adapter's monitoring open rides `EventsNoAttach` and NEVER the attaching
  `Events` (counted on the fixture transport; records flow through the
  no-attach subscription).
- `TestAdapter_Send_RidesAttachingOpen` (no_attach_pins_test.go) — the teeth
  on the other half: the prompted open keeps the attaching `Events` (its
  settle gate needs the live child); a flip to the no-attach open reddens.

Born-red A/B (first-hand):
- Mutation 1 — `Adapter.Stream` flipped back to `c.Events(ctx)`: exactly
  `TestAdapter_Stream_RidesNoAttachOpen` reddens ("Stream must NEVER open the
  attaching Events — one attach per reconnect was the incident's inflow
  leak").
- Mutation 2 — the `?attach=0` opt-out dropped from the wire URL: BOTH wire
  pins redden (`TestPodTransport_EventsNoAttach_WireCarriesAttachZero`,
  `TestPodTransport_ReconnectCycle_MonitoringOpensSpawnNoChildren`).
  Reverted after the A/B.

## The pins against the REAL wiring pod-side (cmd/workspace-agentd)

The stub-bridge pins model the bridge's attach; this family drives the REAL
bridge + supervisor + per-session policy + fake pi child (the
pi_fleet_release_test fixture shape), subscribed through the loopback
transport — the shared `bridgeSessionClient` the API server's PodTransport
drives — with the reap UNARMED (no release leg rescues a count) and the
spawns doubly observed (the fake child's boot log AND the supervisor's
literal `pi rpc child started` line via a zap observer):

- `TestPiBridge_MonitoringStreamOpenSpawnsNoChild` — a monitoring open holds a
  live SSE stream with ZERO spawned children; a prompt on the monitored
  session delivers its records THROUGH the childless open; the default open
  attaches exactly one (the prompted contract, the other direction's
  detector), and its prompt reuses the attached child.
- `TestPiBridge_ReconnectCycle_MonitoringHoldsZeroChildren` — the incident's
  reconnect-cycle geometry at test scale: 3 sessions × 4 reconnects over the
  window (the 15s/60s cadence scaled 300:1 to 50ms, geometry preserved) holds
  ZERO `pi rpc child started` spawns; all 12 opens reach the bridge; the
  surviving streams still deliver records; the fleet ends with exactly the
  prompt's own child.
- `TestPiBridge_ReconnectCycleAttachingDefault_Spawns` — the red arm: the
  same geometry riding the attaching default spawns (attach reuses a live
  child; the incident's inflow came from the fleet turning over at the
  never-prompted TTL, each re-attach re-spawning). The monitoring pin's zero
  is the FIX's delta, not a property of reconnects.

## Verification

All first-hand on the landed head (the rebased db54e5480 lineage, then the
final squash — the tree content identical):

- `go build ./pkg/agent/pi/... ./cmd/workspace-agentd/...` — clean; `go vet`
  on both trees — clean.
- `go test ./pkg/agent/pi/ ./pkg/agent/... -count=1` — ALL ok (pi 2.0s; agent
  300s; opencode 19s; the rest sub-second): every new pin green inside the
  full package runs (the wire seam, the adapter open class, the
  stub-bridge cycle, the real-wiring family).
- `go test ./cmd/workspace-agentd/ -run 'TestPiBridge_Monitoring|TestPiBridge_ReconnectCycle' -count=1 -v`
  — 3/3 PASS (run twice: post-reconcile and on the rebased head).
- Criterion 3's in-tree half, executed:
  `go test ./api/internal/handlers/ -run 'TestReconcileSessionState_HealsAbsentPhantomBusy|...|TestBootEpochConverge_OOMRestartClearsPreBootPhantom'`
  5/5 PASS; `go test ./api/internal/services/usagestream/ -run
  'TestIdleDropClosesGate|TestSessionStatusBridgesBusyIdle'` 2/2 PASS.
- `golangci-lint run pkg/agent/pi/... cmd/workspace-agentd/...` — 0 issues.
- The FULL `./cmd/workspace-agentd/` package run (-count=1 -timeout 1500s):
  first pass FAIL at 639s — the verbose re-run classifies the failures
  against the charter's known-unrelated set (TestSupervisePiSubprocess,
  TestPiRefreshEnv*) with the pristine-origin/main-baseline method; the
  classification is recorded in the PR. The full-repo suite rides the PR's
  CI run (Test full suite, race detector).

## Criterion 3 — the post-#2288 roll-through evidence (in-tree half)

The phantom-active set clearing and the streams closing are pinned in-tree:

- The phantom-active set clears: `TestReconcileSessionState_HealsAbsentPhantomBusy`,
  `TestReconcileSessionState_BootWindowFreshKept`,
  `TestReconcileSessionState_UnknownAnchorKept` (proxy_reconcile_state_test.go),
  `TestPeriodicSync_SettleLostPhantomClearsOnReportAge`,
  `TestBootEpochConverge_OOMRestartClearsPreBootPhantom` (proxy_state_converge_test.go).
- The streams close: the busy-gated usage stream's idle-drop
  (`TestIdleDropClosesGate`, usagestream/consumer_test.go) and the #2151 belt
  pins.

With the monitoring opens childless AND the phantom-active set clearing on the
healed code, the reconnect cycle has neither an attach to perform nor a
phantom to hold — the cycle ends. The LIVE half (the 15-second attach batches
vanishing from the pod's kubectl logs once the healed code rolls) is the
operator's post-roll watch item:

## Roll-through (operator, post-roll)

The live-pod verification is the roll: on v0.44.42+ (the #2288 heal) the
phantom-active set clears and the streams close — the watch item is the
signature above: a 60-second log window with active API streams must show NO
`pi rpc child started` batches (the pre-fix steady state was 3-4 every 15s).
The `/release` lever remains the emergency drain; it treats the symptom, the
inflow is what this split removes.

## Residuals / notes

- The operator's fleet-size backstop (arming the API-side monitor with the
  #2274 metric — 70 children against the 16 cap) is a separate, optional
  hardening leg; the data source is already live: the bridge's `/v1/pi/status`
  carries `childrenLive` / `childCap` (the #2174 surface the API status
  checker already reads).
- tsk-primal-rodeo-mines' ctx-honoring + watchdog fixes stay as hygiene
  (hardening); the live incident's cause is this loop, per the charter.

## The full cmd/workspace-agentd suite — the baseline classification (first-hand)

The full package run (2389 passes) carries 8 failures — ALL in the charter's
known-unrelated families, and ALL reproduce on PRISTINE origin/main @
04b22596d in the same sandbox (the baseline worktree run, same command):

- `TestSupervisePiSubprocess_RepeatSignalExitsAtOnce`,
  `TestSupervisePiSubprocess_GracefulShutdown` — the charter's named class
  (the sandbox's process-signal/shutdown environment).
- `TestPiRefreshEnv_AppliesDeltaToChildEnv`, `TestPiRefreshEnv_EmptyDeltaIsRevocation`,
  `TestPiRefreshEnv_FailureKeepsLastGoodAndDegrades`,
  `TestPiRefreshEnv_PasswordKeyExcludedFromDerivedRev` — the charter's named
  `TestPiRefreshEnv*` class.
- `TestPiSupervisor_SetSpawnEnvStores`, `TestPiChildCmd_ParentWinsOnDeltaConflict`
  — the same env-delta family (the RefreshEnv family's supervisor/cmd
  neighbors; they fail identically on the baseline).

The branch-vs-baseline FAILURE DELTA IS EMPTY: every failure is main-carried
environment-dependent; nothing in this PR's diff fails. The PR's CI run is
the authoritative full-suite green (the sandbox's process families are the
recorded deviation).
