# Worklog: the remaining adapter verbs onto the V2 seam + the full-surface pin gate

**Date:** 2026-12-10
**Session:** tsk-sober-kelp-wounds (#2269 — the port-remaining-verbs lane, the #2267 review's follow-through)
**Status:** Complete (branch `port/remaining-verbs` from `origin/main` @ a6c0ca324 — the #2267 merge landed there as 0.44.36 while this story was being set up, so the charter's "from origin/main" is the literal base; the five-verb gate and the dual-stack arms it extends are IN that base)

---

## Objective

Issue #2269's table — eleven adapter verbs still speaking the deleted V1 routes after PR #2267's five-verb port — plus the class fix: the pin gate must cover the FULL adapter surface so no future port can claim completeness while skipping verbs.

## The gap (verified, not guessed)

The AI reviewer on PR #2267 found what the five-verb gate structurally could not: eleven verbs whose V1 routes are deleted on 2.x pods. Born-red proof (§1 of the evidence gist — the pre-change tree at `a6c0ca324` carrying HEAD's gate file): the extended gate's fifteen new arms fail with EXACTLY the issue's risk-section shapes — POST verbs 405 (`POST /question/…/reply`, `/instance/dispose`), GET/PATCH/DELETE/PUT verbs silently "succeed" against the web-app HTML catch-all (rename, delete, setAuth, PatchConfig, ListModels — the never-landed class), and Stream yields zero events (the silent zombie).

## The design

### The dispatch — the story-2 seam discipline, every remaining verb

Each verb resolves as before (the ONE bounded `/api/info` body-read pins the client's generation), then takes its arm; the V1 bodies are untouched below the dispatch lines (LEG 3 — the rollback state's wire, byte-identical, pinned by `TestAdapterV1Path_RemainingVerbs`).

### Per-verb wire decisions (each pinned by a wire-shape test)

| Verb | V2 arm | The load-bearing choice |
|---|---|---|
| RenameSession | PATCH /api/session/:id | `SessionRenameV2` verbatim — the V1 PATCH's silent HTML-200 trap gone |
| DeleteSession | DELETE /api/session/:id | `SessionDeleteV2` — the typed 404 stays the #2176 idempotent miss |
| CountMessages | the cursor walk | the BODY cursor replaces V1's X-Next-Cursor header; exhaustion is the cursor's ALONE (never a page-length heuristic — the loopback twin's one rule); same 500×40 ceiling, same `ErrMessageCountTruncated` verdict |
| ListPending | /api/form + /api/permission/request | the global lists through `ParseAskListV2` + `DialectV2`'s item parsers (ask_v2.go — shared with agentd's fold wiring); the SAME error contract: `ErrPendingUnavailable` = pending set unknown, never a phantom empty |
| AnswerQuestion | the session-scoped form reply | ONE list read resolves BOTH the session scope and the field keys (a list entry IS a bare Form.Info); the body is `FormReplyBodyV2`'s `{answer:{fieldKey:value}}`; the answer GROUPS flatten (the Act regime's data-loss rule); the label→value mapping through the field's options |
| ReplyPermission | the session-scoped permission reply | `PermissionReplyBodyV2` — `reply` renamed `decision`, values identical, the message on the same key |
| RejectInput | frm_ → form DELETE; per_ → decision reject | the V1 prefix discipline re-based on the 2.x id vocabulary (`DialectV2.KindByPrefix`); unprefixed ids keep the V1 probe order (form first, fall through to the permission reply) |
| Stream | GET /api/event | the same data:-only framing and scanner bounds; `translateSSEEventV2` maps the renamed taxonomy onto the V1 translator's contract outputs (execution.*→status, text.delta→PartDelta, inbox.enqueued→MessageStart, form.created→InputRequest); unknown types drop silently (the V1 contract) |
| VerifyDelivery | the V2 store | resolve-then-dispatch; the V2-store core `AdapterV2` already had; the V1 walk's wire unchanged below |
| setAuth | POST /api/credential | the provider slug keys the entry (id = integrationID = label); value = Credential.Key (the custom baseURL in the metadata, as before); activate=true mirrors V1's last-write-wins; a 409 (re-push) takes delete+recreate — the 2.x CRUD has NO value-update route (PATCH is label-only); the retryWithBackoff posture preserved |
| ListModels | GET /api/model | the Model.Info catalog parsed into the SAME two interchanges (agent.ModelCatalog for the ModelClient seam, []session.ModelInfo for the contract) — enabled is the 2.x connected truth, `capabilities.input` carries vision (tri-state, #1307), the first cost entry the per-model cost |
| PatchConfig | PATCH /api/experimental/config | the narrow Config.Patch translation: `{model:"prov/model"}` → `{agents:{build:{model:…}}}` (the global default model IS the build agent's model on 2.x); `shell` passes verbatim; any OTHER key is a LOUD refusal that never touches the wire — a silent drop is the never-landed class this port ends |
| DisposeInstance | POST /api/location/reload | the port DECISION (the portRoutes row updated): instances became locations — the reload re-reads the configuration the staged credentials just wrote; the V1 POST 405s on 2.x |
| agent_reload.go's unpinned NewClient | pinned from the process latch | `WithServerGeneration(agentdServerGeneration.Load())` at construction + the per-call re-pin (the credential stager's boot-window discipline), pinned by `TestAgentReloadHandler_ConstructsGenerationPinnedClient` |

### The gate — five verbs → the FULL adapter surface (#2269's class fix)

`pin_gate_test.go` now enumerates EVERY method of `agent.Adapter` (26) and the seam's `AgentClient` (5) in two arm tables. `TestPinGateCoversFullAdapterSurface` reflects both interfaces against the tables — UNCONDITIONALLY (whatever the pin reads): a verb added to either interface without a row fails the gate, a stale row fails it, a no-wire row must carry its rationale, a wire row must carry a drive. The behavioral arms (25) drive against the fake 2.x server through the REAL resolve probe; each asserts the V2 route dialed and the V1 route never (per-arm request-log isolation so the born-red evidence names the verb that dialed the V1 route). The mutation drill (§5): dropping a row yields `PIN-GATE GAP: agent.Adapter verb "DeleteSession" has no gate row — a verb outside the gate is a verb a future port can silently skip (#2269's class)`.

The fake 2.x server grew the full route surface the arms need (rename/delete/model/interrupt/active, the form+permission lists and their session-scoped reply/cancel routes, /api/model, the experimental config, the credential create, the location reload, /api/event with data:-only frames).

## Work completed

- `pkg/agent/opencode/adapter.go` + `adapter_v2.go`: the generation dispatch on the nine remaining adapter verbs + the ask-surface/stream/count/verify arms (the arms, the pending-resolution helpers, the V2 frame translator).
- `pkg/agent/opencode/verifydelivery.go`: the shared `VerifyDelivery` dispatch.
- `pkg/agent/opencode/client.go` + `client_245.go`: setAuth/PatchConfig/DisposeInstance dispatches + `CreateCredentialV2`/`DeleteCredentialV2`/`setAuthV2`/`PatchConfigV2`/`ReloadLocationV2`; `AvailableModels`' V2 arm.
- `pkg/agent/opencode/agent_client.go` + `provider_catalog.go`: `WorkspaceClient.ListModels`' dispatch + the 2.x catalog parsers (`parseModelCatalogV2`/`parseModelCatalogContractV2`).
- `cmd/workspace-agentd/agent_reload.go`: the generation-pinned construction (+ its pin).
- `pkg/agent/opencode/port_regression_test.go`: the portRoutes instance-dispose row — the port decision recorded (`POST /api/location/reload`).
- `pkg/agent/opencode/pin_gate_test.go`: the full-surface gate (the tables, the reflection guard, the 25 arms, the extended fake).
- `pkg/agent/opencode/adapter_v2_remaining_test.go` (new): the wire-shape pins per ported verb + the V1 byte-identity pin (`TestAdapterV1Path_RemainingVerbs`), the `v2WireFake` gaining a query-aware responder map (the cursor-walk pins).

## The pins

| Pin | What it holds |
|---|---|
| `TestRuntimePinCannotOutrunAPIConsumers` (full surface) | 20 adapter arms: NoError/shape + the V2 route dialed, the V1 route never — born-red with the issue's exact shapes (§1) |
| `TestRuntimePinCannotOutrunSeamClientSurface` | the 5 AgentClient arms (ListModels, PatchConfig, DisposeInstance, GetSessionStatuses, StageCredentials) — the #2269 client-level rows |
| `TestPinGateCoversFullAdapterSurface` | the reflection guard — full coverage, both interfaces, unconditional; teeth proven by the mutation drill (§5) |
| `TestAdapterV2Arms_*` (remaining) | the wire per verb: route + payload + mapping (the count cursor walk, the form-reply body with label→value, the decision-key body, the frm_/per_ discipline, the credential create-or-replace, the config translation + loud refusal) |
| `TestClientV2Arms_*` | the client verbs' exact bodies (the slug-keyed credential with activate, the build-agent model translation) |
| `TestAdapterV1Path_RemainingVerbs` | the 1.x wire per ported verb — byte-identical to the pre-port posture (probe + V1 routes + bodies) |

## TDD / mutation evidence

| Tree | Result |
|---|---|
| Pre-change (worktree @ a6c0ca324 + HEAD's gate file) | **15 arms FAIL** with the exact incident shapes (§1); the 10 already-ported arms PASS; the coverage guard PASSES (the tables are complete — the class fix holds even while the port is unfinished) |
| HEAD (74f8f2729) | the full gate PASSES (25 arms + guard + structural arm); all wire pins PASS; `go test ./pkg/agent/opencode/...` green; `-race -short` green; `api/internal/handlers` green; `cmd/workspace-agentd` reload-handler pins green; gofmt/go vet (incl. `-tags=integration`)/golangci-lint 2.13.1 clean |
| Mutation drill (scratch edit, never committed) | dropping the DeleteSession row → `PIN-GATE GAP: agent.Adapter verb "DeleteSession" has no gate row` (§5) — the coverage guard bites |
| Pre-existing failures (both trees, identical sets) | `api/internal/app` board/lease-liveness tests (29) and `cmd/workspace-agentd` pi-subprocess tests (8) fail IDENTICALLY on pristine `origin/main` — environmental to this sandbox (the ambient token env + the read-only /exchange), NOT this port (§4b: the diffed failure lists) |

Full command output in the evidence gist.

## The review round (round 0 → fixed, f97ea0185)

The PR's round-0 review (CHANGES_REQUESTED against 517ec3c6) found two
error-contract gaps in the ported arms — both validated empirically by
the reviewer, both re-confirmed by me before fixing, both pinned
**born-red first** (§6 of the gist: the new pins applied to the
pre-fix tree 517ec3c6):

1. **`listPendingV2` 404 (correctness, adapter_v2.go:477)** — a 404 on
   a 2.x list route wrapped `ErrPendingUnavailable`, flipping every
   pending poll to unknown-with-warn where the V1 arm (adapter.go's
   404 skip) and `pkg/agent/adapter.go`'s ListPending contract preserve
   the 404-authoritative empty. Fixed with the per-route 404 branch
   (the family reads as the documented empty, the error body never
   reaches the array parser, the OTHER family still lists). Pinned by
   `TestAdapterV2Arms_ListPending_ListRoute404` — born red with the
   reviewer's exact reproduced string
   (`agent pending-input endpoints unavailable: GET /api/form: GET
   /api/form returned 404`).
2. **`setAuthV2` fail-fast (robustness, client_245.go:461)** —
   definitive non-409 4xx verdicts were retried the full 3 attempts
   (~3.5s stall, duplicate failing POSTs) while the arm's own comment
   claimed the V1 fail-fast posture. Fixed: `classifyV2Error`'s
   verdicts now ride `v2StatusError` (a status carrier whose
   Error/Unwrap delegate — verdict text and type chains unchanged),
   the closure wraps definitive verdicts in `nonRetryableError` via
   `failFastV2` (the create AND the 409 replace path), and
   `nonRetryableError` grew a delegating `cause`. Pinned by
   `TestClientV2Arms_StageCredentials_Definitive4xFailsFast` — born
   red: posts=3, deletes=3, 3.58s; green: one attempt, sub-second.

The follow-up CI run also surfaced a flake this round fixed:
`TestPiRedeliveryAfterAnsweredTurnNoOps` (cmd/workspace-agentd, the
#2257 pin — not this port's code) raced the fake pi child's write
order: the cmds-log line lands before the persisted user entry, and
the test polled only the cmds log. The answer-append now waits for
the entry to land (`require.Eventually`, the assertion's own
message). The failing run (48491811283) is the only red in `go test
./...` there — `pkg/agent/opencode` (24.755s), `filediff`, and `wire`
were all green in it.

One CI check stays red and is NOT this branch's: `Origin plugin
freeze pin` fails with `ERR_MODULE_NOT_FOUND:
runtimes/opencode/plugins/llmsafespaces-origin.js` **identically on
main's own head** (run 48478734197, the 0.44.36 push — the 2.4.5 pin
re-advance 9a106cac4 moved the plugin to the `llmsafespaces-origin/`
directory and the probe's import was never updated). Evidence: the
same ERR_MODULE_NOT_FOUND on main and on this branch, byte-identical;
this branch's `Test (-short)` failure class (the models fake) is
FIXED by 517ec3c6 — main is strictly redder than this branch.

## Adversarial self-review

- **Is the full-surface gate's coverage guard honest?** The rows are checked against the interface by reflection — adding an `agent.Adapter` method without a row fails, and a row whose method vanished fails. The no-wire rows must state why (asserted). What the guard cannot see: a wire verb whose arm exists but asserts nothing — the arms all assert V2-present/V1-absent, and the per-arm log isolation keeps those assertions meaningful.
- **Why are Stream and VerifyDelivery ported when the #2269 table lists eleven?** The table's verbs plus the full-surface gate's own demand: the gate covers EVERY wire verb, and Stream/VerifyDelivery dial V1 routes that die on 2.x (the zombie stream and the failed delivery oracle). A gate that skipped them would be the five-verb gate's mistake again.
- **The AnswerQuestion session resolution costs a list read.** One GET before the reply — V1's sessionless route is gone on 2.x, and the session scope is knowable only from the pending set the caller just saw. The same read gives the field keys (the reply body needs them); one round-trip serves both.
- **Is create-conflict-delete-recreate safe for credentials?** It only runs on a 409 (a re-push); the window between DELETE and POST is the reload flow's own sequential step (stage → reload), and the alternative — silently leaving a stale key — is the incident class itself.
- **The Model.Info `enabled` reading.** The 2.x catalog's per-model enabled flag is the only connectedness signal the route carries; the port reads it as the connected truth for both interchanges, documented on the parser. The wire pin (§3) holds the mapping.
- **PatchConfig refuses unmappable keys loudly — is that a regression for callers?** The only production callers send `{model}` (SetModel, the models handler); `shell` passes; anything else was ALREADY not landing on 2.x (the route's schema rejects it) — the refusal converts a silent drop into a diagnosable error.
- **Could a 1.x pod ever take a V2 arm?** The resolve probe's fail-closed discipline (generation.go) answers this for every verb at once — unchanged by this story.
- **Does the gate still enforce the structural arm?** Yes — `TestRuntimePinCannotOutrunRawServiceWire` unchanged, green at the 2.4.5 pin.

## Round 1 (the reclaim continuation — the two CI reds)

The port was complete and review-approved at head 7340b05d2, but the
full CI run (48498819093) and the first failed-jobs re-run exposed
TWO red jobs the round-0 story could not have seen (the build-matrix
red completed at 08:05:45Z, seconds after the prior claim lapsed at
08:05:35Z). This round: re-verify, root-cause both, fix the one this
branch's merge would newly surface on main, keep the other's
reviewer-blessed disposition (§7 of the gist — the full evidence).

- **Re-verified at 7340b05d2**: `go test ./pkg/agent/opencode/...`
  (19.3s), `-race -short` (27.7s), `api/internal/handlers` (93.9s),
  and the round-0 pair + the #2257 flake pin in cmd/workspace-agentd —
  all green. CI run 48498819093: Lint, both Test jobs, Harness ABI,
  Frontend, every build job, SDK contract, govulncheck, posture gate,
  and the PR review (APPROVE) all green — exactly two reds.
- **Red 1 — "Origin plugin freeze pin"**: pre-existing on main,
  byte-identical (main 0392446e run 48478734197; this branch's job
  AND its re-run; plus a local `node` repro). Root cause: 9a106cac4
  (#2267) moved the plugin into a directory; the #1530 probe's import
  was never updated. The real repair (host-module stub + the
  `server()` dispatch) belongs to the #2267/#2255 follow-up lane —
  disposition unchanged (the APPROVE explicitly accepted the honest
  disclosure of this red on main; this diff touches neither the
  plugin nor the probe).
- **Red 2 — "Build Opencode (linux/amd64)", the overlay mode pin**:
  deterministic (original + re-run fail identically — not a docker
  flake). Root cause, proven locally: `tar -tvf` prints directory
  entries WITH a trailing slash, and the check's awk accepted only
  the slash-less form — the directory IS in the image (its parent and
  its index.js both match), but the pattern could never match a
  directory. The step's own `/plugins` check 20 lines up accepts both
  forms; this one forgot the slash. Introduced by 9a106cac4 and never
  run green anywhere — every run since that merge skipped the build
  matrix (main's Test jobs are red); this branch's Test green is what
  first ran it. **Fixed** (this round's only code change,
  `.github/workflows/ci.yml`): the awk now accepts both forms,
  mirroring its dmode sibling — born-red/green proof in §7 (the old
  pattern returns empty on a tar that CONTAINS the dir; the new one
  matches `drwxr-xr-x`, traversal-bit check still bites). This
  branch's merge un-skips main's build matrix, so leaving this red
  would newly redden main — a one-line, locally-proven fix instead.

## Evidence

- Evidence gist (unlisted): https://paste.thekao.cloud/mike/1db67828f2e445d39ac3240bb232f7e0
- §1 born-red on the pre-change tree (15 arms, the exact incident shapes); §2 the full-surface gate green at HEAD (25 arms + coverage + structural); §3 the wire pins per verb; §4 the full suites + the lint/vet/gofmt/golangci runs (§4b the pre-existing-failure diffs, both trees); §5 the coverage-guard mutation drill; §6 the round-0 review pair (both pins born red on the pre-fix tree, green after); §7 the round-1 continuation (the re-verification, the two CI reds root-caused, the awk fix's born-red proof, the freeze-pin main-parity re-confirmation).
- Branch `port/remaining-verbs` from `origin/main` (a6c0ca324) — MERGED as PR #2271 (merge 960192633, 2026-12-10 ~08:19Z; 74f8f2729 the port, 517ec3c6 the models-fake follow-through, f97ea0185 the round-0 review pair, 7340b05d2 its worklog). The round-1 awk fix rides the follow-up branch `fix/2269-overlay-pin-awk` off the merged main — the port's merge makes main's Test jobs green, which un-skips the build matrix and surfaces the overlay landmine there.
