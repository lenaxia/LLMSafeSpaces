// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board_test

// adopt_scan_pin_test.go — the #1747 amendment's GUARD pin (design 0078
// §9 pin 9, second half): no writer of projects.target_workspace_id
// exists outside AdoptProject + CreateProject, and no path ever writes
// workspaces.deleted_at back to NULL (the resurrection tripwire — §3:
// the locked "deleted" reading can never flip live is load-bearing for
// the TOCTOU closure).
//
// This is a source scan, not a behavior test: the invariant is over
// the CODE (every SQL writer of the column, on every surface), which
// no single runtime test can enumerate. It scans the backtick SQL
// literals of the tree the test binary was built from (the repo root
// found above this package), so it pins THIS branch's tree — a
// reviewer's mutation (a stray UPDATE … SET target_workspace_id)
// fails it with the file, line, and enclosing function named.

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// writerRules maps each writer shape to the ONLY functions allowed to
// perform it (basename:funcName), per the #1747 amendment:
// CreateProject mints the binding at birth; AdoptProject rebinds it
// (orphan-only, transactional); nothing else writes it.
var writerRules = map[*regexp.Regexp]map[string]bool{
	// INSERT INTO projects with target_workspace_id in the column list
	// — CreateProject's mint, pkg/board/service.go.
	regexp.MustCompile(`(?s)INSERT\s+INTO\s+projects\b[^;]*target_workspace_id`): {
		"service.go:CreateProject": true,
	},
	// UPDATE projects with target_workspace_id in the SET list —
	// AdoptProject's rebind, pkg/board/service.go.
	regexp.MustCompile(`(?s)UPDATE\s+projects\b[^;]*target_workspace_id\s*=`): {
		"service.go:AdoptProject": true,
	},
}

// resurrectionTripwire matches SQL writing workspaces.deleted_at back
// to NULL — the mutation design 0078 §9 pin 6 names as the one that
// must stay absent (no restore/undelete path exists; the one-way
// deletion is what makes the FOR UPDATE guard sound).
var resurrectionTripwire = regexp.MustCompile(`(?i)deleted_at\s*=\s*NULL`)

// backtickLiteral extracts raw-string literals with their start offsets.
var backtickLiteral = regexp.MustCompile("(?s)`([^`]*)`")

// funcNameRe parses a Go func declaration's name (method receivers too).
var funcNameRe = regexp.MustCompile(`^func\s+(?:\([^)]*\)\s*)?([A-Za-z_][A-Za-z0-9_]*)`)

// enclosingFuncAt returns "basename:funcName" for the function whose
// declaration precedes offset i.
func enclosingFuncAt(content string, offset int, basename string) string {
	lines := strings.Split(content[:offset+1], "\n")
	for j := len(lines) - 1; j >= 0; j-- {
		if m := funcNameRe.FindStringSubmatch(strings.TrimSpace(lines[j])); m != nil {
			return basename + ":" + m[1]
		}
	}
	return basename + ":<toplevel>"
}

func repoRootFromThisTest(t *testing.T) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate this test file")
	}
	dir := filepath.Dir(thisFile)
	for i := 0; i < 6; i++ {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	t.Fatal("go.mod not found above the test file")
	return ""
}

func TestScan_NoStrayWritersOfProjectTargetWorkspace(t *testing.T) {
	root := repoRootFromThisTest(t)
	var violations []string

	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			switch name {
			case ".git", "node_modules", "vendor", "frontend", "sdks", "helm", "docs",
				"design", "worklogs", "reports", "mocks", "bin", "test-results":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		content := string(data)
		basename := name
		for _, loc := range backtickLiteral.FindAllStringIndex(content, -1) {
			literal := content[loc[0]:loc[1]]
			lineNo := strings.Count(content[:loc[0]], "\n") + 1
			attr := enclosingFuncAt(content, loc[0], basename)
			for re, allowed := range writerRules {
				if re.MatchString(literal) && !allowed[attr] {
					violations = append(violations, fmt.Sprintf(
						"%s:%d (%s) — writes projects.target_workspace_id outside the amendment's two legal writers (CreateProject mint, AdoptProject rebind)",
						path, lineNo, attr))
				}
			}
			if resurrectionTripwire.MatchString(literal) {
				violations = append(violations, fmt.Sprintf(
					"%s:%d (%s) — writes workspaces.deleted_at = NULL (a resurrection path; design 0078 §3/§9 pin 6: the one-way deletion is load-bearing)",
					path, lineNo, attr))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scan walk: %v", err)
	}
	if len(violations) > 0 {
		t.Fatalf("the #1747 amendment's writer-perimeter is broken:\n\t%s",
			strings.Join(violations, "\n\t"))
	}
}
