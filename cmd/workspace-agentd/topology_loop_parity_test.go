package main

// Topology loop-set parity (tsk-salted-signal-mines; the 2026-12-29 P0,
// #2688). After the 0.44.80 sidecar re-flip, runSidecarCommand armed the
// state-authority reseed and the session-state watchdog but never
// startBoardPresencePublisher. Single-container main() and the pi sidecar
// did. No opencode workspace published presence, claims froze, the board
// reaped leases and stories failed on strikes. Nothing caught it.
//
// This test builds each topology's loop set from source and fails when a
// loop is started in one topology but not another, unless the asymmetry
// has an entry in topologyLoopExceptions with a reason. The seam is a
// static walk of the entry points (go/ast), so it runs in milliseconds in
// the -short lane and never boots agentd:
//
//   - single:           main(), minus the subcommand-dispatch prologue
//     (an if whose body ends in os.Exit).
//   - sidecar-opencode: runSidecarCommand with piWorkspace=false.
//   - sidecar-pi:       runSidecarCommand with piWorkspace=true.
//
// The walk records every same-package function a topology references (a
// call, a func value such as a starter-table field, or a `go` target) whose
// name looks like a loop starter (loopStarterName). It descends into
// same-package wiring helpers and starter tables (expandName: arm*/wire*
// funcs and *LoopStarters vars) so a loop moved into a helper is still
// counted. It does not descend into the starters themselves. A branch on
// piWorkspace (`if piWorkspace`, `if !piWorkspace`) is resolved for the
// topology being built, including inside expanded helpers whose parameter
// carries the same name.
//
// When the shared authority-loop table (Gap 1, tsk-weathered-shanty-sings)
// lands, the table is a starter-table var or an arm*/wire* helper. It is
// expanded the same way, so this test keeps working against it.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

type loopTopology string

const (
	topoSingle         loopTopology = "single"
	topoSidecarOpencod loopTopology = "sidecar-opencode"
	topoSidecarPi      loopTopology = "sidecar-pi"
)

var allLoopTopologies = []loopTopology{topoSingle, topoSidecarOpencod, topoSidecarPi}

// loopStarterName matches the package's loop-starter naming convention.
var loopStarterName = regexp.MustCompile(`^(start|maybeStart|run|watch|install)[A-Z]|(Loop|Loops|Start|Sweeper|Poller|Watchdog|Trimmer)$`)

// expandName matches wiring helpers and starter tables the walk descends into.
var expandName = regexp.MustCompile(`^(arm|wire)[A-Z]|^build[A-Z]\w*Deps$|LoopStarters$`)

type pkgDecls struct {
	funcs map[string]*ast.FuncDecl
	vars  map[string]ast.Expr
}

func parseAgentdPackage(t *testing.T) pkgDecls {
	t.Helper()
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	d := pkgDecls{funcs: map[string]*ast.FuncDecl{}, vars: map[string]ast.Expr{}}
	fset := token.NewFileSet()
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(fset, f, nil, 0)
		require.NoError(t, err, f)
		for _, decl := range af.Decls {
			switch x := decl.(type) {
			case *ast.FuncDecl:
				if x.Recv == nil {
					d.funcs[x.Name.Name] = x
				}
			case *ast.GenDecl:
				if x.Tok != token.VAR {
					continue
				}
				for _, s := range x.Specs {
					vs := s.(*ast.ValueSpec)
					for i, n := range vs.Names {
						if i < len(vs.Values) {
							d.vars[n.Name] = vs.Values[i]
						}
					}
				}
			}
		}
	}
	return d
}

// topologyLoopWalker collects loop starters reachable from one entry point
// under one value of piWorkspace.
type topologyLoopWalker struct {
	decls    pkgDecls
	pi       bool
	starters map[string]bool
	visited  map[string]bool
	// bound maps an expanded helper's parameter name to the starter table
	// passed for it, so `l.publisher(ctx, a)` inside the helper resolves
	// to the table's publisher field under the helper's own branches.
	bound map[string]*ast.CompositeLit
}

func (w *topologyLoopWalker) node(n ast.Node) {
	if n == nil {
		return
	}
	ast.Inspect(n, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.IfStmt:
			if taken, ok := w.piBranch(x.Cond); ok {
				w.node(x.Init)
				if taken {
					w.node(x.Body)
				} else if x.Else != nil {
					w.node(x.Else)
				}
				return false
			}
		case *ast.CallExpr:
			if id, ok := x.Fun.(*ast.Ident); ok && w.isExpandFunc(id.Name) {
				w.expandCall(id.Name, x.Args)
				return false
			}
		case *ast.SelectorExpr:
			if id, ok := x.X.(*ast.Ident); ok {
				if lit := w.table(id.Name); lit != nil {
					w.node(tableField(lit, x.Sel.Name))
					return false
				}
			}
		case *ast.Ident:
			w.ident(x.Name)
		}
		return true
	})
}

// piBranch resolves `piWorkspace` / `!piWorkspace` conditions.
func (w *topologyLoopWalker) piBranch(cond ast.Expr) (taken, ok bool) {
	switch c := cond.(type) {
	case *ast.Ident:
		if c.Name == "piWorkspace" {
			return w.pi, true
		}
	case *ast.UnaryExpr:
		if id, isID := c.X.(*ast.Ident); isID && c.Op == token.NOT && id.Name == "piWorkspace" {
			return !w.pi, true
		}
	case *ast.ParenExpr:
		return w.piBranch(c.X)
	}
	return false, false
}

// table resolves an identifier to a starter table: a parameter bound by
// expandCall, or a package var whose value is a composite literal.
func (w *topologyLoopWalker) table(name string) *ast.CompositeLit {
	if lit, ok := w.bound[name]; ok {
		return lit
	}
	if v, ok := w.decls.vars[name]; ok && expandName.MatchString(name) {
		if lit, ok := v.(*ast.CompositeLit); ok {
			return lit
		}
	}
	return nil
}

func tableField(lit *ast.CompositeLit, field string) ast.Node {
	for _, e := range lit.Elts {
		if kv, ok := e.(*ast.KeyValueExpr); ok {
			if k, ok := kv.Key.(*ast.Ident); ok && k.Name == field {
				return kv.Value
			}
		}
	}
	return nil
}

func (w *topologyLoopWalker) isExpandFunc(name string) bool {
	_, ok := w.decls.funcs[name]
	return ok && expandName.MatchString(name)
}

// expandCall walks a wiring helper's body with starter-table arguments
// bound to its parameters. Non-table arguments are walked in place.
func (w *topologyLoopWalker) expandCall(name string, args []ast.Expr) {
	fn := w.decls.funcs[name]
	var params []string
	for _, f := range fn.Type.Params.List {
		for _, n := range f.Names {
			params = append(params, n.Name)
		}
	}
	bound := map[string]*ast.CompositeLit{}
	for i, a := range args {
		if id, ok := a.(*ast.Ident); ok && i < len(params) {
			if lit := w.table(id.Name); lit != nil {
				bound[params[i]] = lit
				continue
			}
		}
		w.node(a)
	}
	if w.visited[name] {
		return
	}
	w.visited[name] = true
	saved := w.bound
	w.bound = bound
	w.node(fn.Body)
	w.bound = saved
}

// ident records a referenced loop starter (a call, a `go` target or a func
// value). A bare reference to a wiring helper (not a call) is expanded
// without bindings; a bare reference to a starter table is ignored: its
// fields count only where something invokes them.
func (w *topologyLoopWalker) ident(name string) {
	if w.isExpandFunc(name) {
		w.expandCall(name, nil)
		return
	}
	if _, ok := w.decls.funcs[name]; ok && loopStarterName.MatchString(name) {
		w.starters[name] = true
	}
}

// isDispatchPrologue reports a main() subcommand branch: an if whose body
// ends in os.Exit. Those run another mode, not single-container mode.
func isDispatchPrologue(s ast.Stmt) bool {
	is, ok := s.(*ast.IfStmt)
	if !ok || is.Else != nil || len(is.Body.List) == 0 {
		return false
	}
	es, ok := is.Body.List[len(is.Body.List)-1].(*ast.ExprStmt)
	if !ok {
		return false
	}
	call, ok := es.X.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == "os" && sel.Sel.Name == "Exit"
}

// buildTopologyLoopSets is the seam: the loop starters each topology
// reaches from its entry point.
func buildTopologyLoopSets(t *testing.T, d pkgDecls) map[loopTopology]map[string]bool {
	t.Helper()
	mainFn, ok := d.funcs["main"]
	require.True(t, ok, "main() not found")
	sidecarFn, ok := d.funcs["runSidecarCommand"]
	require.True(t, ok, "runSidecarCommand not found")

	sets := map[loopTopology]map[string]bool{}
	single := &topologyLoopWalker{decls: d, starters: map[string]bool{}, visited: map[string]bool{}}
	for _, s := range mainFn.Body.List {
		if !isDispatchPrologue(s) {
			single.node(s)
		}
	}
	sets[topoSingle] = single.starters
	for _, pi := range []bool{false, true} {
		w := &topologyLoopWalker{decls: d, pi: pi, starters: map[string]bool{}, visited: map[string]bool{"runSidecarCommand": true}}
		w.node(sidecarFn.Body)
		if pi {
			sets[topoSidecarPi] = w.starters
		} else {
			sets[topoSidecarOpencod] = w.starters
		}
	}
	return sets
}

// loopException declares that a starter is intentionally absent from some
// topologies. in lists the topologies that DO start it (exactly; a drift
// either way fails). reason is required. coveredBy, when set, names the
// same-package function that does the job in the topologies outside in;
// the test checks that function still references the starter.
type loopException struct {
	in        []loopTopology
	reason    string
	coveredBy string
}

var (
	onlySingle  = []loopTopology{topoSingle}
	onlySidecar = []loopTopology{topoSidecarOpencod, topoSidecarPi}
	onlyPi      = []loopTopology{topoSidecarPi}
	notPi       = []loopTopology{topoSingle, topoSidecarOpencod}
)

// topologyLoopExceptions is the ONLY place a one-sided loop may live. Adding
// a loop to one entry point without adding it to the others (or a row here)
// fails TestTopologyLoopParity.
var topologyLoopExceptions = map[string]loopException{
	// pi leg.
	"startBoardPresencePublisher": {in: notPi, coveredBy: "piPresencePublisherStart",
		reason: "pi starts its publisher in startBackgroundLoops → piSidecarLoops → piPresencePublisherStart (the authority publisher, or the harness-status fold on a nil-authority boot); arming it again would run two loops"},
	"startHarnessZombieSweeper": {in: notPi,
		reason: "#2151 lane 7 repairs opencode store rows; the pi bridge answers /v1/pi/* only and has no opencode part rows (review r3, the pi topology gap)"},
	"startPiTurnResumeSupervisor": {in: onlyPi,
		reason: "#2222 gap 4: the pi twin of #1732's turn-resume supervisor; opencode wires newTurnResumeSupervisor into the SSE tracker instead"},
	"installPiArchivedRelease": {in: onlyPi,
		reason: "pi_fleet_release.go: releases pod-side pi children on archive; opencode pods install no hook"},
	"runArchivedReleaseLoop": {in: onlyPi,
		reason: "drives the pi archived-release hook; unwired (and not started) on opencode pods"},

	// Sidecar-only.
	"runSidecarBootSecrets": {in: onlySidecar,
		reason: "not a loop: the sidecar's boot-secret step; single-container mode materializes in the init container"},
	"startSupervisorStatusPollerWithInterval": {in: onlySidecar,
		reason: "the supervisor link (generation boundaries, crash attribution) exists only when a supervise-* process owns the child"},
	"installAdmissionWatchRestartSidecar": {in: onlySidecar,
		reason: "the sidecar's admission-watch fire trigger goes over the control socket; single-container mode uses installAdmissionWatchRestart"},

	// Single-container-only.
	"installAdmissionWatchRestart": {in: onlySingle,
		reason: "single-container fire trigger (restarts its own child); the sidecar uses installAdmissionWatchRestartSidecar"},
	"startManagedProcess": {in: onlySingle,
		reason: "single-container agentd is the harness's parent; in sidecar mode supervise-opencode / supervise-pi own the child"},
	"runGoCacheTrimmer": {in: onlySingle,
		reason: "the sidecar carries no GOCACHE; the supervisor runs the trimmer"},
	"watchAgentConfigForChanges": {in: onlySingle,
		reason: "in sidecar mode supervise-opencode watches the agent config (it owns the restart)"},
	"boardPressureLoop": {in: onlySingle,
		reason: "KNOWN GAP (#2694): reads the local cgroup, which in the sidecar is the sidecar container's, not the workspace's; starting it as-is brings back the 2026-12-27 page-cache false spawn_defer"},
	"startRelayLiveness": {in: onlySingle,
		reason: "KNOWN GAP (#2694): changes healthz and CRD conditions on every sidecar pod, and its first-Present legacy scrub can't run on the sidecar's read-only /workspace"},
	"startBootTurnReplay": {in: onlySingle,
		reason: "KNOWN GAP (#2694): depends on the restart-marker hint, which sidecar mode never consumes"},
}

// checkTopologyLoopParity returns one line per violation: a one-sided loop
// with no exception, an exception whose topology list no longer matches,
// an exception without a reason, or a stale exception.
func checkTopologyLoopParity(sets map[loopTopology]map[string]bool, exc map[string]loopException) []string {
	universe := map[string]bool{}
	for _, set := range sets {
		for n := range set {
			universe[n] = true
		}
	}
	var out []string
	for n := range universe {
		var in, missing []string
		for _, topo := range allLoopTopologies {
			if sets[topo][n] {
				in = append(in, string(topo))
			} else {
				missing = append(missing, string(topo))
			}
		}
		e, has := exc[n]
		switch {
		case len(missing) == 0 && has:
			out = append(out, n+": started in every topology but listed in topologyLoopExceptions (stale exception; delete it)")
		case len(missing) == 0:
		case !has:
			out = append(out, n+": started in ["+strings.Join(in, ", ")+"] but missing from ["+strings.Join(missing, ", ")+"]; start it there or add a topologyLoopExceptions entry with a reason")
		default:
			want := make([]string, 0, len(e.in))
			for _, topo := range e.in {
				want = append(want, string(topo))
			}
			sort.Strings(want)
			got := append([]string(nil), in...)
			sort.Strings(got)
			if strings.Join(want, ",") != strings.Join(got, ",") {
				out = append(out, n+": started in ["+strings.Join(in, ", ")+"] but missing from ["+strings.Join(missing, ", ")+"]; its exception allows only ["+strings.Join(want, ", ")+"]")
			}
		}
	}
	for n, e := range exc {
		if strings.TrimSpace(e.reason) == "" {
			out = append(out, n+": exception has no reason")
		}
		if !universe[n] {
			out = append(out, n+": exception for a loop no topology starts (stale exception; delete it)")
		}
	}
	sort.Strings(out)
	return out
}

func formatLoopSets(sets map[loopTopology]map[string]bool) string {
	var b strings.Builder
	for _, topo := range allLoopTopologies {
		var names []string
		for n := range sets[topo] {
			names = append(names, n)
		}
		sort.Strings(names)
		b.WriteString("\n  " + string(topo) + ": " + strings.Join(names, " "))
	}
	return b.String()
}

// TestTopologyLoopParity is the guard for the 2026-12-29 P0 (#2688): every
// loop single-container mode starts, both sidecar legs start, and vice
// versa, unless topologyLoopExceptions says why not.
func TestTopologyLoopParity(t *testing.T) {
	d := parseAgentdPackage(t)
	sets := buildTopologyLoopSets(t, d)
	violations := checkTopologyLoopParity(sets, topologyLoopExceptions)
	require.Empty(t, violations, "topology loop-set parity violated:\n%s\nloop sets:%s",
		strings.Join(violations, "\n"), formatLoopSets(sets))
}

// TestTopologyLoopExceptions_CoveredByStillReferencesTheStarter keeps the
// coveredBy claims honest: the named function must still exist and
// reference the starter (for the pi presence publisher, that is the only
// path by which a pi workspace publishes).
func TestTopologyLoopExceptions_CoveredByStillReferencesTheStarter(t *testing.T) {
	d := parseAgentdPackage(t)
	for name, e := range topologyLoopExceptions {
		if e.coveredBy == "" {
			continue
		}
		fn, ok := d.funcs[e.coveredBy]
		require.True(t, ok, "%s: coveredBy %s does not exist", name, e.coveredBy)
		found := false
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && id.Name == name {
				found = true
			}
			return !found
		})
		require.True(t, found, "%s: coveredBy %s no longer references %s", name, e.coveredBy, name)
	}
}

// TestTopologyLoopParity_RedWithoutSidecarPresencePublisher is the
// in-suite red demo: the walker, run over the real package with the
// publisher dropped from sidecarAuthorityLoopStarters (exactly the
// pre-#2688 shape), must flag startBoardPresencePublisher as missing from
// sidecar-opencode.
func TestTopologyLoopParity_RedWithoutSidecarPresencePublisher(t *testing.T) {
	d := parseAgentdPackage(t)
	lit, ok := d.vars["sidecarAuthorityLoopStarters"].(*ast.CompositeLit)
	require.True(t, ok, "sidecarAuthorityLoopStarters is no longer a composite literal; update this demo to the new table")
	mutated := &ast.CompositeLit{Type: lit.Type}
	dropped := false
	for _, e := range lit.Elts {
		if kv, ok := e.(*ast.KeyValueExpr); ok {
			if id, ok := kv.Value.(*ast.Ident); ok && id.Name == "startBoardPresencePublisher" {
				dropped = true
				continue
			}
		}
		mutated.Elts = append(mutated.Elts, e)
	}
	require.True(t, dropped, "the sidecar starter table no longer wires startBoardPresencePublisher")
	vars := map[string]ast.Expr{}
	for k, v := range d.vars {
		vars[k] = v
	}
	vars["sidecarAuthorityLoopStarters"] = mutated
	d.vars = vars

	sets := buildTopologyLoopSets(t, d)
	require.False(t, sets[topoSidecarOpencod]["startBoardPresencePublisher"])
	violations := checkTopologyLoopParity(sets, topologyLoopExceptions)
	require.Contains(t, strings.Join(violations, "\n"),
		"startBoardPresencePublisher: started in [single] but missing from [sidecar-opencode, sidecar-pi]")
}

func TestCheckTopologyLoopParity(t *testing.T) {
	all := func(n string) map[loopTopology]map[string]bool {
		return map[loopTopology]map[string]bool{
			topoSingle: {n: true}, topoSidecarOpencod: {n: true}, topoSidecarPi: {n: true},
		}
	}
	t.Run("symmetric loop needs no exception", func(t *testing.T) {
		require.Empty(t, checkTopologyLoopParity(all("startX"), nil))
	})
	t.Run("one-sided loop without exception fails", func(t *testing.T) {
		sets := all("startX")
		delete(sets[topoSidecarOpencod], "startX")
		v := checkTopologyLoopParity(sets, nil)
		require.Len(t, v, 1)
		require.Contains(t, v[0], "missing from [sidecar-opencode]")
	})
	t.Run("reasoned exception matching the asymmetry passes", func(t *testing.T) {
		sets := all("startX")
		delete(sets[topoSidecarPi], "startX")
		require.Empty(t, checkTopologyLoopParity(sets, map[string]loopException{"startX": {in: notPi, reason: "r"}}))
	})
	t.Run("exception without a reason fails", func(t *testing.T) {
		sets := all("startX")
		delete(sets[topoSidecarPi], "startX")
		v := checkTopologyLoopParity(sets, map[string]loopException{"startX": {in: notPi}})
		require.Equal(t, []string{"startX: exception has no reason"}, v)
	})
	t.Run("exception that no longer matches fails", func(t *testing.T) {
		sets := all("startX")
		delete(sets[topoSidecarPi], "startX")
		delete(sets[topoSidecarOpencod], "startX")
		v := checkTopologyLoopParity(sets, map[string]loopException{"startX": {in: notPi, reason: "r"}})
		require.Len(t, v, 1)
		require.Contains(t, v[0], "its exception allows only")
	})
	t.Run("stale exceptions fail", func(t *testing.T) {
		v := checkTopologyLoopParity(all("startX"), map[string]loopException{
			"startX": {in: notPi, reason: "r"}, "startGone": {in: onlySingle, reason: "r"},
		})
		require.Len(t, v, 2)
	})
}
