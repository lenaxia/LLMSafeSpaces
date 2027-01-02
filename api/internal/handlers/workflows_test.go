package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	types "github.com/lenaxia/llmsafespaces/pkg/types"
	wf "github.com/lenaxia/llmsafespaces/pkg/workflows"
)

// mockWorkflowStore implements workflowStore for testing.
type mockWorkflowStore struct {
	workflows    map[string]*wf.WorkflowRow
	lastCreated  *wf.WorkflowRow
	lastRun      *wf.WorkflowRunRow
	createErr    error
	createRunErr error
	statuses     map[string]string
	runStatuses  map[string]string
	getRunErr    error
	updateRunErr error
	// runs lets a test pin the FULL run row GetWorkflowRun returns —
	// the cancel mirror needs a queued run carrying its TriggerFireID
	// (the mint shape CreateWorkflowRunWithFire links).
	runs map[string]*wf.WorkflowRunRow
	// fireStatuses/fireResults capture UpdateTriggerFireResult writes —
	// the cancel mirror's fire leg (tsk-suave-corridor-loses). The
	// sticky-terminal guard is mirrored for store parity: a fire that
	// already went terminal refuses further writes (exactly-once).
	fireStatuses map[string]string
	fireResults  map[string]json.RawMessage
	// runWorkflowID is the WorkflowID of the default (unpinned) run rows
	// GetWorkflowRun synthesizes; the run-id routes authorize through it.
	runWorkflowID string
}

func newMockWorkflowStore() *mockWorkflowStore {
	return &mockWorkflowStore{
		workflows:    make(map[string]*wf.WorkflowRow),
		statuses:     make(map[string]string),
		runStatuses:  make(map[string]string),
		runs:         make(map[string]*wf.WorkflowRunRow),
		fireStatuses: make(map[string]string),
		fireResults:  make(map[string]json.RawMessage),
	}
}

func (m *mockWorkflowStore) preSetStatus(runID, status string) {
	m.runStatuses[runID] = status
}

func (m *mockWorkflowStore) CreateWorkflow(_ context.Context, row *wf.WorkflowRow) error {
	if m.createErr != nil {
		return m.createErr
	}
	m.workflows[row.ID] = row
	m.lastCreated = row
	return nil
}

func (m *mockWorkflowStore) ListWorkflows(_ context.Context, ownerType, ownerID string) ([]*wf.WorkflowRow, error) {
	var out []*wf.WorkflowRow
	for _, r := range m.workflows {
		if r.OwnerType == ownerType && r.OwnerID == ownerID {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *mockWorkflowStore) GetWorkflow(_ context.Context, ownerType, ownerID, workflowID string) (*wf.WorkflowRow, error) {
	r, ok := m.workflows[workflowID]
	if !ok || r.OwnerType != ownerType || r.OwnerID != ownerID {
		return nil, wf.ErrNotFound
	}
	return r, nil
}

func (m *mockWorkflowStore) UpdateWorkflow(_ context.Context, ownerType, ownerID, workflowID string, upd *wf.WorkflowUpdate) (*wf.WorkflowRow, error) {
	r, ok := m.workflows[workflowID]
	if !ok || r.OwnerType != ownerType || r.OwnerID != ownerID {
		return nil, wf.ErrNotFound
	}
	if upd.Name != nil {
		r.Name = *upd.Name
	}
	if upd.Status != nil {
		r.Status = *upd.Status
	}
	if upd.Description != nil {
		r.Description = *upd.Description
	}
	if upd.SpecJSON != nil {
		r.SpecJSON = upd.SpecJSON
	}
	if upd.SpecYAML != nil {
		r.SpecYAML = *upd.SpecYAML
	}
	if upd.InputSchema != nil {
		r.InputSchema = upd.InputSchema
	}
	if upd.TargetWorkspaceID != nil {
		if *upd.TargetWorkspaceID == "" {
			r.TargetWorkspaceID = nil
		} else {
			wsID := *upd.TargetWorkspaceID
			r.TargetWorkspaceID = &wsID
		}
	}
	if upd.OnMissingWorkspace != nil {
		r.OnMissingWorkspace = *upd.OnMissingWorkspace
	}
	return r, nil
}

func (m *mockWorkflowStore) DeleteWorkflow(_ context.Context, ownerType, ownerID, workflowID string) error {
	r, ok := m.workflows[workflowID]
	if !ok || r.OwnerType != ownerType || r.OwnerID != ownerID {
		return wf.ErrNotFound
	}
	delete(m.workflows, workflowID)
	return nil
}

func (m *mockWorkflowStore) CountWorkflowsByOwner(_ context.Context, ownerType, ownerID string) (int, error) {
	count := 0
	for _, r := range m.workflows {
		if r.OwnerType == ownerType && r.OwnerID == ownerID {
			count++
		}
	}
	return count, nil
}

func (m *mockWorkflowStore) CreateWorkflowRun(_ context.Context, row *wf.WorkflowRunRow) error {
	if m.createRunErr != nil {
		return m.createRunErr
	}
	m.lastRun = row
	m.workflows[row.ID] = &wf.WorkflowRow{ID: row.ID}
	return nil
}

func (m *mockWorkflowStore) GetWorkflowRun(_ context.Context, runID string) (*wf.WorkflowRunRow, error) {
	if m.getRunErr != nil {
		return nil, m.getRunErr
	}
	if row, ok := m.runs[runID]; ok {
		return row, nil
	}
	status := "queued"
	if s, ok := m.runStatuses[runID]; ok {
		status = s
	}
	return &wf.WorkflowRunRow{ID: runID, WorkflowID: m.runWorkflowID, Status: status}, nil
}

// GetWorkflowPolicy mirrors the store's unscoped owner lookup.
func (m *mockWorkflowStore) GetWorkflowPolicy(_ context.Context, workflowID string) (string, string, string, error) {
	r, ok := m.workflows[workflowID]
	if !ok {
		return "", "", "", wf.ErrNotFound
	}
	return "abort", r.OwnerType, r.OwnerID, nil
}

// ownedRunStore returns a mock whose default runs belong to a workflow
// owned by "test-user" — the caller setupWorkflowRouter authenticates.
func ownedRunStore() *mockWorkflowStore {
	m := newMockWorkflowStore()
	m.workflows["wf-own"] = &wf.WorkflowRow{ID: "wf-own", OwnerType: types.WorkflowOwnerUser, OwnerID: "test-user"}
	m.runWorkflowID = "wf-own"
	return m
}

func (m *mockWorkflowStore) UpdateWorkflowRunStatus(_ context.Context, runID, status string, _ *string, _ json.RawMessage, _ json.RawMessage) error {
	if m.updateRunErr != nil {
		return m.updateRunErr
	}
	m.statuses[runID] = status
	return nil
}

// UpdateTriggerFireResult mirrors the store's fire-mirror verb with its
// sticky-terminal guard (store parity, tsk-suave-corridor-loses): a fire
// that already carries a terminal status refuses the write — the cancel
// mirror cannot clobber a fire the engine already terminaled.
func (m *mockWorkflowStore) UpdateTriggerFireResult(_ context.Context, fireID string, result json.RawMessage, status string) error {
	if cur, ok := m.fireStatuses[fireID]; ok && types.TerminalTriggerFireStatus(cur) {
		return nil
	}
	m.fireStatuses[fireID] = status
	m.fireResults[fireID] = result
	return nil
}

func (m *mockWorkflowStore) ListWorkflowRuns(_ context.Context, _ string, _, _ int) ([]*wf.WorkflowRunRow, error) {
	return nil, nil
}

func (m *mockWorkflowStore) ListNodeRuns(_ context.Context, _ string) ([]*wf.WorkflowNodeRunRow, error) {
	return nil, nil
}

func (m *mockWorkflowStore) ListWorkflowRunsByWorkspace(_ context.Context, _ string) ([]*wf.WorkflowRunRow, error) {
	return nil, nil
}

func (m *mockWorkflowStore) ListSessionOrigins(_ context.Context, _ string) ([]*wf.SessionOriginRow, error) {
	return []*wf.SessionOriginRow{
		{SessionID: "ses_1", WorkspaceID: "ws_1", Origin: "routine", Title: "Nightly check"},
	}, nil
}

func TestWorkflowListSessionOrigins(t *testing.T) {
	store := newMockWorkflowStore()
	quota := &mockQuotaChecker{values: map[string]int{}}
	h := NewUserWorkflowsHandler(store, quota)

	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("GET", "/", nil)
	c.Params = gin.Params{{Key: "id", Value: "ws_1"}}
	h.ListSessionOrigins(c)

	require.Equal(t, http.StatusOK, w.Code)
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	origins := resp["origins"].([]any)
	require.Len(t, origins, 1)
	first := origins[0].(map[string]any)
	assert.Equal(t, "ses_1", first["sessionId"])
	assert.Equal(t, "routine", first["origin"])
}

func TestWorkflowListActiveRunsByWorkspace(t *testing.T) {
	store := newMockWorkflowStore()
	quota := &mockQuotaChecker{values: map[string]int{}}
	h := NewUserWorkflowsHandler(store, quota)

	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("GET", "/", nil)
	c.Params = gin.Params{{Key: "id", Value: "ws_1"}}
	h.ListActiveRunsByWorkspace(c)

	require.Equal(t, http.StatusOK, w.Code)
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	runs, ok := resp["runs"].([]any)
	assert.True(t, ok)
	assert.Empty(t, runs)
}

func TestWorkflowListSessionOrigins_MissingWorkspaceID(t *testing.T) {
	store := newMockWorkflowStore()
	quota := &mockQuotaChecker{values: map[string]int{}}
	h := NewUserWorkflowsHandler(store, quota)

	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("GET", "/", nil)
	h.ListSessionOrigins(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

// mockQuotaChecker implements workflowQuotaChecker.
type mockQuotaChecker struct {
	values map[string]int
	// errKeys makes GetInt fail for the named keys (settings-fault pins).
	errKeys map[string]bool
}

func (m *mockQuotaChecker) GetInt(_ context.Context, key string) (int, error) {
	if m.errKeys[key] {
		return 0, errors.New("settings unavailable")
	}
	return m.values[key], nil
}

// fakeWorkspaceExistencer arms the parent-id contract checks in tests.
type fakeWorkspaceExistencer struct {
	exists map[string]bool
	err    error
}

func (f *fakeWorkspaceExistencer) WorkspaceExistsByID(_ context.Context, workspaceID string) (bool, error) {
	if f.err != nil {
		return false, f.err
	}
	return f.exists[workspaceID], nil
}

func setupWorkflowRouter(t *testing.T, store workflowStore, quota workflowQuotaChecker) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := NewUserWorkflowsHandler(store, quota)
	group := r.Group("/api/v1/me/workflows")
	group.Use(func(c *gin.Context) { c.Set("userID", "test-user"); c.Next() })
	group.GET("", h.UserList)
	group.POST("", h.UserCreate)
	group.GET("/:id", h.UserGet)
	group.PUT("/:id", h.UserUpdate)
	group.DELETE("/:id", h.UserDelete)

	runs := r.Group("/api/v1/me/runs")
	runs.Use(func(c *gin.Context) { c.Set("userID", "test-user"); c.Next() })
	runs.GET("/:runId", h.GetRun)
	runs.POST("/:runId/cancel", h.CancelRun)

	wfRuns := r.Group("/api/v1/me/workflows")
	wfRuns.Use(func(c *gin.Context) { c.Set("userID", "test-user"); c.Next() })
	wfRuns.POST("/:id/runs", h.UserRunWorkflow)
	return r
}

func doWFRequest(t *testing.T, r *gin.Engine, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		b, _ := json.Marshal(body)
		buf.Write(b)
	}
	req := httptest.NewRequest(method, path, &buf)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestWorkflowCreate_Success(t *testing.T) {
	store := newMockWorkflowStore()
	quota := &mockQuotaChecker{values: map[string]int{"workflows.maxPerUser": 50}}
	r := setupWorkflowRouter(t, store, quota)

	validSpec := `{"nodes":[{"id":"start","type":"script","data":{"language":"python","handler":"def handler(i): return {}"}}],"edges":[]}`

	w := doWFRequest(t, r, "POST", "/api/v1/me/workflows", map[string]any{
		"name":     "my-workflow",
		"specYaml": validSpec,
	})
	require.Equal(t, http.StatusCreated, w.Code)

	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "my-workflow", resp["name"])
	assert.Equal(t, "my-workflow", resp["slug"])
	assert.Equal(t, "draft", resp["status"])
}

func TestWorkflowCreate_InvalidSpec(t *testing.T) {
	store := newMockWorkflowStore()
	quota := &mockQuotaChecker{values: map[string]int{}}
	r := setupWorkflowRouter(t, store, quota)

	// Spec with a cycle.
	cyclicSpec := `{"nodes":[{"id":"a","type":"script","data":{"language":"python","handler":"x"}},{"id":"b","type":"script","data":{"language":"python","handler":"x"}}],"edges":[{"source":"a","target":"b"},{"source":"b","target":"a"}]}`

	w := doWFRequest(t, r, "POST", "/api/v1/me/workflows", map[string]any{
		"name":     "bad-workflow",
		"specYaml": cyclicSpec,
	})
	assert.Equal(t, http.StatusBadRequest, w.Code)

	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Contains(t, resp["error"], "validation failed")
}

func TestWorkflowCreate_InvalidName(t *testing.T) {
	store := newMockWorkflowStore()
	quota := &mockQuotaChecker{values: map[string]int{}}
	r := setupWorkflowRouter(t, store, quota)

	w := doWFRequest(t, r, "POST", "/api/v1/me/workflows", map[string]any{
		"name":     "",
		"specYaml": `{}`,
	})
	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestWorkflowCreate_QuotaExceeded(t *testing.T) {
	store := newMockWorkflowStore()
	quota := &mockQuotaChecker{values: map[string]int{"workflows.maxPerUser": 0}} // 0 = unlimited

	// Create one workflow, then set quota to 1.
	quota.values["workflows.maxPerUser"] = 1
	r := setupWorkflowRouter(t, store, quota)

	validSpec := `{"nodes":[{"id":"start","type":"script","data":{"language":"python","handler":"x"}}],"edges":[]}`

	// First succeeds (count 0 < 1).
	w1 := doWFRequest(t, r, "POST", "/api/v1/me/workflows", map[string]any{"name": "first", "specYaml": validSpec})
	require.Equal(t, http.StatusCreated, w1.Code)

	// Second fails (count 1 >= 1).
	w2 := doWFRequest(t, r, "POST", "/api/v1/me/workflows", map[string]any{"name": "second", "specYaml": validSpec})
	assert.Equal(t, http.StatusConflict, w2.Code)
}

func TestWorkflowGet_Success(t *testing.T) {
	store := newMockWorkflowStore()
	quota := &mockQuotaChecker{values: map[string]int{}}
	r := setupWorkflowRouter(t, store, quota)

	// Create first.
	validSpec := `{"nodes":[{"id":"start","type":"script","data":{"language":"python","handler":"x"}}],"edges":[]}`
	w := doWFRequest(t, r, "POST", "/api/v1/me/workflows", map[string]any{"name": "test", "specYaml": validSpec})
	require.Equal(t, http.StatusCreated, w.Code)

	var created map[string]any
	json.Unmarshal(w.Body.Bytes(), &created)
	workflowID := created["id"].(string)

	// Get it back.
	w2 := doWFRequest(t, r, "GET", "/api/v1/me/workflows/"+workflowID, nil)
	require.Equal(t, http.StatusOK, w2.Code)

	var got map[string]any
	json.Unmarshal(w2.Body.Bytes(), &got)
	assert.Equal(t, "test", got["name"])
}

func TestWorkflowGet_NotFound(t *testing.T) {
	store := newMockWorkflowStore()
	quota := &mockQuotaChecker{values: map[string]int{}}
	r := setupWorkflowRouter(t, store, quota)

	w := doWFRequest(t, r, "GET", "/api/v1/me/workflows/nonexistent", nil)
	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestWorkflowList(t *testing.T) {
	store := newMockWorkflowStore()
	quota := &mockQuotaChecker{values: map[string]int{}}
	r := setupWorkflowRouter(t, store, quota)

	validSpec := `{"nodes":[{"id":"start","type":"script","data":{"language":"python","handler":"x"}}],"edges":[]}`

	doWFRequest(t, r, "POST", "/api/v1/me/workflows", map[string]any{"name": "wf-a", "specYaml": validSpec})
	doWFRequest(t, r, "POST", "/api/v1/me/workflows", map[string]any{"name": "wf-b", "specYaml": validSpec})

	w := doWFRequest(t, r, "GET", "/api/v1/me/workflows", nil)
	require.Equal(t, http.StatusOK, w.Code)

	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	workflows := resp["workflows"].([]any)
	assert.Len(t, workflows, 2)
}

func TestWorkflowUpdate_StatusOnly(t *testing.T) {
	store := newMockWorkflowStore()
	quota := &mockQuotaChecker{values: map[string]int{}}
	r := setupWorkflowRouter(t, store, quota)

	validSpec := `{"nodes":[{"id":"start","type":"script","data":{"language":"python","handler":"x"}}],"edges":[]}`
	w := doWFRequest(t, r, "POST", "/api/v1/me/workflows", map[string]any{"name": "test", "specYaml": validSpec})
	require.Equal(t, http.StatusCreated, w.Code)

	var created map[string]any
	json.Unmarshal(w.Body.Bytes(), &created)
	workflowID := created["id"].(string)

	// Update only status → name preserved.
	w2 := doWFRequest(t, r, "PUT", "/api/v1/me/workflows/"+workflowID, map[string]any{
		"status": "active",
	})
	require.Equal(t, http.StatusOK, w2.Code)

	var updated map[string]any
	json.Unmarshal(w2.Body.Bytes(), &updated)
	assert.Equal(t, "active", updated["status"])
	assert.Equal(t, "test", updated["name"])
}

func TestWorkflowUpdate_NotFound(t *testing.T) {
	store := newMockWorkflowStore()
	quota := &mockQuotaChecker{values: map[string]int{}}
	r := setupWorkflowRouter(t, store, quota)

	w := doWFRequest(t, r, "PUT", "/api/v1/me/workflows/nonexistent", map[string]any{
		"status": "active",
	})
	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestWorkflowDelete_Success(t *testing.T) {
	store := newMockWorkflowStore()
	quota := &mockQuotaChecker{values: map[string]int{}}
	r := setupWorkflowRouter(t, store, quota)

	validSpec := `{"nodes":[{"id":"start","type":"script","data":{"language":"python","handler":"x"}}],"edges":[]}`
	w := doWFRequest(t, r, "POST", "/api/v1/me/workflows", map[string]any{"name": "test", "specYaml": validSpec})
	require.Equal(t, http.StatusCreated, w.Code)

	var created map[string]any
	json.Unmarshal(w.Body.Bytes(), &created)
	workflowID := created["id"].(string)

	// Delete.
	w2 := doWFRequest(t, r, "DELETE", "/api/v1/me/workflows/"+workflowID, nil)
	assert.Equal(t, http.StatusOK, w2.Code)

	// Get → 404.
	w3 := doWFRequest(t, r, "GET", "/api/v1/me/workflows/"+workflowID, nil)
	assert.Equal(t, http.StatusNotFound, w3.Code)
}

func TestWorkflowDelete_NotFound(t *testing.T) {
	store := newMockWorkflowStore()
	quota := &mockQuotaChecker{values: map[string]int{}}
	r := setupWorkflowRouter(t, store, quota)

	w := doWFRequest(t, r, "DELETE", "/api/v1/me/workflows/nonexistent", nil)
	assert.Equal(t, 404, w.Code)
}

func TestWorkflowCancelRun_Success(t *testing.T) {
	store := ownedRunStore()
	quota := &mockQuotaChecker{values: map[string]int{}}
	r := setupWorkflowRouter(t, store, quota)

	w := doWFRequest(t, r, "POST", "/api/v1/me/runs/run-1/cancel", nil)
	assert.Equal(t, 200, w.Code)
	assert.Equal(t, "canceled", store.statuses["run-1"])
}

func TestWorkflowCancelRun_AlreadyTerminal(t *testing.T) {
	store := ownedRunStore()
	store.preSetStatus("run-2", "succeeded")
	quota := &mockQuotaChecker{values: map[string]int{}}
	r := setupWorkflowRouter(t, store, quota)

	w := doWFRequest(t, r, "POST", "/api/v1/me/runs/run-2/cancel", nil)
	assert.Equal(t, 409, w.Code)
}

// Audit L1: the handler's terminal check is a read; the run can go
// terminal before the write. The store's guarded UPDATE refuses it with
// ErrRunTerminal, and the handler must answer the same 409 as the fast
// path — not 500, and never claim the cancel happened.
func TestWorkflowCancelRun_LostRaceToTerminal(t *testing.T) {
	store := ownedRunStore()               // authorizeRun resolves the run's workflow + policy first
	store.updateRunErr = wf.ErrRunTerminal // read says running; the write loses
	quota := &mockQuotaChecker{values: map[string]int{}}
	r := setupWorkflowRouter(t, store, quota)

	w := doWFRequest(t, r, "POST", "/api/v1/me/runs/run-1/cancel", nil)
	assert.Equal(t, 409, w.Code)
	assert.Empty(t, store.fireStatuses, "a refused cancel must not mirror a skipped fire")
}

func TestWorkflowCancelRun_NotFound(t *testing.T) {
	store := ownedRunStore()
	store.getRunErr = wf.ErrNotFound
	quota := &mockQuotaChecker{values: map[string]int{}}
	r := setupWorkflowRouter(t, store, quota)

	w := doWFRequest(t, r, "POST", "/api/v1/me/runs/nonexistent/cancel", nil)
	assert.Equal(t, 404, w.Code)
}

func TestWorkflowCancelRun_StoreError(t *testing.T) {
	store := ownedRunStore()
	store.updateRunErr = errors.New("DB down")
	quota := &mockQuotaChecker{values: map[string]int{}}
	r := setupWorkflowRouter(t, store, quota)

	w := doWFRequest(t, r, "POST", "/api/v1/me/runs/run-1/cancel", nil)
	assert.Equal(t, 500, w.Code)
}

// tsk-suave-corridor-loses, review round 0: a user-canceled run's fire
// row must reach a terminal status too. The queued-run shape never
// reaches the reconciler's mirror legs (a canceled run is never claimed
// — ClaimQueuedRuns claims queued runs; the routine drain sweeps
// routine fires only), so CancelRun itself mirrors the outcome: the
// fire ends skipped with the canceled_by_user reason in result — the
// #1834 disabled-cancel shape. A fire that already went terminal
// (the engine failed the run mid-flight) keeps its status (the
// store's sticky guard — the first terminal outcome stands).
func TestWorkflowCancelRun_MirrorsTriggerFireTerminal(t *testing.T) {
	quota := &mockQuotaChecker{values: map[string]int{}}
	fireID := "fire-cancel-1"
	triggerID := "trig-cancel-1"

	t.Run("queued trigger-minted run: the fire ends skipped with the reason", func(t *testing.T) {
		store := ownedRunStore()
		store.runs["run-c1"] = &wf.WorkflowRunRow{
			ID: "run-c1", Status: types.RunStatusQueued,
			WorkflowID: "wf-own", TriggerID: &triggerID, TriggerFireID: &fireID,
		}
		r := setupWorkflowRouter(t, store, quota)

		w := doWFRequest(t, r, "POST", "/api/v1/me/runs/run-c1/cancel", nil)
		assert.Equal(t, 200, w.Code)
		assert.Equal(t, types.RunStatusCanceled, store.statuses["run-c1"])
		assert.Equal(t, types.TriggerFireSkipped, store.fireStatuses[fireID],
			"a user-canceled run's fire must reach terminal status — the stuck-fire audit state the story eliminates")
		assert.Contains(t, string(store.fireResults[fireID]), "canceled_by_user")
	})

	t.Run("fire already terminal: the sticky guard keeps its status", func(t *testing.T) {
		store := ownedRunStore()
		store.runs["run-c2"] = &wf.WorkflowRunRow{
			ID: "run-c2", Status: types.RunStatusQueued,
			WorkflowID: "wf-own", TriggerID: &triggerID, TriggerFireID: &fireID,
		}
		// The engine already failed this run's fire mid-flight; the run
		// row was re-queued (a crash-recovery shape) and is now canceled.
		store.fireStatuses[fireID] = types.TriggerFireFailed
		store.fireResults[fireID] = json.RawMessage(`{"code":"node_failed","error":"boom"}`)
		r := setupWorkflowRouter(t, store, quota)

		w := doWFRequest(t, r, "POST", "/api/v1/me/runs/run-c2/cancel", nil)
		assert.Equal(t, 200, w.Code)
		assert.Equal(t, types.TriggerFireFailed, store.fireStatuses[fireID],
			"the cancel mirror must not clobber the first terminal outcome")
		assert.Contains(t, string(store.fireResults[fireID]), "node_failed")
	})

	t.Run("manual run (no fire): no fire write attempted", func(t *testing.T) {
		store := ownedRunStore()
		store.runs["run-c3"] = &wf.WorkflowRunRow{ID: "run-c3", WorkflowID: "wf-own", Status: types.RunStatusQueued}
		r := setupWorkflowRouter(t, store, quota)

		w := doWFRequest(t, r, "POST", "/api/v1/me/runs/run-c3/cancel", nil)
		assert.Equal(t, 200, w.Code)
		assert.Empty(t, store.fireStatuses)
	})
}

func TestSlugify(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"My Workflow", "my-workflow"},
		{"process_meetings", "process-meetings"},
		{"  Trimmed  ", "trimmed"},
		{"---edges---", "edges"},
		{"", "workflow"},
		{"UPPER", "upper"},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			assert.Equal(t, tt.want, slugify(tt.input))
		})
	}
}

func TestWorkflowCreate_SlugProvided(t *testing.T) {
	store := newMockWorkflowStore()
	quota := &mockQuotaChecker{values: map[string]int{}}
	r := setupWorkflowRouter(t, store, quota)

	validSpec := `{"nodes":[{"id":"start","type":"script","data":{"language":"python","handler":"x"}}],"edges":[]}`

	w := doWFRequest(t, r, "POST", "/api/v1/me/workflows", map[string]any{
		"name":     "My Workflow Name",
		"slug":     "custom-slug",
		"specYaml": validSpec,
	})
	require.Equal(t, http.StatusCreated, w.Code)

	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	assert.Equal(t, "custom-slug", resp["slug"])
}

func TestWorkflowCreate_StoreError(t *testing.T) {
	store := newMockWorkflowStore()
	store.createErr = errors.New("internal DB error")
	quota := &mockQuotaChecker{values: map[string]int{}}
	r := setupWorkflowRouter(t, store, quota)

	validSpec := `{"nodes":[{"id":"start","type":"script","data":{"language":"python","handler":"x"}}],"edges":[]}`

	w := doWFRequest(t, r, "POST", "/api/v1/me/workflows", map[string]any{
		"name":     "test",
		"specYaml": validSpec,
	})
	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

func TestWorkflowCreate_OnMissingWorkspace_Create(t *testing.T) {
	store := newMockWorkflowStore()
	quota := &mockQuotaChecker{values: map[string]int{"workflows.maxPerUser": 50}}
	r := setupWorkflowRouter(t, store, quota)

	validSpec := `{"nodes":[{"id":"start","type":"script","data":{"language":"python","handler":"x"}}],"edges":[]}`

	w := doWFRequest(t, r, "POST", "/api/v1/me/workflows", map[string]any{
		"name":               "auto-create-wf",
		"specYaml":           validSpec,
		"onMissingWorkspace": "create",
	})
	require.Equal(t, http.StatusCreated, w.Code)

	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "create", resp["onMissingWorkspace"])
	assert.Equal(t, "create", store.lastCreated.OnMissingWorkspace)
}

func TestWorkflowCreate_OnMissingWorkspace_DefaultsToAbort(t *testing.T) {
	store := newMockWorkflowStore()
	quota := &mockQuotaChecker{values: map[string]int{"workflows.maxPerUser": 50}}
	r := setupWorkflowRouter(t, store, quota)

	validSpec := `{"nodes":[{"id":"start","type":"script","data":{"language":"python","handler":"x"}}],"edges":[]}`

	w := doWFRequest(t, r, "POST", "/api/v1/me/workflows", map[string]any{
		"name":     "abort-wf",
		"specYaml": validSpec,
	})
	require.Equal(t, http.StatusCreated, w.Code)

	assert.Equal(t, "abort", store.lastCreated.OnMissingWorkspace)
}

func TestWorkflowCreate_OnMissingWorkspace_InvalidValue(t *testing.T) {
	store := newMockWorkflowStore()
	quota := &mockQuotaChecker{values: map[string]int{"workflows.maxPerUser": 50}}
	r := setupWorkflowRouter(t, store, quota)

	validSpec := `{"nodes":[{"id":"start","type":"script","data":{"language":"python","handler":"x"}}],"edges":[]}`

	w := doWFRequest(t, r, "POST", "/api/v1/me/workflows", map[string]any{
		"name":               "bad-policy",
		"specYaml":           validSpec,
		"onMissingWorkspace": "skip",
	})
	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestWorkflowUpdate_OnMissingWorkspace(t *testing.T) {
	store := newMockWorkflowStore()
	store.workflows["wf-up"] = &wf.WorkflowRow{
		ID: "wf-up", OwnerType: "user", OwnerID: "test-user",
		Name: "test", Slug: "test", Status: "draft",
		OnMissingWorkspace: "abort",
		SpecYAML:           "{}", SpecJSON: json.RawMessage(`{}`),
	}
	quota := &mockQuotaChecker{values: map[string]int{}}
	r := setupWorkflowRouter(t, store, quota)

	w := doWFRequest(t, r, "PUT", "/api/v1/me/workflows/wf-up", map[string]any{
		"onMissingWorkspace": "create",
	})
	require.Equal(t, http.StatusOK, w.Code)

	updated := store.workflows["wf-up"]
	assert.Equal(t, "create", updated.OnMissingWorkspace)
}

func TestWorkflowUpdate_OnMissingWorkspace_Invalid(t *testing.T) {
	store := newMockWorkflowStore()
	store.workflows["wf-bad"] = &wf.WorkflowRow{
		ID: "wf-bad", OwnerType: "user", OwnerID: "test-user",
		Name: "test", Slug: "test", Status: "draft",
		OnMissingWorkspace: "abort",
		SpecYAML:           "{}", SpecJSON: json.RawMessage(`{}`),
	}
	quota := &mockQuotaChecker{values: map[string]int{}}
	r := setupWorkflowRouter(t, store, quota)

	w := doWFRequest(t, r, "PUT", "/api/v1/me/workflows/wf-bad", map[string]any{
		"onMissingWorkspace": "wait",
	})
	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestWorkflowUpdate_TargetWorkspaceID(t *testing.T) {
	store := newMockWorkflowStore()
	store.workflows["wf-ws"] = &wf.WorkflowRow{
		ID: "wf-ws", OwnerType: "user", OwnerID: "test-user",
		Name: "test", Slug: "test", Status: "draft",
		SpecYAML: "{}", SpecJSON: json.RawMessage(`{}`),
	}
	quota := &mockQuotaChecker{values: map[string]int{}}
	r := setupWorkflowRouter(t, store, quota)

	w := doWFRequest(t, r, "PUT", "/api/v1/me/workflows/wf-ws", map[string]any{
		"targetWorkspaceId": "ws-target-1",
	})
	require.Equal(t, http.StatusOK, w.Code)

	updated := store.workflows["wf-ws"]
	require.NotNil(t, updated.TargetWorkspaceID)
	assert.Equal(t, "ws-target-1", *updated.TargetWorkspaceID)
}

// --- #1413: run input must satisfy the workflow's inputSchema ---

func setupWorkflowRunRouter(store workflowStore) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := NewUserWorkflowsHandler(store, nil)
	r.POST("/api/v1/me/workflows/:id/runs", func(c *gin.Context) {
		c.Set("userID", "test-user")
		h.UserRunWorkflow(c)
	})
	return r
}

func TestWorkflowRun_InputSchemaEnforced(t *testing.T) {
	store := newMockWorkflowStore()
	target := "ws-1"
	store.workflows["wf-1"] = &wf.WorkflowRow{
		ID: "wf-1", OwnerType: types.WorkflowOwnerUser, OwnerID: "test-user",
		TargetWorkspaceID: &target,
		InputSchema:       json.RawMessage(`{"type":"object","required":["topic"],"properties":{"topic":{"type":"string"}}}`),
	}
	r := setupWorkflowRunRouter(store)

	// Missing the required field: rejected before a run is queued.
	w := doWFRequest(t, r, "POST", "/api/v1/me/workflows/wf-1/runs", map[string]any{
		"input": map[string]any{"wrong": true},
	})
	require.Equal(t, http.StatusBadRequest, w.Code, "body: %s", w.Body.String())
	assert.Contains(t, w.Body.String(), "inputSchema")
	assert.Nil(t, store.lastRun, "no run row may be created for invalid input")

	// Wrong type: also rejected.
	w = doWFRequest(t, r, "POST", "/api/v1/me/workflows/wf-1/runs", map[string]any{
		"input": map[string]any{"topic": 42},
	})
	require.Equal(t, http.StatusBadRequest, w.Code)

	// Valid input still queues.
	w = doWFRequest(t, r, "POST", "/api/v1/me/workflows/wf-1/runs", map[string]any{
		"input": map[string]any{"topic": "ship"},
	})
	require.Equal(t, http.StatusAccepted, w.Code, "body: %s", w.Body.String())
	require.NotNil(t, store.lastRun)
	assert.Equal(t, types.RunStatusQueued, store.lastRun.Status)
}

func TestWorkflowCreate_MalformedInputSchemaRejected(t *testing.T) {
	store := newMockWorkflowStore()
	quota := &mockQuotaChecker{values: map[string]int{}}
	r := setupWorkflowRouter(t, store, quota)

	w := doWFRequest(t, r, "POST", "/api/v1/me/workflows", map[string]any{
		"name":        "bad-schema",
		"specYaml":    `{"nodes": [{"id": "a", "type": "script", "data": {"language": "python", "handler": "def handler(i): return {}"}}], "edges": []}`,
		"inputSchema": `{"type":"object",`,
	})
	require.Equal(t, http.StatusBadRequest, w.Code, "body: %s", w.Body.String())
	assert.Contains(t, w.Body.String(), "inputSchema")
}

// --- #1433: the inputSchema write gate must require object-rooted schemas ---

// validObjectRootedInputSchema is a schema a run input can actually satisfy.
const validObjectRootedInputSchema = `{"type":"object","required":["topic"],"properties":{"topic":{"type":"string"}}}`

const minimalValidWorkflowSpec = `{"nodes":[{"id":"start","type":"script","data":{"language":"python","handler":"x"}}],"edges":[]}`

// Non-object-rooted schemas COMPILE — the #1413 gate let them through —
// but a run input is always a JSON object, so every subsequent run 400s
// with "got string, want object". The create path must reject them.
func TestWorkflowCreate_NonObjectRootedInputSchemaRejected(t *testing.T) {
	for _, schema := range []string{
		`{"type":"string"}`,
		`{"type":"number"}`,
		`{"type":"array","items":{"type":"string"}}`,
	} {
		store := newMockWorkflowStore()
		r := setupWorkflowRouter(t, store, &mockQuotaChecker{values: map[string]int{}})

		w := doWFRequest(t, r, "POST", "/api/v1/me/workflows", map[string]any{
			"name":        "non-object-rooted",
			"specYaml":    minimalValidWorkflowSpec,
			"inputSchema": json.RawMessage(schema),
		})
		require.Equal(t, http.StatusBadRequest, w.Code, "schema %s: body: %s", schema, w.Body.String())
		assert.Contains(t, w.Body.String(), "inputSchema")
		assert.Nil(t, store.lastCreated, "no row may be stored for a schema no run input can satisfy")
	}
}

func TestWorkflowCreate_ObjectRootedInputSchemaAccepted(t *testing.T) {
	store := newMockWorkflowStore()
	r := setupWorkflowRouter(t, store, &mockQuotaChecker{values: map[string]int{}})

	w := doWFRequest(t, r, "POST", "/api/v1/me/workflows", map[string]any{
		"name":        "valid-schema",
		"specYaml":    minimalValidWorkflowSpec,
		"inputSchema": json.RawMessage(validObjectRootedInputSchema),
	})
	require.Equal(t, http.StatusCreated, w.Code, "body: %s", w.Body.String())
	require.NotNil(t, store.lastCreated)
	assert.Equal(t, json.RawMessage(validObjectRootedInputSchema), store.lastCreated.InputSchema)
}

// Explicit JSON null at write time means schema-less — the same as an
// absent field. It must NOT 400 (pre-#1433 it died on compilation: a
// null document is not a valid JSON Schema), and nothing schema-like is
// stored for the row.
func TestWorkflowCreate_NullInputSchemaIsSchemaLess(t *testing.T) {
	store := newMockWorkflowStore()
	r := setupWorkflowRouter(t, store, &mockQuotaChecker{values: map[string]int{}})

	w := doWFRequest(t, r, "POST", "/api/v1/me/workflows", map[string]any{
		"name":        "null-schema",
		"specYaml":    minimalValidWorkflowSpec,
		"inputSchema": nil,
	})
	require.Equal(t, http.StatusCreated, w.Code, "body: %s", w.Body.String())
	require.NotNil(t, store.lastCreated)
	assert.Empty(t, store.lastCreated.InputSchema, "explicit null normalizes to an absent schema")
}

// The update path (schema-only PATCH included) shares the gate.
func TestWorkflowUpdate_NonObjectRootedInputSchemaRejected(t *testing.T) {
	for _, tc := range []struct {
		name       string
		schema     any // json.RawMessage embeds verbatim; string marshals as a JSON string (garbage convention, see malformed-create test)
		wantSubstr string
	}{
		{"string-rooted", json.RawMessage(`{"type":"string"}`), "inputSchema"},
		{"garbage", `{"type":"object",`, "inputSchema"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newMockWorkflowStore()
			store.workflows["wf-s"] = &wf.WorkflowRow{
				ID: "wf-s", OwnerType: "user", OwnerID: "test-user",
				Name: "test", Slug: "test", Status: "draft",
				SpecYAML: "{}", SpecJSON: json.RawMessage(`{}`),
				InputSchema: json.RawMessage(validObjectRootedInputSchema),
			}
			r := setupWorkflowRouter(t, store, &mockQuotaChecker{values: map[string]int{}})

			w := doWFRequest(t, r, "PUT", "/api/v1/me/workflows/wf-s", map[string]any{
				"inputSchema": tc.schema,
			})
			require.Equal(t, http.StatusBadRequest, w.Code, "body: %s", w.Body.String())
			assert.Contains(t, w.Body.String(), tc.wantSubstr)
			// The stored schema survives a rejected patch untouched.
			assert.Equal(t, json.RawMessage(validObjectRootedInputSchema), store.workflows["wf-s"].InputSchema)
		})
	}
}

func TestWorkflowUpdate_ObjectRootedInputSchemaReplaces(t *testing.T) {
	store := newMockWorkflowStore()
	store.workflows["wf-r"] = &wf.WorkflowRow{
		ID: "wf-r", OwnerType: "user", OwnerID: "test-user",
		Name: "test", Slug: "test", Status: "draft",
		SpecYAML: "{}", SpecJSON: json.RawMessage(`{}`),
		InputSchema: json.RawMessage(`{"type":"object","properties":{"old":{"type":"string"}}}`),
	}
	r := setupWorkflowRouter(t, store, &mockQuotaChecker{values: map[string]int{}})

	w := doWFRequest(t, r, "PUT", "/api/v1/me/workflows/wf-r", map[string]any{
		"inputSchema": json.RawMessage(validObjectRootedInputSchema),
	})
	require.Equal(t, http.StatusOK, w.Code, "body: %s", w.Body.String())
	assert.Equal(t, json.RawMessage(validObjectRootedInputSchema), store.workflows["wf-r"].InputSchema)
}

// A schema-only PATCH carrying an explicit JSON null must not 400 — and
// "null is schema-less, same as absent" means it keeps the stored schema
// rather than clearing it (absent fields keep existing on PATCH).
func TestWorkflowUpdate_NullInputSchemaKeepsExisting(t *testing.T) {
	store := newMockWorkflowStore()
	store.workflows["wf-n"] = &wf.WorkflowRow{
		ID: "wf-n", OwnerType: "user", OwnerID: "test-user",
		Name: "test", Slug: "test", Status: "draft",
		SpecYAML: "{}", SpecJSON: json.RawMessage(`{}`),
		InputSchema: json.RawMessage(validObjectRootedInputSchema),
	}
	r := setupWorkflowRouter(t, store, &mockQuotaChecker{values: map[string]int{}})

	w := doWFRequest(t, r, "PUT", "/api/v1/me/workflows/wf-n", map[string]any{
		"inputSchema": nil,
	})
	require.Equal(t, http.StatusOK, w.Code, "body: %s", w.Body.String())
	assert.Equal(t, json.RawMessage(validObjectRootedInputSchema), store.workflows["wf-n"].InputSchema,
		"explicit null behaves exactly like an omitted field: keep existing")
}

// A stored row whose input_schema column holds the JSON literal null
// (jsonb 'null', not SQL NULL — e.g. written before #1433's write-time
// normalization) must behave schema-less at run time, not 400 every run.
func TestWorkflowRun_NullStoredInputSchemaRowIsSchemaLess(t *testing.T) {
	store := newMockWorkflowStore()
	target := "ws-1"
	store.workflows["wf-nullrow"] = &wf.WorkflowRow{
		ID: "wf-nullrow", OwnerType: types.WorkflowOwnerUser, OwnerID: "test-user",
		TargetWorkspaceID: &target,
		InputSchema:       json.RawMessage(`null`),
	}
	r := setupWorkflowRunRouter(store)

	w := doWFRequest(t, r, "POST", "/api/v1/me/workflows/wf-nullrow/runs", map[string]any{
		"input": map[string]any{"topic": "ship"},
	})
	require.Equal(t, http.StatusAccepted, w.Code, "body: %s", w.Body.String())
	require.NotNil(t, store.lastRun, "a schema-less row must still queue runs")
	assert.Equal(t, types.RunStatusQueued, store.lastRun.Status)
}

func TestWorkflowCreate_YAMLSpec(t *testing.T) {
	store := newMockWorkflowStore()
	r := setupWorkflowRouter(t, store, &mockQuotaChecker{values: map[string]int{}})

	yamlSpec := `nodes:
  - id: say
    type: agent
    data:
      prompt: "hello"
edges: []
`
	w := doWFRequest(t, r, "POST", "/api/v1/me/workflows", map[string]any{
		"name": "yaml-spec", "specYaml": yamlSpec,
		"targetWorkspaceId": "ws-1",
	})
	require.Equal(t, 201, w.Code, "body: %s", w.Body.String())
	require.NotNil(t, store.lastCreated)
	assert.NotNil(t, store.lastCreated.SpecJSON, "YAML normalized to the JSON spec column")
	assert.Contains(t, string(store.lastCreated.SpecJSON), `"hello"`, "content preserved through the dialect conversion")
}

func TestWorkflowCreate_NeitherJSONNorYAML(t *testing.T) {
	store := newMockWorkflowStore()
	r := setupWorkflowRouter(t, store, &mockQuotaChecker{values: map[string]int{}})

	w := doWFRequest(t, r, "POST", "/api/v1/me/workflows", map[string]any{
		"name": "garbage", "specYaml": "}: not yaml [or json", "targetWorkspaceId": "ws-1",
	})
	require.Equal(t, 400, w.Code)
	assert.Contains(t, w.Body.String(), "neither JSON nor YAML", "the error names the dialect problem, not a JSON parse artifact")
}

// #1418: direct table-driven coverage of extractSpecJSON across its
// input classes.
func TestExtractSpecJSON_Table(t *testing.T) {
	cases := []struct {
		name    string
		in      string
		want    string
		wantErr string
	}{
		{"empty -> empty object", "", "{}", ""},
		{"whitespace-only", "   \n\t", "{}", ""},
		{"JSON object passes through", `{"nodes":[]}`, `{"nodes":[]}`, ""},
		{"JSON array passes through", `[1,2]`, `[1,2]`, ""},
		{"block YAML converts", "nodes: []\nedges: []", `{"edges":[],"nodes":[]}`, ""},
		{"flow YAML converts", `{nodes: [], edges: []}`, `{"edges":[],"nodes":[]}`, ""},
		{"bare scalar YAML", "just-a-string", `"just-a-string"`, ""},
		{"multi-doc rejected", "nodes: []\n---\nedges: []", "", "single document"},
		{"malformed second doc rejected", "nodes: []\n---\n: oops", "", "trailing YAML"},
		{"garbage rejected", "}: not yaml [or json", "", "neither JSON nor YAML"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := extractSpecJSON(tc.in)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("want error containing %q, got %v (out %s)", tc.wantErr, err, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("want %s, got %s", tc.want, got)
			}
		})
	}
}

// The update path shares the dialect handling — YAML specs update too.
func TestWorkflowUpdate_YAMLSpec(t *testing.T) {
	store := newMockWorkflowStore()
	target := "ws-1"
	store.workflows["wf-y1"] = &wf.WorkflowRow{
		ID: "wf-y1", OwnerType: "user", OwnerID: "test-user",
		SpecJSON: json.RawMessage(`{"nodes":[],"edges":[]}`), TargetWorkspaceID: &target,
	}
	r := setupWorkflowRouter(t, store, &mockQuotaChecker{values: map[string]int{}})

	w := doWFRequest(t, r, "PUT", "/api/v1/me/workflows/wf-y1", map[string]any{
		"specYaml": "nodes:\n  - id: a\n    type: agent\n    data:\n      prompt: hi\nedges: []\n",
	})
	require.Equal(t, 200, w.Code, "body: %s", w.Body.String())
	assert.Contains(t, w.Body.String(), "wf-y1")
	// Storage contract: the caller's dialect is kept VERBATIM in
	// specYaml; the normalized canonical form lands in the SpecJSON
	// column run-time consumers read.
	updated := store.workflows["wf-y1"]
	assert.Contains(t, updated.SpecYAML, "nodes:", "caller dialect kept verbatim")
	assert.Contains(t, string(updated.SpecJSON), `"prompt":"hi"`, "normalized JSON spec column")
}

// Update-path unhappy legs: multi-doc and malformed-second-doc YAML are
// both rejected on PUT (no silent truncation to the first document).
func TestWorkflowUpdate_YAMLRejections(t *testing.T) {
	store := newMockWorkflowStore()
	target := "ws-1"
	store.workflows["wf-y2"] = &wf.WorkflowRow{
		ID: "wf-y2", OwnerType: "user", OwnerID: "test-user",
		SpecJSON: json.RawMessage(`{"nodes":[],"edges":[]}`), TargetWorkspaceID: &target,
	}
	r := setupWorkflowRouter(t, store, &mockQuotaChecker{values: map[string]int{}})

	w := doWFRequest(t, r, "PUT", "/api/v1/me/workflows/wf-y2", map[string]any{
		"specYaml": "nodes: []\n---\nedges: []\n",
	})
	require.Equal(t, 400, w.Code, "two valid documents rejected")
	assert.Contains(t, w.Body.String(), "single document")

	w = doWFRequest(t, r, "PUT", "/api/v1/me/workflows/wf-y2", map[string]any{
		"specYaml": "nodes: []\n---\n: oops\n",
	})
	require.Equal(t, 400, w.Code, "malformed SECOND document rejected, not swallowed")
	assert.Contains(t, w.Body.String(), "trailing YAML")
}

// #1449 twin: org-scope WORKFLOW routes had the same :id/:workflowId
// shadowing — every org workflow GET/PUT/DELETE/run/runs 404'd.
func TestOrgWorkflowRoutes_ResolveWorkflowID(t *testing.T) {
	store := newMockWorkflowStore()
	quota := &mockQuotaChecker{values: map[string]int{}}
	h := NewOrgWorkflowsHandler(store, quota)
	gin.SetMode(gin.TestMode)
	r := gin.New()
	org := r.Group("/api/v1/orgs/:id/workflows")
	org.GET("/:workflowId", h.OrgGet)
	org.PUT("/:workflowId", h.OrgUpdate)
	org.DELETE("/:workflowId", h.OrgDelete)
	org.POST("/:workflowId/runs", h.OrgRunWorkflow)
	org.GET("/:workflowId/runs", h.OrgListRuns)

	store.workflows["wf-org"] = &wf.WorkflowRow{
		ID: "wf-org", OwnerType: types.WorkflowOwnerOrg, OwnerID: "org-7",
		Name: "org-wf", Slug: "org-wf", Status: "draft",
	}

	w := doWFRequest(t, r, "GET", "/api/v1/orgs/org-7/workflows/wf-org", nil)
	require.Equal(t, 200, w.Code, "body: %s", w.Body.String())
	assert.Contains(t, w.Body.String(), "org-wf")

	newName := "org-wf-2"
	w = doWFRequest(t, r, "PUT", "/api/v1/orgs/org-7/workflows/wf-org", map[string]any{"name": newName})
	require.Equal(t, 200, w.Code, "body: %s", w.Body.String())

	w = doWFRequest(t, r, "GET", "/api/v1/orgs/org-7/workflows/wf-org/runs", nil)
	require.Equal(t, 200, w.Code, "body: %s", w.Body.String())

	w = doWFRequest(t, r, "DELETE", "/api/v1/orgs/org-7/workflows/wf-org", nil)
	require.Equal(t, 200, w.Code, "body: %s", w.Body.String())

	store.workflows["wf-org2"] = &wf.WorkflowRow{
		ID: "wf-org2", OwnerType: types.WorkflowOwnerOrg, OwnerID: "org-7",
		Name: "scoped", Slug: "scoped", Status: "draft",
	}
	w = doWFRequest(t, r, "GET", "/api/v1/orgs/org-OTHER/workflows/wf-org2", nil)
	assert.Equal(t, 404, w.Code, "owner-scoped lookup must still fail closed")
}

// #1449 r1: OrgRunWorkflow — the run route must resolve the WORKFLOW id
// (a 404 here means the :id shadowing is back; a 400 workspace-required
// proves resolution reached the handler).
func TestOrgWorkflowRunRoute_ResolvesWorkflowID(t *testing.T) {
	store := newMockWorkflowStore()
	quota := &mockQuotaChecker{values: map[string]int{}}
	h := NewOrgWorkflowsHandler(store, quota)
	gin.SetMode(gin.TestMode)
	r := gin.New()
	org := r.Group("/api/v1/orgs/:id/workflows")
	org.POST("/:workflowId/runs", h.OrgRunWorkflow)

	store.workflows["wf-org-run"] = &wf.WorkflowRow{
		ID: "wf-org-run", OwnerType: types.WorkflowOwnerOrg, OwnerID: "org-7",
		Name: "org-run", Slug: "org-run", Status: "draft",
		SpecJSON: json.RawMessage(`{"nodes":[],"edges":[]}`),
	}

	// No targetWorkspaceId and none supplied: 400 workspace-required — the
	// handler RUNS with the resolved workflow (404 = the shadowing bug).
	w := doWFRequest(t, r, "POST", "/api/v1/orgs/org-7/workflows/wf-org-run/runs", map[string]any{"input": map[string]any{}})
	require.Equal(t, http.StatusBadRequest, w.Code, "body: %s", w.Body.String())
	assert.Contains(t, w.Body.String(), "workspace_id is required")
}

// TestWorkflowCreate_NonexistentTargetWorkspace_Named400 pins the
// parent-id audit's headline fix (run 35617684178): a nonexistent
// targetWorkspaceId previously reached the FK as an opaque 500 — the
// contract is a named 400. Existence only; cross-owner targets are the
// fire-time loud class (#1440, untouched).
func TestWorkflowCreate_NonexistentTargetWorkspace_Named400(t *testing.T) {
	store := newMockWorkflowStore()
	r := setupWorkflowRouter(t, store, &mockQuotaChecker{values: map[string]int{}})
	// The router helper constructs its own handler; wire the existencer
	// through a fresh route group on the same engine for this test.
	gin.SetMode(gin.TestMode)
	h := NewUserWorkflowsHandler(store, &mockQuotaChecker{values: map[string]int{}})
	h.SetWorkspaceExistencer(&fakeWorkspaceExistencer{exists: map[string]bool{}})
	g := r.Group("/contract")
	g.Use(func(c *gin.Context) { c.Set("userID", "test-user"); c.Next() })
	g.POST("", h.UserCreate)

	w := httptest.NewRequest("POST", "/contract", nil)
	body := `{"name":"ghost-target-ws","specYaml":"{\"nodes\":[{\"id\":\"n\",\"type\":\"script\",\"data\":{\"language\":\"python\",\"handler\":\"def handler(input): return {}\"}}],\"edges\":[]}","targetWorkspaceId":"00000000-0000-4000-8000-000000000099"}`
	w.Body = io.NopCloser(strings.NewReader(body))
	w.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, w)
	require.Equal(t, 400, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "target workspace not found")
	assert.Nil(t, store.lastCreated, "nothing stored on the rejected path")
}

// TestWorkflowCreate_ExistingTargetWorkspace_Passes: the existencer's
// pass-arm must not disturb a valid create.
func TestWorkflowCreate_ExistingTargetWorkspace_Passes(t *testing.T) {
	store := newMockWorkflowStore()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := NewUserWorkflowsHandler(store, &mockQuotaChecker{values: map[string]int{}})
	h.SetWorkspaceExistencer(&fakeWorkspaceExistencer{exists: map[string]bool{
		"00000000-0000-4000-8000-000000000001": true,
	}})
	g := r.Group("/contract")
	g.Use(func(c *gin.Context) { c.Set("userID", "test-user"); c.Next() })
	g.POST("", h.UserCreate)

	body := `{"name":"real-target-ws","specYaml":"{\"nodes\":[{\"id\":\"n\",\"type\":\"script\",\"data\":{\"language\":\"python\",\"handler\":\"def handler(input): return {}\"}}],\"edges\":[]}","targetWorkspaceId":"00000000-0000-4000-8000-000000000001"}`
	w := httptest.NewRequest("POST", "/contract", io.NopCloser(strings.NewReader(body)))
	w.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, w)
	require.Equal(t, 201, rec.Code, rec.Body.String())
}

// TestWorkflowCreate_NilExistencer_SkipsCheck: legacy construction (no
// existencer wired) preserves the pre-audit behavior — the check is a
// contract upgrade, not a hard dependency.
func TestWorkflowCreate_NilExistencer_SkipsCheck(t *testing.T) {
	store := newMockWorkflowStore()
	r := setupWorkflowRouter(t, store, &mockQuotaChecker{values: map[string]int{}})
	gin.SetMode(gin.TestMode)
	h := NewUserWorkflowsHandler(store, &mockQuotaChecker{values: map[string]int{}})
	g := r.Group("/legacy")
	g.Use(func(c *gin.Context) { c.Set("userID", "test-user"); c.Next() })
	g.POST("", h.UserCreate)
	body := `{"name":"legacy","specYaml":"{\"nodes\":[{\"id\":\"n\",\"type\":\"script\",\"data\":{\"language\":\"python\",\"handler\":\"def handler(input): return {}\"}}],\"edges\":[]}","targetWorkspaceId":"00000000-0000-4000-8000-000000000099"}`
	w := httptest.NewRequest("POST", "/legacy", io.NopCloser(strings.NewReader(body)))
	w.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, w)
	require.Equal(t, 201, rec.Code, rec.Body.String())
}

// TestWorkflowUpdate_GhostTargetWorkspace_Named400 pins the audit's
// third instance (review r1): a PATCHED nonexistent targetWorkspaceId
// previously reached the FK as an opaque 500 — the named 400 now.
func TestWorkflowUpdate_GhostTargetWorkspace_Named400(t *testing.T) {
	store := newMockWorkflowStore()
	store.workflows["wf-1"] = &wf.WorkflowRow{ID: "wf-1", OwnerType: "user", OwnerID: "test-user",
		Name: "w1", SpecYAML: "nodes: []", SpecJSON: json.RawMessage(`{"nodes":[],"edges":[]}`)}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := NewUserWorkflowsHandler(store, &mockQuotaChecker{values: map[string]int{}})
	h.SetWorkspaceExistencer(&fakeWorkspaceExistencer{exists: map[string]bool{}})
	g := r.Group("/api/v1/me/workflows")
	g.Use(func(c *gin.Context) { c.Set("userID", "test-user"); c.Next() })
	g.PUT("/:id", h.UserUpdate)

	w := httptest.NewRequest("PUT", "/api/v1/me/workflows/wf-1",
		io.NopCloser(strings.NewReader(`{"targetWorkspaceId":"00000000-0000-4000-8000-000000000099"}`)))
	w.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, w)
	require.Equal(t, 400, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "target workspace not found")
}

// TestWorkflowCreate_ExistencerError_500 pins the create infra arm.
func TestWorkflowCreate_ExistencerError_500(t *testing.T) {
	store := newMockWorkflowStore()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := NewUserWorkflowsHandler(store, &mockQuotaChecker{values: map[string]int{}})
	h.SetWorkspaceExistencer(&fakeWorkspaceExistencer{err: errors.New("db down")})
	g := r.Group("/contract")
	g.Use(func(c *gin.Context) { c.Set("userID", "test-user"); c.Next() })
	g.POST("", h.UserCreate)
	body := `{"name":"infra","specYaml":"{\"nodes\":[{\"id\":\"n\",\"type\":\"script\",\"data\":{\"language\":\"python\",\"handler\":\"def handler(input): return {}\"}}],\"edges\":[]}","targetWorkspaceId":"00000000-0000-4000-8000-000000000001"}`
	w := httptest.NewRequest("POST", "/contract", io.NopCloser(strings.NewReader(body)))
	w.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, w)
	require.Equal(t, 500, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "failed to check target workspace")
}

// TestWorkflowRun_GhostWorkspaceOverride_Named400 pins the audit's
// fourth instance (review r3): a user-supplied workspaceId override on
// run-create reached the FK unvalidated — opaque 500 on a nonexistent
// id; the contract is the named 400.
func TestWorkflowRun_GhostWorkspaceOverride_Named400(t *testing.T) {
	store := newMockWorkflowStore()
	store.workflows["wf-1"] = &wf.WorkflowRow{ID: "wf-1", OwnerType: "user", OwnerID: "test-user",
		Name: "w1", SpecYAML: "nodes: []", SpecJSON: json.RawMessage(`{"nodes":[],"edges":[]}`)}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := NewUserWorkflowsHandler(store, &mockQuotaChecker{values: map[string]int{}})
	h.SetWorkspaceExistencer(&fakeWorkspaceExistencer{exists: map[string]bool{}})
	g := r.Group("/api/v1/me/workflows")
	g.Use(func(c *gin.Context) { c.Set("userID", "test-user"); c.Next() })
	g.POST("/:id/runs", h.UserRunWorkflow)

	w := httptest.NewRequest("POST", "/api/v1/me/workflows/wf-1/runs",
		io.NopCloser(strings.NewReader(`{"input":{},"workspaceId":"00000000-0000-4000-8000-000000000099"}`)))
	w.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, w)
	require.Equal(t, 400, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "target workspace not found")
	assert.Nil(t, store.lastRun, "nothing queued on the rejected path")
}

// TestWorkflowRun_ValidWorkspaceOverride_Passes: the override pass-arm
// reaches the queue.
func TestWorkflowRun_ValidWorkspaceOverride_Passes(t *testing.T) {
	store := newMockWorkflowStore()
	store.workflows["wf-1"] = &wf.WorkflowRow{ID: "wf-1", OwnerType: "user", OwnerID: "test-user",
		Name: "w1", SpecYAML: "nodes: []", SpecJSON: json.RawMessage(`{"nodes":[],"edges":[]}`)}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := NewUserWorkflowsHandler(store, &mockQuotaChecker{values: map[string]int{}})
	h.SetWorkspaceExistencer(&fakeWorkspaceExistencer{exists: map[string]bool{
		"00000000-0000-4000-8000-000000000001": true,
	}})
	g := r.Group("/api/v1/me/workflows")
	g.Use(func(c *gin.Context) { c.Set("userID", "test-user"); c.Next() })
	g.POST("/:id/runs", h.UserRunWorkflow)

	w := httptest.NewRequest("POST", "/api/v1/me/workflows/wf-1/runs",
		io.NopCloser(strings.NewReader(`{"input":{},"workspaceId":"00000000-0000-4000-8000-000000000001"}`)))
	w.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, w)
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
}

// TestWorkflowUpdate_MalformedSpecOutranksGhostTarget pins the r3
// ordering claim: a PATCH carrying both answers the SPEC error (the
// target check sits after all validation).
func TestWorkflowUpdate_MalformedSpecOutranksGhostTarget(t *testing.T) {
	store := newMockWorkflowStore()
	store.workflows["wf-1"] = &wf.WorkflowRow{ID: "wf-1", OwnerType: "user", OwnerID: "test-user",
		Name: "w1", SpecYAML: "nodes: []", SpecJSON: json.RawMessage(`{"nodes":[],"edges":[]}`)}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := NewUserWorkflowsHandler(store, &mockQuotaChecker{values: map[string]int{}})
	h.SetWorkspaceExistencer(&fakeWorkspaceExistencer{exists: map[string]bool{}})
	g := r.Group("/api/v1/me/workflows")
	g.Use(func(c *gin.Context) { c.Set("userID", "test-user"); c.Next() })
	g.PUT("/:id", h.UserUpdate)

	w := httptest.NewRequest("PUT", "/api/v1/me/workflows/wf-1",
		io.NopCloser(strings.NewReader(`{"specYaml":"not: [a: valid, spec","targetWorkspaceId":"00000000-0000-4000-8000-000000000099"}`)))
	w.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, w)
	require.Equal(t, 400, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "spec", "the malformed spec must win over the ghost-target 400")
	assert.NotContains(t, rec.Body.String(), "target workspace not found")
}

// TestWorkflowRun_ExistencerError_500 pins the run-path infra arm (the
// fake's err field's third call site — r4/r5 carried this).
func TestWorkflowRun_ExistencerError_500(t *testing.T) {
	store := newMockWorkflowStore()
	store.workflows["wf-1"] = &wf.WorkflowRow{ID: "wf-1", OwnerType: "user", OwnerID: "test-user",
		Name: "w1", SpecYAML: "nodes: []", SpecJSON: json.RawMessage(`{"nodes":[],"edges":[]}`)}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := NewUserWorkflowsHandler(store, &mockQuotaChecker{values: map[string]int{}})
	h.SetWorkspaceExistencer(&fakeWorkspaceExistencer{err: errors.New("db down")})
	g := r.Group("/api/v1/me/workflows")
	g.Use(func(c *gin.Context) { c.Set("userID", "test-user"); c.Next() })
	g.POST("/:id/runs", h.UserRunWorkflow)

	w := httptest.NewRequest("POST", "/api/v1/me/workflows/wf-1/runs",
		io.NopCloser(strings.NewReader(`{"input":{},"workspaceId":"00000000-0000-4000-8000-000000000001"}`)))
	w.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, w)
	require.Equal(t, 500, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "failed to check target workspace")
}

// TestWorkflowUpdate_ExistencerError_500 pins the update-path infra arm.
func TestWorkflowUpdate_ExistencerError_500(t *testing.T) {
	store := newMockWorkflowStore()
	store.workflows["wf-1"] = &wf.WorkflowRow{ID: "wf-1", OwnerType: "user", OwnerID: "test-user",
		Name: "w1", SpecYAML: "nodes: []", SpecJSON: json.RawMessage(`{"nodes":[],"edges":[]}`)}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := NewUserWorkflowsHandler(store, &mockQuotaChecker{values: map[string]int{}})
	h.SetWorkspaceExistencer(&fakeWorkspaceExistencer{err: errors.New("db down")})
	g := r.Group("/api/v1/me/workflows")
	g.Use(func(c *gin.Context) { c.Set("userID", "test-user"); c.Next() })
	g.PUT("/:id", h.UserUpdate)

	w := httptest.NewRequest("PUT", "/api/v1/me/workflows/wf-1",
		io.NopCloser(strings.NewReader(`{"targetWorkspaceId":"00000000-0000-4000-8000-000000000001"}`)))
	w.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, w)
	require.Equal(t, 500, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "failed to check target workspace")
}
