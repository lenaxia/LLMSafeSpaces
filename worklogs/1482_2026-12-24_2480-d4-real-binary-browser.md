# Worklog — #2480 (the audit's D4): the e2e tier's real-browser × real-binary cell

Lane: issue #2480's audit finding D4 (the #2480 report §4's D4: MEDIUM) · worktree `/workspace/wt-audit-fix2` · branch `test/2480-d4-real-binary-browser` off origin/main @ c816c1ae2 · 2026-12-24

## 1. The charter

Auditor-D's D4 finding: the real-browser × real-binary cell is EMPTY across the ENTIRE e2e tier — every Playwright spec (the #2469 spec, the #2480 expansion, the resume matrix, all 56) drives a ROUTE-INTERCEPTED backend; the real binary appears only in the Go origin-pin (`livestream_real_binary_2469_test.go`: the reference fold, never the browser). The composition the #2469 incident actually lived on (the real wire → the real emission → the real SSE → the real browser fold → the real render) is asserted nowhere as ONE executed path.

The fix: the e2e tier's real-binary execution cell — the Playwright spec that executes the REAL pinned binary's stream → the real SSE → the real browser fold → the real render as ONE path, asserting the render MID-TURN (the tokens arrive live in the browser; the message renders without a reload). BORN-RED per #2416: the composition's absence reddens (the render's absence in the browser asserted as the born-red arm).

## 2. The deliverable

Two new files, in lockstep:

### `cmd/workspace-agentd/e2e_browser_bridge_2480_test.go` — the bridge (the production chain wearing a serving hat)

A package-main integration TEST (`//go:build integration`) that, ONLY under the Playwright spec's explicit launch (`E2E_BRIDGE_SERVE=1`), boots the origin-pin's chain verbatim and SERVES it:

- the stub-relay provider (the stub-relay arms' posture: LLM_* credentials are minted from the stub, never consulted — the ONLY environmental prerequisite is the real harness binary itself, `localspawn.BinaryAvailable`; an absent binary prints `BRIDGE-SKIP:` naming the gate, never fakes the wire — governance rule 5);
- the REAL pinned binary via localspawn (OPENCODE_BINARY → PATH → the pinned cache; the sandbox run drove the Dockerfile-pinned **2.5.1**, generation-latched);
- the production livestream chain: `setAgentAddr` → the generation-latched `OpenCodeClient` → `sessionstate.New` (the production parser `&opencode.ABITranslator{}`, the production admitter `opencodeAdmitter`'s 2.x arm, the Passwords gate) → the tracker's SSE subscription → `authority.Ingest`;
- the TWO seams the browser leg needs beyond the origin-pin's charter (both the wiring's own seams, late-bound in the wiring's posture): the EMISSION-surface PHRASE translation (`Config.IDTranslator` = `emissionIDTranslator` over the short-id REPLICA — the registration is `currentSessionShortIDs().put(phrase, harnessID)`, the create_session register round trip's shape; without it the frames leave harness-keyed and the browser's alias map can never join them — the #2469 defect shape), and `RegisterDeliverySession` (F3: the delivery-addressed session admitted in the projection — the exact production seam for a bridge-minted session);
- the `/contract-events` SSE leg: the EXACT upstream the API's ProxyHandler wires — the generated connect client's Events op over Basic auth (`contractstream.ConnectStream`'s op verbatim; the Manager is the refcount/fanout wrapper around it, its forwarding pinned by its own suite — the origin-pin's own scope note), re-marshalled to protojson `data:` lines exactly as `handlers.ProxyHandler.ContractEvents` serves them (`UseProtoNames:false`, the 25s heartbeat, the clean-end semantics; the frame pump is contractstream's `connectSource` shape);
- the browser REST surface the chat page needs (the route set the landed e2e specs prove, with REAL data behind every leg that touches the chain): `/auth/me`, `/auth/config`, the workspace list/status, the sessions list (the bare `SessionListItem[]` — caught first-hand: the `{items:[]}` envelope shape crashes the Sidebar's `mergedSessions` merge, an "Unexpected Application Error" render), the models, `seen`, the platform `session-events` (heartbeat-only — the board plane, not the chat's contract stream), and the prompt leg — the PRODUCTION admission (`Authority.Deliver` → the delivery ledger → the admitter's 2.x arm against the real binary; the API outbox's durability is the API plane, not the stream chain under test);
- the history leg: the PRODUCTION history read — the opencode `Adapter.GetHistoryPage` over the real binary (`pkg/session.Message`'s contract shape, the exact wire the API's `/message` serves; `WithAdapterPort` points the production adapter at the spawned binary);
- the unmounted `/api` catch-all answers a JSON 404 AND LOGS the path — a surface surprise surfaces in the bridge's output instead of vanishing.

The bridge is a TEST so it stays in package main and wires the production machinery UNEXPORTED-verbatim — a separate package would re-implement the chain and the composition under test would no longer be the production one. Not-serve invocations skip before anything boots (every normal `go test` run and CI's Go lanes are untouched); serving runs under `signal.NotifyContext` so the spec's SIGTERM tears the whole chain down gracefully (`BRIDGE DONE`, the spawn's stop via the cleanup chain).

### `frontend/tests/e2e/contract-real-binary-browser-2480.spec.ts` — the cell

The origin-pin's TS twin. ONE test, ONE path, NOTHING intercepted except the HOST: the single `page.route("**/api/v1/**")` is a reverse proxy (`route.continue({ url })` — the request proceeds to the bridge unchanged; the response STREAM passes through natively; the test never synthesizes a byte of the wire — a fulfilled body would be the fake-harness shape the #2469 iteration-1 lesson bans). Draft-run findings fixed on the way: `**/api/**` also swallows the app's own source modules (`src/api/*.ts`) and 404s them off the dev server — the pattern matches the API prefix only; the bridge handshake runs through a compiled test binary spawned directly (`go test -c -tags integration` in-spec, `E2E_BRIDGE_BIN` honored for a prebuilt one) so the READY line streams live (go-tool wrapping would buffer); the readiness deadline is a DURATION (`setTimeout(deadline - Date.now())` — an absolute epoch passed to setTimeout overflows into a 1ms timer and rejects instantly; caught first-hand); the bridge's `BRIDGE-SKIP` marker becomes the spec's own named skip (`test.skip` in the hook — never a red, never a pass).

The assertions (the origin-pin's verdicts, browser-native):

1. **MID-TURN**: the stub's paced stream (twelve 700ms deltas ≈ 8.4s of genuine turn) reaches the browser INSIDE the tight window (`MID_TURN_WINDOW_MS = 5000`): a partial visible inside 5s can only be the live stream — the earliest possible boundary flush is after the LAST delta (≥8.4s). The margins stretch together on slower hosts (provider latency inflates the first render AND the settle floor equally). The history cannot carry the reply yet (the binary persists at completion), so any render in the window is the STREAM's. This is the born-red arm: the composition's absence reddens HERE — the render's absence in the browser (the #2469 symptom-1 shape).
2. **GROWTH**: a second, longer prefix lands — accumulation across the paced deltas (the origin-pin's midTurn≥2/grew≥1 verdicts in the DOM), not one shot.
3. **COMPLETION without a reload**: the full completion text visible through the stream-driven idle reconcile, and EXACTLY ONE reply bubble (the streaming buffer's bubble replaced by the authoritative history bubble — never a dup); the user's own turn still renders.
4. **NO-RELOAD**: the honest marker (the #2480 G2 upgrade mirrored): the after-load flag nothing re-arms + the main-frame `framenavigated` counter asserted 0.

The arm posture: `E2E_REAL_BINARY=1` opts in (the CI origin-pin job's precedent); without the flag the spec skips LOUDLY naming the gate (the default e2e tier is the route-intercepted harness — a silently-absent real-binary cell is exactly the D4 gap).

## 3. Born-red — the mutation A/B (first-hand, per #2416, over the REAL pinned 2.5.1 binary)

Every mutation scratch-only (env-gated or backup-restored), NEVER committed; each reverted and the suite re-verified GREEN after:

| Mutation | The failure shape reintroduced | Result |
|---|---|---|
| M1 — `pkg/agent/opencode/translate_abi.go`'s flat `session.text.*` arm → `return nil, false, nil` (the pre-#2475 translator shape; the G3 matrix's M1 at the browser cell) | the deltas never become keyed frames — busy+idle flow, no text | RED: the mid-turn expect times out at the 5s window (`expect(locator).toBeVisible() failed` — the render's ABSENCE in the browser, exactly the born-red arm) |
| M2 — the bridge's phrase-registration seam muted (`currentSessionShortIDs().put` gated off; the emission seam's unresolved arm) | `wireEvent`'s translation resolves nothing → the frames leave HARNESS-keyed (the unjoinable wire, the #2469 defect shape at the emission seam) | RED: the same mid-turn expect — the browser renders nothing live (the bridge's own log names the muted seam) |
| restored | — | GREEN: 15.0s (prebuilt bridge) then 36.0s (the spec's OWN compile path — no `E2E_BRIDGE_BIN`; the CI shape) |

The A/B discriminates: the composition's absence reddens at the MID-TURN arm in BOTH defect classes (the render plane's delta join AND the emission seam's id join) — the two seams the #2469 incident actually lived on, now executed in the browser as ONE path.

## 4. Verification (first-hand)

- `gofmt` clean, `go vet -tags integration ./cmd/workspace-agentd/` clean; `tsc --noEmit` clean; `eslint` on the spec clean (one fix: the hook's empty-destructure pattern needs the eslint-disable with Playwright's signature rationale).
- The G4 coverage-completeness gate re-verified after the manifest edit: `go run ./cmd/repolint` — "16 enumerated behaviors × 65 executed pins all present and lane-included" (63 → 65: the spec added to B9 and RC-1). The manifest edit is surgical (two entries in the existing compact style; no reformat — a first draft re-serialized the whole file and was reverted).
- LIVE cell run (the sandbox, OPENCODE_BINARY = the Dockerfile-pinned **2.5.1** download): the bridge READY line carries `binary=2.5.1`; the DOM sampler observed the render arriving in 9 distinct growing states (`the stub` → `the stub rel` → … → `the stub relay acknowledges the turn`, t+5581ms → t+9029ms after load) and the final transcript converging on the user + assistant bubbles (`… · stub-model`). The spec then went GREEN end-to-end (twice, plus the skip postures).
- Skip postures verified first-hand: without `E2E_REAL_BINARY` → `1 skipped` (the named gate); with the arm but an unresolvable binary → the bridge prints `BRIDGE-SKIP:` naming the gate and exits 0 → the spec reports `1 skipped` (never a red, never a fake).
- Sandbox notes (the #2470 disk class, all workarounds NOT repo changes): the PVC filled to 94% — stale prior-lane caches freed (`/tmp/opencode/gocache`, `gopath`, the duplicate 2.4.5 extraction, `xdg-cache`; chmod'd the Go-module cache's read-only files first) → 79%; the sandbox `GOTMPDIR=/sandbox-cache/gotmp` is full and fails every Go LINK with "mapping output file failed: no space left on device" — `GOTMPDIR=/tmp` for every local Go invocation (the worktrees' env var, not a repo file; CI runners are unaffected); `frontend/node_modules` is a symlink to the sibling wt-g2 tree (identical `package-lock.json` hashes, verified) — npm ci not needed locally; Playwright's chromium was already cached.
- Draft-run bugs caught and fixed (all first-hand): the vite proxy never participates (the route rewrite re-targets before the network); `test.beforeAll`'s fixtures signature requires the destructuring form; the hook budget is widened via `testInfo.setTimeout` (a cold `go test -c` can take minutes); the route pattern narrowed to `**/api/v1/**`; the sessions list returns the bare array shape.

## 5. The honest boundaries

- The bridge's REST surface is the chat page's MINIMAL needs (the landed specs' proven route set) with REAL data behind the chain-touching legs; the auth plane (the API's cookie ceremony/middleware) is not the seam under test and the bridge answers unauthenticated on loopback — stated in the file header. The API outbox's durability is likewise out of the charter (the prompt leg drives the Deliver op — the outbox terminus's own upstream).
- The contractstream Manager's refcount/fanout wrapper is not re-wired in the bridge (its forwarding is pinned by its own suite; the bridge serves per-connection upstreams of the SAME op) — the origin-pin's own scope note, applied.
- CI execution of the new browser leg is verified by the workflow YAML (the leg sits in the origin-pin job under the `PIN_IS_2X` gate, mirroring the livestream pin's posture); the sandbox cannot run CI. The lane's own green runs above are the executed evidence.
- The `NNNN_` worklog sentinel rides this file per the house convention (renamed at PR time).

## 6. Files + runs

- `cmd/workspace-agentd/e2e_browser_bridge_2480_test.go` (NEW — the bridge).
- `frontend/tests/e2e/contract-real-binary-browser-2480.spec.ts` (NEW — the cell).
- `docs/harness-behavior-pins.json` (the B9 + RC-1 rows gain the pin; the gate re-verified 16×65).
- `.github/workflows/ci.yml` (the origin-pin job gains the D4 browser leg under the 2.x gate).
- `CHANGELOG.md` ([Unreleased] → Added, the D4 entry), this worklog, `COORDINATE.md` (the claim). NOTHING else — no production code changed (M1's translator mutation was scratch-only, reverted byte-identical; `git status` shows only the new files + the docs/CI/worklog edits).
