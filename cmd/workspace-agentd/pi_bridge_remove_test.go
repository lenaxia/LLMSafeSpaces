// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// pi_bridge_remove_test.go — pins DELETE /v1/pi/sessions/{id}: the
// live child is ALWAYS released (even before its first file is
// flushed), EVERY persisted <ts>_<id>.jsonl is unlinked, and a session
// dir read failure is a 5xx — never the "already gone" ok:true.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

type removeFixture struct {
	policy     *processPerSessionPolicy
	sessionDir string
	handler    http.Handler
}

func newRemoveFixture(t *testing.T) *removeFixture {
	t.Helper()
	withTestLogger(t)
	cfg := piFakeBaseConfig(t, t.TempDir())
	agg := newPiStateAggregator()
	policy := newProcessPerSessionPolicy(cfg, zap.NewNop(), agg)
	t.Cleanup(func() { _ = policy.Shutdown(t.Context()) })
	sup := &piSupervisor{
		log:       zap.NewNop(),
		policy:    policy,
		agg:       agg,
		cfg:       cfg,
		pollEvery: time.Hour,
	}
	b := newPiBridge(sup, "test-bridge-pw")
	return &removeFixture{policy: policy, sessionDir: cfg.SessionDir, handler: b.handler()}
}

func (f *removeFixture) do(t *testing.T, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader("{}"))
	req.SetBasicAuth(agentd.AuthUsername, "test-bridge-pw")
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	return rec
}

func requireOKBody(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var body struct {
		OK bool `json:"ok"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.True(t, body.OK)
}

func TestPiBridgeRemove_ReleasesLiveChildWithoutPersistedFile(t *testing.T) {
	f := newRemoveFixture(t)
	sid := "freshnofile1"
	require.Equal(t, http.StatusCreated, f.do(t, http.MethodPost, "/v1/pi/sessions/"+sid).Code)
	require.Equal(t, []string{sid}, f.policy.childIDs(), "the child is live")
	files, err := piSessionFiles(f.sessionDir, sid)
	require.NoError(t, err)
	require.Empty(t, files, "precondition: the child has not flushed a session file")

	requireOKBody(t, f.do(t, http.MethodDelete, "/v1/pi/sessions/"+sid))
	require.Empty(t, f.policy.childIDs(), "DELETE must release the live child even with no persisted file")
}

func TestPiBridgeRemove_UnlinksEveryDuplicateFile(t *testing.T) {
	f := newRemoveFixture(t)
	sid := "dupfiles1"
	require.NoError(t, os.MkdirAll(f.sessionDir, 0o755))
	older := filepath.Join(f.sessionDir, "2026-12-01T00-00-00-000Z_"+sid+".jsonl")
	newer := filepath.Join(f.sessionDir, "2026-12-02T00-00-00-000Z_"+sid+".jsonl")
	other := filepath.Join(f.sessionDir, "2026-12-02T00-00-00-000Z_keepme.jsonl")
	for _, p := range []string{older, newer, other} {
		require.NoError(t, os.WriteFile(p, []byte("{}\n"), 0o600))
	}
	past := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(older, past, past))
	ids, err := piScanSessionDir(f.sessionDir)
	require.NoError(t, err)
	require.Contains(t, ids, sid)

	requireOKBody(t, f.do(t, http.MethodDelete, "/v1/pi/sessions/"+sid))

	ids, err = piScanSessionDir(f.sessionDir)
	require.NoError(t, err)
	require.NotContains(t, ids, sid, "no file for the deleted id may keep it listed")
	require.Contains(t, ids, "keepme", "other sessions are untouched")
	for _, p := range []string{older, newer} {
		_, err := os.Stat(p)
		require.True(t, os.IsNotExist(err), "%s must be unlinked", p)
	}
}

func TestPiBridgeRemove_UnreadableSessionDirIsError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root — chmod bits are ineffective")
	}
	f := newRemoveFixture(t)
	sid := "unreadable1"
	require.NoError(t, os.MkdirAll(f.sessionDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(f.sessionDir, "2026-12-01T00-00-00-000Z_"+sid+".jsonl"), []byte("{}\n"), 0o600))
	require.NoError(t, os.Chmod(f.sessionDir, 0o000))
	t.Cleanup(func() { _ = os.Chmod(f.sessionDir, 0o755) })

	rec := f.do(t, http.MethodDelete, "/v1/pi/sessions/"+sid)
	require.GreaterOrEqual(t, rec.Code, 500, "a dir read failure must not be reported as ok: %s", rec.Body.String())
	require.NotContains(t, rec.Body.String(), `"ok":true`)
}

func TestPiBridgeRemove_AbsentSessionIsIdempotentOK(t *testing.T) {
	f := newRemoveFixture(t)
	requireOKBody(t, f.do(t, http.MethodDelete, "/v1/pi/sessions/neverexisted"))
}
