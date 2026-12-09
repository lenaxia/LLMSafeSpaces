# Worklog: opencode 2.4.5 rollback + the pin-outruns-port gate — the 0.44.34 session-create 405 incident

**Date:** 2026-12-09
**Session:** Diagnosed the `internal_error: session_create_failed (opencode returned 405)` incident on 0.44.34 (new chats AND old chats), rolled the runtime pin back, and landed the class gate
**Status:** Complete (rollback shipped; the forward API-side port is a separate, inventoried lane)

---

## Objective

0.44.34 released "opencode 2.4.5 support." Within hours, every opencode workspace failed session creation — new chats returned `internal_error: session_create_failed (opencode returned 405)` (e.g. chat b70e9f0a-4db2-4383-9e2d-83d557fb2cec), and old chats failed the same way (e.g. chat 7eaa3f1b-dee8-473c-9650-4126102b256a / thematic-sodium-folds). Per the user's directive: fix with regression tests AND make the entire class of bugs impossible. The user chose the rollback-first strategy (restore production, port forward after).

---

## Root cause (verified, not guessed)

**The 0.44.34 "complete V1→V2 wire port" ported the pod-side consumers only. The API-side consumers were never ported, and nothing failed.**

Evidence chain:

1. **The failing wire**: `api/internal/services/workspace/workspace_service.go:1940` — `createSessionOnWorkspace` (the opencode arm of `EnsureSession`, i.e. POST /workspaces/:id/sessions/new, i.e. "New chat") raw-POSTs `http://<podIP>:4096/session`. opencode 2.x DELETED the V1 route group (the port's own pin-note says so) → **405 → the exact reported error string** (`opencode returned %d`, workspace_service.go:1954).
2. **Why old chats too**: the old-chat URL carries the session phrase; the by-ID resolve rides `Adapter.GetSession` (`adapter.go:180`, `GET /session/{id}`), which on 2.x answers the web-app HTML catch-all (200 text/html — the silent-200 trap the port's capabilities.go documents: "1.18.x /api/info → 200 HTML; 2.4.5 → 200 JSON"). The parse fails, `reapSessionIfGone` reads the session as gone, the frontend's auto-create effect fires (ChatPage.tsx:393, `!sessionId`) → the same 405.
3. **Why CI never caught it**: the port's own guard — `port_regression_test.go` LEG 1, "portRoutes is EVERY V1 route the platform calls … verified against source literals" — scans exactly three dirs: `pkg/agent/opencode`, `cmd/workspace-agentd`, `api/internal/handlers`. **`api/internal/services/workspace` is not among them** — the raw `/session` and `/mcp` literals there were invisible to the "exhaustive" inventory (that is also why `/mcp` never made the route table). Separately, the `Adapter` constructs its `Client`s via `resolveWorkspaceClient` with **no server-generation pin** — `isV2Server` (loopback_v2.go:43) returns the construction-time pin, defaulting false → every Adapter method takes the V1 arm even though the dual-stack V2 arms (client_245.go: SessionCreateV2, SessionGetV2, …) exist in the same package, unused by the API side.
4. **Why the release claimed support**: CHANGELOG 0.44.34 said "every consumer ported (session tracking, zombie sweep, compaction, turn resume, wiring)" — all pod-side agentd consumers, true; the API side (Adapter + the raw service path) was never in the port's consumer inventory.

Born-red proof (before any fix, pin still 2.4.5): the gate below reproduced production verbatim — `agent http status: POST /session returned 405` (CreateSession, Send), `opencode session: parse: invalid character '<' looking for beginning of value` (GetSession, ListSessions), `opencode history: read opening token: invalid character '<'` (GetHistoryPage).

---

## Work completed

### 1. The rollback (restores production)

- `runtimes/opencode/Dockerfile`: `ARG OPENCODE_VERSION` 2.4.5 → **1.18.35**; pin-note rewritten truthfully (incident, rollback reason, the gate, the dormant-not-deleted port state, the lineage history preserved).
- `local/bootstrap.sh`: OPENCODE_VERSION default + comment reverted to 1.18.35.
- The pod-side port (#2234/#2238) is dual-stack by design — at a 1.x pin the supervisor's binary verification pins V1 and the V1 arms are byte-identical (LEG 3) — so it goes **dormant, not deleted**. The 2.4.5 fixtures, the spec pin (`openapi-2.4.5.json`), the V2 wire decoders, and the spike doc all remain in-tree for the forward port.
- Deployment note (recorded in CHANGELOG): existing 2.4.5 pods must be recreated (suspend/resume or delete) to pick up the 1.18.35 artifact; new pods build pinned.

### 2. The class gate — `pkg/agent/opencode/pin_gate_test.go` (the regression the user demanded)

The class, stated precisely: **the runtime pin advanced to a generation whose wire the platform's API side never learned.** The gate makes that transition unshippable:

- `TestRuntimePinCannotOutrunAPIConsumers` (behavioral arm): while the Dockerfile pin's major is 1, the gate is disarmed (the V1 wire is the live platform contract). At any 2.x pin it ARMS and drives the Adapter against a fake 2.x server (`/api/info` → JSON `{"version":"2.4.5"}`, V1 POSTs → 405, V1 GETs → the HTML catch-all — the spike-verified wire): **CreateSession, GetSession, ListSessions, GetHistoryPage, Send must all succeed.** These are the exact five surfaces that made new AND old chats die. Only a real API-side port passes.
- `TestRuntimePinCannotOutrunRawServiceWire` (structural arm): at a 2.x pin, no raw opencode V1 URL may be built outside the seam packages (`pkg/agent/opencode`, `cmd/workspace-agentd`). The scan matches quoted `http(s)://` literals whose host is a pod-dial target (IP / localhost / Sprintf placeholder — collision-free against the API's own gin routes and external-host SDK canaries) and whose first path segment is a V1 wire root. It catches the **Sprintf-embedded form** (`"http://%s:%d/session"`) that a literal-starts-with-`/` scan — the port's LEG 1 design — structurally cannot see, and it carries `/mcp` (the MCP-wait poll), the route the LEG 1 inventory missed.
- Enforcement path: the automated bump workflow (`opencode-version-bump.yml`) opens PRs; CI runs on those PRs; the gate is a normal Go test → **a 2.x bump cannot merge until the API-side port lands.** The pin can never again outrun the port.

**TDD / mutation evidence** (born-red measured on the 0.44.34 tree, this session):

| Mutation | Result |
|---|---|
| Pin 2.4.5 + unported API side (the 0.44.34 tree — the incident itself) | All five behavioral arms FAIL with the production error shapes; structural arm flags exactly `workspace_service.go:1940` (`/session`) and `:2388` (`/mcp`) — zero false positives after the pod-dial-host discriminator (the SDK canary's `https://mcp.example.com/mcp` correctly excluded) |
| Pin rolled back to 1.18.35 (the fix) | Both tests PASS (disarmed, logged) |

### 3. CI consistency — the origin-plugin-pin job

LEG 4 (2.x lifecycle integration) and LEG 5 (2.x binary contract) ran unconditionally against the Dockerfile-pinned binary; at the 1.18.35 pin they are red-by-design (a 1.x binary is not a 2.x HttpApi — contract script C1 dies on the HTML catch-all), and "a required job red-by-design gates nothing" is the file's own #2238 ruling. Both legs now fire only at a 2.x pin (`PIN_IS_2X` derived from the Dockerfile in the fetch step); the pin and the legs re-arm together with the forward port. The V1 freeze legs are unchanged (they already run against the 1.18.35 floor, which is now also the pin).

### 4. Documentation truth

- `CHANGELOG.md`: the 0.44.35 entry (the rollback, the root cause, the gate, the CI consistency, the forward inventory); the 0.44.34 "every consumer ported" claim corrected in place (scoped to pod-side, with the correction bracketed — the entry was actively misleading).
- `pkg/agent/opencode/testdata/REFRESH.md`: the rollback runbook entry — also the honest satisfaction of the #942 fixture-freshness gate (the pin value changed old→new in this PR; the 1.18.35 golden set was never deleted, the 2.4.5 additions stay for the forward port).
- `helm/Chart.yaml`: appVersion 0.44.34 → 0.44.35.

---

## The forward port inventory (verified findings, deliberately NOT fixed here — the rollback was the chosen strategy)

| Surface | V1 today | 2.x target (route table) | Notes |
|---|---|---|---|
| Raw session create | `workspace_service.go` POST `/session` | POST `/api/session` | Should move behind the seam entirely (containment, README Rule 12) |
| Adapter sessions | `adapter.go` raw V1 (create/get/list/rename/delete) | dual-stack `Client` methods exist (`SessionCreateV2` etc.) | needs the generation pin wired into `resolveWorkspaceClient` (probe `/api/info`, determinate-only cache) |
| Adapter history/send | `getHistoryV1`, raw `POST /session/{id}/message` | V2 store path EXISTS (`getHistoryV2Store`); prompt+await seam exists | the wiring, not the arms, is missing |
| MCP-wait poll | `GET /mcp` (workspace_service.go:2388) | `GET /api/mcp` (spec) | was never in the port route table — LEG 1 scan gap, now covered by the gate's root set |
| WorkspaceClient | `/provider`, `/config/providers`, `PUT /auth/:id`, `PATCH /global/config`, `/instance/dispose` | `/api/provider`, `/api/model`, credential CRUD, `/api/experimental/config`, no-equivalent (table documents the decision) | models catalog, credential push, config patch |
| SSE stream | `GET /event` | `GET /api/event` (101-type taxonomy; V2 decoders exist in the wire package) | the interactive streaming surface |

---

## Adversarial self-review

- **Is the gate a real guard or a skip-mostly test?** It is disarmed at 1.x by design — that is the supported configuration, and the armed condition is exactly the risk transition (pin ≥ 2). The bump is the only path to arming, bumps ride PRs, PRs run CI. The behavioral arm cannot be satisfied by deleting literals; the structural arm cannot be satisfied by rewording — a port must actually work.
- **Could the gate go stale-green?** The pin-parse failure is fatal (an unreadable pin disarms nothing silently); the scan failing to run is fatal; the scan finding zero literals is only reachable at 2.x with a clean tree (proven non-vacuous: it found two on the incident tree).
- **False-positive risk in the structural scan?** Pod-dial host discriminator (IP/localhost/%-placeholder) excludes external hosts; `_test.go` excluded (fixtures model servers, they don't call them); the seam packages excluded (bilingual by design). Measured: exactly the two production hits on the incident tree.
- **Does the rollback leave broken behavior?** The 2.4.5 fixtures/decoders stay in-tree unused by production — that is dormant capability, not debt; the gate documents why. Existing 2.4.5-broken workspaces recover when their pods are recreated on the 1.18.35 artifact (CHANGELOG records this).
- **Was anything else 2.4.5-pinned that needs reverting?** Swept: workflows/hack reference the pin dynamically (`grep OPENCODE_VERSION`), the contract-v2 script is parameterized by `OPENCODE_BIN` and now conditional, `ci.yml` fixture-freshness compares values (satisfied via REFRESH.md). The controller's per-arch sha256s resolve from OCI annotations stamped at build — no hardcoded digests to revert.

## Evidence

- Born-red: `go test ./pkg/agent/opencode/ -run TestRuntimePinCannotOutrun -v` on the 0.44.34 tree — 5 behavioral arms FAIL (production error shapes), structural arm flags the two literals. Full output in the session record.
- Green: same command after the rollback — both PASS (disarmed, logged).
- Package suite: `go test ./pkg/agent/opencode/ -count=1` — green (see below for the run).
- `gofmt` clean; `go vet` clean on the touched package.
- Files touched: `runtimes/opencode/Dockerfile`, `local/bootstrap.sh`, `.github/workflows/ci.yml`, `pkg/agent/opencode/pin_gate_test.go` (new), `pkg/agent/opencode/testdata/REFRESH.md`, `CHANGELOG.md`, `helm/Chart.yaml`, this worklog.
