// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

// turntail.go — #2222 gap 4: the durable-tail turn classifier. pi's
// session .jsonl IS the durable harness state, and a mid-turn pod
// restart leaves a SPECIFIC shape in it: the run persisted the user
// message entry (message-types.md: the run starts by persisting the
// user entry; assistant "pending" messages are the only non-persisted
// kind), the run's completed messages persisted as they completed,
// and NOTHING terminal followed — the process died before the loop
// could settle. Reading that tail answers, with no live child and no
// event stream (both died with the pod), whether the last turn was
// interrupted mid-run.
//
// The classification (session-format.md's message roles + the
// assistant stopReason markers):
//
//   - tail = USER entry            → INTERRUPTED — the prompt landed
//     and no assistant response ever persisted (the generation was
//     cut before its first message completed, or the run never got
//     past the prompt).
//   - tail = TOOLRESULT / BASH-EXECUTION entry → INTERRUPTED — the
//     results fed back and the loop owes the next assistant message.
//   - tail = ASSISTANT entry       → the loop's own record decides:
//     stopReason "aborted" is the USER-ABORT marker and "error" the
//     provider-error marker (both: NOT interrupted — the #1732
//     amendment's hard rule, user aborts never auto-resume; the
//     markers are durable on pi, so the rule needs no event ledger);
//     a toolCall content block means the loop continued past this
//     message (results feed back — the run only settles on a
//     tool-less terminal message), so the tail is INTERRUPTED
//     (mid-tool-run or pre-next-generation); anything else is the
//     clean terminal message → NOT interrupted.
//   - no turn-bearing message in the tail (system loadout, session
//     renames, compaction, custom state — walking back past
//     maintenance entries) → NOT interrupted (conservative: no
//     turn signal, no resume).
//
// The read is the FILE surface (Transport.OpenSessionFile — the
// bridge's GET /sessions/{id}/file), never the RPC surface: a scan
// must not attach children (the #2165 pump ruling — a per-row child
// is ~79 MiB and the file works while pi is down). Streaming and
// defensive like every sessionfile.go consumer: unknown kinds and
// torn lines are skipped, never fatal.

import (
	"context"
	"time"
)

// TurnTailKind names the durable tail's class (logs and pins read it).
type TurnTailKind string

const (
	// TurnTailEmpty: no turn-bearing message entry in the file.
	TurnTailEmpty TurnTailKind = "empty"
	// TurnTailUser: the user's prompt persisted, no assistant landed.
	TurnTailUser TurnTailKind = "user"
	// TurnTailToolLoop: assistant-with-toolCall / toolResult /
	// bashExecution tail — the tool loop never completed.
	TurnTailToolLoop TurnTailKind = "tool_loop"
	// TurnTailClean: a terminal tool-less assistant message.
	TurnTailClean TurnTailKind = "clean"
	// TurnTailAborted: the user-abort marker (stopReason "aborted").
	TurnTailAborted TurnTailKind = "aborted"
	// TurnTailErrored: the provider-error marker (stopReason "error").
	TurnTailErrored TurnTailKind = "errored"
	// TurnTailOther: message roles with no turn signal (system,
	// compactionSummary, non-display custom).
	TurnTailOther TurnTailKind = "other"
)

// TurnTail is one session's durable-tail verdict.
type TurnTail struct {
	// SessionID echoes the scanned session's id.
	SessionID string
	// Interrupted reports whether the last turn never completed —
	// the roll-classified-loss shape a supervisor may re-drive.
	Interrupted bool
	// Kind names the tail's class.
	Kind TurnTailKind
	// LastAt is the tail entry's own timestamp (message millis, else
	// the entry's ISO stamp; zero for the empty shape) — the
	// staleness clock.
	LastAt time.Time
}

// ReadTurnTail scans the persisted session file (the durable harness
// state — no child attach, works while pi is down) and classifies the
// active branch's last turn. A session whose file is absent surfaces
// an error wrapping agent.ErrSessionNotFound (the caller skips it —
// a gone session has no turn to resume).
func (a *Adapter) ReadTurnTail(ctx context.Context, userID, workspaceID, sessionID string) (*TurnTail, error) {
	if err := validateSessionID(sessionID); err != nil {
		return nil, err
	}
	rc, err := a.transport.OpenSessionFile(ctx, userID, workspaceID, sessionID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	sum, err := scanSessionFile(rc)
	if err != nil {
		return nil, err
	}
	return classifyTurnTail(sessionID, sum), nil
}

// classifyTurnTail walks the active branch from the leaf looking for
// the last turn-bearing message entry, skipping maintenance entries
// (renames, compaction, model switches) the way a settled run leaves
// behind after its terminal message.
func classifyTurnTail(sessionID string, sum *sessionFileSummary) *TurnTail {
	byID := make(map[string]*piEntry, len(sum.Entries))
	for i := range sum.Entries {
		byID[sum.Entries[i].ID] = &sum.Entries[i]
	}
	branch := activeBranch(byID, sum.LeafID)
	for i := len(branch) - 1; i >= 0; i-- {
		e := branch[i]
		if e.Message == nil {
			continue // model_change / session_info / compaction / custom state
		}
		switch e.Message.Role {
		case "user":
			return &TurnTail{
				SessionID:   sessionID,
				Interrupted: true,
				Kind:        TurnTailUser,
				LastAt:      e.Message.createdAt(e),
			}
		case "toolResult", "bashExecution":
			return &TurnTail{
				SessionID:   sessionID,
				Interrupted: true,
				Kind:        TurnTailToolLoop,
				LastAt:      e.Message.createdAt(e),
			}
		case "assistant":
			t := &TurnTail{SessionID: sessionID, LastAt: e.Message.createdAt(e)}
			switch e.Message.StopReason {
			case "aborted":
				t.Kind = TurnTailAborted
				return t
			case "error":
				t.Kind = TurnTailErrored
				return t
			}
			if messageHasToolCall(e.Message) {
				t.Kind = TurnTailToolLoop
				t.Interrupted = true
				return t
			}
			t.Kind = TurnTailClean
			return t
		default:
			// system loadout, compactionSummary, custom, unknown roles:
			// maintenance — keep walking toward the prior turn.
			continue
		}
	}
	return &TurnTail{SessionID: sessionID, Kind: TurnTailEmpty}
}

// messageHasToolCall reports whether an assistant message carries a
// toolCall content block — the loop-continues signal.
func messageHasToolCall(m *piAgentMessage) bool {
	if m == nil {
		return false
	}
	for _, blk := range m.blocks() {
		if blk.Type == "toolCall" {
			return true
		}
	}
	return false
}
