// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package types

import (
	"errors"
	"testing"
)

func sp(s string) *string { return &s }

func TestResolveMCPAutoApplyTarget(t *testing.T) {
	const user = "user-a"
	const org = "11111111-1111-1111-1111-111111111111"
	cases := []struct {
		name      string
		ownerType string
		ownerID   string
		in        MCPServerAutoApplyTarget
		wantErr   error
		wantType  string
		wantID    *string
	}{
		// user-owned servers
		{"user/user omitted id defaults to owner", MCPServerOwnerUser, user, MCPServerAutoApplyTarget{TargetType: "user"}, nil, "user", sp(user)},
		{"user/user empty id defaults to owner", MCPServerOwnerUser, user, MCPServerAutoApplyTarget{TargetType: "user", TargetID: sp("")}, nil, "user", sp(user)},
		{"user/user own id", MCPServerOwnerUser, user, MCPServerAutoApplyTarget{TargetType: "user", TargetID: sp(user)}, nil, "user", sp(user)},
		{"user/user other user", MCPServerOwnerUser, user, MCPServerAutoApplyTarget{TargetType: "user", TargetID: sp("user-b")}, ErrMCPAutoApplyOutOfScope, "", nil},
		{"user/all", MCPServerOwnerUser, user, MCPServerAutoApplyTarget{TargetType: "all"}, ErrMCPAutoApplyOutOfScope, "", nil},
		{"user/org", MCPServerOwnerUser, user, MCPServerAutoApplyTarget{TargetType: "org", TargetID: sp(org)}, ErrMCPAutoApplyOutOfScope, "", nil},
		{"user/org with own id", MCPServerOwnerUser, user, MCPServerAutoApplyTarget{TargetType: "org", TargetID: sp(user)}, ErrMCPAutoApplyOutOfScope, "", nil},
		// org-owned servers
		{"org/org own org", MCPServerOwnerOrg, org, MCPServerAutoApplyTarget{TargetType: "org", TargetID: sp(org)}, nil, "org", sp(org)},
		{"org/org omitted id defaults to org", MCPServerOwnerOrg, org, MCPServerAutoApplyTarget{TargetType: "org"}, nil, "org", sp(org)},
		{"org/org other org", MCPServerOwnerOrg, org, MCPServerAutoApplyTarget{TargetType: "org", TargetID: sp("22222222-2222-2222-2222-222222222222")}, ErrMCPAutoApplyOutOfScope, "", nil},
		{"org/all", MCPServerOwnerOrg, org, MCPServerAutoApplyTarget{TargetType: "all"}, ErrMCPAutoApplyOutOfScope, "", nil},
		{"org/user", MCPServerOwnerOrg, org, MCPServerAutoApplyTarget{TargetType: "user", TargetID: sp(user)}, ErrMCPAutoApplyOutOfScope, "", nil},
		// platform-admin servers
		{"admin/all", MCPServerOwnerAdmin, PlatformMcpOwnerID, MCPServerAutoApplyTarget{TargetType: "all"}, nil, "all", nil},
		{"admin/all with id", MCPServerOwnerAdmin, PlatformMcpOwnerID, MCPServerAutoApplyTarget{TargetType: "all", TargetID: sp(org)}, ErrMCPAutoApplyInvalidTarget, "", nil},
		{"admin/org", MCPServerOwnerAdmin, PlatformMcpOwnerID, MCPServerAutoApplyTarget{TargetType: "org", TargetID: sp(org)}, nil, "org", sp(org)},
		{"admin/org missing id", MCPServerOwnerAdmin, PlatformMcpOwnerID, MCPServerAutoApplyTarget{TargetType: "org"}, ErrMCPAutoApplyInvalidTarget, "", nil},
		{"admin/user", MCPServerOwnerAdmin, PlatformMcpOwnerID, MCPServerAutoApplyTarget{TargetType: "user", TargetID: sp(user)}, nil, "user", sp(user)},
		{"admin/user missing id", MCPServerOwnerAdmin, PlatformMcpOwnerID, MCPServerAutoApplyTarget{TargetType: "user"}, ErrMCPAutoApplyInvalidTarget, "", nil},
		// malformed
		{"unknown target type", MCPServerOwnerUser, user, MCPServerAutoApplyTarget{TargetType: "everyone"}, ErrMCPAutoApplyInvalidTarget, "", nil},
		{"empty target type", MCPServerOwnerAdmin, PlatformMcpOwnerID, MCPServerAutoApplyTarget{}, ErrMCPAutoApplyInvalidTarget, "", nil},
		{"unknown owner type", "tenant", "x", MCPServerAutoApplyTarget{TargetType: "user"}, ErrMCPAutoApplyOutOfScope, "", nil},
		{"empty owner id", MCPServerOwnerUser, "", MCPServerAutoApplyTarget{TargetType: "user"}, ErrMCPAutoApplyOutOfScope, "", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := ResolveMCPAutoApplyTarget(c.ownerType, c.ownerID, c.in)
			if c.wantErr != nil {
				if !errors.Is(err, c.wantErr) {
					t.Fatalf("want %v, got %v", c.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.TargetType != c.wantType {
				t.Fatalf("targetType: want %q, got %q", c.wantType, got.TargetType)
			}
			switch {
			case c.wantID == nil && got.TargetID != nil:
				t.Fatalf("targetId: want nil, got %q", *got.TargetID)
			case c.wantID != nil && (got.TargetID == nil || *got.TargetID != *c.wantID):
				t.Fatalf("targetId: want %q, got %v", *c.wantID, got.TargetID)
			}
		})
	}
}
