# Worklog: the busy-latch inversion + the pi provider false alarm (the "persists for some time after the turn ends" finding)

**Date:** 2026-12-07
**Related:** #2223 (this fix), #2219 (the family), #1602/#2151 (the retired consult's pins), the live measurement on workspace 08d4585f / thematic-sturgeon-ambles

---

## The measurement (the user's question: why does the busy indicator persist after the turn ends?)

Live-timestamped capture on the pi workspace running the workflow engine (turns chained back-to-back on the session):

- A 23s test turn settled at 21:50:36.99. The busy edge arrived at **settle+45ms**; a second busy at **settle+16.4s**; **the idle edge was never emitted** — it was *inverted into busy*.
- The user stream's events for a settle: `busy → idle → busy → busy` with no terminal idle.

## Root cause 1 — the consult inversion (the core defect)

The usagestream consumer re-consulted every folded `SESSION_STATUS` event against the authority's *current* GetSnapshot before emitting (consumer.go:949 — "the consult governs"). The consult is taken at **processing time, not event time**: on an engine-chained session, turn N's IDLE is processed after turn N+1 has already started — the consult reads N+1's busy and **emits busy for the IDLE event**. Every settle edge was swallowed; the badge could only clear when the chain broke. The consult was the #1602 guard (the pre-authority era's raw-dialect idle-while-tool-running); since #2165 the folded SESSION_STATUS **is** the projection's derived truth — the projection holds busy while parts are active, so a folded IDLE cannot lie. The guard's threat died with the authority; the consult survived as the inversion.

**Fix**: the status arm emits the frame's own status and records the derived baseline (bridged + derived under the consult key) directly. The consult survives only on the **flip arms** (the part-level candidates) — and only when a flip is *possible*: busy-ward candidates (PART_START/MESSAGE_START) consult only on an idle baseline; idle-ward (PART_END/ERROR) only on a busy one. That also kills the **consult storm**: mid-turn part floods paid a GetSnapshot round trip per event (2s budget against the fsync-serializing fold — the measured 23s SSE backlog). The #1602/#2151 pins were re-scoped to the new contract (the belt's value is the wedge-verdict's freshness; the missed-settle fold latch clears on the reconnect seed — the #1602 reconcile path).

## Root cause 2 — the pi provider false alarm ("no providers connected (configured=0, connected=[])")

The controller's deep-status gate degrades any pod whose statusz `Connected` is empty — an opencode-leg semantic (opencode connects providers at boot and reports the live set). **pi dials providers per-turn and the pi statusz never populated the field** (`connected:null, providers_configured:0` — live-observed) → every healthy pi pod flapped `AgentHealthy=False` and the HealthBanner rendered the false alarm regularly.

**Fix, both sides**: the pi statusz reports the providers **observed in use** (the distinct providers across the snapshot's session models), and the controller's gate carves pi pods out (Ready is the poll's verdict; the provider-connected check stays an opencode semantic).

## Pins (born-red where constructible)

- `TestSessionStatusIdleNotInvertedByLateConsult` — the chained-turn race (red pre-fix: the consult inverted).
- `TestFlipArmSkipsConsultWhenNoFlipPossible` — the consult storm (red pre-fix: 20 consults for 20 mid-turn parts).
- `TestPiStatusz_ReportsObservedProviders` — red pre-fix (Connected null).
- `TestCheckAgentHealth_PiPodReadyEmptyProviders_NoDegradation` + the not-ready wording pin — red pre-fix.
- The re-scoped pins: `TestRunningToolBridgesBusyTruth` (the folded-frame-authoritative contract), the #2151 belt family (the wedge-verdict freshness), the consult-key resolution trio (pinned through the status arm's derived write), `TestConsultFailureIsObservable` (driven via flip candidates).

## Residual

A settle whose IDLE frame is lost entirely (a dropped frame, not an inversion) still latches until the reconnect seed clears the fold's own state — the #2151/#1602 reconcile paths own that class; the belt now owns the wedge verdict's input, not the gate.
