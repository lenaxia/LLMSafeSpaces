// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// credential_readiness_test.go — pins for the gate confirmed live
// 2026-12-24: the boot turn-replay fired opencode's first-ever LLM
// call before the AWS SDK's own credential chain had resolved, and
// opencode's SessionRunner.drain() failed with "AI.Error.
// Authentication: Missing auth credential: value" at the exact
// second the boot replay's "turn auto-resume fired" line was logged.
// waitForCredentialsVerified closes that race by giving agentd its
// own, independent readiness signal before startBootTurnReplay fires.

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// fakeCredentialResolver is a scripted awsCredentialsResolver: fails
// failUntil times, then succeeds. Also records every call for the
// tests that assert on attempt counts.
type fakeCredentialResolver struct {
	failUntil int32
	calls     atomic.Int32
}

func (f *fakeCredentialResolver) ResolveOnce(ctx context.Context) error {
	n := f.calls.Add(1)
	if n <= f.failUntil {
		return errors.New("fake: credential chain not ready yet")
	}
	return nil
}

func withFastCredentialTimers(t *testing.T) {
	t.Helper()
	origTimeout := credentialReadinessTimeout
	origRetry := credentialReadinessRetryDelay
	credentialReadinessTimeout = 200 * time.Millisecond
	credentialReadinessRetryDelay = 10 * time.Millisecond
	t.Cleanup(func() {
		credentialReadinessTimeout = origTimeout
		credentialReadinessRetryDelay = origRetry
	})
}

func fakeGetenv(values map[string]string) func(string) string {
	return func(k string) string { return values[k] }
}

// TestPin_CredReady_SucceedsFirstTry: the common case — the chain is
// already resolved (the steady-state fleet, not mid-race) — resolves
// in exactly one call and records the gate.
func TestPin_CredReady_SucceedsFirstTry(t *testing.T) {
	withFastCredentialTimers(t)
	resolver := &fakeCredentialResolver{failUntil: 0}
	gr := newGateRecorder(time.Now(), agentdGateDurationSeconds, log)

	waitForCredentialsVerified(context.Background(), resolver, gr, fakeGetenv(nil))

	require.EqualValues(t, 1, resolver.calls.Load(), "one successful call, no retries needed")
	require.True(t, gr.reached[gateCredentialsVerified], "the gate must be recorded on success")
}

// TestPin_CredReady_RetriesThenSucceeds: the race's real shape — the
// first attempts genuinely fail (the SDK chain mid-resolution), and a
// later attempt inside the same bounded wait succeeds. This is the
// exact case that was UNHANDLED before this gate existed: the old
// code had no readiness check at all and fired the replay regardless.
func TestPin_CredReady_RetriesThenSucceeds(t *testing.T) {
	withFastCredentialTimers(t)
	resolver := &fakeCredentialResolver{failUntil: 3}
	gr := newGateRecorder(time.Now(), agentdGateDurationSeconds, log)

	start := time.Now()
	waitForCredentialsVerified(context.Background(), resolver, gr, fakeGetenv(nil))
	elapsed := time.Since(start)

	require.EqualValues(t, 4, resolver.calls.Load(), "3 failures then the 4th call succeeds")
	require.True(t, gr.reached[gateCredentialsVerified])
	// 3 retry delays elapsed (10ms each) before the successful 4th call.
	require.GreaterOrEqual(t, elapsed, 30*time.Millisecond)
}

// TestPin_CredReady_TimesOutLoudly: a persistently-failing chain must
// NEVER hang boot indefinitely — the gate gives up at the bound and
// the caller (startBootTurnReplay) still fires. The gate is a best-
// effort readiness check, not a hard dependency: a real, persistent
// IRSA/credential outage is a different, already-handled problem
// (turn_resume.go's admission-timeout/wedge-suspect machinery), not
// this gate's job to solve.
func TestPin_CredReady_TimesOutLoudly(t *testing.T) {
	withFastCredentialTimers(t)
	resolver := &fakeCredentialResolver{failUntil: 1_000_000} // never succeeds within the test
	gr := newGateRecorder(time.Now(), agentdGateDurationSeconds, log)

	done := make(chan struct{})
	go func() {
		waitForCredentialsVerified(context.Background(), resolver, gr, fakeGetenv(nil))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("waitForCredentialsVerified must return once its bounded timeout elapses, even on a persistently-failing chain")
	}
	require.False(t, gr.reached[gateCredentialsVerified], "a never-resolved chain must not falsely record the gate")
	require.Greater(t, resolver.calls.Load(), int32(1), "must have retried at least once before giving up")
}

// TestPin_CredReady_RespectsCallerContextCancel: a caller-canceled
// ctx (shutdown mid-boot) must return promptly, not wait out the
// full credentialReadinessTimeout.
func TestPin_CredReady_RespectsCallerContextCancel(t *testing.T) {
	withFastCredentialTimers(t)
	credentialReadinessTimeout = 10 * time.Second // would hang the test if cancellation didn't work
	resolver := &fakeCredentialResolver{failUntil: 1_000_000}
	gr := newGateRecorder(time.Now(), agentdGateDurationSeconds, log)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		waitForCredentialsVerified(ctx, resolver, gr, fakeGetenv(nil))
		close(done)
	}()
	time.Sleep(30 * time.Millisecond) // let it make a couple of attempts
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("canceling the caller's ctx must stop the wait promptly")
	}
	require.False(t, gr.reached[gateCredentialsVerified])
}

// TestPin_CredReady_DisabledByEnv: AGENTD_CREDENTIAL_READINESS_GATE=0
// is the loud-rollback switch, matching AGENTD_TURN_AUTO_RESUME's
// existing convention — the gate must become a true no-op (zero
// resolver calls, gate never recorded), so a deployment that needs to
// roll this back can, without a code change.
func TestPin_CredReady_DisabledByEnv(t *testing.T) {
	withFastCredentialTimers(t)
	resolver := &fakeCredentialResolver{failUntil: 0}
	gr := newGateRecorder(time.Now(), agentdGateDurationSeconds, log)

	waitForCredentialsVerified(context.Background(), resolver, gr,
		fakeGetenv(map[string]string{"AGENTD_CREDENTIAL_READINESS_GATE": "0"}))

	require.EqualValues(t, 0, resolver.calls.Load(), "the disabled gate must never call the resolver")
	require.False(t, gr.reached[gateCredentialsVerified])
}

// TestPin_CredReady_NilResolverDefaultsToSDK: a nil resolver (the
// real production call shape from main.go) must default to the real
// awsSDKCredentialsResolver rather than panic. This test does not
// assert on the SDK's actual behavior (no live AWS environment in
// this sandbox) -- only that construction and the nil check do not
// panic before the first ResolveOnce call.
func TestPin_CredReady_NilResolverDefaultsToSDK(t *testing.T) {
	credentialReadinessTimeout = 50 * time.Millisecond
	credentialReadinessRetryDelay = 10 * time.Millisecond
	t.Cleanup(func() {
		credentialReadinessTimeout = 5 * time.Second
		credentialReadinessRetryDelay = 500 * time.Millisecond
	})
	require.NotPanics(t, func() {
		waitForCredentialsVerified(context.Background(), nil, nil, fakeGetenv(nil))
	})
}

// TestPin_AWSSDKCredentialsResolver_LoadsTheDefaultConfigExactlyOnce pins
// the credential_readiness.go caching fix: awsSDKCredentialsResolver must
// call awsconfig.LoadDefaultConfig AT MOST ONCE across any number of
// ResolveOnce calls on the same instance, never once per call.
//
// Before this fix, ResolveOnce called awsconfig.LoadDefaultConfig fresh
// every time, which constructs a brand-new aws.Config (and therefore a
// brand-new, cold aws.CredentialsCache with nothing in its internal
// atomic.Value yet) on every invocation -- so the SDK's own credential
// caching could never actually serve a warm hit across repeated calls,
// however often runtimeCredentialsLikelyReady or waitForCredentialsVerified
// called it. This is confirmed as a real contributor to the #2499-class
// runtime race: a tear-heavy session calling the runtime gate many times
// in a short window would hammer STS fresh on every single check instead
// of hitting a cache after the first.
//
// This test cannot inject a fake AWS config loader (LoadDefaultConfig
// reads real env/files/IMDS and is not behind a seam this package
// controls), so it proves the property via pointer identity instead:
// r.cache must be the exact same *aws.CredentialsCache instance across
// repeated ResolveOnce calls. A regression that reintroduced calling
// awsconfig.LoadDefaultConfig (and re-wrapping its Credentials in a new
// aws.NewCredentialsCache) on every call would hand back a DIFFERENT
// *aws.CredentialsCache pointer each time, which this pin catches
// directly -- it does not depend on LoadDefaultConfig's own success or
// failure in this sandbox, only on the cache field's identity being
// stable.
func TestPin_AWSSDKCredentialsResolver_LoadsTheDefaultConfigExactlyOnce(t *testing.T) {
	r := &awsSDKCredentialsResolver{}

	// First call: in this sandbox, awsconfig.LoadDefaultConfig itself
	// succeeds (it does not eagerly resolve credentials -- resolution is
	// lazy, deferred to Retrieve), so r.cache gets populated and
	// r.loadErr stays nil; the first ResolveOnce's returned error (if
	// any) comes from Retrieve finding no usable credential source in
	// this sandbox (e.g. "no EC2 IMDS role found").
	err1 := r.ResolveOnce(context.Background())
	cacheAfterFirstCall := r.cache
	require.Nil(t, r.loadErr, "LoadDefaultConfig is expected to succeed structurally in this sandbox (resolution is lazy); a non-nil loadErr means the construction itself failed, which this pin does not expect here")
	require.NotNil(t, cacheAfterFirstCall, "a successful LoadDefaultConfig must populate r.cache on the first call")

	// Second call with an ALREADY-CANCELED ctx. If LoadDefaultConfig
	// were (incorrectly) called again per-call, the once.Do guard would
	// still prevent it from re-running -- sync.Once.Do runs its
	// function at most once for the life of the Once, by construction.
	// So the real regression this pin protects against is a future edit
	// that removes the sync.Once/cache fields entirely and goes back to
	// calling awsconfig.LoadDefaultConfig(ctx) directly inside
	// ResolveOnce every call: the OBSERVABLE proof of "only once" is
	// that r.cache is the SAME POINTER across calls (a fresh
	// LoadDefaultConfig call would hand back a different aws.Config,
	// and if this type still wrapped it in a new
	// aws.NewCredentialsCache per call, that would be a different
	// *aws.CredentialsCache pointer every time).
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	err2 := r.ResolveOnce(canceledCtx)

	require.Same(t, cacheAfterFirstCall, r.cache,
		"r.cache must be the SAME instance across calls -- a fresh LoadDefaultConfig+NewCredentialsCache per call (the pre-fix shape) would produce a different pointer every time, silently defeating the SDK's own credential caching")
	if err1 != nil {
		// The common sandbox case: no real credential source resolves,
		// so Retrieve fails on BOTH calls -- the second call failing
		// too is the expected, deterministic outcome here, and asserted
		// unconditionally only within this branch.
		require.Error(t, err2, "a canceled ctx must fail Retrieve on the cached provider when no ambient credential source exists")
		return
	}
	// err1 == nil: some ambient credential source resolved on the first
	// call (static env creds, IMDS, etc.). Whether a CANCELED ctx on
	// the second call still fails depends on WHICH provider resolved:
	// aws.CredentialsCache.Retrieve's cache-hit path
	// (aws/credential_cache.go:98-102) returns the cached, unexpired
	// Credentials with NO ctx check at all when they have not expired,
	// and a StaticCredentialsProvider's own Retrieve
	// (credentials/static_provider.go:50) discards ctx entirely -- so
	// asserting require.Error(err2) unconditionally here would be
	// environment-dependent and spuriously red in exactly the ambient-
	// credential environment this branch exists to tolerate. The
	// pointer-identity assertion above is the real proof of this pin;
	// nothing further is asserted on err2 in this branch.
}

// TestPin_AWSSDKCredentialsResolver_IsSharedAcrossBootAndRuntimeGates pins
// defaultAWSCredentialsResolver's existence and shared-instance contract:
// both waitForCredentialsVerified and runtimeCredentialsLikelyReady, when
// given a nil resolver, must fall back to the SAME package-level instance
// -- not construct a fresh *awsSDKCredentialsResolver{} each time, which
// would defeat the caching fix just as surely as LoadDefaultConfig-per-
// call did (a fresh, uncached instance behaves identically to the
// pre-fix code from the caller's perspective).
//
// Drives the REAL nil-resolver path through both gates rather than
// only asserting the package var is non-nil (which is true even if a
// future edit reintroduced a literal awsSDKCredentialsResolver{} at
// either call site -- that mistake would still leave
// defaultAWSCredentialsResolver sitting there, unused, and this
// assertion alone would stay green). LoadDefaultConfig is expected to
// succeed structurally in this sandbox (resolution is lazy -- see
// TestPin_AWSSDKCredentialsResolver_LoadsTheDefaultConfigExactlyOnce's
// own doc comment), so a nil-resolver call through either gate must
// warm defaultAWSCredentialsResolver.cache -- a regression that passed
// a fresh instance instead would leave the SHARED one's cache nil.
func TestPin_AWSSDKCredentialsResolver_IsSharedAcrossBootAndRuntimeGates(t *testing.T) {
	require.NotNil(t, defaultAWSCredentialsResolver)
	// Save and restore the shared singleton's state -- this test
	// deliberately resets it to force a cold warm-up, and must not
	// leak that reset into other tests in this package that share the
	// same package-level variable.
	origCache := defaultAWSCredentialsResolver.cache
	origLoadErr := defaultAWSCredentialsResolver.loadErr
	t.Cleanup(func() {
		defaultAWSCredentialsResolver.cache = origCache
		defaultAWSCredentialsResolver.loadErr = origLoadErr
		defaultAWSCredentialsResolver.once = sync.Once{}
		if origCache != nil || origLoadErr != nil {
			defaultAWSCredentialsResolver.once.Do(func() {})
		}
	})

	t.Run("runtime gate", func(t *testing.T) {
		defaultAWSCredentialsResolver.cache = nil
		defaultAWSCredentialsResolver.once = sync.Once{}
		runtimeCredentialsLikelyReady(context.Background(), nil, fakeGetenv(nil))
		require.NotNil(t, defaultAWSCredentialsResolver.cache,
			"a nil resolver passed through runtimeCredentialsLikelyReady must warm the SHARED defaultAWSCredentialsResolver's cache -- a regression that constructed a fresh awsSDKCredentialsResolver{} per call instead would leave this nil")
	})

	t.Run("boot gate", func(t *testing.T) {
		defaultAWSCredentialsResolver.cache = nil
		defaultAWSCredentialsResolver.once = sync.Once{}
		gr := newGateRecorder(time.Now(), agentdGateDurationSeconds, log)
		waitForCredentialsVerified(context.Background(), nil, gr, fakeGetenv(nil))
		require.NotNil(t, defaultAWSCredentialsResolver.cache,
			"a nil resolver passed through waitForCredentialsVerified must warm the SHARED defaultAWSCredentialsResolver's cache -- a regression that constructed a fresh awsSDKCredentialsResolver{} per call instead would leave this nil")
	})
}
