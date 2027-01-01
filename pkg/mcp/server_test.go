// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
	"github.com/lenaxia/llmsafespaces/pkg/secrets"
)

// MockAPIClient implements APIClient for testing.
type MockAPIClient struct {
	mock.Mock
}

func (m *MockAPIClient) CreateWorkspace(ctx context.Context, req CreateWorkspaceReq) (*WorkspaceResp, error) {
	args := m.Called(ctx, req)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*WorkspaceResp), args.Error(1)
}

func (m *MockAPIClient) ActivateWorkspace(ctx context.Context, workspaceID string) (*ActivateResp, error) {
	args := m.Called(ctx, workspaceID)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*ActivateResp), args.Error(1)
}

func (m *MockAPIClient) SuspendWorkspace(ctx context.Context, workspaceID string) error {
	return m.Called(ctx, workspaceID).Error(0)
}

func (m *MockAPIClient) RefreshWorkspace(ctx context.Context, workspaceID string) (*RefreshWorkspaceResp, error) {
	args := m.Called(ctx, workspaceID)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*RefreshWorkspaceResp), args.Error(1)
}

func (m *MockAPIClient) CreateSession(ctx context.Context, workspaceID string) (*SessionResp, error) {
	args := m.Called(ctx, workspaceID)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*SessionResp), args.Error(1)
}

func (m *MockAPIClient) GetHistory(ctx context.Context, workspaceID, sessionID string) ([]Message, error) {
	args := m.Called(ctx, workspaceID, sessionID)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]Message), args.Error(1)
}

func (m *MockAPIClient) SendMessage(ctx context.Context, workspaceID, sessionID, message string, timeout time.Duration) (string, error) {
	args := m.Called(ctx, workspaceID, sessionID, message, timeout)
	return args.String(0), args.Error(1)
}

func (m *MockAPIClient) UploadFile(ctx context.Context, workspaceID, filename string, content []byte) (*UploadResp, error) {
	args := m.Called(ctx, workspaceID, filename, content)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*UploadResp), args.Error(1)
}

func (m *MockAPIClient) CreateCredential(ctx context.Context, req CreateCredentialReq) (*CredentialResp, error) {
	args := m.Called(ctx, req)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*CredentialResp), args.Error(1)
}

func (m *MockAPIClient) ListCredentials(ctx context.Context) ([]CredentialResp, error) {
	args := m.Called(ctx)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]CredentialResp), args.Error(1)
}

func (m *MockAPIClient) DeleteCredential(ctx context.Context, credentialID string) error {
	return m.Called(ctx, credentialID).Error(0)
}

func (m *MockAPIClient) GetBedrockStatus(ctx context.Context) (*BedrockStatusResp, error) {
	args := m.Called(ctx)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*BedrockStatusResp), args.Error(1)
}

func (m *MockAPIClient) ListHarnesses(ctx context.Context) (*HarnessCatalogResp, error) {
	args := m.Called(ctx)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*HarnessCatalogResp), args.Error(1)
}

func (m *MockAPIClient) SetEnabledHarnesses(ctx context.Context, enabled []string) error {
	return m.Called(ctx, enabled).Error(0)
}

func (m *MockAPIClient) GetBedrockCandidateModels(ctx context.Context, orgID string) (*BedrockCandidateModelsResp, error) {
	args := m.Called(ctx, orgID)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*BedrockCandidateModelsResp), args.Error(1)
}

func (m *MockAPIClient) SetOrgBedrockModels(ctx context.Context, orgID string, modelIDs []string) error {
	return m.Called(ctx, orgID, modelIDs).Error(0)
}

func (m *MockAPIClient) BindCredential(ctx context.Context, workspaceID string, credentialIDs []string) error {
	return m.Called(ctx, workspaceID, credentialIDs).Error(0)
}

func (m *MockAPIClient) ListModels(ctx context.Context, workspaceID string) (json.RawMessage, error) {
	args := m.Called(ctx, workspaceID)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(json.RawMessage), args.Error(1)
}

func (m *MockAPIClient) GetWorkspaceStatus(ctx context.Context, workspaceID string) (json.RawMessage, error) {
	args := m.Called(ctx, workspaceID)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(json.RawMessage), args.Error(1)
}

func (m *MockAPIClient) SetModel(ctx context.Context, workspaceID, model string) error {
	return m.Called(ctx, workspaceID, model).Error(0)
}

func (m *MockAPIClient) QuestionReply(ctx context.Context, workspaceID, requestID string, answers [][]string) error {
	return m.Called(ctx, workspaceID, requestID, answers).Error(0)
}

func (m *MockAPIClient) QuestionReject(ctx context.Context, workspaceID, requestID string) error {
	return m.Called(ctx, workspaceID, requestID).Error(0)
}

func (m *MockAPIClient) PermissionReply(ctx context.Context, workspaceID, requestID, reply, message string) error {
	return m.Called(ctx, workspaceID, requestID, reply, message).Error(0)
}

func (m *MockAPIClient) CancelWorkflowRun(ctx context.Context, runID string) error {
	return m.Called(ctx, runID).Error(0)
}

func (m *MockAPIClient) ListWorkflows(ctx context.Context) (json.RawMessage, error) {
	args := m.Called(ctx)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) GetWorkflow(ctx context.Context, workflowID string) (json.RawMessage, error) {
	args := m.Called(ctx, workflowID)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) CreateWorkflow(ctx context.Context, name, specYAML, status string) (json.RawMessage, error) {
	args := m.Called(ctx, name, specYAML, status)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) UpdateWorkflow(ctx context.Context, workflowID string, name, status, specYAML *string) (json.RawMessage, error) {
	args := m.Called(ctx, workflowID, name, status, specYAML)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) RunWorkflow(ctx context.Context, workflowID string, input json.RawMessage, workspaceID string) (json.RawMessage, error) {
	args := m.Called(ctx, workflowID, input, workspaceID)
	if raw, ok := args.Get(0).(json.RawMessage); ok {
		return raw, args.Error(1)
	}
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) GetWorkflowRunStatus(ctx context.Context, runID string) (json.RawMessage, error) {
	args := m.Called(ctx, runID)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) ListTriggers(ctx context.Context) (json.RawMessage, error) {
	args := m.Called(ctx)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) CreateTrigger(ctx context.Context, name, sourceType, sourceConfig, workspaceID, workflowID, prompt, memoryMode, captureMode, preserveSession, inputFrom, input, script string) (json.RawMessage, error) {
	args := m.Called(ctx, name, sourceType, sourceConfig, workspaceID, workflowID, prompt, memoryMode, captureMode, preserveSession, inputFrom, input, script)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) UpdateTrigger(ctx context.Context, triggerID string, enabled *bool, inputFrom, input, script string) (json.RawMessage, error) {
	args := m.Called(ctx, triggerID, enabled, inputFrom, input, script)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) DeleteTrigger(ctx context.Context, triggerID string) error {
	return m.Called(ctx, triggerID).Error(0)
}

// --- Task Board mock methods (#1700) ---

func (m *MockAPIClient) BoardListProjects(ctx context.Context) (json.RawMessage, error) {
	args := m.Called(ctx)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardGetProject(ctx context.Context, projectID string) (json.RawMessage, error) {
	args := m.Called(ctx, projectID)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardCreateProject(ctx context.Context, body BoardProjectBody) (json.RawMessage, error) {
	args := m.Called(ctx, body)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardUpdateProject(ctx context.Context, projectID string, body BoardProjectBody) (json.RawMessage, error) {
	args := m.Called(ctx, projectID, body)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardArchiveProject(ctx context.Context, projectID, requestID string) (json.RawMessage, error) {
	args := m.Called(ctx, projectID, requestID)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardUnarchiveProject(ctx context.Context, projectID, requestID string) (json.RawMessage, error) {
	args := m.Called(ctx, projectID, requestID)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardListTasks(ctx context.Context, projectID, stage, failed string) (json.RawMessage, error) {
	args := m.Called(ctx, projectID, stage, failed)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardListEpics(ctx context.Context, projectID string) (json.RawMessage, error) {
	args := m.Called(ctx, projectID)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardSearch(ctx context.Context, query BoardSearchQuery) (json.RawMessage, error) {
	args := m.Called(ctx, query)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardHealth(ctx context.Context) (json.RawMessage, error) {
	args := m.Called(ctx)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardCreateEpic(ctx context.Context, projectID string, body BoardEpicBody) (json.RawMessage, error) {
	args := m.Called(ctx, projectID, body)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardGetEpic(ctx context.Context, epicID string) (json.RawMessage, error) {
	args := m.Called(ctx, epicID)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardUpdateEpic(ctx context.Context, epicID string, body BoardEpicBody) (json.RawMessage, error) {
	args := m.Called(ctx, epicID, body)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardEpicActivate(ctx context.Context, epicID string, ackInactiveDeps bool, requestID string) (json.RawMessage, error) {
	args := m.Called(ctx, epicID, ackInactiveDeps, requestID)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardEpicPause(ctx context.Context, epicID, requestID string) (json.RawMessage, error) {
	args := m.Called(ctx, epicID, requestID)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardEpicArchive(ctx context.Context, epicID, requestID string) (json.RawMessage, error) {
	args := m.Called(ctx, epicID, requestID)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardEpicUnarchive(ctx context.Context, epicID, requestID string) (json.RawMessage, error) {
	args := m.Called(ctx, epicID, requestID)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardAdoptProject(ctx context.Context, projectID, destWorkspaceID, requestID string) (json.RawMessage, error) {
	args := m.Called(ctx, projectID, destWorkspaceID, requestID)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardProjectPause(ctx context.Context, projectID, requestID string) (json.RawMessage, error) {
	args := m.Called(ctx, projectID, requestID)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardProjectResume(ctx context.Context, projectID, requestID string) (json.RawMessage, error) {
	args := m.Called(ctx, projectID, requestID)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardPauseStory(ctx context.Context, taskID, requestID string) (json.RawMessage, error) {
	args := m.Called(ctx, taskID, requestID)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardResumeStory(ctx context.Context, taskID, requestID string) (json.RawMessage, error) {
	args := m.Called(ctx, taskID, requestID)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardDeleteEpic(ctx context.Context, epicID string, force bool) (json.RawMessage, error) {
	args := m.Called(ctx, epicID, force)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardDeleteStory(ctx context.Context, taskID string, reconnect bool) (json.RawMessage, error) {
	args := m.Called(ctx, taskID, reconnect)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardImportPlan(ctx context.Context, projectID string, body BoardPlanBody) (json.RawMessage, error) {
	args := m.Called(ctx, projectID, body)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardCreateStory(ctx context.Context, epicID string, body BoardStoryBody) (json.RawMessage, error) {
	args := m.Called(ctx, epicID, body)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardGetStory(ctx context.Context, taskID string) (json.RawMessage, error) {
	args := m.Called(ctx, taskID)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardRecordVerdict(ctx context.Context, taskID string, body BoardVerdictBody) (json.RawMessage, error) {
	args := m.Called(ctx, taskID, body)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardRecordWrapUpVerdict(ctx context.Context, taskID string, body BoardWrapUpVerdictBody) (json.RawMessage, error) {
	args := m.Called(ctx, taskID, body)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardAckEpicWrapUp(ctx context.Context, epicID, requestID string) (json.RawMessage, error) {
	args := m.Called(ctx, epicID, requestID)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardStoryVerdicts(ctx context.Context, taskID string) (json.RawMessage, error) {
	args := m.Called(ctx, taskID)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardStoryEvents(ctx context.Context, taskID string, limit int) (json.RawMessage, error) {
	args := m.Called(ctx, taskID, limit)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardUpdateStory(ctx context.Context, taskID string, body BoardStoryBody) (json.RawMessage, error) {
	args := m.Called(ctx, taskID, body)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardMoveStage(ctx context.Context, taskID, toStage, evidenceURL, requestID string, close ...BoardManualClose) (json.RawMessage, error) {
	if len(close) > 0 {
		args := m.Called(ctx, taskID, toStage, evidenceURL, requestID, close[0])
		return json.RawMessage(args.String(0)), args.Error(1)
	}
	args := m.Called(ctx, taskID, toStage, evidenceURL, requestID)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardStartStory(ctx context.Context, taskID, requestID string) (json.RawMessage, error) {
	args := m.Called(ctx, taskID, requestID)
	return json.RawMessage(args.String(0)), args.Error(1)
}

// #1836: the bulk claim/complete client arms.
func (m *MockAPIClient) BoardStartStories(ctx context.Context, taskIDs []string, requestID string) (json.RawMessage, error) {
	args := m.Called(ctx, taskIDs, requestID)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardMoveStageBulk(ctx context.Context, taskIDs []string, toStage, evidenceURL, requestID string) (json.RawMessage, error) {
	args := m.Called(ctx, taskIDs, toStage, evidenceURL, requestID)
	return json.RawMessage(args.String(0)), args.Error(1)
}

// #1836 sibling: the bulk delete client arm.
func (m *MockAPIClient) BoardDeleteStoriesBulk(ctx context.Context, taskIDs []string, reconnect bool, requestID string) (json.RawMessage, error) {
	args := m.Called(ctx, taskIDs, reconnect, requestID)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardRearmStory(ctx context.Context, taskID, requestID string) (json.RawMessage, error) {
	args := m.Called(ctx, taskID, requestID)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardDeposeStory(ctx context.Context, taskID string, ptr board.SalvagePointer, requestID string) (json.RawMessage, error) {
	args := m.Called(ctx, taskID, ptr, requestID)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardAddDependency(ctx context.Context, taskID, dependsOn, requestID string) (json.RawMessage, error) {
	args := m.Called(ctx, taskID, dependsOn, requestID)
	return json.RawMessage(args.String(0)), args.Error(1)
}

func (m *MockAPIClient) BoardRemoveDependency(ctx context.Context, taskID, dependsOn, requestID string) error {
	return m.Called(ctx, taskID, dependsOn, requestID).Error(0)
}

func newTestHandlers() (*handlers, *MockAPIClient) {
	mockClient := &MockAPIClient{}
	h := &handlers{client: mockClient, timeout: 300 * time.Second}
	return h, mockClient
}

func makeReq(name string, args map[string]any) mcp.CallToolRequest {
	req := mcp.CallToolRequest{}
	req.Params.Name = name
	req.Params.Arguments = args
	return req
}

// ===== workspace_create =====

func TestWorkspaceCreate_HappyPath(t *testing.T) {
	h, mockClient := newTestHandlers()
	ctx := context.Background()

	mockClient.On("CreateWorkspace", ctx, CreateWorkspaceReq{
		Runtime: "python:3.10",
		Name:    "my-project",
	}).Return(&WorkspaceResp{ID: "ws-123", Name: "my-project", Runtime: "python:3.10", Phase: "Active"}, nil)

	result, err := h.workspaceCreate(ctx, makeReq("workspace_create", map[string]any{
		"runtime": "python:3.10",
		"name":    "my-project",
	}))

	require.NoError(t, err)
	assert.False(t, result.IsError)
	assert.Contains(t, result.Content[0].(mcp.TextContent).Text, "ws-123")
	mockClient.AssertExpectations(t)
}

func TestWorkspaceCreate_MissingRuntime(t *testing.T) {
	h, _ := newTestHandlers()

	result, err := h.workspaceCreate(context.Background(), makeReq("workspace_create", map[string]any{}))

	require.NoError(t, err)
	assert.True(t, result.IsError)
	assert.Contains(t, result.Content[0].(mcp.TextContent).Text, "runtime")
}

func TestWorkspaceCreate_APIError(t *testing.T) {
	h, mockClient := newTestHandlers()
	ctx := context.Background()

	mockClient.On("CreateWorkspace", ctx, CreateWorkspaceReq{Runtime: "python:3.10"}).
		Return((*WorkspaceResp)(nil), assert.AnError)

	result, err := h.workspaceCreate(ctx, makeReq("workspace_create", map[string]any{"runtime": "python:3.10"}))

	require.NoError(t, err)
	assert.True(t, result.IsError)
	mockClient.AssertExpectations(t)
}

// ===== workspace_activate =====

func TestWorkspaceActivate_HappyPath(t *testing.T) {
	h, mockClient := newTestHandlers()
	ctx := context.Background()

	mockClient.On("ActivateWorkspace", ctx, "ws-123").
		Return(&ActivateResp{Resumed: "ws-123"}, nil)

	result, err := h.workspaceActivate(ctx, makeReq("workspace_activate", map[string]any{"workspace_id": "ws-123"}))

	require.NoError(t, err)
	assert.False(t, result.IsError)
	assert.Contains(t, result.Content[0].(mcp.TextContent).Text, "ws-123")
	mockClient.AssertExpectations(t)
}

func TestWorkspaceActivate_MissingID(t *testing.T) {
	h, _ := newTestHandlers()

	result, err := h.workspaceActivate(context.Background(), makeReq("workspace_activate", map[string]any{}))

	require.NoError(t, err)
	assert.True(t, result.IsError)
	assert.Contains(t, result.Content[0].(mcp.TextContent).Text, "workspace_id")
}

// ===== workspace_stop =====

func TestWorkspaceStop_HappyPath(t *testing.T) {
	h, mockClient := newTestHandlers()
	ctx := context.Background()

	mockClient.On("SuspendWorkspace", ctx, "ws-123").Return(nil)

	result, err := h.workspaceStop(ctx, makeReq("workspace_stop", map[string]any{"workspace_id": "ws-123"}))

	require.NoError(t, err)
	assert.False(t, result.IsError)
	assert.Contains(t, result.Content[0].(mcp.TextContent).Text, "ws-123")
	mockClient.AssertExpectations(t)
}

func TestWorkspaceStop_MissingID(t *testing.T) {
	h, _ := newTestHandlers()

	result, err := h.workspaceStop(context.Background(), makeReq("workspace_stop", map[string]any{}))

	require.NoError(t, err)
	assert.True(t, result.IsError)
}

// ===== workspace_refresh_compute =====

func TestWorkspaceRefreshCompute_HappyPath(t *testing.T) {
	h, mockClient := newTestHandlers()
	ctx := context.Background()

	mockClient.On("RefreshWorkspace", ctx, "ws-123").
		Return(&RefreshWorkspaceResp{RestartGeneration: 5}, nil)

	result, err := h.workspaceRefreshCompute(ctx, makeReq("workspace_refresh_compute", map[string]any{"workspace_id": "ws-123"}))

	require.NoError(t, err)
	assert.False(t, result.IsError)
	text := result.Content[0].(mcp.TextContent).Text
	assert.Contains(t, text, "ws-123")
	assert.Contains(t, text, "5")
	mockClient.AssertExpectations(t)
}

func TestWorkspaceRefreshCompute_MissingID(t *testing.T) {
	h, _ := newTestHandlers()

	result, err := h.workspaceRefreshCompute(context.Background(), makeReq("workspace_refresh_compute", map[string]any{}))

	require.NoError(t, err)
	assert.True(t, result.IsError)
}

func TestWorkspaceRefreshCompute_APIError(t *testing.T) {
	h, mockClient := newTestHandlers()
	ctx := context.Background()

	mockClient.On("RefreshWorkspace", ctx, "ws-123").
		Return((*RefreshWorkspaceResp)(nil), fmt.Errorf("conflict: workspace terminating"))

	result, err := h.workspaceRefreshCompute(ctx, makeReq("workspace_refresh_compute", map[string]any{"workspace_id": "ws-123"}))

	require.NoError(t, err)
	assert.True(t, result.IsError)
	assert.Contains(t, result.Content[0].(mcp.TextContent).Text, "failed to refresh workspace compute")
	mockClient.AssertExpectations(t)
}

// ===== session_create =====

func TestSessionCreate_HappyPath(t *testing.T) {
	h, mockClient := newTestHandlers()
	ctx := context.Background()

	mockClient.On("CreateSession", ctx, "ws-123").Return(&SessionResp{ID: "sess-456"}, nil)

	result, err := h.sessionCreate(ctx, makeReq("session_create", map[string]any{"workspace_id": "ws-123"}))

	require.NoError(t, err)
	assert.False(t, result.IsError)
	assert.Contains(t, result.Content[0].(mcp.TextContent).Text, "sess-456")
	mockClient.AssertExpectations(t)
}

func TestSessionCreate_MissingWorkspaceID(t *testing.T) {
	h, _ := newTestHandlers()

	result, err := h.sessionCreate(context.Background(), makeReq("session_create", map[string]any{}))

	require.NoError(t, err)
	assert.True(t, result.IsError)
}

// ===== session_message =====

func TestSessionMessage_HappyPath(t *testing.T) {
	h, mockClient := newTestHandlers()
	ctx := context.Background()

	mockClient.On("SendMessage", ctx, "ws-123", "sess-456", "hello", 300*time.Second).
		Return("Hello! How can I help?", nil)

	result, err := h.sessionMessage(ctx, makeReq("session_message", map[string]any{
		"workspace_id": "ws-123",
		"session_id":   "sess-456",
		"message":      "hello",
	}))

	require.NoError(t, err)
	assert.False(t, result.IsError)
	assert.Equal(t, "Hello! How can I help?", result.Content[0].(mcp.TextContent).Text)
	mockClient.AssertExpectations(t)
}

func TestSessionMessage_MissingMessage(t *testing.T) {
	h, _ := newTestHandlers()

	result, err := h.sessionMessage(context.Background(), makeReq("session_message", map[string]any{
		"workspace_id": "ws-123",
		"session_id":   "sess-456",
	}))

	require.NoError(t, err)
	assert.True(t, result.IsError)
	assert.Contains(t, result.Content[0].(mcp.TextContent).Text, "message")
}

func TestSessionMessage_TooLarge(t *testing.T) {
	h, _ := newTestHandlers()

	bigMsg := strings.Repeat("x", maxMessageSize+1)
	result, err := h.sessionMessage(context.Background(), makeReq("session_message", map[string]any{
		"workspace_id": "ws-123",
		"session_id":   "sess-456",
		"message":      bigMsg,
	}))

	require.NoError(t, err)
	assert.True(t, result.IsError)
	assert.Contains(t, result.Content[0].(mcp.TextContent).Text, "too large")
}

func TestSessionMessage_APIError(t *testing.T) {
	h, mockClient := newTestHandlers()
	ctx := context.Background()

	mockClient.On("SendMessage", ctx, "ws-123", "sess-456", "hello", 300*time.Second).
		Return("", assert.AnError)

	result, err := h.sessionMessage(ctx, makeReq("session_message", map[string]any{
		"workspace_id": "ws-123",
		"session_id":   "sess-456",
		"message":      "hello",
	}))

	require.NoError(t, err)
	assert.True(t, result.IsError)
	mockClient.AssertExpectations(t)
}

// ===== session_history =====

func TestSessionHistory_HappyPath(t *testing.T) {
	h, mockClient := newTestHandlers()
	ctx := context.Background()

	mockClient.On("GetHistory", ctx, "ws-123", "sess-456").Return([]Message{
		{
			ID: "msg_1", Type: "user",
			Parts: []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			}{{Type: "text", Text: "hello"}},
		},
		{
			ID: "msg_2", Type: "assistant",
			Parts: []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			}{{Type: "text", Text: "Hi there!"}},
		},
	}, nil)

	result, err := h.sessionHistory(ctx, makeReq("session_history", map[string]any{
		"workspace_id": "ws-123",
		"session_id":   "sess-456",
	}))

	require.NoError(t, err)
	assert.False(t, result.IsError)
	text := result.Content[0].(mcp.TextContent).Text
	assert.Contains(t, text, "hello")
	assert.Contains(t, text, "Hi there!")
	mockClient.AssertExpectations(t)
}

func TestSessionHistory_MissingSessionID(t *testing.T) {
	h, _ := newTestHandlers()

	result, err := h.sessionHistory(context.Background(), makeReq("session_history", map[string]any{
		"workspace_id": "ws-123",
	}))

	require.NoError(t, err)
	assert.True(t, result.IsError)
}

// ===== credential_create =====

func TestCredentialCreate_HappyPath(t *testing.T) {
	h, mockClient := newTestHandlers()
	ctx := context.Background()

	mockClient.On("CreateCredential", ctx, CreateCredentialReq{
		Name:   "My Anthropic",
		Kind:   "anthropic",
		Slug:   "my-anthropic",
		APIKey: "sk-test",
	}).Return(&CredentialResp{ID: "cred-9", Name: "My Anthropic", Type: "llm-provider"}, nil)

	result, err := h.credentialCreate(ctx, makeReq("credential_create", map[string]any{
		"kind":    "anthropic",
		"slug":    "my-anthropic",
		"api_key": "sk-test",
		"name":    "My Anthropic",
	}))

	require.NoError(t, err)
	assert.False(t, result.IsError)
	assert.Contains(t, result.Content[0].(mcp.TextContent).Text, "cred-9")
	mockClient.AssertExpectations(t)
}

func TestCredentialCreate_PassesOptionalFields(t *testing.T) {
	h, mockClient := newTestHandlers()
	ctx := context.Background()

	mockClient.On("CreateCredential", ctx, CreateCredentialReq{
		Name:        "",
		Kind:        "openai_compatible",
		Slug:        "litellm-prod",
		APIKey:      "sk-test",
		BaseURL:     "https://litellm.example.test/v1",
		Default:     "openai/gpt-oss",
		WorkspaceID: "ws-123",
	}).Return(&CredentialResp{ID: "cred-9", Type: "llm-provider"}, nil)

	_, err := h.credentialCreate(ctx, makeReq("credential_create", map[string]any{
		"kind":          "openai_compatible",
		"slug":          "litellm-prod",
		"api_key":       "sk-test",
		"base_url":      "https://litellm.example.test/v1",
		"default_model": "openai/gpt-oss",
		"workspace_id":  "ws-123",
	}))

	require.NoError(t, err)
	mockClient.AssertExpectations(t)
}

func TestCredentialCreate_MissingKind(t *testing.T) {
	h, _ := newTestHandlers()

	result, err := h.credentialCreate(context.Background(), makeReq("credential_create", map[string]any{
		"slug":    "my-anthropic",
		"api_key": "sk-test",
	}))

	require.NoError(t, err)
	assert.True(t, result.IsError)
	assert.Contains(t, result.Content[0].(mcp.TextContent).Text, "kind")
}

func TestCredentialCreate_MissingSlug(t *testing.T) {
	h, _ := newTestHandlers()

	result, err := h.credentialCreate(context.Background(), makeReq("credential_create", map[string]any{
		"kind":    "anthropic",
		"api_key": "sk-test",
	}))

	require.NoError(t, err)
	assert.True(t, result.IsError)
	assert.Contains(t, result.Content[0].(mcp.TextContent).Text, "slug")
}

func TestCredentialCreate_MissingAPIKey(t *testing.T) {
	h, _ := newTestHandlers()

	result, err := h.credentialCreate(context.Background(), makeReq("credential_create", map[string]any{
		"kind": "anthropic",
		"slug": "my-anthropic",
	}))

	require.NoError(t, err)
	assert.True(t, result.IsError)
	assert.Contains(t, result.Content[0].(mcp.TextContent).Text, "api_key")
}

func TestCredentialCreate_APIError(t *testing.T) {
	h, mockClient := newTestHandlers()
	ctx := context.Background()

	mockClient.On("CreateCredential", ctx, CreateCredentialReq{
		Kind: "anthropic", Slug: "my-anthropic", APIKey: "sk-test",
	}).Return((*CredentialResp)(nil), fmt.Errorf("400 invalid metadata: kind is required"))

	result, err := h.credentialCreate(ctx, makeReq("credential_create", map[string]any{
		"kind": "anthropic", "slug": "my-anthropic", "api_key": "sk-test",
	}))

	require.NoError(t, err)
	assert.True(t, result.IsError)
	assert.Contains(t, result.Content[0].(mcp.TextContent).Text, "failed to create credential")
	mockClient.AssertExpectations(t)
}

// TestValidCredentialKinds_MatchesSecretsValidKinds pins the local
// validCredentialKinds slice (used by the credential_create tool schema) to
// the canonical pkg/secrets.ValidKinds. The MCP server binary deliberately
// does not import pkg/secrets, so the enum is mirrored locally; this
// test-only import is the drift gate that keeps the two in lockstep.
func TestValidCredentialKinds_MatchesSecretsValidKinds(t *testing.T) {
	assert.Equal(t, secrets.ValidKinds, validCredentialKinds,
		"validCredentialKinds must mirror secrets.ValidKinds exactly; update both together")
}

// ===== NewServer integration =====

func TestNewServer_RegistersAllTools(t *testing.T) {
	mockClient := &MockAPIClient{}
	srv := NewServer(mockClient, 300*time.Second)
	require.NotNil(t, srv)
}

// ===== run_resolve (US-65.7) =====

func TestRunResolve_QuestionReply(t *testing.T) {
	h, mockClient := newTestHandlers()
	ctx := context.Background()

	mockClient.On("QuestionReply", ctx, "ws-123", "que_abc", [][]string{{"yes"}}).Return(nil)

	result, err := h.runResolve(ctx, makeReq("run_resolve", map[string]any{
		"workspace_id": "ws-123",
		"request_id":   "que_abc",
		"reply":        `[["yes"]]`,
	}))

	require.NoError(t, err)
	assert.False(t, result.IsError)
	assert.Contains(t, result.Content[0].(mcp.TextContent).Text, "answered")
	mockClient.AssertExpectations(t)
}

func TestRunResolve_QuestionReject(t *testing.T) {
	h, mockClient := newTestHandlers()
	ctx := context.Background()

	mockClient.On("QuestionReject", ctx, "ws-123", "que_abc").Return(nil)

	result, err := h.runResolve(ctx, makeReq("run_resolve", map[string]any{
		"workspace_id": "ws-123",
		"request_id":   "que_abc",
		"reply":        "reject",
	}))

	require.NoError(t, err)
	assert.False(t, result.IsError)
	assert.Contains(t, result.Content[0].(mcp.TextContent).Text, "rejected")
	mockClient.AssertExpectations(t)
}

func TestRunResolve_PermissionAllow(t *testing.T) {
	h, mockClient := newTestHandlers()
	ctx := context.Background()

	mockClient.On("PermissionReply", ctx, "ws-123", "per_abc", "always", "").Return(nil)

	result, err := h.runResolve(ctx, makeReq("run_resolve", map[string]any{
		"workspace_id": "ws-123",
		"request_id":   "per_abc",
		"reply":        "always",
	}))

	require.NoError(t, err)
	assert.False(t, result.IsError)
	assert.Contains(t, result.Content[0].(mcp.TextContent).Text, "always")
	mockClient.AssertExpectations(t)
}

func TestRunResolve_PermissionReject(t *testing.T) {
	h, mockClient := newTestHandlers()
	ctx := context.Background()

	mockClient.On("PermissionReply", ctx, "ws-123", "per_abc", "reject", "").Return(nil)

	result, err := h.runResolve(ctx, makeReq("run_resolve", map[string]any{
		"workspace_id": "ws-123",
		"request_id":   "per_abc",
		"reply":        "reject",
	}))

	require.NoError(t, err)
	assert.False(t, result.IsError)
	assert.Contains(t, result.Content[0].(mcp.TextContent).Text, "reject")
	mockClient.AssertExpectations(t)
}

func TestRunResolve_UnprefixedConformingIDDispatches(t *testing.T) {
	// 4a-2 r3 (#1302): a conforming id with no known prefix is
	// agent-agnostic — dispatch by reply shape, never rejected for the
	// prefix alone. (The pre-contract behavior — reject "unknown_abc" —
	// contradicted the generic contract the REST handlers enforce.)
	h, mockClient := newTestHandlers()
	mockClient.On("QuestionReply", mock.Anything, "ws-123", "unknown_abc", [][]string{{"yes"}}).Return(nil).Once()

	result, err := h.runResolve(context.Background(), makeReq("run_resolve", map[string]any{
		"workspace_id": "ws-123",
		"request_id":   "unknown_abc",
		"reply":        `[["yes"]]`,
	}))

	require.NoError(t, err)
	assert.False(t, result.IsError, "a conforming id dispatches: %v", result.Content[0])
	mockClient.AssertExpectations(t)
}

func TestRunResolve_UnprefixedPermissionVocabulary(t *testing.T) {
	h, mockClient := newTestHandlers()
	mockClient.On("PermissionReply", mock.Anything, "ws-123", "req.plain-1", "once", "").Return(nil).Once()

	result, err := h.runResolve(context.Background(), makeReq("run_resolve", map[string]any{
		"workspace_id": "ws-123",
		"request_id":   "req.plain-1",
		"reply":        "once",
	}))

	require.NoError(t, err)
	assert.False(t, result.IsError)
	mockClient.AssertExpectations(t)
}

func TestRunResolve_NonConformingIDRejected(t *testing.T) {
	h, _ := newTestHandlers()

	result, err := h.runResolve(context.Background(), makeReq("run_resolve", map[string]any{
		"workspace_id": "ws-123",
		"request_id":   "bad$id",
		"reply":        `[["yes"]]`,
	}))

	require.NoError(t, err)
	assert.True(t, result.IsError)
	assert.Contains(t, result.Content[0].(mcp.TextContent).Text, "generic contract")
}

func TestRunResolve_UnprefixedUnrecognizableReplyErrors(t *testing.T) {
	h, _ := newTestHandlers()

	result, err := h.runResolve(context.Background(), makeReq("run_resolve", map[string]any{
		"workspace_id": "ws-123",
		"request_id":   "unknown_abc",
		"reply":        "whatever",
	}))

	require.NoError(t, err)
	assert.True(t, result.IsError)
	assert.Contains(t, result.Content[0].(mcp.TextContent).Text, "reply must be")
}

func TestRunResolve_MissingArgs(t *testing.T) {
	h, _ := newTestHandlers()

	result, err := h.runResolve(context.Background(), makeReq("run_resolve", map[string]any{
		"workspace_id": "ws-123",
	}))

	require.NoError(t, err)
	assert.True(t, result.IsError)
}

func TestRunResolve_QuestionInvalidJSON(t *testing.T) {
	h, _ := newTestHandlers()

	result, err := h.runResolve(context.Background(), makeReq("run_resolve", map[string]any{
		"workspace_id": "ws-123",
		"request_id":   "que_abc",
		"reply":        "not-json",
	}))

	require.NoError(t, err)
	assert.True(t, result.IsError)
	assert.Contains(t, result.Content[0].(mcp.TextContent).Text, "JSON array")
}

func TestRunResolve_QuestionReplyError(t *testing.T) {
	h, mockClient := newTestHandlers()
	ctx := context.Background()

	mockClient.On("QuestionReply", ctx, "ws-123", "que_abc", [][]string{{"yes"}}).
		Return(fmt.Errorf("agent pod unreachable"))

	result, err := h.runResolve(ctx, makeReq("run_resolve", map[string]any{
		"workspace_id": "ws-123",
		"request_id":   "que_abc",
		"reply":        `[["yes"]]`,
	}))

	require.NoError(t, err)
	assert.True(t, result.IsError)
	assert.Contains(t, result.Content[0].(mcp.TextContent).Text, "failed to reply to question")
	mockClient.AssertExpectations(t)
}

func TestRunResolve_QuestionRejectError(t *testing.T) {
	h, mockClient := newTestHandlers()
	ctx := context.Background()

	mockClient.On("QuestionReject", ctx, "ws-123", "que_abc").
		Return(fmt.Errorf("network error"))

	result, err := h.runResolve(ctx, makeReq("run_resolve", map[string]any{
		"workspace_id": "ws-123",
		"request_id":   "que_abc",
		"reply":        "reject",
	}))

	require.NoError(t, err)
	assert.True(t, result.IsError)
	assert.Contains(t, result.Content[0].(mcp.TextContent).Text, "failed to reject question")
	mockClient.AssertExpectations(t)
}

func TestRunResolve_PermissionReplyError(t *testing.T) {
	h, mockClient := newTestHandlers()
	ctx := context.Background()

	mockClient.On("PermissionReply", ctx, "ws-123", "per_abc", "once", "").
		Return(fmt.Errorf("timeout"))

	result, err := h.runResolve(ctx, makeReq("run_resolve", map[string]any{
		"workspace_id": "ws-123",
		"request_id":   "per_abc",
		"reply":        "once",
	}))

	require.NoError(t, err)
	assert.True(t, result.IsError)
	assert.Contains(t, result.Content[0].(mcp.TextContent).Text, "failed to reply to permission")
	mockClient.AssertExpectations(t)
}

func TestRunResolve_PermissionInvalidReply(t *testing.T) {
	h, _ := newTestHandlers()

	result, err := h.runResolve(context.Background(), makeReq("run_resolve", map[string]any{
		"workspace_id": "ws-123",
		"request_id":   "per_abc",
		"reply":        "maybe",
	}))

	require.NoError(t, err)
	assert.True(t, result.IsError)
	assert.Contains(t, result.Content[0].(mcp.TextContent).Text, "'once', 'always', or 'reject'")
}

// 4a-2 r5: reply="null"/"[]" must NOT dispatch as question answers —
// on ANY branch (the que_ fast-path and the unprefixed default).
func TestRunResolve_NullAndEmptyArrayRepliesRejected(t *testing.T) {
	h, _ := newTestHandlers()
	for _, tc := range []struct{ id, reply string }{
		{"que_1", "null"},
		{"que_1", "[]"},
		{"req_plain", "null"},
		{"req_plain", "[]"},
	} {
		result, err := h.runResolve(context.Background(), makeReq("run_resolve", map[string]any{
			"workspace_id": "ws-123",
			"request_id":   tc.id,
			"reply":        tc.reply,
		}))
		require.NoError(t, err)
		assert.True(t, result.IsError, "id=%q reply=%q must error, not dispatch", tc.id, tc.reply)
		assert.Contains(t, result.Content[0].(mcp.TextContent).Text, "non-empty JSON array")
	}
}

// ===== workflow_run (#1421 r5): the tool handler's input contract =====

func TestWorkflowRunTool_ObjectInputPassesRaw(t *testing.T) {
	h, mockClient := newTestHandlers()
	ctx := context.Background()

	var captured json.RawMessage
	mockClient.On("RunWorkflow", ctx, "wf_1", mock.Anything, "ws-1").
		Run(func(args mock.Arguments) {
			captured = args.Get(2).(json.RawMessage)
		}).
		Return(json.RawMessage(`{"id":"run_1"}`), nil)

	result, err := h.workflowRun(ctx, makeReq("workflow_run", map[string]any{
		"workflow_id":  "wf_1",
		"input":        map[string]any{"topic": "e2e", "n": 2.0},
		"workspace_id": "ws-1",
	}))
	require.NoError(t, err)
	require.False(t, result.IsError, toolText(result))
	assert.JSONEq(t, `{"topic":"e2e","n":2}`, string(captured), "input reaches the client as a RAW JSON object")
}

func TestWorkflowRunTool_NonObjectInputIsLoud(t *testing.T) {
	h, _ := newTestHandlers()

	for _, bad := range []any{"{\"topic\":\"x\"}", []any{1}, 42.0} {
		result, err := h.workflowRun(context.Background(), makeReq("workflow_run", map[string]any{
			"workflow_id": "wf_1",
			"input":       bad,
		}))
		require.NoError(t, err)
		require.True(t, result.IsError, "present-but-non-object input must be a loud tool error, got %v", bad)
		assert.Contains(t, toolText(result), "must be an object")
	}
}

func TestWorkflowRunTool_AbsentInputDefaultsEmptyObject(t *testing.T) {
	h, mockClient := newTestHandlers()
	ctx := context.Background()

	var captured json.RawMessage
	mockClient.On("RunWorkflow", ctx, "wf_1", mock.Anything, "").
		Run(func(args mock.Arguments) { captured = args.Get(2).(json.RawMessage) }).
		Return(json.RawMessage(`{"id":"run_2"}`), nil)

	result, err := h.workflowRun(ctx, makeReq("workflow_run", map[string]any{
		"workflow_id": "wf_1",
	}))
	require.NoError(t, err)
	require.False(t, result.IsError, toolText(result))
	assert.JSONEq(t, `{}`, string(captured), "absent input defaults to {} (matches #1413 run semantics)")
}

func toolText(r *mcp.CallToolResult) string {
	if r == nil || len(r.Content) == 0 {
		return ""
	}
	if tc, ok := r.Content[0].(mcp.TextContent); ok {
		return tc.Text
	}
	return ""
}

// #1428: the tool contracts teach both spec dialects.
func TestWorkflowToolSpecDescriptions_TeachDialects(t *testing.T) {
	b, err := json.Marshal(workflowCreateTool.InputSchema)
	require.NoError(t, err)
	assert.Contains(t, string(b), "or YAML text", "create spec_yaml teaches YAML")
	b, err = json.Marshal(workflowUpdateTool.InputSchema)
	require.NoError(t, err)
	assert.Contains(t, string(b), "or YAML text", "update spec_yaml teaches YAML")
}

// Ledger item 7d: the create tool's spec_yaml description must tell the
// truth about storage — YAML is validated and stored VERBATIM, never
// converted to canonical JSON. The pre-sweep description claimed a
// conversion that does not happen (the 2026-12-12 exercise stored YAML
// and re-read it verbatim).
func TestWorkflowCreateTool_Ledger7d_YAMLStorageIsVerbatim(t *testing.T) {
	b, err := json.Marshal(workflowCreateTool.InputSchema)
	require.NoError(t, err)
	schema := string(b)
	assert.Contains(t, schema, "stored VERBATIM", "the description must state verbatim storage")
	assert.NotContains(t, schema, "converted server-side", "the description must not claim a server-side conversion")
	assert.NotContains(t, schema, "canonical", "the description must not claim canonical-JSON normalization")
}

// --- 0059: trigger input mapping args (flat-arg passthrough) -----------------

func TestTriggerTools_InputMappingArgsPassThrough(t *testing.T) {
	h, client := newTestHandlers()

	client.On("CreateTrigger", mock.Anything, "mapped-trig", "cron", `{"expr":"0 2 * * *"}`,
		"", "wf-1", "", "", "", "", "mapped", `{"topic":"nightly"}`, "").
		Return(`{"id":"t1","inputFrom":"mapped"}`, nil)
	res, err := h.triggerCreate(context.Background(), makeReq("trigger_create", map[string]any{
		"name": "mapped-trig", "source_type": "cron", "source_config": `{"expr":"0 2 * * *"}`,
		"workflow_id": "wf-1", "input_from": "mapped", "input": `{"topic":"nightly"}`,
	}))
	require.NoError(t, err)
	require.False(t, res.IsError, "input_from/input must pass through verbatim")
	client.AssertExpectations(t)

	// Update: empty strings = keys omitted (keep existing); "null" passes
	// through so the API's key-presence discrimination can clear the doc.
	enabled := true
	client.On("UpdateTrigger", mock.Anything, "t1", &enabled, "", "null", "").
		Return(`{"id":"t1"}`, nil)
	res, err = h.triggerUpdate(context.Background(), makeReq("trigger_update", map[string]any{
		"trigger_id": "t1", "enabled": true, "input": "null",
	}))
	require.NoError(t, err)
	require.False(t, res.IsError)
	client.AssertExpectations(t)

	// Garbage input documents die at the tool boundary, not at the API.
	res, err = h.triggerCreate(context.Background(), makeReq("trigger_create", map[string]any{
		"name": "bad", "source_type": "cron", "source_config": `{}`, "input": `{nope`,
	}))
	require.NoError(t, err)
	require.True(t, res.IsError, "invalid JSON input must be rejected by the tool")

	// #1812: the inline gate script passes through verbatim, and garbage
	// script JSON dies at the tool boundary.
	client.On("CreateTrigger", mock.Anything, "gated", "cron", `{"expr":"0 2 * * *"}`,
		"ws-1", "", "Report {{count}} items", "", "", "", "", "",
		`{"language":"python","handler":"def handler(input):\n    return {'proceed': True, 'vars': {}}\n"}`).
		Return(`{"id":"t2"}`, nil)
	res, err = h.triggerCreate(context.Background(), makeReq("trigger_create", map[string]any{
		"name": "gated", "source_type": "cron", "source_config": `{"expr":"0 2 * * *"}`,
		"workspace_id": "ws-1", "prompt": "Report {{count}} items",
		"script": `{"language":"python","handler":"def handler(input):\n    return {'proceed': True, 'vars': {}}\n"}`,
	}))
	require.NoError(t, err)
	require.False(t, res.IsError, "script must pass through verbatim")
	client.AssertExpectations(t)
	res, err = h.triggerCreate(context.Background(), makeReq("trigger_create", map[string]any{
		"name": "bad-script", "source_type": "cron", "source_config": `{}`, "script": `{nope`,
	}))
	require.NoError(t, err)
	require.True(t, res.IsError, "invalid JSON script must be rejected by the tool")

	// The tool schemas advertise the new args, and the tool descriptions
	// carry the wiring-guard guidance (D7) + the #1812 gate semantics —
	// discoverable from the description alone.
	b, err := json.Marshal(triggerCreateTool.InputSchema)
	require.NoError(t, err)
	assert.Contains(t, string(b), "input_from")
	assert.Contains(t, string(b), "script")
	assert.Contains(t, string(b), "envelope (default)")
	assert.Contains(t, triggerCreateTool.Description, "envelope-mode trigger")
	assert.Contains(t, triggerCreateTool.Description, "proceed=false exits the fire with NO LLM call")
	assert.Contains(t, triggerCreateTool.Description, "{{key}}")
	assert.Contains(t, triggerCreateTool.Description, "fail")
	assert.Contains(t, triggerCreateTool.Description, "must catch its own exceptions")
	assert.Contains(t, triggerCreateTool.Description, "fail-open")
	// 2026-10-29 owner ruling — the worked patterns (external polling,
	// conditional requests, state dedup, failure postures, self-contained
	// prompts) moved into the pod-side doc; this pointer REPLACED the
	// trivial n>=3 example, net-smaller. Drift-pinned so the pointer
	// cannot regress silently (#1415 class).
	assert.Contains(t, triggerCreateTool.Description, "/sandbox-runtime/docs/gate-script-patterns.md")
	assert.NotContains(t, triggerCreateTool.Description, "n >= 3")
	// 2026-10-30 owner ruling — the worked DAG patterns live at the
	// pod-side doc directory materialized by the agentd image; the
	// workflow_create description points at it (drift-pinned, the
	// #1415/0059 class).
	assert.Contains(t, workflowCreateTool.Description, "/sandbox-runtime/docs/workflow-patterns/", "the worked-DAG-patterns doc pointer must stay")
	assert.Contains(t, workflowCreateTool.Description, "grep '^Description:'", "the catalog is grepped, never hand-maintained")
	b, err = json.Marshal(triggerUpdateTool.InputSchema)
	require.NoError(t, err)
	assert.Contains(t, string(b), "input_from")
	assert.Contains(t, string(b), "script")
	assert.Contains(t, triggerUpdateTool.Description, "patchable")
	assert.Contains(t, triggerUpdateTool.Description, "gate script")
	// tsk-fragrant-elephant-puzzles: trigger_list's description documents
	// the workflowDeleted field — the dangling-workflow signal an agent
	// must be able to discover from the tool text alone (the catalog
	// drift-pins will require it; grep the mcp tool text). A bare
	// "List triggers owned by..." cannot carry the contract.
	assert.Contains(t, triggerListTool.Description, "workflowDeleted", "the dangling-workflow signal is named")
	assert.Contains(t, triggerListTool.Description, "target workflow was deleted", "the cause is stated")
	// Review round 1 (finding fire-410-cron-claim, docs-truth): the flag
	// covers orphans of ALL source types, and only the WEBHOOK receiver
	// answers 410 — a cron/schedule-source orphan mints a failed
	// trigger_has_no_target fire row (engine.go #1440/#1473). The tool
	// text must keep the per-source failure vocabulary, never the
	// flattened "every fire fails with 410".
	assert.Contains(t, triggerListTool.Description, "every fire fails", "the delivery-time failure the flag predicts is stated")
	assert.Contains(t, triggerListTool.Description, "410 Gone", "the webhook-receiver failure is stated")
	assert.Contains(t, triggerListTool.Description, "trigger_has_no_target", "the cron/schedule fire-row failure is stated")
	assert.NotContains(t, triggerListTool.Description, "fails with 410", "410 is the webhook arm only — the cron arm fails as a fire row, not an HTTP status")
	assert.Contains(t, triggerListTool.Description, "delete or retarget", "the remediation is stated")
	assert.Contains(t, triggerListTool.Description, "ambiguous", "the union-arm class the flag deliberately does NOT cover is stated")
}
