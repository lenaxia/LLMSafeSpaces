# Lane 4b: frontend truth re-sourcing — presence-backed busy flight, API presence watcher, gate-bridge demotion, lease TTL 30s

2026-12-08 · branch `fix/2151-lane4b-presence-busy-flight` · issue #2151 Option 5 lane 4b (phase-1 state audit findings D5/D6) · on `main` at 650823602 (lanes 1–4 merged, the v3 flip LIVE) · isolated worktree `/workspace/2151-lane4b-wt`

## §1 The flight re-source (D5)

`emitSessionStatusSnapshot`'s authority read — `fetchStatuszSessions`: a Kubernetes `Workspaces` GET, the pod password resolve, an HTTP round trip into agentd's statusz, which is itself a 3-way compose (the 15s-TTL `cachedState` cache over tracker latches, the idle-biased `ListSessions` join, the stale-grace floors) — is replaced, behind `board.ladderV3`, by ONE indexed `session_presence` read through the store (`Snapshot`, §3.3 derivations applied, phrase-joined, §see below). The `presenceFlightVerdict` names the failure directions:

| shape | verdict | behavior |
|---|---|---|
| channel beats fresh | **rows** | the rows ARE the answer (ms, not the ≤5s statusz budget) |
| channel row stale (agentd down, ≥ ~2 missed beats) | **unknown** | ok=false — the D10 hold ("keep your state"); NEVER rows: stale-true off decaying rows and false-idle are both refused |
| store read fails (postgres down) | **fallback** | today's statusz path, `Warn`-logged — the §3.6 no-regression rule, visible |
| no channel row (pre-flip pod) | **fallback** | the feature-off shape is honest BY DATA — statusz verbatim |

The row mapping is the lane-6 ruling applied at the flight (ONE busy vocabulary): only `idle` (and `dead`, the terminal settle) declares the turn ended — `mid_turn` and `suspended_ask` are live turns; `unknown` is the boot-window HOLD (rides `derived_busy=true`, status `"unknown"`) so the commit's removal path can never clear a latched badge on a measurement gap — never-idle at decision time. The phrase resolution is the SQL join itself (`si.short_id` through the LEFT JOIN, `deleted_at IS NULL`); a row the join cannot resolve degrades harness-keyed + flagged — NO Register, NO mint (the #1817 piece-3 no-mint ruling: the flight is a read surface over rows the publisher owns, not a user-facing emission surface; the statusz leg keeps its Register seam verbatim).

v3-off (flag off, or the store unwired): today's statusz path VERBATIM — the compose, the Register row loop, the D9/D10 markers, byte-for-byte (FP7).

## §2 The watcher (D6, the delta leg)

`api/internal/handlers/proxy_presence_watcher.go` — stateless diff-over-rows: ONE 2s watermark poll per replica (not per workspace, not per viewer): `RowsPublishedSince(published_at > watermark)`, phrase-joined, indexed (000064). Emits `session.status` deltas on transitions only; a re-published unchanged row (the loop's 60s attestation) is not a transition. Idempotency keys (`turn_seq`, `state_since`) ride the payload; duplicate-safety across the two API replicas is the board_sse fail-open precedent — both brokers stamp their own EventIDs, the frontend's per-session ordering watermark applies the newest evidence, duplicates are idempotent at the consumer.

The boot rule at the CONSUMER level: the FIRST poll after start seeds the diff state from rows WITHOUT emitting — an emission flood would mark every idle session unread (the idle delta's `hasUnread` mirror) and could false-idle nothing; the seed is silent and the 30s lease recheck owns convergence. `unknown` rows never emit (a measurement gap is not a verdict — the agentd-side boot window, honestly held). `dead` settles to the idle vocabulary. A failed poll (postgres down) fails open: no emission, the watermark holds, the outage window is re-read next tick (loss never happens, latency accrues) — and the error is counted (`/debug/vars`, `presence_watcher_*`).

The flag gates the loop start (`RunPresenceWatcher`: unwired or v3-off → returns; the deltas flow from the usagestream gate's bridge exactly as today).

## §3 The gate-bridge demotion

`usageBridge.SessionStatusWithInternal` retires behind the flip: v3-on it publishes nothing — session busy/status truth flows from the watcher; the bridge keeps its actual D1-B competence (billing, context persistence, title, agent-death, the #1884 resync cue). v3-off: today's emission verbatim (the additive internal id, the phrase translation).

## §4 The lease (the worst-case heal)

`BUSY_LEASE_MS` 90s → 30s, sweep 15s → 2.5s. The lease is the worst-case bound, not a heartbeat multiple: with the re-sourced recheck (one indexed SQL read) a missed delta heals in lease + sweep + flight ≈ ≤35s — the staleness contract's pills/ChatPage worst case. Typical freshness is NOT the lease (the watcher's deltas carry transitions ≤5s); the lease catches what the delta leg missed. Expiry still buys ONE authoritative recheck per window — never a hammer, never a self-made answer.

## §5 The pins (born red)

Go (unit, hermetic — `fakePresenceSource` over the new `presenceSource` seam):

- `proxy_presence_watcher_test.go` — W1 transition→phrase-keyed delta (internal id + idempotency keys); W2 re-publish silence; W3 restart re-seeds silently (no flood, no false idle); W4 unknown never emits; W5 the 2s cadence; W6 two-replica duplicate-safety (identical idempotency keys); W7 postgres-down fails open + watermark holds + visible; W8 agentd-down silence (no fabricated idle); W9 no-owner skip + fresh-transition recovery; W10 degrade-never-mints; W11 dead settles idle; W12 flag-off Run inert; W13 transition heard within one cadence; W14 the payload's wire shape.
- `proxy_busy_snapshot_presence_test.go` — FP1 rows served phrase-keyed (the lane-6 mapping); FP2 stale channel → honest unknown (ok=false, never rows); FP3 unknown row never answers idle; FP4 degrade-never-mints; FP5 postgres-down → statusz fallback RAN (the stub counted it — visible); FP6 never-published → statusz verbatim; FP7 THE flag-off parity pin (statusz consulted, the Register seam still mints — today's path byte-for-byte, with the presence source wired and full of rows the flag alone must refuse).
- `proxy_usagestream_demotion_test.go` — GB1 v3-on: no session.status from the bridge; GB2 v3-off: today's emission verbatim; GB3/GB4 the retained competence (agent-death, the write legs).

Go (integration, PG in CI) — `pkg/board/presence_2151_lane4b_integration_test.go`: the phrase join's truth (live row joins; NULL short_id, deleted, and never-indexed resolve to "" — never a mint) and the watermark read's truth (seed-all, quiet-poll-empty, transition-served-phrase-joined-ordered).

Frontend (vitest, injected clocks) — `SessionActivityProvider.lane4b.test.tsx`: **PS-1** a delta delivered at the watcher's 2s poll boundary flips a connected pill in ≤5s (no lease/snapshot dependency; the emission half of PS-1 is the Go W1/W13 pins); **PS-2** a MISSED delta heals via the lease recheck within 35s, ONE recheck per window — **verified born red**: with the pre-lane 90s lease restored the pin fails (no recheck can fire inside 35s), with the lane's 30s lease it passes.

Born-red on pre-lane main (verified on the pristine worktree): the three new Go test files fail to compile — `undefined: board.PresenceDeltaRow` (the read seam, the watcher, the verdict vocabulary, and the demotion branch do not exist there — the new-surface class); PS-2's behavioral red is the injected-clock proof above. The retimed legacy pins (#1821/#1848 lease-cadence tests) carry the new contract at 30s.

## §6 Verification

- `make fmt-check` clean; `go build ./...`, `go vet ./...`, `go vet -tags=integration ./pkg/board/ ./api/internal/handlers/` clean.
- `go test ./api/internal/handlers/ -count=1` green (126.9s, full package — the new pins + every legacy flight/bridge pin); `go test ./pkg/board/ ./api/internal/app/ -count=1` green.
- Frontend `vitest run`: **2818 passed** (the 194-file provider family includes the retimed lease pins); `tsc --noEmit` clean.
- Integration pins compile under the tag and run in CI's PG job (no local PG in the sandbox — the SQL truth is CI-owned, the logic truth is hermetic).

## §7 Not in this lane (follow-ups)

- `GetAuthoritativeActiveSessions` / the REST-list active overlay: the issue's option doc re-scopes it to lane 4b, but this story's charter names the four legs above (flight, watcher, demotion, lease) — the REST-list join is the next lane's seam, same store, same discipline.
- The publisher-side "publish-immediate" leg (a transition poking the presence loop rather than waiting for the 15s tick): agentd-side, out of the API/frontend charter; the contract's typical bound holds today as watcher(2s)+broker once the row lands.

## §8 Review round 1 (PR #2247, CHANGES_REQUESTED — three findings, all fixed)

1. **Seed truncation flood** (the real one): `RowsPublishedSince` caps one read at `PresenceWatchBatch` (4096). Past 4096 rows the restart seed read only the first batch; the tail arrived on poll 2 — no longer the seed pass — so every tail row read as a NEW session and emitted, flooding the frontend's unread marks on every API restart at scale. Fix: the seed now DRAINS — a full batch keeps the seed pass open (all silent) until a short batch proves the fleet read complete; each full batch advances the watermark strictly so the drain terminates (the publisher's arithmetic precludes growing faster than the cap: ≤1024 rows per POST, ~120 rows/s fleet-wide at 10x). The cap is now the EXPORTED `board.PresenceWatchBatch` — one value for the store's LIMIT and the watcher's drain detector, structurally unable to drift. Each drain read carries a 10s budget. Pin: `TestPresenceWatcher_SeedTruncationNeverFloods` (born red against the truncating shape — the fake gained the store's LIMIT semantics).
2. **Diff map never evicted**: `w.last` retained one entry per session ever observed. Fix: the dead settle (the terminal, one-shot reap) prunes the entry — the diff state stays bounded by the LIVE fleet, not its history; a revived/re-published session re-enters as new-sight (correct: a revival is a transition). Pin: `TestPresenceWatcher_DeadSettlePrunesDiffState`.
3. **Run loop unpinned**: every pin drove `poll` directly — the ticker→poll→ctx-cancel loop itself had no test. Pin: `TestPresenceWatcher_RunLoopPolls` (the wired fake + flag on, ≥2 polls in a bounded window, clean cancel).

Also: merged `origin/main` (the #2222 harness-registry + pi-compact landings — `presence.go`'s harness constants now derive from the ONE registry, both sides kept; the CHANGELOG [Unreleased] sections co-exist). `make fmt-check` clean; `go build`/`go vet` clean; `go test ./api/internal/handlers/ ./pkg/board/ ./api/internal/app/` green (182s handlers, the full legacy + lane suites); the merge touched no `frontend/src` file — the 2818-test vitest run + tsc stand.
