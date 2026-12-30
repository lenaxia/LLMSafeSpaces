// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// container_restart_2596_test.go — #2596 (J3): the workspace container
// is OOM-killed mid-turn. kubelet's memory.oom.group kills the whole
// container, supervisor included; the agentd SIDECAR survives. The new
// supervisor's restart epoch starts at 0 again and its deterministic
// early spawn reproduces the old child PID, so the (child PID, epoch)
// pair the sidecar watched was identical across the restart: no
// generation boundary (no reseed, no orphan sweep, no tracker reset)
// and no restart record (status said agentRestarts: 0). The
// supervisor's per-boot id makes the restart visible.

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestGenerationSignal_BootIDChangeFires_2596: the same (PID, epoch)
// from a NEW supervisor boot is a new generation.
func TestGenerationSignal_BootIDChangeFires_2596(t *testing.T) {
	gen := newGenerationSignal()
	require.True(t, gen.observeBoot("boot-a", 7, 0), "first observation is the boot boundary")
	require.False(t, gen.observeBoot("boot-a", 7, 0), "same supervisor, same child: no change")
	require.True(t, gen.observeBoot("boot-b", 7, 0),
		"the container restarted (new supervisor boot) with the same PID and epoch 0: still a new generation")
	require.False(t, gen.observeBoot("boot-b", 7, 0))
	// The pre-#2596 pair alone could not see it.
	legacy := newGenerationSignal()
	require.True(t, legacy.observe(7, 0))
	require.False(t, legacy.observe(7, 0), "the old signal's miss: identical pair across the container restart")
}

func TestSupervisorBootTracker_2596(t *testing.T) {
	tr := &supervisorBootTracker{}
	assert.False(t, tr.observe("a"), "the sidecar's first sighting is its own boot, not a container restart")
	assert.False(t, tr.observe("a"))
	assert.True(t, tr.observe("b"), "a changed boot id is one container restart")
	assert.False(t, tr.observe("b"))
	assert.False(t, tr.observe(""), "an id-less supervisor is no evidence")
	assert.True(t, tr.observe("c"))
}

// TestSupervisorStatusPoller_ContainerRestartObserved_2596: the e2e leg
// over a REAL control socket. The workspace container restarts: the
// supervisor on the socket's address goes away and a NEW supervisor
// process (new boot id) comes back on the same address with the SAME
// child PID and epoch 0. The poller must open a new generation (the
// reseed + orphan sweep callback) and record one restart, so
// agentRestarts increments.
func TestSupervisorStatusPoller_ContainerRestartObserved_2596(t *testing.T) {
	withTestLogger(t)
	proc := &fakeRestartProc{}
	proc.overrideState.Store(&procStateOverride{pid: 7, state: "running", restarts: 0, emptyLastRestart: true})
	srv1 := newControlSocketServerWithProc(t, "127.0.0.1:0", proc)
	srv1.bootID = "boot-before-oom"
	addr := srv1.addr()
	go srv1.serve()

	var generations atomic.Int64
	log := newAgentRestartLog()
	store := &supervisorStatusStore{}
	wg := &sync.WaitGroup{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	startSupervisorStatusPollerWithInterval(ctx, wg, newControlClient(addr), store,
		func(int) { generations.Add(1) }, log, 5*time.Millisecond)

	require.Eventually(t, func() bool { return generations.Load() == 1 }, 5*time.Second, 10*time.Millisecond,
		"the first observation is the boot boundary")
	time.Sleep(50 * time.Millisecond)
	require.EqualValues(t, 1, generations.Load(), "a steady supervisor opens no further generation")
	require.Nil(t, log.snapshot(), "no restart before the kill")

	// The OOM kill: the container (and its supervisor) dies…
	require.NoError(t, srv1.close())
	// …and kubelet restarts it: a new supervisor process on the same
	// address, same child PID, epoch 0.
	srv2 := newControlSocketServerWithProc(t, addr, proc)
	srv2.bootID = "boot-after-oom"
	go srv2.serve()

	require.Eventually(t, func() bool { return generations.Load() == 2 }, 5*time.Second, 10*time.Millisecond,
		"the container restart must open a new generation (reseed, orphan sweep, tracker reset)")
	require.Eventually(t, func() bool {
		snap := log.snapshot()
		return snap != nil && snap.AgentRestarts == 1
	}, 5*time.Second, 10*time.Millisecond, "the container restart must be counted (agentRestarts 0 → 1)")
	snap := log.snapshot()
	require.NotNil(t, snap.LastAgentRestart)
	assert.Equal(t, RestartReasonContainerRestart, snap.LastAgentRestart.Reason)
	assert.False(t, snap.LastAgentRestart.At.IsZero())
	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, 1, log.snapshot().AgentRestarts, "one restart records once")
	assert.EqualValues(t, 2, generations.Load())

	cancel()
	wg.Wait()
}

// TestControlSocketStatus_BootID_2596: the status wire carries the boot
// id and the client decodes it; a production construction gets the
// process's id.
func TestControlSocketStatus_BootID_2596(t *testing.T) {
	withTestLogger(t)
	srv := newControlSocketServerWithProc(t, "127.0.0.1:0", &fakeRestartProc{})
	go srv.serve()
	require.Equal(t, supervisorBootID, srv.bootID)
	require.NotEmpty(t, supervisorBootID)
	st, err := newControlClient(srv.addr()).Status(context.Background())
	require.NoError(t, err)
	assert.Equal(t, supervisorBootID, st.SupervisorBootID)
	assert.NotEqual(t, newSupervisorBootID(), newSupervisorBootID(), "every boot draws a fresh id")
}
