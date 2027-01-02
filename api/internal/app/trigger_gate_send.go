// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// trigger_gate_send.go — the production seams behind a trigger gate
// script's direct send (tsk-junior-henna-wounds; engine side:
// api/internal/workflows/engine_gate_send.go). Delivery rides the board's
// platform→session path (deliverBoardTextV1: the V1 POST, detached, a
// busy target queues) — the same route llmsafespaces_send_message rides.

import (
	"context"
	"errors"
	"fmt"

	"github.com/lenaxia/llmsafespaces/api/internal/services/orchestrator"
	apiwf "github.com/lenaxia/llmsafespaces/api/internal/workflows"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// triggerGateDirectory adapts the orchestrator store (the pointer, the
// session index, the tombstones) to the engine's directory seam.
type triggerGateDirectory struct {
	store *orchestrator.Store
}

var _ apiwf.GateSessionDirectory = (*triggerGateDirectory)(nil)

func (d *triggerGateDirectory) OrchestratorSessionID(ctx context.Context, workspaceID string) (string, error) {
	st, err := d.store.Get(ctx, workspaceID)
	if errors.Is(err, orchestrator.ErrWorkspaceNotFound) {
		return "", fmt.Errorf("%w: %s", apiwf.ErrGateWorkspaceNotFound, workspaceID)
	}
	if err != nil {
		return "", err
	}
	return st.Pointer.SessionID(), nil
}

func (d *triggerGateDirectory) ResolveSession(ctx context.Context, workspaceID, ref string) (string, error) {
	return d.store.ResolveSession(ctx, workspaceID, ref)
}

func (d *triggerGateDirectory) IsTombstoned(ctx context.Context, workspaceID, sessionID string) (bool, error) {
	return d.store.IsTombstoned(ctx, workspaceID, sessionID)
}

// triggerGateMessenger delivers over the board's V1 path with the same
// fast-fail window: a dead session's 4xx comes back synchronously, a
// running (or queued) turn returns nil.
type triggerGateMessenger struct {
	sender boardV1Sender
}

var _ apiwf.GateMessenger = (*triggerGateMessenger)(nil)

func (m *triggerGateMessenger) DeliverMessage(ctx context.Context, userID, workspaceID, sessionID, text string) error {
	err := deliverBoardTextV1(ctx, m.sender, "trigger gate send", userID, workspaceID, sessionID, text, boardV1FastFail)
	if errors.Is(err, agent.ErrSessionNotFound) {
		return fmt.Errorf("%w: %w", apiwf.ErrGateSessionNotFound, err)
	}
	return err
}

// triggerGateProber probes a session by id on the workspace's harness:
// the typed not-found is definitive; any other error is indeterminate.
func triggerGateProber(adapter agent.Adapter) apiwf.GateSessionProber {
	return func(ctx context.Context, workspaceID, sessionID string) apiwf.GateSessionPresence {
		_, err := adapter.GetSession(ctx, "", workspaceID, sessionID)
		switch {
		case err == nil:
			return apiwf.GateSessionPresent
		case errors.Is(err, agent.ErrSessionNotFound):
			return apiwf.GateSessionGone
		default:
			return apiwf.GateSessionIndeterminate
		}
	}
}
