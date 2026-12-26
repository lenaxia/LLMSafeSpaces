# 1493 — agentd runtime credential-check hardening (does NOT fix the live empty-turn failure)

## Objective

Investigate repeated `board_generation_breaker: tripped — claim parked
as provider_unhealthy` trips (`consecutive_empty_turns:3`,
`last_provider_error:"Missing auth credential: value"`) on workspace
`091fa3f6-e81c-4cbc-93c4-ce2eeb7ef707`. The initial hypothesis was that
agentd's own runtime credential-readiness gate
(`runtimeCredentialsLikelyReady` / `awaitRuntimeCredentialReadiness`,
added in `a189e2737` / PR #2517) races the AWS SDK credential chain on
the live, post-boot auto-resume path and fires resumes before
credentials are ready.

## §1 The hypothesis was wrong — verified live, not fixed blind

Direct, timestamped verification on the real pod (`kubectl logs
--timestamps`, API request logs) showed:

- Exactly ONE `"turn auto-resume fired"` log line in the pod's entire
  life, at boot (`20:49:25`). The `20:53:05.866Z` breaker trip under
  investigation has NO auto-resume anywhere near it.
- The trip was triggered by a fresh, real, user-typed message (`"???"`,
  `POST .../sessions/rational-abbey-wiggles/prompt` at `20:53:04.869Z`)
  — under 1 second before the trip, not the ~1.75s+ the
  resume-path-race theory would require, and not a resumed turn at
  all.
- `board_generation_breaker.go`'s `consecutive_empty_turns` is a
  cross-turn streak counter (`observeAssistantTurn`,
  `board_generation_breaker.go:107-120`), not three things happening
  in one window; `rec.turnParts` resets at every new turn's start
  (`sessionstate/presence.go:213`), and the error text
  (`rec.turnLastError = e.GetMessage()`, `sessionstate/presence.go:184`)
  comes from a real `EVENT_TYPE_ERROR` event on opencode's own ABI
  stream — the provider's/opencode's own words, verbatim, never
  anything agentd's Go-side AWS SDK check produces.
- opencode's `amazon-bedrock` provider resolves Bedrock credentials
  through its own, separate Node-side AWS SDK
  (`pkg/agent/opencode/configwriter.go:1267-1270`) — a different
  process (opencode) from agentd, with its own independent credential
  resolution. agentd's runtime gate checks only agentd's OWN resolution
  as a proxy signal; it has no visibility into or control over
  opencode's.

**Conclusion: the live empty-turn failure is NOT caused by, and is not
fixed by, anything in agentd's runtime credential gate.** That
investigation continues in a separate thread (opencode's own Node-side
Bedrock credential handling — see §4 below for what was found there).

## §2 What this change actually does

Two real, independent defects were found in agentd's OWN runtime
credential check while investigating the (wrong) original hypothesis.
Both are worth fixing regardless of §1's conclusion, because the check
exists to guard a *different*, real race (agentd's own post-boot
auto-resume path firing before agentd's own Go-side AWS SDK credential
chain has resolved) — just not the one that tripped this particular
breaker.

### §2.1 The credential chain was never actually cached

`credential_readiness.go`'s `awsSDKCredentialsResolver.ResolveOnce`
called `awsconfig.LoadDefaultConfig(ctx)` fresh on every invocation.
`LoadDefaultConfig` builds a brand-new `aws.Config` — and therefore a
brand-new, cold `aws.CredentialsCache` with nothing in its internal
`atomic.Value` yet — on every call. The removed code's own comment
claimed "the SDK's own provider already caches and refreshes", but
that claim was false for this call pattern: the cache can never warm
across calls because there was no persistent `aws.Config`/
`CredentialsCache` instance held between calls. Every single
`ResolveOnce` call paid full credential-chain resolution cost
(including a fresh `AssumeRoleWithWebIdentity` round trip when IRSA is
the active provider), never a cheap cache hit.

Fix: `awsSDKCredentialsResolver` now resolves once, lazily
(`sync.Once`), and caches the resulting `*aws.CredentialsCache`,
reused by every later `ResolveOnce` call on that instance. A single
process-wide `defaultAWSCredentialsResolver` is shared by both the
boot gate (`waitForCredentialsVerified`) and the runtime gate
(`runtimeCredentialsLikelyReady`) nil-resolver fallbacks — replacing
two separate `awsSDKCredentialsResolver{}` zero-value constructions
that would otherwise each cold-start independently.

### §2.2 The runtime gate's fixed ~1.75s budget is now a bounded retry

`turn_resume.go`'s `awaitRuntimeCredentialReadiness` did one fast check
(750ms), and on failure one fixed `time.Sleep(1s)` (not even
ctx-cancelable), then one recheck, then fired the resume regardless —
a combined ~1.75s budget. `turn_resume_pi.go`'s twin had the same
shape but correctly respected its caller's ctx via `select`.

Fix: both call into a new shared helper,
`awaitRuntimeCredentialReadinessBounded` (`credential_readiness.go`),
which retries `runtimeCredentialsLikelyReady` every
`runtimeCredentialReadinessRetryDelay` (default 500ms) up to a total
`runtimeCredentialReadinessBudget` (default 8s) before firing
regardless — closer in shape to the boot gate's own multi-attempt
retry loop, while still respecting the documented constraint that this
path runs synchronously on the SSE tracker's read loop and must not
stall indefinitely (ctx cancellation still returns promptly; 8s is
still two orders of magnitude below `ResumeCooldown`'s 10 minutes).
Both the budget and the retry delay are env-overridable
(`AGENTD_RUNTIME_CREDENTIAL_READINESS_BUDGET`,
`AGENTD_RUNTIME_CREDENTIAL_READINESS_RETRY_DELAY`), the same
convention as the existing `AGENTD_CREDENTIAL_READINESS_GATE` kill
switch.

## §3 Verification

Born-red per the repo's own discipline, both confirmed by reverting to
the old shape and re-running (never committed):

- `TestPin_AWSSDKCredentialsResolver_LoadsTheDefaultConfigExactlyOnce`
  (`credential_readiness_test.go`): asserts `r.cache` is the SAME
  `*aws.CredentialsCache` pointer across repeated `ResolveOnce` calls.
  Reverting `ResolveOnce` to call `LoadDefaultConfig` + re-wrap fresh
  every call reddens it (different pointer each time) — confirmed
  first-hand.
- `TestPin_AwaitRuntimeCredentialReadiness_SlowResolverExceedingTheOldBudgetNowSucceeds`
  (`runtime_credential_gate_test.go`): a resolver scripted to need 7
  attempts to succeed (well past the old shape's hard 2-attempt cap,
  well within the new bounded budget under test-scaled timers).
  Reverting the retry loop to a 2-attempt cap reddens it
  (`expected: 7, actual: 2`) — confirmed first-hand.
- Extended (not duplicated) the pre-existing `runtime_credential_gate_test.go`
  / `credential_gate_probe_test.go` harness (landed same-day in
  `a189e2737`, found during this investigation and reused rather than
  re-invented) for the new bounded-retry shape.

Full local verification, this session:

- `go build ./...` — clean.
- `go vet ./cmd/workspace-agentd/...` — clean.
- `gofmt -l` on every touched file — clean.
- `go test ./cmd/workspace-agentd/...` (all three packages:
  `workspace-agentd`, `faultmatrix`, `sessionstate`) — full green,
  `ok` on all three, no failures, run to completion (not `-short`).
  Run twice across this session (pre- and post-rebase onto current
  `origin/main`), both fully green.

## §4 opencode-side Bedrock credential findings (informational — no
code change here; the fix for this, if any, lands in a different PR)

Read upstream `anomalyco/opencode` source at tag `v2.5.1` (the exact
version this pod runs, per `runtimes/opencode/Dockerfile`'s
`ARG OPENCODE_VERSION=2.5.1` and the live API log's
`"agentVersion":"2.5.1"`):

- `packages/ai/src/protocols/utils/bedrock-auth.ts:26-32`: opencode's
  own Bedrock credential chain is resolved fresh on EVERY request, by
  deliberate design (`fromNodeProviderChain({ ignoreCache: true, ... })`),
  to keep SSO credential rotation on disk correct. Same category of
  "no caching" problem as §2.1, independently implemented in a
  different language/process, not fixed by this change.
- `packages/ai/src/route/auth.ts:5-13,74-77,112`: the exact string
  `"Missing auth credential: value"` comes from opencode's generic
  `Auth.bearer`/`Auth.header` machinery failing on an EMPTY STRING
  secret (not a missing/undefined one — that produces a differently-
  labeled error). Traced to Bedrock's bearer-token branch
  (`bedrock-auth.ts:124-133,158`), reachable when
  `AWS_BEARER_TOKEN_BEDROCK` is set-but-empty or `apiKey` is
  configured as `""` — NOT the SigV4/IRSA default-chain failure path,
  which raises a differently-shaped `AuthenticationError`
  (`` `AWS default credential chain failed: ...` ``) entirely.
  `pkg/agent/opencode/configwriter.go:1283-1286`'s own comment shows
  this exact empty-string failure mode was already anticipated there
  for the config-render path.

This is a concrete, narrower lead than the original IRSA-race
hypothesis, handed off for live verification (the pod's actual
`AWS_BEARER_TOKEN_BEDROCK` / rendered provider config) rather than
chased further here.

## §5 Process notes

- Branch `fix/agentd-runtime-credential-gate-hardening`, off
  `origin/main` at `cb7f383bd` (no commits landed upstream between
  starting this investigation and opening the PR — confirmed via
  `git fetch origin main` + `git log HEAD..origin/main`, empty).
- Auth: the `agentic-actor-coder` GitHub App (installation 170016003),
  per Rule 0b. Verified the installation's actual grant before pushing
  — `GET /app/installations/170016003` and the mint response's own
  `permissions` map both show `contents: write`, `pull_requests: write`,
  `repository_selection: all` (the collaborator-permission and
  `installation/repositories`-listing endpoints both give false
  negatives for GitHub Apps — apps are never collaborators, and that
  listing's `permissions` object describes user-style flags, not the
  installation token's actual grant; confirmed directly against this
  installation after an initial check wrongly used those two
  endpoints).
