# NNNN_2026-12-24_2480-pi-parity-fill

The pi-parity fill lane — manually dispatched by the orchestrator per
AUDITOR-B's layer-reach audit findings (issue #2480's AUDITOR-B
findings, `reports/audits/2480-layer-reach-audit.md`): the four pi-cell
gaps. Branch `feat/2480-pi-parity-fill`, worktree
`/workspace/wt-pi-parity`, off origin/main @ 14675f095. Refs #2480,
#2469. BORN-RED per #2416 for every gap.

## Inputs read in full first-hand

- `reports/audits/2480-layer-reach-audit.md` (the four findings F1–F4
  with each fix's requirement + the file:line refs).
- `pkg/agent/pi/testdata/REFRESH.md` (the capture procedure verbatim;
  the 1.10.0 re-capture's provenance, the binary sha256
  `19c7a758…` — matched against the runner's tree first-hand).
- `cmd/workspace-agentd/livestream_real_binary_2469_test.go` (the
  #2469 iteration-2 real-binary pin's shape — the mirror's template).
- The production chain's code: `pi_supervisor.go` (the spawn contract),
  `pi_policy.go` (the per-session policy), `pi_bridge.go` (the harness
  port surface + the SSE hub), `sessionstate_pi_wiring.go` (the
  production parser seam, the admitter, the pump), `pi_rpc.go` (the
  child contract + piChildCmd's fixed argv), `pi_state.go` (the
  aggregator + the event tap), `client_events.go` (the pi translation),
  `adapter.go` (the settle-gated Send), `podtransport.go`, the stub
  relay, the parity matrix (Go + TS), the projection fixture twin, the
  render e2e specs, `fold.ts`, `sseConnection.ts`.

## The four fills

### F1 (HIGH) — L6 render × pi: the render tier's pi leg

`frontend/tests/e2e/contract-chat-live-render-pi-2480.spec.ts` (NEW) —
the audit's dedicated-pi-leg option ("the only per-harness delta is the
frame sequence the fold consumes, and each shape is already pinned by
its matrix half"). Four pins, every frame sequence the PRODUCTION pi
translation's emission (the parity matrix's pi legs are the fixtures'
source of truth — the keyed `pi-msg-1:c0` identity, the
MESSAGE_START/END pair riding every turn, the liveness pair; never
invented shapes):

1. `tokens_stream_live_pi_e2e` — the mid-turn discriminator is the
   phase-gated accumulated partial (no part end can land before the
   flip): the keyed append's own work is the only render path, the
   airtight anti-boundary-flush shape (the first draft's
   substring-of-final partial was mutation-insensitive — the born-red
   A/B caught it, see below).
2. `sent_message_appears_live_pi_e2e` — the optimistic send (the POST
   /prompt round-trip hung), the pi turn streams live under the same
   hung POST, the reconcile lands exactly one bubble per message.
3. `error_turn_renders_pi_e2e` — the pi provider-error render: the live
   EVENT_TYPE_ERROR frame (the ameError arm's `provider_error` code)
   and the zero-part turn surviving as the TurnFailureMarker.
4. `unjoinable_frames_never_render_pi_e2e` — the pi-shaped defect wire
   (harness-keyed frames, no pair row, the keyed part vocabulary)
   renders nothing live; never a wrong-key render.

HONEST SCOPE NOTES in the spec header: no ask leg BY PI'S OWN NATURE
(pi has no in-band ask surface, §1.5 — the store reader's
PendingInputs is the authoritative empty; no INPUT_REQUEST frame can
exist on a pi pod); the to-only model-switch record rides the 2480
spec's history leg (the record rides the transcript for BOTH
harnesses); the transport is route-mocked (shapes real, transport
synthetic — AUDITOR-B F5's recorded shape, not a gap); the REAL
binary's live reach is F2's charter.

### F2 (HIGH) — L1 seam × pi: the real-binary reach

- `tests/harness/localspawn/localspawn.go`: the pi spawn mode —
  `piVersionPin` "1.10.0" (runtimes/pi/Dockerfile ARG PI_VERSION), the
  pinned-cache lane, `PiBinaryAvailable()` (the gate — PI_BINARY env →
  PATH → the pinned-cache tree) and `PiBinary(t)` (the loud resolution).
  NO download lane, deliberately: pi's release artifact is a DIRECTORY
  TREE (the bun-compiled executable plus the runtime assets it resolves
  relative to itself — runtimes/pi/Dockerfile's tree-layout ruling), so
  a one-file fetch cannot reproduce the artifact the fleet runs; the
  tree comes from PI_BINARY (the CI lanes export it), a PATH binary, or
  the pinned-cache tree the capture harness left. The RPC-mode SPAWN
  itself stays the production machinery's (piChildCmd's fixed argv) —
  the arms point the supervisor's spawn config at the resolved binary;
  a bespoke local spawn would fork the spawn contract.
- `cmd/workspace-agentd/livestream_real_binary_pi_2480_test.go` (NEW,
  integration tag) — the opencode pin's mirror, one harness over:
  the REAL pinned binary (PI_BINARY=/workspace/pi-eval/pi/pi — the
  REFRESH.md's 1.10.0 capture tree, binary sha256 19c7a758… verified)
  spawned by the per-session policy → the aggregator tap → the bridge's
  per-session SSE hub → the PRODUCTION pump (the sole Ingest feeder;
  the session id injected per record) → Authority.Ingest with the
  production parser seam → the mounted ABI surface → the generated
  connect client over Basic auth → the fold. The turn enters through
  the PRODUCTION admission path (Authority.Deliver → the ledger → the
  piAdmitter's settle-gated Send); the ack is the M3.1 LEDGERED
  acceptance (the admission drives asynchronously under single-flight —
  discovered first-hand when a 0.0s ack contradicted a direct Send's
  2.4s settle; the pin's diag wording states it). The provider IS the
  stub relay (SlowDeltas pacing); pi's provider credential rides
  models.json + settings.json in the agent dir — the capture harness's
  proven shapes (PI_CODING_AGENT_DIR), LLM_* never set, never
  consulted. The model deliberately not reasoning-capable (the stub's
  stream is a plain text family → the content-index key deterministic).
  Verdicts: the busy marker crossed, ≥2 growing mid-turn text states,
  the final render the stub's completion verbatim, the keyed
  `pi-msg-N:cN` part identity present, the MESSAGE_START/END pair seen
  (starts=2 ends=2 — the user pair + the assistant pair, the real
  turn's envelope). GREEN first-hand over the pinned 1.10.0 wire
  (2.94–3.85s runs).

### F3 (MEDIUM) — L2 internal fold × pi: the standing suite's pi fixture leg

`cmd/workspace-agentd/projection_fixture_pi_2480_test.go` (NEW) — the
opencode twin's invariant class driven by pi's OWN full-lifecycle
capture (events_stream.jsonl, the pinned 1.10.0 RPC stream per
REFRESH.md): the text family, the thinking family, the toolcall +
tool-execution lifecycle with the #2287 input memo, the toolResult
message pair, extension_error, the 529 auto-retry turn — through the
PRODUCTION parser seam (newPiEventParser, freshly minted) and the
production pump's ingest shape (pi.InjectSessionID per record).
Assertions: max in-flight parts > 0, every part keyed (non-empty id),
the keyed text part's mid-turn partial ("persisted ") AND the streamed
sum ("persisted reply") — the deltas accumulated keyed; the thinking
family reached the fold; the completed tool part kept its name, input
(#2287's memo), and output; BUSY seen; the terminal idle + empty fold
(#1292a's shape). PLACEMENT RULING in the header: package main beside
the matrix, not the sessionstate package — the pi production parser
seam is the wiring layer's own (invisible to sessionstate without an
import cycle); a test-local re-implementation would re-test the test.

### F4 (LOW) — L3 ABI wire × pi: the parser table's text-family arms

`TestPiEventParserRecords` gains the three rows the table omitted —
text_start (the PART_START announcement, the deterministic
`pi-msg-1:c0` content-index key), text_delta (the keyed stream), text_end
(the authoritative full content) — shapes verbatim from the capture's
message_update family. The family's contract now held at the parser's
own layer, not transitively.

## BORN-RED A/Bs (per #2416 — every mutation scratch-only, backed up,
reverted, the revert diff-verified clean)

1. **F4/F3 shared mutation** — `pkg/agent/pi/client_events.go`'s
   ameTextDelta arm muted → `TestAuthorityProjection_PiFixtureReplayIntegration`
   RED ("the keyed text part never showed the first delta's partial
   \"persisted \" mid-turn") AND `TestPiEventParserRecords`' text_delta
   row RED. Restored → both green.
2. **F2 mutation** — `sessionstate_pi_wiring.go`'s pump ingest line: the
   session-id annotation dropped (pi.InjectSessionID → raw) → the pin
   RED at the idle deadline (60.13s — the real binary's records fall
   out unattributed at the parser's attribution read; the #2469-class
   silence, one seam over). Restored → green.
3. **F1 mutation** — `fold.ts`'s PART_DELTA keyed-append arm muted
   (the G3 matrix's M4 mutation, at the render tier) → 2 of the 4 pi
   pins RED (`tokens_stream_live_pi_e2e`'s mid-turn partial assert,
   `sent_message_appears_live_pi_e2e`'s live-window assert); the error
   and unjoinable pins stay GREEN — delta-independent by design, the
   mutation targets exactly its own class. Restored → 4/4 green. THE
   A/B ALSO CAUGHT THE LANE'S OWN WEAK SHAPE: the tokens pin's first
   draft used a partial that is a substring of the final text — the
   boundary flush satisfied the assert under the mutation (the
   iteration-1 lesson live); the pin was rebuilt phase-gated (no part
   end can land before the flip) before the mutation proved it.

## First-hand verification runs

- `go test ./cmd/workspace-agentd/ -run
  'TestAuthorityProjection_PiFixtureReplayIntegration|TestPiEventParserRecords'`:
  PASS. `TestParityMatrix2480`: PASS (the matrix undisturbed).
  `TestPiEventParserPartCorrelation` + the pi wiring family: PASS.
- `go test ./tests/harness/localspawn/ ./tests/harness/stubrelay/`:
  ALL PASS (the pi resolution additions ride the existing pins).
- `go test ./pkg/agent/pi/ -run 'TestDriftGate|TestContract|TestEventFixture'`:
  PASS (the fixture regime untouched).
- `go test -tags integration ./cmd/workspace-agentd/ -run
  'TestPin_2480_PiRealBinaryLivestreamRendersMidTurn'` over
  PI_BINARY=/workspace/pi-eval/pi/pi: PASS, three runs
  (2.94s/2.97s/3.85s) — streaming verified over the pinned 1.10.0 wire.
- `npx playwright test contract-chat-live-render-pi-2480.spec.ts`: 4/4
  PASS (25.0s); the sibling render tier (`contract-stream-live-render-2469.spec.ts`
  + `contract-chat-live-render-2480.spec.ts`): 8/8 PASS (32.2s — the
  neighbors undisturbed). `npx tsc --noEmit`: clean.
- `go run ./cmd/repolint`: all checks passed (the G4 coverage gate's
  manifest rows untouched — the new pins attach to the existing
  families' rows; the repolint gate does not require unlisted files).
- gofmt clean on every touched file.

## Sandbox notes (recorded for the next lane)

- `/sandbox-cache` carries a ~2G project quota — the full `go build ./...`
  blew it (the recorded class). The lane's Go cache moved to
  `/tmp/opencode/gocache-2480` (GOTMPDIR alongside; `-vet=off` for the
  big package while the disk is tight — vet.cfg writes were the
  failure surface). Stale caches freed:
  `/tmp/go-build`, the bridge2469 pair, and /tmp/opencode's landed
  lanes' binaries/caches (~4.2G total reclaimed) — no lane outputs
  touched.
- The pinned pi tree `/workspace/pi-eval/pi` (the 1.10.0 capture's
  provenance) is the PI_BINARY the pin ran against — the tree, not a
  lone binary, per the Dockerfile's layout ruling.
- The frontend's node_modules was absent in this worktree; a symlink
  to wt-g2's (package.json + lock verified identical) ran the e2e
  tier; chromium was cached at ~/.cache/ms-playwright. test-results/
  cleaned before the commit.
- `sessionstate.New`-built pi authorities WITHOUT a Store never
  promote (queue_depth keeps the derived busy true forever) — observed
  while bisecting the F2 pin's 0.0s ack; not a defect (the pin has no
  Store by design, the fold's idle marker is the STREAM's settle), but
  worth knowing for any future Store-less pi authority test.

## Honest boundaries

- The F1 pi legs' transport is route-mocked (shapes real, transport
  synthetic) — AUDITOR-B F5's recorded shape; the browser-over-real-
  binary cell remains the D4 open decision, unchanged by this lane.
- The F2 pin's provider is the stub relay (the arm's charter — the
  provider IS the stub); the real-LLM provider lane is the tier-2
  arms', not this pin's.
- The ask render class has no pi leg by pi's own nature (§1.5) —
  recorded in the spec header, not silently skipped.
- The F2 pin's skip gate (no PI_BINARY/PATH/pinned tree) is the CI
  posture: the integration tier runs where the tree exists; the skip
  names the gate loudly (governance rule 5).

## Files

- `frontend/tests/e2e/contract-chat-live-render-pi-2480.spec.ts` (NEW)
- `tests/harness/localspawn/localspawn.go` (the pi spawn mode)
- `cmd/workspace-agentd/livestream_real_binary_pi_2480_test.go` (NEW)
- `cmd/workspace-agentd/projection_fixture_pi_2480_test.go` (NEW)
- `cmd/workspace-agentd/sessionstate_pi_wiring_test.go` (the F4 rows)
- `CHANGELOG.md` ([Unreleased] Added), `COORDINATE.md`, this worklog.
