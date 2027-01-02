// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// --- #1735: archived sessions are opt-in on the listing surfaces ------
//
// session_list and session_metadata(all_sessions) default to
// non-archived sessions only; include_archived:true is the explicit
// opt-in. A single-ID metadata lookup resolves an archived session
// regardless (the filter applies to listings/aggregates only).
//
// The pins ride the dispatch wire (callMCPTool) so they compile — and
// fail RED — against the pre-change tool surface: the dispatcher today
// ignores include_archived entirely and both tools ship every session.

// setupArchivedFilterEnv builds the mixed workspace: two live sessions
// plus one archived, with the platform fake answering the archived-set
// endpoint. Returns (live1, live2, archivedID).
func setupArchivedFilterEnv(t *testing.T) (string, string, string) {
	t.Helper()
	f := newFakeAgent()
	live1 := f.newSession("live one")
	live2 := f.newSession("live two")
	archived := f.newSession("dead weight")
	withAgentServer(t, f.handler(t))
	platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/internal/v1/session-archived", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"archived":["` + archived + `"]}`))
	}))
	t.Cleanup(platform.Close)
	setupMetadataEnv(t, platform)
	return live1, live2, archived
}

// sessionIDs decodes the session_list raw 2.x page ({data, cursor}) to
// its ids.
func sessionIDs(t *testing.T, body string) []string {
	t.Helper()
	var page struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &page))
	ids := make([]string, 0, len(page.Data))
	for _, e := range page.Data {
		ids = append(ids, e.ID)
	}
	return ids
}

// sessionListPageRows decodes the session_list raw 2.x page's rows.
func sessionListPageRows(t *testing.T, body string) []map[string]any {
	t.Helper()
	var page struct {
		Data []map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &page))
	return page.Data
}

type metadataResult struct {
	Sessions []struct {
		SessionID string `json:"session_id"`
		Archived  bool   `json:"archived"`
	} `json:"sessions"`
}

func TestSessionList_DefaultExcludesArchived(t *testing.T) {
	live1, live2, archived := setupArchivedFilterEnv(t)

	out, err := callMCPTool(context.Background(), mcpTestPassword, "session_list", map[string]any{})
	require.NoError(t, err)
	ids := sessionIDs(t, out)
	assert.Len(t, ids, 2, "default listing excludes archived sessions (#1735): expected only the two live sessions")
	assert.Contains(t, ids, live1)
	assert.Contains(t, ids, live2)
	assert.NotContains(t, ids, archived)
}

func TestSessionList_IncludeArchivedOptIn(t *testing.T) {
	_, _, archived := setupArchivedFilterEnv(t)

	out, err := callMCPTool(context.Background(), mcpTestPassword, "session_list", map[string]any{
		"include_archived": true,
	})
	require.NoError(t, err)
	ids := sessionIDs(t, out)
	assert.Len(t, ids, 3, "include_archived:true restores the every-session behavior")
	assert.Contains(t, ids, archived, "the dispatcher must feed include_archived into session_list")
}

func TestSessionMetadata_AllSessions_DefaultExcludesArchived(t *testing.T) {
	live1, live2, archived := setupArchivedFilterEnv(t)

	out, err := callMCPTool(context.Background(), mcpTestPassword, "session_metadata", map[string]any{
		"all_sessions": true,
	})
	require.NoError(t, err)
	var res metadataResult
	require.NoError(t, json.Unmarshal([]byte(out), &res))
	require.Len(t, res.Sessions, 2, "the all_sessions aggregate defaults to non-archived (#1735): expected only the two live sessions")
	got := []string{res.Sessions[0].SessionID, res.Sessions[1].SessionID}
	assert.Contains(t, got, live1)
	assert.Contains(t, got, live2)
	assert.NotContains(t, got, archived)
}

func TestSessionMetadata_AllSessions_IncludeArchivedOptIn(t *testing.T) {
	_, _, archived := setupArchivedFilterEnv(t)

	out, err := callMCPTool(context.Background(), mcpTestPassword, "session_metadata", map[string]any{
		"all_sessions":     true,
		"include_archived": true,
	})
	require.NoError(t, err)
	var res metadataResult
	require.NoError(t, json.Unmarshal([]byte(out), &res))
	require.Len(t, res.Sessions, 3, "include_archived:true includes the archived session in the aggregate")
	for _, s := range res.Sessions {
		if s.SessionID == archived {
			assert.True(t, s.Archived, "the archived entry still carries its archived marker")
		}
	}
}

// The filter applies to LISTINGS/aggregates only: a single-ID lookup of
// an archived session must keep resolving (read-only history stays
// addressable for session_metadata itself).
func TestSessionMetadata_ArchivedSingleIDResolves(t *testing.T) {
	_, _, archived := setupArchivedFilterEnv(t)

	out, err := callMCPTool(context.Background(), mcpTestPassword, "session_metadata", map[string]any{
		"session_id": archived,
	})
	require.NoError(t, err)
	var res metadataResult
	require.NoError(t, json.Unmarshal([]byte(out), &res))
	require.Len(t, res.Sessions, 1, "an explicit archived session_id resolves — no flag needed")
	assert.Equal(t, archived, res.Sessions[0].SessionID)
	assert.True(t, res.Sessions[0].Archived)
}

// --- handler-level pins (direct signatures) -----------------------------

func TestMCPSessionList_HandlerDefaultsAndOptIn(t *testing.T) {
	_, _, archived := setupArchivedFilterEnv(t)

	out, err := mcpSessionList(context.Background(), mcpTestPassword, false)
	require.NoError(t, err)
	assert.NotContains(t, sessionIDs(t, out), archived)

	out, err = mcpSessionList(context.Background(), mcpTestPassword, true)
	require.NoError(t, err)
	assert.Contains(t, sessionIDs(t, out), archived)
}

// The advisory posture (#1627 §4): a platform fetch failure must never
// fail or silently shrink the listing — with no archived set in hand
// the filter degrades to a no-op.
func TestMCPSessionList_PlatformUnreachable_ListsAll(t *testing.T) {
	f := newFakeAgent()
	f.newSession("one")
	f.newSession("two")
	withAgentServer(t, f.handler(t))
	setupMetadataEnv(t, nil)
	t.Setenv("LLMSAFESPACE_API_URL", "http://127.0.0.1:1")

	out, err := mcpSessionList(context.Background(), mcpTestPassword, false)
	require.NoError(t, err, "the archived filter is advisory — an unreachable platform must not fail session_list")
	assert.Len(t, sessionIDs(t, out), 2)
}

// Byte-exact preservation: the default filter must DROP archived
// entries without rewriting the survivors (the raw shape is the tool's
// output contract). Deterministic unit seam — the archived set is
// pre-seeded into the package cache (no platform fetch to race).
// Review r2 finding 1: the fixture deliberately carries & < > in a
// title AND non-compact internal whitespace — json.Marshal would
// compact and HTML-escape those (proven by the reviewer); the splice
// must reproduce the element bytes exactly.
func TestMCPSessionList_FilterPreservesElementBytes(t *testing.T) {
	archivedSetCacheMu.Lock()
	archivedSetCacheVal = map[string]bool{"ses_dead": true}
	archivedSetCacheAt = time.Now()
	archivedSetCacheFetchedAt = time.Now() // fresh fetch — the filter's gate
	archivedSetCacheMu.Unlock()

	body := `[` + strings.Join([]string{
		`{ "id": "ses_live_1", "title": "Fix a & b <script>", "unknownField": { "nested": [1, 2] } }`,
		`{"id":"ses_dead","title":"b"}`,
		`{ "id": "ses_live_2", "title": "c", "time": {"created": 1789274402332} }`,
	}, ", ") + `]`

	filtered, fresh := filterArchivedFromSessionList(context.Background(), []byte(body))
	rawFiltered := splitJSONArray(t, filtered)
	assert.Equal(t, []string{
		`{ "id": "ses_live_1", "title": "Fix a & b <script>", "unknownField": { "nested": [1, 2] } }`,
		`{ "id": "ses_live_2", "title": "c", "time": {"created": 1789274402332} }`,
	}, rawFiltered, "survivors are byte-exact — internal whitespace and & < > unescaped, unknown fields intact (only inter-element separators normalize)")
	assert.NotContains(t, filtered, `\u0026`, "no HTML-escaping may be introduced (json.Marshal re-serialization would)")
	assert.NotContains(t, filtered, `\u003c`)
	assert.True(t, fresh, "a fresh-set filter reports its capture as provably fresh (#1879 single-capture contract)")
}

// splitJSONArray splits a JSON array body into its raw element texts
// (whitespace-trimmed fragments between top-level commas).
func splitJSONArray(t *testing.T, body string) []string {
	t.Helper()
	var elems []json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(body), &elems))
	out := make([]string, 0, len(elems))
	for _, e := range elems {
		out = append(out, string(e))
	}
	return out
}

// seedArchivedCache installs a deterministic archived-set cache state
// (fresh- or stale-fetched) without racing a platform fetch.
func seedArchivedCache(t *testing.T, set map[string]bool, fetchedAt time.Time) {
	t.Helper()
	archivedSetCacheMu.Lock()
	archivedSetCacheVal = set
	archivedSetCacheAt = time.Now() // retry throttle: warm — no fetch attempt
	archivedSetCacheFetchedAt = fetchedAt
	archivedSetCacheMu.Unlock()
}

// Review r1 finding 1: the warm-cache outage shape. The retry throttle
// (At) is re-stamped by failed refresh attempts, but the last
// SUCCESSFUL fetch is beyond the TTL — a stale-forever set must NOT
// keep filtering rows through an outage (the documented degrade is the
// unfiltered list, bounded by one cache window).
func TestMCPSessionList_WarmCacheOutage_DegradesToUnfiltered(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("one")
	f.newSession("two")
	withAgentServer(t, f.handler(t))
	setupMetadataEnv(t, nil)
	t.Setenv("LLMSAFESPACE_API_URL", "http://127.0.0.1:1")
	seedArchivedCache(t, map[string]bool{s1: true}, time.Now().Add(-2*archivedSetCacheTTL))

	out, err := mcpSessionList(context.Background(), mcpTestPassword, false)
	require.NoError(t, err)
	ids := sessionIDs(t, out)
	assert.Len(t, ids, 2, "a set fetched beyond the TTL no longer filters — the outage degrade is the unfiltered list")
	assert.Contains(t, ids, s1)
	assert.Contains(t, out, "archived_set_stale",
		"the degraded listing is stamped (#1879) — the unfiltered degrade is known-unfiltered, never silent")
}

// The within-window complement: a last-known set whose successful fetch
// is inside the TTL still filters (bounded staleness — the same window
// the #1627 annotation serves).
func TestMCPSessionList_WarmCacheWithinTTL_StillFilters(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("one")
	f.newSession("two")
	withAgentServer(t, f.handler(t))
	setupMetadataEnv(t, nil)
	seedArchivedCache(t, map[string]bool{s1: true}, time.Now().Add(-archivedSetCacheTTL/2))

	out, err := mcpSessionList(context.Background(), mcpTestPassword, false)
	require.NoError(t, err)
	ids := sessionIDs(t, out)
	assert.Len(t, ids, 1, "a fresh set (within the TTL) filters — the degrade only applies past the window")
	assert.NotContains(t, ids, s1)
}

// Malformed / non-array bodies pass through unfiltered — the filter
// must never rewrite or break the raw list contract on a parse failure
// (the implemented-but-previously-unpinned fail-open path). The
// #1879 freshness verdict still rides the same single capture: fresh
// set + parse failure = provably fresh (nothing hidden); a degraded
// set reports false.
func TestMCPSessionList_MalformedBody_PassesThrough(t *testing.T) {
	seedArchivedCache(t, map[string]bool{"ses_dead": true}, time.Now())
	for _, body := range []string{
		`{"not":"an array"}`,
		`{"error":"internal shape"}`,
		`[`,
	} {
		filtered, fresh := filterArchivedFromSessionList(context.Background(), []byte(body))
		assert.Equal(t, body, filtered,
			"a non-array body must pass through byte-identical")
		assert.True(t, fresh, "the fresh capture stands even when the body cannot be parsed — the set was provable")
	}
}
