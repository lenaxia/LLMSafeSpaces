# 2026-12-25 — /compact's silent failure surfaces typed + the compaction's execution renders (#2469)

Lane: issue #2469 (the /compact family — the orchestrator's two-mechanism dispatch: the busy branch's detached fire fails silently to the user, and the compaction's execution has no UI indicator) · worktree `/workspace/wt-compact` · branch `fix/compact-silent-failure-indicator` off origin/main @ b8544d7fa · 2026-12-25

## The defects (both found first-hand at the charter's sites)

**Mechanism 1 — the detached fire's swallow.** `cmd/workspace-agentd/compact.go`, `compactSession`'s busy branch (`sessionStatusSaysBusy` arm): the `SessionSummarize` fire ran DETACHED in a goroutine whose failure surfaced ONLY as `logger.Warn("compact: background summarize failed", ...)` — while the caller's /compact had already been answered "scheduled". The 2026-12-07 claret-persimmon finding's exact shape (the refusal drowned in a sidecar WARN; the file's own comment warned about it). The SECOND swallow site, same shape: `compact_pi_boundary.go`'s watcher (`pollOnce`'s fire failure → "compact: pi boundary compaction failed" WARN — the caller already holds "scheduled", so the WARN was the only reach).

**Mechanism 2 — the invisible execution.** `frontend/src/components/chat/slashCommands.ts:80` notifies "Compaction requested — runs when the current turn ends (or now if idle)." — and nothing after. The notice itself auto-dismisses after 4s (`Composer.tsx` commandNotice's timer). The compaction executes invisibly (the owner: "sometimes I don't see any indication that compaction is happening"). Survey confirmed the gap is total: no COMPACTING arm anywhere in the frontend (the ABI's `SESSION_STATUS_COMPACTING = 5` is generated but unread; `SessionActivityProvider.tsx:597` seeds busy from `busy`/`active` only; the ChatPage contract switch has no compacting arm); the existing compaction surfaces are post-hoc only (the S36.4 >50%-context-drop banner; the typed `compaction-record` history card that renders only after completion).

## The fix — ONE typed surface, ONE indicator, both arms

### Mechanism 1: the fire's outcome is a typed fact on the session's live surface

The emission seam is the authority's **`PublishNotice`** (`sessionstate/authority.go:1437`) — the ONE platform-authored typed emission API, purpose-built by the 2026-12-13 429-retry-visibility incident for exactly this class ("must be visible and intentional on the session surface, never a silent hang"). `applyLocked` seq-assigns, projects, fans out one live `EVENT_TYPE_PART_END` frame; `wireEvent`'s emission-surface translation keys the frame with the platform phrase (harness id additive) so the frontend fold joins it (the #1817/#2469 emission rule).

- **Why a notice part and NOT `EVENT_TYPE_ERROR`**: the B2 vocabulary's ERROR arm is a SESSION-state transition — the fold clears busy and marks the record `SESSION_STATUS_ERROR` (`projection.go:359`), the notifier mirrors it (`session_notifier.go:753-760`), and `settleKindOf` maps ERROR settles to notify events — a compaction failure would fabricate a session error state and fire an error settle for a turn that actually succeeded. PublishNotice's own contract states the rule ("no synthetic turn-end emission"; "synthetic busy is forbidden — the busy truth is harness-attested"). The notice part carries the typed fact WITHOUT disturbing the busy truth — the exact shape the 429 wait rides.
- **`cmd/workspace-agentd/compact.go`**: package var `compactNoticePublisher` (late-bound, the `piFreshSessionStatuses`/`notice429` posture — the authority exists only after the wiring constructs it) + `compactTypedNotice(sessionID, id, text)` (nil-publisher-inert) + the id constants `compact-start` / `compact-done` / `compact-failure` (upsert-stable per session — a repeated compaction REPLACES the state part rather than stacking transcript noise). The busy branch's goroutine now publishes `compact-start` ("Compacting session history…") before the fire, `compact-failure` ("⚠️ Compaction failed: <verbatim>") on error — the WARN stays as the audit trail — and `compact-done` ("Session history compacted.") on success. The synchronous idle branch publishes the same lifecycle around its fire.
- **`cmd/workspace-agentd/compact_pi_boundary.go`**: `pollOnce` publishes start before `w.fire`, failure/done after — the pi watcher's fire is the second swallow site, closed by the same surface.
- **Both wiring constructors** assign the publisher beside the 429 sink's identical late-binding: `sessionstate_wiring.go` (`newStateAuthority`, after `notice429 = a.PublishNotice`) and `sessionstate_pi_wiring.go` (`newPiStateAuthority`, after `seam.notice429 = a.PublishNotice`).
- **Scope honesty**: the pi watcher's timeout/drop exits stay WARNs — `compact_pi_boundary.go` documents them as the operational posture (a dropped queue means the session left the status bridge — deleted; there is no session surface left to notify). The FIRE failures (both arms) are the promise-breaking shape this lane closes.

### Mechanism 2: the execution indicator rides the typed surface

`frontend/src/pages/ChatPage.tsx`:

- **State**: `compactionInProgress` (page-local, beside `compactionDetected`; reset in the session-switch effect — the S36.4 idiom). Live-episode scope, noted honestly: a switch away mid-compaction loses the banner (the completion's typed record still lands in the transcript when history catches up; a reload during the window re-derives nothing — the notice frames are live-episode by design, the 429 precedent's contract).
- **Ingestion**: the `PART_START`/`PART_END` arm of `handleContractABIEvent` gains the id gate BEFORE `confirmSessionBusy` — `compact-start` → present; `compact-done` → cleared; `compact-failure` → cleared AND `setSessionErrors` with the part's verbatim text (the ⚠️ error surface, the B2 live failure arm's shape; the text rides `part.payload.case === "text"` — the oneof accessor, first-hand verified: the bare `part.text` field is absent on the generated class and the fallback line rendered instead). The early-return is load-bearing: a compaction notice on an idle session is NOT a turn — falling through would latch busy on every compaction notice (the false-busy class). The ordinary-part arm is untouched (pinned exactness by the guard pin).
- **Render**: a spinner banner in the existing banner stack, directly above the S36.4 completion banner (the same `border-b border-blue-500/30 bg-blue-500/10` idiom, `role="status"`, `data-testid="compaction-indicator"`, the in-tree `Spinner`): **start → present; completion → cleared; failure → cleared + the failure surfaced** — the charter's lifecycle verbatim.

Deliberately unchanged: the /compact slash arm (its notify is correct and pinned), the status channel (the harness's `compacting` vocabulary is real but unreliable as the indicator's sole basis — whether each pinned harness flips status during a queued/queued-then-boundary summarize is not verifiable in the sandbox; agentd must not synthesize status; the notice channel is fully under agentd's control on both arms).

## Born-red A/B per #2416 (executed first-hand, both directions)

**Go** — `cmd/workspace-agentd/compact_2469_test.go` (NEW, 4 pins over the real loopback seam + the scripted pi watcher):

- `TestPin_2469_CompactBusyFireFailure_SurfacesTypedNotice` — busy target + failing `SessionSummarize` → "scheduled" answered, then `compact-start` + `compact-failure` with the verbatim error ride the fired session; NO done part on failure.
- `TestPin_2469_CompactBusyFireSuccess_PublishesLifecycle` — start → done, no failure.
- `TestPin_2469_CompactIdleFailure_SurfacesTypedNotice` — the idle branch's typed error return AND the surface notice (every other watcher sees it; the caller alone was the pre-fix reach).
- `TestPin_2469_PiBoundaryFireFailure_SurfacesTypedNotice` — the scripted watcher's failed fire publishes the typed failure (never the WARN alone); the success arm pins start → done.

Pre-fix (production files stashed, pins kept): **BUILD-FAIL — `undefined: compactNoticePublisher` / `undefined: compactNoticeStart` …** (the emission seam's ABSENCE is the swallowed-WARN shape itself — the #2495 build-fail-as-RED precedent). Restored → 4/4 GREEN (`-run 'TestPin_2469'`: ok 0.085s). During the pi pin's first run the scripted watcher needed `fresh` bound (nil resolves the production control-socket probe → fail-closed hold → pollOnce returns false) — the watcher struct's documented scriptability, not a production defect.

**Frontend** — `frontend/src/pages/ChatPage.compactionIndicator.2469.test.tsx` (NEW, 5 pins, the `ChatPage.context.test.tsx` capture harness: mocked `useContractStream` options captured, `PART_END` events fired via `onEvent`):

- start → the indicator is present; done → cleared; failure → cleared AND the verbatim failure visible on the ⚠️ surface; the notice arms never confirm busy (counter-pinned); an ordinary `PART_END` never drives the indicator and DOES confirm busy (the id gate's exactness — this pin is a GUARD, green pre-fix by construction, classified honestly like the #2464 lane's floor-parity pin).

Pre-fix (ChatPage.tsx stashed): **4 RED / 1 guard-green**. Post-fix: **5/5 GREEN**. Full A/B re-recorded against the final pin file (the harness gained `ThemeProvider` — the error-part render path's `useTheme` — and a function-returning `useConfirmSessionBusy` mock after the first run's two harness bugs).

## Gates (all green, first-hand)

- Go: `gofmt -l` clean; `go vet ./cmd/workspace-agentd/` clean; `golangci-lint run cmd/workspace-agentd/` → **0 issues**; focused families green (`-run 'Compact|CompactSession|PiBoundary|AuthorityAct'` → ok 6.8s, the pre-existing busy-schedule/incapable-arm/phrase-resolution pins intact alongside the new family); `go run ./cmd/repolint` → **all checks passed** (the G4 coverage gate — the manifest untouched; the new pins ride the default `./...` lanes, no enumerated-item change).
- Frontend: `tsc --noEmit` clean; `eslint` clean on the touched files; the full vitest suite **273 files / 3033 tests** with ONE expected failure — `ChatPage.hookcount.test.tsx`'s hook-count stability pin (85 → 86: the indicator's new `useState`), **consciously bumped** per that pin's own discipline (the #2446 precedent), then the ChatPage neighbor set (context/sse/reconnect/hookcount/Composer.slash/slashCommands.wiring) 75/75 green and the #2469 pin file 5/5.
- Honest scope: the full `cmd/workspace-agentd` suite was not run locally end-to-end (the sandbox's 600s+ package budget under the loaded PVC; CI's race/coverage legs run it on the PR — the focused families + the package's clean build/vet/lint are this lane's local evidence).

## Sandbox notes (no repo file touched for any)

- The PVC hit 100% mid-run (the recorded #2480-D4 class): `/sandbox-cache/gotmp` full → `GOTMPDIR=/tmp/opencode/gotmp-2469`, `GOCACHE` borrowed from the landed #2495 lane's warm cache (`/tmp/opencode/gocache-2495` — content-addressed, safe to share); stale duplicate `node_modules` trees freed from three clean, LANDED-lane worktrees (`wt-kebab`, `wt-2469b`, `wt-g3` — `git status` verified clean on each first, ~1.8G recovered, restorable via `npm ci` or a symlink to `wt-g2`, whose `package-lock.json` hash `1f9a7db1…` matches this tree's byte-for-byte). `frontend/node_modules` here is a symlink to `wt-g2`'s tree (the recorded lanes' sharing practice).
- Two scratch-debug artifacts (a `console.log` probe + a `slice(-3000)` variant) lived in the pin file during the failure-surface debugging and are REMOVED from the committed file.

## Files

`cmd/workspace-agentd/compact.go` (the typed surface + both opencode branches), `cmd/workspace-agentd/compact_pi_boundary.go` (the watcher's fire), `cmd/workspace-agentd/sessionstate_wiring.go` + `cmd/workspace-agentd/sessionstate_pi_wiring.go` (the late-bound publisher), `cmd/workspace-agentd/compact_2469_test.go` (NEW, the Go pin family), `frontend/src/pages/ChatPage.tsx` (state + gate + reset + banner), `frontend/src/pages/ChatPage.compactionIndicator.2469.test.tsx` (NEW, the frontend pin family), `frontend/src/pages/ChatPage.hookcount.test.tsx` (the conscious 85→86 bump), `CHANGELOG.md` ([Unreleased] → Fixed), `worklogs/NNNN_2026-12-25_2469-compact-silent-failure-indicator.md` (NEW), `COORDINATE.md` (the claim row).
