# 1494 — fix: IRSA-backed providers never push an empty-key credential to opencode's auth store (the "Missing auth credential: value" empty-turn bug)

## Objective

Fix the live user-facing bug: real, fresh generation requests on workspace
`091fa3f6-e81c-4cbc-93c4-ce2eeb7ef707` failing with
`"generation produced no content"` in the chat UI, backed by
`board_generation_breaker: tripped — claim parked as provider_unhealthy`
(`consecutive_empty_turns:3`, `last_provider_error:"Missing auth
credential: value"`).

## §1 Root cause, confirmed

Investigation (recorded in thread history, not duplicated here in full)
established, with live, timestamped evidence:

- The failure is NOT agentd's own runtime credential-readiness gate
  racing the AWS SDK chain (the original hypothesis — see the sibling
  PR, `fix/agentd-runtime-credential-gate-hardening`, which hardens
  that gate anyway as a real-but-different fix, explicitly NOT framed
  as fixing this bug).
- opencode logged `credential created credentialID=amazon-bedrock
  type=key` at `19:02:42Z`, 28 minutes before the first observed
  failure, immediately after an `env_secrets_changed`/`credential_reload`
  cycle (a runtime secrets resync, not a boot event).
- Traced to the exact code: `cmd/workspace-agentd/secrets.go`'s
  `applySecretsBatch` (the runtime secrets-reload handler) calls
  `deps.StageCredentials(ctx, staged)` with `staged := m.StagedProviders()`
  — the UNFILTERED materializer output, IRSA-backed providers included.
  That flows to `pkg/agent/opencode.Client.PushCredentials`, which
  looped every provider straight into `setAuth`/`setAuthV2` with zero
  `IsIRSABacked` or empty-key check. `secrets.LLMProviderData.Validate()`
  (`pkg/secrets/types.go`) rejects a non-empty `APIKey` on an
  IRSA-backed entry — so every IRSA-backed provider structurally carries
  `APIKey == ""` — and `setAuthV2` (`pkg/agent/opencode/client_245.go:479-490`,
  the active 2.x path this pod runs) posted it verbatim: `value :=
  credentialValueV2{Type: "key", Key: p.APIKey}` →
  `POST /api/credential {IntegrationID: "amazon-bedrock", Value: {Type:
  "key", Key: ""}}` — the exact log line.
- Once that `type:key` credential exists, opencode's own
  `model-resolver.ts`'s credential-to-settings mapping
  (`nativeCredentialSettings`) checks `credential.type === "key"`
  BEFORE its Bedrock-specific SigV4-forcing branch, so the stored
  (empty) key pre-empts the IRSA/SigV4 path on every later request.
  `bedrock-auth.ts`'s bearer-token branch then fails with the generic
  `Auth.bearer`/`credentialInput` machinery's hardcoded `"value"` label
  on an empty secret: `"Missing auth credential: value"` — matching the
  breaker's `last_provider_error` exactly.
- **Why a fresh boot was clean but the first reload broke it**: a
  SEPARATE, boot-time-only writer, `writeStagedProvidersToAuthStoreW`
  (`cmd/workspace-agentd/secrets.go:1716`, wired only at
  `boot_harness.go:150`, before opencode's HTTP server is even up),
  already had the correct guard (`if p.Slug == "" || p.APIKey == ""
  { continue }`). The runtime HTTP path (`StageCredentials` →
  `PushCredentials` → `setAuth`/`setAuthV2`) never got the equivalent
  check. CloudTrail showed no Bedrock/STS calls after `19:00:50Z` — the
  IRSA chain itself was never consulted again after the bad credential
  landed, consistent with the bearer-branch pre-empting it entirely.

## §2 The fix

`pkg/agent/opencode/client.go`'s `PushCredentials`:

- Skips any provider with `IsIRSABacked == true` or `APIKey == ""`
  before calling `setAuth` — never PUTs/POSTs an empty-key credential
  for it.
- For each skipped provider, best-effort removes any EXISTING stored
  credential for its slug via `DeleteCredentialV2` (2.x arm only — V1
  has no separate credential-delete verb; a 404 counts as success per
  `DeleteCredentialV2`'s own existing contract). This is the cleanup
  for pods that are ALREADY damaged: simply skipping future pushes does
  not remove a `type:key,key:""` credential a prior (pre-fix) reload
  already wrote. The next secrets reload on an affected pod self-heals
  without manual intervention.
- Guarded in the CLIENT (`PushCredentials`), not only at the one call
  site in `applySecretsBatch` — every caller of `PushCredentials`/
  `StageCredentials` is covered, not just the runtime reload path that
  happened to trigger this incident.
- A delete-cleanup failure is logged (when a logger is configured) but
  never returned — a best-effort cleanup failure must not abort staging
  every OTHER provider in the same batch.

## §3 Verification

Born-red per the repo's own discipline, confirmed first-hand (reverted
`PushCredentials` to its pre-fix unguarded form, re-ran, reverted back,
never committed):

- `TestPushCredentials_IRSABackedNeverPostsCredential`
  (`pkg/agent/opencode/client_test.go`): an IRSA-backed provider
  (`IsIRSABacked: true`) in a batch alongside a normal provider. Asserts
  no `POST /api/credential` for the IRSA slug, a `DELETE
  /api/credential/<slug>` IS issued (404-success), and the normal
  provider in the SAME batch still pushes normally (the guard is
  per-provider, not a batch-wide short-circuit). Reverting the guard
  reddens it exactly on the live incident's shape: `posted` contains
  `{IntegrationID: "amazon-bedrock", Value: {Type: "key", Key: ""}}`
  and no delete is issued.
- `TestPushCredentials_EmptyAPIKeyNeverPostsCredential`: a
  non-IRSA-marked provider with `APIKey: ""` is also skipped — the
  guard checks the empty string directly, not only the `IsIRSABacked`
  flag, so a future keyless-but-unmarked provider shape is covered too.
  Reverting reddens it with the exact empty-key POST body.
- Pre-existing `TestPushCredentials_ZenKindDeliveredToAuthStore`
  (unchanged, re-verified green): confirms the fix does NOT affect
  zen-kind (`kind:"opencode"`) credentials, which carry a real non-empty
  `APIKey` and must keep reaching the auth store on this exact path —
  their only live delivery.

Full local verification, this session:

- `go build ./...` — clean.
- `go vet ./pkg/agent/opencode/...` — clean.
- `gofmt -l` on every touched file — clean.
- `go test ./pkg/agent/opencode/...` (package + `filediff` + `wire`
  subpackages) — full green.
- `go test ./cmd/workspace-agentd/...` (all three packages:
  `workspace-agentd`, `faultmatrix`, `sessionstate`) — full green, run
  to completion. One flake observed on the full-package run
  (`TestPiPolicyFleetCapEvictionDoesNotStallAttach`, `t.TempDir()`
  cleanup race: `unlinkat ...: directory not empty` — a background
  process from a concurrently-running test still writing into the
  tempdir at cleanup time, the same class of sandbox-load flakiness
  this repo's history repeatedly records). Confirmed unrelated to this
  change: re-ran it in isolation 3/3 PASS, and this change touches only
  `pkg/agent/opencode/client.go`/`client_test.go`, nowhere near the pi
  fleet-cap eviction code this test exercises.

## §4 Process notes

- Branch `fix/opencode-irsa-empty-key-auth-push`, off `origin/main` at
  `cb7f383bd` (confirmed unmoved via `git fetch origin main` +
  `git log HEAD..origin/main`, empty, immediately before branching) —
  independent of the sibling PR
  (`fix/agentd-runtime-credential-gate-hardening`, #2533), no file
  overlap.
- Auth: the `agentic-actor-coder` GitHub App (installation 170016003),
  per Rule 0b. Grant re-verified before pushing (same installation,
  same verified `contents:write`/`pull_requests:write` grant as #2533).
