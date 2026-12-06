# 2176 — the workflow executor's agent-node verbs through the harness seam

**Issue:** #2176 (parent #2164 scope 7 — the adversarial design review's
missed-consumer list, item 14). **Ruling applied:** the AgentConfigWriter contract
(`pkg/agent/agentconfig.go`) — platform code holds the interface, the concrete
implementation is constructed at ONE harness-selection point, "analogous to
registering a database driver." #2175 applied it to the MCP tools' client seam;
this change applies it to the same seam's newest consumer, the workflow executor.
**Stacked on** `fix/2175-mcp-seam-harness-keyed` (PR #2180 — the SeamClient, both
arms, and the selection point live there; this branch extends the interface and
merges after).

## The gap (born-red)

`workflow_execute.go` issued raw opencode HTTP at five sites (662, 919, 967,
1014, 1089): `POST /session` (create), `POST /session/:id/message` (the blocking
agent turn AND the detached board-worker charter), `GET /agent` (the A8
registry gate), `DELETE /session/:id` (ephemeral teardown + the delete route).
On a pi pod the agent addr is the supervise-pi bridge serving only `/v1/pi/*` —
every opencode-shaped call 404s, so ANY workflow/routine/trigger DAG with an
agent node failed `session_create_failed` before a single prompt was delivered.
Workflows are first-class on every workspace (trigger fires target the workspace
pod): a user-visible break, not an edge case.

Born-red pins (all four verified red on the pre-fix executor before any
implementation, `workflow_agent_node_pi_test.go`):
- `TestWorkflowAgentNode_PiHarness_Completes` failed `session_create_failed`;
- `TestWorkflowAgentNode_PiHarness_NamedAgentRefused` failed (the raw GET /agent
  404'd → `agent_list_failed`, not the honest `agent_not_found`);
- `TestWorkflowAgentNode_PiHarness_PreservedSessionKeepsSession` failed
  `session_create_failed`;
- `TestWorkflowAgentNode_HarnessContactOnlyThroughSeam` failed (five
  `getAgentAddr` call sites in the executor).

## What was built

**The seam extension** (`pkg/agent/seamclient.go`): two methods land on
`agent.SeamClient` per its own rule ("anything a new tool needs lands here") —
`SessionSendAgent` (the executor's synchronous send: agent name + the #1327
dedupe key; the caller's context is the ONLY bound — the board-worker charter
delivery rides a 2h bound, so no arm-side hard cap) and `AgentNames` (the A8
gate's registry source). Three pass-through types: `AgentTurn`/`TurnTokens`/
`TurnPart` — the opencode V1 response's info.tokens/parts verbatim (the
executor envelope's "tokens"/"parts" fields the engine injects into
`{{.prevResult}}`), never re-derived.

**Typed verdicts** (`pkg/agent/errors.go`): `HTTPStatusError` (wraps
`ErrHTTPStatus`, carries the numeric status — the platform's own documented
"any HTTP-speaking adapter wraps its status errors with this sentinel" applied
to the seam client; lets the executor render the frozen detail phrases without
re-parsing error text) and `ErrTurnUnparseable` (the leg-10 drift class: a
strictly-undecodable success response → the executor's `script_output_invalid`,
never phantom output).

**The opencode arm** (`pkg/agent/opencode/loopback.go`): `SessionSendAgent`
builds the wire body BYTE-IDENTICAL to the pre-seam executor (field order and
`%q` escaping included — the dedupe pins assert those exact shapes), strictly
decodes the V1 response, and joins text with the EXECUTOR's semantics (every
text part, empty included — deliberately different from SessionSend's
MCP semantics; the join lives in the arm that owns its caller's contract).
The send rides a fresh `http.Client` sharing the loopback transport (caller-ctx
only — the loopback client's 10m default cap would preempt the 2h charter
delivery and nodes whose configured timeout exceeds the cap). `AgentNames`
answers `GET /agent`. `SessionDelete` becomes truly idempotent per the seam
interface's own contract (404 → nil — was a plain error; no existing pin held
the 404-error shape). `statusError` is now the typed verdict (same text).

**The pi arm** (`pkg/agent/pi/seamclient.go`): `SessionSendAgent` is one
composition on the adapter's `Send` (subscribe-before-prompt, prompt, settle at
`agent_settled` = turn-end, the authoritative final message off the transcript
via `get_entries`) — the executor's create → send → turn-end → history
contract. `seamTurnText` flattens the final message (assistant text lives in
parts under the contract's split). `AgentNames` is the typed
`ErrSeamUnsupported` verdict: pi has no named-agent registry, so every
non-empty agent name is `agent_not_found` BY CONSTRUCTION — the board spawner
degrades persona-less on exactly that code (its documented A8 behavior), never
a silent role-less run. A non-empty agent name reaching `SessionSendAgent`
directly is refused (tripwire; the wired path never reaches it with a name).

**The executor routing** (`cmd/workspace-agentd/workflow_execute.go`): all five
sites now go through `seamClientWithPassword` (the ONE selection point). The
wire-parse helpers (`agentNodeMessage`, `parseAgentNodeResponse`,
`parseCreatedSessionID`) are deleted — the wire knowledge moved into the arms
(Rule 12). The A8 cache wrapper, the envelope codes
(session_create_failed/script_failed/session_not_found/script_output_invalid/
agent_not_found/agent_list_failed/script_timeout/schema_mismatch), the #1470/
#1882 existence contracts, and the frozen detail lexicon are all unchanged.

## Documented decisions

- **The frozen lexicon** ("opencode returned %d", "opencode session create:")
  stays byte-identical for BOTH arms: the engine's retry classifier
  (`retryableAgentdFailure`) greps exactly these phrases, and mixed-fleet
  agentd/engine combinations freeze the vocabulary — the harness word is the
  contract token, not a live claim about the running binary. Both the
  `workflow_execute_test.go` detail pins and the classifier's behavior on
  opencode pods are preserved unchanged.
- **pi's dedupe deviation**: pi's prompt command has no client-supplied
  message-id; the turn delivers keyless and transcript cardinality across
  re-drives is the caller's retry policy. (Recorded on the seam interface.)
- **pi's named agents**: refused, not silently dropped — the silent
  persona-less fallback is exactly what the A8 gate exists to prevent.
- **SessionSendAgent's ctx-only bound**: the MCP arm's 10m client cap must not
  preempt the 2h board-worker charter bound. Pinned in the interface doc.

## Evidence

- **Born-red → green**: all four pins above fail on the pre-fix executor,
  pass after (full lifecycle on REAL wiring: the handler → the selection point
  → the pi arm → the real bridge → the scripted pi fixture child — create →
  send → settle → history → ephemeral teardown, with the carrier's persisted
  file unlinked and `deletedSessionId` in the envelope).
- **Parity (acceptance 2)**: the existing families pass UNCHANGED —
  `workflow_dedupe_test.go` (byte-level wire bodies, dedupe keys, retry
  re-POSTs, ephemeral flows), the A8 suite, the #1470/#1882 envelope suites,
  the classifier's `api/internal/workflows` tests, both arms' full suites.
  The drift-parse unit pin (`TestWorkflowParse_WireDriftCorruption`) MOVED with
  the parse into the arm (the same bodies now pin `SessionSendAgent`'s and
  `SessionCreate`'s strict decode + the typed verdicts); the end-to-end drift
  pin (`garbageBody` → `script_output_invalid`) still rides the handler.
- **Gates**: `make fmt-check` clean, `go build ./...` clean, `go vet ./...`
  clean. Full agentd suite green except two
  `TestSupervisePiSubprocess_*` tests that fail on the CLEAN #2175 base in
  this sandbox too (port 4099 is held by the sandbox's own supervisor —
  shared-worktree collision; PR #2180's CI passed them on the same base code,
  and the sibling worker reproduced the same failure independently).
- **Fixture knob**: `PI_FAKE_ANSWER_ON_PROMPT` writes the per-session
  `get_entries` answer at prompt time (the minted id is unknown to the test up
  front) — the response must surface from HISTORY, the executor's contract.

## Known follow-ups (out of this seam's scope, disclosed)

- pi 5xx verdicts render "opencode returned %d" (the frozen lexicon) and
  therefore fall in the engine's retry class; a pi-specific retry vocabulary
  is an engine-side lane, not this seam.
- The #2175 review may land further changes to the shared files
  (`seamclient.go`, both arms); this branch is stacked and rebases on merge.
