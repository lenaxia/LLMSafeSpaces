// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workflows

// engine_run_failure_autodisable_test.go — the run-failure auto-disable
// pins (born-red on main; the 2026-12-12 live fire-storm, REPORT.md Bug 1).
//
// The live reproduction: an every-minute cron trigger wired to a workflow
// whose script fails, autoDisableAfter=2, fired indefinitely —
// consecutiveFailures climbed (4 observed) while the trigger stayed
// enabled and kept minting a failing run (workspace activation included)
// every minute. Root cause: Reconciler.failRun incremented
// IncrementTriggerFailures but never consulted the threshold and never
// called DisableTrigger — the #1454 consolidation missed this fifth
// accounting site, so the #1834 "run minted before the auto-disable"
// defense in executeRun could never arm for run-failure storms (nothing
// ever disables on that path).
//
// These pins hold the whole contract:
//
//  1. TABLE: for EVERY run-failure error class that can flow through
//     failRun (node_failed incl. its script_failed / script_output_invalid
//     classified detail, workspace_unavailable, validation_error), a
//     trigger at autoDisableAfter=2 is disabled after exactly 2
//     consecutive failures — not after 1 — and the run itself still lands
//     failed with its own error class intact (the accounting never
//     launders the run's status).
//  2. RESET: a success between failures resets the consecutive count —
//     fail/succeed/fail leaves the trigger armed, the next failure trips
//     the breaker (2 consecutive, not 2 lifetime).
//  3. STORM (integration-shaped, one store behind BOTH the Scheduler mint
//     and the Reconciler execute — the production wiring): two failed
//     runs flip enabled=false; the next scheduler tick mints NO new fire;
//     a run minted before the disable is canceled with reason
//     trigger_disabled and its fire row marked skipped (#1834's gate,
//     now reachable), with zero node dispatches for the residue.

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/types"
	wf "github.com/lenaxia/llmsafespaces/pkg/workflows"
)

// --- mockStore's DisableTrigger (the fix's store seam) ---

// disabled mirrors DisableTrigger's store-parity call count; the row's
// Enabled flag flip (the #1834 executeRun gate's read) lands on the
// triggers map's row itself, exactly like pkg/workflows/store.go's
// UPDATE triggers SET enabled=false.
func (m *mockStore) DisableTrigger(_ context.Context, triggerID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.disabled == nil {
		m.disabled = make(map[string]int)
	}
	m.disabled[triggerID]++
	if t, ok := m.triggers[triggerID]; ok {
		t.Enabled = false
	}
	return nil
}

func (m *mockStore) DisableTriggerWithReason(ctx context.Context, triggerID, _ string) error {
	return m.DisableTrigger(ctx, triggerID)
}

// --- 1. the table: every run-failure error class disarms at threshold ---

type failRunRow struct {
	name      string
	errorCode string // the run's own failure class (must survive the accounting)
	// detailWant, when set, must appear in the run's error envelope —
	// the classified sub-code riding the detail (script_failed /
	// script_output_invalid inside node_failed).
	detailWant string
	// spec is the run's snapshot for the class's failure leg.
	spec json.RawMessage
	// wire builds the failing engine for the class.
	wire func(store *mockStore, agentd *mockAgentd) *Reconciler
}

func TestReconciler_RunFailureAutoDisables_EveryErrorClass(t *testing.T) {
	const trigID = "trig-failrun"
	rows := []failRunRow{
		{
			name:       "node_failed with script_failed detail (agentd 200 error envelope)",
			errorCode:  types.RunErrorCodeNodeFailed,
			detailWant: types.RunErrorCodeScriptFailed,
			spec:       linearSpec(),
			wire: func(store *mockStore, agentd *mockAgentd) *Reconciler {
				agentd.errCodes["start"] = types.RunErrorCodeScriptFailed
				agentd.errDetails["start"] = "opencode returned 500"
				return &Reconciler{Store: store, AgentdClient: agentd, Activator: &mockActivator{}, Logger: noopLogger{}}
			},
		},
		{
			name:       "node_failed with script_output_invalid detail (non-object handler return)",
			errorCode:  types.RunErrorCodeNodeFailed,
			detailWant: types.RunErrorCodeScriptOutputInvalid,
			spec:       linearSpec(),
			wire: func(store *mockStore, agentd *mockAgentd) *Reconciler {
				agentd.errCodes["start"] = types.RunErrorCodeScriptOutputInvalid
				agentd.errDetails["start"] = "handler returned non-object JSON: \"boom\""
				return &Reconciler{Store: store, AgentdClient: agentd, Activator: &mockActivator{}, Logger: noopLogger{}}
			},
		},
		{
			name:      "node_failed transport error (agentd unreachable)",
			errorCode: types.RunErrorCodeNodeFailed,
			spec:      linearSpec(),
			wire: func(store *mockStore, agentd *mockAgentd) *Reconciler {
				agentd.errors["start"] = fmt.Errorf("connection refused")
				return &Reconciler{Store: store, AgentdClient: agentd, Activator: &mockActivator{}, Logger: noopLogger{}}
			},
		},
		{
			name:      "workspace_unavailable (activation failure)",
			errorCode: types.RunErrorCodeWorkspaceUnavailable,
			spec:      linearSpec(),
			wire: func(store *mockStore, agentd *mockAgentd) *Reconciler {
				return &Reconciler{Store: store, AgentdClient: agentd, Activator: &mockActivator{fail: true}, Logger: noopLogger{}}
			},
		},
		{
			name:      "validation_error (spec snapshot does not parse)",
			errorCode: types.RunErrorCodeValidationError,
			spec:      json.RawMessage(`{"nodes":[`),
			wire: func(store *mockStore, agentd *mockAgentd) *Reconciler {
				return &Reconciler{Store: store, AgentdClient: agentd, Activator: &mockActivator{}, Logger: noopLogger{}}
			},
		},
	}

	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			store := newMockStore()
			store.triggers[trigID] = &wf.TriggerRow{ID: trigID, Enabled: true, AutoDisableAfter: 2}
			agentd := newMockAgentd()
			rec := row.wire(store, agentd)
			rec.canceledRuns = make(map[string]struct{})

			// Failure 1: the counter climbs, the breaker does NOT trip.
			store.addRun("run-1", "wf-1", "ws-1", row.spec, json.RawMessage(`{}`), trigID)
			runEngine(t, rec, store)
			if got := store.statuses["run-1"]; got != types.RunStatusFailed {
				t.Fatalf("failure 1: run must land failed (its own class, never laundered), got %q", got)
			}
			if got := store.runErrCodes["run-1"]; got != row.errorCode {
				t.Fatalf("failure 1: run error code must be %s, got %q", row.errorCode, got)
			}
			if row.detailWant != "" && !strings.Contains(store.runErrMsgs["run-1"], row.detailWant) {
				t.Fatalf("failure 1: run error detail must carry the classified sub-code %s, got %s", row.detailWant, store.runErrMsgs["run-1"])
			}
			if got := store.triggerFail[trigID]; got != 1 {
				t.Fatalf("failure 1: consecutive failures must be 1, got %d", got)
			}
			if !store.triggers[trigID].Enabled {
				t.Fatal("failure 1: autoDisableAfter=2 must NOT disable the trigger at count 1")
			}
			if got := store.disabled[trigID]; got != 0 {
				t.Fatalf("failure 1: DisableTrigger must not fire yet, got %d calls", got)
			}

			// Failure 2: the breaker trips — exactly at the threshold.
			store.addRun("run-2", "wf-1", "ws-1", row.spec, json.RawMessage(`{}`), trigID)
			runEngine(t, rec, store)
			if got := store.statuses["run-2"]; got != types.RunStatusFailed {
				t.Fatalf("failure 2: run must land failed, got %q", got)
			}
			if got := store.runErrCodes["run-2"]; got != row.errorCode {
				t.Fatalf("failure 2: run error code must be %s, got %q", row.errorCode, got)
			}
			if got := store.triggerFail[trigID]; got != 2 {
				t.Fatalf("failure 2: consecutive failures must be 2, got %d", got)
			}
			if store.triggers[trigID].Enabled {
				t.Fatal("failure 2: run failures must disable the trigger at autoDisableAfter=2 — the live fire-storm (REPORT.md Bug 1) is exactly this arm missing")
			}
			if got := store.disabled[trigID]; got != 1 {
				t.Fatalf("failure 2: DisableTrigger must fire exactly once, got %d calls", got)
			}
		})
	}
}

// --- 2. the reset: a success between failures zeroes the count ---

func TestReconciler_RunFailureCount_ResetsOnSuccess(t *testing.T) {
	const trigID = "trig-reset"
	store := newMockStore()
	store.triggers[trigID] = &wf.TriggerRow{ID: trigID, Enabled: true, AutoDisableAfter: 2}
	agentd := newMockAgentd()
	agentd.outputs["start"] = json.RawMessage(`{}`)
	agentd.outputs["end"] = json.RawMessage(`{"ok":true}`)
	rec := &Reconciler{Store: store, AgentdClient: agentd, Activator: &mockActivator{}, Logger: noopLogger{}}
	rec.canceledRuns = make(map[string]struct{})

	flaky := func(on bool) {
		if on {
			agentd.errors["start"] = fmt.Errorf("script boom")
		} else {
			delete(agentd.errors, "start")
		}
	}

	// fail → succeed → fail: the count after the last failure is 1 (the
	// success reset it), so the breaker must NOT trip on the second
	// lifetime failure — consecutive, never lifetime.
	flaky(true)
	store.addRun("run-f1", "wf-1", "ws-1", linearSpec(), json.RawMessage(`{}`), trigID)
	runEngine(t, rec, store)
	flaky(false)
	store.addRun("run-s1", "wf-1", "ws-1", linearSpec(), json.RawMessage(`{}`), trigID)
	runEngine(t, rec, store)
	if got := store.statuses["run-s1"]; got != types.RunStatusSucceeded {
		t.Fatalf("the interleaved run must succeed, got %q", got)
	}
	if got := store.triggerFail[trigID]; got != 0 {
		t.Fatalf("a success must reset the consecutive count to 0, got %d", got)
	}
	flaky(true)
	store.addRun("run-f2", "wf-1", "ws-1", linearSpec(), json.RawMessage(`{}`), trigID)
	runEngine(t, rec, store)
	if got := store.triggerFail[trigID]; got != 1 {
		t.Fatalf("after reset, one new failure must count 1, got %d", got)
	}
	if !store.triggers[trigID].Enabled {
		t.Fatal("fail/succeed/fail must leave the trigger armed — the count is consecutive, not lifetime")
	}

	// One more failure: 2 consecutive → the breaker trips.
	store.addRun("run-f3", "wf-1", "ws-1", linearSpec(), json.RawMessage(`{}`), trigID)
	runEngine(t, rec, store)
	if got := store.triggerFail[trigID]; got != 2 {
		t.Fatalf("the second consecutive failure must count 2, got %d", got)
	}
	if store.triggers[trigID].Enabled {
		t.Fatal("two consecutive failures after a reset must disable the trigger")
	}
}

// --- 3. the storm: one store behind the Scheduler mint and the ---
// ---    Reconciler execute — the loop breaks end to end          ---

// stormStore is the integration-shaped fake: the SAME trigger/run/fire
// state behind both engine halves, exactly the production wiring
// (app.go wires Scheduler and Reconciler over one concrete store). It
// embeds the reconciler mock and adds the scheduler-side verbs the mint
// path needs; CreateWorkflowRunWithFire carries the real store's
// run↔fire linkage (store.go: run.TriggerFireID = &fire.ID) so the
// #1834 audit mirror is exercisable, and keeps the minted run pointers
// for per-run assertions after the reconciler drains the claim queue.
type stormStore struct {
	*mockStore
	workflows map[string]*wf.WorkflowRow
	fires     []*wf.TriggerFireRow
	minted    []*wf.WorkflowRunRow
}

func newStormStore() *stormStore {
	return &stormStore{mockStore: newMockStore(), workflows: make(map[string]*wf.WorkflowRow)}
}

func (s *stormStore) ClaimDueCronTriggers(_ context.Context, now time.Time, _ int, nextFireFn func(*wf.TriggerRow) time.Time) ([]*wf.TriggerRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := make([]string, 0, len(s.triggers))
	for id := range s.triggers {
		ids = append(ids, id)
	}
	sort.Strings(ids) // deterministic claim order
	var out []*wf.TriggerRow
	for _, id := range ids {
		t := s.triggers[id]
		// Store parity: only DUE, ENABLED, CRON-sourced triggers claim.
		if t.SourceType != types.TriggerSourceCron || !t.Enabled {
			continue
		}
		if t.NextFireAt == nil || t.NextFireAt.After(now) {
			continue
		}
		if nextFireFn != nil {
			_ = nextFireFn(t)
		}
		out = append(out, t)
	}
	return out, nil
}

func (s *stormStore) ListPendingRoutineFires(_ context.Context, _ int) ([]*wf.TriggerFireRow, error) {
	return nil, nil
}

func (s *stormStore) GetWorkflow(_ context.Context, _, _, workflowID string) (*wf.WorkflowRow, error) {
	if row, ok := s.workflows[workflowID]; ok {
		return row, nil
	}
	return nil, wf.ErrNotFound
}

func (s *stormStore) CreateWorkflowRunWithFire(_ context.Context, fire *wf.TriggerFireRow, run *wf.WorkflowRunRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Store parity (pkg/workflows/store.go CreateWorkflowRunWithFire):
	// the run carries the fire id — the linkage the #1834 fire mirror
	// reads.
	run.TriggerFireID = &fire.ID
	s.fires = append(s.fires, fire)
	s.minted = append(s.minted, run)
	s.claimed = append(s.claimed, run)
	return nil
}

func (s *stormStore) CreateTriggerFire(_ context.Context, row *wf.TriggerFireRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fires = append(s.fires, row)
	return nil
}

// UpdateTriggerFireAction is inherited from the embedded mockStore (its
// capture + terminal-sticky guard): the fire-mirror verbs are one seam
// now — the storm wiring's run failures land their typed errors on the
// minted fire rows like production.

func (s *stormStore) nodeRunsCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.nodeRuns)
}

func TestRunFailureStorm_AutoDisableBreaksTheLoop(t *testing.T) {
	const trigID = "trig-storm"
	store := newStormStore()
	due := time.Now().UTC().Add(-2 * time.Second)
	store.triggers[trigID] = &wf.TriggerRow{
		ID: trigID, OwnerType: "user", OwnerID: "u1",
		Enabled: true, SourceType: types.TriggerSourceCron,
		SourceConfig:     json.RawMessage(`{"expr":"* * * * *","tz":"UTC"}`),
		WorkflowID:       strPtr("wf-storm"),
		AutoDisableAfter: 2, NextFireAt: &due,
	}
	store.workflows["wf-storm"] = &wf.WorkflowRow{
		ID: "wf-storm", OwnerType: "user", OwnerID: "u1",
		SpecJSON: linearSpec(), TargetWorkspaceID: strPtr("ws-storm"),
	}
	agentd := newMockAgentd()
	agentd.errors["start"] = fmt.Errorf("script boom") // the failing script node
	sched := &Scheduler{Store: store, Activator: &mockActivator{}, AgentdClient: agentd, Logger: noopLogger{}, TickInterval: 30 * time.Second}
	rec := &Reconciler{Store: store, AgentdClient: agentd, Activator: &mockActivator{}, Logger: noopLogger{}}
	rec.canceledRuns = make(map[string]struct{})

	// The storm's mint side: three ticks while the trigger is still
	// enabled mint three fires + three queued runs (the live
	// reproduction's shape — every minute, a new failing run, workspace
	// activation included).
	for i := 0; i < 3; i++ {
		sched.tick(context.Background(), noopLogger{}, 10)
	}
	if got := len(store.fires); got != 3 {
		t.Fatalf("the armed trigger must mint a fire per tick, got %d", got)
	}
	if got := len(store.minted); got != 3 {
		t.Fatalf("the armed trigger must mint a run per tick, got %d", got)
	}

	// The execute side drains the queue in claim order: run 1 fails
	// (count 1), run 2 fails (count 2 → DISABLE), run 3 — minted BEFORE
	// the disable — is canceled by the #1834 gate with the named reason
	// and its fire row skipped, never dispatched.

	runEngine(t, rec, store.mockStore)

	if got := store.triggerFail[trigID]; got != 2 {
		t.Fatalf("exactly 2 failures must be accounted (the residue run absorbs, never fails), got %d", got)
	}
	if store.triggers[trigID].Enabled {
		t.Fatal("the trigger must be disabled after 2 consecutive failed runs (autoDisableAfter=2)")
	}
	// Runs 1+2 fail with the storm's own class; the residue cancels.
	for i, run := range store.minted[:2] {
		if got := store.statuses[run.ID]; got != types.RunStatusFailed {
			t.Fatalf("minted run %d must fail, got %q", i+1, got)
		}
		if got := store.runErrCodes[run.ID]; got != types.RunErrorCodeNodeFailed {
			t.Fatalf("minted run %d must fail node_failed, got %q", i+1, got)
		}
	}
	residue := store.minted[2]
	if got := store.statuses[residue.ID]; got != types.RunStatusCanceled {
		t.Fatalf("the pre-disable minted run must cancel, got %q", got)
	}
	if got := store.runErrCodes[residue.ID]; got != types.RunErrorCodeCanceled {
		t.Fatalf("the residue run's error code must be canceled, got %q", got)
	}
	if got := store.runErrMsgs[residue.ID]; !strings.Contains(got, "trigger_disabled") {
		t.Fatalf("the residue run's cancel must name its reason trigger_disabled, got %s", got)
	}
	if fireID := *residue.TriggerFireID; store.fireStatuses[fireID] != "skipped" || !strings.Contains(string(store.fireResults[fireID]), "trigger_disabled") {
		t.Fatalf("the residue run's fire row must be marked skipped with the trigger_disabled reason (the #1834 audit mirror), got status=%q result=%s",
			store.fireStatuses[fireID], store.fireResults[fireID])
	}
	if got := store.nodeRunsCount(); got != 2 {
		t.Fatalf("runs 1+2 dispatch their failing node; the residue run must dispatch ZERO nodes, got %d", got)
	}
	if calls := agentd.callNodeIDs(); len(calls) != 2 {
		t.Fatalf("the residue run must never reach agentd, dispatched %v", calls)
	}

	// The next scheduler tick: the disabled trigger mints NO new fire
	// and NO new run — the storm is broken at the source.
	sched.tick(context.Background(), noopLogger{}, 10)
	if got := len(store.fires); got != 3 {
		t.Fatalf("a disabled trigger must mint no new fire on the next tick, got %d fires", got)
	}
	if got := len(store.claimed); got != 0 {
		t.Fatalf("a disabled trigger must mint no new run on the next tick, got %d queued", got)
	}
}
