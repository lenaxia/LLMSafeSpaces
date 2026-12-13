// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// mcp_board_list_projects_test.go — #2309's agent-seam pins (design 0078
// §2, story tsk-gilded-yacht-hauls): the NEW board_list_projects tool —
// the agent seam's project listing with the closed scope enum
// (workspace|user, default workspace).
//
// Red-first per Rule 0: written BEFORE the catalog entry/dispatch case
// land — the catalog pin refuses (the tool is absent from the family),
// the dispatch pin finds no wire call, then green after.
//
// Coverage map (charter pins → tests):
//   - catalog + closed-enum schema + no required args + the house-voice
//     description (the leak guarantee named): TestBoardListProjects_CatalogShape
//   - the wire discipline — GET /internal/v1/automation/board/projects
//     with the scope on the query (default workspace when absent, user
//     when set), workspaceID + the resolved sessionId riding (the
//     BoardManagerListTasks wire shape), verbatim passthrough:
//     TestBoardListProjects_DispatchWireDiscipline
//   - the strict-mode stamp-set mirror admits the new name (the
//     boardStampSetTools lockstep):
//     TestBoardListProjects_StrictStampSetAdmits

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// boardListProjectsAPIFixture is the fake platform automation seam for
// the listing route: records every hit (method, path, query) and answers
// one canned projects body.
type boardListProjectsAPIFixture struct {
	mu   sync.Mutex
	hits []boardSubsAPIHit
	srv  *httptest.Server
}

func newBoardListProjectsAPIFixture(t *testing.T) *boardListProjectsAPIFixture {
	t.Helper()
	f := &boardListProjectsAPIFixture{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		f.mu.Lock()
		f.hits = append(f.hits, boardSubsAPIHit{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Body: string(buf)})
		f.mu.Unlock()
		if r.Method == http.MethodGet && r.URL.Path == "/internal/v1/automation/board/projects" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"scope":"` + r.URL.Query().Get("scope") + `","count":1,"projects":[{"id":"uuid-1","short_id":"prj-amber-falcon-glides","name":"alpha","target_workspace_name":"ws-alpha","target_workspace_orphaned":false}]}`))
			return
		}
		t.Errorf("unexpected platform request: %s %s", r.Method, r.URL.String())
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *boardListProjectsAPIFixture) hitsOf(method, path string) []boardSubsAPIHit {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []boardSubsAPIHit
	for _, h := range f.hits {
		if h.Method == method && h.Path == path {
			out = append(out, h)
		}
	}
	return out
}

// TestBoardListProjects_CatalogShape: the manager family carries the new
// read — read-only annotations, the closed scope enum with the default
// named, NO required args, and the description stating the two arms, the
// orphan visibility, the provenance columns, and the no-cross-user-leak
// guarantee (the declaration discipline).
func TestBoardListProjects_CatalogShape(t *testing.T) {
	t.Parallel()

	byName := map[string]mcpTool{}
	for _, tl := range boardManagerTools() {
		byName[tl.Name] = tl
	}
	tl, ok := byName["board_list_projects"]
	require.True(t, ok, "board_list_projects in the manager tool family")

	require.NotNil(t, tl.Annotations)
	assert.True(t, *tl.Annotations.ReadOnlyHint, "a listing is a read")
	assert.False(t, *tl.Annotations.DestructiveHint)

	// The declaration discipline: both arms, the orphan visibility, the
	// provenance columns, and the leak guarantee — with the mechanism
	// stated PER ARM (r0 review, docs-truth): the user arm is
	// user_id-filtered at the query; the default workspace arm closes
	// via the pod-resolved binding.
	for _, want := range []string{
		"scope=workspace",
		"scope=user",
		"ORPHANED",
		"target_workspace_name",
		"target_workspace_orphaned",
		"never leaks another user's projects",
		"user arm is user_id-filtered at the query",
		"pod-resolved binding closes it",
	} {
		assert.Contains(t, tl.Description, want, "description must state: %s", want)
	}

	// Schema: the closed enum, the default named, NO required args.
	schema, ok := tl.InputSchema.(map[string]any)
	require.True(t, ok, "schema must be a map")
	scope, ok := schema["properties"].(map[string]any)["scope"].(map[string]any)
	require.True(t, ok, "scope property must exist")
	assert.Equal(t, "string", scope["type"])
	enum, ok := scope["enum"].([]string)
	require.True(t, ok, "scope enum must be a []string, got %T", scope["enum"])
	assert.Equal(t, []string{"workspace", "user"}, enum, "the closed scope enum (design 0078 §2)")
	assert.Contains(t, scope["description"], "default workspace")
	_, hasRequired := schema["required"]
	assert.False(t, hasRequired, "no required args — the default arm serves bare")
}

// TestBoardListProjects_DispatchWireDiscipline: the real mcpHandler
// dispatches board_list_projects to the platform's GET projects route —
// the scope rides the query (default workspace when the arg is absent;
// user when set), workspaceID + the resolved sessionId ride with it, and
// the platform body passes through verbatim.
func TestBoardListProjects_DispatchWireDiscipline(t *testing.T) {
	resetCallerSessionCache()
	t.Cleanup(resetCallerSessionCache)
	f := newFakeAgent()
	caller := f.newSession("pi-shaped project lister")
	withAgentServer(t, f.handler(t))
	api := newBoardListProjectsAPIFixture(t)
	setupBoardSubscriptionEnv(t, api.srv)

	// The DEFAULT arm: no scope arg → scope=workspace on the query.
	result := callMCPEnvelopeWithHeader(t, mcpTestPassword, "board_list_projects", map[string]any{}, caller)
	isErr, _ := result["isError"].(bool)
	require.False(t, isErr, "default arm dispatches: %v", result)
	hits := api.hitsOf(http.MethodGet, "/internal/v1/automation/board/projects")
	require.Len(t, hits, 1, "exactly one wire call")
	q := requireQuery(t, hits[0].Query)
	assert.Equal(t, "workspace", q.Get("scope"), "the default arm rides scope=workspace")
	assert.Equal(t, "ws-1", q.Get("workspaceID"), "the pod's resolved workspace rides (the BoardManagerListTasks wire shape)")
	assert.Equal(t, caller, q.Get("sessionId"), "the RESOLVED caller rides as audit attribution")

	// The opt-in arm: scope=user rides verbatim.
	result = callMCPEnvelopeWithHeader(t, mcpTestPassword, "board_list_projects", map[string]any{"scope": "user"}, caller)
	isErr, _ = result["isError"].(bool)
	require.False(t, isErr, "user arm dispatches: %v", result)
	hits = api.hitsOf(http.MethodGet, "/internal/v1/automation/board/projects")
	require.Len(t, hits, 2)
	q = requireQuery(t, hits[1].Query)
	assert.Equal(t, "user", q.Get("scope"))

	// Verbatim passthrough: the platform's body IS the tool result.
	blocks := envelopeTextBlocks(t, result)
	require.NotEmpty(t, blocks)
	var body map[string]any
	require.NoError(t, json.Unmarshal([]byte(blocks[0]), &body))
	assert.Equal(t, "prj-amber-falcon-glides", body["projects"].([]any)[0].(map[string]any)["short_id"])
	assert.Contains(t, blocks[0], "target_workspace_orphaned", "the provenance columns pass through to the agent")
}

// TestBoardListProjects_StrictStampSetAdmits: the strict-mode stamp-set
// mirror admits the new manager read (the plugin stamps board manager
// reads' sessions like board_list; a drift here would teach-reject the
// platform's own stamp in strict mode).
func TestBoardListProjects_StrictStampSetAdmits(t *testing.T) {
	assert.True(t, boardStampSetTools["board_list_projects"],
		"board_list_projects joins the stamp set (board_list family)")
}

// requireQuery decodes a recorded RawQuery.
func requireQuery(t *testing.T, raw string) url.Values {
	t.Helper()
	vals, err := url.ParseQuery(raw)
	require.NoError(t, err, "raw query: %s", raw)
	return vals
}
