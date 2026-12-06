# Worklog: #2192 — the Am. 10 pair: the born-red pi-chat e2e + the statusz seam-routing block (the pi-epic audit's headline gap)

Branch `fix/2192-seam-routing-block` (isolated worktree `/workspace/2192-seam-block-wt`, off
origin/main `1c38e04d2` — the audit's verified HEAD). Parent #2164 (epic "pi S2/S3 platform-side
integration — the chat works end-to-end"), story tsk-alert-verdict-blooms; issue #2192's two
implemented halves (the third — the seam-level contract-harness consolidation — is NOT in this
story's charter; it stays open on the issue).

## The gap (the pi-epic completion audit, Part 2)

The per-PR charters landed every scope's seam; the EPIC-level amendments fell between them:

- **Am. 10, the statusz seam-routing block**: 1/5 built — only `config_landed` existed
  (`pkg/agentd/types.go:434-527`). No field/marker for authority:mounted, models:routed,
  mcp:seam-routed, or reload:harness-aware (repo-wide grep clean). "The block was the gate the
  e2e was to key on; neither landed."
- **Am. 10, the born-red pi-chat e2e**: UNIMPLEMENTED. The nightly rail BUILDS and DEPLOYS the
  pi delivery artifacts (`e2e-nightly.yml:131-148,236` — `controller.piDelivery`) but no leg ever
  creates a pi-harness workspace and chats through it. "The chat works end-to-end" was verified
  at the wiring level (real mux, real bridge, fixture children — `TestPiSidecarWiringIsBornRed`,
  `TestWorkflowAgentNode_PiHarness_Completes`, the four MCP round-trips) but never by the single
  end-to-end row the epic's review demanded.

## Half 1 — the seam-routing block (4 more legs, the configLandedReport pattern)

`StatuszResponse` carries a new `seam_routing` block (`pkg/agentd/types.go`): one leg per epic
seam, plus `harness` and `routed` (the AND of the five — the e2e's single gate). The discipline
is the existing `configLandedReport` one (boot_harness.go:509-527): every leg derives at its
seam's OWN selection point — the observability site never constructs a concrete arm:

- **authority:mounted** — `deps.stateAuthority != nil` (the mount `wirePiSidecarAuthority` /
  `sidecar_mode.go` / `main.go` performed). Nil is the #2164 chat-blocker class: the pi branch
  that skipped the mount left every ABI op 404'ing.
- **models:routed** — a NEW optional `agent.ModelSourceReporter` type-asserted off the runtime
  `AgentConfigWriter` (both arms implement it; compile-time assertions in both writers): the
  platform's model source ROUTED into the harness's model read. pi resolves the default
  provider/model against the rendered provider set (`resolveModelLocked` — the settings.json
  children read at spawn); opencode reports the `providerID/modelID` source that renders into
  agent-config.json's model key. The failure it names: the opencode-shaped boot write that left
  `get_state` reporting `model:unknown`.
- **config:landed** — the existing Am. 3b `configLandedReport`, summarized (Routed = Landed;
  reason/torn named). The `config_landed` FIELD stays as-is (back-compat — the torn-file detail
  surface); the block's config leg is its one-bit verdict.
- **mcp:seam-routed** — a NEW optional `agent.SeamArmReporter` implemented by both seam arms
  (`pi.SeamBridgeClient`, `opencode.Client`); the leg constructs the seam client through the ONE
  selection point (`seamClientWithPassword` — exactly what every MCP call site does) and
  type-asserts the arm, comparing it against the harness the pod reports. A reverted or
  mis-keyed seam selects the wrong arm on a pi pod → the leg names the mismatch.
- **reload:harness-aware** — `reloadArmFor` extracted as the reload seam's ONE arm-selection
  point (agent_reload.go): the handler's dispatch branches on it, and `agentReloadHandler`
  records the wired arm at construction (`recordReloadSeamArm` — the `seamPiBusyStatuses`
  package-scoped wiring-fact precedent). The leg compares the recorded arm against the arm the
  pod's reported harness selects: a hardcoded/missing key at the route wiring (the pre-#2174
  shape — the wrong-harness dispose probe) flips it; an unwired route reports red, never hides.

Wiring follows the configLanded precedent exactly: a `seamRouting` closure beside `configLanded`
at server.go's statusz construction, passed to BOTH branches — `buildPiStatuszHandler` (the
store-rendered pi statusz) and `buildStatuszHandler` (the opencode deep-introspection path).

## Half 2 — the born-red pi-chat e2e on the nightly rail

`local/pi-chat-e2e.sh` (a new step in `e2e-nightly.yml`, after the e2e suites, before the #1342
rows), riding the rail that already builds/deploys the pi artifacts:

- **R0** — enable the pi harness in the instance offer set (`instance_settings` seed + the
  API's 60s settings-cache convergence folded into the create's retry loop — no throwaway
  workspace).
- **R1** — create the pi workspace through the REAL API path (POST /workspaces with
  `harness: "pi"` — the create-time bind, owner ruling 2026-11-16), wait phase Active, and
  assert the pod's agentd container is wired `AGENTD_HARNESS=pi` (the controller wiring a
  missing env silently degrades every seam to the opencode arm — asserted directly, not left
  to the block to catch implicitly).
- **R2** — **THE GATE**: read the pod's statusz (port-forward 4098, admin bearer from the
  `workspace-pw-<id>` Secret) and assert `agent_type=pi` + all five legs routed. A red leg
  FAILS LOUDLY naming the seam and its detail (stderr dump of the full block); an agentd with
  NO block (mixed fleet) is refused loudly — never a chat against an un-gated pod.
- **R3** — the models picker: `GET /workspaces/:id/models` non-empty (the scope-2 seam; its
  #2164 failure was the frontend's "failed to load models").
- **R4** — the chat: session create → SSE listener attached (`/session-events`) → message
  deliver (the synchronous V1 turn; credentials land through the pi writer's Apply — the
  #2175 spawn-bounded ruling, no pod recycle) → stream events observed live → turn end →
  history carries the assistant's bare-marker echo (the us-63 `history_contains` discipline:
  the user prompt says "reply with exactly:", so only the assistant's part equals the token).

LLM-gated (R3/R4 are real turns): absent `LLM_BASE_URL`/`LLM_API_KEY`/`LLM_MODEL` → the #1342
loud-skip AFTER R0-R2 have already gated the block (the step env wires the secrets; the
`local/pi_chat_e2e_script_test.go` pins that wiring — the #1342 lesson: a gate on an env var
nothing populates at that scope silently retires the rows).

## The pins (born-red, each leg flips independently)

`cmd/workspace-agentd/seam_routing_test.go`:

- both harness wirings render a fully-routed block (a false baseline would fail the nightly
  forever);
- **TestSeamRouting_EachLegFlipsIndependently** — five subtests, each driving its seam's
  documented #2164 failure class (authority nil / modelless writer / torn config / the
  opencode loopback on a pi pod / the hardcoded reload key) and asserting EXACTLY that leg
  flips (the `legName` five-tuple equality — independence is what makes the block a locator,
  not just an alarm) plus the AND-gate follows;
- both statusz branches carry the block in their JSON (parsed end-to-end through the real
  handlers).

`pkg/agent/pi/configwriter_modelsource_test.go` + `pkg/agent/opencode/configwriter_modelsource_test.go`
— the ModelSourceRouted pins (resolved / no source / unresolvable-against-provider-set).
`local/pi_chat_e2e_script_test.go` — the glue pins (bash syntax, nightly registration, the
block-gate structure, the LLM-creds wiring, and the GATE ITSELF executed against fabricated
red/green/absent blocks: red exits 1 naming the seam, green passes, absent is refused loudly).

## Verification at this worktree

- `make fmt-check` clean; `go build ./...` and `go vet` clean
  (cmd/workspace-agentd, pkg/agent/..., pkg/agentd, local).
- `go test ./cmd/workspace-agentd/ -count=1 -skip 'TestSupervisePiSubprocess_GracefulShutdown|TestSupervisePiSubprocess_RepeatSignalExitsAtOnce'`
  → ok (the two skipped supervise-pi subprocess rows fail AT HEAD `1c38e04d2` in this sandbox
  too — verified on the detached audit worktree — pre-existing, environment-class, not this
  PR's regression; they pass in CI per the audit's executed pin set).
- `go test ./pkg/agent/... ./pkg/agentd/ ./local/ -run 'ModelSource|TestPiChat'` → ok; the
  full `./pkg/...` + `./local/` suites green.

## Not done (on purpose)

- The seam-level contract-harness consolidation (issue #2192's third gap) — out of this
  story's charter; the issue keeps it.
- The models leg certifies the POD-side half of the models seam (the model chain). The
  API-side half (the picker factory) is covered by R3 driving the real route — not by a
  statusz leg, because the factory is API-process state an agentd statusz cannot certify
  honestly.

## Review round r1 (CHANGES_REQUESTED -> fixed)

The AI review (round 0, head 9e7e13a77) approved half 1 (the block) and filed three
glue-level findings on half 2 — all fixed:

- **pi-chat-e2e-credentials-route-404 (correctness)**: R4's credential step drafted
  `PUT /api/v1/workspaces/:id/credentials` — a route that does not exist anywhere in the
  API (the reviewer verified the router exhaustively; test.sh's same-shaped leg is dead
  code the moment secrets are set). Rewritten to the REAL user flow: `POST
  /api/v1/provider-credentials` ({name, kind: openai_compatible, slug: litellm, apiKey,
  baseURL, modelAllowlist}) → `POST /:id/bind/:WS_ID` → `PUT /workspaces/:id/model`
  (applied=false on pi is the honest spawn-bounded verdict, never a gate) → a bounded
  picker poll until the model lists (the resync-delivery convergence — R3 is now the
  models seam END-TO-END: credential -> bind -> selection -> picker). The call shape is
  LOCKED by the ExecuteSmoke's SMOKE_CURL_TRACE assertions (below).
- **nightly-llm-model-qualified-default (robustness)**: the step's LLM_MODEL fallback
  was the graceful-restart suite's qualified form (litellm/glm-4.7) while this script
  consumes the BARE id. Fixed both ways: the fallback is now bare (glm-4.7) AND the
  script normalizes a qualified `litellm/` prefix at the top (either owner setting
  works); `TestPiChatE2EWorkflow_BareModelDefault` pins the fallback carries no `/`.
- **pi-chat-missing-executesmoke (test-integrity, rule:14)**: `TestPiChatE2EScript_
  ExecuteSmoke` runs the script under the shared shims to a pinned-depth row verdict
  (dies at the R3 picker poll, PAST the credential row), with the trace asserting the
  credential row used the real routes and NEVER the dead workspace-scoped PUT. The
  shared shims gained three general arms: the curl shim answers `/v1/statusz` with a
  green five-leg block + a `SMOKE_CURL_TRACE` observability line; the kubectl shim
  answers the AGENTD_HARNESS env probe. The script also joined the repo-wide
  ExecuteSmoke table (no-LLM shape: the block gate executes, then the loud SKIP-green
  verdict).

The ExecuteSmoke earned its mandate immediately — it caught three real corpses the
needle pins could not see: the script never called `harness_start` (PGPOD/AUTH_TOKEN
unbound — it would have died at R0 on a real cluster), `cleanup_pi_chat`'s trailing
false `[[ -n "" ]] &&` aborted the EXIT trap under `set -e` (the exit 0 became 1 and
the chained lib port-forward cleanup never ran), and the LLM_MODEL normalization ran
before its `:-` default (unbound under `set -u`).

**CI round 0 also tripped a latent data race** in `TestPiSidecarWiringIsBornRed`
(`sessionstate_pi_wiring_test.go`): the test's sink handler wrote the shared `gotPath`
unguarded while the wiring's background arms probe the bridge concurrently with the
interrupter's abort dance — reproduced at the MERGE BASE with `-race -count=5`
(pre-existing, first-flake timing; not this diff's regression). The owner's #2199 landed
the same mutex guard on main (the piBridgeCapture pattern, root-caused to the pump's
session-dir scan GET overlapping the dance's /rpc) while this branch was in review; the
rebase onto `53a68b8ac` resolves the collision by taking MAIN's fix verbatim and dropping
this branch's duplicate — one fix, the landed authority's shape.

Verification after r1: `make fmt-check` clean; `go build ./...` + `go vet` clean;
`TestPiSidecarWiringIsBornRed -race -count=8` green; the repo-wide ExecuteSmoke suite
(10 scripts incl. pi-chat) green; the full `./local/` + writer suites green.

## Review round r2 (CHANGES_REQUESTED -> fixed)

Round 0's fixes were verified as landed, but the rewritten R3 cluster carried two fresh
defects in the same never-executable class (both findings `zesty-cipher-rambles`, both
verified here against HEAD before fixing):

- **pi-chat-picker-poll-shape-mismatch (correctness, blocker)** — the picker poll parsed
  the models response as grouped provider catalogs (`all`/`data`, `g["models"]`), but
  `GET /api/v1/workspaces/:id/models` renders the FLAT annotated list
  (`{"models":[{id,providerID,...}],"currentModel",...}` — models_handler.go:217-221,
  the `annotatedModel` type at models.go:118). `groups` was `[]` on every iteration: the
  row died "the models picker never listed" at 120s on a PERFECTLY HEALTHY nightly.
  Fixed: the poll parses `d.get("models", [])` flat, matching `m["id"]` with SetModel's
  own documented convention (the full catalog ID first, then the first-slash-stripped
  flat form — slashed catalog IDs match whole).
- **pi-chat-put-model-races-delivery (robustness, major)** — `PUT /workspaces/:id/model`
  fired immediately after the bind, but the bind's delivery is explicitly asynchronous
  (`MarkCredentialChanged` is best-effort, user_provider_credentials.go:369) while
  `SetModel` validates against the LIVE catalog and 400s "model not found in workspace
  catalog" (models_handler.go:270-272) — and the script died on any non-2xx, false-reding
  deterministically before the 120s convergence wait the row itself declared necessary.
  Fixed: the selection moved INSIDE the convergence loop — one bounded 40x3s loop that
  polls the picker, PUTs on a match, treats exactly the delivery-lag 400 as retryable,
  and dies loudly on every other verdict.

The ExecuteSmoke now executes the REAL response shapes (the round's fix-cost, both
findings): the shared curl shim gained state-armed arms — `GET
/workspaces/smoke/models` answers the real flat annotated shape, EMPTY for the first
`SMOKE_PI_CHAT_MODELS_DELAY` polls (the async delivery), then lists the model; `PUT
.../model` answers SetModel's 400 for the first `SMOKE_PI_CHAT_PUT_400S` attempts, then
its 200 body; `/session-events` answers real `data:` event lines. The test asserts the
poll iterated past the delay, the PUT retried (>=2 calls, the 400 then the 200) and
FIRED ONLY AFTER the converging poll (index ordering), R3's ok markers land, and the
death point moves to R4's marker-dependent history row — the deepest shimmable row
(MARKER is random per run, so the echo can never match under shims). Two structural
needles joined BlockGatePresent (the flat `d.get("models", [])` parse; the tolerated
`== "400"`).

Mutations, each RED -> restored green: the grouped parse resurrected dies "the models
picker never listed" against the shim's healthy catalog (the exact finding-1 corpse);
the 400-tolerance branch removed dies "model selection -> HTTP 400" on the shim's
first PUT (the exact finding-2 corpse — the pre-convergence PUT race).

Verification after r2: `go test ./local/` green (37s, incl. the repo-wide ExecuteSmoke
table — the shim arms are inert for every other script, state-gated); the targeted
`TestPiChatE2E*` suite green; `make fmt-check` clean; `go build ./...` + `go vet
./local/...` clean; `bash -n` clean. The "Origin plugin freeze pin" CI failure is
pre-existing across sibling PRs (#2198, #2200 fail the same job at their heads) — not
this diff's regression.
