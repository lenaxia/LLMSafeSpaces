// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// adapter_v2.go — the V2-path adapter (#1314 refactor) and the shared
// Adapter's generation-dispatched V2 arms (the 0.44.34 port lane,
// story 2).
//
// V2 is the delivery path that persists to the V2 store
// (GET /api/session/:id/message) and uses session.next.* SSE events.
// On opencode 1.18.15, the V2 session runner does NOT include MCP
// tools in the model's function definitions — use AdapterV1 for
// MCP-tooled delivery. This adapter exists for V2-native consumers
// (the outbox terminus path when V2 delivery is explicitly enabled).
//
// The shared Adapter's five interactive verbs (create, by-ID resolve,
// list, history, sync send) now DISPATCH by the resolved client's
// generation pin (story 1's resolveWorkspaceClient probe): a 2.x pod
// deleted the V1 route group — POST /session 405s and every V1 GET
// answers the web-app HTML catch-all (the 0.44.34 incident's exact
// wire shapes) — so those verbs ride the arms below. The V1 bodies in
// adapter.go are the rollback state's wire, byte-identical (LEG 3).

import (
	"context"
	"fmt"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// AdapterV2 is the V2-path adapter. Construct via NewAdapterV2.
type AdapterV2 struct {
	*Adapter
}

// NewAdapterV2 constructs a V2-path adapter from a shared Adapter.
func NewAdapterV2(base *Adapter) *AdapterV2 {
	return &AdapterV2{Adapter: base}
}

// GetHistory returns the full message list from the V2 store.
func (a *AdapterV2) GetHistory(ctx context.Context, userID, workspaceID, sessionID string) ([]session.Message, error) {
	return a.getHistoryV2Store(ctx, userID, workspaceID, sessionID, 0)
}

// GetHistoryPage returns the newest limit messages from the V2 store.
func (a *AdapterV2) GetHistoryPage(ctx context.Context, userID, workspaceID, sessionID string, limit int) ([]session.Message, error) {
	return a.getHistoryV2Store(ctx, userID, workspaceID, sessionID, limit)
}

// VerifyDelivery checks the V2 store for the delivered text.
func (a *AdapterV2) VerifyDelivery(ctx context.Context, userID, workspaceID, sessionID, text string, since time.Time) (delivered, ambiguous bool, err error) {
	return a.verifyDeliveryV2StoreResolved(ctx, userID, workspaceID, sessionID, text, since)
}

// --- The shared Adapter's V2 arms (generation-dispatched) ----------

// sessionListPageCeiling bounds the V2 session-list cursor walk: 40
// pages × the default 50 rows = 2000 sessions — far beyond any real
// per-workspace session set, in the count walk's posture
// (countWalkMaxPages). Exhaustion WITH a continuation cursor is a loud
// error, never a silently truncated sidebar.
const sessionListPageCeiling = 40

// sessionFromInfoV2 maps one 2.x session row to the platform contract.
// Field-by-field truthfulness (the 2.x row is a different shape than
// V1's — every divergence is the row's own honest read, not a guess):
//   - Status: the row carries no status field. The execution time
//     markers are the truthful read (busy = the last execution start,
//     idle = the last execution end): a start newer than the last end
//     is a running turn → busy, else idle. The LIVE busy truth is the
//     presence map (GET /api/session/active) on the event plane, not
//     the row — same lag class as V1's status.type.
//   - Time: started = created; completed = the idle marker (the last
//     execution END — a rename bumps `updated`, not `idle`, so idle is
//     the field that means "last turn finished").
//   - Cost: display-only (the contract's own rule) — the row's cost +
//     input/output tokens when the row carries them.
//   - Model: absent on 2.x rows — the newest assistant message's
//     attribution is the truthful read (SessionModelRef's discipline);
//     a LIST/row read must not fabricate one, so it stays nil here.
func sessionFromInfoV2(info *SessionInfoV2, workspaceID string) *session.Session {
	out := &session.Session{
		ID:          info.ID,
		WorkspaceID: workspaceID,
		Title:       info.Title,
	}
	if info.Time.Busy > info.Time.Idle {
		out.Status = session.StatusBusy
	} else {
		out.Status = session.StatusIdle
	}
	if info.Time.Created > 0 {
		started := time.UnixMilli(info.Time.Created).UTC()
		out.Time = &session.TimeRange{StartedAt: started}
		if info.Time.Idle > 0 {
			completed := time.UnixMilli(info.Time.Idle).UTC()
			out.Time.CompletedAt = &completed
		}
	}
	if info.Tokens != nil || info.Cost != 0 {
		c := &session.Cost{CostUSD: info.Cost}
		if info.Tokens != nil {
			c.InputTokens = info.Tokens.Input
			c.OutputTokens = info.Tokens.Output
			c.TotalTokens = info.Tokens.Input + info.Tokens.Output
		}
		out.Cost = c
	}
	return out
}

// createSessionV2 is CreateSession's 2.x arm: POST /api/session (the
// deleted V1 group's 405 is the incident's session_create_failed).
func (a *Adapter) createSessionV2(ctx context.Context, c *Client, workspaceID, title string) (*session.Session, error) {
	info, err := c.SessionCreateV2(ctx, title)
	if err != nil {
		return nil, err
	}
	return sessionFromInfoV2(info, workspaceID), nil
}

// getSessionV2 is GetSession's 2.x arm: GET /api/session/:id — the
// by-ID resolve must not read the HTML catch-all as a failure. A
// well-formed-but-missing ID is the typed not-found verdict
// (classifyV2Error → agent.SessionNotFoundError wraps
// agent.ErrSessionNotFound — the same #1340 verdict the V1 arm's
// httpSessionError produces).
func (a *Adapter) getSessionV2(ctx context.Context, c *Client, workspaceID, sessionID string) (*session.Session, error) {
	info, err := c.SessionGetV2(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	return sessionFromInfoV2(info, workspaceID), nil
}

// listSessionsV2 is ListSessions's 2.x arm: the cursored GET
// /api/session walk. V1 returned the full array (silently capped at
// 100); 2.x pages at 50 with OBSERVABLE exhaustion (the empty next
// cursor), so the arm walks to exhaustion — the sidebar's full-list
// contract — bounded by sessionListPageCeiling with a loud truncation
// refusal.
func (a *Adapter) listSessionsV2(ctx context.Context, c *Client, workspaceID string) ([]session.Session, error) {
	var out []session.Session
	cursor := ""
	for page := 0; page < sessionListPageCeiling; page++ {
		p, err := c.SessionListV2(ctx, cursor)
		if err != nil {
			return nil, err
		}
		for i := range p.Sessions {
			out = append(out, *sessionFromInfoV2(&p.Sessions[i], workspaceID))
		}
		if p.Cursor.Next == "" {
			return out, nil
		}
		cursor = p.Cursor.Next
	}
	return nil, fmt.Errorf("GET /api/session (2.x): session-list walk exceeded the %d-page ceiling — refusing to serve a silently truncated list", sessionListPageCeiling)
}

// sendV2 is Send's 2.x arm — the port's synchronous-send translation
// (the loopback seam's own sessionSendV2 discipline, API-side):
//
//   - model override → the session model route FIRST: 2.x has NO
//     per-prompt override (the prompt schema carries no model field —
//     spike-verified; a dropped override is the #1119 regression
//     class), so the platform applies a message's selection to the
//     SESSION before admission, the SetSessionModel/SPA discipline.
//     The wire shape is modelRefID ({"id","providerID"}) — the port's
//     2.x send arm's identical choice.
//   - delivery: the platform's Admission knob maps exactly as
//     SendAsync's — steer cuts into the running turn; queue (the
//     default) waits behind it, preserving the V1 blocking posture.
//   - the response: the inbox admits immediately, so the arm AWAITS
//     the turn's terminal assistant message (awaitTurnEndV2, anchored
//     on the admitted item's id) and maps it via translateV2Message —
//     the V1 POST's completed-exchange contract, preserved.
func (a *Adapter) sendV2(ctx context.Context, c *Client, sessionID, text string, opts session.SendOpts) (*session.Message, error) {
	if mid, prov, ok := modelOverride(opts.Model); ok {
		if err := c.postModel(ctx, sessionID, modelRefID{ID: mid, ProviderID: prov}); err != nil {
			return nil, fmt.Errorf("session model set before send (2.x has no per-prompt override): %w", err)
		}
	}
	delivery := V2DeliveryQueue
	if opts.Admission == session.AdmissionSteer {
		delivery = V2DeliverySteer
	}
	inbox, err := c.promptV2Flat(ctx, sessionID, text, delivery)
	if err != nil {
		return nil, err
	}
	res, err := c.awaitTurnEndV2(ctx, sessionID, inbox.ID)
	if err != nil {
		return nil, err
	}
	if res.final == nil {
		return nil, fmt.Errorf("session %s: turn ended without assistant output (outcome %s)", sessionID, res.idleOutcome)
	}
	msg := translateV2Message(*res.final)
	return &msg, nil
}
