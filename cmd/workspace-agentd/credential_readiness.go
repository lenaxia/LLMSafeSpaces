// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"os"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"go.uber.org/zap"
)

// gateCredentialsVerified is the startup milestone between
// providers_connected and the boot turn-replay fire: the AWS SDK's own
// default credential-provider chain (fromNodeProviderChain, same chain
// opencode's Bedrock-via-IRSA wiring resolves — bedrock-irsa-design-
// sketch.md §2) has actually produced a usable credential set, not
// merely that the amazon-bedrock provider is configured.
//
// Confirmed live (2026-12-24, a real workspace pod on v0.44.73): the
// boot-time turn-replay's first fired resume failed opencode's own
// SessionRunner.drain() with "AI.Error.Authentication: Missing auth
// credential: value" -- while a manual `sts:AssumeRoleWithWebIdentity`
// against the SAME pod's SAME web-identity token, run independently,
// succeeded in under 100ms every time it was tried. The IRSA role,
// trust policy, and OIDC provider are not the problem; the race is
// between opencode's own async SDK credential bootstrap and agentd's
// boot replay firing opencode's first-ever LLM call before that
// bootstrap finishes. providers_connected (session_tracker.go) cannot
// detect this: it fires whenever opencode's /provider endpoint reports
// the amazon-bedrock package as loaded, which is a static config fact
// true from the moment opencode.json is read -- long before any
// credential has actually been resolved.
//
// This probe closes the race by giving agentd its OWN credential
// readiness signal, independent of opencode: resolve credentials
// through the identical default provider chain (same env vars, same
// pod, same role) agentd's Go process already has access to via its
// own AWS SDK dependency, and gate the boot replay on that succeeding
// -- not on any signal opencode exposes, because opencode exposes
// none that distinguishes "configured" from "resolved".
//
// The gate name itself (gateCredentialsVerified) lives in
// gate_recorder.go, alongside the other startup-gate constants.

// credentialReadinessTimeout bounds one resolution attempt. IRSA
// resolution is normally sub-100ms (STS AssumeRoleWithWebIdentity,
// confirmed directly); this is generous headroom for a slow STS
// region, not an expected steady-state duration.
var credentialReadinessTimeout = 5 * time.Second

// credentialReadinessRetryDelay separates resolution attempts within
// the bounded wait.
var credentialReadinessRetryDelay = 500 * time.Millisecond

// awsCredentialsResolver abstracts the one call this package needs
// from the AWS SDK's credential chain, so tests can inject a fake
// without a real AWS environment. Production wiring is
// awsSDKCredentialsResolver (credential_readiness.go's default).
type awsCredentialsResolver interface {
	// ResolveOnce attempts exactly one credential resolution and
	// reports whether it produced a usable credential set.
	ResolveOnce(ctx context.Context) error
}

// awsSDKCredentialsResolver is the production awsCredentialsResolver: the
// real AWS SDK default credential-provider chain.
//
// The chain is resolved ONCE, lazily, on the first ResolveOnce call, and the
// resulting *aws.CredentialsCache is reused by every later call on this
// value -- not reloaded from awsconfig.LoadDefaultConfig per call. This
// matters: LoadDefaultConfig builds a brand-new aws.Config (and therefore a
// brand-new, cold CredentialsCache with nothing in its atomic.Value yet) on
// every invocation, so calling it fresh per ResolveOnce silently defeats the
// SDK's own credential caching -- every check pays full
// AssumeRoleWithWebIdentity/STS latency, never a cheap cache hit, however
// often it is called. Confirmed as a real contributor to the #2499-class
// runtime race: a tear-heavy session calling runtimeCredentialsLikelyReady
// many times in a short window hammers STS fresh every time instead of
// hitting a warm cache.
//
// Resolving once and caching the *aws.CredentialsCache is safe to share
// across the boot gate (waitForCredentialsVerified) and the runtime gate
// (runtimeCredentialsLikelyReady): both want the identical chain for the
// identical pod/role, and aws.CredentialsCache itself is the SDK's
// documented thread-safe, self-refreshing wrapper (singleflight'd Retrieve,
// expiry-aware) -- reusing one across goroutines is exactly its contract,
// not a new assumption this change introduces.
type awsSDKCredentialsResolver struct {
	once  sync.Once
	cache *aws.CredentialsCache
	// loadErr is sticky: a failure to even CONSTRUCT the default config
	// (as opposed to a failure to retrieve credentials from an
	// already-constructed one) is rare and not transient in the way an
	// unresolved credential chain is -- retrying LoadDefaultConfig itself
	// every call would reintroduce the exact per-call rebuild this type
	// exists to avoid. ResolveOnce surfaces it on every call until the
	// process restarts, which is the existing behavior's failure mode
	// anyway (a process that can't even build the default config is not
	// going to construct a different one on retry).
	loadErr error
}

func (r *awsSDKCredentialsResolver) ResolveOnce(ctx context.Context) error {
	r.once.Do(func() {
		cfg, err := awsconfig.LoadDefaultConfig(ctx)
		if err != nil {
			r.loadErr = err
			return
		}
		// cfg.Credentials is already a CredentialsProvider (commonly
		// itself an *aws.CredentialsCache from the config loader's own
		// wrapping); wrapping it again here makes this type's caching
		// behavior explicit and independent of the config loader's own
		// wrapping choices, which are an implementation detail this
		// package should not rely on.
		r.cache = aws.NewCredentialsCache(cfg.Credentials)
	})
	if r.loadErr != nil {
		return r.loadErr
	}
	_, err := r.cache.Retrieve(ctx)
	return err
}

// defaultAWSCredentialsResolver is the process-wide shared instance
// every nil-resolver call site (waitForCredentialsVerified,
// runtimeCredentialsLikelyReady) falls back to. It MUST be shared,
// not constructed fresh per call: awsSDKCredentialsResolver's whole
// point is a credential chain resolved once and cached across calls,
// so a fresh instance per call would silently reintroduce the exact
// cold-cache-every-call problem it exists to fix. One pod runs one
// IRSA role for its whole lifetime, so one resolver, shared by both
// the boot gate and the runtime gate (and pi's twin in
// turn_resume_pi.go), is correct -- they all want the same answer to
// "has this pod's credential chain resolved", not independent ones.
var defaultAWSCredentialsResolver = &awsSDKCredentialsResolver{}

// waitForCredentialsVerified blocks until the AWS SDK's default
// credential chain resolves successfully, the gate fires (via gr, if
// non-nil), or ctx is done -- whichever comes first. It NEVER returns
// an error: a persistently-failing chain is loud via the retried log
// lines below, but boot must not hang or crash the pod over this --
// the existing admission-timeout/wedge-suspect machinery in
// turn_resume.go is the backstop if the replay itself still fails
// after this gate passes (a real, different problem, not this race).
//
// Disabled by AGENTD_CREDENTIAL_READINESS_GATE=0 (the loud-rollback
// switch, same convention as AGENTD_TURN_AUTO_RESUME): the boot
// replay then fires exactly as it did before this gate existed.
func waitForCredentialsVerified(ctx context.Context, resolver awsCredentialsResolver, gr *gateRecorder, getenv func(string) string) {
	if getenv("AGENTD_CREDENTIAL_READINESS_GATE") == "0" {
		return
	}
	if resolver == nil {
		resolver = defaultAWSCredentialsResolver
	}
	deadline, cancel := context.WithTimeout(ctx, credentialReadinessTimeout)
	defer cancel()

	attempt := 0
	for {
		attempt++
		callCtx, callCancel := context.WithTimeout(deadline, credentialReadinessTimeout)
		err := resolver.ResolveOnce(callCtx)
		callCancel()
		if err == nil {
			if gr != nil {
				gr.MaybeRecord(gateCredentialsVerified)
			}
			return
		}
		if log != nil {
			log.Warn("credential readiness: AWS SDK credential chain not yet resolved — boot replay will wait",
				zap.Int("attempt", attempt), zap.Error(err))
		}
		select {
		case <-deadline.Done():
			if log != nil {
				log.Warn("credential readiness: gate timed out — firing the boot replay anyway (never block boot indefinitely); the resumed turn may hit the credential race this gate exists to close",
					zap.Int("attempts", attempt))
			}
			return
		case <-time.After(credentialReadinessRetryDelay):
		}
	}
}

// credentialReadinessGetenv is the production os.Getenv binding,
// broken out so tests can inject a map without touching the real
// process environment.
func credentialReadinessGetenv(key string) string {
	return os.Getenv(key)
}

// runtimeCredentialCheckTimeout bounds the FAST, non-blocking-ish check
// runtimeCredentialsLikelyReady performs before a LIVE (post-boot) turn
// resume fires. Deliberately much shorter than credentialReadinessTimeout:
// this runs synchronously on the SSE tracker's read loop (turn_resume.go's
// Observe), which must stay responsive to other events, not block for a
// boot-style multi-attempt retry loop. (This bounds ONE check; the
// caller, awaitRuntimeCredentialReadinessBounded below, now retries
// this check in a bounded loop up to runtimeCredentialReadinessBudget
// -- see that function's own doc for the retry contract this var does
// NOT describe by itself.)
var runtimeCredentialCheckTimeout = 750 * time.Millisecond

// runtimeCredentialReadinessBudgetEnv and runtimeCredentialReadinessRetryEnv
// are the operational levers for awaitRuntimeCredentialReadiness's bounded
// retry loop (below), parsed as Go durations (e.g. "8s", "500ms") -- the
// same override pattern AGENTD_CREDENTIAL_READINESS_GATE already
// establishes for this package: an immediate per-pod lever that needs no
// code change, independent of (and compatible with) the retry-loop shape
// itself. An unset or unparseable value falls back to the var default
// below; a malformed value logs once (if log != nil) rather than silently
// using the fallback unexplained.
const (
	runtimeCredentialReadinessBudgetEnv = "AGENTD_RUNTIME_CREDENTIAL_READINESS_BUDGET"
	runtimeCredentialReadinessRetryEnv  = "AGENTD_RUNTIME_CREDENTIAL_READINESS_RETRY_DELAY"
)

// runtimeCredentialReadinessBudget is awaitRuntimeCredentialReadiness's
// TOTAL bound on how long it will retry runtimeCredentialsLikelyReady
// before giving up and firing the resume regardless (never drops the
// resume outright -- see awaitRuntimeCredentialReadiness's own doc).
//
// 8s, not credentialReadinessTimeout's 5s and nowhere near the old
// 750ms-check + 1s-sleep + 750ms-recheck (~1.75s total): a cold
// awsSDKCredentialsResolver resolving AssumeRoleWithWebIdentity via IRSA
// for the first time (or after the credential_readiness.go caching fix's
// cache having gone cold -- credential expiry, a transient STS blip) can
// plausibly take longer than 1.75s under load, and this path's own
// "confirmed live" failure shows 1.75s was not enough. 8s is still an
// order of magnitude below ResumeCooldown (10m) and the prompt's own 30s
// budget (resumeWithIDCtx), so a slow-but-eventually-successful chain
// resolution still lands well inside the resume's existing deadlines --
// it does not meaningfully change when the user sees the resumed turn
// land, only whether it lands WITH working credentials.
var runtimeCredentialReadinessBudget = 8 * time.Second

// runtimeCredentialReadinessRetryDelay separates resolution attempts
// within runtimeCredentialReadinessBudget. Short relative to the budget
// (so a chain that resolves early returns early, not after waiting out a
// single long sleep) but not so short it turns a persistently-failing
// chain into a busy-loop of STS calls for the whole budget.
var runtimeCredentialReadinessRetryDelay = 500 * time.Millisecond

// runtimeCredentialReadinessEnvDuration parses env var key as a
// time.Duration, falling back to fallback on an unset or unparseable
// value. A parse failure logs once (if log != nil) naming the bad value,
// so a typo'd env var is loud rather than silently ignored.
func runtimeCredentialReadinessEnvDuration(getenv func(string) string, key string, fallback time.Duration) time.Duration {
	raw := getenv(key)
	if raw == "" {
		return fallback
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		if log != nil {
			log.Warn("runtime credential readiness: env override is not a valid duration — using the built-in default",
				zap.String("env", key), zap.String("value", raw), zap.Error(err))
		}
		return fallback
	}
	return d
}

// awaitRuntimeCredentialReadinessBounded is the credential gate shared by
// both the opencode (turn_resume.go) and pi (turn_resume_pi.go) runtime
// resume paths: retry runtimeCredentialsLikelyReady, spaced by
// runtimeCredentialReadinessRetryDelay (or its env override), until it
// reports ready or runtimeCredentialReadinessBudget (or its env override)
// elapses -- then return regardless of the outcome. This NEVER drops the
// caller's resume: a real interrupted turn must still get its one bounded
// re-prompt even if the credential chain stays down for the whole budget
// (the resume's own admission-timeout/wedge-suspect machinery further
// down the call chain is the backstop for a resume that still fails
// after this gate).
//
// Closer in shape to the boot gate's own multi-attempt retry loop
// (waitForCredentialsVerified) than to this function's predecessor (one
// check, one fixed sleep, one recheck, fire regardless) -- the real
// difference from the boot gate is the budget, not the mechanism: this
// still respects the documented constraint that the runtime path must
// not stall its caller indefinitely (ctx cancellation still returns
// promptly; the budget is bounded and orders of magnitude below
// ResumeCooldown), it simply gives the credential chain more realistic
// time to resolve than a single ~1.75s window did.
//
// ctx is the caller's own context when it has one (pi's resume path);
// opencode's runtime path has none to thread (Observe is event-driven
// off the tracker's read loop) and passes context.Background()
// explicitly at its call site, the same documented shape
// runtimeCredentialsLikelyReady's own ctx parameter already carries.
func awaitRuntimeCredentialReadinessBounded(ctx context.Context, resolver awsCredentialsResolver, getenv func(string) string, logPrefix string) {
	if getenv == nil {
		getenv = credentialReadinessGetenv
	}
	budget := runtimeCredentialReadinessEnvDuration(getenv, runtimeCredentialReadinessBudgetEnv, runtimeCredentialReadinessBudget)
	retryDelay := runtimeCredentialReadinessEnvDuration(getenv, runtimeCredentialReadinessRetryEnv, runtimeCredentialReadinessRetryDelay)

	deadline, cancel := context.WithTimeout(ctx, budget)
	defer cancel()

	attempt := 0
	for {
		attempt++
		if runtimeCredentialsLikelyReady(ctx, resolver, getenv) {
			if attempt > 1 && log != nil {
				log.Info(logPrefix+": credential chain became ready during the bounded wait — firing the resume",
					zap.Int("attempts", attempt))
			}
			return
		}
		select {
		case <-deadline.Done():
			// deadline.Done fires on EITHER the budget elapsing OR the
			// caller's own ctx being canceled (deadline is a child of
			// ctx) -- these are different outcomes and only the first
			// one is honestly described as "firing anyway". pi's
			// resume(ctx, sessionID) passes its own scan-budget ctx
			// here; when THAT is what canceled, pi's caller does not
			// fire the resume at all (the scan pass's own budget
			// expired, and the resume is dropped by design, not fired)
			// -- logging "firing anyway" in that case misreports the
			// outcome on every scan-budget expiry (review finding,
			// PR #2533 round 0).
			if ctx.Err() != nil {
				if log != nil {
					log.Warn(logPrefix+": the caller's own ctx was canceled during the bounded wait — returning without a verdict (the caller decides whether anything still fires)",
						zap.Int("attempts", attempt))
				}
				return
			}
			if log != nil {
				log.Warn(logPrefix+": credential chain still not ready after the bounded wait — firing anyway (never drop a real interrupted turn's resume; the resume's own backstop machinery covers a resume that still fails)",
					zap.Int("attempts", attempt), zap.Duration("budget", budget))
			}
			return
		case <-time.After(retryDelay):
		}
	}
}

// runtimeCredentialsLikelyReady reports whether the AWS SDK's default
// credential chain resolves right now, for the LIVE (post-boot) turn
// auto-resume path (turn_resume.go's Observe -> resume ->
// resumeWithIDCtx), which fires for the entire lifetime of the agentd
// process -- not just once at boot.
//
// Confirmed live (2026-12-25, a real workspace pod on v0.44.74, well
// after a clean boot where waitForCredentialsVerified had already
// passed): the SAME "AI.Error.Authentication: Missing auth credential:
// value" failure recurred on a turn resumed by Observe's runtime
// classification path, roughly 6 minutes after boot, triggered by a
// browser reconnect mid-generation (a roll-classified "lane torn"
// event, not anything boot-related). waitForCredentialsVerified's own
// gate only covers the ONE-TIME boot replay
// (turn_resume_boot_replay.go); this runtime path has no credential
// gate at all -- confirmed via direct code search (zero references to
// "credential" anywhere in the runtime resume call chain before this
// change).
//
// This is deliberately NOT "trust the boot-time result forever": a
// long-lived pod's credentials can expire, rotate, or the STS
// endpoint can have a transient blip well after boot, so this
// re-checks live rather than caching waitForCredentialsVerified's
// outcome. This FUNCTION is deliberately NOT a multi-attempt retry
// loop like the boot gate: it takes exactly one bounded attempt and
// reports true/false immediately, so Observe's read loop is never
// stalled by a single call to runtimeCredentialsLikelyReady.
//
// Its CALLER, however, now is a bounded retry loop:
// awaitRuntimeCredentialReadinessBounded (below) calls this function
// repeatedly, up to runtimeCredentialReadinessBudget (8s default), on
// the SSE read loop -- the ~1.75s fixed-sleep-then-fire shape this
// repository shipped first (a189e2737/#2517) was confirmed live to be
// too short, and the read loop tolerating up to 8s of occasional
// credential-chain retry is the accepted tradeoff (still two orders of
// magnitude below ResumeCooldown's 10 minutes, and ctx cancellation
// still returns promptly). This function's own one-shot contract is
// unchanged; only the caller's use of it changed.
//
// Disabled by AGENTD_CREDENTIAL_READINESS_GATE=0 (the same switch
// waitForCredentialsVerified honors), in which case this always
// reports ready -- the runtime resume then fires exactly as it did
// before this gate existed.
//
// ctx threads the caller's own context (pi's resume(ctx, ...) has a
// real one; opencode's resumeWithID genuinely does not -- Observe is
// event-driven off the tracker's read loop with no caller ctx to
// thread, the same shape resumeWithIDCtx's own //nolint:contextcheck
// already documents, so that call site passes context.Background()
// explicitly rather than fabricate a context this function would
// then silently own).
func runtimeCredentialsLikelyReady(ctx context.Context, resolver awsCredentialsResolver, getenv func(string) string) bool {
	if getenv("AGENTD_CREDENTIAL_READINESS_GATE") == "0" {
		return true
	}
	if resolver == nil {
		resolver = defaultAWSCredentialsResolver
	}
	checkCtx, cancel := context.WithTimeout(ctx, runtimeCredentialCheckTimeout)
	defer cancel()
	err := resolver.ResolveOnce(checkCtx)
	if err != nil && log != nil {
		log.Warn("runtime credential check: AWS SDK credential chain not resolving — deferring this live turn resume rather than risk the #2499-class race",
			zap.Error(err))
	}
	return err == nil
}
