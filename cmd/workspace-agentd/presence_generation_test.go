// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"testing"
	"time"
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
