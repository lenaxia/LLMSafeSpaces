// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestParseSalvagePR(t *testing.T) {
	for in, want := range map[string]int{
		"2101":                                   2101,
		" #2101 ":                                2101,
		"https://github.com/o/r/pull/2101":       2101,
		"https://github.com/o/r/pull/2101/files": 2101,
		"https://github.com/o/r/pull/2101#x":     2101,
		"https://github.com/o/r/pull/2101?x=1":   2101,
	} {
		n, ok := parseSalvagePR(in)
		assert.True(t, ok, in)
		assert.Equal(t, want, n, in)
	}
	for _, in := range []string{"", "0", "#", "pr 2101", "https://github.com/o/r/issues/2101", "https://github.com/o/r/pull/", "feat/x"} {
		_, ok := parseSalvagePR(in)
		assert.False(t, ok, in)
	}
}

func TestResumeReentersPool(t *testing.T) {
	now := time.Now()
	past, future := now.Add(-time.Second), now.Add(time.Hour)
	assert.True(t, resumeReentersPool(&Task{Stage: StageBacklog}, now))
	assert.True(t, resumeReentersPool(&Task{Stage: StageInProgress, LeaseExpiresAt: &past}, now), "a lapsed lease is swept back to the pool")
	assert.True(t, resumeReentersPool(&Task{Stage: StageInProgress}, now), "a NULL lease is lapsed (the RC1 belt)")
	assert.False(t, resumeReentersPool(&Task{Stage: StageInProgress, LeaseExpiresAt: &future}, now), "a live claim continues its own session")
	assert.False(t, resumeReentersPool(&Task{Stage: StageInReview}, now))
	assert.False(t, resumeReentersPool(&Task{Stage: StageBacklog, Kind: TaskKindWrapup}, now), "wrap-ups are never pooled")
}
