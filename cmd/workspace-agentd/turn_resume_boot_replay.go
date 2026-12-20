// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// turn_resume_boot_replay.go — #2420 item 6, lane T (design 0080 §6.2
// step 2): the boot-time resume-replay of the refresh turn-cut.
//
// The #1505 force semantics stay EXACTLY as they are: a user-consented
// refresh cuts in-flight turns by design, at the generation bump, with
// zero added latency (the #1505/#1507 record ruled the drain out —
// multi-agent pods never settle, waiting unbounded the latency and
// bought nothing; design §6.1 records the rejected Design A). What was
// by-accident, and what this file repairs, is the SILENCE: the cut turn
// died with the pod and nothing ever re-drove it — the Dec-17 POC's two
// dead orchestrator turns whose auto-resume re-drives found nothing to
// emit.
//
// The repair is a boot-time sweep on the NEW pod (the transcript is
// PVC-persisted truth — it survived the death):
//
//  1. The marker hint arm — the refresh marker's PendingTurn record
//     (written at DECISION time inside the atomic arm cycle,
//     refresh_workspace.go) names the calling session and the in-flight
//     instruction's identity. High confidence, cut-anchored.
//  2. The claim-holder sweep arm — every board-worker session
//     (boardWorkerSessions, the /exchange registry that survives the pod
//     recreation) whose transcript ends with a dangling user instruction
//     (the newest message is a user message with no assistant turn after
//     it). This is the broad net: every pod-death cut — refresh force,
//     the eviction kills, the compute-refresh class — leaves the same
//     dangling tail, marker or no marker.
//
// Each target is re-driven ONCE through the #1732-A2 seam
// (turnResumeSupervisor.replayPendingTurn): the auditable TurnResumeText,
// the ONE-bounded budget + cooldown + user-takeover gates, and the
// idempotent msg_resume_<instructionID> inbox id derived from the
// interrupted turn's durable identity — a re-POST of the SAME lost turn
// (a later boot re-observing the same dangling instruction) dedupes in
// the 2.x inbox server-side: one replay per lost turn, durable.
//
// The honest boundary (design §6.2 cons, stated in the pins): the
// instruction is the durable unit, not the partial output — a generation
// that produced nothing re-runs the instruction from its start; the
// replay adds one user-visible message per lost turn (by design —
// auditability). The takeover guard's boot-time form: a user message
// NEWER than the cut's instruction means the human took over — never
// replayed (TestPin_RR_UserReengagement_NeverReplayed).
//
// Resource discipline: the sweep is ONE bounded pass, async off the boot
// path — it holds no pod, adds no termination latency, and a harness
// that never becomes reachable gives up LOUDLY (a logged gap, never a
// hang: the replay budget is not allowed to wedge the boot).

import (
	"context"
	"errors"
	"os"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// bootReplayBounds bounds the ONE sweep pass. The harness deadline
// covers a not-yet-up child (the supervisor spawns opencode after this
// wiring — the ocAskGeneration probe's own convergence posture); the
// per-session read budget is the evidence walk's own ctx discipline; a
// give-up is LOUD (the gap is logged, never silent).
const (
	bootReplayHarnessPollEvery = 2 * time.Second
	// bootReplayMaxTargets bounds the sweep pass's transcript reads (a
	// long-lived workspace's worker registry accumulates ids; the walk
	// is one GET each, but the pass stays bounded by construction).
	bootReplayMaxTargets = 24
)

// bootReplayHarnessWait bounds the boot pass's harness wait (the
// supervisor spawns the child after this wiring) AND the sweep pass's
// own read budget — a give-up is LOUD, never a hang (the resource
// discipline: no wait outlives its bound). A var solely for the test
// seam; production never overrides it.
var bootReplayHarnessWait = 90 * time.Second

// errBootReplayHarnessUnreachable is the typed give-up: the bounded
// harness wait expired (the sweep cannot run against a harness that is
// not answering — the replay gap is logged, never silent, and the boot
// proceeds regardless: the sweep holds no resource past its bound).
var errBootReplayHarnessUnreachable = errors.New("boot turn replay: harness unreachable within the bounded wait")

// readBootPendingTurnHint extracts the marker's pending-turn hint at
// boot — BEFORE the one-shot marker consumption (logRestartReason)
// deletes the file. Only an agent_refresh marker carrying a hint
// returns one: the hint arm is the refresh cut's high-confidence
// anchor. A stale hint (older than the family's stale threshold) names
// a refresh that never landed (a failed fire, an unrelated death) —
// skipped, never replayed off a stale anchor.
func readBootPendingTurnHint(markerPath string, core zapcore.Core, stale func(string) bool) (PendingTurnHint, bool) {
	m, ok := readRestartReasonMarker(markerPath, core)
	if !ok || m.Reason != RestartReasonAgentRefresh || m.PendingTurn == nil {
		return PendingTurnHint{}, false
	}
	if stale(m.Timestamp) {
		if log != nil {
			log.Info("turn boot replay: pending-turn hint is stale — the refresh never landed; not replaying",
				zap.String("timestamp", m.Timestamp))
		}
		return PendingTurnHint{}, false
	}
	return *m.PendingTurn, true
}

// bootReplayWorkerIDs is the claim-holder candidate seam (production
// reads the /exchange registry — the ids survive the pod recreation;
// tests swap the set).
var bootReplayWorkerIDs = func() []string { return boardWorkerSessions.knownIDs() }

// bootReplayKillSwitchEnv is the runtime supervisor's own loud-rollback
// switch — ONE switch rolls both arms (the runtime classification and
// the boot replay) back.
const bootReplayKillSwitchEnv = "AGENTD_TURN_AUTO_RESUME"

// bootReplayKillSwitchEnvValue is the read seam (tests inject).
var bootReplayKillSwitchEnvValue = os.Getenv

// startBootTurnReplay runs the ONE boot pass on a background goroutine
// (the kill-switch is the runtime supervisor's own AGENTD_TURN_AUTO_
// RESUME=0 — one switch rolls both arms back loudly). hasHint=false =
// the marker arm contributes nothing; the sweep arm still runs (the
// broad net covers cuts that leave no marker — the eviction-kill
// class).
func startBootTurnReplay(ctx context.Context, client *OpenCodeClient, hint PendingTurnHint, hasHint bool, supervisor *turnResumeSupervisor) {
	if client == nil || supervisor == nil {
		return
	}
	if bootReplayKillSwitchEnvValue(bootReplayKillSwitchEnv) == "0" {
		if log != nil {
			log.Info("turn boot replay: disabled by AGENTD_TURN_AUTO_RESUME=0 (the loud-rollback switch)")
		}
		return
	}
	go func() {
		if err := runBootTurnReplay(ctx, client, hint, hasHint, supervisor); err != nil {
			if log != nil {
				log.Warn(err.Error(), zap.Error(err))
			}
		}
	}()
}

// runBootTurnReplay is the ONE sweep pass: wait (bounded) for the
// harness, adjudicate the hinted session, then sweep the claim-holder
// registry's sessions for dangling tails. Every fire goes through the
// supervisor's replayPendingTurn — the ONE-bounded #1732 contract; the
// pass holds no resource past its bounds and a harness that never
// answers gives up LOUDLY.
func runBootTurnReplay(ctx context.Context, client *OpenCodeClient, hint PendingTurnHint, hasHint bool, supervisor *turnResumeSupervisor) error {
	if err := waitBootReplayHarness(ctx, client); err != nil {
		return err
	}
	sweepCtx, cancel := context.WithTimeout(ctx, bootReplayHarnessWait)
	defer cancel()
	reader := bootReplayReader(client)

	targets := 0
	replayed := 0

	// Arm 1: the marker hint (the refresh cut's anchor).
	if hasHint && hint.SessionID != "" {
		targets++
		if replayHintedSession(sweepCtx, reader, supervisor, hint) {
			replayed++
		}
	}

	// Arm 2: the claim-holder sweep (the broad net). Tail-dangling
	// worker sessions only — the transcript's newest message is a user
	// instruction with no assistant turn after it.
	for _, sid := range bootReplayWorkerIDs() {
		if targets >= bootReplayMaxTargets {
			break
		}
		if sid == hint.SessionID && hasHint {
			continue // the hint arm already adjudicated this session
		}
		instructionID, dangling, err := danglingTailInstruction(sweepCtx, reader, sid)
		if err != nil {
			if log != nil {
				log.Warn("turn boot replay: transcript read failed — the session's truth is unverifiable, skipping (never replay on an unverifiable tail)",
					zap.String("sessionID", sid), zap.Error(err))
			}
			continue
		}
		if !dangling {
			continue
		}
		targets++
		if supervisor.replayPendingTurn(sweepCtx, sid, instructionID) {
			replayed++
		}
	}

	if log != nil {
		log.Info("turn boot replay: sweep complete",
			zap.Int("targets", targets), zap.Int("replayed", replayed))
	}
	return nil
}

// replayHintedSession adjudicates the hinted session: the takeover
// guard's boot-time form is anchored on the hint's instruction identity
// — any user message NEWER than it (found above it in the newest-first
// walk) means the human took over after the cut: never replayed. The
// identity-less hint (the capture could not prove an id) falls back to
// the tail: a dangling tail replays, an assistant tail means the turn
// had already produced output — still replayed, anchored by the marker
// alone (the marker names the cut; the walk proves no newer user
// instruction exists above the tail's assistant row... the tail IS the
// newest row, so a user message after the cut would BE the tail — the
// assistant tail is takeover-clear by construction).
func replayHintedSession(ctx context.Context, reader opencodeStoreReader, supervisor *turnResumeSupervisor, hint PendingTurnHint) bool {
	if hint.InstructionID == "" {
		// No durable identity: the tail adjudicates.
		instructionID, dangling, err := danglingTailInstruction(ctx, reader, hint.SessionID)
		if err != nil {
			if log != nil {
				log.Warn("turn boot replay: hinted session's transcript read failed — skipping (never replay on an unverifiable tail)",
					zap.String("sessionID", hint.SessionID), zap.Error(err))
			}
			return false
		}
		if !dangling {
			// The newest message is an assistant row: no user instruction
			// exists above the cut's turn — the hint's session replays
			// anchored on the marker alone (the instruction identity was
			// never provable; the idempotency id is server-assigned and
			// the once-per-boot bound carries the once-ness).
			return supervisor.replayPendingTurn(ctx, hint.SessionID, "")
		}
		return supervisor.replayPendingTurn(ctx, hint.SessionID, instructionID)
	}

	// The identity-anchored form: walk newest-first until the cut's
	// instruction is found; any user row ABOVE it is post-cut human
	// activity — takeover, never replayed.
	took, err := userReengagedAbove(ctx, reader, hint.SessionID, hint.InstructionID)
	if err != nil {
		if log != nil {
			log.Warn("turn boot replay: hinted session's transcript read failed — skipping (never replay on an unverifiable tail)",
				zap.String("sessionID", hint.SessionID), zap.Error(err))
		}
		return false
	}
	if took {
		if log != nil {
			log.Info("turn boot replay: the user re-engaged after the cut — never replaying",
				zap.String("sessionID", hint.SessionID), zap.String("instructionID", hint.InstructionID))
		}
		return false
	}
	return supervisor.replayPendingTurn(ctx, hint.SessionID, hint.InstructionID)
}

// userReengagedAbove walks the session's transcript newest-first and
// reports whether a USER message exists newer than anchorID (i.e. above
// it in the newest-first walk, before the anchor is reached). The walk
// is bounded by the evidence page budget; the anchor not being found
// within the budget yields no verdict (nil) — the instruction identity
// was not provable in the walk, and the caller falls through to the
// replay (the marker anchors the cut; the once-per-boot bound carries
// the once-ness).
func userReengagedAbove(ctx context.Context, reader opencodeStoreReader, sessionID, anchorID string) (bool, error) {
	cursor := ""
	for page := 0; page < messageEvidencePageBudget; page++ {
		items, next, err := reader.fetchMessageEvidencePage(ctx, sessionID, cursor)
		if err != nil {
			return false, err
		}
		for _, it := range items {
			if it.ID == anchorID {
				return false, nil // the anchor reached: nothing newer is a user instruction
			}
			if it.Kind == "user" {
				return true, nil // a user instruction newer than the cut's — the human took over
			}
		}
		if next == "" {
			return false, nil // history exhausted without the anchor: no verdict, no takeover
		}
		cursor = next
	}
	return false, nil // page budget exhausted: no verdict, no takeover
}

// danglingTailInstruction reads the session's transcript tail (the
// newest-first first page) and reports whether it ends with a dangling
// user instruction — the newest message is a user message with no
// assistant turn after it — together with that instruction's identity.
// A first-page read error is the caller's unverifiable-truth skip; the
// first page alone decides the tail (newest-first: the tail lives on
// page one by construction).
func danglingTailInstruction(ctx context.Context, reader opencodeStoreReader, sessionID string) (instructionID string, dangling bool, err error) {
	items, _, err := reader.fetchMessageEvidencePage(ctx, sessionID, "")
	if err != nil {
		return "", false, err
	}
	if len(items) == 0 || items[0].Kind != "user" {
		return "", false, nil
	}
	return items[0].ID, true, nil
}

// waitBootReplayHarness polls the harness's health within the bounded
// wait (the supervisor spawns the child after this wiring; the sweep
// must not fire blind against a harness that is not answering, and must
// not wait unboundedly — the resource discipline: no wait outlives its
// bound).
func waitBootReplayHarness(ctx context.Context, client *OpenCodeClient) error {
	deadline := time.Now().Add(bootReplayHarnessWait)
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if healthy, _, err := client.IsHealthy(ctx); err == nil && healthy {
			return nil
		}
		if time.Now().After(deadline) {
			return errBootReplayHarnessUnreachable
		}
		sleepBootReplay(bootReplayHarnessPollEvery)
	}
}

// sleepBootReplay is the wait seam (tests inject an immediate return).
var sleepBootReplay = time.Sleep

// bootReplayReader builds the sweep's transcript reader over the boot
// client — the same store-truth seam the reseed reads (the
// construction-pinned generation arm: one bounded /api/info probe that
// latches; the boot pass is not a hot path).
func bootReplayReader(client *OpenCodeClient) opencodeStoreReader {
	return opencodeStoreReader{client: client, gen: newOCAskGeneration(client)}
}
