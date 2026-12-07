# Worklog: the pi harness's two live user-facing defects — stuck-busy sessions + first-turn message loss (2026-12-07)

**Date:** 2026-12-07
**Status:** complete; cluster verification pending the next release train (the fixes are agentd-binary-side)
**Related:** #2208 (this fix), #2164 (pi epic, parent), #2165 (the authority landing these defects ride), #1821 (busy-signal fragility, the class), 0073 lane 4 soak (the presence 401's M1 vacuity)

---

## The two reported symptoms

Live workspace `08d4585f-25a5-4379-8b83-eb9449624dba` (`bold-ridge-91`, harness `pi`, pod `-706f0f47`, 0.44.27):

1. **"Session always shows busy"** — the UI's busy badge latches and never clears.
2. **"Messages show up out of order"** — the first reply of a session does not stream; messages land late via history, in the wrong live order.

Reproduction was end-to-end over the real API (a minted owner JWT, the exact frontend flows: `POST /sessions/new` → `POST /message` with `clientMessageID` → `GET /events` (user stream) + `GET /contract-events` (the chat's fold feed)), plus direct pod-level probes (bridge SSE, control socket, statusz).

## Root cause 1 — the sidecar's harness_status poll never spoke the v1 control-socket contract (stuck busy)

`fetchHarnessStatus` (harness_driver.go) sent `controlRequest{V, Method:"harness_status"}` with **no `id`** — the v1 server (control_socket.go) rejects id-less requests: `bad_request: missing id`. Live proof: statusz on the pod answered

```json
{"healthy":false,"ready":false,"sessions":null,"sessions_ok":false,
 "last_error":"harness_status: bad_request: missing id"}
```

Consequences, all live-observed:

- **The API's busy-snapshot flights (#1821/#1848 — the frontend's ONLY authoritative busy-clear reconciliation) answered `snapshot_ok:false` for every pi workspace** (`fetchStatuszSessions` treats `sessions_ok:false` as non-authoritative, correctly). A busy badge latched by any `session.status busy` delta whose idle twin was missed (broker drop, reconnect gap, pump record loss) could then NEVER be authoritatively cleared: the lease recheck re-requests the snapshot, which fails again — "keep your state" forever.
- The authority store reader's LiveBusy source (`piBusy` reading the poller's store) was permanently empty (no poll ever landed).
- statusz/readyz/healthz reported unhealthy forever.

**Fix:** one line + the honest comment — `ID: int64Ptr(1)` (one request per connection; the correlation field only needs to be present). Born-red pin: `TestFetchHarnessStatus_SpeaksControlSocketV1` runs the poll against a REAL protocol-enforcing control socket (pre-fix: the exact live `missing id` error).

## Root cause 2 — the pump's discovery race loses a NEW session's first-turn records (message ordering)

pi writes the session file **at the first prompt** (live proof: the session-dir mtime is the first message's timestamp, not the create's), and the sidecar's event pump discovers rows by scanning that dir every 2s. **A new session's first turn therefore always starts before the pump can subscribe** — and the bridge's hub has no replay. Live proof (the first delivery to a fresh session): the authority's ABI stream opened the turn at seq 92 with the ASSISTANT's `MESSAGE_START` — `agent_start`, the busy mark, and the USER's `message_start`/`message_end` never folded at all.

Two user-visible effects:

- The chat's `MESSAGE_START(USER)` → landed-user reconcile never fires; the fold never announces the turn's own question; the reply's early frames are absent from the live transcript — messages arrive late/via history, "out of order".
- The first busy mark never crosses the ABI stream from the fold (the flip arm catches it only when parts start).

**Fix — the admission bootstrap (`bootstrapSessionFeed`)**: the admitter (the one component that ALWAYS runs before every turn) arms the session's fold inputs before prompting:

- **the FEED leg** — `piEventPump.ensureSubscribed`: the pump gains an ensure channel + live-subscription tracking (`markLive` after the SSE 200); the admitter waits (bounded 3s) for the subscription before `adapter.Send`. The pump remains the SOLE Ingest feeder ([Am. 2c] single projection — the admitter arms, never ingests); the EventTranslator's same-session serialization discipline is untouched.
- **the PHRASE leg** — `warmEmissionPhrase`: the emission translator (`emissionIDTranslator`) resolves the phrase from the local short-id replica, which the async warm worker fills ~1s after the FIRST FOLD — a race the first turn's frames lose: live proof, seq 92/93 left **harness-keyed** (`sessionId:"77f66…"`, no internal) while seq 94+ left phrase-keyed — and the chat's session filter (`evt.sessionId !== sessionId`) drops harness-keyed frames as another session's noise. The admitter now warms the replica (one bounded registry pull, floored 1/s, skipped when resolved) BEFORE the prompt, so every frame of the turn is phrase-keyed.

Both legs are best-effort and bounded; a miss degrades to the pre-fix shape (never worse, never blocking admission beyond the bounds). Born-red pin: `TestPiFirstTurnFoldIsComplete` — a first delivery to a file-less session must carry the USER message records AND the busy mark on the authority's stream (pre-fix: both assertions red, the exact live loss).

Also hardened while refactoring the pump into its object shape: the scan's LIST call is bounded to the tick (an unbounded 30s list would hold the select loop and starve the ensure channel); the subscriptions it spawns still ride the loop's long-lived ctx (the first cut of this bound wrongly flowed the scan ctx into `pumpSession`, killing every subscription after 2s — caught by the existing `TestPiUsageStreamMountsAndStreams` pin before it could land).

## Root cause 3 — the presence sink cached the kubelet-rotated SA token (found in the forensics, fixed alongside)

`platformPresenceSink` resolved the SA token ONCE at construction (its comment claimed "a mid-loop credential rotation is a pod restart" — false for projected volumes: `expirationSeconds: 600`, the kubelet swaps the file IN PLACE). Live proof: the sidecar's presence heartbeats answered `401 token not authenticated` every 15s from boot+10m on; the 0073 lane-4 soak's M1 ("presence=0, ZERO workspaces activated") is consistent with every pod's presence channel dying ten minutes in. Fix: the token is read per POST (`resolveToken`, injectable; `readBootstrapSAToken`). Born-red pin: `TestPlatformPresenceSink_RotatedTokenReachesWire` — a token swap between two beats must reach the wire on the second.

## Also landed (blocking the tree, not ours)

The untracked design-0064 S1 pin file (`sessionstate/busy_age_test.go`, authored TDD-red before the S1 derivation existed) failed to compile against the current `Admitter` seam — the whole `sessionstate` test package was un-buildable. Landed the minimal derivation it pins: `SessionView.BusyAge` (age derived at view time from the projection's re-stamped `busySince` — design 0064 I3: never an accumulated clock; zero when not busy). All of the file's pins (resurrection regression, zero-when-idle, chaos stress, -race hammer) pass; the full sessionstate suite is green. S1's statusz reader unification itself remains the 0064 lane's work.

## Verification

- `go build ./...`, `go vet`, `golangci-lint` (agentd + pkg/agent/pi): clean.
- `go test ./cmd/workspace-agentd/` (514s), `./cmd/workspace-agentd/sessionstate/` (121s), `./pkg/agent/pi/`: green — including every pre-existing #2165/#2203/#0073 pin.
- Born-red: all three new pins were authored against the pre-fix tree and red (missing id / missing user-message records / stale token on the wire) before their fixes.

## Residuals (observed, not fixed — filed for the lanes that own them)

- The bridge hub's drop-on-slow-consumer (64-record channel, no replay) still loses records mid-turn on a slow/hiccuping pump subscription. With statusz reconciled (root cause 1 fixed), a lost settle now heals through two independent paths: the authority's evidence-sweep ordered IDLE publication (≤~45s) and the busy-snapshot flight (≤ one lease cycle). A hub replay buffer would be the structural fix — it needs a cursor discipline the fold lacks (Ingest is not idempotent); that is design work, not a patch.
- Deleted sessions linger as ghost rows (aggregator cells + API index rows; the "harness count walk failed; serving the index value" warnings) — the #2151 lane-7 / index-tail class, adjacent but not these two symptoms.
- Cluster verification of all three fixes rides the next release train (agentd binary → overlay → HelmRelease); the live pod still runs 0.44.27.

## Review round 1 (CI race-detector finding, post-merge follow-up PR)

The PR's first CI run caught a genuine DATA RACE the local `-race` pass had missed (timing-dependent): the ledger's admission goroutine (`deliver → driveAdmission → Admit → bootstrapSessionFeed → warmEmissionPhrase`) reads `piPhraseWarmFloor`/`piPhraseWarmLast`/`piPullSessionShortIDs` while the FIRST-TURN PINS' cleanups write those same package vars unsynchronized — the admission goroutine legitimately outlives the test body (admission is async), so the test-side floor-zeroing/pull-seam swaps raced it. The post-merge runs on 1c8c92e6 passed only by timing luck; the defect was real.

Fix (both sides of the seam, one mutex):
- production: `warmEmissionPhrase` reads the pull fn var INTO a local under `piPhraseWarmMu` (the floor/last reads were already under it) — the call itself stays outside the lock.
- tests: every mutation of `piPhraseWarmFloor`/`piPhraseWarmLast`/`piPullSessionShortIDs` in the first-turn pins rides `piPhraseWarmMu` (swap and restore both directions).

Verified: `go test -race ./cmd/workspace-agentd/` full suite (600s) clean, the first-turn pins `-race -count=3` clean. The origin-plugin freeze-pin job's failure on the same first run was independent (pkg/agent/opencode, untouched by this diff; the post-merge runs on the same head passed it).

## Review round 2 (the v0.44.29 live-verification finding, PR follow-up)

The .29 cluster verification caught the bootstrap covering only HALF the production send surface. Live evidence (fresh session `western-almanac-weeds`, turn 05:32:59.26): the fold's first frame landed at 05:33:01.56 (the 2s discovery scan — the ensure never held), zero `MESSAGE_TYPE_USER` frames, agent_start lost — while the busy→idle deltas and statusz reconciliation (root cause 1) verified FIXED. The miss: the frontend's synchronous `POST /message` rides `actSend` → the ABI **Act** op → `piActor.Act`'s Send arm → `adapter.Send` — which bypassed the ledger/admitter where the bootstrap lived (the V2 outbox path carries it; V1 does not).

Fix: the actor's Send arm arms the same `seam.bootstrapFeed` before `adapter.Send` (both production routes now bootstrap). Born-red pin: `TestPiActSendFirstTurnFoldIsComplete` — drives the exact Act-op route for a new session's first turn and asserts the USER message records + busy mark reach the fold (red pre-fix, reproducing the live 2.3s-late fold; mutation: removing the actor's bootstrap call redds it).

## Review round 2 remediation (PR #2214, the deflake)

The r2 review's single merge-gating finding (test-integrity): the first-turn family redded 2/2 under its own claimed `-race -count=2` invocation — `TempDir RemoveAll: unlinkat … directory not empty`, the PR #1986 class. Mechanism: the pump's per-session readers were launched unjoined (`go pumpSession(...)` from both the scan and the ensure leg), so the fixture's `pumpCancel(); pumpWg.Wait()` joined only the loop while a reader parked inside `Ingest`'s WAL write raced the LIFO `t.TempDir` removal.

Remediation (the PR #1986 gated-join pattern, applied to the pump): `piEventPump` carries its `sync.WaitGroup` (set at `start` before any launch); both launch sites route through `spawnSession` (Add-before-go, Done-via-defer); `pumpScan` became the `scan` method so the loop, the ensure leg, and every reader share the one group the fixture already waits on. Verified with the reviewer's own invocation: the first-turn family `-race -count=5` green (was red 2/2); full agentd suite (516s) green; lint 0.
