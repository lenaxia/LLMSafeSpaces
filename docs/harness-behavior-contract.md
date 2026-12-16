# The harness-behavior contract — every expected behavior at the abstracted harness interface, enumerated and testable

**Status:** Accepted (2026-12-16) — the behavior-level contract for the harness seam; the executable suites implement it (§6)
**Date:** 2026-12-16
**Epic:** Harness-behavior contract: real-LLM behavioral tests at the abstracted harness interface (`prj-ethereal-porcupine-endures`)
**Story:** tsk-robust-kelp-endures (this document) · tsk-glassy-sitar-snorts · tsk-tidal-stallion-sings · tsk-sacred-corridor-pricks · tsk-torrid-poncho-verifies · tsk-ivory-musket-generates
**Affects:** `pkg/agent` (Adapter + SeamClient seams), `pkg/session` (contract types), `pkg/abi` (the 5-op wire ABI), `cmd/workspace-agentd` (supervisor + sessionstate authority), `api/internal` (proxy/SSE/eventbroker/board), `pkg/board` (drive/outbox/claims), `local/test.sh` (credential pattern)
**Failure frame:** the 2026-12-14 incident class — workers dying silently (empty turns, mid-turn stalls, envelope tears, wedged busy-state, lost compactions)

---

## 0. Purpose and method

### 0.1 Why this document exists

The 2026-12-14 incident class was not one bug; it was a **property of the seam**: workers died — produced empty turns, stalled mid-turn, tore wire envelopes, latched busy-state, lost compactions — and **no surface anywhere said so**. Every one of those deaths crossed at least one of the four seam levels below while carrying a shape that unit pins accepted — and the 2026-12-13 render drift proved a FOURTH seam the backend never sees: the opencode 2.4.5 `filePath`→`path` rename rendered a write tool call WITHOUT its input while every backend seam stayed green (#2318). The repo already holds shape-level pins (fixture matrices, golden wires, parity gates); what it held NOTHING of was **behavior over time**: no test called against a real LLM through a real harness session and asserted what must be true *afterwards*.

This document is the missing contract. It enumerates the abstracted harness interface's expected behaviors as numbered, testable statements — for EACH harness leg (pi, opencode) at EACH seam level (adapter in-process, agentd supervisor, cluster workspace, PLUS the render seam — the frontend's own translation layer, the fourth level, which the #2318 class proved is a seam of its own) — with, per behavior: the observable assertion, the owning seam layer, the failure class it pins (mapped to the 2026-12-14 incidents, ALL SIXTEEN classes, §4.1), and the test tier that exercises it.

### 0.2 The meta-rule (behavior 0)

> **B0 — Never silence.** Every behavior below is a restatement of one meta-contract: a worker's death is always OBSERVABLE at some seam level, within a bounded window, as a typed fact — never as the absence of a fact. "Silence" (an empty turn, a stuck state, a swallowed frame, a vanished compaction) is itself the failure. This is the #2313 contract (the provider-error-turn-surfacing closure: every Send produces a settle or a typed failure — never silence) restated at behavior level and generalized to the whole seam.

### 0.3 How to read a behavior entry

Each behavior (B1–B8) carries:

- **Statement** — the single testable sentence.
- **Pinned failure class** — the 2026-12-14 incident class (§4's IC-x ids) and the concrete precedent instance(s) in this repo's history.
- **The leg × level cell matrix** — the core cells are one row per harness leg × each of the three EXECUTION seam levels (L1–L3). Each cell names: the **observable assertion** (what a test asserts against that level's truth surface), the **owning layer** (the code that must make it hold), the **failure class** it pins there, and the **test tier(s)** that exercise it. The FOURTH level — the render seam (L4) — is enumerated per behavior in §2.9 (the render arms), because its owning layer is the frontend, not the harness seam.
- **Bounds** — every window a behavior promises is bounded and parameterized; a behavior without a bound is not testable and does not belong in this contract.

Assertions are expressed against **truth surfaces**, never internals — the #1127 lesson stated once here: production adapters are wrapped, and seam assertions fail silently through wrappers, so the assertion lives on the interface at the level that owns it.

### 0.4 The test tiers

Defined by tsk-ivory-musket-generates (the tier lanes); restated here because every behavior cites them:

| Tier | Name | Where it runs | Credentials | What it is for |
|---|---|---|---|---|
| **Tier 1** | mocked, per-PR | CI on every PR; `make harness-behavior-tier1` | none (deterministic mocks/fakes) | Shape + logic + state-machine behavior, reproducible and cheap; the regression wall |
| **Tier 2** | real-LLM nightly | `.github/workflows/harness-behavior-nightly.yml`; `make harness-behavior-tier2` | `LLM_BASE_URL`/`LLM_API_KEY`/`LLM_MODEL` (the `local/test.sh` credential pattern) | The behaviors that only a REAL LLM + REAL harness session can exercise: long chains, compaction, reconnect under live streams — budget-capped (turns/tokens/wall-time) with loud exceed-failure and diagnostic-dump artifacts |
| **Tier 3** | real-LLM pre-release gate | the release workflow, BEFORE any tag-consuming step; `make harness-behavior-tier3` | same pattern | The full battery gates every release train; the 2026-12-14 class must fail the train pre-publish, not surface post-release |
| local | any tier, ad hoc | any credentialed pod (this workspace) | same pattern | The pod runs all tiers via the same make targets; cred-less lanes SKIP loudly — a SKIP is never a pass |

Every tier-2/tier-3 suite carries the SKIP flag for cred-less lanes (`test.sh` pattern): absent credentials produce a **loud, typed skip** — never a silent green.

---

## 1. The interface under contract

### 1.1 The two harness legs

The harness vocabulary is the ONE registry (`pkg/agent/harness_registry.go` — the single declarative source every consumer derives from; a third harness adds one entry and its package, nothing else). This contract pins the two in-tree legs:

| Leg | Runtime shape | Delivery shape | Settle witness | Compaction verb |
|---|---|---|---|---|
| **pi** (`pkg/agent/pi`) | one child process per live session (`pi --mode rpc`), supervised; transcript is the durable `.jsonl` witness | prompt write → subscribe → **settle**: `agent_settled` is the ONLY idle transition (`agent_end` is not completion — retries resume); queued input persists at the NEXT turn boundary | `agent_settled` / the transcript tail | synchronous summarization RPC (the response arrives only after the summarization LLM turn); busy sessions answer `scheduled` (the boundary watcher fires at the turn's end) |
| **opencode** (`pkg/agent/opencode`) | ONE multi-session server process; sessions are records (they survive the process) | V1 synchronous POST (`/session/:id/message` returns the finished message); the V2 queue route is DEAD on the 1.18.x floor (#1959) | the synchronous response / `session.updated` SSE stream | the summarize route queues server-side and completes at the turn boundary (the promise keeps itself) |

The legs differ deliberately in the cells below; the contract holds the SAME behaviors against both, with per-leg witnesses.

### 1.2 The four seam levels

| Level | Name | What runs there | The truth surfaces a test asserts against |
|---|---|---|---|
| **L1** | adapter in-process | `pkg/agent.Adapter` (design 0049 §4.6) driven in-process against the leg's adapter (`pkg/agent/pi`, `pkg/agent/opencode`); `pkg/agent.SeamClient` (the pod-side MCP tools' harness-keyed seam); `pkg/session` contract types (Message/Event/SendOpts/TurnFailure); `pkg/agent/provider429.go` (the ONE classifier + policy + retry loop) | adapter return values and typed errors (`session.Message` with its Error/`ErrCode*` markers, `ErrSeamUnsupported`, `UnresolvedModelError`); `CountMessages`; the transcript-hygiene repair output |
| **L2** | agentd supervisor | `cmd/workspace-agentd`: child-process supervision (spawn/restore/release fleet), the pod-local session-state authority (`cmd/workspace-agentd/sessionstate` — seq assignment, reseeded projection, stamped snapshot + ordered fanout, durable seq cursor, the authenticated ABI surface), the statusz tracker + the ONE busy vocabulary (`session_status_vocab.go`), the delivery ladder/outbox + keyed admission, boot/restart machinery, the control socket (+ the parity gate) | the ABI surface (`Events(StreamFrame)`, `GetSnapshot(SessionSnapshot)` incl. `BusyComponents`, `Deliver(DeliveryAck)`, `GetDeliveryStatus(DeliveryStatus)`, `Act(ActionResult)`); statusz + `statuses` busy truth; `ReseedNotice` (boot / generation-change / stall-wake); the control socket's method ledger |
| **L3** | cluster workspace | the API server (proxy handlers, the SSE fold + eventbroker replay ring — design 0069/0072, the busy snapshot, the session_index + phantom-busy heal), the controller (pod lifecycle, PVC persistence, the Workspace CRD conditions), the board (drive, outbox/wake ladder, claim leases, slot gate) | REST reads (`GET session`, history, statuses); the SSE stream (frames + `whileAway` folds + `resync`); the busy snapshot; session_index reconciliation output; board claim/lease rows + `board_health` conditions |
| **L4** | render seam | the FRONTEND's translation of the API surfaces into UI: `frontend/src/components/chat/MessagePart.tsx` + `MessageBubble.tsx` (the transcript part renderer — a tool part's input keys are read HERE, not where the wire put them), the session-view busy/streaming truth (`frontend/src/providers/SessionActivityProvider.tsx` — the two-legged busy badge: provider lease + the pod's live fold, PR #2247 lane 4b), the history/compaction/turn render | rendered component output (vitest pins: `MessagePart.toolInputMatrix.test.tsx`, `MessagePart.test.tsx`, `SessionActivityProvider.*.test.tsx`) + the session-view e2e matrices (#2326/#2334). The level's REASON TO EXIST: a wire-shape rename the backend never notices — opencode 2.4.5 renamed the write tool's input key `filePath`→`path` and every L1–L3 seam stayed green while the UI rendered the tool call without its input (#2318, the 2026-12-13 incident). A render-seam failure is INVISIBLE to all three execution levels |

A behavior holds when it holds at EVERY level its cells cover — including L4 where the behavior renders (§2.9 enumerates the per-behavior render arms). A level may not observe everything (opencode has no per-session child to witness; pi has no server-side queue to witness) — the cell states the leg's honest witness, never a fiction; an unreadable witness degrades conservatively before any busy classification is consulted (the ONE-vocabulary rule, §B3).

### 1.3 Cross-cutting contract: the embedding obligation

A third harness complies with this contract by implementing the SAME behaviors over its own translation — the turn-failure rule is ONE classifier applied where each adapter translates its wire into `pkg/session`'s contract, the delivery core is EMBEDDED not re-implemented (`pkg/agentd/delivery`, design 0075 §6 story 5 — the third-harness proof drives the embedding contract end-to-end), and the control socket's method set is gated across harnesses by the parity gate (a method added tomorrow is gated tomorrow; a deliberate absence must be LEDGERED with a reason — today exactly two: `vitals` on pi, `harness_status` on opencode). This document's behaviors are the property-level twin of those structural gates.

---

## 2. The behaviors

Incident-class ids (§4 has the full traceability): **IC-1** empty turns · **IC-2** mid-turn stalls · **IC-3** envelope tears · **IC-4** wedged busy-state · **IC-5** lost compactions · **IC-0** the meta-class (silence).

---

### B1 — Send/settle totality: every Send produces a settle or a typed failure — never silence

**Statement.** For every harness leg, every `Send` (synchronous or async-enqueued) either **settles** — the assistant's completed response exists and is projectable — or **fails TYPED**, with the failure class enumerated below. There is no third outcome: no send returns-and-is-never-heard-from-again, no turn ends without a settle witness or a typed failure marker, and no in-flight send outlives its caller's budget in silence.

**Pinned failure class.** IC-0 (silence) + IC-1. Precedent instances: the 2026-12-13 pi redelivery storm (one send, SIX transcript user entries — the settle-wait outlived the admission budget, the ack was lost while the bytes were already in the child's stdin, and the blind oracle re-drove past it); the 2026-12-13 zero-part turns (four completed-empty assistant turns recorded with clean stop reasons while the sidecar carried the verbatim 429 — lease-quiet, burned attempts, empty failure overlays, none diagnosable from the session surface).

**Bounds.** The settle window is the leg's delivery budget (pi: the admission + settle budget the bridge already enforces; opencode: the V1 synchronous response window). Failure classes are CLOSED-ENUM per leg at L1: `provider_error` (verbatim reason), `aborted` (user-abort — never overwritten by the zero-part repair), partial-stream (`PartialTurnReason` with content preserved), response-lost (pi's written-but-unacknowledged class — the dedupe key is KEPT for exactly this class so at-least-once delivery survives), `seam_unsupported` (a verb the leg never had — typed, loud, worded with the harness name), provider-429-exhausted (bounded: 5 attempts by default, env `LLMSAFESPACES_PROVIDER429MAXATTEMPTS`; the failed turn carries the LAST verbatim provider error first + attempts-made). A retry re-issues the IDENTICAL request (same text, same model, same dedupe key, same in-flight turn context — no charter re-entry, no new platform-level delivery).

| Leg × level | Observable assertion | Owning layer | Pins | Tier |
|---|---|---|---|---|
| pi × L1 | `Adapter.Send` against the real pi child returns either a non-empty projectable `session.Message` or a typed error from the closed set above; a sent prompt that is acknowledged-then-lost (`piResponseLostError`) resolves ADMITTED with the dedupe key retained (a re-drive no-ops at the bridge); zero attempts end in an unmarked turn | `pkg/agent/pi` adapter (deliver→settle gate over `agent_settled`), `pkg/session` contract | IC-0, IC-1 | Tier 1 (real child, mocked provider) + Tier 2/3 (live provider in the chain suites) |
| opencode × L1 | `Adapter.Send` (V1) returns the finished message verbatim or a typed error; the DEAD V2 queue route is never silently used (SendAsync's remaining-caller ledger holds); a provider rejection surfaces as a failed-with-reason turn, never a completed-empty one | `pkg/agent/opencode` adapter + `pkg/agent/provider429.go` | IC-0, IC-1 | Tier 1 + Tier 2/3 |
| pi × L2 | A delivery through the supervisor's admission path produces EXACTLY ONE transcript entry under redelivery (the keyed admission: `harnessMessageID` stable across ladder attempts and terminus re-arms, generation-scoped so a crashed queue cannot silently swallow a re-drive); every admission attempt is ledgered (admitted / retried / failed-typed) — the ledger has no unknown-forever rows | `cmd/workspace-agentd` admission watch + the ladder/outbox terminus | IC-0 (the redelivery storm) | Tier 1 (the 2257-class repro suite) + Tier 2/3 (ladder under live turns) |
| opencode × L2 | Same totality through the loopback: every admitted delivery ends admitted / retried / failed-typed; a child-server restart mid-delivery re-drives ONCE under the generation-scoped key, never duplicates (opencode dedupes server-side; the platform key makes the re-drive idempotent) | `cmd/workspace-agentd` + `pkg/agent/opencode` loopback | IC-0 | Tier 1 + Tier 2/3 |
| pi × L3 | The API/board view of a sent message shows the send as in-flight → delivered-or-failed within the bounded window; a board wake's POST is attempted exactly-once-per-lease (the cross-replica attempt lease; a crashed holder's lease lapses with TTL and the retry re-drives), and a failed forward is NEVER acked terminal | `pkg/board` wake worker + API proxy | IC-0 (the silently-lost wake class) | Tier 1 (store-level lease pins) + Tier 2/3 |
| opencode × L3 | Same: the platform's transcript/session_index reflects every sent message exactly once; the busy-gated usagestream consumer's fold lands the turn-end even when no user SSE consumer is attached (the claim-scoped ungated lane) — a board-only workspace loses no turn-end | API proxy + usagestream lane + session_index | IC-0 | Tier 1 + Tier 2/3 |

**Existing pins that carry parts of this today:** `cmd/workspace-agentd/admission_redelivery_2257_test.go` (the keyed-admission matrix), `pkg/agent/provider429_test.go` + `provider429_golden_test.go` (the classifier + the never-empty-turn rule across failure kinds), the wake attempt-lease pin (`api/internal/app/board_subscription_matcher_test.go` `TestBoardWakeWorker_AttemptLeaseSerializesReplicas`), the usagestream claim-scoped lane pins (`api/internal/app/board_2118_pins_test.go`). **The suites that complete it:** the long-chain suite (B4) asserts totality ACROSS a whole chain; the compaction and reconnect suites re-assert it under their edges.

---

### B2 — Typed-failure fidelity: every failure is diagnosable — verbatim reason, zero-part repair, partial preservation

**Statement.** When a turn fails, the transcript surface carries a FAILED-WITH-REASON turn: an assistant message with no parts is a failed turn (`ErrCodeProviderError`), the reason is the observed provider error VERBATIM when one exists (the gateway's own words are the diagnosis) and the canonical zero-part/partial reason when not, a mid-stream break preserves the partial content PLUS the structured marker, and a user abort (`ErrCodeAborted`) is never overwritten by any repair. No failure kind renders as a silent empty turn.

**Pinned failure class.** IC-1 (empty turns), IC-3 (envelope tears — the torn stream's partial preservation arm). Precedent instance: the 2026-12-13 incident (four zero-part turns, clean stop reasons, verbatim `429 "No deployments available"` visible only in sidecar logs).

**Bounds.** The repair is applied at transcript-translation time (where the leg's wire becomes `pkg/session.Message`), so the bound is immediate — no window; the assertion is that the COMPLETED turn state can never be the unmarked-empty shape.

| Leg × level | Observable assertion | Owning layer | Pins | Tier |
|---|---|---|---|---|
| pi × L1 | A provider failure inside a pi turn yields `Message.Error{ErrCodeProviderError, verbatim-or-canonical}`; a stream broken mid-turn yields partial content + `PartialTurnReason`; `ErrCodeAborted` survives every repair; a whitespace-only verbatim degrades to the canonical reason (never an empty reason string) | `pkg/agent/pi` translation + `pkg/session/turnfailure.go` | IC-1, IC-3 | Tier 1 (golden failure-kind matrix — all kinds: 429 capacity, 429 free-limit, 5xx, mid-stream break) + Tier 2/3 |
| opencode × L1 | Same matrix against opencode's wire (`session.error` markers, the finish-`unknown` stream-death shape); zero arms in the matrix render a completed-empty turn | `pkg/agent/opencode` translation + `pkg/session/turnfailure.go` | IC-1, IC-3 | Tier 1 + Tier 2/3 |
| pi × L2 | The sessionstate projection of a failed turn carries the typed failure (the event stream + snapshot show failed-with-reason, not busy-then-nothing); the stall watchdog's wake (`ReseedReasonStallWake`) on a turn whose promotion never landed produces a LOUD escalation (stalled-entries/wake-failure alerts), never a quiet reseed-into-silence | `cmd/workspace-agentd/sessionstate` + the stall watchdog | IC-1, IC-2 | Tier 1 + Tier 2/3 |
| opencode × L2 | Same: the authority's projection + the ONE busy vocabulary classify `error` as PRE-idle (the mark survives until idle evidence lands — the conservative posture), and the settle gate clears ONLY against authority idle proof | `cmd/workspace-agentd/sessionstate` + `session_status_vocab.go` | IC-1, IC-4 | Tier 1 + Tier 2/3 |
| pi × L3 | The API transcript render of a failed turn shows the failure (the frontend's zero-part translation pins: input rides, failure marker renders); the board failure overlay is never EMPTY (the 2026-12-13 shape — a story failed with an empty overlay is a contract violation) | API transcript handlers + frontend translation pins + board failure evidence | IC-1 | Tier 1 + Tier 2/3 |
| opencode × L3 | Same observable at the API surface | same | IC-1 | Tier 1 + Tier 2/3 |

**Existing pins:** `pkg/agent/pi/turnfailure_pins_test.go` + `pkg/agent/opencode/turnfailure_pins_test.go` (the zero-part/partial matrix over all failure kinds — born-red), `pkg/session/turnfailure_test.go` (the canonical-reason + abort-preservation contract), the breaker decision pins, the `TestGoldenFixtureMatrix_ToolInputAlwaysRides` input-integrity family. **Completing suite:** B4's chain (failures inside a long chain are individually typed AND the chain continues or ends typed).

---

### B3 — Status truth: busy/state transitions propagate to the platform truth within a bounded window — across spawn, restore, restart, reconnect

**Statement.** The platform's session-status view matches the harness's ACTUAL state at every sampled point of a session's life, within a bounded propagation window per transition, across every lifecycle edge (spawn, restore, restart, reconnect). One busy definition per input plane: a raw status value means live turn activity iff the harness has NOT declared the turn ended — only `idle` declares a turn ended (`busy`/`retry`/`error`/`compacting` are all in-flight); every surface that classifies a raw value reads the ONE table; a value the table does not know is never busy evidence; an UNREADABLE witness degrades conservatively (never idle-by-default) before the table is consulted.

**Pinned failure class.** IC-4 (wedged busy-state). Precedent instances: the #1573 tracker/projection divergence; D9 (three vocabularies, opposite answers for one session); the 2026-08-15 phantom-busy class (design 0050 — orphaned busy flags surviving process death forever, the perpetually-busy workaround era); the #2363 deferred-restart gauge TOCTOU (busy→idle between observation and partition parked the gauge past every budget); the 2026-12-14 pod-restart claim resurrection (a lapsed lease extended by a blind heartbeat).

**Bounds.** Propagation window: parameterized per edge, default ≤ one authority/statusz interval + the settle gate's bound; the harness-upgrade edge uses the generation boundary as its window edge; the boot window is the boot-epoch grace (a pre-boot-anchored busy inside the grace is KEPT — an OOM restart must not read as idle).

| Leg × level | Observable assertion | Owning layer | Pins | Tier |
|---|---|---|---|---|
| pi × L1 | The adapter's status readback reflects the child's actual phase (busy during a turn incl. compaction-turns; idle only after `agent_settled`-equivalent evidence); no phase renders as not-busy while a turn is in flight | `pkg/agent/pi` (statuses busy truth) | IC-4 | Tier 1 (real child, scripted turns) + Tier 2/3 |
| opencode × L1 | Same against the server's session registry — including the record-vs-alive distinction (`/session` returns DB records that survive death; the adapter's status NEVER conflates them) | `pkg/agent/opencode` | IC-4 (the design-0050 circular-truth class) | Tier 1 + Tier 2/3 |
| pi × L2 | The statusz floor + the authority projection + `session_metadata` + the presence row give the SAME answer for the same session at the same instant (the ONE-vocabulary rule); the floor respects the pending-ask carve-out; the settle gate clears only against authority idle proof; a child death mid-turn produces idle-or-error truth within the boot-epoch convergence bound, never latched busy | `cmd/workspace-agentd/session_tracker.go` + `session_status_vocab.go` + `sessionstate` authority | IC-4 | Tier 1 (the D9-matrix pins, the boot-epoch convergence family) + Tier 2/3 |
| opencode × L2 | Same: the SSE tracker's marks compose with the registry floor under one definition; a server restart's stale marks are reset at the generation boundary (the generation-change busy reset — the old registry's marks are exactly as fictional as the dead process) | same + the generation reset | IC-4 | Tier 1 + Tier 2/3 |
| pi × L3 | The API busy snapshot + session_index match the pod's truth within the window at every sampled point across spawn → busy → settled → restart → restore; the phantom-busy heal clears an absent-session phantom (pre-boot anchor + healthy + authoritative → cleared + idle event) and KEEPS a live resumed turn (the live-turn never-idle guard); a lapsed lease never resurrects through a heartbeat/advisory (the claim-token guard: "the claim lapsed — re-read") | API proxy handlers (busy snapshot, phantom heal) + pkg/board heartbeat/lease rules | IC-4, IC-2 (the gauge class) | Tier 1 (store/handler pins) + Tier 2 (the status-propagation edge matrix, real restarts) + Tier 3 |
| opencode × L3 | Same matrix; the reconnect edge additionally asserts busy truth restored from CURRENT state (→ B6) | same | IC-4 | Tier 1 + Tier 2/3 |

**Existing pins:** `cmd/workspace-agentd/session_status_vocab_test.go` (`TestPin_D9_OneBusyAnswerPerStatusValue`, the P-D9 matrix), the reconcile-heal family (`api/internal/handlers/proxy_reconcile_state_test.go`: `TestReconcileSessionState_HealsAbsentPhantomBusy` / `_BootWindowFreshKept` / `_UnknownAnchorKept` / the no-op arms), `cmd/workspace-agentd/busy_settle_1722_test.go`, the slot-gate lapsed-lease pins (`pkg/board/slot_gate_live_pins_test.go`). **Completing suite:** the status-propagation edge matrix (tsk-torrid-poncho-verifies) — `HarnessStatusPropagationEdges`.

---

### B4 — Long-chain endurance: N sequential agent turns with tool calls (N ≥ 200) reach the final turn — no halt, no stall, no loss, status truth holding across the whole chain

**Statement.** Driving a real session through a scripted task requiring ≥200 agent turns and ≥100 tool calls (file edits, greps, computations — a synthetic codebase task sized to force the depth) reaches the final turn with the task's end-condition met: every turn settles or fails typed (B1/B2 hold at every turn), the turn ledger is COMPLETE (no lost/unaccounted turns), status truth holds at every sampled point (B3 across the whole chain), and a mid-chain no-progress window FAILS the run loudly with a diagnostic dump (state, ledger, last events) — a halt can never pass silently.

**Pinned failure class.** IC-2 (mid-turn stalls), IC-0. Precedent instances: the 2026-12-14 mid-chain halts invisible to every test; the design-0050 starvation chain (progressing turns killed by ambiguous evidence); the #2363 gauge limbo (a wedge invisible to the force path's own evidence).

**Bounds.** N (default 200), tool-call density (default ≥100), per-turn budget, TOTAL wall-time budget, and the no-progress timeout (parameterized; a configurable wall of no ledger-progress mid-chain = FAIL + dump). All budgets are loud-exceed (the run fails on exceed, never truncates quietly).

| Leg × level | Observable assertion | Owning layer | Pins | Tier |
|---|---|---|---|---|
| pi × L1 | A ≥200-turn driven conversation against the real pi child + real LLM completes the end-condition; every turn's settle/failure is typed; the transcript's turn count equals the drive's ledger count | `pkg/agent/pi` adapter endurance (the deliver→settle loop at depth) | IC-2 | Tier 2 (nightly) + Tier 3 (gate); 20-turn mocked smoke variant Tier 1 |
| opencode × L1 | Same against the real opencode server | `pkg/agent/opencode` adapter | IC-2 | Tier 2 + Tier 3; smoke Tier 1 |
| pi × L2 | Across the chain: the authority's seq/event stream is gapless per session (the seq assignment contract), every turn's busy→idle transition lands within the window, the fleet never wedges (the deferred-restart gauge clears within its budget under a genuinely progressing chain), and child recycle/release mid-chain re-attaches without losing the ledger | `cmd/workspace-agentd` supervision + authority + gauge | IC-2, IC-4 | Tier 2 + Tier 3 |
| opencode × L2 | Same; the single-server process survives the whole chain (memory bounded, no event-loop starvation false-fires — the corroborated-watchdog rule) | same | IC-2 | Tier 2 + Tier 3 |
| pi × L3 | The board view across the chain: claim lease renewals ride live progress (observed-active deferrals), every turn-end lands the board fold (the ungated claim-scoped lane) even with no user stream attached, and the session_index's final count converges to `CountMessages` ground truth | pkg/board + API + session_index | IC-2, IC-0 | Tier 2 + Tier 3 |
| opencode × L3 | Same | same | IC-2, IC-0 | Tier 2 + Tier 3 |

**Completing suite:** `HarnessLongchainEndurance` (tsk-glassy-sitar-snorts) — the ≥200-turn suites + the 20-turn mocked smoke; born-red on the injected mid-chain halt.

---

### B5 — Compaction completion: when the context compacts, the compaction COMPLETES — the session continues coherently, history reflects it, no silent truncation

**Statement.** A compaction — requested mid-turn (the worker compacting itself), at the turn boundary (scheduled), or triggered by context pressure — COMPLETES: the session continues (the next turn runs), the post-compaction session references pre-compaction context coherently (a probe turn asserts the task-relevant pre-compaction facts remain retrievable), the compaction is observable as a typed event/history record (`MessageCompaction` / `MESSAGE_TYPE_COMPACTION` with started/completed), and the compaction's call NEVER reports failure for a compaction that actually completed (the platform's budget must be sized to the summarization turn, not to a probe).

**Pinned failure class.** IC-5 (lost compactions). Precedent instances: the 2026-12-11 pi compact call-budget incident (pi's compact COMPLETED 3 seconds after the platform declared it failed at 502 — three call-path budgets sized for probes on a 57s summarization turn); the pre-1346 busy refusal (a worker compacting ITSELF always failed — "retry when the current turn ends" is advice a worker inside the turn cannot act on); the OOM-restart context-fill cycle (the compaction request was the user trying to clear a full context).

**Bounds.** The compaction completion window is sized to the summarization turn (parameterized; the 1373 budgets are the floor), the scheduled disposition fires within one turn boundary, and the completion event lands within the same bound. A compaction that does NOT complete is a typed failure at B1/B2 — never silence.

| Leg × level | Observable assertion | Owning layer | Pins | Tier |
|---|---|---|---|---|
| pi × L1 | The compact verb on a busy session answers `scheduled` (the promise is real — the boundary watcher fires at turn end) and the compaction COMPLETES with the typed `compaction` transcript record; the call budget exceeds the live summarization turn (a completed-but-declared-failed compact is a red assertion); post-compaction probe turn retrieves pre-compaction facts | `pkg/agent/pi` compact arm + budget sizing | IC-5 | Tier 1 (fake child, scripted timing) + Tier 2/3 (real context-fill task past the threshold) |
| opencode × L1 | The summarize route queues server-side and completes at the boundary; the session continues coherently; the compaction event is observable; no silent history truncation (the pre-compaction facts probe) | `pkg/agent/opencode` summarize arm | IC-5 | Tier 1 + Tier 2/3 |
| pi × L2 | The authority projects the compaction as a typed turn (compacting is BUSY under the ONE vocabulary for its whole duration); the compact loop's orchestration (busy → scheduled → boundary fire → completion event) is observed end-to-end; a restart mid-compaction resumes-or-fails TYPED (never a half-compaction silently presented as history) | `cmd/workspace-agentd/sessionstate/compact_loop.go` + the wiring | IC-5, IC-4 | Tier 1 + Tier 2/3 |
| opencode × L2 | Same projection contract | same | IC-5 | Tier 1 + Tier 2/3 |
| pi × L3 | The API history after compaction contains the compaction record AND the task-relevant pre-compaction facts remain retrievable (the cursor-walk read never serves a silently truncated transcript — B8's rule at the compaction edge); the session_index count reflects the compaction's history rewrite | API history + session_index | IC-5 | Tier 2/3 (the real threshold crossing) |
| opencode × L3 | Same | same | IC-5 | Tier 2/3 |

**Completing suite:** `HarnessCompactionCompletion` (tsk-tidal-stallion-sings) — completion + coherent continuation + the probe turn; born-red on an injected compaction-abort.

---

### B6 — Stream integrity: SSE/event delivery survives a forced disconnect — reconnect restores the CURRENT live state, including busy truth

**Statement.** Forcing the stream down mid-turn and reconnecting restores the CURRENT state — busy/settled truth matching the harness's actual state, not a replay of stale events; events missed during the gap are accounted (the fold/replay contract); torn or malformed frames are counted and typed, never silently swallowed; and repeated disconnect/reconnect cycles (5×) hold the contract. A presented cursor the replica cannot honor emits `resync` — the silent empty replay is impossible by construction.

**Pinned failure class.** IC-3 (envelope tears), IC-4 (stale busy after reconnect). Precedent instances: the owner-observed opencode reconnect staleness ("not properly reconnect its sse stream to show busy status" — the session-view resume class); the P0 client-ahead silent-empty replay (a cursor from an id space the replica never wrote served an empty replay); the mid-turn kill surfacing partial results / orphaned tool calls; the eventbus message-integrity class (reconnect replays serving messages out of order).

**Bounds.** Reconnect convergence within one reconnect budget (parameterized); the replay ring's bounds are the design-0069 cap (1024 frames / 16 MiB byte budget, newest always retained); 5× cycles bounded total.

| Leg × level | Observable assertion | Owning layer | Pins | Tier |
|---|---|---|---|---|
| pi × L1 | A torn/undecodable bridge payload is classified: nothing-projectable = dropped + counted; a decode failure of a payload that CLAIMED to be projectable = wire drift, logged + counted, never fatal, never silently swallowed; the adapter's own stream (deliver→settle) resumes after a transport break without duplicating the prompt (the generation-scoped key) | `pkg/agent/pi` bridge + the sessionstate EventParser contract | IC-3 | Tier 1 (corrupt-frame fixtures) + Tier 2/3 |
| opencode × L1 | Same over opencode's SSE vocabulary (`session.updated` envelopes, suffix-tolerant parse, malformed events bucketed + counted — the envelope-shape drift never vanishes from the counters) | `pkg/agent/opencode` parse layer | IC-3 | Tier 1 + Tier 2/3 |
| pi × L2 | The authority's ordered fanout survives a forced subscriber disconnect: re-attach replays in order from the durable seq cursor (no gaps, no re-ordering); the snapshot presented at re-attach is the CURRENT projection (busy truth included); a mid-turn disconnect+re-attach shows busy (the live-turn never-idle guard) | `cmd/workspace-agentd/sessionstate` (fanout + cursor) | IC-3, IC-4 | Tier 1 + Tier 2/3 |
| opencode × L2 | Same | same | IC-3, IC-4 | Tier 1 + Tier 2/3 |
| pi × L3 | The API SSE stream: force-disconnect mid-turn → reconnect delivers CURRENT busy truth (snapshot-first), missed events are folded/`whileAway`-accounted, an unhonored cursor emits `resync` (never a silent empty replay), 5× cycles hold, and the stream's death does not latch busy (the phantom heal + epoch convergence close the loop) | API eventbroker (replay ring, `Events.since`) + proxy handlers | IC-3, IC-4 | Tier 1 (mocked live-stream server) + Tier 2/3 (real turns across real disconnects) |
| opencode × L3 | Same — including the matrix over return shapes (session switch / route change / full reconnect) asserting busy + live streaming after the return | same | IC-3, IC-4 | Tier 1 + Tier 2/3 |

**Existing pins:** the ring/`since`/resync family (`api/internal/services/eventbroker/user_broker_test.go`, `api/internal/services/eventbroker/message_integrity_test.go`, `cmd/workspace-agentd/sessionstate/replay_test.go`, `pkg/abi/abiclient/client_resume_test.go`), the corrupt-frame counting pins, the session-view-resume e2e matrix (stale-authority kill mid-turn → busy + streaming after return, with the false-green guard). **Completing suite:** `HarnessSSEReconnectBusyTruth` (tsk-sacred-corridor-pricks) — forced mid-turn/mid-tool-call/idle disconnect timings × both legs × 5 cycles; born-red on the stale-busy-after-reconnect shape.

---

### B7 — Lifecycle-edge recovery: pod restart mid-turn, harness upgrade mid-session, claim re-drive mid-chain — each edge's documented recovery HOLDS and is observed

**Statement.** Each lifecycle edge has a DOCUMENTED recovery, and the recovery is what happens:

- **Pod restart mid-turn.** pi: the durable `.jsonl` tail is the witness (the interruption produces NO events — the stream's death IS the interruption); the durable-tail classifier detects the interrupted turn and re-drives from the last persisted point (turn auto-resume). opencode: the wire event (finish `unknown`, no `session.error`) triggers the turn-resume supervisor's single re-prompt. BOTH legs: the orphan sweep folds in-flight tool parts as honestly aborted (`harness restart` — the UI renders honestly, the agent's next turn knows the tool died); the authority reseeds at boot (`ReseedReasonBoot`) from the store reader (no store → fail LOUD, never trust stale memory); the boot-epoch grace keeps a genuinely-live resumed turn busy; board-side, a restored session's heartbeat NEVER resurrects a lapsed claim (the claim-token guard answers "the claim lapsed — re-read").
- **Harness upgrade mid-session.** The generation boundary is the edge: the generation change reseeds the authority (`ReseedReasonGenerationChange`), resets the busy registry (the old marks are exactly as fictional as the dead process), folds pre-generation turns as honestly dead, and orders new-generation events AFTER the buffered flush; the reload seam is harness-keyed (opencode: dispose aborts in-flight streams, sessions persist in SQLite; pi: honest no-op `{harness:"pi", disposed:false}` — config re-resolves at need, no blanket child restart cuts in-flight turns for nothing); the delivery core's derived rev is recomputed over the delta that actually lands.
- **Claim re-drive mid-chain.** A re-driven claim re-enters under a FRESH claim token (the claim-token guard); the delivery ladder's keys are generation-scoped (a stale key can never silently swallow a message into a dead queue); a wake attempted under a live attempt-lease never double-drives; a lapsed lease never occupies a slot; the in-flight turn context survives the re-drive or fails typed — the chain's ledger stays complete (B4's rule at the edge).

**Pinned failure class.** IC-2 + IC-4 + IC-0. Precedent instances: #2222 gap 4 (a pi mid-turn pod restart lost the turn forever — user's prompt, no response, no events); the 2026-12-14 pod-restart session-restore resurrection (stories holding 3–4 simultaneous claims incl. dead sessions from the prior pod); the #2363 restart-gauge limbo; the #1342 restart-mid-turn class (orphaned tool parts).

**Bounds.** The re-drive/reseed is observed within the boot-epoch grace + one authority interval; the upgrade boundary completes within the generation-change window; the claim re-drive resolves (minted / refused-loud / re-read) within one drive sweep.

| Leg × level | Observable assertion | Owning layer | Pins | Tier |
|---|---|---|---|---|
| pi × L1 | Kill the child mid-turn → the durable-tail classifier produces the re-drive decision (continue/complete-typed per the tail taxonomy) against the REAL transcript file; no re-drive decision ever depends on in-memory-only state | `pkg/agent/pi/turntail.go` | IC-2 | Tier 1 (real files, scripted kills) + Tier 2/3 |
| opencode × L1 | Kill the server mid-generation → the finish-`unknown`-no-error shape triggers exactly ONE re-prompt; a second occurrence does not loop (the supervisor's bounded re-arm) | `pkg/agent/opencode` turn-resume supervisor | IC-2 | Tier 1 + Tier 2/3 |
| pi × L2 | Pod restart mid-turn: boot reseed from the store, orphan sweep folds in-flight parts (`harness restart`), boot-epoch convergence clears the pre-boot phantom and keeps the live resumed turn, the fleet re-adopts WITHOUT resurrecting pre-restart claims/leases | `cmd/workspace-agentd` boot + `sessionstate` + supervision | IC-2, IC-4 | Tier 1 (restart integration pins) + Tier 2 (real pod restarts in the edge matrix) + Tier 3 |
| opencode × L2 | Same; the generation-change arms (reseed + busy reset + event ordering) verified at the reload boundary | same | IC-2, IC-4 | Tier 1 + Tier 2/3 |
| pi × L3 | The full edge across the cluster: pod recreated against the same PVC → sessions restore → status truth holds (B3's matrix) → claims/leases reconcile WITHOUT resurrection (lapsed leases stay lapsed; live claims keep their tokens) → the board's ledger is unpolluted | controller + API + pkg/board reconcile | IC-2, IC-4 | Tier 1 (store pins) + Tier 2 (real restarts) + Tier 3 |
| opencode × L3 | Same; the upgrade edge additionally asserts sessions persist across the dispose (SQLite records) and every restored session re-attaches on demand | same + the reload seam | IC-2, IC-4 | Tier 1 + Tier 2/3 |

**Completing suite:** the status-propagation edge matrix (tsk-torrid-poncho-verifies) — `HarnessStatusPropagationEdges` parametrized over spawn/restore/restart/re-claim/upgrade × busy/settled/failed; born-red on the ledger-pollution shape.

---

### B8 — History completeness: no silent truncation on any read path

**Statement.** Every history/ledger read is COMPLETE: a cursored store walk reads to the EMPTY page (a big session silently truncated to the first page is impossible — the #987 class: one-shot reads made the delivery oracle falsely prove absence → duplicate re-sends); pagination cursors surface their end explicitly; the snapshot/reseed path never serves a projection shorter than the store's truth without a typed notice; and every consumer that must count (the session_index rebuild, the delivery oracle, the compaction probe) counts over the full walk.

**Pinned failure class.** IC-0/IC-5 adjacent (silent truncation as a loss shape). Precedent instance: the root-cause-3 store-cursor one-page read (big sessions silently truncated; #987's oracle falsely proved absence).

**Bounds.** The walk is bounded (cursor-walk ceiling) — exceeding the bound is LOUD, never silent truncation.

| Leg × level | Observable assertion | Owning layer | Pins | Tier |
|---|---|---|---|---|
| pi × L1 | The transcript read path walks the FULL session file (the FILE surface — never a one-shot RPC page); a multi-thousand-turn transcript reads complete; the read-turn-tail classifier consumes the walked tail | `pkg/agent/pi` transcript/turn-tail reads | IC-5 | Tier 1 (large-file fixtures) |
| opencode × L1 | The history read walks every page to the empty page (bounded); the count oracle never sees a prefix | `pkg/agent/opencode` history reads | IC-5 | Tier 1 |
| pi × L2 | The authority's reseed reads the store cursor to completion; the durable seq cursor never regresses behind the store's truth silently (a shortfall is a typed `ReseedNotice`/error, not a shorter projection) | `cmd/workspace-agentd/sessionstate` (store reader + cursor) | IC-5 | Tier 1 |
| opencode × L2 | Same | same | IC-5 | Tier 1 |
| pi × L3 | The API transcript/history serving walks cursors to the end; the session_index rebuild converges to `CountMessages` ground truth (the #1481/#754 rule) on a large session | API history + session_index | IC-5 | Tier 1 + Tier 2/3 (large real chains from B4) |
| opencode × L3 | Same | same | IC-5 | Tier 1 + Tier 2/3 |

**Existing pins:** the pagination/cursor-walk pins (`api/internal/handlers/proxy_history_pagination_test.go`, `api/internal/handlers/paginate_contract_history_test.go`, the opencode verify-delivery cursor walk `pkg/agent/opencode/verifydelivery_test.go`), the delivery-oracle completeness pins, `CountMessages`-on-the-interface (the #1127 lesson). **Completing suites:** B4's chain supplies the large-session fixture for the L3 arms.

### 2.9 The render seam (L4): the per-behavior arms

The render seam is a SEAM, not a surface: it owns its own translation (the part-shape vocabulary the frontend keys on), it fails in its own way (a backend-invisible rename renders broken UI while every execution seam stays green — the #2318 class), and it recovers in its own way (a reconnect restores the badge from CURRENT truth, not a stale snapshot). Each behavior's render arm:

| Behavior | pi × L4 | opencode × L4 | Pins | Tier |
|---|---|---|---|---|
| **B1** send/settle totality | the sent user message renders EXACTLY ONCE (the redelivery storm's six transcript entries RENDERED = the incident shape; the dedupe lands before render) | same (the loopback's keyed upsert) | the #2319 dup-delivery pins + the render-side part-key pins | Tier 1 |
| **B2** typed-failure fidelity | a failed turn renders the failure marker + verbatim reason; a zero-part turn NEVER renders as a normal completion; partial content renders with the marker; `ErrCodeAborted` renders as aborted, never overwritten | same over opencode's wire shapes | `MessagePart.test.tsx`'s failure-render arms + the zero-part translation pins | Tier 1 |
| **B3** status truth | the busy badge reflects live truth under the two-legged contract (provider lease + the pod's live fold; lease TTL 30s — the ≤35s worst-case heal; a stale channel reads honest-unknown, never stale-true) | same | the `SessionActivityProvider` pin families (`resyncBusy`, `busySnapshot`, `confirmBusy`, `sseStaleness`, the lane-4b matrix) + the e2e resume matrix (#2326/#2334) | Tier 1 (component/e2e) + Tier 2/3 (real turns render across real edges) |
| **B4** long-chain endurance | every settled turn of the chain renders in order (no lost turn visible in the UI — B1/B3's arms at chain depth) | same | follows B1/B3's render pins | Tier 1 |
| **B5** compaction completion | the compaction renders as a typed history record — never a silent gap in the transcript | same | the compaction-record render arm | Tier 1 |
| **B6** stream integrity | reconnect restores the busy/streaming badge from CURRENT truth + live streaming resumes after return (the stale-authority-kill e2e matrix) | same | the session-view resume e2e matrix (#2326/#2334) + `resyncBusy` | Tier 1 + Tier 2/3 (real disconnects) |
| **B7** lifecycle-edge recovery | an orphaned in-flight tool part renders HONESTLY ABORTED (`harness restart` — the UI renders the fold; the agent's next turn knows the tool died) | same | the orphan-sweep render arm | Tier 1 |
| **B8** history completeness | history renders COMPLETE — pagination walks to the empty page in the UI, no silently truncated transcript | same | the pagination render arm | Tier 1 |

**The level's own regression family:** `MessagePart.toolInputMatrix.test.tsx` + `MessagePart.test.tsx` — the tool-input matrix over BOTH generations of the input shape (1.x `filePath` / 2.4.5 `path`), born from #2318: a harness drift that renames a render-facing key renders RED here first, by construction. A harness upgrade that changes a render-facing shape is a B7 upgrade-edge whose L4 arm is THIS matrix.

---

## 3. Ownership map (the one-glance version)

| Behavior | pi leg owner (L1 / L2 / L3) | opencode leg owner (L1 / L2 / L3) |
|---|---|---|
| B1 send/settle totality | `pkg/agent/pi` bridge / agentd admission+ladder / board wake lease | `pkg/agent/opencode` V1+loopback / agentd admission / proxy+usagestream lane |
| B2 typed-failure fidelity | pi translation + turnfailure / authority projection / transcript+board render | opencode translation + turnfailure / authority + vocab / same |
| B3 status truth | pi statuses / tracker+vocab+authority / busy snapshot+phantom heal+leases | opencode registry (record-vs-alive) / tracker+generation reset / same |
| B4 long-chain endurance | pi deliver→settle at depth / supervision+gauge / board folds+index | opencode at depth / single-server endurance / same |
| B5 compaction completion | pi compact arm+budget / compact loop / history+index | opencode summarize / projection / same |
| B6 stream integrity | pi bridge parse / fanout+cursor / eventbroker ring+proxy | opencode SSE parse / same / same |
| B7 lifecycle-edge recovery | turntail / boot+orphan+epoch / controller+board reconcile | turn-resume supervisor / generation arms / same+reload |
| B8 history completeness | transcript file walk / reseed cursor / API cursor walk+index | paged history walk / same / same |

The L4 render arms' owning layer is the frontend (`MessagePart`/`MessageBubble` + `SessionActivityProvider`) — one row per behavior in §2.9.

---

## 4. The 2026-12-14 traceability table

Every incident class maps to ≥1 behavior; every behavior names its class.

| Incident class (2026-12-14 family) | Concrete precedent instance(s) | Pinned by behaviors | Completing suite(s) |
|---|---|---|---|
| **IC-0** — workers dying silently (the meta-class: absence of signal) | the 2026-12-13 pi redelivery storm (six copies, lost acks, re-drives past a blind oracle); the silently-lost board wake; the #987 one-page truncation | B0 (meta), B1, B4 (ledger), B8 | all suites (each asserts totality/ledger) |
| **IC-1** — empty turns | the 2026-12-13 zero-part turns (four completed-empty turns; verbatim 429 only in sidecar logs; empty failure overlays) | B1 (never-completed-empty), B2 (typed+verbatim+partial) | longchain (per-turn), compaction, tier-1 failure-kind matrices |
| **IC-2** — mid-turn stalls | the 2026-12-14 mid-chain halts invisible to tests; design-0050 starvation false-fires; the #2363 gauge limbo; #2222 gap 4 (pi restart lost the turn) | B3 (window + gauge), B4 (no-progress timeout), B7 (each edge's recovery) | longchain, status-propagation edges |
| **IC-3** — envelope tears | torn/malformed frames (silent empty replay; out-of-order replay; orphaned tool parts; partial-stream death) | B2 (partial preservation), B6 (counted+typed frames, fold/replay, resync) | sse-reconnect (timings × legs × cycles) |
| **IC-4** — wedged busy-state | #1573 divergence; D9 three-vocabulary split; the 2026-08-15 phantom-busy era (design 0050); the 2026-12-14 claim resurrection; stale busy after reconnect | B3 (ONE vocabulary, bounded propagation, no latched busy), B6 (busy truth restored on reconnect), B7 (generation reset) | status-propagation, sse-reconnect |
| **IC-5** — lost compactions | the 2026-12-11 compact 502-after-success; the pre-1346 self-compact refusal; silent history truncation (#987) | B5 (completion + coherence + observable events), B8 (no silent truncation) | compaction, longchain (large-session fixture) |

### 4.1 The complete 2026-12-13/14 inventory — all SIXTEEN classes (the owner directive's numbering)

Every class maps to its contract behavior(s), the seam level(s) that own it, the tier that exercises it, and the shipped fix (with its citation) or the open reference:

| # | Class | Concrete instance | Behavior(s) | Level(s) | Tier | Shipped fix / open ref |
|---|---|---|---|---|---|---|
| 1 | Provider-capacity 429s surfaced as empty turns | the 2026-12-13 zero-part turns (`429 No deployments` verbatim only in sidecar logs) | B1, B2 | L1 (classifier+retry), L2 (admission), L4 (never renders completed-empty) | T1 (+T2/3 live) | #2313 (failed-turn surfacing) + #2314 (the bridges' 429 defense) |
| 2 | Mid-turn stalls / hung-busy for hours | busy=true, zero progress; D6 flagged notify-only | B3, B4 | L2 (stall watchdog + the ONE vocabulary), L3 (the gauge), L4 (badge truth) | T2/3 | the stall watchdog (`ReseedReasonStallWake`) in-tree; #2363 (the gauge class); the notify-only escalation remains open (→ class 12) |
| 3 | agentd↔API envelope tears | `incomplete envelope: unexpected EOF` severing the lane mid-turn (delivery loss) | B6 — pinned at the agentd↔API seam, not only the client SSE seam | L2↔L3 wire; L4 (torn-frame render) | T1 | OPEN — #2367 (the class issue; the lane-tear logging fix chartered on a sibling lane, not yet merged); the counted+typed torn-frame rule (B6) is the contract that catches it |
| 4 | in_review lease-wedge on a timer | merged-and-approved stories terminalized while parked in in_review (board_wait refuses from in_review — BY DESIGN; the worker parks on subscribe_board + the orchestrator wake) | B7 (the claim re-drive + lease-liveness arms) | L3 (board leases) | T1 | the orchestrator's 2026-12-14 inventory observation (the charter's own class list; the in_review refusal re-verified live during this story's own 2026-12-16 hand-off); the shipped machinery: design 0073's lease ladder + #2339's lease-liveness; the timer-terminalization class pinned by B7 — open charter for the park ergonomics |
| 5 | Claim-token mismatch + phantom claims | charter token ≠ live claim token; unresolvable sessions | B3 (no phantoms; the claim-token guard: a lapsed claim never resurrects through a heartbeat/advisory) | L3 (board claims/leases) | T1 | #2339 (the claim-token mismatch reap) |
| 6 | Dispatch-vs-done race | a worker minted 2m36s after done settled | B3 (status truth AT CLAIM TIME) | L3 (board drive) | T1 | #2339 (among the slot-gate fixes, the 0.44.47 notes) |
| 7 | Duplicate user-message delivery | one send → six transcript entries, each aborting the in-flight turn | B1 (exactly-once), B7 (redelivery under restart) | L1 (the dedupe key), L2 (keyed admission), L4 (renders once) | T1 | #2319 (dedupe by harness message id at the admit boundary) + #2260 (keyed dedup at the admitter seam — the fix closing issue #2257) |
| 8 | Session-view busy-state loss after click-away/reconnect | stale snapshot, not live truth | B6 (reconnect restores CURRENT busy truth) | L4 (the badge's two-legged truth), L3 (the fold) | T1 | #2326 + #2334 (the session-view resume + round-1 remediation) |
| 9 | Tool-part render degradation on harness drift | opencode 2.4.5 renamed `filePath`→`path` — the write tool rendered WITHOUT its input | B2's render arm + the L4 LEVEL ITSELF (§1.2, §2.9) | **L4 only** (every execution seam green; the UI wrong) | T1 | #2318 (+ worklog 1392 / #2345) — `MessagePart.toolInputMatrix.test.tsx` pins BOTH shape generations |
| 10 | Compaction never completing / silent truncation | the 2026-12-11 502-after-success; the pre-#2248 self-compact refusal (worklog 1346 documents the era); #987 truncation | B5, B8 | L1 (budgets), L2 (projection), L3 (history), L4 (no silent gap) | T1 + T2/3 | #2282 (the compact call budget) + #2248 (the self-compact scheduled boundary) |
| 11 | Secrets-apply cross-uid poisoning | one foreign file starved the whole batch incl. credential rotation | ADJACENT SEAM (config delivery) — covered by #2331's pins; cited here, NOT re-specced | L2 (the config apply path) | T1 | #2331 (per-file fail-soft + quarantine escalation + healthz/CRD surfacing) |
| 12 | Notification gaps | project/epic subscriptions not firing story events; D6 escalation notify-only never waking the manager | ADJACENT PLATFORM — the fan-out fix shipped; the D6-wake gap chartered separately | L3 (board subscriptions) | T1 | #2311 (hierarchical subscription fan-out); the D6-wake gap OPEN (`fix/d6-escalation-manager-wake`) |
| 13 | Five slot-gate findings | oversubscription / restart ledger pollution / pause candidacy / claim-token mismatch (+ lease-liveness) | B3 (no phantoms; slot truth) | L3 (the slot gate) | T1 | #2339 (the slot gate, deployed) — `slot_gate_live_pins_test.go` pins every class |
| 14 | Deferred-restart gauge TOCTOU | busy→idle between observation and partition parked the gauge past every budget | B3, B7 (status truth across pod restart) | L2↔L3 | T1 + T2/3 | #2361 (the gauge fix) + #2363 (the post-fix greens ledger — 3/3 main greens banked) |
| 15 | Symlink fs.protected_symlinks | config links owned by uid-1000 | ADJACENT SEAM — cited, not re-specced | L2 (config delivery) | T1 | #2349/#2348 (+ r2 #2352, the class nets #2353) |
| 16 | Release-train plumbing | npm publish 404 on package creation; GitHub Release 422 after re-tag | ADJACENT CI SEAM — chartered separately | none (CI) | n/a | OPEN — #2368 (the class issue; chartered separately) |

Classes 11/12/15/16 are the ADJACENT seams: this contract does not re-spec them — their fixes carry their own pins and charters — and they appear here because traceability is the acceptance bar: the behavior contract's boundary is the harness seam, and the inventory's honesty requires naming what sits outside that boundary and where its evidence lives.

---

## 5. Contract governance

1. **This document is the vocabulary.** A behavior ID (B0–B8) cited in a suite's name, doc-comment, or failure message means THIS entry; amending a behavior happens here, in a PR, with the affected suites' born-red evidence re-run.
2. **Born-red discipline.** Every new suite demonstrates red on its incident shape: the injected halt (B4), the injected compaction-abort (B5), the stale-busy-after-reconnect shape (B6), the ledger-pollution shape (B7). A suite that has never been red against its class pins nothing.
3. **Real where it matters.** Tier 2/3 suites call against a REAL LLM through a REAL harness session (the real pi child / the real opencode server), because the 2026-12-14 class lived exactly where mocks are honest and reality is not. Tier 1 keeps the same assertions deterministic where determinism is possible (real child + scripted provider, corrupt-frame fixtures, scripted kills).
4. **Budgets are acceptance-critical.** Every tier-2/3 run carries turn/token/wall-time caps with loud exceed-failure and uploads the diagnostic dump on failure (state, ledger, last events). A runaway must fail cheap and diagnosable, never drain the gateway.
5. **A SKIP is never a pass.** The `local/test.sh` credential pattern (`LLM_BASE_URL`/`LLM_API_KEY`/`LLM_MODEL`) with the loud-skip flag governs cred-less lanes everywhere.
6. **Bounds are part of the contract.** A behavior's windows (propagation, settle, compaction completion, no-progress, reconnect) are parameterized constants owned by the suites; changing a bound is a contract amendment (rule 1), not a test tweak.

---

## 6. The test matrix (executable suite per behavior, per tier)

Tier targets are wired by tsk-ivory-musket-generates: `make harness-behavior-tier1` (per-PR CI) · `make harness-behavior-tier2` (nightly) · `make harness-behavior-tier3` (release gate). Local = the same targets on a credentialed pod.

| Behavior | Tier 1 (mocked, per-PR) | Tier 2 (real-LLM nightly) | Tier 3 (real-LLM release gate) |
|---|---|---|---|
| **B1** send/settle totality | `cmd/workspace-agentd/admission_redelivery_2257_test.go` (keyed admission + generation scope, both legs' constructions); `pkg/agent/provider429_test.go` (+ golden) — the identical-request retry + typed exhaustion; the wake attempt-lease pins (`pkg/board`); the usagestream lane pins (`api/internal/app/board_2118_pins_test.go`) | B1 asserted per-turn inside `HarnessLongchainEndurance` (every turn settles-or-typed) | same, in the gate battery |
| **B2** typed-failure fidelity | the zero-part/partial translation matrix (pi + opencode, all failure kinds — born-red); `pkg/session/turnfailure_test.go` (canonical reasons, abort preservation); breaker decision pins; the frontend failure-render pins | failure kinds exercised live inside the chain + compaction suites (a live 429/5xx episode fails typed and the chain continues or ends typed) | same |
| **B3** status truth | `session_status_vocab` P-D9 matrix; boot-epoch convergence family; `busy_settle_1722`; the phantom-heal mutation matrix; slot-gate lapsed-lease pins | **`HarnessStatusPropagationEdges`** (tsk-torrid-poncho-verifies): spawn/restore/restart/re-claim/upgrade × busy/settled/failed, real restarts, bounded windows, no phantom claims | same, gate battery |
| **B4** long-chain endurance | the 20-turn mocked smoke variant of `HarnessLongchainEndurance` (deterministic script, both legs) | **`HarnessLongchainEndurance`** (tsk-glassy-sitar-snorts): ≥200 turns + ≥100 tool calls, ledger completeness, no-progress timeout + dump, wall-time budget | same |
| **B5** compaction completion | compact-arm pins with the fake child (scheduled disposition, budget floor) + the authority projection pins | **`HarnessCompactionCompletion`** (tsk-tidal-stallion-sings): real threshold crossing, completion + coherent continuation + probe turn, observable events | same |
| **B6** stream integrity | the 0069 ring/`since`/resync family + `api/internal/services/eventbroker/message_integrity_test.go`; corrupt-frame fixture pins (pi bridge + opencode parse); the session-view-resume e2e matrix (stale-authority kill) | **`HarnessSSEReconnectBusyTruth`** (tsk-sacred-corridor-pricks): forced disconnect (mid-turn / mid-tool-call / idle) × both legs × 5 cycles, current-state restore, fold accounting | same |
| **B7** lifecycle-edge recovery | `pkg/agent/pi/turntail` taxonomy pins (real files, scripted kills); the opencode turn-resume supervisor pins; the reseed generation-change orphan-sweep pins (`cmd/workspace-agentd/sessionstate/authority_orphan_sweep_test.go` `TestReseedGenerationChange_SweepsRunningToolPartsAborted` and siblings); restart integration pins; `cmd/workspace-agentd/control_socket_parity_gate_test.go` (the harness-parity backstop); `cmd/workspace-agentd/third_harness_proof_test.go` (the embedding proof — the contract survives a new leg) | the edge legs inside **`HarnessStatusPropagationEdges`** (real pod restarts, real re-claims) | same |
| **B8** history completeness | cursor-walk regression pins (store + API); `CountMessages`-ground-truth convergence pins; reseed-cursor shortfall pins | large-session arms fed by B4's chains (index convergence over a ≥200-turn transcript) | same |
| **L4** render arms (§2.9) | the per-behavior render pins: the #2319 dup-delivery + part-key pins (B1); `MessagePart.test.tsx`'s failure-render arms (B2); the `SessionActivityProvider` two-legged-truth matrix (B3); the compaction-record render (B5); the session-view resume e2e matrix #2326/#2334 (B6); the orphan-sweep render (B7); the pagination render (B8); the drift probe `MessagePart.toolInputMatrix.test.tsx` over both input-shape generations (B2/L4) | B6's real-disconnect render arm rides the sse-reconnect suite's client surface; B3's arms render live inside the status-propagation suite's client view | same, gate battery |

**Suite placement:** the real-LLM suites live under `tests/harness/` with one package per suite (each leg parametrized inside), SKIP-flagged on absent `LLM_*` credentials; the mocked per-PR variants and the existing pin families stay in their owning packages (the seams they pin). The tier lanes (tsk-ivory-musket-generates) wire the make targets + the nightly workflow (budget caps, artifact upload) + the pre-tag release gate.

---

## 7. Non-goals

- **No new runtime behavior.** This document pins EXISTING designed behavior and names the suites that prove it over time; where a behavior's pin reveals a live defect, the defect is filed and fixed in its own story (the way B3's family already caught the mint-level attach defect on a green head).
- **No third harness.** The registry + embedding + parity gates make the THIRD harness's compliance mechanical (one entry, one package, the embedding contract); this contract's behaviors apply to it by construction, not by new enumeration.
- **No shape re-pinning.** Fixture matrices, golden wires, and the parity gates already own shapes; this contract owns BEHAVIOR OVER TIME and defers to them for shape.
