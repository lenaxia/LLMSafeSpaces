package sessionstate

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// Design 0081 §3C — spec/tla/SessionTurnLifecycle.tla's PendingInputNotLost:
// across any restart an asked-and-unanswered question stays answerable
// (re-surfaced from agentd's durable store), and answering it resumes the
// turn. The 2026-12-26 shape: a deferred env_secrets_changed restart (and
// every OOM / drain / pod move) lost opencode's in-memory ask; the reseed
// rebuilt the projection from the harness registry and the card vanished.

type askTestStore struct {
	mu     sync.Mutex
	states map[string]SessionSeed
}

func (s *askTestStore) SessionStates(context.Context) (map[string]SessionSeed, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]SessionSeed{}
	for k, v := range s.states {
		out[k] = v
	}
	return out, nil
}
func (s *askTestStore) MessagePresence(context.Context, string, []string) (map[string]bool, error) {
	return map[string]bool{}, nil
}
func (s *askTestStore) PendingInputs(context.Context) (map[string][]*abiv1.InputRequest, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string][]*abiv1.InputRequest{}
	for k, v := range s.states {
		out[k] = v.PendingInputs
	}
	return out, nil
}
func (s *askTestStore) set(sid string, seed SessionSeed) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.states[sid] = seed
}

type resumeCall struct{ sid, id, text string }

type askRig struct {
	stamps  int // AnswerEnvelope calls (each stamp is numbered — a re-drive must reuse the first)
	store   *askTestStore
	dir     string
	resumes []resumeCall
	actor   *countingActor
	toolFin bool
}

type countingActor struct {
	mu    sync.Mutex
	calls int
}

func (c *countingActor) Act(context.Context, string, *abiv1.ActionRequest) (*abiv1.ActionResult, error) {
	c.mu.Lock()
	c.calls++
	c.mu.Unlock()
	return &abiv1.ActionResult{Result: &abiv1.ActionResult_AnswerQuestion{AnswerQuestion: &abiv1.AnswerInputResult{}}}, nil
}

func (r *askRig) authority(t *testing.T) *Authority {
	t.Helper()
	a, err := New(Config{
		PlatformDir: r.dir,
		Parser:      &reseedTestParser{},
		Passwords:   []string{"pw"},
		Store:       r.store,
		Actor:       r.actor,
		Capabilities: &abiv1.CapabilityReport{SupportedActions: []abiv1.ActionType{
			abiv1.ActionType_ACTION_TYPE_ANSWER_QUESTION, abiv1.ActionType_ACTION_TYPE_INTERRUPT,
		}},
		AskToolFinished: func(context.Context, string, *abiv1.ToolRef) (bool, error) { return r.toolFin, nil },
		AnswerResumer: func(_ context.Context, sid, id, text string) error {
			r.resumes = append(r.resumes, resumeCall{sid, id, text})
			return nil
		},
		// The envelope seam (package main wires agentmessage.Stamp):
		// a numbered marker line stands in for the envelope so a
		// re-drive can prove it re-sent the FIRST stamp's bytes.
		AnswerEnvelope: func(_, inputID, text string) (string, error) {
			r.stamps++
			return fmt.Sprintf("[envelope #%d %s]\n%s", r.stamps, inputID, text), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	return a
}

func question() *abiv1.InputRequest {
	return &abiv1.InputRequest{
		Id: "frm_q1", SessionId: "ses_a", Kind: abiv1.InputKind_INPUT_KIND_QUESTION,
		Header: "Which workspaces", Question: "Which workspaces should get the MCP?",
		Tool: &abiv1.ToolRef{MessageId: "msg_1", CallId: "tooluse_1"},
	}
}

func newAskRig(t *testing.T) *askRig {
	return &askRig{
		store: &askTestStore{states: map[string]SessionSeed{
			"ses_a": {Status: abiv1.SessionStatus_SESSION_STATUS_BUSY, PendingInputs: []*abiv1.InputRequest{question()}},
		}},
		dir:   t.TempDir(),
		actor: &countingActor{},
	}
}

func pendingOf(a *Authority, sid string) (*abiv1.InputRequest, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	rec := a.sessions[sid]
	if rec == nil {
		return nil, false
	}
	in, ok := rec.pending["frm_q1"]
	return in, ok
}

// The opencode-only restart (env_secrets_changed, credential reload, OOM of
// the child): the registry comes back empty; the ask is re-surfaced.
func TestAsks_HarnessRestartReSurfacesTheLostAsk(t *testing.T) {
	r := newAskRig(t)
	a := r.authority(t)
	ctx := context.Background()
	if err := a.Reseed(ctx, ReseedReasonBoot); err != nil {
		t.Fatal(err)
	}
	if _, ok := pendingOf(a, "ses_a"); !ok {
		t.Fatal("precondition: the live ask is projected")
	}
	// The harness restarts and loses its in-memory ask.
	r.store.set("ses_a", SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	if err := a.Reseed(ctx, ReseedReasonGenerationChange); err != nil {
		t.Fatal(err)
	}
	in, ok := pendingOf(a, "ses_a")
	if !ok {
		t.Fatal("the restart lost the pending question — PendingInputNotLost violated")
	}
	if _, marked := in.GetMetadata()[RecoveredMetadataKey]; !marked {
		t.Fatalf("a re-surfaced ask must carry the %q marker: %+v", RecoveredMetadataKey, in.GetMetadata())
	}
	if got := string(in.GetMetadata()[RecoveredDetailMetadataKey]); got != RecoveredDetailHarnessRestart {
		t.Fatalf("restart-recovered ask detail = %q, want %q", got, RecoveredDetailHarnessRestart)
	}
	// The lease diff (live registry still empty) must not absence-resolve it.
	live, _ := r.store.PendingInputs(ctx)
	a.diffSessionLease("ses_a", live["ses_a"], a.currentSeq())
	if _, ok := pendingOf(a, "ses_a"); !ok {
		t.Fatal("the lease diff absence-resolved a recovered ask")
	}
}

// The agentd/pod restart (drain, OOM, arch change, Spot move): a NEW
// authority process over the same PVC directory still re-surfaces it.
func TestAsks_AgentdRestartReSurfacesFromTheDurableStore(t *testing.T) {
	r := newAskRig(t)
	a := r.authority(t)
	ctx := context.Background()
	if err := a.Reseed(ctx, ReseedReasonBoot); err != nil {
		t.Fatal(err)
	}
	_ = a.Close()
	r.store.set("ses_a", SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	b := r.authority(t) // same PlatformDir
	if err := b.Reseed(ctx, ReseedReasonBoot); err != nil {
		t.Fatal(err)
	}
	if _, ok := pendingOf(b, "ses_a"); !ok {
		t.Fatal("an agentd restart lost the pending question — the ask must be durable")
	}
}

// Answering a recovered ask resumes the session ONCE (idempotent resume
// id), resolves the ask, and never forwards to the harness that lost it.
func TestAsks_AnsweringARecoveredAskResumesTheSession(t *testing.T) {
	r := newAskRig(t)
	a := r.authority(t)
	ctx := context.Background()
	_ = a.Reseed(ctx, ReseedReasonBoot)
	r.store.set("ses_a", SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	_ = a.Reseed(ctx, ReseedReasonGenerationChange)

	_, err := a.act(ctx, &abiv1.ActionRequest{SessionId: "ses_a", Action: &abiv1.ActionRequest_AnswerQuestion{
		AnswerQuestion: &abiv1.AnswerInputAction{InputId: "frm_q1", OptionIds: []string{"All MY workspaces"}},
	}})
	if err != nil {
		t.Fatalf("answer: %v", err)
	}
	if len(r.resumes) != 1 {
		t.Fatalf("resumes = %d, want exactly 1", len(r.resumes))
	}
	got := r.resumes[0]
	if got.sid != "ses_a" || got.id != RecoveredAnswerResumeID("frm_q1") {
		t.Fatalf("resume target %+v", got)
	}
	if !strings.Contains(got.text, "Which workspaces should get the MCP?") || !strings.Contains(got.text, "All MY workspaces") {
		t.Fatalf("the resume prompt must carry the question and the answer: %q", got.text)
	}
	r.actor.mu.Lock()
	calls := r.actor.calls
	r.actor.mu.Unlock()
	if calls != 0 {
		t.Fatalf("a recovered answer must never be forwarded to the harness (calls=%d)", calls)
	}
	if _, ok := pendingOf(a, "ses_a"); ok {
		t.Fatal("the answered ask is still pending")
	}
	a.mu.Lock()
	_, _, durable := a.asks.get("frm_q1")
	a.mu.Unlock()
	if durable {
		t.Fatal("the answered ask is still in the durable store")
	}
}

// agentd's own evidence: the asking tool part COMPLETED (answered, the
// resolution event missed) — never resurrected.
func TestAsks_AnsweredAskIsNotResurrected(t *testing.T) {
	r := newAskRig(t)
	a := r.authority(t)
	ctx := context.Background()
	_ = a.Reseed(ctx, ReseedReasonBoot)
	r.store.set("ses_a", SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	r.toolFin = true
	_ = a.Reseed(ctx, ReseedReasonGenerationChange)
	if _, ok := pendingOf(a, "ses_a"); ok {
		t.Fatal("an answered ask (tool part completed) was resurrected")
	}
}

// A user stop abandons the turn's asks: a later restart never re-surfaces them.
func TestAsks_UserStopAbandonsTheAsks(t *testing.T) {
	r := newAskRig(t)
	a := r.authority(t)
	ctx := context.Background()
	_ = a.Reseed(ctx, ReseedReasonBoot)
	if _, err := a.act(ctx, &abiv1.ActionRequest{SessionId: "ses_a", Action: &abiv1.ActionRequest_Interrupt{Interrupt: &abiv1.InterruptAction{}}}); err != nil {
		t.Fatalf("interrupt: %v", err)
	}
	r.store.set("ses_a", SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	_ = a.Reseed(ctx, ReseedReasonGenerationChange)
	if _, ok := pendingOf(a, "ses_a"); ok {
		t.Fatal("a stopped turn's question was re-surfaced after a restart")
	}
}

// TurnLifecycle.tla A2 (G2 RecoveredInputProgress, #2560): a recovered
// ask answered while its resume never got ADMITTED (the resume failed,
// or agentd died first) keeps the answer durably, and the next reseed —
// in a fresh process over the same directory — re-drives it once. The
// answer is never lost, and the user is never asked again.
func TestAsks_AnswerSurvivesAnAgentdRestartBeforeTheResumeIsAdmitted(t *testing.T) {
	r := newAskRig(t)
	a := r.authority(t)
	ctx := context.Background()
	_ = a.Reseed(ctx, ReseedReasonBoot)
	r.store.set("ses_a", SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	_ = a.Reseed(ctx, ReseedReasonGenerationChange) // re-surfaced as recovered

	// The resume POST fails (or agentd dies before it lands).
	failing := true
	a.cfg.AnswerResumer = func(_ context.Context, sid, id, text string) error {
		if failing {
			return errors.New("harness unreachable (injected)")
		}
		r.resumes = append(r.resumes, resumeCall{sid, id, text})
		return nil
	}
	_, err := a.act(ctx, &abiv1.ActionRequest{SessionId: "ses_a", Action: &abiv1.ActionRequest_AnswerQuestion{
		AnswerQuestion: &abiv1.AnswerInputAction{InputId: "frm_q1", OptionIds: []string{"All MY workspaces"}},
	}})
	if err == nil {
		t.Fatal("the failed resume must surface as an error, not a silent success")
	}
	_ = a.Close()

	// A fresh process over the same PVC directory: the reseed re-drives.
	b := r.authority(t)
	if err := b.Reseed(ctx, ReseedReasonBoot); err != nil {
		t.Fatal(err)
	}
	if len(r.resumes) != 1 || !strings.Contains(r.resumes[0].text, "All MY workspaces") || r.resumes[0].id != RecoveredAnswerResumeID("frm_q1") {
		t.Fatalf("the persisted answer must be re-driven exactly once with its idempotent id: %+v", r.resumes)
	}
	if _, ok := pendingOf(b, "ses_a"); ok {
		t.Fatal("an answered ask must not be shown again")
	}
	b.mu.Lock()
	_, _, still := b.asks.get("frm_q1")
	b.mu.Unlock()
	if still {
		t.Fatal("the re-driven answer's row must be forgotten once the resume is admitted")
	}
}

// TurnLifecycle.tla A3 (G3 AskBecomesAnswerable/NoStuckBusy, #2560): the
// harness drops a durable ask WITHOUT a generation change agentd sees.
// The lost-input reaper, after the absence is confirmed across sweeps
// AND the ask is past its registration grace (the tail-part-age check),
// stops the stuck turn with its own revision-guarded interrupt and
// re-surfaces the ask as answerable.
func TestAsks_ReaperRecoversAnAskTheHarnessDroppedWithoutARestart(t *testing.T) {
	r := newAskRig(t)
	a := r.authority(t)
	a.cfg.LostAskConfirmSweeps, a.cfg.LostAskConfirmSpan, a.cfg.LostAskRegistrationGrace = 2, time.Millisecond, time.Millisecond
	ctx := context.Background()
	_ = a.Reseed(ctx, ReseedReasonBoot)
	a.mu.Lock()
	a.sessions["ses_a"].busy = true
	a.mu.Unlock()
	time.Sleep(5 * time.Millisecond)
	// The harness drops the ask; agentd sees no generation change.
	r.store.set("ses_a", SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_BUSY})
	if _, _, err := a.diffPendingLeases(ctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	if _, _, err := a.diffPendingLeases(ctx); err != nil {
		t.Fatal(err)
	}
	in, ok := pendingOf(a, "ses_a")
	if !ok {
		t.Fatal("the dropped ask must be re-surfaced (answerable), never left unanswerable on a BUSY session")
	}
	if _, marked := in.GetMetadata()[RecoveredMetadataKey]; !marked {
		t.Fatal("the reaped ask must be marked recovered")
	}
	// The 2026-12-27 ruling: the reaper's turn ends INTERRUPTED_AWAITING_INPUT
	// (detail lost_input_recovered) — the recovered card, never a Retry.
	if got := string(in.GetMetadata()[RecoveredOutcomeMetadataKey]); got != OutcomeInterruptedAwaitingInput {
		t.Fatalf("reaped ask outcome = %q, want %q (never aborted_system)", got, OutcomeInterruptedAwaitingInput)
	}
	if got := string(in.GetMetadata()[RecoveredDetailMetadataKey]); got != RecoveredDetailLostInput {
		t.Fatalf("reaped ask detail = %q, want %q", got, RecoveredDetailLostInput)
	}
	r.actor.mu.Lock()
	calls := r.actor.calls
	r.actor.mu.Unlock()
	if calls != 1 {
		t.Fatalf("the reaper must stop the stuck BUSY turn exactly once (actor calls=%d)", calls)
	}
}

// The tail-part-age guard (R2 in #2560): an ask still inside its
// registration grace is never reaped, however many sweeps miss it.
func TestAsks_ReaperNeverReapsAnAskStillRegistering(t *testing.T) {
	r := newAskRig(t)
	a := r.authority(t)
	a.cfg.LostAskConfirmSweeps, a.cfg.LostAskConfirmSpan, a.cfg.LostAskRegistrationGrace = 2, time.Millisecond, time.Hour
	ctx := context.Background()
	_ = a.Reseed(ctx, ReseedReasonBoot)
	r.store.set("ses_a", SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_BUSY})
	for i := 0; i < 4; i++ {
		time.Sleep(2 * time.Millisecond)
		_, _, _ = a.diffPendingLeases(ctx)
	}
	if _, ok := pendingOf(a, "ses_a"); ok {
		t.Fatal("an ask inside its registration grace must not be re-surfaced")
	}
	r.actor.mu.Lock()
	defer r.actor.mu.Unlock()
	if r.actor.calls != 0 {
		t.Fatal("no interrupt may be applied to an ask still registering (I-A1)")
	}
}

type hookActor struct {
	countingActor
	onAct func()
}

func (h *hookActor) Act(ctx context.Context, sid string, m *abiv1.ActionRequest) (*abiv1.ActionResult, error) {
	if h.onAct != nil {
		h.onAct()
	}
	return h.countingActor.Act(ctx, sid, m)
}

// TurnLifecycle.tla W1 (#2572, the reaper trace): the reaper's check
// passes → a restart's reconcile lands inside the window and re-surfaces
// the ask itself → the late reaper must NOT re-present again (that would
// bring back an ask the reconcile already handed to the user, and a
// second answer would resume the turn twice).
func TestAsks_ReaperDoesNotActAfterAReseedInsideItsWindow(t *testing.T) {
	r := newAskRig(t)
	h := &hookActor{}
	r.actor = &h.countingActor
	a := r.authority(t)
	a.cfg.Actor = h
	a.cfg.LostAskConfirmSweeps, a.cfg.LostAskConfirmSpan, a.cfg.LostAskRegistrationGrace = 2, time.Millisecond, time.Millisecond
	ctx := context.Background()
	_ = a.Reseed(ctx, ReseedReasonBoot)
	a.mu.Lock()
	a.sessions["ses_a"].busy = true
	a.mu.Unlock()
	time.Sleep(5 * time.Millisecond)
	r.store.set("ses_a", SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_BUSY})
	// The restart lands while the reaper's abort is in flight.
	h.onAct = func() { _ = a.Reseed(ctx, ReseedReasonGenerationChange) }
	_, _, _ = a.diffPendingLeases(ctx)
	time.Sleep(5 * time.Millisecond)
	_, _, _ = a.diffPendingLeases(ctx)

	a.mu.Lock()
	reaped := a.asksReaped
	a.mu.Unlock()
	if reaped != 0 {
		t.Fatalf("the reaper re-presented after a reseed inside its window (asksReaped=%d)", reaped)
	}
	in, ok := pendingOf(a, "ses_a")
	if !ok {
		t.Fatal("the reseed's own recovery must still show the question")
	}
	if got := string(in.GetMetadata()[RecoveredDetailMetadataKey]); got != RecoveredDetailHarnessRestart {
		t.Fatalf("the ask must carry the reseed's recovery (%q), not a late reaper re-present: %q", RecoveredDetailHarnessRestart, got)
	}
}

// tsk-outland-yoke-covers: the recovered answer is stamped ONCE, before it
// persists, and a re-drive in a fresh process re-sends those exact bytes —
// the original envelope (origin ask_answer, its queuedAt) survives the
// reseed instead of being re-stamped with the re-drive's time.
func TestAsks_RedriveResendsTheFirstStampVerbatim(t *testing.T) {
	r := newAskRig(t)
	a := r.authority(t)
	ctx := context.Background()
	_ = a.Reseed(ctx, ReseedReasonBoot)
	r.store.set("ses_a", SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	_ = a.Reseed(ctx, ReseedReasonGenerationChange)

	a.cfg.AnswerResumer = func(context.Context, string, string, string) error {
		return errors.New("harness unreachable (injected)")
	}
	_, err := a.act(ctx, &abiv1.ActionRequest{SessionId: "ses_a", Action: &abiv1.ActionRequest_AnswerQuestion{
		AnswerQuestion: &abiv1.AnswerInputAction{InputId: "frm_q1", OptionIds: []string{"All MY workspaces"}},
	}})
	if err == nil {
		t.Fatal("the failed resume must surface as an error")
	}
	_ = a.Close()

	b := r.authority(t)
	if err := b.Reseed(ctx, ReseedReasonBoot); err != nil {
		t.Fatal(err)
	}
	if len(r.resumes) != 1 {
		t.Fatalf("one re-driven resume, got %+v", r.resumes)
	}
	if !strings.HasPrefix(r.resumes[0].text, "[envelope #1 frm_q1]\n") {
		t.Fatalf("the re-drive must re-send the FIRST stamp verbatim (never re-stamp): %q", r.resumes[0].text)
	}
	if r.stamps != 1 {
		t.Fatalf("the answer is stamped exactly once (before it persists), got %d stamps", r.stamps)
	}
}

// A nil AnswerEnvelope refuses the recovered answer — never a bare,
// unattributed resume — and the card stays answerable.
func TestAsks_RecoveredAnswerWithoutEnvelopeSeamIsRefused(t *testing.T) {
	r := newAskRig(t)
	a := r.authority(t)
	ctx := context.Background()
	_ = a.Reseed(ctx, ReseedReasonBoot)
	r.store.set("ses_a", SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	_ = a.Reseed(ctx, ReseedReasonGenerationChange)
	a.cfg.AnswerEnvelope = nil
	_, err := a.act(ctx, &abiv1.ActionRequest{SessionId: "ses_a", Action: &abiv1.ActionRequest_AnswerQuestion{
		AnswerQuestion: &abiv1.AnswerInputAction{InputId: "frm_q1", OptionIds: []string{"x"}},
	}})
	if err == nil {
		t.Fatal("a recovered answer without an envelope seam must be refused")
	}
	if len(r.resumes) != 0 {
		t.Fatalf("nothing may be sent bare: %+v", r.resumes)
	}
	if _, ok := pendingOf(a, "ses_a"); !ok {
		t.Fatal("the refused card stays answerable")
	}
}
