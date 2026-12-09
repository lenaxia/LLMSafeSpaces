# Worklog: #2257 fix — delivery retries no-op at the pi admitter seam (keyed dedup marker + fail-closed oracle)

**Date:** 2026-12-09
**Story:** tsk-slick-vignette-rockets (project message-delivery-idempotency, epic "Message-delivery idempotency — #2257's redelivery loop")
**Branch:** `delivery-idempotency/fix` stacked from `delivery-idempotency/diagnose` (worktree `/workspace/lls-idempotency` per the parallel-lane directive)
**Status:** Complete — the retry no-ops at the enqueue/agentd boundary; born-red pin mutation-verified; PR open against main
**Evidence gist:** https://paste.thekao.cloud/mike/558077f288e744308c14284ec193a961

---

## Objective

The fix, at the seam the diagnosis story (worklog 1357) named: a delivery retry that arrives after the message's turn completed successfully must NO-OP — a stable message id checked at the enqueue/agentd boundary, so a redelivery cannot mint a sibling message record. The #2257 behavior contract: send → ack → (ack lost) → retry → the retry sees the message already delivered-and-answered → dropped, logged once, never re-enqueued. Mandatory: a born-red pin, mutation-verified (remove the dedup check → the sibling-record incident reproduces at test scale). Also the armed-not-executed restart marker's handling — addressed or explicitly ruled out with evidence.

## The seam (from the diagnosis)

`cmd/workspace-agentd/sessionstate_pi_wiring.go`:

- `:403` — the pi arm discarded the ledger's stable per-entry dedup key (`_ = messageID`): the keyed-dedupe thread starts here.
- `:454-468` — the oracle: a text-scan over the persisted transcript, blind to queued prompts, and FAIL-OPEN on its own unverifiable read (the 120 s-capped `get_entries` against a mid-limbo child errors → the pre-check returned "" → the ladder's re-drive prompted a second turn for a message pi had already delivered-and-answered).
- `pkg/agent/pi/adapter.go:406-431` — the mint site (every prompt mints a fresh entry id; pi has no keyed upsert).

## The fix

1. **The keyed marker (`pkg/agent/pi/deliverykey.go`, new):** pi has no keyed upsert and no client-chosen id on the wire, so the ledger's stable per-entry key (`harnessMessageID(entryID)` — `"msg_"+entryID`, immutable across every attempt of the entry's ladders) rides the only keyed channel pi persists: the prompt TEXT. `WithDeliveryKey` appends `[lls-delivery-id: msg_<entry>]` as one trailing line; the oracle scans the transcript for that exact line — a redelivery of the SAME entry resolves onto its own prior write no matter what text it carries, how old the write is, or how many same-text entries other deliveries left around it (the #2257 mint window). Distinct entries carry distinct keys: one entry's marker never matches another's.
2. **The admitter (the seam, `sessionstate_pi_wiring.go`):** `Admit` now threads `messageID` into `pi.WithDeliveryKey` (the `_ = messageID` discard is gone), and the oracle (`piResolveAdmittedEntry`) runs the keyed scan FIRST — unwindowed (any hit is this row's own prior landing). The dedup-drop is logged ONCE per resolved redelivery (`sessionstate: pi admit dedup — redelivery dropped (already delivered-and-answered)`, with the session, the stable key, and the ORIGINAL entry's durable id) and the admission returns that id — the row resolves ADMITTED on the original entry: at-least-once delivery, at-most-once prompting.
3. **Fail-closed (`errPiAdmitUnverifiable`):** a `GetHistory` error that is NOT a gone session is UNVERIFIABLE, and unverifiable fails CLOSED — the admission hands the attempt back to the retry ladder instead of prompting blind (the pre-fix contract failed open here; every re-drive inside the blind window minted another prompt). A gone session (`agent.ErrSessionNotFound`) stays a definitive absence (a first admission into a session pi has not created must still prompt). The legacy windowed text-scan remains as pass 2 (pre-marker writes of an upgraded pod, and the crash-window discipline).
4. **The cross-layer rule (`pkg/agent/pi/sessionfile.go` `verifyScan`):** the API-side verifier's file scan strips exactly one trailing marker line before its exact-match — an agentd-delivered (marker-carrying) entry must read as the BARE delivery text's delivery, never as absence (absence re-arms the outbox and re-sends: the duplicate class one layer up).
5. **The fake's read-failure arm (`pi_fake_test.go`):** the `.entriesfail` knob — while the file holds a positive count, `get_entries` answers the failed envelope and decrements: a test arms exactly N blind reads (the layer the diagnosis identified — the oracle's own read failing), and the (N+1)th read recovers.

## The born-red pin (mutation-verified)

`cmd/workspace-agentd/admission_redelivery_2257_test.go` — `TestPiRedeliveryAfterAnsweredTurnNoOps`, the incident's chain at test scale against the production wiring (the authority, the ledger ladder, the terminus re-arm shape): one Deliver (the send) → the wedged per-session script (no events — the settle-wait blocks, the collapsed 600 ms admitter budget expires: the ack never lands on the row) → the turn is answered in the transcript (the fixture's answer-side truth) → the read-failure arm blinds the first ladder (8 blind reads: attempts 2-5, the store-evidence read + the oracle's scan each) → attempt-1's row FAILs → the re-drive (the same entry, attempt+1, a fresh row — the outbox terminus's re-arm shape), armed with the read-failure window, then the read recovers. Assertions: the transcript gains ZERO new user records (exactly one — the send's own), one prompt command at the child total, exactly ONE dedup-drop logged (carrying `msg_entry-2257a` and the ORIGINAL entry id `fp1` — the keyed marker's correlation), and the re-driven row resolves ADMITTED on the original entry.

**Mutation (the dedup check removed — the keyed scan in `piResolveAdmittedEntry` disabled):** the re-drive re-prompts per ladder attempt → `expected: 1, actual: 5` at the sibling-mint assertion — five sibling user records, the live #2257 incident (one send, ten redeliveries, each a fresh message record) reproduced at test scale. Restore is green. (One pin iteration on the way: the settle window — one ladder-cycle's worth of time before the invariant assertions — so the mutation's siblings are all inside the asserted window and the RED line is the sibling count itself, not a downstream row-resolution timeout.)

## Suites + lint (this branch, /workspace/lls-idempotency)

- `go test ./pkg/agent/pi/...` — ok.
- `go test ./api/internal/handlers/...` — ok (the VerifyDelivery consumers' suite).
- `go test ./cmd/workspace-agentd/ -count=1 -timeout 1800s` — 8 failures, ALL pre-existing environmental (the spawn-env/supervisor tests read this sandbox's live env): identical set on the clean base with the changes stashed (the evidence gist §3). Minus those, WITH the change: `ok 463.000s`.
- `gofmt -l` clean; `go vet` clean; `golangci-lint run` (CI's pinned v2.13.1) — 0 issues.

## The armed-not-executed restart marker — explicitly ruled out (with evidence)

The diagnosis (worklog 1357 §4) ruled the `env_secrets_changed` marker trigger context, not mechanism: the loop recurred at 06:19–06:23 under `oom`/`health_watchdog` markers, and reproduced under control with ONLY a long busy turn — no secrets event anywhere in the repro chain. Code-path evidence on this branch: the restart-reason marker is a supervisor-side, boot-time-consumed attribution diagnostic — written at decision time (`managed_process.go:297` crash, `oom_detection.go:94` oom, `healthz_cache.go:546/580` watchdog, `admission_watch.go:358` prompt-path wedge, `secrets.go` via `classifySecretRestartReason`), read and DELETED one-shot at the next agentd process boot (`restart_reason.go` `logRestartReason`), stale-dated past 10 min (`restartReasonStaleThreshold` — logged Debug with an attribution caveat; `restart_reason.go:106-120` documents the known limitation). The sessionstate delivery/admission path never reads it — the only marker the delivery path knows is the new keyed delivery-id line. The "armed-but-not-executed" state is a one-boot diagnostic limbo (a stale log line at worst), not a state any delivery can be poisoned by: no mixed-generation message state is reachable through it, so there is nothing to fix in the marker for #2257. The mixed-generation state in the incident was the long-turn backlog's symptom, cured by the same seam — the fail-closed + keyed dedup stop the re-drive storm that kept the session busy past the deferred restart's window.

## Artifacts

- PR against main, `Closes #2257`: branch `delivery-idempotency/fix`
- Evidence gist: https://paste.thekao.cloud/mike/558077f288e744308c14284ec193a961
- Diagnosis (the seam's source): worklog 1357; issue comment https://github.com/lenaxia/LLMSafeSpaces/issues/2257#issuecomment-7543210069

## Review round 1 (PR #2260) — CHANGES_REQUESTED, one finding, fixed

The AI reviewer's verdict on the first head (a236126b5): the core fix sound, the mutation red-check independently reproduced locally (`expected: 1, actual: 5`, the claimed signature), the diagnosis citations validated — one finding (`robustness`, rule:4):

**The finding:** the keyed delivery marker rides unparsed into the session-list title fallback. `firstUserText()` (pkg/agent/pi/sessionfile.go) renders the first user entry's `textContent()` verbatim, the only marker-strip site in the codebase was `verifyScan` (the equality oracle), and the API creates every session untitled — so every untitled pi session's list title would render the internal `[lls-delivery-id: msg_<entry>]` line until a user renames. The title is an unintended consumer the cross-layer contract's surface enumeration missed.

**The fix (born-red, the same discipline as the primary pin):**

1. Pin first — `TestFirstUserTextStripsDeliveryKey` (pkg/agent/pi/sessionfile_test.go) against the pre-fix head: RED, `title fallback text: "remember the number 42\n\n[lls-delivery-id: msg_1732cafe…]" want the bare delivery text` — the finding reproduced at test scale.
2. The strip — `firstUserText` now calls `stripDeliveryKeyLine` before the rune-safe truncation. The strip is the TITLE path ONLY and is documented in code at the site: `translateEntries`/`GetHistory` keep the marker byte-intact (the admitter's keyed oracle scans that text — stripping there would reopen #2257's duplicate class), and `verifyScan` keeps its own strip at its equality site. The pin's second assertion holds the cross-layer rule in place: the transcript translation of the same scanned file must still carry the marker byte-intact.
3. GREEN — the pin passes; `go test ./pkg/agent/pi/` ok (0.340s), `go test ./pkg/agent/` ok, and the primary #2257 redelivery pin `TestPiRedeliveryAfterAnsweredTurnNoOps` re-run ok (11.91s — the oracle's channel is untouched). `gofmt`/`go vet` clean; `golangci-lint run` (CI's pinned v2.13.1) — 0 issues.

**CI triage on the round-1 run (two red jobs, neither from this change):**

- `Origin plugin freeze pin` — the runner received a shutdown signal mid-run (exit 143, killed at 10:05:27), and the SAME job fails on main's own latest merge run (48229748352, the #2256 merge, head 41c5d97): the known opencode-pin flake (#2255's rollback subject). This change touches no opencode surface.
- `Test (-short, with coverage)` — one test, `Test1732_ReArmSparesIdleWorkspaces_D1BHolds` (api/internal/handlers). In the SAME CI run, the full race-detector suite passed that package (`ok … api/internal/handlers 239.823s`), and the test passes locally on this head (0.37s, `--- PASS`). A timing flake of the D1-B boundary pin, not a regression.

**Round-1 verdict: APPROVED** (review run 48369870831, head c4c7934f4). The reviewer independently confirmed the finding fixed (`firstUserText` strips before truncation; title-path-only verified by tracing `title()` → adapter.go:194 ListSessions as the sole consumer; `translateEntries`/`GetHistory`/`verifyScan` keep their byte-intact/equality-site contracts), re-verified the pin born-red locally with the exact RED line, and reported no new findings. Review decision on PR #2260: APPROVED.

---

## Reclaim + independent re-verification (attempt 2, 2026-12-09 19:20Z–19:51Z)

The prior attempt completed the PR work (the fix, review rounds 0–2, the docs commits through `b76ab8e4a`) but the worker session was OOM-killed at 18:57:37 (restart reason `oom`) while watching CI land; the claim lapsed, the board marked the attempt failed at 19:19:05, and the story re-served. Nothing in-flight was lost — the worktree was clean at the pushed head — only the board bookkeeping (the criteria check-off) was pending. This attempt re-verified everything independently before closing the bookkeeping:

- **Pin green:** `TestPiRedeliveryAfterAnsweredTurnNoOps` PASS (11.92s) and `TestFirstUserTextStripsDeliveryKey` PASS; `go test ./pkg/agent/pi/... -count=1` ok (0.425s).
- **Mutation re-run (the criterion's red check):** keyed dedup scan disabled (`if line := pi.DeliveryKeyLine(messageID); line != "" && false`) → RED at `admission_redelivery_2257_test.go:207`, `Not equal: expected: 1, actual: 5` — the sibling-record incident at test scale, the exact claimed signature; restore → green (`ok 11.945s`), `git diff` empty.
- **Suites:** `api/internal/handlers` ok (119.5s); the full `cmd/workspace-agentd` run carries the 8 known environmental failures (spawn-env/supervisor tests reading this sandbox's live env) — this attempt reproduced the IDENTICAL 8-test set on a detached clean-base worktree at `origin/main` (the base fails them too, 133.5s), and CI's full race-detector suite is green on this head; the #2257 pin and every non-environmental test pass.
- **Lint:** `gofmt -l` empty; `go vet` clean; `golangci-lint` v2.13.1 (CI's pin, `GOBIN=/tmp/gobin go install …@v2.13.1`) — 0 issues on the affected packages.
- **PR #2260 at `b76ab8e4a`:** reviewDecision APPROVED (round-2 review run 48374098830, zero open findings); every check green except "Origin plugin freeze pin" — exit 143, "The runner has received a shutdown signal" mid-run (job 148554678632), the same infra-flake class triaged in round 1; this change touches no opencode surface.

The evidence gist gained §8 carrying the same record: https://paste.thekao.cloud/mike/558077f288e744308c14284ec193a961
