// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// memory_source_test.go — the 2026-12-28 sidecar cgroup fix (0.44.80
// sidecar re-flip canary): the board's resource-pressure reporter reads
// the WORKSPACE's memory in both topologies, with the same semantics
// (available = limit − (memory.current − reclaimable file LRUs)), and a
// blind source FAILS LOUD (mem_source_unavailable + spawn_defer), never
// "no pressure".
//
// Both topologies run over a FAKE cgroupfs:
//   - single-container: the process's own cgroup dir IS the workspace's;
//   - sidecar: TWO dirs — the sidecar's own (no limit: memory.max "max",
//     a few MiB used — what the uid-2000 container actually sees) and
//     the workspace container's (the limit, the page cache), the latter
//     read ONLY by the supervisor-side cgroupV2Reader behind a real
//     control socket on loopback.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// fakeCgroup writes a cgroup v2 memory dir (memory.current, memory.max,
// memory.stat, cpu.stat) and returns its path.
func fakeCgroup(t *testing.T, current, max string, stat string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range map[string]string{
		"memory.current": current + "\n",
		"memory.max":     max + "\n",
		"memory.stat":    stat,
		"cpu.stat":       "usage_usec 1000\n",
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644))
	}
	return dir
}

// fakeMeminfo writes a /proc/meminfo body for a NODE of totalGiB with
// availGiB available and points meminfoPath at it.
func fakeMeminfo(t *testing.T, totalGiB, availGiB int64) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "meminfo")
	body := fmt.Sprintf("MemTotal:       %d kB\nMemFree:        1 kB\nMemAvailable:   %d kB\n", totalGiB<<20, availGiB<<20)
	require.NoError(t, os.WriteFile(p, []byte(body), 0o644))
	orig := meminfoPath
	t.Cleanup(func() { meminfoPath = orig })
	meminfoPath = p
}

// pointLocalCgroupAt aims the process-local cgroup seams (getMemoryUsage
// + the reclaim credit) at dir — "this container's /sys/fs/cgroup".
func pointLocalCgroupAt(t *testing.T, dir string) {
	t.Helper()
	oc, om, os_ := cgroupMemoryCurrentPath, cgroupMemoryMaxPath, cgroupMemoryStatPath
	omem, orec := boardMemorySource, boardReclaimableSource
	t.Cleanup(func() {
		cgroupMemoryCurrentPath, cgroupMemoryMaxPath, cgroupMemoryStatPath = oc, om, os_
		boardMemorySource, boardReclaimableSource = omem, orec
	})
	cgroupMemoryCurrentPath = filepath.Join(dir, "memory.current")
	cgroupMemoryMaxPath = filepath.Join(dir, "memory.max")
	cgroupMemoryStatPath = filepath.Join(dir, "memory.stat")
	boardMemorySource, boardReclaimableSource = getMemoryUsage, cgroupReclaimableFileBytes
}

// supervisorOver starts a REAL control socket whose metrics method reads
// the workspace container's fake cgroupfs (the supervisor's own cgroup)
// and returns a client to it.
func supervisorOver(t *testing.T, wsDir string) *controlClient {
	t.Helper()
	reader := &cgroupV2Reader{
		memoryCurrentPath: filepath.Join(wsDir, "memory.current"),
		memoryMaxPath:     filepath.Join(wsDir, "memory.max"),
		cpuStatPath:       filepath.Join(wsDir, "cpu.stat"),
		memoryStatPath:    filepath.Join(wsDir, "memory.stat"),
	}
	srv := newControlSocketServerWithProcAndMetrics(t, "127.0.0.1:0", &fakeRestartProc{}, reader.read)
	go srv.serve()
	return newControlClient(srv.addr())
}

// workspaceStat: 10 GiB charged of which 6 GiB is reclaimable file LRU
// (inactive 2 + active 4) and 1 GiB shmem (stays used).
func workspaceStat() string {
	return fmt.Sprintf("anon %d\nfile %d\nshmem %d\ninactive_file %d\nactive_file %d\n",
		3*gib, 7*gib, 1*gib, 2*gib, 4*gib)
}

// TestMemorySource_SingleContainer_FakeCgroupfs: the own cgroup IS the
// workspace's — limit 16 GiB, current 10 GiB, reclaim 6 GiB → available
// 12 GiB; the sample carries the real numbers.
func TestMemorySource_SingleContainer_FakeCgroupfs(t *testing.T) {
	dir := fakeCgroup(t, fmt.Sprint(10*gib), fmt.Sprint(16*gib), workspaceStat())
	pointLocalCgroupAt(t, dir)

	r := localMemoryReading()
	require.True(t, r.available(), "err=%v", r.Err)
	assert.Equal(t, memorySourceLocal, r.Source)
	assert.Equal(t, 16*gib, r.Usage.TotalBytes)
	assert.Equal(t, 6*gib, r.Reclaimable)

	sample := sampleBoardPressureFrom(&boardPressureState{}, boardPressureDefault, spawnFloorDefaultBytes, r)
	assert.Equal(t, 16*gib, sample["mem_limit_bytes"])
	assert.Equal(t, 12*gib, sample["mem_avail_bytes"])
	assert.Equal(t, 6*gib, sample["mem_reclaimable_bytes"])
	assert.Equal(t, false, sample["spawn_defer"])
	assert.NotContains(t, sample, "mem_source_unavailable")
}

// TestMemorySource_Sidecar_FakeCgroupfs_ReadsWorkspaceNotOwn is the
// canary's regression: the sidecar's OWN cgroup is unlimited (no
// resources on the agentd container) and getMemoryUsage falls back to
// the NODE's meminfo — 64 GiB, 60 GiB available, never a deferral. The
// control-socket source reads the WORKSPACE container's cgroup through
// the supervisor and yields the single-container numbers exactly.
func TestMemorySource_Sidecar_FakeCgroupfs_ReadsWorkspaceNotOwn(t *testing.T) {
	sidecarOwn := fakeCgroup(t, fmt.Sprint(40<<20), "max", "inactive_file 0\nactive_file 1048576\n")
	pointLocalCgroupAt(t, sidecarOwn)
	fakeMeminfo(t, 64, 60)
	// The workspace container: 15.5 GiB charged of 16 GiB, 1.5 GiB of it
	// reclaimable file LRU (+1 GiB shmem, which stays used) → available
	// 2.0 GiB, below min(15% × 16 GiB, 8 GiB) = 2.4 GiB.
	wsCharged := gibf(15.5)
	wsStat := fmt.Sprintf("inactive_file %d\nactive_file %d\nshmem %d\n", 1*gib, 1*gib/2, 1*gib)
	wsDir := fakeCgroup(t, fmt.Sprint(wsCharged), fmt.Sprint(16*gib), wsStat)
	cc := supervisorOver(t, wsDir)

	// Pre-fix behavior, pinned as the contrast: the sidecar's local view.
	own := localMemoryReading()
	require.True(t, own.available())
	assert.Equal(t, 64*gib, own.Usage.TotalBytes, "the sidecar's own cgroup is unlimited → node meminfo (the blind-by-wrong-source bug)")
	ownSample := sampleBoardPressureFrom(&boardPressureState{}, boardPressureDefault, spawnFloorDefaultBytes, own)
	assert.Equal(t, false, ownSample["spawn_defer"], "the pre-fix source never defers")

	src := controlSocketMemoryReading(context.Background(), cc.Metrics, meminfoUsage)
	r := src()
	require.True(t, r.available(), "err=%v", r.Err)
	assert.Equal(t, memorySourceControlSocket, r.Source)
	assert.Equal(t, 16*gib, r.Usage.TotalBytes, "the WORKSPACE container's memory.max, not the node's")
	assert.Equal(t, wsCharged, r.Usage.UsedBytes)
	assert.Equal(t, gib+gib/2, r.Reclaimable, "inactive_file+active_file of the workspace cgroup (shmem stays used)")

	st := &boardPressureState{}
	sample := sampleBoardPressureFrom(st, boardPressureDefault, spawnFloorDefaultBytes, r)
	wantAvail := 16*gib - (wsCharged - (gib + gib/2))
	assert.Equal(t, wantAvail, sample["mem_avail_bytes"], "same semantics as single-container: limit − (current − reclaimable)")
	assert.Equal(t, 16*gib, sample["mem_limit_bytes"])
	assert.Equal(t, memorySourceControlSocket, sample["mem_source"])
	floor := spawnAdmissionFloor(16*gib, spawnFloorDefaultBytes)
	assert.Less(t, wantAvail, floor, "fixture sanity: the workspace is below the floor")
	assert.Equal(t, true, sample["spawn_defer"], "the real workspace memory DEFERS — the backpressure the canary lost")
	assert.NotContains(t, sample, "mem_source_unavailable")

	// The same fixture through single-container semantics yields the
	// same available figure (one definition of available).
	pointLocalCgroupAt(t, wsDir)
	local := localMemoryReading()
	assert.Equal(t, wantAvail, boardMemoryAvailableOf(local))
}

// TestMemorySource_Sidecar_UnlimitedWorkspace_MeminfoFallback: a
// workspace container with no memory limit takes the single-container
// fallback (node meminfo, no reclaim credit).
func TestMemorySource_Sidecar_UnlimitedWorkspace_MeminfoFallback(t *testing.T) {
	fakeMeminfo(t, 32, 20)
	wsDir := fakeCgroup(t, fmt.Sprint(3*gib), "max", workspaceStat())
	r := controlSocketMemoryReading(context.Background(), supervisorOver(t, wsDir).Metrics, meminfoUsage)()
	require.True(t, r.available(), "err=%v", r.Err)
	assert.Equal(t, 32*gib, r.Usage.TotalBytes)
	assert.Equal(t, 12*gib, r.Usage.UsedBytes)
	assert.Zero(t, r.Reclaimable, "meminfo already nets page cache out — no double credit")
}

// TestMemorySource_FailLoud_* — a blind source is an explicit state that
// defers, with a metric; never the pre-fix silence.

func requireBlindSample(t *testing.T, sample map[string]any, source string) {
	t.Helper()
	assert.Equal(t, true, sample["mem_source_unavailable"])
	assert.Equal(t, true, sample["spawn_defer"], "blind → defer (an engine predating mem_source_unavailable still defers)")
	assert.Equal(t, source, sample["mem_source"])
	assert.NotEmpty(t, sample["mem_source_reason"])
	assert.NotContains(t, sample, "mem_avail_bytes", "no fabricated numbers")
	assert.Equal(t, float64(0), testutil.ToFloat64(memorySourceAvailableGauge.WithLabelValues("unknown", source)),
		"agentd_memory_source_available drops to 0")
}

func TestMemorySource_FailLoud_SocketDown(t *testing.T) {
	t.Setenv("WORKSPACE_ID", "")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := ln.Addr().String()
	require.NoError(t, ln.Close()) // nobody listens: the boot window / a dead supervisor
	r := controlSocketMemoryReading(context.Background(), newControlClient(addr).Metrics, meminfoUsage)()
	require.False(t, r.available())
	require.True(t, errors.Is(r.Err, errMemorySourceUnavailable))
	st := &boardPressureState{}
	requireBlindSample(t, sampleBoardPressureFrom(st, boardPressureDefault, spawnFloorDefaultBytes, r), memorySourceControlSocket)
	assert.False(t, st.spawnDefer, "the blind state never forces the hysteresis latch")
}

func TestMemorySource_FailLoud_SupervisorWithoutCgroup(t *testing.T) {
	t.Setenv("WORKSPACE_ID", "")
	srv := newControlSocketServerForTest(t, "127.0.0.1:0") // no metrics source: the reserved {} envelope
	go srv.serve()
	r := controlSocketMemoryReading(context.Background(), newControlClient(srv.addr()).Metrics, meminfoUsage)()
	require.False(t, r.available())
	assert.Contains(t, r.Err.Error(), "supervisor reported no workspace cgroup memory")
	requireBlindSample(t, sampleBoardPressureFrom(&boardPressureState{}, boardPressureDefault, spawnFloorDefaultBytes, r), memorySourceControlSocket)
}

func TestMemorySource_FailLoud_SingleContainerNoCgroupNoMeminfo(t *testing.T) {
	t.Setenv("WORKSPACE_ID", "")
	pointLocalCgroupAt(t, t.TempDir()) // empty dir: no cgroup v2 files
	orig := meminfoPath
	t.Cleanup(func() { meminfoPath = orig })
	meminfoPath = filepath.Join(t.TempDir(), "absent")
	r := localMemoryReading()
	require.False(t, r.available())
	requireBlindSample(t, sampleBoardPressureFrom(&boardPressureState{}, boardPressureDefault, spawnFloorDefaultBytes, r), memorySourceLocal)
}

// TestMemorySource_BlindThenRecovered_LatchUntouched: a blind interval
// neither sets nor clears the guard's hysteresis latch.
func TestMemorySource_BlindThenRecovered_LatchUntouched(t *testing.T) {
	st := &boardPressureState{}
	blind := memoryReading{Source: memorySourceControlSocket, Err: errMemorySourceUnavailable}
	_ = sampleBoardPressureFrom(st, boardPressureDefault, spawnFloorDefaultBytes, blind)
	ok := memoryReading{Source: memorySourceControlSocket, Usage: &agentd.MemoryUsage{TotalBytes: 16 * gib, UsedBytes: 4 * gib}}
	s := sampleBoardPressureFrom(st, boardPressureDefault, spawnFloorDefaultBytes, ok)
	assert.Equal(t, false, s["spawn_defer"], "ample headroom after recovery: open (no blind-forced latch)")
	assert.NotContains(t, s, "mem_source_unavailable")

	// The latch-held direction: a pre-latched guard (a below-floor seeing
	// sample) goes blind, then recovers with available BETWEEN the floor
	// and the reopen mark — the latch must survive the blind interval, so
	// spawn_defer stays true (a blind-clears-latch mutant admits here).
	latched := &boardPressureState{}
	below := memoryReading{Source: memorySourceControlSocket, Usage: &agentd.MemoryUsage{TotalBytes: 16 * gib, UsedBytes: 15 * gib}}
	s = sampleBoardPressureFrom(latched, boardPressureDefault, spawnFloorDefaultBytes, below)
	require.Equal(t, true, s["spawn_defer"], "below the floor: latched")
	for i := 0; i < 3; i++ {
		_ = sampleBoardPressureFrom(latched, boardPressureDefault, spawnFloorDefaultBytes, blind)
	}
	assert.True(t, latched.spawnDefer, "blind samples leave the latch set")
	band := memoryReading{Source: memorySourceControlSocket, Usage: &agentd.MemoryUsage{TotalBytes: 16 * gib, UsedBytes: 11 * gib}}
	avail := boardMemoryAvailableOf(band)
	require.Greater(t, avail, spawnAdmissionFloor(16*gib, spawnFloorDefaultBytes), "fixture sits above the floor")
	require.Less(t, avail, spawnAdmissionReopen(16*gib, spawnFloorDefaultBytes), "fixture sits below the reopen mark")
	s = sampleBoardPressureFrom(latched, boardPressureDefault, spawnFloorDefaultBytes, band)
	assert.Equal(t, true, s["spawn_defer"], "recovery inside the hysteresis band: the latch still holds")
	assert.NotContains(t, s, "mem_source_unavailable")
}

// TestSidecarReporter_PushCarriesWorkspaceMemory_EngineDefers is the
// sidecar-mode integration leg: a real control socket over the fake
// workspace cgroupfs, the reporter's real push path (pushBoardPressure:
// automationDeps → the loopback client) against a fake platform API,
// and the board package's own PressureSample decode + admission verdict.
// Phase 1 (supervisor answering): the wire body carries non-zero real
// memory and the engine's verdict follows it. Phase 2 (supervisor gone):
// the body is the explicit blind state and the engine DEFERS.
func TestSidecarReporter_PushCarriesWorkspaceMemory_EngineDefers(t *testing.T) {
	var bodies []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "resource-pressure") {
			b, _ := io.ReadAll(r.Body)
			bodies = append(bodies, string(b))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"recorded"}`))
	}))
	t.Cleanup(api.Close)
	tok := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(tok, []byte("sa-token"), 0o600))
	t.Setenv("WORKSPACE_ID", "ws-sidecar")
	t.Setenv("LLMSAFESPACE_API_URL", api.URL)
	t.Setenv("LLMSAFESPACE_BOOTSTRAP_TOKEN_FILE", tok)
	_, _, _, err := automationDeps()
	require.NoError(t, err)

	// Workspace: 14 GiB charged of 16 GiB, 0.5 GiB reclaimable → 2.5 GiB
	// available (above the 2.4 GiB floor: open, but real numbers).
	wsDir := fakeCgroup(t, fmt.Sprint(14*gib), fmt.Sprint(16*gib), fmt.Sprintf("inactive_file %d\nactive_file 0\n", gib/2))
	reader := &cgroupV2Reader{
		memoryCurrentPath: filepath.Join(wsDir, "memory.current"),
		memoryMaxPath:     filepath.Join(wsDir, "memory.max"),
		cpuStatPath:       filepath.Join(wsDir, "cpu.stat"),
		memoryStatPath:    filepath.Join(wsDir, "memory.stat"),
	}
	srv, err := newControlSocketServer("127.0.0.1:0", &fakeRestartProc{})
	require.NoError(t, err)
	srv.metricsSource = reader.read
	go srv.serve()
	src := controlSocketMemoryReading(context.Background(), newControlClient(srv.addr()).Metrics, meminfoUsage)

	st := &boardPressureState{}
	pushBoardPressure(context.Background(), nil, st, src)
	require.Len(t, bodies, 1, "the sidecar reporter pushed a sample")
	var s1 board.PressureSample
	require.NoError(t, json.Unmarshal([]byte(bodies[0]), &s1))
	assert.Equal(t, uint64(16*gib), s1.MemLimitBytes, "resource-pressure reports the workspace's real limit")
	assert.Equal(t, uint64(16*gib-14*gib+gib/2), s1.MemAvailBytes, "non-zero real available memory")
	assert.Equal(t, uint64(gib/2), s1.MemReclaimableBytes)
	assert.Equal(t, "control_socket", s1.MemSource)
	assert.False(t, s1.MemoryBlind())
	assert.False(t, s1.MemoryDeferred(), "above the floor: admission open on REAL numbers")

	// The workspace grows: 15 GiB charged → 1.5 GiB available < floor.
	require.NoError(t, os.WriteFile(filepath.Join(wsDir, "memory.current"), []byte(fmt.Sprint(15*gib)), 0o644))
	pushBoardPressure(context.Background(), nil, st, src)
	var s2 board.PressureSample
	require.NoError(t, json.Unmarshal([]byte(bodies[1]), &s2))
	assert.True(t, s2.SpawnDefer, "the memory guard defers on the workspace's real memory")
	assert.Contains(t, s2.SpawnAdmissionReason(), "below the spawn-admission floor")

	// The supervisor dies: the reporter goes blind — LOUDLY.
	require.NoError(t, srv.close())
	pushBoardPressure(context.Background(), nil, st, src)
	var s3 board.PressureSample
	require.NoError(t, json.Unmarshal([]byte(bodies[2]), &s3))
	assert.True(t, s3.MemoryBlind(), "explicit memory-source-unavailable state")
	assert.True(t, s3.MemoryDeferred(), "the engine treats it conservatively: defer, never 'no pressure'")
	assert.Contains(t, s3.SpawnAdmissionReason(), "memory source unavailable")
}

// TestPressureMonitor_SocketSource_TransitionsNotOnce: the sidecar's
// US-44.5 monitor no longer logs the misleading "memory.current
// unreadable" on a boot-window socket miss, and a LATER persistent
// failure is not silenced by a consumed warnOnce.
func TestPressureMonitor_SocketSource_TransitionsNotOnce(t *testing.T) {
	core, recorded := observer.New(zapcore.InfoLevel)
	prev := log
	log = zap.New(core)
	t.Cleanup(func() { log = prev })

	fail := true
	var maxErr error
	var maxVal int64 = 2000
	m := &memoryPressureMonitor{
		sourceLabel: memorySourceControlSocket,
		readCurrent: func() (int64, error) {
			if fail {
				return 0, errors.New("control socket: dial 127.0.0.1:4099: connection refused")
			}
			return 800, nil
		},
		readMax: func() (int64, error) { return maxVal, maxErr },
	}
	m.check() // boot window: supervisor not listening
	assert.True(t, m.sourceUnavailable())
	m.check() // still down: no second warn
	fail = false
	m.check() // recovered
	assert.False(t, m.sourceUnavailable())
	fail = true
	m.check() // a later persistent failure warns AGAIN

	warns := recorded.FilterLevelExact(zapcore.WarnLevel).All()
	require.Len(t, warns, 2, "one Warn per transition into unavailable")
	for _, w := range warns {
		assert.NotContains(t, w.Message, "memory.current unreadable", "the socket source must not blame the cgroup file")
		assert.Contains(t, w.Message, "control_socket")
	}
	assert.Len(t, recorded.FilterMessageSnippet("recovered").All(), 1)

	// readMax arm: a socket flap between the two metrics calls, then an
	// unlimited workspace (max 0). Neither may blame cgroup v2 memory.max;
	// the flap is a transition Warn naming the socket, the unlimited
	// workspace is a seeing state.
	fail = false
	m.check() // recovered again
	maxErr = errors.New("control socket: read: connection reset by peer")
	m.check()
	assert.True(t, m.sourceUnavailable())
	maxErr, maxVal = nil, 0
	m.check()
	assert.False(t, m.sourceUnavailable())

	warns = recorded.FilterLevelExact(zapcore.WarnLevel).All()
	require.Len(t, warns, 3, "the readMax flap is one more transition Warn")
	for _, w := range recorded.All() {
		assert.NotContains(t, w.Message, "cgroup v2 memory.max", "the socket source must not blame the cgroup file")
		assert.NotContains(t, w.Message, "cgroup v2 is a documented hard requirement")
	}
	assert.Contains(t, warns[2].Message, "control_socket")
}
