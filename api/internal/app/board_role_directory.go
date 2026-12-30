// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_role_directory.go — the agent-role vocabulary seam's production
// concrete (owner ruling 2026-10-29: "The column personas are wrong. I
// was thinking we can use the agent roles the platform already has.
// Rather than redefining them that way they can be reused."). The board
// Service consumes it through board.RoleDirectory: stage personas
// REFERENCE platform agent roles (id or slug) — the role is the single
// source of truth for model/tools/system-prompt — and set-config
// validates role references against this set. The round-2 ruling
// (2026-10-29: "Board stages should ONLY ever have roles configured,
// there is no custom definition in the board itself.") moves the last
// board-owned behavior — the default reviewer's verdict-channel
// charter — INTO the built-in reviewer agent role this file seeds:
// role seeding, never a persona migration.

import (
	"context"
	"log/slog"
	"strings"

	"github.com/lenaxia/llmsafespaces/pkg/board"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// boardRoleStore is the role-directory's narrow store seam: the
// PgOrgStore subset the directory reads and the seeding writes
// (satisfied structurally by *database.PgOrgStore; fakes pin the seam
// without a DB).
type boardRoleStore interface {
	ListAgentRoles(ctx context.Context, scope string, orgID string) ([]*types.AgentRole, error)
	CreateAgentRole(ctx context.Context, role *types.AgentRole, configJSON []byte) (*types.AgentRole, error)
	GetUserOrgID(ctx context.Context, userID string) (string, error)
}

// newBoardRoleDirectory renders one user's selectable vocabulary:
// platform roles plus their org's when they belong to one (the same
// composition the member-readable GET /api/v1/auth/me/agent-roles renders for the
// persona editor's dropdown — ONE vocabulary, two surfaces).
func newBoardRoleDirectory(store boardRoleStore) board.RoleDirectory {
	return &boardRoleDirectory{store: store}
}

type boardRoleDirectory struct {
	store boardRoleStore
}

func (d *boardRoleDirectory) AgentRolesForUser(ctx context.Context, userID string) ([]board.AgentRoleRef, error) {
	if d == nil || d.store == nil || userID == "" {
		return nil, nil
	}
	out := make([]board.AgentRoleRef, 0, 8)
	appendScope := func(scope, orgID string) error {
		roles, err := d.store.ListAgentRoles(ctx, scope, orgID)
		if err != nil {
			return err
		}
		for _, r := range roles {
			if r == nil {
				continue
			}
			out = append(out, board.AgentRoleRef{ID: r.ID, Slug: r.Slug, Name: r.Name, Scope: r.Scope})
		}
		return nil
	}
	if err := appendScope("platform", ""); err != nil {
		return nil, err
	}
	orgID, err := d.store.GetUserOrgID(ctx, userID)
	if err != nil {
		return nil, err
	}
	if orgID != "" {
		if err := appendScope("org", orgID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// seedBuiltinReviewerRole seeds the built-in `reviewer` platform agent
// role when the vocabulary lacks one — the platform's startup half of
// the role-only ruling (2026-10-29): the default reviewer's
// verdict-channel charter (board_record_verdict, the criteria walk,
// the Done guard) IS behavior, so it lives in the ROLE's system prompt
// (board.DefaultReviewerRoleSystemPrompt, the single source), never in
// a board-layer persona override. With the role seeded, the default
// reviewer composition (board.DefaultReviewerPersona, the slug
// reference) resolves to a role deterministically and every spawned
// reviewer runs on it; an org/user overriding the reviewer points
// in_review at their own role instead. Idempotent: an existing
// PLATFORM-scope role with the reviewer slug makes the seed a no-op
// (the list below is platform scope only — an org-scoped namesake
// does NOT suppress the seed, because org roles are not visible to
// boards owned by users outside that org; the default reviewer must
// resolve for every board). This is ROLE SEEDING, not a persona
// migration — no persona data is read, transformed, or written.
func seedBuiltinReviewerRole(ctx context.Context, store boardRoleStore) error {
	roles, err := store.ListAgentRoles(ctx, "platform", "")
	if err != nil {
		return err
	}
	for _, r := range roles {
		if r != nil && r.Slug == board.DefaultReviewerRoleSlug {
			return nil // already present — the seed is idempotent
		}
	}
	system := board.DefaultReviewerRoleSystemPrompt
	configJSON, err := types.MarshalRoleConfig(&types.RoleConfig{
		Version: types.RoleConfigVersion,
		System:  &system,
	})
	if err != nil {
		return err
	}
	_, err = store.CreateAgentRole(ctx, &types.AgentRole{
		Scope:       "platform",
		Name:        "Reviewer",
		Slug:        board.DefaultReviewerRoleSlug,
		Description: "Built-in board reviewer — the default reviewer's verdict-channel charter (board_record_verdict, the criteria walk, the Done guard) as its system prompt. Seeded by the platform; point stagePersonas.in_review here or at your own role.",
		IsDefault:   false,
	}, configJSON)
	return err
}

// seedBuiltinWrapUpReviewerRole seeds the built-in `wrapup-reviewer`
// platform agent role (epic wrap-up review, low-level design §6) — the
// JUDGMENT-half charter as its system prompt
// (board.DefaultWrapUpReviewerRoleSystemPrompt: the holistic
// aggregate-diff read; the ENGINE owns procedure, so the prompt
// deliberately carries none of it). This is the role the wrapUpReviewer
// config key defaults to (board.DefaultWrapUpReviewerPersona's slug
// reference): with it seeded, the default resolves deterministically
// and every wrap-up reviewer runs on it; an owner overriding the
// reviewer points wrapUpReviewer at their own role instead (user or
// project tier — never per-epic). Idempotent beside the reviewer seed:
// an existing PLATFORM-scope role with the slug makes the seed a no-op
// (the list is platform scope only — an org-scoped namesake does NOT
// suppress the seed, the reviewer seed's same discipline).
func seedBuiltinWrapUpReviewerRole(ctx context.Context, store boardRoleStore) error {
	roles, err := store.ListAgentRoles(ctx, "platform", "")
	if err != nil {
		return err
	}
	for _, r := range roles {
		if r != nil && r.Slug == board.DefaultWrapUpReviewerRoleSlug {
			return nil // already present — the seed is idempotent
		}
	}
	system := board.DefaultWrapUpReviewerRoleSystemPrompt
	configJSON, err := types.MarshalRoleConfig(&types.RoleConfig{
		Version: types.RoleConfigVersion,
		System:  &system,
	})
	if err != nil {
		return err
	}
	_, err = store.CreateAgentRole(ctx, &types.AgentRole{
		Scope:       "platform",
		Name:        "Wrap-up reviewer",
		Slug:        board.DefaultWrapUpReviewerRoleSlug,
		Description: "Built-in wrap-up reviewer — the holistic aggregate-diff judgment charter for epic wrap-up reviews as its system prompt. Seeded by the platform; point the board wrapUpReviewer config key here or at your own role.",
		IsDefault:   false,
	}, configJSON)
	return err
}

// seedBuiltinOrchestratorRole seeds the built-in `orchestrator`
// platform agent role — the multi-stream manager charter
// (board.OrchestratorRoleSystemPrompt) as its system prompt, so any
// workspace can select it as its workspace role (the only delivery
// path that reaches both opencode and pi sessions) or reference it by
// slug from stagePersonas. The config also carries the description so
// the pod's materialized agent-roles.json projects it. Idempotent beside
// the reviewer seeds: an existing PLATFORM-scope role with the slug
// makes the seed a no-op (create-only — an owner-edited row is never
// overwritten; an org-scoped namesake does not suppress the seed).
func seedBuiltinOrchestratorRole(ctx context.Context, store boardRoleStore) error {
	roles, err := store.ListAgentRoles(ctx, "platform", "")
	if err != nil {
		return err
	}
	for _, r := range roles {
		if r != nil && r.Slug == board.OrchestratorRoleSlug {
			return nil // already present — the seed is idempotent
		}
	}
	system := board.OrchestratorRoleSystemPrompt
	desc := board.OrchestratorRoleDescription
	configJSON, err := types.MarshalRoleConfig(&types.RoleConfig{
		Version:     types.RoleConfigVersion,
		System:      &system,
		Description: &desc,
	})
	if err != nil {
		return err
	}
	_, err = store.CreateAgentRole(ctx, &types.AgentRole{
		Scope:       "platform",
		Name:        board.OrchestratorRoleName,
		Slug:        board.OrchestratorRoleSlug,
		Description: board.OrchestratorRoleDescription,
		IsDefault:   false,
	}, configJSON)
	return err
}

// seedBuiltinBoardRoles seeds the shipped stage-persona vocabulary
// (2026-11-13 owner ask): the six board.BuiltinBoardRoles —
// implementer/reviewer pairs for coding, data analysis, and writing —
// so a board author can reference stagePersonas roles before authoring
// any of their own. The names carry the stage-intent convention
// ("implementer: coding" / "reviewer: coding" …); the naming is the
// ONLY stage signal — deliberately NO stage enforcement exists (the
// owner's explicit non-goal: any role may sit in any stage).
//
// Idempotent PER ROLE: one platform-scope list, then a create only for
// slugs the list lacks (re-starts and re-seeds never duplicate, and an
// owner-edited platform namesake is left untouched). Like the reviewer
// seed, the list is platform scope only — org-scoped namesakes never
// suppress a platform seed. Best-effort at the caller (app.go): a
// transient DB outage warns and retries at the next boot.
func seedBuiltinBoardRoles(ctx context.Context, store boardRoleStore) error {
	roles, err := store.ListAgentRoles(ctx, "platform", "")
	if err != nil {
		return err
	}
	present := make(map[string]bool, len(roles))
	for _, r := range roles {
		if r != nil {
			present[r.Slug] = true
		}
	}
	seeded := make([]string, 0, len(board.BuiltinBoardRoles()))
	for _, def := range board.BuiltinBoardRoles() {
		if present[def.Slug] {
			continue // already present — this role's seed is a no-op
		}
		system := def.SystemPrompt
		configJSON, err := types.MarshalRoleConfig(&types.RoleConfig{
			Version: types.RoleConfigVersion,
			System:  &system,
		})
		if err != nil {
			return err
		}
		if _, err := store.CreateAgentRole(ctx, &types.AgentRole{
			Scope:       "platform",
			Name:        def.Name,
			Slug:        def.Slug,
			Description: def.Description,
			IsDefault:   false,
		}, configJSON); err != nil {
			return err
		}
		seeded = append(seeded, def.Slug)
	}
	if len(seeded) > 0 {
		slog.InfoContext(ctx, "board: built-in stage-persona roles seeded",
			"slugs", strings.Join(seeded, ", "))
	}
	return nil
}
