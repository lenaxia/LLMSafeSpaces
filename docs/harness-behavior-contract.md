# The Harness-Behavior Contract

**Status:** DESIGN — the enumerated behavior contract for the abstracted harness interface (pkg/agent seam: pi + opencode), the test matrix that pins each behavior, and the three-tier validation architecture.

**Origin:** the 2026-12-13/15 incident (the fleet-eats-its-own-workers class) — every behavior here traces to a failure that shipped because no test exercised it.

**Architecture (owner directive 2026-12-16):** ONE set of expected behaviors, run across ALL harnesses; the harness agent interface handles the translation; capability FLAGS turn features on/off per harness; the framework carries MINIMAL TO NO harness-specific code. The per-harness translation lives in the adapters (pkg/agent/pi, pkg/agent/opencode). A new harness complies by implementing the interface + declaring its flags — zero framework changes.

---

## 1. The seam levels (where behaviors live and are tested)

| Level | Layer | The failure classes that live there |
|---|---|---|
| **L1 — Adapter** | pkg/agent/pi, pkg/agent/opencode (the in-process seam) | send/settle, stream integrity, harness drift (the 2.4.5 key-rename class) |
| **L2 — Supervisor** | cmd/workspace-agentd (agentd: the bridge, session-state, the breaker, the ledger) | generation-scoped dedupe, envelope tears, status propagation, claim-token integrity |
| **L3 — Platform** | API + board engine + frontend | the slot gate, the lease lifecycle, the wedge, the suspend veto, the history render |
| **L4 — Render** | frontend/src (MessagePart, MessageBubble, transformHistory) | the history-vs-live asymmetry, error-bearing message drops, model_switch visibility |

## 2. The behavior contract (the enumerated, testable behaviors)

### B1 — Send/settle: every send produces a settle or a typed failure — never silence
- **Assertion:** for every Send through the interface, the session's transcript eventually contains EITHER the turn's output OR a typed failure (never a zero-part silence).
- **Owning layer:** L1 (the adapter) + L2 (the bridge).
- **Pinned failure class:** the provider-429 empty turns (2026-12-13 waves 1–2); the render-side drop (#2385 — L4).
- **Tier:** mocked per-PR (the fake-child seams); real-LLM nightly.

### B2 — Send/settle exactly-once: one send → one transcript entry → one effect, under redelivery
- **Assertion:** redelivery of the same harness message id (any number of times, across re-drive storms, concurrent duplicate Delivers, mid-delivery child restarts) produces exactly one prompt, one user entry, one effect — generation-scoped (a child restart bumps the generation and legitimately re-delivers).
- **Owning layer:** L2 (the bridge ledger, the generation-scoped dedupe).
- **Pinned failure class:** the 2026-12-13 six-copy delivery (the outbox terminus re-arm redriving past the blind oracle).
- **Tier:** mocked per-PR (the #2319 fake-child seams); real-LLM nightly.

### B3 — Status truth: the platform's session-status view matches the harness's actual state at every sampled point
- **Assertion:** across spawn/restore/restart/re-claim/upgrade × busy/settled/failed, the platform view (the API projection, the frontend) equals the harness's actual state within a bounded window.
- **Owning layer:** L2 (the aggregator) + L3 (the projection) + L4 (the render).
- **Pinned failure class:** the deferred-restart gauge TOCTOU (#2363); the busy inversion (#2223); the wedged busy-state (2026-12-15).
- **Tier:** mocked per-PR; real-LLM gate.

### B4 — Long-chain endurance: N sequential agent turns with tool calls reach the final turn without halt
- **Assertion:** N ≥ 200 turns with ≥ 100 tool calls complete with the end-condition met; per-turn ledger completeness (no lost turns); a mid-chain no-progress timeout FAILS loudly with a diagnostic dump.
- **Owning layer:** L1 + L2 (the whole chain).
- **Pinned failure class:** the mid-chain stalls (2026-12-14/15 — the hour-long advanced=false turns).
- **Tier:** real-LLM nightly + gate; a 20-turn mocked smoke per-PR.

### B5 — Compaction completes: when the context compacts, it completes and the session continues coherently
- **Assertion:** the compaction event starts and completes (observable); the post-compaction turn references the pre-compaction context coherently (a probe turn asserts the retained facts); no silent truncation.
- **Owning layer:** L1 (the harness's compaction) + L2.
- **Pinned failure class:** untested today — the owner's question ("does compaction properly get completed when called?").
- **Tier:** real-LLM nightly + gate.

### B6 — Stream integrity: SSE/event delivery survives a forced disconnect — reconnect restores CURRENT truth
- **Assertion:** a forced mid-turn disconnect + reconnect delivers the CURRENT state (busy truth, not stale replay); missed events are accounted (the fold/replay contract); 5× cycles hold.
- **Owning layer:** L2 (the lane) + L3 (the SSE delivery) + L4 (the render).
- **Pinned failure class:** the owner-observed stale-busy-after-reconnect; the 2026-12-15 envelope tear (the agentd↔API lane severing mid-turn — delivery loss).
- **Tier:** mocked per-PR; real-LLM gate.

### B7 — Queued-window integrity: messages queued against a busy session render during the gap, deliver exactly-once at the boundary, survive reconnects/restarts, preserve order
- **Assertion:** queued messages render as QUEUED during the gap (visible, distinguishable from delivered); the boundary delivery is exactly-once; the queue survives a stream tear and a child restart (zero loss, zero duplication); three queued messages deliver in order; multi-turn accumulation behaves per documented semantics.
- **Owning layer:** L2 (the queue) + L4 (the queued render).
- **Pinned failure class:** the queued-window blindness (the 2026-12-13 oracle) — SHIPPED (#2372, release 0.44.51).
- **Tier:** mocked per-PR (the fake-child seams); real-LLM nightly.

### B8 — Model resolution: an unresolvable model fails loudly at the writer and the spawner — never a silent fallback
- **Assertion:** a configured model that cannot resolve against the harness catalog fails the render LOUDLY (typed error naming the id + the available catalog); the spawner pre-flight refuses the spawn with a typed wait_reason; a render-vs-image catalog disagreement surfaces.
- **Owning layer:** L1 (the writer) + L2 (the spawner).
- **Pinned failure class:** the wave-1 silent omission (the settings.json omission landing dead workers).
- **Tier:** mocked per-PR.

### B9 — The board lifecycle: the stage machine's arbitration is starvation-free and slot-truthful
- **Assertion:** in_use ≤ worker_slots at every state; the resume-time reconcile reaps stale leases BEFORE the dispatch resumes; the suspend veto (a suspend never fires with pending non-terminal rows); a Claim never mints on a terminal row; the review lane holds its lease (a merged-and-approved row never terminalizes on a timer).
- **Owning layer:** L3 (the board engine).
- **Pinned failure class:** the 8-hour dispatch starvation + the suspend (2026-12-15); the in_review lease-wedge (12 escalations, 2026-12-14/15).
- **Tier:** TLA+ (the formal proof — SprintBoard extension) + the burst pins per-PR.

### B10 — History/live symmetry: the live stream's error surface and the history render agree on whether a turn failed
- **Assertion:** an error-bearing assistant message (any provider failure) renders in BOTH the live stream and the history reload (as the visible error bubble); model_switch renders as a system divider; the two views never disagree.
- **Owning layer:** L4 (the transform + the render).
- **Pinned failure class:** #2385 (the 8 provider_error messages + 2 model_switch rendered as nothing on reload — the owner's own session).
- **Tier:** mocked per-PR (the verbatim-payload fixture).

### B11 — Breaker policy safety: no unclassified turn; the parking precedes the terminus; the ladder terminates
- **Assertion:** every zero-part turn increments the counter carrying a cause; the breaker parks before the escalation terminus; the cooldown/escalate ladder terminates (no infinite loop).
- **Owning layer:** L2 (the breaker).
- **Pinned failure class:** the 2026-12-14 empty-turn wave (the policy unexercised).
- **Tier:** TLA+ (the GenerationBreaker model) + the unit pins.

---

## 3. The capability flags (the flag vocabulary)

Universal behaviors (B1–B3, B9, B10 — every harness, no flags). Capability-gated behaviors:

| Flag | Behavior | pi | opencode |
|---|---|---|---|
| `compaction` | B5 | ✓ | ✓ |
| `queued_window.render_during_gap` | B7 (the render-during-gap leg) | ✓ (delivery-time persistence — the #2319 contract) | ✓ |
| `stream.reconnect_replay` | B6 (the missed-event replay leg) | ✓ | ✓ |
| `model.resolution_catalog` | B8 (the catalog-claim leg) | ✓ | ✓ |

Flag-off semantics: the behavior is **skipped and DOCUMENTED as absent** in the harness's capability manifest — never silently untested. A new harness declares its flags at registration; the suite runs the universal set + the flagged set.

---

## 4. The failure-mode traceability (the complete 2026-12-13/15 inventory — all 16 classes)

| # | Class | Behavior | Seam | Tier | Fix status |
|---|---|---|---|---|---|
| 1 | Capacity 429s → empty turns (RENDER-SIDE per #2385) | B10 + B1 | L4 + L1 | mocked per-PR + gate | #2314 shipped; #2385 fix chartered (tsk-western-tiara-rambles) |
| 2 | Mid-turn stalls / hung-busy | B4 + B11 | L1+L2 | real-LLM nightly + gate | #2335 shipped; D6-wake chartered (gusty-henna) |
| 3 | agentd↔API envelope tears (delivery loss) | B6 | L2 | mocked + gate | tear-logging chartered (quaint-lumber) |
| 4 | The in_review lease-wedge | B9 | L3 | TLA+ + burst pins | #2339 shipped (0.44.50); the follow-up #2356 open |
| 5 | Claim-token mismatch / phantom claims | B3 | L2 | burst pins | #2339 + #2356 shipped |
| 6 | Dispatch-vs-done race | B9 | L3 | burst pins | #2339 shipped |
| 7 | Duplicate user-message delivery | B2 | L2 | mocked pins | #2319 shipped (0.44.44) |
| 8 | Busy-state loss after reconnect | B6 | L3+L4 | mocked + gate | #2326/#2334 shipped |
| 9 | Tool-render degradation on drift | B10-adjacent (the render contract) | L4 | the fixture matrix | #2318 shipped |
| 10 | Compaction never completing | B5 | L1+L2 | real-LLM | the suite chartered |
| 11 | Cross-uid secrets-apply poisoning | adjacent (the config-delivery seam) | L2 | #2331's pins | #2331 shipped |
| 12 | Notification gaps (fan-out, D6) | adjacent (the subscription surface) | L3 | #2311's pins | #2311 shipped; D6-wake chartered (gusty-henna) |
| 13 | Slot oversubscription + the ledger findings | B9 | L3 | TLA+ + burst pins | #2339 shipped (0.44.50) |
| 14 | The deferred-restart gauge TOCTOU | B3 | L2 | #2363's pins | #2363 shipped |
| 15 | The symlink fs.protected_symlinks incident | adjacent (the config-delivery seam) | L2 | #2348's pins | #2348 shipped |
| 16 | Release-train plumbing (npm 404, Release 422) | adjacent (the CI seam) | CI | #2373's pins | #2373 shipped |

**The coverage rule:** every NEW failure class maps to a behavior + a seam + a tier before its fix ships (the traceability is the acceptance bar for the contract doc's maintenance).

---

## 5. The three run tiers

| Tier | What | Where | When |
|---|---|---|---|
| **Tier 1 — mocked** | Deterministic scripted-LLM variants (the fake-child seams; 20-turn smokes; disconnect cycles; the status matrix) | GH CI per-PR + local | Every PR, no credentials |
| **Tier 2 — real-LLM nightly** | B4 (200+ turns), B5 (compaction), B6 (reconnect ×5), B2 (real redelivery) — LLM_* secrets, **budget-capped** (turn/token/wall-time ceilings that fail loudly) | GH nightly workflow | Nightly + ad hoc from any credentialed pod |
| **Tier 3 — pre-release gate** | The full real-LLM battery | The release workflow, BEFORE tag-consuming publish steps | Every train — the incident classes fail the train pre-release |

The budget guards are acceptance-critical: a runaway nightly cannot drain the gateway.

---

## 6. The formal layer (TLA+)

The protocol/state-machine behaviors (B9's board arbitration, B2's queue/ledger protocol, B11's breaker policy) are additionally modeled in `spec/tla/` and machine-checked (TLC, complete state-space exploration):

- `SprintBoard.tla` + the slot-gate/resume/suspend extension (tsk-merry-reservoir-loses, in review) — B9.
- `SessionPropagation.tla` + the queued-window/generation-ledger/tear-replay extension (tsk-dapper-carousel-drills, building) — B2/B7/B6.
- `GenerationBreaker.tla` (tsk-suave-parsley-covers, queued) — B11.
- The TLC CI lane (tsk-tonal-cyclone-thirsts, building) — the models stop being manual.

The division: **TLA+ proves the protocol properties** (the state machines, the exactly-once, the starvation-freedom, the termination); **the executable suites exercise the behaviors over time against real LLMs**; **the unit pins guard the seams per-PR**. No layer substitutes for another.

---

## 7. The maintenance contract

Every NEW failure class maps to: a behavior (this document, amended) + a seam level + a tier + a born-red test BEFORE its fix ships. The traceability table (§4) is updated in the same PR as the fix. The TLA models are re-checked in CI on every `spec/tla/**` change. The capability manifest is updated when a harness gains or loses a behavior.
