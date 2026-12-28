// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package configplanesvc

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/lenaxia/llmsafespaces/pkg/configplane"
	"github.com/lenaxia/llmsafespaces/pkg/secrets"
	"github.com/lenaxia/llmsafespaces/pkg/settings"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// --- MCP servers (kind=mcp) and credentials (kind=credential) ---

// SecretRows is the decrypt-free rows tier of the secrets manifest
// (pkg/secrets SecretService.WorkspaceManifestEntries): the workspace's
// credential bindings, the owner's bound user secrets, and the
// EFFECTIVE MCP servers — explicit bindings plus the bindings derived
// from auto-apply rules at read time (pkg/secrets
// mcpEffectiveBindingsSQL). No stored auto row participates, so a
// deleted rule's servers leave the next manifest (B-G7).
type SecretRows interface {
	WorkspaceManifestEntries(ctx context.Context, ownerUserID, workspaceID string) ([]secrets.ManifestEntry, error)
}

// SecretsSource derives kind=mcp and kind=credential entries from one
// rows read. Hashes cover the row version (bumped on every
// value-affecting mutation, including a ciphertext rotation), name and
// stored metadata — never plaintext.
type SecretsSource struct{ Rows SecretRows }

func (SecretsSource) Name() string { return "secrets" }

func (s SecretsSource) Desired(ctx context.Context, ws WorkspaceRef) ([]configplane.Desired, error) {
	entries, err := s.Rows.WorkspaceManifestEntries(ctx, ws.OwnerUserID, ws.WorkspaceID)
	if err != nil {
		return nil, err
	}
	out := make([]configplane.Desired, 0, len(entries))
	for _, e := range entries {
		hash := configplane.HashParts(strconv.FormatInt(e.Version, 10), e.Name, string(e.Metadata))
		if e.Type == secrets.SecretTypeMcpServer {
			out = append(out, configplane.Desired{
				Kind:         configplane.KindMCP,
				Key:          e.SecretID,
				Hash:         hash,
				RestartClass: configplane.RestartReload,
			})
			continue
		}
		out = append(out, configplane.Desired{
			Kind:         configplane.KindCredential,
			Key:          string(e.Type) + ":" + e.SecretID,
			Hash:         hash,
			RestartClass: CredentialRestartClass(e.Type),
		})
	}
	return out, nil
}

// CredentialRestartClass maps a secret type onto the effect it needs
// before it is live: env-file types restart the harness process
// (agentd shouldRestart); a staged provider credential needs a config
// reload (StageCredentials does not refresh provider state); file
// secrets are read on use.
func CredentialRestartClass(t secrets.SecretType) configplane.RestartClass {
	switch t {
	case secrets.SecretTypeEnvSecret, secrets.SecretTypeAPIKey:
		return configplane.RestartProcess
	case secrets.SecretTypeLLMProvider:
		return configplane.RestartReload
	default:
		return configplane.RestartNone
	}
}

// --- allowed external directories (kind=allow_dir) ---

// SettingsReader reads instance settings.
type SettingsReader interface {
	GetStrings(ctx context.Context, key string) ([]string, error)
}

// AllowDirSource derives kind=allow_dir entries from the instance
// setting workspace.allowedExternalDirectories (one entry per pattern,
// keyed by the pattern, so removing a pattern is a removed record the
// converge loop revokes — inventory B §2 "lost delete").
type AllowDirSource struct{ Settings SettingsReader }

func (AllowDirSource) Name() string { return string(configplane.KindAllowDir) }

func (s AllowDirSource) Desired(ctx context.Context, _ WorkspaceRef) ([]configplane.Desired, error) {
	dirs, err := s.Settings.GetStrings(ctx, settings.KeyWorkspaceAllowedExternalDirs.Name())
	if err != nil {
		return nil, err
	}
	out := make([]configplane.Desired, 0, len(dirs))
	for _, d := range dirs {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		out = append(out, configplane.Desired{
			Kind:         configplane.KindAllowDir,
			Key:          d,
			Hash:         configplane.HashParts(d),
			RestartClass: configplane.RestartReload,
		})
	}
	return out, nil
}

// --- admin prompt (kind=prompt) ---

// PromptResolver resolves the effective admin prompt of a workspace
// (platform → org → role → user).
type PromptResolver interface {
	ResolveEffective(ctx context.Context, workspaceID string) (*types.EffectivePrompt, error)
}

// PromptKeyAdmin is the single prompt entry's key: the merged text the
// pod writes to its admin prompt file.
const PromptKeyAdmin = "admin"

// PromptSource derives the kind=prompt entry (absent when no layer
// configures a prompt — the same "no file" posture as the bootstrap).
type PromptSource struct{ Prompts PromptResolver }

func (PromptSource) Name() string { return string(configplane.KindPrompt) }

func (s PromptSource) Desired(ctx context.Context, ws WorkspaceRef) ([]configplane.Desired, error) {
	eff, err := s.Prompts.ResolveEffective(ctx, ws.WorkspaceID)
	if err != nil {
		return nil, err
	}
	if eff == nil || eff.Resolved == "" {
		return nil, nil
	}
	return []configplane.Desired{{
		Kind:         configplane.KindPrompt,
		Key:          PromptKeyAdmin,
		Hash:         configplane.HashParts(eff.Resolved),
		RestartClass: configplane.RestartReload,
	}}, nil
}

// --- agent roles (kind=role) ---

// RoleLister lists agent roles by scope.
type RoleLister interface {
	ListAgentRoles(ctx context.Context, scope string, orgID string) ([]*types.AgentRole, error)
}

// RoleSource derives kind=role entries: platform roles plus the
// workspace org's roles (the bootstrap's composition).
type RoleSource struct{ Roles RoleLister }

func (RoleSource) Name() string { return string(configplane.KindRole) }

func (s RoleSource) Desired(ctx context.Context, ws WorkspaceRef) ([]configplane.Desired, error) {
	roles, err := s.Roles.ListAgentRoles(ctx, "platform", "")
	if err != nil {
		return nil, fmt.Errorf("platform roles: %w", err)
	}
	if ws.OrgID != "" {
		orgRoles, oerr := s.Roles.ListAgentRoles(ctx, "org", ws.OrgID)
		if oerr != nil {
			return nil, fmt.Errorf("org roles: %w", oerr)
		}
		roles = append(roles, orgRoles...)
	}
	out := make([]configplane.Desired, 0, len(roles))
	for _, r := range roles {
		if r == nil || strings.TrimSpace(r.ID) == "" {
			continue
		}
		cfg, _ := json.Marshal(r.Config)
		out = append(out, configplane.Desired{
			Kind:         configplane.KindRole,
			Key:          r.ID,
			Hash:         configplane.HashParts(r.Slug, r.Name, r.Description, string(cfg)),
			RestartClass: configplane.RestartReload,
		})
	}
	return out, nil
}
