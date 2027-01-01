// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr/funcr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// tsk-atomic-lantern-rushes (2026-12-30, workspace aacdc929): the
// restart-generation drain waited the full 60m behind 'busy' sessions
// that made no progress. The drain is now bounded by PROGRESS — statusz
// activity_ages, per busy session — with a configurable no-progress
// window, a wall-clock cap for progressing turns, and one log line naming
// why the drain ended.

// busyActivityStatusz is a busy pod that emits the fine progress signal:
// one busy session whose last harness activity was ageSecs ago.
func busyActivityStatusz(ageSecs int) agentd.StatuszResponse {
	s := busyStatusz(100)
	s.ActivityAges = map[string]int{"ses-busy": ageSecs}
	return s
}

// drainLogSink captures the reconcile logger's Info lines.
type drainLogSink struct {
	mu    sync.Mutex
	lines []string
}

func (s *drainLogSink) ctx() context.Context {
	l := funcr.New(func(prefix, args string) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.lines = append(s.lines, prefix+" "+args)
	}, funcr.Options{Verbosity: 0})
	return log.IntoContext(context.Background(), l)
}

// drainEnded returns the captured "session drain ended" lines.
func (s *drainLogSink) drainEnded() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, l := range s.lines {
		if strings.Contains(l, "session drain ended") {
			out = append(out, l)
		}
	}
	return out
}

func agePastWindow(t *testing.T, r *WorkspaceReconciler, ws *v1.Workspace, by time.Duration) {
	t.Helper()
	r.drainStatesMu.Lock()
	defer r.drainStatesMu.Unlock()
	st := r.drainStates[drainKey(ws)]
	require.NotNil(t, st, "a drain window must be open")
	st.lastProgressAt = st.lastProgressAt.Add(-by)
	st.startedAt = st.startedAt.Add(-by)
}

func reconcileDrain(t *testing.T, r *WorkspaceReconciler, ctx context.Context, name string) time.Duration {
	t.Helper()
	result, err := r.Reconcile(ctx, reqFor(name, "default"))
	require.NoError(t, err)
	return result.RequeueAfter
}

// A stuck-busy session (busy, no activity) → the restart proceeds once the
// no-progress window passes, well before the cap; the turn is cut (pod
// deleted, generation observed) and the reason is logged once.
func TestDrainProgress_StuckBusyProceedsAfterNoProgressWindow(t *testing.T) {
	stub := &statuszStub{resp: busyActivityStatusz(0)}
	startStatuszAgent(t, stub)
	ws, pod, pwSec := makeRestartGenDrainWorkspace(t, "ws-dp-stuck")
	r, rec := reconcilerForDrain(t, ws, pod, pwSec)
	sink := &drainLogSink{}
	ctx := sink.ctx()

	assert.Equal(t, drainPollInterval, reconcileDrain(t, r, ctx, ws.Name), "a busy session defers first")
	require.True(t, podExists(t, r, pod.Name))

	// The session stays silent: its activity age grows with the clock and
	// no new event lands. Just inside the window → still waiting.
	agePastWindow(t, r, ws, defaultDrainNoProgressWindow-30*time.Second)
	stub.set(busyActivityStatusz(int((defaultDrainNoProgressWindow - 30*time.Second).Seconds())))
	assert.Equal(t, drainPollInterval, reconcileDrain(t, r, ctx, ws.Name), "inside the window the drain still waits")
	require.True(t, podExists(t, r, pod.Name))
	assert.Empty(t, sink.drainEnded(), "no end log while waiting")

	// Past the window → the restart proceeds.
	agePastWindow(t, r, ws, time.Minute)
	stub.set(busyActivityStatusz(int((defaultDrainNoProgressWindow + 30*time.Second).Seconds())))
	assert.Zero(t, reconcileDrain(t, r, ctx, ws.Name))
	assert.False(t, podExists(t, r, pod.Name), "a no-progress busy session must not hold the restart")

	updated := &v1.Workspace{}
	require.NoError(t, r.Get(context.Background(), types.NamespacedName{Name: ws.Name, Namespace: "default"}, updated))
	assert.Equal(t, v1.WorkspacePhaseCreating, updated.Status.Phase)
	assert.Equal(t, int64(2), updated.Status.ObservedRestartGeneration)

	events := eventsFrom(rec)
	assert.True(t, hasEvent(events, "SessionDrainForced"), "forced event expected, got %v", events)
	assert.True(t, hasEvent(events, drainOutcomeNoProgress), "the event names the outcome, got %v", events)

	ended := sink.drainEnded()
	require.Len(t, ended, 1, "the drain end is logged exactly once")
	assert.Contains(t, ended[0], `"outcome"="no_progress"`)
	assert.Contains(t, ended[0], `"reason"="restart_generation"`)
}

// The incident shape: the session was already silent past the window when
// the restart landed → the restart proceeds on the first poll.
func TestDrainProgress_AlreadySilentProceedsImmediately(t *testing.T) {
	stub := &statuszStub{resp: busyActivityStatusz(int((defaultDrainNoProgressWindow + time.Minute).Seconds()))}
	startStatuszAgent(t, stub)
	ws, pod, pwSec := makeRestartGenDrainWorkspace(t, "ws-dp-silent")
	r, _ := reconcilerForDrain(t, ws, pod, pwSec)
	sink := &drainLogSink{}

	assert.Zero(t, reconcileDrain(t, r, sink.ctx(), ws.Name))
	assert.False(t, podExists(t, r, pod.Name), "a turn silent past the window when the restart lands is cut at once")
	require.Len(t, sink.drainEnded(), 1)
	assert.Contains(t, sink.drainEnded()[0], `"outcome"="no_progress"`)
}

// Review finding fresh-turn-cut-on-stale-cross-turn-work (#2744): a turn
// that began just before the restart reports the age of its turn start
// (agentd's activity_ages falls back to busy-since when it is newer than
// the last work), so the first poll's window anchor is fresh and the turn
// is not cut; a session silent past the window still is.
func TestDrainProgress_FreshTurnNotCutOnFirstPoll(t *testing.T) {
	stub := &statuszStub{resp: busyActivityStatusz(3)}
	startStatuszAgent(t, stub)
	ws, pod, pwSec := makeRestartGenDrainWorkspace(t, "ws-dp-fresh")
	r, _ := reconcilerForDrain(t, ws, pod, pwSec)
	sink := &drainLogSink{}
	ctx := sink.ctx()

	assert.Equal(t, drainPollInterval, reconcileDrain(t, r, ctx, ws.Name), "a just-begun turn defers")
	assert.True(t, podExists(t, r, pod.Name), "a fresh turn must not be cut on the first poll")
	assert.Empty(t, sink.drainEnded())

	// The same turn then stays silent past the window → cut.
	agePastWindow(t, r, ws, defaultDrainNoProgressWindow+time.Second)
	stub.set(busyActivityStatusz(int((defaultDrainNoProgressWindow + 4*time.Second).Seconds())))
	assert.Zero(t, reconcileDrain(t, r, ctx, ws.Name))
	assert.False(t, podExists(t, r, pod.Name))
	require.Len(t, sink.drainEnded(), 1)
	assert.Contains(t, sink.drainEnded()[0], `"outcome"="no_progress"`)
}

// A busy session with no activity evidence at all (-1: derived-busy, never
// evented) is not progress — it is cut after the window from drain start.
func TestDrainProgress_NoActivityEvidenceIsNotProgress(t *testing.T) {
	stub := &statuszStub{resp: busyActivityStatusz(-1)}
	startStatuszAgent(t, stub)
	ws, pod, pwSec := makeRestartGenDrainWorkspace(t, "ws-dp-unstamped")
	r, _ := reconcilerForDrain(t, ws, pod, pwSec)
	ctx := context.Background()

	assert.Equal(t, drainPollInterval, reconcileDrain(t, r, ctx, ws.Name))
	agePastWindow(t, r, ws, defaultDrainNoProgressWindow+time.Second)
	assert.Zero(t, reconcileDrain(t, r, ctx, ws.Name))
	assert.False(t, podExists(t, r, pod.Name))
}

// A genuinely progressing turn (fresh activity every poll — e.g. a long
// tool call that keeps streaming) keeps the drain waiting long past the
// no-progress window, up to the cap; at the cap the restart proceeds with
// outcome timeout.
func TestDrainProgress_ProgressingTurnWaitsUpToCap(t *testing.T) {
	stub := &statuszStub{resp: busyActivityStatusz(0)}
	startStatuszAgent(t, stub)
	ws, pod, pwSec := makeRestartGenDrainWorkspace(t, "ws-dp-progress")
	r, rec := reconcilerForDrain(t, ws, pod, pwSec)
	sink := &drainLogSink{}
	ctx := sink.ctx()

	assert.Equal(t, drainPollInterval, reconcileDrain(t, r, ctx, ws.Name))

	// Walk the drain forward window-sized steps; each poll sees activity
	// from 2s ago (newer than the last recorded progress) → keeps waiting.
	for elapsed := defaultDrainNoProgressWindow; elapsed < defaultDrainMaxWait; elapsed += defaultDrainNoProgressWindow {
		agePastWindow(t, r, ws, defaultDrainNoProgressWindow)
		stub.set(busyActivityStatusz(2))
		require.Equal(t, drainPollInterval, reconcileDrain(t, r, ctx, ws.Name),
			"a progressing turn must keep the drain waiting (elapsed %s)", elapsed)
		require.True(t, podExists(t, r, pod.Name))
	}
	assert.Empty(t, sink.drainEnded())

	// Cap reached while still progressing → proceed, outcome timeout.
	agePastWindow(t, r, ws, defaultDrainNoProgressWindow)
	stub.set(busyActivityStatusz(1))
	assert.Zero(t, reconcileDrain(t, r, ctx, ws.Name))
	assert.False(t, podExists(t, r, pod.Name), "the cap bounds even a progressing turn")
	assert.True(t, hasEvent(eventsFrom(rec), drainOutcomeTimeout))
	require.Len(t, sink.drainEnded(), 1)
	assert.Contains(t, sink.drainEnded()[0], `"outcome"="timeout"`)
}

// The same event re-observed on a later poll (its whole-second age
// truncation shifting by up to 1s) is not new progress.
func TestDrainProgress_ReobservedEventIsNotProgress(t *testing.T) {
	stub := &statuszStub{resp: busyActivityStatusz(10)}
	startStatuszAgent(t, stub)
	ws, pod, pwSec := makeRestartGenDrainWorkspace(t, "ws-dp-reobserved")
	r, _ := reconcilerForDrain(t, ws, pod, pwSec)
	ctx := context.Background()

	require.Equal(t, drainPollInterval, reconcileDrain(t, r, ctx, ws.Name))
	r.drainStatesMu.Lock()
	first := r.drainStates[drainKey(ws)].lastProgressAt
	r.drainStatesMu.Unlock()

	stub.set(busyActivityStatusz(10)) // ~same instant, age floored the same way
	require.Equal(t, drainPollInterval, reconcileDrain(t, r, ctx, ws.Name))
	r.drainStatesMu.Lock()
	assert.WithinDuration(t, first, r.drainStates[drainKey(ws)].lastProgressAt, activityRoundingSlack)
	r.drainStatesMu.Unlock()
}

// The window and the cap are configurable on the reconciler.
func TestDrainProgress_BoundsConfigurable(t *testing.T) {
	cases := []struct {
		name     string
		bounds   SessionDrainBounds
		age      int
		proceeds bool
	}{
		{"default window waits at 150s silence", SessionDrainBounds{}, 150, false},
		{"2m window cuts at 150s silence", SessionDrainBounds{NoProgressWindow: 2 * time.Minute}, 150, true},
		{"10m window waits at 400s silence", SessionDrainBounds{NoProgressWindow: 10 * time.Minute}, 400, false},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stub := &statuszStub{resp: busyActivityStatusz(tc.age)}
			startStatuszAgent(t, stub)
			name := fmt.Sprintf("ws-dp-cfg-%d", i)
			ws, pod, pwSec := makeRestartGenDrainWorkspace(t, name)
			r, _ := reconcilerForDrain(t, ws, pod, pwSec)
			r.SessionDrain = tc.bounds
			requeue := reconcileDrain(t, r, context.Background(), name)
			if tc.proceeds {
				assert.Zero(t, requeue)
				assert.False(t, podExists(t, r, pod.Name))
			} else {
				assert.Equal(t, drainPollInterval, requeue)
				assert.True(t, podExists(t, r, pod.Name))
			}
		})
	}

	t.Run("configured cap bounds a progressing turn", func(t *testing.T) {
		stub := &statuszStub{resp: busyActivityStatusz(0)}
		startStatuszAgent(t, stub)
		ws, pod, pwSec := makeRestartGenDrainWorkspace(t, "ws-dp-cfg-cap")
		r, _ := reconcilerForDrain(t, ws, pod, pwSec)
		r.SessionDrain = SessionDrainBounds{MaxWait: 10 * time.Minute}
		require.Equal(t, drainPollInterval, reconcileDrain(t, r, context.Background(), ws.Name))
		agePastWindow(t, r, ws, 10*time.Minute)
		stub.set(busyActivityStatusz(0))
		assert.Zero(t, reconcileDrain(t, r, context.Background(), ws.Name))
		assert.False(t, podExists(t, r, pod.Name))
	})
}

// A pre-field agentd (no activity_ages) cannot see a long silent tool
// call: the short window does not apply — the drain keeps the pre-change
// coarse behavior bounded by the cap.
func TestDrainProgress_LegacyPodKeepsCoarseBound(t *testing.T) {
	stub := &statuszStub{resp: busyStatusz(100)}
	startStatuszAgent(t, stub)
	ws, pod, pwSec := makeRestartGenDrainWorkspace(t, "ws-dp-legacy")
	r, _ := reconcilerForDrain(t, ws, pod, pwSec)
	ctx := context.Background()

	require.Equal(t, drainPollInterval, reconcileDrain(t, r, ctx, ws.Name))
	agePastWindow(t, r, ws, 2*defaultDrainNoProgressWindow)
	assert.Equal(t, drainPollInterval, reconcileDrain(t, r, ctx, ws.Name),
		"without the fine signal the no-progress window must not cut the turn")
	assert.True(t, podExists(t, r, pod.Name))
}

// A drain that ends because the sessions went idle logs all_idle once.
func TestDrainProgress_IdleEndLogsAllIdle(t *testing.T) {
	stub := &statuszStub{resp: busyActivityStatusz(0)}
	startStatuszAgent(t, stub)
	ws, pod, pwSec := makeRestartGenDrainWorkspace(t, "ws-dp-idle")
	r, _ := reconcilerForDrain(t, ws, pod, pwSec)
	sink := &drainLogSink{}
	ctx := sink.ctx()

	require.Equal(t, drainPollInterval, reconcileDrain(t, r, ctx, ws.Name))
	stub.set(idleStatusz())
	assert.Zero(t, reconcileDrain(t, r, ctx, ws.Name))
	assert.False(t, podExists(t, r, pod.Name))
	require.Len(t, sink.drainEnded(), 1)
	assert.Contains(t, sink.drainEnded()[0], `"outcome"="all_idle"`)
}

// A fail-open (unreachable agentd) logs failed_open once.
func TestDrainProgress_FailOpenLogsReason(t *testing.T) {
	startClosedPort(t)
	ws, pod, pwSec := makeRestartGenDrainWorkspace(t, "ws-dp-dead")
	r, _ := reconcilerForDrain(t, ws, pod, pwSec)
	sink := &drainLogSink{}

	assert.Zero(t, reconcileDrain(t, r, sink.ctx(), ws.Name))
	assert.False(t, podExists(t, r, pod.Name))
	require.Len(t, sink.drainEnded(), 1)
	assert.Contains(t, sink.drainEnded()[0], `"outcome"="failed_open"`)
}
