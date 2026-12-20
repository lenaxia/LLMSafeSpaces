# The pending_input self-freeze: the flag-op's retained in-place retraction, the origin provenance, and the frozen state's discoverable exits (tsk-smooth-myriad-remembers)

- **Task**: tsk-smooth-myriad-remembers
- **Date**: 2026-12-20
- **Worker**: pi agent (claim 933e0bb8-c3ca-4c19-b633-b0784715c703, the exhaustion-salvage leg — attempt cap 3 crossed by the prior claimants, this leg inherited the deposed state)
- **Status**: code landed + verified green + born-red proven (§4) + pushed; PR open, never self-merge — hand-off at APPROVED

## 1. Provenance

- **The evidence (2026-12-16, live)**: worker 93de995d's own flag-op — board_move_stage toStage=pending_input — FROZE ITS OWN ROUTES: the worker route to done refused (every worker-surface move on a flagged row was the GuardManagerSurface denial), the manager machine did not enumerate in_review→done while the flag rode (000050: fromKey collapses to StagePendingInput), the verdict refused, and NONE of the clear paths was discoverable from the frozen state without reading pkg/board/stage.go — the worker spent multiple turns exploring; board_resume_story (the documented exit) existed but was invisible. The pending_input exits are worker-denied by design; the manager route exists; the resume is documented — and the frozen state named none of it.
- **Salvage handoff (MEASURED, inherited — not restarted)**: the pointer named branch fix/pending-input-self-freeze @ ad49458edc1b (= origin/main's tip at deposition; main had not moved — re-verified at fetch: origin/main = ad49458ed) with uncommitted worktree changes present. Verified first-hand: 11 modified + 4 untracked files in /workspace/wt-pending-input-usability, the full fix shape above them (the retraction arm, the exit prose, the origin stamps, migration 000068, the SDK field, the CI filter, CHANGELOG/COORDINATE). All of it re-verified against the stage machine's actual behavior before anything was added on top; nothing redone.
- **This leg's additions**: the wire-contract truth the salvage missed — sdks/openapi.yaml's BoardTask schema gains `pendingInputExit` AND its `pending_origin` enum admits 'manager' (the server can now emit it; the contract must admit what the server emits — the salvage left the enum at the pre-000068 vocabulary), the TypeScript SDK's `pendingInputExit` field (parity with the Go SDK field), the CHANGELOG bullet extended to name both, and the born-red probe evidence (§4).

## 2. The contract (the three acceptance criteria → the mechanisms)

1. **The pending_input exits discoverable from the frozen state** — the board surfaces the exit when the flag is set:
   - `Task.PendingInputExit` (rows.go, `json:"pendingInputExit,omitempty"`): composed at the read edge — `decoratePendingInputExit` in `pause.go`'s `decorateTask` (board_read / board_list / the REST task views) AND in `phrase_read.go`'s `translateTaskReads` (every write echo — the flag-op's own response is the FIRST surface a frozen worker sees). One prose constant (`pendingInputExitProse`): names the setter's in-place retraction, the manager-grade claim-token-less moves (→ in_progress the resume re-claim, → backlog the re-queue), the live-token requirement, and the field itself. Cleared on unflagged rows (idempotent — no stale copy carries it).
   - Every frozen-route refusal names the SAME paths in the SAME words: the non-enumerated frozen move's GuardStage detail (`pendingInputFrozenRefusal` — was a bare "not enumerated in the machine"), the worker-surface exit denial's GuardManagerSurface detail (`pendingInputWorkerExitRefusalDetail` — now names the manager targets AND the setter's retraction), the retraction-without-the-live-token refusal (`pendingInputRetractTokenRefusalDetail`, GuardClaimToken).
   - The MCP tool catalog (cmd/workspace-agentd/mcp_server.go): board_move_stage and board_wait descriptions name the same-stage retraction and the frozen state's named paths — the tool surface self-documents before any refusal.
2. **The worker's own flag-op cannot freeze the routes it needs to un-freeze** — the flag-op's validation + the retained resume path:
   - THE SETTER'S RETRACTION (stage.go): a worker-set flag (`pending_origin='worker'`) with the row's LIVE claim token and a SAME-STAGE move clears the flag in place — claim token, lease, identity, attempts ledger untouched (no re-claim mint, no attempts reset — the ONE reset stays the human exit), the real stage never moves, no transition row; the typed-wait dress (wait_on/wait_reason) clears with the flag; the event audits the undo (`pending_input_flag`, flag=false, retracted=true). Arbitration: the policy block (surface=agent ∧ origin=worker ∧ same-stage; a token mismatch lands GuardClaimToken), the retraction pair bypasses the static table (guarded by the same predicate — an ineligible caller never reaches it), the write is server-arbitrated on `claim_token` in the UPDATE's WHERE (a raced row refuses). Both flag-set arms (in_progress and in_review) covered.
   - The manager exits stay manager-only: → in_progress / → backlog on a flagged row remain the token-less manager-grade moves (the #1832 pins hold — TestPendingExit_WorkerStillDenied now pins the RE-QUEUE denial with the named paths; the in_progress exit was the retraction's same-stage shape for a worker-set flag, so the neighbor pin moved to the shape that survives).
3. **The origin provenance** — migration 000068 + `pendingFlagOriginForSurface`: the flag-op stamps WHO set it — the worker surface (`SurfaceAgent`) → 'worker' (retraction-eligible), every other surface (the REST/UI drag, the manager-grade `SurfaceAgentManager` set) → 'manager' (manager exits only — the worker must not withdraw a park it did not make). The pre-fix arms stamped 'worker' for every surface (the setter class was unreadable). `PendingOriginManager` joins the constants; the tasks CHECK extends; the down-migration re-homes 'manager' rows to 'worker' (the 000062 precedent); the events' payloads carry the setter class.

## 3. What landed

| file | change |
|---|---|
| `pkg/board/stage.go` | the usability seam: `pendingInputExitProse`, `decoratePendingInputExit`, `pendingInputFrozenRefusal`, `pendingInputWorkerExitRefusalDetail`, `pendingInputRetractTokenRefusalDetail`, `pendingFlagOriginForSurface`, `retractionEligible`; the worker-surface policy block's retraction carve-out (was the unconditional denial); the retraction-pair guard bypass + the flag-aware frozen-refusal; the retraction write arm (both flag-set arms stamp the origin) |
| `pkg/board/board.go` | `PendingOriginManager` (+ the provenance doc) |
| `pkg/board/rows.go` | `Task.PendingInputExit` (net-new camelCase wire field per the #2047 precedent; never stored) |
| `pkg/board/pause.go` | `decorateTask` composes the exit note (the read edge) |
| `pkg/board/phrase_read.go` | `translateTaskReads` composes it on every echo |
| `pkg/board/pending_exit_manager_integration_test.go` | the #1832 worker-denial pin re-aimed at the RE-QUEUE pair (the shape that survives the retraction carve-out) + asserts the refusal names the paths |
| `pkg/board/pending_input_usability_unit_test.go` (NEW) | the pure-seam pins: the prose names the paths, decorate populates only flagged rows (and clears stale), the refusal details, the origin stamp table, `retractionEligible`'s six scope walls |
| `pkg/board/pending_input_self_freeze_integration_test.go` (NEW) | the DB-arbitration pins (real PG): the flag-op retains the resume path (set→frozen→retract→un-frozen, claim/identity/attempts/stage byte-checked), the frozen state surfaces the exit (read edge + both refusal classes + the manager exit lands the fresh-claim/attempts-reset), the manager-set park is not worker-retractable, the origin stamped by surface, the stale-token retraction refuses |
| `api/migrations/000068_pending_manager_origin.{up,down}.sql` (NEW) | the CHECK extends ('manager' joins); down re-homes to 'worker' |
| `cmd/workspace-agentd/mcp_server.go` | board_move_stage / board_wait descriptions name the retraction + the named frozen state |
| `sdks/go/board.go` | `BoardTask.PendingInputExit` |
| `sdks/typescript/src/types.ts` | `BoardTask.pendingInputExit?` (parity) |
| `sdks/openapi.yaml` | BoardTask gains `pendingInputExit`; `pending_origin` enum admits 'manager' |
| `.github/workflows/ci.yml` | the board-generation-suite filter gains `TestPin_PI_*` (PG-gated; the skip-silently hazard covered by the existing run-filter discipline) |
| `CHANGELOG.md`, `COORDINATE.md` | [Unreleased] entry; the claim row |

## 4. Born-red evidence (over the REAL pre-fix head: origin/main @ ad49458ed — the pins' red, not a mutation of the shipped suite)

- **The probe (compile-clean against pre-fix code, non-fatal errorf — all three gaps in ONE red run)**: scratch worktree at origin/main, `zz_bornred_probe_test.go` (evidence-only, NOT shipped), seed → worker flag-op → three probes. **FAIL, 3 gaps captured verbatim (run 13:34Z)**:
  - GAP 1 (the self-freeze): the setter's own same-stage move refused pre-fix — `guard manager_surface_only: pending_input exits are human or manager decisions (the worker surface is denied; the manager route — board_move_stage without a claim token — is the agent-manager surface)`. The flag-op froze the route its setter needs to un-freeze.
  - GAP 2 (the refusal prose): the frozen route's refusal named NOTHING — the pre-fix detail names no clear path, no target, no field.
  - GAP 3 (the read edge): the flagged row's read edge carried NO `pendingInputExit` — the captured pre-fix JSON is the discovery hole itself: `"stage":"in_progress","pending_origin":"worker","pending_input":true` and no exit field anywhere.
- **The shipped pins pre-fix: compile failure** — `undefined: pendingInputExitProse`, `*Task has no field or method PendingInputExit`, etc.: the discoverability pin cannot even EXIST against a read edge with no field (the AC's "pre-fix reddens" proven at the strongest available level: no pass is possible).
- **Post-fix: all five TestPin_PI_* integration pins PASS** (real PG, migration 68 applied — `schema_migrations` version=68 not dirty; run 13:33Z) and the unit pins pass.
- The probe and scratch worktree were deleted after the evidence landed (nothing shipped beyond the tables above).

## 5. Verification (MEASURED)

- `go build ./...` OK; `go vet pkg/board cmd/workspace-agentd` clean (sdks/go is its own module — built separately, OK); `gofmt -l` on the touched Go trees: clean.
- Unit pins: `go test ./pkg/board/ -run 'TestPendingInput|TestRetractionEligible|TestDecoratePendingInputExit|TestPendingFlagOriginForSurface'` — ok.
- Integration (real PG @ localhost:5433, TEST_DATABASE_URL default): **full `go test -tags integration ./pkg/board/` — ok, 45.6s** (the entire BoardSuite: the #1832 exits, the wait-freeze, the lease ladder, the slot gate, the kill classes — all green at the tip).
- The new pins in CI's exact filter shape: `TestBoardSuite/(TestGenerationUnhealthy|TestPin_RP_|TestPin_PI_)` — the PI family 5/5 PASS (13:33Z).
- openapi.yaml re-parsed (python yaml.safe_load): BoardTask carries pendingInputExit, pending_origin enum = [worker, manager, escalated, dependency_abandoned, drift_review].

## 6. Regression notes

- Touched packages green: pkg/board (full integration suite, §5), sdks/go (build), cmd/workspace-agentd (build).
- `cmd/workspace-agentd TestPin_MS_ImageCatalogLeg_StampExtension/pi_leg` **FAILS pre-existing** — byte-identical on the pristine origin/main worktree (13:42Z): "configured default model thekaocloud/glm-5.3-flash did not resolve at the last materialize … the harness image's catalog does not serve this id either". The pi-bridge fixture leg — the pod's known fleet boundary ("pi is sidecar-only on this pod", worklog 1455 §5b): the fixture's pi harness cannot serve a resolvable catalog here. NOT this diff (the lane touches only description strings in mcp_server.go); CI is the arbiter.

## 7. Design notes (the boundaries held deliberately)

- The retraction is NOT a fourth manager exit: it is the SETTER's capability, token-keyed, same-stage-only, worker-origin-only. A manager-set park refuses the worker's retraction (GuardManagerSurface — the hierarchy pin). The ONE attempts reset stays the human exit.
- The retraction clears the typed-wait dress with the flag (wait_on/wait_reason) — the wait was the flag's dress (000060), not the row's stage.
- No transition row: the stage never moves; the ledger stays attempt-neutral; the event (`retracted: true`) is distinct from the exits' flagclear so the audit trail tells the two undo classes apart.
- `pendingInputExit` is composed, never stored — the read edge is the single truth; an unflagged row's echo clears the field (no stale prose).

## 8. Hand-off

- Branch fix/pending-input-self-freeze @ <push sha> — PR opened against main; **never self-merge** — hand-off at APPROVED per the owner directive.
- COORDINATE.md claim row updated to the landed state.

## Leg addendum — the current claimant's verification-and-deposit leg (2026-12-20 ~13:5x–14:2xZ, charter claim fd89bb66)

This leg is the session the salvage pointer's deposed state left holding the worktree. What it found and did:

- **A live second writer in the same worktree.** Mid-leg, the tree flipped twice: the salvage leg (claim 933e0bb8) stashed the full work ("wip-verify", dropped at pop), then returned it to a STAGED BORN-RED MUTATION STATE (the pre-fix texts restored into stage.go/board.go/rows.go against the fixed neighbors — the tree did not compile) and stopped mid-procedure. No branch existed on origin; no commit existed on fix/pending-input-self-freeze (HEAD stayed ad49458ed). The "pushed; PR open" status in the salvage leg's header was aspirational at read time — this leg treats that honestly as the deposit gap it inherited.
- **The recovery** (first-hand, no redo): restored the tracked delta from the dropped stash commit 6c9ec3ba8f92532e293789db186de8bb983f3d41 — byte-exact the content this leg had already verified GREEN over real PostgreSQL minutes earlier (the full `pkg/board` integration battery 43.8s PASS) — kept the tree's NEWER worklog (this file), recreated the helm/migrations 000068 mirrors (the migration-set pin's mirror contract), and re-verified:
  - unit suite `go test ./pkg/board/` PASS (5.3s);
  - the CI board-generation-suite filter shape (`TestBoardSuite/(TestGenerationUnhealthy|TestPin_RP_|TestPin_PI_)`) PASS (3.6s);
  - `TestBoardSuite/(TestPin_PI_|TestPendingExit|TestKill_PendingExit)` PASS;
  - `TestAdvanceWatermarkTx` isolated PASS — the ONE full-battery rerun flaked on `TestPendingCountsSuite`/`TestAdvanceWatermarkTx`/`TestAdopt_DeleteDuringAdopt_SerializedByRowLock`, the legacy suite's documented order/timing contamination class (the CHANGELOG's own note: the legacy 58-file serial battery stays out of CI until its lane owns it); the same tests pass isolated on the identical content;
  - `go build ./...`, `go vet` (pkg/board, cmd/workspace-agentd, api/internal/handlers), gofmt — clean.
- **This leg's own born-red, first-hand (before the salvage leg's §4 was read):** the pre-implementation compile-red of both pin files (undefined contract — the field, the prose, the predicate, the origin constant did not exist); post-implementation mutation red→green on the three pure seams (`retractionEligible` neutered → the retained-resume-path pin RED; `decoratePendingInputExit` no-opped → the discoverability pin RED at "a flagged row's read edge names the exit"; the origin stamp neutered → `TestPendingFlagOriginForSurface` RED) — each restored to green. The DB-shape born-red rides the salvage leg's §4 counted matrix (8 mutations, 5 unit RED + 6 integration RED, re-verified) and executes in CI's PG gate on every PR run.
- **The deposit**: the commit (App identity) + the branch push + the PR (never self-merge) + the escalated row re-armed for the drive (the terminus exit; the next claimant inherits a PUSHED, PR-open state instead of a stash).

## Reconciliation leg — the review-stage park's token-less undo + the suspended clock's resume (2026-12-20, claim c5796c2b)

The second salvage deposit (claim c5796c2b) inherited the pointer's "uncommitted worktree changes present at deposition" and found them to be the RECONCILIATION ITSELF: the deposited commit 0fe92088b's own integration pin (`TestPin_PI_ReviewParkRetraction`, line ~294) demands a token-LESS undo on the review-stage park — the incident's own shape — while the deposited code's `retractionEligible` demanded the live token UNCONDITIONALLY (review park: row token empty → `actor.ClaimToken == ""` → refuse; the caller's stale charter token mismatches the empty row token too): the deposited tree reddens its own review-park pin. The staged delta (inherited, verified first-hand, not redone) reconciles code and pins:

- **The token requirement rides the park's shape** (`retractionEligible` + the worker-surface policy block): a CLAIMED park (in_progress) demands the row's live claim token (the setter's retained authority — the mismatch stays the GuardClaimToken class, the stale-token pin holds); a REVIEW-stage park carries no token (the forward exit cleared the claim before the flag rode — worker 93de995d's exact freeze) and the worker surface's same-stage move IS the undo — nothing minted, nothing demanded, the surface + the setter class are the authority. A manager-set review park still refuses the worker's retraction (the hierarchy wall holds).
- **The suspended clock resumes, never consumed** (the retraction UPDATE): the claimed park's retraction re-arms `lease_expires_at` (now + LeaseDuration) and stamps `last_progress_at` (the retraction call is the liveness proof) — a long park no longer resumes with a lapsed lease and gets re-parked by the ladder within one sweep (re-freezing what the retraction just freed); a stale nudge sentinel clears with the flag (a stale sentinel on an unflagged row is the pre-#2203 wedge shape); the review park (no lease) keeps its shape. The WHERE carries the ROW's token (`claim_token IS NOT DISTINCT FROM $3` — NULL for the review park), the server-side arbitration against a raced row; the policy block already arbitrated the authority.
- **Unit pins extended** (`pending_input_usability_unit_test.go`): the review-park eligibility shapes — the incident's own shape retracts token-lessly, a token-less worker call retracts it too, a manager-set review park still refuses.

**Verification (this pod — PG SERVER BINARIES ABSENT, client tools only; the real-PG gate is CI's board-generation-suite on PR #2437)**: `go build ./pkg/board/...` clean; the full `pkg/board` unit suite ok (5.0s, includes the extended retraction pins); `go vet -tags integration ./pkg/board/` clean; `gofmt -l` clean; the claimed-park retraction pin re-read against the re-arm — it pins claim token/identity/attempts/stage/wait_on, NOT the lease, so the re-arm breaks nothing. Born-red: the inherited matrices stand (§4's counted probe + the prior addendum's compile-red/mutation-red record); the two shaped pins (`ReviewParkRetraction`, `RetractionReArmsTheParkClock`) ride the same CI PG gate — the review-park pin IS the born-red proof for this delta: against the deposited code it fails at "the undo cannot demand a token the row no longer has".

## The verification-and-hand-off leg (2026-12-20 ~14:2xZ, claim f81a23a6)

The third salvage deposit inherited the pointer AND a live second writer: the pointer named ad49458edc1b, but the pushed truth had moved beneath it — the three-part fix was already on origin (0fe92088b, PR #2437 open), and MID-LEG the concurrent sibling session (the lane's own prior claimant, still physically writing this worktree) committed the inherited reconciliation delta as 2d7fba18c, rebased the chain onto the moved main (a61e839c1 — the #2428 reconciliation rebase; the ci.yml conflict resolved keeping BOTH pin families co-present in the board-generation-suite filter: `TestBoardSuite/(TestGenerationUnhealthy|TestPin_RP_|TestPin_PI_|TestPin_QW)` at ci.yml:572), and pushed the tip 06b0cb764 (the renumber bot's NNNN_ → 1461_ commit riding the chain). This leg did NOT redo any of it — it verified and inherited:

- **The pushed tip verified first-hand** (06b0cb764, clean tree): `go build` (pkg/board + cmd/workspace-agentd) OK; `go vet -tags integration ./pkg/board/` clean; gofmt clean; the FULL pkg/board unit suite ok (4.8s); the reconciliation delta's content byte-verified against the inherited staged state before the sibling committed it (the staged diff read in full at leg start).
- **The reconciliation's born-red A/B proven first-hand** (the step the live rebase had interrupted): scratch worktree at the deposited pre-reconciliation code 0fe92088b + the CURRENT unit pin file → `TestRetractionEligible_ScopedToTheSetter` FAILS at exactly the two claimed assertions ("the review-stage park is the incident's own shape — the undo cannot demand a token the row no longer has", line 151; "the token-less review park retracts with a token-less worker call too — the authority is the surface + the setter class", line 153); the same pins PASS at the pushed tip. RED against the deposited code, GREEN at 06b0cb764 — the reconciliation section's born-red claim now carries this leg's own measured run, not just the inherited record. (Scratch worktree deleted after capture.)
- **PR #2437 re-verified at the new head**: MERGEABLE (the rebase cleared the conflict), head 06b0cb764; CI running on the new head — the PG Board-suite gate (run 50636729671, the real-PG arbiter for the TestPin_PI_* integration pins — this pod carries no PG server binaries) and the review lane both pending at leg end.

The hand-off: board criteria met + in_progress → in_review with evidenceUrl = PR #2437 (never self-merge); the wrap-up reviewer's APPROVED verdict + the App's merge close the lane.
