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
// The mechanism is the seam's ONE compaction verb —
// agent.SeamClient.SessionSummarize — driven with CONSTRUCTION-time
// generation dispatch (the 2.4.5 port, #2238): on the 1.x generation
// it is POST /session/{id}/summarize (providerID/modelID in the body);
// on the 2.x generation the same seam method drives
// POST /api/session/{id}/compact (empty body — the session's model
// summarizes; a caller-passed model is set via the session's model
// route first, by the seam's V2 arm). This consumer holds no route
// knowledge and never probes the wire per call — the mixed fleet's
// 1.x path stays byte-identical (LEG 3). The route the pinned
// opencode actually serves is the seam's concern; what made the
// action path diverge once (#2145: the old arm posted the dead V2
// compact route on 1.18.15) cannot recur here. One mechanism, two
// callers — never diverge them again.
//
// model selects the summarizing model ("provider/model"); empty
// resolves the session's current model (the natural choice — same
// routing the session already uses). That resolution is arm-shaped:
// 1.x session rows carry the model (resolved below, the pair lands in
// the summarize body — V1 byte-identical); 2.x rows NEVER carry it
// (the SessionSummary "no cheap truthful read" contract) and the 2.x
// compact route has no providerID/modelID pair at all — the session's
// own model summarizes, so the EMPTY pair is the resolution and the
// seam's V2 arm applies exactly that.
//
// Returns the status string "compacted" (synchronous — the session was
// idle) or "scheduled" (the session was busy: the compaction request
// queues server-side and completes exactly when the current turn ends —
// run-at-boundary semantics, live-proven on 1.x; the 2.x arm admits the
// compaction as an inbox turn and awaits its end the same way — so it
// is fired DETACHED and the caller returns immediately; a waiting
// caller may be the busy turn's own client).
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
	// GET /session/status-keyed; the compact routes 404 on unknown ids —
	// live-proven), so translate ONCE at entry and use the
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
		// The natural default — the session's current model — resolves
		// through the session list when the arm's rows can name it
		// (1.x rows always do; the pair lands in the summarize body,
		// V1 byte-identical). A row that cannot name it is the 2.x
		// shape (the "no cheap truthful read" contract above): the
		// empty pair passes through and the seam's arm owns its
		// meaning (the 2.x compact route — the session's model
		// summarizes). The loud refusal survives only for a session
		// the list does not know at all — absent on both generations
		// (the compact would 404; refuse early, naming the caller's
		// ref).
		sessions, err := client.SessionList(ctx)
		if err != nil {
			return "", fmt.Errorf("failed to resolve the session's model: %w", err)
		}
		listed := false
		for _, s := range sessions {
			if s.ID == target {
				listed = true
				if s.Model != nil {
					providerID, modelID = s.Model.ProviderID, s.Model.ID
				}
			}
		}
		if providerID == "" && !listed {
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
