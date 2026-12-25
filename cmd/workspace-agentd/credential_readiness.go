// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"os"
	"time"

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

// awsSDKCredentialsResolver is the production awsCredentialsResolver:
// the real AWS SDK default credential-provider chain, loaded fresh on
// every call (no caching here -- the SDK's own provider already
// caches and refreshes; this type exists to make ResolveOnce a thin,
// mockable seam, not to add a second cache layer on top of it).
type awsSDKCredentialsResolver struct{}

func (awsSDKCredentialsResolver) ResolveOnce(ctx context.Context) error {
	cfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		return err
	}
	_, err = cfg.Credentials.Retrieve(ctx)
	return err
}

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
		resolver = awsSDKCredentialsResolver{}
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
// boot-style multi-attempt retry loop.
var runtimeCredentialCheckTimeout = 750 * time.Millisecond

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
// outcome. It is also deliberately NOT a multi-attempt retry loop like
// the boot gate: Observe's caller (the SSE tracker's own read loop)
// must not be stalled waiting out a credential-chain retry budget, so
// this takes exactly one bounded attempt and reports true/false
// immediately.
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
		resolver = awsSDKCredentialsResolver{}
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
