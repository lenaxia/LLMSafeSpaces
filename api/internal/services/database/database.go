// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/lenaxia/llmsafespaces/api/internal/config"
	apierrors "github.com/lenaxia/llmsafespaces/api/internal/errors"
	"github.com/lenaxia/llmsafespaces/api/internal/interfaces"
	"github.com/lenaxia/llmsafespaces/api/internal/logger"
	"github.com/lenaxia/llmsafespaces/api/internal/services/database/pgarray"
	"github.com/lenaxia/llmsafespaces/api/internal/services/metrics"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// Service handles database operations
type Service struct {
	Logger *logger.Logger
	Config *config.Config
	DB     *sql.DB
}

func New(cfg *config.Config, log *logger.Logger) (*Service, error) {
	connString := fmt.Sprintf(
		"host=%s port=%d user=%s password=%s dbname=%s sslmode=%s",
		cfg.Database.Host,
		cfg.Database.Port,
		cfg.Database.User,
		cfg.Database.Password,
		cfg.Database.Database,
		cfg.Database.SSLMode,
	)

	// Open via stdlib.OpenDB so we can attach a pgx QueryTracer at the
	// driver layer. Every query — including those issued by the secrets
	// pgxpool — flows through the same tracer and emits
	// llmsafespaces_db_query_duration_seconds and
	// llmsafespaces_db_errors_total. Switching from sql.Open("pgx", …)
	// to OpenDB is required: the registered driver path has no hook for
	// per-connection configuration.
	connConfig, err := pgx.ParseConfig(connString)
	if err != nil {
		return nil, fmt.Errorf("failed to parse database connection string: %w", err)
	}
	connConfig.Tracer = newQueryTracer()
	db := stdlib.OpenDB(*connConfig)

	db.SetMaxOpenConns(cfg.Database.MaxOpenConns)
	db.SetMaxIdleConns(cfg.Database.MaxIdleConns)
	db.SetConnMaxLifetime(cfg.Database.ConnMaxLifetime)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("failed to ping database: %w", err)
	}

	svc := &Service{
		Logger: log,
		Config: cfg,
		DB:     db,
	}
	// Seed the connection-pool gauges so they appear in /metrics from
	// startup, not only after the first periodic poll.
	stats := db.Stats()
	metrics.RecordDBPoolStats(stats.InUse, stats.Idle, stats.MaxOpenConnections)
	return svc, nil
}

// Start starts the database service
func (s *Service) Start() error {
	s.Logger.Info("Database service started")
	return nil
}

// Stop stops the database service
func (s *Service) Stop() error {
	s.Logger.Info("Stopping database service")
	return s.DB.Close()
}

// Ensure Service implements the DatabaseService interface
var _ interfaces.DatabaseService = (*Service)(nil) // Compile-time interface check

// Ping checks the database connection
func (s *Service) Ping(ctx context.Context) error {
	return s.DB.PingContext(ctx)
}

// GetUser gets a user by ID
func (s *Service) GetUser(ctx context.Context, userID string) (*types.User, error) {
	query := `
        SELECT id, username, email, password_hash, dek_source, created_at, updated_at, active, role, status, email_verified, sessions_revoked_at
        FROM users
        WHERE id = $1
    `

	var user types.User
	var sessionsRevokedAt sql.NullTime

	err := s.DB.QueryRowContext(ctx, query, userID).Scan(
		&user.ID,
		&user.Username,
		&user.Email,
		&user.PasswordHash,
		&user.DEKSource,
		&user.CreatedAt,
		&user.UpdatedAt,
		&user.Active,
		&user.Role,
		&user.Status,
		&user.EmailVerified,
		&sessionsRevokedAt,
	)

	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to get user by ID: %w", err)
	}
	if sessionsRevokedAt.Valid {
		t := sessionsRevokedAt.Time
		user.SessionsRevokedAt = &t
	}

	return &user, nil
}

// GetUserByEmail gets a user by email address
func (s *Service) GetUserByEmail(ctx context.Context, email string) (*types.User, error) {
	query := `
        SELECT id, username, email, password_hash, dek_source, created_at, updated_at, active, role, status, email_verified
        FROM users 
        WHERE email = $1
    `

	var user types.User

	err := s.DB.QueryRowContext(ctx, query, email).Scan(
		&user.ID,
		&user.Username,
		&user.Email,
		&user.PasswordHash,
		&user.DEKSource,
		&user.CreatedAt,
		&user.UpdatedAt,
		&user.Active,
		&user.Role,
		&user.Status,
		&user.EmailVerified,
	)

	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to get user by email: %w", err)
	}

	return &user, nil
}

// CountUsers returns the total number of users in the system. Used by the
// auth Register flow to detect a fresh installation (count == 0) and
// auto-promote the first user to admin so a brand-new install has at least
// one administrator.
func (s *Service) CountUsers(ctx context.Context) (int, error) {
	var count int
	err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("failed to count users: %w", err)
	}
	return count, nil
}

// CreateUser creates a new user
func (s *Service) CreateUser(ctx context.Context, user *types.User) error {
	now := time.Now()
	if user.CreatedAt.IsZero() {
		user.CreatedAt = now
	}
	if user.UpdatedAt.IsZero() {
		user.UpdatedAt = now
	}

	// G8 (Epic 17): atomically promote the very first registrant to
	// admin in the same SQL statement so the count-then-insert race
	// is impossible. The CTE counts users `BEFORE` insert; if zero,
	// the role is forced to 'admin' regardless of the caller-supplied
	// value. If non-zero, the caller-supplied role wins (typically
	// 'user'). Postgres serializes the count + insert under the
	// row-level locks of the unique index on (email).
	query := `
		WITH existing AS (
			SELECT COUNT(*) AS n FROM users
		)
		INSERT INTO users (id, username, email, password_hash, created_at, updated_at, active, role)
		SELECT $1, $2, $3, $4, $5, $6, $7,
		       CASE WHEN existing.n = 0 THEN 'admin' ELSE $8 END
		FROM existing
		RETURNING role`

	var assignedRole string
	err := s.DB.QueryRowContext(ctx, query,
		user.ID,
		user.Username,
		user.Email,
		user.PasswordHash,
		user.CreatedAt,
		user.UpdatedAt,
		user.Active,
		user.Role,
	).Scan(&assignedRole)
	if err != nil {
		return fmt.Errorf("failed to create user: %w", err)
	}
	user.Role = assignedRole // reflect the actual role written
	return nil
}

// UpdateUser updates specific fields on a user record. Only non-nil fields are applied.
func (s *Service) UpdateUser(ctx context.Context, userID string, updates types.UserUpdates) error {
	query := "UPDATE users SET updated_at = NOW()"
	args := []interface{}{}
	i := 0

	if updates.Username != nil {
		i++
		query += fmt.Sprintf(", username = $%d", i)
		args = append(args, *updates.Username)
	}
	if updates.Email != nil {
		i++
		query += fmt.Sprintf(", email = $%d", i)
		args = append(args, *updates.Email)
	}
	if updates.Active != nil {
		i++
		query += fmt.Sprintf(", active = $%d", i)
		args = append(args, *updates.Active)
	}
	if updates.Role != nil {
		i++
		query += fmt.Sprintf(", role = $%d", i)
		args = append(args, *updates.Role)
	}
	if updates.PasswordHash != nil {
		i++
		query += fmt.Sprintf(", password_hash = $%d", i)
		args = append(args, *updates.PasswordHash)
	}
	if updates.Status != nil {
		i++
		query += fmt.Sprintf(", status = $%d", i)
		args = append(args, string(*updates.Status))
	}
	if updates.EmailVerified != nil {
		i++
		query += fmt.Sprintf(", email_verified = $%d", i)
		args = append(args, *updates.EmailVerified)
	}
	if updates.DEKSource != nil {
		i++
		query += fmt.Sprintf(", dek_source = $%d", i)
		args = append(args, string(*updates.DEKSource))
	}
	if updates.SessionsRevokedAt != nil {
		i++
		query += fmt.Sprintf(", sessions_revoked_at = $%d", i)
		args = append(args, *updates.SessionsRevokedAt)
	}

	if i == 0 {
		return nil
	}

	// Same pattern as credential_sets: WHERE clause is a literal
	// "WHERE id = $N"; user values bind via placeholders.
	query += fmt.Sprintf(" WHERE id = $%d", i+1) //nolint:gosec // G202: literal with placeholder bind
	args = append(args, userID)

	_, err := s.DB.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("failed to update user: %w", err)
	}

	return nil
}

// SetUserStatus sets the authoritative operational status of a user account
// (D19). status='suspended' blocks the user across all contexts via the auth
// middleware; 'active' restores access.
//
// F6 (US-43.19): the legacy `active` boolean is mirrored from `status`
// (active = (status='active')) so the two columns cannot drift apart. The auth
// middleware authorizes on `status`; Login historically checks `active`. Before
// this fix, any path that wrote `active` independently of `status` would leave
// the user blocked at Login but not at the middleware (or vice-versa). Keeping
// them in lockstep removes that divergence vector.
func (s *Service) SetUserStatus(ctx context.Context, userID string, status types.UserStatus) error {
	active := status == types.UserStatusActive
	_, err := s.DB.ExecContext(ctx,
		`UPDATE users SET status = $1, active = $2, updated_at = NOW() WHERE id = $3`,
		string(status), active, userID,
	)
	if err != nil {
		return fmt.Errorf("failed to set user status: %w", err)
	}
	return nil
}

// ListAllUsers returns every user for the platform-admin dashboard (US-43.18).
// The optional statusFilter narrows to a single UserStatus; an empty/nil filter
// returns all users. Each entry carries the user's single org membership
// (org_id/org_name) resolved via a LEFT JOIN — under single-org enforcement
// (D8) a user belongs to at most one org, so this adds no row fan-out.
//
// Password hashes and other sensitive columns are never selected. limit is
// clamped to [1, adminListMaxLimit]; offset defaults to 0.
func (s *Service) ListAllUsers(ctx context.Context, limit, offset int, statusFilter *string) ([]types.UserListEntry, *types.PaginationMetadata, error) {
	limit = clampAdminLimit(limit)
	if offset < 0 {
		offset = 0
	}

	var (
		countArgs    []interface{}
		countWhere   string
		listWhere    string
		listArgs     []interface{}
		statusArgIdx int
	)
	if statusFilter != nil && *statusFilter != "" {
		countArgs = append(countArgs, *statusFilter)
		countWhere = " WHERE status = $1"
		listArgs = append(listArgs, *statusFilter)
		statusArgIdx = 1
		listWhere = " WHERE u.status = $1"
	} else {
		listWhere = ""
	}

	var total int
	if err := s.DB.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM users"+countWhere,
		countArgs...,
	).Scan(&total); err != nil {
		return nil, nil, fmt.Errorf("count all users: %w", err)
	}

	pagination := &types.PaginationMetadata{
		Total: total, Start: offset, End: offset + limit, Limit: limit, Offset: offset,
	}
	if pagination.End > total {
		pagination.End = total
	}
	if total == 0 {
		return []types.UserListEntry{}, pagination, nil
	}

	limitIdx := statusArgIdx + 1
	offsetIdx := statusArgIdx + 2
	listArgs = append(listArgs, limit, offset)
	query := fmt.Sprintf( //nolint:gosec // G201: $N placeholder indexes only, no string interpolation of user input
		`SELECT u.id, u.email, u.role, u.status, u.created_at,
		        COALESCE(m.org_id::text, ''), COALESCE(o.name, '')
		 FROM users u
		 LEFT JOIN org_memberships m ON m.user_id = u.id
		 LEFT JOIN organizations o ON o.id = m.org_id AND o.deleted_at IS NULL%s
		 ORDER BY u.created_at DESC
		 LIMIT $%d OFFSET $%d`,
		listWhere, limitIdx, offsetIdx,
	)

	rows, err := s.DB.QueryContext(ctx, query, listArgs...)
	if err != nil {
		return nil, nil, fmt.Errorf("list all users: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]types.UserListEntry, 0)
	for rows.Next() {
		var e types.UserListEntry
		if err := rows.Scan(&e.ID, &e.Email, &e.Role, &e.Status, &e.CreatedAt, &e.OrgID, &e.OrgName); err != nil {
			return nil, nil, fmt.Errorf("scan user list entry: %w", err)
		}
		if e.OrgID != "" {
			e.OrgCount = 1
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterate user list entries: %w", err)
	}
	return out, pagination, nil
}

// DeleteUser deletes a user
func (s *Service) DeleteUser(ctx context.Context, userID string) error {
	query := `DELETE FROM users WHERE id = $1`

	_, err := s.DB.ExecContext(ctx, query, userID)
	if err != nil {
		return fmt.Errorf("failed to delete user: %w", err)
	}

	return nil
}

// GetUserByAPIKey gets the user associated with an API key
func (s *Service) GetUserByAPIKey(ctx context.Context, apiKey string) (*types.User, error) {
	query := `
        SELECT u.id, u.username, u.email, u.created_at, u.updated_at, u.active, u.role, u.status, u.email_verified
        FROM users u
        JOIN api_keys k ON u.id = k.user_id
        WHERE k.key = $1 AND k.active = true
    `

	var user types.User

	err := s.DB.QueryRowContext(ctx, query, apiKey).Scan(
		&user.ID,
		&user.Username,
		&user.Email,
		&user.CreatedAt,
		&user.UpdatedAt,
		&user.Active,
		&user.Role,
		&user.Status,
		&user.EmailVerified,
	)

	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to get user by API key: %w", err)
	}

	return &user, nil
}

// CheckResourceOwnership checks if a user owns a resource
func (s *Service) CheckResourceOwnership(ctx context.Context, userID, resourceType, resourceID string) (bool, error) {
	var count int
	var query string

	switch resourceType {
	case "workspace":
		query = "SELECT COUNT(*) FROM workspaces WHERE id = $1 AND user_id = $2"
	default:
		return false, fmt.Errorf("unsupported resource type: %s", resourceType)
	}

	err := s.DB.QueryRowContext(ctx, query, resourceID, userID).Scan(&count)
	if err != nil {
		return false, fmt.Errorf("failed to check resource ownership: %w", err)
	}

	return count > 0, nil
}

// CheckPermission checks if a user has permission to perform an action on a resource
func (s *Service) CheckPermission(ctx context.Context, userID, resourceType, resourceID, action string) (bool, error) {
	var count int
	query := `
		SELECT COUNT(*) FROM permissions
		WHERE user_id = $1
		AND resource_type = $2
		AND (resource_id = $3 OR resource_id = '*')
		AND (action = $4 OR action = '*')
	`

	err := s.DB.QueryRowContext(ctx, query, userID, resourceType, resourceID, action).Scan(&count)
	if err != nil {
		return false, fmt.Errorf("failed to check permission: %w", err)
	}

	return count > 0, nil
}

// GetWorkspace gets a workspace by ID.
func (s *Service) GetWorkspace(ctx context.Context, workspaceID string) (*types.WorkspaceMetadata, error) {
	if workspaceID == "" {
		return nil, nil
	}
	query := `
        SELECT w.id, w.user_id, w.name, w.runtime, w.storage_size, w.image_tag, w.agent_version, w.created_at, w.updated_at,
               COALESCE(w.default_model, '') AS default_model,
               COALESCE(s.pending_refresh, FALSE) AS agent_needs_refresh,
               s.last_credential_changed_at AS credentials_pending_since,
               w.org_id,
               w.phrase_id
        FROM workspaces w
        LEFT JOIN workspace_agent_state s ON s.workspace_id = w.id
        WHERE w.id = $1
    `
	var ws types.WorkspaceMetadata
	var phraseID sql.NullString
	err := s.DB.QueryRowContext(ctx, query, workspaceID).Scan(
		&ws.ID,
		&ws.UserID,
		&ws.Name,
		&ws.Runtime,
		&ws.StorageSize,
		&ws.ImageTag,
		&ws.AgentVersion,
		&ws.CreatedAt,
		&ws.UpdatedAt,
		&ws.DefaultModel,
		&ws.AgentNeedsRefresh,
		&ws.CredentialsPendingSince,
		&ws.OrgID,
		&phraseID,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to get workspace: %w", err)
	}
	if phraseID.Valid {
		ws.PhraseID = phraseID.String
	}
	// r1: this read is PURE — the lazy backfill was moved OUT of the
	// pre-authorization path (any caller could mint on a foreign
	// workspace by probing its UUID). Legacy rows converge in the
	// USER-SCOPED read (services/workspace GetWorkspace, after
	// verifyOwner) and at creation.
	return &ws, nil
}

// CreateWorkspace inserts a new workspace record.
func (s *Service) CreateWorkspace(ctx context.Context, workspace *types.WorkspaceMetadata) error {
	query := `
        INSERT INTO workspaces (id, user_id, name, runtime, storage_size, org_id, created_at, updated_at)
        VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
    `
	now := time.Now()
	if workspace.CreatedAt.IsZero() {
		workspace.CreatedAt = now
	}
	if workspace.UpdatedAt.IsZero() {
		workspace.UpdatedAt = now
	}
	_, err := s.DB.ExecContext(ctx, query,
		workspace.ID,
		workspace.UserID,
		workspace.Name,
		workspace.Runtime,
		workspace.StorageSize,
		workspace.OrgID,
		workspace.CreatedAt,
		workspace.UpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("failed to create workspace: %w", err)
	}
	return nil
}

// UpdateWorkspace updates specific fields on a workspace record.
func (s *Service) UpdateWorkspace(ctx context.Context, workspaceID string, updates types.WorkspaceUpdates) error {
	query := "UPDATE workspaces SET updated_at = NOW()"
	args := []interface{}{}
	i := 0
	if updates.Name != nil {
		i++
		query += fmt.Sprintf(", name = $%d", i)
		args = append(args, *updates.Name)
	}
	if updates.DefaultModel != nil {
		i++
		query += fmt.Sprintf(", default_model = $%d", i)
		args = append(args, *updates.DefaultModel)
	}
	if updates.StorageSize != nil {
		i++
		query += fmt.Sprintf(", storage_size = $%d", i)
		args = append(args, *updates.StorageSize)
	}
	if i == 0 {
		return nil
	}
	query += fmt.Sprintf(" WHERE id = $%d", i+1) //nolint:gosec // G202: literal with placeholder bind
	args = append(args, workspaceID)
	_, err := s.DB.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("failed to update workspace: %w", err)
	}
	return nil
}

// GetDefaultModel returns the workspace's configured default model, or "" if unset.
func (s *Service) GetDefaultModel(ctx context.Context, workspaceID string) (string, error) {
	var model sql.NullString
	err := s.DB.QueryRowContext(ctx, "SELECT default_model FROM workspaces WHERE id = $1", workspaceID).Scan(&model)
	if err != nil {
		if err == sql.ErrNoRows {
			return "", nil
		}
		return "", fmt.Errorf("get default model: %w", err)
	}
	return model.String, nil
}

// DeleteWorkspace removes a workspace record.
func (s *Service) DeleteWorkspace(ctx context.Context, workspaceID string) error {
	_, err := s.DB.ExecContext(ctx, "DELETE FROM workspaces WHERE id = $1", workspaceID)
	if err != nil {
		return fmt.Errorf("failed to delete workspace: %w", err)
	}
	return nil
}

// SyncWorkspaceVersionInfo updates image_tag and/or agent_version in the DB.
// Only non-empty values are written; passing an empty string for either field
// leaves the existing DB value untouched. This allows the CRD watcher to sync
// imageTag without clobbering agentVersion, which is sourced separately from
// agentd health checks.
func (s *Service) SyncWorkspaceVersionInfo(ctx context.Context, workspaceID, imageTag, agentVersion string) {
	if workspaceID == "" || (imageTag == "" && agentVersion == "") {
		return
	}
	var query string
	var args []any
	switch {
	case imageTag != "" && agentVersion != "":
		query = "UPDATE workspaces SET image_tag = $1, agent_version = $2, updated_at = NOW() WHERE id = $3 AND deleted_at IS NULL"
		args = []any{imageTag, agentVersion, workspaceID}
	case imageTag != "":
		query = "UPDATE workspaces SET image_tag = $1, updated_at = NOW() WHERE id = $2 AND deleted_at IS NULL"
		args = []any{imageTag, workspaceID}
	default:
		query = "UPDATE workspaces SET agent_version = $1, updated_at = NOW() WHERE id = $2 AND deleted_at IS NULL"
		args = []any{agentVersion, workspaceID}
	}
	_, err := s.DB.ExecContext(ctx, query, args...)
	if err != nil {
		if s.Logger != nil {
			s.Logger.Error("failed to sync workspace version info to DB", err, "workspaceID", workspaceID)
		}
	}
}

// MarkWorkspaceDeleted soft-deletes a workspace by setting deleted_at and
// purges any user_secret_bindings rows pointing at it within a single
// transaction. The bindings table has no FK to workspaces.id (the column
// types differ historically) so a soft delete leaves orphan binding rows
// behind unless we clean up here explicitly. See Bug 11 in worklog 0085.
//
// The two writes are wrapped in a single transaction so an API-process
// crash between them cannot leave a soft-deleted workspace with orphan
// bindings (validator finding on Bug 11 follow-up).
func (s *Service) MarkWorkspaceDeleted(ctx context.Context, workspaceID string) {
	if workspaceID == "" {
		return
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		if s.Logger != nil {
			s.Logger.Error("failed to begin tx for workspace soft-delete", err, "workspaceID", workspaceID)
		}
		return
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()

	if _, err := tx.ExecContext(ctx,
		"UPDATE workspaces SET deleted_at = NOW(), updated_at = NOW() WHERE id = $1 AND deleted_at IS NULL",
		workspaceID); err != nil {
		if s.Logger != nil {
			s.Logger.Error("failed to mark workspace deleted in DB", err, "workspaceID", workspaceID)
		}
		return
	}
	if _, err := tx.ExecContext(ctx,
		"DELETE FROM user_secret_bindings WHERE workspace_id = $1",
		workspaceID); err != nil {
		// Bindings DELETE failure rolls the entire transaction back:
		// neither the soft-delete nor the bindings purge land. The
		// caller's next reconcile retries from a clean state. We
		// prefer this over committing the soft-delete with orphan
		// bindings — the orphan rows are exactly the Bug-11 hazard
		// we are trying to eliminate.
		if s.Logger != nil {
			s.Logger.Warn("failed to delete user_secret_bindings for deleted workspace; rolling back entire tx",
				"workspaceID", workspaceID, "error", err.Error())
		}
		return
	}
	if err := tx.Commit(); err != nil {
		if s.Logger != nil {
			s.Logger.Error("failed to commit workspace soft-delete tx", err, "workspaceID", workspaceID)
		}
		return
	}
	committed = true
}

// ListWorkspaces lists workspaces owned by the user with pagination.
//
// Per Epic 43 decision D6, this returns only workspaces the user created
// (w.user_id = $1). The prior LEFT JOIN org_memberships + OR clause that let any
// org member see every other member's org workspace has been removed: members
// now see only their own workspaces. Org admins who need to see all org
// workspaces use the dedicated GET /orgs/:id/workspaces endpoint
// (OrgStore.ListOrgWorkspaces).
func (s *Service) ListWorkspaces(ctx context.Context, userID string, limit, offset int) ([]*types.WorkspaceMetadata, *types.PaginationMetadata, error) {
	// S1: filter out frozen workspaces — org-attributed workspaces where the
	// user is no longer a current member of the org (offboarded or org
	// soft-deleted). Personal workspaces (org_id IS NULL) are always shown.
	// The membership check mirrors IsOrgMember: joins organizations for the
	// deleted_at + status guards.
	membershipCondition := `
        AND (
            w.org_id IS NULL
            OR EXISTS (
                SELECT 1 FROM org_memberships m
                JOIN organizations o ON o.id = m.org_id
                WHERE m.org_id = w.org_id AND m.user_id = $1
                  AND o.deleted_at IS NULL AND o.status != 'suspended'
            )
        )`

	var total int
	if err := s.DB.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM workspaces w
		WHERE w.deleted_at IS NULL AND w.user_id = $1`+membershipCondition,
		userID,
	).Scan(&total); err != nil {
		return nil, nil, fmt.Errorf("failed to count workspaces: %w", err)
	}
	pagination := &types.PaginationMetadata{
		Total:  total,
		Start:  offset,
		End:    offset + limit,
		Limit:  limit,
		Offset: offset,
	}
	if pagination.End > total {
		pagination.End = total
	}
	if total == 0 {
		return []*types.WorkspaceMetadata{}, pagination, nil
	}
	listQuery := fmt.Sprintf( //nolint:gosec // G202: membershipCondition is a static SQL fragment — no user input, placeholder binds only
		`SELECT w.id, w.user_id, w.name, w.runtime, w.storage_size, w.image_tag, w.agent_version, w.created_at, w.updated_at,
               COALESCE(w.default_model, '') AS default_model,
               COALESCE(s.pending_refresh, FALSE) AS agent_needs_refresh,
               s.last_credential_changed_at AS credentials_pending_since,
               w.org_id,
               w.phrase_id
        FROM workspaces w
        LEFT JOIN workspace_agent_state s ON s.workspace_id = w.id
        WHERE w.deleted_at IS NULL AND w.user_id = $1%s
        ORDER BY w.created_at DESC
        LIMIT $2 OFFSET $3`, membershipCondition)
	rows, err := s.DB.QueryContext(ctx, listQuery, userID, limit, offset)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to list workspaces: %w", err)
	}
	defer func() { _ = rows.Close() }()
	workspaces := make([]*types.WorkspaceMetadata, 0)
	for rows.Next() {
		var ws types.WorkspaceMetadata
		var phraseID sql.NullString
		if err := rows.Scan(
			&ws.ID, &ws.UserID, &ws.Name, &ws.Runtime,
			&ws.StorageSize,
			&ws.ImageTag, &ws.AgentVersion,
			&ws.CreatedAt, &ws.UpdatedAt,
			&ws.DefaultModel,
			&ws.AgentNeedsRefresh, &ws.CredentialsPendingSince,
			&ws.OrgID,
			&phraseID,
		); err != nil {
			return nil, nil, fmt.Errorf("failed to scan workspace row: %w", err)
		}
		if phraseID.Valid {
			ws.PhraseID = phraseID.String
		}
		workspaces = append(workspaces, &ws)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("error iterating workspace rows: %w", err)
	}
	return workspaces, pagination, nil
}

func (s *Service) CountWorkspacesByUserAndOrg(ctx context.Context, userID, orgID string) (int, error) {
	var count int
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM workspaces WHERE user_id = $1 AND org_id = $2 AND deleted_at IS NULL`,
		userID, orgID,
	).Scan(&count); err != nil {
		return 0, fmt.Errorf("count workspaces by user and org: %w", err)
	}
	return count, nil
}

// PurgeUserSecrets deletes every user-owned secret row for a user:
// provider_credentials (LLM provider keys) and user_secrets. It is
// called from the email password-reset flow to make the "your saved
// keys will be deleted" guarantee literal.
//
// The DEK reinitialisation that precedes this call already makes the
// old ciphertext cryptographically undecryptable; deleting the rows
// removes them outright and guarantees no future materialization can
// resurrect them. Both tables' dependents (workspace_credential_bindings,
// user_secret_bindings) reference the parent with ON DELETE CASCADE, so
// no orphaned binding rows remain. Rows deleted before this call by the
// DEK reinit's UPSERT (user_keys) are unaffected.
//
// Best-effort at the caller: a failure here does not undo the reset
// because the cryptographic erasure has already happened.
func (s *Service) PurgeUserSecrets(ctx context.Context, userID string) error {
	if _, err := s.DB.ExecContext(ctx,
		`DELETE FROM provider_credentials WHERE owner_type = 'user' AND owner_id = $1`,
		userID,
	); err != nil {
		return fmt.Errorf("delete user provider credentials: %w", err)
	}
	if _, err := s.DB.ExecContext(ctx,
		`DELETE FROM user_secrets WHERE user_id = $1`,
		userID,
	); err != nil {
		return fmt.Errorf("delete user secrets: %w", err)
	}
	return nil
}

func (s *Service) CountActiveWorkspacesByUserAndOrg(ctx context.Context, userID, orgID string) (int, error) {
	var count int
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM workspaces w
		 WHERE w.user_id = $1 AND w.org_id = $2 AND w.deleted_at IS NULL
		 AND (
		   SELECT e.to_phase FROM workspace_lifecycle_events e
		   WHERE e.workspace_id = w.id
		   ORDER BY e.event_time DESC
		   LIMIT 1
		 ) = 'Active'`,
		userID, orgID,
	).Scan(&count); err != nil {
		return 0, fmt.Errorf("count active workspaces by user and org: %w", err)
	}
	return count, nil
}

func (s *Service) CreateAPIKey(ctx context.Context, apiKey *types.APIKey) error {
	query := `
        INSERT INTO api_keys (id, user_id, key, name, active, created_at, expires_at, key_prefix, key_legacy,
                              decrypt_access, kek_salt, wrapped_dek, dek_synced, key_ciphertext, key_version, allowed_cidrs)
        VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)
    `
	var expiresAt interface{}
	if apiKey.ExpiresAt != nil {
		expiresAt = *apiKey.ExpiresAt
	}
	prefix := apiKey.Prefix
	if prefix == "" && len(apiKey.Key) >= 8 {
		prefix = apiKey.Key[:8]
	}
	_, err := s.DB.ExecContext(ctx, query,
		apiKey.ID,
		apiKey.UserID,
		apiKey.Key,
		apiKey.Name,
		apiKey.Active,
		apiKey.CreatedAt,
		expiresAt,
		prefix,
		apiKey.Legacy,
		apiKey.DecryptAccess,
		apiKey.KekSalt,
		apiKey.WrappedDEK,
		apiKey.DekSynced,
		apiKey.KeyCiphertext,
		apiKey.KeyVersion,
		toNullableStringArray(apiKey.AllowedCIDRs),
	)
	if err != nil {
		return fmt.Errorf("failed to create api key: %w", err)
	}
	return nil
}
func (s *Service) ListAPIKeys(ctx context.Context, userID string) ([]*types.APIKey, error) {
	query := `
        SELECT id, user_id, key, name, active, created_at, expires_at,
               COALESCE(decrypt_access, false), COALESCE(dek_synced, false),
               allowed_cidrs
        FROM api_keys
        WHERE user_id = $1
        ORDER BY created_at DESC
    `
	rows, err := s.DB.QueryContext(ctx, query, userID)
	if err != nil {
		return nil, fmt.Errorf("failed to list api keys: %w", err)
	}
	defer func() { _ = rows.Close() }()

	keys := make([]*types.APIKey, 0)
	for rows.Next() {
		var k types.APIKey
		var keyStr string
		var expiresAt sql.NullTime
		if err := rows.Scan(&k.ID, new(string), &keyStr, &k.Name, &k.Active, &k.CreatedAt, &expiresAt, &k.DecryptAccess, &k.DekSynced, pgarray.New(&k.AllowedCIDRs)); err != nil {
			return nil, fmt.Errorf("failed to scan api key: %w", err)
		}
		k.Prefix = "lsp_"
		if expiresAt.Valid {
			k.ExpiresAt = &expiresAt.Time
		}
		keys = append(keys, &k)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating api keys: %w", err)
	}
	return keys, nil
}

func (s *Service) GetAPIKey(ctx context.Context, userID, keyID string) (*types.APIKey, error) {
	query := `
        SELECT id, key, name, active, created_at, expires_at
        FROM api_keys
        WHERE id = $1 AND user_id = $2
    `
	var k types.APIKey
	var expiresAt sql.NullTime
	err := s.DB.QueryRowContext(ctx, query, keyID, userID).Scan(
		&k.ID, &k.Key, &k.Name, &k.Active, &k.CreatedAt, &expiresAt,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to get api key: %w", err)
	}
	k.Prefix = "lsp_"
	if expiresAt.Valid {
		k.ExpiresAt = &expiresAt.Time
	}
	return &k, nil
}

func (s *Service) DeleteAPIKey(ctx context.Context, userID, keyID string) error {
	_, err := s.DB.ExecContext(ctx, "DELETE FROM api_keys WHERE id = $1 AND user_id = $2", keyID, userID)
	if err != nil {
		return fmt.Errorf("failed to delete api key: %w", err)
	}
	return nil
}

func (s *Service) GetAPIKeyRecordByHash(ctx context.Context, keyHash string) (*types.APIKey, error) {
	query := `
		SELECT id, user_id, key, name, active, created_at, expires_at,
		       decrypt_access, kek_salt, wrapped_dek, dek_synced, key_ciphertext,
		       allowed_cidrs
		FROM api_keys
		WHERE key = $1 AND active = true
	`
	var k types.APIKey
	var expiresAt sql.NullTime
	var decryptAccess bool
	var kekSalt, wrappedDEK, keyCiphertext []byte
	var dekSynced bool

	err := s.DB.QueryRowContext(ctx, query, keyHash).Scan(
		&k.ID, &k.UserID, new(string), &k.Name, &k.Active, &k.CreatedAt, &expiresAt,
		&decryptAccess, &kekSalt, &wrappedDEK, &dekSynced, &keyCiphertext,
		pgarray.New(&k.AllowedCIDRs),
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to get api key by hash: %w", err)
	}
	k.DecryptAccess = decryptAccess
	k.KekSalt = kekSalt
	k.WrappedDEK = wrappedDEK
	k.DekSynced = dekSynced
	k.KeyCiphertext = keyCiphertext
	if expiresAt.Valid {
		t := expiresAt.Time
		k.ExpiresAt = &t
	}
	return &k, nil
}

func (s *Service) UpdateAPIKeyDEK(ctx context.Context, keyID string, wrappedDEK, kekSalt []byte, synced bool) error {
	_, err := s.DB.ExecContext(ctx,
		`UPDATE api_keys SET wrapped_dek = $1, kek_salt = $2, dek_synced = $3 WHERE id = $4`,
		wrappedDEK, kekSalt, synced, keyID)
	if err != nil {
		return fmt.Errorf("failed to update api key DEK: %w", err)
	}
	return nil
}

func (s *Service) ListAPIKeysWithDecrypt(ctx context.Context, userID string) ([]*types.APIKey, error) {
	query := `
		SELECT id, user_id, key, name, active, created_at, expires_at,
		       decrypt_access, kek_salt, wrapped_dek, dek_synced, key_ciphertext, key_version
		FROM api_keys
		WHERE user_id = $1 AND decrypt_access = true AND active = true
		ORDER BY created_at DESC
	`
	rows, err := s.DB.QueryContext(ctx, query, userID)
	if err != nil {
		return nil, fmt.Errorf("failed to list api keys with decrypt: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var keys []*types.APIKey
	for rows.Next() {
		var k types.APIKey
		var keyStr string
		var expiresAt sql.NullTime
		var kekSalt, wrappedDEK, keyCiphertext []byte
		var dekSynced bool

		if err := rows.Scan(
			&k.ID, new(string), &keyStr, &k.Name, &k.Active, &k.CreatedAt, &expiresAt,
			&k.DecryptAccess, &kekSalt, &wrappedDEK, &dekSynced, &keyCiphertext, &k.KeyVersion,
		); err != nil {
			return nil, fmt.Errorf("failed to scan api key: %w", err)
		}
		k.KekSalt = kekSalt
		k.WrappedDEK = wrappedDEK
		k.DekSynced = dekSynced
		k.KeyCiphertext = keyCiphertext
		if expiresAt.Valid {
			t := expiresAt.Time
			k.ExpiresAt = &t
		}
		keys = append(keys, &k)
	}
	return keys, rows.Err()
}

// --- Session Index DB methods (Phase A) ---

// InsertSessionAlert appends one D6 (#998) escalation record. The
// escalation path is fire-and-forget (background drainer in the
// sessionalerts service); failures are logged upstream, not surfaced.
// facts (#2047, nil-able) is persisted as the row's JSON payload —
// the worker_silent arm's task facts ride the same append path.
func (s *Service) InsertSessionAlert(ctx context.Context, workspaceID, sessionID, alert string, oldestBusySeconds int, facts map[string]string) error {
	var payload any
	if len(facts) > 0 {
		b, err := json.Marshal(facts)
		if err != nil {
			// Facts are plain strings; marshal cannot fail. Degraded
			// insert (facts dropped) beats a lost alert.
			payload = nil
		} else {
			payload = b
		}
	}
	_, err := s.DB.ExecContext(ctx,
		`INSERT INTO session_alerts (workspace_id, session_id, alert, oldest_busy_seconds, payload)
		 VALUES ($1, $2, $3, $4, $5)`, workspaceID, sessionID, alert, oldestBusySeconds, payload)
	return err
}

// ListSessionAlerts returns the most recent alerts for a workspace,
// newest-first. Older-first callers (rendering) reverse in place.
func (s *Service) ListSessionAlerts(ctx context.Context, workspaceID string, limit int) ([]types.SessionAlert, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id::text, workspace_id, session_id, alert, oldest_busy_seconds, created_at, resolved_at, payload
		 FROM session_alerts WHERE workspace_id = $1
		 ORDER BY created_at DESC LIMIT $2`, workspaceID, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	alerts := make([]types.SessionAlert, 0, limit)
	for rows.Next() {
		var a types.SessionAlert
		var resolvedAt sql.NullTime
		var payload []byte
		if err := rows.Scan(&a.ID, &a.WorkspaceID, &a.SessionID, &a.Alert, &a.OldestBusySeconds, &a.CreatedAt, &resolvedAt, &payload); err != nil {
			return nil, err
		}
		if resolvedAt.Valid {
			t := resolvedAt.Time
			a.ResolvedAt = &t
		}
		a.Payload = json.RawMessage(payload)
		alerts = append(alerts, a)
	}
	return alerts, rows.Err()
}

// ResolveStaleSessionAlerts resolves the workspace's unresolved alerts
// older than the cutoff — the read-side heal for the orphan paths
// where the sweep's resolution authority is lost (API restart spanning
// recovery, workspace leaving Active, resolve-flush failure). A live
// hang re-alerts every cooldown, so an unresolved row older than the
// cutoff with no successor means the hang ended; healing here bounds
// any false badge to the cutoff, in the read that would have latched.
func (s *Service) ResolveStaleSessionAlerts(ctx context.Context, workspaceID string, before time.Time) (int64, error) {
	tag, err := s.DB.ExecContext(ctx,
		`UPDATE session_alerts SET resolved_at = now()
		 WHERE workspace_id = $1 AND resolved_at IS NULL AND created_at < $2`,
		workspaceID, before)
	if err != nil {
		return 0, err
	}
	n, err := tag.RowsAffected()
	if err != nil {
		return 0, err
	}
	return n, nil
}

// ResolveSessionAlerts sets resolved_at on every unresolved alert for
// the workspace (the D6 sweep observed the hang end, or the workspace
// left Active while alerted) and returns the number of rows resolved.
// Zero rows = nothing was live. #2047 review r2: scoped AWAY from
// worker_silent — that class's resolution authority is session-scoped
// (a recovered busy session must never flip a still-silent sibling
// worker's row; the false-resolved gap would run to one cooldown).
func (s *Service) ResolveSessionAlerts(ctx context.Context, workspaceID string) (int64, error) {
	tag, err := s.DB.ExecContext(ctx,
		`UPDATE session_alerts SET resolved_at = now()
		 WHERE workspace_id = $1 AND resolved_at IS NULL AND alert <> 'worker_silent'`, workspaceID)
	if err != nil {
		return 0, err
	}
	n, err := tag.RowsAffected()
	if err != nil {
		return 0, err
	}
	return n, nil
}

// ResolveSessionAlertsForSession sets resolved_at on the workspace's
// unresolved alerts for ONE session (#2047: worker_silent is
// session-scoped — a resumed worker resolves their own row, never a
// sibling silent worker's). Returns the number of rows resolved.
func (s *Service) ResolveSessionAlertsForSession(ctx context.Context, workspaceID, sessionID string) (int64, error) {
	tag, err := s.DB.ExecContext(ctx,
		`UPDATE session_alerts SET resolved_at = now()
		 WHERE workspace_id = $1 AND session_id = $2 AND resolved_at IS NULL`,
		workspaceID, sessionID)
	if err != nil {
		return 0, err
	}
	n, err := tag.RowsAffected()
	if err != nil {
		return 0, err
	}
	return n, nil
}

// CountTopLevelSessions is the top-level quota's count source: every
// non-deleted TOP-LEVEL index row of the USER'S OWN sessions — active
// AND archived counted, the user's explicit delete excluded (the death
// mark, and the S4 durable tombstone for a row a racing writer
// re-inserted before the pass hard-cleans it).
//
// "Top-level" excludes BOTH machine-owned classes, which ride their own
// caps (root-cause S8 / inventory-A G1, G2):
//   - children: parent_session_id set (subagents);
//   - platform-spawned sessions: a session_origins mark of origin
//     worker (board workers — spawned parent-less, retention cap 50),
//     routine (preserved routine fires — the routine retention cap) or
//     workflow (DAG node sessions). The mark is matched regardless of
//     kind: a carrier mark is a delete in flight, never a user session.
//
// Before S8 the WHERE filtered on parent_session_id alone, so 50
// retained workers plus every PreserveAlways routine session consumed
// the user's 75 (an hourly routine filled it in ~3 days → 429).
// The workspace orchestrator (workspaces.orchestrator_session_id,
// tsk-junior-henna-wounds) is exempt too, so it never crowds out work.
// The origin compare casts uuid → text (session_origins.workspace_id is
// uuid, session_index.workspace_id is text — the ListSessionIndex join's
// form).
//
// Plus one exclusion (session anti-entropy S5): ORPHANED rows —
// history-bearing rows whose session the reconcile pass's by-ID probe
// confirmed gone on N passes (orphaned_at set; a list miss alone never
// sets it). They are the operator's call (GET .../sessions/orphaned,
// the purge), not sessions.
func (s *Service) CountTopLevelSessions(ctx context.Context, workspaceID string) (int, error) {
	var n int
	err := s.DB.QueryRowContext(ctx,
		`SELECT count(*) FROM session_index si
		 WHERE si.workspace_id = $1
		   AND si.parent_session_id IS NULL
		   AND si.deleted_at IS NULL
		   AND si.orphaned_at IS NULL
		   AND NOT EXISTS (SELECT 1 FROM session_tombstones st
		                   WHERE st.workspace_id = si.workspace_id
		                     AND st.session_id = si.session_id)
		   AND NOT EXISTS (
		       SELECT 1 FROM session_origins so
		       WHERE so.session_id = si.session_id
		         AND so.workspace_id::text = si.workspace_id
		         AND so.origin IN ('worker', 'routine', 'workflow'))
		   AND si.session_id IS DISTINCT FROM (
		       SELECT w.orchestrator_session_id FROM workspaces w
		       WHERE w.id::text = si.workspace_id)`, workspaceID).Scan(&n)
	return n, err
}

// ListSessionIndex returns the workspace's COMPLETE session listing
// (sidebar surface; #1886): message-recency first, then — through the// #1880 NULL pool of dispatch-spawned sessions whose message streams
// never populate last_message_at — created_at DESC so the newest
// spawn ranks ahead of stale rows, with the unique session_id as the
// final key making the order total (dispatch cohorts share one
// transaction-start now()). NO row cap: the old `LIMIT 100` cut the
// NULL tie pool arbitrarily, evicting live unarchived workers past
// 100 rows (refresh-proof — the same cut re-ran per query) and left
// the sidebar's archived badge a page-local count. Death-marked rows
// (#1882) are filtered ahead of the ordering.
func (s *Service) ListSessionIndex(ctx context.Context, workspaceID string) ([]types.SessionListItem, error) {
	// #1966/ruling 6: LEFT JOIN session_origins so the listing payload
	// itself carries each session's spawn provenance ('worker' for
	// board/engine fresh-worker spawns, stamped at spawn by the board
	// spawner; routine/workflow/api for the trigger classes). The mark
	// is 1:1 (session_origins is PK'd on session_id); a session with
	// no origin row reads origin-less (a manual user session). The
	// workspace guard casts uuid → text — session_origins.workspace_id
	// is uuid, session_index.workspace_id is text, and the bare
	// column-to-column compare is a hard `operator does not exist:
	// uuid = text` error on Postgres (the ListWorkerSessions join in
	// pkg/workflows/store.go uses the same ::text form).
	rows, err := s.DB.QueryContext(ctx,
		`SELECT si.session_id, si.title, si.parent_session_id, si.last_message_at, si.message_count,
		        si.last_seen_at,
		        (si.last_message_at IS NOT NULL
		         AND (si.last_seen_at IS NULL OR si.last_message_at > si.last_seen_at)) AS has_unread,
		        si.context_used,
		        si.archived,
		        si.short_id,
		        si.created_at,
		        parent.short_id,
		        so.origin
	 FROM session_index si
	 LEFT JOIN session_index parent
	   ON parent.workspace_id = si.workspace_id AND parent.session_id = si.parent_session_id
	 LEFT JOIN session_origins so
	   ON so.session_id = si.session_id AND so.workspace_id::text = si.workspace_id
	 WHERE si.workspace_id = $1
	   AND si.deleted_at IS NULL
	   AND NOT EXISTS (SELECT 1 FROM session_tombstones st
	                   WHERE st.workspace_id = si.workspace_id AND st.session_id = si.session_id)
	 ORDER BY si.last_message_at DESC NULLS LAST, si.created_at DESC, si.session_id ASC`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	items := make([]types.SessionListItem, 0)
	for rows.Next() {
		var item types.SessionListItem
		var title sql.NullString
		var parentID sql.NullString
		var lastMsg sql.NullTime
		var lastSeen sql.NullTime
		var contextUsed sql.NullInt64
		var shortID sql.NullString
		var createdAt sql.NullTime
		var parentShortID sql.NullString
		var origin sql.NullString
		if err := rows.Scan(&item.InternalID, &title, &parentID, &lastMsg, &item.MessageCount, &lastSeen, &item.HasUnread, &contextUsed, &item.Archived, &shortID, &createdAt, &parentShortID, &origin); err != nil {
			return nil, err
		}
		if origin.Valid {
			item.Origin = origin.String
		}
		if title.Valid {
			item.Title = title.String
		}
		// #1850: created_at feeds the reap guard's spawn-window grace
		// (a fresh row is never a ghost). Nullable-tolerant: a NULL
		// (never in practice — created_at has a DEFAULT) reads as no
		// grace information, the pre-#1850 verdict.
		if createdAt.Valid {
			t := createdAt.Time
			item.CreatedAt = &t
		}
		// #1756 spec §1: the wire id is the phrase; the harness id is
		// the internal key. A not-yet-minted row degrades to the
		// harness id on the wire for one sweep cycle.
		item.ID = item.InternalID
		if shortID.Valid && shortID.String != "" {
			item.ShortID = shortID.String
			item.ID = shortID.String
		}
		if parentID.Valid {
			item.InternalParentID = parentID.String
			// Parent's phrase when the parent row has one (same page
			// join); else the harness parent id — the sidebar nests by
			// this, and a dangling internal reference is worse than a
			// deprecated-shape one.
			item.ParentID = parentID.String
			if parentShortID.Valid && parentShortID.String != "" {
				item.ParentID = parentShortID.String
			}
		}
		if lastMsg.Valid {
			t := lastMsg.Time
			item.LastMessageAt = &t
		}
		if lastSeen.Valid {
			t := lastSeen.Time
			item.LastSeenAt = &t
		}
		if contextUsed.Valid {
			v := contextUsed.Int64
			item.ContextUsed = &v
		}
		item.Status = "idle"
		items = append(items, item)
	}
	return items, rows.Err()
}

// DeleteSessionIndex is the workspace-reset path: every session_index
// row for the workspace dies, and with them every phrase binding's
// subject — the #1889 ledger is cleared HERE (the retention posture
// migration 000047 records: ledger rows live as long as the
// workspace). Best-effort ordering note: the ledger clear runs FIRST
// so a mid-reset crash cannot leave phrase bindings for rows that no
// longer exist (a stale binding would shadow nothing — harmless — but
// clearing rows-first would leave a window where a re-created
// workspace id converged on dead phrases).
func (s *Service) DeleteSessionIndex(ctx context.Context, workspaceID string) error {
	if _, err := s.DB.ExecContext(ctx,
		`DELETE FROM session_phrase_ledger WHERE workspace_id = $1`, workspaceID); err != nil {
		return err
	}
	_, err := s.DB.ExecContext(ctx, `DELETE FROM session_index WHERE workspace_id = $1`, workspaceID)
	return err
}

func (s *Service) DeleteSessionTree(ctx context.Context, workspaceID, sessionID string) error {
	_, err := s.DB.ExecContext(ctx, `
		WITH RECURSIVE descendants AS (
			SELECT session_id FROM session_index
			WHERE workspace_id = $1 AND session_id = $2
			UNION ALL
			SELECT si.session_id FROM session_index si
			INNER JOIN descendants d ON si.parent_session_id = d.session_id AND si.workspace_id = $1
		)
		DELETE FROM session_index
		WHERE workspace_id = $1 AND session_id IN (SELECT session_id FROM descendants)`, workspaceID, sessionID)
	return err
}

// TombstoneSessionTree is the S4 delete commit point: ONE statement
// (so one transaction) writes a durable session_tombstones row for the
// session AND its recursive descendants and removes their session_index
// rows. The root is tombstoned even when it has no row (a late writer
// must not mint it either). Either both effects land or neither does, so
// a caller that sees nil may report the delete done. Returns the
// tombstoned session ids, in no particular order. UNION, not UNION ALL:
// a corrupted parent cycle terminates.
func (s *Service) TombstoneSessionTree(ctx context.Context, workspaceID, sessionID string) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, `
		WITH RECURSIVE descendants AS (
			SELECT session_id, short_id FROM session_index
			WHERE workspace_id = $1 AND session_id = $2
			UNION
			SELECT si.session_id, si.short_id FROM session_index si
			INNER JOIN descendants d ON si.parent_session_id = d.session_id AND si.workspace_id = $1
		),
		targets AS (
			SELECT session_id, short_id FROM descendants
			UNION ALL
			SELECT $2::text, NULL::text
			WHERE NOT EXISTS (SELECT 1 FROM descendants WHERE session_id = $2)
		),
		tombstoned AS (
			INSERT INTO session_tombstones (workspace_id, session_id, short_id)
			SELECT $1, session_id, short_id FROM targets
			ON CONFLICT (workspace_id, session_id) DO NOTHING
		),
		removed AS (
			DELETE FROM session_index
			WHERE workspace_id = $1 AND session_id IN (SELECT session_id FROM targets)
		)
		SELECT session_id FROM targets`, workspaceID, sessionID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	ids := make([]string, 0, 1)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return ids, nil
}

// TombstoneSessionRow is the registry's Reap commit point (ID1): ONE
// statement writes the durable tombstone for exactly this session and
// removes its session_index row. Unlike TombstoneSessionTree it never
// walks descendants: a reap is the reconciler's verdict on one probed
// id, and a child's row gets its own probe. Called only after a
// definitive by-id "gone" verdict (harness ids are never reused).
func (s *Service) TombstoneSessionRow(ctx context.Context, workspaceID, sessionID string) error {
	_, err := s.DB.ExecContext(ctx, `
		WITH target AS (
			SELECT $1::text AS workspace_id, $2::text AS session_id,
			       (SELECT short_id FROM session_index WHERE workspace_id = $1 AND session_id = $2) AS short_id
		),
		tombstoned AS (
			INSERT INTO session_tombstones (workspace_id, session_id, short_id)
			SELECT workspace_id, session_id, short_id FROM target
			ON CONFLICT (workspace_id, session_id) DO NOTHING
		)
		DELETE FROM session_index WHERE workspace_id = $1 AND session_id = $2`, workspaceID, sessionID)
	return err
}

// CleanTombstonedSessionRows is the reconcile pass's S4 hard-clean: it
// removes every session_index row of the workspace that is tombstoned
// (a writer that raced the delete's commit) or death-marked (a pre-S4
// #1882 tail whose row delete failed). A death-marked row is adopted as
// a tombstone in the same statement, so its id stays refused after the
// row is gone. A tombstone is a definitive "gone" (harness ids are never
// reused): no harness probe is needed. Returns the rows removed.
func (s *Service) CleanTombstonedSessionRows(ctx context.Context, workspaceID string) (int64, error) {
	res, err := s.DB.ExecContext(ctx, `
		WITH adopted AS (
			INSERT INTO session_tombstones (workspace_id, session_id, short_id, deleted_at)
			SELECT workspace_id, session_id, short_id, deleted_at FROM session_index
			WHERE workspace_id = $1 AND deleted_at IS NOT NULL
			ON CONFLICT (workspace_id, session_id) DO NOTHING
		)
		DELETE FROM session_index si
		WHERE si.workspace_id = $1
		  AND (si.deleted_at IS NOT NULL
		       OR EXISTS (SELECT 1 FROM session_tombstones st
		                  WHERE st.workspace_id = si.workspace_id AND st.session_id = si.session_id))`,
		workspaceID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// The session_index observation legs below are UPDATE-ONLY (session
// anti-entropy ID1): an observation never births a row. Each UPDATE is
// tombstone-gated in the same statement (S4), and a zero-row outcome
// answers types.ErrSessionTombstoned or types.ErrSessionUnknown
// (observeMiss) — the registry queues an unknown id for the adopter,
// which creates the row only after a by-id harness probe. The only row
// birth is EnsureSessionRegistered, behind the registry's Create.

// UpsertSessionMessage records one message on an existing row.
func (s *Service) UpsertSessionMessage(ctx context.Context, workspaceID, sessionID string, at time.Time) error {
	res, err := s.DB.ExecContext(ctx,
		`UPDATE session_index SET
		   last_message_at = $3,
		   message_count = message_count + 1,
		   updated_at = NOW()
		 WHERE workspace_id = $1 AND session_id = $2 AND `+sessionTombstoneGate, workspaceID, sessionID, at)
	return s.execObserve(ctx, workspaceID, sessionID, res, err)
}

// UpsertSessionTitle persists the session title on an existing row.
func (s *Service) UpsertSessionTitle(ctx context.Context, workspaceID, sessionID, title string) error {
	res, err := s.DB.ExecContext(ctx,
		`UPDATE session_index SET title = $3, updated_at = NOW()
		 WHERE workspace_id = $1 AND session_id = $2 AND `+sessionTombstoneGate, workspaceID, sessionID, title)
	return s.execObserve(ctx, workspaceID, sessionID, res, err)
}

// UpsertSessionContextUsed persists the prompt token count for the most recent
// LLM step in this session. Called by the API proxy on every
// adapter-declared usage event. Idempotent: concurrent writes of the same
// value are safe (both replicas receive the same event and write the same data).
func (s *Service) UpsertSessionContextUsed(ctx context.Context, workspaceID, sessionID string, contextUsed int64) error {
	res, err := s.DB.ExecContext(ctx,
		`UPDATE session_index SET context_used = $3, updated_at = NOW()
		 WHERE workspace_id = $1 AND session_id = $2 AND `+sessionTombstoneGate, workspaceID, sessionID, contextUsed)
	return s.execObserve(ctx, workspaceID, sessionID, res, err)
}

// UpsertSessionMessageCount sets a session's message_count ABSOLUTELY
// from the harness-walked ground truth (#1481, the #754 fold-in) — the
// rebuild that repairs the duplicate-event double-count the incremental
// RecordMessage path accumulates. The DISTINCT guard makes converged
// workspaces write-free: the 30s reconcile pass only touches rows
// whose count actually drifted (an unchanged row is a nil no-op).
func (s *Service) UpsertSessionMessageCount(ctx context.Context, workspaceID, sessionID string, count int) error {
	res, err := s.DB.ExecContext(ctx,
		`UPDATE session_index SET message_count = $3, updated_at = NOW()
		 WHERE workspace_id = $1 AND session_id = $2
		   AND message_count IS DISTINCT FROM $3::integer
		   AND `+sessionTombstoneGate, workspaceID, sessionID, count)
	return s.execObserve(ctx, workspaceID, sessionID, res, err)
}

// UpsertSessionParent records (or refreshes) the parent_session_id for a
// session. Used to mirror opencode subagent (subtask) parent links into the
// sidebar's session_index so the UI can render the hierarchy without
// round-tripping the agent.
//
// Idempotent: passing the same parentID is a no-op. We deliberately do not
// guard against parentID changes — opencode never re-parents a session in
// practice. A row born without its parent is the case the registry's
// Create(parent) closes at birth (ID1).
func (s *Service) UpsertSessionParent(ctx context.Context, workspaceID, sessionID, parentID string) error {
	res, err := s.DB.ExecContext(ctx,
		`UPDATE session_index SET parent_session_id = $3, updated_at = NOW()
		 WHERE workspace_id = $1 AND session_id = $2 AND `+sessionTombstoneGate, workspaceID, sessionID, parentID)
	return s.execObserve(ctx, workspaceID, sessionID, res, err)
}

// UpdateSessionLastSeen stamps last_seen_at on an existing row (PUT
// /sessions/:id/seen). An unknown or tombstoned id writes nothing.
func (s *Service) UpdateSessionLastSeen(ctx context.Context, workspaceID, sessionID string) error {
	res, err := s.DB.ExecContext(ctx,
		`UPDATE session_index SET last_seen_at = NOW(), updated_at = NOW()
		 WHERE workspace_id = $1 AND session_id = $2 AND `+sessionTombstoneGate, workspaceID, sessionID)
	return s.execObserve(ctx, workspaceID, sessionID, res, err)
}

// SetSessionArchivedStatus sets the platform-level archived marker on
// one indexed session (#1627) and cascades it over the session's
// parentID subtree (#1755): archiving a parent archives its recursive
// descendants, unarchiving releases them. Sticky via the
// archived_by_cascade marker — a descendant archived INDIVIDUALLY
// keeps that state across the parent's round-trip:
//
//   - archive(target): the target is archived individually
//     (marker=false); UNARCHIVED descendants are archived with
//     marker=true. Already-archived descendants are skipped, not
//     re-stamped — that skip is what preserves individual intent.
//   - unarchive(target): the target is released; descendants are
//     released only when cascade-held (marker=true). Pre-existing
//     archived rows read as individually held (the migration default)
//     — a cascade never releases state it did not set.
//
// Documented granularity of the single-marker design: in P→C→G, if C
// was archived individually (bringing G along cascade-held),
// unarchiving P releases G while C stays. Individual intent survives;
// cascade-of-cascade attribution does not — per-holder tracking was
// judged complexity for the edge.
//
// Update-only by design: the row must already exist — archiving an
// unindexed session ID is a caller error (404), never a phantom row
// the #1340 reconcile pass would later reap. An absent anchor yields
// an empty descendants set, so the 0-rows-affected 404 contract is
// preserved by the same statement. The CTE walks with UNION (dedupe)
// — parentID is a tree by construction, but a corrupted cycle
// terminates instead of hanging. Workspace scoping is enforced at the
// CTE anchor, the recursive member, and the outer UPDATE. Column
// references against the target are alias-qualified throughout —
// `descendants` also exposes session_id, and PostgreSQL gives the
// UPDATE target no precedence over FROM items (SQLSTATE 42702). The
// unarchive gate checks archived_by_cascade without an explicit
// si.archived: the marker invariant (cascade-held ⟹ archived) holds
// through every write path — archive stamps both together, and any
// release clears both.
func (s *Service) SetSessionArchivedStatus(ctx context.Context, workspaceID, sessionID string, archived bool) error {
	tag, err := s.DB.ExecContext(ctx, `
		WITH RECURSIVE descendants AS (
			SELECT session_id FROM session_index
			WHERE workspace_id = $1 AND session_id = $2
			UNION
			SELECT si.session_id FROM session_index si
			INNER JOIN descendants d ON si.parent_session_id = d.session_id AND si.workspace_id = $1
		)
		UPDATE session_index si
		SET archived = $3,
		    archived_by_cascade = $3 AND si.session_id <> $2,
		    updated_at = NOW()
		FROM descendants d
		WHERE si.workspace_id = $1
		  AND si.session_id = d.session_id
		  AND (
		    si.session_id = $2
		    OR ($3 AND NOT si.archived)
		    OR (NOT $3 AND si.archived_by_cascade)
		  )`, workspaceID, sessionID, archived)
	if err != nil {
		return err
	}
	n, err := tag.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return apierrors.NewNotFoundError("session", sessionID, nil)
	}
	return nil
}

// IsSessionArchived reports the platform-level archived marker. An
// absent row reads as NOT archived: the index is event-fed and can lag
// (#1452), so an unindexed session must never be locked out of chat.
func (s *Service) IsSessionArchived(ctx context.Context, workspaceID, sessionID string) (bool, error) {
	var archived bool
	err := s.DB.QueryRowContext(ctx,
		`SELECT archived FROM session_index WHERE workspace_id = $1 AND session_id = $2`,
		workspaceID, sessionID).Scan(&archived)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return archived, nil
}

// BeginTx starts a new database transaction. Used by handlers that need
// multi-statement atomicity (e.g., AgentReloadHandler's SELECT FOR UPDATE + UPSERT).
func (s *Service) BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error) {
	return s.DB.BeginTx(ctx, opts)
}

// MarkCredentialChanged flips a workspace into "credentials staged, reload needed" state.
// Uses a single auto-commit UPSERT (no external transaction parameter) because
// the binding write (PgSecretStore, pgxpool) and this write (*sql.DB) use
// incompatible connection pools — cross-pool transactions are impossible.
func (s *Service) MarkCredentialChanged(ctx context.Context, workspaceID string) error {
	_, err := s.DB.ExecContext(ctx, `
		INSERT INTO workspace_agent_state
			(workspace_id, last_credential_changed_at, pending_refresh, updated_at)
		VALUES ($1, NOW(), TRUE, NOW())
		ON CONFLICT (workspace_id) DO UPDATE SET
			last_credential_changed_at = NOW(),
			pending_refresh = TRUE,
			updated_at = NOW()
	`, workspaceID)
	if err != nil {
		return fmt.Errorf("mark credential changed: %w", err)
	}
	return nil
}

// GetLastCredentialChangedAt returns the most recent credential-changed
// timestamp for the workspace, or the zero time if no row exists.
func (s *Service) GetLastCredentialChangedAt(ctx context.Context, workspaceID string) (time.Time, error) {
	var t time.Time
	err := s.DB.QueryRowContext(ctx,
		`SELECT COALESCE(last_credential_changed_at, '1970-01-01') FROM workspace_agent_state WHERE workspace_id = $1`,
		workspaceID,
	).Scan(&t)
	if err == sql.ErrNoRows {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("get last credential changed at: %w", err)
	}
	return t, nil
}

// MarkAgentReloaded clears pending_refresh after a successful dispose.
// Uses SELECT FOR UPDATE to serialize against concurrent MarkCredentialChanged.
// priorChangedAt is captured BEFORE dispose; if a new credential was staged
// during the dispose window, pending_refresh stays true.
// Returns the DB-clock timestamp written to last_agent_disposed_at.
func (s *Service) MarkAgentReloaded(ctx context.Context, tx *sql.Tx, workspaceID string, priorChangedAt time.Time) (time.Time, error) {
	var currentChangedAt time.Time
	err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(last_credential_changed_at, '1970-01-01')
		 FROM workspace_agent_state
		 WHERE workspace_id = $1
		 FOR UPDATE`,
		workspaceID,
	).Scan(&currentChangedAt)
	if err == sql.ErrNoRows {
		return time.Time{}, apierrors.ErrNoAgentStateRow
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("lock workspace_agent_state: %w", err)
	}

	// pending_refresh stays true if a credential was staged during dispose window.
	newPendingRefresh := currentChangedAt.After(priorChangedAt)

	var disposedAt time.Time
	err = tx.QueryRowContext(ctx, `
		INSERT INTO workspace_agent_state
			(workspace_id, last_agent_disposed_at, pending_refresh, updated_at)
		VALUES ($1, NOW(), $2, NOW())
		ON CONFLICT (workspace_id) DO UPDATE SET
			last_agent_disposed_at = NOW(),
			pending_refresh = $2,
			updated_at = NOW()
		RETURNING last_agent_disposed_at
	`, workspaceID, newPendingRefresh).Scan(&disposedAt)
	if err != nil {
		return time.Time{}, fmt.Errorf("mark agent reloaded: %w", err)
	}
	return disposedAt, nil
}

// (worklog 0591: removed GetLastSeenPodIdentity, UpsertLastSeenPodIdentity,
// MarkPodIdentityTransition, ClearPendingRefreshAfterAutoPush. The
// pod-identity-transition detection approach from #494 was replaced with
// a watcher-driven, agentd-signal-based auto-push in
// the watcher-driven push service (worklog 0591, removed by US-70.5). The
// workspace_agent_state.last_seen_pod_name and last_seen_pod_start_time
// columns are dropped via migration 000006.)

// ListPendingReloadWorkspaces returns workspaces with pending_refresh=TRUE for the given user.
func (s *Service) ListPendingReloadWorkspaces(ctx context.Context, userID string) ([]*types.WorkspaceMetadata, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT w.id, w.user_id, w.name, w.runtime, w.storage_size, w.image_tag, w.agent_version,
		       w.created_at, w.updated_at,
		       COALESCE(w.default_model, '') AS default_model,
		       TRUE AS agent_needs_refresh,
		       s.last_credential_changed_at AS credentials_pending_since
		FROM workspaces w
		JOIN workspace_agent_state s ON s.workspace_id = w.id
		WHERE w.user_id = $1
		  AND w.deleted_at IS NULL
		  AND s.pending_refresh = TRUE
		ORDER BY w.created_at DESC
	`, userID)
	if err != nil {
		return nil, fmt.Errorf("list pending reload workspaces: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var items []*types.WorkspaceMetadata
	for rows.Next() {
		var ws types.WorkspaceMetadata
		if err := rows.Scan(
			&ws.ID, &ws.UserID, &ws.Name, &ws.Runtime,
			&ws.StorageSize, &ws.ImageTag, &ws.AgentVersion,
			&ws.CreatedAt, &ws.UpdatedAt,
			&ws.DefaultModel,
			&ws.AgentNeedsRefresh, &ws.CredentialsPendingSince,
		); err != nil {
			return nil, fmt.Errorf("scan pending reload workspace: %w", err)
		}
		items = append(items, &ws)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate pending reload workspaces: %w", err)
	}
	return items, nil
}

func toNullableStringArray(s []string) interface{} {
	if len(s) == 0 {
		return nil
	}
	return pgarray.New(s)
}

func (s *Service) ListAllWorkspaceOwners(ctx context.Context) (map[string]string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, user_id FROM workspaces WHERE deleted_at IS NULL`)
	if err != nil {
		return nil, fmt.Errorf("failed to list workspace owners: %w", err)
	}
	defer func() { _ = rows.Close() }()

	result := make(map[string]string)
	for rows.Next() {
		var id, userID string
		if err := rows.Scan(&id, &userID); err != nil {
			return nil, fmt.Errorf("failed to scan workspace owner: %w", err)
		}
		result[id] = userID
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rows iteration error: %w", err)
	}
	return result, nil
}

type WorkspaceBillingRecord struct {
	ID          string
	UserID      string
	StorageSize string
}

func (s *Service) ListAllWorkspacesForBilling(ctx context.Context) ([]WorkspaceBillingRecord, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, user_id, storage_size FROM workspaces WHERE deleted_at IS NULL`)
	if err != nil {
		return nil, fmt.Errorf("failed to list workspaces for billing: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var records []WorkspaceBillingRecord
	for rows.Next() {
		var r WorkspaceBillingRecord
		if err := rows.Scan(&r.ID, &r.UserID, &r.StorageSize); err != nil {
			return nil, fmt.Errorf("failed to scan workspace billing record: %w", err)
		}
		records = append(records, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rows iteration error: %w", err)
	}
	return records, nil
}
