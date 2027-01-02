// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package providertest

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The trace-named cases and spec/tla/README.md's "§3.9 conformance case →
// model trace" table must not drift: every TestTrace_* the README names
// exists in the suite, and every TestTrace_* case is in the README.
func TestCaseNames_MatchTLAReadme(t *testing.T) {
	readme, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "..", "spec", "tla", "README.md"))
	if err != nil {
		t.Fatalf("read spec/tla/README.md: %v", err)
	}
	inReadme := map[string]bool{}
	for _, m := range regexp.MustCompile("`(TestTrace_[A-Za-z]+)`").FindAllStringSubmatch(string(readme), -1) {
		inReadme[m[1]] = true
	}
	if len(inReadme) == 0 {
		t.Fatal("README names no TestTrace_ cases; the mapping table moved?")
	}
	inSuite := map[string]bool{}
	for _, n := range CaseNames() {
		inSuite[n] = true
		if strings.HasPrefix(n, "TestTrace_") && !inReadme[n] {
			t.Errorf("suite case %s is not in spec/tla/README.md's conformance mapping", n)
		}
	}
	for n := range inReadme {
		if !inSuite[n] {
			t.Errorf("spec/tla/README.md names %s, which the suite does not run", n)
		}
	}
}

func TestParsePullRef(t *testing.T) {
	cases := []struct {
		in                string
		repo, tag, digest string
		ok                bool
	}{
		{"ghcr.io/a/ws:s-1-1.4.0", "ghcr.io/a/ws", "s-1-1.4.0", "", true},
		{"r.example:5000/ws:t@sha256:ab", "r.example:5000/ws", "t", "sha256:ab", true},
		{"r.example:5000/ws", "", "", "", false}, // the port is not a tag
		{"ws", "", "", "", false},
		{":t", "", "", "", false},
	}
	for _, tc := range cases {
		repo, tag, digest, ok := parsePullRef(tc.in)
		if ok != tc.ok || repo != tc.repo || tag != tc.tag || digest != tc.digest {
			t.Errorf("parsePullRef(%q) = %q %q %q %v", tc.in, repo, tag, digest, ok)
		}
	}
}
