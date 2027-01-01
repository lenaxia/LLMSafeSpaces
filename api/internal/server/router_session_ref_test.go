// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	apierrors "github.com/lenaxia/llmsafespaces/api/internal/errors"
	apilogger "github.com/lenaxia/llmsafespaces/api/internal/logger"
	imocks "github.com/lenaxia/llmsafespaces/api/internal/mocks"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// The #1663 regression ids (live evidence): 30-char live id vs the
// one-char-truncated variant the caller's model re-typed.
const (
	refLiveID  = "ses_ed9183a46ffeRiNw2PddpL5dAA"
	refTruncID = "ses_ed9183a46ffeRiNw2PddpL5dA"
	refShortID = "amber-falcon-glides"
	refShortUp = "Amber-Falcon-Glides"
	refOtherID = "ses_eaef7aee4ffem2ma1jE6ox9Edq"
)

// newRouterFixtureWithDB is newRouterFixture with a database service
// mock wired (design 0066's resolution layer is backed by it).
func newRouterFixtureWithDB(t *testing.T) (*gin.Engine, *imocks.MockWorkspaceService, *imocks.MockDatabaseService) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	log, err := apilogger.New(false, "error", "json")
	require.NoError(t, err)

	auth := &imocks.MockAuthMiddlewareService{}
	met := &imocks.MockMetricsService{}
	ws := &imocks.MockWorkspaceService{}
	db := &imocks.MockDatabaseService{}

	met.On("RecordRequest", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()
	met.On("IncrementActiveConnections", mock.Anything, mock.Anything).Maybe()
	met.On("DecrementActiveConnections", mock.Anything, mock.Anything).Maybe()

	ws.On("ResolveWorkspace", mock.Anything, mock.Anything).
		Return(&types.WorkspaceMetadata{ID: "ws-1", UserID: "test-user"}, nil).Maybe()
	ws.On("CheckOwnership", mock.Anything, mock.Anything, mock.Anything).Return(nil).Maybe()

	auth.On("AuthMiddleware").Return(gin.HandlerFunc(func(c *gin.Context) {
		if c.GetHeader("Authorization") == "" {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "authentication required"})
			return
		}
		c.Set("userID", "test-user")
		c.Next()
	}))
	auth.On("GetUserID", mock.Anything).Return("test-user")

	// #1757: the workspace-ref layer probes the (non-UUID, non-phrase)
	// :id form against the name index before the access gate — the
	// fixture's ws-1 returns no match (passthrough).
	db.On("FindWorkspaceIDByName", mock.Anything, "test-user", "ws-1").Return("", nil).Maybe()

	svc := &mockServices{auth: auth, metrics: met, workspace: ws, database: db}
	router := NewRouter(svc, log, nil, RouterConfig{Debug: false})
	return router, ws, db
}

func doJSON(t *testing.T, router *gin.Engine, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	req.Header.Set("Authorization", "Bearer test")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// Full session ids and #1745 hash short ids are RETIRED inputs (owner
// decision 2026-12-31): every session-ref route answers the typed 400
// session_id_format_retired — never resolved, never passed through, no
// DB lookup, and no Deprecation/Sunset window headers (the window is
// over). The retired value is never echoed.
func TestSessionRef_RetiredFormsAnswerTyped400(t *testing.T) {
	cases := []struct {
		name, ref string
	}{
		{"opencode_full_id", refLiveID},
		{"opencode_truncated_full_id", refTruncID},
		{"pi_dashless_uuid", "0123456789abcdef0123456789ABCDEF"},
		{"hash_short_id", "oc-ab12cd34"},
	}
	routes := []struct {
		method, suffix, body string
	}{
		// The PUT routes this fixture (no proxy handler) registers; the
		// proxied GET/POST routes are pinned by
		// TestRouterSessionIDLeak_RetiredInputsTyped400OnProxyRoutes.
		{http.MethodPut, "/seen", ""},
		{http.MethodPut, "/title", `{"title":"x"}`},
		{http.MethodPut, "/archived", `{"archived":true}`},
	}
	for _, tc := range cases {
		for _, rt := range routes {
			t.Run(tc.name+"_"+rt.method+rt.suffix, func(t *testing.T) {
				router, ws, db := newRouterFixtureWithDB(t)
				req := httptest.NewRequest(rt.method, "/api/v1/workspaces/ws-1/sessions/"+tc.ref+rt.suffix, strings.NewReader(rt.body))
				req.Header.Set("Authorization", "Bearer test")
				if rt.body != "" {
					req.Header.Set("Content-Type", "application/json")
				}
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)

				require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
				var body struct {
					Error string `json:"error"`
					Code  string `json:"code"`
				}
				require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
				assert.Equal(t, "session_id_format_retired", body.Code)
				assert.Contains(t, body.Error, "phrase", "the refusal names the phrase as the way forward")
				assert.NotContains(t, rec.Body.String(), tc.ref, "the retired value is never echoed")
				assert.Empty(t, rec.Header().Get("Deprecation"), "the deprecation window is over — no notice header")
				assert.Empty(t, rec.Header().Get("Sunset"), "the deprecation window is over — no Sunset header")
				assert.Empty(t, rec.Header().Get("X-Session-Ref-Resolved"))

				db.AssertNotCalled(t, "FindSessionByShortID", mock.Anything, mock.Anything, mock.Anything)
				db.AssertNotCalled(t, "FindSessionsByAlias", mock.Anything, mock.Anything, mock.Anything)
				ws.AssertNotCalled(t, "MarkSessionSeen", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
				ws.AssertNotCalled(t, "SetSessionArchived", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything)
			})
		}
	}
}

// The #1663 class under the retirement: a one-char-truncated full id
// can never silently resolve to a wrong session — it is refused (400)
// exactly like the full id it was copied from.
func TestSessionRef_TruncatedIDNeverResolved(t *testing.T) {
	router, ws, db := newRouterFixtureWithDB(t)

	rec := doJSON(t, router, http.MethodPut, "/api/v1/workspaces/ws-1/sessions/"+refTruncID+"/seen")
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "session_id_format_retired")

	ws.AssertNotCalled(t, "MarkSessionSeen", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
	db.AssertNotCalled(t, "FindSessionByShortID", mock.Anything, mock.Anything, mock.Anything)
	db.AssertNotCalled(t, "FindSessionsByAlias", mock.Anything, mock.Anything, mock.Anything)
}

// Short-id acceptance: case-insensitive, resolved to the canonical
// harness id before the service sees it.
func TestSessionRef_ShortIDCaseInsensitive(t *testing.T) {
	router, ws, db := newRouterFixtureWithDB(t)

	db.On("FindSessionByShortID", mock.Anything, "ws-1", refShortUp).Return(refLiveID, nil).Once()
	ws.On("MarkSessionSeen", mock.Anything, "test-user", "ws-1", refLiveID).Return(nil).Once()

	rec := doJSON(t, router, http.MethodPut, "/api/v1/workspaces/ws-1/sessions/"+refShortUp+"/seen")
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
}

// Alias happy path: an unambiguous current title resolves.
func TestSessionRef_AliasUnambiguous(t *testing.T) {
	router, ws, db := newRouterFixtureWithDB(t)

	db.On("FindSessionsByAlias", mock.Anything, "ws-1", "worker: #1691").Return([]types.SessionListItem{
		{ID: refLiveID, ShortID: refShortID, Title: "Worker: #1691"},
	}, nil).Once()
	ws.On("MarkSessionSeen", mock.Anything, "test-user", "ws-1", refLiveID).Return(nil).Once()

	rec := doJSON(t, router, http.MethodPut,
		"/api/v1/workspaces/ws-1/sessions/"+strings.ReplaceAll("worker: #1691", " ", "%20")+"/seen")
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
}

// Alias collision: two live sessions share the title — NEVER
// auto-resolve; the caller gets 404 + both as suggestions.
func TestSessionRef_AliasCollisionRefusesWithDidYouMean(t *testing.T) {
	router, _, db := newRouterFixtureWithDB(t)

	db.On("FindSessionsByAlias", mock.Anything, "ws-1", "mighty-harbor").Return([]types.SessionListItem{
		{ID: "ses_new", ShortID: "oc-aaaaaaaa", Title: "mighty-harbor"},
		{ID: "ses_old", ShortID: "oc-bbbbbbbb", Title: "mighty-harbor"},
	}, nil).Once()

	rec := doJSON(t, router, http.MethodPut, "/api/v1/workspaces/ws-1/sessions/mighty-harbor/seen")
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())

	// Ruling 8's exact row shape on the ambiguity payload too (review
	// r1 finding 3): title/shortId/sessionId/workspace/lastActive —
	// the workspace is the route's own, never "".
	var body struct {
		Error       string             `json:"error"`
		Suggestions []types_Suggestion `json:"suggestions"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Contains(t, body.Error, "ambiguous")
	require.Len(t, body.Suggestions, 2, "both colliding sessions must be offered")
	for _, s := range body.Suggestions {
		assert.Equal(t, "ws-1", s.Workspace, "workspace must be the route's own id")
		// #1756 §1: the payload's re-copy affordance is the PHRASE;
		// the harness id never serializes.
		assert.NotEmpty(t, s.ShortID)
	}
}

// Unresolvable input answers suggestions, not silence.
func TestSessionRef_UnresolvableAliasSuggests(t *testing.T) {
	router, _, db := newRouterFixtureWithDB(t)

	db.On("FindSessionsByAlias", mock.Anything, "ws-1", "sunny-wolf").Return(nil, nil).Once()
	db.On("ListSessionIndex", mock.Anything, "ws-1").Return([]types.SessionListItem{
		{ID: refLiveID, ShortID: refShortID, Title: "Sunny Wolf — #1729 lane"},
	}, nil).Once()
	// Own-workspace token overlap scores, so the cross-workspace
	// expansion must NOT fire (the pin asserts the scope boundary).
	db.On("ListWorkspaceIDsByOwner", mock.Anything, mock.Anything).
		Return(nil, nil).Maybe()

	rec := doJSON(t, router, http.MethodPut, "/api/v1/workspaces/ws-1/sessions/sunny-wolf/seen")
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())

	var body struct {
		Error       string          `json:"error"`
		Suggestions json.RawMessage `json:"suggestions"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, "session not found", body.Error)
	assert.NotEmpty(t, string(body.Suggestions), "the payload must not be silent")
}

// The q filter: substring/prefix matching over the same list, and an
// id-like miss carries the suggestions payload (ruling 8's one
// response shape). No q ⇒ the unfiltered list.
func TestSessionsQFilter(t *testing.T) {
	list := []types.SessionListItem{
		{ID: refShortID, InternalID: refLiveID, ShortID: refShortID, Title: "Swift Heron — follow-up"},
		{ID: "linen-orchard-chirps", InternalID: refOtherID, ShortID: "linen-orchard-chirps", Title: "Board reconciler"},
	}

	t.Run("title_substring", func(t *testing.T) {
		router, ws, _ := newRouterFixtureWithDB(t)
		ws.On("ListWorkspaceSessions", mock.Anything, "test-user", "ws-1").Return(list, nil).Once()
		rec := doJSON(t, router, http.MethodGet, "/api/v1/workspaces/ws-1/sessions?q=heron")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var got []types.SessionListItem
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
		require.Len(t, got, 1)
		assert.Equal(t, refShortID, got[0].ID, "the wire id IS the phrase (#1756 short-only emission)")
	})

	t.Run("short_id_prefix", func(t *testing.T) {
		router, ws, _ := newRouterFixtureWithDB(t)
		ws.On("ListWorkspaceSessions", mock.Anything, "test-user", "ws-1").Return(list, nil).Once()
		rec := doJSON(t, router, http.MethodGet, "/api/v1/workspaces/ws-1/sessions?q=amber-falcon")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var got []types.SessionListItem
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
		require.Len(t, got, 1)
		assert.Equal(t, refShortID, got[0].ID)
	})

	t.Run("legacy_id_prefix", func(t *testing.T) {
		router, ws, _ := newRouterFixtureWithDB(t)
		ws.On("ListWorkspaceSessions", mock.Anything, "test-user", "ws-1").Return(list, nil).Once()
		// legacy-id prefix: matched via the INTERNAL harness key; the
		// emitted row is still the phrase.
		rec := doJSON(t, router, http.MethodGet, "/api/v1/workspaces/ws-1/sessions?q="+refOtherID[:12])
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var got []types.SessionListItem
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
		require.Len(t, got, 1)
		assert.Equal(t, "linen-orchard-chirps", got[0].ID)
	})

	t.Run("id_like_miss_carries_suggestions", func(t *testing.T) {
		router, ws, db := newRouterFixtureWithDB(t)
		ws.On("ListWorkspaceSessions", mock.Anything, "test-user", "ws-1").Return(list, nil).Once()
		// near-miss short id (one substitution) must be suggested
		db.On("ListSessionIndex", mock.Anything, "ws-1").Return(list, nil).Once()
		rec := doJSON(t, router, http.MethodGet, "/api/v1/workspaces/ws-1/sessions?q=amber-falcon-glided")
		require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
		var body struct {
			Error       string             `json:"error"`
			Suggestions []types_Suggestion `json:"suggestions"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
		assert.Equal(t, "session not found", body.Error)
		require.Len(t, body.Suggestions, 1)
		assert.Equal(t, refShortID, body.Suggestions[0].ShortID)
	})

	t.Run("no_q_is_bare_array", func(t *testing.T) {
		router, ws, _ := newRouterFixtureWithDB(t)
		ws.On("ListWorkspaceSessions", mock.Anything, "test-user", "ws-1").Return(list, nil).Once()
		rec := doJSON(t, router, http.MethodGet, "/api/v1/workspaces/ws-1/sessions")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.True(t, strings.HasPrefix(strings.TrimSpace(rec.Body.String()), "["),
			"the no-q listing stays a bare array (byte-identical shape)")
		var got []types.SessionListItem
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
		assert.Len(t, got, 2)
	})
}

// types_Suggestion mirrors the suggestion payload row (design 0066 §4.6).
type types_Suggestion struct {
	Title      string     `json:"title"`
	ShortID    string     `json:"shortId"`
	Workspace  string     `json:"workspace"`
	LastActive *time.Time `json:"lastActive"`
}

// Review r2 finding B's pins: a DEGRADED alias lookup (DB error) never
// lets title text reach the write paths — seam-invalid refs answer the
// honest availability 503 (no suggestions, no ghost-row mint), while
// seam-charset-valid refs keep the passthrough degrade.
func TestSessionRef_DegradedAliasLookup_SeamInvalidRefAnswers503(t *testing.T) {
	router, ws, db := newRouterFixtureWithDB(t)

	// The alias lookup errors (transient DB failure)…
	db.On("FindSessionsByAlias", mock.Anything, "ws-1", "swift heron follow-ups").
		Return(nil, assert.AnError).Once()
	// …and NO write may happen: MarkSessionSeen is never expected.

	rec := doJSON(t, router, http.MethodPut,
		"/api/v1/workspaces/ws-1/sessions/swift%20heron%20follow-ups/seen")
	require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
	assert.NotContains(t, rec.Body.String(), "suggestions", "a 5xx never suggests")
	ws.AssertNotCalled(t, "MarkSessionSeen", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
}

func TestSessionRef_DegradedAliasLookup_CharsetValidRefStillPassesThrough(t *testing.T) {
	router, ws, db := newRouterFixtureWithDB(t)

	// Degraded lookup on a seam-charset-valid ref (the "ses-two"
	// class): passthrough must survive — the seam keeps the verdict.
	db.On("FindSessionsByAlias", mock.Anything, "ws-1", "ses-two").
		Return(nil, assert.AnError).Once()
	ws.On("MarkSessionSeen", mock.Anything, "test-user", "ws-1", "ses-two").Return(nil).Once()

	rec := doJSON(t, router, http.MethodPut, "/api/v1/workspaces/ws-1/sessions/ses-two/seen")
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	ws.AssertExpectations(t)
}

// Pins the /archived route's suggestions-bearing 404s: the
// middleware's alias-miss 404 (this test) and the service's
// unindexed-session 404 (TestArchivedRoute_Unindexed404CarriesSuggestions
// beside it — #1773: the r3 companion comment wrongly claimed this
// half was already pinned). The archived READ gate itself is the
// typed 409 session_archived with no suggestions, as documented.
func TestArchivedRoute_AliasMissCarriesSuggestions(t *testing.T) {
	router, _, db := newRouterFixtureWithDB(t)

	db.On("FindSessionsByAlias", mock.Anything, "ws-1", "sunny-wolf").Return(nil, nil).Once()
	db.On("ListSessionIndex", mock.Anything, "ws-1").Return([]types.SessionListItem{
		{ID: refLiveID, ShortID: refShortID, Title: "Sunny Wolf — #1729 lane"},
	}, nil).Once()
	db.On("ListWorkspaceIDsByOwner", mock.Anything, mock.Anything).Return(nil, nil).Maybe()

	body := `{"archived":true}`
	req := httptest.NewRequest(http.MethodPut, "/api/v1/workspaces/ws-1/sessions/sunny-wolf/archived", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer test")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), `"suggestions"`, "the archived route's alias-miss 404 carries the payload")
}

// TestArchivedRoute_Unindexed404CarriesSuggestions is #1745's missing
// pin (#1773): an id-form ref that passes through the middleware and
// hits SetSessionArchived's update-only NotFound answers the
// structured 404 WITH suggestions — never the bare respondWithError
// body. Post-retirement the only id form that passes through is a
// phrase the index does not know.
func TestArchivedRoute_Unindexed404CarriesSuggestions(t *testing.T) {
	router, ws, db := newRouterFixtureWithDB(t)

	// A phrase that misses the index: the middleware passes it through
	// byte-identical and the service's update-only NotFound is the verdict.
	ghost := "amber-falcon-glided"
	db.On("FindSessionByShortID", mock.Anything, "ws-1", ghost).Return("", nil).Once()
	ws.On("SetSessionArchived", mock.Anything, "test-user", "ws-1", ghost, true).
		Return(apierrors.NewNotFoundError("session", ghost, nil)).Once()
	// SuggestionsFor ranks the workspace's live rows: a one-edit
	// neighbor phrase must be offered.
	db.On("ListSessionIndex", mock.Anything, "ws-1").Return([]types.SessionListItem{
		{ID: "amber-falcon-glides", InternalID: "ses_gho00000000000000000B", ShortID: "amber-falcon-glides", Title: "Ghost Neighbor"},
	}, nil).Once()
	db.On("ListWorkspaceIDsByOwner", mock.Anything, mock.Anything).Return(nil, nil).Maybe()

	body := `{"archived":true}`
	req := httptest.NewRequest(http.MethodPut, "/api/v1/workspaces/ws-1/sessions/"+ghost+"/archived", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer test")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), `"suggestions"`, "the unindexed-session 404 must carry the did-you-mean payload")
	// The payload's re-copy affordance is the PHRASE; the CANDIDATE's
	// harness id never leaks into the payload.
	assert.Contains(t, rec.Body.String(), "amber-falcon-glides", "the neighbor's PHRASE is the re-copy affordance")
	assert.NotContains(t, rec.Body.String(), "ses_gho00000000000000000B",
		"the candidate's harness id must not leak — the phrase is the only copyable id")
	ws.AssertExpectations(t)
}

// #1816 resolved-ref bridge, phrase-only: a RESOLVED ref (a phrase or
// alias REWRITE) tells the caller which session it mapped to via
// X-Session-Ref-Resolved — carrying the session's PHRASE, never the
// harness id (full session ids are retired from every surface). The
// route param is still rewritten to the internal harness key, so the
// service sees the canonical id.
func TestSessionRef_ResolvedRefCarriesPhraseHeader(t *testing.T) {
	router, ws, db := newRouterFixtureWithDB(t)

	t.Run("phrase", func(t *testing.T) {
		db.On("FindSessionByShortID", mock.Anything, "ws-1", refShortUp).Return(refLiveID, nil).Once()
		ws.On("MarkSessionSeen", mock.Anything, "test-user", "ws-1", refLiveID).Return(nil).Once()

		rec := doJSON(t, router, http.MethodPut, "/api/v1/workspaces/ws-1/sessions/"+refShortUp+"/seen")
		require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
		assert.Equal(t, refShortID, rec.Header().Get("X-Session-Ref-Resolved"),
			"a phrase-addressed rewrite surfaces the (normalized) phrase")
		assert.Empty(t, rec.Header().Get("Deprecation"))
		assert.Empty(t, rec.Header().Get("Sunset"))
		for _, vals := range rec.Header() {
			for _, v := range vals {
				assert.NotContains(t, v, refLiveID, "no response header carries the harness id")
			}
		}
	})

	t.Run("alias", func(t *testing.T) {
		db.On("FindSessionsByAlias", mock.Anything, "ws-1", "resolve-me").Return([]types.SessionListItem{
			{ID: refLiveID, ShortID: refShortID, Title: "resolve-me"},
		}, nil).Once()
		ws.On("MarkSessionSeen", mock.Anything, "test-user", "ws-1", refLiveID).Return(nil).Once()

		rec := doJSON(t, router, http.MethodPut, "/api/v1/workspaces/ws-1/sessions/resolve-me/seen")
		require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
		assert.Equal(t, refShortID, rec.Header().Get("X-Session-Ref-Resolved"),
			"an alias-addressed rewrite surfaces the session's phrase")
	})
	ws.AssertExpectations(t)
}

// #1816: a phrase that misses the index passes through byte-identical
// and sets no header — the bridge only reports a RESOLUTION.
func TestSessionRef_UnresolvedPassthroughCarriesNoHeader(t *testing.T) {
	router, ws, db := newRouterFixtureWithDB(t)

	db.On("FindSessionByShortID", mock.Anything, "ws-1", "quiet-river-bends").Return("", nil).Once()
	ws.On("MarkSessionSeen", mock.Anything, "test-user", "ws-1", "quiet-river-bends").Return(nil).Once()

	rec := doJSON(t, router, http.MethodPut, "/api/v1/workspaces/ws-1/sessions/quiet-river-bends/seen")
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	assert.Empty(t, rec.Header().Get("X-Session-Ref-Resolved"),
		"an unresolved passthrough resolves nothing; no header")
}
