// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// pi_noattach_monitor_test.go — tsk-early-podium-feels's born-red pins,
// driven against the REAL production wiring pod-side: the pi bridge,
// the per-session policy, the supervisor, and the fake pi child (the
// pi_fleet_release_test fixture shape), subscribed through the REAL
// shared wire client (the loopback transport — bridgeSessionClient,
// the exact implementation the API server's PodTransport drives).
//
//   Pin 1 (criterion 1): an API stream-open for a MONITORED session
//   spawns NO child — the EventsNoAttach open holds a live SSE stream
//   that delivers records, with zero spawned children, while the
//   default Events open (the prompted caller's contract) attaches one.
//   The spawn ledger is doubly observed: the fake child's boot log
//   (one appended line per spawn) and the supervisor's
//   "pi rpc child started" log line (the incident's own signature)
//   through a zap observer.
//
//   Pin 2 (criterion 2, at test scale): the incident's reconnect-cycle
//   geometry — 3 sessions' monitoring streams re-opened on the ~15s
//   cadence across a 60s window (4 reconnects per session) — holds
//   ZERO spawns over the whole window. Wall time is scaled 300:1
//   (15s → 50ms; the 60s window → four 50ms cycles per session); the
//   GEOMETRY is the pin — reconnects-per-window ratio and the
//   zero-spawn invariant — not the wall clock. The reap is UNARMED
//   (reapConfig{}): no release leg bounds the count, so every spawn
//   the monitoring opens produced would be visible forever.

import (
	"context"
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
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
)

// noAttachFixture is the fleetReleaseFixture's shape minus the
// archived-release platform seam, plus the spawn observability: the
// supervisor log is an observer-backed zap logger (the
// `pi rpc child started` line is the incident's own signature) and the
// bridge sits behind a counting middleware (the events-open ledger).
type noAttachFixture struct {
	fixture   string
	policy    *processPerSessionPolicy
	sup       *piSupervisor
	bridge    *piBridge
	srv       *httptest.Server
	logs      *observer.ObservedLogs
	bootDir   string
	opensMu   sync.Mutex
	eventsGET int
	// logMu/childStartsTotal make the child-started log count
	// cumulative (TakeAll drains the observer; the total is the
	// monotonic read every assertion wants).
	logMu            sync.Mutex
	childStartsTotal int
}

func newNoAttachFixture(t *testing.T) *noAttachFixture {
	t.Helper()
	fixture := t.TempDir()
	cfg := piFakeBaseConfig(t, fixture)
	cfg.SessionDir = filepath.Join(fixture, "persist")
	piFakeWriteFile(filepath.Join(fixture, "script"), "_default.script",
		`{"type":"agent_start"}`+"\n"+
			`{"type":"agent_settled"}`+"\n")

	observed, obsLogs := observer.New(zapcore.InfoLevel)
	agg := newPiStateAggregator()
	policy := newProcessPerSessionPolicy(cfg, zap.New(observed), agg)
	// The reap is UNARMED: the pins measure the INFLOW (the attach
	// leak), never a release leg's rescue — any spawn the monitoring
	// opens produced stays visible for the whole test.
	policy.reap = reapConfig{}
	sup := &piSupervisor{
		log:       zap.New(observed),
		policy:    policy,
		agg:       agg,
		cfg:       cfg,
		pollEvery: time.Hour,
		childCap:  64,
	}
	bridge := newPiBridge(sup, "test-bridge-pw")

	f := &noAttachFixture{
		fixture: fixture,
		policy:  policy,
		sup:     sup,
		bridge:  bridge,
		logs:    obsLogs,
		bootDir: filepath.Join(fixture, "boot"),
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/events") {
			f.opensMu.Lock()
			f.eventsGET++
			f.opensMu.Unlock()
		}
		bridge.handler().ServeHTTP(w, r)
	})
	f.srv = httptest.NewServer(handler)
	t.Cleanup(f.srv.Close)
	return f
}

// plantSessionRow persists one session file (the sidebar's row — the
// monitoring consumer's subject).
func (f *noAttachFixture) plantSessionRow(t *testing.T, sid string) {
	t.Helper()
	body := `{"type":"session","id":"` + sid + `","timestamp":"2026-12-12T00:00:00Z"}` + "\n"
	piFakeWriteFile(f.fixture, filepath.Join("persist", "20261212T000000_"+sid+".jsonl"), body)
}

// bootSpawns counts every fake-child spawn: one appended line per boot
// in PI_FAKE_BOOTLOG_DIR (piFakeRun's ledger).
func (f *noAttachFixture) bootSpawns() int {
	total := 0
	entries, err := os.ReadDir(f.bootDir)
	if err != nil {
		return 0
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".boot") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(f.bootDir, e.Name()))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			if strings.TrimSpace(line) != "" {
				total++
			}
		}
	}
	return total
}

// childStartedLogs counts the supervisor's own `pi rpc child started`
// lines — the incident's log signature, verbatim, CUMULATIVELY.
// TakeAll drains the observer buffer, so a raw per-call read
// oscillates with the drain — a poll-based assertion
// (require.Eventually) would never see the total, the exact flake the
// teeth pin showed once under load. Each call folds the freshly
// drained entries into a persistent total and returns it.
func (f *noAttachFixture) childStartedLogs() int {
	f.logMu.Lock()
	defer f.logMu.Unlock()
	f.childStartsTotal += len(f.logs.FilterMessage("pi rpc child started").TakeAll())
	return f.childStartsTotal
}

// opensSeen returns the events GETs the bridge served (the reconnect
// cycle's open ledger).
func (f *noAttachFixture) opensSeen() int {
	f.opensMu.Lock()
	defer f.opensMu.Unlock()
	return f.eventsGET
}

// monitoringStream opens ONE EventsNoAttach subscription through the
// REAL shared wire client (the loopback transport — the
// bridgeSessionClient the API server's PodTransport shares).
func (f *noAttachFixture) monitoringStream(t *testing.T, ctx context.Context, sid string) <-chan pi.EventRecord {
	t.Helper()
	lt := pi.NewLoopbackTransport(f.srv.URL, "test-bridge-pw")
	sc, err := lt.Session(ctx, "", "", sid)
	require.NoError(t, err)
	ch, err := sc.EventsNoAttach(ctx)
	require.NoError(t, err)
	return ch
}

// promptSession delivers one prompt through the prompted path (its own
// /rpc attach — the child the turn needs).
func (f *noAttachFixture) promptSession(t *testing.T, sid, text string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	lt := pi.NewLoopbackTransport(f.srv.URL, "test-bridge-pw")
	sc, err := lt.Session(ctx, "", "", sid)
	require.NoError(t, err)
	_, err = sc.Call(ctx, map[string]any{"type": "prompt", "message": text})
	require.NoError(t, err)
}

// awaitRecord asserts the stream delivers a record whose raw JSON
// carries the given substring (the record type's marker) within the
// bound.
func awaitRecord(t *testing.T, ch <-chan pi.EventRecord, marker string, within time.Duration, msg string) {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			t.Fatalf("record with %q never arrived: %s", marker, msg)
		}
		select {
		case rec, ok := <-ch:
			if !ok {
				t.Fatalf("stream closed before %q arrived: %s", marker, msg)
			}
			if rec.Err != nil {
				continue // a stream hiccup is not the record
			}
			if strings.Contains(string(rec.Raw), marker) {
				return
			}
		case <-time.After(remaining):
			t.Fatalf("record with %q never arrived: %s", marker, msg)
		}
	}
}

// TestPiBridge_MonitoringStreamOpenSpawnsNoChild is pin 1: the API's
// stream-open for a monitored session spawns no child — the stream is
// live (records flow) and childless, while the default open attaches
// one (the prompted contract, the regression detector for the other
// direction).
func TestPiBridge_MonitoringStreamOpenSpawnsNoChild(t *testing.T) {
	f := newNoAttachFixture(t)
	f.plantSessionRow(t, "mon-0")
	f.plantSessionRow(t, "def-0")

	// The monitoring open: a held SSE stream for a monitored session.
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ch := f.monitoringStream(t, ctx, "mon-0")
	require.Eventually(t, func() bool { return f.opensSeen() == 1 },
		10*time.Second, 20*time.Millisecond, "the monitoring open must reach the bridge")

	// ZERO children: no boot-log lines, no `pi rpc child started`.
	require.Equal(t, 0, f.bootSpawns(), "the monitoring open must spawn no child")
	require.Equal(t, 0, f.childStartedLogs(),
		"the incident's log signature must stay silent under a monitoring open")

	// The stream is LIVE: a prompt on the monitored session (its own
	// attach — the child the turn needs) delivers its records through
	// the childless monitoring open.
	f.promptSession(t, "mon-0", "feed the monitor")
	awaitRecord(t, ch, `"type":"agent_start"`, 20*time.Second,
		"records must flow through the monitoring open")
	require.Equal(t, 1, f.bootSpawns(),
		"exactly ONE spawn — the prompt's own attach; the monitoring open conjured none")
	require.Equal(t, 1, f.childStartedLogs())

	// The prompted contract unchanged: the default open attaches (the
	// other direction's detector — a silent default-attach removal
	// fails here), and its stream is live: the session's prompt delivers
	// through it, reusing the attached child (the prompt's attach never
	// re-spawns a live one).
	promptCtx, promptCancel := context.WithCancel(context.Background())
	t.Cleanup(promptCancel)
	promptClient := pi.NewLoopbackTransport(f.srv.URL, "test-bridge-pw")
	sc, err := promptClient.Session(promptCtx, "", "", "def-0")
	require.NoError(t, err)
	defCh, err := sc.Events(promptCtx)
	require.NoError(t, err)
	require.Eventually(t, func() bool { return f.opensSeen() == 2 },
		10*time.Second, 20*time.Millisecond, "the default open must reach the bridge")
	require.Eventually(t, func() bool { return f.bootSpawns() == 2 },
		15*time.Second, 50*time.Millisecond,
		"the default open's attach spawns the session's child (the prompted contract)")
	f.promptSession(t, "def-0", "feed the prompted stream")
	awaitRecord(t, defCh, `"type":"agent_start"`, 20*time.Second,
		"the default open's stream is live too")
	require.Equal(t, 2, f.bootSpawns(),
		"the prompt's attach reuses the live child — the attach spawned exactly one, the prompt zero")
}

// TestPiBridge_ReconnectCycle_MonitoringHoldsZeroChildren is pin 2 at
// test scale: the incident's reconnect-cycle geometry — 3 active
// API-monitored sessions re-opening their event streams on the ~15s
// cadence across a 60s window (4 reconnects per session, 12 opens) —
// holds ZERO `pi rpc child started` spawns for the whole window. The
// steady-state signature: no child-started batches, no boot lines, an
// empty fleet — while every open still reaches the bridge.
func TestPiBridge_ReconnectCycle_MonitoringHoldsZeroChildren(t *testing.T) {
	f := newNoAttachFixture(t)
	sessions := []string{"reconn-0", "reconn-1", "reconn-2"}
	for _, sid := range sessions {
		f.plantSessionRow(t, sid)
	}

	// The incident's geometry, scaled 300:1 (15s → 50ms; four 50ms
	// cycles per session = the 60s window's 4 reconnects each).
	const (
		reconnectEvery = 50 * time.Millisecond
		cycles         = 4
	)
	// Per session: the current cycle's stream ctx (the reconnect's tear
	// drops the previous stream BEFORE the re-open — the held-stream
	// shape between reconnects), and the last cycle's channel (the
	// liveness tail reads it).
	lastChs := make([]<-chan pi.EventRecord, len(sessions))
	cur := make([]context.CancelFunc, len(sessions))
	for cycle := 0; cycle < cycles; cycle++ {
		for i, sid := range sessions {
			if cur[i] != nil {
				cur[i]() // the reconnect's tear: the previous stream drops first
			}
			ctx, cancel := context.WithCancel(context.Background())
			cur[i] = cancel
			t.Cleanup(cancel) // idempotent; the final cycle's stream outlives the loop
			ch := f.monitoringStream(t, ctx, sid)
			if cycle == cycles-1 {
				lastChs[i] = ch
			}
		}
		// Hold the cycle's streams for one reconnect interval.
		time.Sleep(reconnectEvery)
	}

	// Every open reached the bridge: 3 sessions × 4 cycles.
	require.Eventually(t, func() bool { return f.opensSeen() == len(sessions)*cycles },
		10*time.Second, 20*time.Millisecond,
		"the cycle must produce every reconnect's open (3 sessions × 4 cycles)")

	// THE SIGNATURE: zero spawns across the whole window — no
	// `pi rpc child started` batches, no boot lines. The 60-second log
	// window's invariant, at test scale, against an UNARMED reap (no
	// release leg rescues the count).
	require.Equal(t, 0, f.childStartedLogs(),
		"a 60-second window with active API streams holds ZERO `pi rpc child started` batches (the steady-state signature)")
	require.Equal(t, 0, f.bootSpawns(),
		"the reconnect cycle's monitoring opens must spawn no children (inflow ≈ 0, the fleet stays empty)")

	// The held streams are LIVE, not just opened: one prompt's records
	// reach the last cycle's monitoring stream — and the cycle's spawn
	// count still shows ONLY the prompt's own attach.
	f.promptSession(t, "reconn-0", "the cycle holds zero children")
	awaitRecord(t, lastChs[0], `"type":"agent_start"`, 20*time.Second,
		"the surviving monitoring stream must deliver records")
	require.Equal(t, 1, f.bootSpawns(),
		"after the whole cycle the fleet holds exactly one child — the prompt's own; the monitoring opens conjured none")
}

// TestPiBridge_ReconnectCycleAttachingDefault_Spawns documents the
// regression detector's red arm: the SAME reconnect geometry riding the
// attaching default (the pre-fix posture) DOES spawn — one child per
// session at its first open (attach reuses a live child; the incident's
// inflow came from the fleet turning over at the never-prompted TTL,
// each re-attach re-spawning). The monitoring pin's zero is the FIX's
// delta, not a property of reconnects.
func TestPiBridge_ReconnectCycleAttachingDefault_Spawns(t *testing.T) {
	f := newNoAttachFixture(t)
	sessions := []string{"legacy-0", "legacy-1"}
	for _, sid := range sessions {
		f.plantSessionRow(t, sid)
	}

	lt := pi.NewLoopbackTransport(f.srv.URL, "test-bridge-pw")
	const cycles = 3
	for cycle := 0; cycle < cycles; cycle++ {
		for _, sid := range sessions {
			// The ctx is a SAFETY NET, not the cadence: the reconnect's
			// tear is the explicit cancel below. A tight timeout races a
			// slow fake-child boot (spawn is asynchronous relative to
			// the HTTP response) and aborts the attach mid-boot — the
			// red arm must measure the DEFAULT-ATTACH posture, not the
			// machine's load.
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			sc, err := lt.Session(ctx, "", "", sid)
			require.NoError(t, err)
			ch, err := sc.Events(ctx)
			require.NoError(t, err)
			// The stream is live (the pump owns the body; ctx teardown
			// closes it) — hold one reconnect interval, then tear.
			time.Sleep(20 * time.Millisecond)
			cancel()
			_ = ch
		}
	}
	require.Eventually(t, func() bool { return f.opensSeen() == len(sessions)*cycles },
		10*time.Second, 20*time.Millisecond, "the legacy cycle's opens must reach the bridge")
	// The spawn is asynchronous relative to the opens (the fake child
	// boots in its own process) — the count settles under Eventually,
	// never an immediate read.
	require.Eventually(t, func() bool { return f.bootSpawns() >= len(sessions) },
		15*time.Second, 50*time.Millisecond,
		"the attaching default spawns one child per session at its first open — the leak the monitoring open removes")
	require.Eventually(t, func() bool { return f.childStartedLogs() >= len(sessions) },
		15*time.Second, 50*time.Millisecond,
		"the supervisor's own signature agrees: `pi rpc child started` under the default-attach cycle")
}
