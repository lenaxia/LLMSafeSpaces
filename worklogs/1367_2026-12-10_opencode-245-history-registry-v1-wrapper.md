# Worklog: the 0.44.36 history incident — the registry factory's AdapterV1 wrap, the illegal page sizes, and the one-page store reads

**Date:** 2026-12-10
**Session:** ws 1341edd4 gilded-sitar-exhales (the live report) / issue #2276
**Status:** Complete (branch `fix/2276-opencode-245-history-adapter-v1-wrapper` from `origin/main` @ 004a3da22)

---

## Objective

Issue #2276: every opencode 2.4.5 pod cannot load chat history (502 "failed to fetch history") since the v0.44.36 roll; the session-index count walk 400s on every page. Diagnosed live, fixed, gate extended, rolled out.

## The incident (live-verified, not guessed)

- User report: `chat.safespaces.dev/chat/1341edd4…/gilded-sitar-exhales` — "can't get history". The workspace pod idle-reaped and respawned at 20:04Z on the 2.4.5 delivery (v0.44.36 rolled 08:57Z; the delivery only reaches pods on restart — the mixed fleet: 60cd2e11 still 1.18.35 since Dec 7, working).
- API log (repeated, both sessions in the workspace): `GetHistory: adapter failed — "opencode history: read opening token: invalid character '<' looking for beginning of value"` → 502. That error text can only come from `ParseHistoryStream` — the **V1** history parser — choking on the 2.x SPA HTML catch-all.
- Reconcile log: `count walk failed; row skipped — GET /api/session/{id}/message (2.x raw) returned 400: InvalidRequestError "Expected a value less than or equal to 200 at [\"limit\"]"` — the V1-era 500-row page against a route that hard-caps `limit` at 200.
- NOT opencode 2.4.5: live-probed `GET /api/session/ses_da344197…/message?limit=5` on the pod → 200 JSON, full transcripts; the 1.18.35→2.4.5 DB migration is intact (all 15 messages in the 2.x store).

## Root cause 1 — the dispatch the port built is dead code in production

The port (#2267/#2269) put the generation dispatch (resolve → `/api/info` probe → `isV2Server`) on the shared `*Adapter` — GetHistory/GetHistoryPage/VerifyDelivery/CountMessages all dispatch there, and the pin gate drives them green. But `register.go`'s `RegisterAdapter` — the factory `app.go` registers and the HarnessRouter serves for EVERY opencode workspace — returns `NewAdapterV1(base)`: #1314's explicit V1-store wrapper, whose GetHistory/GetHistoryPage/VerifyDelivery overrides hardwire the V1 store. The gate constructs the adapter DIRECTLY (`newTestAdapter` → `NewAdapter`), never through the registry chain — the arms proved the shared adapter; production serves the wrapper. Chat create/list/send work because AdapterV1 does not override them (the shared dispatch applies) — the asymmetry that made this look different from the #2255 405 incident.

The router's adapters are cached per harness TYPE across the mixed fleet — a construction-time V1 choice cannot be per-pod. The fix: the factory returns the shared dispatching adapter. The V1 arm of that dispatch is byte-identical to the wrapper's wire (LEG 3), so 1.18.35 pods are unchanged. AdapterV1/AdapterV2 remain for callers that genuinely know their store a priori.

Third appearance of the class: #2238 ("the pin had ZERO production callers"), #2255 ("the Adapter constructs its clients without the pin"), now "the factory wraps the dispatch away" — each time the arms existed and the gate proved them, but the production construction route around them.

## Root cause 2 — the 2.x message walk speaks illegal page sizes

`countMessagesV2` kept the V1 walk's `countWalkPageSize = 500`; 2.4.5 validates `limit ≤ 200` (typed 400). The seam (`sessionMessagesRawV2`) passed caller limits through unclamped — also reachable from the MCP `session_read` tool with a caller-supplied limit. Fix: the seam OWNS wire legality — `v2MessagePageLimitMax = 200` clamped at the seam; the count walk pages 100 × 200 = the V1 walk's 20k-message ceiling (#1481's truncation contract, generation-neutral).

## Root cause 3 — the 2.x store is CURSORED and the port read one page

Live-probed on the incident pod (ses_da344197): no-limit GET → 15 rows + NON-NULL `cursor.next`; following that cursor → **0 rows, null cursor**. The route ALWAYS emits a cursor at a page boundary — the EMPTY page is the observable end. The ported history read (`historyFromV2Store` → one `MessagesV2` call) and delivery-verify read saw only the first page: big sessions' history silently truncated; the #987 delivery oracle could falsely prove absence → duplicate re-sends (the #2275 delivery-marker family's backend half). Fix: both walk the cursor to the empty page (the empty page terminates whatever its cursor says), bounded (history: 250 pages = 50k messages, refusing to serve a silently truncated transcript; verify: 100 pages × 200 = the V1 walk's 20k window coverage).

## Work completed

- `pkg/agent/opencode/register.go`: the factory returns the shared dispatching adapter (the incident fix).
- `pkg/agent/opencode/loopback_v2.go`: `v2MessagePageLimitMax` — the seam clamps message-page limits to the route's hard max.
- `pkg/agent/opencode/adapter_v2.go`: `countMessagesV2` pages 100 × 200 (the 20k ceiling preserved); empty-page termination.
- `pkg/agent/opencode/adapter.go`: `historyFromV2Store` — the paged full-history walk (cursor to the empty page, the ceiling refusing silent truncation, the newest-N early stop).
- `pkg/agent/opencode/verifydelivery.go`: `verifyDeliveryV2Store` — the paged in-window walk (floor-crossing shortcut, in-window matches only — the V1 arm's own discipline).
- `pkg/agent/opencode/pin_gate_test.go`: `TestPinGateRegistryConstructionSpeaksThePinnedGeneration` — the gate's registry row (the production chain: `RegisterAdapter` → `agent.NewAdapterForType`, driving the incident verbs through the interface); the fake 2x server validates `limit ≤ 200` like the pinned binary and logs full request URIs; `requireV2Route` matches routes query-stripped (limit assertions are explicit); the #2265 Release row moved to the adapter table where the reflection scan looks (completing 004a3da22's half-landed fix — the row was left in the client table, red on pristine main).
- `pkg/agent/opencode/adapter_v2_remaining_test.go`: the clamp pin (`TestSessionMessagesRawV2_ClampsToRouteLimit` — the fake enforces the route's validation; born-red shape = the live 400), the paged-history pin (`TestAdapterV2Arms_GetHistory_Paged` — multi-page full walk + the newest-N early stop), the paged-verify pin (`TestAdapterV2Arms_VerifyDelivery_Paged` — the anchor on page 2 + the floor-crossing single-page end).
- `pkg/agent/opencode/adapter_v2_arms_test.go` + `adapter_v2_remaining_test.go`: the existing wire pins updated to the paged wire (`?limit=200` — they now prove the legal page size rides the wire).
- `pkg/agent/opencode/adapter_test.go`: `TestGetHistory_V2StoreBranch`'s fake speaks the live cursor semantics (non-null cursor at the boundary; the empty page on follow).

## The pins

- `TestPinGateRegistryConstructionSpeaksThePinnedGeneration` — born-red on the 0.44.36 tree: the type assertion fails (`*AdapterV1` is not `*Adapter`) and the GetHistory drive parses the HTML catch-all. The gate now tests the construction production serves.
- `TestSessionMessagesRawV2_ClampsToRouteLimit` — the wire carries `limit=200`, never the caller's 500; the fake 400s above 200 exactly as the pinned binary does.
- `TestAdapterV2Arms_GetHistory_Paged` / `TestAdapterV2Arms_VerifyDelivery_Paged` — the cursor walks (multi-page completeness, early stop, floor-crossing shortcut, the page-2 anchor).
- `TestAdapterV2Arms_CountMessages` / `TestAdapterV2Arms_VerifyDelivery` / `TestAdapterV2Arms_GetHistoryPage` — the existing pins, now carrying `?limit=200`.
- The full-surface reflection guard and the V1-path byte-identity pins — unchanged and green (1.18.35 pods' wire is untouched).

## Validation

- `go test ./pkg/agent/opencode/ -count=1` — green; `OPENCODE_PIN_GATE_FAKE_2X=1` drills — green.
- `go test ./pkg/agent/... ./pkg/agentd/... ./api/...` — green.
- `golangci-lint run --timeout 10m` — 0 issues (the two staticcheck findings on the first pass folded).
- `cmd/workspace-agentd`: the pi-supervisor env tests fail on pristine `origin/main` @ 004a3da22 (verified by stash-rerun) — pre-existing, the in-flight 0.44.37 lane's scope, not this change.
- Live-probe evidence for every wire claim: `/api/info` (200 JSON `{"version":"2.4.5"}`), the V1 route HTML catch-all, the message route's limit validation, the cursor-to-empty-page semantics — all on the incident pod before the fix was written.

## Rollout

PR → review → merge → release v0.44.38 → GitOps bump → live verification: the incident session's history loads through the platform API; the reconcile count walks converge; the 1.18.35 mixed-fleet pod (60cd2e11) unchanged.

## Rebase note (post-review-queue)

Rebased onto `origin/main` @ c257043bf (the in-flight lane's "Release joins both interfaces"): the conflicting client-table row is THEIRS to keep (WorkspaceClient gained the no-op Release); this branch's adapter-table row (wire=false) completes the coverage the reflection guard demands — main's CI red at c257043bf is exactly `TestPinGateCoversFullAdapterSurface`, and this branch turns it green (both tables now cover their interfaces' Release).

## Review round 0 (CHANGES_REQUESTED → fixed, 2 gating + 2 advisory)

- `cursor-emission-unescaped` (gating): `sessionMessagesRawV2` emitted the opaque 2.x cursor raw into the query — unvalidated emission legality, exactly root-cause-2's class, and cursor-following is now load-bearing on every walk. Fixed: `neturl.QueryEscape` at the seam + `TestSessionMessagesRawV2_PreservesOpaqueCursor` (a `+`/`&`/`%`-bearing cursor round-trips verbatim).
- `v2-ceiling-branches-unpinned` (gating): the three ceiling-exhaustion verdicts had no regression pins (the V1 arms pin all three). Fixed: `TestAdapterV2Arms_GetHistory_CeilingRefuses` (always-cursor store → the loud refusal), `TestAdapterV2Arms_CountMessages_Ceiling` (→ `ErrorIs(ErrMessageCountTruncated)`, the 100-row floor), `TestAdapterV2Arms_VerifyDelivery_BudgetInconclusive` (→ delivered=false, definitive=false — never a guessed absence).
- `history-v2-stale-comment` (advisory): the pre-paging "no paging on 1.18.15 / full fetch is acceptable" header contradicted the walk beneath it. Rewritten to the cursored-store truth.
- `app-parity-comment-stale` (advisory): app.go's wiring comment still claimed the factory "builds the same two calls" (NewAdapter → NewAdapterV1) — the exact wrap this PR removed. Updated to the shared-dispatching-adapter truth.

## Rebase note 2

main gained the identical adapter-table Release row (b8490cb5a, the in-flight automation lane) — this branch drops its own copy in favor of main's (same verdict, same rationale).
