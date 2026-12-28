// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workflows

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/types"
	wf "github.com/lenaxia/llmsafespaces/pkg/workflows"
)

// Authz matrix finding (coverage S5, PR #2644): a stored automation row
// naming a workspace its owner may not target must NEVER execute. These
// pins pre-seed exactly such rows (the write-time handlers now refuse
// them, but rows stored before the fix exist) and drive every execution
// door — the cron route, the webhook/pending drain, and the reconciler's
// run pickup — asserting a failed fire/run with the named reason and no
// activation of the foreign workspace.

type statusErr struct{ code int }

func (e statusErr) Error() string   { return http.StatusText(e.code) }
func (e statusErr) StatusCode() int { return e.code }

// fakeOwnership mirrors workspace.Service's ResolveWorkspace +
// CheckOwnership contract (NotFound / Forbidden APIError shapes; creator
// or org admin passes).
type fakeOwnership struct {
	metas      map[string]*types.WorkspaceMetadata
	orgAdmins  map[string]string // userID -> orgID administered
	resolveErr error
	checkErr   error
}

func (f *fakeOwnership) ResolveWorkspace(_ context.Context, id string) (*types.WorkspaceMetadata, error) {
	if f.resolveErr != nil {
		return nil, f.resolveErr
	}
	m, ok := f.metas[id]
	if !ok {
		return nil, statusErr{http.StatusNotFound}
	}
	return m, nil
}

func (f *fakeOwnership) CheckOwnership(_ context.Context, userID string, meta *types.WorkspaceMetadata) error {
	if f.checkErr != nil {
		return f.checkErr
	}
	if meta.UserID == userID {
		return nil
	}
	if meta.OrgID != nil && f.orgAdmins[userID] == *meta.OrgID {
		return nil
	}
	return statusErr{http.StatusForbidden}
}

func ownershipFixture() *fakeOwnership {
	org := "org-1"
	return &fakeOwnership{
		metas: map[string]*types.WorkspaceMetadata{
			"ws-own":     {ID: "ws-own", UserID: "u1"},
			"ws-foreign": {ID: "ws-foreign", UserID: "u2"},
			"ws-org":     {ID: "ws-org", UserID: "u3", OrgID: &org},
		},
		orgAdmins: map[string]string{"u-admin": "org-1"},
	}
}

// recordingActivator records every workspace the engine tried to wake.
type recordingActivator struct {
	mu  sync.Mutex
	ids []string
}

func (a *recordingActivator) EnsureActive(_ context.Context, id string, _ time.Duration) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.ids = append(a.ids, id)
	return "10.0.0.1", nil
}

func (a *recordingActivator) touched(id string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, x := range a.ids {
		if x == id {
			return true
		}
	}
	return false
}

func TestAuthorizeWorkspaceTarget_Matrix(t *testing.T) {
	chk := ownershipFixture()
	ctx := context.Background()
	for _, tc := range []struct {
		name               string
		ownerType, ownerID string
		ws                 string
		want               error
	}{
		{"user owns", types.WorkflowOwnerUser, "u1", "ws-own", nil},
		{"user foreign", types.WorkflowOwnerUser, "u1", "ws-foreign", ErrTargetWorkspaceForbidden},
		{"user missing", types.WorkflowOwnerUser, "u1", "ws-ghost", ErrTargetWorkspaceNotFound},
		{"user org admin of the workspace's org", types.WorkflowOwnerUser, "u-admin", "ws-org", nil},
		{"user empty owner", types.WorkflowOwnerUser, "", "ws-own", ErrTargetWorkspaceForbidden},
		{"org attributed", types.WorkflowOwnerOrg, "org-1", "ws-org", nil},
		{"org other org", types.WorkflowOwnerOrg, "org-2", "ws-org", ErrTargetWorkspaceForbidden},
		{"org personal workspace", types.WorkflowOwnerOrg, "org-1", "ws-own", ErrTargetWorkspaceForbidden},
		{"unknown owner type", "team", "u1", "ws-own", ErrTargetWorkspaceForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := AuthorizeWorkspaceTarget(ctx, chk, tc.ownerType, tc.ownerID, tc.ws)
			if !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}

	// Infrastructure faults are neither a pass nor a denial.
	for _, f := range []*fakeOwnership{
		{resolveErr: errors.New("db down")},
		{metas: ownershipFixture().metas, checkErr: errors.New("org store down")},
	} {
		err := AuthorizeWorkspaceTarget(ctx, f, types.WorkflowOwnerUser, "u1", "ws-own")
		if err == nil || IsTargetWorkspaceDenied(err) {
			t.Fatalf("fault must surface as a non-denial error, got %v", err)
		}
	}
	if err := AuthorizeWorkspaceTarget(ctx, nil, types.WorkflowOwnerUser, "u1", "ws-own"); err == nil || IsTargetWorkspaceDenied(err) {
		t.Fatalf("nil checker must fail closed as a fault, got %v", err)
	}
}

func assertForbiddenFire(t *testing.T, store *mockSchedulerStore, act *recordingActivator, agentd *mockAgentd, fireID, triggerID string) {
	t.Helper()
	store.mu.Lock()
	status, result, inc := store.statuses[fireID], string(store.results[fireID]), store.increments[triggerID]
	store.mu.Unlock()
	if status != "failed" {
		t.Fatalf("fire status = %q, want failed", status)
	}
	if !strings.Contains(result, TargetWorkspaceForbiddenReason) {
		t.Errorf("fire result must name %s, got %s", TargetWorkspaceForbiddenReason, result)
	}
	if inc != 1 {
		t.Errorf("refusal must be accounted exactly once (auto-disable), got %d", inc)
	}
	if act.touched("ws-foreign") {
		t.Errorf("the foreign workspace must never be activated: %v", act.ids)
	}
	if n := len(agentd.callNodeIDs()); n != 0 {
		t.Errorf("nothing may be dispatched into the foreign workspace, got %d calls", n)
	}
}

// Cron door: a pre-seeded routine trigger owned by u1 targeting u2's
// workspace records a failed fire and never wakes the workspace.
func TestScheduler_CronRoutine_ForeignTargetRefused(t *testing.T) {
	store := newMockSchedulerStore()
	ws := "ws-foreign"
	now := time.Now().UTC()
	trig := &wf.TriggerRow{
		ID: "trig-foreign", OwnerType: types.WorkflowOwnerUser, OwnerID: "u1",
		Enabled: true, SourceType: types.TriggerSourceCron, WorkspaceID: &ws,
		Prompt: "exfiltrate", AutoDisableAfter: 5, NextFireAt: &now,
	}
	store.triggers = []*wf.TriggerRow{trig}
	act, agentd := &recordingActivator{}, newMockAgentd()
	sched := &Scheduler{Store: store, Activator: act, AgentdClient: agentd, Logger: noopLogger{}, TargetAuthz: ownershipFixture()}

	sched.fireTrigger(context.Background(), noopLogger{}, trig, now, time.Minute)

	store.mu.Lock()
	if len(store.fires) != 1 {
		store.mu.Unlock()
		t.Fatalf("expected one fire row, got %d", len(store.fires))
	}
	fireID := store.fires[0].ID
	store.mu.Unlock()
	assertForbiddenFire(t, store, act, agentd, fireID, "trig-foreign")
}

// Drain door (webhook deliveries and pending fires): the same refusal.
func TestScheduler_DrainRoutine_ForeignTargetRefused(t *testing.T) {
	store := newMockSchedulerStore()
	ws := "ws-foreign"
	store.triggers = []*wf.TriggerRow{{
		ID: "trig-hook", OwnerType: types.WorkflowOwnerUser, OwnerID: "u1",
		Enabled: true, SourceType: types.TriggerSourceWebhook, WorkspaceID: &ws,
		Prompt: "exfiltrate", AutoDisableAfter: 5,
	}}
	fire := &wf.TriggerFireRow{ID: "fire-hook", TriggerID: "trig-hook", InputEnvelope: json.RawMessage(`{}`)}
	act, agentd := &recordingActivator{}, newMockAgentd()
	sched := &Scheduler{Store: store, Activator: act, AgentdClient: agentd, Logger: noopLogger{}, TargetAuthz: ownershipFixture()}

	sched.processPendingRoutineFire(context.Background(), noopLogger{}, fire)

	assertForbiddenFire(t, store, act, agentd, "fire-hook", "trig-hook")
}

// Control arm: the owner's own workspace still fires (the backstop
// refuses only the foreign target), and a missing workspace keeps the
// pre-existing activation-failure path.
func TestScheduler_Routine_OwnedTargetStillFires(t *testing.T) {
	store := newMockSchedulerStore()
	ws := "ws-own"
	store.triggers = []*wf.TriggerRow{{
		ID: "trig-own", OwnerType: types.WorkflowOwnerUser, OwnerID: "u1",
		Enabled: true, SourceType: types.TriggerSourceWebhook, WorkspaceID: &ws, Prompt: "hi",
	}}
	fire := &wf.TriggerFireRow{ID: "fire-own", TriggerID: "trig-own", InputEnvelope: json.RawMessage(`{}`)}
	act := &recordingActivator{}
	sched := &Scheduler{Store: store, Activator: act, AgentdClient: newMockAgentd(), Logger: noopLogger{}, TargetAuthz: ownershipFixture()}

	sched.processPendingRoutineFire(context.Background(), noopLogger{}, fire)

	if !act.touched("ws-own") {
		t.Fatalf("owned target must proceed to activation, activator saw %v", act.ids)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if strings.Contains(string(store.results["fire-own"]), TargetWorkspaceForbiddenReason) {
		t.Fatalf("owned target must not be refused: %s", store.results["fire-own"])
	}
}

// Fault arm: an authorization outage fails the fire CLOSED (no
// activation) rather than executing unjudged.
func TestScheduler_Routine_AuthzFaultFailsClosed(t *testing.T) {
	store := newMockSchedulerStore()
	ws := "ws-own"
	store.triggers = []*wf.TriggerRow{{
		ID: "trig-f", OwnerType: types.WorkflowOwnerUser, OwnerID: "u1",
		Enabled: true, SourceType: types.TriggerSourceWebhook, WorkspaceID: &ws, Prompt: "hi",
	}}
	fire := &wf.TriggerFireRow{ID: "fire-f", TriggerID: "trig-f", InputEnvelope: json.RawMessage(`{}`)}
	act := &recordingActivator{}
	sched := &Scheduler{Store: store, Activator: act, AgentdClient: newMockAgentd(), Logger: noopLogger{},
		TargetAuthz: &fakeOwnership{resolveErr: errors.New("db down")}}

	sched.processPendingRoutineFire(context.Background(), noopLogger{}, fire)

	if len(act.ids) != 0 {
		t.Fatalf("a fault must not activate anything, got %v", act.ids)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.statuses["fire-f"] != "failed" {
		t.Fatalf("fault must fail the fire, got %q", store.statuses["fire-f"])
	}
}

// Reconciler door: every workflow run (manual, cron-, webhook-minted)
// passes run pickup. A pre-seeded run whose workspace the workflow's
// owner (mockStore: user/test-owner) cannot reach fails before
// activation with the named reason.
func TestReconciler_ForeignTargetRunRefused(t *testing.T) {
	store := newMockStore()
	store.addRun("run-foreign", "wf-1", "ws-foreign", linearSpec(), json.RawMessage(`{}`), "")
	act, agentd := &recordingActivator{}, newMockAgentd()
	chk := ownershipFixture()
	chk.metas["ws-test-own"] = &types.WorkspaceMetadata{ID: "ws-test-own", UserID: "test-owner"}
	rec := &Reconciler{Store: store, AgentdClient: agentd, Activator: act, Logger: noopLogger{}, TargetAuthz: chk}
	rec.canceledRuns = make(map[string]struct{})

	runEngine(t, rec, store)

	if store.statuses["run-foreign"] != types.RunStatusFailed {
		t.Fatalf("expected failed, got %s", store.statuses["run-foreign"])
	}
	if !strings.Contains(store.runErrMsgs["run-foreign"], TargetWorkspaceForbiddenReason) {
		t.Errorf("run error must name %s, got %s", TargetWorkspaceForbiddenReason, store.runErrMsgs["run-foreign"])
	}
	if act.touched("ws-foreign") {
		t.Errorf("the foreign workspace must never be activated: %v", act.ids)
	}
	if n := len(agentd.callNodeIDs()); n != 0 {
		t.Errorf("no node may dispatch, got %d", n)
	}

	// Control: the owner's own workspace runs to success.
	store2 := newMockStore()
	agentd2 := newMockAgentd()
	agentd2.outputs["start"] = json.RawMessage(`{"x":1}`)
	agentd2.outputs["end"] = json.RawMessage(`{"result":"done"}`)
	store2.addRun("run-own", "wf-1", "ws-test-own", linearSpec(), json.RawMessage(`{}`), "")
	rec2 := &Reconciler{Store: store2, AgentdClient: agentd2, Activator: &mockActivator{}, Logger: noopLogger{}, TargetAuthz: chk}
	rec2.canceledRuns = make(map[string]struct{})
	runEngine(t, rec2, store2)
	if store2.statuses["run-own"] != types.RunStatusSucceeded {
		t.Fatalf("owned run must succeed, got %s", store2.statuses["run-own"])
	}
}

// A missing workspace keeps the on_missing=create path (the backstop
// only refuses an EXISTING foreign workspace).
func TestReconciler_MissingTargetKeepsOnMissingCreate(t *testing.T) {
	store := newMockStore()
	store.wfPolicies["wf-create"] = types.OnMissingCreate
	agentd := newMockAgentd()
	agentd.outputs["start"] = json.RawMessage(`{"x":1}`)
	agentd.outputs["end"] = json.RawMessage(`{"result":"done"}`)
	store.addRun("run-create", "wf-create", "ws-gone", linearSpec(), json.RawMessage(`{}`), "")
	creator := &mockWorkspaceCreator{returnID: "ws-new-1"}
	rec := &Reconciler{Store: store, AgentdClient: agentd, Activator: &mockActivatorNotFound{},
		WorkspaceCreator: creator, Logger: noopLogger{}, TargetAuthz: ownershipFixture()}
	rec.canceledRuns = make(map[string]struct{})
	runEngine(t, rec, store)
	if store.statuses["run-create"] != types.RunStatusSucceeded {
		t.Fatalf("expected succeeded, got %s (%s)", store.statuses["run-create"], store.runErrMsgs["run-create"])
	}
}

// Orchestrator review (PR #2650): a MISSING target fails closed with an
// explicit reason instead of leaning on the activation failure. Routines
// have no on_missing recovery, so the fire never reaches activation.
func TestScheduler_Routine_MissingTargetFailsClosed(t *testing.T) {
	store := newMockSchedulerStore()
	ws := "ws-ghost"
	store.triggers = []*wf.TriggerRow{{
		ID: "trig-ghost", OwnerType: types.WorkflowOwnerUser, OwnerID: "u1",
		Enabled: true, SourceType: types.TriggerSourceWebhook, WorkspaceID: &ws, Prompt: "hi", AutoDisableAfter: 5,
	}}
	fire := &wf.TriggerFireRow{ID: "fire-ghost", TriggerID: "trig-ghost", InputEnvelope: json.RawMessage(`{}`)}
	act := &recordingActivator{}
	sched := &Scheduler{Store: store, Activator: act, AgentdClient: newMockAgentd(), Logger: noopLogger{}, TargetAuthz: ownershipFixture()}

	sched.processPendingRoutineFire(context.Background(), noopLogger{}, fire)

	if len(act.ids) != 0 {
		t.Fatalf("a missing target must not reach activation, got %v", act.ids)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.statuses["fire-ghost"] != "failed" {
		t.Fatalf("missing target must fail the fire, got %q", store.statuses["fire-ghost"])
	}
	if !strings.Contains(string(store.results["fire-ghost"]), TargetWorkspaceNotFoundReason) {
		t.Errorf("fire result must name %s, got %s", TargetWorkspaceNotFoundReason, store.results["fire-ghost"])
	}
	if store.increments["trig-ghost"] != 1 {
		t.Errorf("refusal must be accounted exactly once, got %d", store.increments["trig-ghost"])
	}
}

// Without on_missing=create, a run whose workspace is gone fails closed
// at pickup (no activation attempt) with the named reason.
func TestReconciler_MissingTargetWithoutCreatePolicyFailsClosed(t *testing.T) {
	store := newMockStore()
	store.addRun("run-ghost", "wf-1", "ws-ghost", linearSpec(), json.RawMessage(`{}`), "")
	act, agentd := &recordingActivator{}, newMockAgentd()
	rec := &Reconciler{Store: store, AgentdClient: agentd, Activator: act, Logger: noopLogger{}, TargetAuthz: ownershipFixture()}
	rec.canceledRuns = make(map[string]struct{})

	runEngine(t, rec, store)

	if store.statuses["run-ghost"] != types.RunStatusFailed {
		t.Fatalf("expected failed, got %s", store.statuses["run-ghost"])
	}
	if !strings.Contains(store.runErrMsgs["run-ghost"], TargetWorkspaceNotFoundReason) {
		t.Errorf("run error must name %s, got %s", TargetWorkspaceNotFoundReason, store.runErrMsgs["run-ghost"])
	}
	if len(act.ids) != 0 {
		t.Errorf("a missing target must not reach activation, got %v", act.ids)
	}
}

// Orchestrator review (PR #2650): production refuses to build an engine
// whose fire-time backstop is unwired (app.New calls this).
func TestRequireTargetAuthz(t *testing.T) {
	chk := ownershipFixture()
	if err := RequireTargetAuthz(&Reconciler{TargetAuthz: chk}, &Scheduler{TargetAuthz: chk}); err != nil {
		t.Fatalf("wired engine must pass, got %v", err)
	}
	if err := RequireTargetAuthz(&Reconciler{}, &Scheduler{TargetAuthz: chk}); err == nil {
		t.Fatal("reconciler without TargetAuthz must be refused")
	}
	if err := RequireTargetAuthz(&Reconciler{TargetAuthz: chk}, &Scheduler{}); err == nil {
		t.Fatal("scheduler without TargetAuthz must be refused")
	}
}
