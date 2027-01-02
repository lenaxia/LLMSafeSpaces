// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package interfaces

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"

	k8sinterfaces "github.com/lenaxia/llmsafespaces/pkg/interfaces"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

type SessionManager interface {
	CreateSession(userID, workspaceID string, conn types.WSConnection) (*types.Session, error)
	GetSession(sessionID string) (*types.Session, error)
	CloseSession(sessionID string)
	SetCancellationFunc(sessionID, executionID string, cancel context.CancelFunc)
	CancelExecution(sessionID, executionID string) bool
	Start() error
	Stop() error
}

type AuthService interface {
	GetUserID(c *gin.Context) string
	CheckResourceAccess(userID, resourceType, resourceID, action string) bool
	GenerateToken(userID string) (string, error)
	ValidateToken(ctx context.Context, token string) (string, error)
	// RevokeToken adds the JWT token to the revocation cache so subsequent
	// ValidateToken calls reject it. Used by /auth/logout to invalidate
	// the active session (G18, Epic 17). Implementations must be safe to
	// call with an empty token (return nil) and with non-JWT inputs (the
	// caller filters out API-key-shaped tokens before calling).
	RevokeToken(ctx context.Context, token string) error
	// MarkUserSuspended writes a per-user revocation marker so the auth
	// middleware rejects the user's existing JWTs/API keys immediately,
	// without a DB round-trip and during a DB outage (F4, US-43.19). Called
	// by the platform-admin SuspendUser endpoint.
	MarkUserSuspended(ctx context.Context, userID string) error
	// ClearUserSuspended removes the marker so an unsuspended user's existing
	// tokens work again without waiting for the marker TTL (F4).
	ClearUserSuspended(ctx context.Context, userID string) error
	AuthenticateAPIKey(ctx context.Context, apiKey string) (string, error)
	Register(ctx context.Context, req types.RegisterRequest) (*types.AuthResponse, error)
	Login(ctx context.Context, req types.LoginRequest) (*types.AuthResponse, error)
	CreateAPIKey(ctx context.Context, userID string, req types.CreateAPIKeyRequest, sessionID string, matchedSigningKey []byte) (*types.APIKey, error)
	ListAPIKeys(ctx context.Context, userID string) ([]*types.APIKey, error)
	DeleteAPIKey(ctx context.Context, userID, keyID string) error
	AuthMiddleware() gin.HandlerFunc
	// OptionalAuthMiddleware sets userID in context when a valid token is
	// present but never aborts — handlers must check userID themselves.
	OptionalAuthMiddleware() gin.HandlerFunc
	Start() error
	Stop() error
}

type DatabaseService interface {
	GetUser(ctx context.Context, userID string) (*types.User, error)
	GetUserByEmail(ctx context.Context, email string) (*types.User, error)
	CreateUser(ctx context.Context, user *types.User) error
	UpdateUser(ctx context.Context, userID string, updates types.UserUpdates) error
	DeleteUser(ctx context.Context, userID string) error
	CountUsers(ctx context.Context) (int, error)
	// SetUserStatus sets the authoritative operational status of a user
	// (D19): 'suspended' blocks across all contexts, 'active' restores.
	SetUserStatus(ctx context.Context, userID string, status types.UserStatus) error
	GetUserByAPIKey(ctx context.Context, apiKey string) (*types.User, error)
	CreateAPIKey(ctx context.Context, apiKey *types.APIKey) error
	ListAPIKeys(ctx context.Context, userID string) ([]*types.APIKey, error)
	GetAPIKey(ctx context.Context, userID, keyID string) (*types.APIKey, error)
	DeleteAPIKey(ctx context.Context, userID, keyID string) error
	GetAPIKeyRecordByHash(ctx context.Context, keyHash string) (*types.APIKey, error)
	UpdateAPIKeyDEK(ctx context.Context, keyID string, wrappedDEK, kekSalt []byte, synced bool) error
	ListAPIKeysWithDecrypt(ctx context.Context, userID string) ([]*types.APIKey, error)
	GetWorkspace(ctx context.Context, workspaceID string) (*types.WorkspaceMetadata, error)
	CreateWorkspace(ctx context.Context, workspace *types.WorkspaceMetadata) error
	UpdateWorkspace(ctx context.Context, workspaceID string, updates types.WorkspaceUpdates) error
	DeleteWorkspace(ctx context.Context, workspaceID string) error
	ListWorkspaces(ctx context.Context, userID string, limit, offset int) ([]*types.WorkspaceMetadata, *types.PaginationMetadata, error)
	CountWorkspacesByUserAndOrg(ctx context.Context, userID, orgID string) (int, error)
	CountActiveWorkspacesByUserAndOrg(ctx context.Context, userID, orgID string) (int, error)
	SyncWorkspaceVersionInfo(ctx context.Context, workspaceID, imageTag, agentVersion string)
	MarkWorkspaceDeleted(ctx context.Context, workspaceID string)
	CheckPermission(ctx context.Context, userID, resourceType, resourceID, action string) (bool, error)
	CheckResourceOwnership(ctx context.Context, userID, resourceType, resourceID string) (bool, error)
	ListSessionIndex(ctx context.Context, workspaceID string) ([]types.SessionListItem, error)
	// CountTopLevelSessions is the top-level quota's count source:
	// every non-deleted TOP-LEVEL index row of the user's own sessions
	// (parent_session_id IS NULL and no worker/routine/workflow origin
	// mark — those classes ride their own caps, S8) — active AND
	// archived counted, the user's explicit delete excluded. Same WHERE
	// shape as ListSessionIndex minus the payload.
	CountTopLevelSessions(ctx context.Context, workspaceID string) (int, error)
	// InsertSessionAlert appends one escalation record. facts (nil-able,
	// #2047) is persisted as the row's JSON payload — the worker_silent
	// arm's task facts (task short id, project, lease state) ride the
	// same append path as the D6 busy escalation.
	InsertSessionAlert(ctx context.Context, workspaceID, sessionID, alert string, oldestBusySeconds int, facts map[string]string) error
	ListSessionAlerts(ctx context.Context, workspaceID string, limit int) ([]types.SessionAlert, error)
	// ResolveSessionAlerts sets resolved_at on every unresolved alert
	// for the workspace and returns the number resolved.
	ResolveSessionAlerts(ctx context.Context, workspaceID string) (int64, error)
	// ResolveSessionAlertsForSession sets resolved_at on the workspace's
	// unresolved alerts for ONE session (#2047: worker_silent is
	// session-scoped — one recovered worker resolves only their own
	// row, never a sibling silent worker's).
	ResolveSessionAlertsForSession(ctx context.Context, workspaceID, sessionID string) (int64, error)
	// ResolveStaleSessionAlerts resolves unresolved alerts older than
	// the cutoff (read-side heal for lost resolution authority).
	ResolveStaleSessionAlerts(ctx context.Context, workspaceID string, before time.Time) (int64, error)
	DeleteSessionIndex(ctx context.Context, workspaceID string) error
	DeleteSessionTree(ctx context.Context, workspaceID, sessionID string) error
	// TombstoneSessionTree is the S4 delete commit point: durable
	// session_tombstones rows for the session + descendants and the
	// removal of their index rows, in one transaction. Returns the
	// tombstoned ids.
	TombstoneSessionTree(ctx context.Context, workspaceID, sessionID string) ([]string, error)
	// TombstoneSessionRow is the registry's Reap commit point (ID1): the
	// durable tombstone for exactly one session and the removal of its
	// row, in one statement (no descendant walk).
	TombstoneSessionRow(ctx context.Context, workspaceID, sessionID string) error
	// CleanTombstonedSessionRows hard-cleans the workspace's tombstoned
	// or death-marked index rows (the reconcile pass's S4 step).
	CleanTombstonedSessionRows(ctx context.Context, workspaceID string) (int64, error)
	// The session observation legs are UPDATE-ONLY (ID1): they never
	// birth a row. An unknown id answers types.ErrSessionUnknown, a
	// tombstoned id types.ErrSessionTombstoned.
	UpsertSessionMessage(ctx context.Context, workspaceID, sessionID string, at time.Time) error
	UpsertSessionTitle(ctx context.Context, workspaceID, sessionID, title string) error
	UpsertSessionMessageCount(ctx context.Context, workspaceID, sessionID string, count int) error
	UpsertSessionParent(ctx context.Context, workspaceID, sessionID, parentID string) error
	UpsertSessionContextUsed(ctx context.Context, workspaceID, sessionID string, contextUsed int64) error
	UpdateSessionLastSeen(ctx context.Context, workspaceID, sessionID string) error
	SetSessionArchivedStatus(ctx context.Context, workspaceID, sessionID string, archived bool) error
	IsSessionArchived(ctx context.Context, workspaceID, sessionID string) (bool, error)
	// EnsureWorkspacePhraseRegistered mints/persists a workspace's
	// #1757 phrase id (2 words + 1 digit, fleet-unique, idempotent).
	EnsureWorkspacePhraseRegistered(ctx context.Context, workspaceID string) (string, error)
	// FindWorkspaceIDByPhrase resolves a workspace phrase to the UUID
	// ("" when absent). FindWorkspaceIDByName resolves a NAME
	// unambiguously for the #1757 input-deprecation window ("" on
	// absent OR ambiguous — names are caller-owned).
	FindWorkspaceIDByPhrase(ctx context.Context, phrase string) (string, error)
	FindWorkspaceIDByName(ctx context.Context, userID, name string) (string, error)
	// EnsureSessionRegistered is design 0066's single registration seam
	// and the registry's ONE row birth (ID1): mint-and-persist the short
	// id (retrying on (workspace_id, short_id) uniqueness violation) with
	// the birth's parent in the same statement, or return the surviving
	// row's existing short id. Called only by the registry's Create
	// (sessionindex), which demands existence evidence first.
	EnsureSessionRegistered(ctx context.Context, workspaceID, sessionID string, birth types.SessionBirth) (string, error)
	// EnsureSessionPhrase is the update-only phrase read (ID1): the short
	// id of an existing untombstoned row (filling a NULL one in place);
	// never inserts. types.ErrSessionUnknown / ErrSessionTombstoned.
	EnsureSessionPhrase(ctx context.Context, workspaceID, sessionID string) (string, error)
	// FindSessionByShortID resolves a case-insensitive short id to the
	// canonical harness session id within one workspace ("" when absent).
	FindSessionByShortID(ctx context.Context, workspaceID, shortID string) (string, error)
	// FindSessionsByAlias returns the workspace's sessions whose
	// casefolded+trimmed title equals the alias (0..n rows — more than
	// one is the ambiguity the resolution layer must refuse).
	FindSessionsByAlias(ctx context.Context, workspaceID, alias string) ([]types.SessionListItem, error)
	// ListWorkspaceIDsByOwner feeds the cross-workspace suggestion
	// scope (design 0066 §4.6): the workspace ids the user can already
	// list — suggestions never reveal more than that set.
	ListWorkspaceIDsByOwner(ctx context.Context, userID string) ([]string, error)
	// FindRefCandidatesAcrossWorkspaces exact-matches a ref (short id
	// case-insensitive, harness id byte-equal, alias casefolded) across
	// the given workspaces — the wrong-workspace did-you-mean.
	FindRefCandidatesAcrossWorkspaces(ctx context.Context, workspaceIDs []string, ref string) ([]types.SessionListItem, error)
	ListAllWorkspaceOwners(ctx context.Context) (map[string]string, error)
	Ping(ctx context.Context) error
	Start() error
	Stop() error
}

type CacheService interface {
	Get(ctx context.Context, key string) (string, error)
	Set(ctx context.Context, key string, value string, expiration time.Duration) error
	SetNX(ctx context.Context, key string, value string, expiration time.Duration) (bool, error)
	Incr(ctx context.Context, key string, expiration time.Duration) (int64, error)
	Delete(ctx context.Context, key string) error
	DeleteByPrefix(ctx context.Context, prefix string) error
	GetObject(ctx context.Context, key string, value interface{}) error
	SetObject(ctx context.Context, key string, value interface{}, expiration time.Duration) error
	GetSession(ctx context.Context, sessionID string) (*types.CachedSession, error)
	SetSession(ctx context.Context, sessionID string, session types.CachedSession, expiration time.Duration) error
	DeleteSession(ctx context.Context, sessionID string) error
	Ping(ctx context.Context) error
	Start() error
	Stop() error
}

type RateLimiterService interface {
	Increment(ctx context.Context, key string, value int64, expiration time.Duration) (int64, error)
	AddToWindow(ctx context.Context, key string, timestamp int64, member string, expiration time.Duration) error
	RemoveFromWindow(ctx context.Context, key string, cutoff int64) error
	CountInWindow(ctx context.Context, key string, min, max int64) (int, error)
	GetWindowEntries(ctx context.Context, key string, start, stop int) ([]string, error)
	GetTTL(ctx context.Context, key string) (time.Duration, error)
	Allow(key string, rate float64, burst int) bool
	Start() error
	Stop() error
}

type MetricsService interface {
	RecordRequest(method, path string, status int, duration time.Duration, size int)
	RecordError(errorType, endpoint, code string)
	IncrementActiveConnections(connType string, userID string)
	DecrementActiveConnections(connType string, userID string)
	RecordResourceUsage(workspaceID string, cpu float64, memoryBytes int64)
	Start() error
	Stop() error
}

type WorkspaceService interface {
	CreateWorkspace(ctx context.Context, userID string, req types.CreateWorkspaceRequest) (*types.Workspace, error)
	GetWorkspace(ctx context.Context, userID, workspaceID string) (*types.Workspace, error)
	ResolveWorkspace(ctx context.Context, workspaceID string) (*types.WorkspaceMetadata, error)
	CheckOwnership(ctx context.Context, userID string, meta *types.WorkspaceMetadata) error
	ListWorkspaces(ctx context.Context, userID string, opts types.ListOptions) (*types.WorkspaceListResult, error)
	DeleteWorkspace(ctx context.Context, userID, workspaceID string) error
	SuspendWorkspace(ctx context.Context, userID, workspaceID string) error
	RestartWorkspace(ctx context.Context, userID, workspaceID string) error
	RefreshWorkspaceCompute(ctx context.Context, userID, workspaceID string) (*types.RefreshWorkspaceResult, error)
	// GetWorkspaceResources / UpdateWorkspaceResources are GET/PATCH
	// /workspaces/:id/resources (explicit workspace limits): the
	// per-workspace guaranteed + maximum CPU/memory, bounded by the
	// cluster caps, applied on the next pod rebuild, audit-logged.
	GetWorkspaceResources(ctx context.Context, userID, workspaceID string) (*types.WorkspaceResourcesResult, error)
	UpdateWorkspaceResources(ctx context.Context, userID, workspaceID string, req types.UpdateWorkspaceResourcesRequest) (*types.WorkspaceResourcesResult, error)
	// UpdateWorkspace is PATCH /workspaces/:id: the online, grow-only
	// storage grow (spec.storage.size + the storage_size column), bounded
	// by the platform cap clamped to the namespace PVC LimitRange max.
	UpdateWorkspace(ctx context.Context, userID, workspaceID string, req types.UpdateWorkspaceRequest) (*types.WorkspaceStorageResult, error)
	GetWorkspaceStatus(ctx context.Context, userID, workspaceID string) (*types.WorkspaceStatusResult, error)
	ActivateWorkspace(ctx context.Context, userID, workspaceID string) (*types.ActivateWorkspaceResponse, error)
	// EnsureSession's harness param is the bind-once first-session
	// binding (owner ruling 2026-11-16): the frontend picker's submit
	// on an unbound workspace — omitted binds the bound harness, or
	// opencode (the non-interactive default) when still unbound; a
	// mismatch on a bound workspace is a 409 harness_immutable.
	EnsureSession(ctx context.Context, userID, workspaceID, harness string) (*types.EnsureSessionResponse, error)
	// BindWorkspaceHarness is PUT /workspaces/:id/harness — the
	// explicit bind-while-null (idempotent same-value 200 on a bound
	// workspace; 409 harness_immutable on any other value; there is
	// no switch or recreate path).
	BindWorkspaceHarness(ctx context.Context, userID, workspaceID, harness string) (*types.BindHarnessResult, error)
	ListWorkspaceSessions(ctx context.Context, userID, workspaceID string) ([]types.SessionListItem, error)
	RenameSession(ctx context.Context, userID, workspaceID, sessionID, title string) error
	MarkSessionSeen(ctx context.Context, userID, workspaceID, sessionID string) error
	SetSessionArchived(ctx context.Context, userID, workspaceID, sessionID string, archived bool) error
	RenameWorkspace(ctx context.Context, userID, workspaceID, name string) error
	SetDevPreview(ctx context.Context, userID, workspaceID string, enabled bool) error
	Start() error
	Stop() error
}

type SessionIndexService interface {
	RecordMessage(workspaceID, sessionID, title string, at time.Time)
	ListByWorkspace(ctx context.Context, workspaceID string) ([]types.SessionListItem, error)
	DeleteByWorkspace(ctx context.Context, workspaceID string) error
	// Create is the registry's one row birth (session anti-entropy ID1):
	// existence-checked (birth.Evidence is required —
	// types.ErrNoExistenceEvidence otherwise), tombstone-gated in the
	// birth statement (types.ErrSessionTombstoned), with the parent link
	// written at birth. Returns the short id.
	Create(ctx context.Context, workspaceID, sessionID string, birth types.SessionBirth) (string, error)
	// Observe is the registry's update-only identity read (ID1): the
	// short id of an existing row, never a new one. An unknown id is
	// queued for the adopter (a by-id harness probe, then Create) and
	// answers ""; a tombstoned id answers "".
	Observe(ctx context.Context, workspaceID, sessionID string) string
	// Reap is the reconciler's state transition for a session whose
	// by-id probe answered definitively gone (ID1): the durable tombstone
	// for that one session and the removal of its row, then the
	// register-LRU eviction. Every confirmed harness death the
	// reconciler acts on leaves a tombstone.
	Reap(ctx context.Context, workspaceID, sessionID string) error
	// TombstoneSession is the S4 delete commit point: durable
	// session_tombstones rows for the session (+ descendants) and the
	// removal of their index rows in one transaction, then the
	// register-LRU eviction. nil means the tombstone is durable; every
	// row-creating writer refuses a tombstoned id from then on.
	TombstoneSession(ctx context.Context, workspaceID, sessionID string) error
	// CleanTombstoned hard-cleans the workspace's tombstoned (and legacy
	// death-marked) index rows — the reconcile pass's S4 step.
	CleanTombstoned(ctx context.Context, workspaceID string) (int64, error)
	// The field writers below are the registry's update-only Observe
	// legs (ID1): an unknown id writes nothing, answers
	// types.ErrSessionUnknown and is queued for the adopter; a
	// tombstoned id answers types.ErrSessionTombstoned.
	UpsertTitle(ctx context.Context, workspaceID, sessionID, title string) error
	// RebuildMessageCount sets a session's count ABSOLUTELY from the
	// harness-walked ground truth (#1481) — the reconcile repair for the
	// incremental path's duplicate-event double-count.
	RebuildMessageCount(ctx context.Context, workspaceID, sessionID string, count int) error
	UpsertParent(ctx context.Context, workspaceID, sessionID, parentID string) error
	UpsertContextUsed(ctx context.Context, workspaceID, sessionID string, contextUsed int64) error
	UpdateLastSeen(ctx context.Context, workspaceID, sessionID string) error
	SetArchived(ctx context.Context, workspaceID, sessionID string, archived bool) error
	IsArchived(ctx context.Context, workspaceID, sessionID string) (bool, error)
	// CountTopLevelSessions is the top-level quota's count source (the
	// owner's 2026-12-21 ruling): the workspace's TOP-LEVEL session
	// rows (parent_session_id IS NULL and no worker/routine/workflow
	// origin mark — the children, workers and routines ride their own
	// caps, S8) — active AND archived counted (the archive is a state,
	// not a deletion; archiving never frees capacity), user-deleted
	// excluded (the delete is the explicit "gone"). The creation gate
	// refuses at 75; freeing room means deleting sessions.
	CountTopLevelSessions(ctx context.Context, workspaceID string) (int, error)
	// ResolveShortID is the READ-ONLY seam (#1817 piece 3): returns the
	// registered short id WITHOUT minting (LRU-only, no DB write) — the
	// delete tail uses it so the `deleted` clear does not resurrect a
	// deleted session's row. "" when unknown (the caller passes the
	// harness id through — never worse).
	ResolveShortID(workspaceID, sessionID string) string
	Start() error
	Stop() error
}

// SessionOrphanStore is the kept-for-operator bookkeeping (session
// anti-entropy S5): history-bearing index rows whose session the
// reconcile pass's by-ID probe confirmed gone. Optional: a session
// index without it keeps the pre-S5 behavior (kept rows counted,
// never listed). Every method is keyed by the harness session id.
type SessionOrphanStore interface {
	// ListSessionOrphanState returns the rows that carry any orphan
	// bookkeeping (confirmations > 0 or orphaned).
	ListSessionOrphanState(ctx context.Context, workspaceID string) (map[string]types.SessionOrphanState, error)
	// RecordSessionOrphanConfirmation counts one definitive not-found
	// verdict; at threshold the row is orphaned (the return value).
	RecordSessionOrphanConfirmation(ctx context.Context, workspaceID, sessionID string, threshold int) (bool, error)
	// ClearSessionOrphan resets the bookkeeping (the session was seen live).
	ClearSessionOrphan(ctx context.Context, workspaceID, sessionID string) error
	// ListOrphanedSessions returns the orphaned rows (oldest first).
	ListOrphanedSessions(ctx context.Context, workspaceID string) ([]types.SessionListItem, error)
}

// SessionAlertsService persists D6 (#998) escalations so hung-session
// alerts survive SSE disconnects and remain queryable by workflow
// surfaces (GET /workspaces/:id/alerts).
type SessionAlertsService interface {
	RecordAlert(workspaceID, sessionID, alert string, oldestBusySeconds int)
	// RecordTaskAlert appends one alert carrying task facts in its
	// persisted payload (#2047 worker_silent: task short id, project,
	// lease state) — non-blocking like RecordAlert.
	RecordTaskAlert(workspaceID, sessionID, alert string, oldestBusySeconds int, facts map[string]string)
	// ResolveWorkspace marks all of a workspace's unresolved alerts
	// resolved (the D6 sweep observed the hang end, or the workspace
	// left Active while alerted — proxy_events.go's watch hook).
	// #2047: scoped AWAY from worker_silent rows — that class's
	// resolution authority is session-scoped (ResolveSession), so a
	// recovered busy session never flips a still-silent sibling
	// worker's row.
	// Non-blocking like RecordAlert (bounded queue + drainer).
	ResolveWorkspace(workspaceID string)
	// ResolveSession marks ONE session's unresolved alerts resolved
	// (#2047: the worker_silent resolution is session-scoped — a
	// resumed worker clears their own alert, never a sibling's).
	// Non-blocking like RecordAlert.
	ResolveSession(workspaceID, sessionID string)
	ListByWorkspace(ctx context.Context, workspaceID string, limit int) ([]types.SessionAlert, error)
	Start() error
	Stop() error
}

type MeteringService interface {
	Record(event types.UsageEvent)
	RecordLifecycleEvent(ctx context.Context, workspaceID, ownerID string, ownerType types.OwnerType, fromPhase, toPhase, resourceTier string, eventTime time.Time) error
	GetUsage(ctx context.Context, owner types.BillingOwner, from, to time.Time) (*types.UsageReport, error)
	GetUsageByWorkspace(ctx context.Context, owner types.BillingOwner, workspaceID string, from, to time.Time) (*types.UsageReport, error)
	GetQuotaStatus(ctx context.Context, owner types.BillingOwner) ([]types.QuotaStatus, error)
	CheckQuota(ctx context.Context, owner types.BillingOwner, eventType string) (allowed bool, remaining int64, err error)
	ReserveQuota(ctx context.Context, owner types.BillingOwner, eventType string, quantity int64) (allowed bool, remaining int64, err error)
	ExportUsage(ctx context.Context) (int, error)
	Start() error
	Stop() error
}

// MeteringRecorder is the subset of MeteringService that record-only
// consumers depend on (middleware, proxy event handlers, inference-token
// trackers). ISP-extracted (US-46.7) so these consumers don't depend on
// query/export methods they never call.
type MeteringRecorder interface {
	Record(event types.UsageEvent)
	RecordLifecycleEvent(ctx context.Context, workspaceID, ownerID string, ownerType types.OwnerType, fromPhase, toPhase, resourceTier string, eventTime time.Time) error
}

// SettingsReader is the read-only subset of settings.InstanceService.
// 6 consumers (router, workspace_service, auth, rate_limit, max_active)
// only call Get* methods — they never Set. ISP-extracted (US-46.7).
type SettingsReader interface {
	GetBool(ctx context.Context, key string) (bool, error)
	GetInt(ctx context.Context, key string) (int, error)
	GetString(ctx context.Context, key string) (string, error)
	GetStrings(ctx context.Context, key string) ([]string, error)
}

// WorkspacePasswordProvider retrieves the opencode workspace password for
// Basic auth. Replaces the prior function-typed injection (US-46.11).
type WorkspacePasswordProvider interface {
	WorkspacePassword(ctx context.Context, workspaceID string) (string, error)
}

// PasswordFunc adapts a plain function to WorkspacePasswordProvider.
type PasswordFunc func(ctx context.Context, workspaceID string) (string, error)

func (f PasswordFunc) WorkspacePassword(ctx context.Context, workspaceID string) (string, error) {
	return f(ctx, workspaceID)
}

type Services interface {
	GetAuth() AuthService
	GetDatabase() DatabaseService
	GetCache() CacheService
	GetMetrics() MetricsService
	GetWorkspace() WorkspaceService
	GetRateLimiter() RateLimiterService
	GetMetering() MeteringService
}

type KubernetesClient = k8sinterfaces.KubernetesClient
type LLMSafespacesV1Interface = k8sinterfaces.LLMSafespacesV1Interface
type RuntimeEnvironmentInterface = k8sinterfaces.RuntimeEnvironmentInterface
type WorkspaceInterface = k8sinterfaces.WorkspaceInterface
