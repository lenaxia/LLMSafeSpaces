# Worklog: pi session receives user messages multiple times — at-least-once redelivery without dedupe (tsk-sober-roast-tints)

**Date:** 2026-12-13
**Session:** Implementation for task tsk-sober-roast-tints (epic: Live-observed platform defects 2026-12-13): ONE user send must produce exactly ONE user message in the target pi session's transcript, even under redelivery retries.
**Status:** PR #2319 open, rebased onto origin/main @ b91cf5f07; review round 1 (of head 98ffa8502) returned CHANGES_REQUESTED (release→re-attach ledger collision + unpinned workflow seam) — BOTH remediated with born-red pins (sessionEpochs seed + the release-re-attach pin; the seam wire pin), awaiting the next verdict; adjudication packet https://paste.thekao.cloud/mike/b3103a36075345bca79868d5e0a80cfa; never self-merge

---

## Objective

The owner sent ONE chat message ("All work should be done in separate work trees.") to pi session `surging-lavender-feels` (workspace `b7e9c337-706a-4f29-801a-12837d7139f0`). The session transcript (`/workspace/pi-sessions/2026-12-13T06-07-47-510Z_c960d98bfa264757a26323b851310f3b.jsonl`) records multiple user-role messages with distinct ids and no dedupe:

| id | timestamp (UTC) | text |
|---|---|---|
| `512534ea` | 2026-12-13T06:57:47.751Z | verbatim send |
| `db391e26` | 2026-12-13T06:58:15.751Z | verbatim send |
| `1875b4cd` | 2026-12-13T06:58:36.026Z | verbatim send |
| `2433d0a2` | 2026-12-13T06:59:44.823Z | verbatim send |
| `c87a36f5` | 2026-12-13T07:05:41.225Z | verbatim send |
| `94d78deb` | 2026-12-13T07:06:32.893Z | verbatim send |

The evidence table was captured at four copies; a strict re-read of the transcript after the incident closed shows SIX verbatim duplicates (redelivery continued past evidence capture — `0dc72a4d` @ 07:01:10 is the owner's follow-up quoting the bug, not a copy). Each arrival interrupted the session's in-flight turn (its running bash commands were aborted). The owner confirms sending it ONCE — duplicate delivery on the user-message path, not repeated sends. Redelivery intervals ~28s / ~20s / ~68s (then ~6m / ~1m as the terminus re-arms ground on).

**Deliverable:** root cause + fix + born-red pin (one send → exactly one transcript entry under redelivery) + the owner's class-level regression coverage (parametrized over the delivery surface: multiple messages, retry storms, concurrent duplicate Delivers, a mid-delivery child restart — exactly-once for EVERY delivered message).

---

## Root cause — the ack-loss window at the bridge's key admission

The chain (each step validated against the code, not assumed):

1. **pi accepts a prompt mid-turn with the "queued" disposition and persists its user entry only at DELIVERY** — the next turn boundary (rpc-commands.md: "Message is delivered only when agent stops"). While the target's turn runs, the message is queued-but-unpersisted: genuinely absent from every transcript read.
2. **The admitter's oracle reads the TRANSCRIPT** (`piResolveAdmittedEntry`): its idempotence pre-check looks for the message's entry in the session's entries. A re-drive that arrives while the message sits queued finds NOTHING — the oracle cannot see the queue, only the persisted transcript, which lags the prompt by a whole turn.
3. **The admitter's Send blocks on the settle-wait, which outlives the admission budget and fails — the ack is lost while the prompt is already in the child's stdin.** On the bridge side, `piChild.call`'s `ctx.Done` arm fired AFTER the write succeeded (encode failure and write failure return earlier), but the error was untyped — `pi_bridge.go`'s #2257 key admission treated every `CallRaw` failure as "never reached the child" and **un-admitted the key unconditionally**. The #2257 comment declared the at-most-once-per-key contract ("a forward that SUCCEEDED but whose response was lost client-side keeps the key") but the code never implemented it: the response-lost class fell into the same un-admit bucket as never-written classes.
4. **Every retry layer re-drove:** the ledger ladder (up to 5 attempts, 200ms..1.6s backoff) and the outbox terminus re-arm (attempt+1 rows, a fresh row and fresh ladder per re-arm). Each re-drive consulted the blind oracle (nothing in the transcript), found the key un-admitted at the bridge, and **wrote ANOTHER prompt into the child's stdin**.
5. **The child's readLoop processed the accumulated backlog around the turn boundary and pi delivered EVERY copy as its own turn** — the six distinct-id entries, one divergent turn each, each arrival aborting the in-flight turn it interrupted.

**Which loop redelivered:** the outbox terminus re-arm (attempt+1) plus the admission ladder's own 5 attempts inside each row — the task's evidence intervals match the re-arm cadence. **Why the ack was lost:** the settle-wait (pi queues RPC responses behind in-flight agent work, so a busy turn legitimately outlives the caller's budget) expired after the prompt bytes were already written. **Where the dedupe now lives:** at the FORWARD seam — the bridge's `dedupeKey` admission (`pi_bridge_dedupe.go`, the #2257 ledger), which the admitter's send now keys with the entry's stable `harnessMessageID`.

---

## The fix — three seams, one contract

All three changes are in the delivery path; none touches the oracle's read budget or the ladder's backoff.

### 1. The delivery key rides the send (`sessionstate_pi_wiring.go`, `pkg/agent/pi/seamclient.go`)

`piAdmitter.Admit` threads `SendOpts{DedupKey: messageID}` (the harness message id — immutable across every attempt of the entry's ladders and the terminus's re-arms). The chain is pre-existing plumbing activated, not new wire: `Adapter.deliver` already attaches `cmd["dedupeKey"] = opts.DedupKey` (#2257, design 0076 §7.1) and `Adapter.Send` already short-circuits the synthetic `handled` disposition (`handledMessage()`, no settle wait — rpc.md: "If it is handled, no run started for this prompt"). The seam leg (`SeamBridgeClient.SessionSendAgent`) drops its `_ = dedupeKey` discard and keys the send the same way, closing the class for the workflow leg exactly as the admitter leg was. A re-drive's repeat of an already-forwarded key now no-ops AT THE BRIDGE with the synthetic "handled" envelope; the admitter records metadata, returns admitted-without-correlation-id, and the row resolves ADMITTED — exactly one prompt ever reaches the child.

### 2. The response-lost class keeps its key (`pi_rpc.go`, `pi_bridge.go`)

`piChild.call` types the ctx-deadline-after-write class as `piResponseLostError` (Unwrap keeps the deadline/cancel classifications working). The bridge's admission consult moves to AFTER attach (the ledger is generation-scoped — see 3 — and the generation is only knowable from the live handle), and on `CallRaw` failure it un-admits **only when the forward was never written** (`!isPiResponseLost(err)`): attach failure, encode failure, write failure, child exit all un-admit exactly as before (a first delivery that never reached the child must never poison the key for the TTL — the #2257 anti-pattern, a LOST message acked delivered); a written-but-unacknowledged forward KEEPS the key (the child already holds the command and will answer; the retry no-ops instead of re-prompting). This is the exact contract the #2257 comment always declared, now implemented.

### 3. The key's retention is generation-scoped (`pi_bridge_dedupe.go`)

`bridgeDedupeState` = ledger + child GENERATION. pi's prompt queue is in-memory — a queued prompt dies with its child — so a retained key is evidence only while the generation that received the forward lives. `dedupeLedgerFor(sessionID, generation)` resets the session's ledger on any generation change (crash/respawn, idle reap, release): a re-drive after a respawn legitimately re-prompts (at-least-once survives; a stale key can never silently swallow a message into a dead queue — the LOST-message anti-pattern), and only the duplication dies.

### The fake-seam rig (`pi_fake_test.go`)

The fake child gains the queued-window model: `<entries>/<sid>.defer` arms the window (prompts answer the "queued" disposition and record their text under `<entries>/<sid>.deferred` — the stand-in for pi's in-memory queue, which is why `piFakeRun` clears `.deferred` at boot); `<entries>/<sid>.defer-release` (consumed at the next command) models the turn boundary — every queued text is DELIVERED then, one user entry per prompt the child actually received; `<script>/<sid>.suicide-once` kills the child on its next prompt (the mid-delivery restart); `PI_FAKE_DELAY_CMD`/`PI_FAKE_DELAY_MS` hold one command's answer open past the caller's budget (the ack-loss window). Additive; no existing test reads these markers.

---

## Pins (`user_message_dup_delivery_test.go`, born-red)

- **`TestPiUserMessageRedeliveryQueuedWindowIsExactlyOnce`** — the incident's instance pin at test scale: ONE send, FIVE deliveries of the same entry (the terminus re-arm shape: same entry, attempt+1, a fresh row, a fresh ladder each time), the busy-turn queued window open the whole way, the collapsed admitter budget (`piAdmitterTimeoutBudget = 300ms`) making every settle-wait die after the write. Contract: exactly ONE prompt at the child, exactly ONE user entry in the transcript, every row ADMITTED.
- **`TestPiUserMessageDeliveryExactlyOnceClass`** — the CLASS-level regression pin (the owner's 2026-12-13 addendum): parametrized over the delivery surface — one message × four redeliveries; three messages under an interleaved re-drive storm; two racing duplicate Delivers of the same row (the ledger's `(entryID, attempt)` dedupe collapses them); a mid-delivery child restart (the child dies holding the queued copy; the respawn's re-prompt is the one that lands — at-least-once, never duplicated). Property: exactly one transcript entry per message, no strays, no duplicate ids, one forward per message per live generation, every row terminal-ADMITTED.
- **`TestPiBridgeDedupe_ResponseLostKeepsKey`** — the ack-loss half at the bridge seam: a forward whose bytes were written but whose response never arrived (`PI_FAKE_DELAY_CMD=prompt` + `piCallTimeout = 200ms`) answers the honest 502 and KEEPS the key; the same-key retry no-ops with the synthetic handled envelope; the child saw exactly one prompt.
- **`TestPiBridgeDedupe_GenerationBumpResetsTheLedger`** — the loss guard: a same-generation retry no-ops; after the child dies holding the queued prompt and the policy respawns (a new generation, a second `.boot` line awaited honestly), the re-drive of the ORIGINAL key re-prompts into the new generation — the stale key never swallows a re-drive.

## Evidence

- **Born-red (pins fail on pre-fix production code):** with the five production files (`pi_bridge.go`, `pi_bridge_dedupe.go`, `pi_rpc.go`, `sessionstate_pi_wiring.go`, `pkg/agent/pi/seamclient.go`) stashed and the fake rig + pins in place, `go test ./cmd/workspace-agentd/ -run 'TestPiUserMessageRedeliveryQueuedWindowIsExactlyOnce|TestPiUserMessageDeliveryExactlyOnceClass|TestPiBridgeDedupe_ResponseLostKeepsKey|TestPiBridgeDedupe_GenerationBumpResetsTheLedger'` — ALL FOUR FAIL. The instance pin fails on the incident's own shape: `the dedupe key must bound the child to ONE prompt across every re-drive — got 20` (five deliveries × the ladder's ~4 blind re-prompts each). The response-lost pin fails on the retry minting a second prompt; the generation pin fails on the stale key swallowing the post-respawn re-drive; the class pin fails per-case on sibling entries / lost messages. One test-side edit was required to make the born-red compile possible: the response-lost pin's tautological `isPiResponseLost(fmt.Errorf(...))` self-check (a fix-only symbol in a trivially-true assertion) was folded into the containment assertion's message — the typed class is asserted in-process by the bridge behavior, the wire carries text.
- **Green post-fix:** same command, all four pins PASS (9.652s). Full affected packages: `go test ./pkg/agent/pi/` ok (1.042s); `go test ./cmd/workspace-agentd/ -timeout 1500s` → exactly the 8 documented pre-existing environmental residuals (6 × `pi_spawn_env_2245_test.go` runner-env GH_TOKEN family + 2 × `TestSupervisePiSubprocess` sandbox-signal/port family), verified IDENTICAL on a stashed clean HEAD @ 0d575da0d in the same environment (same set, same reasons) — nothing new, no one-offs. `go build` + `go vet` on touched packages clean.
- **Rebase onto advanced main (worker round 2, 2026-12-13):** origin/main advanced 3 commits (2ab4fbb8c repolint worklog numbers, be15a9522 design 0077, b91cf5f07 design 0078 — ALL DOCS-ONLY: `git diff 0d575da0d..b91cf5f07 -- cmd/ pkg/` is empty), so the branch rebased cleanly modulo COORDINATE.md row-merge (main's two new agent rows kept alongside this lane's row); the worklog was renumbered NNNN → **1390** (main assigned 1388/1389 in the interim). Born-red was RE-VERIFIED against the CURRENT main's production files (stronger than the historical stash): with the five production files checked out from `origin/main` and the fake rig + pins in place, all four pins FAIL (instance pin 31.3s in, class pin 103.6s — the storm grinds the collapsed budget; the set matches the original verification); restored, all four PASS (9.691s). Full agentd suite post-rebase: the SAME 8 residuals (failing tests live in `pi_spawn_env_2245_test.go`/`pi_supervisor_test.go` — both untouched by this branch); `make fmt-check` clean.
- **Assumptions validated independently (not inherited from the salvage):** the transcript evidence re-parsed from the primary artifact (6 verbatim duplicates + 1 quoted follow-up, table above); the `DedupKey` chain traced seam-to-child (`Admit` → `Adapter.deliver`'s pre-existing `cmd["dedupeKey"]` → `bridgeDedupeKeyOf`); the no-op envelope's consumption path (`Adapter.Send`'s pre-existing `dispositionHandled` short-circuit → `handledMessage()` → `Admit` returns admitted); the response-lost window's byte-level position (`piChild.call`'s encode/write arms return before the select; only `ctx.Done` after a successful write types the class).

## Review round 1 remediation (2026-12-13, worker round 2)

The AI reviewer (head 98ffa8502, round 0 of that head) returned CHANGES_REQUESTED with two findings — both legitimate, both fixed:

1. **`correctness` — the generation scoping did NOT hold across release→re-attach** (pi_bridge_dedupe.go:187's claim): the epoch lived in the `supervisedPiChild` struct, which `processPerSessionPolicy.Release` destroys while the bridge's `dedupe` map outlives it — and a fresh supervised child re-numbers from 1, so the retained ledger (stamped 1) collided with the replacement's "generation 1": a re-drive of a retained key no-oped handled WHILE its queued prompt died unlanded with the released child — the exact LOST-message anti-pattern the claim said generation scoping prevents (the reviewer reproduced it by execution; reachable via the idle reap sweep pi_reap.go:245 and the bridge/fleet release pi_bridge.go:305 / pi_fleet_release.go:153). FIX: `processPerSessionPolicy.sessionEpochs` — Release records the released child's last generation; a re-attach's replacement SEEDS its generation past it before start() (the first spawn's ++ lands at seed+1, never a number the released child burned), so the bridge's ledger RESETS on re-attach and the re-drive re-prompts. Fresh sessions still number 1 (unchanged — every existing generation assertion holds). Born-red pinned: `TestPiBridgeDedupe_ReleaseReattachResetsTheLedger` (forward a key under the queued window → same-generation retry no-ops → policy.Release → the re-drive of the ORIGINAL key must FORWARD — prompt count +1, never the handled no-op) — verified RED against the pre-epoch code (the pin fails on exactly the `"deduped":true` swallowed re-drive) and GREEN with the fix.
2. **`test-integrity` — the workflow-leg seam shipped unpinned** (pkg/agent/pi/seamclient.go:569): no test drove the pi-arm `SeamBridgeClient.SessionSendAgent` with a non-empty dedupeKey — a regression dropping `SendOpts{DedupKey: dedupeKey}` would re-open the incident's duplicate class on the workflow leg with all four bridge/admitter pins green (they never traverse this seam). FIX: `TestSeamClient_SessionSendAgent_DedupeKeyRidesTheWire` (the key the caller names is the key the prompt command carries — `lastCommand(sid, "prompt")["dedupeKey"]`), plus the keyless contrast pin `TestSeamClient_SessionSendAgent_NoKeyStaysOffTheWire` (a keyless send carries NO dedupeKey field — the pass-through shape is keyed on absence, never an empty string). Born-red verified: the wire pin FAILS with pre-fix seamclient.go, PASSES with the thread.

Round-1 verification: the full pin set (instance, class ×4 sub-cases, response-lost, generation-bump, release-re-attach) + TestPiPolicy + TestIdleReap families + `pkg/agent/pi` all green; `TestIdleReap` 3× repeat clean. CI note: head 98ffa8502's `Test (-short)` red was `TestIdleReap_BusyChildNeverReaped` failing ONLY on `TempDir RemoveAll cleanup: unlinkat ...: directory not empty` (t.go:1464 — the async fake child writing after cleanup; the test's own assertions passed, and the same code passed full-suite-race and the prior head's -short) — a pre-existing TempDir-cleanup flake class, not diff-related.

## Residual notes

- The bridge TTL (24h) bounds the retained key per session; the generation scope bounds it further (any respawn resets). A long-lived session whose child never restarts keeps keys for 24h — the LRU bound (bridgeDedupeTTL) is unchanged from #2257.
- The class pin's concurrent-duplicate case exercises the ledger's `(entryID, attempt)` dedupe at the auth/ledger seam; the bridge's own map consult is mutex-guarded, so a genuine race (two same-key forwards in flight simultaneously) admits once and the loser no-ops at the ledger — at-most-once per key holds under concurrency.
- The pre-existing 8 residuals are recorded in COORDINATE.md by prior lanes (pi_spawn_env env-sensitivity, TestSupervisePiSubprocess sandbox-signal) — CI-clean, not touched here.

## Salvage note

This fix continues the prior worker's in-flight work (quaint-cathedral-tasks, stream-break casualty @ 08:48): the seven-file uncommitted diff in `/workspace/wt-pi-dup-delivery` was inspected, its assumptions re-validated independently (all held — see Evidence), one born-red-blocking tautology in the new test file was folded, and the work was completed to the deliverable. Nothing was discarded or restarted from zero.
