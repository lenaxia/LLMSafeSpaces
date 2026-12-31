package sessionstate

// Test seams for the TurnLifecycle W1/W2 pins (exported for the
// sessionstate_test package; no production caller).

import (
	"sync"
	"time"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// SessionLockForTest returns the session's admission single-flight lock.
func (a *Authority) SessionLockForTest(sessionID string) *sync.Mutex { return a.sessionLock(sessionID) }

// SetSessionTurnForTest projects a BUSY session at the given turn identity.
func (a *Authority) SetSessionTurnForTest(sessionID string, turnID int64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	rec := a.sessions[sessionID]
	if rec == nil {
		rec = newSessionRecord(abiv1.SessionStatus_SESSION_STATUS_BUSY)
		a.sessions[sessionID] = rec
	}
	rec.busy, rec.turnID = true, turnID
}

// SetStopIntentClockForTest swaps the stop-intent clock (stop_intent.go);
// the returned func restores it.
func SetStopIntentClockForTest(now func() time.Time) (restore func()) {
	old := stopIntentClock
	stopIntentClock = now
	return func() { stopIntentClock = old }
}

// SetLatchedAbortBackoffForTest shortens the latched-abort retry
// spacing; the returned func restores it.
func SetLatchedAbortBackoffForTest(d time.Duration) (restore func()) {
	old := latchedAbortBackoff
	latchedAbortBackoff = d
	return func() { latchedAbortBackoff = old }
}
