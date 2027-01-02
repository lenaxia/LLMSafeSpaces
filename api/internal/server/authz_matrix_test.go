// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package server

// Route × role × scope authorization matrix (coverage audit S5, gap 4).
//
// #2562 (cross-tenant MCP auto-apply) shipped because no test asked, for
// every mutating route, "who may call this, against whose resources?" —
// the one test on the surface asserted the vulnerable 201. This file is
// that question, executed:
//
//   - testdata/authz_matrix.tsv declares one row per mutating route
//     (POST/PUT/PATCH/DELETE) with its authorization CLASS;
//   - azExpected derives, per class, the expected outcome for every
//     actor ∈ {anonymous, other-user, org-member, org-admin,
//     platform-admin} × target ∈ {own, other-tenant};
//   - TestAuthzMatrix_Cells drives each cell through the PRODUCTION
//     router (NewRouter, every handler wired) with the REAL guards —
//     WorkspaceAccessMiddleware over a real *workspace.Service,
//     OrgMemberGuard/OrgAdminGuard over a real OrgsHandler, AdminGuard —
//     and only the identity source faked (azAuth sets the same context
//     keys the production AuthMiddleware sets);
//   - TestAuthzMatrix_MCPAutoApplyScope executes the handler-level
//     (body-target) cells of the #2562 surface with the real MCP
//     handlers over an in-memory store, seeded from #2562's cases;
//   - the inventory tests hold the TSV, the static resolver
//     (pkg/repolint/authz_matrix.go — the pre-commit gate) and gin's
//     runtime route table to each other in both directions.
//
// Targets: "own" = tenant A (org A; workspace wsA created by the org
// member), the home tenant of org-member and org-admin. "other-tenant" =
// tenant B (org B; workspace wsB created by B's owner). other-user and
// platform-admin belong to neither tenant, so "other-user × own" is the
// cross-user case (an outsider acting on tenant A's resources).
//
// Outcomes: a cell observes 401, 403, 404 (the AdminGuard existence-
// hiding 404 — empty body), "unrouted" (gin's NoRoute — always a
// failure), or "allow" (any other status: the request cleared every
// authorization gate and reached the handler; most wired handlers are
// zero-value stubs whose nil-dependency panic the recovery middleware
// turns into a 500, which is the reached-the-handler signal; a 2xx/3xx
// is recorded as "allow-2xx").

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/handlers"
	"github.com/lenaxia/llmsafespaces/api/internal/interfaces"
	apilogger "github.com/lenaxia/llmsafespaces/api/internal/logger"
	imocks "github.com/lenaxia/llmsafespaces/api/internal/mocks"
	"github.com/lenaxia/llmsafespaces/api/internal/services/workspace"
	kmocks "github.com/lenaxia/llmsafespaces/mocks/kubernetes"
	lmocks "github.com/lenaxia/llmsafespaces/mocks/logger"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/board"
	"github.com/lenaxia/llmsafespaces/pkg/repolint"
	"github.com/lenaxia/llmsafespaces/pkg/secrets"
	"github.com/lenaxia/llmsafespaces/pkg/session"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

const (
	azOrgA = "a0000000-0000-4000-8000-00000000000a"
	azOrgB = "b0000000-0000-4000-8000-00000000000b"
	azWsA  = "a0000000-0000-4000-8000-0000000000a1"
	azWsB  = "b0000000-0000-4000-8000-0000000000b1"

	azUserMember   = "u-member-a"
	azUserOrgAdmin = "u-orgadmin-a"
	azUserOther    = "u-other"
	azUserPAdmin   = "u-platform-admin"
	azUserOwnerB   = "u-owner-b"

	azActorHeader = "X-Authz-Matrix-User"
	azRoleHeader  = "X-Authz-Matrix-Role"
)

type azActor struct {
	name   string
	userID string
	role   string // the platform role the real AuthMiddleware sets as userRole
}

var azActors = []azActor{
	{"anonymous", "", ""},
	{"other-user", azUserOther, "user"},
	{"org-member", azUserMember, "user"},
	{"org-admin", azUserOrgAdmin, "user"},
	{"platform-admin", azUserPAdmin, "admin"},
}

var azTargets = []string{"own", "other-tenant"}

// azExpected is the executable semantics of each class in
// repolint.AuthzClasses. "any" = not asserted (documented per class).
func azExpected(class, actor, target string) string {
	if actor == "anonymous" {
		switch class {
		case "public":
			return "allow" // no auth gate in front of it
		case "credential":
			return "refuse" // no credential presented → never a success
		default:
			return "401"
		}
	}
	switch class {
	case "public":
		return "any" // handler semantics (e.g. logout) — only the anonymous cell is the contract
	case "credential":
		// A user JWT is NOT the credential these routes accept: an
		// authenticated platform user must not drive pod/cluster/
		// webhook surfaces with it. The credential check is the
		// handler's own (no shared guard), so the cell asserts the
		// outcome — never a 2xx/3xx — not which status refuses.
		return "refuse"
	case "handler-admin":
		if actor == "platform-admin" {
			return "allow"
		}
		return "403" // the handler's own platform-role check (not AdminGuard's 404)
	case "authed", "handler-scoped":
		return "allow" // the gate admits every authenticated caller; scope is the handler's (PIN)
	case "platform-admin":
		if actor == "platform-admin" {
			return "allow"
		}
		return "404"
	case "workspace":
		if target == "own" && (actor == "org-member" || actor == "org-admin") {
			return "allow" // creator (D5) / org admin of the workspace's org (D6)
		}
		return "403"
	case "org-member":
		if target == "own" && (actor == "org-member" || actor == "org-admin") {
			return "allow"
		}
		return "403"
	case "org-admin":
		if target == "own" && actor == "org-admin" {
			return "allow"
		}
		return "403"
	}
	return "unknown-class"
}

func azOutcome(code int, body string) string {
	switch {
	case code == http.StatusNotFound && strings.TrimSpace(body) == "404 page not found":
		return "unrouted" // gin's NoRoute: the cell never reached a route at all
	case code == http.StatusUnauthorized:
		return "401"
	case code == http.StatusForbidden:
		return "403"
	case code == http.StatusNotFound && strings.TrimSpace(body) == "":
		return "404"
	case code >= 200 && code < 400:
		return "allow-2xx" // cleared the gates AND the handler succeeded
	}
	return "allow"
}

func azMatches(want, got string) bool {
	switch want {
	case "any":
		return true
	case "refuse":
		return got != "allow-2xx"
	}
	if want == "allow" {
		return got == "allow" || got == "allow-2xx"
	}
	return want == got
}

// azPath substitutes a route pattern's params for one target.
func azPath(pattern, target string) string {
	ws, org := azWsA, azOrgA
	if target == "other-tenant" {
		ws, org = azWsB, azOrgB
	}
	segs := strings.Split(pattern, "/")
	for i, s := range segs {
		if s == "" || (s[0] != ':' && s[0] != '*') {
			continue
		}
		name := s[1:]
		prev := ""
		if i > 0 {
			prev = segs[i-1]
		}
		switch {
		case s[0] == '*':
			segs[i] = "x"
		case name == "id" && prev == "workspaces" && i == 4 && strings.HasPrefix(pattern, "/api/v1/workspaces/"):
			segs[i] = ws
		case name == "id" && prev == "orgs":
			segs[i] = org
		case name == "workspaceId":
			segs[i] = ws
		default:
			segs[i] = "azm-" + strings.ToLower(name)
		}
	}
	return strings.Join(segs, "/")
}

func azRepoRoot(t *testing.T) string {
	t.Helper()
	root, err := findRepoRoot()
	require.NoError(t, err)
	return root
}

func azLoadMatrix(t *testing.T) []repolint.AuthzMatrixRow {
	t.Helper()
	f, err := os.Open(filepath.Join(azRepoRoot(t), repolint.AuthzMatrixFile))
	require.NoError(t, err)
	defer f.Close()
	rows, err := repolint.ParseAuthzMatrix(f)
	require.NoError(t, err)
	require.NotEmpty(t, rows)
	return rows
}

// ---------------------------------------------------------------------------
// Inventory: TSV ⇔ static resolver ⇔ runtime route table.
// ---------------------------------------------------------------------------

// TestAuthzMatrix_StaticInventoryMatchesRuntime pins the fidelity of the
// pre-commit gate's static resolver: every route gin actually registers
// (all methods) must be one the resolver sees, and vice versa. A
// resolver blind spot would otherwise let a new route skip the repolint
// gate silently.
func TestAuthzMatrix_StaticInventoryMatchesRuntime(t *testing.T) {
	root := azRepoRoot(t)
	src, err := os.ReadFile(filepath.Join(root, repolint.AuthzRouterFile))
	require.NoError(t, err)
	static, unresolved, err := repolint.StaticRoutes(repolint.AuthzRouterFile, src)
	require.NoError(t, err)
	require.Empty(t, unresolved, "the static resolver must see every registration")

	staticSet := map[string]bool{}
	for _, r := range static {
		staticSet[r.Key()] = true
	}
	runtimeSet := map[string]bool{}
	for _, r := range newAzFixture(t).router.Routes() {
		runtimeSet[r.Method+" "+r.Path] = true
	}
	var onlyRuntime, onlyStatic []string
	for k := range runtimeSet {
		if !staticSet[k] {
			onlyRuntime = append(onlyRuntime, k)
		}
	}
	for k := range staticSet {
		if !runtimeSet[k] {
			onlyStatic = append(onlyStatic, k)
		}
	}
	sort.Strings(onlyRuntime)
	sort.Strings(onlyStatic)
	require.Empty(t, onlyRuntime, "routes gin registers that the static resolver cannot see")
	require.Empty(t, onlyStatic, "routes the static resolver invents that gin does not register")
}

// TestAuthzMatrix_EveryMutatingRouteHasARow runs the repolint gate
// in-process (so `go test` alone catches a missing row) and re-checks it
// against the runtime table.
func TestAuthzMatrix_EveryMutatingRouteHasARow(t *testing.T) {
	rep, err := repolint.AuthzMatrixCheck(azRepoRoot(t))
	require.NoError(t, err)
	require.True(t, rep.OK(), "%s", rep.String())

	rows := map[string]bool{}
	for _, r := range azLoadMatrix(t) {
		rows[r.Key()] = true
	}
	var missing []string
	for _, r := range newAzFixture(t).router.Routes() {
		switch r.Method {
		case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
			if !rows[r.Method+" "+r.Path] {
				missing = append(missing, r.Method+" "+r.Path)
			}
		}
	}
	sort.Strings(missing)
	require.Empty(t, missing, "mutating routes with no authz-matrix row")
}

// ---------------------------------------------------------------------------
// The fixture: production router, real guards, faked identity.
// ---------------------------------------------------------------------------

// azAuth is the identity source: it sets exactly the context keys the
// production AuthMiddleware (services/auth.AuthMiddleware) sets for a
// validated token — userID, userRole, sessionID — or answers 401 with no
// credential. Every other AuthService method is the nil embedded
// interface: a handler that calls one panics into the recovery
// middleware, which is the "reached the handler" signal.
type azAuth struct{ interfaces.AuthService }

func (azAuth) AuthMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		uid := c.GetHeader(azActorHeader)
		if uid == "" {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "authentication required"})
			return
		}
		c.Set("userID", uid)
		c.Set("userRole", c.GetHeader(azRoleHeader))
		c.Set("sessionID", "azm-session")
		c.Next()
	}
}

func (azAuth) OptionalAuthMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if uid := c.GetHeader(azActorHeader); uid != "" {
			c.Set("userID", uid)
			c.Set("userRole", c.GetHeader(azRoleHeader))
		}
		c.Next()
	}
}

func (azAuth) GetUserID(c *gin.Context) string { return c.GetString("userID") }

// azTenancy is the single membership truth both the workspace service's
// org store and the OrgsHandler's store read.
var azTenancy = map[string]map[string]string{ // org → user → role
	azOrgA: {azUserMember: "member", azUserOrgAdmin: "admin"},
	azOrgB: {azUserOwnerB: "admin"},
}

type azWorkspaceOrgs struct{}

func (azWorkspaceOrgs) IsOrgMember(_ context.Context, orgID, userID string) (bool, error) {
	_, ok := azTenancy[orgID][userID]
	return ok, nil
}

func (azWorkspaceOrgs) IsOrgAdmin(_ context.Context, orgID, userID string) (bool, error) {
	return azTenancy[orgID][userID] == "admin", nil
}

func (azWorkspaceOrgs) GetUserOrgID(_ context.Context, userID string) (string, error) {
	for org, m := range azTenancy {
		if _, ok := m[userID]; ok {
			return org, nil
		}
	}
	return "", nil
}

// azOrgStore is the OrgsHandler store: the single-org fakeOrgStore with
// multi-tenant membership and org lookup layered over it.
type azOrgStore struct{ *fakeOrgStore }

func (azOrgStore) IsOrgMember(ctx context.Context, orgID, userID string) (bool, error) {
	return azWorkspaceOrgs{}.IsOrgMember(ctx, orgID, userID)
}

func (azOrgStore) IsOrgAdmin(ctx context.Context, orgID, userID string) (bool, error) {
	return azWorkspaceOrgs{}.IsOrgAdmin(ctx, orgID, userID)
}

func (azOrgStore) GetOrg(_ context.Context, orgID string) (*types.Organization, error) {
	if _, ok := azTenancy[orgID]; !ok {
		return nil, nil
	}
	return &types.Organization{ID: orgID, Name: orgID, PlanID: types.PlanEnterprise}, nil
}

func azMockLogger() *lmocks.MockLogger {
	log := lmocks.NewMockLogger()
	for _, m := range []string{"Info", "Debug", "Warn"} {
		log.On(m, mock.Anything).Maybe()
		log.On(m, mock.Anything, mock.Anything).Maybe()
		log.On(m, mock.Anything, mock.Anything, mock.Anything).Maybe()
	}
	log.On("Error", mock.Anything, mock.Anything).Maybe()
	log.On("Error", mock.Anything, mock.Anything, mock.Anything).Maybe()
	log.On("With", mock.Anything).Return(log).Maybe()
	return log
}

func azWorkspaceService(t *testing.T) *workspace.Service {
	t.Helper()
	log := azMockLogger()
	orgA, orgB := azOrgA, azOrgB
	db := &imocks.MockDatabaseService{}
	db.On("GetWorkspace", mock.Anything, azWsA).Return(&types.WorkspaceMetadata{ID: azWsA, UserID: azUserMember, OrgID: &orgA, Name: "ws-a"}, nil).Maybe()
	db.On("GetWorkspace", mock.Anything, azWsB).Return(&types.WorkspaceMetadata{ID: azWsB, UserID: azUserOwnerB, OrgID: &orgB, Name: "ws-b"}, nil).Maybe()
	svc, err := workspace.New(log, kmocks.NewMockKubernetesClient(), db, nil, nil, &workspace.Config{Namespace: "default"})
	require.NoError(t, err)
	svc.SetOrgStore(azWorkspaceOrgs{})
	return svc
}

type azFixture struct {
	router *gin.Engine
	mcp    *azMCPStore
}

func newAzFixture(t *testing.T) *azFixture {
	t.Helper()
	ginSetTestMode()
	// "fatal": the zero-value handlers' recovered panics are the
	// expected reached-the-handler signal, not noise worth a stack each.
	log, err := apilogger.New(false, "fatal", "json")
	require.NoError(t, err)
	met := &imocks.MockMetricsService{}
	met.On("RecordRequest", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()
	svc := &contractMockServices{auth: azAuth{}, met: met, ws: azWorkspaceService(t)}

	store := newAzMCPStore()
	orgs := handlers.NewOrgsHandler(azOrgStore{&fakeOrgStore{memberRole: map[string]string{}}}, azAuth{})
	cfg := contractRouterConfig()
	// Handlers the OpenAPI contract fixture leaves unwired (internal
	// pod/cluster surfaces outside the published spec): wired here so
	// every production route is a matrix cell, not a gin 404.
	cfg.InternalLLMProvidersHandler = &handlers.InternalLLMProvidersHandler{}
	cfg.PodSessionRegistryHandler = &handlers.PodSessionRegistryHandler{}
	cfg.PodSessionArchiveHandler = &handlers.PodSessionArchiveHandler{}
	podAuto := &handlers.PodAutomationHandler{}
	podAuto.SetBoardService(&board.Service{})
	cfg.PodAutomationHandler = podAuto
	cfg.OrgsHandler = orgs
	cfg.AdminMCPServersHandler = handlers.NewAdminMCPServersHandler(store, nil)
	orgMCP := handlers.NewOrgMCPServersHandler(store, nil, azMCPOrgChecker{})
	orgMCP.SetSettings(azSettings{})
	cfg.OrgMCPServersHandler = orgMCP
	cfg.UserMCPServersHandler = handlers.NewUserMCPServersHandler(store, azMCPOrgChecker{}, nil, nil)
	// A constructed proxy (not the zero value): RequestInputSnapshot
	// detaches a goroutine that dereferences the adapter, and a panic
	// there escapes the request's recovery and kills the test binary.
	proxy, err := handlers.NewProxyHandler(kmocks.NewMockKubernetesClient(), azMockLogger(), "default", nil, azAdapter{})
	require.NoError(t, err)
	return &azFixture{router: NewRouter(svc, log, proxy, cfg), mcp: store}
}

// azAdapter is a harness adapter that is never reachable: the matrix
// asserts authorization gates, not proxying. ListPending (the detached
// input-snapshot goroutine's call) errors; anything else panics into the
// request's recovery — the reached-the-handler signal.
type azAdapter struct{ agent.Adapter }

func (azAdapter) ListPending(context.Context, string, string, string) ([]session.InputRequest, error) {
	return nil, fmt.Errorf("authz matrix: no agent")
}

// serve drives one request; a handler that never returns is a "hang"
// (a cell must never block the matrix).
func (f *azFixture) serve(method, path, body string, actor azActor) (int, string) {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if actor.userID != "" {
		req.Header.Set(azActorHeader, actor.userID)
		req.Header.Set(azRoleHeader, actor.role)
	}
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() { _ = recover() }() // a panic that escapes recovery is still "reached the handler"
		f.router.ServeHTTP(rec, req)
	}()
	select {
	case <-done:
		return rec.Code, rec.Body.String()
	case <-time.After(5 * time.Second):
		return -1, "hang"
	}
}

// TestAuthzMatrix_Cells executes every row × actor × target cell.
func TestAuthzMatrix_Cells(t *testing.T) {
	f := newAzFixture(t)
	rows := azLoadMatrix(t)
	var mismatches []string
	cells := 0
	for _, row := range rows {
		for _, actor := range azActors {
			for _, target := range azTargets {
				want := azExpected(row.Class, actor.name, target)
				path := azPath(row.Path, target)
				code, body := f.serve(row.Method, path, "{}", actor)
				got := azOutcome(code, body)
				cells++
				if code == -1 || !azMatches(want, got) {
					mismatches = append(mismatches, fmt.Sprintf("%-6s %-62s %-14s %-12s want %-5s got %-5s (HTTP %d) [%s]",
						row.Method, row.Path, actor.name, target, want, got, code, row.Class))
				}
			}
		}
	}
	t.Logf("authz matrix: %d rows × %d actors × %d targets = %d cells", len(rows), len(azActors), len(azTargets), cells)
	for _, m := range mismatches {
		t.Error(m)
	}
}

// ---------------------------------------------------------------------------
// #2562: MCP auto-apply body-target scope, through the production router.
// ---------------------------------------------------------------------------

type azMCPOrgChecker struct{}

func (azMCPOrgChecker) GetUserOrgID(ctx context.Context, userID string) (string, error) {
	return azWorkspaceOrgs{}.GetUserOrgID(ctx, userID)
}
func (azMCPOrgChecker) GetOrgPolicies(context.Context, string) ([]*types.OrgPolicy, error) {
	// Members may own personal MCP servers: the matrix asserts the
	// authorization gates, not the org's opt-out policy.
	return []*types.OrgPolicy{{Key: types.PolicyAllowUserMcpServers, Value: []byte("true")}}, nil
}

// azSettings turns the org-admin MCP kill switch on (allowed).
type azSettings struct{}

func (azSettings) GetBool(context.Context, string) (bool, error)            { return true, nil }
func (azMCPOrgChecker) GetUserPlan(context.Context, string) (string, error) { return "", nil }

type azAutoApplyWrite struct {
	serverID, targetType, targetID string
}

// azMCPStore is an in-memory MCP store holding one server per scope per
// tenant. It records auto-apply writes; it does NOT reimplement the PG
// store's scope backstop (pkg/secrets mcp_store.go), so these cells
// isolate the handler-level check #2562 added.
type azMCPStore struct {
	mu      sync.Mutex
	servers []*secrets.MCPServerRow
	writes  []azAutoApplyWrite
}

func newAzMCPStore() *azMCPStore {
	return &azMCPStore{servers: []*secrets.MCPServerRow{
		{ID: "srv-user-a", OwnerType: types.MCPServerOwnerUser, OwnerID: azUserMember, Name: "user-a"},
		{ID: "srv-user-b", OwnerType: types.MCPServerOwnerUser, OwnerID: azUserOwnerB, Name: "user-b"},
		{ID: "srv-org-a", OwnerType: types.MCPServerOwnerOrg, OwnerID: azOrgA, Name: "org-a"},
		{ID: "srv-org-b", OwnerType: types.MCPServerOwnerOrg, OwnerID: azOrgB, Name: "org-b"},
		{ID: "srv-platform", OwnerType: types.MCPServerOwnerAdmin, OwnerID: types.PlatformMcpOwnerID, Name: "platform"},
	}}
}

func (s *azMCPStore) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writes = nil
}

func (s *azMCPStore) CreateMCPServer(context.Context, *secrets.MCPServerRow) error { return nil }
func (s *azMCPStore) ListMCPServers(_ context.Context, ownerType, ownerID string) ([]*secrets.MCPServerRow, error) {
	var out []*secrets.MCPServerRow
	for _, r := range s.servers {
		if r.OwnerType == ownerType && r.OwnerID == ownerID {
			out = append(out, r)
		}
	}
	return out, nil
}
func (s *azMCPStore) GetMCPServer(_ context.Context, ownerType, ownerID, serverID string) (*secrets.MCPServerRow, error) {
	for _, r := range s.servers {
		if r.ID == serverID && r.OwnerType == ownerType && r.OwnerID == ownerID {
			return r, nil
		}
	}
	return nil, nil
}
func (s *azMCPStore) UpdateMCPServer(context.Context, string, string, string, *secrets.MCPServerRow) error {
	return nil
}
func (s *azMCPStore) DeleteMCPServer(context.Context, string, string, string) error { return nil }
func (s *azMCPStore) CountMCPServersByOwner(context.Context, string, string) (int, error) {
	return 0, nil
}
func (s *azMCPStore) CountWorkspaceMCPServers(context.Context, string) (int, error) { return 0, nil }
func (s *azMCPStore) GetWorkspaceOrgIDForMCP(context.Context, string) (string, error) {
	return "", nil
}
func (s *azMCPStore) GetWorkspaceUserIDForMCP(context.Context, string) (string, error) {
	return "", nil
}
func (s *azMCPStore) BindMCPServerToWorkspace(context.Context, string, string) error     { return nil }
func (s *azMCPStore) UnbindMCPServerFromWorkspace(context.Context, string, string) error { return nil }
func (s *azMCPStore) CreateMCPServerAutoApply(_ context.Context, serverID, targetType string, targetID *string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := azAutoApplyWrite{serverID: serverID, targetType: targetType}
	if targetID != nil {
		w.targetID = *targetID
	}
	s.writes = append(s.writes, w)
	return nil
}
func (s *azMCPStore) DeleteMCPServerAutoApply(context.Context, string, string, *string) error {
	return nil
}
func (s *azMCPStore) ListMCPServerAutoApply(context.Context, string) ([]secrets.MCPAutoApplyRule, error) {
	return nil, nil
}
func (s *azMCPStore) BackfillMCPServerAutoApply(context.Context, string) (int64, error) {
	return 0, nil
}

func azActorNamed(name string) azActor {
	for _, a := range azActors {
		if a.name == name {
			return a
		}
	}
	panic("unknown actor " + name)
}

// TestAuthzMatrix_MCPAutoApplyScope is the #2562 row family as matrix
// cells: actor × target (route tenant + body target) → status, and
// whether a rule reached the store. Seeded from #2562's cases
// (handlers/mcp_autoapply_scope_test.go) and lifted onto the production
// route table with the real guards in front.
func TestAuthzMatrix_MCPAutoApplyScope(t *testing.T) {
	const (
		userA  = "/api/v1/me/mcp-servers/srv-user-a/auto-apply"
		userB  = "/api/v1/me/mcp-servers/srv-user-b/auto-apply"
		orgA   = "/api/v1/orgs/" + azOrgA + "/mcp-servers/srv-org-a/auto-apply"
		orgB   = "/api/v1/orgs/" + azOrgB + "/mcp-servers/srv-org-b/auto-apply"
		orgAxB = "/api/v1/orgs/" + azOrgA + "/mcp-servers/srv-org-b/auto-apply" // own org path, foreign server
		admin  = "/api/v1/admin/mcp-servers/srv-platform/auto-apply"
	)
	cells := []struct {
		actor, target, path, body string
		want                      int
		write                     string // "type:id" that must reach the store; "" = nothing may
	}{
		// user scope — the #2562 headline: a user-owned server's rule
		// must never fan out to other tenants.
		{"anonymous", "own", userA, `{"targetType":"user"}`, 401, ""},
		{"org-member", "own", userA, `{"targetType":"user"}`, 201, "user:" + azUserMember},
		{"org-member", "own", userA, `{"targetType":"user","targetId":"` + azUserMember + `"}`, 201, "user:" + azUserMember},
		{"org-member", "other-tenant", userA, `{"targetType":"all"}`, 403, ""},
		{"org-member", "other-tenant", userA, `{"targetType":"user","targetId":"` + azUserOwnerB + `"}`, 403, ""},
		{"org-member", "other-tenant", userA, `{"targetType":"org","targetId":"` + azOrgB + `"}`, 403, ""},
		{"org-member", "own", userA, `{"targetType":"org","targetId":"` + azOrgA + `"}`, 403, ""},
		{"org-member", "other-tenant", userB, `{"targetType":"user","targetId":"` + azUserOwnerB + `"}`, 404, ""},
		{"other-user", "own", userA, `{"targetType":"user"}`, 404, ""},
		{"platform-admin", "own", userA, `{"targetType":"all"}`, 404, ""},
		// org scope
		{"anonymous", "own", orgA, `{"targetType":"org"}`, 401, ""},
		{"org-admin", "own", orgA, `{"targetType":"org","targetId":"` + azOrgA + `"}`, 201, "org:" + azOrgA},
		{"org-admin", "own", orgA, `{"targetType":"org"}`, 201, "org:" + azOrgA},
		{"org-admin", "other-tenant", orgA, `{"targetType":"org","targetId":"` + azOrgB + `"}`, 403, ""},
		{"org-admin", "other-tenant", orgA, `{"targetType":"all"}`, 403, ""},
		{"org-admin", "other-tenant", orgA, `{"targetType":"user","targetId":"` + azUserOwnerB + `"}`, 403, ""},
		{"org-admin", "other-tenant", orgB, `{"targetType":"org"}`, 403, ""},
		{"org-admin", "other-tenant", orgAxB, `{"targetType":"org"}`, 404, ""},
		{"org-member", "own", orgA, `{"targetType":"org"}`, 403, ""},
		{"other-user", "own", orgA, `{"targetType":"org"}`, 403, ""},
		{"platform-admin", "own", orgA, `{"targetType":"org"}`, 403, ""},
		// platform scope — "all" and named targets are legitimate here only.
		{"anonymous", "own", admin, `{"targetType":"all"}`, 401, ""},
		{"platform-admin", "own", admin, `{"targetType":"all"}`, 201, "all:"},
		{"platform-admin", "other-tenant", admin, `{"targetType":"org","targetId":"` + azOrgB + `"}`, 201, "org:" + azOrgB},
		{"platform-admin", "own", admin, `{"targetType":"all","targetId":"x"}`, 400, ""},
		{"org-admin", "own", admin, `{"targetType":"all"}`, 404, ""},
		{"org-member", "own", admin, `{"targetType":"all"}`, 404, ""},
	}
	f := newAzFixture(t)
	for _, c := range cells {
		name := fmt.Sprintf("%s/%s/%s/%s", c.actor, c.target, strings.TrimPrefix(c.path, "/api/v1/"), c.body)
		t.Run(name, func(t *testing.T) {
			f.mcp.reset()
			code, body := f.serve(http.MethodPost, c.path, c.body, azActorNamed(c.actor))
			require.Equal(t, c.want, code, body)
			f.mcp.mu.Lock()
			writes := append([]azAutoApplyWrite(nil), f.mcp.writes...)
			f.mcp.mu.Unlock()
			if c.write == "" {
				require.Empty(t, writes, "a refused auto-apply target must never reach the store")
				return
			}
			require.Len(t, writes, 1)
			require.Equal(t, c.write, writes[0].targetType+":"+writes[0].targetID)
		})
	}
}
