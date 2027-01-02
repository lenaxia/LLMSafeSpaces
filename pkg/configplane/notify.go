// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package configplane

import "context"

// ScopeKind is the breadth of a config change: which workspaces' desired
// state it can affect.
type ScopeKind string

const (
	// ScopeWorkspace: one workspace (a bind, a workspace prompt).
	ScopeWorkspace ScopeKind = "workspace"
	// ScopeWorkspaces: an explicit set of workspaces (a secret revoke
	// that knows exactly which workspaces bound it).
	ScopeWorkspaces ScopeKind = "workspaces"
	// ScopeUser: every workspace owned by a user (a personal MCP server
	// or credential, a user setting).
	ScopeUser ScopeKind = "user"
	// ScopeOrg: every workspace of an org (an org MCP server, an org
	// credential, the org prompt, an org agent role).
	ScopeOrg ScopeKind = "org"
	// ScopeAll: every workspace (platform MCP servers and credentials,
	// instance settings, the platform prompt, platform agent roles).
	ScopeAll ScopeKind = "all"
)

// Scope names the workspaces a change can affect. ID is the workspace,
// user or org id; empty for ScopeAll and ScopeWorkspaces. IDs is the
// workspace set of ScopeWorkspaces only.
type Scope struct {
	Kind ScopeKind `json:"kind"`
	ID   string    `json:"id,omitempty"`
	IDs  []string  `json:"ids,omitempty"`
}

// Workspace constructs a one-workspace scope.
func Workspace(id string) Scope { return Scope{Kind: ScopeWorkspace, ID: id} }

// User constructs the scope of every workspace a user owns.
func User(id string) Scope { return Scope{Kind: ScopeUser, ID: id} }

// Org constructs the scope of every workspace of an org.
func Org(id string) Scope { return Scope{Kind: ScopeOrg, ID: id} }

// All constructs the every-workspace scope.
func All() Scope { return Scope{Kind: ScopeAll} }

// Workspaces constructs a workspace-set scope. Empty ids yield an
// invalid scope: nothing to notify.
func Workspaces(ids ...string) Scope {
	return Scope{Kind: ScopeWorkspaces, IDs: append([]string(nil), ids...)}
}

// Contains reports whether a workspace with the given id, owner and org
// is in scope.
func (s Scope) Contains(workspaceID, ownerUserID, orgID string) bool {
	switch s.Kind {
	case ScopeAll:
		return true
	case ScopeWorkspace:
		return s.ID == workspaceID
	case ScopeWorkspaces:
		for _, id := range s.IDs {
			if id == workspaceID {
				return true
			}
		}
		return false
	case ScopeUser:
		return s.ID == ownerUserID
	case ScopeOrg:
		return orgID != "" && s.ID == orgID
	}
	return false
}

// Valid reports whether the scope is well formed.
func (s Scope) Valid() bool {
	switch s.Kind {
	case ScopeAll:
		return s.ID == "" && len(s.IDs) == 0
	case ScopeWorkspace, ScopeUser, ScopeOrg:
		return s.ID != "" && len(s.IDs) == 0
	case ScopeWorkspaces:
		if s.ID != "" || len(s.IDs) == 0 {
			return false
		}
		for _, id := range s.IDs {
			if id == "" {
				return false
			}
		}
		return true
	}
	return false
}

// Notifier is the ONE notify path every config writer calls after its
// write commits: Changed(scope). It is a latency hint, never the
// correctness path (design §2.5: the background tick is the guarantee;
// the model's NEG_ConfigNotifyOnly shows a plane that depends on the
// notify). Implementations must not block the caller on delivery and
// must not fail the write.
type Notifier interface {
	Changed(ctx context.Context, scope Scope)
}

// NotifierFunc adapts a function to Notifier.
type NotifierFunc func(ctx context.Context, scope Scope)

// Changed implements Notifier.
func (f NotifierFunc) Changed(ctx context.Context, scope Scope) { f(ctx, scope) }

// GinScopeKey is the request-context key (gin c.Set) under which a
// handler narrows the scope of its config write when it knows more than
// its route does (MCP Bind: the workspace id is in the body, not the
// path). The API's config-writer middleware prefers a valid Scope stored
// here over the route's default. A plain string so this package stays
// free of HTTP dependencies.
const GinScopeKey = "configplane.scope"
