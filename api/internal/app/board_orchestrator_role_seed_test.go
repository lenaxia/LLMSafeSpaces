// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/services/prompt"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
	"github.com/lenaxia/llmsafespaces/pkg/board"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// board_orchestrator_role_seed_test.go — the built-in `orchestrator`
// platform role's seeding (seedBuiltinOrchestratorRole) and its
// delivery. Pins: exact slug + name + charter verbatim, idempotency
// across restarts, the org-namesake non-suppression rule, error
// propagation, selectability as a role reference (the vocabulary the
// workspace RoleSelector and stagePersonas validate against), and the
// pi leg: a pi workspace assigned the role receives its charter in
// pi's APPEND_SYSTEM.md (the only pi delivery path — pi has no named
// agents; see the tool map of story tsk-able-varnish-blooms, §1.4).

func TestSeedBuiltinOrchestratorRole_ExactShape(t *testing.T) {
	store := &fakeBuiltinRoleSeedStore{}
	require.NoError(t, seedBuiltinOrchestratorRole(context.Background(), store))

	require.Len(t, store.created, 1, "exactly one role seeds")
	r := store.created[0]
	assert.Equal(t, "platform", r.Scope)
	assert.Equal(t, "orchestrator", r.Slug, "the slug is pinned verbatim")
	assert.Equal(t, "Orchestrator", r.Name, "the name is pinned verbatim")
	assert.False(t, r.IsDefault, "never the org default — opt-in per workspace")
	assert.Equal(t, board.OrchestratorRoleDescription, r.Description)

	require.Len(t, store.cfgs, 1)
	parsed, err := types.UnmarshalRoleConfig(store.cfgs[0])
	require.NoError(t, err)
	require.NotNil(t, parsed.System)
	assert.Equal(t, board.OrchestratorRoleSystemPrompt, *parsed.System, "the seeded system prompt IS the charter verbatim")
	require.NotNil(t, parsed.Description, "the config carries the description (agent-roles.json projects Config.Description)")
	assert.Equal(t, board.OrchestratorRoleDescription, *parsed.Description)
}

func TestSeedBuiltinOrchestratorRole_IdempotentAcrossRestarts(t *testing.T) {
	store := &fakeBuiltinRoleSeedStore{}
	for i := 0; i < 3; i++ {
		require.NoError(t, seedBuiltinOrchestratorRole(context.Background(), store))
	}
	assert.Len(t, store.created, 1, "re-seeds are no-ops — the role seeds exactly once")
}

func TestSeedBuiltinOrchestratorRole_OrgNamesakeDoesNotSuppress(t *testing.T) {
	org := &fakeBuiltinRoleSeedStore{roles: []*types.AgentRole{
		{ID: "88888888-8888-8888-8888-888888888881", Scope: "org", Name: "org's own", Slug: board.OrchestratorRoleSlug},
	}}
	require.NoError(t, seedBuiltinOrchestratorRole(context.Background(), org))
	require.Len(t, org.created, 1, "an org namesake does not suppress the platform seed")

	platform := &fakeBuiltinRoleSeedStore{roles: []*types.AgentRole{
		{ID: "88888888-8888-8888-8888-888888888882", Scope: "platform", Name: "curated", Slug: board.OrchestratorRoleSlug},
	}}
	require.NoError(t, seedBuiltinOrchestratorRole(context.Background(), platform))
	assert.Empty(t, platform.created, "an existing platform namesake is never overwritten")
}

func TestSeedBuiltinOrchestratorRole_StoreErrorsPropagate(t *testing.T) {
	store := &fakeBuiltinRoleSeedStore{listErr: fmt.Errorf("role store unreachable")}
	err := seedBuiltinOrchestratorRole(context.Background(), store)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "role store unreachable")
	assert.Empty(t, store.created)
}

// TestSeedBuiltinOrchestratorRole_ResolvableAsRoleReference — the
// seeded role is in the selectable vocabulary (platform + org, the
// directory the stagePersonas set-path validates against and the same
// composition GET /auth/me/agent-roles serves the RoleSelector) and
// the bare slug resolves to it.
func TestSeedBuiltinOrchestratorRole_ResolvableAsRoleReference(t *testing.T) {
	// A standing sibling role (distinct id — the fake store stamps one
	// fixed id on every created row) so resolution must pick by slug/id.
	store := &fakeBuiltinRoleSeedStore{roles: []*types.AgentRole{
		{ID: "88888888-8888-8888-8888-888888888883", Scope: "platform", Name: "Reviewer", Slug: board.DefaultReviewerRoleSlug},
	}}
	require.NoError(t, seedBuiltinOrchestratorRole(context.Background(), store))

	refs, err := newBoardRoleDirectory(store).AgentRolesForUser(context.Background(), "user-1")
	require.NoError(t, err)
	got := board.ResolveAgentRoleRef("orchestrator", refs)
	require.NotNil(t, got, "the slug resolves as a role reference")
	assert.Equal(t, "Orchestrator", got.Name)
	assert.Equal(t, "platform", got.Scope)
	assert.NotEmpty(t, got.ID)
	assert.Equal(t, got, board.ResolveAgentRoleRef(got.ID, refs), "the id form resolves to the same role")
}

// orchestratorPromptStore is the prompt.Service store double: one
// standalone workspace whose assigned agent role is the seeded row.
type orchestratorPromptStore struct {
	role *types.AgentRole
}

func (s *orchestratorPromptStore) GetPlatformSetting(context.Context, types.PlatformSettingKey) (*types.PlatformSetting, error) {
	return &types.PlatformSetting{Value: []byte(`"PLATFORM LAYER"`)}, nil
}

func (s *orchestratorPromptStore) GetOrgPolicies(context.Context, string) ([]*types.OrgPolicy, error) {
	return nil, nil
}

func (s *orchestratorPromptStore) GetWorkspacePrompt(context.Context, string) (*types.WorkspacePrompt, error) {
	id := s.role.ID
	return &types.WorkspacePrompt{AgentRoleID: &id}, nil
}

func (s *orchestratorPromptStore) GetWorkspaceOrgID(context.Context, string) (string, error) {
	return "", nil
}

func (s *orchestratorPromptStore) GetAgentRole(_ context.Context, id string) (*types.AgentRole, error) {
	if id != s.role.ID {
		return nil, fmt.Errorf("role %s not found", id)
	}
	return s.role, nil
}

// TestOrchestratorRole_PiSessionReceivesCharter — the pi leg end to
// end through the real seams: the SEEDED row (its persisted config)
// assigned as the workspace role → prompt.Service.ResolveEffective
// (the pod-bootstrap AdminPrompt) → pi's ConfigWriter → APPEND_SYSTEM.md,
// the file every pi session loads at session build.
func TestOrchestratorRole_PiSessionReceivesCharter(t *testing.T) {
	seed := &fakeBuiltinRoleSeedStore{}
	require.NoError(t, seedBuiltinOrchestratorRole(context.Background(), seed))
	require.Len(t, seed.roles, 1)
	row := *seed.roles[0]
	cfg, err := types.UnmarshalRoleConfig(seed.cfgs[0])
	require.NoError(t, err)
	row.Config = *cfg // what the real store returns: the persisted config

	eff, err := prompt.New(&orchestratorPromptStore{role: &row}, nil).ResolveEffective(context.Background(), "ws-1")
	require.NoError(t, err)
	assert.Equal(t, board.OrchestratorRoleSystemPrompt, eff.RolePrompt)

	dir := t.TempDir()
	_, err = pi.NewConfigWriter(dir).Apply(agent.AgentConfigInput{AdminPrompt: &agent.AdminPromptChange{Text: eff.Resolved}})
	require.NoError(t, err)
	got, err := os.ReadFile(filepath.Join(dir, "APPEND_SYSTEM.md"))
	require.NoError(t, err)
	assert.Contains(t, string(got), board.OrchestratorRoleSystemPrompt, "the pi session's appended system prompt carries the charter verbatim")
	assert.Contains(t, string(got), "PLATFORM LAYER", "merged after the platform layer, not replacing it")
}
