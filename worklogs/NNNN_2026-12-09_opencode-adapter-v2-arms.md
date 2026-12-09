# Worklog: the Adapter onto the dual-stack arms — the gate's five verbs

**Date:** 2026-12-09
**Session:** tsk-valiant-branch-feels (the opencode-2x-port lane, story 2 of 4 — #2255's API-side completion)
**Status:** Complete (branch `port/adapter-v2` stacked from `port/generation-pin` @ 97eb03273; the stacked stories — this one, the raw-create seam, the pin re-advance — build on that base)

---

## Objective

`pkg/agent/opencode/adapter.go` must route CreateSession/GetSession/ListSessions/History/Send through the V2 arms when the generation pin says 2.x. The acceptance test already existed — `pin_gate_test.go`, born-red on the 0.44.34 tree with the exact production errors — but DISARMED at the 1.x pin (PR #2256's design). This story exercised the gate at 2.x via its new fake-2.x mode, made the five arms pass with the Adapter's V2 wiring, and kept the V1 path byte-identical for 1.x pods.

## The gap (verified, not guessed)

Story 1 landed the dispatch seam: `resolveWorkspaceClient` probes the pod and pins the resolved client `withServerGeneration(true)` on 2.x. But the pin had no EFFECT on the Adapter's interactive surface — every verb built its own raw V1 route after the resolve:

- `CreateSession` → `a.doPost(ctx, c, "/session", …)` — **the live 405** (`internal_error: session_create_failed (opencode returned 405)` on every new chat, 0.44.34);
- `GetSession`/`ListSessions`/`getHistoryV1` → `a.doGet(ctx, c, "/session…")` — the 2.x web-app **HTML catch-all** parsed as JSON (`invalid character '<'`, every old chat read as gone — the by-ID-resolve half of the incident);
- `Send` → `a.doPost(ctx, c, "/session/"+id+"/message", …)` — the deleted route, **405** again.

Born-red proof (§4 of the evidence gist): the gate's five arms, driven in fake-2.x mode against a worktree at 97eb03273 carrying HEAD's test files, fail with exactly those three shapes — `POST /session returned 405`, `invalid character '<' looking for beginning of value` (×3), `POST /session/ses_gate/message returned 405`.

## The design

### The dispatch — one seam decision per verb, after the resolve

Each verb resolves as before (the ONE bounded `/api/info` body-read pins the client's generation), then takes its arm:

```go
if c.isV2Server(ctx) {
    return a.<verb>V2(ctx, c, …)
}
// …the V1 body, unchanged
```

The V1 bodies are untouched below the dispatch line; the V2 arms (adapter_v2.go) ride the port's already-landed dual-stack client methods — `SessionCreateV2` (POST /api/session), `SessionGetV2` (GET /api/session/:id), `SessionListV2` (the cursored GET /api/session), `MessagesV2` (the V2 store), `promptV2Flat` + `awaitTurnEndV2` (the port's synchronous-send translation).

### Per-verb wire decisions (each pinned by a test)

| Verb | V2 arm | The load-bearing choice |
|---|---|---|
| CreateSession | POST /api/session | the port's `SessionCreateV2` verbatim — `{title}` body, server-assigned `ses_*` ids |
| GetSession | GET /api/session/:id | typed 404 (classifyV2Error → `agent.SessionNotFoundError` wrapping `agent.ErrSessionNotFound`) — the SAME #1340 verdict the V1 arm's `httpSessionError` produces |
| ListSessions | the cursor walk | V1 returned the full array (silently capped at 100); 2.x pages at 50 with OBSERVABLE exhaustion — the arm walks to exhaustion (the sidebar's full-list contract), bounded at 40 pages, loud on ceiling (never a silently truncated list) |
| History | `historyFromV2Store` | the shared core AdapterV2 already used (newest-first reversed, limit slicing, the #1342/#1307 transcript repairs) — one code path for the explicit-V2 and dispatch-V2 reads |
| Send | prompt + await | model override → the SESSION model route FIRST (2.x has no per-prompt override — the #1119 drop-silently class; `modelRefID` shape, the port's own send-arm choice); `opts.Admission` maps exactly as SendAsync's (steer = cut-in, queue default = the V1 blocking posture); `awaitTurnEndV2` anchored on the admitted inbox id → `translateV2Message` — the V1 POST's completed-exchange contract, preserved |

Session-row mapping (`sessionFromInfoV2`): status from the row's own execution markers (busy > idle ⇒ running — the row's honest read; the live busy truth stays the event plane's presence map, same lag class as V1's status.type); `Time.StartedAt` = created, `CompletedAt` = the idle marker (the last execution END — a rename bumps `updated`, not `idle`); Model stays nil (2.x rows carry none — a row read must not fabricate one; the newest assistant message's attribution is the truthful read, `SessionModelRef`'s discipline).

### The gate's fake-2.x mode

`pin_gate_test.go` now arms its five behavioral arms under `OPENCODE_PIN_GATE_FAKE_2X=1` — the same arms, the same fake 2.x server, the same real dispatch (the Adapter resolves through the generation probe; no hand-pinned client anywhere). Each arm additionally pins the ROUTE it dialed (V2 present, V1 absent — `require.NotContains` on the incident's own route strings). The merge-time predicate is unchanged: the Dockerfile pin alone arms the gate for everyone (a 2.x bump still cannot merge until the platform can talk to the binary it pins).

The structural arm's predicate stays the pin ALONE — fake mode deliberately does not arm it: its remaining hit (the raw create in `api/internal/services`) is the NEXT story's seam, and arming it before that seam lands would be red on the lane's own sequencing.

### V1 byte-identity (LEG 3, the rollback state)

The store paths were split resolve-then-dispatch (`historyFromV1Store`/`historyFromV2Store` take the resolved client), so the V1 wire keeps its exact shape: one probe at the resolve, then the V1 route — no double resolve, no extra round-trips. `TestAdapterV1Path_ByteIdentical` pins the full request sequences (method + URI + body bytes) for all five verbs plus the untitled-create omission, and — the decisive drill — PASSES ON THE PRE-CHANGE TREE TOO (§4b of the gist: worktree @ 97eb03273 + HEAD's test files): the pin is literally the pre-change wire, so its passing at HEAD is the byte-identity proof.

## Work completed

- `pkg/agent/opencode/adapter.go`: the generation dispatch on the five verbs (CreateSession/GetSession/ListSessions/Send/GetHistory+GetHistoryPage); the store paths split into resolved-client cores (`historyFromV1Store`/`historyFromV2Store`) with the old resolving wrappers kept for AdapterV1/AdapterV2.
- `pkg/agent/opencode/adapter_v2.go`: the five V2 arms + `sessionFromInfoV2` (documented field-by-field) + the bounded list-walk ceiling; the file's charter doc updated (the shared Adapter now dispatches — "all non-store methods" was the pre-dispatch truth).
- `pkg/agent/opencode/pin_gate_test.go`: the fake-2.x mode (`pinGateFake2x`/`OPENCODE_PIN_GATE_FAKE_2X`), route assertions on all five arms, the mode's design doc, and the structural arm's pin-only-predicate rationale.
- `pkg/agent/opencode/adapter_v2_arms_test.go` (new): the wire-shape pins — route + payload + response mapping per verb through the REAL dispatch; the cursor walk (two pages, exhaustion ends it); the typed not-found verdict; Send's model-before-prompt ordering and payload, the queue/steer delivery mapping, the anchor-bounded await (probe + prompt + ONE message poll); and the V1 byte-identity pin.

## The pins

| Pin | What it holds |
|---|---|
| `TestRuntimePinCannotOutrunAPIConsumers` (fake-2.x) | the gate's five arms: NoError + shape + the V2 route dialed, the V1 route never (born-red with the exact production errors on the pre-change tree) |
| `TestRuntimePinCannotOutrunRawServiceWire` | the structural arm, predicate = the Dockerfile pin alone; passes on this tree (disarmed — §1), teeth proven by the doctored-pin drill (§5) |
| `TestAdapterV2Arms_CreateSession` | POST /api/session, `{"title":"…"}` payload, the row→Session mapping (status from busy/idle markers, Time from created/idle, Cost from tokens+cost) |
| `TestAdapterV2Arms_GetSession` | GET /api/session/:id + mapping; the typed not-found verdict (`errors.Is(err, agent.ErrSessionNotFound)`) |
| `TestAdapterV2Arms_ListSessions` | the two-page cursor walk (`GET /api/session` then `?cursor=c2`), rows mapped, exhaustion ends it |
| `TestAdapterV2Arms_GetHistoryPage`/`GetHistory` | GET /api/session/:id/message, newest-first reversed, limit slicing, part mapping |
| `TestAdapterV2Arms_Send` | `{"text":…,"delivery":"queue"}` payload, steer admission → `"delivery":"steer"`, model → POST /api/session/:id/model `{"model":{"id","providerID"}}` BEFORE the prompt, the awaited terminal exchange mapped (ID, text part, CreatedAt) |
| `TestAdapterV1Path_ByteIdentical` | the exact 1.x wire per verb (probe + V1 route + body bytes, the untitled-create `{}`) — passing on BOTH trees |

## TDD / mutation evidence

| Tree | Result |
|---|---|
| Pre-change (worktree @ 97eb03273 + HEAD's tests) | the gate's five arms **FAIL** with the exact production errors (§4); the V1 byte-identity pin **PASSes** (§4b — it is literally the pre-change wire) |
| HEAD (73d6d4a51) | the five arms PASS in fake-2.x mode AND in the real pin-armed run; all wire pins PASS; `go test ./pkg/agent/opencode/...` green; `-race -short` green; `api/internal/handlers` + `api/internal/app` green; gofmt/go vet (incl. `-tags=integration`)/golangci-lint (2.15.0) clean |
| Doctored-pin drill (scratch worktree, pin 2.4.5, never committed) | the five arms PASS under the REAL pin predicate (this story's work holds at a genuine 2.x pin); the structural arm FAILS exactly on `workspace_service.go:1940` (`http://%s:%d/session`) and `:2388` (`http://%s:%d/mcp`) — the next story's born-red, and the proof the scan runs and bites |

Full command output in the evidence gist.

## Adversarial self-review

- **Does the fake mode weaken the gate?** No — it only ADDS a way to run the same arms early. The merge-time predicate is untouched (the pin value); a 2.x bump still arms the gate for every PR, and the doctored-pin drill shows the real predicate passing the five arms on this tree.
- **Is the per-verb probe a cost regression?** No new traffic: each verb already resolved (one probe) at story 1; the dispatch adds ZERO round-trips (an in-memory atomic read). Send's V2 arm trades the V1 blocking POST for prompt + bounded 250ms polling — the port's own await discipline, ctx-bounded, one poll in the common already-terminal case.
- **Is queue the right default for Send?** The V1 POST blocked behind a busy turn; queue preserves that posture (admitted, runs when the current turn ends, the await is anchor-bounded so it watches OUR turn, never the other's). Steer stays the caller's explicit cut-in via `opts.Admission` — the same mapping SendAsync has had since Epic 63. The loopback seam's send arm hardcodes steer (its consumer cuts in by design); the divergence is documented at both sites.
- **Could a 1.x pod ever take a V2 arm?** Only if its `/api/info` answered 200-JSON-with-a-version — live-probed otherwise (the HTML shell), and that discriminator is the port's own, spike-verified on both binaries. The fail-closed refusal (unreadable generation) fires at the resolve, before any arm.
- **History on a 2.x pod — did the #1314 explicit adapters become dead?** No: AdapterV1 stays the MCP-tooled delivery path (agentd-side), AdapterV2 the explicit store choice; the shared default now follows the pin, which is exactly what the gate's History arm demands.
- **Rename/Delete still speak V1?** Yes — deliberately: the gate's arm surface is the five verbs, and those two verbs are not in it (rename against a 2.x pod 200s into the HTML catch-all — silently ignored, not user-breaking like the incident's 405/parse failures; delete likewise). They are the lane's forward inventory for the raw-create-seam story review, one dispatch line each onto `SessionRenameV2`/`SessionDeleteV2` if that story's review wants them.
- **Is the 40-page list ceiling honest?** 2000 sessions (40×50) exceeds any real per-workspace set; the count walk's own posture. On exhaustion-with-cursor it errors LOUDLY rather than truncating — the V1 silent-100-cap class is exactly what observable exhaustion exists to prevent.

## Evidence

- Evidence gist (unlisted): https://paste.thekao.cloud/mike/00c3b387e34d41c4ab2ca4c1e12bcb50
- §1 the default (disarmed) gate run; §2 the fake-2.x five arms at HEAD; §3 the wire pins; §4/§4b born-red + byte-identity on the pre-change tree; §5 the doctored-pin drill (the structural scan's teeth, story 3's born-red); §6 the full suite + race; §7 consumers + hygiene.
- Branch `port/adapter-v2` (73d6d4a51) stacked from `port/generation-pin` (97eb03273), pushed to origin.
