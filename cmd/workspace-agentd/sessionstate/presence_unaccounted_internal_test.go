package sessionstate

import (
	"context"
	"sync"
	"testing"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// recordingPresenceSink records every published row (the wire the board
// writer validates).
type recordingPresenceSink struct {
	mu   sync.Mutex
	rows []PresenceRow
}

func (s *recordingPresenceSink) PublishPresence(_ context.Context, rows []PresenceRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows = append(s.rows, rows...)
	return nil
}
func (s *recordingPresenceSink) PublishChannel(context.Context, int) error { return nil }

// The 2026-12-27 e845e1d1 incident: a session record the fold had not
// yet accounted (here: registered for delivery before any harness event)
// carried PresenceState "" and a zero state_since; the PRODUCTION
// publisher posted it and the board writer refused the WHOLE chunk
// ("presence row state outside vocabulary", 400) every tick. Driven at
// the publication seam — the rows that reach the wire.
func TestPublicationBatch_UnaccountedRecordPublishesUnknown(t *testing.T) {
	sink := &recordingPresenceSink{}
	auth, err := New(Config{Parser: &panicParser{}, Passwords: []string{"pw"}, PlatformDir: t.TempDir(), PresenceSink: sink})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = auth.Close() })
	auth.mu.Lock()
	auth.sessions["ses_unaccounted"] = newSessionRecord(abiv1.SessionStatus_SESSION_STATUS_IDLE)
	auth.mu.Unlock()

	auth.PresencePassForTest(context.Background())

	sink.mu.Lock()
	defer sink.mu.Unlock()
	var found bool
	for _, r := range sink.rows {
		switch r.State {
		case PresenceStateMidTurn, PresenceStateSuspendedAsk, PresenceStateIdle, PresenceStateDead, PresenceStateUnknown:
		default:
			t.Fatalf("published row %q carries state %q outside the board vocabulary — the whole chunk would be refused", r.SessionID, r.State)
		}
		if r.StateSince.IsZero() {
			t.Fatalf("published row %q has a zero stateSince — the board writer requires it", r.SessionID)
		}
		if r.SessionID == "ses_unaccounted" {
			found = true
			if r.State != PresenceStateUnknown {
				t.Fatalf("unaccounted record published %q, want %q (the boot rule's honest shape)", r.State, PresenceStateUnknown)
			}
		}
	}
	if !found {
		t.Fatalf("the unaccounted session was never published: %+v", sink.rows)
	}
}

// The diagnostics snapshot renders through the SAME row builder.
func TestCollectPresence_UnaccountedRecordPublishesUnknown(t *testing.T) {
	auth, err := New(Config{Parser: &panicParser{}, Passwords: []string{"pw"}, PlatformDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	auth.mu.Lock()
	auth.sessions["ses_unaccounted"] = newSessionRecord(abiv1.SessionStatus_SESSION_STATUS_IDLE)
	auth.mu.Unlock()
	for _, r := range auth.PresenceSnapshot() {
		if r.SessionID == "ses_unaccounted" && (r.State != PresenceStateUnknown || r.StateSince.IsZero()) {
			t.Fatalf("snapshot row %+v, want unknown with a stateSince", r)
		}
	}
}
