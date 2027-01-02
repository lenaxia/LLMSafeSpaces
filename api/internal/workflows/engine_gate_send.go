// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workflows

// tsk-junior-henna-wounds: a gate script's direct send. A gate returning
// {"proceed": false, "send": {"to", "message"}} has the platform post the
// message straight into the target session (send_message semantics: the
// target processes it as its next turn; a busy target queues it) — the
// trigger itself never runs an LLM turn.
//
// Destination failures split in two:
//
//   - permanent — the session is deleted (tombstoned, or definitively
//     absent) or the workspace is gone: the fire fails with
//     destination_not_found / workspace_not_found AND the trigger is
//     disabled at once with that disabledReason (it can never succeed);
//   - temporary — orchestrator_pending (role:orchestrator while the
//     pointer is unset/pending, or its session is being healed),
//     destination_unresolved (an indeterminate lookup or probe),
//     delivery_failed, gate_send_unavailable: the fire fails, the
//     trigger stays enabled (the ordinary consecutive-failure breaker
//     still counts it) and the next fire retries.
//
// role:orchestrator never disables: the role outlives any one session.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/lenaxia/llmsafespaces/pkg/session/agentmessage"
	"github.com/lenaxia/llmsafespaces/pkg/shortid"
	wf "github.com/lenaxia/llmsafespaces/pkg/workflows"
)

// Gate-send failure reasons (the fire result's "reason").
const (
	GateSendReasonDestinationNotFound = wf.DisabledReasonDestinationNotFound
	GateSendReasonWorkspaceNotFound   = wf.DisabledReasonWorkspaceNotFound
	GateSendReasonOrchestratorPending = "orchestrator_pending"
	GateSendReasonUnresolved          = "destination_unresolved"
	GateSendReasonDeliveryFailed      = "delivery_failed"
	GateSendReasonUnavailable         = "gate_send_unavailable"
)

// ErrGateWorkspaceNotFound is GateSessionDirectory's "workspace absent or
// soft-deleted" answer.
var ErrGateWorkspaceNotFound = errors.New("workspace not found")

// ErrGateSessionNotFound is GateMessenger's definitive harness not-found.
var ErrGateSessionNotFound = errors.New("session not found")

// GateSessionDirectory resolves send.to within ONE workspace (the
// trigger's). Satisfied in production by the orchestrator store.
type GateSessionDirectory interface {
	// OrchestratorSessionID is the workspace's orchestrator session ("" when
	// the pointer is unset or pending); ErrGateWorkspaceNotFound when the
	// workspace is absent or soft-deleted.
	OrchestratorSessionID(ctx context.Context, workspaceID string) (string, error)
	// ResolveSession maps a session id or short id to the harness id of a
	// live session_index row in the workspace ("" when none).
	ResolveSession(ctx context.Context, workspaceID, ref string) (string, error)
	IsTombstoned(ctx context.Context, workspaceID, sessionID string) (bool, error)
}

// GateSessionPresence is a by-id harness probe's answer.
type GateSessionPresence int

const (
	GateSessionIndeterminate GateSessionPresence = iota
	GateSessionPresent
	GateSessionGone
)

// GateSessionProber probes one session id in the workspace's harness (the
// index-lag backstop for a raw id with no session_index row).
type GateSessionProber func(ctx context.Context, workspaceID, sessionID string) GateSessionPresence

// GateMessenger posts text into an existing session without waiting for
// the turn (a busy target queues it). ErrGateSessionNotFound (wrapped) is
// the harness's definitive not-found.
type GateMessenger interface {
	DeliverMessage(ctx context.Context, userID, workspaceID, sessionID, text string) error
}

// gateSendFailure is a classified destination failure.
type gateSendFailure struct {
	reason    string
	detail    string
	permanent bool
}

// deliverRoutineGateSend resolves and delivers a gate's send, then
// records the outcome on the fire (and disables the trigger on a
// permanent destination failure).
func (s *Scheduler) deliverRoutineGateSend(ctx context.Context, logger Logger, trigger *wf.TriggerRow, fire *wf.TriggerFireRow, workspaceID string, res wf.GateResult) {
	send := res.Send
	sessionID, fail := s.resolveGateDestination(ctx, workspaceID, send.To)
	if fail == nil {
		userID := ""
		if trigger.OwnerType == "user" {
			userID = trigger.OwnerID
		}
		if err := s.GateMessenger.DeliverMessage(ctx, userID, workspaceID, sessionID, composeGateSendMessage(trigger, send.Message)); err != nil {
			fail = &gateSendFailure{reason: GateSendReasonDeliveryFailed, detail: err.Error()}
			gone := errors.Is(err, ErrGateSessionNotFound)
			if !gone && s.GateProbe != nil {
				// Not every harness arm types a prompt-route 404 as
				// not-found (opencode 1.x's V1 prompt route deliberately
				// doesn't); the by-id probe is typed on every arm, so it
				// disambiguates a session the index still holds but the
				// harness lost.
				gone = s.GateProbe(ctx, workspaceID, sessionID) == GateSessionGone
			}
			if gone {
				if send.To == wf.GateRoleOrchestrator {
					fail = &gateSendFailure{reason: GateSendReasonOrchestratorPending, detail: "the orchestrator session is gone; the pointer heals to a fresh one"}
				} else {
					fail = &gateSendFailure{reason: GateSendReasonDestinationNotFound, detail: err.Error(), permanent: true}
				}
			}
		}
	}

	sendOut := map[string]any{"to": send.To}
	if sessionID != "" {
		sendOut["sessionId"] = sessionID
	}
	if fail == nil {
		sendOut["outcome"] = "delivered"
		s.recordGateSend(ctx, logger, fire, res, sendOut)
		resultPayload, _ := json.Marshal(map[string]any{"send": sendOut})
		_ = s.Store.UpdateTriggerFireResult(ctx, fire.ID, resultPayload, "delivered")
		_ = s.Store.ResetTriggerFailures(ctx, trigger.ID)
		logger.Info("routine gate send delivered — no LLM call", "triggerId", trigger.ID, "fireId", fire.ID, "sessionId", sessionID)
		return
	}

	sendOut["outcome"] = "failed"
	sendOut["reason"] = fail.reason
	s.recordGateSend(ctx, logger, fire, res, sendOut)
	result := map[string]any{"reason": fail.reason, "to": send.To, "permanent": fail.permanent}
	if fail.detail != "" {
		result["error"] = fail.detail
	}
	resultPayload, _ := json.Marshal(result)
	_ = s.Store.UpdateTriggerFireResult(ctx, fire.ID, resultPayload, "failed")
	s.accountTriggerFailure(ctx, trigger)
	if fail.permanent {
		// After the breaker's own accounting, so the specific reason wins.
		if derr := s.Store.DisableTriggerWithReason(ctx, trigger.ID, fail.reason); derr != nil {
			logger.Error(derr, "routine: failed to disable trigger after a permanent gate-send failure", "triggerId", trigger.ID)
		}
	}
	logger.Error(fmt.Errorf("%s: %s", fail.reason, fail.detail), "routine gate send failed", "triggerId", trigger.ID, "fireId", fire.ID, "to", send.To, "permanent", fail.permanent)
}

// recordGateSend writes {gate: {proceed:false[, vars]}, send: {...}}.
func (s *Scheduler) recordGateSend(ctx context.Context, logger Logger, fire *wf.TriggerFireRow, res wf.GateResult, sendOut map[string]any) {
	gate := map[string]any{"proceed": false}
	if len(res.Vars) > 0 {
		gate["vars"] = res.Vars
	}
	payload, _ := json.Marshal(map[string]any{"gate": gate, "send": sendOut})
	if err := s.Store.UpdateTriggerFireAction(ctx, fire.ID, payload); err != nil {
		logger.Error(err, "routine: failed to record gate send outcome", "triggerId", fire.TriggerID, "fireId", fire.ID)
	}
}

// resolveGateDestination maps send.to to a harness session id in the
// trigger's workspace, or classifies why it cannot.
func (s *Scheduler) resolveGateDestination(ctx context.Context, workspaceID, to string) (string, *gateSendFailure) {
	if s.GateSessions == nil || s.GateMessenger == nil {
		return "", &gateSendFailure{reason: GateSendReasonUnavailable, detail: "gate send delivery is not wired on this replica"}
	}
	dir := s.GateSessions
	if to == wf.GateRoleOrchestrator {
		id, err := dir.OrchestratorSessionID(ctx, workspaceID)
		switch {
		case errors.Is(err, ErrGateWorkspaceNotFound):
			return "", &gateSendFailure{reason: GateSendReasonWorkspaceNotFound, detail: "the trigger's workspace no longer exists", permanent: true}
		case err != nil:
			return "", &gateSendFailure{reason: GateSendReasonUnresolved, detail: fmt.Sprintf("orchestrator lookup failed: %v", err)}
		case id == "":
			return "", &gateSendFailure{reason: GateSendReasonOrchestratorPending, detail: "the workspace's orchestrator is being provisioned"}
		}
		return id, nil
	}

	notFound := &gateSendFailure{reason: GateSendReasonDestinationNotFound, detail: fmt.Sprintf("no session %q in the trigger's workspace", to), permanent: true}
	id, err := dir.ResolveSession(ctx, workspaceID, to)
	if err != nil {
		return "", &gateSendFailure{reason: GateSendReasonUnresolved, detail: fmt.Sprintf("session lookup failed: %v", err)}
	}
	candidate := id
	if candidate == "" {
		candidate = to
	}
	tomb, err := dir.IsTombstoned(ctx, workspaceID, candidate)
	if err != nil {
		return "", &gateSendFailure{reason: GateSendReasonUnresolved, detail: fmt.Sprintf("tombstone lookup failed: %v", err)}
	}
	if tomb {
		notFound.detail = fmt.Sprintf("session %q was deleted", to)
		return "", notFound
	}
	if id != "" {
		return id, nil
	}
	// No live index row. A short id is minted with its row, and a ref
	// outside the harness id charset can only ever have been a name: both
	// never resolve. A raw id may be index lag — the harness decides.
	if shortid.IsShortIDForm(to) || shortid.IsLegacyShortIDForm(to) || !shortid.IsSeamIDForm(to) {
		return "", notFound
	}
	if s.GateProbe == nil {
		return "", &gateSendFailure{reason: GateSendReasonUnresolved, detail: fmt.Sprintf("session %q is not indexed and no harness probe is wired", to)}
	}
	switch s.GateProbe(ctx, workspaceID, to) {
	case GateSessionPresent:
		return to, nil
	case GateSessionGone:
		return "", notFound
	default:
		return "", &gateSendFailure{reason: GateSendReasonUnresolved, detail: fmt.Sprintf("session %q is not indexed and the harness probe was indeterminate", to)}
	}
}

// composeGateSendMessage stamps the agent-message-v1 provenance line
// (fromSession "trigger:<id>", mode "trigger") plus a readable origin
// header, so the target knows the message came from a trigger.
func composeGateSendMessage(trigger *wf.TriggerRow, message string) string {
	name := trigger.Name
	if name == "" {
		name = trigger.ID
	}
	body := fmt.Sprintf("[message from trigger %q (%s), sent by its gate script]\n%s", name, trigger.ID, message)
	out, err := agentmessage.Compose(body, agentmessage.Origin{FromSession: "trigger:" + trigger.ID, Mode: "trigger"})
	if err != nil {
		return body
	}
	return out
}
