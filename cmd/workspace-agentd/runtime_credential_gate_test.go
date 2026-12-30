// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// runtime_credential_gate_test.go — pins for the #2499-class runtime
// credential gate (credential_readiness.go's runtimeCredentialsLikelyReady
// + awaitRuntimeCredentialReadinessBounded; turn_resume.go /
// turn_resume_pi.go's per-harness awaitRuntimeCredentialReadiness
// wrappers).
//
// This file replaces this gate's original one-check-one-fixed-sleep-one-
// recheck pins (landed in a189e2737) with pins for the bounded-retry
// shape: the ~1.75s total budget (750ms check + 1s sleep + 750ms recheck)
// a189e2737 shipped was itself confirmed insufficient live (a real
// workspace pod, a tear-heavy session hammering this gate every few
// minutes, "Missing auth credential: value" recurring) -- the
// REPRODUCTION pin below (TestPin_AwaitRuntimeCredentialReadiness_
// SlowResolverExceedingTheOldBudgetNowSucceeds) is deliberately written
// to fail against that original shape (born-red, confirmed by reverting
// this file's helper calls to the old fixed-sleep logic and re-running)
// and pass against this fix.

import (
	"context"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
	"github.com/stretchr/testify/require"
)

// withFastRuntimeCredentialTimers swaps runtimeCredentialCheckTimeout,
// runtimeCredentialReadinessBudget and runtimeCredentialReadinessRetryDelay
// for test-speed values, restored via t.Cleanup.
func withFastRuntimeCredentialTimers(t *testing.T) {
	t.Helper()
	origCheck := runtimeCredentialCheckTimeout
	origBudget := runtimeCredentialReadinessBudget
	origRetry := runtimeCredentialReadinessRetryDelay
	runtimeCredentialCheckTimeout = 50 * time.Millisecond
	runtimeCredentialReadinessBudget = 300 * time.Millisecond
	runtimeCredentialReadinessRetryDelay = 20 * time.Millisecond
	t.Cleanup(func() {
		runtimeCredentialCheckTimeout = origCheck
		runtimeCredentialReadinessBudget = origBudget
		runtimeCredentialReadinessRetryDelay = origRetry
	})
}

func TestPin_RuntimeCredReady_TrueOnSuccess(t *testing.T) {
	withFastRuntimeCredentialTimers(t)
	resolver := &fakeCredentialResolver{failUntil: 0}
	ready := runtimeCredentialsLikelyReady(context.Background(), resolver, fakeGetenv(nil))
	require.True(t, ready)
	require.Equal(t, int32(1), resolver.calls.Load())
}

func TestPin_RuntimeCredReady_FalseOnFailure(t *testing.T) {
	withFastRuntimeCredentialTimers(t)
	resolver := &fakeCredentialResolver{failUntil: 1_000_000}
	ready := runtimeCredentialsLikelyReady(context.Background(), resolver, fakeGetenv(nil))
	require.False(t, ready)
	// Exactly ONE attempt: this is the fast, non-retried check the SSE
	// read loop calls synchronously -- it must never loop internally.
	// The RETRY loop lives one layer up, in
	// awaitRuntimeCredentialReadinessBounded, not here.
	require.Equal(t, int32(1), resolver.calls.Load())
}

func TestPin_RuntimeCredReady_DisabledByEnv(t *testing.T) {
	withFastRuntimeCredentialTimers(t)
	resolver := &fakeCredentialResolver{failUntil: 1_000_000}
	ready := runtimeCredentialsLikelyReady(context.Background(), resolver, fakeGetenv(map[string]string{
		"AGENTD_CREDENTIAL_READINESS_GATE": "0",
	}))
	require.True(t, ready)
	// The resolver is never even called when the gate is disabled.
	require.Equal(t, int32(0), resolver.calls.Load())
}

func TestPin_RuntimeCredReady_NilResolverDefaultsToSDK(t *testing.T) {
	withFastRuntimeCredentialTimers(t)
	// A nil resolver falls back to the shared defaultAWSCredentialsResolver,
	// which will fail fast in this sandboxed test environment (no real
	// IRSA) -- the point of this pin is that it does not panic on a nil
	// resolver, not that it succeeds.
	require.NotPanics(t, func() {
		runtimeCredentialsLikelyReady(context.Background(), nil, fakeGetenv(nil))
	})
}

func TestPin_AwaitRuntimeCredentialReadiness_OpencodeFiresImmediatelyWhenReady(t *testing.T) {
	withFastRuntimeCredentialTimers(t)
	resolver := &fakeCredentialResolver{failUntil: 0}
	s := &turnResumeSupervisor{credResolver: resolver, credGetenv: fakeGetenv(nil)}
	start := time.Now()
	s.awaitRuntimeCredentialReadiness()
	elapsed := time.Since(start)
	// No retry wait should be consumed: the first check succeeded.
	require.Less(t, elapsed, runtimeCredentialReadinessBudget)
	require.Equal(t, int32(1), resolver.calls.Load())
}

func TestPin_AwaitRuntimeCredentialReadiness_OpencodeFiresAnywayWhenNeverReady(t *testing.T) {
	withFastRuntimeCredentialTimers(t)
	// Never succeeds: the gate must still return (never hang) once its
	// bounded budget elapses, having retried more than once (the
	// REPLACEMENT for the old "exactly 2 attempts" pin -- the new shape
	// retries until the budget, not a fixed single recheck).
	resolver := &fakeCredentialResolver{failUntil: 1_000_000}
	s := &turnResumeSupervisor{credResolver: resolver, credGetenv: fakeGetenv(nil)}
	start := time.Now()
	done := make(chan struct{})
	go func() {
		s.awaitRuntimeCredentialReadiness()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("awaitRuntimeCredentialReadiness hung -- it must always return, never block indefinitely")
	}
	elapsed := time.Since(start)
	require.GreaterOrEqual(t, elapsed, runtimeCredentialReadinessBudget)
	require.Greater(t, resolver.calls.Load(), int32(1),
		"a persistently-failing chain must be retried more than once within the budget, not given up on after a single recheck")
}

func TestPin_AwaitRuntimeCredentialReadiness_OpencodeSucceedsPartwayThroughTheBudget(t *testing.T) {
	withFastRuntimeCredentialTimers(t)
	// Fails the first few checks, succeeds on a LATER one inside the
	// bounded budget -- confirms the loop actually re-checks and returns
	// as soon as it observes success, rather than always waiting out the
	// full budget regardless of outcome.
	resolver := &fakeCredentialResolver{failUntil: 3}
	s := &turnResumeSupervisor{credResolver: resolver, credGetenv: fakeGetenv(nil)}
	start := time.Now()
	s.awaitRuntimeCredentialReadiness()
	elapsed := time.Since(start)
	require.EqualValues(t, 4, resolver.calls.Load(), "3 failures then the 4th call succeeds")
	require.Less(t, elapsed, runtimeCredentialReadinessBudget,
		"a chain that resolves before the budget elapses must not wait out the rest of the budget")
}

// TestPin_AwaitRuntimeCredentialReadiness_SlowResolverExceedingTheOldBudgetNowSucceeds
// is the reproduction pin the task asked for: a resolver scripted to take
// longer than the ORIGINAL ~1.75s combined budget (750ms check + 1s sleep +
// 750ms recheck) to resolve, but well within the new
// runtimeCredentialReadinessBudget. Confirmed born-red against the
// original shape (a189e2737): reverting awaitRuntimeCredentialReadiness to
// its one-check-one-sleep-one-recheck form makes this fail (only 2
// attempts are ever made, nowhere near the 6 the resolver is scripted to
// need) -- against this fix, the gate retries until the resolver succeeds,
// still inside its own bounded budget.
func TestPin_AwaitRuntimeCredentialReadiness_SlowResolverExceedingTheOldBudgetNowSucceeds(t *testing.T) {
	withFastRuntimeCredentialTimers(t)
	// withFastRuntimeCredentialTimers sets retryDelay=20ms and
	// budget=300ms, so failUntil=6 needs 7 calls (~120-140ms of retry
	// delay) -- well inside the 300ms test budget, but far more than the
	// 2 attempts the old fixed-sleep shape ever made regardless of how
	// the real (non-test-scaled) 750ms/1s/750ms constants compare.
	resolver := &fakeCredentialResolver{failUntil: 6}
	s := &turnResumeSupervisor{credResolver: resolver, credGetenv: fakeGetenv(nil)}

	s.awaitRuntimeCredentialReadiness()

	require.EqualValues(t, 7, resolver.calls.Load(),
		"the gate must retry past a single recheck -- a resolver that only succeeds on its 7th attempt must still be observed succeeding")
}

func TestPin_AwaitRuntimeCredentialReadiness_PiTwinFiresImmediatelyWhenReady(t *testing.T) {
	withFastRuntimeCredentialTimers(t)
	resolver := &fakeCredentialResolver{failUntil: 0}
	s := &piTurnResumeSupervisor{credResolver: resolver, credGetenv: fakeGetenv(nil)}
	start := time.Now()
	s.awaitRuntimeCredentialReadiness(context.Background())
	elapsed := time.Since(start)
	require.Less(t, elapsed, runtimeCredentialReadinessBudget)
	require.Equal(t, int32(1), resolver.calls.Load())
}

func TestPin_AwaitRuntimeCredentialReadiness_PiTwinFiresAnywayWhenNeverReady(t *testing.T) {
	withFastRuntimeCredentialTimers(t)
	resolver := &fakeCredentialResolver{failUntil: 1_000_000}
	s := &piTurnResumeSupervisor{credResolver: resolver, credGetenv: fakeGetenv(nil)}
	done := make(chan struct{})
	go func() {
		s.awaitRuntimeCredentialReadiness(context.Background())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("pi's awaitRuntimeCredentialReadiness hung -- it must always return")
	}
	require.Greater(t, resolver.calls.Load(), int32(1))
}

// TestPin_AwaitRuntimeCredentialReadiness_PiTwinRespectsCallerContextCancel
// is pi-specific (opencode's runtime path has no caller ctx to thread --
// see awaitRuntimeCredentialReadinessBounded's own doc): a canceled scan
// ctx must stop the retry loop promptly, not wait out the full budget.
// This is the property the original per-supervisor select{} already had
// and the shared helper must preserve for pi's call site.
func TestPin_AwaitRuntimeCredentialReadiness_PiTwinRespectsCallerContextCancel(t *testing.T) {
	withFastRuntimeCredentialTimers(t)
	runtimeCredentialReadinessBudget = 10 * time.Second // would hang the test if cancellation didn't work
	resolver := &fakeCredentialResolver{failUntil: 1_000_000}
	s := &piTurnResumeSupervisor{credResolver: resolver, credGetenv: fakeGetenv(nil)}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		s.awaitRuntimeCredentialReadiness(ctx)
		close(done)
	}()
	time.Sleep(30 * time.Millisecond) // let it make a couple of attempts
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("canceling the caller's ctx must stop pi's bounded wait promptly")
	}
}

func TestPin_AwaitRuntimeCredentialReadiness_DisabledByEnvSkipsTheResolverEntirely(t *testing.T) {
	withFastRuntimeCredentialTimers(t)
	resolver := &fakeCredentialResolver{failUntil: 1_000_000}
	s := &turnResumeSupervisor{
		credResolver: resolver,
		credGetenv:   fakeGetenv(map[string]string{"AGENTD_CREDENTIAL_READINESS_GATE": "0"}),
	}
	s.awaitRuntimeCredentialReadiness()
	require.Equal(t, int32(0), resolver.calls.Load())
}

// TestPin_RuntimeGate_IsASeparatePathFromTheBootGate documents, with a
// real assertion, the exact gap #2499's boot-time gate left open: the
// boot gate (waitForCredentialsVerified) and the runtime gate
// (runtimeCredentialsLikelyReady) are two distinct functions with two
// distinct timeout budgets, because they run in two distinct contexts
// (a one-time boot sequence that can afford to retry for several
// seconds, vs. a live SSE-read-loop event handler that cannot). This
// test exists so a future refactor that accidentally collapses them
// back into one shared code path is forced to re-examine this
// decision rather than silently regress it.
func TestPin_RuntimeGate_IsASeparatePathFromTheBootGate(t *testing.T) {
	require.NotEqual(t, credentialReadinessTimeout, runtimeCredentialCheckTimeout,
		"the boot gate's multi-attempt retry budget and the runtime gate's single-check budget must stay independently tunable")
}

// TestPin_RuntimeCredentialReadinessBudget_EnvOverride pins the
// operational lever: AGENTD_RUNTIME_CREDENTIAL_READINESS_BUDGET lets a
// deployment widen (or narrow) the runtime gate's total retry budget
// without a code change, the same convention
// AGENTD_CREDENTIAL_READINESS_GATE already establishes for this package.
func TestPin_RuntimeCredentialReadinessBudget_EnvOverride(t *testing.T) {
	withFastRuntimeCredentialTimers(t)
	// Override the budget down to near-zero via env so a resolver that
	// would otherwise succeed within the var default fails to get enough
	// retries -- proving the env value, not the var, is what actually
	// governs the loop.
	resolver := &fakeCredentialResolver{failUntil: 1_000_000}
	start := time.Now()
	awaitRuntimeCredentialReadinessBounded(context.Background(), resolver, fakeGetenv(map[string]string{
		runtimeCredentialReadinessBudgetEnv: "15ms",
		runtimeCredentialReadinessRetryEnv:  "5ms",
	}), "test")
	elapsed := time.Since(start)
	require.Less(t, elapsed, runtimeCredentialReadinessBudget,
		"the env-overridden 15ms budget must govern, not the var default (300ms in this test)")
	require.GreaterOrEqual(t, elapsed, 15*time.Millisecond)
}

// TestPin_RuntimeCredentialReadinessBudget_MalformedEnvFallsBackToDefault
// pins the fail-safe: a typo'd or malformed env value must not panic or
// silently hang -- it falls back to the built-in var default.
func TestPin_RuntimeCredentialReadinessBudget_MalformedEnvFallsBackToDefault(t *testing.T) {
	withFastRuntimeCredentialTimers(t)
	resolver := &fakeCredentialResolver{failUntil: 0}
	require.NotPanics(t, func() {
		awaitRuntimeCredentialReadinessBounded(context.Background(), resolver, fakeGetenv(map[string]string{
			runtimeCredentialReadinessBudgetEnv: "not-a-duration",
		}), "test")
	})
	require.Equal(t, int32(1), resolver.calls.Load(), "a malformed override must fall back to the default budget, not break resolution entirely")
}

// TestPin_ResumeWithID_CallsTheRuntimeCredentialGate is the real
// wiring proof: resumeWithID (the live, post-boot auto-resume's
// entry point) must actually invoke awaitRuntimeCredentialReadiness,
// not just have the gate exist as dead code next to it. Confirmed
// born-red: sabotaging the call in resumeWithID (commenting it out)
// drops the resolver's call count to zero while this test still
// expects it to be called at least once.
func TestPin_ResumeWithID_CallsTheRuntimeCredentialGate(t *testing.T) {
	withFastRuntimeCredentialTimers(t)
	resolver := &fakeCredentialResolver{failUntil: 0}
	prompter := &fakeResumePrompter{}
	s := newTurnResumeSupervisor(prompter)
	s.credResolver = resolver
	s.credGetenv = fakeGetenv(nil)

	s.resumeWithID("sess-wiring-check", "resume-id-1")

	require.GreaterOrEqual(t, resolver.calls.Load(), int32(1),
		"resumeWithID must call the runtime credential gate before firing the prompt")
	require.Len(t, prompter.promts, 1, "the resume itself must still fire after the gate check")
}

var _ = context.Background // silence unused import if the above tests are trimmed later

// TestPin_PiResume_CallsTheRuntimeCredentialGate is pi's twin of
// TestPin_ResumeWithID_CallsTheRuntimeCredentialGate -- the real
// wiring proof piTurnResumeSupervisor.resume actually invokes
// awaitRuntimeCredentialReadiness before firing the SendAsync prompt,
// using the reusable credentialGateProbe harness
// (credential_gate_probe_test.go) rather than the heavier
// bridge/HTTP/poller integration fixture turn_resume_pi_2222_test.go
// builds for its own, different purpose.
//
// Confirmed born-red the same way the opencode pin was: commenting
// out the awaitRuntimeCredentialReadiness(ctx) call in resume drops
// probe.GateCallCount() to 0 while this test still requires it > 0
// and GateRanBeforeFire() to be true.
func TestPin_PiResume_CallsTheRuntimeCredentialGate(t *testing.T) {
	withFastRuntimeCredentialTimers(t)
	probe := newCredentialGateProbe()
	transport := &credentialGateProbePiTransport{probe: probe}

	seam := &piAuthoritySeam{
		adapter: pi.NewAdapter(transport, nil),
	}
	// A real *pi.StatusClient pointed at an address nothing listens
	// on, so GetSessionStatuses fails fast (connection refused) and
	// resume's fire-time busy re-check takes its "err != nil" ->
	// proceed branch, exactly like a genuinely offline bridge would.
	statusClient := pi.NewStatusClient("http://127.0.0.1:1", "unused", nil)

	sup := newPiTurnResumeSupervisor(seam, "unused-bridge-password")
	sup.status = statusClient
	sup.credResolver = probe.Resolver()
	sup.credGetenv = fakeGetenv(nil)

	sup.resume(context.Background(), "sess-pi-wiring-check")

	require.Greater(t, probe.GateCallCount(), 0,
		"pi's resume must call the runtime credential gate before firing the prompt")
	// pi.Adapter.SendAsync makes more than one Transport.Call: the
	// actual prompt delivery, then a best-effort newestUserEntryID
	// correlation lookup (adapter.go) -- both land on this fake
	// transport's single Call method, so >=1 (not ==1) is the real,
	// implementation-correct shape to assert. What matters for this
	// pin is ORDER (the gate ran before the FIRST one), not the exact
	// count of an unrelated internal adapter detail.
	require.GreaterOrEqual(t, probe.FireCount(), 1, "the resume itself must still fire after the gate check")
	require.True(t, probe.GateRanBeforeFire(),
		"the gate's first check must happen no later than the first fire -- order matters, not just presence")
}

// TestPin_OpencodeResume_UsesTheSameReusableGateHarness re-proves
// TestPin_ResumeWithID_CallsTheRuntimeCredentialGate's property
// through the SAME credentialGateProbe harness pi's wiring test
// above uses, rather than fakeResumePrompter's own bespoke counting --
// confirming one reusable harness genuinely covers both resume paths,
// not two parallel, slightly-different ones that happen to test the
// same thing.
func TestPin_OpencodeResume_UsesTheSameReusableGateHarness(t *testing.T) {
	withFastRuntimeCredentialTimers(t)
	probe := newCredentialGateProbe()
	prompter := &credentialGateProbePrompter{probe: probe}
	s := newTurnResumeSupervisor(prompter)
	s.credResolver = probe.Resolver()
	s.credGetenv = fakeGetenv(nil)

	s.resumeWithID("sess-opencode-shared-harness-check", "resume-id-shared")

	require.Greater(t, probe.GateCallCount(), 0)
	require.Equal(t, 1, probe.FireCount())
	require.True(t, probe.GateRanBeforeFire())
}

// TestPin_Resume_FiresAnywayThroughARealDownstreamPathWhenCredentialsNeverResolve
// exercises failingCredentialGateProbe end-to-end -- the one property
// the isolated awaitRuntimeCredentialReadiness unit tests above prove
// only in isolation: a persistently-failing credential chain must
// still let a REAL interrupted turn's resume reach its real
// downstream fire (opencode's ResumeTurn, pi's SendAsync) rather than
// being silently swallowed, for BOTH harnesses, through the same
// reusable probe.
func TestPin_Resume_FiresAnywayThroughARealDownstreamPathWhenCredentialsNeverResolve(t *testing.T) {
	withFastRuntimeCredentialTimers(t)

	t.Run("opencode", func(t *testing.T) {
		probe := failingCredentialGateProbe()
		prompter := &credentialGateProbePrompter{probe: probe}
		s := newTurnResumeSupervisor(prompter)
		s.credResolver = probe.Resolver()
		s.credGetenv = fakeGetenv(nil)

		s.resumeWithID("sess-opencode-never-ready", "resume-id-never-ready")

		require.Greater(t, probe.GateCallCount(), 0, "the gate must still have been consulted")
		require.Equal(t, 1, probe.FireCount(), "a persistently-failing credential chain must never silently drop a real interrupted turn's resume")
	})

	t.Run("pi", func(t *testing.T) {
		probe := failingCredentialGateProbe()
		transport := &credentialGateProbePiTransport{probe: probe}
		seam := &piAuthoritySeam{adapter: pi.NewAdapter(transport, nil)}
		statusClient := pi.NewStatusClient("http://127.0.0.1:1", "unused", nil)
		sup := newPiTurnResumeSupervisor(seam, "unused-bridge-password")
		sup.status = statusClient
		sup.credResolver = probe.Resolver()
		sup.credGetenv = fakeGetenv(nil)

		sup.resume(context.Background(), "sess-pi-never-ready")

		require.Greater(t, probe.GateCallCount(), 0, "the gate must still have been consulted")
		require.GreaterOrEqual(t, probe.FireCount(), 1, "a persistently-failing credential chain must never silently drop a real interrupted turn's resume")
	})
}
