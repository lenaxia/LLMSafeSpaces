// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

// abort_escalate_test.go — tsk-ember-pelican-supports: a Stop whose
// cooperative abort the child never completes is escalated to killing
// the child within the bound; a forced stop kills at once; the drained
// queue reaches the fresh child either way.

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// killModel is queueModel plus the bridge's kill route and a wedge: a
// wedged command is never answered by the current child (the call
// waits for its context, as a real RPC to a child that stopped reading
// stdin does). A kill restarts the child (a new generation with an
// empty queue, the wedge gone).
type killModel struct {
	*queueModel
	mu        sync.Mutex
	wedged    map[string]bool // command types the current child ignores
	streaming bool            // get_state's isStreaming for the current child
	kills     int
	killErr   error
}

func (k *killModel) Session(ctx context.Context, u, w, s string) (SessionClient, error) {
	c, err := k.queueModel.Session(ctx, u, w, s)
	if err != nil {
		return nil, err
	}
	return &killModelClient{inner: c, k: k, gen: c.(*queueModelClient).gen}, nil
}

func (k *killModel) KillSession(context.Context, string, string, string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.killErr != nil {
		return k.killErr
	}
	k.kills++
	k.wedged = nil
	k.streaming = false
	k.restart()
	return nil
}

func (k *killModel) wedge(cmds ...string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.wedged = map[string]bool{}
	for _, c := range cmds {
		k.wedged[c] = true
	}
}

func (k *killModel) killCount() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.kills
}

type killModelClient struct {
	inner SessionClient
	k     *killModel
	gen   int
}

func (c *killModelClient) Events(ctx context.Context) (<-chan EventRecord, error) {
	return c.inner.Events(ctx)
}

func (c *killModelClient) Call(ctx context.Context, command map[string]any) (json.RawMessage, error) {
	name, _ := command["type"].(string)
	c.k.mu.Lock()
	wedged := c.k.wedged[name]
	streaming := c.k.streaming
	c.k.mu.Unlock()
	if wedged {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if name == "get_state" {
		return json.Marshal(map[string]any{"type": "response", "command": name, "success": true,
			"data": map[string]any{"isStreaming": streaming}})
	}
	return c.inner.Call(ctx, command)
}

const escalateBound = 150 * time.Millisecond

func newKillModelAdapter(t *testing.T) (*Adapter, *killModel) {
	t.Helper()
	prev := requeueBackoff
	requeueBackoff = time.Millisecond
	prevPoll := idlePollInterval
	idlePollInterval = 10 * time.Millisecond
	t.Cleanup(func() { requeueBackoff, idlePollInterval = prev, prevPoll })
	k := &killModel{queueModel: &queueModel{}}
	return NewAdapter(k, zap.NewNop(), WithStopEscalation(escalateBound)), k
}

// The child ignores the abort RPC (blocked in a tool call): the Stop
// kills it within the bound, and the queue the first drain took lands
// in the fresh child, in order, once.
func TestStopEscalation_ChildIgnoresAbort_KilledWithinBound(t *testing.T) {
	a, k := newKillModelAdapter(t)
	k.startRun("long turn")
	k.enqueue("Continue")
	k.enqueue("status")
	k.wedge("abort")

	start := time.Now()
	outcome, err := a.AbortEscalating(context.Background(), "", "", qmSession, false)
	elapsed := time.Since(start)
	require.NoError(t, err)
	require.Equal(t, AbortOutcomeKilled, outcome)
	require.Equal(t, 1, k.killCount())
	require.Less(t, elapsed, escalateBound+time.Second, "the kill lands within the bound, not after a transport timeout")
	require.GreaterOrEqual(t, elapsed, escalateBound, "the cooperative abort gets the whole bound first")

	_, queue := k.snapshot()
	require.Equal(t, []string{"Continue", "status"}, queue, "the fresh child holds every drained message, in order, once")
}

// The child reads nothing at all: nothing is drained, the kill still
// lands (ledger-backed messages are re-prompted by their held rows —
// pinned end to end in cmd/workspace-agentd).
func TestStopEscalation_ChildIgnoresEveryRPC_Killed(t *testing.T) {
	a, k := newKillModelAdapter(t)
	k.startRun("long turn")
	k.enqueue("status")
	k.wedge("clear_queue", "abort", "get_state")

	outcome, err := a.AbortEscalating(context.Background(), "", "", qmSession, false)
	require.NoError(t, err)
	require.Equal(t, AbortOutcomeKilled, outcome)
	require.Equal(t, 1, k.killCount())
}

// Abort answers but the turn keeps streaming: still killed at the bound.
func TestStopEscalation_TurnStillStreamingAfterAbort_Killed(t *testing.T) {
	a, k := newKillModelAdapter(t)
	k.startRun("long turn")
	k.mu.Lock()
	k.streaming = true
	k.mu.Unlock()

	outcome, err := a.AbortEscalating(context.Background(), "", "", qmSession, false)
	require.NoError(t, err)
	require.Equal(t, AbortOutcomeKilled, outcome)
	require.Equal(t, 1, k.killCount())
}

// A healthy child aborts: no kill.
func TestStopEscalation_HealthyChild_AbortedNoKill(t *testing.T) {
	a, k := newKillModelAdapter(t)
	k.startRun("long turn")
	k.enqueue("status")

	outcome, err := a.AbortEscalating(context.Background(), "", "", qmSession, false)
	require.NoError(t, err)
	require.Equal(t, AbortOutcomeAborted, outcome)
	require.Zero(t, k.killCount())
	_, queue := k.snapshot()
	require.Equal(t, []string{"status"}, queue)
}

// Force kills at once: no cooperative abort, the queue carried over.
func TestStopEscalation_Force_KillsImmediately(t *testing.T) {
	a, k := newKillModelAdapter(t)
	k.startRun("long turn")
	k.enqueue("Continue")

	start := time.Now()
	outcome, err := a.AbortEscalating(context.Background(), "", "", qmSession, true)
	require.NoError(t, err)
	require.Equal(t, AbortOutcomeKilled, outcome)
	require.Less(t, time.Since(start), escalateBound, "force does not wait for the bound")
	require.Equal(t, 1, k.killCount())
	k.queueModel.mu.Lock()
	cmds := append([]string(nil), k.commands...)
	k.queueModel.mu.Unlock()
	require.NotContains(t, cmds, "abort", "force skips the cooperative abort")
	_, queue := k.snapshot()
	require.Equal(t, []string{"Continue"}, queue)
}

// Force against a child that ignores everything: the bounded drain
// gives up and the kill still lands at once.
func TestStopEscalation_ForceWedgedChild_DrainBoundedKillLands(t *testing.T) {
	prev := forceDrainBudget
	forceDrainBudget = 50 * time.Millisecond
	t.Cleanup(func() { forceDrainBudget = prev })
	a, k := newKillModelAdapter(t)
	k.wedge("clear_queue")
	outcome, err := a.AbortEscalating(context.Background(), "", "", qmSession, true)
	require.NoError(t, err)
	require.Equal(t, AbortOutcomeKilled, outcome)
	require.Equal(t, 1, k.killCount())
}

// A failed kill is an error, and the drained queue is still restored.
func TestStopEscalation_KillFails_ErrorAndQueueRestored(t *testing.T) {
	a, k := newKillModelAdapter(t)
	k.startRun("long turn")
	k.enqueue("status")
	k.wedge("abort")
	k.killErr = errors.New("bridge said no")

	outcome, err := a.AbortEscalating(context.Background(), "", "", qmSession, false)
	require.Error(t, err)
	require.Empty(t, outcome)
	require.Contains(t, err.Error(), "the abort did not complete")
	require.Contains(t, err.Error(), "bridge said no")
	_, queue := k.snapshot()
	require.Equal(t, []string{"status"}, queue, "the drained message went back to the (still running) child")
}

// A transport without the kill keeps the cooperative abort only: the
// unanswered abort is an error at the bound, as before.
func TestStopEscalation_NoKiller_ErrorAtBound(t *testing.T) {
	prev := requeueBackoff
	requeueBackoff = time.Millisecond
	t.Cleanup(func() { requeueBackoff = prev })
	m := &queueModel{}
	a := NewAdapter(m, zap.NewNop(), WithStopEscalation(escalateBound))
	m.startRun("long turn")
	m.enqueue("status")
	m.fail = func(_ int, cmd string) error {
		if cmd == "abort" {
			return context.DeadlineExceeded
		}
		return nil
	}
	_, err := a.AbortEscalating(context.Background(), "", "", qmSession, false)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	_, queue := m.snapshot()
	require.Equal(t, []string{"status"}, queue)
}

// The caller giving up is not the child failing: no kill.
func TestStopEscalation_CallerCanceled_NoKill(t *testing.T) {
	a, k := newKillModelAdapter(t)
	k.wedge("abort")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := a.AbortEscalating(ctx, "", "", qmSession, false)
	require.Error(t, err)
	require.Zero(t, k.killCount())
}

// Pause-mode (design 0082 MF-F): the drained input is not re-queued on
// the kill path either (the held ledger rows re-deliver it).
func TestStopEscalation_PauseModeKill_DoesNotRequeue(t *testing.T) {
	a, k := newKillModelAdapter(t)
	k.startRun("long turn")
	k.enqueue("status")
	k.wedge("abort")
	outcome, err := a.AbortEscalating(agent.WithPauseAbort(context.Background()), "", "", qmSession, false)
	require.NoError(t, err)
	require.Equal(t, AbortOutcomeKilled, outcome)
	_, queue := k.snapshot()
	require.Empty(t, queue)
}

// Abort (the agent.Adapter verb) rides the same escalation.
func TestStopEscalation_AbortVerbEscalates(t *testing.T) {
	a, k := newKillModelAdapter(t)
	k.wedge("abort")
	require.NoError(t, a.Abort(context.Background(), "", "", qmSession))
	require.Equal(t, 1, k.killCount())
}
