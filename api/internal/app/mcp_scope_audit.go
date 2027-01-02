// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

import (
	"context"
	"time"

	pkginterfaces "github.com/lenaxia/llmsafespaces/pkg/interfaces"
	"github.com/lenaxia/llmsafespaces/pkg/secrets"
)

// mcpScopePurger is the narrow store seam for the startup MCP scope audit.
type mcpScopePurger interface {
	PurgeOutOfScopeMCPAutoApply(ctx context.Context) (secrets.MCPScopePurgeResult, error)
}

// auditMCPAutoApplyScope runs the startup audit that removes MCP auto-apply
// rules and bindings lying outside their server owner's scope (a user or org
// server may only reach its owner's workspaces). Best-effort: a failure is
// logged and boot continues — the bind/seed/read queries enforce the same
// scope regardless, so a skipped audit never widens delivery.
func auditMCPAutoApplyScope(ctx context.Context, store mcpScopePurger, log pkginterfaces.LoggerInterface) {
	if store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	res, err := store.PurgeOutOfScopeMCPAutoApply(ctx)
	if err != nil {
		if log != nil {
			log.Warn("mcp: auto-apply scope audit failed", "error", err.Error())
		}
		return
	}
	if log == nil {
		return
	}
	fields := []any{
		"rulesDeleted", res.RulesDeleted,
		"bindingsDeleted", res.BindingsDeleted,
		"rulesNormalized", res.RulesNormalized,
	}
	if res.RulesDeleted > 0 || res.BindingsDeleted > 0 {
		log.Warn("mcp: auto-apply scope audit removed out-of-scope rows", fields...)
		return
	}
	log.Info("mcp: auto-apply scope audit complete", fields...)
}
