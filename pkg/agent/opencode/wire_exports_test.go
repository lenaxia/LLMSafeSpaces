// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode_test

import (
	"testing"

	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/session"
	"github.com/stretchr/testify/assert"
)

// #1372: the sessions-cluster Act path (agentd's actor) consumes the SAME
// exported wire seams the adapter path uses — single source of truth for
// the harness wire shapes (Rule 12 containment; no second translator to
// drift).

// TestMessageModelOverrideWire pins the message-route model object wire
// ({"modelID","providerID"}) — the split rules the adapter documents
// (provider-authoritative; first-segment split for provider-less slashed
// ids; bare flat and empty-tail forms are unexpressible and must be
// OMITTED so the session default applies).
func TestMessageModelOverrideWire(t *testing.T) {
	cases := []struct {
		name string
		ref  *session.ModelRef
		want map[string]string
		ok   bool
	}{
		{"nil omits", nil, nil, false},
		{"empty id omits", &session.ModelRef{ID: ""}, nil, false},
		{
			"provider-authoritative strips matching prefix",
			&session.ModelRef{ID: "thekaocloud/glm-5.3", Provider: "thekaocloud"},
			map[string]string{"modelID": "glm-5.3", "providerID": "thekaocloud"}, true,
		},
		{
			"provider with slashed id keeps full id (vendor namespace)",
			&session.ModelRef{ID: "anthropic/claude-sonnet-4.5", Provider: "openrouter"},
			map[string]string{"modelID": "anthropic/claude-sonnet-4.5", "providerID": "openrouter"}, true,
		},
		{
			"provider-less slashed splits first segment",
			&session.ModelRef{ID: "a/b/c"},
			map[string]string{"modelID": "b/c", "providerID": "a"}, true,
		},
		{"bare flat omits", &session.ModelRef{ID: "glm-5.3"}, nil, false},
		{"empty tail omits (matching provider)", &session.ModelRef{ID: "prov/", Provider: "prov"}, nil, false},
		{"empty tail omits (other provider)", &session.ModelRef{ID: "x/", Provider: "prov"}, nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := opencode.MessageModelOverrideWire(tc.ref)
			assert.Equal(t, tc.ok, ok)
			assert.Equal(t, tc.want, got)
		})
	}
}
