# Worklog — #2470 user-session registration (the user-session creation path's registration fix) + #2469 completion

Date: 2026-12-25
Lane: manually dispatched by the orchestrator (the user-session registration fix lane)
Worktree: /workspace/wt-user-reg on `fix/2470-user-session-registration` off origin/main @ b8544d7fa
PR: Refs #2470 + #2469

## The charter

Issue #2470's second variant (issuecomment-8055513703) + issue #2469's
root-cause reframe (issuecomment-8055517844): the USER-created sessions —
the chat's session creation path — never register in the platform's session
index. The #2474 fix registered the spawner's WORKER sessions at the mint;
the owner's own sessions' creation path's registration was never fixed.
Verified first-hand Dec 25: the owner's live session gilded-cadet-feels
(workspace 22d17882) absent from the session index (session_metadata's
allSessions rendering the raw harness id + the deprecated flag — the replica
had no phrase because the index had no row). Consequence: the owner's own
sessions are invisible to the phrase-keyed joins — the streaming render can't
reach the owner's view BECAUSE the session the frames address is invisible to
the join (the #2469 streaming defect's ACTUAL root cause on those sessions).
Fix: the user-session creation path's EnsureSessionRegistered call mirroring
the #2474 spawner fix's shape. Born-red pins per #2416.

## The code reading (what actually owns the creation paths)

Enumerated every session-creation seam and its registration state at HEAD:

| creation seam | registers? | note |
|---|---|---|
| POST /sessions/new → `EnsureSession` (workspace_service.go:1863) | YES (API-side, `sessionIndex.Register`) | the platform chat UI's "+ New chat" |
| proxy `ProxyHandler.CreateSession` → `persistSessionMeta` (proxy_handlers.go:68) | YES (API-side) | the legacy proxy create |
| board spawner → `sessionIndex.Register` (board_spawner.go, #2474) | YES | the workers |
| workflows engine → `EnsureSessionRegistered` | YES | the routine sessions |
| MCP `create_session` (mcp_tools.go) | YES (the platform register round trip + replica put) | |
| pi bridge session create | YES-by-construction (pi mints platform ids) | |
| **agentd Act `CreateSession`** (`opencodeActor.Act`, sessionstate_wiring.go:1481) | **NO** | the agentd's session-creation seam — the API's session-create flow's harness-side half under the agentd-terminus regime; the V2 arm (`seamV2().SessionCreate`) and the V1 arm (POST /session) both returned the fresh id with no registration |
| **engine dispatch's `createOpencodeSession`** (workflow_execute.go:1203) | **NO pod-side** | the engine registers API-side later; the pod's replica stayed cold until the next pull |
| **harness-native creations** (opencode's own subagent spawns; the owner's chat sessions driven on the harness directly) | **NO — no seam existed at all** | the verified gap class: the "Explore frontend indicator patterns"-titled sessions spawned in pairs at identical timestamps are opencode-native subagent children; no platform code runs at their creation, and they register only by ACCIDENT later (the usage bridge's title event → persistSessionMeta → Register — the registerSessionShortIDs comment names it "the usage bridge's accident path") or via the #2469 emission-miss warm arm — which only fires on CONTRACT-STREAM frames, so a harness-native session that never streams (or whose streaming is exactly what's broken) stayed invisible |

The decisive code fact: `emitIDFields` (session_ref.go) renders the raw
harness id + `id_deprecated` when the replica lacks the phrase — the exact
red shape the finding verified on session_metadata's allSessions. The replica
learns ONLY from the platform's registry pull, so a raw+flagged row IS an
absent index row.

## The fix (the #2474 shape mirrored at the pod's seams)

One shared seam + three creation call sites + one discovery arm:

1. **`registerFreshSessionAtMint`** (cmd/workspace-agentd/session_ref.go, NEW):
   the creation-path registration — asks the control plane to register the
   fresh session (POST /internal/v1/session-register → the API's
   PodSessionRegistryHandler.Register → `EnsureSessionRegistered`,
   short_session_ids.go:88 — the single mint owner, design 0066 §4.2 rule 1),
   installs the returned phrase into the replica so the FIRST surface read
   resolves. Best-effort by contract (a degraded mint never fails the
   creation it rides; the warm arms converge later).

2. **The agentd's session-creation seam registers at the mint**
   (sessionstate_wiring.go, `opencodeActor.Act`'s `ActionRequest_CreateSession`
   case): BOTH arms — the 2.x arm after `seamV2().SessionCreate`, the V1 arm
   after the POST /session parse — call the seam before the result leaves the
   handler. This is the literal "agentd's session creation" the charter's
   flow names (the API's session-create → the agentd's session creation).

3. **The engine dispatch's creation registers at the mint**
   (workflow_execute.go, `createOpencodeSession`): idempotent with the
   engine's own API-side registration; the pod's replica learns the phrase
   immediately.

4. **The MCP `create_session` round trip refactored onto the shared seam**
   (mcp_tools.go): byte-equivalent behavior (the phrase + the deprecation
   clause), one seam instead of a scattered inline block.

5. **The harness-observation discovery arm** (session_tracker.go,
   `noteActivity`): the pod's FIRST observation of a harness session — any
   SSE event carrying its id — enqueues the id for the warm worker's #2469
   register arm (pull → the idempotent mint → the next pull resolves) when
   the replica lacks it. One O(1) replica lookup per event; the pending set
   dedups; the backoff bounds the retries. This closes the verified class at
   its earliest pod-side moment: a session no creation seam ever minted still
   converges at its first observed event — NOT only at its first
   contract-stream emission (which is precisely the frame stream the #2469
   defect killed).

CI: the session-warm integration family (my new pin + the pre-existing
TestIntegrationEmissionWarm pair — which executed NOWHERE, the #2411 gap
class) wired into the Board-suite (PG) job as its own step (the #2411
executor-restoration pattern: the family named in the step, -v as the
evidence rule).

## The born-red A/B (per #2416, executed first-hand)

- Pre-fix RED (git stash of the five production files → the true pre-fix
  tree, the pins present; the absent seam materialized as a SCRATCH-ONLY
  no-op stub so the behavioral pins compile — removed immediately after the
  RED run, never committed):
  - `TestOpencodeActor_CreateSession_RegistersAtMint` — RED
    ("the creation seam must register the fresh session with the control
    plane (the #2474 mint-time shape)").
  - `TestSessionTracker_ObservationEnqueuesUnknownSessionForRegistration` —
    RED (nothing enqueued).
  - The pure compile-stage red recorded too: with the production files
    stashed and no stub, the pin file fails to compile
    (`undefined: registerFreshSessionAtMint`) — the seam's absence is itself
    the pre-fix shape (the #2495 lane's recorded build-fail class).
  - `TestSessionMetadata_ListingRendersFlaggedRawID` pins the red SHAPE
    (the flagged raw id) and the green shape (the phrase) at the resolution
    seam — it holds both pre- and post-fix by design (it pins the contract
    the finding verified, not the fix).
- Post-fix GREEN (stash popped, stub removed): all five unit pins + the
  neighbors (TestOpencodeActor_V2Pins, TestShortIDStore, TestEmissionWarm)
  ok in one run, twice (pre- and post-gofmt).
- `TestIntegrationSessionWarm_UserCreatedSessionConvergesAtFirstObservation`
  (the real-PG born-red: a harness-native session with NO row converges at
  its first observed event to a minted phrase, the row born WITH its phrase,
  emitIDFields green) — SKIP locally (Postgres unreachable at localhost:5433,
  the client-only sandbox; the skip names the gate), arbitrates in CI's
  Board-suite (PG) job via the new step.

## The integration pin's construction

The registry mirror (`newSessionWarmRegistryFull`, extending the file's
existing pull-only mirror) gains the REGISTER endpoint — the contract mirror
of PodSessionRegistryHandler.Register over the REAL Postgres: INSERT INTO
session_index … ON CONFLICT DO NOTHING, minting a real 3-word phrase via
pkg/shortid, returning {"shortID"} (the surviving row's read-back
arbitrates a fresh mint and an idempotent re-register — the real seam's
read-back leg; the mirror serves no separate fail-register arm — the pull's
`fail` bool gates the registry GET only, and the register branch's 500 is
unreachable-by-test error handling). The born-red assertions: the
pre-convergence listing shape is the flagged raw id (emitIDFields' red
contrast — the shape the owner's session rendered; the test asserts the
REPLICA's absence via that shape, never a direct DB-row-absence read);
after the warm cycle the DB row EXISTS with a minted phrase, the replica
resolves it, and the listing shape is green (phrase, unflagged). The
degraded-mint contract is pinned UNIT-tier
(`TestRegisterFreshSessionAtMint_DegradedPlatformLeavesCreationAlone` — a
failing mint reports degraded, installs nothing into the replica, never
fails the caller); no integration-tier degraded-register pin ships.

## Verification gate

- go build ./cmd/workspace-agentd — exit 0.
- go vet ./cmd/workspace-agentd — clean (unit + -tags integration).
- gofmt -l cmd/workspace-agentd — clean.
- golangci-lint run cmd/workspace-agentd — 0 issues (re-checked after the
  review-r0 fixes).
- The scoped unit run (the five new pins + the actor/admitter/short-id/
  emission/workflow/metadata neighbors) — ok.
- The review-r0 additions' A/B executed first-hand: the two new observing
  pins (V1 arm, dispatch) each REDDEN when their own arm's register call is
  muted (scratch mutation, reverted → GREEN) — the A/B evidence for legs
  that had no observing pin in round 0.
- The no-contamination scoped gate (my pins' families + the spawn-pull/
  spawn-env/mux families that the full run reported) — ok, 10.674s: my
  tests leave nothing behind that breaks the neighbors.
- The full ./cmd/workspace-agentd package run on this sandbox FAILS on
  PRE-EXISTING, environment-dependent grounds: the pi spawn-env family
  (TestPiRefreshEnv_*, TestSupervisePiSubprocess_*) asserts child-env
  deltas against the SANDBOX's ambient env (GH_TOKEN/WORKSPACE_ID ride the
  pod's own environment) — VERIFIED failing on clean origin/main
  (b8544d7fa, baseline worktree A/B executed first-hand); CI's clean
  runners arbitrate (the recorded CI-load/sandbox class, the #2495 lane's
  precedent). Not content.
- yaml.safe_load on the amended ci.yml — clean (the #2411 colon lesson
  pre-checked).
- SANDBOX NOTES: the default GOTMPDIR (/sandbox-cache/gotmp) is FULL and
  fails every Go compile with "no space left on device" — GOTMPDIR+GOCACHE
  redirected to /tmp/opencode/{gotmp,gocache} (the D4 lane's recorded
  practice). The /tmp PVC filled twice during the full-package attempts
  (two concurrent Go compile storms + 9 stale 78MB workspace-agentd-testbin-*
  test binaries from prior runs) — cleaned (5.6G freed, 63%); ONE Go
  process at a time on this PVC. A mid-lane infra event destroyed the
  worktree directory — the branch + all three commits survived in the
  shared object store (the pushes had landed; the re-attach was
  `git worktree prune && worktree add` onto the same branch head), zero
  work lost; the lesson recorded: push early, the worktree is disposable.

## Honest boundaries

- The EnsureSession API-side registration (workspace_service.go:1863) was
  verified PRESENT and correct at HEAD — the platform-UI chat's own
  sessions/new path was NOT broken; the verified gap is the harness-side
  creation class, which this fix closes at the agentd's creation seams and
  at the pod's first observation. The finding's "the API's session-create →
  the agentd's session creation" flow is completed at the harness half.
- No live fleet verification claimed (the sandbox cannot restart the pod's
  agentd or query the platform's DB directly — local HTTP probes to the
  agentd's statusz are permission-gated in this sandbox); the convergence
  machinery's correctness rides the pins.
- The emission-warm family's CI wiring closes a pre-existing #2411 gap (that
  family ran nowhere) — noted as a ride-along, not claimed as this defect's
  fix.
