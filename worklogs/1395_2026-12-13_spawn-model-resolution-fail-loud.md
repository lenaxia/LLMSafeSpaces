# Worklog NNNN — the no-silent-fallback contract for model resolution: writer fail-loud + spawn pre-flight (tsk-cloven-loggia-thirsts)

**Worker**: pi agent (task tsk-cloven-loggia-thirsts, claim token 463c206a)
**Worktree**: /workspace/wt-spawn-model-fail-loud — branch `fix/spawn-model-fail-loud` (from origin/main @ 0d575da0d)
**Story**: tsk-cloven-loggia-thirsts — "config that cannot resolve must never degrade silently to a fallback" (the 2026-12-13 orchestrator incident)
**Evidence being fixed**: the pi config writer SILENTLY OMITTED settings.json when the workspace model could not resolve against the rendered provider catalog (the pre-fix package contract: "an unresolvable id is omitted from settings.json" — configwriter.go:78) and the apply SUCCEEDED; spawned sessions fell back to the harness default (opencode-relay/big-pickle) whose free tier was 429-exhausted; workers born dead produced zero-part turns, the board burned attempts through lease-quiet/nudge cycles, and four stories hit the failure terminus ~7.5h before the operator noticed. Degradation was invisible at every layer — writer (omit), spawner (minted doomed sessions), runtime (turns "completed" empty).

## The fix (three layers, one contract)

1. **Writer render fail-loud** (`pkg/agent/pi/configwriter.go`, `pkg/agent/opencode/configwriter.go`, `pkg/agent/agentconfig.go`):
   - pi: a model source CLAIMED by the writer lifetime (Apply with a non-nil Model) that does not resolve against the rendered provider set is a RENDER ERROR — `agent.UnresolvedModelError{Model, Available}` naming the unresolvable id and the available provider/model catalog (`availableCatalog`, deterministic sorted). Apply fails, files untouched (the render builds bytes in memory before writing — the error precedes any write), state rolled back. **The omission path is gone**: buildSettingsJSON no longer mints a default-less settings.json from an unresolvable apply; the package comment states the new contract.
   - pi **inherited-source carve-out** (the sanctioned degrade shape, batch-atomicity): a writer lifetime that INHERITED a selection from disk (loadExistingSettings seeds `defaultProvider/defaultModel` — a prior lifetime's verified selection, or pre-fix disk state) does NOT hard-fail a render whose provider batch orphans it — that would wedge the boot (`ApplyProviders` error ⇒ exit 3) before the model leg could re-claim. The carve-out stays loud: the default keys leave settings.json (never poison pi's startup model), the model-resolution marker records the failed selection (healthz relays it into AgentHealthy), and `ModelSourceRouted` reports `UnresolvedModel` (statusz models leg + the spawn gate). Tracked by `modelFromDisk` (cleared by any Apply(Model) claim); snapshot/rollback preserve it.
   - opencode: render-time verification in `rebuildLocked` with the boot resolver's semantics verbatim (`resolveModelWithProvider`, cmd/workspace-agentd/secrets.go): qualified "prov/model" requires provider existence + allowlist claim (first-party no-allowlist ⇒ existence stands), flat requires a claim; unresolvable ⇒ typed render error. opencode is STRICT on every render (no carve-out needed: its materialize arm writes the config directly and owns the omit+marker surface, so a hard render error can never wedge a boot; the resync's 500 is the loud surface, and the pod keeps last-good bytes). `ModelSourceRouted` is strengthened to RESOLVE against the rendered provider map (providerRaw + the relay entry) — the statusz leg is honest over poisoned disk state (pre-fix it reported routed for any qualified form).
   - boot chain (`cmd/workspace-agentd/boot_harness.go`): the pi arm's `applyModel` on a refused claim writes the model-resolution marker at the pi warn path (healthz continuity — the writer no longer writes it for claims, its render never reaches the marker step) and warns LOUD with the resolution context; on success it removes any stale marker; `applyFallbackModel` removes the marker when no embedded default exists (a cleared selection must not keep refusing spawns).
   - seam types (`pkg/agent/agentconfig.go`): `UnresolvedModelError` (shared typed render error) + `ModelSourceState.UnresolvedModel` (the id, named for statusz and the gate).

2. **Spawn pre-flight** (`cmd/workspace-agentd/model_preflight.go` NEW, `workflow_execute.go`, `server.go`): the agent-node execution gains a model gate BEFORE the session create and ahead of the A8 registry probe (config-time first: an in-memory writer probe + one small marker read — ~100ms-class against the incident's hours of attempt burn). Refusal rides the 200 envelope as `agentd.ErrorCodeModelUnresolved = "model_unresolved"` (the A8 pattern). Gate inputs (the surfaces statusz/healthz already read): (a) the runtime writer's `ModelSourceRouted` — unrouted WITH a named `UnresolvedModel`; (b) the harness-keyed model-resolution marker (`harnessModelWarnPath`, the healthz derivation extracted so gate and health endpoint cannot diverge). Empty-source-without-marker PASSES (no configured selection outstanding — the harness-default capacity case is the sibling story's runtime territory).

3. **Board surface** (`api/internal/app/board_spawner.go`, `pkg/board/{spawn_refusal.go NEW, spawn_fire.go, engine.go}`): the spawner branches on `model_unresolved` and returns the typed `board.SpawnRefusedError{Code, Detail}` — NO degrade arm (a model problem is not persona-shaped; re-dispatching would churn identically). The board classifies the refusal in spawnSync: the failed-fire event classifies the episode `spawn_refused` (payload carries `refusal_code`/`refusal_detail` — a config defect to fix, distinct from `spawn_error` outages) and dresses the STORY's `wait_reason` with `spawn_refused (model_unresolved): <detail verbatim>` in the same transaction, guarded on the claim token (a moved claim is not ours to dress), capped at MaxWaitReasonBytes. The claim still sits — the lease-lapse ladder owns convergence (a refusal never revokes a claim, R9); what changed is visibility. The dress clears on the next mint (episode state, migration 000060).

## Tests (born-red, TDD)

- **Born-red demonstrated behaviorally**: the writer pins were written FIRST and run against the pre-fix tree (`git stash` round-trip): every resolution-failure row failed with "An error is expected but got nil" (the apply succeeded, the omission landed) — `TestApply_UnresolvableModelClaim_FailsLoud` (pi) / `TestApply_UnresolvableModel_FailsLoud` (opencode), then GREEN with the fix.
- **Class-level matrix** (resolution failure points × both writers): unknown flat model id / missing provider (qualified) / provider-without-the-model (qualified + allowlist) / relay-not-claiming — each asserting the typed error names the id AND the available catalog, nothing was written (no default landed), and the writer state rolled back. Happy-path guards: existence-stands (first-party no-allowlist), allowlisted claim, relay-qualified claim in the same render, clear-not-a-claim, re-claim after provider rotation.
- **Carve-out pin** (`TestApply_DiskSeededUnresolvableModel_CarveOutStaysLoud`): the inherited stale selection renders on (no boot wedge), loses its keys, keeps the marker + `UnresolvedModel` loud.
- **Pod-side gate** (`cmd/workspace-agentd/workflow_model_gate_test.go`): the 200-envelope refusal with NO session created and NO charter dispatched, firing ahead of the A8 probe (agentListProbe==0); the routed leg dispatches; the nil gate is inert (legacy callers byte-identical); the gate-input unit matrix (writer-unresolved / marker-present naming the id / both absent → pass).
- **Spawner** (`api/internal/app/board_spawner_model_refusal_test.go`): the typed refusal with the detail verbatim, no degrade/retry dispatch past it, the ordering pin (refusal wins over the A8 persona degrade), and the contrast pin (other session-less codes keep the plain spawn-failure contract).
- **Board** (`pkg/board/spawn_refusal_integration_test.go`, PG harness — CI): the wait_reason dressed on the story with the typed code + detail, the spawn_refused event with the refusal payload, the claim still live and NOT pending_input (the ladder keeps converging), the plain-429 contrast (no dress, spawn_error kept), and the mint-clears-the-dress leg.
- **Updated old-contract pins** (they pinned the omission): pi `TestConfigWriter_MarkerDefaultsInsideAgentDir` + `TestApply_ModelResolutionWarningParity` + `TestModelSourceRouted_UnresolvableAgainstProviderSet` + the HotVsRestartMatrix model leg (claims now stage resolvable providers; the unresolvable rows assert the typed error); opencode `TestApply_ModelOnly_RendersModel` + `TestModelSourceRouted_ResolvedAfterSet` (stage the provider the claim stands on).

## Verification

- `go build ./...`, `go vet ./...` clean; `make fmt-check` green.
- Full `go test ./...` (900s): ALL packages green EXCEPT the pre-existing environment-dependent pi-supervisor failures (TestPiRefreshEnv_*, TestPiSupervisor_SetSpawnEnvStores, TestPiChildCmd_ParentWinsOnDeltaConflict, TestSupervisePiSubprocess_* — verified failing IDENTICALLY on the base commit via `git stash` round-trip; TestInjectCallerSession_DerivationCacheTTL is a full-suite parallel flake, green in isolation twice).
- `go vet -tags integration ./pkg/board/` clean (the PG pins compile; they skip without TEST_DATABASE_URL locally — the sandbox has no postgres server binaries — and run in CI per the repo convention).
- Behavior notes for review: (a) a pi boot with an unresolvable workspace default now warns loudly + writes the marker + KEEPS BOOT (pod serves; spawns refuse) — the writer's claim refusal is the loud surface, the boot wedge is impossible by the carve-out; (b) an opencode resync that orphans the model now 500s loudly and keeps last-good on disk (no wedge: the materialize arm owns the boot omit+marker); (c) a poisoned PRE-FIX opencode pod heals at the next boot (applyWorkspaceConfig resolves the CURRENT default against the CURRENT providers) — until then the boot stamp warns, statusz is honest, and spawns refuse.

## Handoff

Branch `fix/spawn-model-fail-loud`, PR opened against main. Never self-merge — hand off at APPROVED per the board contract.

## Round 0 — review remediation (pi-bootstamp-clears-failedclaim-marker, verdict request-changes)

The AI reviewer's round-0 verdict on PR #2312 found one correctness gap that defeated the
contract for the pi arm's fresh-pod shape — and it was a REAL bug, reproduced by the
reviewer before reporting:

**The gap.** The materialize chain's `applyModel` error path writes the model-resolution
marker for a REFUSED workspace-model claim — and then agentd's boot stamp
(`ensureBootPiConfig`, a NEW pi writer lifetime over the same agent dir, empty Apply, no
model source anywhere) runs AFTER it. The stamp's render hit `writeModelResolutionMarker`'s
`w.model == ""` branch, which treated "writer has no model source" as evidence the failed
selection healed, and ERASED the marker the materialize chain had just written. Both spawn
gate legs then passed (no `UnresolvedModel` to name, no marker to read), healthz read
healthy, and the board minted model-blind worker sessions on the harness default — the
incident's exact config-time shape, reachable on any pi pod whose workspace default fails
to resolve at a fresh materialize (provider rotation + pod restart, or a relay-model
default with a boot-time relay skip).

**The fix (the reviewer's prescribed shape).** `writeModelResolutionMarker`'s no-source
branch now removes the marker ONLY on an explicit clear claim this lifetime
(`Apply(Model: "")` → the new `modelCleared` flag; snapshot/restore-carried like its
siblings). Every other no-source state (a fresh writer lifetime, a failed-and-rolled-back
claim) KEEPS the marker: absence of a source is not evidence of heal — the marker IS the
record of the failed selection. The deliberate removals stay where they belong: the
materialize chain (`applyModel` success, `applyFallbackModel` when nothing is substituted)
and a render that RESOLVES the selection. The inherited-source carve-out and the opencode
arm were verified unaffected (the reviewer's own analysis).

**Pins added (both reviewer-prescribed):**
- `pkg/agent/pi`: `TestBootStamp_PreservesFailedClaimMarker` — the two-lifetime pin:
  refused claim + marker → a NEW writer's empty Apply keeps the marker (and reports the
  honest no-source state); a RESOLVING claim in the same lifetime clears it (the heal).
- `cmd/workspace-agentd`: `TestModelPreflightGate_PostBootStampSequence` — the full
  sequence at the gate: refused claim → marker → boot stamp → the marker SURVIVES the
  stamp → the gate still refuses (marker leg, the id named) → the handler-level dispatch
  refuses `model_unresolved` with no session minted.

**CI triage (verified, not assumed):** the only red job after round 0's lint fixes was
govulncheck — GO-2026-7052/7051/7049 in `golang.org/x/net@v0.62.0` and the go1.26.11
stdlib, every symbol trace in files this diff does not touch (`proxy_usagestream.go`,
`proxy_contract_stream.go`, `dev_preview.go`, `workflows/engine.go`) and the identical
failure on sibling PR branches (`fix/board-subscription-hierarchy`,
`fix/provider-error-turn-surfacing`). A dependency-bump lane (x/net v0.64.0), not a
finding on this diff — left to renovate/the dependency lane, out of scope here.

## Charter refinement folded — the pre-flight validates against the HARNESS IMAGE's catalog (orchestrator design-review, 2026-12-13)

The orchestrator's design-review refinement (folded into the charter mid-flight): the
spawner pre-flight must validate the model id against the catalog of the HARNESS IMAGE
being spawned, not the last successful render — an image bump that drops a model must
fail the pre-flight, not false-green against stale state; a render-vs-image disagreement
is itself surfaced loudly.

**Why the render alone false-greens.** The writer's rendered provider set is the catalog
as of ITS render. A harness image bump (pod recreation), a credential that stopped
resolving, or a config the harness failed to load all leave the render "resolving" while
the image serves something else — exactly the false-green the incident class forbids, one
layer up. The image's LIVE catalog is the truth about what the pod can actually serve.

**The implementation** (leg (c) of the pre-flight, riding the ONE seam selection point):
- The probe: `seamClientWithPassword(password).AvailableModels(ctx)` — the same
  harness-keyed seam the A8 registry probe uses; the opencode arm answers GET /provider
  (dual-stack 2.x /api/model, the production-proven parsers), the pi arm answers
  get_available_models over the bridge control surface. Connected-credential filtered on
  both arms — the catalog is what the image can ACTUALLY serve, its embedded catalog plus
  the rendered providers it loaded.
- The refusal: `agentd.ErrorCodeModelNotInImageCatalog` ("model_not_in_image_catalog") —
  the resolved id is served by the render but NOT by the image. The detail names the
  disagreement (the refinement's "surfaced loudly"): whether the PROVIDER survives at all
  ("provider %q is served but does not list the model — the image's embedded catalog or a
  dropped credential removed it") or was dropped with the bump ("provider %q is not in
  the image catalog either — an image bump likely dropped it"), plus the served-provider
  count.
- The mirrored disagreement: on the config-time refusals (legs a/b), a successful probe
  ENRICHES the refusal — if the image DOES serve the id, the detail names it
  ("DISAGREEMENT: the harness image's catalog DOES serve this id — the rendered config is
  stale (re-materialize/resync heals)"); if not, it says so ("the harness image's catalog
  does not serve this id either — an image bump may have dropped it"). The disagreement
  is named on both sides, never silently resolved one way or the other.
- Probe failure posture: the A8 agent_list_failed twin — `model_catalog_failed` fails the
  node loudly (an unvalidatable dispatch is not a validatable-in-practice one) when the
  routed id NEEDS validation; on the config-time refusals the probe is best-effort and a
  failure is noted, the refusal standing on config evidence.
- Cost control: the probe runs only when a model id is actually in play, TTL-cached at
  60s (the model-handler cache cadence) keyed on password, and INVALIDATED at the writer
  Apply sites (credential resync in applySecretsBatch, relay injection in
  relay_injector.go) so a resync that drops a provider is visible to the very next spawn.
  A pod recreation is a new agentd process — an image bump starts cold by construction.
- The board spawner maps the refusal FAMILY (agentd.IsModelRefusalCode: model_unresolved
  + model_not_in_image_catalog) to the typed SpawnRefusedError — the story wait_reason
  carries the code + the disagreement detail verbatim; no board-layer changes needed.

**Pins added:**
- `TestModelPreflightGate_ImageCatalogDroppedModel` — the core scenario, both variants:
  provider survives/model dropped, and the image-bump signature (provider dropped
  entirely) — each refusal naming the disagreement.
- `TestModelPreflightGate_ImageCatalogAgrees` — the pass arm (render ∩ image agree →
  dispatch proceeds; no false refusal either direction).
- `TestModelPreflightGate_ImageDisagreementSurfacedOnStaleRender` — the mirrored shape:
  config refuses + image serves → the stale-render disagreement named in the detail.
- `TestModelPreflightGate_CatalogProbeFailureFailsLoud` — model_catalog_failed.
- `TestModelPreflightGate_CatalogProbeCachedAndInvalidated` — the TTL cache + the
  invalidation cadence (one probe per window; re-probe on invalidate).
- `TestBoardSpawner_ModelNotInImageCatalogRefuses` — the image-catalog refusal rides the
  same typed spawner path.

## Round 2 — the refinement head APPROVED (review verified the fold)

The design-review refinement landed as commit 4f7f9e4a6 (leg (c): the image-catalog
validation + the disagreement surfacing + the probe cache/invalidation cadence + the
spawner family mapping + six new pins; see the refinement section above). The push's
synchronize events initially did not flow (no workflows fired — the known dispatch-outage
class); the origin/main sync merge that landed under the lane (60bc50862 — the
keep-both COORDINATE.md union with the #2307 design lane's row, the documented
"main merged under the lane" fold) re-fired every workflow, and the AI review round 2
on the refinement head returned **verdict: approve** — explicitly verifying the round-0
finding still fixed on this head, with no new findings. CI main suite + secrets
integration + posture gate run on the merge head; govulncheck stays the verified
pre-existing dep exposure. Handoff stands at APPROVED — never self-merge.
