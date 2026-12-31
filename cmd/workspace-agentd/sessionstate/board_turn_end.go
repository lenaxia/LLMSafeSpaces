// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstate

import (
	"time"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"go.uber.org/zap"
)

// board_turn_end.go — #2061/#2064 story 1: the board turn-end
// publication. ONE emission site, structurally enforced: the
// harness-attested event application path (applyHarnessEventLocked —
// reached only from Ingest and its test shim IngestForTest, where
// provenance is structural: the payload arrived from the harness
// transport, through the injected parser, on BOTH in-tree harnesses —
// the opencode SSE translator and the pi driver feed this same
// boundary). The reconcile/settle/reseed paths (clearBusyFromEvidence,
// rederiveStatusLocked, the reseed flush, the declared-timeout fold)
// apply events through plain applyLocked and can therefore NEVER
// publish a due-mark-eligible event — the anti-#2040 emission-site
// rule (audit ruling 2026-11-15), implemented as a call-site rule, not
// a provenance framework.
//
// Zero liveness authority (#2042): the event is a NEW type
// (EVENT_TYPE_BOARD_TURN_END, never a SESSION_STATUS overload) and
// lands the opaque evidence class API-side (workerActivityStampsEvidence
// does not name it — pinned in api/internal/app) — it renews nothing,
// stamps no worker index; its ONLY consumer signal is the board's
// due-marking (story #2065).

// applyHarnessEventLocked applies one event at the HARNESS boundary —
// the sole emission-eligible application path. It is the recover wall's
// downstream twin of Ingest/IngestForTest: same lock hold (a.mu), same
// fold, plus the turn-transition observation that may publish the
// board turn-end event AFTER the harness event itself is fully applied
// and fanned out (the publication is additive; a probe failure or a
// cursor-persist drop never disturbs the harness event).
//
// The transition observed is rec.busy true→false on the event's
// session: the harness's own settle (SESSION_STATUS IDLE/ERROR, or an
// ERROR event clearing the turn). A mid-turn duplicate settle (idle
// while already idle) is not a transition and emits nothing (epic R4's
// mid-turn guard); the delivery FSM's own completion observation is
// unaffected — this publication is additive telemetry, never a
// lifecycle input.
func (a *Authority) applyHarnessEventLocked(evt *abiv1.Event) {
	sid := evt.GetSessionId()
	if sid == "" && evt.GetSession() != nil {
		sid = evt.GetSession().GetId()
	}
	wasBusy := false
	turnStart := time.Time{}
	if sid != "" {
		if rec := a.sessions[sid]; rec != nil {
			wasBusy = rec.busy
			turnStart = rec.busySince
		}
	}
	a.liftFoldDeadLocked(evt)
	a.applyLocked(evt)
	// tsk-spatial-coach-picnics: a turn going live under a latched user
	// stop is aborted (stop_intent.go).
	if sid != "" && !wasBusy {
		// A compaction is not a turn: the latch waits for the next one.
		if rec := a.sessions[sid]; rec != nil && rec.busy && rec.status != abiv1.SessionStatus_SESSION_STATUS_COMPACTING {
			a.applyStopLatchLocked(sid)
		}
	}
	// Design 0081 §3C: a HARNESS-attested resolution (answered, replied,
	// canceled) forgets the durable ask; a synthetic absence-resolve
	// (the lease diff, resolveByAbsence) never does — absence is what a
	// restart looks like.
	if evt.GetType() == abiv1.EventType_EVENT_TYPE_INPUT_RESOLVED && evt.GetInput() != nil {
		a.forgetAskLocked(evt.GetInput().GetId())
	}

	// The live-first drain's signal (the 2026-12-20 storm): set ONLY at
	// THIS boundary — the structural harness-provenance edge. The store
	// folds (the lease's store-truth settle, the reconcile's evidence
	// clear, the presence loop's forced settle) call applyLocked directly
	// and never reach here; the reseed flush's buffered frames set the
	// flag EXPLICITLY in the flush loop (their payloads come from Ingest —
	// the harness-provenance boundary — but route around this function
	// while a.mu is held). A store-truth settle must not promote a
	// never-harness-spoken backlog row into the live-first lane (the
	// fold-dead wedge's own starvation shape).
	if evt.Type == abiv1.EventType_EVENT_TYPE_SESSION_STATUS {
		if rec := a.sessions[sid]; rec != nil && rec.presenceRederive {
			rec.harnessSpoken = true
		}
	}
	// Design 0073 lane 1: the presence fold's HARNESS-attested accounting
	// (reaction_seq TOOL-part events + the frame clock) — strictly at
	// this boundary (the #2133 pin: fabricated tool results are
	// assistant text — they emit no TOOL part events and move nothing;
	// store-derived and synthetic events never feed the ordinals).
	if sid != "" {
		a.accountPresenceEventLocked(evt, sid)
		// #2761: the in-flight watchdog's turn-start and progress clocks.
		if rec := a.sessions[sid]; rec != nil {
			a.noteHarnessActivityLocked(rec, evt, wasBusy)
		}
	}
	if sid == "" || !wasBusy {
		return
	}
	if rec := a.sessions[sid]; rec == nil || rec.busy {
		return // no busy→idle transition on this event
	}
	// #2761: the turn's in-flight duration (the histogram's input).
	a.noteTurnEndedLocked(a.sessions[sid])
	// The empty-turn breaker's turn-end observation (2026-12-13): the
	// turn's harness-attested parts count + last error text, reported
	// BEFORE the reset the next turn-start applies. The hook is the
	// same emission site as the board turn-end (harness-attested
	// transitions only); nil = unwired (no streaks tracked).
	if rec := a.sessions[sid]; rec != nil && a.cfg.GenerationBreaker != nil {
		a.cfg.GenerationBreaker(sid, rec.turnParts, rec.turnLastError)
	}
	a.emitBoardTurnEndLocked(sid, turnStart)
}

// emitBoardTurnEndLocked publishes EVENT_TYPE_BOARD_TURN_END for a
// harness-attested busy→idle transition. Two worlds:
//
//   - v1 (default since #2064): the probe consult gates emission on
//     ClaimHolder (R1 — user chats never emit) and supplies the
//     agentd-side advance verdict.
//   - v2 (#2100, Config.BoardTurnEndUngated): UNGATED — every
//     transition publishes (the API consumer's assignee-match is the
//     claim filter), `advanced` is false always (the verdict derives
//     store-side), and the probe is not consulted at all (the registry
//     gate the #2100-A incident proved EROFS-dead).
//
// Both carry the turn window's absolute start (turn_started_at) — the
// consumer's store-side derivation anchor. Best-effort by contract
// (R4): the probe consult runs behind a recover wall — a panicking
// seam is contained and counted, the harness fold above is already
// complete; a cursor-persist failure inside applyLocked drops the
// publication (counted as such — the metric reads published turns, not
// attempted ones). a.mu must be held.
func (a *Authority) emitBoardTurnEndLocked(sid string, turnStart time.Time) {
	advanced := false
	if !a.cfg.BoardTurnEndUngated {
		probe := a.cfg.BoardTurnEndProbe
		if probe == nil {
			return // feature unwired / degraded pod — sweep semantics (epic R5)
		}
		var facts BoardTurnEndFacts
		func() {
			defer func() {
				if r := recover(); r != nil {
					a.boardTurnEndProbeFailures++
					a.logger.Error("sessionstate: board turn-end probe panic contained — no publication",
						zap.String("session", sid), zap.Any("panic", r))
				}
			}()
			facts = probe(sid, turnStart)
		}()
		if !facts.ClaimHolder {
			return // claim-holder sessions only — user chats never emit (R1)
		}
		advanced = facts.Advanced
	}
	if a.boardTurnEpochs == nil {
		a.boardTurnEpochs = map[string]uint64{}
	}
	a.boardTurnEpochs[sid]++
	duration := int64(0)    //nolint:gosec // G115: turn durations are pod-lifetime bounded
	startedAtMs := int64(0) //nolint:gosec // G115: epoch-ms fits int64 by construction
	if !turnStart.IsZero() {
		duration = time.Since(turnStart).Milliseconds()
		startedAtMs = turnStart.UnixMilli()
	}
	seqBefore := a.seq
	a.applyLocked(&abiv1.Event{
		SessionId: sid,
		Type:      abiv1.EventType_EVENT_TYPE_BOARD_TURN_END,
		BoardTurnEnd: &abiv1.BoardTurnEnd{
			Advanced:            advanced,
			Epoch:               a.boardTurnEpochs[sid],
			TurnDurationMs:      duration,
			TurnStartedAtUnixMs: startedAtMs,
		},
	})
	if a.seq > seqBefore {
		a.boardTurnEndsPublished++
	}
}
