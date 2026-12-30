# NNNN — pi shows 128k context for Bedrock Claude Opus 5.5 (expected 1M)

Story: tsk-gilded-harvest-notices. Owner report 2026-12-29: pi workspace
`072a841a` (session `tinted-octave-recants`) shows a 128k total context on
`amazon-bedrock/us.anthropic.claude-opus-5-5`; opencode on the same model
(workspace `091fa3f6`) shows 1,000,000.

## Bedrock's real limits (cited, not inferred)

- AWS Bedrock model card "Claude Opus 5.5"
  (docs.aws.amazon.com/bedrock/latest/userguide/model-card-anthropic-claude-opus-5-5.html):
  **Context window 1M tokens, max output 128K**, image input yes. Geo
  profiles `us./eu./au./jp.anthropic.claude-opus-5-5`, global profile
  `global.anthropic.claude-opus-5-5`. The card lists beta headers only for
  computer use, compaction and fallback credit — **the 1M window needs no
  specific model ID variant and no request flag** on either profile.
- Anthropic "Models overview" (platform.claude.com/docs/en/models/overview),
  All models table: Opus 5.5, Opus 5.6, Opus 5, Sonnet 5.6/5.5/5, Haiku 5.5,
  Fable 5.2/5.1/5 — 1M context, 128K max output. The context-windows page
  documents no long-context beta header for these models.
- AWS model card "GPT-6.2 Sol": 1,050,000 context, 128,000 output.

So nothing was needed on the request side; the window was lost purely in
the platform's declaration.

## Trace (where the 1M is lost)

1. **Catalog source**: `api/internal/app/secrets_adapters.go`
   `ensureBedrockCredential` seeded the IRSA credential's models from the
   IAM allowlist as bare IDs (`LLMModelConfig{ID: id}`). Bedrock's control
   plane exposes no context-window metadata, and nothing else declared it.
2. **Credential limits**: no saved per-model overrides exist for the IRSA
   credential (no user edit surface).
3. **Seam**: `cmd/workspace-agentd/boot_harness.go` `providerEntriesFromStaged`
   → `agent.ProviderModelEntry{ContextLimit: 0, OutputLimit: 0}`.
4. **pi models.json**: `pkg/agent/pi/configwriter.go` `buildModelsJSON`
   renders `{"id": "us.anthropic.claude-opus-5-5"}` (contextWindow is
   `omitempty`), matching the live evidence (13 id-only bedrock models).
5. **pi (the default)**: pi v1.10.0
   `packages/coding-agent/src/core/provider-composer.ts` — a models.json
   `models[]` entry for a built-in provider **replaces** the built-in
   catalog entry (`models[existingIndex] = model`), and `modelFromJson`
   sets `contextWindow: definition.contextWindow ?? 128000` (line 271);
   the built-in defaults are consulted only for api/baseUrl. pi's own
   catalog has `us.anthropic.claude-opus-5-5` at 1,000,000/128,000
   (`packages/ai/src/providers/data/amazon-bedrock.json`), but the
   platform's id-only entry overwrote it. The same replacement also drops
   the image input (pi defaults to text-only).
6. **agentd**: `cmd/workspace-agentd/pi_state.go` takes pi's
   `get_state` `model.contextWindow` / `contextUsage.contextWindow`
   (128000) → `Snapshot` `Context.TotalTokens`.
7. **API/UI**: the controller mirrors statusz `context.totalTokens` into
   CR `status.contextTotal`; the frontend (`ChatPage.tsx` →
   `DiskUsageBar`) renders it verbatim. No UI-side value.

**opencode comparison**: opencode merges a config `models` entry over
its own models.dev catalog entry, so the same bare ID inherits opencode's
1M limit. That is why opencode showed 1,000,000 and pi 128,000.

Cause A (live evidence): `/pi-agent` is a 32Mi memory emptyDir
(`controller/internal/workspace/agentd_sidecar.go`, volume `pi-agent-dir`).
pi installs settings.json `packages` into `<agentDir>/npm`, a path it
hard-codes in `package-manager.ts getNpmInstallRoot`. That alone filled
the volume. pi writes `models-store.json` with an in-place `writeFileSync`
(`auth-storage.ts`), so the file truncated at 4096 bytes with no error
surfaced. With a declared window in models.json, pi no longer depends on
that cache for the limit, but the full volume also endangers
`mcp-auth.json` and the logs.

## Fix

1. `pkg/secrets/bedrock_model_specs.go`: a platform-maintained,
   per-model table keyed by base Bedrock ID (geo prefix stripped; the name
   carries the geography). Every row is cited. `EnrichBedrockModel` fills
   only undeclared fields. An ID the table doesn't declare (e.g.
   `gpt-6.3-astra`, which has no fetched citation) stays undeclared.
2. Applied at the seed (`ensureBedrockCredential`) **and** at agentd's
   seam (`providerEntriesFromStaged`, IRSA credentials only), so stored
   credentials seeded with bare IDs are corrected when agentd rolls out,
   without waiting for a reseed. pi's models.json now carries
   `name`/`contextWindow`/`maxTokens`/`input`. opencode receives the same
   declaration, which matches its catalog.
3. `/pi-agent/npm` → PVC: the controller sets
   `LLMSAFESPACES_PI_AGENT_STATE_DIR=/home/sandbox/.cache/pi-agent` on the
   pi main container. The uid-1000 supervisor links `/pi-agent/npm` there
   before any child spawns (`cmd/workspace-agentd/pi_agent_dir.go`). pi
   realpaths a symlinked npm root before `npm --prefix`
   (`getNpmInstallArgs`), so this is supported. A pre-existing tmpfs `npm`
   dir is removed (it is a reproducible cache), and a stale link is
   repointed. Credential-bearing files (auth.json targets, mcp-auth.json)
   stay on tmpfs (#2672). The link is owned by uid 1000, so
   fs.protected_symlinks allows the harness to follow it.
4. Fail loud: pi statusz appends a warning line when `/pi-agent` is at
   least 90% full, and `/metrics` exports `agentd_pi_agent_dir_used_ratio`.

## Not done / follow-ups

- pi's model entry still replaces the built-in entry, so `reasoning`,
  `thinkingLevelMap`, cost and compat are not inherited. Rendering
  `reasoning: true` without pi's per-model thinking map risks sending
  `thinking: disabled` to Opus 5.5 (always-on adaptive thinking), so it
  was left out of scope.
- No kind leg was added for the reported context total. The unit chain
  covers seed → seam → models.json → pi_state → statusz.
- The live `/pi-agent` audit beyond models-store.json was not repeatable
  from this worktree.

## Validation

- `pkg/secrets`: `TestLookupBedrockModelSpec_OpusFiveFive`,
  `TestBedrockInvokeModelIDs_ClaudeProfilesDeclared` (every allowlisted
  Claude profile declared), `TestEnrichBedrockModel_FillsOnlyUndeclared`.
- `pkg/agent/pi`: `TestApply_IRSABedrock_OpusDeclaredWindowRenders`
  (models.json contextWindow 1000000 / maxTokens 128000).
- `cmd/workspace-agentd`: `TestPiView_BedrockOpus_ModelsJSONContextWindow`
  (staged bare ID → models.json 1M), `TestPiStateSnapshot_OpusWindowTotalTokens`
  (TotalTokens 1,000,000 through statusz), `TestEnsurePiAgentStateLinks`,
  `TestPiAgentDirWarning`.
- `controller/internal/workspace`: `TestPiMainContainer_AgentStateDirOnPVC`
  (state dir is PVC-backed, the agent dir stays a bounded memory
  emptyDir, the sidecar does not get the env),
  `TestOpencodeMainContainer_NoAgentStateDir`.
- `api/internal/app`: the seed test asserts declared rows carry the table's
  label and limits, and undeclared rows carry none.
