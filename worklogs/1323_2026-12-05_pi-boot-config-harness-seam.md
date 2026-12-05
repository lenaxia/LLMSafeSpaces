# Worklog: Boot-time config chain harness branch — provider/model/relay/MCP land in /pi-agent (#2164 scope 3, #2167)

**Date:** 2026-12-05
**Session:** tsk-heavy-orange-loses (epic epc-warped-archer-rockets, scope 3 — THE ENABLER, re-sequenced first per the adversarial review)
**Status:** Complete

---

## Objective

Issue #2167 (umbrella #2164): the boot write chain hardcoded the opencode writer at every site — `runMaterializeCommand`'s write stage (FlushProviders → auth-store merge → applyMCPServersToConfig → applyPreBootRelay → applyWorkspaceConfig, all into `agent-config.json`), `pre_boot_relay.go:282`'s writer construction, and the relay injector's opencode-HTTP probe. On a pi pod, 33 relay models + providers landed in `/agentd-config/agent-config.json` while pi read `/pi-agent` — empty, `get_state` reporting `model:unknown`. The runtime resync path was already correct post-#2161 (`sidecar_mode.go`'s pi writer swap), but the boot anchored its wrongly-shaped batch, so the resync 304s `not_modified` and the correctly-wired writer never receives anything.

Charter amendments from the adversarial design review (early-tram-mines, ledger on #2164), all binding and all implemented:

- **[Am. 3a]** `StageCredentials` (`secrets.go:1284` — the opencode auth-staging PUT 404s on pi, recurring warn-noise): harness-keyed arm; pi skips silently (credentials land via the writer's models/auth rendering).
- **[Am. 3b]** the "write landed where this harness reads" invariant is acceptance-**mandatory** (the issue said "consider"): statusz exposes `config:landed-where-read` per harness; a torn-revision config (restart between the pi writer's per-file atomic writes, `configwriter.go`'s documented failure window) must be detectable, and the next resync's self-heal observable.
- **[Am. 3c]** the per-catalog-read child spawn: documented, not re-routed here — the boot chain sources the relay catalog from the cluster-wide free-models FILE (never a spawned child); the models-route catalog reads remain scope 2's with the API-side cache as the documented budget (noted in `boot_harness.go`'s header).

## Work Completed

### The seam — `cmd/workspace-agentd/boot_harness.go` (new file, the ONE selection point)

The AgentConfigWriter ruling (`pkg/agent/agentconfig.go`: platform holds the interface, concrete at ONE harness-selection point, "analogous to registering a database driver") now has a literal home for the boot-time config chain. Everything keyed on `AGENTD_HARNESS` resolves in this one file:

- **`newMaterializeBootChain`** — the materialize write stage's arms behind a `materializeBootChain` interface (`ApplyProviders` / `ApplyMCPServers` / `ApplyPreBootRelay` / `ApplyWorkspaceModel`). The opencode arm is the pre-#2167 sequence **verbatim** (byte-parity pin — delegation, not re-implementation, same failure semantics: flush hard-fails exit 3, auth-store merge degrades, MCP/model best-effort). The pi arm routes every source through the pi `ConfigWriter` over `LLMSAFESPACES_PI_AGENT_DIR` (single writer instance per materialize run, same as the pre-boot relay's writer lifetime):
  - Providers: `FormatProviders(opencode.FormatOpenCodeConfig)` — the neutral interchange shape, which the pi writer parses verbatim (`parseProvidersFormatted`) — applied via `Apply`; custom-endpoint keys land in models.json `apiKey`, first-party keys in `auth.json`. **No opencode auth-store merge, no agent-config.json.**
  - MCP: staged servers via `Apply` (no-op when empty — applyMCPServersToConfig parity).
  - Relay: the free-models file + `INFERENCE_RELAY_BASEURL` via `Apply` — the personal-key bypass runs `shouldSkipRelay`'s predicate against the RENDERED pi auth.json (the writer lands a staged kind=opencode zen credential as `{"opencode": api_key}` — the same shape the opencode bypass keys on, so identical user config produces identical boot behavior on either harness; review r1) and **no `updateAuthJSONForRelay`** (the pi writer owns credentials; the relay apiKey renders into models.json).
  - Model: workspace-config.json default (qualified or flat — the pi writer's `resolveModelLocked` resolves and writes its own marker when unresolvable, the writer-side twin of `resolveModelWithProvider`); fallback to the formatter's embedded provider-Default when no workspace default exists (outcome parity: on opencode the embedded model rides FlushProviders' verbatim bytes).
- **`newRuntimeBootConfigWriter`** — the post-materialize runtime writer + unconditional boot stamp. Replaces `sidecar_mode.go`'s construct-opencode-then-swap-on-pi (which stamped a spurious `agent-config.json` on every pi boot before swapping) and `main.go`'s inline construction, one-for-one for the opencode topology.
- **`newRelayInjectorKit`** — the runtime relay injector's harness-keyed model-list source ("the relay fleet/router catalog, not the opencode HTTP probe"): opencode keeps `fetchFreeModels` (GET /provider on :4096); pi reads the cluster-wide catalog file (the same source the pre-boot relay reads — :4096 is the pi bridge on a pi pod and 404s opencode-shaped calls). The auth-update step routes through the same kit (pi: no-op — the writer's relay Apply rendered the apiKey into models.json); the personal-key bypass reads the pi agent dir's auth.json (the rendered first-party credential store) with `shouldSkipRelay`'s predicate. `relayInjectorConfig` gains `UpdateAuth`/`SkipRelayReport` seams (nil = legacy opencode behavior — zero existing-test churn), and `attempt()` consumes them.
- **`newCredentialStager`** (Am. 3a) — the live-agent credential staging seam: opencode arm constructs the client HERE (never at the apply call site — the "concrete at the call site" anti-pattern the ruling indicts) and PUTs to the live auth store; pi arm is a silent no-op. Wired through `applySecretsDeps.StageCredentials` at `wireHTTPServers`.
- **`platformAgentMCPServerEntry` + `pi.WithPlatformMCPEntry`** — the built-in llmsafespaces MCP entry (Basic-credentialed loopback) rides every pi `mcp.json` render via a new writer option: the pi twin of the opencode writer's pre-marshal hook (`injectPlatformAgentConfig`), so no staged clear or raw re-emit can drop it. The password read gates it exactly as the opencode arm's does (#847: no entry rather than an enabled-but-unauthenticated one); the read-failure topology on pi sidecars is #2169's fix, this change only owns the routing. `mcp_server.go`'s hook now shares the `platformMCPServerName` constant.
- **`configLandedReport`** (Am. 3b) — the statusz derivation: a type-assert of `agent.ConfigLandedReporter` off the runtime writer, never a concrete construction. Wired into BOTH statusz branches (`wireHTTPServers`' closure feeds `buildStatuszHandler`'s new `configLanded` param and `buildPiStatuszHandler`'s).

### The landed-where-read invariant (Am. 3b)

- `pkg/agent/agentconfig.go`: the optional `ConfigLandedReporter` interface + `ConfigLandedState` (`Landed`, `Location`, `Torn`, `Reason`).
- `pkg/agent/pi/configwriter.go`: every render writes `.llmsafespaces-render.json` LAST (platform bookkeeping, inert to pi — same property as the model-resolution marker) carrying per-file sha256 receipts of the five pi-read files ("absent" for removed, "unmanaged" for pi-owned fileLeave). Written last, the manifest on disk always describes a render whose every write completed; a restart between per-file writes leaves the previous manifest against a mixed file set — the hash mismatch is the detectable tear. `ConfigLandedWhereRead` (writer-locked, read-only) reports landed + the torn file names.
- `pkg/agent/opencode/configwriter.go`: the single-atomic-file arm — landed = present + parseable at the read location (no torn-revision class exists for a one-file writer).
- `pkg/agentd/types.go`: `StatuszResponse.ConfigLanded *ConfigLandedReport` (`config_landed`) — `landed`, `harness`, `location`, `torn`, `reason`.
- Observability, NOT a readiness gate: a torn config self-heals on the next resync, and failing readyz would block the resync path that heals it.

### Call-site routing (harness-blind)

- `runMaterializeCommand`: the write stage (main path AND the zero-credential early path) calls the chain — zero harness reads (pinned by source inspection).
- `sidecar_mode.go`: one `newRuntimeBootConfigWriter(os.Getenv, password)` construction; the pi branch keeps only the S5 status/poller wiring (scope 1's surface — the writer swap is gone).
- `main.go`: the single-container construction + `maybeStartRelayInjector`'s kit.
- `applySecretsBatch`: the StageCredentials block calls the stager (the warn text verbatim for the opencode arm).

## Regression pins (all verified green)

- `cmd/workspace-agentd/boot_harness_test.go`:
  - **`TestMaterializePi_BootChainLandsWherePiReads`** (the born-red acceptance): pi-harness materialize writes models.json (custom-endpoint provider + credential + models + `api:openai-completions`), auth.json (first-party api_key entry), settings.json (defaultProvider/defaultModel resolved — the get_state-reports-the-model substrate), mcp.json (staged server), APPEND_SYSTEM.md — and **no agent-config.json, no opencode auth store**.
  - `TestMaterializePi_RelayArmLandsInModelsJSON` (zero-credential relay audience + no updateAuthJSONForRelay), `TestNewRuntimeBootConfigWriter_HarnessKeyed` (absent key → opencode writer + stamp; pi key → pi writer, NO agent-config.json), `TestNewRelayInjectorKit_HarnessKeyed` (pi kit reads the file and never dials the HTTP probe; opencode kit keeps the trio), `TestNewCredentialStager_HarnessKeyed`, `TestApplySecretsBatch_PiStageCredentialsNoop` (no dial, providers land through the writer), `TestConfigLandedReport_Surface`, `TestPiStatusz_ConfigLandedBlock` (landed → torn `settings.json` → named), `TestStatuszOpencode_ConfigLandedBlock`.
- `cmd/workspace-agentd/boot_harness_branch_pin_test.go`: the zero-site-level-branching pin — the four callers delegate to the seam symbols and contain no harness-key reads (sidecar_mode.go's one S5-status read exempted, documented); `runMaterializeCommand` constructs no concrete writer.
- `pkg/agent/pi/configwriter_landed_test.go`: complete render landed; torn single file named exactly; absent-file tear; **next-Apply self-heal** (the observable Am. 3b requires); no-manifest reason; unmanaged files not certified; `WithPlatformMCPEntry` stamped across staged/raw/empty renders and surviving a staged clear.
- `pkg/agent/opencode/configwriter_landed_test.go`: present/parseable landed; absent/unparseable not.
- The pre-existing corpus (secrets/boot/relay/statusz/sidecar suites, pi + opencode writer goldens) passes unchanged — the opencode parity pin. Two adjustments were needed where the pi writer's own tests assert directory emptiness: the render manifest is filtered as platform bookkeeping (same treatment as the model-resolution marker).

## Environment note (pre-existing, not this change)

`TestSupervisePiSubprocess_GracefulShutdown` / `_RepeatSignalExitsAtOnce` fail in THIS sandbox at the base commit (verified at 39186ec8b pre-change) — they bind the production control-socket port 127.0.0.1:4099, which this pod's own supervisor holds. Not touched by this change; CI runners do not share the netns.

## Key Decisions

- **The opencode arm delegates, the pi arm routes through the writer** — rather than re-routing opencode's materialize through `writer.Apply` for both harnesses. The byte-parity pin is absolute ("the opencode boot chain is byte-unchanged"), and the current chain's intermediate shapes (FlushProviders' verbatim formatter bytes, applyWorkspaceConfig's read-modify-write, the model-key delete-on-unresolvable) are load-bearing opencode semantics; re-deriving them through the writer would risk parity for zero architectural gain — the seam's contract is "same write-stage steps, harness-keyed mechanics", which both arms satisfy.
- **The manifest is written last, and hashes file bytes** (not modtimes/sizes): only a completed render is ever certified, any tear or post-render mutation is detectable, and the next Apply's full re-render flips it observably. Unmanaged (fileLeave) files are not certified — the invariant vouches only for what the writer renders.
- **The platform MCP entry rides a writer option, not the Apply input**: three separate Apply callers (materialize, resync, boot stamp) would each have to compose it, and a missed one silently clears the entry — the opencode pre-marshal hook exists precisely to avoid that; `WithPlatformMCPEntry` is its pi twin.
- **Review r1 (merge-gating, the pi relay bypass)**: the blanket "pi cannot hold a personal opencode-zen key" premise was false — `opencode` is a first-class provider kind, and a staged zen credential must produce the SAME boot behavior on either harness. The fix rides the interchange, not a special case: `FormatInterchangeConfig` (pkg/agent/opencode) renders the FULL provider set — including the auth-store-delivered zen entries `FormatOpenCodeConfig` skips (their opencode delivery path is the auth-store merge) — so the pi writer lands the zen key in auth.json in exactly the shape the bypass predicate keys on. The materialize arm and the runtime kit run the predicate against the rendered pi auth.json; the resync path's formatter choice routes through `providerInterchangeFormatter` at the same selection point (a per-site formatter choice would drop the credential from the writer's source on every re-apply). `FormatOpenCodeConfig`'s own output is untouched (byte parity). Pinned by `TestMaterializePi_PersonalOpencodeKeySkipsRelay` (no opencode-relay entry in models.json; the credential lands in auth.json).
- **Review r1 (merge-gating, the pi relay bypass)**: the blanket "pi cannot hold a personal opencode-zen key" premise was false — `opencode` is a first-class provider kind, and a staged zen credential must produce the SAME boot behavior on either harness. The fix rides the interchange, not a special case: `FormatInterchangeConfig` (pkg/agent/opencode) renders the FULL provider set — including the auth-store-delivered zen entries `FormatOpenCodeConfig` skips (their opencode delivery path is the auth-store merge) — so the pi writer lands the zen key in auth.json in exactly the shape the bypass predicate keys on. The materialize arm and the runtime kit run the predicate against the rendered pi auth.json; the resync path's formatter choice routes through `providerInterchangeFormatter` at the same selection point (a per-site formatter choice would drop the credential from the writer's source on every re-apply). `FormatOpenCodeConfig`'s own output is untouched (byte parity). Pinned by `TestMaterializePi_PersonalOpencodeKeySkipsRelay` (no opencode-relay entry in models.json; the credential lands in auth.json).
- **The relay injector keeps its per-config-field nil-legacy defaults** (`UpdateAuth`/`SkipRelayReport`/`FetchFreeModels` nil = opencode behavior) so the existing injector corpus runs unchanged; the kit fills the fields at the one selection point.
- **`fetchFreeModelsFromCatalogFile` returns (nil, nil) on an absent catalog**: the injector's bounded retry loop already treats an empty catalog as "not yet available" and re-arms — the file source inherits the probe's semantics rather than inventing a new failure shape.

## Assumptions (stated and validated)

1. The pi writer's `parseProvidersFormatted` accepts the formatter's output verbatim — validated by the existing pi writer provider tests + this change's born-red pin.
2. The relay catalog file is readable wherever the injector runs (sidecar mounts `/sandbox-cfg` RO; platform-init copies the ConfigMap there) — validated by the controller mount wiring (`agentd_sidecar.go`, `platform_init.go`).
3. pi never reads `.llmsafespaces-render.json` (it reads only its known files) — same inert-extra property as the model-resolution marker, which already lives in the dir post-#2161.

## Known separate findings (not addressed here)

- The relay injector never starts on sidecar pods at all (`maybeStartRelayInjector` requires `deps.proc != nil`) — the relay lands via pre-boot Phase C only there. Pre-existing for both harnesses; the kit makes the seam correct for any future topology without changing today's wiring.
- Scope 2 (models routing, #2166) and the per-catalog-read child spawn budget (Am. 3c) ride on this landed config; scope 1's e2e (#2165) can now actually run turns once delivery mounts.
- #2169 (the sidecar's password-read topology) gates the platform MCP entry landing ENABLED on pi; the routing and the entry shape land here.
