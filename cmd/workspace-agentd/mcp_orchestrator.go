// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// mcp_orchestrator.go — the workspace orchestrator tools
// (tsk-junior-henna-wounds): session_get_orchestrator and
// session_set_orchestrator, plus the successor/replace decision the
// delete/archive tools forward. The pointer is platform-side; agentd only
// relays with the calling session's identity.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
)

var orchestratorSuccessorSchema = map[string]any{"type": "string", "description": "Only when the session is the WORKSPACE ORCHESTRATOR: the session that takes over the role first (id or short name). Mutually exclusive with replace"}

var orchestratorReplaceSchema = map[string]any{"type": "string", "enum": []string{"fresh"}, "description": "Only when the session is the WORKSPACE ORCHESTRATOR: \"fresh\" starts a new orchestrator session first, then removes this one. Mutually exclusive with successor"}

func orchestratorDecisionArgs(args map[string]any) opencode.OrchestratorDecision {
	return opencode.OrchestratorDecision{
		Successor: strings.TrimSpace(argStr(args, "successor")),
		Replace:   strings.TrimSpace(argStr(args, "replace")),
	}
}

func mcpSessionGetOrchestrator(ctx context.Context, password, injectedSession string) (string, error) {
	client, saToken, workspaceID, err := podPlatformClient()
	if err != nil {
		return "", err
	}
	caller := resolveCallerSession(ctx, password, injectedSession)
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	res, err := client.SessionOrchestratorGet(ctx, saToken, workspaceID, caller)
	if err != nil {
		return "", fmt.Errorf("failed to read the workspace orchestrator: %w", err)
	}
	return res.Body, nil
}

func mcpSessionSetOrchestrator(ctx context.Context, password, sessionRef, expected, injectedSession string) (string, error) {
	sessionRef = strings.TrimSpace(sessionRef)
	if sessionRef == "" {
		return "", fmt.Errorf("sessionId is required")
	}
	resolved, rerr := resolveSessionRef(ctx, password, sessionRef)
	if rerr != nil {
		return "", rerr
	}
	client, saToken, workspaceID, err := podPlatformClient()
	if err != nil {
		return "", err
	}
	caller := resolveCallerSession(ctx, password, injectedSession)
	if caller == "" {
		return "", fmt.Errorf("cannot identify the calling session; only the current orchestrator session can move the role from inside the workspace (the owner can move it from the UI)")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	res, err := client.SessionOrchestratorSet(ctx, saToken, workspaceID, resolved, strings.TrimSpace(expected), caller)
	if err != nil {
		return "", fmt.Errorf("failed to set the workspace orchestrator: %w", err)
	}
	return res.Body, nil
}

// dispatchOrchestratorTool routes the two orchestrator tools (split out of
// callMCPTool's switch, the dispatchHarnessTool precedent).
func dispatchOrchestratorTool(ctx context.Context, password, name string, args map[string]any) (string, bool, error) {
	injected, _ := args["lsp_injected_session"].(string)
	switch name {
	case "session_get_orchestrator":
		out, err := mcpSessionGetOrchestrator(ctx, password, injected)
		return out, true, err
	case "session_set_orchestrator":
		out, err := mcpSessionSetOrchestrator(ctx, password, argStr(args, "sessionId"), argStr(args, "expected"), injected)
		return out, true, err
	}
	return "", false, nil
}

// isOrchestratorNeedsDecision reports the platform's deterministic 409
// orchestrator_delete_needs_decision refusal.
func isOrchestratorNeedsDecision(err error) bool {
	var se *agent.HTTPStatusError
	return errors.As(err, &se) && se.Status == http.StatusConflict &&
		strings.Contains(se.Body, "orchestrator_delete_needs_decision")
}

// orchestratorBulkRefusal is the bulk item's message for that refusal: the
// bulk tools carry no per-item decision, so it names the single tool.
func orchestratorBulkRefusal(verb string, err error) string {
	return fmt.Sprintf("this session is the workspace orchestrator and was not %sd: a retry never converges — use the single %s tool with successor=<session> or replace=\"fresh\" (%v)",
		verb, map[string]string{"delete": "delete_session", "archive": "session_archive"}[verb], err)
}
