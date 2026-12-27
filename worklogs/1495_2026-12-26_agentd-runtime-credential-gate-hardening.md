# Worklog: Harden agentd's runtime credential check (cache + bounded retry)

**Date:** 2026-12-26
**Session:** Investigated `board_generation_breaker: tripped — provider_unhealthy` / `"Missing auth credential: value"` empty-turn trips on a live workspace pod, starting from the hypothesis that agentd's own runtime credential-readiness gate races the AWS SDK credential chain on the live, post-boot auto-resume path.
**Status:** Complete (PR open, review round 0 findings fixed in this entry's session)

---

## Objective

Investigate and, if warranted, fix agentd's runtime credential-readiness
gate (`runtimeCredentialsLikelyReady` / `awaitRuntimeCredentialReadiness`,
added in `a189e2737` / PR #2517) racing the AWS SDK credential chain on
the live, post-boot auto-resume path.

---

## Work Completed

### The original hypothesis was wrong — verified live, not fixed blind

Direct, timestamped verification on the real pod (`kubectl logs
--timestamps`, API request logs) showed:

- Exactly ONE `"turn auto-resume fired"` log line in the pod's entire
  life, at boot. The `20:53:05.866Z` breaker trip under investigation
  has NO auto-resume anywhere near it.
- The trip was triggered by a fresh, real, user-typed message (`"???"`,
  `POST .../sessions/rational-abbey-wiggles/prompt` at
  `20:53:04.869Z`) — under 1 second before the trip, not a resumed
  turn at all.
- `board_generation_breaker.go`'s `consecutive_empty_turns` is a
  cross-turn streak counter (`observeAssistantTurn`), not three
  things happening in one window; the error text
  (`rec.turnLastError = e.GetMessage()`, `sessionstate/presence.go:184`)
  comes from a real `EVENT_TYPE_ERROR` event on opencode's own ABI
  stream — opencode's own words, never anything agentd's Go-side AWS
  SDK check produces.
- opencode's `amazon-bedrock` provider resolves Bedrock credentials
  through its own, separate Node-side AWS SDK
  (`pkg/agent/opencode/configwriter.go:1267-1270`) — a different
  process from agentd, with its own independent credential
  resolution. agentd's runtime gate checks only agentd's OWN
  resolution as a proxy signal; it has no visibility into opencode's.

**Conclusion: the live empty-turn failure is NOT caused by, and is not
fixed by, anything in agentd's runtime credential gate.** The actual
root cause (an IRSA-backed provider's empty API key being pushed into
opencode's auth store on a runtime secrets reload) is fixed separately
in `fix/opencode-irsa-empty-key-auth-push` (PR #2534).

### What this PR actually does

Two real, independent defects were found in agentd's OWN runtime
credential check while investigating the (wrong) original hypothesis.
Both are worth fixing regardless, because the check guards a
*different*, real race (agentd's own post-boot auto-resume path
firing before agentd's own Go-side AWS SDK credential chain has
resolved) — just not the one that tripped this particular breaker.

**1. The credential chain was never actually cached.**
`credential_readiness.go`'s `awsSDKCredentialsResolver.ResolveOnce`
called `awsconfig.LoadDefaultConfig(ctx)` fresh on every invocation.
`LoadDefaultConfig` builds a brand-new `aws.Config` — and therefore a
brand-new, cold `aws.CredentialsCache` — on every call. The removed
code's own comment claimed the SDK's own caching already covered
this; it did not, because there was no persistent `aws.Config`/
`CredentialsCache` instance held between calls. Fix: resolves once
(`sync.Once`), caches the resulting `*aws.CredentialsCache`, reused
via a shared `defaultAWSCredentialsResolver` by both the boot gate and
the runtime gate's nil-resolver fallbacks.

**2. The runtime gate's fixed ~1.75s budget is now a bounded retry.**
`turn_resume.go`'s `awaitRuntimeCredentialReadiness` did one 750ms
check, one fixed `time.Sleep(1s)` (not even ctx-cancelable), one
recheck, then fired regardless. `turn_resume_pi.go`'s twin had the
same shape but correctly respected its caller's ctx. Fix: both call
into a new shared helper, `awaitRuntimeCredentialReadinessBounded`,
which retries every 500ms up to an 8s budget (both env-overridable via
`AGENTD_RUNTIME_CREDENTIAL_READINESS_BUDGET` /
`AGENTD_RUNTIME_CREDENTIAL_READINESS_RETRY_DELAY`) before firing
regardless — still respects the documented constraint that this path
must not stall the SSE read loop indefinitely (8s is two orders of
magnitude below `ResumeCooldown`'s 10 minutes; ctx cancellation still
returns promptly).

### Review round 0 — four findings, all fixed in this session

The automated reviewer requested changes on the first head
(`231d4a996`). All four fixed, each re-verified:

1. **`TestPin_AWSSDKCredentialsResolver_IsSharedAcrossBootAndRuntimeGates`
   was trivially green** — it only asserted `NotNil` on the package
   var, which stays true even if a future edit reintroduced a literal
   `awsSDKCredentialsResolver{}` at either call site. Fixed: the test
   now resets the shared resolver's `cache`/`once` fields, drives the
   real nil-resolver path through BOTH gates
   (`runtimeCredentialsLikelyReady` and `waitForCredentialsVerified`),
   and asserts `defaultAWSCredentialsResolver.cache != nil` afterward
   — a regression constructing a fresh instance per call would leave
   the shared instance's cache nil and this now reddens.
2. **The pointer-identity pin's `require.Error(err2)` was
   environment-dependent** — with ambient static AWS creds,
   `aws.CredentialsCache.Retrieve`'s cache-hit path and
   `StaticCredentialsProvider.Retrieve` both ignore ctx entirely, so a
   canceled ctx on the second call would not actually error, and the
   assertion sat unconditionally before the test's own `err1 == nil`
   guard that anticipates exactly this case. Fixed: moved
   `require.Error(err2)` inside the `err1 != nil` branch; the
   pointer-identity assertion (the real proof of the fix) stays
   unconditional.
3. **Three doc comments still described the pre-fix "no retry on the
   read loop" contract** (`credential_readiness.go` on
   `runtimeCredentialCheckTimeout` and on
   `runtimeCredentialsLikelyReady`; `turn_resume.go` on
   `resumeWithID`) after the caller started retrying up to 8s on that
   same read loop. Fixed: all three now state the bounded-retry
   contract and clarify which claims are about the single-check
   function itself (still one-shot, unchanged) versus its caller (now
   a bounded retry loop).
4. **pi's ctx-cancellation path logged a misleading "firing anyway"
   Warn** — `awaitRuntimeCredentialReadinessBounded`'s `deadline.Done()`
   arm fires on EITHER the budget elapsing OR the caller's own ctx
   being canceled (deadline is a child context of ctx), but only the
   first case actually fires the resume; pi's caller drops the resume
   on its own scan-budget expiry. Fixed: the arm now checks
   `ctx.Err() != nil` and logs an honest "returning without a verdict"
   message in that case instead of claiming a fire that did not
   happen.

---

## Key Decisions

- Kept the caching fix and the bounded-retry fix as ONE PR (both touch
  the same gate, same files, same investigation) rather than splitting
  them — they are independent defects but share context and
  verification.
- Shared `awaitRuntimeCredentialReadinessBounded` helper between
  opencode's and pi's resume paths rather than duplicating the retry
  loop in both `turn_resume.go` and `turn_resume_pi.go` — pi's
  ctx-respecting shape is preserved and opencode's gains it, with one
  code path to keep correct.
- Did NOT attempt to also fix the actual root cause (the IRSA
  empty-key credential push) in this PR — that fix lives in a separate
  PR (#2534) against different files, with its own test battery,
  since the two defects are unrelated beyond both touching
  credentials.
- Fixed the CI-budget regression by injecting a fake, always-ready
  `credResolver` into every affected test's supervisor, rather than
  raising `ci.yml`'s 900s timeout — the regression was real added
  wall-clock time from this PR's own production change (the retry
  budget going from ~1.75s to 8s), not a pre-existing budget-edge
  flake; the tests, not the budget, were the correct place to fix it.

---

## Blockers

None.

---

## Tests Run

- `go build ./...` — clean.
- `go vet ./cmd/workspace-agentd/...` — clean.
- `gofmt -l` on every touched file — clean.
- `go test ./cmd/workspace-agentd/...` (all three packages:
  `workspace-agentd`, `faultmatrix`, `sessionstate`) — full green, run
  to completion, run twice this session (pre- and post-rebase onto
  current `origin/main`), both fully green (~1040-1047s each full
  run).
- Born-red confirmed first-hand (reverted to the old shape, re-ran,
  reverted back, never committed):
  - `TestPin_AWSSDKCredentialsResolver_LoadsTheDefaultConfigExactlyOnce`
    (pointer-identity assertion) reddens when `ResolveOnce` is
    reverted to call `LoadDefaultConfig` fresh every call.
  - `TestPin_AwaitRuntimeCredentialReadiness_SlowResolverExceedingTheOldBudgetNowSucceeds`
    (a 7-attempts-to-succeed scripted resolver) reddens
    (`expected 7, actual 2`) when the retry loop is capped at the old
    2-attempt shape.
- Review round 0 fixes re-verified green after the four changes above
  (full package test re-run, same result).

### Review round 1 — a real CI regression, fixed, not pre-existing

The `Test (-short, with coverage)` CI lane (`go test -timeout 900s
-race -short`) failed with `panic: test timed out after 15m0s` on
`cmd/workspace-agentd`, hitting the lane's 900s per-package budget. My
first read of this was wrong: I checked that the SAME failure class
occurred on the PR's first head and concluded it was pre-existing —
that check only proved the failure existed before my review-round-0
fixes, not before this PR's actual production change (the runtime
gate's budget going from ~1.75s to 8s), since the first head already
carried that change.

Corrected analysis, verified directly: grepped every
`newTurnResumeSupervisor` / `newPiTurnResumeSupervisor` /
`newTurnResumeSupervisorWithWatch` construction across the package's
test files (8 files, ~30 call sites) and confirmed NONE set
`credResolver` — every one fell through to the real
`defaultAWSCredentialsResolver`, which fails in CI (no AWS
credentials) and now retries for the FULL 8s budget per resume fire,
instead of the old ~1.75s. Timed a representative slice of these
tests before the fix: several at a flat 8.00s/8.25s/16.00s/32.01s, one
at 72.02s — all suspiciously exact multiples of the new budget and its
retry spacing, confirming the mechanism precisely.

Fixed: every one of those ~30 construction sites now sets
`credResolver = &fakeCredentialResolver{failUntil: 0}` (always-ready,
zero retries) right after construction — these tests exercise resume/
turn-resume BEHAVIOR, not the credential gate itself (which already
has its own dedicated, fast-timer-driven test battery in
`runtime_credential_gate_test.go`). Two tests
(`TestPiTurnResumeBootLegScansWhenBridgeAnswers`,
`TestPiTurnResumeBootDeadlineHandsOffToCadence`) go through
`startPiTurnResumeSupervisor`, which constructs its OWN internal
supervisor with no seam to inject a fake resolver from the test —
fixed via `t.Setenv("AGENTD_CREDENTIAL_READINESS_GATE", "0")`, the
gate's own documented kill-switch, since these two tests pin boot/scan
TIMING, not the credential gate.

Re-ran the exact CI lane command locally after the fix:
`go test -timeout 900s -race -short ./cmd/workspace-agentd/...` —
`ok ... 611.897s` (well under the 900s budget), full green, real time
11m15s. Did NOT raise `ci.yml`'s timeout — the fix is in the tests,
not the budget, per explicit instruction.

---

## Next Steps

Wait for CI and the automated reviewer's re-verification on the fix
head; merge only on a green, approved verdict (no self-approval).

---

## Files Modified

- `cmd/workspace-agentd/credential_readiness.go`
- `cmd/workspace-agentd/credential_readiness_test.go`
- `cmd/workspace-agentd/runtime_credential_gate_test.go`
- `cmd/workspace-agentd/turn_resume.go`
- `cmd/workspace-agentd/turn_resume_pi.go`
- `cmd/workspace-agentd/admission_watch_test.go`
- `cmd/workspace-agentd/refresh_workspace_test.go`
- `cmd/workspace-agentd/turn_resume_1732_integration_test.go`
- `cmd/workspace-agentd/turn_resume_1732_test.go`
- `cmd/workspace-agentd/turn_resume_boot_replay_test.go`
- `cmd/workspace-agentd/turn_resume_pi_2222_test.go`
- `cmd/workspace-agentd/turn_resume_v2_integration_test.go`
- `cmd/workspace-agentd/turn_resume_v2_test.go`
- `CHANGELOG.md`
- `COORDINATE.md`
- `worklogs/1495_2026-12-26_agentd-runtime-credential-gate-hardening.md` (this file)
