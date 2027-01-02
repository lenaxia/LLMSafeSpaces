// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	"github.com/lenaxia/llmsafespaces/pkg/board"
	"github.com/lenaxia/llmsafespaces/pkg/settings"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// max_active_board_test.go — settings audit S3 / F6: max-active eviction
// suspends through explicit Spec.Suspend, which bypasses the controller's
// idle board veto. Eviction must therefore prefer a workspace without board
// work, and never pick one holding a live claim while another evictable
// workspace exists.

type fakeBoardPendingReader struct {
	byID  map[string]*board.WorkspacePendingWork
	errID map[string]bool
	calls int
}

func (f *fakeBoardPendingReader) PendingWorkForWorkspace(_ context.Context, workspaceID string) (*board.WorkspacePendingWork, error) {
	f.calls++
	if f.errID[workspaceID] {
		return nil, errors.New("board unavailable")
	}
	if w, ok := f.byID[workspaceID]; ok {
		return w, nil
	}
	return &board.WorkspacePendingWork{}, nil
}

// maxActiveBoardFixture: cap 2, two Active workspaces. ws-old has the
// oldest activity and would be evicted by staleness alone.
func maxActiveBoardFixture(t *testing.T, reader *fakeBoardPendingReader) *Service {
	t.Helper()
	store := &mockSettingsStore{data: make(map[string]json.RawMessage)}
	raw, _ := json.Marshal(2)
	store.data["workspace.maxActiveWorkspacesPerUser"] = raw

	now := time.Now()
	old := now.Add(-3 * time.Hour).UTC().Format(time.RFC3339)
	recent := now.Add(-5 * time.Minute).UTC().Format(time.RFC3339)
	svc := &Service{
		logger:           &testLogger{},
		instanceSettings: settings.NewInstanceService(store, nil),
		dbService: &mockDBForMaxActive{workspaces: []*types.WorkspaceMetadata{
			{ID: "ws-old", UserID: "user-1", UpdatedAt: now},
			{ID: "ws-new", UserID: "user-1", UpdatedAt: now},
		}},
		k8sClient: &mockK8sForMaxActive{workspaces: map[string]*v1.Workspace{
			"ws-old": {
				ObjectMeta: metav1.ObjectMeta{Name: "ws-old", Annotations: map[string]string{v1.AnnotationLastActivityAt: old}},
				Status:     v1.WorkspaceStatus{Phase: v1.WorkspacePhaseActive},
			},
			"ws-new": {
				ObjectMeta: metav1.ObjectMeta{Name: "ws-new", Annotations: map[string]string{v1.AnnotationLastActivityAt: recent}},
				Status:     v1.WorkspaceStatus{Phase: v1.WorkspacePhaseActive},
			},
		}},
		config: &Config{Namespace: "default"},
	}
	if reader != nil {
		svc.SetBoardPendingReader(reader)
	}
	return svc
}

func TestEnforceMaxActive_SkipsWorkspaceWithInProgressBoardRow(t *testing.T) {
	reader := &fakeBoardPendingReader{byID: map[string]*board.WorkspacePendingWork{
		"ws-old": {Total: 1, InProgress: 1, Projects: 1},
	}}
	svc := maxActiveBoardFixture(t, reader)

	suspended, err := svc.enforceMaxActiveWorkspaces(context.Background(), "user-1", "ws-target")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if suspended != "ws-new" {
		t.Fatalf("expected ws-new (no board work) to be evicted instead of ws-old (in_progress row), got %q", suspended)
	}
}

func TestEnforceMaxActive_SkipsWorkspaceWithLiveReviewClaim(t *testing.T) {
	reader := &fakeBoardPendingReader{byID: map[string]*board.WorkspacePendingWork{
		"ws-old": {Total: 1, ReviewClaims: 1, Projects: 1},
	}}
	svc := maxActiveBoardFixture(t, reader)

	suspended, err := svc.enforceMaxActiveWorkspaces(context.Background(), "user-1", "ws-target")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if suspended != "ws-new" {
		t.Fatalf("a live reviewer claim must protect ws-old, got %q", suspended)
	}
}

func TestEnforceMaxActive_PrefersNoWorkOverBacklogOnly(t *testing.T) {
	reader := &fakeBoardPendingReader{byID: map[string]*board.WorkspacePendingWork{
		"ws-old": {Total: 2, Backlog: 2, Projects: 1},
	}}
	svc := maxActiveBoardFixture(t, reader)

	suspended, err := svc.enforceMaxActiveWorkspaces(context.Background(), "user-1", "ws-target")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if suspended != "ws-new" {
		t.Fatalf("a workspace with no board work must be preferred over one with backlog, got %q", suspended)
	}
}

func TestEnforceMaxActive_BacklogOnlyPreferredOverLiveClaim(t *testing.T) {
	reader := &fakeBoardPendingReader{byID: map[string]*board.WorkspacePendingWork{
		"ws-old": {Total: 1, InProgress: 1, Projects: 1},
		"ws-new": {Total: 3, Backlog: 3, Projects: 1},
	}}
	svc := maxActiveBoardFixture(t, reader)

	suspended, err := svc.enforceMaxActiveWorkspaces(context.Background(), "user-1", "ws-target")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if suspended != "ws-new" {
		t.Fatalf("backlog-only must be evicted before a live claim, got %q", suspended)
	}
}

func TestEnforceMaxActive_AllHaveLiveClaims_EvictsStalest(t *testing.T) {
	reader := &fakeBoardPendingReader{byID: map[string]*board.WorkspacePendingWork{
		"ws-old": {Total: 1, InProgress: 1, Projects: 1},
		"ws-new": {Total: 1, InProgress: 1, Projects: 1},
	}}
	svc := maxActiveBoardFixture(t, reader)

	suspended, err := svc.enforceMaxActiveWorkspaces(context.Background(), "user-1", "ws-target")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if suspended != "ws-old" {
		t.Fatalf("with no alternative, the cap still holds: evict the stalest, got %q", suspended)
	}
}

func TestEnforceMaxActive_BoardLookupErrorProtectsWorkspace(t *testing.T) {
	reader := &fakeBoardPendingReader{errID: map[string]bool{"ws-old": true}}
	svc := maxActiveBoardFixture(t, reader)

	suspended, err := svc.enforceMaxActiveWorkspaces(context.Background(), "user-1", "ws-target")
	if err != nil {
		t.Fatalf("a board lookup failure must not fail activation: %v", err)
	}
	if suspended != "ws-new" {
		t.Fatalf("an unknown board answer is treated as a live claim (fail toward protect), got %q", suspended)
	}
}

func TestEnforceMaxActive_NoBoardReader_StalestWins(t *testing.T) {
	svc := maxActiveBoardFixture(t, nil)

	suspended, err := svc.enforceMaxActiveWorkspaces(context.Background(), "user-1", "ws-target")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if suspended != "ws-old" {
		t.Fatalf("without a board reader the pre-existing stalest-first order stands, got %q", suspended)
	}
}

func TestEnforceMaxActive_BelowCap_NoBoardLookup(t *testing.T) {
	reader := &fakeBoardPendingReader{}
	svc := maxActiveBoardFixture(t, reader)
	raw, _ := json.Marshal(5)
	store := &mockSettingsStore{data: map[string]json.RawMessage{"workspace.maxActiveWorkspacesPerUser": raw}}
	svc.instanceSettings = settings.NewInstanceService(store, nil)

	if _, err := svc.enforceMaxActiveWorkspaces(context.Background(), "user-1", "ws-target"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if reader.calls != 0 {
		t.Fatalf("below the cap there is nothing to evict: expected no board lookups, got %d", reader.calls)
	}
}
