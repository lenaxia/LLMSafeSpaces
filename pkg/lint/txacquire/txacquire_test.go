// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package txacquire_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/lenaxia/llmsafespaces/pkg/lint/txacquire"
)

// TestPre2537 is the acceptance fixture: pkg/board's shape before
// #2537 (2231dbc53^) reduced to its call chains. All four sites #2537
// fixed must be flagged — rc1Reclaims' stalePresenceChannels,
// ladderV3Partition and busy-belt (decideVictimV2) calls, and
// nudgeOrdinalAnchorTx's ladderV3Active (shared by the ladder-nudge
// and quiet-wake stamps).
func TestPre2537(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), txacquire.Analyzer, "pre2537")
}

// TestPost2537 is the same reduction with #2537 applied: clean.
func TestPost2537(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), txacquire.Analyzer, "post2537")
}

// TestCases pins the region and summary rules one shape at a time.
func TestCases(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), txacquire.Analyzer, "cases")
}
