// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workflows

// Settings audit S6 (F12): workflows.workspaceActivationTimeoutSec and
// workflows.maxRunDurationSec had no reader — activation was a hard-coded
// 120s at three sites and runs had no deadline at all. These pins drive
// the engine through a settings seam with the same GetInt(ctx, key)
// contract as *settings.InstanceService, read per run / per fire.

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/types"
	wf "github.com/lenaxia/llmsafespaces/pkg/workflows"
)

type fakeEngineSettings struct {
	mu    sync.Mutex
	ints  map[string]int
	err   error
	reads []string
}

func (f *fakeEngineSettings) GetInt(_ context.Context, key string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads = append(f.reads, key)
	if f.err != nil {
		return 0, f.err
	}
	v, ok := f.ints[key]
	if !ok {
		return 0, errors.New("unknown instance setting key")
	}
	return v, nil
}

// timeoutRecordingActivator records every EnsureActive timeout and can
// fail the first N calls (the on-missing-create second call).
type timeoutRecordingActivator struct {
	mu        sync.Mutex
	timeouts  []time.Duration
	failFirst int
}

func (a *timeoutRecordingActivator) EnsureActive(_ context.Context, _ string, timeout time.Duration) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.timeouts = append(a.timeouts, timeout)
	if len(a.timeouts) <= a.failFirst {
		return "", errors.New("workspace ws-gone not found")
	}
	return "10.0.0.1", nil
}

func TestReconciler_ActivationTimeout_FromSetting(t *testing.T) {
	store := newMockStore()
	agentd := newMockAgentd()
	store.addRun("run-at", "wf-1", "ws-1", linearSpec(), json.RawMessage(`{}`), "")
	act := &timeoutRecordingActivator{}
	cfg := &fakeEngineSettings{ints: map[string]int{settingWorkflowsActivationTimeout: 45, settingWorkflowsMaxRunDuration: 3600}}
	rec := &Reconciler{Store: store, AgentdClient: agentd, Activator: act, Logger: noopLogger{}, Settings: cfg}
	rec.canceledRuns = map[string]struct{}{}
	runEngine(t, rec, store)

	if len(act.timeouts) != 1 || act.timeouts[0] != 45*time.Second {
		t.Fatalf("activation timeouts = %v, want [45s] from workflows.workspaceActivationTimeoutSec", act.timeouts)
	}
	if store.statuses["run-at"] != types.RunStatusSucceeded {
		t.Errorf("status = %s, want succeeded", store.statuses["run-at"])
	}
}

// The on-missing-create retry is the second activation site; it must use
// the same live value.
func TestReconciler_ActivationTimeout_OnMissingCreateRetryUsesSetting(t *testing.T) {
	store := newMockStore()
	store.wfPolicies["wf-c"] = types.OnMissingCreate
	store.addRun("run-c", "wf-c", "ws-gone", linearSpec(), json.RawMessage(`{}`), "")
	act := &timeoutRecordingActivator{failFirst: 1}
	cfg := &fakeEngineSettings{ints: map[string]int{settingWorkflowsActivationTimeout: 300, settingWorkflowsMaxRunDuration: 3600}}
	rec := &Reconciler{Store: store, AgentdClient: newMockAgentd(), Activator: act, Logger: noopLogger{},
		WorkspaceCreator: &mockWorkspaceCreator{returnID: "ws-new"}, Settings: cfg}
	rec.canceledRuns = map[string]struct{}{}
	runEngine(t, rec, store)

	if len(act.timeouts) != 2 || act.timeouts[0] != 300*time.Second || act.timeouts[1] != 300*time.Second {
		t.Fatalf("activation timeouts = %v, want [5m0s 5m0s]", act.timeouts)
	}
}

// Unhappy: a settings read failure or an unwired seam keeps the historical
// 120s (the schema default) — activation never becomes unbounded or zero.
func TestReconciler_ActivationTimeout_FallsBackTo120s(t *testing.T) {
	for name, s := range map[string]EngineSettings{
		"nil seam":   nil,
		"read error": &fakeEngineSettings{err: errors.New("db down")},
		"zero value": &fakeEngineSettings{ints: map[string]int{settingWorkflowsActivationTimeout: 0, settingWorkflowsMaxRunDuration: 0}},
	} {
		t.Run(name, func(t *testing.T) {
			store := newMockStore()
			store.addRun("run-fb", "wf-1", "ws-1", linearSpec(), json.RawMessage(`{}`), "")
			act := &timeoutRecordingActivator{}
			rec := &Reconciler{Store: store, AgentdClient: newMockAgentd(), Activator: act, Logger: noopLogger{}, Settings: s}
			rec.canceledRuns = map[string]struct{}{}
			runEngine(t, rec, store)
			if len(act.timeouts) != 1 || act.timeouts[0] != 120*time.Second {
				t.Fatalf("activation timeouts = %v, want [2m0s]", act.timeouts)
			}
			if store.statuses["run-fb"] != types.RunStatusSucceeded {
				t.Errorf("status = %s, want succeeded (no deadline imposed by a fallback)", store.statuses["run-fb"])
			}
		})
	}
}

func TestScheduler_RoutineActivationTimeout_FromSetting(t *testing.T) {
	store := newMockSchedulerStore()
	due := time.Now().UTC().Add(-5 * time.Second)
	store.triggers = []*wf.TriggerRow{{
		ID: "trig-r", OwnerType: "user", OwnerID: "u1",
		Enabled: true, SourceType: types.TriggerSourceCron,
		SourceConfig: json.RawMessage(`{"expr":"0 * * * *"}`),
		WorkspaceID:  strPtr("ws-1"), Prompt: "hi",
		MemoryMode: types.MemoryNone, CaptureMode: types.CaptureFull, NextFireAt: &due,
	}}
	act := &timeoutRecordingActivator{}
	agentd := newMockAgentd()
	agentd.outputs["routine-agent"] = json.RawMessage(`{"response":"ok"}`)
	cfg := &fakeEngineSettings{ints: map[string]int{settingWorkflowsActivationTimeout: 30}}
	sched := &Scheduler{Store: store, Activator: act, AgentdClient: agentd, Logger: noopLogger{}, TickInterval: 30 * time.Second, Settings: cfg}
	sched.tick(context.Background(), noopLogger{}, 10)

	if len(act.timeouts) != 1 || act.timeouts[0] != 30*time.Second {
		t.Fatalf("routine activation timeouts = %v, want [30s]", act.timeouts)
	}
}

// blockingAgentd blocks every Execute until its ctx ends — a node that
// outlives the run deadline.
type blockingAgentd struct{ calls int }

func (b *blockingAgentd) Execute(ctx context.Context, _, _ string, _ *NodeExecRequest) (*NodeExecResponse, error) {
	b.calls++
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestReconciler_MaxRunDuration_TimesOutRun(t *testing.T) {
	store := newMockStore()
	store.addRun("run-slow", "wf-1", "ws-1", linearSpec(), json.RawMessage(`{}`), "trig-slow")
	store.triggers["trig-slow"] = &wf.TriggerRow{ID: "trig-slow", Enabled: true}
	agentd := &blockingAgentd{}
	cfg := &fakeEngineSettings{ints: map[string]int{settingWorkflowsActivationTimeout: 120, settingWorkflowsMaxRunDuration: 1}}
	rec := &Reconciler{Store: store, AgentdClient: agentd, Activator: &mockActivator{}, Logger: noopLogger{}, Settings: cfg}
	rec.canceledRuns = map[string]struct{}{}

	start := time.Now()
	runEngine(t, rec, store)
	if el := time.Since(start); el > 10*time.Second {
		t.Fatalf("run took %s — the 1s deadline did not bind", el)
	}
	if store.statuses["run-slow"] != types.RunStatusTimedOut {
		t.Fatalf("status = %s, want timed_out", store.statuses["run-slow"])
	}
	if store.runErrCodes["run-slow"] != types.RunErrorCodeTimedOut {
		t.Errorf("error code = %q, want %q", store.runErrCodes["run-slow"], types.RunErrorCodeTimedOut)
	}
	if agentd.calls != 1 {
		t.Errorf("agentd calls = %d, want 1 (no node starts after the deadline)", agentd.calls)
	}
	// A timed-out run is a failed fire: the trigger's failure accounting runs.
	if store.triggerFail["trig-slow"] != 1 {
		t.Errorf("trigger failures = %d, want 1", store.triggerFail["trig-slow"])
	}
}

// The deadline is the setting, not a constant: a generous value lets a
// normal run succeed (happy path with the seam wired).
func TestReconciler_MaxRunDuration_GenerousDeadlineSucceeds(t *testing.T) {
	store := newMockStore()
	agentd := newMockAgentd()
	agentd.outputs["start"] = json.RawMessage(`{"x":1}`)
	agentd.outputs["end"] = json.RawMessage(`{"ok":true}`)
	store.addRun("run-ok", "wf-1", "ws-1", linearSpec(), json.RawMessage(`{}`), "")
	cfg := &fakeEngineSettings{ints: map[string]int{settingWorkflowsActivationTimeout: 120, settingWorkflowsMaxRunDuration: 3600}}
	rec := &Reconciler{Store: store, AgentdClient: agentd, Activator: &mockActivator{}, Logger: noopLogger{}, Settings: cfg}
	rec.canceledRuns = map[string]struct{}{}
	runEngine(t, rec, store)
	if store.statuses["run-ok"] != types.RunStatusSucceeded {
		t.Fatalf("status = %s, want succeeded", store.statuses["run-ok"])
	}
	seen := map[string]bool{}
	for _, k := range cfg.reads {
		seen[k] = true
	}
	if !seen[settingWorkflowsMaxRunDuration] || !seen[settingWorkflowsActivationTimeout] {
		t.Errorf("settings reads = %v, want both workflow keys read per run", cfg.reads)
	}
}

// The key constants are the schema keys (a typo would read the schema's
// "unknown key" error and silently fall back).
func TestEngineSettingKeys(t *testing.T) {
	if settingWorkflowsActivationTimeout != "workflows.workspaceActivationTimeoutSec" {
		t.Error(settingWorkflowsActivationTimeout)
	}
	if settingWorkflowsMaxRunDuration != "workflows.maxRunDurationSec" {
		t.Error(settingWorkflowsMaxRunDuration)
	}
}
