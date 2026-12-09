# Worklog: #2257 root-cause diagnosis — the delivery redelivery loop's retry layer, ack-loss, and id-minting site

**Date:** 2026-12-09
**Story:** tsk-slick-marigold-thirsts (project message-delivery-idempotency, epic "Message-delivery idempotency — #2257's redelivery loop")
**Branch:** `delivery-idempotency/diagnose` off origin/main @ `4bcd7ee6d` (worktree `/workspace/lls-idempotency` per the parallel-lane directive)
**Status:** Complete — root cause identified with live reproduction; posted on [#2257](https://github.com/lenaxia/LLMSafeSpaces/issues/2257#issuecomment-7543210069); evidence gist: https://paste.thekao.cloud/mike/eefd12f296814d2d8d6b1b78da053971

---

## Objective

Evidence-first diagnosis of #2257: one user send at 05:22:37Z, ten redeliveries over 3 minutes (each a fresh message record — new id, new parent — each landing only after the previous turn's answer), an 11th at 05:28:19 after a 2.5-minute pause. No pod restart (supervisor stable since 02:12:39), so not the #2222 turn auto-resume (a replay would reuse the message id). Answer: (1) which layer retried, (2) where the success-ack got lost, (3) why each retry minted a new message id, (4) what the armed-not-executed `env_secrets_changed` marker did. Name the idempotency-fix seam at file:line precision. No code changes beyond instrumentation-grade local reproduction.

## Method

The diagnosis ran **inside the incident's own workspace pod** (`08d4585f-25a5-4379-8b83-eb9449624dba`, post-05:32 generation): the session transcript is ground truth (`/workspace/pi-sessions/2026-12-07T21-27-53-777Z_f465b1f72b57419ca700a5c976374349.jsonl`), and the live agentd sidecar (v0.44.35, ABI surface at `:4097`, bridge at `:4096`, admin metrics at `:4098`) is directly drivable with the pod's §D1 credential — the exact surface the API outbox terminus drives. Code-path analysis on origin/main; every candidate layer either ruled out with a code-path proof or confirmed by black-box experiment against the production binary.

## Findings

### 1. The retrying layer: the agentd delivery-ledger's admission ladder, amplified by the outbox re-arm ladder

`cmd/workspace-agentd/sessionstate/ledger.go:836-856` (`driveAdmission` — 5 attempts, 200 ms→3.2 s backoff, per `(entry, attempt)` row) is the retry loop that re-prompts. Behind it, the #1311 sweep (`defaultAdmissionDeadline = 1 min`, `reconcile.go:59` + `sweepSession`, `ledger.go:524-535`) fails LEDGERED rows on idle evidence, and the API terminus re-POSTs at attempt+1 (`api/internal/handlers/outbox_terminus.go:92-141`) — a fresh row, a fresh ladder.

Ruled out with code-path proof: the frontend (`useChatStream.ts:79-106` — one POST, one stable `clientMessageID`, 503-only retries, outbox `Accept` dedupes); the #2222 turn auto-resume (`turn_resume_pi.go:18-22` — re-drives a fixed audit text, never the operator's text); the board comms (board-generated directive texts); the #2174 harness-routing arm (the pi reload arm answers `{"harness":"pi","disposed":false}` — `agent_reload.go`; statusz `seam_routing.reload = "pi:spawn-bounded-no-dispose"` — nothing is disposed, no reload can race a delivery).

### 2. The ack-loss: the pi admitter's idempotence oracle is blind to its own queued prompts, and fails OPEN

`piAdmitter.Admit` (`sessionstate_pi_wiring.go:399-437`) deduplicates via a text-scan oracle (`piNewestUserEntryForText`, `:454-468`) over the persisted transcript. Two blindness windows:

- **Queued prompts are invisible**: pi persists a queued `followUp` message only when it RUNS (`pkg/agent/pi/adapter.go:326-330` — the SendAsync doc contract: "queued messages persist only on delivery"). While a turn is in flight, the oracle cannot see prompts the ladder already queued.
- **The oracle's own read fails on long turns**: `GetHistory` rides the loopback transport's 120 s-capped HTTP client (`pkg/agent/pi/seamclient.go:166-171`), and pi queues RPC responses behind in-flight agent work — a >120 s turn turns the oracle's read into a transport error, and the contract is fail-open (`:465-468`: "Unverifiable reads return `""` — the caller fails open to the prompt").

Each ladder attempt inside either window queues another prompt; the Admit ctx (3 min, `ledger.go:919-922`) expiring mid-long-turn cycles the ladder. When the long turn settles, pi's queue drains one prompt per turn — the observed 2–5 ms-after-answer cadence. The final ack-loss: whichever attempt's `Send` completes marks the row `ADMITTED→PROMOTED` — the surplus prompts carry no ack anywhere, so the sweep, the terminus, and the park-guard all see a healthy delivery.

### 3. The new-id-per-retry site: no keyed upsert; the ledger's key is discarded

Every `prompt` mints a fresh pi entry id (`pkg/agent/pi/adapter.go:406-431`). The ledger already derives the stable per-entry dedup key `harnessMessageID(entryID)` (`ledger.go:732-738`) and passes it to `Admit` — the pi arm discards it (`_ = messageID`, `sessionstate_pi_wiring.go:403`).

### 4. The `env_secrets_changed` marker: trigger context, not the mechanism

The marker fired 05:14:11 **during** the 10-minute roll-monitoring turn (05:12:24→05:22:37); the session-aware restart was deferred (busy) and never executed — a symptom of the same long turn, explaining the mixed-generation state and the eventual ~05:32 restart. The loop needs no secrets event: it recurred at 06:19–06:23 under `oom`/`health_watchdog` markers, and reproduced under control with only a long busy turn.

## Live reproduction (the incident's own pod, production binary)

- **A** (idle): 1 Deliver → 1 message, `LEDGERED→ADMITTED→PROMOTED`.
- **B** (re-POST same entry at attempt+1): no second prompt — cross-attempt dedupe holds.
- **C** (deliver during a 98 s turn): 1 message, landed 2 ms after the answer; no duplicate.
- **D** (203 s turn): **1 Deliver → 2 user messages** (duplicate landing 1 ms after the first's answer); row ends `PROMOTED`.
- **F** (400 s turn): **1 Deliver → 3 user messages**, each 2 ms after the previous answer, fresh ids — the exact #2257 chain; row ends `PROMOTED`.
- Live ledger metric: `llmsafespaces_ledger_depth{state="failed"}=11` == the 11 duplicate landings (9 in the burst + 2 in the recurrence caught live at 06:19:58/06:22:11/06:23:01 in this session's own transcript).

Full transcripts and the code-path walk: the evidence gist (link at the top).

## Fix seam (for the fix story)

1. `cmd/workspace-agentd/sessionstate_pi_wiring.go:454` + `:465-468` — the oracle: fail **closed** while a turn is in flight or the read is unverifiable; see queued prompts.
2. `cmd/workspace-agentd/sessionstate_pi_wiring.go:403` — thread the ledger's stable entry key into the pi-visible prompt (a keyed marker the oracle can scan) or make the oracle queue-aware.
3. `pkg/agent/pi/adapter.go:406-431` — the mint site: a retry that lands after a successful turn must no-op.
4. Secondary: a per-(session, entry) in-flight prompt latch in the ladder (`ledger.go:836-856`); move the oracle's `get_entries` off the 120 s-capped client (`seamclient.go:166-171`).

Born-red harness shape: one `Deliver` into a busy session with a >180 s turn must produce exactly one landed message (D/F reproduce; B/C pin the non-duplicating paths).

## Artifacts

- Issue comment: https://github.com/lenaxia/LLMSafeSpaces/issues/2257#issuecomment-7543210069
- Evidence gist: https://paste.thekao.cloud/mike/eefd12f296814d2d8d6b1b78da053971
- Scratch repro session deleted after evidence capture; the live watcher and experiments left no production state behind (no code changes on the branch — diagnosis only).
