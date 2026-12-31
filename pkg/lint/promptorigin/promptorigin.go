// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package promptorigin is a go/analysis analyzer that enumerates every
// PROMPT WRITER — every call that posts user-role text into an agent
// session — and fails the ones that do not carry a structured origin
// (tsk-outland-yoke-covers: the owner could not tell whether a
// "Continue" was theirs, and proving it took 15 minutes of log
// forensics).
//
// A prompt sink is a call to one of the session-input primitives,
// matched by name and parameter shape so a NEW implementation of a
// primitive is a sink the moment it exists:
//
//   - any method shaped (ctx, userID, workspaceID, sessionID, text,
//     session.SendOpts) — Send, SendAsync, pi's SendForDelivery, every
//     wrapper, whatever the name (text = arg 4);
//   - Requeue(ctx, userID, workspaceID, sessionID, texts []string) — pi's
//     abort restore of drained queue entries (texts = arg 4);
//   - SessionSend(ctx, sessionID, text, model, images) — agent.SeamClient
//     (text = arg 2);
//   - SessionSendAgent(ctx, sessionID, text, agentName, dedupeKey) (arg 2);
//   - ResumeTurn(ctx, sessionID, resumeID, text) — the turn-resume
//     prompter (arg 3);
//   - actSend(ctx, workspaceID, sessionID, text, model) — the API's
//     authority-regime send (arg 3);
//   - the outbox's (*Service).Accept (text = arg 5; AcceptStamped is NOT a
//     sink — it takes the Envelope and stamps inside);
//   - a call through a func-typed field named AnswerResumer (arg 3).
//
// Every function body is walked — FuncDecls and package-level func
// literals alike (`var X = func(…){…}`, closures in composite-literal
// fields); a literal is its own scope for the assignment rule below.
//
// The text argument of every sink must be PROVABLY STAMPED:
//
//  1. a call to agentmessage.Stamp / agentmessage.Compose (via a local
//     variable — Stamp returns an error too), or to a function whose doc
//     comment carries the `//lsp:prompt-composer` directive (a writer's
//     compose function; the analyzer checks the composer itself reaches
//     agentmessage.Stamp / SentinelLine / Compose or another composer);
//  2. a local variable every assignment of which is (1);
//  3. a bare reference to the enclosing function's OWN text parameter
//     when that function is itself a sink (an adapter wrapper's Send
//     forwarding its text, or a helper declared `//lsp:prompt-sink
//     <param>` — whose callers are then checked in its place);
//  4. or the call is a PASS-THROUGH hop that forwards text an upstream
//     writer already stamped (the outbox worker, agentd's delivery
//     ledger, an adapter wrapper forwarding its own text parameter),
//     marked `//lsp:prompt-passthrough <reason>` on the call's line or
//     the line above — the reason is mandatory.
//
// Anything else is reported. The analysis is intra-procedural (plus the
// composer facts): it proves the writer reached the helper, which is
// what makes the origin REQUIRED — agentmessage.Stamp refuses an empty
// or unregistered origin and an empty component at run time.
package promptorigin

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/types/typeutil"
)

const (
	agentmessagePath  = "github.com/lenaxia/llmsafespaces/pkg/session/agentmessage"
	sessionPath       = "github.com/lenaxia/llmsafespaces/pkg/session"
	outboxPathSuffix  = "/api/internal/services/outbox"
	composerDirective = "//lsp:prompt-composer"
	passthroughMarker = "//lsp:prompt-passthrough"
	sinkDirective_    = "//lsp:prompt-sink"
)

// stampFuncs are the agentmessage helpers that stamp (Stamp, Compose) or
// render the envelope line a composer builds around (SentinelLine).
var stampFuncs = map[string]bool{"Stamp": true, "Compose": true, "SentinelLine": true}

// Analyzer is the promptorigin analyzer.
var Analyzer = &analysis.Analyzer{
	Name:      "promptorigin",
	Doc:       "every prompt writer (a call posting user-role text into a session) must stamp a structured origin via agentmessage.Stamp, or mark itself a pass-through hop",
	Run:       run,
	FactTypes: []analysis.Fact{new(composerFact), new(sinkFact)},
}

// inventory (-inventory) prints every enumerated prompt-writer site with
// its classification (stamped / passthrough / missing).
var inventory bool

func init() {
	Analyzer.Flags.BoolVar(&inventory, "inventory", false, "print every prompt-writer site with its classification")
}

// composerFact marks a function as a prompt composer (its result is a
// stamped message).
type composerFact struct{}

func (*composerFact) AFact()         {}
func (*composerFact) String() string { return "promptComposer" }

// Sink is one enumerated prompt-writer site (exported for the inventory
// mode of cmd/promptoriginlint and the tests).
type Sink struct {
	Pos    token.Pos
	Callee string
	Class  string // "stamped" | "forwarded" | "passthrough" | "missing"
}

func run(pass *analysis.Pass) (any, error) {
	// Pass 1: composers — directive-marked functions, exported as facts
	// after validating each reaches a stamp.
	composers := map[*types.Func]*ast.FuncDecl{}
	for _, f := range pass.Files {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Doc == nil || !hasDirective(fd.Doc, composerDirective) {
				continue
			}
			if fn, ok := pass.TypesInfo.Defs[fd.Name].(*types.Func); ok {
				composers[fn] = fd
			}
		}
	}
	for fn := range composers {
		pass.ExportObjectFact(fn, new(composerFact))
	}
	for _, f := range pass.Files {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok {
				continue
			}
			if idx, ok := sinkDirective(pass, fd); ok {
				if fn, ok := pass.TypesInfo.Defs[fd.Name].(*types.Func); ok {
					pass.ExportObjectFact(fn, &sinkFact{Index: idx})
				}
			}
		}
	}
	for fn, fd := range composers {
		if fd.Body == nil || !reachesStamp(pass, fd.Body) {
			pass.Reportf(fd.Name.Pos(), "%s is marked %s but never calls agentmessage.Stamp/SentinelLine/Compose or another composer", fn.Name(), composerDirective)
		}
	}

	var sinks []Sink
	for _, f := range pass.Files {
		if isTestFile(pass, f) {
			continue
		}
		allow := passthroughLines(pass.Fset, f)
		check := func(body *ast.BlockStmt, own *types.Var) {
			ast.Inspect(body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				callee, idx, ok := sinkOf(pass, call)
				if !ok || idx >= len(call.Args) {
					return true
				}
				line := pass.Fset.Position(call.Pos()).Line
				class := "missing"
				switch {
				case stamped(pass, body, call.Args[idx], 0):
					class = "stamped"
				case own != nil && isParamRef(pass, call.Args[idx], own):
					class = "forwarded"
				case allow[line] || allow[line-1]:
					class = "passthrough"
				}
				sinks = append(sinks, Sink{Pos: call.Pos(), Callee: callee, Class: class})
				if class == "missing" {
					pass.Reportf(call.Pos(), "prompt writer: the text passed to %s carries no origin — stamp it with agentmessage.Stamp (origin, component, eventId, queuedAt), or mark a pass-through hop with %s <reason>", callee, passthroughMarker)
				}
				return true
			})
		}
		for _, d := range f.Decls {
			switch decl := d.(type) {
			case *ast.FuncDecl:
				if decl.Body != nil {
					check(decl.Body, ownSinkParam(pass, decl))
				}
			case *ast.GenDecl:
				// Package-level func literals (`var X = func(…){…}`,
				// closures in composite-literal fields): each outermost
				// literal is its own scope — a sink inside one is a
				// prompt writer like any other (review r2).
				ast.Inspect(decl, func(n ast.Node) bool {
					lit, ok := n.(*ast.FuncLit)
					if !ok {
						return true
					}
					check(lit.Body, nil)
					return false
				})
			}
		}
	}
	if inventory {
		for _, s := range sinks {
			fmt.Printf("%s\t%s\t%s\n", pass.Fset.Position(s.Pos), s.Callee, s.Class)
		}
	}
	return nil, nil
}

// isParamRef reports whether e is a bare reference to param.
func isParamRef(pass *analysis.Pass, e ast.Expr, param *types.Var) bool {
	id, ok := ast.Unparen(e).(*ast.Ident)
	return ok && pass.TypesInfo.Uses[id] == param
}

func isTestFile(pass *analysis.Pass, f *ast.File) bool {
	return strings.HasSuffix(pass.Fset.Position(f.Pos()).Filename, "_test.go")
}

func hasDirective(cg *ast.CommentGroup, d string) bool {
	for _, c := range cg.List {
		if strings.HasPrefix(c.Text, d) {
			return true
		}
	}
	return false
}

// passthroughLines maps the lines carrying a passthrough marker WITH a
// reason.
func passthroughLines(fset *token.FileSet, f *ast.File) map[int]bool {
	out := map[int]bool{}
	for _, cg := range f.Comments {
		for _, c := range cg.List {
			if !strings.HasPrefix(c.Text, passthroughMarker) {
				continue
			}
			if strings.TrimSpace(strings.TrimPrefix(c.Text, passthroughMarker)) == "" {
				continue
			}
			out[fset.Position(c.Pos()).Line] = true
		}
	}
	return out
}

// sinkOf classifies a call as a prompt sink, returning the callee label
// and the text argument's index.
func sinkOf(pass *analysis.Pass, call *ast.CallExpr) (string, int, bool) {
	// Func-typed field: AnswerResumer.
	if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
		if s, ok := pass.TypesInfo.Selections[sel]; ok && s.Kind() == types.FieldVal && sel.Sel.Name == "AnswerResumer" {
			return "AnswerResumer", 3, true
		}
	}
	fn, ok := typeutil.Callee(pass.TypesInfo, call).(*types.Func)
	if !ok {
		return "", 0, false
	}
	var f sinkFact
	if pass.ImportObjectFact(fn, &f) {
		return funcLabel(fn), f.Index, true
	}
	if idx, ok := primitiveSink(fn); ok {
		return funcLabel(fn), idx, true
	}
	return "", 0, false
}

func funcLabel(fn *types.Func) string {
	sig, _ := fn.Type().(*types.Signature)
	if sig != nil && sig.Recv() != nil {
		return recvName(sig) + "." + fn.Name()
	}
	return fn.Name()
}

// primitiveSink matches the session-input primitives by name and shape.
func primitiveSink(fn *types.Func) (int, bool) {
	sig, ok := fn.Type().(*types.Signature)
	if !ok || sig.Recv() == nil {
		return 0, false
	}
	params := sig.Params()
	// The adapter send shape — (ctx, userID, workspaceID, sessionID,
	// text, session.SendOpts) — is a sink WHATEVER the method's name:
	// Send, SendAsync, and any variant a later change adds (pi's
	// SendForDelivery, #2745, was the first) are enumerated the moment
	// they exist.
	if params.Len() == 6 && isContext(params.At(0).Type()) && allStrings(params, 1, 5) && isNamed(params.At(5).Type(), sessionPath, "SendOpts") {
		return 4, true
	}
	switch fn.Name() {
	case "Requeue":
		// pi's abort restore (#2745): (ctx, userID, workspaceID,
		// sessionID, texts []string) re-posts drained queue entries — a
		// writer whose texts are, by contract, the drained originals
		// (their envelopes intact); callers mark it pass-through.
		if params.Len() == 5 && isContext(params.At(0).Type()) && allStrings(params, 1, 4) && isStringSlice(params.At(4).Type()) {
			return 4, true
		}
	case "SessionSend":
		if params.Len() == 5 && isContext(params.At(0).Type()) && allStrings(params, 1, 4) {
			return 2, true
		}
	case "SessionSendAgent":
		if params.Len() == 5 && isContext(params.At(0).Type()) && allStrings(params, 1, 5) {
			return 2, true
		}
	case "ResumeTurn":
		if params.Len() == 4 && isContext(params.At(0).Type()) && allStrings(params, 1, 4) {
			return 3, true
		}
	case "actSend":
		if params.Len() == 5 && isContext(params.At(0).Type()) && allStrings(params, 1, 4) {
			return 3, true
		}
	case "Accept":
		if fn.Pkg() != nil && strings.HasSuffix(fn.Pkg().Path(), outboxPathSuffix) && params.Len() >= 6 {
			return 5, true
		}
	}
	return 0, false
}

// sinkFact marks a function declared `//lsp:prompt-sink <param>`: it
// forwards that parameter into a session, so its CALLERS are checked.
type sinkFact struct{ Index int }

func (*sinkFact) AFact()           {}
func (f *sinkFact) String() string { return fmt.Sprintf("promptSink(%d)", f.Index) }

// sinkDirective parses `//lsp:prompt-sink <param>` on fd, returning the
// parameter's index.
func sinkDirective(pass *analysis.Pass, fd *ast.FuncDecl) (int, bool) {
	if fd.Doc == nil {
		return 0, false
	}
	for _, c := range fd.Doc.List {
		if !strings.HasPrefix(c.Text, sinkDirective_) {
			continue
		}
		name := strings.TrimSpace(strings.TrimPrefix(c.Text, sinkDirective_))
		i := 0
		for _, field := range fd.Type.Params.List {
			for _, n := range field.Names {
				if n.Name == name {
					return i, true
				}
				i++
			}
			if len(field.Names) == 0 {
				i++
			}
		}
		pass.Reportf(c.Pos(), "%s names no parameter %q of %s", sinkDirective_, name, fd.Name.Name)
	}
	return 0, false
}

// ownSinkParam returns the parameter object a sink function forwards
// (its text parameter), or nil when fd is not itself a sink.
func ownSinkParam(pass *analysis.Pass, fd *ast.FuncDecl) *types.Var {
	fn, ok := pass.TypesInfo.Defs[fd.Name].(*types.Func)
	if !ok {
		return nil
	}
	idx, ok := sinkDirective(pass, fd)
	if !ok {
		idx, ok = primitiveSink(fn)
	}
	if !ok {
		return nil
	}
	params := fn.Type().(*types.Signature).Params()
	if idx >= params.Len() {
		return nil
	}
	return params.At(idx)
}

func recvName(sig *types.Signature) string {
	t := sig.Recv().Type()
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	if n, ok := t.(*types.Named); ok {
		return n.Obj().Name()
	}
	return "?"
}

func isContext(t types.Type) bool { return isNamed(t, "context", "Context") }

func isNamed(t types.Type, pkg, name string) bool {
	n, ok := types.Unalias(t).(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == pkg && n.Obj().Name() == name
}

func isStringSlice(t types.Type) bool {
	sl, ok := t.Underlying().(*types.Slice)
	if !ok {
		return false
	}
	b, ok := sl.Elem().Underlying().(*types.Basic)
	return ok && b.Kind() == types.String
}

func allStrings(params *types.Tuple, from, to int) bool {
	for i := from; i < to; i++ {
		b, ok := params.At(i).Type().Underlying().(*types.Basic)
		if !ok || b.Kind() != types.String {
			return false
		}
	}
	return true
}

// isStampCall reports whether call invokes an agentmessage stamp helper
// or a composer (local or by fact).
func isStampCall(pass *analysis.Pass, call *ast.CallExpr) bool {
	fn, ok := typeutil.Callee(pass.TypesInfo, call).(*types.Func)
	if !ok {
		return false
	}
	if fn.Pkg() != nil && fn.Pkg().Path() == agentmessagePath && stampFuncs[fn.Name()] {
		return true
	}
	return pass.ImportObjectFact(fn, new(composerFact))
}

// reachesStamp reports whether body contains a stamp call.
func reachesStamp(pass *analysis.Pass, body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && isStampCall(pass, call) {
			found = true
		}
		return !found
	})
	return found
}

// stamped reports whether e provably holds stamped text inside body.
func stamped(pass *analysis.Pass, body *ast.BlockStmt, e ast.Expr, depth int) bool {
	if depth > 4 {
		return false
	}
	switch x := ast.Unparen(e).(type) {
	case *ast.CallExpr:
		return isStampCall(pass, x)
	case *ast.Ident:
		obj, ok := pass.TypesInfo.Uses[x].(*types.Var)
		if !ok {
			return false
		}
		rhs := assignmentsOf(pass, body, obj)
		if len(rhs) == 0 {
			return false
		}
		for _, r := range rhs {
			if !stamped(pass, body, r, depth+1) {
				return false
			}
		}
		return true
	}
	return false
}

// assignmentsOf collects every RHS assigned to obj inside body (a tuple
// assignment from one call contributes that call). A nil entry (an
// unanalyzable assignment) makes the caller fail closed.
func assignmentsOf(pass *analysis.Pass, body *ast.BlockStmt, obj *types.Var) []ast.Expr {
	var out []ast.Expr
	bad := false
	match := func(id ast.Expr) bool {
		i, ok := id.(*ast.Ident)
		if !ok {
			return false
		}
		o := pass.TypesInfo.Defs[i]
		if o == nil {
			o = pass.TypesInfo.Uses[i]
		}
		return o == obj
	}
	ast.Inspect(body, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.AssignStmt:
			for i, l := range s.Lhs {
				if !match(l) {
					continue
				}
				switch {
				case s.Tok != token.ASSIGN && s.Tok != token.DEFINE:
					bad = true // +=, etc.
				case len(s.Rhs) == len(s.Lhs):
					out = append(out, s.Rhs[i])
				case len(s.Rhs) == 1:
					out = append(out, s.Rhs[0])
				default:
					bad = true
				}
			}
		case *ast.ValueSpec:
			for i, name := range s.Names {
				if !match(name) {
					continue
				}
				switch {
				case len(s.Values) == len(s.Names):
					out = append(out, s.Values[i])
				case len(s.Values) == 1:
					out = append(out, s.Values[0])
				default:
					bad = true // zero value
				}
			}
		}
		return true
	})
	if bad {
		return nil
	}
	return out
}
