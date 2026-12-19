// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// pi_fleet_release_test.go — the release-on-archive wiring's pins
// (tsk-heavy-igloo-speeds, the idle-child attach leak).
//
// Charter pin #2 (born-red): "an archived session's SSE subscription
// holds NO child (subscribe → archive → child released; the stream
// stays open for reads — #1627)". Driven against the REAL production
// wiring: the platform's archived-set endpoint (a fake), the sidecar's
// hook (installPiArchivedRelease over the REAL loopback transport),
// the bridge's #2265 M1 release endpoint, and the REAL per-session
// policy — an end-to-end pod-side leg.
//
// Charter pin #3 (born-red): "restart + reconnect storm: archived and
// never-prompted sessions do NOT re-attach (the events endpoint's
// default attach honors the state, or the release wins the race)".
// The release wins the race: a fresh supervisor over a persisted
// session dir, a storm of default-attach SSE subscribes (the frontend
// reconnect shape), the archived-set pass + the idle reap drain the
// archived and never-prompted children while the active set survives
// and every stream stays open.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/agentd/delivery"
)

// fleetPlatformFake answers the platform's pod-identity archived-set
// endpoint (/internal/v1/session-archived) with a mutable set.
type fleetPlatformFake struct {
	mu       sync.Mutex
	archived []string
	srv      *httptest.Server
}

func newFleetPlatformFake(t *testing.T) *fleetPlatformFake {
	t.Helper()
	f := &fleetPlatformFake{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/internal/v1/session-archived", r.URL.Path)
		f.mu.Lock()
		ids := make([]string, len(f.archived))
		copy(ids, f.archived)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"archived":[` + quoteJSONList(ids) + `]}`))
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fleetPlatformFake) set(ids ...string) {
	f.mu.Lock()
	f.archived = ids
	f.mu.Unlock()
}

func quoteJSONList(ids []string) string {
	if len(ids) == 0 {
		return ""
	}
	quoted := make([]string, len(ids))
	for i, id := range ids {
		b, _ := json.Marshal(id)
		quoted[i] = string(b)
	}
	return strings.Join(quoted, ",")
}

// fleetReleaseFixture is the pod-side leg: a REAL supervisor + policy
// + bridge behind Basic auth on an httptest server, the sidecar's
// agent-addr pointed at it (the REAL loopback transport reaches the
// REAL bridge), the platform fake wired through the production env
// seam, and the release hook installed exactly as sidecar_mode.go's
// pi branch installs it.
type fleetReleaseFixture struct {
	sup      *piSupervisor
	policy   *processPerSessionPolicy
	agg      *piStateAggregator
	bridge   *piBridge
	handler  http.Handler
	srv      *httptest.Server
	platform *fleetPlatformFake
	dir      string
}

func newFleetReleaseFixture(t *testing.T, reap reapConfig) *fleetReleaseFixture {
	t.Helper()
	withTestLogger(t)
	fixture := t.TempDir()
	cfg := piFakeBaseConfig(t, fixture)
	cfg.SessionDir = filepath.Join(fixture, "persist")
	piFakeWriteFile(filepath.Join(fixture, "script"), "_default.script",
		`{"type":"agent_start"}`+"\n"+
			`{"type":"agent_settled"}`+"\n")
	agg := newPiStateAggregator()
	policy := newProcessPerSessionPolicy(cfg, zap.NewNop(), agg)
	policy.reap = reap
	sup := &piSupervisor{
		log:       zap.NewNop(),
		policy:    policy,
		agg:       agg,
		cfg:       cfg,
		pollEvery: time.Hour,
		childCap:  reap.childCap,
	}
	bridge := newPiBridge(sup, "test-bridge-pw")
	handler := bridge.handler()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	// The sidecar's agent-addr seam → the REAL bridge (the loopback
	// transport's target; restored after the test).
	orig := agentAddrAtomic.Load()
	t.Cleanup(func() { agentAddrAtomic.Store(orig) })
	agentAddrAtomic.Store(srv.URL)

	// The platform seam: the pod-identity env + the archived-set cache
	// reset (setupMetadataEnv's discipline).
	platform := newFleetPlatformFake(t)
	setupMetadataEnv(t, platform.srv)

	// The production wiring, verbatim the shape sidecar_mode.go's pi
	// branch installs: the hook over the seam's loopback transport.
	seam := &piAuthoritySeam{
		transport: pi.NewLoopbackTransport(srv.URL, "test-bridge-pw"),
		log:       zap.NewNop(),
	}
	setArchivedReleaseHook(installPiArchivedRelease(seam))
	t.Cleanup(func() { setArchivedReleaseHook(nil) })

	return &fleetReleaseFixture{
		sup:      sup,
		policy:   policy,
		agg:      agg,
		bridge:   bridge,
		handler:  handler,
		srv:      srv,
		platform: platform,
		dir:      cfg.SessionDir,
	}
}

// bridgeRequest issues one authenticated request against the bridge.
func (f *fleetReleaseFixture) bridgeRequest(t *testing.T, method, path string, body string) *httptest.ResponseRecorder {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rd)
	req.SetBasicAuth(agentd.AuthUsername, "test-bridge-pw")
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	return rec
}

// createSession spawns the child via the bridge's create endpoint (the
// API-side transport's CreateSession shape).
func (f *fleetReleaseFixture) createSession(t *testing.T, sid string) {
	t.Helper()
	rec := f.bridgeRequest(t, http.MethodPost, "/v1/pi/sessions/"+sid, "{}")
	require.Equal(t, http.StatusCreated, rec.Code, "session create must spawn the child")
}

// promptSession drives one prompt through the bridge's rpc endpoint —
// the fake writes the transcript (persist) and settles.
func (f *fleetReleaseFixture) promptSession(t *testing.T, sid string) {
	t.Helper()
	rec := f.bridgeRequest(t, http.MethodPost, "/v1/pi/sessions/"+sid+"/rpc", `{"type":"prompt","text":"fleet turn"}`)
	require.Equal(t, http.StatusOK, rec.Code, "the prompt must ride the rpc endpoint")
}

// sseStream is one held-open SSE subscription (the frontend's
// per-session event stream over the API transport): the subscribe line
// is consumed, the body stays open for later reads.
type sseStream struct {
	resp *http.Response
	rd   *bufio.Reader
	// lines ferries every subsequent line read (the data-event
	// assertion's channel).
	lines chan string
}

// subscribeEvents opens GET /v1/pi/sessions/{id}/events with the
// DEFAULT attach (the leak driver: the endpoint attaches unless
// ?attach=0 — the charter's measured behavior).
func (f *fleetReleaseFixture) subscribeEvents(t *testing.T, ctx context.Context, sid string) *sseStream {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.srv.URL+"/v1/pi/sessions/"+sid+"/events", nil)
	require.NoError(t, err)
	req.SetBasicAuth(agentd.AuthUsername, "test-bridge-pw")
	req.Header.Set("Accept", "text/event-stream")
	resp, err := http.DefaultClient.Do(req) //nolint:bodyclose // closed by the stream's cleanup
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, "the SSE subscribe must answer 200")
	s := &sseStream{resp: resp, rd: bufio.NewReader(resp.Body), lines: make(chan string, 64)}
	// The subscribe comment line proves the stream is live.
	line, err := s.rd.ReadString('\n')
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(line, ":"), "the first SSE frame is the subscribe comment, got %q", line)
	t.Cleanup(func() { _ = resp.Body.Close() })
	// The background reader keeps the stream drained (and ferries data
	// lines to the channel the pins assert on).
	go func() {
		for {
			line, err := s.rd.ReadString('\n')
			if err != nil {
				close(s.lines)
				return
			}
			if strings.HasPrefix(line, "data: ") {
				select {
				case s.lines <- strings.TrimSuffix(line, "\n"):
				default:
				}
			}
		}
	}()
	return s
}

// postReleaseProbe is the stream-delivery pin's probe record: a REAL
// event type (the title fold) whose raw line the prompt's script NEVER
// emits. Awaiting a DISTINCT record is what makes the pin sharp: the
// prompt's own scripted stdout records (agent_start, then the
// byte-identical agent_settled) can still be in flight through the
// child's stdout readLoop when the probe is published — under a
// coverage-instrumented, CPU-starved runner (the release lane's shape)
// those frames land on the held stream AHEAD of the probe. Awaiting
// the probe itself, not "a frame", pins the post-release fan-out.
const postReleaseProbe = `{"type":"session_info_changed","name":"post-release probe"}`

// awaitFrame asserts the stream DELIVERS the expected data frame within
// the bound — the pin's END state, not the identity of whichever frame
// lands first. The held stream legitimately carries EVERY hub event for
// the session, including the prompt's scripted records still in flight
// (the fake emits the RPC response envelope BEFORE the script lines, so
// the readLoop unblocks the RPC long before it reads the lines that
// follow — the v0.44.43 coverage-lane flake: the first queued frame was
// the lagging agent_start). In-flight frames are consumed on the way;
// what must hold is that the expected frame ARRIVES on the open stream.
func (s *sseStream) awaitFrame(t *testing.T, want string, within time.Duration, msg string) {
	t.Helper()
	deadline := time.Now().Add(within)
	var seen []string
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			t.Fatalf("%s: no %q frame within %v (frames seen: %v)", msg, want, within, seen)
		}
		select {
		case line, ok := <-s.lines:
			require.True(t, ok, "%s: the stream must stay open", msg)
			if line == want {
				return
			}
			seen = append(seen, line)
		case <-time.After(remaining):
			t.Fatalf("%s: no %q frame within %v (frames seen: %v)", msg, want, within, seen)
		}
	}
}

// writeTranscript seeds one persisted session file (the pre-restart
// population's truth); staleFor backdates mtime when non-zero.
func (f *fleetReleaseFixture) writeTranscript(t *testing.T, sid string, staleFor time.Duration) {
	t.Helper()
	require.NoError(t, os.MkdirAll(f.dir, 0o755))
	path := filepath.Join(f.dir, "20261211T040000_"+sid+".jsonl")
	require.NoError(t, os.WriteFile(path, []byte(`{"type":"message","role":"user"}`+"\n"), 0o644)) //nolint:gosec // test fixture
	if staleFor > 0 {
		stale := time.Now().Add(-staleFor)
		require.NoError(t, os.Chtimes(path, stale, stale))
	}
}

// fleetStatus reads the bridge's /v1/pi/status (the observability
// surface — the live child count vs cap).
func (f *fleetReleaseFixture) fleetStatus(t *testing.T) (live, cap int) {
	t.Helper()
	rec := f.bridgeRequest(t, http.MethodGet, "/v1/pi/status", "")
	require.Equal(t, http.StatusOK, rec.Code)
	var status struct {
		ChildrenLive int `json:"childrenLive"`
		ChildCap     int `json:"childCap"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &status))
	return status.ChildrenLive, status.ChildCap
}

// TestArchivedSessionSSESubscriptionHoldsNoChild — the charter's pin
// #2: subscribe (default attach) → archive (the platform marker, the
// flag's arrival at the pod) → the child is released while the stream
// stays open and the transcript stays readable (#1627: archive is
// read-only, never destructive).
func TestArchivedSessionSSESubscriptionHoldsNoChild(t *testing.T) {
	f := newFleetReleaseFixture(t, reapConfig{}) // reap UNARMED: the release-on-archive leg alone must hold this pin
	const sid = "fleet_archived1"

	f.createSession(t, sid)
	f.promptSession(t, sid) // the session was used: the transcript exists
	// The fixture sanity check AWAITS the child's visibility: the prompt's
	// attach completes before the response, but the status surface's
	// liveness fold crosses the goroutine boundary — under a slow,
	// coverage-instrumented runner the snapshot can lag the prompt's
	// return (the observed coverage-lane flake class, #2290's sibling).
	require.Eventually(t, func() bool {
		live, _ := f.fleetStatus(t)
		return live == 1
	}, 5*time.Second, 10*time.Millisecond, "fixture sanity: the session holds a live child")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream := f.subscribeEvents(t, ctx, sid) // the DEFAULT attach — the leak driver's shape
	require.Equal(t, 1, f.policy.childCount(), "the subscribe keeps the child attached (the leak's before-state)")

	// ARCHIVE: the platform marker lands; the wiring's pass (the loop's
	// one tick — releaseArchivedSetOnce) fetches the set and releases.
	f.platform.set(sid)
	require.Equal(t, 1, releaseArchivedSetOnce(ctx, zap.NewNop()), "the archived-set pass hands the id to the hook")

	// The release's outcome is AWAITED, not assumed: the hook's chain is
	// synchronous in the fast path, but every layer (the loopback
	// transport's POST, the bridge handler, the policy's map delete, the
	// status fold) is a boundary a slow runner can lag — the charter pin
	// is the END state, not a racing instant (the #2290 flake class).
	require.Eventually(t, func() bool {
		return f.policy.childCount() == 0
	}, 5*time.Second, 10*time.Millisecond, "the archived session's subscription holds NO child (the charter's pin)")
	require.Eventually(t, func() bool {
		live, _ := f.fleetStatus(t)
		return live == 0
	}, 5*time.Second, 10*time.Millisecond, "the bridge status reports the released fleet")

	// The stream stays OPEN for reads: an event published through the
	// aggregator's tap fans out to the held subscription with no child
	// alive (the hub needs no child — #1627). The delivery is AWAITED,
	// and through a DISTINCT probe record: the prompt's scripted
	// agent_start/agent_settled ride the same tap behind the RPC's
	// response envelope (the readLoop's lag — the residual unawaited
	// outcome #2293 missed, the v0.44.43 coverage-lane flake), so they
	// can be queued on the held stream AHEAD of this probe. The pin is
	// the END state: the post-release probe is DELIVERED.
	f.agg.ApplyEvent(sid, &piRecord{Type: "session_info_changed"}, []byte(postReleaseProbe), time.Now())
	stream.awaitFrame(t, "data: "+postReleaseProbe, 5*time.Second,
		"the stream delivers with no child — open for reads, the #1627 contract")

	// The transcript survives every path: the file endpoint answers.
	// Its existence is AWAITED first: the fake writes the transcript
	// AFTER emitting the RPC response envelope, so the prompt's return
	// does not imply the persist landed — the same child-boundary lag
	// class the stream frames above pin (the eventual-lane hardening).
	require.Eventually(t, func() bool {
		_, ok := transcriptName(f.dir, sid)
		return ok
	}, 5*time.Second, 10*time.Millisecond, "the prompt's transcript persist lands (the file outcome crosses the child boundary)")
	require.FileExists(t, filepath.Join(f.dir, transcriptOf(t, f.dir, sid)), "the transcript survives the release (never destructive)")
	rec := f.bridgeRequest(t, http.MethodGet, "/v1/pi/sessions/"+sid+"/file", "")
	require.Equal(t, http.StatusOK, rec.Code, "the raw transcript read works with no child")

	// The #2165 no-attach pump surface is untouched: the sidecar's own
	// pump (events?attach=0) never held a child.
	require.Equal(t, 0, f.policy.childCount())
}

// transcriptOf finds the session's persisted file name in the dir.
func transcriptOf(t *testing.T, dir, sid string) string {
	t.Helper()
	if name, ok := transcriptName(dir, sid); ok {
		return name
	}
	t.Fatalf("no transcript for %s under %s", sid, dir)
	return ""
}

// transcriptName is transcriptOf's non-fatal shape (the existence
// await's condition: a ReadDir failure or a persist still in flight is
// just "not yet", never a test abort from inside the polling func).
func transcriptName(dir, sid string) (string, bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", false
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), sid) && strings.HasSuffix(e.Name(), ".jsonl") {
			return e.Name(), true
		}
	}
	return "", false
}

// TestReconnectStormDoesNotReattachArchivedAndNeverPrompted — the
// charter's pin #3: pod restart (a fresh supervisor over the persisted
// session dir) + the frontend reconnect storm (a burst of
// default-attach SSE subscribes over every session row) — the archived
// and never-prompted children do NOT stay attached: the release wins
// the race (the archived-set pass + the never-prompted grace), the
// active set survives, and every stream stays open.
func TestReconnectStormDoesNotReattachArchivedAndNeverPrompted(t *testing.T) {
	// The sweep arms with the tiny TTLs (grace 300ms, idle 3s): the
	// storm's never-prompted fleet drains within the grace while the
	// active transcripts (re-prompted mid-storm) stay inside the idle
	// TTL — the same relationship the 15m/5m production defaults hold.
	// The idle margin must absorb the archived-set pass's BLOCKING
	// releases (the graceful ladder, two teardowns) PLUS the 450ms
	// drain window between the prompts and the reap — under -race the
	// teardowns alone can exceed the old 800ms margin (the pre-fix
	// head's 5/5-red -race family, folded with the #2284 review round).
	f := newFleetReleaseFixture(t, reapConfig{
		idleTTL:          3 * time.Second,
		neverPromptedTTL: 300 * time.Millisecond,
		childCap:         16,
	})

	const active1 = "fleet_active1"
	const active2 = "fleet_active2"
	const archivedFresh = "fleet_arch_fresh"
	const archivedStale = "fleet_arch_stale"
	const never1 = "fleet_never1"
	const never2 = "fleet_never2"

	// The pre-restart population on the PVC: the active and archived
	// sessions have transcripts (the archived-stale one quiet for an
	// hour); the never-prompted rows have none (spawned-but-never-
	// prompted — the incident's 47-of-53 shape).
	f.writeTranscript(t, active1, 0)
	f.writeTranscript(t, active2, 0)
	f.writeTranscript(t, archivedFresh, 0)
	f.writeTranscript(t, archivedStale, time.Hour)
	f.platform.set(archivedFresh, archivedStale)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// THE STORM: the frontend reconnect opens one default-attach SSE
	// stream per session row — six children spawn in the burst.
	streams := map[string]*sseStream{}
	for _, sid := range []string{active1, active2, archivedFresh, archivedStale, never1, never2} {
		streams[sid] = f.subscribeEvents(t, ctx, sid)
	}
	require.Equal(t, 6, f.policy.childCount(), "the storm attaches the whole sidebar (the leak's before-state)")

	// The active sessions take turns during the storm (transcripts
	// re-written NOW — the messages-within-the-hour shape).
	f.promptSession(t, active1)
	f.promptSession(t, active2)

	// The release wins the race: the archived-set pass releases the
	// archived children (marker set platform-side before the pod ever
	// saw the storm)...
	require.Equal(t, 2, releaseArchivedSetOnce(ctx, zap.NewNop()))
	// ...the never-prompted grace drains the rest as the clock passes.
	time.Sleep(450 * time.Millisecond)
	require.Equal(t, 2, f.policy.ReapIdle(time.Now()), "the never-prompted children drain past the grace")

	// The steady state: ONLY the active set.
	require.Equal(t, 2, f.policy.childCount(), "archived and never-prompted sessions do NOT stay re-attached (the charter's pin)")
	live, cap := f.fleetStatus(t)
	require.Equal(t, 2, live)
	require.Equal(t, 16, cap)

	// The survivors are the ACTIVE sessions (not merely any two).
	ids := f.policy.childIDs()
	require.ElementsMatch(t, []string{active1, active2}, ids)

	// Every storm stream stays open (reads survive; the hub needs no
	// child) — one probe through the tap for each released class. The
	// probes await their DISTINCT record: the storm's active sessions
	// were prompted mid-storm, so their scripted records ride the same
	// readLoop lag — the awaitFrame shape keeps this pin immune to the
	// same class if a probed session is ever prompted too.
	for _, sid := range []string{archivedFresh, never1} {
		f.agg.ApplyEvent(sid, &piRecord{Type: "session_info_changed"}, []byte(postReleaseProbe), time.Now())
		streams[sid].awaitFrame(t, "data: "+postReleaseProbe, 5*time.Second,
			fmt.Sprintf("the %s storm stream stays open for reads after the release (#1627)", sid))
	}

	// Nothing was deleted: all four transcripts survive the storm.
	for _, sid := range []string{active1, active2, archivedFresh, archivedStale} {
		require.FileExists(t, filepath.Join(f.dir, transcriptOf(t, f.dir, sid)), "transcripts survive the storm (never destructive)")
	}
}

// TestArchivedReleaseLoop_TicksAndReleases — the loop wiring pin: with
// the hook installed and a tiny interval, the loop (the boot wiring
// runArchivedReleaseLoop starts) converges the fleet without any
// external tick.
func TestArchivedReleaseLoop_TicksAndReleases(t *testing.T) {
	t.Setenv(envPiArchivedReleaseSeconds, "0.05")
	f := newFleetReleaseFixture(t, reapConfig{})
	const sid = "fleet_loop1"
	f.createSession(t, sid)
	f.platform.set(sid)
	require.Equal(t, 1, f.policy.childCount())

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	loopDone := make(chan struct{})
	go func() {
		defer close(loopDone)
		runArchivedReleaseLoop(ctx, zap.NewNop())
	}()

	deadline := time.Now().Add(5 * time.Second)
	for f.policy.childCount() != 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	require.Equal(t, 0, f.policy.childCount(), "the loop's tick releases the archived child without any external driver")

	// Join the loop before the test ends: an unjoined goroutine can sit
	// inside releaseArchivedSetOnce (reading the package hook) past
	// this test's lifetime, racing the NEXT test's
	// setArchivedReleaseHook write — the -race cross-test finding on
	// the round-1 head, folded with the #2284 reap mid-pass fix.
	cancel()
	select {
	case <-loopDone:
	case <-time.After(5 * time.Second):
		t.Fatal("the release loop did not exit on ctx end")
	}
}

// TestArchivedReleaseHookNil_Inert — no hook installed (the opencode
// arm): the loop and the pass are inert, and a nil seam is a no-op.
func TestArchivedReleaseHookNil_Inert(t *testing.T) {
	setArchivedReleaseHook(nil)
	t.Cleanup(func() { setArchivedReleaseHook(nil) })
	require.Equal(t, 0, releaseArchivedSetOnce(context.Background(), zap.NewNop()), "no hook: the pass releases nothing")
	installPiArchivedRelease(nil)(context.Background(), []string{"any"}) // nil seam: the hook is a no-op

	// The loop exits immediately with no hook (nothing to drive).
	done := make(chan struct{})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	go func() { runArchivedReleaseLoop(ctx, zap.NewNop()); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the loop must not run without a hook")
	}
}

// TestSidecarPiBranchWiresArchivedRelease — the construction-site pin
// (the harness-no-switch-pin pattern): sidecar_mode.go's PI branch is
// where the release-on-archive wiring lands — the hook install
// (setArchivedReleaseHook) AND the loop start (runArchivedReleaseLoop)
// ride the pi branch, and the opencode branch carries NEITHER (a nil
// hook stays inert there; starting the fetch loop on an opencode pod
// would be platform traffic with nothing to release).
func TestSidecarPiBranchWiresArchivedRelease(t *testing.T) {
	src, err := os.ReadFile("sidecar_mode.go")
	if err != nil {
		t.Skipf("sidecar source not available: %v", err)
	}
	text := string(src)
	// The pi branch: BOTH the hook install and the loop start.
	require.True(t, strings.Contains(text, "setArchivedReleaseHook(installPiArchivedRelease(piSeam))"),
		"the pi branch must install the archived-release hook over the seam")
	require.True(t, strings.Contains(text, "go runArchivedReleaseLoop(bgCtx, log)"),
		"the pi branch must start the archived-release loop")
	// The else (opencode) branch must carry neither.
	elseIdx := strings.Index(text, "} else {")
	require.Greater(t, elseIdx, 0, "the harness branch else arm exists")
	piIdx := strings.Index(text, "setArchivedReleaseHook(installPiArchivedRelease(piSeam))")
	require.Greater(t, piIdx, 0)
	require.Less(t, piIdx, elseIdx, "the wiring rides the pi branch, not the opencode else arm")
	opencodeArm := text[elseIdx:]
	require.NotContains(t, opencodeArm, "runArchivedReleaseLoop", "the opencode branch never starts the release loop")
	require.NotContains(t, opencodeArm, "setArchivedReleaseHook", "the opencode branch never installs the release hook")
}

// --- C2: the supervisor-direct release (the 2026-12-18 deadlock breaker) ---

// The incident's arithmetic: the sidecar loop's releases route through
// the bridge mux of the container that was saturating — every release
// POST timed out, the 115 archived children stayed attached, and the
// fleet froze at the limit. C2 adds the supervisor-direct leg: the
// health pass pulls the archived set from the user mux and releases
// each id through the POLICY (the process that owns the children), no
// bridge round-trip. The pins hold the endpoint's auth/shape, the
// direct leg's release behavior over the real env-seam transport, and
// the idempotent overlap posture.

// releaseRecordingPolicy is the piProcessPolicy stub that records
// Release calls (the direct leg's observable).
type releaseRecordingPolicy struct {
	mu       sync.Mutex
	released []string
}

func (p *releaseRecordingPolicy) Attach(ctx context.Context, sessionID string) (piSessionHandle, error) {
	return nil, errors.New("stub policy: no attach")
}
func (p *releaseRecordingPolicy) Release(sessionID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.released = append(p.released, sessionID)
}
func (p *releaseRecordingPolicy) Snapshot() harnessStatusSnapshot { return harnessStatusSnapshot{} }
func (p *releaseRecordingPolicy) ReconcileDir()                   {}
func (p *releaseRecordingPolicy) HealthPoll(ctx context.Context)  {}
func (p *releaseRecordingPolicy) ReapIdle(now time.Time) int      { return 0 }
func (p *releaseRecordingPolicy) Shutdown(ctx context.Context) error {
	return nil
}

func (p *releaseRecordingPolicy) releasedSet() map[string]bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make(map[string]bool, len(p.released))
	for _, id := range p.released {
		out[id] = true
	}
	return out
}

// seedArchivedSetCache plants the shared cache the endpoint serves
// (package-level state — restored on cleanup so no pin leaks into the
// suite's other lanes).
func seedArchivedSetCache(t *testing.T, set map[string]bool) {
	t.Helper()
	archivedSetCacheMu.Lock()
	origVal, origAt, origFetched := archivedSetCacheVal, archivedSetCacheAt, archivedSetCacheFetchedAt
	archivedSetCacheVal = set
	archivedSetCacheAt = time.Now()
	archivedSetCacheFetchedAt = time.Now()
	archivedSetCacheMu.Unlock()
	t.Cleanup(func() {
		archivedSetCacheMu.Lock()
		archivedSetCacheVal, archivedSetCacheAt, archivedSetCacheFetchedAt = origVal, origAt, origFetched
		archivedSetCacheMu.Unlock()
	})
}

func TestArchivedSetHandlerAuthAndShape(t *testing.T) {
	seedArchivedSetCache(t, map[string]bool{"s-archived": true, "s-live": false})
	h := archivedSetHandler("pw", "ctl-pw")

	// No credential: the §D1 gate refuses.
	r := httptest.NewRequest(http.MethodGet, piArchivedSetURLPath, nil)
	w := httptest.NewRecorder()
	h(w, r)
	require.Equal(t, http.StatusUnauthorized, w.Code)

	// Authenticated: the archived ids only (s-live rides as false).
	r = httptest.NewRequest(http.MethodGet, piArchivedSetURLPath, nil)
	r.SetBasicAuth(agentd.AuthUsername, "pw")
	w = httptest.NewRecorder()
	h(w, r)
	require.Equal(t, http.StatusOK, w.Code)
	var ids []string
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &ids))
	require.Equal(t, []string{"s-archived"}, ids)
}

func TestSupervisorDirectReleasesArchivedChildren(t *testing.T) {
	// The user-mux fake: the §D1-gated archived-set endpoint (the sidecar
	// stand-in the supervisor pulls from).
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != agentd.AuthUsername || pass != "pw" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.URL.Path != piArchivedSetURLPath {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]string{"s-archived-1", "s-archived-2"})
	}))
	defer srv.Close()

	t.Setenv(delivery.PullAddrEnvVar, strings.TrimPrefix(srv.URL, "http://"))
	t.Setenv(delivery.CredentialEnvVar, "pw")

	stub := &releaseRecordingPolicy{}
	sup := &piSupervisor{
		log:    zap.NewNop(),
		policy: stub,
		agg:    newPiStateAggregator(),
	}

	sup.releaseArchivedDirect(context.Background())
	require.Eventually(t, func() bool {
		set := stub.releasedSet()
		return set["s-archived-1"] && set["s-archived-2"]
	}, 10*time.Second, 50*time.Millisecond,
		"the direct leg released the archived set through the policy")

	// The detached pass's single-flight: a second immediate call while
	// the first is draining (or just after) is suppressed or a no-op —
	// either way the observable is idempotent (the same ids, no
	// duplication beyond the at-least-once contract).
	sup.releaseArchivedDirect(context.Background())
	require.Eventually(t, func() bool {
		set := stub.releasedSet()
		return set["s-archived-1"] && set["s-archived-2"]
	}, 10*time.Second, 50*time.Millisecond)
}

func TestSupervisorDirectDegradesSilentlyWithoutMux(t *testing.T) {
	// No sidecar (single-container mode): the pull fails inside its
	// budget and the pass is a quiet no-op — the sidecar loop remains.
	t.Setenv(delivery.PullAddrEnvVar, "127.0.0.1:1") // nothing listens
	t.Setenv(delivery.CredentialEnvVar, "pw")

	stub := &releaseRecordingPolicy{}
	sup := &piSupervisor{
		log:    zap.NewNop(),
		policy: stub,
		agg:    newPiStateAggregator(),
	}

	done := make(chan struct{})
	go func() {
		sup.releaseArchivedDirect(context.Background())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("the degraded pull must return inside its bound, not block the health pass")
	}
	require.Empty(t, stub.released, "nothing released without a serving mux")
}
