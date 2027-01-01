// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package repolint

// authz_matrix.go — the route × role × scope authorization-matrix
// coverage gate (coverage audit S5, gap 4; the #2562 class).
//
// #2562 shipped a cross-tenant MCP auto-apply hole because nothing
// enumerated "who may call this mutating route, against whose
// resources" — the one test that touched the surface asserted the
// vulnerable 201. The executable matrix lives in
// api/internal/server/authz_matrix_test.go and its declarative half in
// api/internal/server/testdata/authz_matrix.tsv: one row per mutating
// route naming its authorization class, from which the test derives the
// expected status for every actor × target cell.
//
// This check is the cheap, pre-commit half of that gate. It statically
// resolves every route registration in api/internal/server/router.go
// (gin Group prefixes followed through local variables and helper
// function parameters) and reddens when:
//
//  1. a mutating route (POST/PUT/PATCH/DELETE, including the mutating
//     methods an Any/Handle registration expands to) has no matrix row —
//     the "new route added without a row" failure;
//  2. a matrix row names a route the router no longer registers (a
//     stale row must be retired consciously, not left to rot);
//  3. a row is malformed: unknown class, duplicate (method, path), a
//     public/credential row with no justification, or a handler-scoped
//     row whose pin test does not exist;
//  4. a registration cannot be resolved statically (non-literal path or
//     group prefix) — the gate refuses to be blind rather than guess.
//
// The static resolver's fidelity is itself pinned by
// TestAuthzMatrix_StaticInventoryMatchesRuntime (server package), which
// diffs this file's inventory against gin's runtime route table — so a
// resolver bug cannot silently hide a route from the gate.

import (
	"bufio"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// AuthzRouterFile and AuthzMatrixFile are the repo-relative inputs.
const (
	AuthzRouterFile = "api/internal/server/router.go"
	AuthzMatrixFile = "api/internal/server/testdata/authz_matrix.tsv"
)

// AuthzClasses is the closed vocabulary of authorization classes. The
// executable semantics (expected status per actor × target) live in
// api/internal/server/authz_matrix_test.go; keep the two in sync.
var AuthzClasses = map[string]string{
	"public":         "no user credential: anyone may call (login, signup, reset). NOTE must justify.",
	"credential":     "authenticated by a non-user credential the handler/middleware verifies (webhook signature, pod/cluster/relay token). NOTE must name it.",
	"authed":         "user JWT required; acts on the caller's own scope only (no foreign target addressable in the path).",
	"handler-admin":  "user JWT required; the handler itself refuses non-platform-admins with 403 (no AdminGuard mount).",
	"handler-scoped": "user JWT required; a path/body target the gate does not check is scoped inside the handler. PIN must name the test that proves it.",
	"workspace":      "under /workspaces/:id — WorkspaceAccessMiddleware (creator, or org admin of the workspace's org).",
	"org-member":     "under /orgs/:id — OrgMemberGuard.",
	"org-admin":      "under /orgs/:id — OrgAdminGuard.",
	"platform-admin": "AdminGuard (platform role admin); non-admins get the existence-hiding 404.",
}

var authzMutatingMethods = map[string]bool{"POST": true, "PUT": true, "PATCH": true, "DELETE": true}

// ginAnyMethods mirrors gin's anyMethods (RouterGroup.Any).
var ginAnyMethods = []string{"GET", "POST", "PUT", "PATCH", "HEAD", "OPTIONS", "DELETE", "CONNECT", "TRACE"}

var ginRouteMethods = map[string]bool{
	"GET": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true,
	"HEAD": true, "OPTIONS": true, "Any": true, "Handle": true,
}

// RouteRegistration is one statically resolved route.
type RouteRegistration struct {
	Method string
	Path   string
	Pos    string // file:line of the registering call
}

// Key is "METHOD PATH".
func (r RouteRegistration) Key() string { return r.Method + " " + r.Path }

// StaticRoutes resolves every gin route registered in the Go source src.
// unresolved lists registrations whose method/path/prefix could not be
// determined statically (file:line + reason).
func StaticRoutes(filename string, src []byte) (routes []RouteRegistration, unresolved []string, err error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, src, 0)
	if err != nil {
		return nil, nil, err
	}
	consts := fileStringConsts(file)

	funcs := map[string]*ast.FuncDecl{}
	for _, d := range file.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil && fd.Body != nil {
			funcs[fd.Name.Name] = fd
		}
	}
	// ginParams[func] = ordered param objects (nil for non-gin params).
	// The environment is keyed by the identifier's declaration (declKey),
	// not its name: router.go reuses short names (`g`) in sibling blocks
	// for different groups, and a name-keyed environment would
	// cross-multiply their prefixes.
	ginParams := map[string][]declKey{}
	env := prefixEnv{}
	for name, fd := range funcs {
		var objs []declKey
		for _, f := range fd.Type.Params.List {
			kind := ginTypeKind(f.Type)
			if len(f.Names) == 0 {
				objs = append(objs, nil)
				continue
			}
			for _, id := range f.Names {
				k := identDecl(id)
				if kind == "" || k == nil {
					objs = append(objs, nil)
					continue
				}
				objs = append(objs, k)
				if kind == "engine" {
					env[k] = map[string]bool{"": true}
				}
			}
		}
		ginParams[name] = objs
	}

	// Fixpoint: local Group assignments and call-site parameter binding.
	for iter := 0; iter < 64; iter++ {
		changed := false
		for _, fd := range funcs {
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.AssignStmt:
					if len(x.Lhs) != len(x.Rhs) {
						return true
					}
					for i, lhs := range x.Lhs {
						id, ok := lhs.(*ast.Ident)
						if !ok || identDecl(id) == nil {
							continue
						}
						if addPrefixes(env, identDecl(id), exprPrefixes(x.Rhs[i], env, consts)) {
							changed = true
						}
					}
				case *ast.ValueSpec:
					for i, id := range x.Names {
						if i < len(x.Values) && identDecl(id) != nil {
							if addPrefixes(env, identDecl(id), exprPrefixes(x.Values[i], env, consts)) {
								changed = true
							}
						}
					}
				case *ast.CallExpr:
					callee, ok := x.Fun.(*ast.Ident)
					if !ok {
						return true
					}
					params, ok := ginParams[callee.Name]
					if !ok {
						return true
					}
					for i, po := range params {
						if po == nil || i >= len(x.Args) {
							continue
						}
						if addPrefixes(env, po, exprPrefixes(x.Args[i], env, consts)) {
							changed = true
						}
					}
				}
				return true
			})
		}
		if !changed {
			break
		}
	}

	seen := map[string]bool{}
	names := make([]string, 0, len(funcs))
	for n := range funcs {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		fd := funcs[name]
		var stack []ast.Node
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			if n == nil {
				stack = stack[:len(stack)-1]
				return false
			}
			stack = append(stack, n)
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || !ginRouteMethods[sel.Sel.Name] {
				return true
			}
			recv := exprPrefixes(sel.X, env, consts)
			if recv == nil {
				// Not a known gin router value: only flag the gin-specific
				// upper-case verbs (Handle/Any also exist on unrelated types).
				if sel.Sel.Name != "Handle" && sel.Sel.Name != "Any" {
					unresolved = append(unresolved, fmt.Sprintf("%s: %s on an unresolved router value", fset.Position(call.Pos()), sel.Sel.Name))
				}
				return true
			}
			pos := fset.Position(call.Pos())
			posStr := fmt.Sprintf("%s:%d", filepath.Base(pos.Filename), pos.Line)
			var methods []string
			pathIdx := 0
			switch sel.Sel.Name {
			case "Any":
				methods = ginAnyMethods
			case "Handle":
				if len(call.Args) < 3 {
					return true
				}
				pathIdx = 1
				methods = handleMethods(call.Args[0], stack, consts)
				if methods == nil {
					unresolved = append(unresolved, posStr+": Handle with a non-literal method")
					return true
				}
			default:
				methods = []string{sel.Sel.Name}
			}
			if len(call.Args) <= pathIdx {
				return true
			}
			rel, ok := stringValue(call.Args[pathIdx], consts)
			if !ok {
				unresolved = append(unresolved, posStr+": non-literal route path")
				return true
			}
			for p := range recv {
				full := ginJoinPaths(p, rel)
				for _, m := range methods {
					r := RouteRegistration{Method: m, Path: full, Pos: posStr}
					if !seen[r.Key()] {
						seen[r.Key()] = true
						routes = append(routes, r)
					}
				}
			}
			return true
		})
	}
	sort.Slice(routes, func(i, j int) bool { return routes[i].Key() < routes[j].Key() })
	return routes, unresolved, nil
}

func ginTypeKind(t ast.Expr) string {
	if st, ok := t.(*ast.StarExpr); ok {
		t = st.X
	}
	sel, ok := t.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok || pkg.Name != "gin" {
		return ""
	}
	switch sel.Sel.Name {
	case "Engine":
		return "engine"
	case "RouterGroup", "IRouter", "IRoutes":
		return "group"
	}
	return ""
}

// declKey identifies one declared variable (scope-correct, unlike its
// name). nil = unresolved.
type declKey any

// prefixEnv maps a declared router variable to its possible prefixes.
type prefixEnv map[declKey]map[string]bool

// identDecl returns the declaration identity of id. It uses the parser's
// own object resolution (go/parser resolves local identifiers to their
// declaring object without type information). That resolution is
// deprecated in favor of go/types, but go/types would need gin's
// export data to type-check router.go — far heavier than a pre-commit
// lint should be — and the identifiers resolved here are plain locals
// and parameters, where the parser's resolution is exact (the
// deprecation's caveat concerns composite-literal keys).
func identDecl(id *ast.Ident) declKey {
	if id.Obj == nil { //nolint:staticcheck // SA1019: see identDecl's doc comment
		return nil
	}
	return id.Obj //nolint:staticcheck // SA1019: see identDecl's doc comment
}

func addPrefixes(env prefixEnv, obj declKey, ps map[string]bool) bool {
	if len(ps) == 0 {
		return false
	}
	cur := env[obj]
	if cur == nil {
		cur = map[string]bool{}
		env[obj] = cur
	}
	changed := false
	for p := range ps {
		if !cur[p] {
			cur[p] = true
			changed = true
		}
	}
	return changed
}

// exprPrefixes resolves the set of absolute path prefixes a router-valued
// expression may carry; nil when the expression is not a known router.
func exprPrefixes(e ast.Expr, env prefixEnv, consts map[string]string) map[string]bool {
	switch x := e.(type) {
	case *ast.Ident:
		k := identDecl(x)
		if k == nil {
			return nil
		}
		return env[k]
	case *ast.ParenExpr:
		return exprPrefixes(x.X, env, consts)
	case *ast.CallExpr:
		sel, ok := x.Fun.(*ast.SelectorExpr)
		if !ok {
			return nil
		}
		if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "gin" && (sel.Sel.Name == "New" || sel.Sel.Name == "Default") {
			return map[string]bool{"": true}
		}
		if sel.Sel.Name != "Group" || len(x.Args) == 0 {
			return nil
		}
		base := exprPrefixes(sel.X, env, consts)
		if base == nil {
			return nil
		}
		rel, ok := stringValue(x.Args[0], consts)
		if !ok {
			return nil
		}
		out := map[string]bool{}
		for p := range base {
			out[ginJoinPaths(p, rel)] = true
		}
		return out
	}
	return nil
}

var httpMethodConsts = map[string]string{
	"MethodGet": "GET", "MethodPost": "POST", "MethodPut": "PUT", "MethodPatch": "PATCH",
	"MethodDelete": "DELETE", "MethodHead": "HEAD", "MethodOptions": "OPTIONS",
	"MethodConnect": "CONNECT", "MethodTrace": "TRACE",
}

func methodValue(e ast.Expr, consts map[string]string) (string, bool) {
	if sel, ok := e.(*ast.SelectorExpr); ok {
		if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "http" {
			m, ok := httpMethodConsts[sel.Sel.Name]
			return m, ok
		}
		return "", false
	}
	return stringValue(e, consts)
}

// handleMethods resolves Handle's method argument: a literal, an
// http.MethodX constant, or the value variable of an enclosing
// `for _, m := range []string{...}` over literals.
func handleMethods(arg ast.Expr, stack []ast.Node, consts map[string]string) []string {
	if m, ok := methodValue(arg, consts); ok {
		return []string{m}
	}
	id, ok := arg.(*ast.Ident)
	if !ok {
		return nil
	}
	for i := len(stack) - 1; i >= 0; i-- {
		rs, ok := stack[i].(*ast.RangeStmt)
		if !ok {
			continue
		}
		v, ok := rs.Value.(*ast.Ident)
		if !ok || v.Name != id.Name {
			continue
		}
		lit, ok := rs.X.(*ast.CompositeLit)
		if !ok {
			return nil
		}
		var out []string
		for _, el := range lit.Elts {
			m, ok := methodValue(el, consts)
			if !ok {
				return nil
			}
			out = append(out, m)
		}
		return out
	}
	return nil
}

func stringValue(e ast.Expr, consts map[string]string) (string, bool) {
	switch x := e.(type) {
	case *ast.BasicLit:
		if x.Kind != token.STRING {
			return "", false
		}
		s, err := strconv.Unquote(x.Value)
		return s, err == nil
	case *ast.Ident:
		s, ok := consts[x.Name]
		return s, ok
	}
	return "", false
}

func fileStringConsts(f *ast.File) map[string]string {
	out := map[string]string{}
	for _, d := range f.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			continue
		}
		for _, sp := range gd.Specs {
			vs, ok := sp.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, n := range vs.Names {
				if i < len(vs.Values) {
					if bl, ok := vs.Values[i].(*ast.BasicLit); ok && bl.Kind == token.STRING {
						if s, err := strconv.Unquote(bl.Value); err == nil {
							out[n.Name] = s
						}
					}
				}
			}
		}
	}
	return out
}

// ginJoinPaths mirrors gin's joinPaths (gin/utils.go).
func ginJoinPaths(absolutePath, relativePath string) string {
	if relativePath == "" {
		return absolutePath
	}
	finalPath := path.Join(absolutePath, relativePath)
	if strings.HasSuffix(relativePath, "/") && !strings.HasSuffix(finalPath, "/") {
		return finalPath + "/"
	}
	return finalPath
}

// AuthzMatrixRow is one declarative matrix row.
type AuthzMatrixRow struct {
	Method string
	Path   string
	Class  string
	Pin    string // "file_test.go:TestName" for handler-scoped rows ("-" otherwise)
	Note   string
	Line   int
}

// Key is "METHOD PATH".
func (r AuthzMatrixRow) Key() string { return r.Method + " " + r.Path }

// ParseAuthzMatrix reads the TSV: METHOD<TAB>PATH<TAB>CLASS<TAB>PIN<TAB>NOTE.
// Blank lines and lines starting with '#' are ignored.
func ParseAuthzMatrix(r io.Reader) ([]AuthzMatrixRow, error) {
	var rows []AuthzMatrixRow
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	ln := 0
	for sc.Scan() {
		ln++
		line := strings.TrimRight(sc.Text(), "\r")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) < 4 {
			return nil, fmt.Errorf("line %d: want METHOD<TAB>PATH<TAB>CLASS<TAB>PIN[<TAB>NOTE], got %d field(s)", ln, len(f))
		}
		row := AuthzMatrixRow{Method: f[0], Path: f[1], Class: f[2], Pin: f[3], Line: ln}
		if len(f) > 4 {
			row.Note = strings.Join(f[4:], "\t")
		}
		rows = append(rows, row)
	}
	return rows, sc.Err()
}

// AuthzMatrixReport is the gate's result.
type AuthzMatrixReport struct {
	Routes     int
	Rows       int
	Missing    []string // mutating routes with no row
	Stale      []string // rows naming no registered route
	Invalid    []string // malformed rows
	Unresolved []string // registrations the resolver could not see
	Gaps       int      // handler-scoped rows whose foreign-target cell is a ledgered gap
}

// OK reports whether the gate passes.
func (r AuthzMatrixReport) OK() bool {
	return len(r.Missing)+len(r.Stale)+len(r.Invalid)+len(r.Unresolved) == 0
}

func (r AuthzMatrixReport) String() string {
	if r.OK() {
		return fmt.Sprintf("authz matrix: %d mutating route(s), every one has a row (%d handler-scoped row(s) carry a ledgered PIN gap)", r.Routes, r.Gaps)
	}
	var b strings.Builder
	section := func(title string, items []string) {
		if len(items) == 0 {
			return
		}
		fmt.Fprintf(&b, "  %s (%d):\n", title, len(items))
		for _, it := range items {
			fmt.Fprintf(&b, "    - %s\n", it)
		}
	}
	section("mutating route(s) with no authz-matrix row", r.Missing)
	section("stale matrix row(s) naming no registered route", r.Stale)
	section("invalid matrix row(s)", r.Invalid)
	section("route registration(s) the static resolver cannot see", r.Unresolved)
	fmt.Fprintf(&b, "  Fix: add/retire rows in %s (METHOD<TAB>PATH<TAB>CLASS<TAB>PIN<TAB>NOTE);\n", AuthzMatrixFile)
	b.WriteString("  classes: ")
	cls := make([]string, 0, len(AuthzClasses))
	for c := range AuthzClasses {
		cls = append(cls, c)
	}
	sort.Strings(cls)
	b.WriteString(strings.Join(cls, ", "))
	b.WriteString(".\n  The cells are executed by api/internal/server/authz_matrix_test.go.\n")
	return b.String()
}

var pinRe = regexp.MustCompile(`^([A-Za-z0-9_./-]+_test\.go):(Test[A-Za-z0-9_]+)$`)

// AuthzMatrixCheck runs the gate against the repository at root.
func AuthzMatrixCheck(root string) (AuthzMatrixReport, error) {
	var rep AuthzMatrixReport
	src, err := os.ReadFile(filepath.Join(root, AuthzRouterFile))
	if err != nil {
		return rep, err
	}
	routes, unresolved, err := StaticRoutes(AuthzRouterFile, src)
	if err != nil {
		return rep, fmt.Errorf("parse %s: %w", AuthzRouterFile, err)
	}
	rep.Unresolved = unresolved
	mf, err := os.Open(filepath.Join(root, AuthzMatrixFile))
	if err != nil {
		return rep, err
	}
	defer func() { _ = mf.Close() }()
	rows, err := ParseAuthzMatrix(mf)
	if err != nil {
		return rep, fmt.Errorf("%s: %w", AuthzMatrixFile, err)
	}
	rep.Rows = len(rows)
	return checkAuthzMatrix(root, routes, rows, rep), nil
}

func checkAuthzMatrix(root string, routes []RouteRegistration, rows []AuthzMatrixRow, rep AuthzMatrixReport) AuthzMatrixReport {
	registered := map[string]RouteRegistration{}
	for _, r := range routes {
		if authzMutatingMethods[r.Method] {
			registered[r.Key()] = r
		}
	}
	rep.Routes = len(registered)
	byKey := map[string]AuthzMatrixRow{}
	for _, row := range rows {
		where := fmt.Sprintf("%s:%d %s", AuthzMatrixFile, row.Line, row.Key())
		if prev, dup := byKey[row.Key()]; dup {
			rep.Invalid = append(rep.Invalid, fmt.Sprintf("%s: duplicate of line %d", where, prev.Line))
			continue
		}
		byKey[row.Key()] = row
		if !authzMutatingMethods[row.Method] {
			rep.Invalid = append(rep.Invalid, where+": method must be POST/PUT/PATCH/DELETE")
		}
		if _, ok := AuthzClasses[row.Class]; !ok {
			rep.Invalid = append(rep.Invalid, fmt.Sprintf("%s: unknown class %q", where, row.Class))
		}
		if (row.Class == "public" || row.Class == "credential") && strings.TrimSpace(row.Note) == "" {
			rep.Invalid = append(rep.Invalid, where+": a "+row.Class+" row must justify itself in NOTE")
		}
		switch row.Pin {
		case "gap":
			// A ledgered gap: the handler's scope check exists (or is
			// claimed) but no test proves the foreign-target cell yet.
			// Visible, counted, and justified — never silent.
			if row.Class != "handler-scoped" {
				rep.Invalid = append(rep.Invalid, where+": PIN gap is only meaningful on a handler-scoped row")
			} else if strings.TrimSpace(row.Note) == "" {
				rep.Invalid = append(rep.Invalid, where+": a PIN gap row must say in NOTE where the scope is enforced")
			}
			rep.Gaps++
		case "-", "":
			if row.Class == "handler-scoped" {
				rep.Invalid = append(rep.Invalid, where+": a handler-scoped row needs a PIN test (or a ledgered gap)")
			}
		default:
			if msg := checkAuthzPin(root, row.Pin); msg != "" {
				rep.Invalid = append(rep.Invalid, where+": "+msg)
			}
		}
		if msg := authzPathClassMismatch(row); msg != "" {
			rep.Invalid = append(rep.Invalid, where+": "+msg)
		}
		if _, ok := registered[row.Key()]; !ok && authzMutatingMethods[row.Method] {
			rep.Stale = append(rep.Stale, where)
		}
	}
	for k, r := range registered {
		if _, ok := byKey[k]; !ok {
			rep.Missing = append(rep.Missing, fmt.Sprintf("%-60s (%s)", k, r.Pos))
		}
	}
	sort.Strings(rep.Missing)
	sort.Strings(rep.Stale)
	return rep
}

// authzPathClassMismatch enforces the structural invariants a row's
// class cannot contradict: the path prefix decides which guard the
// router mounts, so a row may not claim a weaker class than its mount
// point (e.g. an /admin/ route classed "authed").
func authzPathClassMismatch(row AuthzMatrixRow) string {
	p, c := row.Path, row.Class
	switch {
	case strings.HasPrefix(p, "/api/v1/admin/"):
		if c != "platform-admin" {
			return "an /api/v1/admin/ route must be class platform-admin"
		}
	case strings.HasPrefix(p, "/api/v1/workspaces/:id"):
		if c != "workspace" {
			return "a /api/v1/workspaces/:id route must be class workspace"
		}
	case strings.HasPrefix(p, "/api/v1/orgs/:id"):
		if c != "org-member" && c != "org-admin" {
			return "a /api/v1/orgs/:id route must be class org-member or org-admin"
		}
	case strings.HasPrefix(p, "/internal/"):
		if c != "credential" {
			return "an /internal/ route must be class credential"
		}
	default:
		if c == "platform-admin" || c == "workspace" || c == "org-member" || c == "org-admin" {
			// Guarded classes outside their mount point: the cell
			// semantics (target substitution) would not exercise them.
			return fmt.Sprintf("class %s is only valid under its mount prefix", c)
		}
	}
	return ""
}

// checkAuthzPin verifies a "path_test.go:TestName" pin names a test
// function (or test-suite method) that exists. The path is repo-relative.
func checkAuthzPin(root, pin string) string {
	m := pinRe.FindStringSubmatch(pin)
	if m == nil {
		return fmt.Sprintf("PIN %q must be <repo-relative path>_test.go:TestName", pin)
	}
	b, err := os.ReadFile(filepath.Join(root, m[1]))
	if err != nil {
		return fmt.Sprintf("PIN file %s not found", m[1])
	}
	// A top-level test, or a suite method (func (s *Suite) TestX() — run
	// by the suite's own Test entrypoint, e.g. pkg/board's TestBoardSuite).
	body := string(b)
	if !strings.Contains(body, "func "+m[2]+"(") && !regexp.MustCompile(`func \([^)]*\) `+m[2]+`\(`).MatchString(body) {
		return fmt.Sprintf("PIN test %s not found in %s", m[2], m[1])
	}
	return ""
}
