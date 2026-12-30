// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package all_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
	_ "github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider/all"
)

// packageDir maps a provider name to its package directory under
// provider/ ("github-runner" → "githubrunner").
func packageDir(name string) string { return filepath.Join("..", strings.ReplaceAll(name, "-", "")) }

// conformanceGaps lists registered providers without a conformance test
// that calls providertest.Run.
func conformanceGaps(t *testing.T, names []string) []string {
	t.Helper()
	var gaps []string
	for _, name := range names {
		dir := packageDir(name)
		matches, err := filepath.Glob(filepath.Join(dir, "*_conformance_test.go"))
		if err != nil {
			t.Fatal(err)
		}
		ok := false
		for _, m := range matches {
			src, err := os.ReadFile(m) //nolint:gosec // test reads its own source tree
			if err != nil {
				t.Fatal(err)
			}
			ok = ok || strings.Contains(string(src), "providertest.Run(")
		}
		if !ok {
			gaps = append(gaps, name+" ("+dir+")")
		}
	}
	return gaps
}

// Every provider registered through this package must have a
// <pkg>_conformance_test.go calling providertest.Run (design §3.9).
func TestEveryRegisteredProviderHasConformanceTest(t *testing.T) {
	if gaps := conformanceGaps(t, provider.Names()); len(gaps) > 0 {
		t.Fatalf("registered providers without a providertest.Run conformance test: %v", gaps)
	}
}

// The check is not vacuous: the fake package has a conformance test and
// a made-up provider does not.
func TestConformanceGaps_Detects(t *testing.T) {
	if gaps := conformanceGaps(t, []string{"fake"}); len(gaps) != 0 {
		t.Fatalf("fake reported as lacking a conformance test: %v", gaps)
	}
	if gaps := conformanceGaps(t, []string{"no-such-provider"}); len(gaps) != 1 {
		t.Fatalf("a provider without a package was not reported: %v", gaps)
	}
}
