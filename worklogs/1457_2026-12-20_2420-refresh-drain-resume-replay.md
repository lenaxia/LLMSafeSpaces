# The refresh turn-cut's resume-replay — #2420 item 6, lane T (tsk-quixotic-igloo-greets)

**Date:** 2026-12-20 · **Branch:** `fix/2420-refresh-drain` (off origin/main @ 6c4ccc0fc) · **Worktree:** `/workspace/wt-2420-refresh-drain`

## 0. The charter and the shape decision

The charter's scope line defers to the design story's RECOMMENDED shape ("§5's
recommendation is the contract"). Design 0080 (`design/0080_2026-12-19_2420-stability-
residual-classes.md`, #2422) developed BOTH candidates (§6.1 bounded turn-drain grace,
§6.2 resume-replay) and RECOMMENDED **Design B — resume-replay** (§6.3), with §5's lane-T
acceptance criteria spelling the RR pin set. The charter's parenthetical fallback
("choose the drain-grace shape if both landed without a recommendation") does not apply —
the recommendation exists — so this landing is Design B, stated plainly in the PR body.
Rationale (§6.3, verbatim substance): A does not close the class (the >T_drain case still
loses the turn silently), and the #1505/#1507 record rules the drain out — busy never
settles on multi-agent pods, waiting unbounded the latency and bought nothing. B keeps
the cut force and zero-latency; it repairs the silence.

## 1. The seams (all landed, pinned, wire-proven before this work)

- `cmd/workspace-agentd/refresh_workspace.go` — the receipt-then-fire tool; the atomic
  arm cycle (arm+marker one critical section, M3's DECISION-time ruling); the
  idempotence contract (a second call returns the ORIGINAL receipt verbatim).
- `cmd/workspace-agentd/restart_reason.go` — the marker family (`restartReason`), the
  boot-time one-shot reader (`logRestartReason` read→log→delete), the stale threshold.
- `cmd/workspace-agentd/turn_resume.go` — #1732-A2's ONE-bounded auto-resume
  (`turnResumeSupervisor`): the gates (error clock, user-takeover, cooldown, hourly cap),
  `TurnResumeText`, the idempotent `msg_resume_<id>` (2.x inbox dedup).
- `cmd/workspace-agentd/sessionstate_wiring.go` — the message-evidence walk
  (`opencodeStoreReader.fetchMessageEvidencePage`): V1 X-Next-Cursor / 2.x body-cursored,
  **newest-first** (the #1311 paging contract), the construction-pinned generation arm.
- `cmd/workspace-agentd/board_workers.go` — `boardWorkerSessions`, the /exchange
  append-only registry that SURVIVES the pod recreation (the claim-holder record).
- `controller/internal/workspace/phase_active.go` — read-only: the #1505 forced-vs-drained
  matrix (forced+busy deletes; automated bumps drain). NOT touched (the design's file map:
  no controller change under the recommended design).

## 2. What landed

### 2.1 Capture (DECISION time — §6.2 step 1)

- `restartReason` gains `PendingTurn *PendingTurnHint json:"pendingTurn,omitempty"` —
  omitted everywhere except agent_refresh markers that captured one; the legacy shape is
  byte-identical for every other writer and every hint-less refresh.
- `refresh_workspace` joined the caller-identity stamp set (strict_board_args.go +
  the origin plugin's INJECTED_SESSION_TOOLS, lockstep — the parity pin holds): the
  dispatch case reads `lsp_injected_session` (provenance, not authentication) and passes
  it down.
- `capturePendingTurnHint`: one bounded (3s) transcript read of the calling session —
  the newest-first first page's first user row IS the in-flight instruction (the caller
  is busy mid-turn by definition). Best-effort: no identity, a degraded store, or an
  unreadable transcript → nil hint, the refresh proceeds (the M3 posture; the boot
  sweep's tail predicate still covers the session).
- The hint rides `writeAgentRefreshRestartMarkers` INSIDE the atomic arm cycle — a
  replay observes either no cycle or the fully-armed one, never a marker rewrite (the
  landed ordering pin's extension; the idempotence fast path returns before any capture
  or write).

### 2.2 Replay (boot time — §6.2 step 2)

New `cmd/workspace-agentd/turn_resume_boot_replay.go` — ONE bounded boot pass
(`runBootTurnReplay`), async off the boot path:

- **Arm 1 (the marker hint):** `readBootPendingTurnHint` extracts the hint BEFORE the
  one-shot marker consumption deletes the file (main.go ordering). Stale hint (> the
  family's 10-min threshold) = a refresh that never landed — skipped. The hinted session
  is adjudicated against the transcript: any user message NEWER than the hint's
  instruction (found above it in the newest-first walk) = post-cut human takeover —
  never replayed; otherwise the replay anchors on the hint's instruction id. An
  identity-less hint falls back to the tail (dangling tail replays with its own id; an
  assistant tail replays anchored by the marker alone — the cut interrupted
  mid-generation).
- **Arm 2 (the claim-holder sweep, the broad net):** every /exchange worker-registry
  session whose transcript tail is a dangling user instruction (the newest message is a
  user row) replays once — this covers cuts that leave no marker (the eviction-kill
  class, the compute-refresh class). Assistant tail = settled = never a target. A
  transcript read failure = unverifiable truth = SKIP (never replay on an error — the
  #1310 posture).
- **The fire:** `turnResumeSupervisor.replayPendingTurn` (turn_resume.go) — the #1732
  gates verbatim, `resumeWithID` (the explicit-id form; the runtime path keeps
  `resumeIDFor`), `TurnResumeText` (auditable), the ledger stamped on success, and the
  idempotency id `msg_resume_<instructionID>` derived from the interrupted turn's
  durable identity. Same supervisor instance as the runtime classification (main.go
  holds it) — the boot replay is a resume in the ONE-bounded contract's books; the same
  kill-switch (`AGENTD_TURN_AUTO_RESUME=0`) rolls both arms back.
- **Resource discipline:** bounded harness wait (90s, gives up LOUDLY — a logged gap,
  never a hang), bounded target count (24), bounded reads (the evidence page budget);
  holds no pod, adds no termination latency. The charter's resource constraint ("the
  drain window must not hold the pod past the bound") is met a fortiori: there IS no
  drain window — the repair is post-cut, on the new pod, off the boot path.

### 2.3 The receipt truth (§3.6 row 5)

`Detail` gained the capture clause; `Resume` now names what actually happens ("the turn
the refresh cut is re-driven ONCE at the next boot — the boot-time resume-replay,
#2420 …"); the old text over-promised "#2222's turn-resume re-drives an interrupted
turn" — the runtime classifier cannot fire for a refresh cut (the pod dies before any
turn-end event). The `Idempotence` line is BYTE-IDENTICAL (pinned verbatim in
`TestPin_RR_ReceiptResumeText_Kept`); `TestMCPRefreshWorkspace_IdempotentReplayInGrace`
(the end-to-end contract pin: same receipt, marker bytes AND mtime untouched, one fire)
is untouched and green. The tool catalog's Description gained the same truth.

## 3. The pins (design 0080 §3.6's RR set) — born-red proofs

All tier 1, in `cmd/workspace-agentd/turn_resume_boot_replay_test.go` +
`refresh_workspace_test.go`. The red proofs were executed first-hand by mutation A/B
(scratch edits, NEVER committed — the tree restored clean after each):

- **TestPin_RR_RefreshCutReplaysOnce** — RED under mutation A (the sweep arms reverted →
  0 fires vs the exact-one assertions; the Dec-17 POC posture reproduced); GREEN on the
  landed tree: both arms fire exactly once per boot, the settled session never fires,
  the idempotency id derives from the instruction, the same supervisor's second pass is
  cooldown-refused, and a supervisor restart re-POSTs the SAME id (the server-side dedup
  key).
- **TestPin_RR_UserReengagement_NeverReplayed** — RED under mutation B (the takeover
  walk deleted → the fire landed over the human's newer instruction); GREEN: the newer
  user row above the anchor refuses the replay (0 fires), and the unverifiable-transcript
  posture skips (loud bounded give-up, 0 fires).
- **TestPin_RR_ReplayIsAuditable** — RED under mutation C (a silent re-drive text);
  GREEN: the fire carries TurnResumeText verbatim, lands as a user-visible message, and
  the budget ledger records it (resumes[] + lastResumeAt + the ops metric counter).
- **TestPin_RR_ReplayMarker_AtDecisionTime** — RED under mutation D (the hint dropped
  from the marker write); GREEN: both marker planes carry pendingTurn{sessionID,
  instructionID} from a stamped call, riding the SAME write as the typed reason; the
  identity-less call carries NO pendingTurn field (omitempty, legacy byte-shape).
- **TestPin_RR_ReceiptResumeText_Kept** — RED under mutation E (the old Resume text);
  GREEN: the Resume names the boot replay + the ONCE bound, the over-promise string is
  gone, the Detail names the decision-time capture, the Idempotence line is the exact
  documented contract, and the behavior leg proves the promise CAN fire (a real boot
  pass against the transcript-truth stand-in).
- The receipt-contract pin (the charter's "second refresh before the pod dies returns
  the SAME receipt — one restart armed, never two") is
  `TestMCPRefreshWorkspace_IdempotentReplayInGrace`, UNTOUCHED and green — the replay
  semantics changed nothing in its assertions' scope (byte-identical receipt, marker
  bytes AND mtime untouched, one fire).

## 4. Gates (scoped, run first-hand on the landed tree)

- `go build ./cmd/workspace-agentd/` — clean.
- `gofmt -l cmd/workspace-agentd/` — clean; `go vet ./cmd/workspace-agentd/` — clean.
- The RR pin family, first-hand: `go test ./cmd/workspace-agentd/ -run 'TestPin_RR_' -count=1`
  — **8/8 PASS** (RefreshCutReplaysOnce, UserReengagement_NeverReplayed,
  ReplayIsAuditable, ReplayMarker_AtDecisionTime, ReceiptResumeText_Kept, plus the
  boot-replay support pins BootReplayMarkerArmIdentityLessHint, BootReplayKillSwitch,
  BootReplayStaleHintSkipped) — 2.06s.
- The born-red mutation A/B (scratch edits, tree restored byte-identical after each,
  verified by `git diff` emptiness): A the sweep arms reverted → RefreshCutReplaysOnce
  FAIL; B the takeover guard deleted → UserReengagement_NeverReplayed FAIL; C the hint
  dropped from the marker write → ReplayMarker_AtDecisionTime FAIL; D the receipt's old
  over-promise text restored → ReceiptResumeText_Kept FAIL; the restored tree → 8/8
  green.
- The sibling families the signatures touched —
  `TestMCPRefreshWorkspace|TestStrictBoardArgs|TestRestartReason|TestLogRestartReason|TestTurnResume|TestKill_`
  — ok, 2.68s (two stale sibling pins updated, each preserving its intent:
  (1) the pre-existing ReceiptBeforeFireAndStructuralScope pin asserted the old `#2222`
  over-promise text — the receipt-tells-the-resume-story intent now holds against the
  new truthful text, with TestPin_RR_ReceiptResumeText_Kept cited; (2)
  TestMCPHandler_ToolDescriptionGuidance's `turn-resume` clause → the new
  `boot-time resume-replay` clause; (3) TestPiTurnResumeWiringPinned — the
  source-inspection pin on the single-container wiring line, whose construction is
  hoisted to a held variable (`turnResumeSup := newTurnResumeSupervisor(client)` + the
  same onTurnEvent assignment seam) so the boot sweep shares the instance; the parity
  intent (the leg stays wired at the same call-site shape) is preserved and extended
  with the construction pin).
- The full non-short suite under go's DEFAULT 600s timeout times out — **pre-existing**,
  verified first-hand on a pristine origin/main worktree (/tmp/opencode/pristine-main @
  6c4ccc0fc, MY DIFF ABSENT: the same 600.083s timeout, the same pi-child drain
  goroutines in the dump). CI's own lane shapes absorb it (`test` job: `-race -short`
  600s; `test-full` job: `-timeout 1500s`).
- The `TestPiRefreshEnv_*` / `TestPiSupervisor_SetSpawnEnvStores` failures under this
  shell are **pre-existing environment artifacts, not this diff**: the workspace shell's
  ambient `GH_TOKEN` leaks into the os.Environ()-based child-env dump assertions
  (`does not contain "GH_TOKEN=ghp_testtoken"` — the observed env carries the ambient
  token); reproduced IDENTICALLY on the pristine worktree in the same shell. CI does not
  carry that variable into the go-test step.
- `make repolint` — all checks passed (the worklog NNNN_ sentinel line is the
  documented pre-renumber WARN; gaps never gate).
- golangci-lint is not installed in this workspace — the lint gate is CI's; the local
  substitutes (gofmt strict + go vet) are clean.
- The full package suite (`go test ./cmd/workspace-agentd/ -count=1`) — recorded in §5.

## 5. Findings / notes for the review lane

- The decision-time capture dials the harness while the calling session is BUSY — the
  evidence walk serves fine mid-turn (the store read is independent of turn state);
  bounded at 3s so the receipt-then-fire ordering pin is unaffected (the capture
  completes before the receipt is composed).
- The V1 arm has no idempotency id on the wire (the POST admits and schedules); the
  once-ness there rests on the boot pass's own bound (one pass per pod boot) + the
  supervisor's budget — the design's own boundary ("the V1 budget's semantics with a
  wire-native guarantee underneath" — the guarantee exists on 2.x only).
- The 2.x arm was exercised through the same evidence/resume seams the #2238 port pins;
  the boot reader's generation pin (`newOCAskGeneration`) converges exactly when the
  boot reseed's retry loop does.
- The charter's "§5's recommendation" phrasing vs the design's §6.3: the substance is
  the same contract (lane T, resume-replay); the PR body states the shape decision and
  why the drain-grace fallback clause did not apply.

## 6. Addendum — the ctx-threading refinement pass (final tree, gates re-run)

After the first gate pass, the tree gained a final refinement pass (the
contextcheck-posture sweep): the pending-turn capture now rides the tool call's OWN
context (with the bounded 3s budget on top) instead of `context.Background()` — the
capture completes BEFORE the receipt returns, so the caller's context is live
throughout, and a caller-canceled walk aborts into the hint-less best-effort path (no
Background ctx leaks into a request-scoped path); the boot sweep threads its real ctx
through `runBootTurnReplay` → `replayPendingTurn` → the new
`turnResumeSupervisor.resumeWithIDCtx` (the runtime classification path keeps
`resumeWithID` on `context.Background()` — event-driven off the tracker's read loop, it
has NO caller ctx to thread, the same shape `resume()` landed with, nolint'd with the
reason stated at the site); `replayPendingTurn` gained the ctx parameter. Two
deposition artifacts cleaned alongside: `capturePendingTurnHint`'s doc comment now
matches the refined ctx-riding code (the stale "never the tool call's" sentence was
the pre-refinement text), and the `refreshFakeHarness.firesFor` test helper (a
duplicate of the `replayFakeHarness` one, unused by any test) removed.

Gates RE-RUN first-hand on the final tree (staged + refined, the exact bytes landing):
`go build ./cmd/workspace-agentd/` clean; `gofmt -l` clean; `go vet` clean;
`go test -run 'TestPin_RR_'` — 8/8 PASS; the sibling families
(`TestMCPRefreshWorkspace|TestStrictBoardArgs|TestRestartReason|TestLogRestartReason|
TestTurnResume|TestKill_|TestMCPHandler_ToolDescriptionGuidance|
TestPiTurnResumeWiringPinned`) — ok; the package's full `TestPin_` family +
`TestMCPBoard_ManagerInjectionSupply` (the plugin INJECTED_SESSION_TOOLS parity pin —
`refresh_workspace` joined both sets in lockstep) — ok.

## 7. Addendum — the r1 review round: the settled-tail guard (the hint arm's
completed-in-grace refusal) + the header truth

The AI review (round 0, head ec241172a) returned two findings; both fixed on the
rebased tree (origin/main @ 4015dd2f4; CHANGELOG [Unreleased] conflict resolved —
both sections kept):

- **[correctness] The hint arm fired the replay for turns that COMPLETED inside the
  45s grace.** The grace invites the calling turn to finish ("finish your thought
  and commit first"); a turn that completes persists its settled assistant row above
  the anchor, the pod dies having cut NOTHING — and the boot walk skipped assistant
  rows entirely, reached the anchor, and fired: a false `[auto-resume] interrupted`
  claim (the #1732 auditability amendment, inverted) + a duplicate re-execution. Fix:
  the evidence walk (`messageEvidenceItem`) carries the assistant row's turn-finish
  (V1 `info.finish` / 2.x top-level `finish` — the #1732 discriminator's own field),
  and the hint arm gains the settled-tail guard on BOTH forms: the identity-anchored
  walk (`walkAboveAnchor`, the takeover walk's widened verdict) refuses on the first
  settled assistant row newer than the anchor, and the identity-less tail read
  (`readTranscriptTail`, the tail struct replacing `danglingTailInstruction`)
  refuses a settled assistant tail (finish "stop"/"length" — wire.go's normal-end
  vocabulary, an ALLOW-LIST: an unrecognized future value must read as the cut's
  premise, never as a completed turn). The sweep arm's contract is untouched (it
  fires on dangling user tails only — structurally incapable of the completed shape).
- **[docs-truth] The header's "every pod-death cut … leaves the same dangling tail"
  over-claim reworded** to the dangling-tail-conditional claim (a mid-generation cut
  that already produced output leaves an assistant tail, which the sweep skips; the
  hint arm adjudicates those by the settled-finish guard).

New pin: **TestPin_RR_CompletedInGrace_NeverReplayed** — the identity-anchored
completed turn (settled assistant row above the anchor → 0 fires), the identity-less
settled tail (→ 0 fires), and the contrast arm (a "unknown"-finish assistant row
above the anchor = the cut's premise → fires). **Born-red, mutation F, first-hand**:
the guard neutered (`settledTurnFinish` → `return false`) → both zero-fire assertions
FAIL (1 fire each — the false interruption claim + duplicate execution, exactly the
review's trace); tree restored byte-identical (`git diff` verified) → 9/9 PASS.

Gates RE-RUN on the fixed tree: build clean, `gofmt -l` clean, `go vet`
(cmd/workspace-agentd + pkg/agent/opencode) clean; `TestPin_RR_` — **9/9 PASS**; the
sibling families (`TestMCPRefreshWorkspace|TestStrictBoardArgs|TestRestartReason|
TestLogRestartReason|TestTurnResume|TestKill_|TestMCPHandler_ToolDescriptionGuidance|
TestPiTurnResumeWiringPinned|TestMCPBoard_ManagerInjectionSupply` +
`TestSessionEventCounts|TestSessionState|TestPresenceRecount` — the evidence-walk
consumers) — ok; the turn-resume/refresh/pending-turn/restart-marker families — ok.
The worklog file carries the NNNN_ sentinel per the charter (the prior attempt's
self-assigned 1452_ number dropped — the renumber bot owns the numbering).
