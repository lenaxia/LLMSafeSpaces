// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package server

// router_run_scope_integration_test.go: PR #2649 (tsk-tinted-pamphlet-
// refrains), review r1 test-integrity finding. The /me/runs/:runId
// owner check (WorkflowsHandler.authorizeRun: GetWorkflowRun →
// GetWorkflowPolicy → owner match / IsOrgAdmin) and the invitation
// decline invitee check, pinned through the PRODUCTION NewRouter route
// table over the REAL stores against Postgres:
//
//   - workflows.Store (pgx) for runs and owner resolution;
//   - database.PgOrgStore (database/sql) as the org-admin checker, wired
//     with SetOrgAdminChecker exactly as app.go wires it, and as the
//     invitation store.
//
// The auth middleware is the router_board_config stand-in (Bearer
// <userID> → the userID context key, no header → 401): the JWT
// machinery is the auth service's own test surface.
//
// Every arm asserts the persisted state after the call, so "refused"
// means the row did not change, not only that the status code matched.

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" database/sql driver
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/handlers"
	apilogger "github.com/lenaxia/llmsafespaces/api/internal/logger"
	imocks "github.com/lenaxia/llmsafespaces/api/internal/mocks"
	"github.com/lenaxia/llmsafespaces/api/internal/services/database"
	"github.com/lenaxia/llmsafespaces/pkg/types"
	wf "github.com/lenaxia/llmsafespaces/pkg/workflows"
)

// ctxUserID is the production GetUserID contract (the userID context
// key the auth middleware sets).
type ctxUserID struct{}

func (ctxUserID) GetUserID(c *gin.Context) string { return c.GetString("userID") }

// invitationTokenHash is the stored token_hash format
// (handlers.hashToken: base64(sha256(token))).
func invitationTokenHash(token string) string {
	h := sha256.Sum256([]byte(token))
	return base64.StdEncoding.EncodeToString(h[:])
}

func TestIntegrationRouterRunScope(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	// When the lane sets TEST_DATABASE_URL (secrets-integration.yml), an
	// unreachable database is a lane failure, not a skip: a silent skip
	// would turn this pin into a green no-op.
	explicit := dsn != ""
	if !explicit {
		dsn = "postgres://postgres:testpass@localhost:5433/llmsafespaces_test?sslmode=disable"
	}
	skipOrFail := func(err error) {
		if explicit {
			t.Fatalf("TEST_DATABASE_URL set but Postgres unusable: %v", err)
		}
		t.Skipf("Skipping PG integration test: %v", err)
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		skipOrFail(err)
	}
	if err := pool.Ping(ctx); err != nil {
		skipOrFail(err)
	}
	t.Cleanup(pool.Close)
	sqlDB, err := sql.Open("pgx", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })

	// Per-run ids: the server package's integration suites share the
	// database, so nothing here truncates shared tables.
	sfx := uuid.New().String()[:8]
	owner, stranger, admin, member, invitee := "rs-owner-"+sfx, "rs-stranger-"+sfx, "rs-admin-"+sfx, "rs-member-"+sfx, "rs-invitee-"+sfx
	for _, u := range []string{owner, stranger, admin, member, invitee} {
		_, err := pool.Exec(ctx, `
			INSERT INTO users (id, username, email, password_hash, active, role)
			VALUES ($1::text, $1::text, $1::text || '@example.com', 'hash', true, 'user')`, u)
		require.NoError(t, err, "seed user %s", u)
	}
	var wsID string
	require.NoError(t, pool.QueryRow(ctx, `
		INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		VALUES (gen_random_uuid(), $1, 'ws-run-scope', 'default', now(), now())
		RETURNING id`, owner).Scan(&wsID))

	orgStore := database.NewPgOrgStore(sqlDB)
	org, err := orgStore.CreateOrgWithAdmin(ctx, &types.Organization{
		ID: uuid.New().String(), Name: "run-scope-" + sfx, Slug: "run-scope-" + sfx, CreatedBy: admin,
	}, admin)
	require.NoError(t, err)
	require.NoError(t, orgStore.AddOrgMember(ctx, org.ID, member, types.OrgRoleMember))

	store := wf.NewStore(pool)
	seedRun := func(ownerType, ownerID, name string) (wfID, runID string) {
		t.Helper()
		now := time.Now()
		wfID, runID = uuid.New().String(), uuid.New().String()
		require.NoError(t, store.CreateWorkflow(ctx, &wf.WorkflowRow{
			ID: wfID, OwnerType: ownerType, OwnerID: ownerID,
			Name: name + "-" + sfx, Slug: name + "-" + sfx, SpecYAML: "x", SpecJSON: json.RawMessage(`{}`),
			Status: "active", CreatedAt: now, UpdatedAt: now,
		}))
		require.NoError(t, store.CreateWorkflowRun(ctx, &wf.WorkflowRunRow{
			ID: runID, WorkflowID: wfID, WorkspaceID: wsID,
			SpecSnapshot: json.RawMessage(`{}`), Status: types.RunStatusQueued,
			CreatedAt: now, UpdatedAt: now,
		}))
		return wfID, runID
	}
	runStatus := func(runID string) string {
		t.Helper()
		var st string
		require.NoError(t, pool.QueryRow(ctx, `SELECT status FROM workflow_runs WHERE id = $1`, runID).Scan(&st))
		return st
	}

	// --- the production router over the real stores ---------------------------
	gin.SetMode(gin.TestMode)
	log, err := apilogger.New(false, "error", "json")
	require.NoError(t, err)
	auth := &imocks.MockAuthMiddlewareService{}
	met := &imocks.MockMetricsService{}
	met.On("RecordRequest", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()
	met.On("IncrementActiveConnections", mock.Anything, mock.Anything).Maybe()
	met.On("DecrementActiveConnections", mock.Anything, mock.Anything).Maybe()
	auth.On("AuthMiddleware").Return(gin.HandlerFunc(func(c *gin.Context) {
		hdr := c.GetHeader("Authorization")
		if len(hdr) <= len("Bearer ") || hdr[:len("Bearer ")] != "Bearer " {
			c.AbortWithStatus(http.StatusUnauthorized)
			return
		}
		c.Set("userID", hdr[len("Bearer "):])
		c.Next()
	}))
	auth.On("GetUserID", mock.Anything).Maybe().Return("")

	userWF := handlers.NewUserWorkflowsHandler(store, nil)
	userWF.SetOrgAdminChecker(orgStore) // app.go: userWorkflowsHandler.SetOrgAdminChecker(pgOrgStore)
	r := NewRouter(&mockServices{auth: auth, metrics: met}, log, nil, RouterConfig{
		UserWorkflowsHandler: userWF,
		OrgsHandler:          handlers.NewOrgsHandler(orgStore, ctxUserID{}),
		InvitationsHandler:   handlers.NewInvitationsHandler(orgStore, nil, ctxUserID{}, "http://localhost", nil),
	})
	call := func(bearer, method, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(""))
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	// The reference refusal: a run id that does not exist.
	missing := call(owner, http.MethodGet, "/api/v1/me/runs/"+uuid.New().String())
	require.Equal(t, http.StatusNotFound, missing.Code, missing.Body.String())
	notFoundBody := missing.Body.String()

	t.Run("unauthenticated is 401 before the handler", func(t *testing.T) {
		_, runID := seedRun(types.WorkflowOwnerUser, owner, "rs-unauth")
		w := call("", http.MethodPost, "/api/v1/me/runs/"+runID+"/cancel")
		assert.Equal(t, http.StatusUnauthorized, w.Code)
		assert.Equal(t, types.RunStatusQueued, runStatus(runID))
	})

	t.Run("foreign user-owned run is 404 on every run route and stays untouched", func(t *testing.T) {
		_, runID := seedRun(types.WorkflowOwnerUser, owner, "rs-foreign")
		for _, rt := range []struct{ method, path string }{
			{http.MethodPost, "/api/v1/me/runs/" + runID + "/cancel"},
			{http.MethodGet, "/api/v1/me/runs/" + runID},
			{http.MethodGet, "/api/v1/me/runs/" + runID + "/nodes"},
		} {
			w := call(stranger, rt.method, rt.path)
			assert.Equal(t, http.StatusNotFound, w.Code, "%s %s by a stranger", rt.method, rt.path)
			assert.Equal(t, notFoundBody, w.Body.String(), "a foreign run must be indistinguishable from a nonexistent one")
		}
		assert.Equal(t, types.RunStatusQueued, runStatus(runID), "a refused cancel must not write the run")

		// Positive control: the owner reads and cancels it.
		w := call(owner, http.MethodGet, "/api/v1/me/runs/"+runID)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Contains(t, w.Body.String(), runID)
		w = call(owner, http.MethodPost, "/api/v1/me/runs/"+runID+"/cancel")
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Equal(t, types.RunStatusCanceled, runStatus(runID))
	})

	t.Run("org-owned run: admins only, through the real IsOrgAdmin", func(t *testing.T) {
		_, runID := seedRun(types.WorkflowOwnerOrg, org.ID, "rs-org")
		for _, who := range []string{member, stranger, owner} {
			w := call(who, http.MethodPost, "/api/v1/me/runs/"+runID+"/cancel")
			assert.Equal(t, http.StatusNotFound, w.Code, "%s is not an org admin", who)
			assert.Equal(t, notFoundBody, w.Body.String())
			w = call(who, http.MethodGet, "/api/v1/me/runs/"+runID)
			assert.Equal(t, http.StatusNotFound, w.Code, "%s is not an org admin", who)
		}
		assert.Equal(t, types.RunStatusQueued, runStatus(runID), "a non-admin cancel must not write the run")

		w := call(admin, http.MethodGet, "/api/v1/me/runs/"+runID)
		require.Equal(t, http.StatusOK, w.Code, "the org admin reads the org run: %s", w.Body.String())
		w = call(admin, http.MethodGet, "/api/v1/me/runs/"+runID+"/nodes")
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		w = call(admin, http.MethodPost, "/api/v1/me/runs/"+runID+"/cancel")
		require.Equal(t, http.StatusOK, w.Code, "the org admin cancels the org run: %s", w.Body.String())
		assert.Equal(t, types.RunStatusCanceled, runStatus(runID))
	})

	t.Run("orphan run (workflow row gone) is 404 for its former owner", func(t *testing.T) {
		// workflow_runs.workflow_id is ON DELETE CASCADE, so deleting the
		// workflow normally takes the run with it. To reach the
		// GetWorkflowPolicy → ErrNotFound leg with the run row still
		// present, delete the workflow with FK triggers disabled on one
		// connection (session_replication_role needs superuser; the CI
		// service user is the Postgres superuser).
		wfID, runID := seedRun(types.WorkflowOwnerUser, owner, "rs-orphan")
		conn, err := pool.Acquire(ctx)
		require.NoError(t, err)
		_, err = conn.Exec(ctx, `SET session_replication_role = replica`)
		require.NoError(t, err, "orphan seeding needs a superuser connection")
		_, err = conn.Exec(ctx, `DELETE FROM workflows WHERE id = $1`, wfID)
		require.NoError(t, err)
		_, err = conn.Exec(ctx, `SET session_replication_role = DEFAULT`)
		require.NoError(t, err)
		conn.Release()
		t.Cleanup(func() { _, _ = pool.Exec(ctx, `DELETE FROM workflow_runs WHERE id = $1`, runID) })
		require.Equal(t, types.RunStatusQueued, runStatus(runID), "precondition: the run row survives its workflow")

		for _, rt := range []struct{ method, path string }{
			{http.MethodPost, "/api/v1/me/runs/" + runID + "/cancel"},
			{http.MethodGet, "/api/v1/me/runs/" + runID},
			{http.MethodGet, "/api/v1/me/runs/" + runID + "/nodes"},
		} {
			w := call(owner, rt.method, rt.path)
			assert.Equal(t, http.StatusNotFound, w.Code, "%s %s on an orphan run", rt.method, rt.path)
			assert.Equal(t, notFoundBody, w.Body.String())
		}
		assert.Equal(t, types.RunStatusQueued, runStatus(runID), "an orphan run must not be canceled")

		// The production shape: deleting the workflow cascades the run.
		wf2, run2 := seedRun(types.WorkflowOwnerUser, owner, "rs-cascade")
		_, err = pool.Exec(ctx, `DELETE FROM workflows WHERE id = $1`, wf2)
		require.NoError(t, err)
		w := call(owner, http.MethodPost, "/api/v1/me/runs/"+run2+"/cancel")
		assert.Equal(t, http.StatusNotFound, w.Code)
		assert.Equal(t, notFoundBody, w.Body.String())
	})

	t.Run("invitation decline: a wrong email is refused and the invitation is unchanged", func(t *testing.T) {
		token := "rs-token-" + uuid.New().String()
		invID := uuid.New().String()
		require.NoError(t, orgStore.CreateInvitation(ctx, &types.OrgInvitation{
			ID: invID, OrgID: org.ID, Email: invitee + "@example.com", Role: types.OrgRoleMember,
			InvitedBy: admin, TokenHash: invitationTokenHash(token), ExpiresAt: time.Now().Add(24 * time.Hour),
		}))
		invState := func() (declined, accepted bool) {
			t.Helper()
			var d, a sql.NullTime
			require.NoError(t, pool.QueryRow(ctx,
				`SELECT declined_at, accepted_at FROM org_invitations WHERE id = $1`, invID).Scan(&d, &a))
			return d.Valid, a.Valid
		}

		for _, who := range []string{stranger, admin} {
			w := call(who, http.MethodPost, "/api/v1/invitations/"+token+"/decline")
			assert.Equal(t, http.StatusForbidden, w.Code, "%s is not the invitee: %s", who, w.Body.String())
			d, a := invState()
			assert.False(t, d, "a refused decline must not set declined_at")
			assert.False(t, a, "a refused decline must not set accepted_at")
		}
		w := call("", http.MethodPost, "/api/v1/invitations/"+token+"/decline")
		assert.Equal(t, http.StatusUnauthorized, w.Code)

		// Positive control: the invitee (email matched case-insensitively
		// against users.email) declines.
		w = call(invitee, http.MethodPost, "/api/v1/invitations/"+token+"/decline")
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		d, a := invState()
		assert.True(t, d, "the invitee's decline lands")
		assert.False(t, a)
	})
}
