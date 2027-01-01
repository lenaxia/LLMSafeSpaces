// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// Session anti-entropy S5: kept-for-operator rows surfaced, purgeable,
// and excluded from the quota after confirmation. The reconcile pass,
// the orphaned list and the purge run in production code; the by-ID
// probe and the delete go through the real opencode.Client 2.x seam
// against an httptest server replaying the opencode 2.5.1 wire recorded
// in the root-cause report (tagged 404 SessionNotFoundError for unknown
// ses_ ids, 400 InvalidRequestError for non-ses ids).

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	promtestutil "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/interfaces"
	"github.com/lenaxia/llmsafespaces/api/internal/services/sessionindex"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/session"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// orphanIndex is the mock session index plus an in-memory orphan store
// with the SQL's semantics: CountTopLevelSessions counts top-level rows
// that are not orphaned; DeleteSession and TombstoneSession remove the row.
type orphanIndex struct {
	*mockSessionIndex
	omu   sync.Mutex
	state map[string]types.SessionOrphanState // key: workspace/session
}

var _ interfaces.SessionOrphanStore = (*orphanIndex)(nil)

func newOrphanIndex() *orphanIndex {
	return &orphanIndex{mockSessionIndex: newMockSessionIndex(), state: map[string]types.SessionOrphanState{}}
}

func (o *orphanIndex) rowsOf(ctx context.Context, ws string) []types.SessionListItem {
	rows, _ := o.ListByWorkspace(ctx, ws)
	return rows
}

func (o *orphanIndex) ListSessionOrphanState(_ context.Context, ws string) (map[string]types.SessionOrphanState, error) {
	o.omu.Lock()
	defer o.omu.Unlock()
	out := map[string]types.SessionOrphanState{}
	for k, st := range o.state {
		if id, ok := strings.CutPrefix(k, ws+"/"); ok {
			out[id] = st
		}
	}
	return out, nil
}

func (o *orphanIndex) RecordSessionOrphanConfirmation(ctx context.Context, ws, sid string, threshold int) (bool, error) {
	found := false
	for _, r := range o.rowsOf(ctx, ws) {
		if r.InternalID == sid {
			found = true
		}
	}
	if !found {
		return false, nil
	}
	o.omu.Lock()
	defer o.omu.Unlock()
	st := o.state[ws+"/"+sid]
	st.Confirmations++
	if st.Confirmations >= threshold && st.OrphanedAt == nil {
		now := time.Now()
		st.OrphanedAt = &now
	}
	o.state[ws+"/"+sid] = st
	return st.OrphanedAt != nil, nil
}

func (o *orphanIndex) ClearSessionOrphan(_ context.Context, ws, sid string) error {
	o.omu.Lock()
	defer o.omu.Unlock()
	delete(o.state, ws+"/"+sid)
	return nil
}

func (o *orphanIndex) ListOrphanedSessions(ctx context.Context, ws string) ([]types.SessionListItem, error) {
	o.omu.Lock()
	defer o.omu.Unlock()
	out := []types.SessionListItem{}
	for _, r := range o.rowsOf(ctx, ws) {
		if st := o.state[ws+"/"+r.InternalID]; st.OrphanedAt != nil {
			r.OrphanedAt = st.OrphanedAt
			out = append(out, r)
		}
	}
	return out, nil
}

func (o *orphanIndex) CountTopLevelSessions(ctx context.Context, ws string) (int, error) {
	o.omu.Lock()
	defer o.omu.Unlock()
	n := 0
	for _, r := range o.rowsOf(ctx, ws) {
		if r.InternalParentID == "" && o.state[ws+"/"+r.InternalID].OrphanedAt == nil {
			n++
		}
	}
	return n, nil
}

func (o *orphanIndex) DeleteSession(ctx context.Context, ws, sid string) error {
	if err := o.mockSessionIndex.DeleteSession(ctx, ws, sid); err != nil {
		return err
	}
	o.removeRow(ws, sid)
	return nil
}

// TombstoneSession is the S4 delete commit point (PropagateSessionDeleted):
// the mock's tombstone + delete recording, then the row really goes.
func (o *orphanIndex) TombstoneSession(ctx context.Context, ws, sid string) error {
	if err := o.mockSessionIndex.TombstoneSession(ctx, ws, sid); err != nil {
		return err
	}
	o.removeRow(ws, sid)
	return nil
}

func (o *orphanIndex) removeRow(ws, sid string) {
	o.mu.Lock()
	kept := o.rows[ws][:0]
	for _, r := range o.rows[ws] {
		if r.ID != sid && r.InternalID != sid {
			kept = append(kept, r)
		}
	}
	o.rows[ws] = kept
	o.mu.Unlock()
	o.omu.Lock()
	delete(o.state, ws+"/"+sid)
	o.omu.Unlock()
}

// wire2x is the recorded opencode 2.5.1 by-ID wire: live ids answer the
// session (GET) or 204 (DELETE); unknown ses_ ids the tagged 404; non-ses
// ids the 400 InvalidRequestError. probes counts GETs per id.
type wire2x struct {
	mu     sync.Mutex
	live   map[string]bool
	probes map[string]int
}

func (w *wire2x) setLive(id string, live bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.live[id] = live
}

func (w *wire2x) probeCount(id string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.probes[id]
}

func (w *wire2x) serve(rw http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/session/")
	rw.Header().Set("Content-Type", "application/json")
	w.mu.Lock()
	if r.Method == http.MethodGet {
		w.probes[id]++
	}
	live := w.live[id]
	w.mu.Unlock()
	if !strings.HasPrefix(id, "ses") {
		rw.WriteHeader(400)
		_, _ = rw.Write([]byte(`{"_tag":"InvalidRequestError","message":"Expected a string starting with \"ses\"\n  at [\"sessionID\"]","kind":"Params"}`))
		return
	}
	if live {
		if r.Method == http.MethodDelete {
			rw.WriteHeader(204)
			return
		}
		_, _ = fmt.Fprintf(rw, `{"data":{"id":%q,"title":"x","time":{"created":1}}}`, id)
		return
	}
	rw.WriteHeader(404)
	_, _ = fmt.Fprintf(rw, `{"_tag":"SessionNotFoundError","sessionID":%q,"message":"Session not found: %s"}`, id, id)
}

// orphanTestHandler wires the reconcile handler to the recorded wire.
// listed is the harness LIST (a subset of the live ids: the #1452 gap).
func orphanTestHandler(t *testing.T, live, listed map[string]bool) (*ProxyHandler, *orphanIndex, *wire2x) {
	t.Helper()
	w := &wire2x{live: map[string]bool{}, probes: map[string]int{}}
	for id := range live {
		w.live[id] = true
	}
	srv := httptest.NewServer(http.HandlerFunc(w.serve))
	t.Cleanup(srv.Close)
	cl := opencode.NewLoopbackClient(srv.URL, "pw")

	h, _ := reconcileTestHandler(t, listed, nil)
	idx := newOrphanIndex()
	h.sessionIndex = idx
	ma := h.adapter.(*mockAdapter)
	ma.getSessionFn = func(ctx context.Context, _, _, id string) (*session.Session, error) {
		info, err := cl.SessionGetV2(ctx, id)
		if err != nil {
			return nil, err
		}
		return &session.Session{ID: info.ID}, nil
	}
	ma.deleteSessionFn = func(ctx context.Context, _, _, id string) error { return cl.SessionDeleteV2(ctx, id) }
	return h, idx, w
}

func orphanedIDs(t *testing.T, h *ProxyHandler, ws string) []string {
	t.Helper()
	rows, err := h.ListOrphanedSessions(context.Background(), ws)
	require.NoError(t, err)
	ids := make([]string, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.InternalID)
	}
	sort.Strings(ids)
	return ids
}

func quota(t *testing.T, h *ProxyHandler, ws string) int {
	t.Helper()
	n, err := h.sessionIndex.CountTopLevelSessions(context.Background(), ws)
	require.NoError(t, err)
	return n
}

// The workspace 091fa3f6 class-B snapshot: the 8 live sessions plus the
// 11 history-bearing Dec-26 subagent rows the harness deleted (404).
// (The 55 class-A hex rows are S1's: they are count-zero, so S5 never
// touches them — pinned separately below.)
func seedClassB(idx *orphanIndex) (live, hist []string) {
	for i := 0; i < 8; i++ {
		id := fmt.Sprintf("ses_live%02d", i)
		live = append(live, id)
		idx.seedRowCounted("ws-1", id, 5)
	}
	for i := 0; i < 11; i++ {
		id := fmt.Sprintf("ses_dec26sub%02d", i)
		hist = append(hist, id)
		idx.seedRowCounted("ws-1", id, 40)
	}
	return live, hist
}

func liveSet(ids []string) map[string]bool {
	m := map[string]bool{}
	for _, id := range ids {
		m[id] = true
	}
	return m
}

// Criteria 1 and 2: the 11 rows are orphaned after N confirmations, the
// quota counts 8, and the purge takes the orphaned list to 0.
func TestS5_ElevenRowSnapshot_OrphanedListedQuotaEightPurgedToZero(t *testing.T) {
	liveIDs := make([]string, 8)
	for i := range liveIDs {
		liveIDs[i] = fmt.Sprintf("ses_live%02d", i)
	}
	h, idx, wire := orphanTestHandler(t, liveSet(liveIDs), liveSet(liveIDs))
	_, hist := seedClassB(idx)

	assert.Equal(t, 19, quota(t, h, "ws-1"), "before any pass the quota counts the 11 ghosts (the 74/75 class B)")

	// Pass 1: first list miss. Pass 2: at threshold, kept for the
	// operator, probe → first definitive confirmation (not yet orphaned).
	runReconcile(t, h, "ws-1")
	runReconcile(t, h, "ws-1")
	assert.Empty(t, orphanedIDs(t, h, "ws-1"), "one confirmation is not N")
	assert.Equal(t, 19, quota(t, h, "ws-1"), "an unconfirmed kept row stays counted")

	// Pass 3: the second confirmation → orphaned.
	orphaned0 := promtestutil.ToFloat64(sessionindex.ReconcileOutcomeForTest("orphaned"))
	runReconcile(t, h, "ws-1")
	assert.Equal(t, float64(11), promtestutil.ToFloat64(sessionindex.ReconcileOutcomeForTest("orphaned"))-orphaned0)
	sort.Strings(hist)
	assert.Equal(t, hist, orphanedIDs(t, h, "ws-1"), "criterion 1: the 11 rows are the orphaned list")
	assert.Equal(t, 8, quota(t, h, "ws-1"), "criterion 2: the quota counts the 8 live sessions after confirmation")

	// F1: decided rows are never re-probed by the pass.
	before := wire.probeCount(hist[0])
	for i := 0; i < 3; i++ {
		runReconcile(t, h, "ws-1")
	}
	assert.Equal(t, before, wire.probeCount(hist[0]), "a decided (orphaned) row spends no pass probe")
	assert.Equal(t, 8, quota(t, h, "ws-1"))

	// The one-click purge: POST with no body, through the HTTP handler.
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/workspaces/ws-1/sessions/orphaned/purge", nil)
	h.PurgeOrphanedSessionsHandler(c, "ws-1")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var resp PurgeOrphanedResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	sort.Strings(resp.Purged)
	assert.Equal(t, hist, resp.Purged)
	assert.Empty(t, resp.Skipped)
	assert.Equal(t, 0, resp.Remaining, "criterion 1: purges to 0")

	// GET agrees, every purge ran the full delete effects, the live
	// sessions are untouched, and the quota still counts 8.
	rec = httptest.NewRecorder()
	c, _ = gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/ws-1/sessions/orphaned", nil)
	h.OrphanedSessionsHandler(c, "ws-1")
	require.Equal(t, http.StatusOK, rec.Code)
	var list OrphanedSessionsResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &list))
	assert.Equal(t, 0, list.Count)
	assert.Empty(t, list.Sessions)
	for _, id := range hist {
		assert.True(t, idx.markedDeleted["ws-1/"+id], "death mark for %s", id)
		assert.True(t, idx.deletedTree["ws-1/"+id], "row delete for %s", id)
		assert.True(t, h.state().IsSessionDeleted(context.Background(), "ws-1", id), "tombstone for %s", id)
	}
	for _, id := range liveIDs {
		assert.False(t, idx.deletedTree["ws-1/"+id])
	}
	assert.Len(t, idx.rowsOf(context.Background(), "ws-1"), 8)
	assert.Equal(t, 8, quota(t, h, "ws-1"))
}

// The full 74-row snapshot: the 55 count-zero hex rows are never
// orphaned (they are the reap class, S1's verdict); exactly the 11
// history rows are.
func TestS5_FullSnapshot_OnlyTheHistoryRowsAreOrphaned(t *testing.T) {
	liveIDs := make([]string, 8)
	for i := range liveIDs {
		liveIDs[i] = fmt.Sprintf("ses_live%02d", i)
	}
	h, idx, _ := orphanTestHandler(t, liveSet(liveIDs), liveSet(liveIDs))
	_, hist := seedClassB(idx)
	for i := 0; i < 55; i++ {
		idx.seedRow("ws-1", fmt.Sprintf("%032x", i+1))
	}
	for i := 0; i < 5; i++ {
		runReconcile(t, h, "ws-1")
	}
	sort.Strings(hist)
	assert.Equal(t, hist, orphanedIDs(t, h, "ws-1"))
	// With S1 the 55 hex rows are reaped (the by-ID probe's sessionID-param
	// 400 is a definitive miss on a history-less row), so the quota counts
	// only the 8 live sessions; S5 itself excludes only the 11.
	assert.Equal(t, 8, quota(t, h, "ws-1"), "S5 excludes the 11; the 55 hex rows converge under S1 (reaped)")
	assert.Len(t, idx.rowsOf(context.Background(), "ws-1"), 8+11, "the hex rows are reaped, never orphaned")
}

// Criterion 3: a live session the harness LIST omits (#1452) is never
// listed as orphaned, however many passes run, and stays counted.
func TestS5_LiveListInvisible_NeverOrphaned(t *testing.T) {
	h, idx, wire := orphanTestHandler(t, map[string]bool{"ses_invisible": true}, map[string]bool{})
	idx.seedRowCounted("ws-1", "ses_invisible", 30)

	vetoed0 := promtestutil.ToFloat64(sessionindex.ReconcileOutcomeForTest("orphan_vetoed_live"))
	for i := 0; i < 10; i++ {
		runReconcile(t, h, "ws-1")
		assert.Empty(t, orphanedIDs(t, h, "ws-1"), "pass %d", i)
		assert.Equal(t, 1, quota(t, h, "ws-1"), "pass %d: the live session stays counted", i)
	}
	assert.Positive(t, wire.probeCount("ses_invisible"), "the kept row was probed by ID")
	assert.Positive(t, promtestutil.ToFloat64(sessionindex.ReconcileOutcomeForTest("orphan_vetoed_live"))-vetoed0)
	st, _ := idx.ListSessionOrphanState(context.Background(), "ws-1")
	assert.Empty(t, st, "a live verdict never leaves a confirmation behind")
	assert.False(t, idx.deletedTree["ws-1/ses_invisible"])
}

// Criterion 3, the race: one confirmation lands, then the session
// answers alive — the confirmation is cleared, the count restarts.
func TestS5_ConfirmedOnceThenLive_ClearedNeverOrphaned(t *testing.T) {
	h, idx, wire := orphanTestHandler(t, map[string]bool{}, map[string]bool{})
	idx.seedRowCounted("ws-1", "ses_flaky", 12)
	runReconcile(t, h, "ws-1")
	runReconcile(t, h, "ws-1")
	st, _ := idx.ListSessionOrphanState(context.Background(), "ws-1")
	require.Equal(t, 1, st["ses_flaky"].Confirmations)

	wire.setLive("ses_flaky", true)
	runReconcile(t, h, "ws-1")
	st, _ = idx.ListSessionOrphanState(context.Background(), "ws-1")
	assert.Empty(t, st)
	for i := 0; i < 6; i++ {
		runReconcile(t, h, "ws-1")
	}
	assert.Empty(t, orphanedIDs(t, h, "ws-1"))
	assert.Equal(t, 1, quota(t, h, "ws-1"))
}

// Criterion 3 at the surface: an orphaned row whose session answers
// alive at read time is left out of the list (and un-orphaned), and the
// purge skips it — a live session is never deleted by the purge.
func TestS5_OrphanedThenLive_ReadAndPurgeExcludeIt(t *testing.T) {
	h, idx, wire := orphanTestHandler(t, map[string]bool{}, map[string]bool{})
	idx.seedRowCounted("ws-1", "ses_back", 12)
	idx.seedRowCounted("ws-1", "ses_gone", 12)
	for i := 0; i < 3; i++ {
		runReconcile(t, h, "ws-1")
	}
	require.Equal(t, []string{"ses_back", "ses_gone"}, orphanedIDs(t, h, "ws-1"))

	wire.setLive("ses_back", true)
	resp, err := h.PurgeOrphanedSessions(context.Background(), "ws-1", nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"ses_gone"}, resp.Purged)
	assert.Equal(t, []PurgeSkip{{ID: "ses_back", Reason: "live"}}, resp.Skipped)
	assert.False(t, idx.deletedTree["ws-1/ses_back"], "the purge never deletes a live session")
	assert.Empty(t, orphanedIDs(t, h, "ws-1"))
	assert.Equal(t, 1, quota(t, h, "ws-1"), "the live session is counted again")

	// The read-time re-check alone (no purge) also un-lists it.
	h2, idx2, wire2 := orphanTestHandler(t, map[string]bool{}, map[string]bool{})
	idx2.seedRowCounted("ws-1", "ses_back", 12)
	for i := 0; i < 3; i++ {
		runReconcile(t, h2, "ws-1")
	}
	require.Equal(t, []string{"ses_back"}, orphanedIDs(t, h2, "ws-1"))
	wire2.setLive("ses_back", true)
	assert.Empty(t, orphanedIDs(t, h2, "ws-1"))
	assert.Equal(t, 1, quota(t, h2, "ws-1"))
}

// A row listed by the harness again is un-orphaned by the next pass.
func TestS5_ListedAgain_ClearsOrphan(t *testing.T) {
	listed := map[string]bool{}
	h, idx, _ := orphanTestHandler(t, map[string]bool{}, listed)
	idx.seedRowCounted("ws-1", "ses_x", 3)
	for i := 0; i < 3; i++ {
		runReconcile(t, h, "ws-1")
	}
	require.Equal(t, []string{"ses_x"}, orphanedIDs(t, h, "ws-1"))
	listed["ses_x"] = true
	runReconcile(t, h, "ws-1")
	st, _ := idx.ListSessionOrphanState(context.Background(), "ws-1")
	assert.Empty(t, st)
	assert.Equal(t, 1, quota(t, h, "ws-1"))
}

// An indeterminate probe (transport / 5xx) never confirms.
func TestS5_IndeterminateProbe_NeverConfirms(t *testing.T) {
	h, idx := reconcileTestHandler(t, map[string]bool{}, nil)
	oi := newOrphanIndex()
	oi.mockSessionIndex = idx
	h.sessionIndex = oi
	h.adapter.(*mockAdapter).getSessionFn = func(_ context.Context, _, _, _ string) (*session.Session, error) {
		return nil, fmt.Errorf("upstream 503")
	}
	idx.seedRowCounted("ws-1", "ses_unknown", 9)
	for i := 0; i < 6; i++ {
		runReconcile(t, h, "ws-1")
	}
	st, _ := oi.ListSessionOrphanState(context.Background(), "ws-1")
	assert.Empty(t, st)
	assert.Equal(t, 1, quota(t, h, "ws-1"))
}

// Targeted purge: only the named orphaned rows (phrase or harness id);
// a non-orphaned id is reported, never deleted.
func TestS5_Purge_TargetedIDs(t *testing.T) {
	h, idx, _ := orphanTestHandler(t, map[string]bool{"ses_live": true}, map[string]bool{"ses_live": true})
	idx.seedRowCounted("ws-1", "ses_live", 3)
	idx.seedRowCounted("ws-1", "ses_a", 3)
	idx.seedRowCounted("ws-1", "ses_b", 3)
	for i := 0; i < 3; i++ {
		runReconcile(t, h, "ws-1")
	}
	resp, err := h.PurgeOrphanedSessions(context.Background(), "ws-1", []string{"ses_a", "ses_live", "ses_a"})
	require.NoError(t, err)
	assert.Equal(t, []string{"ses_a"}, resp.Purged)
	assert.Equal(t, []PurgeSkip{{ID: "ses_live", Reason: "not_orphaned"}}, resp.Skipped)
	assert.Equal(t, 1, resp.Remaining)
	assert.False(t, idx.deletedTree["ws-1/ses_live"])
	assert.Equal(t, []string{"ses_b"}, orphanedIDs(t, h, "ws-1"))
}

// Without an orphan store (pre-S5 index) the pass, the list and the
// purge are inert: nothing probed for kept rows, an empty list.
func TestS5_NoOrphanStore_Inert(t *testing.T) {
	h, idx := reconcileTestHandler(t, map[string]bool{}, nil)
	probed := 0
	h.adapter.(*mockAdapter).getSessionFn = func(_ context.Context, _, _, _ string) (*session.Session, error) {
		probed++
		return nil, agent.ErrSessionNotFound
	}
	idx.seedRowCounted("ws-1", "ses_hist", 4)
	for i := 0; i < 3; i++ {
		runReconcile(t, h, "ws-1")
	}
	assert.Zero(t, probed, "the kept row is not probed without a store (pre-S5 behavior)")
	rows, err := h.ListOrphanedSessions(context.Background(), "ws-1")
	require.NoError(t, err)
	assert.Empty(t, rows)
	resp, err := h.PurgeOrphanedSessions(context.Background(), "ws-1", nil)
	require.NoError(t, err)
	assert.Empty(t, resp.Purged)
}

// A malformed purge body is a 400, never a purge-all.
func TestS5_PurgeHandler_BadBody400(t *testing.T) {
	h, idx, _ := orphanTestHandler(t, map[string]bool{}, map[string]bool{})
	idx.seedRowCounted("ws-1", "ses_a", 3)
	for i := 0; i < 3; i++ {
		runReconcile(t, h, "ws-1")
	}
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{not json"))
	c.Request.Header.Set("Content-Type", "application/json")
	h.PurgeOrphanedSessionsHandler(c, "ws-1")
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Equal(t, []string{"ses_a"}, orphanedIDs(t, h, "ws-1"))
}

// seedPhrased seeds a row the way ListSessionIndex serves a minted one:
// ID is the phrase, InternalID the harness id.
func (o *orphanIndex) seedPhrased(ws, internalID, phrase string, count int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.rows[ws] = append(o.rows[ws], types.SessionListItem{
		ID: phrase, InternalID: internalID, ShortID: phrase, Title: phrase, MessageCount: count,
	})
}

// The purge's identity forms: a minted orphan is purged by its PHRASE
// (and by its harness id); the probe and the delete use the harness id.
func TestS5_Purge_ByPhrase(t *testing.T) {
	h, idx, wire := orphanTestHandler(t, map[string]bool{}, map[string]bool{})
	idx.seedPhrased("ws-1", "ses_minted1", "amber-falcon-glides", 7)
	idx.seedPhrased("ws-1", "ses_minted2", "brisk-otter-sings", 7)
	for i := 0; i < 3; i++ {
		runReconcile(t, h, "ws-1")
	}
	require.Equal(t, []string{"ses_minted1", "ses_minted2"}, orphanedIDs(t, h, "ws-1"))

	resp, err := h.PurgeOrphanedSessions(context.Background(), "ws-1", []string{"amber-falcon-glides"})
	require.NoError(t, err)
	assert.Equal(t, []string{"amber-falcon-glides"}, resp.Purged, "the phrase resolves to the orphaned row")
	assert.Empty(t, resp.Skipped)
	assert.Equal(t, 1, resp.Remaining)
	assert.True(t, idx.deletedTree["ws-1/ses_minted1"], "the delete targets the harness id")
	assert.True(t, idx.markedDeleted["ws-1/ses_minted1"])
	assert.Positive(t, wire.probeCount("ses_minted1"), "the re-probe targets the harness id")
	assert.Zero(t, wire.probeCount("amber-falcon-glides"), "the phrase never reaches the harness")

	// The harness-id form still resolves the other one.
	resp, err = h.PurgeOrphanedSessions(context.Background(), "ws-1", []string{"ses_minted2"})
	require.NoError(t, err)
	assert.Equal(t, []string{"brisk-otter-sings"}, resp.Purged)
	assert.Equal(t, 0, resp.Remaining)
}

// A failed delete is reported skipped (delete_failed), never purged: the
// row stays orphaned and counts toward remaining.
func TestS5_Purge_DeleteFailed_ReportedSkippedRowStaysOrphaned(t *testing.T) {
	h, idx, _ := orphanTestHandler(t, map[string]bool{}, map[string]bool{})
	idx.seedRowCounted("ws-1", "ses_stuck", 7)
	idx.seedRowCounted("ws-1", "ses_ok", 7)
	for i := 0; i < 3; i++ {
		runReconcile(t, h, "ws-1")
	}
	require.Equal(t, []string{"ses_ok", "ses_stuck"}, orphanedIDs(t, h, "ws-1"))
	ma := h.adapter.(*mockAdapter)
	realDelete := ma.deleteSessionFn
	ma.deleteSessionFn = func(ctx context.Context, a, b, id string) error {
		if id == "ses_stuck" {
			return fmt.Errorf("DELETE /api/session/%s returned 500", id)
		}
		return realDelete(ctx, a, b, id)
	}

	resp, err := h.PurgeOrphanedSessions(context.Background(), "ws-1", nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"ses_ok"}, resp.Purged)
	assert.Equal(t, []PurgeSkip{{ID: "ses_stuck", Reason: "delete_failed"}}, resp.Skipped)
	assert.Equal(t, 1, resp.Remaining, "the survivor is still orphaned")
	assert.Equal(t, []string{"ses_stuck"}, orphanedIDs(t, h, "ws-1"))
	assert.False(t, idx.deletedTree["ws-1/ses_stuck"], "no effects ran for the failed delete")
	assert.False(t, idx.markedDeleted["ws-1/ses_stuck"])
	assert.False(t, h.state().IsSessionDeleted(context.Background(), "ws-1", "ses_stuck"))
}

// The purge's own indeterminate arm: an orphaned row whose re-probe is
// indeterminate (a sessionless 2xx, or a transport error) is skipped,
// never deleted.
func TestS5_Purge_ProbeIndeterminate_SkippedNeverDeleted(t *testing.T) {
	for name, probe := range map[string]func(context.Context, string, string, string) (*session.Session, error){
		"sessionless_2xx": func(context.Context, string, string, string) (*session.Session, error) {
			return &session.Session{}, nil
		},
		"transport_error": func(context.Context, string, string, string) (*session.Session, error) {
			return nil, fmt.Errorf("dial tcp: connection refused")
		},
	} {
		t.Run(name, func(t *testing.T) {
			h, idx, _ := orphanTestHandler(t, map[string]bool{}, map[string]bool{})
			idx.seedRowCounted("ws-1", "ses_unsure", 7)
			for i := 0; i < 3; i++ {
				runReconcile(t, h, "ws-1")
			}
			require.Equal(t, []string{"ses_unsure"}, orphanedIDs(t, h, "ws-1"))
			ma := h.adapter.(*mockAdapter)
			ma.getSessionFn = probe
			deleted := false
			ma.deleteSessionFn = func(context.Context, string, string, string) error {
				deleted = true
				return nil
			}

			resp, err := h.PurgeOrphanedSessions(context.Background(), "ws-1", nil)
			require.NoError(t, err)
			assert.Empty(t, resp.Purged)
			assert.Equal(t, []PurgeSkip{{ID: "ses_unsure", Reason: "probe_indeterminate"}}, resp.Skipped)
			assert.Equal(t, 1, resp.Remaining)
			assert.False(t, deleted, "no harness delete on an indeterminate probe")
			assert.False(t, idx.deletedTree["ws-1/ses_unsure"])
			assert.False(t, idx.markedDeleted["ws-1/ses_unsure"])
			// Still listed: an indeterminate read probe keeps the row.
			assert.Equal(t, []string{"ses_unsure"}, orphanedIDs(t, h, "ws-1"))
		})
	}
}
