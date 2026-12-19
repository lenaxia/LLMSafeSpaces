# Worklog: the restart-mid-work recovery suite — a session restored mid-task CONTINUES the work (tsk-linear-balcony-waits)

The owner directive 2026-12-16 ("what about recovery after a restart
while mid work?") drew the line this suite lands on: the status legs
across restart edges are covered (B3's matrix, the statusprop lane);
the WORK recovery is the deeper behavior — a session killed mid-task
(step K of S) restores from its transcript and CONTINUES the work: the
next turn references the prior work and advances toward the
end-condition, never re-charters, never verifies from scratch. This is
B7's work-continuation leg (docs/harness-behavior-contract.md B7, the
pod-restart edge's re-drive from the last persisted point, asserted at
the WORK level).

## What lands

1. **`tests/harness/restartmidwork/`** — the suite home's FIRST
   completing suite (the README's queued table gains its row). ONE
   implementation (`runRecoveryLegs` + the four legs + the four born-red
   pins) parameterized by the harness handle (`world`: the REAL pi
   adapter in both arms — the transport under it differs):

   - **leg 1 restart-mid-task** — kill at K of S (the transcript
     persisted), restore, resume: the first post-restore transcript
     write is step K+1 (advanced), never 1 (the re-charter class),
     never K (the duplication class); the restored task reaches the
     end-condition (all S markers + TASK COMPLETE).
   - **leg 2 transcript-as-source** — every prompt and reply persisted
     (the marker set complete, the restart edge LOGGED: the resume
     prompt with its restart reference on the record), CountMessages
     answers at the interface (#1127: on the interface, not a local
     assertion), and the declared attach witness shows the restored
     child read steps 1..K from the FILE.
   - **leg 3 multi-restart chain** — N restarts mid-task interleaved
     with progress; the chain never regresses across an edge; the
     end-condition still arrives (the recovery endurance).
   - **leg 4 failure modes, born-red** — the four mutant arms of the
     scripted double, each run through an ARM-CONTRAST pin: the armed
     world must EXHIBIT the shape (context loss → the task stalls;
     duplication → the last completed step re-written, no advance;
     re-charter → step 1 written again; unlogged restart → the mid-run
     edge's record ABSENT) and the suite must DETECT the class (leg1's
     continuation pin fires on the armed world); the honest world
     matches its arm in every pin (the edge logged, the continuation
     advancing, each step once). A mutant that does not exhibit is a
     dead arm — the entries red on it.

2. **`pkg/agent/pi/scripted_harness.go`** — the per-harness double the
   README's construction notes prescribe (the per-harness translation
   lives in the ADAPTER package, never suite-local): the durable
   transcript is REAL (real .jsonl files in pi's session format, read
   while the harness is down), the child lifecycle is the
   spawn-or-resume posture, the scripted continuation is
   TRANSCRIPT-DERIVED (the attach witness records what the file said
   at re-attach — `ScriptedObservation.Attach`), and the RPC envelope
   is the real id-correlated response record. The mutant arms
   (context-loss / re-charter / duplication / unlogged) are the
   born-red drivers. Two fidelity fixes made while landing the suite:
   the Call responses now carry the FULL `{type:"response",...}`
   envelope (a bare data payload decodes as `success:false` — the
   suite's first live run caught the double answering in a shape
   production never speaks), and the marker extraction reads
   ASSISTANT entries only (the drive prompts embed the marker text as
   an INSTRUCTION — a whole-transcript scan counts intent as work, and
   the interrupted step's own instruction entry would masquerade as
   completed work exactly at the edge under test).

3. **`pkg/agent/pi/sessionmessages.go`** — the EXPORTED while-down
   transcript reader (`ReadSessionMessages`): role+text per persisted
   message over `OpenSessionFile`. The suite's transcript reads ride
   it — pi's file-shape knowledge stays in the adapter package (the
   ONE-implementation rule; the suite parses only its OWN marker
   vocabulary).

4. **The entries** (`restartmidwork_test.go`) — the mocked arm
   (tier 1, per-PR: legs green + the born-red matrix + the honest
   arm-contrast), and the real-LLM arm (tier 2/3): the PRODUCTION
   stack composed from importable pieces (supervise-pi subprocess +
   PodTransport + `pi.NewAdapter`), kill arms kill the process GROUP
   (the pod-delete shape), restore spawns a NEW supervisor over the
   SAME session dir, `countPinned=false` (the declared LLM tolerance:
   the marker set's PROGRESSION, never a weaker green), the 8-minute
   wall budget loud-exceed. Skips name their flag
   (`LLM_BASE_URL/LLM_API_KEY/LLM_MODEL`, the pi binary, the
   harness/control ports); `HARNESS_BEHAVIOR_TIER3_STRICT=1` turns
   every skip into a failure (fail-closed).

5. **`make harness-behavior-tier1`** gains the suite's mocked legs as
   a named B7 line (the r1 rule: every named family's tests appear in
   the leg's -v output — verified below).

## Salvage provenance (the honest accounting)

This lane was deposed twice holding in-flight work. The board's
salvage pointer (branch `fix/suspend-policy-board-veto`, PR 2399,
head afdc0605c) was verified NOT this lane's — that branch is
tsk-fuzzy-whistle-recants' merged work; the pointer was a deposition
mis-paste and was not inherited. The lane's REAL in-flight state was
the scripted harness double (verified compiling against the adapter)
plus a 1,586-line suite file restored into the worktree mid-session
(the deposed attempt's `restartmidwork_suite_test.go` — complete legs
and worlds, missing the test entries). The suite file was INHERITED,
verified (it compiles; its pins were semantically completed: the four
failure-mode pins were inconsistent — three written as
exhibition-checks, one inverted — all four are now coherent
arm-contrast checks with matching doc comments), and the missing
entries were written. The probe evidence (`_probe/`, not committed)
validated the real edge end-to-end on the live pod before the suite
existed: real child, real provider, SIGKILL mid-task, transcript
survives, `--session-id` respawn restores state, the auto-resume
continues to TASK COMPLETE with no redo.

## Verification (all on this head)

- `go test ./tests/harness/restartmidwork/ -count=1 -v`:
  `TestHarnessRestartMidWorkRecovery` PASS (legs 1+2+3 green over the
  honest mocked world, steps=5 killAt=3 restarts=3, count-pinned);
  `TestHarnessRestartMidWorkFailureModesBornRed` PASS (context-loss /
  duplication / recharter / unlogged-restart each exhibit + leg1
  detects; honest-world-matches-its-arm all four pins silent);
  `TestHarnessRestartMidWorkRecoveryRealLLM` SKIP — the named reason:
  this pod's own agentd holds 127.0.0.1:4096 (the production stack
  binds the fixed harness port; the lane runs on a port-free runner).
- `go test -race ./tests/harness/restartmidwork/ -count=1` — ok.
- `go test ./pkg/agent/pi/ -count=1` — ok (the adapter package's own
  suite stays green over the envelope + marker-extraction changes).
- `go vet ./pkg/agent/pi/ ./tests/harness/restartmidwork/` — clean.
- The tier-1 Makefile leg's `-run` pattern verified first-name-true
  against this head (both entry names match real funcs).

## Assumptions (rule 3) and what proved them

- **The scripted double's transcript format matches what the
  adapter's scanner reads** — proved by `pkg/agent/pi`'s own suite
  staying green plus the suite's while-down reads answering.
- **A real `--session-id` respawn resumes over the persisted
  transcript** — proved by the probe (messageCount restored, the
  auto-resume continued) and by rpc.md/cli.md's documented posture.
- **The real-LLM lane cannot run in a pod whose own agentd serves the
  fixed harness port** — proved by the probe's first run
  (`panic: unauthorized` against the pod's supervisor) and encoded as
  the named skip (never a red, never a silent pass).

## Deliberately not done here

- The tier-2/3 make targets + the nightly workflow wiring —
  tsk-ivory-musket-generates' lane (the suites ride it as they land;
  this suite's real-LLM entry is SKIP-flagged per that pattern).
- The opencode leg of this suite (the same handle over the opencode
  adapter) — the suite's ONE-implementation structure takes the second
  harness as a new world constructor; landed here for pi per the task
  charter, the opencode world is a follow-up under the same suite.

## Adoption leg (2026-12-19, the orphaned-PR adoption lane)

The authoring session went offline with the PR APPROVED at head 5d749f7a.
Adopted: merged origin/main — COORDINATE.md (main's merged records + this
lane's row appended), CHANGELOG.md (main's top-[Unreleased] restructure taken;
this PR's entry appended beneath it), tests/harness/README.md (main's four
landed-suite rows kept verbatim + this PR's restartmidwork row appended — both
sides' rows preserved per the merge rule).

### THE MERGE RECONCILE — the #2403/#2417 scripted-double landing incorporated

While this PR was in flight, main landed the B1 send/settle suite's OWN
integration-tagged double (`pkg/agent/pi/scriptedharness.go` — the
ScriptedTurn/ArmTurns model the B1/B5/B6 suites arm per attempt). This PR's
suite ships its OWN untagged double (`pkg/agent/pi/scripted_harness.go` — the
transcript-derived continuation world ScriptTask/ScriptedTask/ the four
mutants the restart-mid-work contract needs), and the two files' package-level
names collide in the integration build (golangci's build-tags integration):
`ScriptedHarness` + `NewScriptedHarness` redeclared.

The reconcile: this PR's double RENAMED — `ScriptedHarness` →
`RestartScriptedHarness`, `NewScriptedHarness` → `NewRestartScriptedHarness`
(the only two colliding package-level identifiers, verified by symbol diff
against main's file; every other name is disjoint) — with the restartmidwork
suite's call site and doc references updated. Both doubles now coexist by
build tag: main's integration-tagged double serves the landed B1/B5/B6 suites'
integration legs untouched; this PR's untagged double serves the tier-1
restart-mid-work legs (per-PR CI) AND the tier-2/3 real-LLM legs ride the
same untagged file's cred-gated arms. Charter unchanged; the suite green
against the merged main (`go test ./tests/harness/restartmidwork` +
`./pkg/agent/pi` green; `go vet -tags integration` clean; golangci
--new-from-rev origin/main 0 issues).
