// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// Settings audit S3 / F5: the idle-suspend deferral ceiling must be a
// positive duration. Zero or negative would remove the bound and bring back
// the pod held up forever by a stale deferral.
func TestValidateIdleSuspendMaxDeferral(t *testing.T) {
	tests := []struct {
		name    string
		value   time.Duration
		wantErr bool
	}{
		{"default accepts", 24 * time.Hour, false},
		{"short accepts", time.Minute, false},
		{"zero rejects", 0, true},
		{"negative rejects", -time.Hour, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := validateIdleSuspendMaxDeferral(tc.value)
			if tc.wantErr {
				assert.Error(t, err)
				return
			}
			assert.NoError(t, err)
		})
	}
}
