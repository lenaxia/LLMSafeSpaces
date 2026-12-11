# Worklog: #2273 fix — the delivery key rides message metadata, not the prompt text (the #2257 marker retired)

**Date:** 2026-12-11
**Story:** issue #2273 (the #2257 delivery-idempotency marker's token cost, UX leak, and optimistic-match break)
**Branch:** `fix/delivery-metadata` from `origin/main` (worktree `/workspace/lls-tla-impl`)
**Status:** Complete — the prompt is the delivery's bare text byte-exact; the key rides a durable metadata record; born-red pins mutation-verified; PR open against main
**Evidence gist:** https://paste.thekao.cloud/mike/a343f0c637c44d0e89cd1a3be246638b

---

## Objective

The #2257 idempotency fix embedded the ledger's stable per-entry key as a trailing `[lls-delivery-id: msg_…]` marker line inside the prompt text (`pi.WithDeliveryKey`) — the only keyed channel pi's pinned wire persists. Three regressions from one marker (the issue's triage):

1. **Token cost** — the line rides every replay into model context (~30 tokens of internal plumbing per message, forever).
2. **UX leak** — the line IS the persisted body the chat renders; the user sees the marker in their own bubble.
3. **Optimistic-match break** — the frontend identity-keys its optimistic bubble against the persisted body; the mutated body never matched, so the optimistic bubble and the annotated persisted message rendered side by side (the duplicate-message regression the operator's clarification named).

The fix: the body is never mutated (the optimistic match works, one bubble, the LLM sees only the user text), and the key rides message **metadata** — the admitter's `messageID` field plus a durable delivery-metadata record. The #2257 idempotency (a duplicate delivery no-ops) must keep working.

## The mechanism (the direction call the adjudication asked for)

The issue's sketch ("the pi entry stores it in its metadata — the JSONL record's fields, not the `parts[].text`") is not implementable on the pinned pi wire **as a pi-side write**: the prompt command is `{type, message}` + optional `streamingBehavior`/`images` (the drift-gate manifest, `pkg/agent/pi/testdata/rpc_surface.json`, piVersion 1.8.0) — no client-chosen id, no metadata field; pi persists the user entry it was given, nothing more. The direction that IS implementable (the operator's clarification: "all three are solved by the same fix — move the delivery key to message metadata. The body is never mutated"):

- **The key as a separate field alongside the text**: it already flows as the admitter's `messageID` parameter — the opencode leg's wire-id shape, invisible to the model and the chat body. #2257's real seam (the `_ = messageID` discard) stays threaded.
- **A durable metadata record the admitter itself owns**: `pi.DeliveryLedger` (`pkg/agent/pi/deliverykey.go`) — one JSONL file per session (`<platform>/pi-delivery/<session>.jsonl`, the same PVC plane as the WAL ledger and the seq cursor, so the records survive the agentd restarts the delivery ladder exists for), ONE WRITE-ONLY APPEND per admission: `{deliveryKey, text, at}` — the JSONL entry's fields, never `parts[].text`. No wire read is added to the admission path (the oracle's own read remains the only transcript touch — this matters: an extra read would have shifted the #2257 pin's blind-read accounting; the first design iteration had exactly that bug and the pin caught it).
- **The oracle** (`piResolveAdmittedEntry`) pass 1 — the keyed metadata scan: a re-drive finds its key's record, then resolves its own prior landing as the FIRST user entry carrying the record's text at/after the record's admission-start — unwindowed (the record can only exist because an admission for THIS key issued a prompt) and collision-free (a later same-text landing is another delivery's — the per-session single-flight serializes admissions). Pass 2 (the windowed text scan, now bare-to-bare) remains the fallback: a record that could not be written, a pre-#2273 write, an agentd death between prompt and record. The #2257 fail-closed read posture is untouched; a gone session is still definitive absence.
- **The strips are gone, and none may be invented**: `WithDeliveryKey`/`DeliveryKeyLine`/`stripDeliveryKeyLine` removed; `verifyScan` and the title fallback compare/render the user's text directly. A user who literally types a marker-lookalike line keeps it — delivered, served, titled verbatim (the pre-fix strips ate exactly that text and misread the delivery as absence → re-arm → re-send). The mixed-generation cost is honest and bounded: pre-#2273 sessions' marker-carrying entries render their historical markers verbatim (as they did before), and an in-flight old delivery re-checked post-upgrade re-sends once, landing a clean entry — one-shot per in-flight row at upgrade time, never a steady-state class. The alternative (a read-side legacy strip) would eat user-typed marker-lookalikes — pinned against.
- **Session deletion forgets the records** (the actor's DeleteSession arm — pi unlinks the session's `.jsonl`; the keyed records of that session's landings are dead weight otherwise; best-effort, ids never reuse).

## The born-red pins (mutation-verified)

- **`TestPiAdmissionTextSurfacesAreBare`** (`cmd/workspace-agentd/delivery_metadata_2273_test.go`) — the #2273 pin proper: one delivery through the production wiring (authority + ledger ladder + admitter seam + the fake child), then every surface that carries the message is asserted byte-exact against the bare text: the persisted user entry (what pi replays into model context — the token bug), the served transcript's user message (the body the frontend identity-keys — the duplicate-render bug), and the prompt the child received (the model-confusion bug). Plus the metadata channel's positive pin: the record for `msg_entry-2273a` exists, carries the bare text, and the oracle resolves the row BY THE KEY. Born-red pre-fix: the persisted entry read `"Hi\n\n[lls-delivery-id: msg_entry-2273a]"` (the RED line in the gist).
- **`TestPiRedeliveryResolvesByDeliveryKeyMetadata`** (same file) — the keyed-correlation pin: two same-text user entries (`fp1` = this entry's landing, `fp2` = a sibling's, newer), the metadata record for this entry's key, and the oracle resolves **fp1** (its own prior write), never the newest same-text sibling. **Mutation A** (pass 1 disabled): RED, `expected: "fp1", actual: "fp2"` — the same-text-collision class, the exact claimed signature. The #2257 no-op pin stays green under this mutation (pass 2 holds the no-op; pass 1 owns exactness — different guarantees, separately pinned).
- **`TestPiRedeliveryAfterAnsweredTurnNoOps`** (the #2257 pin, `admission_redelivery_2257_test.go`) — unchanged contract, updated comments: the lost-ack redelivery no-ops (zero new user records, one prompt command, exactly ONE dedup-drop logged carrying `msg_entry-2257a` and the ORIGINAL entry `fp1`), now resolved by the keyed metadata pass first. **Mutation B** (the whole oracle disabled): RED, `expected: 1, actual: 5` — five sibling user records from one send, the live #2257 incident at test scale (the exact signature worklog 1358 claimed). Restore → green.
- **`TestUserTextIsNeverStripped` + `TestVerifyScanMatchesBareEntryDirectly`** (`pkg/agent/pi/delivery_metadata_2273_test.go`) — the no-strip rule: a user's marker-lookalike line survives the equality oracle (delivered, not absence), the transcript, and the title verbatim; the bare entry matches the bare text directly. Born-red pre-fix: `(false,true,<nil>)` — the strip ate the user's line.
- **The `DeliveryLedger` mechanism pins** (`pkg/agent/pi/deliverykey_test.go`): record/lookup round-trip (the key rides the entry's fields), newest-wins re-binding, the defensive scan (undecodable lines skipped), the degraded shapes (nil ledger, unresolvable dir → clean misses, never admission errors), and the session-id path-safety guard (the charset every Transport id passes).

## Suites + lint (this branch, /workspace/lls-tla-impl)

- `go test ./pkg/agent/pi/... -count=1` — ok (0.39s); `go test ./pkg/agent/... -count=1` — ok.
- `go test ./api/internal/handlers/... -count=1` — ok (89.8s; the VerifyDelivery consumers' suite).
- `go test ./cmd/workspace-agentd/ -count=1 -timeout 1800s` (~585s) — 8 failures, ALL pre-existing environmental (the spawn-env/supervisor tests comparing this sandbox's LIVE env — `PI_*`, `KUBERNETES_*`, mise shims): the IDENTICAL 8-test set was reproduced on the clean `origin/main` worktree BEFORE the change (the same class worklog 1358 documented; one representative's diff quoted in the gist). Every delivery/admission/history pin family green.
- `gofmt -l` clean; `go vet` clean; `golangci-lint run` (CI's pinned v2.13.1) — 0 issues.

## Design iterations the pins caught (recorded for the next seam of this class)

1. **A read-on-the-error-path design broke the #2257 pin's read accounting**: the first shape learned the entry id via a post-prompt `GetHistory` (SendAsync's correlation pattern) — one extra wire read per failed admission, which consumed one of the pin's armed blind `get_entries` and let the first ladder resolve ADMITTED instead of FAILING. The fix's final shape is WRITE-ONLY at admission time (the record carries the delivery's own truth: key, bare text, admission start) and defers ALL correlation to the oracle's already-spent read. Lesson: any new read on the admission path shifts the fail-closed ladder's budget — the #2257 pin's blind-read arithmetic is a tripwire for exactly that.
2. **The fake's `"parent"` vs pi's `"parentId"` entry field**: planted transcript fixtures written with the fake's field name drop off the active branch (nil `parentId` = a root, so the second planted entry orphaned the first). The keyed pin caught it (`GetHistory` returned one message, not two). Planted fixtures must use the REAL pi field name (`parentId`), like `piAuthAppendAssistantEntry` always did.

## Artifacts

- PR against main, `Closes #2273`: branch `fix/delivery-metadata`
- Evidence gist: https://paste.thekao.cloud/mike/a343f0c637c44d0e89cd1a3be246638b (born-red, mutations A/B, suites, lint, the mechanism)
- CHANGELOG: the [Unreleased] section's #2273 entry
