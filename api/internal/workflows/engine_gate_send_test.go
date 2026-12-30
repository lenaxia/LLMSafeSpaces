// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workflows

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/session/agentmessage"
	wf "github.com/lenaxia/llmsafespaces/pkg/workflows"
)

// tsk-junior-henna-wounds: a gate's direct send. The no-LLM claim is
// proven by ZERO routine-agent dispatches.

type fakeGateDirectory struct {
	orchestrator string
	wsGone       bool
	sessions     map[string]string // ref → harness id (live index rows)
	tombstones   map[string]bool
	lookupErr    error
}

func (f *fakeGateDirectory) OrchestratorSessionID(_ context.Context, _ string) (string, error) {
	if f.wsGone {
		return "", fmt.Errorf("wrapped: %w", ErrGateWorkspaceNotFound)
	}
	return f.orchestrator, nil
}

func (f *fakeGateDirectory) ResolveSession(_ context.Context, _, ref string) (string, error) {
	if f.lookupErr != nil {
		return "", f.lookupErr
	}
	return f.sessions[ref], nil
}

func (f *fakeGateDirectory) IsTombstoned(_ context.Context, _, sessionID string) (bool, error) {
	return f.tombstones[sessionID], nil
}

type gateDelivery struct{ userID, workspaceID, sessionID, text string }

type fakeGateMessenger struct {
	mu   sync.Mutex
	sent []gateDelivery
	err  error
}

func (f *fakeGateMessenger) DeliverMessage(_ context.Context, userID, workspaceID, sessionID, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.sent = append(f.sent, gateDelivery{userID, workspaceID, sessionID, text})
	return nil
}

type gateSendFixture struct {
	store  *mockSchedulerStore
	agentd *mockAgentd
	dir    *fakeGateDirectory
	msgr   *fakeGateMessenger
	sched  *Scheduler
	trig   *wf.TriggerRow
}

func newGateSendFixture(t *testing.T, gateOutput string) *gateSendFixture {
	t.Helper()
	store := newMockSchedulerStore()
	trig := makeDueRoutineTrigger("trig-send", "never rendered")
	trig.Name = "ci-watch"
	trig.AutoDisableAfter = 10
	trig.ScriptLanguage = "python"
	trig.ScriptHandler = gateHandlerSrc
	store.triggers = []*wf.TriggerRow{trig}
	agentd := newMockAgentd()
	agentd.outputs["routine-gate"] = json.RawMessage(gateOutput)
	agentd.outputs["routine-agent"] = json.RawMessage(`{"response":"must not run"}`)
	dir := &fakeGateDirectory{sessions: map[string]string{}, tombstones: map[string]bool{}}
	msgr := &fakeGateMessenger{}
	sched := &Scheduler{Store: store, Activator: &mockActivator{}, AgentdClient: agentd,
		Logger: noopLogger{}, TickInterval: 30 * time.Second,
		GateSessions: dir, GateMessenger: msgr}
	return &gateSendFixture{store: store, agentd: agentd, dir: dir, msgr: msgr, sched: sched, trig: trig}
}

func (f *gateSendFixture) fire(t *testing.T) *wf.TriggerFireRow {
	t.Helper()
	f.sched.tick(context.Background(), noopLogger{}, 10)
	if got := f.agentd.callNodeIDs(); len(got) != 1 || got[0] != "routine-gate" {
		t.Fatalf("a send gate must dispatch ONLY the gate node (no LLM leg), got %v", got)
	}
	if _, spawned := f.agentd.sentSpecs["routine-agent"]; spawned {
		t.Fatal("a gate send must spawn ZERO agent legs")
	}
	return fireByTriggerID(t, f.store, f.trig.ID)
}

func (f *gateSendFixture) assertDelivered(t *testing.T, fire *wf.TriggerFireRow, to, sessionID, message string) {
	t.Helper()
	if fire.Status != "delivered" {
		t.Fatalf("fire must be delivered, got %q (%s)", fire.Status, f.store.results[fire.ID])
	}
	if len(f.msgr.sent) != 1 {
		t.Fatalf("expected exactly one delivery, got %d", len(f.msgr.sent))
	}
	d := f.msgr.sent[0]
	if d.workspaceID != "ws-1" || d.sessionID != sessionID {
		t.Fatalf("delivered to %s/%s, want ws-1/%s", d.workspaceID, d.sessionID, sessionID)
	}
	origin, found, body := agentmessage.Parse(d.text)
	if !found || origin.FromSession != "trigger:"+f.trig.ID || origin.Mode != "trigger" {
		t.Fatalf("delivered text must carry the trigger provenance sentinel, got %q", d.text)
	}
	if !strings.Contains(body, `"ci-watch"`) || !strings.HasSuffix(body, message) {
		t.Fatalf("delivered body must name the trigger and end with the message, got %q", body)
	}
	var action struct {
		Gate map[string]any    `json:"gate"`
		Send map[string]string `json:"send"`
	}
	if err := json.Unmarshal(f.store.actions[fire.ID], &action); err != nil {
		t.Fatalf("action payload: %v (%s)", err, f.store.actions[fire.ID])
	}
	if action.Gate["proceed"] != false || action.Send["to"] != to || action.Send["sessionId"] != sessionID || action.Send["outcome"] != "delivered" {
		t.Fatalf("action must record gate + send outcome, got %s", f.store.actions[fire.ID])
	}
	if f.store.triggerFail[f.trig.ID] != 0 || f.store.disabled[f.trig.ID] {
		t.Fatal("a delivered send is not a failure")
	}
}

func (f *gateSendFixture) assertFailed(t *testing.T, fire *wf.TriggerFireRow, reason string, permanent bool) {
	t.Helper()
	if fire.Status != "failed" {
		t.Fatalf("fire must fail, got %q", fire.Status)
	}
	var result map[string]any
	if err := json.Unmarshal(f.store.results[fire.ID], &result); err != nil || result["reason"] != reason {
		t.Fatalf("fire result must name reason %s, got %s", reason, f.store.results[fire.ID])
	}
	if !strings.Contains(string(f.store.actions[fire.ID]), `"reason":"`+reason+`"`) {
		t.Fatalf("action must record the send failure, got %s", f.store.actions[fire.ID])
	}
	if f.store.increments[f.trig.ID] != 1 {
		t.Fatalf("a failed send is accounted once, got %d", f.store.increments[f.trig.ID])
	}
	if permanent {
		if !f.store.disabled[f.trig.ID] || f.store.disabledReasons[f.trig.ID] != reason {
			t.Fatalf("a permanent failure must disable the trigger with reason %s, got disabled=%v reason=%q",
				reason, f.store.disabled[f.trig.ID], f.store.disabledReasons[f.trig.ID])
		}
	} else if f.store.disabled[f.trig.ID] {
		t.Fatal("a temporary failure must leave the trigger enabled")
	}
	if len(f.msgr.sent) != 0 {
		t.Fatalf("a failed send must deliver nothing, got %v", f.msgr.sent)
	}
}

func TestGateSend_BySessionIDDelivered(t *testing.T) {
	f := newGateSendFixture(t, `{"proceed":false,"send":{"to":"ses_abc","message":"build is red"}}`)
	f.dir.sessions["ses_abc"] = "ses_abc"
	fire := f.fire(t)
	f.assertDelivered(t, fire, "ses_abc", "ses_abc", "build is red")
	if f.msgr.sent[0].userID != "u1" {
		t.Fatalf("delivery must ride the trigger owner, got %q", f.msgr.sent[0].userID)
	}
}

func TestGateSend_ByShortIDDelivered(t *testing.T) {
	f := newGateSendFixture(t, `{"proceed":false,"send":{"to":"amber-falcon-glides","message":"hello"}}`)
	f.dir.sessions["amber-falcon-glides"] = "ses_xyz"
	f.assertDelivered(t, f.fire(t), "amber-falcon-glides", "ses_xyz", "hello")
}

func TestGateSend_ByRoleOrchestratorDelivered(t *testing.T) {
	f := newGateSendFixture(t, `{"proceed":false,"vars":{"k":"v"},"send":{"to":"role:orchestrator","message":"triage"}}`)
	f.dir.orchestrator = "ses_orch"
	f.assertDelivered(t, f.fire(t), "role:orchestrator", "ses_orch", "triage")
}

func TestGateSend_RoleOrchestratorPendingIsTemporary(t *testing.T) {
	f := newGateSendFixture(t, `{"proceed":false,"send":{"to":"role:orchestrator","message":"triage"}}`)
	f.assertFailed(t, f.fire(t), GateSendReasonOrchestratorPending, false)
}

func TestGateSend_RoleOrchestratorSessionGoneIsTemporary(t *testing.T) {
	f := newGateSendFixture(t, `{"proceed":false,"send":{"to":"role:orchestrator","message":"triage"}}`)
	f.dir.orchestrator = "ses_orch"
	f.msgr.err = fmt.Errorf("post: %w", ErrGateSessionNotFound)
	f.assertFailed(t, f.fire(t), GateSendReasonOrchestratorPending, false)
}

func TestGateSend_TombstonedSessionDisablesTrigger(t *testing.T) {
	f := newGateSendFixture(t, `{"proceed":false,"send":{"to":"ses_dead","message":"x"}}`)
	f.dir.tombstones["ses_dead"] = true
	f.assertFailed(t, f.fire(t), GateSendReasonDestinationNotFound, true)
}

func TestGateSend_UnknownShortIDDisablesTrigger(t *testing.T) {
	f := newGateSendFixture(t, `{"proceed":false,"send":{"to":"amber-falcon-glides","message":"x"}}`)
	f.assertFailed(t, f.fire(t), GateSendReasonDestinationNotFound, true)
}

func TestGateSend_WorkspaceGoneDisablesTrigger(t *testing.T) {
	f := newGateSendFixture(t, `{"proceed":false,"send":{"to":"role:orchestrator","message":"x"}}`)
	f.dir.wsGone = true
	f.assertFailed(t, f.fire(t), GateSendReasonWorkspaceNotFound, true)
}

func TestGateSend_HarnessNotFoundAtDeliveryDisablesTrigger(t *testing.T) {
	f := newGateSendFixture(t, `{"proceed":false,"send":{"to":"ses_abc","message":"x"}}`)
	f.dir.sessions["ses_abc"] = "ses_abc"
	f.msgr.err = fmt.Errorf("post: %w", ErrGateSessionNotFound)
	f.assertFailed(t, f.fire(t), GateSendReasonDestinationNotFound, true)
}

// An untyped 404-shaped delivery error (the opencode 1.x V1 prompt route)
// is disambiguated by the typed by-id probe: Gone ⇒ permanent; anything
// else stays temporary.
func TestGateSend_Delivery404DisambiguatedByProbe(t *testing.T) {
	const out = `{"proceed":false,"send":{"to":"ses_abc","message":"x"}}`
	f := newGateSendFixture(t, out)
	f.dir.sessions["ses_abc"] = "ses_abc"
	f.msgr.err = fmt.Errorf("POST /session/ses_abc/message: status 404")
	f.sched.GateProbe = func(context.Context, string, string) GateSessionPresence { return GateSessionGone }
	f.assertFailed(t, f.fire(t), GateSendReasonDestinationNotFound, true)

	f = newGateSendFixture(t, out)
	f.dir.sessions["ses_abc"] = "ses_abc"
	f.msgr.err = fmt.Errorf("POST /session/ses_abc/message: status 404")
	f.sched.GateProbe = func(context.Context, string, string) GateSessionPresence { return GateSessionIndeterminate }
	f.assertFailed(t, f.fire(t), GateSendReasonDeliveryFailed, false)
}

func TestGateSend_DeliveryErrorIsTemporary(t *testing.T) {
	f := newGateSendFixture(t, `{"proceed":false,"send":{"to":"ses_abc","message":"x"}}`)
	f.dir.sessions["ses_abc"] = "ses_abc"
	f.msgr.err = fmt.Errorf("pod unreachable")
	f.assertFailed(t, f.fire(t), GateSendReasonDeliveryFailed, false)
}

func TestGateSend_LookupErrorIsTemporary(t *testing.T) {
	f := newGateSendFixture(t, `{"proceed":false,"send":{"to":"ses_abc","message":"x"}}`)
	f.dir.lookupErr = fmt.Errorf("db down")
	f.assertFailed(t, f.fire(t), GateSendReasonUnresolved, false)
}

// A raw id with no index row is index lag until the harness says
// otherwise: no prober / indeterminate ⇒ temporary; present ⇒ deliver;
// gone ⇒ permanent.
func TestGateSend_UnindexedRawIDProbe(t *testing.T) {
	const out = `{"proceed":false,"send":{"to":"ses_new","message":"x"}}`

	f := newGateSendFixture(t, out)
	f.assertFailed(t, f.fire(t), GateSendReasonUnresolved, false)

	f = newGateSendFixture(t, out)
	f.sched.GateProbe = func(context.Context, string, string) GateSessionPresence { return GateSessionIndeterminate }
	f.assertFailed(t, f.fire(t), GateSendReasonUnresolved, false)

	f = newGateSendFixture(t, out)
	f.sched.GateProbe = func(context.Context, string, string) GateSessionPresence { return GateSessionPresent }
	f.assertDelivered(t, f.fire(t), "ses_new", "ses_new", "x")

	f = newGateSendFixture(t, out)
	f.sched.GateProbe = func(context.Context, string, string) GateSessionPresence { return GateSessionGone }
	f.assertFailed(t, f.fire(t), GateSendReasonDestinationNotFound, true)
}

func TestGateSend_UnwiredIsTemporary(t *testing.T) {
	f := newGateSendFixture(t, `{"proceed":false,"send":{"to":"ses_abc","message":"x"}}`)
	f.sched.GateMessenger = nil
	f.assertFailed(t, f.fire(t), GateSendReasonUnavailable, false)
}

// send with proceed=true is a gate schema violation: fail-closed, no
// delivery, no LLM call, trigger stays enabled.
func TestGateSend_WithProceedTrueFailsClosed(t *testing.T) {
	f := newGateSendFixture(t, `{"proceed":true,"send":{"to":"ses_abc","message":"x"}}`)
	f.dir.sessions["ses_abc"] = "ses_abc"
	fire := f.fire(t)
	if fire.Status != "failed" || !strings.Contains(string(f.store.results[fire.ID]), "only valid with") {
		t.Fatalf("send+proceed=true must fail closed, got %q %s", fire.Status, f.store.results[fire.ID])
	}
	if len(f.msgr.sent) != 0 || f.store.disabled[f.trig.ID] {
		t.Fatal("a schema violation delivers nothing and does not disable the trigger")
	}
}

// A routine whose workspace is gone (the fire-time authz backstop's
// not-found arm) is disabled at once with workspace_not_found.
func TestScheduler_Routine_MissingTargetDisablesTrigger(t *testing.T) {
	store := newMockSchedulerStore()
	ws := "ws-ghost"
	store.triggers = []*wf.TriggerRow{{
		ID: "trig-ghost", OwnerType: "user", OwnerID: "u1",
		Enabled: true, WorkspaceID: &ws, Prompt: "hi", AutoDisableAfter: 5,
	}}
	fire := &wf.TriggerFireRow{ID: "fire-ghost", TriggerID: "trig-ghost", InputEnvelope: json.RawMessage(`{}`)}
	sched := &Scheduler{Store: store, Activator: &recordingActivator{}, AgentdClient: newMockAgentd(), Logger: noopLogger{}, TargetAuthz: ownershipFixture()}
	sched.processPendingRoutineFire(context.Background(), noopLogger{}, fire)
	if !store.disabled["trig-ghost"] || store.disabledReasons["trig-ghost"] != wf.DisabledReasonWorkspaceNotFound {
		t.Fatalf("a gone workspace must disable the trigger with workspace_not_found, got %v %q",
			store.disabled["trig-ghost"], store.disabledReasons["trig-ghost"])
	}
}
