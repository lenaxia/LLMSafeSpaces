package sessionstate

import (
	"context"
	"strings"
	"sync"
	"testing"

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
