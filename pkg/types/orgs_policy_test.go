// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package types

import "testing"

// The org settings UI labels every limit "0 = unlimited"; a stored 0 must
// therefore read as unlimited (-1), never as "block all".
func TestOrgPolicyValues_WorkspaceLimits_ZeroIsUnlimited(t *testing.T) {
	zero, three, neg := 0, 3, -2
	cases := []struct {
		name string
		v    *int
		want int
	}{
		{"unset", nil, -1},
		{"zero", &zero, -1},
		{"negative", &neg, -1},
		{"positive", &three, 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := &OrgPolicyValues{MaxWorkspacesPerMember: tc.v, MaxActiveWorkspacesPerMem: tc.v}
			if got := p.MaxWorkspaces(); got != tc.want {
				t.Errorf("MaxWorkspaces() = %d, want %d", got, tc.want)
			}
			if got := p.MaxActive(); got != tc.want {
				t.Errorf("MaxActive() = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestOrgPolicyValues_NilReceiver_Unlimited(t *testing.T) {
	var p *OrgPolicyValues
	if p.MaxWorkspaces() != -1 || p.MaxActive() != -1 {
		t.Fatal("nil policy must be unlimited")
	}
	if p.MaxMcpServers() != DefaultMaxMcpServersPerWorkspace {
		t.Fatal("nil policy must yield the MCP default")
	}
}
