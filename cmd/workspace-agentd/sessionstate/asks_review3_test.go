package sessionstate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

func durableIDs(a *Authority) []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.asks == nil {
		return nil
	}
	return a.asks.ids()
}

// Review r3: a torn pending-asks file never wedges boot — the store starts
// empty and functional, and the first put persists over the garbage.
func TestAsks_TornFileDegradesToEmptyAndBoots(t *testing.T) {
	r := newAskRig(t)
	if err := os.WriteFile(filepath.Join(r.dir, durableAsksFile), []byte("{\"frm_q1\": {torn"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := r.authority(t)
	if err := a.Reseed(context.Background(), ReseedReasonBoot); err != nil {
		t.Fatalf("a torn store file wedged the reseed: %v", err)
	}
	if ids := durableIDs(a); len(ids) != 1 || ids[0] != "frm_q1" {
		t.Fatalf("the live ask must be stored durably over the torn file: %v", ids)
	}
	_ = a.Close()
	r.store.set("ses_a", SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	b := r.authority(t)
	_ = b.Reseed(context.Background(), ReseedReasonBoot)
	if _, ok := pendingOf(b, "ses_a"); !ok {
		t.Fatal("the put after the torn file did not persist (the next process lost the ask)")
	}
}

// Review r3: an UNREADABLE file (a directory at the path stands in for an
// EIO) degrades to the same functional empty store — never a nil store
// that silently disables persistence, recovery and the A1 guard.
func TestAsks_UnreadableStoreFileKeepsTheStoreFunctional(t *testing.T) {
	r := newAskRig(t)
	if err := os.Mkdir(filepath.Join(r.dir, durableAsksFile), 0o700); err != nil {
		t.Fatal(err)
	}
	a := r.authority(t)
	_ = a.Reseed(context.Background(), ReseedReasonBoot)
	if ids := durableIDs(a); len(ids) != 1 {
		t.Fatalf("an unreadable store file must leave a functional store (asks=%v)", ids)
	}
	if !a.HasDurableAsk("ses_a") {
		t.Fatal("the A1 double-resume guard is off: HasDurableAsk false with an ask stored")
	}
}

// Review r3: persist syncs the file BEFORE the rename and the directory
// after it (the cursor.go discipline) — a node death before writeback must
// not lose the just-renamed file.
func TestAsks_PersistSyncsBeforeRename(t *testing.T) {
	dir := t.TempDir()
	s, err := openAskStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	var synced []string
	prev := askSync
	askSync = func(f *os.File) error {
		_, statErr := os.Stat(s.path)
		synced = append(synced, filepath.Base(f.Name())+map[bool]string{true: "|target-exists", false: "|target-absent"}[statErr == nil])
		return f.Sync()
	}
	t.Cleanup(func() { askSync = prev })
	if err := s.put("ses_a", question()); err != nil {
		t.Fatal(err)
	}
	want := []string{durableAsksFile + ".tmp|target-absent", filepath.Base(dir) + "|target-exists"}
	if len(synced) != 2 || synced[0] != want[0] || synced[1] != want[1] {
		t.Fatalf("syncs = %v, want the temp file before the rename then the directory: %v", synced, want)
	}
}

// Review r3: recoveryCandidates' unhappy shapes. An evidence-read ERROR
// keeps the ask (fail toward re-showing); a session gone from the seeds
// forgets it (nothing left to resume).
func TestAsks_RecoveryEvidence_UnhappyShapes(t *testing.T) {
	cases := []struct {
		name      string
		evidence  func(context.Context, string, *abiv1.ToolRef) (bool, error)
		seed      *SessionSeed // nil = the session is gone from the store
		wantShown bool
		wantKept  bool
	}{
		{"evidence error keeps the ask", func(context.Context, string, *abiv1.ToolRef) (bool, error) {
			return true, errors.New("harness store unreadable")
		}, &SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE}, true, true},
		{"session absent from the seeds forgets it", nil, nil, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newAskRig(t)
			a := r.authority(t)
			ctx := context.Background()
			_ = a.Reseed(ctx, ReseedReasonBoot)
			if tc.evidence != nil {
				a.cfg.AskToolFinished = tc.evidence
			}
			if tc.seed == nil {
				r.store.mu.Lock()
				delete(r.store.states, "ses_a")
				r.store.mu.Unlock()
			} else {
				r.store.set("ses_a", *tc.seed)
			}
			_ = a.Reseed(ctx, ReseedReasonGenerationChange)
			if _, shown := pendingOf(a, "ses_a"); shown != tc.wantShown {
				t.Fatalf("question shown = %v, want %v", shown, tc.wantShown)
			}
			if kept := len(durableIDs(a)) == 1; kept != tc.wantKept {
				t.Fatalf("durable ask kept = %v, want %v", kept, tc.wantKept)
			}
		})
	}
}

// Review r3: the recovered-answer resume rides the answer deadline budget
// (never the caller's unbounded context): a slow resumer surfaces the typed
// retryable DeadlineExceeded, the expiry is counted, and the answer stays
// durable for the next reseed's re-drive.
func TestAct_AnswerRecovered_SlowResumerSurfacesBudgetDeadline(t *testing.T) {
	r := newAskRig(t)
	a := r.authority(t)
	a.cfg.AnswerTimeout = 20 * time.Millisecond
	a.cfg.AnswerResumer = func(ctx context.Context, _, _, _ string) error {
		<-ctx.Done()
		return ctx.Err()
	}
	ctx := context.Background()
	_ = a.Reseed(ctx, ReseedReasonBoot)
	r.store.set("ses_a", SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	_ = a.Reseed(ctx, ReseedReasonGenerationChange)

	done := make(chan error, 1)
	go func() {
		_, err := a.act(ctx, &abiv1.ActionRequest{SessionId: "ses_a", Action: &abiv1.ActionRequest_AnswerQuestion{
			AnswerQuestion: &abiv1.AnswerInputAction{InputId: "frm_q1", OptionIds: []string{"All MY workspaces"}},
		}})
		done <- err
	}()
	var err error
	select {
	case err = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the recovered-answer resume rode the caller's unbounded context (no budget)")
	}
	if connect.CodeOf(err) != connect.CodeDeadlineExceeded {
		t.Fatalf("err = %v (code %v), want the typed DeadlineExceeded", err, connect.CodeOf(err))
	}
	if got := a.Metrics().AnswerBudgetExceeded; got != 1 {
		t.Fatalf("AnswerBudgetExceeded = %d, want 1", got)
	}
	a.mu.Lock()
	d, _, ok := a.asks.get("frm_q1")
	a.mu.Unlock()
	if !ok || d.AnswerText == "" {
		t.Fatal("the answer must stay durable for the re-drive")
	}
}

// Review r3: the durable-ask outcome counters are exported, not write-only.
func TestAsks_OutcomeCountersRideTheMetricsSnapshot(t *testing.T) {
	r := newAskRig(t)
	a := r.authority(t)
	ctx := context.Background()
	_ = a.Reseed(ctx, ReseedReasonBoot)
	r.store.set("ses_a", SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	_ = a.Reseed(ctx, ReseedReasonGenerationChange)
	_, _ = a.act(ctx, &abiv1.ActionRequest{SessionId: "ses_a", Action: &abiv1.ActionRequest_AnswerQuestion{
		AnswerQuestion: &abiv1.AnswerInputAction{InputId: "frm_q1", OptionIds: []string{"yes"}},
	}})
	m := a.Metrics()
	if m.AsksRecovered != 1 || m.AsksAnsweredAfterRecovery != 1 {
		t.Fatalf("recovered=%d answered_after_recovery=%d, want 1 and 1", m.AsksRecovered, m.AsksAnsweredAfterRecovery)
	}
}

// notFoundAnswerActor answers ANSWER with the harness 404 (the dropped
// ask), and runs onAbort inside the reaper's interrupt.
type notFoundAnswerActor struct {
	countingActor
	onAbort func()
}

func (n *notFoundAnswerActor) Act(ctx context.Context, sid string, m *abiv1.ActionRequest) (*abiv1.ActionResult, error) {
	if m.GetAnswerQuestion() != nil {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("no such question"))
	}
	if n.onAbort != nil {
		n.onAbort()
	}
	return n.countingActor.Act(ctx, sid, m)
}

// Review r4 (W1, the answer-resume arm): the user answers the dropped ask
// while the reaper's abort is in flight (harness 404 → answerRecovered →
// resume admits a turn). The resume must wait for the reaper's lock, so
// the abort can never land on the turn the answer resumed.
func TestAsks_ReaperAbortDoesNotKillAResumedTurn(t *testing.T) {
	r := newAskRig(t)
	n := &notFoundAnswerActor{}
	r.actor = &n.countingActor
	a := r.authority(t)
	a.cfg.Actor = n
	var mu sync.Mutex
	resumes := 0
	a.cfg.AnswerResumer = func(context.Context, string, string, string) error {
		mu.Lock()
		resumes++
		mu.Unlock()
		return nil
	}
	a.cfg.LostAskConfirmSweeps, a.cfg.LostAskConfirmSpan, a.cfg.LostAskRegistrationGrace = 2, time.Millisecond, time.Millisecond
	ctx := context.Background()
	_ = a.Reseed(ctx, ReseedReasonBoot)
	a.mu.Lock()
	a.sessions["ses_a"].busy = true
	a.mu.Unlock()
	time.Sleep(5 * time.Millisecond)
	r.store.set("ses_a", SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_BUSY})

	answered := make(chan error, 1)
	resumedDuringAbort := -1
	n.onAbort = func() {
		go func() {
			_, err := a.act(ctx, &abiv1.ActionRequest{SessionId: "ses_a", Action: &abiv1.ActionRequest_AnswerQuestion{
				AnswerQuestion: &abiv1.AnswerInputAction{InputId: "frm_q1", OptionIds: []string{"All MY workspaces"}},
			}})
			answered <- err
		}()
		time.Sleep(200 * time.Millisecond) // the abort is in flight
		mu.Lock()
		resumedDuringAbort = resumes
		mu.Unlock()
	}
	_, _, _ = a.diffPendingLeases(ctx)
	time.Sleep(5 * time.Millisecond)
	_, _, _ = a.diffPendingLeases(ctx)

	if resumedDuringAbort != 0 {
		t.Fatalf("the answer resumed a turn while the reaper's abort was in flight (resumes=%d): the abort lands on it", resumedDuringAbort)
	}
	select {
	case err := <-answered:
		if err != nil {
			t.Fatalf("the answer must land once the reaper releases the session: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the answer never landed")
	}
	mu.Lock()
	defer mu.Unlock()
	if resumes != 1 {
		t.Fatalf("resumes = %d, want exactly 1 after the abort", resumes)
	}
}

// Review r5: the answer reads the ask before the admission lock; a stop
// that retires the asks while the answer waits for the lock must win —
// the late answer never resumes the session the user just stopped.
func TestAsks_AnswerAfterAStopRetiredTheAskNeverResumes(t *testing.T) {
	r := newAskRig(t)
	a := r.authority(t)
	ctx := context.Background()
	_ = a.Reseed(ctx, ReseedReasonBoot)
	r.store.set("ses_a", SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	_ = a.Reseed(ctx, ReseedReasonGenerationChange)

	lock := a.sessionLock("ses_a")
	lock.Lock() // a stop's abort is in flight
	done := make(chan error, 1)
	go func() {
		_, err := a.act(ctx, &abiv1.ActionRequest{SessionId: "ses_a", Action: &abiv1.ActionRequest_AnswerQuestion{
			AnswerQuestion: &abiv1.AnswerInputAction{InputId: "frm_q1", OptionIds: []string{"yes"}},
		}})
		done <- err
	}()
	time.Sleep(50 * time.Millisecond) // the answer read the ask and waits on the lock
	a.forgetSessionAsks("ses_a")      // the stop abandons the turn's asks
	lock.Unlock()

	err := <-done
	if connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("err = %v, want FailedPrecondition (the question is no longer open)", err)
	}
	if len(r.resumes) != 0 {
		t.Fatalf("a stopped session was resumed by a late answer (resumes=%d)", len(r.resumes))
	}
}

// Review r6 (TurnLifecycle UserKill keeps durable = "answered"): a stop
// after an answer whose resume was never admitted must not discard the
// committed answer — a fresh authority over the same store re-drives it.
func TestAsks_StopAfterAnUnadmittedAnswerStillDelivers(t *testing.T) {
	r := newAskRig(t)
	a := r.authority(t)
	a.cfg.AnswerResumer = func(context.Context, string, string, string) error {
		return errors.New("harness unavailable") // the resume is not admitted
	}
	ctx := context.Background()
	_ = a.Reseed(ctx, ReseedReasonBoot)
	r.store.set("ses_a", SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	_ = a.Reseed(ctx, ReseedReasonGenerationChange)
	if _, err := a.act(ctx, &abiv1.ActionRequest{SessionId: "ses_a", Action: &abiv1.ActionRequest_AnswerQuestion{
		AnswerQuestion: &abiv1.AnswerInputAction{InputId: "frm_q1", OptionIds: []string{"All MY workspaces"}},
	}}); err == nil {
		t.Fatal("precondition: the resume must fail so the answer stays owed")
	}
	a.forgetSessionAsks("ses_a") // the user stops the session
	_ = a.Close()

	b := r.authority(t) // same PVC dir; the rig's resumer records deliveries
	_ = b.Reseed(ctx, ReseedReasonBoot)
	if len(r.resumes) != 1 || r.resumes[0].id != RecoveredAnswerResumeID("frm_q1") {
		t.Fatalf("the committed answer was lost across the stop (re-drives=%+v)", r.resumes)
	}
}
