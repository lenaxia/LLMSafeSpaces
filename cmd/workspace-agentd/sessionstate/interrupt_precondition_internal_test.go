package sessionstate

import (
	"errors"
	"strings"
	"testing"

	"connectrpc.com/connect"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// Design 0081 §3A, I-A2 NoStaleUserAbort: a stop carrying the turn the
// requester saw executes only while THAT turn is in flight. The
// 2026-12-27 shape: a view rendered before a turn ended must never stop
// the next one.
func TestCheckInterruptPrecondition_Table(t *testing.T) {
	i64 := func(v int64) *int64 { return &v }
	u64 := func(v uint64) *uint64 { return &v }
	busy := func(turn int64, rev uint64) *sessionRecord {
		r := newSessionRecord(abiv1.SessionStatus_SESSION_STATUS_BUSY)
		r.busy, r.turnID, r.revision = true, turn, rev
		return r
	}
	idle := func(turn int64, rev uint64) *sessionRecord {
		r := newSessionRecord(abiv1.SessionStatus_SESSION_STATUS_IDLE)
		r.turnID, r.revision = turn, rev
		return r
	}
	askOpen := func(turn int64) *sessionRecord {
		r := newSessionRecord(abiv1.SessionStatus_SESSION_STATUS_IDLE)
		r.turnID = turn
		r.pending["q1"] = &abiv1.InputRequest{Id: "q1"}
		return r
	}
	cases := []struct {
		name    string
		rec     *sessionRecord
		ia      *abiv1.InterruptAction
		refusal string // "" = allowed
	}{
		{"legacy: no precondition always executes", idle(3, 9), &abiv1.InterruptAction{}, ""},
		{"same turn in flight", busy(3, 9), &abiv1.InterruptAction{IfTurnSeq: i64(3)}, ""},
		{"turn ended, next one started", busy(4, 12), &abiv1.InterruptAction{IfTurnSeq: i64(3)}, InterruptRefusedStaleTurn},
		{"turn ended, session idle", idle(4, 12), &abiv1.InterruptAction{IfTurnSeq: i64(3)}, InterruptRefusedStaleTurn},
		{"turn waiting on a question counts as in flight", askOpen(3), &abiv1.InterruptAction{IfTurnSeq: i64(3)}, ""},
		{"revision unchanged", busy(3, 9), &abiv1.InterruptAction{IfRevision: u64(9)}, ""},
		{"an event landed after the view", busy(3, 10), &abiv1.InterruptAction{IfRevision: u64(9)}, InterruptRefusedStaleRevision},
		{"unknown session", nil, &abiv1.InterruptAction{IfTurnSeq: i64(0)}, InterruptRefusedStaleTurn},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := &Authority{sessions: map[string]*sessionRecord{}}
			if tc.rec != nil {
				a.sessions["s1"] = tc.rec
			}
			err := a.checkInterruptPrecondition("s1", tc.ia)
			if tc.refusal == "" {
				if err != nil {
					t.Fatalf("want allowed, got %v", err)
				}
				return
			}
			var cerr *connect.Error
			if !errors.As(err, &cerr) || cerr.Code() != connect.CodeFailedPrecondition || !strings.Contains(cerr.Message(), tc.refusal) {
				t.Fatalf("want FailedPrecondition %q, got %v", tc.refusal, err)
			}
		})
	}
}

// The revision is the seq of the last event folded onto the session.
func TestProjection_RevisionTracksLastFoldedSeq(t *testing.T) {
	a := newBareAuthority(t)
	a.seq = 41
	a.applyContractLocked(&abiv1.Event{SessionId: "s1", Type: abiv1.EventType_EVENT_TYPE_SESSION_STATUS, Status: abiv1.SessionStatus_SESSION_STATUS_BUSY})
	if got := a.sessions["s1"].revision; got != 41 {
		t.Fatalf("revision = %d, want 41 (the folded event's seq)", got)
	}
	snap := a.sessionSnapshotLocked("s1", a.sessions["s1"])
	if snap.GetRevision() != 41 {
		t.Fatalf("snapshot revision = %d, want 41", snap.GetRevision())
	}
}

// TurnLifecycle.tla W2 (#2572, I-A2 trace 1): opencode 2.x drains a
// queued prompt at a step boundary with NO idle edge between the two
// turns. The turn identity must still change, so a Stop aimed at the
// first turn is refused instead of killing the second.
func TestTurnIdentity_QueuedTurnWithoutIdleEdgeRefusesAStaleStop(t *testing.T) {
	a := newBareAuthority(t)
	a.seq = 1
	userStart := func(id string) *abiv1.Event {
		return &abiv1.Event{SessionId: "s1", Type: abiv1.EventType_EVENT_TYPE_MESSAGE_START,
			Message: &abiv1.Message{Id: id, Type: abiv1.MessageType_MESSAGE_TYPE_USER}}
	}
	a.applyContractLocked(userStart("u1")) // turn 1 starts (busy rises)
	first := a.sessions["s1"].turnID
	a.applyContractLocked(userStart("u2")) // queued turn 2: no idle edge in between
	if a.sessions["s1"].turnID == first {
		t.Fatal("a queued turn starting without an idle edge must get a new turn identity")
	}
	stale := first
	err := a.checkInterruptPrecondition("s1", &abiv1.InterruptAction{IfTurnSeq: &stale})
	var cerr *connect.Error
	if !errors.As(err, &cerr) || cerr.Code() != connect.CodeFailedPrecondition {
		t.Fatalf("a stop aimed at turn 1 must be refused once turn 2 runs, got %v", err)
	}
}
