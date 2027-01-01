// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package webhooks

// spec.storage.size is grow-only: the controller grows the PVC online but
// never shrinks it, so a lowered spec would misstate the volume.

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStorageGrowOnly(t *testing.T) {
	cases := []struct {
		name, from, to string
		allowed        bool
	}{
		{"grow", "5Gi", "20Gi", true},
		{"unchanged", "5Gi", "5Gi", true},
		{"grow across units", "512Mi", "1Gi", true},
		{"equal across units", "1Gi", "1024Mi", true},
		{"shrink", "20Gi", "5Gi", false},
		{"shrink across units", "1Gi", "1023Mi", false},
		{"grow over the platform cap is still capped", "5Gi", "2048Gi", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := ownerTestValidator(t)
			oldWs := minimalValidWorkspace()
			oldWs.Spec.Storage.Size = tc.from
			newWs := oldWs.DeepCopy()
			newWs.Spec.Storage.Size = tc.to
			resp := v.Handle(context.Background(), newWorkspaceUpdateRequest(t, oldWs, newWs))
			require.Equal(t, tc.allowed, resp.Allowed, resp.Result.Message)
			if !tc.allowed && tc.name != "grow over the platform cap is still capped" {
				assert.Contains(t, resp.Result.Message, "spec.storage.size cannot shrink")
			}
		})
	}
}

func TestStorageGrowOnly_CreateUnaffected(t *testing.T) {
	v := ownerTestValidator(t)
	ws := minimalValidWorkspace()
	ws.Spec.Storage.Size = "1Gi"
	resp := v.Handle(context.Background(), newWorkspaceCreateRequest(t, ws))
	require.True(t, resp.Allowed, resp.Result.Message)
}
