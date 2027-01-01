// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// tsk-atomic-lantern-rushes: both drain bounds must be positive — zero
// would remove the bound (or cut every turn instantly).
func TestValidateSessionDrainBounds(t *testing.T) {
	tests := []struct {
		name    string
		window  time.Duration
		maxWait time.Duration
		wantErr bool
	}{
		{"defaults accept", 5 * time.Minute, time.Hour, false},
		{"short accepts", time.Minute, 2 * time.Minute, false},
		{"zero window rejects", 0, time.Hour, true},
		{"negative window rejects", -time.Minute, time.Hour, true},
		{"zero cap rejects", 5 * time.Minute, 0, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := validateSessionDrainBounds(tc.window, tc.maxWait)
			if tc.wantErr {
				assert.Error(t, err)
				return
			}
			assert.NoError(t, err)
		})
	}
}
