// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// #2420: the startup guard's documented contract — empty keeps the
// default 8Gi ceiling; a parseable positive quantity (4Gi, 512Mi)
// overrides the ceiling; anything unparseable or non-positive refuses
// startup rather than silently falling back (the silent-no-op-knob
// class, the #2265-M2 posture — the main_grace_test.go precedent).
func TestValidateWorkspaceBuildCacheSizeLimit(t *testing.T) {
	tests := []struct {
		name    string
		limit   string
		wantErr bool
	}{
		{"empty keeps the default ceiling", "", false},
		{"4Gi accepts", "4Gi", false},
		{"512Mi accepts", "512Mi", false},
		{"not a quantity rejects", "four-gigabytes", true},
		{"zero rejects", "0", true},
		{"negative rejects", "-1Gi", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := validateWorkspaceBuildCacheSizeLimit(tc.limit)
			if tc.wantErr {
				assert.Error(t, err)
				return
			}
			assert.NoError(t, err)
		})
	}
}
