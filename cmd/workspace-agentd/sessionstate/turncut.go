// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstate

// turncut.go — the durable "a turn was in flight at the cut" record
// (tsk-vanilla-brochure-reviews, TurnLifecycle.tla's Reconcile arm:
// "a turn in flight with no durable ask: ABORTED_SYSTEM, #1732 resumes
// it").
//
// The 2026-12-30 aacdc929 restart: four sessions were cut mid-step and
// their transcripts ended in an ASSISTANT row ("aborted: Step
// interrupted" — opencode's own graceful-shutdown abort). The boot
// replay keyed on the transcript's last role (a dangling USER row), so
// none of them was re-driven. The transcript cannot tell that shape
// from a user's Stop: both are an aborted assistant step. agentd can —
// it saw the turn start, it sees every user Stop (the Act interrupt
// verb), and it knows whether its own process outlived the abort.
//
// The record (inflight-turns.json on the platform/ PVC, one row per
// session):
//
//   - busy RISING (a turn starts) writes a row stamped with this
//     process's boot id. A new turn replaces any older row: a later
//     turn is the user (or the harness) moving on.
//   - busy FALLING (the turn ends) deletes the row — unless the end
//     carried an interruption-class error (an abort signature or a
//     platform infra loss) and no user Stop was recorded for the turn.
//     Then the row is kept as "ended" and expires after the
//     attribution window. A process that outlives the window was not
//     cut, and the abort was something else, so the row is removed. A
//     process that dies inside the window leaves the row on disk: the
//     abort was the cut's own shutdown. This is the native-sidecar
//     ordering too: the main container's harness aborts first, and the
//     sidecar is stopped after it, inside the pod's termination grace.
//   - a user Stop (Act interrupt, any reason but the SYSTEM_* ones;
//     the MCP abort_session tool through NoteUserStop) latches on the
//     row. If no row exists yet (the Stop raced the turn's admission,
//     tsk-spatial-coach-picnics) it is held briefly and latches onto
//     the row the admission creates. A latched row is never replayed.
//
// At the next boot, New loads the previous process's rows. They are
// the cut set: a running row (the process died mid-turn) or an ended
// row (it died inside the window after the abort). The boot replay
// (package main) re-drives each once: BeginTurnCutReplay stamps the
// row durably BEFORE the fire, so a second boot never fires it again,
// and FinishTurnCutReplay removes it. A per-session rolling-hour count
// of boot replays rides the same file (the loop guard: a crash-looping
// pod cannot resume the same session forever).

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"go.uber.org/zap"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/lenaxia/llmsafespaces/pkg/agentd/sharedmode"
)

const turnCutFile = "inflight-turns.json"

const (
	// TurnCutAttributionWindowDefault is how long an interruption-class
	// turn end stays attributable to a cut. It covers the pod's
	// termination grace (40s default) plus the native sidecar's own stop
	// after the main container exits.
	TurnCutAttributionWindowDefault = 2 * time.Minute
	// TurnCutMaxAge drops rows whose newest stamp is older than this at
	// boot: a workspace parked for a day does not wake up re-driving
	// yesterday's turn.
	TurnCutMaxAge = 24 * time.Hour
	// TurnCutReplayHourlyCap bounds boot replays per session per rolling
	// hour, across restarts (the durable twin of ResumeHourlyCap).
	TurnCutReplayHourlyCap = 3
	// turnCutStopAdmissionSlack is how long a Stop that found no turn
	// waits for the turn whose admission it raced.
	turnCutStopAdmissionSlack = 30 * time.Second
)

// TurnCut is one turn the previous process was running (or had just
// seen aborted) when it died.
type TurnCut struct {
	SessionID string
	// InstructionID is the turn's newest user message id, when the fold
	// saw one — the resume prompt's idempotency key source.
	InstructionID string
	StartedAt     time.Time
	// EndedAt is zero when the turn was still running at the cut.
	EndedAt    time.Time
	EndCode    string
	EndMessage string
}

type turnCutRow struct {
	SessionID       string     `json:"sessionId"`
	Boot            string     `json:"boot"`
	StartedAt       time.Time  `json:"startedAt"`
	InstructionID   string     `json:"instructionId,omitempty"`
	EndedAt         *time.Time `json:"endedAt,omitempty"`
	EndCode         string     `json:"endCode,omitempty"`
	EndMessage      string     `json:"endMessage,omitempty"`
	StopRequestedAt *time.Time `json:"stopRequestedAt,omitempty"`
	ReplayStartedAt *time.Time `json:"replayStartedAt,omitempty"`
}

type turnCutFileBody struct {
	Rows    map[string]turnCutRow  `json:"rows"`
	Replays map[string][]time.Time `json:"replays,omitempty"`
}

type turnCutStore struct {
	path   string
	boot   string
	window time.Duration
	body   turnCutFileBody
	// pendingStop holds a Stop that found no row (in memory: the turn
	// it raced is admitted within seconds, in this same process).
	pendingStop map[string]time.Time
	// expiry tokens: an ended row's timer removes it only if the row is
	// still the one it was armed for.
	expiry map[string]uint64
	nextTk uint64
}

func newTurnCutBoot() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("boot-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

func openTurnCutStore(dir string, window time.Duration) (*turnCutStore, error) {
	if window <= 0 {
		window = TurnCutAttributionWindowDefault
	}
	s := &turnCutStore{
		path:        filepath.Join(dir, turnCutFile),
		boot:        newTurnCutBoot(),
		window:      window,
		body:        turnCutFileBody{Rows: map[string]turnCutRow{}, Replays: map[string][]time.Time{}},
		pendingStop: map[string]time.Time{},
		expiry:      map[string]uint64{},
	}
	raw, err := os.ReadFile(s.path)
	if os.IsNotExist(err) {
		return s, nil
	}
	if err != nil {
		return s, fmt.Errorf("in-flight turn record unreadable, starting empty: %w", err)
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return s, nil
	}
	var body turnCutFileBody
	if err := json.Unmarshal(raw, &body); err != nil {
		return s, fmt.Errorf("in-flight turn record unreadable, starting empty: %w", err)
	}
	if body.Rows != nil {
		s.body.Rows = body.Rows
	}
	if body.Replays != nil {
		s.body.Replays = body.Replays
	}
	now := time.Now()
	for sid, row := range s.body.Rows {
		newest := row.StartedAt
		if row.EndedAt != nil && row.EndedAt.After(newest) {
			newest = *row.EndedAt
		}
		if now.Sub(newest) > TurnCutMaxAge {
			delete(s.body.Rows, sid)
		}
	}
	for sid, ts := range s.body.Replays {
		var kept []time.Time
		for _, at := range ts {
			if now.Sub(at) < time.Hour {
				kept = append(kept, at)
			}
		}
		if len(kept) == 0 {
			delete(s.body.Replays, sid)
		} else {
			s.body.Replays[sid] = kept
		}
	}
	return s, nil
}

// turnCutSync is the fsync seam (tests count it; production syncs).
var turnCutSync = func(f *os.File) error { return f.Sync() }

// persist is the asks.go discipline: temp + fsync + rename + dir fsync.
func (s *turnCutStore) persist() error {
	b, err := json.Marshal(s.body)
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	f, err := sharedmode.OpenFresh(tmp, os.O_WRONLY)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return err
	}
	if err := turnCutSync(f); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		return err
	}
	d, err := os.Open(filepath.Dir(s.path))
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return turnCutSync(d)
}

// turnCutEligibleEnd reports whether a turn's terminal error reads as an
// interruption (the cut's own shutdown abort, or a platform infra loss)
// rather than a provider verdict that a replay would only repeat. The
// abort/interrupt family is recognized here; the infra-loss vocabulary is
// pkg/session's (Config.TurnCutInfraLoss — injected at wiring, the
// module seal keeps this package off pkg/session).
func (a *Authority) turnCutEligibleEnd(code, msg string) bool {
	if code == "" && msg == "" {
		return false
	}
	s := strings.ToLower(code + " " + msg)
	if strings.Contains(s, "abort") || strings.Contains(s, "interrupt") {
		return true
	}
	return a.cfg.TurnCutInfraLoss != nil && a.cfg.TurnCutInfraLoss(code, msg)
}

// --- Authority hooks (a.mu held) -------------------------------------------

// turnCutFoldLocked runs after one event's fold. wasBusy is the record's
// busy flag before the event.
func (a *Authority) turnCutFoldLocked(sid string, rec *sessionRecord, wasBusy bool, evt *abiv1.Event) {
	if a.turnCuts == nil || sid == "" || rec == nil {
		return
	}
	switch evt.Type {
	case abiv1.EventType_EVENT_TYPE_MESSAGE_START:
		if m := evt.GetMessage(); m.GetType() == abiv1.MessageType_MESSAGE_TYPE_USER {
			id := evt.GetMessageId()
			if id == "" {
				id = m.GetId()
			}
			if id != "" {
				rec.turnCutInstruction = id
			}
		}
	case abiv1.EventType_EVENT_TYPE_MESSAGE_END:
		if m := evt.GetMessage(); m.GetType() == abiv1.MessageType_MESSAGE_TYPE_ASSISTANT {
			if e := m.GetError(); e != nil {
				rec.turnCutErr = &abiv1.Error{Code: e.GetCode(), Message: e.GetMessage()}
			} else {
				rec.turnCutErr = nil // a clean step after a retried failure
			}
		}
	case abiv1.EventType_EVENT_TYPE_ERROR:
		if e := evt.GetError(); e != nil {
			rec.turnCutErr = &abiv1.Error{Code: e.GetCode(), Message: e.GetMessage()}
		}
	}
	switch {
	case !wasBusy && rec.busy:
		a.turnCutStartLocked(sid, rec.turnCutInstruction)
		rec.turnCutErr = nil
	case wasBusy && rec.busy && evt.Type == abiv1.EventType_EVENT_TYPE_MESSAGE_START &&
		evt.GetMessage().GetType() == abiv1.MessageType_MESSAGE_TYPE_USER:
		// A prompt drained at a step boundary with no idle edge (W2): the
		// row follows the newest instruction.
		a.turnCutNoteInstructionLocked(sid, rec.turnCutInstruction)
	case wasBusy && !rec.busy:
		a.turnCutEndLocked(sid, rec.turnCutErr)
	}
}

func (a *Authority) turnCutStartLocked(sid, instruction string) {
	s := a.turnCuts
	now := time.Now().UTC()
	row := turnCutRow{SessionID: sid, Boot: s.boot, StartedAt: now, InstructionID: instruction}
	if at, ok := s.pendingStop[sid]; ok {
		delete(s.pendingStop, sid)
		if now.Sub(at) <= turnCutStopAdmissionSlack {
			stop := at
			row.StopRequestedAt = &stop
		}
	}
	delete(s.expiry, sid)
	s.body.Rows[sid] = row
	a.persistTurnCutsLocked("turn start")
}

func (a *Authority) turnCutNoteInstructionLocked(sid, instruction string) {
	row, ok := a.turnCuts.body.Rows[sid]
	if !ok || row.Boot != a.turnCuts.boot || instruction == "" || row.InstructionID == instruction {
		return
	}
	row.InstructionID = instruction
	a.turnCuts.body.Rows[sid] = row
	a.persistTurnCutsLocked("turn instruction")
}

// turnCutEndLocked classifies a busy-falling edge. Only THIS process's
// rows are touched: a row the previous process left is the cut set, and
// this boot's own reseed idles must not erase it before the replay runs.
func (a *Authority) turnCutEndLocked(sid string, endErr *abiv1.Error) {
	s := a.turnCuts
	row, ok := s.body.Rows[sid]
	if !ok || row.Boot != s.boot {
		return
	}
	code, msg := endErr.GetCode(), endErr.GetMessage()
	if row.StopRequestedAt != nil {
		// The user stopped it: kept as a tombstone until the next turn
		// replaces it, so no replay arm (the transcript-shaped sweep
		// included) ever re-drives the stopped turn.
		now := time.Now().UTC()
		row.EndedAt = &now
		row.EndCode, row.EndMessage = code, msg
		s.body.Rows[sid] = row
		delete(s.expiry, sid)
		a.persistTurnCutsLocked("stopped turn end")
		return
	}
	if endErr == nil || !a.turnCutEligibleEnd(code, msg) {
		delete(s.body.Rows, sid)
		delete(s.expiry, sid)
		a.persistTurnCutsLocked("turn end")
		return
	}
	now := time.Now().UTC()
	row.EndedAt = &now
	row.EndCode, row.EndMessage = code, msg
	s.body.Rows[sid] = row
	s.nextTk++
	tk := s.nextTk
	s.expiry[sid] = tk
	a.persistTurnCutsLocked("interrupted turn end")
	time.AfterFunc(s.window, func() { a.expireTurnCut(sid, tk) })
}

// expireTurnCut removes an ended row once the process has outlived the
// attribution window: whatever aborted the turn, it was not this
// process's death.
func (a *Authority) expireTurnCut(sid string, tk uint64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.turnCuts
	if s == nil || s.expiry[sid] != tk {
		return
	}
	delete(s.expiry, sid)
	if row, ok := s.body.Rows[sid]; ok && row.Boot == s.boot && row.EndedAt != nil {
		delete(s.body.Rows, sid)
		a.persistTurnCutsLocked("interrupted turn outlived")
	}
}

func (a *Authority) noteUserStopLocked(sid string) {
	s := a.turnCuts
	if s == nil || sid == "" {
		return
	}
	now := time.Now().UTC()
	row, ok := s.body.Rows[sid]
	if !ok {
		s.pendingStop[sid] = now
		return
	}
	if row.StopRequestedAt == nil {
		row.StopRequestedAt = &now
		s.body.Rows[sid] = row
		a.persistTurnCutsLocked("user stop")
	}
}

func (a *Authority) persistTurnCutsLocked(what string) {
	if err := a.turnCuts.persist(); err != nil {
		a.logger.Warn("sessionstate: in-flight turn record not persisted — a restart now may miss (or skip) this turn's resume",
			zap.String("change", what), zap.Error(err))
	}
}

// --- the boot replay's surface ---------------------------------------------

// NoteUserStop records a user's (or a user-directed agent's) Stop that
// reached the harness outside the Act surface — the MCP abort_session
// tool. The Act interrupt verb records its own. A stopped turn is never
// replayed after a restart.
func (a *Authority) NoteUserStop(sessionID string) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.noteUserStopLocked(sessionID)
}

// BootTurnCuts returns the turns the PREVIOUS process was running when
// it died (or had just seen aborted, inside the attribution window) and
// that no user stopped: the authoritative cut set, whatever the
// transcript's last role. Rows a user stopped, rows already replayed by
// an earlier boot, and rows older than TurnCutMaxAge are not returned.
func (a *Authority) BootTurnCuts() []TurnCut {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.turnCuts
	if s == nil {
		return nil
	}
	now := time.Now()
	var out []TurnCut
	for sid, row := range s.body.Rows {
		if row.Boot == s.boot || row.StopRequestedAt != nil || row.ReplayStartedAt != nil {
			continue
		}
		newest := row.StartedAt
		if row.EndedAt != nil && row.EndedAt.After(newest) {
			newest = *row.EndedAt
		}
		if now.Sub(newest) > TurnCutMaxAge {
			continue
		}
		c := TurnCut{SessionID: sid, InstructionID: row.InstructionID, StartedAt: row.StartedAt,
			EndCode: row.EndCode, EndMessage: row.EndMessage}
		if row.EndedAt != nil {
			c.EndedAt = *row.EndedAt
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SessionID < out[j].SessionID })
	return out
}

// TurnStopped reports whether a user Stop is latched on the session's
// newest turn (this process's or the previous one's): until a new turn
// replaces the row, no auto-resume may re-drive it. The transcript-shaped
// replay arms consult it too — a Stop that raced the turn's admission
// leaves the same dangling user row a cut does.
func (a *Authority) TurnStopped(sessionID string) bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.turnCuts
	if s == nil {
		return false
	}
	row, ok := s.body.Rows[sessionID]
	return ok && row.StopRequestedAt != nil
}

// BeginTurnCutReplay claims one cut turn for its single re-drive. It
// refuses (false) when the row is gone or superseded by a newer turn,
// a user stopped it, an earlier boot already claimed it, the session
// holds a durable ask (TurnLifecycle.tla A1: the answer resumes that
// turn), or the session hit TurnCutReplayHourlyCap. The claim is
// persisted BEFORE the caller fires, so a second boot never fires the
// same turn again (at most once across restarts).
func (a *Authority) BeginTurnCutReplay(sessionID string) bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.turnCuts
	if s == nil {
		return false
	}
	row, ok := s.body.Rows[sessionID]
	if !ok || row.Boot == s.boot || row.ReplayStartedAt != nil {
		return false
	}
	refuse := ""
	switch {
	case row.StopRequestedAt != nil:
		refuse = "the user stopped this turn"
	case a.hasDurableAskLocked(sessionID):
		refuse = "the turn ended awaiting the user's input — the answer resumes it (TurnLifecycle A1)"
	case a.turnCutReplaysLocked(sessionID, time.Now()) >= TurnCutReplayHourlyCap:
		refuse = "the session hit the boot-replay hourly cap (crash-loop guard)"
	}
	if refuse != "" {
		delete(s.body.Rows, sessionID)
		a.persistTurnCutsLocked("cut turn refused")
		a.logger.Info("sessionstate: restart-cut turn not replayed",
			zap.String("session", sessionID), zap.String("reason", refuse))
		return false
	}
	now := time.Now().UTC()
	row.ReplayStartedAt = &now
	s.body.Rows[sessionID] = row
	a.persistTurnCutsLocked("cut turn replay claimed")
	return true
}

// FinishTurnCutReplay settles a claimed cut turn: the row is removed
// (unless a newer turn already replaced it) and a landed re-drive counts
// against the session's rolling-hour cap.
func (a *Authority) FinishTurnCutReplay(sessionID string, fired bool) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.turnCuts
	if s == nil {
		return
	}
	if row, ok := s.body.Rows[sessionID]; ok && row.Boot != s.boot {
		delete(s.body.Rows, sessionID)
	}
	if fired {
		now := time.Now().UTC()
		s.body.Replays[sessionID] = append(a.prunedTurnCutReplaysLocked(sessionID, now), now)
	}
	a.persistTurnCutsLocked("cut turn replay settled")
}

func (a *Authority) prunedTurnCutReplaysLocked(sid string, now time.Time) []time.Time {
	var kept []time.Time
	for _, at := range a.turnCuts.body.Replays[sid] {
		if now.Sub(at) < time.Hour {
			kept = append(kept, at)
		}
	}
	if len(kept) == 0 {
		delete(a.turnCuts.body.Replays, sid)
	}
	return kept
}

func (a *Authority) turnCutReplaysLocked(sid string, now time.Time) int {
	return len(a.prunedTurnCutReplaysLocked(sid, now))
}
