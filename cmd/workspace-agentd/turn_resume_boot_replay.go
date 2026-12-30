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
//     recreation) whose transcript tail DANGLES: the newest message is
//     a user instruction with no assistant turn after it. This is the
//     broad net for the tail-dangling sub-class, marker or no marker —
//     the refresh force, the eviction kills, and the compute-refresh
//     class all leave that shape when the cut lands before any output
//     persisted. A cut that landed mid-generation AFTER output started
//     leaves an assistant tail instead, which the sweep skips (it holds
//     no marker anchor to name the instruction); the hint arm
//     adjudicates assistant tails by the settled-finish guard below.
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

	// Arm 0: the authoritative cut set — the turns the previous process
	// was running when it died, from agentd's own durable record
	// (sessionstate/turncut.go), whatever the transcript's last role.
	// The arms below are the transcript-shaped fallbacks; a session
	// this arm adjudicated, or one whose turn the user stopped, is
	// never re-adjudicated by them.
	adjudicated, cutTargets, cutReplayed := replayTurnCuts(sweepCtx, reader, supervisor)
	targets += cutTargets
	replayed += cutReplayed
	skip := func(sid string) bool {
		if adjudicated[sid] {
			return true
		}
		if supervisor.turnCuts != nil && supervisor.turnCuts.TurnStopped(sid) {
			if log != nil {
				log.Info("turn boot replay: the user stopped this session's last turn — never replaying it",
					zap.String("sessionID", sid))
			}
			return true
		}
		return false
	}

	// Arm 1: the marker hint (the refresh cut's anchor).
	if hasHint && hint.SessionID != "" && !skip(hint.SessionID) {
		targets++
		if replayHintedSession(sweepCtx, reader, supervisor, hint) {
			replayed++
		}
	}

	// Arm 2: the claim-holder sweep (the broad net). Tail-dangling
	// worker sessions only — the transcript's newest message is a user
	// instruction with no assistant turn after it. Assistant tails are
	// the hint arm's adjudication (it holds the marker anchor; the
	// sweep does not).
	for _, sid := range bootReplayWorkerIDs() {
		if targets >= bootReplayMaxTargets {
			break
		}
		if sid == hint.SessionID && hasHint {
			continue // the hint arm already adjudicated this session
		}
		if skip(sid) {
			continue
		}
		tail, err := readTranscriptTail(sweepCtx, reader, sid)
		if err != nil {
			if log != nil {
				log.Warn("turn boot replay: transcript read failed — the session's truth is unverifiable, skipping (never replay on an unverifiable tail)",
					zap.String("sessionID", sid), zap.Error(err))
			}
			continue
		}
		if !tail.danglingUserInstruction {
			continue // the sweep fires on the tail-dangling sub-class only
		}
		targets++
		if supervisor.replayPendingTurn(sweepCtx, sid, tail.instructionID) {
			replayed++
		}
	}

	if log != nil {
		log.Info("turn boot replay: sweep complete",
			zap.Int("targets", targets), zap.Int("replayed", replayed))
	}
	return nil
}

// replayTurnCuts is the boot replay's authoritative arm: every turn
// agentd's durable record says the previous process was running at its
// death (or saw aborted inside the attribution window — opencode's own
// graceful-shutdown "Step interrupted"), re-driven once through the
// supervisor's ONE bounded contract. The record already excludes turns
// a user stopped and turns an earlier boot claimed. One transcript
// guard remains: a row still RUNNING whose transcript shows a settled
// assistant finish is a turn that completed while its idle event was
// lost with the process — it cut nothing and is not replayed. Returns
// the adjudicated sessions (the fallback arms skip them) and the
// target/replayed counts.
func replayTurnCuts(ctx context.Context, reader opencodeStoreReader, supervisor *turnResumeSupervisor) (map[string]bool, int, int) {
	adjudicated := map[string]bool{}
	j := supervisor.turnCuts
	if j == nil {
		return adjudicated, 0, 0
	}
	targets, replayed := 0, 0
	for _, c := range j.BootTurnCuts() {
		if targets >= bootReplayMaxTargets {
			break
		}
		adjudicated[c.SessionID] = true
		if c.EndedAt.IsZero() {
			tail, err := readTranscriptTail(ctx, reader, c.SessionID)
			if err != nil {
				if log != nil {
					log.Warn("turn boot replay: cut turn's transcript read failed — left for the next boot (never replay on an unverifiable tail)",
						zap.String("sessionID", c.SessionID), zap.Error(err))
				}
				continue
			}
			if tail.assistantTail && settledTurnFinish(tail.assistantFinish) {
				if log != nil {
					log.Info("turn boot replay: the recorded in-flight turn completed before the cut (a settled assistant tail) — not replaying",
						zap.String("sessionID", c.SessionID))
				}
				j.FinishTurnCutReplay(c.SessionID, false)
				continue
			}
		}
		targets++
		if !j.BeginTurnCutReplay(c.SessionID) {
			continue
		}
		fired := supervisor.replayPendingTurn(ctx, c.SessionID, c.InstructionID)
		j.FinishTurnCutReplay(c.SessionID, fired)
		if fired {
			replayed++
		}
		if log != nil {
			log.Info("turn boot replay: restart-cut turn adjudicated from the in-flight record",
				zap.String("sessionID", c.SessionID), zap.Bool("runningAtCut", c.EndedAt.IsZero()),
				zap.String("endCode", c.EndCode), zap.Bool("fired", fired))
		}
	}
	return adjudicated, targets, replayed
}

// replayHintedSession adjudicates the hinted session: the marker names
// the cut; the transcript decides. The walk newest-first from the tail
// down to the hint's instruction carries TWO refusals — a USER row
// newer than the instruction is the human taking over (the #1732
// takeover clock's boot-time form), and an assistant row whose finish
// SETTLED ("stop"/"length") is the turn completing inside the refresh
// grace window: the receipt's own invitation ("finish your thought and
// commit first") makes that the encouraged flow, the pod died having
// cut nothing of the turn, and replaying it would claim an
// interruption that never happened (the #1732 auditability amendment,
// inverted) and re-execute a completed instruction. Every other shape —
// the dangling user tail, the assistant tail whose finish carries the
// cut (unknown / error / a mid-turn tool-calls step / a row that never
// completed), the unprovable identity — is the cut's premise: the
// replay fires.
func replayHintedSession(ctx context.Context, reader opencodeStoreReader, supervisor *turnResumeSupervisor, hint PendingTurnHint) bool {
	if hint.InstructionID == "" {
		// No durable identity: the tail adjudicates.
		tail, err := readTranscriptTail(ctx, reader, hint.SessionID)
		if err != nil {
			if log != nil {
				log.Warn("turn boot replay: hinted session's transcript read failed — skipping (never replay on an unverifiable tail)",
					zap.String("sessionID", hint.SessionID), zap.Error(err))
			}
			return false
		}
		if tail.danglingUserInstruction {
			return supervisor.replayPendingTurn(ctx, hint.SessionID, tail.instructionID)
		}
		if tail.assistantTail && settledTurnFinish(tail.assistantFinish) {
			if log != nil {
				log.Info("turn boot replay: the hinted turn completed inside the grace window (a settled assistant tail) — the refresh cut nothing; not replaying",
					zap.String("sessionID", hint.SessionID))
			}
			return false
		}
		// The newest row is an assistant message whose finish carries
		// the cut (unknown/error/tool-calls/absent — the cut landed
		// mid-generation after output started) or the history is empty:
		// the marker alone anchors the replay (the instruction identity
		// was never provable; the idempotency id is server-assigned and
		// the once-per-boot bound carries the once-ness).
		return supervisor.replayPendingTurn(ctx, hint.SessionID, "")
	}

	// The identity-anchored form: walk newest-first until the cut's
	// instruction is found; the rows above it are the cut turn's own
	// output — a user row there is post-cut human activity (takeover)
	// and a settled assistant row is the turn completing inside the
	// grace window. Either refusal means never replayed.
	verdict, err := walkAboveAnchor(ctx, reader, hint.SessionID, hint.InstructionID)
	if err != nil {
		if log != nil {
			log.Warn("turn boot replay: hinted session's transcript read failed — skipping (never replay on an unverifiable tail)",
				zap.String("sessionID", hint.SessionID), zap.Error(err))
		}
		return false
	}
	switch {
	case verdict.tookOver:
		if log != nil {
			log.Info("turn boot replay: the user re-engaged after the cut — never replaying",
				zap.String("sessionID", hint.SessionID), zap.String("instructionID", hint.InstructionID))
		}
		return false
	case verdict.settled:
		if log != nil {
			log.Info("turn boot replay: the hinted turn completed inside the grace window (a settled assistant row above the instruction) — the refresh cut nothing; not replaying",
				zap.String("sessionID", hint.SessionID), zap.String("instructionID", hint.InstructionID))
		}
		return false
	}
	return supervisor.replayPendingTurn(ctx, hint.SessionID, hint.InstructionID)
}

// bootReplayWalkVerdict is the identity-anchored walk's verdict over
// the transcript rows newer than the cut's instruction anchor. Both
// verdicts refuse the replay; the zero verdict (neither proved within
// the walk) is the cut's premise.
type bootReplayWalkVerdict struct {
	// tookOver: a USER row newer than the anchor — the human re-engaged
	// after the cut (the #1732 takeover clock's boot-time form).
	tookOver bool
	// settled: an ASSISTANT row newer than the anchor whose finish is a
	// normal completion — the turn finished inside the refresh grace
	// window; the refresh cut nothing of it.
	settled bool
}

// walkAboveAnchor walks the session's transcript newest-first until the
// anchor is reached, classifying the rows newer than it: the first user
// row proves the takeover; the first settled assistant row proves the
// turn completed (a mid-turn assistant row — finish "tool-calls", the
// step whose continuation never arrived — refuses nothing, it is the
// cut's premise). Bounded by the evidence page budget; the anchor not
// being found within the budget yields the zero verdict — the
// instruction identity was not provable in the walk, and the caller
// falls through to the replay (the marker anchors the cut; the
// once-per-boot bound carries the once-ness).
func walkAboveAnchor(ctx context.Context, reader opencodeStoreReader, sessionID, anchorID string) (bootReplayWalkVerdict, error) {
	cursor := ""
	for page := 0; page < messageEvidencePageBudget; page++ {
		items, next, err := reader.fetchMessageEvidencePage(ctx, sessionID, cursor)
		if err != nil {
			return bootReplayWalkVerdict{}, err
		}
		for _, it := range items {
			if it.ID == anchorID {
				return bootReplayWalkVerdict{}, nil // the anchor reached: the rows above it refused nothing
			}
			switch {
			case it.Kind == "user":
				return bootReplayWalkVerdict{tookOver: true}, nil // a user instruction newer than the cut's
			case it.Kind == "assistant" && settledTurnFinish(it.Finish):
				return bootReplayWalkVerdict{settled: true}, nil // the turn's own output completed
			}
		}
		if next == "" {
			return bootReplayWalkVerdict{}, nil // history exhausted without the anchor: no verdict
		}
		cursor = next
	}
	return bootReplayWalkVerdict{}, nil // page budget exhausted: no verdict
}

// transcriptTail is the newest-first first page's tail verdict — the
// shape the replay arms adjudicate on (the tail lives on page one by
// construction).
type transcriptTail struct {
	// danglingUserInstruction: the newest row is a user instruction with
	// no assistant turn after it — the tail-dangling cut shape;
	// instructionID is that instruction's identity.
	danglingUserInstruction bool
	instructionID           string
	// assistantTail: the newest row is an assistant message — the cut
	// landed mid-generation after output started, or the turn completed
	// inside the grace window (settledTurnFinish on assistantFinish
	// distinguishes).
	assistantTail   bool
	assistantFinish string
}

// readTranscriptTail reads the session's transcript tail (the
// newest-first first page). An empty history yields the zero shape
// (neither flag — the callers' existing empty-history postures hold).
// A first-page read error is the caller's unverifiable-truth skip.
func readTranscriptTail(ctx context.Context, reader opencodeStoreReader, sessionID string) (transcriptTail, error) {
	items, _, err := reader.fetchMessageEvidencePage(ctx, sessionID, "")
	if err != nil {
		return transcriptTail{}, err
	}
	if len(items) == 0 {
		return transcriptTail{}, nil
	}
	switch items[0].Kind {
	case "user":
		return transcriptTail{danglingUserInstruction: true, instructionID: items[0].ID}, nil
	case "assistant":
		return transcriptTail{assistantTail: true, assistantFinish: items[0].Finish}, nil
	}
	return transcriptTail{}, nil
}

// settledTurnFinish reports whether an assistant row's finish value is
// a NORMAL completion — the boot-time form of the #1732 discriminator.
// The vocabulary is wire.go's own (the #1732 probe's record): "stop" is
// the clean end, "length" the context-window end — both normal;
// "unknown" (wire.TurnFinishUnknown) is the interrupted generation's
// wire shape, the value the classifier keys on; "error" is the
// partial-stream death (translate's AttachPartialTurnFailure contract);
// "tool-calls" is a mid-turn step whose continuation never arrived —
// dead at boot; "" is the row that never completed. The set is an
// ALLOW-LIST on purpose: every value outside it is the cut's premise,
// never the cut's refutation — an unrecognized future value must not
// read as a settled completion (that failure direction would re-drive
// an instruction whose state the walk could not prove completed).
func settledTurnFinish(finish string) bool {
	switch finish {
	case "stop", "length":
		return true
	}
	return false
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
