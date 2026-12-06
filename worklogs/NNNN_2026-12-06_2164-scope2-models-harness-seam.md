# Worklog: Models routing through the harness seam — the pi model catalog (#2164 scope 2)

**Date:** 2026-12-06
**Session:** tsk-bronze-inn-refrains (epic epc-warped-archer-rockets — "pi S2/S3 platform-side integration", project "Agent DX: reference patterns")
**Status:** Complete

---

## Objective

Issue #2164 scope 2: `app.go:1375` constructed `agentoc.NewWorkspaceClient` as the ModelsHandler client at the call site — on a pi pod, `GET /provider` hit the pi bridge (the harness port serves only `/v1/pi/*` on pi) and 404'd, so the frontend rendered "failed to load models" and `PUT /model`'s push leg was dead. Route the ModelsHandler client through the harness-selection seam (the `AgentConfigWriter` ruling — `pkg/agent/agentconfig.go`: platform holds the interface; the concrete at ONE harness-selection point, "analogous to registering a database driver"). Fix the seam, not the symptom.

Charter amendments (the adversarial design review, early-tram-mines, ledger on #2164), all binding and all honored:

- **[Am. 1-adjacent, grep-pin scoping]** the one-selection-point grep pin is scoped to THIS seam (the API-side models/handler client): the pod-side MCP seam (`mcp_tools.go:58`, 18 sites, #2175) and the reload status-checker factories (#2174's `agentoc.NewClient` sites — landed mid-flight as `status_checker_factory.go`, rebase-verified) are separate scopes — the unscoped pin would go red on landing day over sites this story does not touch (post-rebase: #2174's sites live in its own `status_checker_factory.go`, still correctly uncounted — that file constructs `NewClient`/`NewStatusClient`, never `NewWorkspaceClient`/`NewModelsClient`). The scoping is pinned IN the pin test's header and cited in the PR.
- **[e2e note]** the live-cluster catalog e2e (picker loads on a real pi pod) needs provider config landed (scope 3 / #2178, merged) or the documented credential-re-save interim unblock; the per-seam unit pins do not — sequenced accordingly (no new Playwright spec; the picker e2e rides the environment where provider config has landed).
- **[Am. 3c-adjacent]** every ListAvailableModels on pi pays one control-child spawn (`podtransport.go`'s ephemeral `--no-session` child, the recorded S5 cost posture). The API's 60s catalog cache (modelCacheTTL, pinned by models_cache_ttl_test.go as one minute — not the historical 5s; review r1's docs-truth correction) bounds QPS but each refresh pays a full child spawn — the bridge-side pooled control child is flagged as the S7-measured follow-up in the PR and on the issue.

## Work Completed

### The ONE selection point — `api/internal/app/models_client_factory.go` (new)

`newHarnessModelsClient(lookup, pw, ip, log)` is where the concrete ModelClient arms are constructed (once, at wiring time) and where per-workspace dispatch resolves:

- **opencode / `""`** (the unbound/mixed-fleet encoding) → the SAME `agentoc.NewWorkspaceClient` the pre-#2164 call site built, with the same resolvers — the catalog path is byte-identical (the parity pin: structural type assertion + the shared-resolver behavioral pin).
- **pi** → `agentpi.NewModelsClient` (the new pi arm).
- **lookup errors and unknown harnesses fail CLOSED** with the typed `agent.HarnessUnresolvedError` — the #2168 lesson: no fail-open-to-default (the "hot path" rationale was already illusory — the per-call pod-IP resolution reads the same apiserver), no shape sniffing, no 404 fallback.
- Dispatch mirrors the HarnessRouter's rules: `""` (born-unbound, bind pending) dispatches the default harness and is never cached (there is no cache here at all — the handler's 60s model cache (modelCacheTTL) bounds lookup QPS exactly as it bounds catalog reads); nil lookup routes everything to the default (pre-S5 parity).

`app.go`'s models wiring now routes through the factory; the call-site construction is gone (the grep pin). The `var _ handlers.ModelClient = (*agentoc.WorkspaceClient)(nil)` assertion moved from app.go to the factory file, joined by the pi arm's assertion — both compile-time checks live at the selection point.

### The pi arm — `pkg/agent/pi/modelsclient.go` (new)

Every byte of pi wire knowledge stays in the pi package:

- **`ListModels`**: `get_available_models` over the bridge's sessionless control RPC (the same command the pi Adapter's `ListAvailableModels` issues), rendered into the **ModelClient catalog interchange** — the opencode `GET /provider` response shape (`{"connected":[...],"all":[{"id","models"}]}`) the handler's `opencodeProviderParser` consumes. Conversion rules:
  - provider grouping keyed on the model object's `provider` field; every listed provider is connected (the control child only returns models whose credentials resolve);
  - the cost block carries through when the object has one (nil = no-evidence, never "free" — free-tier classification stays the handler's zero-cost+opencode-id rule, which the pi relay entry's `opencode-relay` provider id feeds naturally);
  - the input-modality list rides `modalities.input`, preserving the #1307 tri-state exactly as `seamModelImageInfo` rules it: a present list is a KNOWN verdict (image membership), an absent list renders NO modalities block (the parser's unknown — never a false);
  - entries with no provider or no id are skipped (unroutable on every consumer — the interchange's qualified `providerID/modelID` form and pi's own `set_model` both need the provider half).
- **`PatchConfig`**: the honest typed verdict `ErrModelPushSpawnBounded` (errors.Is-able, echoing the selection): pi reads its workspace model at child spawn — `settings.json` `defaultProvider/defaultModel`, the ConfigWriter's Model source, whose restart matrix records "read at process/session start" — so the persisted selection lands via the boot chain (workspace-config.json → the pi materialize arm, #2178) and the credential resync. The handler maps the error to `applied=false` (the warn log names the spawn-bounded reason); the frontend renders its benign "Model saved — takes effect on your next message." toast. No silent fake `applied=true`, no useless `set_model` against an ephemeral control child.
- **`piModelObject` gains the `cost` block** (`piModelCost` — input/output + the pi-only cache legs the interchange drops): optional on the wire, nil = no pricing evidence.

### The transport threading — `pkg/agent/pi/podtransport.go`

`PodTransport.resolve` now threads the caller's userID to the pod resolver (it previously passed `""` internally — fine for the resolverHost the HarnessRouter wiring uses, which ignores userID, but silently ownership-blind for userID-checking resolvers). The models seam reuses the transport with the API wiring's `secretsPodIPResolver` (the opencode WorkspaceClient's exact resolver), so the pi arm enforces the same ownership contract as the opencode arm. Production routing unchanged (resolverHost ignores the argument — mutation-D pin proves the threading; all six resolve call sites updated).

### Born-red pins (every mutation verified RED→GREEN)

- **Dispatch** (`api/internal/app/models_client_factory_test.go`, recording arms — no fixed-port binding, so nothing skips anywhere):
  - `TestHarnessModelsClient_PiWorkspaceDispatchesPiArmOnly` — RED under MUTATION-A (armFor neutered to the pre-#2164 always-opencode routing): the production failure in miniature;
  - `TestHarnessModelsClient_OpencodeWorkspaceDispatchesOcArmOnly` (parity), `_UnboundAndMissingDispatchDefault`, `_NilLookupRoutesDefault`;
  - `TestHarnessModelsClient_LookupErrorFailsClosed` + `_UnknownHarnessFailsClosed` — typed `agent.HarnessUnresolvedError`, ZERO arm probes (the #2168 fail-open lesson).
- **Real arms** (the production factory, resolver-visible, no ports):
  - `TestNewHarnessModelsClient_ConstructsBothArmsWithSharedResolvers` — the oc arm IS the pre-#2164 `*agentoc.WorkspaceClient`, the pi arm IS `*agentpi.ModelsClient`, and the SAME failing pw resolver surfaces through both arms' ListModels (the shared-resolver proof);
  - `TestNewHarnessModelsClient_NoRunningPodVerdictBothArms` — `agent.ErrNoRunningPod` surfaces unwrapped on both legs (the handler's 404 mapping);
  - `TestNewHarnessModelsClient_PiPatchVerdictRidesRouting` — the REAL pi arm's spawn-bounded verdict rides the routing intact; the opencode push leg is NOT short-circuited.
- **pi wire** (`pkg/agent/pi/modelsclient_test.go`, the package-internal port seam — the fake bridge serves ONLY `/v1/pi/control/rpc`, so any opencode-shaped request would 404 exactly as in production): interchange shape (provider grouping, cost carry-through, keying, stable re-serialization), the vision tri-state (RED under MUTATION-C: dropped modality carry), userID threading (RED under MUTATION-D), no-running-pod, resolver + bridge error surfaces, malformed data, and the spawn-bounded verdict (no bridge request on the push leg).
- **Handler picker contract** (`api/internal/handlers/models_pi_interchange_test.go` — the emission side is pinned in the pi package; this pins the consumption side with the same interchange bytes, bracketing the contract without a cross-layer import): `GET /workspaces/:id/models` serves the picker payload from a pi-sourced catalog (providerIDs, availability, the #1307 tri-state, unknown-model 400); `PUT /model` round-trips (validated, persisted, `applied=false` + the push attempt verified, the follow-up GET marks the selection).
- **The scoped grep pin** (`api/internal/app/models_seam_selection_pin_test.go`): across `api/internal/app` + `api/internal/handlers` NON-TEST sources, `agentoc.NewWorkspaceClient(` and `agentpi.NewModelsClient(` each appear exactly once — in `models_client_factory.go`. RED under MUTATION-B (a reintroduced call-site construction in app.go). The header documents the [Am. 1] scoping (the pod-side MCP seam and the reload status-checker factories are deliberately not counted — separate scopes, their own selection points).

### Deliberately out of scope

- The relay checker wiring (`SetRelayChecker`) and the relay-annotation path: harness-neutral plumbing (admin-port readyz), unchanged; the pi relay entry's `opencode-relay` provider id feeds the existing free-tier classification naturally.
- The bridge-side pooled control child (Am. 3c follow-up — S7 measures it).
- The #2174 status-checker factories and the #2175 pod-side MCP seam: their own scopes, their own selection points (named in the grep pin's scoping note).

## Verification

- `go test ./api/internal/app/ ./api/internal/handlers/ ./pkg/agent/pi/ ./pkg/agent/opencode/` — all green (47.7s / 117.3s / 0.4s / 12.5s, zero skips in the new suites).
- `make fmt-check` clean; `go build ./...` clean; `go vet ./...` clean.
- Mutations A (neutered dispatch), B (call-site construction drift), C (dropped modality carry), D (userID dropped again) — each pin family verified RED under its mutation, GREEN restored.
- Fixed-port note: the harness port (4096) is unbindable in the dev container this work ran in, so the factory tests deliberately avoid fixed-port binding (recording arms + resolver-visible real arms); the wire shapes are pinned in the agent packages' own suites, which control the port, and the handlers' existing models tests bind the real port in CI.

## Review r1 remediation (docs-truth — the final head's one finding)

The AI review (round 0, APPROVED with one advisory) caught that the new comments/docs claimed the handler's model cache is "~5s" — stale by 12x: `modelCacheTTL` is **60s** (`api/internal/handlers/models.go:39`), and `models_cache_ttl_test.go` pins one minute with a comment that explicitly says "not the historical 5s" — the exact corrected claim my text reintroduced. Fixed at every site (`models_client_factory.go`, `modelsclient.go`, the worklog's two mentions, CHANGELOG, COORDINATE, the PR body via comment): the honest "60s (modelCacheTTL)" — which is *stronger* for the S7 spawn-cost argument the [Am. 3c] note makes. No behavior change; `models_cache_ttl_test.go` already pinned the truth.
