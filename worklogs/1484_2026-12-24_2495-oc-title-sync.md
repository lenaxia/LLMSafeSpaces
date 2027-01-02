# Worklog: opencode sessions' titles sync to the platform records (the title-bearing session-record family at every translation seam)

**Date:** 2026-12-24
**Session:** #2495 fix lane (orchestrator-dispatched, worktree /workspace/wt-titles on fix/2495-oc-title-sync off origin/main @ 179c7e073)
**Status:** LANDED TO REVIEW (never self-merge — the review lane owns the merge)

---

## Objective

The owner-reported defect: the session/workspace title names are not updated in the UX for opencode sessions. The title sync was asymmetric by harness — the pi adapter syncs titles (`pkg/agent/pi/adapter.go:254` `s.Title = sum.title()` in ListSessions, plus the `EventSessionUpdated{Title}` contract emission in `pkg/agent/pi/client_events.go`), while the opencode adapters carried ZERO title handling in their event translations. The v1-era sync (worklog 0044, the frontend `useSessionTitle` poll) predates the session-state authority; the 2.x-era live plane needs the titles flowing through the ABI chain end to end.

## The root cause (traced first-hand, hop by hop)

The live title chain is: opencode SSE `session.updated`/title-bearing frames → the pod's SSE tracker (`t.onRawEvent`, every frame, pre-dialect) → `authority.Ingest` → `opencode.ABITranslator.Parse` → ABI `EVENT_TYPE_SESSION_UPDATED` (fanout carries `evt.Session.Title`) → two consumers: the API's usagestream consumer (`Bridge.SessionTitle` → `persistSessionMeta` → `sessionIndex.UpsertTitle` — the DB platform record) and the API-proxied contract stream (`/contract-events` → the browser fold → ChatPage's SESSION_UPDATED handler → `updateSessionsCache` — the sidebar's live name, no reload, the #2469 repaired plane). Downstream of the translator, EVERY hop was already title-wired (the projection's `rec.title` assignment, the consumer's `s.GetTitle() != ""` guard, the bridge, the index upsert). The owning defect was at and above the translation seams:

1. **The 2.x headline (the stale-title shape):** opencode 2.x fires a title change as `session.renamed` with `data: {sessionID, title}` — verified against the repo's own `openapi-2.4.5.json` fixture (`components/schemas/session.renamed.data`) and the known-types pin (`wire_v2.go` `session.renamed` in `knownEventTypesV2`). `ABITranslator.Parse` had NO case for it → the frame fell to the default arm and dropped → no ABI event, no fanout, no bridge, no index upsert → the record's title never lands on the 2.x fleet (the current pinned binaries).
2. **The V1 store surface (the title-less record shape):** the durable event store version-suffixes the record pair (`session.updated.1` / `session.created.1` — the captured 1.18.35 taxonomy; `wire.IsSessionUpdated`'s documented tolerance exists precisely for this), but `Parse`'s literal `case "session.created", "session.updated":` missed the suffixed forms → store replays could never seed a title.
3. **The adapter surfaces (the grep-verified zero):** `translateSSEEvent` (adapter.go, V1) and `translateSSEEventV2` (adapter_v2.go) mapped `session.updated` → `EventSessionUpdated` WITHOUT extracting the payload's title — the contract frames rode bare (no `Session`), so nothing consuming the contract stream could learn a title. (`adapter_v2.go:109`'s `Title: info.Title` is the LIST/row mapping — `sessionFromInfoV2` — never the event translation; the issue's "no Title assignment" claim is precise for the event seams.)
4. **The sync's seam's read half:** `SessionSeed` had no Title field at all — both legs' store readers performed the title read and dropped it at the seed (`opencodeStoreReader.SessionStates` read `agentd.SessionInfo.Title` and built seeds of `{Status, LiveBusy}` only; `piStoreReader` read the pi adapter's ListSessions rows — which DO carry `sum.title()` — and dropped them identically). Every boot reseed / stall-wake reseed rebuilt the projection records TITLE-LESS.
5. **The projection's wipe hazard:** the fold's `rec.title = s.GetTitle()` was unconditional — a title-less session-update frame (the record family legitimately fires for status/cost/time-only updates) would BLANK a known title.

## The fix (the pi's pattern mirrored on the opencode leg)

- `pkg/agent/opencode/wire/wire.go` — `IsSessionCreated` / `IsSessionRenamed` (NEW), the dialect seam's helpers beside `IsSessionUpdated` (suffix tolerance documented; 2.x unsuffixed per the `knownEventTypesV2` rule).
- `pkg/agent/opencode/translate_abi.go` — the session-record family is ONE shared arm, `translateSessionRecordEvent` (the title-bearing dispatch, #2495's owning seam): `session.created`/`session.updated`/`session.renamed` (suffix-tolerant pre-switch guard for the store surface's versioned forms) → `EVENT_TYPE_SESSION_UPDATED` with `Session.Title` from the V1 info wrapper, the 2.x flat record, or the 2.x renamed pair. The arm bodies' shapes verified against the real captures (`sse_events_1_18_15_live.jsonl` info-wrapper; `sse_events_2_4_5_live.jsonl` flat created).
- `cmd/workspace-agentd/sessionstate/projection.go` — `SessionSeed.Title` (NEW); `seedLocked` assigns `rec.title = seed.Title` (the pi's ListSessions title assignment mirrored at the sync's seam); the fold's SESSION_UPDATED arm assigns only a non-empty title (the stale-title survival rule — the same guard the API-side `SessionTitle` bridge already applies).
- `cmd/workspace-agentd/sessionstate_wiring.go` — the opencode store reader seeds `Title: s.Title` (V1 + V2 arms share the path; both verified by pin).
- `cmd/workspace-agentd/sessionstate_pi_wiring.go` — the pi store reader seeds `Title: s.Title` (the mirror — the read already carried it via the pi adapter's own `sum.title()`).
- `pkg/agent/opencode/adapter.go` — `translateEventType` goes suffix-tolerant (`wire.IsSessionUpdated`); `translateSSEEvent` extracts `properties.info`'s title (+ parentID) into `evt.Session` (the pi's `EventSessionUpdated{Title}` pattern on the V1 leg).
- `pkg/agent/opencode/adapter_v2.go` — `translateEventTypeV2` maps `session.renamed` → `EventSessionUpdated`; `translateSSEEventV2` extracts the 2.x payload's title (flat record or info wrapper) into `evt.Session`.
- `pkg/agent/opencode/client_events.go` — `ClientEventsFromEvent` routes the whole record family (`IsSessionCreated ∪ IsSessionUpdated ∪ IsSessionRenamed`); `clientEventsFromSessionRecord` (renamed from `clientEventsFromSessionUpdated`) is generation-neutral: properties OR data envelope, info wrapper OR flat record OR renamed pair → the ONE contract `EventSessionUpdated{Title}`.

## Born-red pins per #2416 (A/B first-hand)

RED on pristine origin/main (fix stash-popped, tests kept, run → RED; restored → GREEN), per pin:

| Pin | Shape | Pre-fix evidence |
|---|---|---|
| `TestPin_2495_SessionRenamed_TitleReachesTheABIEvent` | stale-title (2.x headline) | FAIL: `session.renamed dropped: ok=false` |
| `TestPin_2495_StoreSuffixedSessionRecord_TitleReachesTheABIEvent` | title-less (V1 store surface) | FAIL: suffixed frames dropped |
| `TestPin_2495_SessionRecordFamily_TitleShapes` | family coherence guard | PASS pre+post (the already-wired arms' regression guard) |
| `TestPin_2495_V1SSETranslate_TitleRidesTheContractEvent` | adapter V1 surface | FAIL: bare contract event |
| `TestPin_2495_V2SSETranslate_TitleRidesTheContractEvent` | adapter V2 surface | FAIL: bare contract event, renamed unmapped |
| `TestPin_2495_ClientEvents_SessionRecordFamily` | client-facing translation | FAIL: data envelope + renamed dropped |
| `TestPin_2495_SeedTitleLandsOnTheRecord` | title-less record (the seed) | BUILD FAIL pre-fix: `unknown field Title in struct literal of type SessionSeed` — the field's absence IS the shape |
| `TestPin_2495_Fold_TitleSurvivesTitlelessSessionUpdate` | stale-title survival | FAIL pre-fix: the unconditional assignment blanked the title |
| `TestPin_2495_Ingest_RenamedFrameUpdatesTheRecordTitle` | end-to-end (raw 2.x frame → record title) | FAIL pre-fix: the record's title stays empty |
| `TestPin_2495_Ingest_ReseededTitleSurvivesTheLiveUpdate` | seed + live compose | BUILD FAIL pre-fix (seed field), GREEN post |
| `TestPin_2495_OpencodeStoreReader_SeedsTitle_V1Arm` / `_V2Arm` | the readers' read half | FAIL pre-fix: seeds carried empty titles |
| `TestPiStoreReaderSeedsAndPresence` (extended) | the pi mirror | FAIL pre-fix: `seeds[sid].Title` empty |

## Tests run

- `go test ./pkg/agent/opencode/ ./pkg/agent/opencode/wire/ -count=1` — ok (18.4s).
- `go test ./cmd/workspace-agentd/sessionstate/ -count=1` — ok (73.0s).
- `go test ./pkg/agent/... -count=1` — all ok.
- `go test ./cmd/workspace-agentd/ -count=1` — first run FAILed at exactly 600.042s (the package's default timeout, a redis pool stack at teardown, under the loaded sandbox PVC) — re-run GREEN end to end; classified the recorded CI-load flake class, not content (the failing stack is `go-redis pool.go` background dialing, no lane file in it).
- `golangci-lint run pkg/agent/opencode/... cmd/workspace-agentd/sessionstate/...` — 0 issues.
- `gofmt -l`, `go vet` on every touched package — clean.
- `go build ./pkg/agent/opencode/... ./cmd/workspace-agentd/...` — clean.
- Sandbox note (the prior lane's recorded class): the default `GOTMPDIR=/sandbox-cache/gotmp` and `GOCACHE` were full — all local Go invocations ran with `GOTMPDIR=/tmp/opencode/gotmp GOCACHE=/tmp/opencode/gocache-2495`; stale prior-lane caches (`/tmp/opencode/gocache-2480`, `gotmp-2480`, `oc-245`, `oc-pin`, the helm tarballs) freed → PVC 77%. CI unaffected.

## Honest boundaries

- The UX's live render itself (ChatPage's SESSION_UPDATED → `updateSessionsCache`) and the API bridge (SessionTitle → UpsertTitle) were verified WIRED at this head by code-trace + their existing suites; no new frontend pin was added (the fix owns the pod-side seams the dispatch names: adapter.go, adapter_v2.go, the records' Title assignment). The chain's end-to-endity is pinned at the record level (`TestPin_2495_Ingest_*` — raw wire frame → the platform record's title assignment inside the authority) and at the adapter contract surfaces; the API-consumer hop keeps its own existing coverage.
- `rec.title` is the projection record's assignment (the sync's seam the dispatch names, per the pi's pattern's mirror); the snapshot surface (`SessionSnapshot`) deliberately carries no title field (titles ride the SESSION_UPDATED frames + the session index rows — the pre-existing design), so the seed assignment's observable is the record itself (internal pins) and the compose surfaces that read the store (statusz rows) were already title-fed.
- No live-fleet observation was claimed: the pins drive the REAL captured wire shapes (the 2.4.5 spec fixture + the 1.18.x live/store captures), not a spawned pod.

## Files modified

- `pkg/agent/opencode/wire/wire.go` — IsSessionCreated/IsSessionRenamed
- `pkg/agent/opencode/translate_abi.go` — the session-record family's shared title-bearing arm + suffix-tolerant dispatch
- `pkg/agent/opencode/adapter.go` — translateEventType suffix tolerance + translateSSEEvent title extraction
- `pkg/agent/opencode/adapter_v2.go` — session.renamed mapping + translateSSEEventV2 title extraction
- `pkg/agent/opencode/client_events.go` — clientEventsFromSessionRecord (generation-neutral record family)
- `cmd/workspace-agentd/sessionstate/projection.go` — SessionSeed.Title + seedLocked + the fold's survival rule
- `cmd/workspace-agentd/sessionstate_wiring.go` — the opencode reader seeds Title
- `cmd/workspace-agentd/sessionstate_pi_wiring.go` — the pi reader seeds Title
- `cmd/workspace-agentd/sessionstate_pi_wiring_test.go` — the pi mirror pin (extended existing test)
- `pkg/agent/opencode/translate_abi_title_2495_test.go` (NEW) — the translator pins
- `pkg/agent/opencode/adapter_title_2495_test.go` (NEW) — the adapter-surface pins
- `cmd/workspace-agentd/sessionstate/projection_title_2495_test.go` (NEW) — the record/fold pins
- `cmd/workspace-agentd/session_title_sync_2495_test.go` (NEW) — the reader pins
- `CHANGELOG.md` — the [Unreleased] Fixed entry
- `COORDINATE.md` — the claim row
