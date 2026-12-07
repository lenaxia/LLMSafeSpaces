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
//   - the typed actions union member {"compact":{}} (the actor's
//     Compact arm — opencode in sessionstate_wiring.go, pi in
//     sessionstate_pi_wiring.go — the route the frontend /compact
//     slash command rides through
//     POST /workspaces/:id/sessions/:sid/actions).
//
// The opencode mechanism is the V1 summarize route (POST
// /session/{id}/summarize via Client.SessionSummarize) — the route the
// pinned opencode actually serves. The V2 /api/session/{id}/compact
// endpoint is absent (503) on 1.18.15, which is what made the action
// path diverge: the actor's old arm posted the dead V2 route, the boot
// probe never declared action.compact, and the typed action surfaced
// unimplemented (501) while the MCP tool kept working. One mechanism,
// every caller — never diverge them again.
//
// The pi mechanism (#2222's compact-verb closure) is the arm's compact
// RPC command (pi's OWN manual compaction trigger — the parity audit's
// "declared divergence" mis-read the pinned surface). Its semantics
// differ from the opencode leg in two load-bearing ways, so the pi arm
// dispatches to compactSessionPi BEFORE the shared machinery:
//
//   - pi's compact NEVER queues: it aborts any running turn first
//     (pi's AgentSession.compact: "Manual compaction never retries or
//     continues the interrupted agent turn"), so the shared busy
//     branch's detached "scheduled" fire would answer a promise the
//     harness then breaks by killing the caller's own turn — the
//     claret-persimmon lie one layer deeper. A busy pi target is
//     refused at call time with the actionable verdict.
//   - pi's compact takes no model (the session's current model
//     summarizes) and needs no model RESOLUTION either: the shared
//     SessionList fallback cannot answer on pi (the arm's typed rows
//     carry no per-session model — populating them would cost one
//     child attach per row), so the default path would dead-end in
//     "has no current model" for a session pi would have compacted
//     fine.
//
// On the opencode arm, model selects the summarizing model
// ("provider/model"); empty resolves the session's current model (the
// natural choice — same routing the session already uses).
//
// Returns the status string "compacted" (synchronous — the session was
// idle; on BOTH arms the compaction is complete when this returns) or
// "scheduled" (opencode only: the session was busy, the summarize
// request queues server-side and completes exactly when the current
// turn ends — live-proven run-at-boundary semantics — so it is fired
// DETACHED and the caller returns immediately; a waiting caller may be
// the busy turn's own client. pi never answers "scheduled": see
// compactSessionPi).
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

	// #2222's compact-verb closure: the pi arm's compaction is a
	// different VERB shape than the shared busy/scheduled machinery
	// below — synchronous, model-free, and turn-ABORTING (see the file
	// header). Dispatch at entry, BEFORE the model resolution (pi needs
	// no model on the wire) and BEFORE the busy branch (a busy pi
	// session must refuse HERE, at call time — the detached fire cannot
	// surface the refusal after "scheduled" already answered). The
	// opencode path below is byte-identical to the pre-#2222 shape (the
	// parity pin).
	if r, ok := client.(agent.SeamArmReporter); ok && r.SeamArm() == string(agent.AgentTypePi) {
		return compactSessionPi(ctx, client, target, sessionID, model)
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

// compactSessionPi is the pi arm's compaction path (#2222's
// compact-verb closure) — the ONE mechanism's pi dispatch, not a
// second mechanism. pi's compact RPC command is synchronous (the
// response envelope arrives after the summarization) and never
// queues: it runs against the idle session or is REFUSED at call
// time. The refusals are the actionable verdicts the tool's callers
// read (never a bare error):
//
//   - busy target: pi's compact ABORTS the running turn (its own
//     semantics), so the shared machinery's "scheduled at the turn
//     boundary" promise — true on opencode, whose summarize route
//     queues server-side — would be a lie on pi that kills the very
//     turn it claims to wait for. The refusal names the remedy:
//     retry once the turn ends, or rely on pi's auto-compaction
//     (autoCompactionEnabled, get_state).
//   - model override: pi's compact takes no model (the session's
//     current model summarizes; a set_model+compact dance would move
//     the whole session to the override model and keep it there — a
//     side effect the caller never asked for). Refused typed, never
//     silently dropped.
//
// compactSession has already resolved the caller's ref to the harness
// id (target) and verified the arm's compaction capability.
func compactSessionPi(ctx context.Context, client agent.SeamClient, target, callerRef, model string) (string, error) {
	if model != "" {
		return "", fmt.Errorf("pi: compaction always uses the session's current model — the model override is not a pi concept; omit model (session %s)",
			emitID(callerRef))
	}
	busy, err := client.GetSessionStatuses(ctx)
	if err != nil {
		return "", fmt.Errorf("failed to read session status: %w", err)
	}
	// The same lane-6 ONE raw-status vocabulary table every busy site
	// reads — sessionStatusSaysBusy (0073 D9).
	if sessionStatusSaysBusy(busy[target]) {
		return "", fmt.Errorf("pi: the session is busy — pi's manual compaction never interrupts a running turn; retry when the current turn ends (pi also auto-compacts at its own threshold)")
	}
	if err := client.SessionSummarize(ctx, target, "", ""); err != nil {
		return "", err
	}
	return "compacted", nil
}
