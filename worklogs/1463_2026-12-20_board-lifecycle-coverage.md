# NNNN_2026-12-20_board-lifecycle-coverage

## Session: the board's execution-layer coverage — the lifecycle pin, the catalog-probe transient retry, the presence drain throughput

**Trigger:** the owner's standing directive — comprehensive happy AND unhappy path
integration and e2e tests for the entire board lifecycle before anything is claimed
complete, every issue root-caused, every class pinned at unit/integration/e2e. The
2026-12-20 storm's live shapes (five null-assignee claims; the 768-row unknown
flood; the gateway HTML at the catalog probe) were the corpus.

## The three deliverables (all born-red first-hand)

### 1. The spawn-leg lifecycle pin (`pkg/board/spawn_leg_lifecycle_integration_test.go`)

The FULL arc over the real store (the BoardSuite, real Postgres): the claim mints →
the spawner errors (the catalog-probe's gateway HTML — "parse: invalid character
'<'") → the claim sits **null-assignee** (no worker ever minted — the storm's five
rows, live evidence) → RC1 converges (the count ONCE — the dedup gate) → the second
episode fails honestly (the per-episode event, the id riding the claim token) → the
spawner RECOVERS → the re-dispatch lands a real worker → `failure_count ≤ attempts`
across the whole arc. The unhappy leg and the happy continuation are ONE lifecycle.
Born-red: the arc's composition class carried by the full-stash dedup run (the
6-vs-3 shape — the #2425 evidence).

### 2. The catalog-probe transient retry (`cmd/workspace-agentd/model_preflight.go`)

`probeModelsWithRetry`: the probe rides the same flapping gateway every dispatch
rides — the HTML error page ("parse: invalid character '<'") is a TRANSPORT fact,
not a catalog fact. The bounded retry (3 attempts, 300/900ms, ctx-respecting)
smooths the transient window; the A8 fail-loud posture stands after the attempts
(an unvalidatable dispatch still refuses loudly). Born-red: the no-retry scratch
shape fails the transient pin at 0.00s (the first HTML error killing the probe —
the storm's own shape). Pins: the transient leg (2 flaps then success, the call
count exactly 3), the persistent leg (the fail-loud after exactly 3 — never a
hammering loop). The seam factory (`seamClientFactory`) is the pin-overridable
indirection; the mcp-seam single-definition pin verified intact.

### 3. The presence drain throughput (`cmd/workspace-agentd/sessionstate/presence*`)

`presenceRederiveBatch` 4 → 128/tick with 8 parallel walkers + the live-first ordering. The boot backlog is
the whole harness session list — at 4/tick on a 15s tick a 768-session backlog
flooded the truth plane with `unknown` for ~48 minutes (the UI's truth drowned
while the registry floor already answered idle — two answers per session, the D9
class). 128/tick caps the consults: 993 ÷ 128 ≈ 8 ticks ≈ 2 minutes; 768 ÷ 128 = 6 ticks ≈ 90s. The
reads ride the file-scan evidence arm (never a fleet attach — the drain does not
compete with the workers' fleet arbitration). Born-red: the old constant drains 4,
the drain pin reddens ("flooding the truth plane for ~48 minutes").

## The review round (the AI reviewer's findings, all real, all fixed)

- **correctness (the live-first ordering inert)**: the `seen` signal was derived
  from the record's seed status — every production store reader stamps
  IDLE/BUSY/ERROR (never UNSPECIFIED), so the sort degenerated to plain ID order
  and the live sessions still starved. Fixed with the HARNESS-SPOKEN signal
  (`sessionRecord.harnessSpoken`, set only by a SESSION_STATUS event fold onto the
  rederive-flagged record — the seed path never sets it) + the born-red geometry
  pin ("zzz-live" sorts last; only the spoken signal outranks it — RED pre-fix,
  GREEN post-fix, the backlog's batch bound asserted alongside).
- **test-integrity (the lifecycle pin's tautology)**: Phase 3 discarded the
  re-claim and re-asserted the Phase-1 id; the decorative nil-is-nil line. The
  prior round CLAIMED this fix without landing it (the reviewer caught the claim —
  the diff was byte-identical); it is ACTUALLY landed now: the re-claim captured
  (claim2), its task identity asserted, the tautology deleted. The lesson recorded:
  a fix claim is a ship claim — verify the diff, not the intention.
- **docs-truth (the drain arithmetic)**: 768 ÷ 32 = 24 ticks ≈ 6 minutes — the
  "~6 ticks (~90s)" was 4× understated. Fixed in the comment, the CHANGELOG, here.
- **style**: this worklog.

## The verified-not-broken ledger (the storm's full deployment verification)

- The pod's authority (statusz): 989/993 idle (the 4 busy = the board's live
  workers, genuinely turning post-roll).
- The API: `ghcr.io/…/api:0.44.56` (both replicas, the #2425 fix live).
- The delivery swap: in-place at 07:54:11 (`agentdEffectiveDigest` → 94cb92fc —
  the v0.44.56 agentd, the digest pin re-verified; the pod did NOT recreate — the
  OnRefresh posture swapped the volume in place).
- The truth plane: fed again (the index frozen at 2026-12-19 20:31:46 → live).
- The presence: idle truth flowing (146+ fresh rows).
- The false verdicts: ZERO since the roll (the storm's signature: 38/100min — gone).
- The spawn outcomes post-roll: the catalog-probe HTML (this PR's retry fixes) +
  the fleet cap during saturation (the legitimate refusal).

## The coverage inventory (the honest map)

| Class | Unit | Integration | E2E | Formal |
|---|---|---|---|---|
| verdict honesty | the adapters' real-absent pins | the scan resolution | the composition + the truth-plane e2e | FailureAccounting M1 |
| accounting (1/episode) | the gate pins | the phantom→RC1 dedup | the storm-replay leg | FailureAccounting M0 |
| spawn-leg lifecycle | the immediate-leg pin | THIS PR's lifecycle pin | rides the truth-plane e2e | — |
| catalog-probe transient | THIS PR's retry pins | — | — | — |
| presence drain | THIS PR's throughput pin | — | — | — |
| truth-plane freshness | — | — | the health-surface leg | — |
| fleet arbitration | — | the slot-gate pins | — | SprintBoard (existing) |

## The remaining gaps (filed, not hidden)

1. The live-pod/relay-lane e2e (the message-lane transport breakage — the
   platform-DB e2e cannot see it; the tier-3 nightlies' jurisdiction).
2. The frontend's unknown-render (the L4 badge — unknown must never render busy).
3. The fleet arbitration's observability (the C1 refusals log-only — the counter
   owed; 18 refusals in 15 minutes today, uncountable by alerting).
4. The bootstrap-token mount (the chart-level structural gap — the breaker's
   transport unwired, the pod's own log).
5. The provider-availability spawn budget (#2420 item 2 — the catalog retry
   smooths one window; the attempts-burn budget is the real lever).

## Session 2: the review rounds' fixes — the enforcement, the leak, the LRU relief valve, the pins

**The review rounds' corpus** (the AI reviewer's findings, rounds 0-4, all real):

1. **The MaxActiveSessions enforcement's missing leg** — the platform config
   (`workspace.Spec.MaxActiveSessions`, Epic 13) was enforced by the proxy's
   write-op checks; the CREATION path (`POST /sessions/new`) never checked — the
   workspace accumulated 993 sessions (the unknown-flood's own precondition).
   Fixed: the sessions/new route counts the creation against the SAME active set
   the writes enforce (one definition of "active", every consumer): at cap → the
   loud 429, EnsureSession never runs. Born-red: the at-cap pin + the under-cap
   shape.

2. **The creation path's connection-slot leak** — the route's resolve ACQUIRES a
   connection slot (the adapter crosscutting's discipline) and never released:
   after maxConnectionsPerWorkspace creations the workspace's adapter routes 429
   until API restart, and the cap check became unreachable. Fixed: the deferred
   release on every exit + the regression pin (`CreationDoesNotLeakConnectionSlots`
   — 11 at-cap creations then the adapter route resolves). The seam's doc
   corrected: the resolve is NOT read-only.

3. **The resolve-failure double-write** — the resolve's failures commit their own
   responses (the 503/429/404 shapes); the route fell through to EnsureSession +
   a second JSON body — the garbled concatenation, the creation proceeding in
   exactly the refusal states. Fixed: the return on !ok.

4. **The pi event pump's LRU relief valve** — the pump's subscription cap (256)
   saturated with the bridge listing's first-come-oldest sessions; the ensure
   leg (the admission's own bootstrap arm) REFUSED at cap: the user's actively
   used session streamed nothing and its badge latched busy (the live symptom).
   Fixed: the LRU eviction (the idlest subscription's dial cancelled, the
   ensured session armed — the pi fleet's evict-idle-child discipline mirrored)
   + the LRU touch (the active session's freshest stream). Pins: the ensure's
   eviction pin + the scan's cap-discipline pin (the LRU belongs to the ensure
   leg alone).

5. **The pin lessons** — the tautology fix claimed but the diff byte-identical
   (the round-4 reviewer caught the claim); the goimports commit message
   understating its shipped content (528 lines). The recorded lesson: a fix
   claim is a ship claim — verify the diff, not the intention; the commit
   message is the shipped record.

## The remaining gaps (filed, not hidden)

1. The live-pod/relay-lane e2e (the message-lane transport breakage — the
   platform-DB e2e cannot see it; the tier-3 nightlies' jurisdiction).
2. The frontend's unknown-render (the L4 badge — unknown must never render busy).
3. The fleet arbitration's observability (the C1 refusals log-only — the counter
   owed; 18 refusals in 15 minutes today, uncountable by alerting).
4. The bootstrap-token mount (the chart-level structural gap — the breaker's
   transport unwired, the pod's own log).
5. The provider-availability spawn budget (#2420 item 2 — the catalog retry
   smooths one window; the attempts-burn budget is the real lever).

## Session 3: the CI lanes' own verdicts — the hang, the corruption, and the PR's own frontend regression

The lanes were failing and the round-5 review claimed the pump pin still
deadlocked. Both claims verified first-hand by pulling the CI logs — the
"simulated opencode panic" string in the lane output was a red herring (the
httptest handler's own recovered panic, logged by net/http; not a failure).
The REAL verdict: `panic: test timed out after 25m0s` — the whole
cmd/workspace-agentd package deadlocked at TestPiEventPump_EnsureEvictsIdleSubscription.

1. **The pump-pin hang (the reviewer was right; the round-4 response was
   false)** — the pin's three direct dials + the scan rode
   context.Background(), orphaning the per-session readers from pcancel(); the
   deferred bridge.Close() then blocked forever on the live SSE requests. The
   production wiring was already correct (spawnSession derives the per-sub
   cancel). Fixed: startPiEventPumpForTest returns the pump loop's own
   cancellable parent; every test dial rides it. NEW UNWIND PIN: the readers
   must drain when the pump parent cancels — born-RED at a 40s timeout against
   the Background-dial scratch (the exact CI class, caught 37× faster), GREEN
   with the fix.

2. **The scan pin never passed at all** — its bridge stub served
   `{"data":[...]}` but piBridgeSessionList parses `{"sessions":[{"id":...}]}`:
   zero ids decoded, count 0 ≠ 2. The round-4 "both pump pins green locally"
   was a false claim (this pin was red from birth). Fixed: the stub mirrors
   the production wire contract.

3. **The health pin's schema corruption (the CI cascade, 20 failures deep)** —
   the pin DROPPED session_presence and recreated it with a hand-rolled DDL,
   silently losing the PK (the production upsert's ON CONFLICT target), the
   CHECK constraints, the FK, and the 000063 nudge_reaction_seq column. Every
   later TestPin_* failed with SQLSTATE 42P10 — in a job NAMED pkg/secrets.
   The verification gap: the pin was only ever run in isolation, never the
   full suite after it. Fixed: the targeted break is an ALTER TABLE RENAME
   (reversible, byte-identical schema by construction). The local test DB
   repaired from the migration DDL. NEW SCHEMA NET
   (TestSessionPresenceSchema_ConstraintsSurviveTheSuite): the live table's
   PK + checks + FK + column asserted every run — born-RED with the PK
   dropped, GREEN restored; any future schema-corrupting test fails HERE.

4. **The PR's own frontend regression (the "main-carried" claim was FALSE)** —
   the 46 frontend failures were claimed as the pre-existing Sidebar debt.
   Verified by running the same files on origin/main in a scratch worktree:
   72/72 PASS on main, 42 FAIL on this branch. Root cause: the
   getSessionsWithTruthState migration changed the sessions-cache entry to
   the META shape, but three update sites still mapped the entry as a bare
   array — ChatPage's SESSION_UPDATED (both the other-session and the
   viewed-session branch) and useSessionTitle. Every contract event's title
   update threw `old.map is not a function` at runtime. Fixed all three:
   map the BODY (old.sessions), preserve the meta verbatim. The nine stale
   test files converted to the meta contract.

5. **The meta-preservation pins** — born-RED against the SUBTLER wrong fix:
   an updater that maps the body but resets recovering/unknownFresh to
   false/0 passes the title assertions while silently re-importing the
   storm's silence class (a recovering workspace's banner vanishes on the
   first title update). The pins seed recovering=true/unknownFresh=7 and
   assert survival — verified RED against the meta-dropping variant, GREEN
   with the spread. The viewed-session branch (:1055) was UNCOVERED before
   this pin.

6. **The verification discipline's ledger** — the full frontend suite 256
   files / 2950 tests green (was 46 failing); tsc + eslint clean; the FULL
   pkg/board integration suite green (the whole-suite run is the verification
   that was missing when the destructive pin shipped); the full
   cmd/workspace-agentd -short green in the scrubbed env (the six
   TestPiRefreshEnv failures were the LOCAL ambient GH_TOKEN, not CI's —
   CI has no ambient credentials; the child-env credential-boundary tests
   pass scrubbed).

## The remaining gaps (filed, not hidden)

(unchanged from session 2: the live-pod e2e, the L4 badge, the C1 counter,
the chart bootstrap-token mount, the spawn budget — plus the
TestSlotGate_ExpiredLeaseNeverCounted flake, seen once locally, passed in
isolation and on rerun; not yet diagnosed)

## Session 4: the provider half of the cache-shape class + the class gate (so it cannot happen again elsewhere)

The schema-net fix rode CI, but the Frontend lane still failed — and the
failure had MOVED: vitest passed, the Playwright e2e trio failed
(hung-badge:84, hung-badge:104, live-update-1687:120). Main's CI passes
the e2e lane consistently — so the failures were PR-induced, the SECOND
half of the cache-shape class.

1. **The provider's six bare-array sites** — SessionActivityProvider
   assumed the sessions cache entry was still a bare array: seedBusy's
   and reconcileUnread's `Array.isArray(data)` guards skipped EVERY
   workspace (the mount-time busy latch never fired, hasUnread never
   surfaced), the busy delta's stamp + the busy mirror + the idle mirror
   returned the entry untouched, and the abort stamp + the session-gone
   row removal died the same way. The updater half (ChatPage ×2,
   useSessionTitle) I had fixed; the scanner/mirror half only the
   failing e2e trio could see — the vitest families passed VACUOUSLY
   because they mock the legacy bare-array shape.

2. **The seam** (`src/lib/sessionsCache.ts`) — the ONE sanctioned surface
   for the ["sessions"] cache: readSessionsRows (scanner unwrap),
   readSessionsCache (direct read), updateSessionsCache (body-mapping
   writer, meta preserved verbatim), removeSessionsRow (row removal),
   isSessionsEntry (the guard; legacy arrays degrade honestly, never
   skipped). Every provider cache touch + ChatPage + useSessionTitle
   ride it.

3. **The class gate** (`sessionsCacheContract.test.ts`) — scans
   production source and fails if ANY file touches the cache outside
   the seam. Born-RED verified with a scratch bypass (the failure names
   the exact file and pattern). This is the answer to "so it doesn't
   happen again elsewhere": the next consumer cannot reintroduce the
   bare-array assumption without failing the gate.

4. **The per-bug pins** — SessionActivityProvider.metaCache.test.tsx
   rides the PRODUCTION queryFn (the pre-existing provider families
   mock the legacy array, so they are vacuous against this class):
   MC-1/2/3 each RED first-hand against their broken shape, GREEN
   restored. sessionsCache.test.ts SC-1..5 pins the seam's own
   contract (the meta-preservation assertion born-RED against the
   meta-dropping variant; the removal pin born-RED against the
   _deleted-marker hack my first draft shipped — a phantom row the
   sidebar still renders).

5. **The end-to-end verdict** — the exact 3 CI-failing e2e specs run
   locally on the branch: 6/6 PASS with the fixes (Playwright chromium
   installed locally; note the earlier local "6/6 fail on both
   branches" evidence was VOID — the browser wasn't installed, the
   tests never ran; caught before it was cited).

The recorded lesson: a regression pin is only real if it can fail — and
a pin that rides a mock of the OLD shape cannot fail against the NEW
bug. The provider families need the production queryFn's shape, or the
class gate, or both.
