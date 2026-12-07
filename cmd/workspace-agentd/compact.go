// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"fmt"

	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
)

// compact.go — #2145: THE ONE compaction mechanism. Both user surfaces
// call compactSession:
//
//   - the MCP tool llmsafespaces_compact (mcp_tools.go's mcpCompact),
//   - the typed actions union member {"compact":{}} (the opencode
//     actor's Compact arm in sessionstate_wiring.go — the route the
//     frontend /compact slash command rides through
//     POST /workspaces/:id/sessions/:sid/actions).
//
// The mechanism is the V1 summarize route (POST /session/{id}/summarize
// via Client.SessionSummarize) — the route the pinned opencode actually
// serves. The V2 /api/session/{id}/compact endpoint is absent (503) on
// 1.18.15, which is what made the action path diverge: the actor's old
// arm posted the dead V2 route, the boot probe never declared
// action.compact, and the typed action surfaced unimplemented (501)
// while the MCP tool kept working. One mechanism, two callers — never
// diverge them again.
//
// model selects the summarizing model ("provider/model"); empty
// resolves the session's current model (the natural choice — same
// routing the session already uses).
//
// Returns the status string "compacted" (synchronous — the session was
// idle) or "scheduled" (the session was busy: the summarize request
// queues server-side and completes exactly when the current turn ends —
// live-proven run-at-boundary semantics — so it is fired DETACHED and
// the caller returns immediately; a waiting caller may be the busy
// turn's own client).
func compactSession(ctx context.Context, client agent.SeamClient, sessionID, model string) (string, error) {
	// BEFORE any branch (busy or idle): an arm with no compaction verb
	// refuses at call time. The busy branch's detached fire cannot
	// surface the typed verdict after "scheduled" already answered —
	// the 2026-12-07 claret-persimmon finding: the tool scheduled a
	// boundary compaction on pi that could never run, and the refusal
	// drowned in a sidecar WARN.
	if !client.SessionCompactionCapable() {
		return "", fmt.Errorf("this harness has no compaction verb: %w", agent.ErrSeamUnsupported)
	}
	// The caller's ref may be a PHRASE — the Act /compact route delivers
	// the platform phrase verbatim (no ref resolution anywhere in the
	// Act chain), and busy-resolution emits phrases (the #1816 closure).
	// The wire below speaks harness ids (the busy map is
	// GET /session/status-keyed; POST /session/{id}/summarize 404s on
	// unknown ids — live-proven), so translate ONCE at entry and use the
	// resolved id everywhere; the caller's ref survives only in error
	// text (emitID below).
	target := sessionID
	if id, ok := currentSessionShortIDs().resolveShortID(sessionID); ok {
		target = id
	}
	providerID, modelID := "", ""
	if model != "" {
		var err error
		if providerID, modelID, err = opencode.SplitModelRef(model); err != nil {
			return "", err
		}
	} else {
		sessions, err := client.SessionList(ctx)
		if err != nil {
			return "", fmt.Errorf("failed to resolve the session's model: %w", err)
		}
		for _, s := range sessions {
			if s.ID == target && s.Model != nil {
				providerID, modelID = s.Model.ProviderID, s.Model.ID
			}
		}
		if providerID == "" {
			return "", fmt.Errorf("session %s has no current model — pass model explicitly", emitID(sessionID))
		}
	}

	busy, err := client.GetSessionStatuses(ctx)
	if err != nil {
		return "", fmt.Errorf("failed to read session status: %w", err)
	}

	// Lane 6 (0073 D9): the busy verdict rides the ONE raw-status
	// vocabulary table — sessionStatusSaysBusy — not a surface-local
	// literal pair (wire drift is never busy evidence; the table owns
	// every busy site, mcp path included).
	if sessionStatusSaysBusy(busy[target]) {
		// Detached: completes at the turn boundary; the caller must not
		// wait (the waiting turn may be the caller's own).
		logger := log
		go func() {
			if err := client.SessionSummarize(context.WithoutCancel(ctx), target, providerID, modelID); err != nil {
				logger.Warn("compact: background summarize failed",
					zap.String("sessionID", sessionID), zap.Error(err))
			}
		}()
		return "scheduled", nil
	}

	if err := client.SessionSummarize(ctx, target, providerID, modelID); err != nil {
		return "", err
	}
	return "compacted", nil
}
