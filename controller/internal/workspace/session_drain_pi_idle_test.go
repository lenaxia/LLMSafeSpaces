// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

// session_drain_pi_idle_test.go — tsk-outland-porcupine-orders: the
// v0.44.84 rollout on 9e2704ef (pi). The restart drain read 16 of 35
// sessions as busy while the pod had 0 live pi children, never finished,
// and the restart needed a force-recycle. A pi pod with no live child
// cannot be running a turn: the drain counts it idle and proceeds on the
// first poll.

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/types"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// piStatusz renders a pi statusz body: total sessions, the first busy of
// them carrying a stale "busy" row, and the live-child fleet line.
func piStatusz(total, busy, liveChildren int) agentd.StatuszResponse {
	resp := agentd.StatuszResponse{
		Healthy:    true,
		Ready:      true,
		AgentType:  "pi",
		PiChildren: &agentd.PiChildFleet{Live: liveChildren},
		BusyAges:   map[string]int{},
	}
	for i := 0; i < total; i++ {
		id := fmt.Sprintf("ses-pi-%02d", i)
		status := "idle"
		if i < busy {
			status = "busy"
			resp.SessionsActive++
			resp.BusyAges[id] = 3600
		}
		resp.Sessions = append(resp.Sessions, agentd.SessionInfo{ID: id, Status: status, ContextUsed: int64(1000 + i)})
	}
	return resp
}

// TestDrain_PiNoLiveChildren_StaleBusyCountedIdle is the 9e2704ef case:
// 35 sessions, 16 rendered busy, 0 live children. The restart-generation
// drain proceeds on the first reconcile — no defer, no force.
func TestDrain_PiNoLiveChildren_StaleBusyCountedIdle(t *testing.T) {
	stub := &statuszStub{resp: piStatusz(35, 16, 0)}
	startStatuszAgent(t, stub)
	ws, pod, pwSecret := makeRestartGenDrainWorkspace(t, "ws-drain-pi-idle")
	r, rec := reconcilerForDrain(t, ws, pod, pwSecret)

	assert.Empty(t, snapshotFromStatusz(&stub.resp).busy, "no live pi child: no session is busy")

	result, err := r.Reconcile(context.Background(), reqFor(ws.Name, "default"))
	require.NoError(t, err)
	assert.NotEqual(t, drainPollInterval, result.RequeueAfter, "the drain must not defer behind stale busy rows")
	assert.Equal(t, 1, stub.statuszCalls(), "the drain consulted statusz once")
	assert.False(t, podExists(t, r, pod.Name), "the restart proceeds: pod deleted on the first poll")

	updated := &v1.Workspace{}
	require.NoError(t, r.Get(context.Background(), types.NamespacedName{Name: ws.Name, Namespace: "default"}, updated))
	assert.Equal(t, int64(2), updated.Status.ObservedRestartGeneration)

	events := eventsFrom(rec)
	assert.False(t, hasEvent(events, "SessionDrainDeferred"), "never deferred: %v", events)
	assert.False(t, hasEvent(events, "SessionDrainForced"), "never force-recycled: %v", events)
	r.drainStatesMu.Lock()
	defer r.drainStatesMu.Unlock()
	assert.Empty(t, r.drainStates, "no drain window survives")
}

// TestDrain_PiLiveChildBusy_StillDefers: the guard is the zero-child
// fleet only — a pi pod with a live child mid-turn keeps the drain.
func TestDrain_PiLiveChildBusy_StillDefers(t *testing.T) {
	stub := &statuszStub{resp: piStatusz(35, 1, 1)}
	startStatuszAgent(t, stub)
	ws, pod, pwSecret := makeRestartGenDrainWorkspace(t, "ws-drain-pi-busy")
	r, _ := reconcilerForDrain(t, ws, pod, pwSecret)

	result, err := r.Reconcile(context.Background(), reqFor(ws.Name, "default"))
	require.NoError(t, err)
	assert.Equal(t, drainPollInterval, result.RequeueAfter, "a live child mid-turn defers the restart")
	assert.True(t, podExists(t, r, pod.Name))

	// The turn settles (the child is reaped afterwards) → proceeds.
	stub.set(piStatusz(35, 0, 0))
	_, err = r.Reconcile(context.Background(), reqFor(ws.Name, "default"))
	require.NoError(t, err)
	assert.False(t, podExists(t, r, pod.Name))
}

// TestDrain_NoFleetEvidence_RowsStand: nil PiChildren (opencode pods, a
// pi pod before its first harness-status poll) is no evidence — busy rows
// keep deferring.
func TestDrain_NoFleetEvidence_RowsStand(t *testing.T) {
	resp := piStatusz(3, 1, 0)
	resp.PiChildren = nil
	assert.Len(t, snapshotFromStatusz(&resp).busy, 1)
}
