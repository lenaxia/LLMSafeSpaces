// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"fmt"
	"sync/atomic"

	"go.uber.org/zap"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
)

// The typed compaction surface's part ids (#2469) — the frontend
// indicator's keys. Upsert-stable per session (PublishNotice folds by
// part id): a repeated compaction REPLACES the previous state part
// rather than stacking transcript noise.
const (
	compactNoticeStart   = "compact-start"
	compactNoticeDone    = "compact-done"
	compactNoticeFailure = "compact-failure"
)

// compactNoticePublisher is the typed compaction surface's emission
// seam (#2469): late-bound by the sessionstate wiring (both harness
// legs, beside the provider-429 publisher's identical posture) to the
// authority's PublishNotice — the ONE platform-authored typed emission
// API (the 2026-12-13 429-retry-visibility incident's mechanism: a
// platform fact the user must see lands as a live part frame on the
// session surface, never a silent hang / swallowed WARN). Nil (the
// authority never came up, or a test binds no publisher) degrades to
// the pre-fix posture — the WARN stays the audit trail; the surface
// never panics on a missing authority.
//
// WHY a notice part and not EVENT_TYPE_ERROR: the B2 typed-failure
// vocabulary's ERROR arm is a SESSION-state transition — the fold
// clears busy and marks the record SESSION_STATUS_ERROR (the settle
// machinery would notify an ERROR settle for a turn that actually
// succeeded). A compaction failure must not fabricate harness state
// (the anti-#2040 emission-site rule PublishNotice's own contract
// states) — the notice part carries the typed fact WITHOUT disturbing
// the busy truth, exactly like the 429 retry wait it mirrors.
//
// ATOMIC SEAT (the #2515 review-r1 follow-up): the assignment is a
// boot-time singleton by discipline, but the DETACHED compact fires
// read it asynchronously and may straddle a construction/re-wiring —
// the plain var raced under -race (the real-wiring pin's
// construction vs a leaked prior fire's read, the exact
// clockwork-reality the real-wiring pin exists to observe). The
// pointer seat makes the boot-time discipline explicit and
// race-clean; the nil posture is unchanged.
type compactNoticeFunc = func(sessionID string, part *abiv1.Part)

var compactNoticePublisherPtr atomic.Pointer[compactNoticeFunc]

func compactNoticePublisher() compactNoticeFunc {
	if f := compactNoticePublisherPtr.Load(); f != nil {
		return *f
	}
	return nil
}

// compactTypedNotice publishes ONE compaction-surface notice part
// (id-keyed, text) onto the session's live projection + fanout. The
// verbatim failure text rides INTACT (the NoticeText convention: the
// harness's words are the diagnosis). Never blocks the caller's
// verdict path: a nil publisher is inert.
func compactTypedNotice(sessionID, id, text string) {
	pub := compactNoticePublisher()
	if pub == nil || sessionID == "" || id == "" {
		return
	}
	pub(sessionID, &abiv1.Part{
		Id:      id,
		Type:    abiv1.PartType_PART_TYPE_TEXT,
		Payload: &abiv1.Part_Text{Text: text},
	})
}

// compactNoticeFailureText renders the failure surface's line: the
// typed fact the user sees when a detached fire breaks its promise.
func compactNoticeFailureText(err error) string {
	return "⚠️ Compaction failed: " + err.Error()
}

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
// The opencode mechanism is the seam's ONE compaction verb —
// agent.SeamClient.SessionSummarize — driven with CONSTRUCTION-time
// generation dispatch (the 2.4.5 port, #2238): on the 1.x generation
// it is POST /session/{id}/summarize (providerID/modelID in the body,
// byte-identical to the pre-port wire); on the 2.x generation the same
// seam method drives POST /api/session/{id}/compact (empty body — the
// session's model summarizes; a caller-passed model is set via the
// session's model route first, by the seam's V2 arm). This consumer
// holds no route knowledge and never probes the wire per call — the
// mixed fleet's 1.x path stays byte-identical (LEG 3). The route the
// pinned opencode actually serves is the seam's concern; what made
// the action path diverge once (#2145: the old arm posted the dead V2
// compact route on 1.18.15) cannot recur here. One mechanism, every
// caller — never diverge them again.
//
// The pi mechanism (#2222's compact-verb closure) is the arm's compact
// RPC command (pi's OWN manual compaction trigger — the parity audit's
// "declared divergence" mis-read the pinned surface). Its semantics
// differ from the opencode leg in two load-bearing ways, so the pi arm
// dispatches to compactSessionPi BEFORE the shared machinery:
//
//   - pi's compact verb has no server-side queue: the RPC is
//     synchronous and ABORTS a running turn first (pi's
//     AgentSession.compact: "Manual compaction never retries or
//     continues the interrupted agent turn"). The busy branch still
//     answers "scheduled" (the opencode response shape — the parity
//     this closure owes the worker whose own turn IS the busy one),
//     but the boundary wait lives in agentd: the watcher
//     (compact_pi_boundary.go) polls the status bridge for the idle
//     transition, re-confirms idle immediately before the fire, and
//     only then issues the RPC — never at a running turn, never
//     detached-blind (the claret-persimmon lesson, kept one layer
//     deeper: the promise is real because the wait is real).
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
// natural choice — same routing the session already uses). That
// resolution is arm-shaped: 1.x session rows carry the model (the
// pair lands in the summarize body — V1 byte-identical); 2.x rows
// NEVER carry it (the SessionSummary "no cheap truthful read"
// contract) and the 2.x compact route has no providerID/modelID pair
// at all — the session's own model summarizes, so the EMPTY pair is
// the resolution and the seam's V2 arm applies exactly that. The loud
// refusal survives only for a session the list does not know at all.
//
// Returns the status string "compacted" (synchronous — the session was
// idle; on BOTH arms the compaction is complete when this returns) or
// "scheduled" (the session was busy — on opencode the summarize
// request queues server-side and completes exactly when the current
// turn ends, live-proven run-at-boundary semantics, fired DETACHED;
// on pi the boundary watcher (compact_pi_boundary.go) owns the wait:
// it fires the compact RPC at the observed, re-confirmed idle
// transition. A waiting caller may be the busy turn's own client —
// neither arm blocks it).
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

	// #2222's compact-verb closure: the pi arm's compaction is a
	// different VERB shape than the shared busy/scheduled machinery
	// below — synchronous, model-free, and turn-ABORTING (see the file
	// header). Dispatch at entry, BEFORE the model resolution (pi needs
	// no model on the wire) and BEFORE the busy branch (the detached
	// summarize fire below queues server-side — a promise pi's compact
	// RPC cannot keep; pi's busy branch schedules its OWN watcher
	// inside compactSessionPi). The opencode path below is
	// byte-identical to the pre-#2222 shape (the parity pin).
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
			return "", fmt.Errorf("session %s has no current model — pass model explicitly", emitID(ctx, sessionID))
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
			// #2469: the fire's outcome is a TYPED fact on the session
			// surface, never a swallowed WARN. The start notice marks the
			// compaction's happening (the frontend indicator's presence);
			// the completion / failure notice clears it — the failure
			// carries the verbatim error (the claret-persimmon lesson
			// closed at the LAST swallow site: "scheduled" was already
			// answered, so the user-facing surface is the only place this
			// refusal could ever reach).
			compactTypedNotice(target, compactNoticeStart, "Compacting session history…")
			if err := client.SessionSummarize(context.WithoutCancel(ctx), target, providerID, modelID); err != nil {
				logger.Warn("compact: background summarize failed",
					zap.String("sessionID", sessionID), zap.Error(err))
				compactTypedNotice(target, compactNoticeFailure, compactNoticeFailureText(err))
				return
			}
			compactTypedNotice(target, compactNoticeDone, "Session history compacted.")
		}()
		return "scheduled", nil
	}

	// #2469: the idle branch's fire is synchronous — the caller waits —
	// but the SAME typed lifecycle rides it: watchers other than the
	// caller (the /compact route's other tabs, the MCP tool's operator)
	// see the compaction's happening on the session surface, and the
	// failure lands typed even though the caller also gets the error.
	compactTypedNotice(target, compactNoticeStart, "Compacting session history…")
	if err := client.SessionSummarize(ctx, target, providerID, modelID); err != nil {
		compactTypedNotice(target, compactNoticeFailure, compactNoticeFailureText(err))
		return "", err
	}
	compactTypedNotice(target, compactNoticeDone, "Session history compacted.")
	return "compacted", nil
}

// compactSessionPi is the pi arm's compaction path (#2222's
// compact-verb closure) — the ONE mechanism's pi dispatch, not a
// second mechanism. pi's compact RPC command is synchronous (the
// response envelope arrives after the summarization) and has no
// server-side queue: it runs against the idle session, ABORTING any
// running turn it finds. The branch verdicts the tool's callers read
// (never a bare error):
//
//   - busy target: "scheduled" — the opencode response shape, backed
//     by a real wait this time. The boundary watcher
//     (compact_pi_boundary.go) polls the SAME status channel the
//     call-time verdict read (the design-0055 busy authority as the
//     sidecar's snapshot carries it), and at the observed idle
//     transition gates the fire on a FRESH busy probe (one
//     control-socket read of the supervisor's live aggregator — the
//     snapshot alone is ~5s stale and would green-light an abort of a
//     turn that just started; a busy probe re-arms the wait, a failed
//     probe holds the fire), dedups queued compactions per session,
//     drops the wait when the session leaves the status channel
//     (deleted), and times out bounded (10 minutes). The most common caller is the busy turn's own worker compacting itself
//     mid-turn — the call-time refusal this branch replaced always
//     failed for exactly that caller (the worker IS the busy session).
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
			emitID(ctx, callerRef))
	}
	busy, err := client.GetSessionStatuses(ctx)
	if err != nil {
		return "", fmt.Errorf("failed to read session status: %w", err)
	}
	// The same lane-6 ONE raw-status vocabulary table every busy site
	// reads — sessionStatusSaysBusy (0073 D9).
	if sessionStatusSaysBusy(busy[target]) {
		// Busy: answer the opencode shape ("scheduled") and arm the
		// boundary watcher — the promise is real because the wait is
		// real. The fire never happens on this call's goroutine (the
		// waiting turn may be the caller's own — same discipline as the
		// opencode leg's detached summarize).
		schedulePiBoundaryCompact(ctx, target, piBoundaryWatcher{
			status: func(c context.Context) (map[string]string, error) {
				return client.GetSessionStatuses(c)
			},
			fire: func(c context.Context) error {
				return client.SessionSummarize(c, target, "", "")
			},
		})
		return "scheduled", nil
	}
	// #2469: the same typed lifecycle as the opencode leg's idle branch —
	// the fire is synchronous here too (pi's compact RPC), so the caller
	// waits, but every OTHER watcher of the session surface sees the
	// compaction's happening, completion, or failure typed.
	compactTypedNotice(target, compactNoticeStart, "Compacting session history…")
	if err := client.SessionSummarize(ctx, target, "", ""); err != nil {
		compactTypedNotice(target, compactNoticeFailure, compactNoticeFailureText(err))
		return "", err
	}
	compactTypedNotice(target, compactNoticeDone, "Session history compacted.")
	return "compacted", nil
}
