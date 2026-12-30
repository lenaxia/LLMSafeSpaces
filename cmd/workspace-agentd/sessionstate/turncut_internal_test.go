package sessionstate

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// tsk-vanilla-brochure-reviews: the durable in-flight turn record is the
// authoritative "a turn was in flight at the cut" signal. Each New on the
// same PlatformDir is one agentd boot; dropping an authority without
// folding the turn's end is the process dying mid-turn.

type turnCutRig struct {
	dir    string
	window time.Duration
	actor  *countingActor
}

func newTurnCutRig(t *testing.T) *turnCutRig {
	return &turnCutRig{dir: t.TempDir(), window: time.Minute, actor: &countingActor{}}
}

// boot starts one agentd process over the rig's PVC.
func (r *turnCutRig) boot(t *testing.T) *Authority {
	t.Helper()
	a, err := New(Config{
		PlatformDir: r.dir,
		Parser:      &reseedTestParser{},
		Passwords:   []string{"pw"},
		Store:       &askTestStore{states: map[string]SessionSeed{}},
		Actor:       r.actor,
		Capabilities: &abiv1.CapabilityReport{SupportedActions: []abiv1.ActionType{
			abiv1.ActionType_ACTION_TYPE_INTERRUPT,
		}},
		TurnCutWindow: r.window,
		TurnCutInfraLoss: func(code, msg string) bool {
			return strings.Contains(msg, "stream ended without finish_reason")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	return a
}

func userPrompt(sid, id string) *abiv1.Event {
	return &abiv1.Event{SessionId: sid, Type: abiv1.EventType_EVENT_TYPE_MESSAGE_START, MessageId: id,
		Message: &abiv1.Message{Id: id, SessionId: sid, Type: abiv1.MessageType_MESSAGE_TYPE_USER}}
}

func status(sid string, st abiv1.SessionStatus) *abiv1.Event {
	return &abiv1.Event{SessionId: sid, Type: abiv1.EventType_EVENT_TYPE_SESSION_STATUS, Status: st}
}

func stepFailed(sid, code, msg string) *abiv1.Event {
	return &abiv1.Event{SessionId: sid, Type: abiv1.EventType_EVENT_TYPE_ERROR, Error: &abiv1.Error{Code: code, Message: msg}}
}

func assistantEnd(sid, id string) *abiv1.Event {
	return &abiv1.Event{SessionId: sid, Type: abiv1.EventType_EVENT_TYPE_MESSAGE_END, MessageId: id,
		Message: &abiv1.Message{Id: id, SessionId: sid, Type: abiv1.MessageType_MESSAGE_TYPE_ASSISTANT}}
}

func startTurn(a *Authority, sid, instruction string) {
	a.IngestForTest(userPrompt(sid, instruction))
	a.IngestForTest(status(sid, abiv1.SessionStatus_SESSION_STATUS_BUSY))
}

// opencode's own graceful-shutdown abort: the transcript ends in an
// ASSISTANT row "aborted: Step interrupted" — the 2026-12-30 aacdc929 shape.
func shutdownAbort(a *Authority, sid string) {
	a.IngestForTest(stepFailed(sid, "aborted", "Step interrupted"))
	a.IngestForTest(status(sid, abiv1.SessionStatus_SESSION_STATUS_IDLE))
}

func cutIDs(cuts []TurnCut) []string {
	var out []string
	for _, c := range cuts {
		out = append(out, c.SessionID)
	}
	return out
}

func replayAll(a *Authority) int {
	fired := 0
	for _, c := range a.BootTurnCuts() {
		if a.BeginTurnCutReplay(c.SessionID) {
			fired++
			a.FinishTurnCutReplay(c.SessionID, true)
		}
	}
	return fired
}

func TestTurnCut_AssistantTailAbortAtShutdown_ResumedOnceAcrossDoubleBoot(t *testing.T) {
	r := newTurnCutRig(t)
	a1 := r.boot(t)
	startTurn(a1, "ses_a", "msg_u1")
	a1.IngestForTest(assistantEnd("ses_a", "msg_a1")) // output started: an assistant tail
	shutdownAbort(a1, "ses_a")
	// the process dies inside the attribution window

	a2 := r.boot(t)
	cuts := a2.BootTurnCuts()
	if len(cuts) != 1 || cuts[0].SessionID != "ses_a" {
		t.Fatalf("boot 2 cut set = %v, want [ses_a] (an assistant-tail turn the restart cut)", cutIDs(cuts))
	}
	if cuts[0].InstructionID != "msg_u1" || cuts[0].EndCode != "aborted" || cuts[0].EndedAt.IsZero() {
		t.Fatalf("cut = %+v, want the instruction id and the shutdown abort recorded", cuts[0])
	}
	if got := replayAll(a2); got != 1 {
		t.Fatalf("boot 2 replayed %d, want 1", got)
	}

	a3 := r.boot(t)
	if cuts := a3.BootTurnCuts(); len(cuts) != 0 {
		t.Fatalf("boot 3 cut set = %v, want empty (the turn is resumed exactly once)", cutIDs(cuts))
	}
}

func TestTurnCut_RunningAtDeath_IsCut(t *testing.T) {
	r := newTurnCutRig(t)
	a1 := r.boot(t)
	startTurn(a1, "ses_a", "msg_u1") // SIGKILL / OOM: no end event at all
	a2 := r.boot(t)
	cuts := a2.BootTurnCuts()
	if len(cuts) != 1 || !cuts[0].EndedAt.IsZero() {
		t.Fatalf("cut set = %+v, want the running turn", cuts)
	}
}

// A crash between the claim and the settle never fires the turn twice.
func TestTurnCut_ClaimIsDurableBeforeTheFire(t *testing.T) {
	r := newTurnCutRig(t)
	a1 := r.boot(t)
	startTurn(a1, "ses_a", "msg_u1")
	a2 := r.boot(t)
	if !a2.BeginTurnCutReplay("ses_a") {
		t.Fatal("boot 2 must claim the cut turn")
	}
	if a2.BeginTurnCutReplay("ses_a") {
		t.Fatal("a second claim in the same boot must be refused")
	}
	// boot 2 dies before FinishTurnCutReplay
	a3 := r.boot(t)
	if cuts := a3.BootTurnCuts(); len(cuts) != 0 {
		t.Fatalf("boot 3 cut set = %v, want empty (boot 2 claimed it)", cutIDs(cuts))
	}
	if a3.BeginTurnCutReplay("ses_a") {
		t.Fatal("boot 3 must not claim a turn boot 2 already claimed")
	}
}

func TestTurnCut_UserStopViaAct_NeverResumed(t *testing.T) {
	r := newTurnCutRig(t)
	a1 := r.boot(t)
	startTurn(a1, "ses_a", "msg_u1")
	turn := a1.sessions["ses_a"].turnID
	req := &abiv1.ActionRequest{SessionId: "ses_a", Action: &abiv1.ActionRequest_Interrupt{Interrupt: &abiv1.InterruptAction{
		Reason: abiv1.InterruptReason_INTERRUPT_REASON_USER, IfTurnSeq: &turn}}}
	if _, err := a1.act(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	// the harness's abort lands — the same wire shape as the shutdown abort
	shutdownAbort(a1, "ses_a")
	if !a1.TurnStopped("ses_a") {
		t.Fatal("the user's Stop must stay latched until the next turn")
	}

	a2 := r.boot(t)
	if cuts := a2.BootTurnCuts(); len(cuts) != 0 {
		t.Fatalf("cut set = %v, want empty (the user stopped it)", cutIDs(cuts))
	}
	if !a2.TurnStopped("ses_a") {
		t.Fatal("the next boot must still know the user stopped the session's last turn (the transcript-shaped arms consult it)")
	}
	if a2.BeginTurnCutReplay("ses_a") {
		t.Fatal("a stopped turn must never be claimed")
	}
}

// The Stop lands, the abort has not, and the pod dies: still never resumed.
func TestTurnCut_StopLatchedOnRunningTurn_NeverResumed(t *testing.T) {
	r := newTurnCutRig(t)
	a1 := r.boot(t)
	startTurn(a1, "ses_a", "msg_u1")
	a1.NoteUserStop("ses_a")
	a2 := r.boot(t)
	if cuts := a2.BootTurnCuts(); len(cuts) != 0 {
		t.Fatalf("cut set = %v, want empty", cutIDs(cuts))
	}
}

// tsk-spatial-coach-picnics: a Stop refused because it raced the turn's
// admission still latches on the turn the admission then starts.
func TestTurnCut_StopRacingAdmission_LatchesOnTheAdmittedTurn(t *testing.T) {
	r := newTurnCutRig(t)
	a1 := r.boot(t)
	a1.NoteUserStop("ses_a") // no turn yet
	startTurn(a1, "ses_a", "msg_u1")
	if !a1.TurnStopped("ses_a") {
		t.Fatal("the admitted turn must inherit the raced Stop")
	}
	a2 := r.boot(t)
	if cuts := a2.BootTurnCuts(); len(cuts) != 0 {
		t.Fatalf("cut set = %v, want empty", cutIDs(cuts))
	}
}

// The user's next send is a new turn: the latch does not carry over.
func TestTurnCut_NextTurnClearsTheStop(t *testing.T) {
	r := newTurnCutRig(t)
	a1 := r.boot(t)
	startTurn(a1, "ses_a", "msg_u1")
	a1.NoteUserStop("ses_a")
	shutdownAbort(a1, "ses_a")
	startTurn(a1, "ses_a", "msg_u2")
	if a1.TurnStopped("ses_a") {
		t.Fatal("a new turn must clear the previous turn's Stop")
	}
	a2 := r.boot(t)
	if cuts := a2.BootTurnCuts(); len(cuts) != 1 || cuts[0].InstructionID != "msg_u2" {
		t.Fatalf("cut set = %+v, want the new turn", cuts)
	}
}

func TestTurnCut_CleanCompletion_NotCut(t *testing.T) {
	r := newTurnCutRig(t)
	a1 := r.boot(t)
	startTurn(a1, "ses_a", "msg_u1")
	a1.IngestForTest(assistantEnd("ses_a", "msg_a1"))
	a1.IngestForTest(status("ses_a", abiv1.SessionStatus_SESSION_STATUS_IDLE))
	a2 := r.boot(t)
	if cuts := a2.BootTurnCuts(); len(cuts) != 0 {
		t.Fatalf("cut set = %v, want empty", cutIDs(cuts))
	}
}

// A provider verdict (a policy refusal) would fail the same way again.
func TestTurnCut_ProviderErrorEnd_NotCut(t *testing.T) {
	r := newTurnCutRig(t)
	a1 := r.boot(t)
	startTurn(a1, "ses_a", "msg_u1")
	a1.IngestForTest(stepFailed("ses_a", "provider_policy_refusal", "The request was blocked by the cyber_policy"))
	a1.IngestForTest(status("ses_a", abiv1.SessionStatus_SESSION_STATUS_IDLE))
	a2 := r.boot(t)
	if cuts := a2.BootTurnCuts(); len(cuts) != 0 {
		t.Fatalf("cut set = %v, want empty", cutIDs(cuts))
	}
}

// The infra-loss family (the injected pkg/session rule) counts as a cut.
func TestTurnCut_InfraLossEnd_IsCut(t *testing.T) {
	r := newTurnCutRig(t)
	a1 := r.boot(t)
	startTurn(a1, "ses_a", "msg_u1")
	a1.IngestForTest(stepFailed("ses_a", "provider_error", "stream ended without finish_reason"))
	a1.IngestForTest(status("ses_a", abiv1.SessionStatus_SESSION_STATUS_IDLE))
	a2 := r.boot(t)
	if cuts := a2.BootTurnCuts(); len(cuts) != 1 {
		t.Fatalf("cut set = %v, want [ses_a]", cutIDs(cuts))
	}
}

// An abort the process outlived was not the cut (a Stop agentd did not
// witness, a harness-side abort): the row expires with the window.
func TestTurnCut_AbortTheProcessOutlived_NotCut(t *testing.T) {
	r := newTurnCutRig(t)
	r.window = 30 * time.Millisecond
	a1 := r.boot(t)
	startTurn(a1, "ses_a", "msg_u1")
	shutdownAbort(a1, "ses_a")
	deadline := time.Now().Add(2 * time.Second)
	for {
		a1.mu.Lock()
		_, still := a1.turnCuts.body.Rows["ses_a"]
		a1.mu.Unlock()
		if !still {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the ended row never expired")
		}
		time.Sleep(10 * time.Millisecond)
	}
	a2 := r.boot(t)
	if cuts := a2.BootTurnCuts(); len(cuts) != 0 {
		t.Fatalf("cut set = %v, want empty", cutIDs(cuts))
	}
}

// A new turn after the restart (the user moved on) supersedes the cut.
func TestTurnCut_NewTurnAfterBoot_SupersedesTheCut(t *testing.T) {
	r := newTurnCutRig(t)
	a1 := r.boot(t)
	startTurn(a1, "ses_a", "msg_u1")
	a2 := r.boot(t)
	startTurn(a2, "ses_a", "msg_u2")
	if cuts := a2.BootTurnCuts(); len(cuts) != 0 {
		t.Fatalf("cut set = %v, want empty (a newer turn replaced the row)", cutIDs(cuts))
	}
	if a2.BeginTurnCutReplay("ses_a") {
		t.Fatal("a superseded cut must not be claimed")
	}
}

// This boot's own idles never erase the previous boot's rows before the
// replay runs (the reseed settles the dead turn's busy).
func TestTurnCut_ThisBootsEndEdgeLeavesThePreviousBootsRow(t *testing.T) {
	r := newTurnCutRig(t)
	a1 := r.boot(t)
	startTurn(a1, "ses_a", "msg_u1")
	a2 := r.boot(t)
	a2.mu.Lock()
	a2.turnCutEndLocked("ses_a", nil)
	a2.mu.Unlock()
	if cuts := a2.BootTurnCuts(); len(cuts) != 1 {
		t.Fatalf("cut set = %v, want [ses_a]", cutIDs(cuts))
	}
}

// The loop guard: a crash-looping pod resumes one session at most
// TurnCutReplayHourlyCap times an hour, across boots.
func TestTurnCut_HourlyCapAcrossBoots(t *testing.T) {
	r := newTurnCutRig(t)
	a := r.boot(t)
	for i := 0; i < TurnCutReplayHourlyCap+1; i++ {
		startTurn(a, "ses_a", "msg_u")
		a = r.boot(t)
		got := replayAll(a)
		want := 1
		if i >= TurnCutReplayHourlyCap {
			want = 0
		}
		if got != want {
			t.Fatalf("boot %d replayed %d, want %d", i+2, got, want)
		}
	}
}

// A turn ended awaiting the user's input is the answer's to resume (A1).
func TestTurnCut_DurableAskRefusesTheReplay(t *testing.T) {
	r := newTurnCutRig(t)
	a1 := r.boot(t)
	startTurn(a1, "ses_a", "msg_u1")
	a1.IngestForTest(&abiv1.Event{SessionId: "ses_a", Type: abiv1.EventType_EVENT_TYPE_INPUT_REQUEST, Input: question()})
	a2 := r.boot(t)
	if a2.BeginTurnCutReplay("ses_a") {
		t.Fatal("a turn awaiting a durable ask must not be blind-resumed")
	}
}

func TestTurnCut_TornFileStartsEmpty(t *testing.T) {
	r := newTurnCutRig(t)
	if err := os.WriteFile(filepath.Join(r.dir, turnCutFile), []byte("{torn"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := r.boot(t)
	if cuts := a.BootTurnCuts(); len(cuts) != 0 {
		t.Fatalf("cut set = %v, want empty", cutIDs(cuts))
	}
	startTurn(a, "ses_a", "msg_u1") // and the store still works
	if a2 := r.boot(t); len(a2.BootTurnCuts()) != 1 {
		t.Fatal("the record must recover from a torn file")
	}
}
