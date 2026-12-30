// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPresenceGeneration_SidecarDerivation pins the sidecar producer's
// two directions (review r1): a sidecar-only restart re-derives the SAME
// generation and start for the same child (live workers are not
// false-reaped), and a child respawn or container restart is a NEW
// generation (killed workers are not vouched by the reseed's rows).
func TestPresenceGeneration_SidecarDerivation(t *testing.T) {
	started := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	st := &controlStatus{ChildPID: 41, ChildState: "running", Restarts: 0, LastRestartAt: started, SupervisorBootID: "sup-a"}

	before := &harnessGenerationEpoch{}
	before.observeSupervisor(st)
	id, at, ok := before.snapshot()
	if !ok || !at.Equal(started) {
		t.Fatalf("a running child is a generation started at its own start time: %q %v %v", id, at, ok)
	}

	// A sidecar-only restart: a fresh holder observing the same child.
	after := &harnessGenerationEpoch{}
	after.observeSupervisor(&controlStatus{ChildPID: 41, ChildState: "running", Restarts: 0, LastRestartAt: started, SupervisorBootID: "sup-a"})
	id2, at2, _ := after.snapshot()
	if id2 != id || !at2.Equal(at) {
		t.Fatalf("a sidecar restart must re-derive the same generation: %q/%v vs %q/%v", id2, at2, id, at)
	}

	respawned := started.Add(time.Hour)
	for name, next := range map[string]*controlStatus{
		"child respawn":     {ChildPID: 77, ChildState: "running", Restarts: 1, LastRestartAt: respawned, SupervisorBootID: "sup-a"},
		"container restart": {ChildPID: 41, ChildState: "running", Restarts: 0, LastRestartAt: respawned, SupervisorBootID: "sup-b"},
	} {
		g := &harnessGenerationEpoch{}
		g.observeSupervisor(next)
		nid, nat, ok := g.snapshot()
		if !ok || nid == id || !nat.Equal(respawned) {
			t.Fatalf("%s must open a new generation starting at the respawn: %q %v", name, nid, nat)
		}
	}

	for name, gone := range map[string]*controlStatus{
		"stopped child":       {ChildPID: 41, ChildState: "stopped", LastRestartAt: started},
		"no child":            {ChildPID: 0, ChildState: "running", LastRestartAt: started},
		"no start time (pi)":  {ChildPID: 0, ChildState: "running"},
		"no start time (old)": {ChildPID: 41, ChildState: "running"},
	} {
		g := &harnessGenerationEpoch{}
		g.observeSupervisor(st)
		g.observeSupervisor(gone)
		if _, _, ok := g.snapshot(); ok {
			t.Fatalf("%s: no generation may be published", name)
		}
	}
}

// TestPresenceGeneration_ChildStartedMintsFresh pins the single-container
// producer: every child start is a new generation.
func TestPresenceGeneration_ChildStartedMintsFresh(t *testing.T) {
	g := &harnessGenerationEpoch{}
	t0 := time.Now()
	g.childStarted(t0)
	a, at, ok := g.snapshot()
	if !ok || !at.Equal(t0) {
		t.Fatalf("child start opens a generation at its start: %q %v", a, at)
	}
	g.childStarted(t0.Add(time.Minute))
	b, _, _ := g.snapshot()
	if a == b {
		t.Fatalf("a respawn must mint a new generation id (got %q twice)", a)
	}
}

// TestPresenceGeneration_PollerWiring drives the REAL sidecar status
// poller over a control socket (review r2: the production edges must be
// revert-proof): deleting presenceGeneration.observeSupervisor from the
// poller leaves the global unset and this test red.
func TestPresenceGeneration_PollerWiring(t *testing.T) {
	withTestLogger(t)
	presenceGeneration.clear()
	t.Cleanup(presenceGeneration.clear)
	started := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	proc := &fakeRestartProc{}
	proc.overrideState.Store(&procStateOverride{pid: 24, state: "running", lastRestartAt: started})
	srv := newControlSocketServerWithProc(t, "127.0.0.1:0", proc)
	go srv.serve()

	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	startSupervisorStatusPollerWithInterval(ctx, &wg, newControlClient(srv.addr()), &supervisorStatusStore{},
		func(int) {}, nil, 5*time.Millisecond)
	defer func() { cancel(); wg.Wait() }()

	var first string
	require.Eventually(t, func() bool {
		id, at, ok := presenceGeneration.snapshot()
		first = id
		return ok && at.Equal(started)
	}, 5*time.Second, 2*time.Millisecond, "the poller must publish the child's generation at its own start time")

	respawned := started.Add(30 * time.Minute)
	proc.overrideState.Store(&procStateOverride{pid: 1304, state: "running", restarts: 1, lastRestartAt: respawned})
	require.Eventually(t, func() bool {
		id, at, ok := presenceGeneration.snapshot()
		return ok && id != first && at.Equal(respawned)
	}, 5*time.Second, 2*time.Millisecond, "a respawn must open a new generation")

	proc.overrideState.Store(&procStateOverride{pid: 0, state: "stopped"})
	require.Eventually(t, func() bool {
		_, _, ok := presenceGeneration.snapshot()
		return !ok
	}, 5*time.Second, 2*time.Millisecond, "a stopped child publishes no generation")
}

// TestPresenceGeneration_SingleContainerWired pins the single-container
// edge (the sidecar_generation_pin_test.go discipline: for a fix whose
// root cause was a missing wire, the revert must go red).
func TestPresenceGeneration_SingleContainerWired(t *testing.T) {
	src, err := os.ReadFile("main.go")
	require.NoError(t, err)
	body := string(src)
	i := strings.Index(body, "proc.onChildStarted = func() {")
	require.GreaterOrEqual(t, i, 0, "startManagedProcess must install onChildStarted")
	j := strings.Index(body[i:], "\n\t}\n")
	require.Greater(t, j, 0)
	assert.Contains(t, body[i:i+j], "presenceGeneration.childStarted(",
		"single-container onChildStarted must open a presence generation at every child start")
}
