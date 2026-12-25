// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
	"github.com/stretchr/testify/require"
)

// withFastRuntimeCredentialTimers swaps runtimeCredentialCheckTimeout
// and runtimeCredentialGraceDelay for test-speed values, restored via
// t.Cleanup.
func withFastRuntimeCredentialTimers(t *testing.T) {
	t.Helper()
	origCheck := runtimeCredentialCheckTimeout
	origGrace := runtimeCredentialGraceDelay
	runtimeCredentialCheckTimeout = 50 * time.Millisecond
	runtimeCredentialGraceDelay = 20 * time.Millisecond
	t.Cleanup(func() {
		runtimeCredentialCheckTimeout = origCheck
		runtimeCredentialGraceDelay = origGrace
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
	// A nil resolver falls back to awsSDKCredentialsResolver, which will
	// fail fast in this sandboxed test environment (no real IRSA) --
	// the point of this pin is that it does not panic on a nil resolver,
	// not that it succeeds.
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
	// No grace delay should be consumed: the first check succeeded.
	require.Less(t, elapsed, runtimeCredentialGraceDelay)
	require.Equal(t, int32(1), resolver.calls.Load())
}

func TestPin_AwaitRuntimeCredentialReadiness_OpencodeWaitsOneGraceThenFiresAnyway(t *testing.T) {
	withFastRuntimeCredentialTimers(t)
	// Fails both the initial check AND the one re-check after the grace
	// delay -- the gate must still return (never hang) and must have
	// made exactly two attempts (initial + one re-check, no more).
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
	require.GreaterOrEqual(t, elapsed, runtimeCredentialGraceDelay)
	require.Equal(t, int32(2), resolver.calls.Load())
}

func TestPin_AwaitRuntimeCredentialReadiness_OpencodeSucceedsOnTheGraceRecheck(t *testing.T) {
	withFastRuntimeCredentialTimers(t)
	// Fails the initial check, succeeds on the re-check after the grace
	// delay -- confirms the re-check's outcome is actually observed
	// (the function doesn't just sleep-and-return unconditionally).
	resolver := &fakeCredentialResolver{failUntil: 1}
	s := &turnResumeSupervisor{credResolver: resolver, credGetenv: fakeGetenv(nil)}
	s.awaitRuntimeCredentialReadiness()
	require.Equal(t, int32(2), resolver.calls.Load())
}

func TestPin_AwaitRuntimeCredentialReadiness_PiTwinFiresImmediatelyWhenReady(t *testing.T) {
	withFastRuntimeCredentialTimers(t)
	resolver := &fakeCredentialResolver{failUntil: 0}
	s := &piTurnResumeSupervisor{credResolver: resolver, credGetenv: fakeGetenv(nil)}
	start := time.Now()
	s.awaitRuntimeCredentialReadiness(context.Background())
	elapsed := time.Since(start)
	require.Less(t, elapsed, runtimeCredentialGraceDelay)
	require.Equal(t, int32(1), resolver.calls.Load())
}

func TestPin_AwaitRuntimeCredentialReadiness_PiTwinWaitsOneGraceThenFiresAnyway(t *testing.T) {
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
	require.Equal(t, int32(2), resolver.calls.Load())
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
