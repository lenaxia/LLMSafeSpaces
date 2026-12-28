// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workflows

// target_authz.go — the ONE workspace-target ownership predicate shared
// by the automation create/update/run handlers and the engine's
// fire-time backstop (authz matrix finding, coverage S5 / PR #2644).
//
// Pre-fix, a trigger's `workspaceId`, a workflow's `targetWorkspaceId`
// and a manual run's `workspaceId` override were checked for EXISTENCE
// only, and nothing on the fire path judged ownership at all: a stored
// row naming someone else's workspace UUID executed in that pod. The
// handlers now refuse such a target at write time (404, existence
// hiding) and the scheduler/reconciler refuse to execute one that is
// already stored (failed fire/run, reason target_workspace_forbidden).
// Both sides call AuthorizeWorkspaceTarget, so the write-time and
// fire-time answers cannot drift.

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// WorkspaceOwnershipChecker is the workspace service's authorisation
// pair (satisfied by *workspace.Service): ResolveWorkspace answers a
// NotFound APIError for a missing row; CheckOwnership answers a
// Forbidden APIError for a denial (creator, still an org member, or an
// org admin of the workspace's org — design 0041 D5/D6) and a plain
// wrapped error for an org-store fault.
type WorkspaceOwnershipChecker interface {
	ResolveWorkspace(ctx context.Context, workspaceID string) (*types.WorkspaceMetadata, error)
	CheckOwnership(ctx context.Context, userID string, meta *types.WorkspaceMetadata) error
}

var (
	// ErrTargetWorkspaceNotFound: no workspace row holds the id.
	ErrTargetWorkspaceNotFound = errors.New("target workspace not found")
	// ErrTargetWorkspaceForbidden: the workspace exists but the
	// automation's owner may not target it. Write-time surfaces render
	// it byte-identically to ErrTargetWorkspaceNotFound (404).
	ErrTargetWorkspaceForbidden = errors.New("target workspace not accessible to the automation's owner")
)

// TargetWorkspaceForbiddenReason is the fire/run failure reason the
// backstop records.
const TargetWorkspaceForbiddenReason = "target_workspace_forbidden"

// TargetWorkspaceNotFoundReason is the fire/run failure reason when the
// stored target no longer exists (and no on_missing=create recovery
// applies): the backstop fails closed rather than leaning on activation.
const TargetWorkspaceNotFoundReason = "target_workspace_not_found"

// RequireTargetAuthz is the production startup assertion (orchestrator
// review, PR #2650): a nil TargetAuthz silently disables the fire-time
// ownership backstop, so the API refuses to start an engine built
// without it. Test engines that leave it nil never call this.
func RequireTargetAuthz(rec *Reconciler, sch *Scheduler) error {
	if rec != nil && rec.TargetAuthz == nil {
		return errors.New("workflow reconciler constructed without TargetAuthz: the fire-time workspace-target ownership backstop would be disabled")
	}
	if sch != nil && sch.TargetAuthz == nil {
		return errors.New("workflow scheduler constructed without TargetAuthz: the fire-time workspace-target ownership backstop would be disabled")
	}
	return nil
}

// IsTargetWorkspaceDenied reports whether err is either refusal sentinel
// (the 404 class on the write surfaces).
func IsTargetWorkspaceDenied(err error) bool {
	return errors.Is(err, ErrTargetWorkspaceNotFound) || errors.Is(err, ErrTargetWorkspaceForbidden)
}

func isTargetNotFound(err error) bool  { return errors.Is(err, ErrTargetWorkspaceNotFound) }
func isTargetForbidden(err error) bool { return errors.Is(err, ErrTargetWorkspaceForbidden) }

// statusCoder is the APIError shape (kept structural so this package
// does not import the API errors package).
type statusCoder interface{ StatusCode() int }

func apiStatus(err error) int {
	var sc statusCoder
	if errors.As(err, &sc) {
		return sc.StatusCode()
	}
	return 0
}

// AuthorizeWorkspaceTarget is the shared predicate: may an automation
// owned by (ownerType, ownerID) execute in workspaceID?
//
//   - user owner: the workspace service's CheckOwnership for that user
//     (the same rule every /workspaces/:id route applies).
//   - org owner: the workspace must be attributed to that org (an org
//     automation runs in its org's workspaces — the on_missing=create
//     policy provisions exactly such a workspace).
//
// Returns nil, ErrTargetWorkspaceNotFound, ErrTargetWorkspaceForbidden,
// or a wrapped infrastructure error (never a denial — callers must not
// treat it as one, and must not execute on it either).
func AuthorizeWorkspaceTarget(ctx context.Context, chk WorkspaceOwnershipChecker, ownerType, ownerID, workspaceID string) error {
	if chk == nil {
		return fmt.Errorf("workspace ownership checker not configured")
	}
	meta, err := chk.ResolveWorkspace(ctx, workspaceID)
	if err != nil {
		if apiStatus(err) == http.StatusNotFound {
			return ErrTargetWorkspaceNotFound
		}
		return fmt.Errorf("resolve target workspace: %w", err)
	}
	if meta == nil {
		return ErrTargetWorkspaceNotFound
	}
	switch ownerType {
	case types.WorkflowOwnerUser:
		if ownerID == "" {
			return ErrTargetWorkspaceForbidden
		}
		if cerr := chk.CheckOwnership(ctx, ownerID, meta); cerr != nil {
			if apiStatus(cerr) == http.StatusForbidden {
				return ErrTargetWorkspaceForbidden
			}
			return fmt.Errorf("authorize target workspace: %w", cerr)
		}
		return nil
	case types.WorkflowOwnerOrg:
		if ownerID != "" && meta.OrgID != nil && *meta.OrgID == ownerID {
			return nil
		}
		return ErrTargetWorkspaceForbidden
	default:
		return ErrTargetWorkspaceForbidden
	}
}
