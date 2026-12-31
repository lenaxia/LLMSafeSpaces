// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package promptorigin_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/lenaxia/llmsafespaces/pkg/lint/promptorigin"
)

// TestCases pins the sink, stamp, composer, sink-directive and
// pass-through rules one shape at a time.
func TestCases(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), promptorigin.Analyzer, "cases")
}
