// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workflows

// engine_fire_terminal_status_test.go — the workflow-target fire
// terminal-status pins (born-red on main; tsk-suave-corridor-loses,
// REPORT.md §C bug 4).
//
// Live-observed 2026-12-12: for workflow-target fires (cron or webhook →
// run_workflow) the fire row stayed at status "fired" forever — whether
// the run succeeded OR failed. The run's outcome was visible only in
// workflow_runs (and the trigger's consecutiveFailures counter); the
// fire-status transition hooks existed on the engine's store seam
// (UpdateTriggerFireResult) — run failure just never called them with a
// terminal status. Routine fires had the full terminal vocabulary
// (delivered/skipped/failed); workflow fires had none.
//
// The pins, in the story's order:
//
//  1. TABLE: fire status after run success (delivered), after run
//     failure per error class (failed + the typed error — code +
//     message — in actionResult), after trigger-disabled cancel
//     (skipped — the #1834 residue gate's path, kept as-is).
//  2. EXACTLY-ONCE: a run with node retries, and a re-driven run,
//     update the SAME fire row once — no duplicate terminal write, no
//     clobber of the first terminal outcome by a re-drive that lands a
//     different one (neither row may flip: both are terminal-absorbing, audit L1).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/types"
	wf "github.com/lenaxia/llmsafespaces/pkg/workflows"
)

// --- 1. the table: every run outcome drives the fire's terminal status ---

type fireStatusRow struct {
	name string
	// wantStatus is the fire row's terminal status for the outcome.
	wantStatus string
	// wantRunStatus is the run row's own terminal status — the fire
	// mirror must never launder it (the accounting discipline's parity).
	wantRunStatus string
	// wantCode/wantDetail pin the typed run error in the fire's
	// actionResult: {code, error} — byte-shaped like the run's own error
	// envelope, per the workflow-fire convention (create-time failures
	// already carry their payloads there: schema_mismatch violations,
	// the workflow-not-found error).
	wantCode   string
	wantDetail string
	// wantResult pins the RESULT column (the #1834 cancel mirror writes
	// its reason there; failure/success rows carry no result payload).
	wantResult string
	// triggerLive=false drives the #1834 residue gate (a run minted
	// before its trigger's disable).
	triggerLive bool
	spec        json.RawMessage
	wire        func(store *mockStore, agentd *mockAgentd) *Reconciler
}

func TestReconciler_RunOutcomeDrivesFireTerminalStatus(t *testing.T) {
	const trigID = "trig-firestatus"
	rows := []fireStatusRow{
		{
			name: "run failure: node_failed with script_failed detail",
			spec: linearSpec(), wantStatus: "failed", wantRunStatus: types.RunStatusFailed,
			wantCode: types.RunErrorCodeNodeFailed, wantDetail: types.RunErrorCodeScriptFailed,
			triggerLive: true,
			wire: func(store *mockStore, agentd *mockAgentd) *Reconciler {
				agentd.errCodes["start"] = types.RunErrorCodeScriptFailed
				agentd.errDetails["start"] = "opencode returned 500"
				return &Reconciler{Store: store, AgentdClient: agentd, Activator: &mockActivator{}, Logger: noopLogger{}}
			},
		},
		{
			name: "run failure: node_failed with script_output_invalid detail",
			spec: linearSpec(), wantStatus: "failed", wantRunStatus: types.RunStatusFailed,
			wantCode: types.RunErrorCodeNodeFailed, wantDetail: types.RunErrorCodeScriptOutputInvalid,
			triggerLive: true,
			wire: func(store *mockStore, agentd *mockAgentd) *Reconciler {
				agentd.errCodes["start"] = types.RunErrorCodeScriptOutputInvalid
				agentd.errDetails["start"] = "handler returned non-object JSON: \"boom\""
				return &Reconciler{Store: store, AgentdClient: agentd, Activator: &mockActivator{}, Logger: noopLogger{}}
			},
		},
		{
			name: "run failure: node_failed transport error",
			spec: linearSpec(), wantStatus: "failed", wantRunStatus: types.RunStatusFailed,
			wantCode: types.RunErrorCodeNodeFailed, wantDetail: "connection refused",
			triggerLive: true,
			wire: func(store *mockStore, agentd *mockAgentd) *Reconciler {
				agentd.errors["start"] = fmt.Errorf("connection refused")
				return &Reconciler{Store: store, AgentdClient: agentd, Activator: &mockActivator{}, Logger: noopLogger{}}
			},
		},
		{
			name: "run failure: workspace_unavailable",
			spec: linearSpec(), wantStatus: "failed", wantRunStatus: types.RunStatusFailed,
			wantCode: types.RunErrorCodeWorkspaceUnavailable, wantDetail: "workspace activation failed",
			triggerLive: true,
			wire: func(store *mockStore, agentd *mockAgentd) *Reconciler {
				return &Reconciler{Store: store, AgentdClient: agentd, Activator: &mockActivator{fail: true}, Logger: noopLogger{}}
			},
		},
		{
			name: "run failure: validation_error (spec snapshot does not parse)",
			spec: json.RawMessage(`{"nodes":[`), wantStatus: "failed", wantRunStatus: types.RunStatusFailed,
			wantCode: types.RunErrorCodeValidationError, wantDetail: "cannot parse spec",
			triggerLive: true,
			wire: func(store *mockStore, agentd *mockAgentd) *Reconciler {
				return &Reconciler{Store: store, AgentdClient: agentd, Activator: &mockActivator{}, Logger: noopLogger{}}
			},
		},
		{
			name: "run success: delivered (the routine vocabulary's success status)",
			spec: linearSpec(), wantStatus: "delivered", wantRunStatus: types.RunStatusSucceeded,
			triggerLive: true,
			wire: func(store *mockStore, agentd *mockAgentd) *Reconciler {
				agentd.outputs["start"] = json.RawMessage(`{"x":1}`)
				agentd.outputs["end"] = json.RawMessage(`{"result":"done"}`)
				return &Reconciler{Store: store, AgentdClient: agentd, Activator: &mockActivator{}, Logger: noopLogger{}}
			},
		},
		{
			name: "trigger-disabled cancel: skipped (the #1834 residue gate, kept)",
			spec: linearSpec(), wantStatus: "skipped", wantRunStatus: types.RunStatusCanceled,
			wantResult:  "trigger_disabled",
			triggerLive: false,
			wire: func(store *mockStore, agentd *mockAgentd) *Reconciler {
				return &Reconciler{Store: store, AgentdClient: agentd, Activator: &mockActivator{}, Logger: noopLogger{}}
			},
		},
	}

	for i, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			store := newMockStore()
			store.triggers[trigID] = &wf.TriggerRow{ID: trigID, Enabled: row.triggerLive, AutoDisableAfter: 100}
			agentd := newMockAgentd()
			rec := row.wire(store, agentd)
			rec.canceledRuns = make(map[string]struct{})

			// The mint shape both fire paths produce (scheduler cron +
			// webhook receiver): a queued run whose TriggerFireID links
			// it to its fire row (CreateWorkflowRunWithFire's linkage).
			fireID := fmt.Sprintf("fire-status-%d", i)
			run := store.addRun("run-firestatus", "wf-1", "ws-1", row.spec, json.RawMessage(`{}`), trigID)
			run.TriggerFireID = &fireID

			runEngine(t, rec, store)

			if got := store.fireStatuses[fireID]; got != row.wantStatus {
				t.Fatalf("fire status: got %q, want %q — the fire row must reach a terminal status when its run does", got, row.wantStatus)
			}
			if got := store.statuses["run-firestatus"]; got != row.wantRunStatus {
				t.Fatalf("run status: got %q, want %q — the fire mirror must never launder the run's own outcome", got, row.wantRunStatus)
			}
			if row.wantCode == "" {
				if got := store.fireActions[fireID]; got != nil {
					t.Fatalf("a %s fire carries no action payload, got %s", row.wantStatus, got)
				}
			} else {
				var action struct {
					Code  string `json:"code"`
					Error string `json:"error"`
				}
				if err := json.Unmarshal(store.fireActions[fireID], &action); err != nil {
					t.Fatalf("actionResult must be the typed run error {code, error}, got raw %s (%v)", store.fireActions[fireID], err)
				}
				if action.Code != row.wantCode {
					t.Fatalf("actionResult.code: got %q, want %q", action.Code, row.wantCode)
				}
				if !strings.Contains(action.Error, row.wantDetail) {
					t.Fatalf("actionResult.error must carry the run's classified detail %q, got %q", row.wantDetail, action.Error)
				}
				// The typed error lives in actionResult (the workflow-fire
				// convention); the result column stays untouched — the
				// failed-fire audit shape matches create-time failures.
				if got := store.fireResults[fireID]; got != nil {
					t.Fatalf("a failed fire's result column must stay empty (the typed error is the actionResult mirror), got %s", got)
				}
			}
			if row.wantResult != "" {
				if got := string(store.fireResults[fireID]); !strings.Contains(got, row.wantResult) {
					t.Fatalf("fire result must carry %q, got %s", row.wantResult, got)
				}
			}
		})
	}
}

// --- 2. exactly-once: node retries and run re-drives write once ---

// A run whose node retries its way to failure (the whole attempt ladder)
// writes the fire's terminal transition ONCE — failRun is a per-RUN
// outcome, not a per-attempt one.
func TestReconciler_FireTerminal_NodeRetries_WriteOnce(t *testing.T) {
	const trigID = "trig-retry-once"
	store := newMockStore()
	store.triggers[trigID] = &wf.TriggerRow{ID: trigID, Enabled: true, AutoDisableAfter: 100}
	agentd := newMockAgentd()
	agentd.errors["start"] = fmt.Errorf("script boom")
	rec := &Reconciler{Store: store, AgentdClient: agentd, Activator: &mockActivator{}, Logger: noopLogger{}}
	rec.canceledRuns = make(map[string]struct{})

	spec := json.RawMessage(`{"nodes":[{"id":"start","type":"script","data":{"language":"python","handler":"x"},"maxAttempts":3}],"edges":[]}`)
	fireID := "fire-retry-once"
	run := store.addRun("run-retry-once", "wf-1", "ws-1", spec, json.RawMessage(`{}`), trigID)
	run.TriggerFireID = &fireID

	runEngine(t, rec, store)

	if got := len(agentd.callNodeIDs()); got != 3 {
		t.Fatalf("the node must exhaust its 3 attempts, got %d dispatches", got)
	}
	if got := store.fireResultWrites[fireID]; got != 1 {
		t.Fatalf("node retries must not multiply the fire's terminal write, got %d", got)
	}
	if got := store.fireActionWrites[fireID]; got != 1 {
		t.Fatalf("node retries must not multiply the fire's action write, got %d", got)
	}
	if got := store.fireStatuses[fireID]; got != "failed" {
		t.Fatalf("the retried-then-failed run's fire must be failed, got %q", got)
	}
}

// A re-driven run (the same run row claimed and executed twice — the
// crash-recovery/requeue/replica-race shape) updates the SAME fire row
// once: the second drive's writes no-op (the terminal status and its
// action payload are the FIRST drive's), and no second fire row exists.
func TestReconciler_FireTerminal_ReDrivenRun_NoDoubleWrite(t *testing.T) {
	const trigID = "trig-redrive"
	spec := json.RawMessage(`{"nodes":[{"id":"start","type":"script","data":{"language":"python","handler":"x"}}],"edges":[]}`)

	redrive := func(t *testing.T, secondDriveSucceeds bool) {
		t.Helper()
		store := newMockStore()
		store.triggers[trigID] = &wf.TriggerRow{ID: trigID, Enabled: true, AutoDisableAfter: 100}
		agentd := newMockAgentd()
		agentd.errors["start"] = fmt.Errorf("first-drive failure")
		rec := &Reconciler{Store: store, AgentdClient: agentd, Activator: &mockActivator{}, Logger: noopLogger{}}
		rec.canceledRuns = make(map[string]struct{})

		fireID := "fire-redrive"
		run := store.addRun("run-redrive", "wf-1", "ws-1", spec, json.RawMessage(`{}`), trigID)
		run.TriggerFireID = &fireID

		// Drive 1: the run fails — the fire goes terminal (failed) with
		// the typed error.
		runEngine(t, rec, store)
		if got := store.fireStatuses[fireID]; got != "failed" {
			t.Fatalf("drive 1: fire must be failed, got %q", got)
		}
		firstAction := string(store.fireActions[fireID])

		// The re-drive: the run row is claimed again.
		if secondDriveSucceeds {
			delete(agentd.errors, "start")
			agentd.outputs["start"] = json.RawMessage(`{"ok":true}`)
		}
		store.mu.Lock()
		store.claimed = append(store.claimed, run)
		store.mu.Unlock()
		runEngine(t, rec, store)

		// The run row is terminal-absorbing too (audit L1: the store's
		// guarded status UPDATE): the first terminal outcome stands on
		// BOTH rows — a re-drive cannot flip failed to succeeded.
		if got := store.statuses["run-redrive"]; got != types.RunStatusFailed {
			t.Fatalf("re-drive: run status got %q, want %q (terminal is absorbing)", got, types.RunStatusFailed)
		}
		if got := store.fireStatuses[fireID]; got != "failed" {
			t.Fatalf("a re-driven run must not flip the fire's terminal status, got %q (clobbered)", got)
		}
		if got := store.fireResultWrites[fireID]; got != 1 {
			t.Fatalf("the re-drive must not write the fire's terminal transition again, got %d effective writes", got)
		}
		if got := store.fireActionWrites[fireID]; got != 1 {
			t.Fatalf("the re-drive must not rewrite the fire's action payload, got %d effective writes", got)
		}
		if got := string(store.fireActions[fireID]); got != firstAction || !strings.Contains(got, "first-drive failure") {
			t.Fatalf("the fire's action payload must stay the first drive's typed error, got %s", got)
		}
	}

	t.Run("same outcome: second failure no-ops", func(t *testing.T) { redrive(t, false) })
	t.Run("different outcome: success must not clobber failed", func(t *testing.T) { redrive(t, true) })
}

// The scheduler mint side stays honest: a workflow-target fire is minted
// "fired" (non-terminal) and linked to its run — the reconciler's mirror
// is the only writer of its terminal status. The storm store's wiring
// (one store behind both halves) proves the link end to end.
func TestReconciler_FireTerminal_StormWiring_RunFailureFailsTheFire(t *testing.T) {
	const trigID = "trig-storm-fire"
	store := newStormStore()
	due := time.Now().UTC().Add(-2 * time.Second)
	store.triggers[trigID] = &wf.TriggerRow{
		ID: trigID, OwnerType: "user", OwnerID: "u1",
		Enabled: true, SourceType: types.TriggerSourceCron,
		SourceConfig:     json.RawMessage(`{"expr":"* * * * *","tz":"UTC"}`),
		WorkflowID:       strPtr("wf-storm-fire"),
		AutoDisableAfter: 100, NextFireAt: &due,
	}
	store.workflows["wf-storm-fire"] = &wf.WorkflowRow{
		ID: "wf-storm-fire", OwnerType: "user", OwnerID: "u1",
		SpecJSON: linearSpec(), TargetWorkspaceID: strPtr("ws-storm-fire"),
	}
	agentd := newMockAgentd()
	agentd.errors["start"] = fmt.Errorf("script boom")
	sched := &Scheduler{Store: store, Activator: &mockActivator{}, AgentdClient: agentd, Logger: noopLogger{}, TickInterval: 30 * time.Second}
	rec := &Reconciler{Store: store, AgentdClient: agentd, Activator: &mockActivator{}, Logger: noopLogger{}}
	rec.canceledRuns = make(map[string]struct{})

	sched.tick(context.Background(), noopLogger{}, 10)
	if got := len(store.fires); got != 1 {
		t.Fatalf("the armed trigger must mint one fire, got %d", got)
	}
	minted := store.fires[0]
	if minted.Status != "fired" {
		t.Fatalf("a minted workflow fire starts non-terminal, got %q", minted.Status)
	}

	runEngine(t, rec, store.mockStore)

	if got := store.fireStatuses[minted.ID]; got != "failed" {
		t.Fatalf("the failed run's minted fire must end failed, got %q", got)
	}
	if got := len(store.fires); got != 1 {
		t.Fatalf("the run's failure must UPDATE the minted fire row, never mint another, got %d", got)
	}
	var action struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(store.fireActions[minted.ID], &action); err != nil {
		t.Fatalf("the failed fire's actionResult must be the typed run error, got raw %s (%v)", store.fireActions[minted.ID], err)
	}
	if action.Code != types.RunErrorCodeNodeFailed {
		t.Fatalf("actionResult.code: got %q, want node_failed", action.Code)
	}
}

// Audit L1: the cancel API writes `canceled` to the run row while the
// reconciler is mid-run (cross-replica, so the in-memory isCanceled check
// never sees it). When the last node then finishes, the success write is
// refused by the store's terminal guard — the run must stay canceled and
// the success side effects (delivered fire mirror, trigger failure reset)
// must not run. Likewise a node failure after the cancel must not count
// against the trigger's auto-disable breaker.
func TestReconciler_CanceledMidRun_OutcomeNotRecorded(t *testing.T) {
	const trigID = "trig-cancel-midrun"
	for _, nodeFails := range []bool{false, true} {
		t.Run(fmt.Sprintf("nodeFails=%v", nodeFails), func(t *testing.T) {
			store := newMockStore()
			store.triggers[trigID] = &wf.TriggerRow{ID: trigID, Enabled: true, AutoDisableAfter: 100}
			store.triggerFail[trigID] = 2
			agentd := newMockAgentd()
			if nodeFails {
				agentd.errors["end"] = fmt.Errorf("late failure")
			} else {
				agentd.outputs["start"] = json.RawMessage(`{"x":1}`)
				agentd.outputs["end"] = json.RawMessage(`{"result":"done"}`)
			}
			rec := &Reconciler{Store: store, AgentdClient: agentd, Activator: &mockActivator{}, Logger: noopLogger{}}
			rec.canceledRuns = make(map[string]struct{})

			fireID := "fire-cancel-midrun"
			run := store.addRun("run-cancel-midrun", "wf-1", "ws-1", linearSpec(), json.RawMessage(`{}`), trigID)
			run.TriggerFireID = &fireID
			// The cancel API's write, committed while the run is executing.
			store.statuses[run.ID] = types.RunStatusCanceled

			runEngine(t, rec, store)

			if got := store.statuses[run.ID]; got != types.RunStatusCanceled {
				t.Fatalf("run status: got %q, want canceled — a cancel must not be overwritten by the run's late outcome", got)
			}
			if got, ok := store.fireStatuses[fireID]; ok {
				t.Fatalf("the reconciler must not mirror a late outcome onto the fire of a canceled run, got %q", got)
			}
			if got := store.triggerFail[trigID]; got != 2 {
				t.Fatalf("trigger failure count: got %d, want 2 — a canceled run neither resets nor increments the breaker", got)
			}
		})
	}
}

// Audit L4: a run recovered by the orphaned-run sweep is a platform
// failure — its fire is mirrored failed (the audit row goes terminal) but
// the trigger's auto-disable breaker is not charged.
func TestReconciler_OrphanSweep_MirrorsFireWithoutAccounting(t *testing.T) {
	const trigID = "trig-orphan"
	store := newMockStore()
	store.triggers[trigID] = &wf.TriggerRow{ID: trigID, Enabled: true, AutoDisableAfter: 1}
	fireID := "fire-orphan"
	tid := trigID
	store.staleRuns = []*wf.WorkflowRunRow{{ID: "run-orphan", Status: types.RunStatusRunning, TriggerID: &tid, TriggerFireID: &fireID}}
	rec := &Reconciler{Store: store, AgentdClient: newMockAgentd(), Activator: &mockActivator{}, Logger: noopLogger{}}
	rec.canceledRuns = make(map[string]struct{})

	rec.claimAndDispatch(context.Background(), noopLogger{}, make(chan struct{}, 1))

	if got := store.statuses["run-orphan"]; got != types.RunStatusFailed {
		t.Fatalf("run status: got %q, want failed", got)
	}
	if got := store.fireStatuses[fireID]; got != types.TriggerFireFailed {
		t.Fatalf("fire status: got %q, want failed — the orphan's fire must go terminal", got)
	}
	if !strings.Contains(string(store.fireActions[fireID]), types.RunErrorCodeAPIRestart) {
		t.Fatalf("fire action must carry the api_restart cause, got %s", store.fireActions[fireID])
	}
	if got := store.triggerFail[trigID]; got != 0 {
		t.Fatalf("an orphaned run is the platform's failure, not the trigger's: failures=%d", got)
	}
	if store.disabled[trigID] != 0 {
		t.Fatal("the sweep must not trip the trigger's auto-disable")
	}
}

// revokingAgentd simulates the lease being revoked while the first node runs
// (the cancel API's write, or a sibling's sweep), then holds the node open
// long enough for several heartbeats before returning success.
type revokingAgentd struct {
	store    *mockStore
	runID    string
	revokeTo string
	hold     time.Duration
	mu       sync.Mutex
	calls    []string
}

func (a *revokingAgentd) Execute(_ context.Context, _, _ string, req *NodeExecRequest) (*NodeExecResponse, error) {
	a.mu.Lock()
	a.calls = append(a.calls, req.NodeID)
	first := len(a.calls) == 1
	a.mu.Unlock()
	if first {
		a.store.mu.Lock()
		a.store.statuses[a.runID] = a.revokeTo
		a.store.mu.Unlock()
		time.Sleep(a.hold)
	}
	return &NodeExecResponse{Output: json.RawMessage(`{"ok":true}`)}, nil
}

// Audit L4 review r0: the heartbeat's lease-revoked reaction is what stops
// the DRIVING replica after a cross-replica cancel or a sibling's sweep —
// the node loop must stop at the next node boundary.
func TestReconciler_HeartbeatStopsRunWhenLeaseRevoked(t *testing.T) {
	for _, revokeTo := range []string{types.RunStatusCanceled, types.RunStatusFailed} {
		t.Run(revokeTo, func(t *testing.T) {
			store := newMockStore()
			run := store.addRun("run-lease", "wf-1", "ws-1", linearSpec(), json.RawMessage(`{}`), "")
			agentd := &revokingAgentd{store: store, runID: run.ID, revokeTo: revokeTo, hold: 200 * time.Millisecond}
			rec := &Reconciler{Store: store, AgentdClient: agentd, Activator: &mockActivator{}, Logger: noopLogger{},
				RunHeartbeatInterval: 10 * time.Millisecond}
			rec.canceledRuns = make(map[string]struct{})

			runEngine(t, rec, store)

			agentd.mu.Lock()
			defer agentd.mu.Unlock()
			if len(agentd.calls) != 1 {
				t.Fatalf("node dispatches after the lease was revoked: %v — the run must stop at the next node boundary", agentd.calls)
			}
			if got := store.statuses[run.ID]; got == types.RunStatusSucceeded {
				t.Fatalf("a revoked run must not be recorded succeeded, got %q", got)
			}
			if rec.isCanceled(run.ID) {
				t.Fatal("the in-process cancel mark must not outlive the run")
			}
		})
	}
}

// flakyHeartbeatStore fails the first failBeats heartbeats with a transient
// store error (reporting alive=false alongside it, so a regression that reads
// the verdict on the error path is caught too), then delegates to the mock.
type flakyHeartbeatStore struct {
	*mockStore
	failBeats int
	hbMu      sync.Mutex
	beats     int
}

func (s *flakyHeartbeatStore) HeartbeatWorkflowRun(ctx context.Context, runID string) (bool, error) {
	s.hbMu.Lock()
	s.beats++
	n := s.beats
	s.hbMu.Unlock()
	if n <= s.failBeats {
		return false, errors.New("transient: connection reset by peer")
	}
	return s.mockStore.HeartbeatWorkflowRun(ctx, runID)
}

func (s *flakyHeartbeatStore) beatCount() int {
	s.hbMu.Lock()
	defer s.hbMu.Unlock()
	return s.beats
}

// beatGatedAgentd holds the first node open until the store has served more
// than failBeats heartbeats — every injected error, plus at least one
// recovered beat, lands while the run is live — then succeeds.
type beatGatedAgentd struct {
	store *flakyHeartbeatStore
	mu    sync.Mutex
	calls []string
}

func (a *beatGatedAgentd) Execute(_ context.Context, _, _ string, req *NodeExecRequest) (*NodeExecResponse, error) {
	a.mu.Lock()
	a.calls = append(a.calls, req.NodeID)
	first := len(a.calls) == 1
	a.mu.Unlock()
	if first {
		deadline := time.Now().Add(2 * time.Second)
		for a.store.beatCount() <= a.store.failBeats && time.Now().Before(deadline) {
			time.Sleep(2 * time.Millisecond)
		}
	}
	return &NodeExecResponse{Output: json.RawMessage(`{"ok":true}`)}, nil
}

// Audit L4 review r1: a heartbeat that ERRORS is not a death verdict. A
// transient store failure while the run is live must be logged and
// tolerated — only a definitive !alive stops the run. Conflating the two
// branches (error → Cancel) would cancel live runs on any DB blip.
func TestReconciler_HeartbeatErrorDoesNotStopRun(t *testing.T) {
	inner := newMockStore()
	run := inner.addRun("run-flaky-hb", "wf-1", "ws-1", linearSpec(), json.RawMessage(`{}`), "")
	store := &flakyHeartbeatStore{mockStore: inner, failBeats: 3}
	agentd := &beatGatedAgentd{store: store}
	rec := &Reconciler{Store: store, AgentdClient: agentd, Activator: &mockActivator{}, Logger: noopLogger{},
		RunHeartbeatInterval: 5 * time.Millisecond}
	rec.canceledRuns = make(map[string]struct{})

	ctx := context.Background()
	runs, _ := inner.ClaimQueuedRuns(ctx, 10)
	if len(runs) != 1 {
		t.Fatalf("claimed %d runs, want 1", len(runs))
	}
	rec.executeRun(ctx, noopLogger{}, runs[0])

	agentd.mu.Lock()
	defer agentd.mu.Unlock()
	if want := []string{"start", "end"}; !reflect.DeepEqual(agentd.calls, want) {
		t.Fatalf("dispatched %v, want %v — a transient heartbeat error must not stop the run", agentd.calls, want)
	}
	inner.mu.Lock()
	defer inner.mu.Unlock()
	if got := inner.statuses[run.ID]; got != types.RunStatusSucceeded {
		t.Fatalf("run status %q, want %q — heartbeat errors are not a death verdict", got, types.RunStatusSucceeded)
	}
	if rec.isCanceled(run.ID) {
		t.Fatal("a heartbeat error must not leave an in-process cancel mark")
	}
	// Vacuity guard: every injected error and at least one recovered beat
	// must have landed while the run was live.
	if got := store.beatCount(); got <= store.failBeats {
		t.Fatalf("only %d heartbeats observed; the test needs > %d (all injected errors plus a recovery) during the live run", got, store.failBeats)
	}
}
