// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
)

// fakeCredentialPuller pins the rev arithmetic of the credential_reload
// gate without a live mux (the credentialPuller seam).
type fakeCredentialPuller struct {
	res spawnEnvResponse
	err error
}

func (f *fakeCredentialPuller) pullBounded(_ context.Context) (spawnEnvResponse, string, error) {
	if f.err != nil {
		return spawnEnvResponse{}, "pull_failed", f.err
	}
	return f.res, "", nil
}

// seqCredentialPuller steps a fixed timeline of pull results (design
// 0075 §4.3/§5.6 adaptation): the gate's peek state — the anchor and
// the degrade latch — is the CORE's now, so a gate case's "seeded"
// state is established through real preSpawn passes over the timeline's
// earlier steps; the LAST step is sticky and is what the gate's own
// live peek pulls. This is the post-core construction for the
// field-seeded shapes the pins used before the adapter's duplicated
// state was deleted (servedEnvRevAnchor/degradedReason).
type seqCredentialPuller struct {
	mu    sync.Mutex
	steps []*fakeCredentialPuller
}

func (s *seqCredentialPuller) pullBounded(ctx context.Context) (spawnEnvResponse, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.steps[0]
	if len(s.steps) > 1 {
		s.steps = s.steps[1:]
	}
	return cur.pullBounded(ctx)
}

// newGateTestProcess builds a managedProcess whose child terminates
// promptly on SIGTERM (fast restarts) using the standard test helper.
func newGateTestProcess(t *testing.T) *managedProcess {
	t.Helper()
	port := freeTCPPort(t)
	p := &managedProcess{}
	p.cmdFactory = func() *exec.Cmd {
		//nolint:gosec // os.Args[0] is the trusted test binary path
		cmd := exec.Command(os.Args[0], "-test.run=TestHelperProcess")
		cmd.Env = []string{
			"GO_TEST_FAKE_OPENCODE=1",
			"FAKE_PORT=" + strconv.Itoa(port),
		}
		return cmd
	}
	p.healthCheckURL = ""
	p.start()
	t.Cleanup(p.stop)
	requireFakeReachable(t, port, 2*time.Second)
	return p
}

// TestCredentialReloadGate_SuppressesSameRev pins the storm-kill case:
// a credential_reload request arriving when the mux is serving exactly
// the revision the current child spawned with is answered WITHOUT
// touching the child. Regression for the 2026-10-01 incident (6
// same-rev pushes → 6 restarts in 11s → in-flight turn killed →
// opencode wedged aborting every turn until a manual pod bounce).
func TestCredentialReloadGate_SuppressesSameRev(t *testing.T) {
	withTestLogger(t)
	p := newGateTestProcess(t)
	puller := &fakeCredentialPuller{res: spawnEnvResponse{
		Env: map[string]string{"K": "V"},
		Rev: "12:abc:deadbeef",
	}}
	a := &managedProcAdapter{p: p, puller: puller, pullCtx: context.Background()}
	// (design 0075 §4.3 adaptation, intent-preserving) "the child spawned
	// with seq 12, hash abc" is established by a real preSpawn pass — the
	// core's anchor over the fake's served rev "12:abc:deadbeef" — where
	// the pre-core pin seeded a.servedEnvRevAnchor directly (the field is
	// deleted with the adapter's duplicated state).
	a.preSpawn()

	_, _, before, _ := a.State()
	suppressedBefore := testutil.ToFloat64(restartsSuppressedFor(t, "credential_reload"))

	restarted, inProgress := a.Restart("credential_reload", 1)

	require.False(t, restarted, "same-rev credential_reload must be suppressed")
	require.False(t, inProgress)
	_, _, after, _ := a.State()
	require.Equal(t, before, after, "the child must not have been restarted")
	require.Greater(t, testutil.ToFloat64(restartsSuppressedFor(t, "credential_reload")), suppressedBefore,
		"the suppression must be counted — it is the observable half of the gate")
}

// restartsSuppressedFor fetches the supervisor-side suppressed counter
// with the test's workspace-id label (RecordRestartSuppressed falls back
// to "unknown" when the env is unset, matching RecordRestart).
func restartsSuppressedFor(t *testing.T, reason string) prometheus.Counter {
	t.Helper()
	return pkgOpsMetrics.restartSuppressedCounter(metricWorkspaceID(), reason)
}

// TestSocketRestart_SuppressionRoundTrip drives the storm scenario
// end-to-end at the SOCKET seam: a real controlSocketServer over a real
// adapter + child, whose puller serves the spawned rev — the socket's
// restart response must report {restarted:false, in_progress:false} and
// the child must survive. This is the contract socketReloadProc's
// outcome-truthful recording (spawn_env_consumer.go) keys off.
func TestSocketRestart_SuppressionRoundTrip(t *testing.T) {
	withTestLogger(t)
	p := newGateTestProcess(t)
	puller := &fakeCredentialPuller{res: spawnEnvResponse{Rev: "12:abc:deadbeef"}}
	a := &managedProcAdapter{p: p, puller: puller, pullCtx: context.Background()}
	// (design 0075 §4.3 adaptation, intent-preserving) same as the gate
	// pin above: the anchor is established by a real preSpawn pass over
	// the fake's served rev, not a seeded field.
	a.preSpawn()

	addr := "127.0.0.1:" + strconv.Itoa(freeTCPPort(t))
	srv, err := newSupervisorControlServer(addr, a, nil)
	require.NoError(t, err)
	go srv.serve()
	defer srv.close()

	cc := newControlClient(addr)
	_, _, pidBefore, _ := a.State()

	res, err := cc.Restart(context.Background(), "credential_reload", 1)
	require.NoError(t, err)
	require.NotNil(t, res)
	require.False(t, res.Restarted, "the gate must answer through the socket")
	require.False(t, res.InProgress)

	_, _, pidAfter, _ := a.State()
	require.Equal(t, pidBefore, pidAfter, "the child pid must be untouched")
}

// TestRecordSocketReloadOutcome pins the sidecar-side outcome recording
// — the registry the PodMonitor actually scrapes (the supervisor serves
// no HTTP; its own counters are unreachable).
func TestRecordSocketReloadOutcome(t *testing.T) {
	t.Run("restarted counts a restart", func(t *testing.T) {
		before := testutil.ToFloat64(restartsTotalFor(t, "credential_reload"))
		recordSocketReloadOutcome(&controlRestartResult{Restarted: true}, nil)
		require.Greater(t, testutil.ToFloat64(restartsTotalFor(t, "credential_reload")), before)
	})
	t.Run("suppressed counts a suppression", func(t *testing.T) {
		before := testutil.ToFloat64(restartsSuppressedFor(t, "credential_reload"))
		recordSocketReloadOutcome(&controlRestartResult{}, nil)
		require.Greater(t, testutil.ToFloat64(restartsSuppressedFor(t, "credential_reload")), before)
	})
	t.Run("in-progress counts nothing", func(t *testing.T) {
		r := restartsTotalFor(t, "credential_reload")
		s := restartsSuppressedFor(t, "credential_reload")
		beforeR, beforeS := testutil.ToFloat64(r), testutil.ToFloat64(s)
		recordSocketReloadOutcome(&controlRestartResult{InProgress: true}, nil)
		require.Equal(t, beforeR, testutil.ToFloat64(r))
		require.Equal(t, beforeS, testutil.ToFloat64(s))
	})
	t.Run("transport error counts nothing", func(t *testing.T) {
		r := restartsTotalFor(t, "credential_reload")
		before := testutil.ToFloat64(r)
		recordSocketReloadOutcome(nil, errors.New("socket down"))
		require.Equal(t, before, testutil.ToFloat64(r))
	})
}

// TestSocketReload_SlowRestartStillCounted pins review-r2 finding 1:
// a REAL restart whose grace window exceeds the control client's 2s
// default deadline must still be counted. The supervisor answers
// `restart` synchronously after the full SIGTERM→grace window — the
// client must arm a deadline covering that window (restartCallBudget),
// or a slow restart returns a deadline error and the outcome vanishes
// from the scraped metrics (and this is the wiring pin for the
// recorder: deleting recordSocketReloadOutcome fails this test).
func TestSocketReload_SlowRestartStillCounted(t *testing.T) {
	withTestLogger(t)
	// Child IGNORES SIGTERM: a grace-4 restart round trip takes ~4s —
	// comfortably past the 2s default the fix replaces.
	port := freeTCPPort(t)
	p := &managedProcess{}
	p.cmdFactory = func() *exec.Cmd {
		//nolint:gosec // os.Args[0] is the trusted test binary path
		cmd := exec.Command(os.Args[0], "-test.run=TestHelperProcess")
		cmd.Env = []string{
			"GO_TEST_FAKE_OPENCODE=1",
			"FAKE_PORT=" + strconv.Itoa(port),
			"IGNORE_SIGTERM=1",
		}
		return cmd
	}
	p.healthCheckURL = ""
	p.start()
	t.Cleanup(p.stop)
	requireFakeReachable(t, port, 2*time.Second)

	// New rev vs anchor → the gate fails open and the restart fires.
	// (design 0075 §4.3 adaptation, intent-preserving) The "spawned at
	// 12:abc" state is established by a real preSpawn pass (the core's
	// anchor), and the timeline's sticky step then serves the NEW rev to
	// the gate's own live pull — the exact production shape the seeded
	// anchor + mismatched-puller pair modeled before the duplicated
	// state was deleted.
	puller := &seqCredentialPuller{steps: []*fakeCredentialPuller{
		{res: spawnEnvResponse{Rev: "12:abc:deadbeef"}}, // preSpawn: anchor 12:abc
		{res: spawnEnvResponse{Rev: "99:zzz:hash"}},     // the gate's pull: the new rev
	}}
	a := &managedProcAdapter{p: p, puller: puller, pullCtx: context.Background()}
	a.preSpawn()

	addr := "127.0.0.1:" + strconv.Itoa(freeTCPPort(t))
	srv, err := newSupervisorControlServer(addr, a, nil)
	require.NoError(t, err)
	go srv.serve()
	defer srv.close()

	cc := newControlClient(addr) // production wiring: 2s DEFAULT timeout
	proc := newSocketReloadProc(cc)
	before := testutil.ToFloat64(restartsTotalFor(t, "credential_reload"))

	proc.restart()

	require.Greater(t, testutil.ToFloat64(restartsTotalFor(t, "credential_reload")), before,
		"a slow (>2s) real restart must still be counted — the restart call's deadline must cover the grace window")
}

// TestShouldPreRecordRestartMetric pins the secrets.go wiring: ONLY the
// socket topology skips the request-time restart count (its outcome is
// recorded from the socket response instead — removing the skip
// double-counts every real restart).
func TestShouldPreRecordRestartMetric(t *testing.T) {
	require.False(t, shouldPreRecordRestartMetric(newSocketReloadProc(&controlClient{})),
		"the socket topology records outcomes from the socket response, not at request time")
	require.True(t, shouldPreRecordRestartMetric(&fakeRestartableProc{}),
		"every other topology keeps the request-time count")
}

type fakeRestartableProc struct{}

func (fakeRestartableProc) restart() {}

// restartsTotalFor fetches the restart counter with the test's label.
func restartsTotalFor(t *testing.T, reason string) prometheus.Counter {
	t.Helper()
	return pkgOpsMetrics.restartCounter(metricWorkspaceID(), reason)
}

// metricWorkspaceID mirrors the Record* methods' empty→unknown
// normalization so test reads and production writes share a label.
func metricWorkspaceID() string {
	if id := workspaceIDFromEnv(); id != "" {
		return id
	}
	return "unknown"
}

// TestCredentialReloadGate_FailsOpen pins every doubtful case: a NEW
// served rev, a pull error, a degrade latch, and an unanchorable rev
// all proceed to a real restart — the gate only ever suppresses the
// provably-redundant case.
func TestCredentialReloadGate_FailsOpen(t *testing.T) {
	withTestLogger(t)

	// (design 0075 §4.3 adaptation, intent-preserving) The gate's peek
	// state — anchor + degrade — is the CORE's now: each doubtful shape's
	// "seeded" state is established through real preSpawn passes over the
	// timeline's earlier steps (prePulls), and the sticky last step is
	// what the gate's own live pull sees. The five doubtful shapes and
	// the assertion are unchanged from the field-seeded matrix.
	cases := []struct {
		name     string
		steps    []*fakeCredentialPuller
		prePulls int
	}{
		{"new served rev restarts", []*fakeCredentialPuller{
			{res: spawnEnvResponse{Rev: "12:abc:deadbeef"}}, // preSpawn: anchor 12:abc
			{res: spawnEnvResponse{Rev: "13:abc:ffff"}},     // the gate: the new rev
		}, 1},
		{"pull error restarts", []*fakeCredentialPuller{
			{err: errors.New("mux down")},
		}, 0},
		{"degraded spawn restarts", []*fakeCredentialPuller{
			{res: spawnEnvResponse{Rev: "12:abc:deadbeef"}}, // preSpawn 1: anchor 12:abc
			{err: errors.New("mux down")},                   // preSpawn 2: degrade latched, anchor kept
			{res: spawnEnvResponse{Rev: "12:abc:deadbeef"}}, // the gate: clean pull, anchor MATCHES — only the degrade trips it
		}, 2},
		{"unanchorable rev restarts", []*fakeCredentialPuller{
			{res: spawnEnvResponse{Rev: "bare-content-hash"}},
		}, 0},
		{"no anchor yet restarts", []*fakeCredentialPuller{
			{res: spawnEnvResponse{Rev: "12:abc:deadbeef"}},
		}, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newGateTestProcess(t)
			a := &managedProcAdapter{p: p, puller: &seqCredentialPuller{steps: tc.steps}, pullCtx: context.Background()}
			for i := 0; i < tc.prePulls; i++ {
				a.preSpawn()
			}

			restarted, _ := a.Restart("credential_reload", 1)
			require.True(t, restarted, "doubtful cases must fail open and restart")
		})
	}
}

// TestCredentialReloadGate_OtherReasonsUngated pins that only
// credential_reload is gated: manual and health_watchdog restarts fire
// unconditionally even when the rev matches.
func TestCredentialReloadGate_OtherReasonsUngated(t *testing.T) {
	withTestLogger(t)
	p := newGateTestProcess(t)
	puller := &fakeCredentialPuller{res: spawnEnvResponse{Rev: "12:abc:deadbeef"}}
	a := &managedProcAdapter{p: p, puller: puller, pullCtx: context.Background()}
	// (design 0075 §4.3 adaptation, intent-preserving) The matching
	// anchor is established by a real preSpawn pass — the rev matches,
	// and manual restarts still fire (only credential_reload is gated).
	a.preSpawn()

	restarted, _ := a.Restart("manual", 1)
	require.True(t, restarted, "non-credential reasons must never be gated")
}

// TestCredentialReloadGate_NilPullerRestarts pins the nil-seam case
// (adapters constructed without a puller, e.g. rev_anchor tests): the
// gate is inert and the restart proceeds — today's behavior.
func TestCredentialReloadGate_NilPullerRestarts(t *testing.T) {
	withTestLogger(t)
	p := newGateTestProcess(t)
	a := &managedProcAdapter{p: p}

	restarted, _ := a.Restart("credential_reload", 1)
	require.True(t, restarted)
}

// compile-time seam assertion: the production puller satisfies the gate.
var _ credentialPuller = (*spawnEnvPuller)(nil)
