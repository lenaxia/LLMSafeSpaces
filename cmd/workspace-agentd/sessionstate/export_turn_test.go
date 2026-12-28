package sessionstate

// Test seams for the TurnLifecycle W1/W2 pins (exported for the
// sessionstate_test package; no production caller).

import (
	"sync"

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
