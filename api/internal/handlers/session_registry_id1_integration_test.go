// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package handlers

// Session anti-entropy ID1 (tsk-wooden-nutmeg-stencils), against real
// Postgres through the production seams: the real sessionindex.Service
// (the registry) over the real database.Service, the real
// workspace.Service, and the real ProxyHandler paths.
//
//  1. Observers never birth a row: PUT /seen, PUT /title, the busy
//     snapshot, and the usagestream (context-usage frame, phrase
//     translation, SESSION_UPDATED bridge, message record) on an unknown
//     id and on a tombstoned id leave no session_index row. The unknown
//     id goes to the adopter, whose by-id probe answers gone.
//  2. A subagent born through Create(parent) — directly, or by the
//     adopter with the parent the harness reports — is never counted as
//     top-level, from its first write.
//  3. A harness-side delete the reconciler confirms (list miss twice,
//     then the by-id probe's definitive not-found) leaves a durable
//     tombstone, and every later writer is refused: the obligation
//     behind AE_SessionRuntime's ExternalAuthDelete = FALSE.
//
// Born-red: on the pre-ID1 tree every observer in (1) minted a row (the
// six #1850 INSERT legs and Register's EnsureSessionRegistered), (2)'s
// adopted child did not exist (an observation minted it parentless, so
// it counted as top-level until a SESSION_UPDATED or the 24 h parent
// backfill linked it — N2), and (3)'s reap hard-deleted the row with no
// tombstone (DeleteSessionTree), so a late writer re-minted it.

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apierrors "github.com/lenaxia/llmsafespaces/api/internal/errors"
	"github.com/lenaxia/llmsafespaces/api/internal/services/database"
	"github.com/lenaxia/llmsafespaces/api/internal/services/sessionindex"
	"github.com/lenaxia/llmsafespaces/api/internal/services/workspace"
	"github.com/lenaxia/llmsafespaces/api/internal/testharness"
	apitypes "github.com/lenaxia/llmsafespaces/api/internal/types"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/session"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// id1Harness is a fake harness: the sessions it holds (with parents) and
// whether its list shows them. GetSession answers the typed not-found
// for anything it does not hold.
type id1Harness struct {
	mu       sync.Mutex
	sessions map[string]string // id → parent
	hidden   map[string]bool   // held but absent from the list (#1452)
}

func (f *id1Harness) get(_ context.Context, _, _, id string) (*session.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	parent, ok := f.sessions[id]
	if !ok {
		return nil, agent.ErrSessionNotFound
	}
	return &session.Session{ID: id, ParentID: parent, Title: "harness title " + id}, nil
}

func (f *id1Harness) list(_ context.Context, _, _ string) ([]session.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]session.Session, 0, len(f.sessions))
	for id, parent := range f.sessions {
		if !f.hidden[id] {
			out = append(out, session.Session{ID: id, ParentID: parent})
		}
	}
	return out, nil
}

type id1Env struct {
	h       *testharness.Harness
	db      *database.Service
	idx     *sessionindex.Service
	proxy   *ProxyHandler
	harness *id1Harness
	ws      string
}

func newID1Env(t *testing.T) *id1Env {
	t.Helper()
	h := testharness.New(t)
	e := &id1Env{
		h:       h,
		db:      &database.Service{DB: h.SQLDB()},
		harness: &id1Harness{sessions: map[string]string{}, hidden: map[string]bool{}},
		ws:      "ws-id1-" + h.ID(),
	}
	e.proxy = newProxyHandlerForAdapterTest(t)
	e.proxy.adapter = &mockAdapter{getSessionFn: e.harness.get, listSessionsFn: e.harness.list}
	e.idx = sessionindex.New(e.db, nil)
	e.idx.SetAdopter(sessionindex.AdoptProbe(e.proxy.SessionProbe()))
	require.NoError(t, e.idx.Start())
	t.Cleanup(func() {
		_ = e.idx.Stop()
		ctx := context.Background()
		_, _ = h.Pool().Exec(ctx, `DELETE FROM session_index WHERE workspace_id = $1`, e.ws)
		_, _ = h.Pool().Exec(ctx, `DELETE FROM session_tombstones WHERE workspace_id = $1`, e.ws)
		_, _ = h.Pool().Exec(ctx, `DELETE FROM session_phrase_ledger WHERE workspace_id = $1`, e.ws)
	})
	e.proxy.SetSessionIndex(e.idx)
	return e
}

func (e *id1Env) rows(t *testing.T, sessionID string) int {
	t.Helper()
	var n int
	require.NoError(t, e.h.Pool().QueryRow(context.Background(),
		`SELECT count(*) FROM session_index WHERE workspace_id = $1 AND session_id = $2`, e.ws, sessionID).Scan(&n))
	return n
}

func (e *id1Env) tombstoned(t *testing.T, sessionID string) bool {
	t.Helper()
	var n int
	require.NoError(t, e.h.Pool().QueryRow(context.Background(),
		`SELECT count(*) FROM session_tombstones WHERE workspace_id = $1 AND session_id = $2`, e.ws, sessionID).Scan(&n))
	return n == 1
}

func (e *id1Env) topLevel(t *testing.T) int {
	t.Helper()
	n, err := e.db.CountTopLevelSessions(context.Background(), e.ws)
	require.NoError(t, err)
	return n
}

var id1Created = types.SessionBirth{Evidence: types.SessionEvidenceCreated, Harness: "opencode"}

// Criterion 1: every observer call site, on an unknown and on a
// tombstoned id, creates no row.
func TestIntegrationID1_ObserversNeverBirthARow(t *testing.T) {
	e := newID1Env(t)
	ctx := e.h.NewContext()

	// unknown: a pi-format 32-hex id the opencode harness never held (the
	// 55-row class) and a ses_ id the harness lost. dead: a session the
	// platform deleted (tombstoned) whose tombstone is past the 30-minute
	// wsstate window.
	const hexID, lostID, deadID = "0123456789abcdef0123456789abcdef", "ses_id1_lost", "ses_id1_dead"
	_, err := e.idx.Create(ctx, e.ws, deadID, id1Created)
	require.NoError(t, err)
	require.NoError(t, e.idx.TombstoneSession(ctx, e.ws, deadID))
	_, err = e.h.Pool().Exec(ctx, `UPDATE session_tombstones SET deleted_at = NOW() - interval '31 minutes' WHERE workspace_id = $1`, e.ws)
	require.NoError(t, err)
	gone := testutil.ToFloat64(sessionindex.AdoptOutcomeForTest("gone"))
	deferred := testutil.ToFloat64(sessionindex.AdoptOutcomeForTest("deferred"))

	wsSvc := &workspace.Service{}
	wsSvc.SetSessionIndex(e.idx)
	authed := context.WithValue(ctx, types.ContextKeyWorkspaceMeta, &types.WorkspaceMetadata{ID: e.ws, UserID: "user-id1"})
	bridge := &usageBridge{h: e.proxy}

	for _, id := range []string{hexID, lostID, deadID} {
		// PUT /sessions/:id/seen and PUT /sessions/:id/title → 404.
		for name, call := range map[string]func() error{
			"PUT /seen":  func() error { return wsSvc.MarkSessionSeen(authed, "user-id1", e.ws, id) },
			"PUT /title": func() error { return wsSvc.RenameSession(authed, "user-id1", e.ws, id, "renamed") },
		} {
			err := call()
			var apiErr *apierrors.APIError
			require.True(t, errors.As(err, &apiErr), "%s %s: a typed API error, got %v", name, id, err)
			assert.Equal(t, http.StatusNotFound, apiErr.StatusCode(), "%s %s", name, id)
		}
		// The busy snapshot: the row degrades flagged, never minted.
		rows := e.proxy.statuszSnapshotRows(ctx, e.ws, []statuszSessionRow{{ID: id, Status: "busy"}})
		require.Len(t, rows, 1)
		assert.True(t, rows[0].SessionIDDeprecated, "busy snapshot %s: degraded, not minted", id)
		// The usagestream: a context-usage frame, the phrase translation,
		// the SESSION_UPDATED bridge (with a parent), and a message record.
		bridge.ContextUsed(e.ws, id, 4096)
		evt := &apitypes.WorkspaceSSEEvent{Type: "session.status", SessionID: id}
		e.proxy.translateSessionIDToPhrase(ctx, e.ws, evt)
		assert.Equal(t, id, evt.SessionID, "usagestream translation %s: passes through", id)
		bridge.SessionTitle(e.ws, id, "late title", "ses_some_parent")
		e.idx.RecordMessage(e.ws, id, "", time.Now().UTC())
	}

	// The adopter probed the two unknown ids (coalesced across the
	// observations) and the harness answered gone for both; the
	// tombstoned id never reached it.
	assert.Eventually(t, func() bool {
		return testutil.ToFloat64(sessionindex.AdoptOutcomeForTest("gone"))-gone >= 2
	}, 5*time.Second, 20*time.Millisecond, "the adopter's by-id probe denied both unknown ids")
	require.NoError(t, e.idx.Stop()) // flushes the message drain
	e.idx = sessionindex.New(e.db, nil)
	require.NoError(t, e.idx.Start())
	assert.Equal(t, deferred, testutil.ToFloat64(sessionindex.AdoptOutcomeForTest("deferred")))

	for _, id := range []string{hexID, lostID, deadID} {
		assert.Zero(t, e.rows(t, id), "no observer created a row for %s", id)
	}
	assert.Zero(t, e.topLevel(t))
}

// Criterion 2: a subagent row born through Create(parent) is excluded
// from the top-level count on its first write — the direct birth and the
// adopter's birth (the parent the harness reports) alike.
func TestIntegrationID1_SubagentBornWithParentIsNeverTopLevel(t *testing.T) {
	e := newID1Env(t)
	ctx := e.h.NewContext()
	const parent, direct, adopted = "ses_id1_parent", "ses_id1_child_direct", "ses_id1_child_adopted"
	e.harness.sessions[parent] = ""
	e.harness.sessions[direct] = parent
	e.harness.sessions[adopted] = parent

	_, err := e.idx.Create(ctx, e.ws, parent, id1Created)
	require.NoError(t, err)
	require.Equal(t, 1, e.topLevel(t))

	// Direct: the first and only write is the birth, and it carries the
	// parent — the count never sees the child as top-level.
	phrase, err := e.idx.Create(ctx, e.ws, direct, types.SessionBirth{Evidence: types.SessionEvidencePod, Parent: parent})
	require.NoError(t, err)
	require.NotEmpty(t, phrase)
	require.Equal(t, 1, e.topLevel(t), "the child born with its parent is not top-level on its first write")

	// Adopted: an observation of the unknown child (its first message)
	// queues it; the adopter's probe returns the harness's parent and the
	// birth statement carries it.
	e.idx.RecordMessage(e.ws, adopted, "", time.Now().UTC())
	require.Eventually(t, func() bool { return e.rows(t, adopted) == 1 }, 5*time.Second, 20*time.Millisecond,
		"the adopter births the live child")
	var gotParent *string
	require.NoError(t, e.h.Pool().QueryRow(ctx,
		`SELECT parent_session_id FROM session_index WHERE workspace_id = $1 AND session_id = $2`, e.ws, adopted).Scan(&gotParent))
	require.NotNil(t, gotParent)
	assert.Equal(t, parent, *gotParent)
	assert.Equal(t, 1, e.topLevel(t), "the adopted child is not top-level")

	items, err := e.db.ListSessionIndex(ctx, e.ws)
	require.NoError(t, err)
	require.Len(t, items, 3)
	for _, it := range items {
		if it.InternalID != parent {
			assert.Equal(t, parent, it.InternalParentID, "%s nests under its parent", it.InternalID)
		}
	}
}

// Criterion 3: a harness-side delete the reconciler confirms leaves a
// durable tombstone — on the pass's reap and on the read-path reap — and
// every later writer is refused.
func TestIntegrationID1_ReconcilerConfirmedHarnessDeleteLeavesTombstone(t *testing.T) {
	e := newID1Env(t)
	ctx := e.h.NewContext()
	const live, passGhost, readGhost = "ses_id1_live", "ses_id1_pass_ghost", "ses_id1_read_ghost"
	for _, id := range []string{live, passGhost, readGhost} {
		e.harness.sessions[id] = ""
		_, err := e.idx.Create(ctx, e.ws, id, id1Created)
		require.NoError(t, err)
	}
	// Past the reap grace (count-zero rows: the reap class).
	_, err := e.h.Pool().Exec(ctx, `UPDATE session_index SET created_at = NOW() - interval '20 minutes' WHERE workspace_id = $1`, e.ws)
	require.NoError(t, err)

	// Deleted inside the harness (TUI delete, parent cascade): no
	// platform effect ran.
	e.harness.mu.Lock()
	delete(e.harness.sessions, passGhost)
	delete(e.harness.sessions, readGhost)
	e.harness.mu.Unlock()

	// The pass: two list misses, then the by-id probe's definitive
	// not-found → Reap.
	e.proxy.runSessionIndexReconciliation(e.ws)
	require.False(t, e.tombstoned(t, passGhost), "one miss never reaps")
	e.proxy.runSessionIndexReconciliation(e.ws)
	assert.True(t, e.tombstoned(t, passGhost), "the pass's confirmed reap wrote a durable tombstone")
	assert.Zero(t, e.rows(t, passGhost))

	// The read path: a session-scoped read answered the typed not-found.
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	require.True(t, e.proxy.reapSessionIfGone(c, e.ws, readGhost, agent.ErrSessionNotFound, "id1_test"))
	assert.True(t, e.tombstoned(t, readGhost), "the read-path reap wrote a durable tombstone")

	// The live session is untouched; the dead ones refuse every writer.
	assert.Equal(t, 1, e.rows(t, live))
	assert.False(t, e.tombstoned(t, live))
	for _, id := range []string{passGhost, readGhost} {
		_, err := e.idx.Create(ctx, e.ws, id, types.SessionBirth{Evidence: types.SessionEvidenceProbed})
		assert.ErrorIs(t, err, types.ErrSessionTombstoned, "a late Create of %s", id)
		assert.ErrorIs(t, e.idx.UpsertTitle(ctx, e.ws, id, "late"), types.ErrSessionTombstoned)
		assert.Empty(t, e.idx.Observe(ctx, e.ws, id))
		assert.Zero(t, e.rows(t, id))
	}
	assert.Equal(t, 1, e.topLevel(t))
}
