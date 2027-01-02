// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package txacquire is a go/analysis analyzer that flags a pgxpool
// connection acquire reachable while a pgx.Tx begun from a pool is
// still live — the issue #2535 double-acquire class.
//
// The #2535 deadlock: stampLadderNudgeTx held a board-pool transaction
// (s.store.pool.Begin) while nudgeOrdinalAnchorTx, inside it, reached
// ladderV3Active -> PresenceStore.ChannelState -> s.pool.QueryRow — a
// SECOND connection from the identical pool. With N concurrent holders
// >= MaxConns every goroutine waits on a slot no goroutine can free.
// #2537 found three more instances in rc1Reclaims' sweep transaction.
// Every one of them is a call made while a transaction is open whose
// callee (transitively) acquires from a pool instead of riding the
// open transaction.
//
// What counts as an acquire (an "acquiring call"):
//
//  1. a method in poolMethods on a *pgxpool.Pool value;
//  2. a static call to a function whose summary says it acquires
//     (computed to a fixpoint inside the package, exported as an
//     analysis.Fact across packages);
//  3. a static call that passes a pool-backed value (a *pgxpool.Pool,
//     a poolQ-style adapter literal, or the result of a function that
//     returns one — e.g. board's s.q()) to a parameter the callee
//     queries through;
//  4. an interface method call in poolMethods on a pool-backed value.
//
// What counts as a live transaction (a "tx region"):
//
//   - the whole body of a function or closure with a pgx.Tx parameter;
//   - in a function body, from `tx, … := <acquiring call returning
//     pgx.Tx>` up to the LAST non-deferred tx.Commit/tx.Rollback on
//     that variable (or the end of the function when there is none).
//
// Every acquiring call inside a tx region is reported. A call can be
// waived with a `//txacquire:allow <reason>` comment on the same line
// or the line above; the reason is mandatory.
//
// The analysis is deliberately conservative where it is cheap to be
// (closures count toward the enclosing function's summary) and blind
// where precision would need a full call graph (dynamic calls through
// function values and non-pool interfaces are not followed).
package txacquire

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"sort"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/types/typeutil"
)

const (
	pgxPath     = "github.com/jackc/pgx/v5"
	pgxpoolPath = "github.com/jackc/pgx/v5/pgxpool"
	allowMarker = "//txacquire:allow"
)

// poolMethods are the *pgxpool.Pool (and Queryer-style interface)
// methods that take a connection from the pool.
var poolMethods = map[string]bool{
	"Query": true, "QueryRow": true, "Exec": true,
	"Begin": true, "BeginTx": true,
	"Acquire": true, "AcquireFunc": true, "AcquireAllIdle": true,
	"SendBatch": true, "CopyFrom": true,
}

// Analyzer is the txacquire analyzer.
var Analyzer = &analysis.Analyzer{
	Name:      "txacquire",
	Doc:       "flags pgxpool acquires reachable while a pgx.Tx from a pool is live (#2535 double-acquire deadlock class)",
	Run:       run,
	FactTypes: []analysis.Fact{new(funcFact)},
}

// funcFact is a function's acquire summary.
type funcFact struct {
	// Acquires: calling the function takes a pool connection whatever
	// its arguments are. Via names the first acquiring step found.
	Acquires bool
	Via      string
	// ParamAcquires: parameter indexes the function queries through —
	// a pool-backed argument there makes the call acquiring.
	ParamAcquires []int
	// ReturnsPool: the function returns a pool-backed value (board's
	// s.q() returning poolQ{pool}).
	ReturnsPool bool
	// CommitsParams: pgx.Tx parameter indexes the function commits or
	// rolls back (non-deferred) — board's commitPublishing. A call
	// handing it a live tx ends that tx's region.
	CommitsParams []int
}

func (*funcFact) AFact() {}

func (f *funcFact) String() string {
	var parts []string
	if f.Acquires {
		parts = append(parts, "acquires")
	}
	if len(f.ParamAcquires) > 0 {
		parts = append(parts, fmt.Sprintf("queries-via-params%v", f.ParamAcquires))
	}
	if f.ReturnsPool {
		parts = append(parts, "returns-pool")
	}
	if len(f.CommitsParams) > 0 {
		parts = append(parts, fmt.Sprintf("commits-params%v", f.CommitsParams))
	}
	return strings.Join(parts, " ")
}

func (f *funcFact) equal(o *funcFact) bool {
	if f.Acquires != o.Acquires || f.ReturnsPool != o.ReturnsPool || len(f.ParamAcquires) != len(o.ParamAcquires) || len(f.CommitsParams) != len(o.CommitsParams) {
		return false
	}
	for i := range f.CommitsParams {
		if f.CommitsParams[i] != o.CommitsParams[i] {
			return false
		}
	}
	for i := range f.ParamAcquires {
		if f.ParamAcquires[i] != o.ParamAcquires[i] {
			return false
		}
	}
	return true
}

// fnBody is one analyzed function: a FuncDecl, with every nested
// closure folded into its summary.
type fnBody struct {
	obj  *types.Func
	decl *ast.FuncDecl
}

type state struct {
	pass     *analysis.Pass
	local    map[*types.Func]*funcFact
	reported map[token.Pos]bool
}

func run(pass *analysis.Pass) (any, error) {
	st := &state{pass: pass, local: map[*types.Func]*funcFact{}, reported: map[token.Pos]bool{}}
	var fns []fnBody
	for _, f := range pass.Files {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			obj, _ := pass.TypesInfo.Defs[fd.Name].(*types.Func)
			if obj == nil {
				continue
			}
			fns = append(fns, fnBody{obj: obj, decl: fd})
			st.local[obj] = &funcFact{}
		}
	}

	// Fixpoint over the package's own functions (summaries only grow).
	for changed := true; changed; {
		changed = false
		for _, fn := range fns {
			nf := st.summarize(fn)
			if !nf.equal(st.local[fn.obj]) {
				st.local[fn.obj] = nf
				changed = true
			}
		}
	}
	// Only exported functions can be called from another package, so
	// only their summaries are exported as facts.
	for _, fn := range fns {
		if !fn.obj.Exported() {
			continue
		}
		f := st.local[fn.obj]
		if f.Acquires || f.ReturnsPool || len(f.ParamAcquires) > 0 || len(f.CommitsParams) > 0 {
			pass.ExportObjectFact(fn.obj, f)
		}
	}

	for _, f := range pass.Files {
		allowed := allowLines(pass.Fset, f)
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			st.check(fd.Type, fd.Body, allowed)
		}
	}
	return nil, nil
}

// fact returns the summary for a callee: local (in-progress) for this
// package, imported for dependencies, nil when unknown.
func (st *state) fact(fn *types.Func) *funcFact {
	if fn == nil {
		return nil
	}
	fn = fn.Origin()
	if f, ok := st.local[fn]; ok {
		return f
	}
	var f funcFact
	if st.pass.ImportObjectFact(fn, &f) {
		return &f
	}
	return nil
}

// ---- type predicates ---------------------------------------------------

func isNamed(t types.Type, path, name string) bool {
	t = types.Unalias(t)
	if p, ok := t.(*types.Pointer); ok {
		t = types.Unalias(p.Elem())
	}
	n, ok := t.(*types.Named)
	if !ok || n.Obj().Pkg() == nil {
		return false
	}
	return n.Obj().Pkg().Path() == path && n.Obj().Name() == name
}

func isPool(t types.Type) bool { return t != nil && isNamed(t, pgxpoolPath, "Pool") }
func isTx(t types.Type) bool   { return t != nil && isNamed(t, pgxPath, "Tx") }

// isPoolAdapter: a struct type with a *pgxpool.Pool field (board's
// poolQ). A literal of it is pool-backed.
func isPoolAdapter(t types.Type) bool {
	t = types.Unalias(t)
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	s, ok := t.Underlying().(*types.Struct)
	if !ok {
		return false
	}
	for i := 0; i < s.NumFields(); i++ {
		if isPool(s.Field(i).Type()) {
			return true
		}
	}
	return false
}

// ---- summaries ---------------------------------------------------------

// poolVars computes the function's local variables that hold a
// pool-backed value (assigned from one anywhere in the body).
func (st *state) poolVars(body ast.Node) map[types.Object]bool {
	info := st.pass.TypesInfo
	vars := map[types.Object]bool{}
	for changed := true; changed; {
		changed = false
		ast.Inspect(body, func(n ast.Node) bool {
			switch a := n.(type) {
			case *ast.AssignStmt:
				if len(a.Lhs) != len(a.Rhs) {
					return true
				}
				for i, l := range a.Lhs {
					id, ok := l.(*ast.Ident)
					if !ok {
						continue
					}
					obj := info.ObjectOf(id)
					if obj == nil || vars[obj] {
						continue
					}
					if st.poolBacked(a.Rhs[i], vars) {
						vars[obj] = true
						changed = true
					}
				}
			case *ast.ValueSpec:
				for i, id := range a.Names {
					if i >= len(a.Values) {
						break
					}
					obj := info.ObjectOf(id)
					if obj != nil && !vars[obj] && st.poolBacked(a.Values[i], vars) {
						vars[obj] = true
						changed = true
					}
				}
			}
			return true
		})
	}
	return vars
}

// poolBacked: the expression's value acquires from a pool when queried.
func (st *state) poolBacked(e ast.Expr, vars map[types.Object]bool) bool {
	info := st.pass.TypesInfo
	e = ast.Unparen(e)
	if isPool(info.TypeOf(e)) {
		return true
	}
	switch x := e.(type) {
	case *ast.CompositeLit:
		return isPoolAdapter(info.TypeOf(x))
	case *ast.UnaryExpr:
		if x.Op == token.AND {
			return st.poolBacked(x.X, vars)
		}
	case *ast.Ident:
		if obj := info.ObjectOf(x); obj != nil && vars[obj] {
			return true
		}
	case *ast.CallExpr:
		if f := st.fact(typeutil.StaticCallee(info, x)); f != nil && f.ReturnsPool {
			return true
		}
		// A conversion to an interface keeps the operand's backing.
		if tv, ok := info.Types[x.Fun]; ok && tv.IsType() && len(x.Args) == 1 {
			return st.poolBacked(x.Args[0], vars)
		}
	}
	return false
}

// paramIndex maps a function's parameter objects to their indexes.
func paramIndex(info *types.Info, ft *ast.FuncType) map[types.Object]int {
	out := map[types.Object]int{}
	if ft == nil || ft.Params == nil {
		return out
	}
	i := 0
	for _, fld := range ft.Params.List {
		if len(fld.Names) == 0 {
			i++
			continue
		}
		for _, n := range fld.Names {
			if obj := info.ObjectOf(n); obj != nil {
				out[obj] = i
			}
			i++
		}
	}
	return out
}

// acquireStep classifies one call. via is non-empty when the call
// acquires; viaParams lists the CURRENT function's parameters the call
// queries through (only meaningful while summarizing).
func (st *state) acquireStep(call *ast.CallExpr, vars map[types.Object]bool, params map[types.Object]int) (via string, viaParams []int) {
	info := st.pass.TypesInfo
	if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok && poolMethods[sel.Sel.Name] {
		recvT := info.TypeOf(sel.X)
		if isPool(recvT) {
			return "pool." + sel.Sel.Name, nil
		}
		if s := info.Selections[sel]; s != nil && types.IsInterface(s.Recv()) {
			if st.poolBacked(sel.X, vars) {
				return "pool-backed " + exprString(sel.X) + "." + sel.Sel.Name, nil
			}
			if id, ok := ast.Unparen(sel.X).(*ast.Ident); ok {
				if i, ok := params[info.ObjectOf(id)]; ok {
					viaParams = append(viaParams, i)
				}
			}
			return "", viaParams
		}
	}
	callee := typeutil.StaticCallee(info, call)
	f := st.fact(callee)
	if f == nil {
		return "", nil
	}
	name := calleeName(callee)
	if f.Acquires {
		if f.Via != "" {
			return name + " → " + f.Via, nil
		}
		return name, nil
	}
	for _, pi := range f.ParamAcquires {
		if pi >= len(call.Args) {
			continue
		}
		arg := call.Args[pi]
		if st.poolBacked(arg, vars) {
			return name + " (pool-backed " + exprString(arg) + " as a Queryer)", nil
		}
		if id, ok := ast.Unparen(arg).(*ast.Ident); ok {
			if i, ok := params[info.ObjectOf(id)]; ok {
				viaParams = append(viaParams, i)
			}
		}
	}
	return "", viaParams
}

func (st *state) summarize(fn fnBody) *funcFact {
	info := st.pass.TypesInfo
	vars := st.poolVars(fn.decl.Body)
	params := paramIndex(info, fn.decl.Type)
	out := &funcFact{}
	pset := map[int]bool{}
	cset := map[int]bool{}
	ast.Inspect(fn.decl.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.DeferStmt, *ast.FuncLit:
			// Deferred / closure commits are not the caller-visible
			// "this call ends your transaction" shape; still scan the
			// subtree for acquires.
			ast.Inspect(x, func(m ast.Node) bool {
				if c, ok := m.(*ast.CallExpr); ok {
					if via, vp := st.acquireStep(c, vars, params); via != "" && !out.Acquires {
						out.Acquires, out.Via = true, via
					} else {
						for _, p := range vp {
							pset[p] = true
						}
					}
				}
				if r, ok := m.(*ast.ReturnStmt); ok {
					for _, e := range r.Results {
						if st.poolBacked(e, vars) {
							out.ReturnsPool = true
						}
					}
				}
				return true
			})
			return false
		case *ast.CallExpr:
			for _, p := range st.commitsParams(x, params) {
				cset[p] = true
			}
			via, vp := st.acquireStep(x, vars, params)
			if via != "" && !out.Acquires {
				out.Acquires = true
				out.Via = via
			}
			for _, p := range vp {
				pset[p] = true
			}
		case *ast.ReturnStmt:
			for _, r := range x.Results {
				if st.poolBacked(r, vars) {
					out.ReturnsPool = true
				}
			}
		}
		return true
	})
	for p := range pset {
		out.ParamAcquires = append(out.ParamAcquires, p)
	}
	sort.Ints(out.ParamAcquires)
	for p := range cset {
		out.CommitsParams = append(out.CommitsParams, p)
	}
	sort.Ints(out.CommitsParams)
	return out
}

// commitsParams: the current function's pgx.Tx parameters this call
// commits/rolls back, directly or through a CommitsParams callee.
func (st *state) commitsParams(call *ast.CallExpr, params map[types.Object]int) []int {
	info := st.pass.TypesInfo
	var out []int
	paramOf := func(e ast.Expr) (int, bool) {
		id, ok := ast.Unparen(e).(*ast.Ident)
		if !ok {
			return 0, false
		}
		obj := info.ObjectOf(id)
		if obj == nil || !isTx(obj.Type()) {
			return 0, false
		}
		i, ok := params[obj]
		return i, ok
	}
	if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok && (sel.Sel.Name == "Commit" || sel.Sel.Name == "Rollback") {
		if i, ok := paramOf(sel.X); ok {
			out = append(out, i)
		}
	}
	if f := st.fact(typeutil.StaticCallee(info, call)); f != nil {
		for _, pi := range f.CommitsParams {
			if pi < len(call.Args) {
				if i, ok := paramOf(call.Args[pi]); ok {
					out = append(out, i)
				}
			}
		}
	}
	return out
}

// handsTxDown: the call passes a live transaction to a pgx.Tx-typed
// parameter of a function declared in this package. That callee is
// walked with its own whole-body tx region (its pgx.Tx parameter), so
// any acquire it makes is reported once, at its root, instead of at
// every caller up the chain. A live tx handed to a parameter of any
// OTHER type (e.g. `any`) opens no region in the callee, so the caller
// site must still be reported.
func (w *walker) handsTxDown(call *ast.CallExpr, live liveSet) bool {
	info := w.st.pass.TypesInfo
	callee := typeutil.StaticCallee(info, call)
	if callee == nil || callee.Pkg() != w.st.pass.Pkg {
		return false
	}
	sig, ok := callee.Type().(*types.Signature)
	if !ok {
		return false
	}
	params := sig.Params()
	for i, a := range call.Args {
		id, ok := ast.Unparen(a).(*ast.Ident)
		if !ok {
			continue
		}
		if _, isLive := live[info.ObjectOf(id)]; !isLive {
			continue
		}
		var pt types.Type
		switch {
		case i < params.Len()-1 || (i == params.Len()-1 && !sig.Variadic()):
			pt = params.At(i).Type()
		case sig.Variadic() && params.Len() > 0:
			if sl, ok := params.At(params.Len() - 1).Type().(*types.Slice); ok {
				pt = sl.Elem()
			}
		}
		if pt != nil && isTx(pt) {
			return true
		}
	}
	return false
}

// ---- regions + reporting -----------------------------------------------

// liveSet maps each live transaction variable to its description.
type liveSet map[types.Object]string

func (l liveSet) clone() liveSet {
	out := make(liveSet, len(l))
	for k, v := range l {
		out[k] = v
	}
	return out
}

// walker reports acquiring calls made while a transaction is live.
// Liveness is statement-ordered: a transaction opens after the
// statement that begins it, and a statement whose own header commits
// or rolls it back (directly, or by handing it to a helper that does —
// board's commitPublishing) closes it for every LATER statement in that
// block (and for the statement's own nested blocks). A commit nested
// inside a sub-block (an error-branch Rollback) closes it only there.
type walker struct {
	st      *state
	vars    map[types.Object]bool
	allowed map[int]bool
}

// check walks one function body. ft's pgx.Tx parameters are live from
// the first statement.
func (st *state) check(ft *ast.FuncType, body *ast.BlockStmt, allowed map[int]bool) {
	w := &walker{st: st, vars: st.poolVars(body), allowed: allowed}
	live := liveSet{}
	w.addTxParams(ft, live)
	w.block(body.List, live)
}

func (w *walker) addTxParams(ft *ast.FuncType, live liveSet) {
	if ft == nil || ft.Params == nil {
		return
	}
	info := w.st.pass.TypesInfo
	for _, fld := range ft.Params.List {
		if !isTx(info.TypeOf(fld.Type)) {
			continue
		}
		for _, n := range fld.Names {
			if obj := info.ObjectOf(n); obj != nil {
				live[obj] = "pgx.Tx parameter " + n.Name
			}
		}
	}
}

// block walks a statement list. It returns the transactions ended on
// every path that falls out of the block, and whether the block never
// falls through (ends in return/branch/panic).
func (w *walker) block(stmts []ast.Stmt, live liveSet) (map[types.Object]bool, bool) {
	live = live.clone()
	ended := map[types.Object]bool{}
	for _, s := range stmts {
		for _, o := range w.stmt(s, live) {
			delete(live, o)
			ended[o] = true
		}
		for _, o := range w.begins(s) {
			live[o] = fmt.Sprintf("pgx.Tx %s (begun at line %d)", o.Name(), w.st.pass.Fset.Position(s.Pos()).Line)
		}
	}
	return ended, len(stmts) > 0 && terminates(stmts[len(stmts)-1])
}

func terminates(s ast.Stmt) bool {
	switch x := s.(type) {
	case *ast.ReturnStmt, *ast.BranchStmt:
		return true
	case *ast.ExprStmt:
		if c, ok := x.X.(*ast.CallExpr); ok {
			if id, ok := c.Fun.(*ast.Ident); ok && id.Name == "panic" {
				return true
			}
		}
	case *ast.BlockStmt:
		return len(x.List) > 0 && terminates(x.List[len(x.List)-1])
	}
	return false
}

// stmt processes one statement: its header expressions, then its
// nested blocks. Returns the transactions its header ended.
func (w *walker) stmt(s ast.Stmt, live liveSet) []types.Object {
	var headers []ast.Node
	var blocks [][]ast.Stmt
	switch x := s.(type) {
	case *ast.DeferStmt:
		return nil // runs at return: liveness at that point is unknowable here
	case *ast.BlockStmt:
		e, _ := w.block(x.List, live)
		var out []types.Object
		for o := range e {
			out = append(out, o)
		}
		return out
	case *ast.LabeledStmt:
		return w.stmt(x.Stmt, live)
	case *ast.IfStmt:
		headers = append(headers, x.Init, x.Cond)
		blocks = append(blocks, x.Body.List)
		if x.Else != nil {
			blocks = append(blocks, []ast.Stmt{x.Else})
		}
	case *ast.ForStmt:
		headers = append(headers, x.Init, x.Cond, x.Post)
		blocks = append(blocks, x.Body.List)
	case *ast.RangeStmt:
		headers = append(headers, x.X)
		blocks = append(blocks, x.Body.List)
	case *ast.SwitchStmt:
		headers = append(headers, x.Init, x.Tag)
		for _, c := range x.Body.List {
			cc := c.(*ast.CaseClause)
			for _, e := range cc.List {
				headers = append(headers, e)
			}
			blocks = append(blocks, cc.Body)
		}
	case *ast.TypeSwitchStmt:
		headers = append(headers, x.Init, x.Assign)
		for _, c := range x.Body.List {
			blocks = append(blocks, c.(*ast.CaseClause).Body)
		}
	case *ast.SelectStmt:
		for _, c := range x.Body.List {
			cc := c.(*ast.CommClause)
			headers = append(headers, cc.Comm)
			blocks = append(blocks, cc.Body)
		}
	default:
		headers = append(headers, s)
	}

	var ended []types.Object
	for _, h := range headers {
		if h == nil || (isNilNode(h)) {
			continue
		}
		ended = append(ended, w.expr(h, live)...)
	}
	inner := live
	if len(ended) > 0 {
		inner = live.clone()
		for _, o := range ended {
			delete(inner, o)
		}
	}
	if ifs, ok := s.(*ast.IfStmt); ok && ifs.Else != nil {
		// Both arms end the transaction (or never fall through): it is
		// over for every later statement — `if x { commitPublishing }
		// else { tx.Commit }`.
		bEnd, bTerm := w.block(blocks[0], inner)
		eEnd, eTerm := w.block(blocks[1], inner)
		for o := range inner {
			if (bTerm || bEnd[o]) && (eTerm || eEnd[o]) && (!bTerm || !eTerm) {
				ended = append(ended, o)
			}
		}
		return ended
	}
	for _, b := range blocks {
		w.block(b, inner)
	}
	return ended
}

func isNilNode(n ast.Node) bool {
	switch v := n.(type) {
	case ast.Stmt:
		return v == nil
	case ast.Expr:
		return v == nil
	}
	return false
}

// expr visits the calls in a statement header (closures included — a
// closure built or run inside a live region may run while it is held)
// and returns the transactions those calls end.
func (w *walker) expr(n ast.Node, live liveSet) []types.Object {
	var ended []types.Object
	ast.Inspect(n, func(m ast.Node) bool {
		switch x := m.(type) {
		case *ast.FuncLit:
			inner := live.clone()
			w.addTxParams(x.Type, inner)
			w.block(x.Body.List, inner)
			return false
		case *ast.CallExpr:
			if objs := w.ends(x, live); len(objs) > 0 {
				ended = append(ended, objs...)
				return true // the ending call itself is not reported
			}
			if len(live) > 0 {
				w.report(x, live)
			}
		}
		return true
	})
	return ended
}

// ends reports which live transactions a call commits/rolls back.
func (w *walker) ends(call *ast.CallExpr, live liveSet) []types.Object {
	info := w.st.pass.TypesInfo
	var out []types.Object
	if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok && (sel.Sel.Name == "Commit" || sel.Sel.Name == "Rollback") {
		if id, ok := ast.Unparen(sel.X).(*ast.Ident); ok {
			if obj := info.ObjectOf(id); obj != nil {
				if _, isLive := live[obj]; isLive {
					out = append(out, obj)
				}
			}
		}
	}
	if f := w.st.fact(typeutil.StaticCallee(info, call)); f != nil {
		for _, pi := range f.CommitsParams {
			if pi >= len(call.Args) {
				continue
			}
			if id, ok := ast.Unparen(call.Args[pi]).(*ast.Ident); ok {
				if obj := info.ObjectOf(id); obj != nil {
					if _, isLive := live[obj]; isLive {
						out = append(out, obj)
					}
				}
			}
		}
	}
	return out
}

// begins returns the transaction variables a statement opens:
// `tx, err := <acquiring call>` with tx of type pgx.Tx.
func (w *walker) begins(s ast.Stmt) []types.Object {
	a, ok := s.(*ast.AssignStmt)
	if !ok || len(a.Rhs) != 1 {
		return nil
	}
	call, ok := ast.Unparen(a.Rhs[0]).(*ast.CallExpr)
	if !ok {
		return nil
	}
	info := w.st.pass.TypesInfo
	var out []types.Object
	for _, l := range a.Lhs {
		id, ok := l.(*ast.Ident)
		if !ok || id.Name == "_" {
			continue
		}
		obj := info.ObjectOf(id)
		if obj == nil || !isTx(obj.Type()) {
			continue
		}
		if via, _ := w.st.acquireStep(call, w.vars, nil); via != "" {
			out = append(out, obj)
		}
	}
	return out
}

func (w *walker) report(call *ast.CallExpr, live liveSet) {
	if w.st.reported[call.Pos()] || w.handsTxDown(call, live) {
		return
	}
	via, _ := w.st.acquireStep(call, w.vars, nil)
	if via == "" {
		return
	}
	line := w.st.pass.Fset.Position(call.Pos()).Line
	if w.allowed[line] || w.allowed[line-1] {
		return
	}
	// Name one live transaction deterministically.
	var names []string
	for _, d := range live {
		names = append(names, d)
	}
	sort.Strings(names)
	w.st.reported[call.Pos()] = true
	w.st.pass.Reportf(call.Pos(),
		"pool acquire while %s is live: %s takes a second connection from the pool; ride the open transaction instead (txQ{tx}) — #2535 double-acquire deadlock",
		names[0], via)
}

// allowLines returns the lines carrying a `//txacquire:allow <reason>`
// waiver (a bare marker without a reason does not waive).
func allowLines(fset *token.FileSet, f *ast.File) map[int]bool {
	out := map[int]bool{}
	for _, cg := range f.Comments {
		for _, c := range cg.List {
			if !strings.HasPrefix(c.Text, allowMarker) {
				continue
			}
			if strings.TrimSpace(strings.TrimPrefix(c.Text, allowMarker)) == "" {
				continue
			}
			out[fset.Position(c.Pos()).Line] = true
		}
	}
	return out
}

func calleeName(fn *types.Func) string {
	if fn == nil {
		return "?"
	}
	sig, _ := fn.Type().(*types.Signature)
	if sig != nil && sig.Recv() != nil {
		rt := sig.Recv().Type()
		ptr := ""
		if p, ok := rt.(*types.Pointer); ok {
			rt = p.Elem()
			ptr = "*"
		}
		if n, ok := types.Unalias(rt).(*types.Named); ok {
			return fmt.Sprintf("(%s%s).%s", ptr, n.Obj().Name(), fn.Name())
		}
	}
	return fn.Name()
}

func exprString(e ast.Expr) string {
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return exprString(x.X) + "." + x.Sel.Name
	case *ast.CallExpr:
		return exprString(x.Fun) + "()"
	case *ast.CompositeLit:
		return exprString(x.Type) + "{…}"
	case *ast.UnaryExpr:
		return x.Op.String() + exprString(x.X)
	}
	return "expr"
}
