// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/configplane"
	"github.com/lenaxia/llmsafespaces/pkg/settings"
)

// Story CF1 criterion 2: every config writer triggers exactly one
// notify. These pins drive configPlaneMiddleware with each listed
// route, pin the scope each one notifies, and pin that the list is
// both registered on the real router and complete.

type recordingNotifier struct {
	mu    sync.Mutex
	calls []configplane.Scope
}

func (r *recordingNotifier) Changed(_ context.Context, s configplane.Scope) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, s)
}

func (r *recordingNotifier) got() []configplane.Scope {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]configplane.Scope(nil), r.calls...)
}

// Concrete values substituted for each path parameter.
var pinParams = map[string]string{
	"id":          "p-id",
	"serverId":    "srv-1",
	"workspaceId": "ws-x",
	"targetType":  "user",
	"targetId":    "u-9",
	"credID":      "cred-1",
	"roleId":      "role-1",
	"name":        "API_TOKEN",
	"key":         "", // per route (settings / policy keys)
}

var paramRe = regexp.MustCompile(`:([A-Za-z]+)`)

func concretePath(pattern, key string) string {
	return paramRe.ReplaceAllStringFunc(pattern, func(m string) string {
		if m[1:] == "key" {
			return key
		}
		return pinParams[m[1:]]
	})
}

// expectedWriterScopes is the independent statement of what each writer
// must notify (written out, not derived from configWriterRoutes). The
// caller is "caller-1"; the path :id is "p-id" (an org id on /orgs, a
// workspace id on /workspaces), :workspaceId is "ws-x".
var expectedWriterScopes = map[string]configplane.Scope{
	"POST /api/v1/admin/mcp-servers":                                                 configplane.All(),
	"PUT /api/v1/admin/mcp-servers/:id":                                              configplane.All(),
	"DELETE /api/v1/admin/mcp-servers/:id":                                           configplane.All(),
	"POST /api/v1/admin/mcp-servers/:id/bindings":                                    configplane.All(),
	"DELETE /api/v1/admin/mcp-servers/:id/bindings/:workspaceId":                     configplane.Workspace("ws-x"),
	"POST /api/v1/admin/mcp-servers/:id/auto-apply":                                  configplane.All(),
	"DELETE /api/v1/admin/mcp-servers/:id/auto-apply/:targetType/:targetId":          configplane.All(),
	"DELETE /api/v1/admin/mcp-servers/:id/auto-apply/:targetType":                    configplane.All(),
	"POST /api/v1/orgs/:id/mcp-servers":                                              configplane.Org("p-id"),
	"PUT /api/v1/orgs/:id/mcp-servers/:serverId":                                     configplane.Org("p-id"),
	"DELETE /api/v1/orgs/:id/mcp-servers/:serverId":                                  configplane.Org("p-id"),
	"POST /api/v1/orgs/:id/mcp-servers/:serverId/bindings":                           configplane.Org("p-id"),
	"DELETE /api/v1/orgs/:id/mcp-servers/:serverId/bindings/:workspaceId":            configplane.Workspace("ws-x"),
	"POST /api/v1/orgs/:id/mcp-servers/:serverId/auto-apply":                         configplane.Org("p-id"),
	"POST /api/v1/me/mcp-servers":                                                    configplane.User("caller-1"),
	"PUT /api/v1/me/mcp-servers/:id":                                                 configplane.User("caller-1"),
	"DELETE /api/v1/me/mcp-servers/:id":                                              configplane.User("caller-1"),
	"POST /api/v1/me/mcp-servers/:id/bindings":                                       configplane.User("caller-1"),
	"DELETE /api/v1/me/mcp-servers/:id/bindings/:workspaceId":                        configplane.Workspace("ws-x"),
	"POST /api/v1/me/mcp-servers/:id/auto-apply":                                     configplane.User("caller-1"),
	"POST /api/v1/admin/provider-credentials":                                        configplane.All(),
	"PUT /api/v1/admin/provider-credentials/:id":                                     configplane.All(),
	"DELETE /api/v1/admin/provider-credentials/:id":                                  configplane.All(),
	"POST /api/v1/admin/provider-credentials/:id/auto-apply":                         configplane.All(),
	"DELETE /api/v1/admin/provider-credentials/:id/auto-apply/:targetType/:targetId": configplane.All(),
	"POST /api/v1/orgs/:id/credentials":                                              configplane.Org("p-id"),
	"PUT /api/v1/orgs/:id/credentials/:credID":                                       configplane.Org("p-id"),
	"DELETE /api/v1/orgs/:id/credentials/:credID":                                    configplane.Org("p-id"),
	"POST /api/v1/orgs/:id/credentials/:credID/auto-apply":                           configplane.Org("p-id"),
	"DELETE /api/v1/orgs/:id/credentials/:credID/auto-apply":                         configplane.Org("p-id"),
	"POST /api/v1/provider-credentials":                                              configplane.User("caller-1"),
	"DELETE /api/v1/provider-credentials/:id":                                        configplane.User("caller-1"),
	"POST /api/v1/provider-credentials/:id/bind/:workspaceId":                        configplane.Workspace("ws-x"),
	"DELETE /api/v1/provider-credentials/:id/bind/:workspaceId":                      configplane.Workspace("ws-x"),
	"POST /api/v1/secrets":                                                           configplane.User("caller-1"),
	"PUT /api/v1/secrets/:id":                                                        configplane.User("caller-1"),
	"DELETE /api/v1/secrets/:id":                                                     configplane.User("caller-1"),
	"PUT /api/v1/workspaces/:id/bindings":                                            configplane.Workspace("p-id"),
	"PUT /api/v1/workspaces/:id/env":                                                 configplane.Workspace("p-id"),
	"DELETE /api/v1/workspaces/:id/env/:name":                                        configplane.Workspace("p-id"),
	"PUT /api/v1/admin/settings/:key":                                                configplane.All(),
	"PUT /api/v1/admin/prompt":                                                       configplane.All(),
	"PUT /api/v1/orgs/:id/prompt":                                                    configplane.Org("p-id"),
	"PUT /api/v1/workspaces/:id/prompt":                                              configplane.Workspace("p-id"),
	"PUT /api/v1/orgs/:id/policies/:key":                                             configplane.Org("p-id"),
	"DELETE /api/v1/orgs/:id/policies/:key":                                          configplane.Org("p-id"),
	"POST /api/v1/admin/agent-roles":                                                 configplane.All(),
	"PUT /api/v1/admin/agent-roles/:id":                                              configplane.All(),
	"DELETE /api/v1/admin/agent-roles/:id":                                           configplane.All(),
	"POST /api/v1/orgs/:id/agent-roles":                                              configplane.Org("p-id"),
	"PUT /api/v1/orgs/:id/agent-roles/:roleId":                                       configplane.Org("p-id"),
	"DELETE /api/v1/orgs/:id/agent-roles/:roleId":                                    configplane.Org("p-id"),
	"PUT /api/v1/workspaces/:id/agent-role":                                          configplane.Workspace("p-id"),
	"DELETE /api/v1/workspaces/:id/agent-role":                                       configplane.Workspace("p-id"),
}

// keyFor returns the :key value that makes the route a config write.
func keyFor(path string) string {
	switch {
	case strings.Contains(path, "/settings/"):
		return settings.KeyWorkspaceAllowedExternalDirs.Name()
	case strings.Contains(path, "/policies/"):
		return "sys_prompt_org"
	}
	return ""
}

// pinEngine mounts the middleware and a stub handler (status, optional
// narrowed scope) at one route, behind an "auth" middleware that sets
// the caller like the real AuthMiddleware does.
func pinEngine(n configplane.Notifier, method, path string, status int, narrow *configplane.Scope) *gin.Engine {
	gin.SetMode(gin.TestMode)
	e := gin.New()
	e.Use(configPlaneMiddleware(n))
	g := e.Group("", func(c *gin.Context) { c.Set("userID", "caller-1"); c.Next() })
	g.Handle(method, path, func(c *gin.Context) {
		if narrow != nil {
			c.Set(configplane.GinScopeKey, *narrow)
		}
		if status == http.StatusNoContent {
			c.Status(status)
			return
		}
		c.JSON(status, gin.H{})
	})
	// A non-writer sibling on the same path.
	if method != http.MethodGet {
		g.GET(path, func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{}) })
	}
	return e
}

func serve(e *gin.Engine, method, path string) int {
	w := httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest(method, path, nil))
	return w.Code
}

// The table and the independent expectation list name the same routes.
func TestConfigWriterRoutes_TableMatchesExpectations(t *testing.T) {
	var table, want []string
	for _, r := range configWriterRoutes {
		table = append(table, r.Method+" "+r.Path)
	}
	for k := range expectedWriterScopes {
		want = append(want, k)
	}
	sort.Strings(table)
	sort.Strings(want)
	assert.Equal(t, want, table)
	assert.Len(t, configWriterIndex, len(configWriterRoutes), "no duplicate routes in the table")
}

// TestConfigWriterRoutes_ExactlyOneNotify is the table-driven pin: every
// writer notifies EXACTLY once with its scope on every 2xx, never on a
// failure, and a read on the same path never notifies.
func TestConfigWriterRoutes_ExactlyOneNotify(t *testing.T) {
	for _, r := range configWriterRoutes {
		r := r
		id := r.Method + " " + r.Path
		t.Run(id, func(t *testing.T) {
			path := concretePath(r.Path, keyFor(r.Path))
			for _, ok := range []int{http.StatusOK, http.StatusCreated, http.StatusNoContent} {
				n := &recordingNotifier{}
				e := pinEngine(n, r.Method, r.Path, ok, nil)
				require.Equal(t, ok, serve(e, r.Method, path))
				got := n.got()
				require.Len(t, got, 1, "%s → %d must notify exactly once", id, ok)
				assert.Equal(t, expectedWriterScopes[id], got[0])
			}
			for _, fail := range []int{http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound, http.StatusConflict, http.StatusInternalServerError} {
				n := &recordingNotifier{}
				e := pinEngine(n, r.Method, r.Path, fail, nil)
				require.Equal(t, fail, serve(e, r.Method, path))
				assert.Empty(t, n.got(), "%s → %d must not notify", id, fail)
			}
			if r.Method != http.MethodGet {
				n := &recordingNotifier{}
				e := pinEngine(n, r.Method, r.Path, http.StatusOK, nil)
				require.Equal(t, http.StatusOK, serve(e, http.MethodGet, path))
				assert.Empty(t, n.got(), "GET %s is a read", r.Path)
			}
		})
	}
}

// A handler-narrowed scope (MCP Bind: the workspace is in the body; a
// secret revoke: the affected set) replaces the route default; an
// invalid narrowed scope (an empty affected set) falls back to it.
func TestConfigWriterRoutes_NarrowedScope(t *testing.T) {
	n := &recordingNotifier{}
	narrow := configplane.Workspace("ws-body")
	e := pinEngine(n, http.MethodPost, "/api/v1/admin/mcp-servers/:id/bindings", http.StatusOK, &narrow)
	serve(e, http.MethodPost, "/api/v1/admin/mcp-servers/srv/bindings")
	assert.Equal(t, []configplane.Scope{narrow}, n.got())

	n = &recordingNotifier{}
	set := configplane.Workspaces("ws-1", "ws-2")
	e = pinEngine(n, http.MethodDelete, "/api/v1/secrets/:id", http.StatusNoContent, &set)
	serve(e, http.MethodDelete, "/api/v1/secrets/s1")
	assert.Equal(t, []configplane.Scope{set}, n.got())

	n = &recordingNotifier{}
	empty := configplane.Workspaces()
	e = pinEngine(n, http.MethodDelete, "/api/v1/secrets/:id", http.StatusNoContent, &empty)
	serve(e, http.MethodDelete, "/api/v1/secrets/s1")
	assert.Equal(t, []configplane.Scope{configplane.User("caller-1")}, n.got())
}

// Only manifest-relevant setting and policy keys notify.
func TestConfigWriterRoutes_IrrelevantKeysDoNotNotify(t *testing.T) {
	n := &recordingNotifier{}
	e := pinEngine(n, http.MethodPut, "/api/v1/admin/settings/:key", http.StatusOK, nil)
	serve(e, http.MethodPut, "/api/v1/admin/settings/"+settings.KeyWorkspaceAllowedExternalDirs.Name())
	serve(e, http.MethodPut, "/api/v1/admin/settings/workspace.defaultMaxActiveSessions")
	assert.Equal(t, []configplane.Scope{configplane.All()}, n.got())

	n = &recordingNotifier{}
	e = pinEngine(n, http.MethodPut, "/api/v1/orgs/:id/policies/:key", http.StatusOK, nil)
	for _, k := range []string{"sys_prompt_org", "allow_user_prompt", "allowed_models", "allowed_providers", "max_workspaces_per_member"} {
		serve(e, http.MethodPut, "/api/v1/orgs/o1/policies/"+k)
	}
	assert.Len(t, n.got(), 4)
}

func TestConfigPlaneMiddleware_NilNotifierIsInert(t *testing.T) {
	e := pinEngine(nil, http.MethodPost, "/api/v1/admin/mcp-servers", http.StatusCreated, nil)
	assert.Equal(t, http.StatusCreated, serve(e, http.MethodPost, "/api/v1/admin/mcp-servers"))
}

// configWriterExclusions are mutating routes under the config surfaces
// that write nothing a workspace's manifest reads.
var configWriterExclusions = map[string]string{
	"POST /api/v1/secrets/:id/reveal":                        "a read with password reconfirmation",
	"POST /api/v1/me/prompts":                                "saved prompt snippets (#1499), not the admin prompt",
	"PUT /api/v1/me/prompts/:id":                             "saved prompt snippets (#1499), not the admin prompt",
	"DELETE /api/v1/me/prompts/:id":                          "saved prompt snippets (#1499), not the admin prompt",
	"POST /api/v1/workspaces/:id/sessions/:sessionId/prompt": "sends a message to a session",
	"PUT /api/v1/users/me/settings/:key":                     "user settings feed no manifest source",
	"POST /api/v1/workspaces/:id/reload-secrets":             "an explicit pod resync, not a config write",
}

var configSurfaceRe = regexp.MustCompile(`mcp-servers|credentials|/secrets|prompt|agent-role|/settings/|/bindings|/env|auto-apply|/policies/`)

// TestConfigWriterRoutes_RegisteredAndComplete pins the table against the
// production router (the contract fixture wires every optional handler):
// every listed writer is registered (a renamed route cannot silently
// lose its notify), and every mutating route on a config surface is
// either listed or excluded with a reason (a new writer cannot ship
// without one).
func TestConfigWriterRoutes_RegisteredAndComplete(t *testing.T) {
	router := newContractFixture(t)
	registered := map[string]bool{}
	for _, ri := range router.Routes() {
		registered[ri.Method+" "+ri.Path] = true
	}
	for _, r := range configWriterRoutes {
		assert.True(t, registered[r.Method+" "+r.Path], "config writer %s %s is not registered on the router", r.Method, r.Path)
	}
	for id := range registered {
		method := strings.SplitN(id, " ", 2)[0]
		if method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions {
			continue
		}
		if !configSurfaceRe.MatchString(id) {
			continue
		}
		_, listed := configWriterIndex[id]
		_, excluded := configWriterExclusions[id]
		assert.True(t, listed || excluded, "mutating config-surface route %s is neither a config writer nor excluded", id)
	}
	for id := range configWriterExclusions {
		assert.True(t, registered[id], "exclusion %s is not a registered route (stale entry)", id)
	}
}

// The production router installs the middleware engine-wide when a
// notifier is wired: a route registered on the NewRouter engine whose
// key is a config writer notifies once on success.
func TestNewRouter_InstallsConfigPlaneMiddleware(t *testing.T) {
	const pinPath = "/__pin/configplane-install"
	configWriterIndex[http.MethodPost+" "+pinPath] = configWriterRoute{
		Method: http.MethodPost, Path: pinPath, Kind: configplane.KindMCP, Scope: scopeAll,
	}
	t.Cleanup(func() { delete(configWriterIndex, http.MethodPost+" "+pinPath) })

	for _, wired := range []bool{true, false} {
		n := &recordingNotifier{}
		router := newContractFixtureWith(t, func(cfg *RouterConfig) {
			if wired {
				cfg.ConfigPlane = n
			}
		})
		router.POST(pinPath, func(c *gin.Context) { c.Status(http.StatusNoContent) })
		require.Equal(t, http.StatusNoContent, serve(router, http.MethodPost, pinPath))
		if wired {
			assert.Equal(t, []configplane.Scope{configplane.All()}, n.got())
		} else {
			assert.Empty(t, n.got())
		}
	}
}
