package sessionstate

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// r9: the flush-path containment pin + the concurrent-scrape race pin.
// The r8 deadlock: a lock inside parseContained's recover deadlocked the
// reseed flush (which parses UNDER a.mu). The r9 race: an atomic write
// against a plain read under -race. Both must stay pinned.
func TestParseContained_PanicUnderLockNoDeadlock(t *testing.T) {
	auth, err := New(Config{Parser: &panicParser{}, Passwords: []string{"pw"}, PlatformDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		auth.mu.Lock()
		// The exact flush-path shape: parse while HOLDING the lock.
		_, _, _ = auth.parseContained([]byte(`{"type":"anything"}`))
		auth.mu.Unlock()
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("parseContained under a.mu deadlocked — the flush-path regression")
	}
	if got := auth.panicsContained.Load(); got != 1 {
		t.Fatalf("panicsContained = %d, want 1", got)
	}
}

type panicParser struct{}

func (panicParser) Parse(_ []byte) (*abiv1.Event, bool, error) { panic("parser boom") }

// TestAnswerForwardBudget_Default5s (#1396): the production default is the
// issue's proposed 5s — the harness answers in milliseconds (53-307ms
// measured), so 5s is generous headroom while never approaching the
// caller-context hang class. Static pin; no wall-clock wait.
func TestAnswerForwardBudget_Default5s(t *testing.T) {
	if answerForwardBudget != 5*time.Second {
		t.Fatalf("answerForwardBudget = %v, want 5s (issue #1396's proposed budget)", answerForwardBudget)
	}
}

// The reseed-window doubles: the store's three-method surface + the
// minimal parser (the pin's own Ingest payloads are well-formed).
type reseedTestStore struct{ states map[string]SessionSeed }

func (s *reseedTestStore) SessionStates(context.Context) (map[string]SessionSeed, error) {
	return s.states, nil
}
func (s *reseedTestStore) MessagePresence(context.Context, string, []string) (map[string]bool, error) {
	return map[string]bool{}, nil
}
func (s *reseedTestStore) PendingInputs(context.Context) (map[string][]*abiv1.InputRequest, error) {
	return map[string][]*abiv1.InputRequest{}, nil
}
func (s *reseedTestStore) SessionPresenceTail(context.Context, string, int) (PresenceTail, error) {
	return PresenceTail{}, nil
}

type reseedTestSink struct{}

func (s *reseedTestSink) PublishPresence(_ context.Context, _ []PresenceRow) error { return nil }
func (s *reseedTestSink) PublishChannel(_ context.Context, _ int) error            { return nil }

type reseedTestParser struct{}

func (p *reseedTestParser) Parse(raw []byte) (*abiv1.Event, bool, error) {
	var probe struct {
		Type      string `json:"type"`
		SessionId string `json:"sessionId"`
		Status    string `json:"status"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return nil, false, err
	}
	if probe.Type != "session_status" {
		return nil, false, nil
	}
	evt := &abiv1.Event{Type: abiv1.EventType_EVENT_TYPE_SESSION_STATUS, SessionId: probe.SessionId}
	switch probe.Status {
	case "BUSY":
		evt.Status = abiv1.SessionStatus_SESSION_STATUS_BUSY
	case "IDLE":
		evt.Status = abiv1.SessionStatus_SESSION_STATUS_IDLE
	}
	return evt, true, nil
}

// TestPresence_ReseedFlushSpeechDrainsFirst — the reviewer's round-5/6
// finding's prescribed pin: the Reseed flush's harnessSpoken flag-set
// (authority.go's flush loop) is the storm's own window — the Ingest
// events landing DURING the blocking reseed (the buffering armed) are
// the HARNESS's speech (the pre-reseed Ingest is the harness contract
// entry), and the flush applies them through applyLocked. A refactor
// deleting the flag-set silently re-introduces the starvation shape:
// the speech during every generation-change restart drains in ID order
// behind the boot backlog.
//
// The geometry: "zzz-reseed-live" sorts last — only the flush-fed
// speech can put it in pass 1's batch ahead of the 40 alphabetically-
// first backlog rows (the batch pinned to 8). Born-RED: deleting the
// flush's flag-set leaves zzz-reseed-live unknown after pass 1 (the
// inert ID order).
func TestPresence_ReseedFlushSpeechDrainsFirst(t *testing.T) {
	states := map[string]SessionSeed{}
	for i := 0; i < 40; i++ {
		states[fmt.Sprintf("backlog-%02d", i)] = SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE}
	}
	states["zzz-reseed-live"] = SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE}
	a, err := New(Config{
		PlatformDir:           t.TempDir(),
		Parser:                &reseedTestParser{},
		Passwords:             []string{"pw"},
		Store:                 &reseedTestStore{states: states},
		PresenceSink:          &reseedTestSink{},
		PresenceRederiveBatch: 8,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = a.Close() })
	if err := a.Reseed(context.Background(), ReseedReasonBoot); err != nil {
		t.Fatalf("Reseed (boot): %v", err)
	}

	// Arm the buffering (the blocking reseed window's shape) and feed
	// the harness speech THROUGH the window: the Ingest lands in the
	// pending buffer, the Reseed's flush applies it.
	a.mu.Lock()
	a.buffering = true
	a.mu.Unlock()
	// The PRODUCTION Ingest: the buffering arm appends the raw (the
	// IngestForTest shim's arm appends nil — its event would be lost).
	a.Ingest([]byte(`{"type":"session_status","sessionId":"zzz-reseed-live","status":"BUSY"}`))
	a.mu.Lock()
	if len(a.pending) != 1 || a.pending[0] == nil {
		t.Fatalf("the buffering window did not capture the speech: pending=%d (want 1 raw, non-nil)", len(a.pending))
	}
	a.mu.Unlock()

	// The second Reseed: the generation change whose flush applies the
	// buffered speech (the flag's window — the storm's own shape).
	if err := a.Reseed(context.Background(), ReseedReasonGenerationChange); err != nil {
		t.Fatalf("Reseed (the generation change): %v", err)
	}

	// The DIAGNOSTIC: the flush's application state.
	t.Logf("DIAG store type: %T", a.cfg.Store)
	_, redOK := a.cfg.Store.(PresenceTailReader)
	t.Logf("DIAG PresenceTailReader assertion: %v", redOK)
	a.mu.Lock()
	diagSpoken := false
	diagRederive := false
	if rec := a.sessions["zzz-reseed-live"]; rec != nil {
		diagSpoken, diagRederive = rec.harnessSpoken, rec.presenceRederive
	}
	pendingLeft := len(a.pending)
	a.mu.Unlock()
	t.Logf("DIAG post-Reseed: harnessSpoken=%v presenceRederive=%v pendingLeft=%d", diagSpoken, diagRederive, pendingLeft)

	// The drain: pass 1 must include zzz-reseed-live (the flush-fed
	// speech earned the live-first lane). Its row derives mid_turn (the
	// BUSY fold's truth) — never unknown.
	a.mu.Lock()
	diagBusy := false
	diagFlag := false
	diagPending := false
	if rec := a.sessions["zzz-reseed-live"]; rec != nil {
		diagBusy, diagFlag, diagPending = rec.busy, rec.harnessSpoken, rec.presenceRederive
	}
	a.mu.Unlock()
	t.Logf("DIAG pre-pass: busy=%v harnessSpoken=%v presenceRederive=%v", diagBusy, diagFlag, diagPending)
	a.PresencePassForTest(context.Background())
	a.mu.Lock()
	diagBusy2, diagFlag2 := false, false
	diagState := PresenceStateUnknown
	if rec := a.sessions["zzz-reseed-live"]; rec != nil {
		diagBusy2, diagFlag2, diagState = rec.busy, rec.harnessSpoken, rec.PresenceState
	}
	a.mu.Unlock()
	t.Logf("DIAG post-pass: busy=%v harnessSpoken=%v state=%v", diagBusy2, diagFlag2, diagState)
	snapshot := a.PresenceSnapshot()
	var zzzState PresenceState
	var zzzFound bool
	starved := 0
	for _, r := range snapshot {
		if r.SessionID == "zzz-reseed-live" {
			zzzFound, zzzState = true, r.State
		}
		if strings.HasPrefix(r.SessionID, "backlog-") && r.State == PresenceStateUnknown {
			starved++
		}
	}
	if !zzzFound {
		t.Fatalf("zzz-reseed-live never published — the flush-fed session is invisible")
	}
	if zzzState == PresenceStateUnknown {
		t.Fatalf("born-red: zzz-reseed-live stayed UNKNOWN after pass 1 — the flush-fed speech drained in ID order behind the backlog (the deleted flag-set's starvation shape)")
	}
	if starved == 0 {
		t.Fatalf("the backlog's batch bound lost: all 40 backlog rows drained in one pass")
	}
}
