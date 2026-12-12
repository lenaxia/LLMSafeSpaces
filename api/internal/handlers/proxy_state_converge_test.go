// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// proxy_state_converge_test.go — tsk-sober-column-masks: the busy-state
// CONVERGENCE pins (the owner directive of 2026-12-12: an OOM kill must
// reset session busy state, no residual activity, regardless of restart
// path).
//
// The #2288 heal converges only under its boot-relative grace: an entry
// anchored INSIDE the 10-minute attach window before a pod boot is kept
// by a FIXED cutoff (podBoot-10m never re-arms as the pod ages), so a
// restart mid-episode latches the busy badge until the Redis TTL — and
// a settle-lost entry on a steady boot is kept FOREVER by the absent
// pass (its anchor is post-boot, always after the fixed cutoff). These
// pins carry the two convergence passes:
//
//   - BOOT/RECONNECT RECONCILE: the API observes the pod's boot EPOCH
//     (agentd's UptimeSeconds — the same epoch healAbsent compares
//     against) and runs the immediate convergence pass on the flip:
//     entries whose anchor predates the NEW boot are re-derived from
//     the live report — busy only if the process is present in the
//     current statusz cell set, otherwise cleared through the ONE
//     clear discipline (clearStaleActiveSession).
//   - PERIODIC SYNC: the reconciler tick converges every Active
//     workspace's activeSess against the report it just fetched,
//     independent of any event flow — a settle-lost phantom clears
//     within one interval of its evidence aging past the grace.
//
// Auto-resume safety (the reason the grace exists) is pinned as the
// non-regression pair: a live turn present in the report never flips
// idle, and a cleared entry that re-admits re-anchors its episode.

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/lenaxia/llmsafespaces/api/internal/services/eventbroker"
	"github.com/lenaxia/llmsafespaces/api/internal/services/wsstate"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// switchableStatusz serves a statusz body the test can flip mid-flight
// (the pod-death simulation: uptime resets, the dead session's child
// never re-attaches).
type switchableStatusz struct {
	mu   sync.Mutex
	body string
}

func (s *switchableStatusz) set(body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.body = body
}

func (s *switchableStatusz) get() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.body
}

func (s *switchableStatusz) serve(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(s.get()))
}

// convergeTestHarness wires a handler whose statusz body is test-owned.
type convergeTestHarness struct {
	handler *ProxyHandler
	sub     *eventbroker.Subscriber
	sz      *switchableStatusz
	host    string
}

func newConvergeTestHarness(t *testing.T, initialBody string) *convergeTestHarness {
	t.Helper()
	sz := &switchableStatusz{body: initialBody}
	srv := httptest.NewServer(http.HandlerFunc(sz.serve))
	t.Cleanup(srv.Close)

	srvAddr := srv.Listener.Addr().String()
	httpClient := &http.Client{
		Transport: &routingTransport{eventHost: srvAddr, promptHost: srvAddr},
		Timeout:   5 * time.Second,
	}
	k8sMock := newMockK8sWithWorkspace(t, "ws-1", srvAddr)
	handler, err := NewProxyHandler(k8sMock, &testLogger{}, "default", httpClient, newLenientMockAdapter())
	require.NoError(t, err)
	handler.SetCachedPasswordForTest("ws-1", "test-pw")
	handler.userBroker = eventbroker.NewUserEventBroker()
	t.Cleanup(stubUsageStream())

	sub, err := handler.userBroker.SubscribeWorkspace("ws-1")
	require.NoError(t, err)
	t.Cleanup(func() { handler.userBroker.UnsubscribeWorkspace("ws-1", sub) })

	host, _, err := net.SplitHostPort(srvAddr)
	require.NoError(t, err)
	return &convergeTestHarness{handler: handler, sub: sub, sz: sz, host: host}
}

// oldBootStatusz is the pre-death pod: healthy, authoritative, up 2h,
// and (for the OOM shape) not carrying the seeded session.
const oldBootStatusz = `{"healthy":true,"ready":true,"sessions_ok":true,"uptime_seconds":7200,"sessions":[]}`

// TestBootEpochConverge_OOMRestartClearsPreBootPhantom is the headline
// born-red pin (scope 1): a session busy-flagged BEFORE a simulated pod
// death (anchor 5m ago, inside the 10m attach grace) whose process is
// absent from the NEW boot's statusz clears AT the epoch observation —
// in the same reconcile call that saw the uptime reset. Pre-fix: the
// absent heal's cutoff is the FIXED podBoot-10m; the anchor sits after
// it forever, so the entry latches (the residual busy the owner
// reported after the 2026-12-12 OOM restart).
func TestBootEpochConverge_OOMRestartClearsPreBootPhantom(t *testing.T) {
	h := newConvergeTestHarness(t, oldBootStatusz)
	ctx := context.Background()

	// The busy episode that dies with the pod: admitted 5m ago.
	h.handler.SetActiveSessionsForTest("ws-1", []string{"ses-oom"})
	h.handler.SetActiveSessionBusySinceForTest("ws-1", "ses-oom", time.Now().Add(-5*time.Minute))

	// Baseline: the API observes the OLD boot (uptime 7200). The entry
	// is a live-looking post-boot episode — kept (also on the fix).
	h.handler.reconcileSessionState("ws-1", h.host, "test-pw")
	assert.True(t, h.handler.isSessionActive(ctx, "ws-1", "ses-oom"),
		"the baseline observation must keep the live-looking episode")

	// THE OOM KILL: the pod dies; agentd restarts (uptime resets to
	// 30s); the dead session's child never re-attaches — absent from
	// the new boot's cell set.
	h.sz.set(`{"healthy":true,"ready":true,"sessions_ok":true,"uptime_seconds":30,"sessions":[]}`)

	// The epoch observation itself — one reconcile call, no other event.
	h.handler.reconcileSessionState("ws-1", h.host, "test-pw")

	assert.False(t, h.handler.isSessionActive(ctx, "ws-1", "ses-oom"),
		"the boot-epoch flip must clear the pre-boot-anchored absent entry in the SAME observation "+
			"(pre-fix: persisted until a statusz pass aged it past the FIXED podBoot-10m cutoff — i.e. never, for an anchor inside the grace)")
	assert.Equal(t, 0, h.handler.activeSessionCount(ctx, "ws-1"),
		"zero residual activity after the restart — the owner's reset directive")

	// The clear rides the ONE discipline: session.status=idle on the
	// user stream so open UIs drop the badge.
	gotIdle := false
	deadline := time.After(2 * time.Second)
	for !gotIdle {
		select {
		case evt := <-h.sub.Ch:
			if evt.Type == "session.status" && evt.Status == "idle" && evt.SessionID == "ses-oom" {
				gotIdle = true
			}
		case <-deadline:
			t.Fatal("the boot-epoch clear must publish session.status=idle (clearStaleActiveSession discipline)")
		}
	}
}

// TestBootEpochConverge_LiveResumedTurnStaysBusy (scope 3 guard): at
// the epoch flip, a session whose process IS present in the new boot's
// statusz cell set (the auto-resumed child attached, running) is
// re-derived BUSY — never flipped idle. The boot reconcile must not
// fight a live resumed turn.
func TestBootEpochConverge_LiveResumedTurnStaysBusy(t *testing.T) {
	h := newConvergeTestHarness(t, oldBootStatusz)
	ctx := context.Background()

	h.handler.SetActiveSessionsForTest("ws-1", []string{"ses-resumed"})
	h.handler.SetActiveSessionBusySinceForTest("ws-1", "ses-resumed", time.Now().Add(-5*time.Minute))

	// Baseline on the old boot.
	h.handler.reconcileSessionState("ws-1", h.host, "test-pw")
	require.True(t, h.handler.isSessionActive(ctx, "ws-1", "ses-resumed"))

	// Restart — and the resumed turn's child is attached and busy in
	// the new boot's report.
	h.sz.set(`{"healthy":true,"ready":true,"sessions_ok":true,"uptime_seconds":30,"sessions":[{"id":"ses-resumed","status":"busy"}]}`)
	h.handler.reconcileSessionState("ws-1", h.host, "test-pw")

	assert.True(t, h.handler.isSessionActive(ctx, "ws-1", "ses-resumed"),
		"a session present-and-busy in the live report is re-derived busy — the live-turn case never flips idle")
}

// TestBootEpochConverge_ClearedEntryReAdmitsAndReAnchors (scope 3,
// auto-resume non-regression): an entry cleared at the boot flip that
// the session's resumed turn re-admits (the admission path every
// user-visible turn start walks) simply RE-ANCHORS — the episode stamp
// moves to the re-admission, and the convergence passes keep it (the
// live report vouches for the process).
func TestBootEpochConverge_ClearedEntryReAdmitsAndReAnchors(t *testing.T) {
	h := newConvergeTestHarness(t, oldBootStatusz)
	ctx := context.Background()

	h.handler.SetActiveSessionsForTest("ws-1", []string{"ses-resume"})
	h.handler.SetActiveSessionBusySinceForTest("ws-1", "ses-resume", time.Now().Add(-5*time.Minute))
	h.handler.reconcileSessionState("ws-1", h.host, "test-pw")

	// The flip clears the dead pre-boot entry (drain any idle event).
	h.sz.set(`{"healthy":true,"ready":true,"sessions_ok":true,"uptime_seconds":30,"sessions":[]}`)
	h.handler.reconcileSessionState("ws-1", h.host, "test-pw")
	require.False(t, h.handler.isSessionActive(ctx, "ws-1", "ses-resume"),
		"precondition: the boot flip cleared the dead entry")

	// The resumed turn re-admits through the admission path.
	assert.True(t, h.handler.checkAndAddActiveSession(ctx, "ws-1", "ses-resume", 5),
		"re-admission after the clear must succeed (the episode restarts)")

	stamps := h.handler.state().GetActiveSessionBusySince(ctx, "ws-1")
	require.Contains(t, stamps, "ses-resume")
	assert.WithinDuration(t, time.Now(), stamps["ses-resume"], time.Minute,
		"the re-admission must RE-ANCHOR the episode (a fresh stamp, not the dead pre-boot one)")

	// The next convergence (still the new boot, the resumed child
	// attached) keeps the re-anchored episode busy.
	h.sz.set(`{"healthy":true,"ready":true,"sessions_ok":true,"uptime_seconds":45,"sessions":[{"id":"ses-resume","status":"busy"}]}`)
	h.handler.reconcileSessionState("ws-1", h.host, "test-pw")
	assert.True(t, h.handler.isSessionActive(ctx, "ws-1", "ses-resume"),
		"the re-anchored live episode must survive the periodic pass")
}

// TestBootEpochConverge_GuardedReportNoOps: the boot pass carries the
// same never-worse guards as the periodic heal — an unhealthy pod or a
// non-authoritative session list at the flip reads UNKNOWN, never as an
// empty truth that clears.
func TestBootEpochConverge_GuardedReportNoOps(t *testing.T) {
	for name, body := range map[string]string{
		"unhealthy-pod":   `{"healthy":false,"sessions_ok":true,"uptime_seconds":30,"sessions":[]}`,
		"sessions-not-ok": `{"healthy":true,"sessions_ok":false,"uptime_seconds":30,"sessions":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			h := newConvergeTestHarness(t, oldBootStatusz)
			ctx := context.Background()

			h.handler.SetActiveSessionsForTest("ws-1", []string{"ses-x"})
			h.handler.SetActiveSessionBusySinceForTest("ws-1", "ses-x", time.Now().Add(-5*time.Minute))
			h.handler.reconcileSessionState("ws-1", h.host, "test-pw") // baseline

			h.sz.set(body)
			h.handler.reconcileSessionState("ws-1", h.host, "test-pw") // the flip

			assert.True(t, h.handler.isSessionActive(ctx, "ws-1", "ses-x"),
				"a guarded report must no-op at the epoch flip — unknown, never an empty truth")
		})
	}
}

// TestObservePodBootEpoch pins the epoch detector's contract: a
// same-process uptime is monotone (integer-second truncation ±1), so a
// decrease beyond the jitter floor is a NEW PROCESS; the first
// observation is the baseline, never a flip.
func TestObservePodBootEpoch(t *testing.T) {
	h := newConvergeTestHarness(t, oldBootStatusz)
	ctx := context.Background()

	assert.False(t, h.handler.observePodBootEpoch(ctx, "ws-1", 7200),
		"the first observation is the baseline, not a flip")
	assert.False(t, h.handler.observePodBootEpoch(ctx, "ws-1", 7260),
		"a grown uptime is the same boot")
	assert.False(t, h.handler.observePodBootEpoch(ctx, "ws-1", 7259),
		"truncation-level jitter (1s) is not a restart")
	assert.True(t, h.handler.observePodBootEpoch(ctx, "ws-1", 30),
		"an uptime decrease beyond the jitter is a new agentd process (the epoch flipped)")
	assert.False(t, h.handler.observePodBootEpoch(ctx, "ws-1", 90),
		"the new boot's growing uptime is the same (new) boot")

	// Per-workspace isolation: another workspace's baseline is its own.
	assert.False(t, h.handler.observePodBootEpoch(ctx, "ws-2", 10), "ws-2 baseline")
	assert.True(t, h.handler.observePodBootEpoch(ctx, "ws-2", 5), "ws-2 flip")
}

// TestBootEpochConverge_GuardedReportDoesNotConsumeFlip (round-1
// review finding `guarded-flip-consumes-epoch`, the reviewer's exact
// repro): a guarded report at the flip (unhealthy or
// non-authoritative listing) must NOT consume the epoch — the flip
// stays pending, and the next AUTHORITATIVE report on the same new
// boot still converges. Pre-fix: the guarded observation stored the
// new uptime, so the healthy follow-up saw a monotone increase and the
// OOM-class entry latched.
func TestBootEpochConverge_GuardedReportDoesNotConsumeFlip(t *testing.T) {
	for name, guardedBody := range map[string]string{
		"unhealthy-pod":   `{"healthy":false,"sessions_ok":true,"uptime_seconds":30,"sessions":[]}`,
		"sessions-not-ok": `{"healthy":true,"sessions_ok":false,"uptime_seconds":30,"sessions":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			h := newConvergeTestHarness(t, oldBootStatusz)
			ctx := context.Background()

			h.handler.SetActiveSessionsForTest("ws-1", []string{"ses-oom"})
			h.handler.SetActiveSessionBusySinceForTest("ws-1", "ses-oom", time.Now().Add(-5*time.Minute))
			h.handler.reconcileSessionState("ws-1", h.host, "test-pw") // baseline on the old boot

			// The pod dies; the first post-restart report is GUARDED —
			// unknown truth, no convergence, and no flip consumption.
			h.sz.set(guardedBody)
			h.handler.reconcileSessionState("ws-1", h.host, "test-pw")
			assert.True(t, h.handler.isSessionActive(ctx, "ws-1", "ses-oom"),
				"a guarded report must clear nothing")

			// The next report on the SAME new boot is authoritative —
			// the flip must still fire here.
			h.sz.set(`{"healthy":true,"ready":true,"sessions_ok":true,"uptime_seconds":60,"sessions":[]}`)
			h.handler.reconcileSessionState("ws-1", h.host, "test-pw")
			assert.False(t, h.handler.isSessionActive(ctx, "ws-1", "ses-oom"),
				"a guarded report must not consume the epoch — the flip stays pending for the first authoritative report")
		})
	}
}

// TestBootEpochConverge_EpochSurvivesReplicaRestart (round-1 review
// finding `missed-flip-claim-false`): the boot-epoch memory is
// STORE-backed, so an API replica that comes up AFTER a workspace pod
// OOM still observes the flip — the pre-restart replica's observation
// is the baseline the fresh replica compares against. Two handlers,
// one shared store: replica A baselines the old boot; the pod dies;
// replica B (a cold process) observes the new boot and converges.
// Pre-fix (per-replica memory): replica B baselined on the new boot,
// the in-grace pre-boot anchor had no convergence path, and the entry
// latched until the busy hash's own TTL.
func TestBootEpochConverge_EpochSurvivesReplicaRestart(t *testing.T) {
	sz := &switchableStatusz{body: oldBootStatusz}
	srv := httptest.NewServer(http.HandlerFunc(sz.serve))
	t.Cleanup(srv.Close)
	srvAddr := srv.Listener.Addr().String()
	host, _, err := net.SplitHostPort(srvAddr)
	require.NoError(t, err)

	newHandler := func() *ProxyHandler {
		httpClient := &http.Client{
			Transport: &routingTransport{eventHost: srvAddr, promptHost: srvAddr},
			Timeout:   5 * time.Second,
		}
		k8sMock := newMockK8sWithWorkspace(t, "ws-1", host)
		handler, err := NewProxyHandler(k8sMock, &testLogger{}, "default", httpClient, newLenientMockAdapter())
		require.NoError(t, err)
		return handler
	}

	// ONE shared store across both handlers — the Redis-backed shape
	// (in-memory stands in for the shared store a single-replica test
	// can hold onto across handler instances).
	store := wsstate.NewInMemoryStore()
	replicaA := newHandler()
	replicaA.SetStateStore(store)
	replicaA.SetCachedPasswordForTest("ws-1", "test-pw")
	replicaA.userBroker = eventbroker.NewUserEventBroker()

	ctx := context.Background()
	replicaA.SetActiveSessionsForTest("ws-1", []string{"ses-oom"})
	replicaA.SetActiveSessionBusySinceForTest("ws-1", "ses-oom", time.Now().Add(-5*time.Minute))
	replicaA.reconcileSessionState("ws-1", host, "test-pw") // replica A baselines the OLD boot
	require.True(t, replicaA.isSessionActive(ctx, "ws-1", "ses-oom"))

	// The pod OOM-dies; replica A goes down with it (its in-process
	// memory, had the epoch lived there, dies too).
	sz.set(`{"healthy":true,"ready":true,"sessions_ok":true,"uptime_seconds":30,"sessions":[]}`)

	// Replica B: a cold process sharing the store — the first
	// observation must still see the flip (the store carries the old
	// epoch) and converge.
	replicaB := newHandler()
	replicaB.SetStateStore(store)
	replicaB.SetCachedPasswordForTest("ws-1", "test-pw")
	replicaB.userBroker = eventbroker.NewUserEventBroker()
	t.Cleanup(stubUsageStream())
	replicaB.reconcileSessionState("ws-1", host, "test-pw")

	assert.False(t, replicaB.isSessionActive(ctx, "ws-1", "ses-oom"),
		"a fresh replica must observe the flip from the STORE's epoch — the memory survives the API restart")
	assert.False(t, replicaA.isSessionActive(ctx, "ws-1", "ses-oom"),
		"the shared store means the clear is visible to every replica")
}

// TestPeriodicSync_SettleLostPhantomClearsOnReportAge (scope 2,
// born-red): with NO restart (steady boot) and NO event flow, the
// periodic pass converges the settle-lost phantom — an entry admitted
// on THIS boot whose settle event never reached the API, absent from
// every report. Pre-fix: its post-boot anchor is forever after the
// FIXED podBoot-10m cutoff, so the absent pass never clears it; the
// residue depends entirely on the Redis TTL (or latches forever
// in-memory).
func TestPeriodicSync_SettleLostPhantomClearsOnReportAge(t *testing.T) {
	h := newConvergeTestHarness(t, oldBootStatusz)
	ctx := context.Background()

	// Admitted 20m ago on a pod that booted 2h ago: a post-boot anchor
	// whose evidence is now older than the attach grace.
	h.handler.SetActiveSessionsForTest("ws-1", []string{"ses-settle-lost"})
	h.handler.SetActiveSessionBusySinceForTest("ws-1", "ses-settle-lost", time.Now().Add(-20*time.Minute))

	// One periodic pass (the tick's statusz fetch — the event pipeline
	// is silent).
	h.handler.reconcileSessionState("ws-1", h.host, "test-pw")

	assert.False(t, h.handler.isSessionActive(ctx, "ws-1", "ses-settle-lost"),
		"a settle-lost phantom older than the grace must converge on the periodic pass "+
			"(pre-fix: kept forever — the fixed cutoff only ever cleared pre-boot anchors)")
}

// TestPeriodicSync_FreshEpisodeHeldByGrace: the report-age arm must
// hold entries whose anchor is younger than the grace — the attach
// gap (a just-admitted turn whose child is still spawning) is exactly
// what the window absorbs.
func TestPeriodicSync_FreshEpisodeHeldByGrace(t *testing.T) {
	h := newConvergeTestHarness(t, oldBootStatusz)
	ctx := context.Background()

	h.handler.SetActiveSessionsForTest("ws-1", []string{"ses-young"})
	h.handler.SetActiveSessionBusySinceForTest("ws-1", "ses-young", time.Now().Add(-5*time.Minute))

	h.handler.reconcileSessionState("ws-1", h.host, "test-pw")

	assert.True(t, h.handler.isSessionActive(ctx, "ws-1", "ses-young"),
		"an anchor younger than the grace is held (the attach-gap window)")
}

// TestPeriodicSync_TickerConvergesWithPipelineSilent (scope 2): the
// reconciler ticker itself — a 20ms interval, a statusz fake, a seeded
// phantom, and NO events anywhere — converges the entry within the
// interval window. This pins the wiring (phaseSource → tick → statusz
// fetch → the converge passes), not just the function.
func TestPeriodicSync_TickerConvergesWithPipelineSilent(t *testing.T) {
	sz := &switchableStatusz{body: oldBootStatusz}
	srv := httptest.NewServer(http.HandlerFunc(sz.serve))
	t.Cleanup(srv.Close)

	srvAddr := srv.Listener.Addr().String()
	httpClient := &http.Client{
		Transport: &routingTransport{eventHost: srvAddr, promptHost: srvAddr},
		Timeout:   5 * time.Second,
	}
	// Bare-host PodIP: the reconciler formats "http://%s:%d" (the
	// production PodIP shape).
	host, _, err := net.SplitHostPort(srvAddr)
	require.NoError(t, err)
	k8sMock := newMockK8sWithWorkspace(t, "ws-1", host)
	handler, err := NewProxyHandler(k8sMock, &testLogger{}, "default", httpClient, newLenientMockAdapter())
	require.NoError(t, err)
	handler.SetCachedPasswordForTest("ws-1", "test-pw")
	handler.userBroker = eventbroker.NewUserEventBroker()
	handler.phaseSource = fakePhaseSourceD6{"ws-1": "Active"}
	t.Cleanup(stubUsageStream())

	ctx := context.Background()
	handler.SetActiveSessionsForTest("ws-1", []string{"ses-tick"})
	handler.SetActiveSessionBusySinceForTest("ws-1", "ses-tick", time.Now().Add(-20*time.Minute))

	origInterval := stateReconcileInterval
	stateReconcileInterval = 20 * time.Millisecond
	t.Cleanup(func() { stateReconcileInterval = origInterval })

	if handler.stopCh == nil {
		handler.stopCh = make(chan struct{})
	}
	done := make(chan struct{}, 1)
	go func() { handler.stateReconciler(stateReconcileInterval); close(done) }()
	t.Cleanup(func() {
		handler.stopOnce.Do(func() { close(handler.stopCh) })
		<-done
	})

	deadline := time.After(5 * time.Second)
	for {
		if !handler.isSessionActive(ctx, "ws-1", "ses-tick") {
			return // converged within the interval window
		}
		select {
		case <-deadline:
			t.Fatal("the ticker must converge the phantom with the event pipeline silent (one interval, no events)")
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// TestOnAgentRestart_TriggersImmediateBootConverge (scope 1, the
// reconnect push leg): the watcher's agent-restart callback (the
// controller mirrored a watchdog/supervisor restart into the CRD)
// triggers the convergence pass IMMEDIATELY — the epoch flip is
// observed via statusz on the callback's own fetch, not deferred to
// the reconciler tick. Pre-fix: the callback only published the toast.
func TestOnAgentRestart_TriggersImmediateBootConverge(t *testing.T) {
	h := newConvergeTestHarness(t, oldBootStatusz)
	ctx := context.Background()

	// Baseline the epoch on the old boot via the reconciler path.
	h.handler.SetActiveSessionsForTest("ws-1", []string{"ses-oom"})
	h.handler.SetActiveSessionBusySinceForTest("ws-1", "ses-oom", time.Now().Add(-5*time.Minute))
	h.handler.reconcileSessionState("ws-1", h.host, "test-pw")

	// The restart: the new boot's report, and the CRD carrying the
	// supervisor's restart stamp.
	h.sz.set(`{"healthy":true,"ready":true,"sessions_ok":true,"uptime_seconds":30,"sessions":[]}`)
	ws := makeWorkspaceCRDWithStatus("ws-1", h.host, "Active", "user-1")
	at := metav1.NewTime(time.Now())
	ws.Status.AgentSupervisor = &v1.AgentSupervisorStatus{
		AgentRestarts:    1,
		LastAgentRestart: &v1.AgentRestartEvent{Reason: "health_watchdog", Verdict: "hung", At: &at},
	}

	h.handler.onAgentRestart(ws)

	deadline := time.After(5 * time.Second)
	for {
		if !h.handler.isSessionActive(ctx, "ws-1", "ses-oom") {
			return // the push trigger converged it — no tick waited
		}
		select {
		case <-deadline:
			t.Fatal("onAgentRestart must trigger the immediate boot converge (pre-fix: only the toast fired)")
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// TestStateReconcileIntervalConfigurable pins the periodic-sync knob:
// the default tick (60s), a valid override, and the fail-safe floors —
// a garbage or sub-second value falls back to the default (a mis-set
// knob must never hot-loop the pass).
func TestStateReconcileIntervalConfigurable(t *testing.T) {
	t.Run("default", func(t *testing.T) {
		assert.Equal(t, stateReconcileInterval, stateReconcileIntervalFromEnv())
	})
	t.Run("override", func(t *testing.T) {
		t.Setenv(stateReconcileIntervalEnvVar, "5s")
		assert.Equal(t, 5*time.Second, stateReconcileIntervalFromEnv())
	})
	t.Run("garbage-falls-back", func(t *testing.T) {
		t.Setenv(stateReconcileIntervalEnvVar, "not-a-duration")
		assert.Equal(t, stateReconcileInterval, stateReconcileIntervalFromEnv())
	})
	t.Run("sub-second-floored-to-default", func(t *testing.T) {
		t.Setenv(stateReconcileIntervalEnvVar, "1ns")
		assert.Equal(t, stateReconcileInterval, stateReconcileIntervalFromEnv())
	})
}
