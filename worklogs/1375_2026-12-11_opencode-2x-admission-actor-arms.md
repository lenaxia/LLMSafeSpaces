# Worklog: the opencode 2.x admission + actor arms — the 2026-12-11 "opencode sessions are broken" incident

- **Date:** 2026-12-11
- **Scope:** `cmd/workspace-agentd` (the authority's opencode seams — the admitter + the actor's session verbs)
- **Incident:** live report — opencode workspace chat dead (chat `9ed38c9f-b14e-472f-b60d-4269a5b19222/yeasty-cathedral-recants`)
- **Status:** implemented, pins green, born-red demonstrated behaviorally

## The live evidence (kubectl, cluster `admin@home-kubernetes`, v0.44.38/0.39 rolling)

```
outbox rows:  {"lastError":"agentd terminus: attempt N failed","status":"error"}  (messages since 2026-12-10 20:15)
ledger rows:  {"state":"LEDGER_STATE_FAILED","failureReason":"admission exhausted retries"}
transcript:   NO user message ever landed; a "model-switched" record at exactly the enqueue instant
agentd WARN:  "zombie sweep: session list unread — GET /session: decode: invalid character '<'"  (every 15s)
```

The pod runs **opencode 2.4.5** (pinned per-release overlay: `ghcr.io/lenaxia/llmsafespaces/opencode@sha256:aa136e6c` = the v0.44.38 artifact; `/api/info` → 2.4.5). Live-probed wire truth:

| Route | V1 | 2.x |
|---|---|---|
| `POST /session/{id}/message` | the admitter's + actor's send path | **405 — deleted** |
| `GET /session`, `GET /session/status`, `GET /session/{id}` | list/status reads | 200 + the SPA HTML shell (the silent-200 trap) |
| `POST /api/session/{id}/prompt` | — | 200, the inbox item |
| keyed prompt (client-supplied `id`) | — | **honored verbatim; same-id re-POST is a no-op** (idempotent upsert) |
| `POST /api/session/{id}/model` | — | works (the `model-switched` record proves the admitter's model-set landed) |
| create/rename/delete/interrupt (`/api/session*`) | — | 200/204/200 (all validated live on a throwaway session) |

## Root cause

The 2.4.5 port (#2238 et al.) ported the **API-side adapter** (Send/Create/Rename/Delete/Abort/history/count/verify — all generation-dispatched) and parts of the pod-side (the store evidence read, the ask surface, ResumeTurn, the tracker). It never touched the pod-side **authority seams**:

1. **`opencodeAdmitter.Admit`** (sessionstate_wiring.go — THE production message path: outbox → terminus → ABI Deliver → the admitter) POSTed the V1 `/session/{id}/message` route — **405 on 2.4.5** → 5 admission retries → `"admission exhausted retries"` → every outbox message terminal-fails. The model-set pre-step landed (the `model-switched` record); the prompt never did.
2. **`opencodeActor`'s session verbs** (the ABI Act surface — the API's `actSend` for the synchronous chat POST, the interrupt button, create/rename/delete) hand-rolled the same V1 routes: Send → 405, Interrupt (`/session/{id}/abort`) → 405, Create (`POST /session`) → 405, Rename (`PATCH /session/{id}`) → 405/HTML, Delete → 405/HTML.

The fourth appearance of the wrapped-away-dispatch class (#2238 pin-without-callers, #2255 unpinned-clients, #2276 wrapped-away-dispatch): the arms existed on the adapter; production's message path routed around them.

Live reproduction: a manual ABI `Deliver` against the pod's agentd → `LEDGER_STATE_FAILED / "admission exhausted retries"` in 15s, no prompt landed; a direct `POST /api/session/{id}/prompt` (unkeyed AND keyed) succeeded immediately.

## The fix (the store reader's own dispatch idiom: the shared `askGen` pin, local V2 arms, V1 byte-identical below the dispatch)

1. **The admitter's 2.x arm** (`admitV2`): POST the 2.x inbox prompt (`DialectV2.SessionPromptPath`, the `resumeTurnV2` wire) with the FLAT body `{text, delivery:"queue", id: messageID}` — the entry-derived messageID IS the inbox id, so the keyed upsert the V1 `messageID` field provided is **preserved** (spike §8: the inbox is idempotent by id; live-verified: same-id re-POST returns the existing exchange, no second user message). Queue delivery = the V1 message POST's admit-and-schedule semantics (spike §9.3, ResumeTurn's own ruling). The admitter gains `client *OpenCodeClient` + `gen *ocAskGeneration` (the store reader's twin — the shared construction pin; nil gen = the V1 arm, the bare-test posture). Returns the inbox item's id (the ledger's promotion-correlation + MessagePresence key).
2. **The actor's V2 arms**, all through the ONE harness-selection point (`seamClientWithPassword` — the mcp_seam_selection pin's rule, no call-site client construction): Send (the ported sync-send translation: prompt + the bounded await of the turn's terminal exchange — the flat id/text/model ABI message), Interrupt (`Abort` → the 2.x interrupt route), Create, Rename, Delete. The dispatch rides `o.gen.v2(ctx)` (the existing #2238 pin the AnswerQuestion arm already uses).
3. The `#1313` MCP-tools concern (V2 prompt runner lacking MCP tools) is a **1.18.15** measurement; on 2.x the session runner is the only send surface (the TUI's own) and the platform MCP is connected (live-verified `/api/mcp`).

## TDD record

- **Born-red (behavioral, pre-fix tree — the actor pins compile against it because `gen` already exists):** `TestOpencodeActor_V2Pins` — all five verbs fail with the V1 routes' 405 against a 2.x-only fake (the incident's exact mechanism); demonstrated via stash-rerun.
- **Born-red (the mechanism itself):** `TestOpencodeAdmitter_V1Route405sOn2x` — the bare (nil-gen) admitter's V1 POST against a 2.x-only server fails 405 — passes pre- AND post-fix (the correct posture for an unpinned construction) and pins the production failure shape.
- **Compile-stage red:** the admitter's `client`/`gen` fields are new surface.
- **Green:** `TestOpencodeAdmitter_V2KeyedPromptAdmits` (the keyed prompt lands, the id returns, the model-set crosses, the re-Admit is the keyed no-op — the retry ladder's exactly-once) and `TestOpencodeActor_V2Pins` (all five verbs on the 2.x routes, nothing touches a V1 route).

## Validation

- `go test ./cmd/workspace-agentd/ -count=1` — green except the six **pre-existing environmental** `pi_spawn_env_2245_test.go` failures (verified identical on the clean tree in the compact lane: the tests build the parent env from the runner's ambient environment; CI scrubs those keys).
- `go test ./pkg/agent/opencode/ -count=1` — green (untouched).
- `go vet`, `gofmt -l`, `go build` — clean. The `mcp_seam_selection` pin (`NewLoopbackClient(getAgentAddr(` at exactly one site) — green: the actor routes through the selection point, not around it.

## Findings recorded, NOT fixed here (follow-up lanes)

1. **The zombie sweep is dead on 2.x pods** (`harness_zombie_sweep.go`): `listAllSessions` GETs `/session?limit=N` → the HTML shell → "session list unread — sweep aborted" every 15s (the incident's WARN loop); its part write-back (`PATCH /session/{id}/message/{mid}/part/{pid}`) is also a V1 route — the 2.x part-update route needs a spike. Fails closed (the sweep aborts); the phantom-spinner repair (#2151) is inert on 2.x.
2. **The legacy `/session/status` poll** (`client.go` GetSessionStatuses) and the API-side opencode status checker: V1 reads → the HTML shell on 2.x. The busy truth itself converges via the 2.x event plane + the store's dispatched `ListSessions` (the incident's own evidence: the reconcile correctly cleared the stale activeSess with "session is idle in opencode").

## Assumptions stated and validated

1. **The 2.x inbox honors client-supplied ids idempotently** — live-verified three ways (first POST echoes the id; same-id same-text re-POST → the same item, no duplicate; same-id different-text → the EXISTING item) + spike §8 + ResumeTurn's V2 arm's own documented reliance.
2. **Queue delivery is the V1 message POST's translation** — spike §9.3 + ResumeTurn's ruling ("a prompt fired while a turn runs lands queued, the V1 admit-and-schedule semantics").
3. **The MCP-tools concern does not apply on 2.x** — `/api/mcp` shows both platform servers connected; the 2.x TUI itself drives the session runner.
4. **The flat ABI send-result shape is honest** — the V1 arm's full part translation carries the response envelope; the part stream rides the SSE plane either generation (the frontend's render path).

## Adversarial self-review (Rule 11)

- **"The admitter's await-less arm changes the turn-end contract"** — the V1 arm returned AFTER the turn (its route was synchronous); the 2.x arm returns at admission, the turn's records flowing on the event plane exactly as every other 2.x surface (sendV2's await lives in the ACTOR's sync-send arm, which the chat's synchronous POST needs). The ledger's admitted state means "the write landed" — the promotion/turn-end correlation is the event pump's job (the projection folds 2.x records). Verdict: the honest translation, not a contract break.
- **"The boot-window race (gen says v2, process latch still V1)"** — the actor's arms dispatch on the shared gen pin but the seam client reads the process latch; both resolve from the same `/api/info` within the same boot second; a straddling Act fails once with the 405 and retries — the #2238 design's own accepted boot-window posture. Verdict: bounded, documented, consistent with the port.
- **"seamClientWithPassword in the actor creates an AGENTD_HARNESS dependency"** — on an opencode pod the env is unset (the opencode arm); the opencodeActor only exists in the opencode authority wiring. The alternative (a second construction site) is what the mcp_seam_selection pin exists to prevent. Verdict: correct seam.
- **"The 2.x create arm returns a thin session"** — id + title + idle; the full row (tokens/time) is zero on create anyway and the list refresh carries it. Verdict: honest.
- **"Should the sweep/status fixes ride along?"** — both need their own wire validation (the 2.x part-update route is unspiked); bolting unvalidated routes onto an outage fix violates validate-first. Verdict: recorded as findings with owners (the #2238 follow-up lanes), not silently included.

## Files

- `cmd/workspace-agentd/sessionstate_wiring.go` — the admitter's fields + dispatch + `admitV2`; the actor's five V2 arms + `seamV2`/`seamErrToConnect`/`sendResultToABI`
- `cmd/workspace-agentd/sessionstate_wiring_v2_test.go` (NEW) — the fake 2.x agent + the pins
