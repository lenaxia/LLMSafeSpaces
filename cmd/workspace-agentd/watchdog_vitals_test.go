// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// watchdog_vitals_test.go — tests for starvation corroboration.
//
// The refreshIsHealthyLoop integration tests here shrink the loop timing
// vars (readinessRefreshInterval etc.) instead of sleeping for the
// production 5s/4s cadence — the same var-injection pattern the suite
// already uses for getAgentAddr/setAgentAddr.

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// --- vitalSigns.classify ---

func TestVitalSigns_Classify(t *testing.T) {
	cases := []struct {
		name string
		v    vitalSigns
		want verdict
	}{
		{"tcp refused with live past-boot pid is the only hang", vitalSigns{tcpRefused: true, cpuKnown: true, cpuDeltaTicks: 50}, verdictHung},
		{"tcp refused with live past-boot pid (no cpu evidence) is hang", vitalSigns{tcpRefused: true}, verdictHung},
		{"tcp refused with pid gone is respawn (crash recovery owns it)", vitalSigns{tcpRefused: true, pidGone: true, cpuKnown: true, cpuDeltaTicks: 50}, verdictRespawn},
		{"tcp refused on a booting child is respawn (boot grace window)", vitalSigns{tcpRefused: true, booting: true, cpuKnown: true, cpuDeltaTicks: 50}, verdictRespawn},
		{"booting flag without refused dial is irrelevant to lethality", vitalSigns{tcpOpen: true, booting: true, cpuKnown: true, cpuDeltaTicks: 0}, verdictFlat},
		{"zero value is unknown", vitalSigns{}, verdictUnknown},
		{"cpu unknown is unknown", vitalSigns{tcpOpen: true, cpuErr: "no agent pid available"}, verdictUnknown},
		{"pid gone without refused dial is unknown", vitalSigns{tcpOpen: true, pidGone: true, cpuErr: "read /proc/1/stat: no such file"}, verdictUnknown},
		{"flat cpu over window is FLAT — blocked-IO is alive, not killable (#892)", vitalSigns{tcpOpen: true, cpuKnown: true, cpuDeltaTicks: 1}, verdictFlat},
		{"flat cpu below epsilon is FLAT", vitalSigns{tcpOpen: true, cpuKnown: true, cpuDeltaTicks: cpuFlatTicks - 0.5}, verdictFlat},
		{"flat cpu with dial timeout (backlog full) is FLAT", vitalSigns{cpuKnown: true, cpuDeltaTicks: 0}, verdictFlat},
		{"cpu at or above epsilon is starved (boundary inclusive)", vitalSigns{tcpOpen: true, cpuKnown: true, cpuDeltaTicks: cpuFlatTicks}, verdictStarved},
		{"advancing cpu is starved", vitalSigns{tcpOpen: true, cpuKnown: true, cpuDeltaTicks: cpuFlatTicks + 1}, verdictStarved},
		{"advancing cpu without tcp open is starved (dial timeout → backlog full)", vitalSigns{cpuKnown: true, cpuDeltaTicks: 40}, verdictStarved},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, why := tc.v.classify()
			assert.Equal(t, tc.want, got)
			assert.NotEmpty(t, why, "every verdict must carry evidence for logs")
		})
	}
}

func TestVitalSigns_SuppressionReason(t *testing.T) {
	cases := []struct {
		v    vitalSigns
		want string
	}{
		{vitalSigns{cpuKnown: true, cpuDeltaTicks: 40}, "starved"},
		{vitalSigns{tcpOpen: true, cpuKnown: true}, "flat"},
		{vitalSigns{tcpRefused: true, pidGone: true}, "respawn"},
		{vitalSigns{}, "unknown"},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.want, tc.v.suppressionReason())
	}
}

// --- proc readers ---

func TestReadProcCPUTicks_ErrorsOnBadPid(t *testing.T) {
	_, err := readProcCPUTicks(-1)
	require.Error(t, err, "negative pid cannot resolve")
	_, err = readProcCPUTicks(0)
	require.Error(t, err, "pid 0 does not exist in /proc")
}

func TestProcVitalsGatherer_NoPID(t *testing.T) {
	g := newProcVitalsGatherer("127.0.0.1:1", func() int { return 0 }, nil)
	v := g.gather(context.Background())
	assert.False(t, v.cpuKnown, "pid 0 must yield unknown cpu evidence")
	assert.Contains(t, v.cpuErr, "no agent pid available")
	assert.True(t, v.pidGone, "pid 0 must mark pidGone")
	if v.tcpRefused {
		// 127.0.0.1:1 is typically refused; refused + pidGone = respawn
		// (crash recovery owns it), never a kill.
		got, _ := v.classify()
		assert.Equal(t, verdictRespawn, got)
	} else {
		got, _ := v.classify()
		assert.Equal(t, verdictUnknown, got)
	}
}

func TestProcVitalsGatherer_SelfAdvancing(t *testing.T) {
	// A CPU-burning goroutine in THIS test process plus a self-pid
	// gatherer must classify as starved (loop advancing). Exercises the
	// real /proc reader and the real sample window end-to-end.
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			default:
				_ = time.Now().UnixNano() % 13
			}
		}
	}()
	defer close(stop)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer ln.Close()

	g := &procVitalsGatherer{
		addr:         ln.Addr().String(),
		pidFn:        func() int { return os.Getpid() },
		dialTimeout:  500 * time.Millisecond,
		sampleWindow: 500 * time.Millisecond,
	}
	v := g.gather(context.Background())
	assert.True(t, v.tcpOpen, "kernel must complete the handshake for a listening socket")
	assert.True(t, v.cpuKnown, "cpu evidence must be available for a live pid")
	assert.GreaterOrEqual(t, v.cpuDeltaTicks, cpuFlatTicks, "a burning loop must advance its CPU counter")
	got, why := v.classify()
	assert.Equal(t, verdictStarved, got, why)
}

func TestProcVitalsGatherer_TCPRefused(t *testing.T) {
	addr := refusedTCPAddr(t)

	// No childBootAt (nil): a refused dial on a live PAST-BOOT pid is the
	// one lethal verdict.
	g := &procVitalsGatherer{addr: addr, pidFn: selfPID, dialTimeout: 500 * time.Millisecond, sampleWindow: 10 * time.Millisecond}
	v := g.gather(context.Background())
	assert.True(t, v.tcpRefused, "closed port must be reported refused")
	assert.False(t, v.tcpOpen)
	got, _ := v.classify()
	assert.Equal(t, verdictHung, got)
}

func TestProcVitalsGatherer_RefusedDuringBootWindowIsRespawn(t *testing.T) {
	// Review round 1 on #898, Finding 1: a freshly spawned child has a
	// live pid but no bound port yet — refused dial + young pid must be
	// RESPAWN (boot), never HUNG. This is the exact shape that produced
	// the incident's kill-churn.
	addr := refusedTCPAddr(t)

	g := &procVitalsGatherer{
		addr:         addr,
		pidFn:        selfPID,
		childBootAt:  func() time.Time { return time.Now().Add(-5 * time.Second) },
		dialTimeout:  500 * time.Millisecond,
		sampleWindow: 10 * time.Millisecond,
	}
	v := g.gather(context.Background())
	assert.True(t, v.tcpRefused)
	assert.True(t, v.booting, "young child + refused dial must set booting")
	got, why := v.classify()
	assert.Equal(t, verdictRespawn, got, "refused dial inside the boot grace window must never be lethal: %s", why)
	assert.Equal(t, "respawn", v.suppressionReason())
}

func TestProcVitalsGatherer_RefusedAfterBootGraceIsHung(t *testing.T) {
	addr := refusedTCPAddr(t)

	// Past the grace window: a live pid with nothing listening is a real
	// dead-listener hang again.
	g := &procVitalsGatherer{
		addr:         addr,
		pidFn:        selfPID,
		childBootAt:  func() time.Time { return time.Now().Add(-vitalsBootGraceWindow - time.Second) },
		dialTimeout:  500 * time.Millisecond,
		sampleWindow: 10 * time.Millisecond,
	}
	v := g.gather(context.Background())
	assert.True(t, v.tcpRefused)
	assert.False(t, v.booting, "past the grace window the boot exemption must lapse")
	got, _ := v.classify()
	assert.Equal(t, verdictHung, got)
}

func TestProcVitalsGatherer_CancelDuringSampleNeverKills(t *testing.T) {
	// Review round 1 minor: a refused dial collected just before context
	// cancel must not classify HUNG and fire a restart during shutdown.
	addr := refusedTCPAddr(t)

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // already dead: gather must take the cancel path
	g := &procVitalsGatherer{
		addr:         addr,
		pidFn:        selfPID,
		childBootAt:  nil,
		dialTimeout:  500 * time.Millisecond,
		sampleWindow: 10 * time.Millisecond,
	}
	v := g.gather(ctx)
	assert.True(t, v.pidGone, "cancellation must force the no-evidence suppressing path")
	got, _ := v.classify()
	assert.NotEqual(t, verdictHung, got, "shutdown must never fire the kill path")
}

func TestProcVitalsGatherer_PIDChangeInvalidatesCPU(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer ln.Close()

	var calls atomic.Int32
	g := &procVitalsGatherer{
		addr: ln.Addr().String(),
		// First pidFn call must return a REAL pid (this process) so the
		// first /proc read succeeds; the post-window call returns a
		// different pid, which must invalidate the delta AND mark the
		// generation change (pidGone).
		pidFn: func() int {
			if calls.Add(1) == 1 {
				return os.Getpid()
			}
			return os.Getpid() + 1
		},
		dialTimeout:  500 * time.Millisecond,
		sampleWindow: 10 * time.Millisecond,
	}
	v := g.gather(context.Background())
	assert.False(t, v.cpuKnown, "a pid change mid-sample must invalidate the delta")
	assert.Contains(t, v.cpuErr, "changed during sample")
	assert.True(t, v.pidGone, "a pid change mid-sample must mark pidGone")
	got, _ := v.classify()
	assert.Equal(t, verdictUnknown, got, "invalidated evidence must be unknown, never guessed")
}

func selfPID() int { return os.Getpid() }

// --- refreshIsHealthyLoop integration (fast timing) ---

// fakeVitals returns a canned sample.
type fakeVitals struct{ v vitalSigns }

func (f *fakeVitals) gather(context.Context) vitalSigns { return f.v }

// fakeBusy always reports sessions busy.
type fakeBusy struct{}

func (fakeBusy) anyBusy() bool { return true }

// idleSessions reports no busy sessions, so the watchdog reaches its
// kill decision directly — required for regression tests asserting on
// fire-vs-suppress (fakeBusy would defer instead, masking the verdict).
type idleSessions struct{}

func (idleSessions) anyBusy() bool { return false }

// setWatchdogTiming shrinks the loop timing vars for the duration of the
// test and restores them after.
func setWatchdogTiming(t *testing.T, interval, timeout time.Duration, threshold int) {
	t.Helper()
	oi, ot, oth := readinessRefreshInterval, readinessRefreshTimeout, readinessFailureThreshold
	readinessRefreshInterval, readinessRefreshTimeout, readinessFailureThreshold = interval, timeout, threshold
	t.Cleanup(func() {
		readinessRefreshInterval, readinessRefreshTimeout, readinessFailureThreshold = oi, ot, oth
	})
}

// newHungServer returns a mock opencode that answers healthy once (arming
// the watchdog via bootCompleted) and then hangs past the probe timeout.
func newHungServer(t *testing.T, hang time.Duration) *httptest.Server {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			_ = json.NewEncoder(w).Encode(map[string]any{"healthy": true, "version": "vtest"})
			return
		}
		time.Sleep(hang)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func runWatchdogLoop(t *testing.T, srvURL string, timeout time.Duration, restarter healthWatchdogRestarter, busy sessionBusyChecker, vit vitalsGatherer) *healthzCache {
	return runWatchdogLoopWithRestarts(t, srvURL, timeout, restarter, busy, vit, nil)
}

// runWatchdogLoopWithRestarts is the injectable form of runWatchdogLoop
// (#1760): restarts, when non-nil, receives the watchdog's recording
// hooks. Same pattern as startSupervisorStatusPollerWithInterval.
func runWatchdogLoopWithRestarts(t *testing.T, srvURL string, timeout time.Duration, restarter healthWatchdogRestarter, busy sessionBusyChecker, vit vitalsGatherer, restarts *agentRestartLog) *healthzCache {
	t.Helper()
	orig := getAgentAddr()
	setAgentAddr(srvURL)

	client := &OpenCodeClient{password: "test", client: &http.Client{Timeout: timeout}}
	cache := newHealthzCache()
	ctx, cancel := context.WithCancel(context.Background())
	// Join the loop goroutine on cleanup BEFORE earlier-registered
	// cleanups (setWatchdogTiming) restore the timing vars the loop
	// reads — otherwise the restore write races the loop's next tick
	// (caught by -race in the suppression tests).
	done := make(chan struct{})
	go func() {
		defer close(done)
		refreshIsHealthyLoop(ctx, client, cache, testLogger(), nil, restarter, busy, vit, restarts)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		setAgentAddr(orig)
	})
	return cache
}

// settleWatchdogToFailed polls until the cache has recorded at least
// threshold+7 consecutive probe failures — #1532 de-flake: the old
// shape slept a fixed 1.2s and asserted, which requires the failures
// to accumulate WITHIN that wall-clock window; a multi-second runner
// stall (SIGSTOP-shaped, reproduced 2/6 locally) burns the budget
// before the loop reaches the threshold and the assert reads a healthy
// cache. Waiting on the observable is outcome-deterministic and
// wait-bounded: the deadline only matters when the code is genuinely
// broken. threshold+7 ≈ the old "~20 polls / reached ~4 times"
// semantics: many would-fire moments for the suppression verdicts to
// hold over.
func settleWatchdogToFailed(t *testing.T, cache *healthzCache) {
	t.Helper()
	want := readinessFailureThreshold + 7
	require.Eventually(t, func() bool {
		return cache.Snapshot().ConsecutiveFailures >= want
	}, 15*time.Second, 20*time.Millisecond,
		"probe failures must accumulate past the threshold (want >= %d consecutive failures)", want)
}

func TestRefreshIsHealthyLoop_WatchdogSuppressesWhenStarved(t *testing.T) {
	setWatchdogTiming(t, 60*time.Millisecond, 40*time.Millisecond, 3)
	srv := newHungServer(t, 500*time.Millisecond)
	fr := &fakeRestarter{}
	starved := &fakeVitals{v: vitalSigns{tcpOpen: true, cpuKnown: true, cpuDeltaTicks: 25}}

	cache := runWatchdogLoop(t, srv.URL, 40*time.Millisecond, fr, nil, starved)

	settleWatchdogToFailed(t, cache)
	assert.False(t, cache.Snapshot().Healthy, "probe failures must still mark the cache unhealthy")
	assert.Zero(t, fr.callCount(),
		"watchdog must NOT restart a process whose event loop is advancing (starved, not hung) — incident 2026-08-15")
}

func TestRefreshIsHealthyLoop_WatchdogFiresOnCorroboratedDeadListener(t *testing.T) {
	setWatchdogTiming(t, 60*time.Millisecond, 40*time.Millisecond, 3)
	srv := newHungServer(t, 500*time.Millisecond)
	fr := &fakeRestarter{}
	// The only lethal verdict: dial refused while the supervised pid is
	// alive (#892 / design 0050 D1).
	hung := &fakeVitals{v: vitalSigns{tcpRefused: true, cpuKnown: true, cpuDeltaTicks: 50}}

	cache := runWatchdogLoop(t, srv.URL, 40*time.Millisecond, fr, nil, hung)

	require.Eventually(t, func() bool { return fr.callCount() >= 1 },
		15*time.Second, 20*time.Millisecond,
		"corroborated dead-listener hang must fire (the fire moment is the first threshold crossing; a stalled runner only delays it)")
	// Latch exposure (review r1 on #1664): returning from the fire
	// Eventually ~20ms after fire #1 would read Equal(1) BEFORE the
	// next would-fire moment (~100ms away) — a broken once-per-episode
	// latch would pass. Settling to threshold+7 failures first exposes
	// ~8 more would-fire moments, restoring the regression pin the old
	// fixed-sleep shape carried implicitly.
	settleWatchdogToFailed(t, cache)
	assert.False(t, cache.Snapshot().Healthy)
	assert.Equal(t, 1, fr.callCount(),
		"corroborated dead-listener hang must fire exactly once (latch)")
}

func TestRefreshIsHealthyLoop_WatchdogSuppressesWhenFlat(t *testing.T) {
	setWatchdogTiming(t, 60*time.Millisecond, 40*time.Millisecond, 3)
	srv := newHungServer(t, 500*time.Millisecond)
	fr := &fakeRestarter{}
	// Listener accepts, CPU flat: a turn blocked on upstream I/O is ALIVE.
	// #892 ruling: never kill on flat CPU.
	flat := &fakeVitals{v: vitalSigns{tcpOpen: true, cpuKnown: true, cpuDeltaTicks: 0}}

	cache := runWatchdogLoop(t, srv.URL, 40*time.Millisecond, fr, nil, flat)

	settleWatchdogToFailed(t, cache)
	assert.False(t, cache.Snapshot().Healthy)
	assert.Zero(t, fr.callCount(),
		"flat CPU (blocked-IO turn) must never be killed — recovery is honest state + informed Stop")
}

func TestRefreshIsHealthyLoop_VitalsUnknownSuppresses(t *testing.T) {
	setWatchdogTiming(t, 60*time.Millisecond, 40*time.Millisecond, 3)
	srv := newHungServer(t, 500*time.Millisecond)
	fr := &fakeRestarter{}
	unknown := &fakeVitals{v: vitalSigns{}} // no evidence at all

	cache := runWatchdogLoop(t, srv.URL, 40*time.Millisecond, fr, nil, unknown)

	settleWatchdogToFailed(t, cache)
	assert.False(t, cache.Snapshot().Healthy)
	assert.Zero(t, fr.callCount(),
		"killing without evidence is banned (#892); probe degradation must surface via metric/log, not a restart")
}

func TestRefreshIsHealthyLoop_VitalsRespawnSuppresses(t *testing.T) {
	setWatchdogTiming(t, 60*time.Millisecond, 40*time.Millisecond, 3)
	srv := newHungServer(t, 500*time.Millisecond)
	fr := &fakeRestarter{}
	// Dial refused AND pid gone: crash recovery is mid-restart. A kill
	// here races the respawn (6-restarts-in-11-minutes incident shape).
	respawn := &fakeVitals{v: vitalSigns{tcpRefused: true, pidGone: true}}

	cache := runWatchdogLoop(t, srv.URL, 40*time.Millisecond, fr, nil, respawn)

	settleWatchdogToFailed(t, cache)
	assert.False(t, cache.Snapshot().Healthy)
	assert.Zero(t, fr.callCount(),
		"refused dial during respawn window must not race crash recovery's restart")
}

func TestRefreshIsHealthyLoop_MaxDeferForceSuppressedWhenStarved(t *testing.T) {
	setWatchdogTiming(t, 60*time.Millisecond, 40*time.Millisecond, 3)
	origMax := watchdogMaxDeferrals
	watchdogMaxDeferrals = 2
	t.Cleanup(func() { watchdogMaxDeferrals = origMax })

	srv := newHungServer(t, 500*time.Millisecond)
	fr := &fakeRestarter{}
	starved := &fakeVitals{v: vitalSigns{tcpOpen: true, cpuKnown: true, cpuDeltaTicks: 25}}

	cache := runWatchdogLoop(t, srv.URL, 40*time.Millisecond, fr, fakeBusy{}, starved)

	// With maxDefers=2, every failure tick past the second deferral is a
	// FORCE moment; settling to threshold+7 failures crosses it ~8
	// times. Old behavior: restart fires at the first force. New: the
	// starved verdict re-arms the deferral window every time.
	settleWatchdogToFailed(t, cache)
	assert.False(t, cache.Snapshot().Healthy)
	assert.Zero(t, fr.callCount(),
		"max-defer force must not kill busy sessions when vitals prove opencode is progressing — the force exists for stale busy state on a HUNG process")
}

func TestRefreshIsHealthyLoop_MaxDeferForceSuppressedWhenFlat(t *testing.T) {
	setWatchdogTiming(t, 60*time.Millisecond, 40*time.Millisecond, 3)
	origMax := watchdogMaxDeferrals
	watchdogMaxDeferrals = 2
	t.Cleanup(func() { watchdogMaxDeferrals = origMax })

	srv := newHungServer(t, 500*time.Millisecond)
	fr := &fakeRestarter{}
	flat := &fakeVitals{v: vitalSigns{tcpOpen: true, cpuKnown: true, cpuDeltaTicks: 0}}

	cache := runWatchdogLoop(t, srv.URL, 40*time.Millisecond, fr, fakeBusy{}, flat)

	// Same force-moment arithmetic as the starved variant: the flat
	// verdict re-arms the deferral window every time — a busy
	// blocked-IO turn must survive the force path.
	settleWatchdogToFailed(t, cache)
	assert.False(t, cache.Snapshot().Healthy)
	assert.Zero(t, fr.callCount(),
		"max-defer force must not kill busy sessions when the listener accepts — blocked-IO turns are alive (#892)")
}

func TestHealthWatchdog_ResetClearsSuppressionState(t *testing.T) {
	wd := &healthWatchdog{}
	wd.suppressedCount = 42
	wd.suppressLogged = true
	wd.reset()
	assert.Zero(t, wd.suppressedCount)
	assert.False(t, wd.suppressLogged)
}

// TestWatchdogRespawnBootWindow_NeverKills_RealSubprocess is the review
// round 1 regression on #898 Finding 1. A REAL subprocess (the fake
// opencode harness, pre-bind delay) presents exactly the misclassified
// state: pid alive, port not yet bound, health failures at threshold.
// The REAL gatherer and REAL watchdog loop must suppress (RESPAWN —
// booting), never kill. Pre-fix, refused+live-pid classified HUNG and
// fired. Supervisor lifecycle timing is deliberately out of scope here
// (covered by the D2 generation tests and the wiring smoke below) so
// the regression is deterministic.
func TestWatchdogRespawnBootWindow_NeverKills_RealSubprocess(t *testing.T) {
	withTestLogger(t)
	setWatchdogTiming(t, 60*time.Millisecond, 40*time.Millisecond, 2)

	// #1532 de-timing: the fire decisions are DRIVEN ticks and the
	// boot window is FAKE now — the 700ms-real-sleep version raced the
	// runner (2/2 timeouts under load). The subprocess and the hung
	// server stay REAL (the vitals gatherer is the subject); only the
	// clock that DECIDES is deterministic.
	mc := newManualClock(t)
	mc.install(t)

	// Health endpoint that hangs past the probe timeout: failures
	// accumulate exactly like a starved/crashed pod.
	srv := newHungServer(t, 500*time.Millisecond)

	// A real, alive child whose port will not bind during the test:
	// the fake opencode with a 60s pre-bind delay. The port is held
	// refused for the whole test, so no other process can take it.
	port := refusedTCPPort(t)
	cmd := exec.Command(os.Args[0], "-test.run=TestHelperProcess") //nolint:gosec // trusted test binary
	cmd.Env = []string{
		"GO_TEST_FAKE_OPENCODE=1",
		"FAKE_PORT=" + strconv.Itoa(port),
		"FAKE_BIND_DELAY_MS=60000",
	}
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	require.NoError(t, cmd.Start())
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	childPID := cmd.Process.Pid
	spawnedAt := time.Now()

	fr := &fakeRestarter{}
	// A literal gatherer with a 10ms sample window (the house pattern
	// at :134/:153): production's 3s window would make each driven
	// tick's would-fire gather cost 3s REAL — the de-timed ticks
	// must not re-acquire wall-clock through the vitals sample.
	vit := &procVitalsGatherer{
		addr:         fmt.Sprintf("127.0.0.1:%d", port),
		pidFn:        func() int { return childPID },
		childBootAt:  func() time.Time { return spawnedAt },
		dialTimeout:  vitalsDialTimeout,
		sampleWindow: 10 * time.Millisecond,
	}

	cache := runWatchdogLoop(t, srv.URL, 40*time.Millisecond, fr, idleSessions{}, vit)

	// Deterministic fire decisions: the fake now is FROZEN at spawn
	// (every would-fire moment lands INSIDE the boot grace — runner
	// speed cannot shrink the window). Ten ticks = ten probe failures;
	// the count first reaches the threshold of 2 at tick 2, leaving
	// NINE would-fire moments for the boot-grace suppression to hold.
	// The loop goroutine builds its ticker asynchronously — a tick
	// delivered BEFORE the ticker exists is lost. Sync on its creation.
	require.Eventually(t, func() bool { return mc.tickerCount() >= 1 },
		5*time.Second, 5*time.Millisecond, "the watchdog loop must build its tick source")
	mc.mu.Lock()
	mc.now = spawnedAt
	mc.mu.Unlock()
	for i := 0; i < 10; i++ {
		mc.tick()
	}

	// Sync on the observable: ten consecutive probe failures against
	// the hung server (the real probe latency is bounded by the 40ms
	// client timeout each — outcome-deterministic, wait-bounded). Keep
	// driving ticks while waiting: on a slow runner the immediate boot
	// probe can time out (40ms) before newHungServer's one healthy answer
	// is served, so that answer lands on a later tick and resets the
	// count — ten ticks then yield only nine failures. Every extra
	// would-fire moment still lands inside the frozen boot grace, so
	// more ticks only strengthen the never-kill assert below.
	require.Eventually(t, func() bool {
		if cache.Snapshot().ConsecutiveFailures >= 10 {
			return true
		}
		mc.tick()
		return false
	}, 30*time.Second, 20*time.Millisecond, "ten driven ticks must each record a failure")

	assert.False(t, cache.Snapshot().Healthy, "sanity: health genuinely failing")
	assert.Zero(t, fr.callCount(),
		"the watchdog must not kill a booting child — refused dial inside the boot grace is RESPAWN, not HUNG")

	// Direct evidence the real sample carries the booting state (not
	// merely an accidental suppress via another verdict) — BOTH window
	// arms deterministic via the fake now, no sleeps:
	v := vit.gather(context.Background())
	assert.True(t, v.tcpRefused)
	assert.False(t, v.pidGone)
	assert.True(t, v.booting, "the gatherer must mark the young live pid as booting (fake now inside the grace)")
	got, _ := v.classify()
	assert.Equal(t, verdictRespawn, got)

	// Past the grace: the same real sample classifies differently —
	// the window boundary is ARITHMETIC on the fake clock. step()
	// (not advance): the loop must NOT receive an eleventh fire
	// moment — this arm asserts through the DIRECT gather only.
	mc.step(vitalsBootGraceWindow + time.Second)
	v2 := vit.gather(context.Background())
	assert.False(t, v2.booting, "fake now past the grace flips the booting flag")
	got2, _ := v2.classify()
	assert.Equal(t, verdictHung, got2, "refused dial + live pid + past grace = the hung verdict the watchdog acts on")
}

// TestBuildVitalsGatherer_WiringSmoke verifies the production wiring
// shape: the gatherer targets the agent port form and uses the
// supervisor's pid + childStartedAt accessors (review round 1: the
// server.go wiring was untested).
func TestBuildVitalsGatherer_WiringSmoke(t *testing.T) {
	withTestLogger(t)
	port := freeTCPPort(t)
	p := newTestManagedProcess(t, port, 0)
	p.start()
	defer p.stop()
	requireFakeReachable(t, port, 2*time.Second)

	g := buildVitalsGatherer(p)
	require.NotNil(t, g)
	// The production addr is the fixed agent port, not the test fake's;
	// assert the shape rather than the value.
	assert.Equal(t, fmt.Sprintf("127.0.0.1:%d", agentd.AgentPort), g.addr)
	assert.NotNil(t, g.childBootAt, "production wiring must pass childStartedAt so the boot grace is armed")
	assert.NotZero(t, g.childBootAt(), "a started supervisor must report its child's boot time")
	assert.True(t, p.pid() > 0)
}

// TestRecordWatchdogSuppression_Metric and TestRecordMarkerWriteFailure_Metric:
// emission tests for the two counters this PR adds (review round 1:
// "currently only exercised incidentally through package-level metrics").
func TestRecordWatchdogSuppression_Metric(t *testing.T) {
	reg := prometheus.NewRegistry()
	vec := promauto.With(reg).NewCounterVec(prometheus.CounterOpts{
		Name: "workspace_watchdog_suppressions_total",
	}, []string{"workspace_id", "reason"})
	m := &opsMetrics{watchdogSuppressions: vec}

	m.RecordWatchdogSuppression("ws-a", "starved")
	m.RecordWatchdogSuppression("ws-a", "flat")
	m.RecordWatchdogSuppression("ws-a", "starved")
	m.RecordWatchdogSuppression("ws-a", "")
	m.RecordWatchdogSuppression("", "respawn")

	assert.Equal(t, 2.0, testutil.ToFloat64(vec.WithLabelValues("ws-a", "starved")))
	assert.Equal(t, 1.0, testutil.ToFloat64(vec.WithLabelValues("ws-a", "flat")))
	assert.Equal(t, 1.0, testutil.ToFloat64(vec.WithLabelValues("ws-a", "unknown")), "empty reason normalizes to unknown")
	assert.Equal(t, 1.0, testutil.ToFloat64(vec.WithLabelValues("unknown", "respawn")), "empty workspace normalizes to unknown")
}

func TestRecordMarkerWriteFailure_Metric(t *testing.T) {
	reg := prometheus.NewRegistry()
	vec := promauto.With(reg).NewCounterVec(prometheus.CounterOpts{
		Name: "workspace_restart_marker_write_failures_total",
	}, []string{"workspace_id", "reason"})
	m := &opsMetrics{markerWriteFailures: vec}

	m.RecordMarkerWriteFailure("ws-b", "health_watchdog")
	m.RecordMarkerWriteFailure("ws-b", "health_watchdog")
	m.RecordMarkerWriteFailure("", "")

	assert.Equal(t, 2.0, testutil.ToFloat64(vec.WithLabelValues("ws-b", "health_watchdog")))
	assert.Equal(t, 1.0, testutil.ToFloat64(vec.WithLabelValues("unknown", "unknown")))
}

// TestRefreshIsHealthyLoop_MaxDeferForceFiresOnCorroboratedDeadListener
// pins the force path's OTHER branch (review round 4 on #898, the last
// unpinned behavior): past max-defer with busy sessions, a corroborated
// HUNG verdict (refused dial, live past-boot pid) MUST fire. The force
// exists precisely for stale busy state on a dead-listener hang; the
// suppressing tests above prove it withholds for every other verdict,
// this proves it acts on the lethal one.
func TestRefreshIsHealthyLoop_MaxDeferForceFiresOnCorroboratedDeadListener(t *testing.T) {
	setWatchdogTiming(t, 60*time.Millisecond, 40*time.Millisecond, 2)
	origMax := watchdogMaxDeferrals
	watchdogMaxDeferrals = 1
	t.Cleanup(func() { watchdogMaxDeferrals = origMax })

	srv := newHungServer(t, 500*time.Millisecond)
	fr := &fakeRestarter{}
	hung := &fakeVitals{v: vitalSigns{tcpRefused: true, cpuKnown: true, cpuDeltaTicks: 50}}

	cache := runWatchdogLoop(t, srv.URL, 40*time.Millisecond, fr, fakeBusy{}, hung)

	// threshold=2 + maxDefers=1: the force moment is the first
	// threshold crossing plus one deferral — a fixed 1.5s budget raced
	// stalled runners (#1532 class); the fire is eventual, wait-bounded.
	require.Eventually(t, func() bool { return fr.callCount() >= 1 },
		15*time.Second, 20*time.Millisecond,
		"max-defer force with a corroborated dead-listener hang must fire despite busy sessions")
	// Same latch exposure as the non-defer fire test (review r1 on
	// #1664): settle past several more would-fire moments, then pin
	// exactly-one.
	settleWatchdogToFailed(t, cache)
	assert.False(t, cache.Snapshot().Healthy)
	assert.Equal(t, 1, fr.callCount(), "the force path must fire exactly once (latch)")
}
