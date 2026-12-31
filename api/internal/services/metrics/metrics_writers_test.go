// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package metrics

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestEveryRegisteredMetricHasAProductionWriter pins the dead-metric class
// (code dive 2026-12-31: auth_lockouts_total, service_startup_duration_seconds
// and workspaces_suspended_total were registered and exported, but their only
// writers had zero callers, so dashboards read a permanent 0). Every collector
// this package constructs must be written by at least one exported writer
// (a no-result func or *Service method) that production code outside this
// package actually calls, and every such writer must have a production
// caller.
func TestEveryRegisteredMetricHasAProductionWriter(t *testing.T) {
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	require.NoError(t, err)
	var files []*ast.File
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, e.Name(), nil, 0)
		require.NoError(t, err)
		files = append(files, f)
	}

	collectors := map[string]bool{}
	type writer struct {
		name string
		refs map[string]bool
	}
	var writers []writer

	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.ValueSpec:
				for i, v := range n.Values {
					if isCollectorCtor(v) {
						collectors[n.Names[i].Name] = true
					}
				}
			case *ast.AssignStmt:
				for i, v := range n.Rhs {
					if i < len(n.Lhs) && isCollectorCtor(v) {
						collectors[exprName(n.Lhs[i])] = true
					}
				}
			}
			return true
		})
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil || !fd.Name.IsExported() {
				continue
			}
			if fd.Type.Results != nil && len(fd.Type.Results.List) > 0 {
				continue // constructors, accessors and test seams
			}
			if fd.Name.Name == "Start" || fd.Name.Name == "Stop" {
				continue
			}
			refs := map[string]bool{}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.Ident:
					refs[n.Name] = true
				case *ast.SelectorExpr:
					refs[n.Sel.Name] = true
				}
				return true
			})
			writers = append(writers, writer{name: fd.Name.Name, refs: refs})
		}
	}
	require.NotEmpty(t, collectors, "collector discovery found nothing; the scan is broken")
	require.NotEmpty(t, writers, "writer discovery found nothing; the scan is broken")

	prod := productionSource(t)

	live := map[string]bool{}
	var uncalled []string
	for _, w := range writers {
		if !regexp.MustCompile(`\.` + w.name + `\b`).MatchString(prod) {
			uncalled = append(uncalled, w.name)
			continue
		}
		for r := range w.refs {
			live[r] = true
		}
	}
	sort.Strings(uncalled)
	require.Empty(t, uncalled, "exported metric writers with no production caller (dead metrics)")

	var unwritten []string
	for c := range collectors {
		if !live[c] {
			unwritten = append(unwritten, c)
		}
	}
	sort.Strings(unwritten)
	require.Empty(t, unwritten, "collectors registered without a production writer")
}

func isCollectorCtor(e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok || (pkg.Name != "promauto" && pkg.Name != "prometheus") {
		return false
	}
	return regexp.MustCompile(`^New(Counter|Gauge|Histogram|Summary)`).MatchString(sel.Sel.Name)
}

func exprName(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return e.Sel.Name
	}
	return ""
}

// productionSource concatenates every non-test Go file of the module's
// production trees, excluding this package itself.
func productionSource(t *testing.T) string {
	t.Helper()
	self, err := filepath.Abs(".")
	require.NoError(t, err)
	root := self
	for {
		if _, err := os.Stat(filepath.Join(root, "go.mod")); err == nil {
			break
		}
		parent := filepath.Dir(root)
		require.NotEqual(t, parent, root, "go.mod not found above %s", self)
		root = parent
	}
	var b strings.Builder
	for _, dir := range []string{"api", "cmd", "pkg", "controller"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if p == self || d.Name() == "node_modules" || d.Name() == "testdata" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return nil
			}
			src, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			b.Write(src)
			b.WriteByte('\n')
			return nil
		})
		if os.IsNotExist(err) {
			continue
		}
		require.NoError(t, err)
	}
	return b.String()
}
