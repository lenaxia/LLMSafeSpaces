// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	apierrors "github.com/lenaxia/llmsafespaces/api/internal/errors"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// Session anti-entropy ID1 pins for the two workspace-service
// observation paths: last-seen (MarkSessionSeen → UpdateLastSeen) and
// title-rename (RenameSession → UpsertTitle) are UPDATE-ONLY registry
// observations. They never reach the registry's Create (the mock has no
// Create expectation, so a call fails the test), and an id the registry
// has no row for answers 404 — PUT /seen on a stale URL or a
// foreign-harness id births no row (the N4 class of 01-root-cause.md).
func TestMarkSessionSeen_IsUpdateOnly(t *testing.T) {
	f := newFixture(t)
	si := &mockSessionIndex{}
	f.svc.SetSessionIndex(si)

	f.db.On("GetWorkspace", mock.Anything, "ws-1").Return(&types.WorkspaceMetadata{
		ID: "ws-1", UserID: "user-1",
	}, nil)
	si.On("UpdateLastSeen", mock.Anything, "ws-1", "s1").Return(nil).Once()

	require.NoError(t, f.svc.MarkSessionSeen(context.Background(), "user-1", "ws-1", "s1"))
	si.AssertExpectations(t)
	si.AssertNotCalled(t, "Create", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
}

func TestRenameSession_IsUpdateOnly(t *testing.T) {
	f := newFixture(t)
	si := &mockSessionIndex{}
	f.svc.SetSessionIndex(si)

	f.db.On("GetWorkspace", mock.Anything, "ws-1").Return(&types.WorkspaceMetadata{
		ID: "ws-1", UserID: "user-1",
	}, nil)
	si.On("UpsertTitle", mock.Anything, "ws-1", "s1", "New Title").Return(nil).Once()

	require.NoError(t, f.svc.RenameSession(context.Background(), "user-1", "ws-1", "s1", "New Title"))
	si.AssertExpectations(t)
	si.AssertNotCalled(t, "Create", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
}

// TestSessionWrites_UnknownSessionIsNotFound — ID1: /seen and /title on
// an id with no row are 404s (the registry queued the id for its
// adopter; it minted nothing).
func TestSessionWrites_UnknownSessionIsNotFound(t *testing.T) {
	f := newFixture(t)
	si := &mockSessionIndex{}
	f.svc.SetSessionIndex(si)
	f.db.On("GetWorkspace", mock.Anything, "ws-1").Return(&types.WorkspaceMetadata{
		ID: "ws-1", UserID: "user-1",
	}, nil)
	si.On("UpdateLastSeen", mock.Anything, "ws-1", "0123456789abcdef0123456789abcdef").Return(types.ErrSessionUnknown)
	si.On("UpsertTitle", mock.Anything, "ws-1", "0123456789abcdef0123456789abcdef", "x").Return(types.ErrSessionUnknown)

	for name, err := range map[string]error{
		"seen":   f.svc.MarkSessionSeen(context.Background(), "user-1", "ws-1", "0123456789abcdef0123456789abcdef"),
		"rename": f.svc.RenameSession(context.Background(), "user-1", "ws-1", "0123456789abcdef0123456789abcdef", "x"),
	} {
		var apiErr *apierrors.APIError
		require.True(t, errors.As(err, &apiErr), "%s: typed API error, got %v", name, err)
		assert.Equal(t, http.StatusNotFound, apiErr.StatusCode(), name)
	}
	si.AssertNotCalled(t, "Create", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
}
