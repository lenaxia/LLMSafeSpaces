// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// interrupted_turn_2596_test.go — #2596 (J3): the workspace container is
// OOM-killed mid-turn. opencode dies with it and never writes the turn
// end: the 2.x row keeps time.busy > time.idle and the store keeps an
// open turn (a user record, no idle record). The revived harness lists
// nothing in GET /api/session/active. Before the fix the adapter served
// that row as busy forever and the transcript as a turn that silently
// vanished. The wire shapes below are the ones the real 2.5.1 binary
// serves after a SIGKILL and respawn (live-probed 2026-12-28; the
// real-binary arm is tests/harness/ssereconnect's
// TestOOMKillMidTurn_TurnEndsAbortedSystem_2596).

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/session"
)

const (
	// deadBusyRow is the row a SIGKILLed turn leaves: busy stamped,
	// idle never (the 2.5.1 capture has no idle key at all).
	deadBusyRow = `{"data":{"id":"ses_v2","title":"t","time":{"created":1798420559058,"updated":1798420564102,"busy":1798420564250}}}`
	// openTurnStore is the J3 transcript: the prompt landed, the
	// provider call was in flight, no assistant record, no idle record.
	openTurnStore = `{"data":[{"id":"msg_u2","type":"user","time":{"created":1798420564264},"text":"s4 journey turn"},` +
		`{"id":"msg_i1","type":"idle","time":{"created":30},"outcome":"succeeded"},` +
		`{"id":"msg_a1","type":"assistant","time":{"created":20,"completed":21},"content":[{"type":"text","text":"earlier answer"}],"finish":"stop"},` +
		`{"id":"msg_u1","type":"user","time":{"created":10},"text":"earlier"}],"cursor":{"next":null}}`
)

func deadTurnFake(t *testing.T, active string) *v2WireFake {
	t.Helper()
	f := newV2WireFake(t, true)
	f.respond["GET /api/session/ses_v2"] = func(w http.ResponseWriter, _ string) {
		writeJSON(w, http.StatusOK, deadBusyRow)
	}
	f.respond["GET /api/session"] = func(w http.ResponseWriter, _ string) {
		writeJSON(w, http.StatusOK, `{"data":[`+deadBusyRow[len(`{"data":`):len(deadBusyRow)-1]+`],"cursor":{"next":null}}`)
	}
	f.respond["GET /api/session/ses_v2/message"] = func(w http.ResponseWriter, _ string) {
		writeJSON(w, http.StatusOK, openTurnStore)
	}
	if active != "" {
		f.respond["GET /api/session/active"] = func(w http.ResponseWriter, _ string) {
			writeJSON(w, http.StatusOK, active)
		}
	}
	return f
}

// The session status: a busy row no live process owns reads idle.
func TestGetSessionV2_DeadBusyRowReadsIdle_2596(t *testing.T) {
	f := deadTurnFake(t, `{"data":{}}`)
	a := adapterAt(t, f)
	s, err := a.GetSession(context.Background(), "u", "ws", "ses_v2")
	require.NoError(t, err)
	assert.Equal(t, session.StatusIdle, s.Status,
		"the row's busy stamp outlived the process that set it; the live registry lists nothing, so the session is idle")

	list, err := a.ListSessions(context.Background(), "u", "ws")
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, session.StatusIdle, list[0].Status, "the sidebar list gets the same repair")
}

// A live turn keeps busy: the registry lists it.
func TestGetSessionV2_LiveTurnStaysBusy_2596(t *testing.T) {
	f := deadTurnFake(t, `{"data":{"ses_v2":{"type":"running"}}}`)
	a := adapterAt(t, f)
	s, err := a.GetSession(context.Background(), "u", "ws", "ses_v2")
	require.NoError(t, err)
	assert.Equal(t, session.StatusBusy, s.Status)
}

// Strict: a registry that cannot be read never manufactures an idle.
func TestGetSessionV2_RegistryFailureKeepsRecordVerdict_2596(t *testing.T) {
	f := deadTurnFake(t, "") // /api/session/active → 404
	a := adapterAt(t, f)
	s, err := a.GetSession(context.Background(), "u", "ws", "ses_v2")
	require.NoError(t, err)
	assert.Equal(t, session.StatusBusy, s.Status, "an unreadable registry is not evidence the turn ended")
}

// The transcript: the cut turn ends ABORTED_SYSTEM.
func TestGetHistoryV2_DeadOpenTurnEndsAbortedSystem_2596(t *testing.T) {
	f := deadTurnFake(t, `{"data":{}}`)
	a := adapterAt(t, f)
	msgs, err := a.GetHistory(context.Background(), "u", "ws", "ses_v2")
	require.NoError(t, err)
	require.NotEmpty(t, msgs)
	last := msgs[len(msgs)-1]
	assert.Equal(t, session.MessageAssistant, last.Type, "the interrupted turn gets an assistant record the user can see")
	require.NotNil(t, last.Error)
	assert.Equal(t, session.ErrCodeAbortedSystem, last.Error.Code)
	assert.Equal(t, session.InterruptedTurnReason, last.Error.Message)
	assert.Equal(t, "msg_u2_interrupted", last.ID, "a stable id: every read serves the same record")
	assert.Equal(t, "msg_u2", msgs[len(msgs)-2].ID, "the user's prompt is kept, exactly once")
	assert.True(t, session.IsTurnOutcomeCode(last.Error.Code))

	// The earlier, closed turn is untouched.
	for _, m := range msgs[:len(msgs)-1] {
		assert.Nil(t, m.Error, "message %s of a finished turn gains no error", m.ID)
	}
}

// A live open turn is NOT marked: the registry lists it.
func TestGetHistoryV2_LiveOpenTurnUntouched_2596(t *testing.T) {
	f := deadTurnFake(t, `{"data":{"ses_v2":{"type":"running"}}}`)
	a := adapterAt(t, f)
	msgs, err := a.GetHistory(context.Background(), "u", "ws", "ses_v2")
	require.NoError(t, err)
	last := msgs[len(msgs)-1]
	assert.Equal(t, "msg_u2", last.ID)
	assert.Nil(t, last.Error)
}

// The turn-end window: the registry dropped the session but the row's
// idle stamp landed (the turn ended; its idle record is being written).
// Not an interruption.
func TestGetHistoryV2_EndedRowNotMarked_2596(t *testing.T) {
	f := deadTurnFake(t, `{"data":{}}`)
	f.respond["GET /api/session/ses_v2"] = func(w http.ResponseWriter, _ string) {
		writeJSON(w, http.StatusOK, `{"data":{"id":"ses_v2","title":"t","time":{"created":1,"updated":2,"busy":3,"idle":4}}}`)
	}
	a := adapterAt(t, f)
	msgs, err := a.GetHistory(context.Background(), "u", "ws", "ses_v2")
	require.NoError(t, err)
	assert.Nil(t, msgs[len(msgs)-1].Error)
}

// A closed transcript costs no liveness read at all.
func TestGetHistoryV2_ClosedTurnNoRegistryRead_2596(t *testing.T) {
	f := deadTurnFake(t, `{"data":{}}`)
	f.respond["GET /api/session/ses_v2/message"] = func(w http.ResponseWriter, _ string) {
		writeJSON(w, http.StatusOK, `{"data":[{"id":"msg_i1","type":"idle","time":{"created":30},"outcome":"succeeded"},`+
			`{"id":"msg_a1","type":"assistant","time":{"created":20,"completed":21},"content":[{"type":"text","text":"answer"}],"finish":"stop"},`+
			`{"id":"msg_u1","type":"user","time":{"created":10},"text":"q"}],"cursor":{"next":null}}`)
	}
	a := adapterAt(t, f)
	_, err := a.GetHistory(context.Background(), "u", "ws", "ses_v2")
	require.NoError(t, err)
	for _, r := range f.wire() {
		assert.NotEqual(t, activeRegistryRecord, r, "a closed tail needs no liveness read")
	}
}
