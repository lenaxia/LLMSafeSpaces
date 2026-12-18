# The harness-behavior contract — every expected behavior at the abstracted harness interface, enumerated and testable

**Status:** Accepted (2026-12-16, rev 1 — merged as PR #2364) — **REVISED rev 2, same day, per the owner's ARCHITECTURE DIRECTIVE of 2026-12-16 (supersedes any per-leg framing)**: the behaviors are enumerated HARNESS-AGNOSTICALLY — ONE list, interface-level assertions (§2); capability differences are FLAGS (§1.3); the matrix is harness × behavior (§3), not per-harness test files. The executable suites implement it (§6). — **REVISED rev 3 (2026-12-17), per the owner's CORRECTION #2385**: the IC-1 'empty turn' class's mechanism is RENDER-SIDE, not delivery-side — the correction is applied at B1/B2 (the L4 history-preservation arm), §2.9, §4, §4.1 row 1, §5 rule 2, and §6; the delivery-loss hypothesis for that class is WITHDRAWN (the envelope-tear class IC-3 remains distinct); the render-side fix is chartered as tsk-western-tiara-rambles.
**Date:** 2026-12-17 (rev 3)
**Epic:** Harness-behavior contract: real-LLM behavioral tests at the abstracted harness interface (`prj-ethereal-porcupine-endures`)
**Story:** tsk-robust-kelp-endures (this document) · tsk-glassy-sitar-snorts · tsk-tidal-stallion-sings · tsk-sacred-corridor-pricks · tsk-torrid-poncho-verifies · tsk-ivory-musket-generates
**Affects:** `pkg/agent` (Adapter + SeamClient seams), `pkg/session` (contract types), `pkg/abi` (the 5-op wire ABI), `cmd/workspace-agentd` (supervisor + sessionstate authority), `api/internal` (proxy/SSE/eventbroker/board), `pkg/board` (drive/outbox/claims), `frontend/src` (the render seam: `api/messages.ts` `transformHistory` + `pages/ChatPage.tsx`'s live SSE error surface), `local/test.sh` (credential pattern)
**Failure frame:** the 2026-12-14 incident class — workers dying silently (empty turns, mid-turn stalls, envelope tears, wedged busy-state, lost compactions) — with the empty-turn class's mechanism CORRECTED render-side by the owner's #2385 finding (rev 3; §4.1 row 1)

---

## 0. Purpose and method

### 0.1 Why this document exists

The 2026-12-14 incident class was not one bug; it was a **property of the seam**: workers died — produced empty turns, stalled mid-turn, tore wire envelopes, latched busy-state, lost compactions — and **no surface anywhere said so**. Every one of those deaths crossed at least one of the four seam levels below while carrying a shape that unit pins accepted — and the 2026-12-13 render drift proved a FOURTH seam the backend never sees: the opencode 2.4.5 `filePath`→`path` rename rendered a write tool call WITHOUT its input while every backend seam stayed green (#2318). The repo already holds shape-level pins (fixture matrices, golden wires, parity gates); what it held NOTHING of was **behavior over time**: no test called against a real LLM through a real harness session and asserted what must be true *afterwards*.

And the class keeps teaching after the fact: the owner's **#2385 correction (2026-12-16, live) re-pointed the 'empty turns' mechanism to the RENDER SEAM**. The error-bearing assistant messages (provider 429s, model_switch events) were DELIVERED and PERSISTED verbatim on the wire and in stored history — the 'empty turns (0 parts)' were error-bearing messages with zero parts, DROPPED by the frontend history transform (`transformHistory`: `ContractMessage` carries no `error` field; the `.filter(parts.length > 0)` valve drops them; the user/assistant type valve drops `model_switch` unconditionally) — the live SSE surfaced the errors, every history reload erased them. The delivery-loss hypothesis for that class is WITHDRAWN (rev 3); the envelope-tear class (IC-3) remains distinct and keeps its delivery-loss characterization. Rev 3 carries the correction at B1/B2 (the L4 history-preservation arm — the class's OWNING assertion), §2.9, §4, §4.1 row 1, §5 rule 2, §6; the fix is chartered as tsk-western-tiara-rambles.

This document is the missing contract. It enumerates the abstracted harness interface's expected behaviors as numbered, testable statements — **one harness-agnostic list** (the owner's ARCHITECTURE DIRECTIVE of 2026-12-16: ONE set of expected behaviors, run across ALL harnesses; the harness agent interface handles the translation; the guarantee is consistent behavior for all harnesses AT THE INTERFACE) — with, per behavior: the observable assertion, the owning seam layer, the failure class it pins (mapped to the 2026-12-14 incidents, ALL SIXTEEN classes, §4.1), the capability-flag bindings (§1.3), and the test tier that exercises it.

**The charter-coverage note.** The charter's original bar ("≥6 behaviors × 2 harness legs × 3 seam levels") is delivered by this reframing, not abandoned by it: 9 behaviors (B0–B8) × the 2 in-tree harnesses (the §3 matrix) × 4 seam levels (the per-behavior level-ownership tables + §2.9) — the per-leg CELL framing of rev 1 is superseded per the directive, while the coverage stays total and the harness-specific truth survives as declared flags and adapter witnesses, never as per-leg assertions in the framework.

### 0.2 The meta-rule (behavior 0)

> **B0 — Never silence.** Every behavior below is a restatement of one meta-contract: a worker's death is always OBSERVABLE at some seam level, within a bounded window, as a typed fact — never as the absence of a fact. "Silence" (an empty turn, a stuck state, a swallowed frame, a vanished compaction) is itself the failure. This is the #2313 contract (the provider-error-turn-surfacing closure: every Send produces a settle or a typed failure — never silence) restated at behavior level and generalized to the whole seam.

### 0.3 The architecture rule: ONE behavior list, ONE suite, the adapters translate

The owner directive (2026-12-16) is a framing rule, and everything below is shaped by it:

1. **The framework carries minimal to no harness-specific code.** The behaviors B0–B8 are asserted over the ABSTRACT interface (`pkg/agent.Adapter` + `pkg/session` contract types + `pkg/abi` + the agentd/API/board surfaces) — never over a harness's internals. A harness name appears in this contract only as a **declared flag value** (§1.3) or an **adapter witness** (the per-harness translation notes), never as an assertion the framework makes.
2. **The per-harness translation lives in the ADAPTERS** (`pkg/agent/pi`, `pkg/agent/opencode` — their job, not the framework's). The adapters translate the harness's wire into `pkg/session`'s contract; the ONE turn-failure classifier, the ONE busy vocabulary, the delivery ladder, the authority's projection are all harness-agnostic code the adapters FEED, not re-implement.
3. **Capability differences are FLAGS.** Every harness-specific assertion becomes a capability flag (§1.3). Flag off = the behavior arm is skipped AND the capability is DOCUMENTED as absent (in the registry, in the suite's typed skip output) — never silently untested. Flag on = the arm is exercised; where the witness SHAPE differs (not the capability), the flag binds the witness the suite reads.
4. **The behavior suite is ONE implementation parameterized by a harness handle.** The handle is the registered harness id (the ONE registry, `pkg/agent/harness_registry.go`); the suite drives spawn/send/settle/restore/compact through the interface; the harness handle selects the adapter and reads its flag declarations. A new harness complies by implementing the interface + declaring its flags — zero framework changes (mechanically enforced by `cmd/workspace-agentd/control_socket_parity_gate_test.go` and `cmd/workspace-agentd/third_harness_proof_test.go`).

### 0.4 How to read a behavior entry

Each behavior (B1–B8) carries:

- **Statement** — the single testable sentence, harness-agnostic.
- **Interface-level assertion** — what a test asserts against the interface's truth surfaces, phrased so the SAME assertion runs for every harness (the ONE implementation's assertion).
- **Pinned failure class** — the 2026-12-14 incident class (§4's IC-x ids) and the concrete precedent instance(s) in this repo's history.
- **Bounds** — every window a behavior promises is bounded and parameterized; a behavior without a bound is not testable and does not belong in this contract.
- **Seam-level ownership** — the harness-agnostic table: for each level (L1–L3 execution, L4 render in §2.9), the code that must make the behavior hold there and the tier that exercises it. The levels are the SAME for every harness — that is the point of the abstraction.
- **Adapter translation witnesses** — the per-harness honest witness for the behavior's evidence (the adapter's job); each difference is a declared flag binding in §1.3's registry.
- **Capability flags** — which §1.3 entries the behavior reads; the default is UNIVERSAL (no flag needed).

Assertions are expressed against **truth surfaces**, never internals — the #1127 lesson stated once here: production adapters are wrapped, and seam assertions fail silently through wrappers, so the assertion lives on the interface at the level that owns it.

### 0.5 The test tiers

Defined by tsk-ivory-musket-generates (the tier lanes); restated here because every behavior cites them:

| Tier | Name | Where it runs | Credentials | What it is for |
|---|---|---|---|---|
| **Tier 1** | mocked, per-PR | CI on every PR; `make harness-behavior-tier1` | none (deterministic mocks/fakes) | Shape + logic + state-machine behavior, reproducible and cheap; the regression wall |
| **Tier 2** | real-LLM nightly | `.github/workflows/harness-behavior-nightly.yml`; `make harness-behavior-tier2` | `LLM_BASE_URL`/`LLM_API_KEY`/`LLM_MODEL` (the `local/test.sh` credential pattern) | The behaviors that only a REAL LLM + REAL harness session can exercise: long chains, compaction, reconnect under live streams — budget-capped (turns/tokens/wall-time) with loud exceed-failure and diagnostic-dump artifacts |
| **Tier 3** | real-LLM pre-release gate | the release workflow, BEFORE any tag-consuming step; `make harness-behavior-tier3` | same pattern | The full battery gates every release train; the 2026-12-14 class must fail the train pre-publish, not surface post-release |
| local | any tier, ad hoc | any credentialed pod (this workspace) | same pattern | The pod runs all tiers via the same make targets; cred-less lanes SKIP loudly — a SKIP is never a pass |

Every tier-2/tier-3 suite carries the SKIP flag for cred-less lanes (`test.sh` pattern): absent credentials produce a **loud, typed skip** — never a silent green. The SAME loud-skip semantics govern flag-off arms (§1.3): a skipped arm names its flag.

---

## 1. The interface under contract

### 1.1 The harness handle and the adapters' translation inventory

The harness vocabulary is the ONE registry (`pkg/agent/harness_registry.go` — the single declarative source every consumer derives from; a third harness adds one entry and its package, nothing else). The interface under contract is the framework's surface: `pkg/agent.Adapter` (sessions, messaging, history, `Capabilities()`), `pkg/agent.SeamClient` (the pod-side MCP tools' harness-keyed seam), `pkg/session` contract types (Message/Event/SendOpts/TurnFailure), `pkg/abi` (the 5-op wire ABI), and the agentd/API/board surfaces of §1.2. The two in-tree harnesses are ADAPTERS of that interface — the table below is their translation inventory (the witnesses they feed the framework), not a framework split:

| Harness | Runtime shape (the adapter's supervision burden) | Delivery shape (the adapter's translation) | Settle witness (what the adapter reads) | Compaction translation |
|---|---|---|---|---|
| **pi** (`pkg/agent/pi`) | one child process per live session (`pi --mode rpc`), supervised; transcript is the durable `.jsonl` witness | prompt write → subscribe → settle; queued input persists at the NEXT turn boundary | `agent_settled` is the ONLY idle transition (`agent_end` is not completion — retries resume) | synchronous summarization RPC (the response arrives only after the summarization LLM turn); busy sessions answer `scheduled` (the boundary watcher fires at the turn's end) |
| **opencode** (`pkg/agent/opencode`) | ONE multi-session server process; sessions are records (they survive the process) | V1 synchronous POST (`/session/:id/message` returns the finished message); the V2 queue route is DEAD on the 1.18.x floor (#755, CLOSED SEV1 — and #1959's root cause) | the synchronous response / `session.updated` SSE stream | the summarize route queues server-side and completes at the turn boundary (the promise keeps itself) |

The guarantee the directive demands: **consistent behavior for all harnesses AT THE INTERFACE**. The legs differ deliberately in HOW they satisfy it — those differences are exactly the §1.3 registry's entries, and NOTHING else. The contract holds the SAME behaviors against both.

### 1.2 The four seam levels

| Level | Name | What runs there | The truth surfaces a test asserts against |
|---|---|---|---|
| **L1** | adapter in-process | the harness's adapter (`pkg/agent/<harness>`) driven in-process against the real harness process; `pkg/agent.SeamClient`; `pkg/session` contract types (Message/Event/SendOpts/TurnFailure); `pkg/agent/provider429.go` (the ONE classifier + policy + retry loop) | adapter return values and typed errors (`session.Message` with its Error/`ErrCode*` markers, `ErrSeamUnsupported`, `UnresolvedModelError`); `CountMessages`; the transcript-hygiene repair output |
| **L2** | agentd supervisor | `cmd/workspace-agentd`: child-process/server supervision (spawn/restore/release fleet), the pod-local session-state authority (`cmd/workspace-agentd/sessionstate` — seq assignment, reseeded projection, stamped snapshot + ordered fanout, durable seq cursor, the authenticated ABI surface), the statusz tracker + the ONE busy vocabulary (`session_status_vocab.go`), the delivery ladder/outbox + keyed admission, boot/restart machinery, the control socket (+ the parity gate) | the ABI surface (`Events(StreamFrame)`, `GetSnapshot(SessionSnapshot)` incl. `BusyComponents`, `Deliver(DeliveryAck)`, `GetDeliveryStatus(DeliveryStatus)`, `Act(ActionResult)`); statusz + `statuses` busy truth; `ReseedNotice` (boot / generation-change / stall-wake); the control socket's method ledger |
| **L3** | cluster workspace | the API server (proxy handlers, the SSE fold + eventbroker replay ring — design 0069/0072, the busy snapshot, the session_index + phantom-busy heal), the controller (pod lifecycle, PVC persistence, the Workspace CRD conditions), the board (drive, outbox/wake ladder, claim leases, slot gate) | REST reads (`GET session`, history, statuses); the SSE stream (frames + `whileAway` folds + `resync`); the busy snapshot; session_index reconciliation output; board claim/lease rows + `board_health` conditions |
| **L4** | render seam | the FRONTEND's translation of the API surfaces into UI: `frontend/src/components/chat/MessagePart.tsx` + `MessageBubble.tsx` (the transcript part renderer — a tool part's input keys are read HERE, not where the wire put them), the history read-path transform (`frontend/src/api/messages.ts` `transformHistory` — the reload-time valve between the API's stored history and the rendered transcript; the #2385 empty-turn class's drop site), the session-view busy/streaming truth (`frontend/src/providers/SessionActivityProvider.tsx` — the two-legged busy badge: provider lease + the pod's live fold, PR #2247 lane 4b), the history/compaction/turn render | rendered component output (vitest pins: `MessagePart.toolInputMatrix.test.tsx`, `MessagePart.test.tsx`, `SessionActivityProvider.*.test.tsx`, the `transformHistory` preservation pins — chartered: tsk-western-tiara-rambles) + the session-view e2e matrices (#2326/#2334). The level's REASON TO EXIST: a wire-shape rename the backend never notices — opencode 2.4.5 renamed the write tool's input key `filePath`→`path` and every L1–L3 seam stayed green while the UI rendered the tool call without its input (#2318, the 2026-12-13 incident). A render-seam failure is INVISIBLE to all three execution levels |

A behavior holds when it holds at EVERY level its ownership table covers — including L4 where the behavior renders (§2.9 enumerates the per-behavior render arms). A level may not observe everything for a given harness (opencode has no per-session child to witness; pi has no server-side queue to witness) — the behavior's translation-witness note states the harness's honest witness, never a fiction; an unreadable witness degrades conservatively before any busy classification is consulted (the ONE-vocabulary rule, B3).

### 1.3 The capability-flag vocabulary

The directive's mechanism: **capability differences are FLAGS that turn features on/off per harness**. This section defines the vocabulary every suite and this contract read.

**What a flag is.** A flag is a named value the harness DECLARES — a witness binding (how the harness satisfies an interface assertion) or an on/off capability (whether an arm exists at all). Flags are declared at the harness's registration point: the ONE registry's entry (`HarnessSpec`, `pkg/agent/harness_registry.go` — the vocabulary home the registry already centralizes) extended with the declaration the suites read; the field's landing is part of the suite-lane wiring (tsk-ivory-musket-generates), not a runtime change this document makes. Flags are STRINGS, namespaced by domain (`witness.*`, `resume.*`, `process.*`, `compaction.*`, `delivery.*`, `render.*`, `control_socket.*`).

**Semantics.**

- **UNIVERSAL is the default.** The behaviors B0–B8 are interface-level; every harness satisfies every behavior. A flag exists ONLY where the harness genuinely lacks an arm (an on/off capability — OFF means the arm is skipped, loudly) or satisfies it through a different honest witness (a binding — the suite reads the declared witness, never a harness guess).
- **Flag OFF = skipped AND documented absent.** A suite reaching a flag-off arm emits a loud typed skip NAMING the flag, and the capability's absence is recorded in the registry table below (with its citation). Never silently untested; never a fake arm.
- **Flag ON/bound = exercised as declared.** The suite drives the interface; the adapter delivers the arm; the declared witness is what the assertion reads.
- **A difference not in the registry is a defect.** A suite encountering an assertion it can only express harness-specifically WITHOUT a registry entry files the gap; the entry lands here by PR (governance rule 7). The registry is exhaustive by construction — that is how "the framework carries minimal to no harness-specific code" stays true.
- **Relation to `pkg/session.Capability`.** The session-level advertisement (`CapSteer`/`CapQueue`/`CapRewind`/`CapFork`/`CapStash`/`CapDiff`/`CapReasoning` — `pkg/session/session.go`, what adapters' `Capabilities()` return and clients render/hide) is a DIFFERENT axis: it says what a session OFFERS; the flags say how a harness SATISFIES this contract. A flag may reference a session capability (e.g. the queue-capability divergence between the two adapters below is real and observable) but the vocabularies stay separate.

**The registry** (the exhaustive difference set for the two in-tree harnesses; every entry's witness/absence verified in-tree):

| Flag | What it gates | pi | opencode | Absence/shape documentation |
|---|---|---|---|---|
| `witness.settle` | the settle evidence B1/B3's arms read (the ONLY idle-transition proof) | `agent_settled` async event (the transcript tail as durable witness) | the V1 synchronous response / `session.updated` SSE | both present — a binding, not an absence |
| `witness.transcript_tail` | the durable turn evidence a restart re-drives from (B7) | the durable `.jsonl` transcript tail | the server's SQLite session records (they survive the process) | both present — a binding |
| `resume.evidence` | the mid-turn interruption classifier (B7) | `jsonl_tail` (the durable-tail classifier, `pkg/agent/pi/turntail.go`) | `wire_unknown` (the finish-`unknown`-no-error shape → the single re-prompt) | both present — a binding |
| `process.model` | the endurance arms (B4): what survives the chain | `child_per_session` (recycle/release re-attach is the bounded edge) | `multi_session_server` (single-process endurance: memory bounded, no event-loop starvation false-fires) | both present — a binding |
| `compaction.scheduling` | how a busy-session compact behaves (B5) | `scheduled_at_boundary` (the boundary watcher answers `scheduled`; the promise is real) | `server_side_queue` (the summarize route queues server-side; the promise keeps itself) | both present — a binding |
| `delivery.async_queue` | the `SendAsync` arm (B1's dead-route-never-silently-used assertion) | n/a (pi delivers through the bridge's admission path) | **OFF** — the V2 queue route is DEAD on the 1.18.x floor; every call 404s | #755 (the CLOSED SEV1; #1959's root cause) — SendAsync's remaining-caller ledger is the enforcement; the arm is skipped and the absence cited |
| `render.tool_input_keys` | the L4 tool-part input shape (§2.9; B2's render arm) | pi's tool-part shapes (no rename on record) | `path` (2.4.5+), `filePath` (1.x) — BOTH generations pinned | #2318 — `MessagePart.toolInputMatrix.test.tsx` pins BOTH; a drift reddens L4 first |
| `control_socket.vitals` | the control socket's `vitals` method (L2 parity) | **OFF** — "pi is multi-child: no single child vitals; busy evidence is the aggregator's" | on | the parity gate's LEDGERED absence (`cmd/workspace-agentd/control_socket_parity_gate_test.go`:80) |
| `control_socket.harness_status` | the control socket's `harness_status` method (L2 parity) | on | **OFF** — "opencode's statusz derivation is the inline HTTP+SSE path — no driver aggregator" | the parity gate's LEDGERED absence (`cmd/workspace-agentd/control_socket_parity_gate_test.go`:87) |
| session-capability advertisement (reference) | what `Capabilities()` returns to clients (the OTHER axis) | steer + queue + reasoning | queue + reasoning (+ diff when the differ is wired; steer supported upstream but not exposed; rewind/fork/stash not implemented upstream) | in-code, `pkg/agent/pi/adapter.go:774` / `pkg/agent/opencode/adapter.go:1530` — cited as the divergence EXAMPLE, not a contract flag |

**The third-harness rule.** A new harness complies with this contract by: registering its vocabulary entry (one registry line) + implementing the interface + declaring its flags in this registry + embedding the delivery core (`pkg/agentd/delivery`, design 0075 §6 story 5 — the third-harness proof drives the embedding contract end-to-end) — zero framework changes. The parity gate keeps the control socket's method set gated across harnesses (a method added tomorrow is gated tomorrow; a deliberate absence must be LEDGERED with a reason — today exactly the two rows above); `third_harness_proof_test` proves the behaviors hold over the embedding. This document's behaviors are the property-level twin of those structural gates.

### 1.4 Cross-cutting contract: the embedding obligation

Kept from rev 1 verbatim in spirit: a third harness complies by implementing the SAME behaviors over its own translation — the turn-failure rule is ONE classifier applied where each adapter translates its wire into `pkg/session`'s contract, the delivery core is EMBEDDED not re-implemented, and the control socket's method set is parity-gated across harnesses. §1.3's registry + §3's matrix are the operational form of that obligation.

---

## 2. The behaviors

Incident-class ids (§4 has the full traceability): **IC-1** empty turns · **IC-2** mid-turn stalls · **IC-3** envelope tears · **IC-4** wedged busy-state · **IC-5** lost compactions · **IC-0** the meta-class (silence).

---

### B1 — Send/settle totality: every Send produces a settle or a typed failure — never silence

**Statement.** For every harness implementing the interface, every `Send` (synchronous or async-enqueued) either **settles** — the assistant's completed response exists and is projectable — or **fails TYPED**, with the failure class enumerated below. There is no third outcome: no send returns-and-is-never-heard-from-again, no turn ends without a settle witness or a typed failure marker, and no in-flight send outlives its caller's budget in silence.

**Interface-level assertion.** Driving the interface's send path for harness H, at every level that owes the truth: (a) the outcome resolves to settled-or-typed — zero unmarked turns; (b) a redelivery of the same logical message (same dedupe key, stable across ladder attempts and terminus re-arms, generation-scoped) is a NO-OP — exactly one transcript user entry; (c) every admission attempt is ledgered admitted/retried/failed-typed — no unknown-forever rows; (d) a failed platform forward is never acked terminal; (e) the async-queue arm (where declared ON) never silently rides a dead route.

**Pinned failure class.** IC-0 (silence) + IC-1. Precedent instances: the 2026-12-13 pi redelivery storm (one send, SIX transcript user entries — the settle-wait outlived the admission budget, the ack was lost while the bytes were already in the child's stdin, and the blind oracle re-drove past it); the 2026-12-13 zero-part turns (four completed-empty assistant turns recorded with clean stop reasons while the sidecar carried the verbatim 429 — lease-quiet, burned attempts, empty failure overlays, none diagnosable from the session surface). **Mechanism corrected by the owner's #2385 finding (rev 3):** those turns were DELIVERED and PERSISTED verbatim — error-bearing messages with zero parts — and the session surface stayed blind because its HISTORY VIEW dropped them at the render seam (`transformHistory`); not a delivery loss (the delivery-loss hypothesis WITHDRAWN — IC-3 keeps its own delivery-loss class; the class's owning assertion is now B2's L4 history-preservation arm).

**Bounds.** The settle window is the harness's delivery budget (the admission + settle budget the bridge enforces; the synchronous-response window where the witness is synchronous). Failure classes are CLOSED-ENUM at L1 (the adapters translate their wires into this ONE set): `provider_error` (verbatim reason), `aborted` (user-abort — never overwritten by the zero-part repair), partial-stream (`PartialTurnReason` with content preserved), response-lost (the written-but-unacknowledged class — the dedupe key is KEPT for exactly this class so at-least-once delivery survives), `seam_unsupported` (a verb the harness never had — typed, loud, worded with the harness name), provider-429-exhausted (bounded: 5 attempts by default, env `LLMSAFESPACES_PROVIDER429MAXATTEMPTS`; the failed turn carries the LAST verbatim provider error first + attempts-made). A retry re-issues the IDENTICAL request (same text, same model, same dedupe key, same in-flight turn context — no charter re-entry, no new platform-level delivery).

**Seam-level ownership.**

| Level | Owning layer | The arm the level owes | Tier |
|---|---|---|---|
| L1 | the harness adapter (`pkg/agent/<harness>`) + `pkg/session` translation | `Send` returns a non-empty projectable `session.Message` or a typed error from the closed set; a sent prompt that is acknowledged-then-lost resolves ADMITTED with the dedupe key retained (a re-drive no-ops at the bridge); a provider rejection surfaces as a failed-with-reason turn, never a completed-empty one | Tier 1 (real harness process, scripted provider) + Tier 2/3 (live provider in the chain suites) |
| L2 | `cmd/workspace-agentd` admission watch + the ladder/outbox terminus | under redelivery, EXACTLY ONE transcript entry per logical message (keyed, generation-scoped admission — a crashed queue cannot silently swallow a re-drive); every attempt ledgered; a supervisor restart mid-delivery re-drives ONCE under the generation-scoped key, never duplicates | Tier 1 (the 2257-class repro suite) + Tier 2/3 (ladder under live turns) |
| L3 | `pkg/board` wake worker + API proxy + session_index + the usagestream lane | the platform's transcript/session_index reflects every sent message exactly once; a board wake's POST is attempted exactly-once-per-lease (the cross-replica attempt lease; a crashed holder's lease lapses with TTL and the retry re-drives); a failed forward is NEVER acked terminal; the busy-gated usagestream consumer's fold lands the turn-end even with no user SSE consumer attached (the claim-scoped ungated lane) — a board-only workspace loses no turn-end | Tier 1 (store-level lease pins) + Tier 2/3 |
| L4 | the frontend render (§2.9) | the sent user message renders EXACTLY ONCE | Tier 1 |

**Adapter translation witnesses.** pi: the deliver→settle gate over `agent_settled`; the `piResponseLostError` class (written-but-unacknowledged; the bridge keeps the dedupe key). opencode: the V1 synchronous response verbatim; SendAsync's remaining-caller ledger holds (the `delivery.async_queue` OFF arm — the dead V2 route is never silently used; #755, with #1959 its root cause).

**Existing pins that carry parts of this today:** `cmd/workspace-agentd/admission_redelivery_2257_test.go` (the keyed-admission matrix), `pkg/agent/provider429_test.go` + `provider429_golden_test.go` (the classifier + the never-empty-turn rule across failure kinds), the wake attempt-lease pin (`api/internal/app/board_subscription_matcher_test.go` `TestBoardWakeWorker_AttemptLeaseSerializesReplicas`), the usagestream claim-scoped lane pins (`api/internal/app/board_2118_pins_test.go`). **The suites that complete it:** the long-chain suite (B4) asserts totality ACROSS a whole chain; the compaction and reconnect suites re-assert it under their edges.

---

### B2 — Typed-failure fidelity: every failure is diagnosable — verbatim reason, zero-part repair, partial preservation

**Statement.** When a turn fails under any harness, the transcript surface carries a FAILED-WITH-REASON turn: an assistant message with no parts is a failed turn (`ErrCodeProviderError`), the reason is the observed provider error VERBATIM when one exists (the gateway's own words are the diagnosis) and the canonical zero-part/partial reason when not, a mid-stream break preserves the partial content PLUS the structured marker, and a user abort (`ErrCodeAborted`) is never overwritten by any repair. No failure kind renders as a silent empty turn — at any level, execution or render. The RENDER side is where this contract's class actually failed (owner #2385, rev 3): an error-bearing message with zero parts (the wire's honest failed-turn shape — `pkg/session.Message.Error` rides the message and is deliberately NOT a PartType) and the `model_switch` event are DELIVERED and PERSISTED verbatim; the history transform must PRESERVE both, and the history error bubble must match the live SSE error surface — what the live stream showed must survive a reload.

**Interface-level assertion.** For harness H, every failure kind in the L1 closed-enum matrix yields, at every level: the failed-with-reason turn (verbatim-or-canonical reason), partial content + marker on mid-stream break, abort preserved through every repair, whitespace-only verbatim degrading to the canonical reason (never an empty reason string) — and zero arms in the matrix render a completed-empty turn at L1 or a normal-looking completion at L4; and (the #2385 render arm) a history reload preserves every error-bearing message (zero parts + verbatim error) and every `model_switch` event the live SSE surface showed — the history error bubble matches the live error bubble.

**Pinned failure class.** IC-1 (empty turns — the class's OWNING behavior post-#2385), IC-3 (envelope tears — the torn stream's partial preservation arm; distinct, delivery-side). Precedent instance: the 2026-12-13 incident (four zero-part turns, clean stop reasons, verbatim `429 "No deployments available"` visible only in sidecar logs). **Mechanism (corrected by owner #2385, rev 3):** the four turns were delivered and persisted verbatim as error-bearing zero-part messages — the loss was the RENDER seam's history transform dropping them (`frontend/src/api/messages.ts` `transformHistory`: `ContractMessage` carries no `error` field, `.filter((m) => m.parts.length > 0)` drops the zero-part error bearers, the `type === "user" || type === "assistant"` valve drops `model_switch` unconditionally) while the live SSE path (`frontend/src/pages/ChatPage.tsx`'s contract-ERROR event bubble) surfaced them. The delivery-loss hypothesis is WITHDRAWN; the render-side fix is chartered as tsk-western-tiara-rambles (the owner's proposed fix verbatim: `ContractMessage` gains the `error` field; the transform preserves error-bearing messages + `model_switch`; the history error bubble matches the live SSE error surface).

**Bounds.** The repair is applied at transcript-translation time (where the harness's wire becomes `pkg/session.Message`), so the bound is immediate — no window; the assertion is that the COMPLETED turn state can never be the unmarked-empty shape.

**Seam-level ownership.**

| Level | Owning layer | The arm the level owes | Tier |
|---|---|---|---|
| L1 | the harness adapter translation + `pkg/session/turnfailure.go` | the full failure-kind matrix (429 capacity, 429 free-limit, 5xx, mid-stream break) yields the typed failure at the interface; zero arms render completed-empty | Tier 1 (golden failure-kind matrix — born-red) + Tier 2/3 |
| L2 | `cmd/workspace-agentd/sessionstate` + `session_status_vocab.go` + the stall watchdog | the authority's projection carries the typed failure (the event stream + snapshot show failed-with-reason, not busy-then-nothing); `error` classifies as PRE-idle (the mark survives until idle evidence lands — the conservative posture); the settle gate clears ONLY against authority idle proof; the stall watchdog's wake (`ReseedReasonStallWake`) on a turn whose promotion never landed produces a LOUD escalation (stalled-entries/wake-failure alerts), never a quiet reseed-into-silence | Tier 1 + Tier 2/3 |
| L3 | API transcript handlers + board failure evidence | the API transcript render of a failed turn shows the failure; the board failure overlay is never EMPTY (the 2026-12-13 shape — a story failed with an empty overlay is a contract violation) | Tier 1 + Tier 2/3 |
| L4 | the frontend render (§2.9) — the class's OWNING level per #2385 | the failure marker + verbatim reason render; a zero-part turn NEVER renders as a normal completion; abort renders as aborted; and the history transform PRESERVES error-bearing messages (zero parts + verbatim error) + `model_switch` events — a history reload shows the SAME failure the live SSE showed (the history error bubble matches the live error bubble) | Tier 1 |

**Adapter translation witnesses.** pi: the translation arm over pi's wire (`session.error` markers; `piResponseLostError` rides the response-lost class). opencode: the same matrix over opencode's wire (`session.error` markers, the finish-`unknown` stream-death shape). Both feed the SAME ONE classifier — the matrix is written once, per-harness arms exercise it over each wire.

**Existing pins:** `pkg/agent/pi/turnfailure_pins_test.go` + `pkg/agent/opencode/turnfailure_pins_test.go` (the zero-part/partial matrix over all failure kinds — born-red), `pkg/session/turnfailure_test.go` (the canonical-reason + abort-preservation contract), the breaker decision pins, the `TestGoldenFixtureMatrix_ToolInputAlwaysRides` input-integrity family. **Completing suite:** B4's chain (failures inside a long chain are individually typed AND the chain continues or ends typed); the L4 history-preservation pins are tsk-western-tiara-rambles's deliverable — born-red on the #2385 shape (a history reload of the persisted 429-turn re-erases the failure on current `transformHistory`).

---

### B3 — Status truth: busy/state transitions propagate to the platform truth within a bounded window — across spawn, restore, restart, reconnect

**Statement.** The platform's session-status view matches the harness's ACTUAL state at every sampled point of a session's life, within a bounded propagation window per transition, across every lifecycle edge (spawn, restore, restart, reconnect). One busy definition per input plane: a raw status value means live turn activity iff the harness has NOT declared the turn ended — only `idle` declares a turn ended (`busy`/`retry`/`error`/`compacting` are all in-flight); every surface that classifies a raw value reads the ONE table; a value the table does not know is never busy evidence; an UNREADABLE witness degrades conservatively (never idle-by-default) before the table is consulted.

**Interface-level assertion.** For harness H, at every sampled point across spawn → busy → settled → restart → restore → reconnect: the API busy snapshot + session_index + the pod's statusz/authority/presence surfaces give the SAME answer for the same session at the same instant (the ONE-vocabulary rule), within the bounded window; a harness process death mid-turn produces idle-or-error truth within the boot-epoch convergence bound, never latched busy; a lapsed claim never resurrects through a heartbeat/advisory (the claim-token guard answers "the claim lapsed — re-read"); the record-vs-alive distinction (where the harness's store outlives its process) is never conflated into busy.

**Pinned failure class.** IC-4 (wedged busy-state). Precedent instances: the #1573 tracker/projection divergence; D9 (three vocabularies, opposite answers for one session); the 2026-08-15 phantom-busy class (design 0050 — orphaned busy flags surviving process death forever, the perpetually-busy workaround era); the #2363 deferred-restart gauge TOCTOU (busy→idle between observation and partition parked the gauge past every budget); the 2026-12-14 pod-restart claim resurrection (a lapsed lease extended by a blind heartbeat).

**Bounds.** Propagation window: parameterized per edge, default ≤ one authority/statusz interval + the settle gate's bound; the harness-upgrade edge uses the generation boundary as its window edge; the boot window is the boot-epoch grace (a pre-boot-anchored busy inside the grace is KEPT — an OOM restart must not read as idle).

**Seam-level ownership.**

| Level | Owning layer | The arm the level owes | Tier |
|---|---|---|---|
| L1 | the harness adapter (statuses busy truth) | the adapter's status readback reflects the harness process's actual phase (busy during a turn incl. compaction-turns; idle only against the declared settle witness); the record-vs-alive distinction is never conflated | Tier 1 (real harness process, scripted turns) + Tier 2/3 |
| L2 | `cmd/workspace-agentd` (`session_tracker.go` + `session_status_vocab.go` + the authority) | the statusz floor + the authority projection + `session_metadata` + the presence row give the SAME answer at the same instant; the floor respects the pending-ask carve-out; the settle gate clears only against authority idle proof; a process death mid-turn converges within the boot-epoch bound; the generation boundary resets stale marks (the old registry's marks are exactly as fictional as the dead process) | Tier 1 (the D9-matrix pins, the boot-epoch convergence family) + Tier 2/3 |
| L3 | API proxy handlers (busy snapshot, phantom heal) + `pkg/board` heartbeat/lease rules | the API busy snapshot + session_index match the pod's truth within the window; the phantom-busy heal clears an absent-session phantom (pre-boot anchor + healthy + authoritative → cleared + idle event) and KEEPS a live resumed turn (the live-turn never-idle guard); a lapsed lease never resurrects | Tier 1 (store/handler pins) + Tier 2 (the status-propagation edge matrix, real restarts) + Tier 3 |
| L4 | the frontend render (§2.9) | the busy badge reflects live truth under the two-legged contract (provider lease + the pod's live fold; lease TTL 30s — the ≤35s worst-case heal; a stale channel reads honest-unknown, never stale-true) | Tier 1 (component/e2e) + Tier 2/3 (real turns render across real edges) |

**Adapter translation witnesses.** pi: statuses busy truth over the child (the aggregator's evidence — no per-child `vitals`, the `control_socket.vitals` OFF arm). opencode: the SSE tracker's marks compose with the registry floor under one definition; `/session` returns DB records that survive death and are NEVER busy evidence by themselves.

**Existing pins:** `cmd/workspace-agentd/session_status_vocab_test.go` (`TestPin_D9_OneBusyAnswerPerStatusValue`, the P-D9 matrix), the reconcile-heal family (`api/internal/handlers/proxy_reconcile_state_test.go`: `TestReconcileSessionState_HealsAbsentPhantomBusy` / `_BootWindowFreshKept` / `_UnknownAnchorKept` / the no-op arms), `cmd/workspace-agentd/busy_settle_1722_test.go`, the slot-gate lapsed-lease pins (`pkg/board/slot_gate_live_pins_test.go`). **Completing suite:** the status-propagation edge matrix (tsk-torrid-poncho-verifies) — `HarnessStatusPropagationEdges`.

---

### B4 — Long-chain endurance: N sequential agent turns with tool calls (N ≥ 200) reach the final turn — no halt, no stall, no loss, status truth holding across the whole chain

**Statement.** Driving a real session through a scripted task requiring ≥200 agent turns and ≥100 tool calls (file edits, greps, computations — a synthetic codebase task sized to force the depth) reaches the final turn with the task's end-condition met: every turn settles or fails typed (B1/B2 hold at every turn), the turn ledger is COMPLETE (no lost/unaccounted turns), status truth holds at every sampled point (B3 across the whole chain), and a mid-chain no-progress window FAILS the run loudly with a diagnostic dump (state, ledger, last events) — a halt can never pass silently.

**Interface-level assertion.** For harness H: the ≥200-turn chain driven through the interface completes the end-condition; the transcript's turn count equals the drive's ledger count; every turn's busy→idle transition lands within B3's window; the seq/event stream is gapless per session (the authority's seq contract); the board view converges (claim lease renewals ride live progress — observed-active deferrals; every turn-end lands the board fold even with no user stream attached; the session_index's final count converges to `CountMessages` ground truth); a no-progress wall fails loudly with the dump.

**Pinned failure class.** IC-2 (mid-turn stalls), IC-0. Precedent instances: the 2026-12-14 mid-chain halts invisible to every test; the design-0050 starvation chain (progressing turns killed by ambiguous evidence); the #2363 gauge limbo (a wedge invisible to the force path's own evidence).

**Bounds.** N (default 200), tool-call density (default ≥100), per-turn budget, TOTAL wall-time budget, and the no-progress timeout (parameterized; a configurable wall of no ledger-progress mid-chain = FAIL + dump). All budgets are loud-exceed (the run fails on exceed, never truncates quietly).

**Seam-level ownership.**

| Level | Owning layer | The arm the level owes | Tier |
|---|---|---|---|
| L1 | the harness adapter's deliver→settle loop at depth | the chain completes at the interface; every turn typed; the transcript count equals the ledger | Tier 2 (nightly) + Tier 3 (gate); 20-turn mocked smoke variant Tier 1 |
| L2 | `cmd/workspace-agentd` supervision + authority + the deferred-restart gauge | seq gaplessness; the fleet never wedges (the gauge clears within its budget under a genuinely progressing chain); the `process.model`-declared survival arm holds (pi: child recycle/release mid-chain re-attaches without losing the ledger; opencode: the single-server process survives the whole chain — memory bounded, no event-loop starvation false-fires, the corroborated-watchdog rule) | Tier 2 + Tier 3 |
| L3 | `pkg/board` + API + session_index | lease renewals ride live progress; turn-end folds land (the ungated claim-scoped lane); the index converges to `CountMessages` | Tier 2 + Tier 3 |
| L4 | the frontend render (§2.9) | every settled turn of the chain renders in order (no lost turn visible in the UI) | Tier 1 |

**Adapter translation witnesses.** pi: the child recycle/release mid-chain arm (the `process.model` binding's bounded edge). opencode: the single-server endurance arm (the same binding's other face).

**Completing suite:** `HarnessLongchainEndurance` (tsk-glassy-sitar-snorts) — the ≥200-turn suites + the 20-turn mocked smoke; ONE implementation, both harnesses driven by the handle; born-red on the injected mid-chain halt.

---

### B5 — Compaction completion: when the context compacts, the compaction COMPLETES — the session continues coherently, history reflects it, no silent truncation

**Statement.** A compaction — requested mid-turn (the worker compacting itself), at the turn boundary (scheduled), or triggered by context pressure — COMPLETES: the session continues (the next turn runs), the post-compaction session references pre-compaction context coherently (a probe turn asserts the task-relevant pre-compaction facts remain retrievable), the compaction is observable as a typed event/history record (`MessageCompaction` / `MESSAGE_TYPE_COMPACTION` with started/completed), and the compaction's call NEVER reports failure for a compaction that actually completed (the platform's budget must be sized to the summarization turn, not to a probe).

**Interface-level assertion.** For harness H: the compact verb on a busy session answers its declared `compaction.scheduling` disposition (the promise is real — the boundary/queue fires) and the compaction COMPLETES with the typed transcript record; the call budget exceeds the live summarization turn (a completed-but-declared-failed compact is a red assertion); the authority projects the compaction as a typed turn (compacting is BUSY under the ONE vocabulary for its whole duration) and the orchestration (busy → scheduled → boundary fire → completion event) is observed end-to-end; a restart mid-compaction resumes-or-fails TYPED (never a half-compaction silently presented as history); the API history after compaction contains the record AND the task-relevant pre-compaction facts remain retrievable (the cursor-walk read never serves a silently truncated transcript — B8's rule at the compaction edge); the session_index count reflects the history rewrite.

**Pinned failure class.** IC-5 (lost compactions). Precedent instances: the 2026-12-11 pi compact call-budget incident (pi's compact COMPLETED 3 seconds after the platform declared it failed at 502 — three call-path budgets sized for probes on a 57s summarization turn); the pre-1346 busy refusal (a worker compacting ITSELF always failed — "retry when the current turn ends" is advice a worker inside the turn cannot act on); the OOM-restart context-fill cycle (the compaction request was the user trying to clear a full context).

**Bounds.** The compaction completion window is sized to the summarization turn (parameterized; the 1373 budgets are the floor), the scheduled disposition fires within one turn boundary, and the completion event lands within the same bound. A compaction that does NOT complete is a typed failure at B1/B2 — never silence.

**Seam-level ownership.**

| Level | Owning layer | The arm the level owes | Tier |
|---|---|---|---|
| L1 | the harness adapter's compact arm + budget sizing | the declared disposition answers real; the compaction completes with the typed record; budgets exceed the live summarization turn; the probe turn retrieves pre-compaction facts | Tier 1 (fake harness process, scripted timing) + Tier 2/3 (real context-fill task past the threshold) |
| L2 | `cmd/workspace-agentd/sessionstate` (`compact_loop.go` + the wiring) | the typed-turn projection; the end-to-end orchestration; the restart-mid-compaction typed resume/fail | Tier 1 + Tier 2/3 |
| L3 | API history + session_index | the record in history; the facts retrievable; the index reflects the rewrite | Tier 2/3 (the real threshold crossing) |
| L4 | the frontend render (§2.9) | the compaction renders as a typed history record — never a silent gap in the transcript | Tier 1 |

**Adapter translation witnesses.** pi: `scheduled_at_boundary` (the boundary watcher; the compact call budget sized to the summarization turn). opencode: `server_side_queue` (the promise keeps itself at the boundary).

**Completing suite:** `HarnessCompactionCompletion` (tsk-tidal-stallion-sings) — completion + coherent continuation + the probe turn; ONE implementation over the handle; born-red on an injected compaction-abort.

---

### B6 — Stream integrity: SSE/event delivery survives a forced disconnect — reconnect restores the CURRENT live state, including busy truth

**Statement.** Forcing the stream down mid-turn and reconnecting restores the CURRENT state — busy/settled truth matching the harness's actual state, not a replay of stale events; events missed during the gap are accounted (the fold/replay contract); torn or malformed frames are counted and typed, never silently swallowed; and repeated disconnect/reconnect cycles (5×) hold the contract. A presented cursor the replica cannot honor emits `resync` — the silent empty replay is impossible by construction.

**Interface-level assertion.** For harness H, at every level that carries a stream: a torn/undecodable payload is classified (nothing-projectable = dropped + counted; a decode failure of a payload that CLAIMED to be projectable = wire drift, logged + counted, never fatal, never silently swallowed); the adapter's own stream resumes after a transport break without duplicating the prompt (the generation-scoped key); the authority's ordered fanout survives a forced subscriber disconnect (re-attach replays in order from the durable seq cursor — no gaps, no re-ordering; the re-attach snapshot is the CURRENT projection, busy truth included; a mid-turn disconnect+re-attach shows busy — the live-turn never-idle guard); the API SSE stream force-disconnected mid-turn and reconnected delivers CURRENT busy truth (snapshot-first), missed events are folded/`whileAway`-accounted, an unhonored cursor emits `resync` (never a silent empty replay), 5× cycles hold, and the stream's death does not latch busy (the phantom heal + epoch convergence close the loop).

**Pinned failure class.** IC-3 (envelope tears), IC-4 (stale busy after reconnect). Precedent instances: the owner-observed opencode reconnect staleness ("not properly reconnect its sse stream to show busy status" — the session-view resume class); the P0 client-ahead silent-empty replay (a cursor from an id space the replica never wrote served an empty replay); the mid-turn kill surfacing partial results / orphaned tool calls; the eventbus message-integrity class (reconnect replays serving messages out of order).

**Bounds.** Reconnect convergence within one reconnect budget (parameterized); the replay ring's bounds are the design-0069 cap (1024 frames / 16 MiB byte budget, newest always retained); 5× cycles bounded total.

**Seam-level ownership.**

| Level | Owning layer | The arm the level owes | Tier |
|---|---|---|---|
| L1 | the harness adapter's parse layer (+ `pkg/session`'s EventParser contract) | the corrupt-frame classification + counting; the no-duplicate resume | Tier 1 (corrupt-frame fixtures) + Tier 2/3 |
| L2 | `cmd/workspace-agentd/sessionstate` (fanout + cursor) | ordered replay from the durable cursor; current-projection re-attach; the never-idle guard mid-turn | Tier 1 + Tier 2/3 |
| L3 | API eventbroker (replay ring, `Events.since`) + proxy handlers | snapshot-first reconnect; fold accounting; `resync` on unhonored cursors; 5× cycles; no busy latch on stream death | Tier 1 (mocked live-stream server) + Tier 2/3 (real turns across real disconnects) |
| L4 | the frontend render (§2.9) | reconnect restores the busy/streaming badge from CURRENT truth + live streaming resumes after return | Tier 1 + Tier 2/3 (real disconnects) |

**Adapter translation witnesses.** pi: the bridge payload parse (suffix-tolerant decode of pi's envelope vocabulary) + the deliver→settle transport-break resume. opencode: the SSE vocabulary parse (`session.updated` envelopes, suffix-tolerant parse, malformed events bucketed + counted — envelope-shape drift never vanishes from the counters). NOTE: the agentd↔API envelope-tear class (class 3, §4.1) is pinned HERE — at the L2↔L3 wire, not only the client SSE seam.

**Existing pins:** the ring/`since`/resync family (`api/internal/services/eventbroker/user_broker_test.go`, `api/internal/services/eventbroker/message_integrity_test.go`, `cmd/workspace-agentd/sessionstate/replay_test.go`, `pkg/abi/abiclient/client_resume_test.go`), the corrupt-frame counting pins, the session-view-resume e2e matrix (stale-authority kill mid-turn → busy + streaming after return, with the false-green guard). **Completing suite:** `HarnessSSEReconnectBusyTruth` (tsk-sacred-corridor-pricks) — forced mid-turn/mid-tool-call/idle disconnect timings × both harnesses × 5 cycles; born-red on the stale-busy-after-reconnect shape.

---

### B7 — Lifecycle-edge recovery: pod restart mid-turn, harness upgrade mid-session, claim re-drive mid-chain — each edge's documented recovery HOLDS and is observed

**Statement.** Each lifecycle edge has a DOCUMENTED recovery, and the recovery is what happens:

- **Pod restart mid-turn.** The harness's declared `resume.evidence` classifies the interruption and re-drives from the last persisted point (turn auto-resume) — pi: the durable `.jsonl` tail is the witness (the interruption produces NO events — the stream's death IS the interruption; the tail classifier produces the continue/complete-typed decision, never depending on in-memory-only state); opencode: the wire event (finish `unknown`, no `session.error`) triggers the turn-resume supervisor's single re-prompt (a second occurrence does not loop — the bounded re-arm). BOTH harnesses: the orphan sweep folds in-flight tool parts as honestly aborted (`harness restart` — the UI renders honestly, the agent's next turn knows the tool died); the authority reseeds at boot (`ReseedReasonBoot`) from the store reader (no store → fail LOUD, never trust stale memory); the boot-epoch grace keeps a genuinely-live resumed turn busy; board-side, a restored session's heartbeat NEVER resurrects a lapsed claim (the claim-token guard answers "the claim lapsed — re-read").
- **Harness upgrade mid-session.** The generation boundary is the edge: the generation change reseeds the authority (`ReseedReasonGenerationChange`), resets the busy registry (the old marks are exactly as fictional as the dead process), folds pre-generation turns as honestly dead, and orders new-generation events AFTER the buffered flush; the reload seam is harness-keyed (opencode: dispose aborts in-flight streams, sessions persist in SQLite; pi: honest no-op `{harness:"pi", disposed:false}` — config re-resolves at need, no blanket child restart cuts in-flight turns for nothing); the delivery core's derived rev is recomputed over the delta that actually lands.
- **Claim re-drive mid-chain.** A re-driven claim re-enters under a FRESH claim token (the claim-token guard); the delivery ladder's keys are generation-scoped (a stale key can never silently swallow a message into a dead queue); a wake attempted under a live attempt-lease never double-drives; a lapsed lease never occupies a slot; the in-flight turn context survives the re-drive or fails typed — the chain's ledger stays complete (B4's rule at the edge).

**Interface-level assertion.** For harness H at each edge: the recovery is OBSERVED at the declared witness (restart: the re-drive decision from the `resume.evidence` classifier; upgrade: the generation-change arms; re-drive: the fresh-token re-entry), the authority's reseed/orphan/epoch arms hold, and the cluster reconcile restores sessions + status truth (B3's matrix) WITHOUT resurrecting pre-restart claims/leases — lapsed leases stay lapsed; live claims keep their tokens; the board's ledger is unpolluted.

**Pinned failure class.** IC-2 + IC-4 + IC-0. Precedent instances: #2222 gap 4 (a pi mid-turn pod restart lost the turn forever — user's prompt, no response, no events); the 2026-12-14 pod-restart session-restore resurrection (stories holding 3–4 simultaneous claims incl. dead sessions from the prior pod); the #2363 restart-gauge limbo; the #1342 restart-mid-turn class (orphaned tool parts).

**Bounds.** The re-drive/reseed is observed within the boot-epoch grace + one authority interval; the upgrade boundary completes within the generation-change window; the claim re-drive resolves (minted / refused-loud / re-read) within one drive sweep.

**Seam-level ownership.**

| Level | Owning layer | The arm the level owes | Tier |
|---|---|---|---|
| L1 | the harness adapter's resume evidence (`pkg/agent/pi/turntail.go` / `pkg/agent/opencode`'s turn-resume supervisor) | the interruption classifier produces the re-drive decision against REAL durable evidence; no decision depends on in-memory-only state; no unbounded loop | Tier 1 (real files/wire shapes, scripted kills) + Tier 2/3 |
| L2 | `cmd/workspace-agentd` boot + `sessionstate` + supervision | boot reseed from the store; orphan sweep folds in-flight parts (`harness restart`); boot-epoch convergence clears the pre-boot phantom and keeps the live resumed turn; the generation-change arms (reseed + busy reset + event ordering) verified at the reload boundary; the fleet re-adopts WITHOUT resurrecting pre-restart claims/leases | Tier 1 (restart integration pins) + Tier 2 (real pod restarts in the edge matrix) + Tier 3 |
| L3 | controller + API + `pkg/board` reconcile | the full edge across the cluster: pod recreated against the same PVC → sessions restore → status truth holds (B3) → claims/leases reconcile WITHOUT resurrection → the ledger is unpolluted | Tier 1 (store pins) + Tier 2 (real restarts) + Tier 3 |
| L4 | the frontend render (§2.9) | an orphaned in-flight tool part renders HONESTLY ABORTED | Tier 1 |

**Adapter translation witnesses.** pi: `resume.evidence=jsonl_tail` + the `witness.transcript_tail=.jsonl` binding (the tail taxonomy over the REAL transcript file). opencode: `resume.evidence=wire_unknown` + the SQLite-records binding (sessions persist across the dispose; every restored session re-attaches on demand).

**Completing suite:** the status-propagation edge matrix (tsk-torrid-poncho-verifies) — `HarnessStatusPropagationEdges` parametrized over spawn/restore/restart/re-claim/upgrade × busy/settled/failed; ONE implementation over the handle; born-red on the ledger-pollution shape.

---

### B8 — History completeness: no silent truncation on any read path

**Statement.** Every history/ledger read is COMPLETE: a cursored store walk reads to the EMPTY page (a big session silently truncated to the first page is impossible — the #987 class: one-shot reads made the delivery oracle falsely prove absence → duplicate re-sends); pagination cursors surface their end explicitly; the snapshot/reseed path never serves a projection shorter than the store's truth without a typed notice; and every consumer that must count (the session_index rebuild, the delivery oracle, the compaction probe) counts over the full walk.

**Interface-level assertion.** For harness H: the transcript/history read path walks the FULL store (the durable surface — never a one-shot page); the authority's reseed reads the store cursor to completion (a shortfall is a typed `ReseedNotice`/error, not a shorter projection; the durable seq cursor never regresses silently); the API serving walks cursors to the end; the session_index rebuild converges to `CountMessages` ground truth (the #1481/#754 rule) on a large session; the walk is bounded and exceeding the bound is LOUD.

**Pinned failure class.** IC-0/IC-5 adjacent (silent truncation as a loss shape). Precedent instance: the root-cause-3 store-cursor one-page read (big sessions silently truncated; #987's oracle falsely proved absence).

**Bounds.** The walk is bounded (cursor-walk ceiling) — exceeding the bound is LOUD, never silent truncation.

**Seam-level ownership.**

| Level | Owning layer | The arm the level owes | Tier |
|---|---|---|---|
| L1 | the harness adapter's history/transcript reads | the FULL-walk read over the declared durable surface; the count oracle never sees a prefix | Tier 1 (large-file/paged fixtures) |
| L2 | `cmd/workspace-agentd/sessionstate` (store reader + cursor) | the reseed walk to completion; the typed shortfall | Tier 1 |
| L3 | API history + session_index | the cursor walk to the end; the `CountMessages` convergence on a large session | Tier 1 + Tier 2/3 (large real chains from B4) |
| L4 | the frontend render (§2.9) | history renders COMPLETE — pagination walks to the empty page in the UI | Tier 1 |

**Adapter translation witnesses.** pi: the FILE surface (the durable `.jsonl` — never a one-shot RPC page; the read-turn-tail classifier consumes the walked tail). opencode: the paged history walk to the empty page (the `verifydelivery` cursor walk).

**Existing pins:** the pagination/cursor-walk pins (`api/internal/handlers/proxy_history_pagination_test.go`, `api/internal/handlers/paginate_contract_history_test.go`, the opencode verify-delivery cursor walk `pkg/agent/opencode/verifydelivery_test.go`), the delivery-oracle completeness pins, `CountMessages`-on-the-interface (the #1127 lesson). **Completing suites:** B4's chain supplies the large-session fixture for the L3 arms.

### 2.9 The render seam (L4): the per-behavior arms

The render seam is a SEAM, not a surface: it owns its own translation (the part-shape vocabulary the frontend keys on), it fails in its own way (a backend-invisible rename renders broken UI while every execution seam stays green — the #2318 class), and it recovers in its own way (a reconnect restores the badge from CURRENT truth, not a stale snapshot). The arms are harness-agnostic assertions; the per-harness SHAPE is the `render.tool_input_keys` flag's binding (§1.3):

| Behavior | The interface-level render arm (every harness) | Shape/flag notes | Pins | Tier |
|---|---|---|---|---|
| **B1** send/settle totality | the sent user message renders EXACTLY ONCE (the redelivery storm's six transcript entries RENDERED = the incident shape; the dedupe lands before render) | the render-side part-key pins | the #2319 dup-delivery pins + the render-side part-key pins | Tier 1 |
| **B2** typed-failure fidelity | a failed turn renders the failure marker + verbatim reason; a zero-part turn NEVER renders as a normal completion; partial content renders with the marker; `ErrCodeAborted` renders as aborted, never overwritten; and the history transform PRESERVES error-bearing messages (zero parts + verbatim error) + `model_switch` events — the history error bubble matches the live SSE error surface (the #2385 correction: this preservation arm is class 1's OWNING assertion; `transformHistory` dropped both — no `error` field on `ContractMessage`, the `parts.length > 0` valve, the unconditional type valve) | the tool-part input shape is the `render.tool_input_keys` binding | `MessagePart.test.tsx`'s failure-render arms + the zero-part translation pins + the history-preservation pins over `transformHistory` (chartered: tsk-western-tiara-rambles, born-red on the #2385 reload-drop shape) | Tier 1 |
| **B3** status truth | the busy badge reflects live truth under the two-legged contract (provider lease + the pod's live fold; lease TTL 30s — the ≤35s worst-case heal; a stale channel reads honest-unknown, never stale-true) | harness-agnostic (the badge reads the API's fold, not the harness) | the `SessionActivityProvider` pin families (`resyncBusy`, `busySnapshot`, `confirmBusy`, `sseStaleness`, the lane-4b matrix) + the e2e resume matrix (#2326/#2334) | Tier 1 (component/e2e) + Tier 2/3 (real turns render across real edges) |
| **B4** long-chain endurance | every settled turn of the chain renders in order (no lost turn visible in the UI — B1/B3's arms at chain depth) | follows B1/B3's render pins | follows B1/B3's render pins | Tier 1 |
| **B5** compaction completion | the compaction renders as a typed history record — never a silent gap in the transcript | harness-agnostic | the compaction-record render arm | Tier 1 |
| **B6** stream integrity | reconnect restores the busy/streaming badge from CURRENT truth + live streaming resumes after return (the stale-authority-kill e2e matrix) | harness-agnostic | the session-view resume e2e matrix (#2326/#2334) + `resyncBusy` | Tier 1 + Tier 2/3 (real disconnects) |
| **B7** lifecycle-edge recovery | an orphaned in-flight tool part renders HONESTLY ABORTED (`harness restart` — the UI renders the fold; the agent's next turn knows the tool died) | harness-agnostic | the orphan-sweep render arm | Tier 1 |
| **B8** history completeness | history renders COMPLETE — pagination walks to the empty page in the UI, no silently truncated transcript | harness-agnostic | the pagination render arm | Tier 1 |

**The level's own regression family:** `MessagePart.toolInputMatrix.test.tsx` + `MessagePart.test.tsx` — the tool-input matrix over BOTH generations of the input shape (1.x `filePath` / 2.4.5 `path`), born from #2318: a harness drift that renames a render-facing key renders RED here first, by construction. A harness upgrade that changes a render-facing shape is a B7 upgrade-edge whose L4 arm is THIS matrix.

---

## 3. The harness × behavior matrix

The directive's matrix: **harness × behavior, not per-harness test files**. Rows are the behaviors; columns are the harnesses (the two in-tree legs + the third-harness compliance column). Each cell reads: **UNIVERSAL** (the behavior holds with no harness-specific arm — the framework's assertion suffices) or the flag bindings (§1.3) the harness declares. A cell NEVER names a harness-specific test file — the suites are ONE implementation per behavior (§6); the adapters' translation pins live in the adapters' packages (the adapters' job).

| Behavior | pi | opencode | a third harness H |
|---|---|---|---|
| **B0** never-silence (meta) | UNIVERSAL | UNIVERSAL | UNIVERSAL — the meta-rule admits no flags |
| **B1** send/settle totality | UNIVERSAL; `witness.settle=agent_settled`; `process.model=child_per_session`; `delivery.async_queue` n/a | UNIVERSAL; `witness.settle=sync_response`; `process.model=multi_session_server`; `delivery.async_queue=OFF` (documented absent, #755; #1959 its root cause) | UNIVERSAL; H declares its bindings |
| **B2** typed-failure fidelity | UNIVERSAL (the ONE classifier fed by pi's wire) | UNIVERSAL (the SAME classifier fed by opencode's wire) | UNIVERSAL — H's translation feeds the same classifier |
| **B3** status truth | UNIVERSAL; `control_socket.vitals=OFF` (ledgered) | UNIVERSAL; `control_socket.harness_status=OFF` (ledgered) | UNIVERSAL; H's ledgered absences must carry reasons |
| **B4** long-chain endurance | UNIVERSAL; the recycle/release re-attach arm (`process.model`) | UNIVERSAL; the single-server endurance arm (`process.model`) | UNIVERSAL; H declares `process.model` |
| **B5** compaction completion | UNIVERSAL; `compaction.scheduling=scheduled_at_boundary` | UNIVERSAL; `compaction.scheduling=server_side_queue` | UNIVERSAL; H declares its disposition |
| **B6** stream integrity | UNIVERSAL | UNIVERSAL | UNIVERSAL — stream integrity admits no harness-specific arms |
| **B7** lifecycle-edge recovery | UNIVERSAL; `resume.evidence=jsonl_tail`; `witness.transcript_tail=.jsonl` | UNIVERSAL; `resume.evidence=wire_unknown`; `witness.transcript_tail=SQLite records` | UNIVERSAL; H declares both |
| **B8** history completeness | UNIVERSAL | UNIVERSAL | UNIVERSAL |
| **L4** render arms (§2.9) | UNIVERSAL; `render.tool_input_keys` n/a on record | UNIVERSAL; `render.tool_input_keys=path` (2.4.5+; `filePath` 1.x — both pinned, #2318) | UNIVERSAL; H declares its render shape |

**Reading the matrix:** every behavior holds for every harness (the guarantee); the flags are the ONLY per-harness vocabulary; a harness's compliance audit = its column's bindings + the §1.3 registry (exhaustive by construction). The rev-1 charter-coverage note applies: 9 behaviors × 2 in-tree harnesses here, × 4 seam levels in §2's ownership tables and §2.9.

---

## 4. The 2026-12-14 traceability table

Every incident class maps to ≥1 behavior; every behavior names its class.

| Incident class (2026-12-14 family) | Concrete precedent instance(s) | Pinned by behaviors | Completing suite(s) |
|---|---|---|---|
| **IC-0** — workers dying silently (the meta-class: absence of signal) | the 2026-12-13 pi redelivery storm (six copies, lost acks, re-drives past a blind oracle); the silently-lost board wake; the #987 one-page truncation | B0 (meta), B1, B4 (ledger), B8 | all suites (each asserts totality/ledger) |
| **IC-1** — empty turns | the 2026-12-13 zero-part turns (four completed-empty turns; verbatim 429 only in sidecar logs; empty failure overlays). **Mechanism corrected by #2385 (rev 3):** delivered + persisted verbatim as error-bearing zero-part messages; the render seam's history transform dropped them — NOT a delivery loss | B1 (never-completed-empty), B2 (typed+verbatim+partial; the L4 history-preservation arm is the class's OWNING assertion post-#2385) | longchain (per-turn), compaction, tier-1 failure-kind matrices + the history-preservation render pins (tsk-western-tiara-rambles) |
| **IC-2** — mid-turn stalls | the 2026-12-14 mid-chain halts invisible to tests; design-0050 starvation false-fires; the #2363 gauge limbo; #2222 gap 4 (pi restart lost the turn) | B3 (window + gauge), B4 (no-progress timeout), B7 (each edge's recovery) | longchain, status-propagation edges |
| **IC-3** — envelope tears | torn/malformed frames (silent empty replay; out-of-order replay; orphaned tool parts; partial-stream death) | B2 (partial preservation), B6 (counted+typed frames, fold/replay, resync) | sse-reconnect (timings × harnesses × cycles) |
| **IC-4** — wedged busy-state | #1573 divergence; D9 three-vocabulary split; the 2026-08-15 phantom-busy era (design 0050); the 2026-12-14 claim resurrection; stale busy after reconnect | B3 (ONE vocabulary, bounded propagation, no latched busy), B6 (busy truth restored on reconnect), B7 (generation reset) | status-propagation, sse-reconnect |
| **IC-5** — lost compactions | the 2026-12-11 compact 502-after-success; the pre-1346 self-compact refusal; silent history truncation (#987) | B5 (completion + coherence + observable events), B8 (no silent truncation) | compaction, longchain (large-session fixture) |

### 4.1 The complete 2026-12-13/14 inventory — all SIXTEEN classes (the owner directive's numbering)

Every class maps to its contract behavior(s), the seam level(s) that own it, the tier that exercises it, and the shipped fix (with its citation) or the open reference. Citation state re-verified against origin/main at rev-2 time (2026-12-16): #2366/#2365/#2373 have since MERGED — rows 3/12/16 re-pointed accordingly. Rev 3 (2026-12-17): row 1's mechanism re-pointed RENDER-SIDE by the owner's #2385 correction (the delivery-loss hypothesis withdrawn; the fix chartered as tsk-western-tiara-rambles).

| # | Class | Concrete instance | Behavior(s) | Level(s) | Tier | Shipped fix / open ref |
|---|---|---|---|---|---|---|
| 1 | Provider-capacity 429s surfaced as empty turns — **mechanism CORRECTED by owner #2385 (rev 3): RENDER-SIDE, not delivery-side** | the 2026-12-13 zero-part turns (`429 No deployments` verbatim only in sidecar logs) — the turns were DELIVERED and PERSISTED verbatim as error-bearing messages (zero parts + `pkg/session.Message.Error`, which rides the message and is deliberately NOT a PartType); the frontend `transformHistory` dropped them (`frontend/src/api/messages.ts`: no `error` field on `ContractMessage`, the `.filter(parts.length > 0)` valve; `model_switch` dropped by the user/assistant type valve unconditionally); the live SSE surfaced the errors, history reloads erased them. The delivery-loss hypothesis is WITHDRAWN; IC-3 remains distinct | B1, B2 (the L4 history-preservation arm is the class's OWNING assertion) | **L4 OWNS** (the `transformHistory` preservation + the live/history error-bubble parity), L1 (classifier+retry), L2 (admission) | T1 (+T2/3 live) | #2313 (failed-turn surfacing) + #2314 (the bridges' 429 defense); the pi retry-loop's upstream filing: earendil-works/pi#13219 (PR #2359, merged); the render-side fix CHARTERED: tsk-western-tiara-rambles (#2385 — `ContractMessage` gains the `error` field; the transform preserves error-bearing messages + `model_switch`; the history error bubble matches the live SSE error surface) |
| 2 | Mid-turn stalls / hung-busy for hours | busy=true, zero progress; D6 flagged notify-only | B3, B4 | L2 (stall watchdog + the ONE vocabulary), L3 (the gauge), L4 (badge truth) | T2/3 | the stall watchdog (`ReseedReasonStallWake`) in-tree; #2363 (the gauge class) + #2361 (the gauge fix); the notify-only escalation closed by #2365 (→ class 12) |
| 3 | agentd↔API envelope tears | `incomplete envelope: unexpected EOF` severing the lane mid-turn (delivery loss) | B6 — pinned at the agentd↔API seam, not only the client SSE seam | L2↔L3 wire; L4 (torn-frame render) | T1 | the logging gap CLOSED — #2366 (the owning pod logs its own lane tears at ERROR + the correlated tear/re-establishment pair, merged 2026-12-16, closing the gap issue #2367 described); #2367 stays OPEN as the class anchor for the tear-prevention/recovery arm — B6's counted+typed torn-frame rule is the contract that catches any instance |
| 4 | in_review lease-wedge on a timer | merged-and-approved stories terminalized while parked in in_review (board_wait refuses from in_review — BY DESIGN; the worker parks on subscribe_board + the orchestrator wake) | B7 (the claim re-drive + lease-liveness arms) | L3 (board leases) | T1 | the orchestrator's 2026-12-14 inventory observation (the charter's own class list; the in_review refusal re-verified live during this story's own 2026-12-16 hand-off); the shipped machinery: design 0073's lease ladder + #2339's lease-liveness; the timer-terminalization class pinned by B7 — open charter for the park ergonomics |
| 5 | Claim-token mismatch + phantom claims | charter token ≠ live claim token; unresolvable sessions | B3 (no phantoms; the claim-token guard: a lapsed claim never resurrects through a heartbeat/advisory) | L3 (board claims/leases) | T1 | #2339 (the claim-token mismatch reap) |
| 6 | Dispatch-vs-done race | a worker minted 2m36s after done settled | B3 (status truth AT CLAIM TIME) | L3 (board drive) | T1 | #2339 (among the slot-gate fixes, the 0.44.47 notes) |
| 7 | Duplicate user-message delivery | one send → six transcript entries, each aborting the in-flight turn | B1 (exactly-once), B7 (redelivery under restart) | L1 (the dedupe key), L2 (keyed admission), L4 (renders once) | T1 | #2319 (dedupe by harness message id at the admit boundary) + #2260 (keyed dedup at the admitter seam — the fix closing issue #2257) |
| 8 | Session-view busy-state loss after click-away/reconnect | stale snapshot, not live truth | B6 (reconnect restores CURRENT busy truth) | L4 (the badge's two-legged truth), L3 (the fold) | T1 | #2326 + #2334 (the session-view resume + round-1 remediation) |
| 9 | Tool-part render degradation on harness drift | opencode 2.4.5 renamed `filePath`→`path` — the write tool rendered WITHOUT its input | B2's render arm + the L4 LEVEL ITSELF (§1.2, §2.9) | **L4 only** (every execution seam green; the UI wrong) | T1 | #2318 (+ worklog 1392 / #2345) — `MessagePart.toolInputMatrix.test.tsx` pins BOTH shape generations; the drift class is now the `render.tool_input_keys` flag's domain (§1.3) |
| 10 | Compaction never completing / silent truncation | the 2026-12-11 502-after-success; the pre-#2248 self-compact refusal (worklog 1346 documents the era); #987 truncation | B5, B8 | L1 (budgets), L2 (projection), L3 (history), L4 (no silent gap) | T1 + T2/3 | #2282 (the compact call budget) + #2248 (the self-compact scheduled boundary) |
| 11 | Secrets-apply cross-uid poisoning | one foreign file starved the whole batch incl. credential rotation | ADJACENT SEAM (config delivery) — covered by #2331's pins; cited here, NOT re-specced | L2 (the config apply path) | T1 | #2331 (per-file fail-soft + quarantine escalation + healthz/CRD surfacing) |
| 12 | Notification gaps | project/epic subscriptions not firing story events; D6 escalation notify-only never waking the manager | ADJACENT PLATFORM — the fan-out fix shipped; the D6-wake gap SHIPPED as of rev 2 | L3 (board subscriptions) | T1 | #2311 (hierarchical subscription fan-out) + #2365 (the D6 escalation's manager-facing wake — a hung worker's story wakes its subscribers, merged 2026-12-16) |
| 13 | Five slot-gate findings | oversubscription / restart ledger pollution / pause candidacy / claim-token mismatch (+ lease-liveness) | B3 (no phantoms; slot truth) | L3 (the slot gate) | T1 | #2339 (the slot gate, deployed) — `slot_gate_live_pins_test.go` pins every class |
| 14 | Deferred-restart gauge TOCTOU | busy→idle between observation and partition parked the gauge past every budget | B3, B7 (status truth across pod restart) | L2↔L3 | T1 + T2/3 | #2361 (the gauge fix) + #2363 (the post-fix greens ledger — 3/3 main greens banked) |
| 15 | Symlink fs.protected_symlinks | config links owned by uid-1000 | ADJACENT SEAM — cited, not re-specced | L2 (config delivery) | T1 | #2349/#2348 (+ r2 #2352, the class nets #2353) |
| 16 | Release-train plumbing | npm publish 404 on package creation; GitHub Release 422 after re-tag | ADJACENT CI SEAM — cited, not re-specced | none (CI) | n/a | the fail-LOUD arm SHIPPED — #2373 (npm first-publish E404 + post-re-tag release 422 fail loudly with remediation: lookup-then-create-or-update + registry-state classification, merged 2026-12-16); #2368 stays OPEN as the class anchor for the plumbing's root cause |

Classes 11/12/15/16 are the ADJACENT seams: this contract does not re-spec them — their fixes carry their own pins and charters — and they appear here because traceability is the acceptance bar: the behavior contract's boundary is the harness seam, and the inventory's honesty requires naming what sits outside that boundary and where its evidence lives.

---

## 5. Contract governance

1. **This document is the vocabulary.** A behavior ID (B0–B8) cited in a suite's name, doc-comment, or failure message means THIS entry; amending a behavior happens here, in a PR, with the affected suites' born-red evidence re-run.
2. **Born-red discipline.** Every new suite demonstrates red on its incident shape: the injected halt (B4), the injected compaction-abort (B5), the stale-busy-after-reconnect shape (B6), the ledger-pollution shape (B7), the history-reload error-drop shape (B2/L4 — the #2385 shape: on current `transformHistory`, a history reload of the persisted error-bearing zero-part message re-erases the failure the live SSE showed). A suite that has never been red against its class pins nothing.
3. **Real where it matters.** Tier 2/3 suites call against a REAL LLM through a REAL harness session (the real pi child / the real opencode server — selected by the harness handle, never by a framework branch), because the 2026-12-14 class lived exactly where mocks are honest and reality is not. Tier 1 keeps the same assertions deterministic where determinism is possible (real harness process + scripted provider, corrupt-frame fixtures, scripted kills).
4. **Budgets are acceptance-critical.** Every tier-2/3 run carries turn/token/wall-time caps with loud exceed-failure and uploads the diagnostic dump on failure (state, ledger, last events). A runaway must fail cheap and diagnosable, never drain the gateway.
5. **A SKIP is never a pass.** The `local/test.sh` credential pattern (`LLM_BASE_URL`/`LLM_API_KEY`/`LLM_MODEL`) with the loud-skip flag governs cred-less lanes everywhere — and the SAME rule governs flag-off arms: a skipped arm names its flag and cites the documented absence.
6. **Bounds are part of the contract.** A behavior's windows (propagation, settle, compaction completion, no-progress, reconnect) are parameterized constants owned by the suites; changing a bound is a contract amendment (rule 1), not a test tweak.
7. **The flag registry is part of the vocabulary.** Adding/changing/retiring a §1.3 entry is a contract amendment (rule 1): the PR carries the registry row, the evidence that the witness/absence is real in-tree, and (for a new OFF) the documented-absence citation. A harness-specific assertion found OUTSIDE the registry is a defect — file it, land the entry, keep the framework harness-blind.

---

## 6. The test matrix (executable suite per behavior, per tier)

**The ONE-implementation rule (the directive, operational).** Each real-LLM suite is ONE implementation parameterized by the harness handle (the registered harness id): the suite drives spawn/send/settle/restore/compact through the abstract interface, reads the harness's §1.3 declarations for witnesses, and emits a loud typed skip (naming the flag) for any flag-off arm. There are NO per-harness test files in the framework — the per-harness code that exists lives in the ADAPTERS (the translation pins below), which is the adapters' job. Tier targets are wired by tsk-ivory-musket-generates: `make harness-behavior-tier1` (per-PR CI) · `make harness-behavior-tier2` (nightly) · `make harness-behavior-tier3` (release gate). Local = the same targets on a credentialed pod.

| Behavior | Tier 1 (mocked, per-PR) | Tier 2 (real-LLM nightly) | Tier 3 (real-LLM release gate) |
|---|---|---|---|
| **B1** send/settle totality | **LANDED (PR #2403 — the first completing suite): `tests/harness/sendsettle` `TestHarnessSendSettleTotality`** — the 11-cell taxonomy (success; 429-capacity graceful-retry lands + 429-capacity typed exhaustion; 429 free-limit fail-fast; 5xx; mid-stream break; partial-stream death with parts preserved; timeout; auth; unknown; the born-red empty-turn silence arm) × both legs — the handles construct the ADAPTERS' exported doubles (`pkg/agent/pi.ScriptedHarness` / `pkg/agent/opencode.ScriptedHarness`, `//go:build integration`, the adapters own the translation) — × graceful-retry on/off = 44 cells, each settling-or-typed with the verbatim gateway reason, the ledger closes the matrix ZERO silence (a red names every silent cell); rides `make harness-behavior-tier1`; plus the seam pins: `cmd/workspace-agentd/admission_redelivery_2257_test.go` (keyed admission + generation scope, both harnesses' constructions); `pkg/agent/provider429_test.go` (+ golden) — the identical-request retry + typed exhaustion; the wake attempt-lease pins (`pkg/board`); the usagestream lane pins (`api/internal/app/board_2118_pins_test.go`) | the matrix is mocked-deterministic and rides tier 1; B1's real-LLM evidence stays per-turn inside `HarnessLongchainEndurance` (every turn settles-or-typed) | same, in the gate battery |
| **B2** typed-failure fidelity | the zero-part/partial translation matrix (pi + opencode adapters feeding the ONE classifier — all failure kinds, born-red); `pkg/session/turnfailure_test.go` (canonical reasons, abort preservation); breaker decision pins; the frontend failure-render pins + the history-preservation render pins over `transformHistory` (chartered: tsk-western-tiara-rambles — error-bearing messages + `model_switch` kept, the history/live error-bubble parity; born-red on the #2385 reload-drop shape) | failure kinds exercised live inside the chain + compaction suites (a live 429/5xx episode fails typed and the chain continues or ends typed) | same |
| **B3** status truth | `session_status_vocab` P-D9 matrix; boot-epoch convergence family; `busy_settle_1722`; the phantom-heal mutation matrix; slot-gate lapsed-lease pins | **`HarnessStatusPropagationEdges`** (tsk-torrid-poncho-verifies): spawn/restore/restart/re-claim/upgrade × busy/settled/failed, real restarts, bounded windows, no phantom claims | same, gate battery |
| **B4** long-chain endurance | the 20-turn mocked smoke variant of `HarnessLongchainEndurance` (deterministic script, the handle drives both harnesses) | **`HarnessLongchainEndurance`** (tsk-glassy-sitar-snorts): ≥200 turns + ≥100 tool calls, ledger completeness, no-progress timeout + dump, wall-time budget | same |
| **B5** compaction completion | compact-arm pins with the fake harness process (declared dispositions, budget floor) + the authority projection pins | **`HarnessCompactionCompletion`** (tsk-tidal-stallion-sings): real threshold crossing, completion + coherent continuation + probe turn, observable events | same |
| **B6** stream integrity | the 0069 ring/`since`/resync family + `api/internal/services/eventbroker/message_integrity_test.go`; corrupt-frame fixture pins (pi bridge + opencode parse); the session-view-resume e2e matrix (stale-authority kill) | **`HarnessSSEReconnectBusyTruth`** (tsk-sacred-corridor-pricks): forced disconnect (mid-turn / mid-tool-call / idle) × the handle × 5 cycles, current-state restore, fold accounting | same |
| **B7** lifecycle-edge recovery | `pkg/agent/pi/turntail` taxonomy pins (real files, scripted kills); the opencode turn-resume supervisor pins; the reseed generation-change orphan-sweep pins (`cmd/workspace-agentd/sessionstate/authority_orphan_sweep_test.go` `TestReseedGenerationChange_SweepsRunningToolPartsAborted` and siblings); restart integration pins; `cmd/workspace-agentd/control_socket_parity_gate_test.go` (the harness-parity backstop — §1.3's ledger enforcement); `cmd/workspace-agentd/third_harness_proof_test.go` (the embedding proof — the contract survives a new harness) | the edge legs inside **`HarnessStatusPropagationEdges`** (real pod restarts, real re-claims) | same |
| **B8** history completeness | cursor-walk regression pins (store + API); `CountMessages`-ground-truth convergence pins; reseed-cursor shortfall pins | large-session arms fed by B4's chains (index convergence over a ≥200-turn transcript) | same |
| **L4** render arms (§2.9) | the per-behavior render pins: the #2319 dup-delivery + part-key pins (B1); `MessagePart.test.tsx`'s failure-render arms (B2); the `transformHistory` history-preservation pins (B2, tsk-western-tiara-rambles — error-bearing messages + `model_switch` kept across a reload, the history/live error-bubble parity); the `SessionActivityProvider` two-legged-truth matrix (B3); the compaction-record render (B5); the session-view resume e2e matrix #2326/#2334 (B6); the orphan-sweep render (B7); the pagination render (B8); the drift probe `MessagePart.toolInputMatrix.test.tsx` over both input-shape generations (B2/L4) | B6's real-disconnect render arm rides the sse-reconnect suite's client surface; B3's arms render live inside the status-propagation suite's client view | same, gate battery |

**Suite placement:** the real-LLM suites live under `tests/harness/` — ONE package per suite (the harness handle parametrized inside, per §6's ONE-implementation rule), SKIP-flagged on absent `LLM_*` credentials AND on flag-off arms (the skip names the flag, per §5 rule 5); the mocked per-PR variants and the existing pin families stay in their owning packages (the seams they pin — the adapters' translations and the framework's harness-agnostic machinery). The tier lanes (tsk-ivory-musket-generates) wire the make targets + the nightly workflow (budget caps, artifact upload) + the pre-tag release gate.

---

## 7. Non-goals

- **No new runtime behavior.** This document pins EXISTING designed behavior and names the suites that prove it over time; where a behavior's pin reveals a live defect, the defect is filed and fixed in its own story (the way B3's family already caught the mint-level attach defect on a green head). The §1.3 registry's DECLARATION field lands with the suite lane's harness-handle wiring (tsk-ivory-musket-generates) — this document specifies the vocabulary, not the field.
- **No harness branches in the framework.** The framework never names a harness; the §1.3 flags and the adapter translations are the only per-harness vocabulary, and the suites are ONE implementation per behavior over the handle.
- **No third harness.** The registry + flags + embedding + parity gates make the THIRD harness's compliance mechanical (one entry, one package, declared flags, the embedding contract); this contract's behaviors apply to it by construction (§3's third column), not by new enumeration.
- **No shape re-pinning.** Fixture matrices, golden wires, and the parity gates already own shapes; this contract owns BEHAVIOR OVER TIME and defers to them for shape.
- **No per-harness test files.** The suites are ONE implementation per behavior (§6); a test that names a harness in the framework (outside the adapters' packages) is a directive violation, not a convention choice.
