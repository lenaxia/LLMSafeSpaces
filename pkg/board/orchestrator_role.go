// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

import (
	_ "embed"
)

// orchestrator_role.go — the built-in `orchestrator` platform agent
// role: the charter a user-facing session runs on when it manages work
// across several streams (plan, delegate, adjudicate, merge).
//
// Why pkg/board, though the orchestrator is not a board stage seat:
// the orchestrator's charter is the board's MANAGER half (import plans,
// activate epics, subscribe, adjudicate verdicts, merge), the shipped
// role definitions already live here (builtin_roles.go, persona.go),
// and the API seeds every built-in from this package
// (api/internal/app/board_role_directory.go). A separate package for
// one constant would add an import edge and no isolation.
//
// Delivery (tool map of story tsk-able-varnish-blooms, §1.4/§1.5): the role is
// meant to be assigned as the WORKSPACE role — the only path that
// reaches a session on both harnesses (opencode: agent.build.prompt;
// pi: APPEND_SYSTEM.md, which pi has no named-agent alternative to).
// Because the workspace role reaches EVERY session in the workspace,
// including spawned board workers, the charter opens with a
// worker-safety section: a session carrying a claim token follows its
// own charter, not this one.
//
// The seed is create-only (seedBuiltinOrchestratorRole): editing the
// prompt file does not update already-seeded installs.

// OrchestratorRoleSlug is the built-in orchestrator role's slug — the
// reference a workspace role assignment or stagePersonas entry uses.
const OrchestratorRoleSlug = "orchestrator"

// OrchestratorRoleName is the built-in orchestrator role's display name.
const OrchestratorRoleName = "Orchestrator"

// OrchestratorRoleDescription is the role-picker description.
const OrchestratorRoleDescription = "Built-in orchestrator — plans work, delegates it through the Sprint Board (or separate sessions), adjudicates reviews and merges; never blocks its own thread. Assign it as the workspace role for the session you talk to. Seeded by the platform."

// OrchestratorRoleSystemPrompt is the orchestrator charter (the role's
// system prompt), shipped verbatim from orchestrator_role_prompt.md.
//
//go:embed orchestrator_role_prompt.md
var OrchestratorRoleSystemPrompt string
