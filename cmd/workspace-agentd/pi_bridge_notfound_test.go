// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// pi_bridge_notfound_test.go — pins the pi bridge's definitive
// not-found (tsk-remote-marigold-triumphs): a deleted or never-created
// session never answers a freshly spawned child's empty idle state.
// The bridge 404s, and the API-side adapter types the answer as
// agent.ErrSessionNotFound (the contract opencode answers, #2703).

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

func (f *removeFixture) rpc(t *testing.T, sid, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/pi/sessions/"+sid+"/rpc", strings.NewReader(body))
	req.SetBasicAuth(agentd.AuthUsername, "test-bridge-pw")
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	return rec
}

func (f *removeFixture) statusIDs() []string {
	var ids []string
	for _, s := range f.policy.agg.Snapshot(time.Now()).Sessions {
		ids = append(ids, s.ID)
	}
	return ids
}

func writePiSessionFile(t *testing.T, dir, sid string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "2026-12-01T00-00-00-000Z_"+sid+".jsonl"), []byte("{}\n"), 0o600))
}

func TestPiBridgeNotFound_DeletedSessionAnswersNotFound(t *testing.T) {
	f := newRemoveFixture(t)
	sid := "deletedsess1"
	require.Equal(t, http.StatusCreated, f.do(t, http.MethodPost, "/v1/pi/sessions/"+sid).Code)
	writePiSessionFile(t, f.sessionDir, sid)
	require.Equal(t, http.StatusOK, f.rpc(t, sid, `{"type":"get_state"}`).Code, "precondition: the live session answers")

	requireOKBody(t, f.do(t, http.MethodDelete, "/v1/pi/sessions/"+sid))

	for _, cmd := range []string{`{"type":"get_state"}`, `{"type":"get_session_stats"}`, `{"type":"prompt","message":"hi"}`} {
		rec := f.rpc(t, sid, cmd)
		require.Equal(t, http.StatusNotFound, rec.Code, "%s on a deleted session: %s", cmd, rec.Body.String())
		require.Contains(t, rec.Body.String(), "session not found")
	}
	require.Empty(t, f.policy.childIDs(), "no child may be spawned for a deleted session")
	require.NotContains(t, f.statusIDs(), sid, "statusz must stop listing the deleted session")

	req := httptest.NewRequest(http.MethodGet, "/v1/pi/sessions/"+sid+"/events", nil)
	req.SetBasicAuth(agentd.AuthUsername, "test-bridge-pw")
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusNotFound, rec.Code, "the attaching events subscribe must not revive a deleted session")
	require.Empty(t, f.policy.childIDs())
}

func TestPiBridgeNotFound_LateEventDoesNotReviveDeletedCell(t *testing.T) {
	f := newRemoveFixture(t)
	sid := "latecell1"
	require.Equal(t, http.StatusCreated, f.do(t, http.MethodPost, "/v1/pi/sessions/"+sid).Code)
	requireOKBody(t, f.do(t, http.MethodDelete, "/v1/pi/sessions/"+sid))

	f.policy.agg.SetLive(sid, false)
	f.policy.agg.ApplyStatePoll(sid, []byte(`{"isStreaming":false}`), time.Now())
	require.NotContains(t, f.statusIDs(), sid, "a late fold for a deleted session lands on a detached cell")
}

func TestPiBridgeNotFound_NeverCreatedSessionReadIsNotFound(t *testing.T) {
	f := newRemoveFixture(t)
	rec := f.rpc(t, "neverexisted2", `{"type":"get_state"}`)
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	require.Empty(t, f.policy.childIDs(), "a read for an unknown id must not spawn a child")
}

func TestPiBridgeNotFound_RecreateAfterDeleteAttachesAgain(t *testing.T) {
	f := newRemoveFixture(t)
	sid := "recreated1"
	require.Equal(t, http.StatusCreated, f.do(t, http.MethodPost, "/v1/pi/sessions/"+sid).Code)
	requireOKBody(t, f.do(t, http.MethodDelete, "/v1/pi/sessions/"+sid))
	require.Equal(t, http.StatusCreated, f.do(t, http.MethodPost, "/v1/pi/sessions/"+sid).Code)
	require.Equal(t, http.StatusOK, f.rpc(t, sid, `{"type":"get_state"}`).Code, "an explicit create lifts the tombstone")
}

func TestPiBridgeNotFound_PersistedIdleSessionStillAnswers(t *testing.T) {
	f := newRemoveFixture(t)
	sid := "persisted1"
	writePiSessionFile(t, f.sessionDir, sid)
	rec := f.rpc(t, sid, `{"type":"get_state"}`)
	require.Equal(t, http.StatusOK, rec.Code, "a persisted session with no live child attaches on demand: %s", rec.Body.String())
}

// The API-side read: GetSession through the real bridge wire answers
// the typed not-found for a deleted session (the ghost cleanup's
// definitive verdict), and a live idle session stays found.
func TestPiBridgeNotFound_AdapterGetSessionTypesNotFound(t *testing.T) {
	f := newRemoveFixture(t)
	srv := httptest.NewServer(f.handler)
	t.Cleanup(srv.Close)
	adapter := pi.NewAdapter(pi.NewLoopbackTransport(srv.URL, "test-bridge-pw"), zap.NewNop())

	live, gone := "liveidle1", "gonesess1"
	for _, sid := range []string{live, gone} {
		require.Equal(t, http.StatusCreated, f.do(t, http.MethodPost, "/v1/pi/sessions/"+sid).Code)
		writePiSessionFile(t, f.sessionDir, sid)
	}
	requireOKBody(t, f.do(t, http.MethodDelete, "/v1/pi/sessions/"+gone))

	s, err := adapter.GetSession(t.Context(), "", "", live)
	require.NoError(t, err)
	require.Equal(t, live, s.ID)

	_, err = adapter.GetSession(t.Context(), "", "", gone)
	require.Error(t, err)
	require.True(t, errors.Is(err, agent.ErrSessionNotFound), "a deleted pi session must type as the definitive not-found: %v", err)

	_, err = adapter.GetSession(t.Context(), "", "", "neverexisted3")
	require.True(t, errors.Is(err, agent.ErrSessionNotFound), "a never-created pi session must type as the definitive not-found: %v", err)
}
