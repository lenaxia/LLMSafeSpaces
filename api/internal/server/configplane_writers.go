// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/lenaxia/llmsafespaces/pkg/configplane"
	"github.com/lenaxia/llmsafespaces/pkg/settings"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// The config plane's ONE notify path (story CF1, design 02 §1.1 row 5):
// every route that writes a workspace's desired configuration — MCP
// CRUD / bind / unbind / auto-apply, credentials, the settings that
// feed the manifest, admin prompts and agent roles — is listed in
// configWriterRoutes, and configPlaneMiddleware calls
// configplane.Notifier.Changed EXACTLY ONCE after such a request
// succeeds (2xx), with the scope of workspaces the write can affect.
//
// Handlers do not notify themselves any more (pre-CF1 only Bind and
// the secrets bindings did, B-G6). A handler that knows a narrower
// scope than its route (MCP Bind: the workspace is in the body) stores
// it under configplane.GinScopeKey; the middleware prefers it.
//
// The notify is a latency hint. Correctness is the reconcile loop's
// (secretsreconcile today, CF2's converge loop next): a failed or lost
// notify delays convergence, it never prevents it.

// configWriterRoute is one config-writing route: the method plus gin's
// FullPath pattern, and how to derive its scope from the request. ok =
// false means the request wrote nothing the manifest reads (a settings
// key the config plane does not consume).
type configWriterRoute struct {
	Method string
	Path   string
	Kind   configplane.Kind
	Scope  func(c *gin.Context) (configplane.Scope, bool)
}

func scopeAll(*gin.Context) (configplane.Scope, bool) { return configplane.All(), true }

func scopeParamWorkspace(param string) func(*gin.Context) (configplane.Scope, bool) {
	return func(c *gin.Context) (configplane.Scope, bool) {
		id := c.Param(param)
		return configplane.Workspace(id), id != ""
	}
}

func scopeParamOrg(param string) func(*gin.Context) (configplane.Scope, bool) {
	return func(c *gin.Context) (configplane.Scope, bool) {
		id := c.Param(param)
		return configplane.Org(id), id != ""
	}
}

func scopeCaller(c *gin.Context) (configplane.Scope, bool) {
	id := c.GetString("userID")
	return configplane.User(id), id != ""
}

// configPlaneSettingKeys are the instance settings a manifest source
// reads (api/internal/services/configplanesvc AllowDirSource). Writing
// any other key changes no workspace's desired configuration.
var configPlaneSettingKeys = map[string]bool{
	settings.KeyWorkspaceAllowedExternalDirs.Name(): true,
}

func scopeAdminSetting(c *gin.Context) (configplane.Scope, bool) {
	return configplane.All(), configPlaneSettingKeys[c.Param("key")]
}

// configPlanePolicyKeys are the org policies a manifest source (or the
// batch the manifest describes) reads: the org prompt layer and its
// user-prompt toggle (the effective prompt), and the provider/model
// allowlists applied to the delivered credentials.
var configPlanePolicyKeys = map[string]bool{
	string(types.PolicySysPromptOrg):     true,
	string(types.PolicyAllowUserPrompt):  true,
	string(types.PolicyAllowedModels):    true,
	string(types.PolicyAllowedProviders): true,
}

func scopeOrgPolicy(c *gin.Context) (configplane.Scope, bool) {
	id := c.Param("id")
	return configplane.Org(id), id != "" && configPlanePolicyKeys[c.Param("key")]
}

// configWriterRoutes is the table the middleware dispatches on and the
// pin (configplane_writers_test.go) walks: every listed route triggers
// exactly one Changed on success and none on failure, and every listed
// route is registered on the real router.
var configWriterRoutes = []configWriterRoute{
	// MCP servers — platform (admin) scope.
	{http.MethodPost, "/api/v1/admin/mcp-servers", configplane.KindMCP, scopeAll},
	{http.MethodPut, "/api/v1/admin/mcp-servers/:id", configplane.KindMCP, scopeAll},
	{http.MethodDelete, "/api/v1/admin/mcp-servers/:id", configplane.KindMCP, scopeAll},
	{http.MethodPost, "/api/v1/admin/mcp-servers/:id/bindings", configplane.KindMCP, scopeAll},
	{http.MethodDelete, "/api/v1/admin/mcp-servers/:id/bindings/:workspaceId", configplane.KindMCP, scopeParamWorkspace("workspaceId")},
	{http.MethodPost, "/api/v1/admin/mcp-servers/:id/auto-apply", configplane.KindMCP, scopeAll},
	{http.MethodDelete, "/api/v1/admin/mcp-servers/:id/auto-apply/:targetType/:targetId", configplane.KindMCP, scopeAll},
	{http.MethodDelete, "/api/v1/admin/mcp-servers/:id/auto-apply/:targetType", configplane.KindMCP, scopeAll},
	// MCP servers — org scope.
	{http.MethodPost, "/api/v1/orgs/:id/mcp-servers", configplane.KindMCP, scopeParamOrg("id")},
	{http.MethodPut, "/api/v1/orgs/:id/mcp-servers/:serverId", configplane.KindMCP, scopeParamOrg("id")},
	{http.MethodDelete, "/api/v1/orgs/:id/mcp-servers/:serverId", configplane.KindMCP, scopeParamOrg("id")},
	{http.MethodPost, "/api/v1/orgs/:id/mcp-servers/:serverId/bindings", configplane.KindMCP, scopeParamOrg("id")},
	{http.MethodDelete, "/api/v1/orgs/:id/mcp-servers/:serverId/bindings/:workspaceId", configplane.KindMCP, scopeParamWorkspace("workspaceId")},
	{http.MethodPost, "/api/v1/orgs/:id/mcp-servers/:serverId/auto-apply", configplane.KindMCP, scopeParamOrg("id")},
	// MCP servers — personal scope.
	{http.MethodPost, "/api/v1/me/mcp-servers", configplane.KindMCP, scopeCaller},
	{http.MethodPut, "/api/v1/me/mcp-servers/:id", configplane.KindMCP, scopeCaller},
	{http.MethodDelete, "/api/v1/me/mcp-servers/:id", configplane.KindMCP, scopeCaller},
	{http.MethodPost, "/api/v1/me/mcp-servers/:id/bindings", configplane.KindMCP, scopeCaller},
	{http.MethodDelete, "/api/v1/me/mcp-servers/:id/bindings/:workspaceId", configplane.KindMCP, scopeParamWorkspace("workspaceId")},
	{http.MethodPost, "/api/v1/me/mcp-servers/:id/auto-apply", configplane.KindMCP, scopeCaller},

	// Credentials — platform provider credentials.
	{http.MethodPost, "/api/v1/admin/provider-credentials", configplane.KindCredential, scopeAll},
	{http.MethodPut, "/api/v1/admin/provider-credentials/:id", configplane.KindCredential, scopeAll},
	{http.MethodDelete, "/api/v1/admin/provider-credentials/:id", configplane.KindCredential, scopeAll},
	{http.MethodPost, "/api/v1/admin/provider-credentials/:id/auto-apply", configplane.KindCredential, scopeAll},
	{http.MethodDelete, "/api/v1/admin/provider-credentials/:id/auto-apply/:targetType/:targetId", configplane.KindCredential, scopeAll},
	// Credentials — org provider credentials.
	{http.MethodPost, "/api/v1/orgs/:id/credentials", configplane.KindCredential, scopeParamOrg("id")},
	{http.MethodPut, "/api/v1/orgs/:id/credentials/:credID", configplane.KindCredential, scopeParamOrg("id")},
	{http.MethodDelete, "/api/v1/orgs/:id/credentials/:credID", configplane.KindCredential, scopeParamOrg("id")},
	{http.MethodPost, "/api/v1/orgs/:id/credentials/:credID/auto-apply", configplane.KindCredential, scopeParamOrg("id")},
	{http.MethodDelete, "/api/v1/orgs/:id/credentials/:credID/auto-apply", configplane.KindCredential, scopeParamOrg("id")},
	// Credentials — personal provider credentials and their bindings.
	{http.MethodPost, "/api/v1/provider-credentials", configplane.KindCredential, scopeCaller},
	{http.MethodDelete, "/api/v1/provider-credentials/:id", configplane.KindCredential, scopeCaller},
	{http.MethodPost, "/api/v1/provider-credentials/:id/bind/:workspaceId", configplane.KindCredential, scopeParamWorkspace("workspaceId")},
	{http.MethodDelete, "/api/v1/provider-credentials/:id/bind/:workspaceId", configplane.KindCredential, scopeParamWorkspace("workspaceId")},
	// Credentials — user secrets, workspace secret bindings and env vars.
	{http.MethodPost, "/api/v1/secrets", configplane.KindCredential, scopeCaller},
	{http.MethodPut, "/api/v1/secrets/:id", configplane.KindCredential, scopeCaller},
	{http.MethodDelete, "/api/v1/secrets/:id", configplane.KindCredential, scopeCaller},
	{http.MethodPut, "/api/v1/workspaces/:id/bindings", configplane.KindCredential, scopeParamWorkspace("id")},
	{http.MethodPut, "/api/v1/workspaces/:id/env", configplane.KindCredential, scopeParamWorkspace("id")},
	{http.MethodDelete, "/api/v1/workspaces/:id/env/:name", configplane.KindCredential, scopeParamWorkspace("id")},

	// Settings that feed the manifest (allowed external directories).
	{http.MethodPut, "/api/v1/admin/settings/:key", configplane.KindAllowDir, scopeAdminSetting},

	// Admin prompts.
	{http.MethodPut, "/api/v1/admin/prompt", configplane.KindPrompt, scopeAll},
	{http.MethodPut, "/api/v1/orgs/:id/prompt", configplane.KindPrompt, scopeParamOrg("id")},
	{http.MethodPut, "/api/v1/workspaces/:id/prompt", configplane.KindPrompt, scopeParamWorkspace("id")},
	// Org policies that feed the effective prompt or the delivered
	// credentials (configPlanePolicyKeys; the org prompt is itself the
	// sys_prompt_org policy).
	{http.MethodPut, "/api/v1/orgs/:id/policies/:key", configplane.KindPrompt, scopeOrgPolicy},
	{http.MethodDelete, "/api/v1/orgs/:id/policies/:key", configplane.KindPrompt, scopeOrgPolicy},

	// Agent roles (and the workspace's role selection, which also feeds
	// the effective prompt).
	{http.MethodPost, "/api/v1/admin/agent-roles", configplane.KindRole, scopeAll},
	{http.MethodPut, "/api/v1/admin/agent-roles/:id", configplane.KindRole, scopeAll},
	{http.MethodDelete, "/api/v1/admin/agent-roles/:id", configplane.KindRole, scopeAll},
	{http.MethodPost, "/api/v1/orgs/:id/agent-roles", configplane.KindRole, scopeParamOrg("id")},
	{http.MethodPut, "/api/v1/orgs/:id/agent-roles/:roleId", configplane.KindRole, scopeParamOrg("id")},
	{http.MethodDelete, "/api/v1/orgs/:id/agent-roles/:roleId", configplane.KindRole, scopeParamOrg("id")},
	{http.MethodPut, "/api/v1/workspaces/:id/agent-role", configplane.KindRole, scopeParamWorkspace("id")},
	{http.MethodDelete, "/api/v1/workspaces/:id/agent-role", configplane.KindRole, scopeParamWorkspace("id")},
}

// configWriterIndex is configWriterRoutes keyed by "METHOD path".
var configWriterIndex = func() map[string]configWriterRoute {
	m := make(map[string]configWriterRoute, len(configWriterRoutes))
	for _, r := range configWriterRoutes {
		m[r.Method+" "+r.Path] = r
	}
	return m
}()

// configPlaneMiddleware is the engine-level middleware that issues the
// single Changed per successful config write. A nil notifier disables
// it (tests, unwired deployments). It must be installed BEFORE the
// routes are registered (gin snapshots engine middleware per route).
func configPlaneMiddleware(n configplane.Notifier) gin.HandlerFunc {
	return func(c *gin.Context) {
		route, ok := configWriterIndex[c.Request.Method+" "+c.FullPath()]
		if !ok || n == nil {
			c.Next()
			return
		}
		c.Next()
		status := c.Writer.Status()
		if status < 200 || status > 299 {
			return
		}
		scope, ok := route.Scope(c)
		if v, set := c.Get(configplane.GinScopeKey); set {
			if s, isScope := v.(configplane.Scope); isScope && s.Valid() {
				scope, ok = s, true
			}
		}
		if !ok || !scope.Valid() {
			return
		}
		// Detached: the notify fans out after the response; the request
		// context is canceled as soon as the handler returns.
		n.Changed(context.WithoutCancel(c.Request.Context()), scope)
	}
}
