# 0064 — Session-state single-owner architecture: one busy truth, one clock, one delivery state machine

**Status:** Proposed (2026-10-09) — design stage. Implementation stages are separately shippable and individually gated; adoption of this document is not adoption of all stages.
**Date:** 2026-10-09
**Issues:** #1643 (this lane, staged) · #1632 (wedge self-heal — detection/reaping landed in #1637 + #1639; this doc owns the residual churn that detection alone cannot clear) · supersedes the reader-side patches of #786, #892, #998, #1310, #1311, #1316, #1573, #1574, #1576, #1578, #1602 as the *systematic* answer to the class they each patched locally.
**Evidence:** live fleet incident 2026-10-08/09 (workspace `b96c433d`, sessions `ses_f216e219`, `ses_ee67819e3`; workspace `d8bed486`) — agentd logs, API D6 logs, and direct agent-store reads captured during the incident; every claim below cites file:line in main @ `27e1a7c7`.

---

## 1. The question and the answer in one page

**Question:** Why do busy-signal fixes never hold? The fleet has accumulated ten+ incident patches (#786 → #1602) for "session stuck busy", yet the 2026-10-08/09 incident shows the same wedges, plus a new shape: busy clears that *churn* (cleared every 15–90 s, re-marked between passes) and D6 age clocks that grow monotonically *across* recoveries (`d8bed486`: `oldestBusySeconds` 12859 → "recovered" → 12980 — a fresh busy mark resurrecting a ~3.6 h age).

**Answer:** Because every fix so far operates on a **copy** of a fact while the architecture holds **five parallel busy stores and three clocks with no shared owner, epoch, or reset path**. No clear can be durable: the origin (lossy harness transport) keeps regenerating divergence, and each store's clear path is independent. The durable architecture is not another clearer — it is **single-owner state with lease-bounded caches**:

- every fact has exactly one owner; everything else is a cache with an explicit lease;
- age is always *derived* (`now − owner's last transition`), never accumulated in a local clock;
- every write is idempotent under an end-to-end key; unknown outcome → query the owner, never re-drive;
- periodic components exist only to enforce lease deadlines — never to patch a symptom per surface.

Stages S1–S4 below are each small, independently shippable, and ordered by incident-pain relief per unit of risk. S5 (transport hardening) already landed as #1637/#1639.

---

## 2. The inventory: five busy stores, three clocks (the incident, structuralized)

| # | Store | Where | Written by | Cleared by |
|---|---|---|---|---|
| 1 | tracker `statuses`/`busySince` | `cmd/workspace-agentd/session_tracker.go:52-55`, set `:78-89` (first-mark-wins `:82`) | SSE status events only | SSE idle **only** (`:475` — sole caller) |
| 2 | projection `rec.busy`/`busySince` | `sessionstate/projection.go:40-46`, `markBusy :80-84` (re-stamped) | SSE events (`:144-145,174,189`), incl. COMPACTING (#1602) | SSE idle/ERROR (`:146-153,228-234`), evidence-clear (`reconcile.go:371-388`), #1576 fold (`reconcile.go:151-155`) |
| 3 | ledger rows LEDGERED/ADMITTED/STALLED | `sessionstate/ledger.go` | admission path; reconcile advances (`reconcile.go:250-253`) | sweep vs store evidence |
| 4 | API outbox `Entry.Status` | `api/internal/services/outbox/outbox.go:78-93`, staging list `dKey` | delivery worker (`:748-816`) | ack / verify / park — **no driver for stranded `delivering`** (`:862` admits it; `Recover` only at worker start `:923`) |
| 5 | API `activeSess` map | `proxy_events.go`, cleared `:263-267` | delivery/activity | statusz self-heal tick (#786/#892 D2) |

Clocks: tracker `busySince` (never reset without SSE idle), projection `busySince` (reset per mark — but **statusz does not read it**), outbox `NextAttemptAt`. D6 (`proxy_lifecycle.go:492-554`) reads statusz `OldestBusySeconds`, which `server.go:196-211` computes from **tracker** ages filtered per-request by **projection** truth (#1574).

### The five defects this inventory produced (all observed live)

- **A — age-clock resurrection.** Every non-SSE busy clear (evidence-clear, folds) leaves the tracker clock running; the #1574 per-request filter hides it only while truth says idle. Any re-mark (real turn, COMPACTING, delivery re-admission) re-exposes the stale multi-hour age. *This is the `d8bed486` 12859→12980 signature and the `b96c433d` 3013 s "hang" over a session whose transcript shows normal turns.*
- **B — the stuck delivery loop is a busy re-mark machine.** Entries cycling transient-timeout → 15 s re-poll (`outbox.go:776`) never park (correctly — #1316 park guard, the ledger holds them), and each re-admission that lands starts a turn → busy mark; lost idle (flaky write path) leaves it latched until the next evidence-clear. The system generates the wedge signal it keeps fixing. *Observed: `busyCleared:1` churn every 15–90 s for hours across 2026-10-08/09; three outbox entries stranded `delivering` >24 h on `ses_f216e219`.*
- **C — no bridge from ledger terminal states to non-error entries.** The ledger probe's completion table (`parked_sweeper.go:49-55`) runs only for `status:error`; a `delivering` entry whose resolution already sits in the ledger (message in store 18:01:54, ledger PROMOTED 18:02:32) waits on its own poll driver, which the failure paths do not always leave running (`outbox.go:862`).
- **D — two clear paths at two cadences.** API clears store #5 from statusz on its tick; agentd clears store #2 from store evidence on the 15 s reconcile; readers between the two see busy↔idle flip-flop.
- **E — the lossy transport regenerates everything.** #1632's wedge class (write-path accept-then-hang). Detection, soft-kill, reaping, and kubelet backstop landed in #1637/#1639 — but between wedge and kill, lost idle events and lost acks still flow from E into A–D. Idempotency + leases (below) make that survivable instead of state-corrupting.

---

## 3. The architecture

### 3.1 Fact/owner table (the core)

| Fact | Owner | Caches (all lease-bounded, never truth) |
|---|---|---|
| Turn running (busy truth) | harness store (opencode session status) | agentd projection (store #2, kept) |
| Busy age | derived: `now −` projection's busy transition | **nobody** — stores #1's clock is deleted |
| Admission lifecycle `(entryID, attempt)` | agentd ledger (kept) | API outbox status becomes *advisory* |
| Delivery intent | API outbox (kept) | agentd never re-drives intents |
| Session active (UI + gating) | projection read over statusz/ABI | API `activeSess` map — **deleted** |
| Hung alert | lease-budget breach | D6 age heuristics — **replaced** |

### 3.2 Invariants (each testable, each maps to a deleted defect)

- **I1 (one writer).** For each fact, exactly one component may hold non-derived state. Violations today: stores #1, #4-as-truth, #5.
- **I2 (lease or nothing).** Every cached view carries `(ownerEpoch, seq, leaseDeadline)`. An expired lease renders as `degraded/unknown` — never the last cached value, busy *or* idle. This kills the D flip-flop by giving readers a stable third state while evidence converges.
- **I3 (age is derived).** Age ≡ `now − t(last owner transition to busy)`. Any surface reporting age reads the owner's transition stamp. Kills A by construction: there is no local clock to resurrect.
- **I4 (idempotent writes, end-to-end key).** Admission dedupes on `(entryID, attempt)`; a duplicate POST after a lost ack returns current ledger state as a no-op. Deletes the ambiguous-outcome/park-guard complexity class at the source.
- **I5 (periodic = lease enforcement only).** Reconcile, sweeper, and watchdog exist to enforce lease deadlines and gather evidence — no clear-path may exist that is not "re-derive from owner". Every patch in §2's history that added a clearer violated this; that is the meta-lesson.

### 3.3 Component changes

**agentd**

1. **Tracker reduction (S1).** `session_tracker` keeps only `lastEventAt` (stall partition, `:95-130`) and `promptTokens`. `statuses`/`busySince` are deleted; statusz `BusyAges`/`OldestBusySeconds` computed from projection `rec.busySince`. One truth, one clock, one re-stamp path.
2. **Lease-stamped views (S4).** Projection views carry `leaseDeadline = lastEventOrEvidence + LeaseConvergenceBound`; statusz reports `degraded` past it. The API and UI render `degraded` distinctly (not busy, not idle — "agent state unverifiable, converging").
3. **Ledger idempotency (S2).** Admission keyed on `(entryID, attempt)`; re-POST before terminal state = no-op returning current row. The API's ambiguous class collapses to "probe".

**API**

4. **One delivery state machine, one poller (S2).** The #1316 decision table applies to *all* non-pending entries: `delivering` with N non-advancing polls probes the ledger; `ledgerStateCompletes` completes from any state (closes the `:862` gap — defect C). `Entry.Status` demoted to advisory UI hint.
5. **Write-path circuit breaker (S3).** agentd exposes a cheap *write* probe (minimal `POST` echo endpoint on 4096 — distinct from read-health, which #1639 already gave the kubelet). While it fails, the delivery worker parks entries as `awaiting_agent` (a UI-visible, non-error state) instead of retrying: the wedged harness stops being poked, busy marks stop being regenerated (defect B), and D6 falls silent *because nothing is genuinely in flight*. On probe recovery, drain via the normal poller.
6. **`activeSess` deletion + lease alerts (S4).** Session-active gating reads the projection (statusz/ABI) under I2; the #786 self-heal reconciler is deleted with its map. D6 becomes two lease-violation alerts: (a) busy-lease age > k×`LeaseConvergenceBound` with no `lastEventAt` progress — the true hung-and-alive class; (b) outbox oldest non-terminal age > bound. One alert family, zero fiction.

### 3.4 What deliberately does not change

The harness as turn-truth; the ledger as admission-truth; the outbox as intent-log; the #1311 evidence-convergence pattern (it becomes the *only* convergence pattern, no longer one of five); #1637's watchdog/vitals and #1639's liveness (they bound the degraded windows; S1–S4 make the windows harmless).

---

## 4. Migration

| Stage | Scope | Deletes | Ships behind |
|---|---|---|---|
| **S1** age unification | statusz reads projection `busySince`; tracker maps removed | defect A, the d8bed486 fiction class | no flag — pure derivation change |
| **S2** delivery unification | ledger `(entryID,attempt)` idempotency; sweeper covers `delivering`; probe completes from any state | defects C, the B retry-storm's blast radius | outbox flag, dual-run one release |
| **S3** write probe + breaker | agentd write-echo endpoint; `awaiting_agent` park state | defect B (busy regeneration) | flag per workspace (canary: the incident workspaces) |
| **S4** lease model | `activeSess` + self-heal deleted; `degraded` view state; D6 → lease alerts | defect D, the last parallel stores | flag; UI needs the third state first |
| ~~S5~~ transport | ~~watchdog vitals, soft-kill, reaping, HTTP liveness~~ | ~~E's frequency~~ | **landed: #1637, #1639** |

Order is by pain-relief/risk: S1 is small and immediately kills the most visible fiction; S2 removes the stranded-entry class; S3 stops the churn; S4 is the structural cleanup that deletes stores #5 and the D6 heuristics.

## 5. Test strategy (per repo TDD rules)

- **S1:** unit — statusz age ≡ projection stamp under mark/clear/mark cycles (the resurrection regression: age after re-mark must restart); integration — lost-idle-event fixture (the #1573 shape) asserts one clock.
- **S2:** unit — duplicate `(entryID,attempt)` POST is a no-op returning current state; sweeper completes `delivering` from PROMOTED; integration — kill-the-ack transport fixture (POST lands, response lost) converges ≤ one sweep without a second admission (the #987 class, now by construction).
- **S3:** unit — probe failure parks to `awaiting_agent`, no delivery calls while open; integration — wedge fixture (the #1632 accept-then-hang shape) asserts zero busy marks and zero D6 alerts during the window, drain on recovery.
- **S4:** unit — expired lease renders `degraded` on every surface (statusz, snapshot, SSE); D6 fires only on lease breaches; e2e — the 2026-10-08 incident replayed (giant-session compaction + lost idle + stuck deliveries) converges with no churn, no resurrected age, no flip-flop.

## 6. Risks

- **`degraded` is a new UI state** — frontend must exist before S4 (sequenced in S4's gate).
- **Idempotency depends on the pinned opencode build** persisting messages before turn start (already assumed by the verifier, #987); S2 formalizes it in the ledger instead of the API.
- **Tracker deletion touches every statusz consumer** — surface-by-surface golden tests first (the #801/#892 D2 lesson: silent truncation made consumers no-op for weeks).
- **One-replica-of-truth per fact means the owner's availability bounds the fleet's** — mitigated by leases (I2), which convert owner unavailability into bounded `degraded`, not wedged-busy.
