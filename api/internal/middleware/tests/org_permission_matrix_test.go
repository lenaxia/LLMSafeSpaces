// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package tests

// org_permission_matrix_test.go — US-46.12: org permission hierarchy
// (member < admin) through the live OrgMemberGuard / OrgAdminGuard.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"

	"github.com/lenaxia/llmsafespaces/api/internal/middleware"
)

// --- Org permission hierarchy matrix ---

// TestRBAC_OrgPermissionMatrix exercises the full org hierarchy:
// member < admin for both OrgMemberGuard and OrgAdminGuard.
// This is a table-driven test covering the permission escalation
// attempts documented in MISSINGTESTS.md item 5.
func TestRBAC_OrgPermissionMatrix(t *testing.T) {
	tests := []struct {
		name       string
		isMember   bool
		isAdmin    bool
		memberErr  error
		adminErr   error
		useAdmin   bool // true = test OrgAdminGuard, false = test OrgMemberGuard
		wantStatus int
	}{
		{
			name:       "member accesses member-guarded endpoint",
			isMember:   true,
			isAdmin:    false,
			useAdmin:   false,
			wantStatus: http.StatusOK,
		},
		{
			name:       "non-member blocked from member-guarded endpoint",
			isMember:   false,
			isAdmin:    false,
			useAdmin:   false,
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "admin accesses admin-guarded endpoint",
			isMember:   true,
			isAdmin:    true,
			useAdmin:   true,
			wantStatus: http.StatusOK,
		},
		{
			name:       "member (not admin) blocked from admin-guarded endpoint",
			isMember:   true,
			isAdmin:    false,
			useAdmin:   true,
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "non-member blocked from admin-guarded endpoint",
			isMember:   false,
			isAdmin:    false,
			useAdmin:   true,
			wantStatus: http.StatusForbidden,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			r := gin.New()
			mockStore := &mockOrgStore{
				isMember: tt.isMember,
				isAdmin:  tt.isAdmin,
			}
			r.Use(func(c *gin.Context) {
				c.Set("userID", "user-123")
				c.Next()
			})
			if tt.useAdmin {
				r.Use(middleware.OrgAdminGuard(mockStore))
			} else {
				r.Use(middleware.OrgMemberGuard(mockStore))
			}
			r.GET("/orgs/:id/settings", func(c *gin.Context) {
				c.JSON(http.StatusOK, gin.H{"ok": true})
			})

			w := httptest.NewRecorder()
			req, _ := http.NewRequest("GET", "/orgs/org-456/settings", nil)
			r.ServeHTTP(w, req)

			assert.Equal(t, tt.wantStatus, w.Code)
		})
	}
}

// mockOrgStore implements orgMemberChecker for testing OrgMemberGuard/OrgAdminGuard.
type mockOrgStore struct {
	isMember bool
	isAdmin  bool
	err      error
}

func (m *mockOrgStore) IsOrgMember(ctx context.Context, orgID, userID string) (bool, error) {
	return m.isMember, m.err
}

func (m *mockOrgStore) IsOrgAdmin(ctx context.Context, orgID, userID string) (bool, error) {
	return m.isAdmin, m.err
}
