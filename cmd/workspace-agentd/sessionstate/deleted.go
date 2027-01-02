// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstate

import (
	"time"

	"go.uber.org/zap"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// deletedSessionsCap bounds the delete tombstones. Session ids are never
// reused, so an evicted tombstone only matters if a late event for a
// long-deleted session still arrives; the oldest entries go first.
const deletedSessionsCap = 4096

// forgetDeletedSession drops a session the harness confirmed deleted
// (tsk-remote-marigold-triumphs). Before this, the record outlived the
// delete: GetSnapshot kept answering its last status (IDLE on pi), and
// presence, the drain, the ghost cleanup and the UI treated the deleted
// session as alive and idle. Now the record, its asks and its presence
// bookkeeping go, presence publishes the one-shot dead row, and the id
// is tombstoned so a late harness event, a delivery registration or a
// reseed cannot bring it back. GetSnapshot answers not_found from here on.
func (a *Authority) forgetDeletedSession(sid string) {
	if sid == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.presenceClock()
	if _, ok := a.sessions[sid]; ok {
		delete(a.sessions, sid)
		a.forgetPresenceHighLocked(sid)
		if a.presencePublishedAt != nil {
			delete(a.presencePublishedAt, sid)
		}
		if a.presencePublishedState != nil {
			delete(a.presencePublishedState, sid)
		}
		if a.cfg.PresenceSink != nil {
			a.presenceDeadQueue = append(a.presenceDeadQueue, presenceDeadRow{sessionID: sid, at: now})
		}
	}
	if a.asks != nil {
		for _, id := range a.asks.ids() {
			if d, _, ok := a.asks.get(id); ok && d.SessionID == sid {
				a.forgetAskLocked(id)
			}
		}
	}
	if a.deletedSessions == nil {
		a.deletedSessions = map[string]time.Time{}
	}
	if len(a.deletedSessions) >= deletedSessionsCap {
		var oldestID string
		var oldestAt time.Time
		for id, at := range a.deletedSessions {
			if oldestID == "" || at.Before(oldestAt) {
				oldestID, oldestAt = id, at
			}
		}
		delete(a.deletedSessions, oldestID)
	}
	a.deletedSessions[sid] = now
	a.logger.Info("sessionstate: session deleted — record dropped, snapshot answers not_found", zap.String("session", sid))
}

// sessionDeletedLocked reports whether the id carries a delete
// tombstone. a.mu must be held.
func (a *Authority) sessionDeletedLocked(sid string) bool {
	if sid == "" || a.deletedSessions == nil {
		return false
	}
	_, ok := a.deletedSessions[sid]
	return ok
}

// eventSessionID is the session an event addresses (the fold's own
// derivation: the event's id, else the carried session's).
func eventSessionID(evt *abiv1.Event) string {
	if evt == nil {
		return ""
	}
	if sid := evt.GetSessionId(); sid != "" {
		return sid
	}
	return evt.GetSession().GetId()
}
