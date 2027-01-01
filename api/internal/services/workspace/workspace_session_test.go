// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	apierrors "github.com/lenaxia/llmsafespaces/api/internal/errors"
	apiinterfaces "github.com/lenaxia/llmsafespaces/api/internal/interfaces"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// mockSessionIndex implements interfaces.SessionIndexService for testing.
type mockSessionIndex struct {
	mock.Mock
}

func (m *mockSessionIndex) CountTopLevelSessions(_ context.Context, _ string) (int, error) {
	return 0, nil
}

func (m *mockSessionIndex) RecordMessage(workspaceID, sessionID, title string, at time.Time) {
	m.Called(workspaceID, sessionID, title, at)
}
func (m *mockSessionIndex) ListByWorkspace(ctx context.Context, workspaceID string) ([]types.SessionListItem, error) {
	args := m.Called(ctx, workspaceID)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]types.SessionListItem), args.Error(1)
}
func (m *mockSessionIndex) DeleteByWorkspace(ctx context.Context, workspaceID string) error {
	return m.Called(ctx, workspaceID).Error(0)
}
func (m *mockSessionIndex) DeleteSession(ctx context.Context, workspaceID, sessionID string) error {
	return m.Called(ctx, workspaceID, sessionID).Error(0)
}
func (m *mockSessionIndex) TombstoneSession(ctx context.Context, workspaceID, sessionID string) error {
	return m.Called(ctx, workspaceID, sessionID).Error(0)
}
func (m *mockSessionIndex) CleanTombstoned(ctx context.Context, workspaceID string) (int64, error) {
	args := m.Called(ctx, workspaceID)
	n, _ := args.Get(0).(int64)
	return n, args.Error(1)
}
func (m *mockSessionIndex) UpsertTitle(ctx context.Context, workspaceID, sessionID, title string) error {
	return m.Called(ctx, workspaceID, sessionID, title).Error(0)
}
func (m *mockSessionIndex) UpsertParent(ctx context.Context, workspaceID, sessionID, parentID string) error {
	return m.Called(ctx, workspaceID, sessionID, parentID).Error(0)
}
func (m *mockSessionIndex) RebuildMessageCount(ctx context.Context, workspaceID, sessionID string, count int) error {
	return nil
}

func (m *mockSessionIndex) UpdateLastSeen(ctx context.Context, workspaceID, sessionID string) error {
	return m.Called(ctx, workspaceID, sessionID).Error(0)
}
func (m *mockSessionIndex) SetArchived(ctx context.Context, workspaceID, sessionID string, archived bool) error {
	return m.Called(ctx, workspaceID, sessionID, archived).Error(0)
}
func (m *mockSessionIndex) IsArchived(ctx context.Context, workspaceID, sessionID string) (bool, error) {
	args := m.Called(ctx, workspaceID, sessionID)
	return args.Bool(0), args.Error(1)
}
func (m *mockSessionIndex) UpsertContextUsed(ctx context.Context, workspaceID, sessionID string, contextUsed int64) error {
	return m.Called(ctx, workspaceID, sessionID, contextUsed).Error(0)
}
func (m *mockSessionIndex) Start() error { return nil }
func (m *mockSessionIndex) Stop() error  { return nil }

var _ apiinterfaces.SessionIndexService = (*mockSessionIndex)(nil)

// Full session ids are retired from every output (owner decision
// 2026-12-31): an unminted row (wire ID still the harness id) is
// observed through the registry — it rides with the phrase Observe
// returns, or is dropped — and a raw parent link is replaced by the
// parent's phrase or cleared. No raw harness id reaches the listing.
func TestListWorkspaceSessions_PhraseOnly(t *testing.T) {
	f := newFixture(t)
	si := &mockSessionIndex{}
	f.svc.SetSessionIndex(si)
	f.db.On("GetWorkspace", mock.Anything, "ws-1").Return(&types.WorkspaceMetadata{
		ID: "ws-1", UserID: "user-1",
	}, nil)
	ctxUsed := int64(1)
	rows := []types.SessionListItem{
		{ID: "amber-falcon-glides", InternalID: "ses_minted", ShortID: "amber-falcon-glides", ContextUsed: &ctxUsed},
		{ID: "ses_lateminted", InternalID: "ses_lateminted", ContextUsed: &ctxUsed,
			ParentID: "amber-falcon-glides", InternalParentID: "ses_minted"},
		{ID: "ses_unknown", InternalID: "ses_unknown", ContextUsed: &ctxUsed},
		{ID: "brave-osprey-lands", InternalID: "ses_child", ShortID: "brave-osprey-lands", ContextUsed: &ctxUsed,
			ParentID: "ses_lateminted", InternalParentID: "ses_lateminted"},
		{ID: "calm-river-sings", InternalID: "ses_orphan", ShortID: "calm-river-sings", ContextUsed: &ctxUsed,
			ParentID: "ses_unknown", InternalParentID: "ses_unknown"},
	}
	si.On("ListByWorkspace", mock.Anything, "ws-1").Return(rows, nil)
	si.On("Observe", mock.Anything, "ws-1", "ses_lateminted").Return("quiet-harbor-drifts")
	si.On("Observe", mock.Anything, "ws-1", "ses_unknown").Return("")

	got, err := f.svc.ListWorkspaceSessions(context.Background(), "user-1", "ws-1")
	require.NoError(t, err)
	ids := make([]string, 0, len(got))
	for _, row := range got {
		ids = append(ids, row.ID)
	}
	assert.Equal(t, []string{"amber-falcon-glides", "quiet-harbor-drifts", "brave-osprey-lands", "calm-river-sings"}, ids,
		"the observed row rides with its phrase; the unknown one is dropped")
	assert.Equal(t, "quiet-harbor-drifts", got[2].ParentID, "a raw parent link renders as the parent's phrase")
	assert.Empty(t, got[3].ParentID, "a parent with no phrase is cleared, never raw")
	wire, _ := json.Marshal(got)
	assert.NotContains(t, string(wire), "ses_", "no harness id reaches the wire")
}

func TestListWorkspaceSessions_DelegatesToSessionIndex(t *testing.T) {
	f := newFixture(t)
	si := &mockSessionIndex{}
	f.svc.SetSessionIndex(si)

	f.db.On("GetWorkspace", mock.Anything, "ws-1").Return(&types.WorkspaceMetadata{
		ID: "ws-1", UserID: "user-1",
	}, nil)

	expected := []types.SessionListItem{
		{ID: "s1", Title: "Chat", MessageCount: 5, Status: "idle"},
	}
	si.On("ListByWorkspace", mock.Anything, "ws-1").Return(expected, nil)

	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(&v1.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: "ws-1", Namespace: "default"},
		Status:     v1.WorkspaceStatus{Phase: v1.WorkspacePhaseActive},
	}, nil)

	result, err := f.svc.ListWorkspaceSessions(context.Background(), "user-1", "ws-1")
	assert.NoError(t, err)
	assert.Equal(t, expected, result)
	si.AssertCalled(t, "ListByWorkspace", mock.Anything, "ws-1")
}

func TestListWorkspaceSessions_NilSessionIndex_ReturnsEmpty(t *testing.T) {
	f := newFixture(t)
	// Don't set session index

	f.db.On("GetWorkspace", mock.Anything, "ws-1").Return(&types.WorkspaceMetadata{
		ID: "ws-1", UserID: "user-1",
	}, nil)

	result, err := f.svc.ListWorkspaceSessions(context.Background(), "user-1", "ws-1")
	assert.NoError(t, err)
	assert.Empty(t, result)
}

func TestListWorkspaceSessions_WrongOwner_Forbidden(t *testing.T) {
	f := newFixture(t)

	f.db.On("GetWorkspace", mock.Anything, "ws-1").Return(&types.WorkspaceMetadata{
		ID: "ws-1", UserID: "other-user",
	}, nil)

	_, err := f.svc.ListWorkspaceSessions(context.Background(), "user-1", "ws-1")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "does not have access to workspace")
}

func TestRenameSession_DelegatesToSessionIndex(t *testing.T) {
	f := newFixture(t)
	si := &mockSessionIndex{}
	f.svc.SetSessionIndex(si)

	f.db.On("GetWorkspace", mock.Anything, "ws-1").Return(&types.WorkspaceMetadata{
		ID: "ws-1", UserID: "user-1",
	}, nil)
	si.On("UpsertTitle", mock.Anything, "ws-1", "s1", "New Name").Return(nil)

	err := f.svc.RenameSession(context.Background(), "user-1", "ws-1", "s1", "New Name")
	assert.NoError(t, err)
	si.AssertCalled(t, "UpsertTitle", mock.Anything, "ws-1", "s1", "New Name")
}

func TestRenameSession_NilSessionIndex_NoError(t *testing.T) {
	f := newFixture(t)

	f.db.On("GetWorkspace", mock.Anything, "ws-1").Return(&types.WorkspaceMetadata{
		ID: "ws-1", UserID: "user-1",
	}, nil)

	err := f.svc.RenameSession(context.Background(), "user-1", "ws-1", "s1", "Title")
	assert.NoError(t, err)
}

func TestRenameWorkspace_Success(t *testing.T) {
	f := newFixture(t)

	f.db.On("GetWorkspace", mock.Anything, "ws-1").Return(&types.WorkspaceMetadata{
		ID: "ws-1", UserID: "user-1",
	}, nil)
	name := "new-name"
	f.db.On("UpdateWorkspace", mock.Anything, "ws-1", types.WorkspaceUpdates{Name: &name}).Return(nil)

	err := f.svc.RenameWorkspace(context.Background(), "user-1", "ws-1", "new-name")
	assert.NoError(t, err)
}

func TestRenameWorkspace_WrongOwner_Forbidden(t *testing.T) {
	f := newFixture(t)

	f.db.On("GetWorkspace", mock.Anything, "ws-1").Return(&types.WorkspaceMetadata{
		ID: "ws-1", UserID: "other-user",
	}, nil)

	err := f.svc.RenameWorkspace(context.Background(), "user-1", "ws-1", "new-name")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "does not have access to workspace")
}

func TestMarkSessionSeen_DelegatesToSessionIndex(t *testing.T) {
	f := newFixture(t)
	si := &mockSessionIndex{}
	f.svc.SetSessionIndex(si)

	f.db.On("GetWorkspace", mock.Anything, "ws-1").Return(&types.WorkspaceMetadata{
		ID: "ws-1", UserID: "user-1",
	}, nil)
	si.On("UpdateLastSeen", mock.Anything, "ws-1", "s1").Return(nil)

	err := f.svc.MarkSessionSeen(context.Background(), "user-1", "ws-1", "s1")
	assert.NoError(t, err)
	si.AssertCalled(t, "UpdateLastSeen", mock.Anything, "ws-1", "s1")
}

func TestMarkSessionSeen_WrongOwner_Forbidden(t *testing.T) {
	f := newFixture(t)

	f.db.On("GetWorkspace", mock.Anything, "ws-1").Return(&types.WorkspaceMetadata{
		ID: "ws-1", UserID: "other-user",
	}, nil)

	err := f.svc.MarkSessionSeen(context.Background(), "user-1", "ws-1", "s1")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "does not have access to workspace")
}

func TestMarkSessionSeen_NilSessionIndex_NoError(t *testing.T) {
	f := newFixture(t)

	f.db.On("GetWorkspace", mock.Anything, "ws-1").Return(&types.WorkspaceMetadata{
		ID: "ws-1", UserID: "user-1",
	}, nil)

	err := f.svc.MarkSessionSeen(context.Background(), "user-1", "ws-1", "s1")
	assert.NoError(t, err)
}

func TestSetSessionArchived_DelegatesToSessionIndex(t *testing.T) {
	f := newFixture(t)
	si := &mockSessionIndex{}
	f.svc.SetSessionIndex(si)

	f.db.On("GetWorkspace", mock.Anything, "ws-1").Return(&types.WorkspaceMetadata{
		ID: "ws-1", UserID: "user-1",
	}, nil)
	si.On("SetArchived", mock.Anything, "ws-1", "s1", true).Return(nil)
	si.On("SetArchived", mock.Anything, "ws-1", "s1", false).Return(nil)

	assert.NoError(t, f.svc.SetSessionArchived(context.Background(), "user-1", "ws-1", "s1", true))
	si.AssertCalled(t, "SetArchived", mock.Anything, "ws-1", "s1", true)

	assert.NoError(t, f.svc.SetSessionArchived(context.Background(), "user-1", "ws-1", "s1", false))
	si.AssertCalled(t, "SetArchived", mock.Anything, "ws-1", "s1", false)
}

func TestSetSessionArchived_WrongOwner_Forbidden(t *testing.T) {
	f := newFixture(t)

	f.db.On("GetWorkspace", mock.Anything, "ws-1").Return(&types.WorkspaceMetadata{
		ID: "ws-1", UserID: "other-user",
	}, nil)

	err := f.svc.SetSessionArchived(context.Background(), "user-1", "ws-1", "s1", true)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "does not have access to workspace")
}

func TestSetSessionArchived_NilSessionIndex_ReturnsError(t *testing.T) {
	f := newFixture(t)

	f.db.On("GetWorkspace", mock.Anything, "ws-1").Return(&types.WorkspaceMetadata{
		ID: "ws-1", UserID: "user-1",
	}, nil)

	// Divergence from the seen/rename no-op precedent: archive is a
	// state TRANSITION the caller will rely on (read-only enforcement).
	// A silent no-op would report success while sends keep flowing.
	err := f.svc.SetSessionArchived(context.Background(), "user-1", "ws-1", "s1", true)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "session index unavailable")
}

func TestSetSessionArchived_NotIndexed_NotFoundPropagates(t *testing.T) {
	f := newFixture(t)
	si := &mockSessionIndex{}
	f.svc.SetSessionIndex(si)

	f.db.On("GetWorkspace", mock.Anything, "ws-1").Return(&types.WorkspaceMetadata{
		ID: "ws-1", UserID: "user-1",
	}, nil)
	si.On("SetArchived", mock.Anything, "ws-1", "s1", true).
		Return(apierrors.NewNotFoundError("session", "s1", nil))

	err := f.svc.SetSessionArchived(context.Background(), "user-1", "ws-1", "s1", true)
	assert.Error(t, err)
	var apiErr *apierrors.APIError
	assert.ErrorAs(t, err, &apiErr)
	assert.Equal(t, 404, apiErr.StatusCode())
}

// Create / Observe / Reap: the ID1 registry seams (dispatched so wiring
// pins can assert on them).
func (m *mockSessionIndex) Create(ctx context.Context, workspaceID, sessionID string, birth types.SessionBirth) (string, error) {
	args := m.Called(ctx, workspaceID, sessionID, birth)
	return args.String(0), args.Error(1)
}

func (m *mockSessionIndex) Observe(ctx context.Context, workspaceID, sessionID string) string {
	return m.Called(ctx, workspaceID, sessionID).String(0)
}

func (m *mockSessionIndex) Reap(ctx context.Context, workspaceID, sessionID string) error {
	return m.Called(ctx, workspaceID, sessionID).Error(0)
}

// ResolveShortID: the #1817 piece-3 read-only seam (no mint in this mock).
func (m *mockSessionIndex) ResolveShortID(_ string, _ string) string {
	return ""
}

// S4: a /seen or /title on a deleted (tombstoned) session is a 404, not
// a server fault — and the refused write mints nothing.
func TestSessionWrites_TombstonedSessionIsNotFound(t *testing.T) {
	f := newFixture(t)
	si := &mockSessionIndex{}
	f.svc.SetSessionIndex(si)
	f.db.On("GetWorkspace", mock.Anything, "ws-1").Return(&types.WorkspaceMetadata{
		ID: "ws-1", UserID: "user-1",
	}, nil)
	si.On("UpdateLastSeen", mock.Anything, "ws-1", "s1").Return(types.ErrSessionTombstoned)
	si.On("UpsertTitle", mock.Anything, "ws-1", "s1", "late").Return(types.ErrSessionTombstoned)

	for name, err := range map[string]error{
		"seen":   f.svc.MarkSessionSeen(context.Background(), "user-1", "ws-1", "s1"),
		"rename": f.svc.RenameSession(context.Background(), "user-1", "ws-1", "s1", "late"),
	} {
		var apiErr *apierrors.APIError
		require.True(t, errors.As(err, &apiErr), "%s: typed API error, got %v", name, err)
		assert.Equal(t, http.StatusNotFound, apiErr.StatusCode(), name)
	}
}
