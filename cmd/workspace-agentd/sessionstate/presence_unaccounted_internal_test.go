package sessionstate

import (
	"testing"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// The 2026-12-27 e845e1d1 incident: a session record the fold had not
// yet accounted carried PresenceState "" (and a zero state_since); the
// board writer refused the WHOLE publication chunk ("presence row state
// outside vocabulary", 400) every tick, so no presence row landed. The
// collector must publish the boot rule's honest shape instead.
func TestCollectPresence_UnaccountedRecordPublishesUnknown(t *testing.T) {
	auth, err := New(Config{Parser: &panicParser{}, Passwords: []string{"pw"}, PlatformDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	auth.mu.Lock()
	auth.sessions["ses_unaccounted"] = newSessionRecord(abiv1.SessionStatus_SESSION_STATUS_IDLE)
	auth.mu.Unlock()

	rows := auth.PresenceSnapshot()
	var found bool
	for _, r := range rows {
		if r.SessionID != "ses_unaccounted" {
			continue
		}
		found = true
		if r.State != PresenceStateUnknown {
			t.Fatalf("state = %q, want %q (an unaccounted record is the boot rule's unknown, never outside the vocabulary)", r.State, PresenceStateUnknown)
		}
		if r.StateSince.IsZero() {
			t.Fatalf("stateSince is zero — the writer requires it")
		}
	}
	if !found {
		t.Fatalf("no row for the unaccounted session in %+v", rows)
	}
}
