// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package ghaworkflows

// integration_selection_test.go: every test behind an `integration` or
// `envtest` build tag must be selected by at least one CI lane (coverage
// audit 01-matrix.md §2.3, story S6 / gap 5).
//
// Tagged files are invisible to the `go test ./...` lanes. A tagged test
// runs in CI only when some workflow step (or a Makefile target a workflow
// calls) runs `go test` with a matching -tags set, a package pattern that
// covers the test's package, and a -run filter that matches the test. The
// audit found 47 integration and 8 envtest tests that matched no such
// invocation, mostly failure-path tests (CAS races, severance auto-resume,
// recovery exhaustion, the send/settle failure taxonomy). Nothing noticed,
// because an unselected test is silent.
//
// This file is the Go port of the audit's raw/orphans.py, made exact where
// the script was approximate:
//   - build constraints are evaluated with go/build/constraint against the
//     invocation's -tags, not grepped;
//   - -run is split per level the way `go test` splits it, so
//     'TestSuite/(A|B)' selects only methods A and B of the suite that
//     TestSuite runs;
//   - jobs and steps with `if: false` select nothing;
//   - Makefile targets are followed through their prerequisites.
//
// A test that has a real reason not to run in CI (cloud credentials, a
// child-process entry point driven by another test) goes in
// unselectedAllowlist with that reason. A test whose selector is in flight
// in another PR goes in pendingSelection with the PR number.

import (
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// unselectedAllowlist: tagged tests that intentionally match no CI lane
// selector. Key: "<repo-relative file>:<TestName>" (suite methods are
// "<file>:<SuiteType>.<TestMethod>"). Value: why it is not run in CI.
// An entry that becomes selected, or whose test no longer exists, fails
// TestIntegrationSelection_AllowlistIsCurrent: remove it.
var unselectedAllowlist = map[string]string{
	"controller/internal/relay/aws_driver_integration_test.go:TestIntegration_AWSDriver_ProvisionCloudInit_Completion": "provisions a real EC2 instance: needs AWS credentials and a VPC/subnet/AMI, which no CI lane has. Run by hand per the file's header.",
	"cmd/workspace-agentd/e2e_browser_bridge_2480_test.go:TestE2EBridge2480RealBrowserServe":                           "backend process for the #2480 D4 Playwright cell: frontend/tests/e2e/contract-real-binary-browser-2480.spec.ts spawns the compiled test binary with -test.run TestE2EBridge2480RealBrowserServe (ci.yml origin-plugin-pin job). It is not a standalone test.",
	"cmd/workspace-agentd/board_sub_wake_child_test.go:TestBoardSubWakeE2EChild":                                       "child-process entry point: api/internal/app/board_sub_wake_e2e_integration_test.go (TestBoardSubWakeE2E, secrets-integration.yml) execs the compiled agentd test binary with -test.run=^TestBoardSubWakeE2EChild$. It no-ops when run directly.",
	"cmd/workspace-agentd/livestream_real_binary_pi_2480_test.go:TestPin_2480_PiRealBinaryLivestreamRendersMidTurn":    "needs the pinned pi release tree (PI_BINARY); no CI job builds or fetches it (it exists only inside runtimes/pi/Dockerfile, built by the kind e2e lanes). Tracked in #2667.",
	"pkg/agent/opencode/loopback_integration_test.go:TestLoopbackL2_BusyMessageDeliversAtBoundary":                     "fails on the frozen V1 floor (opencode 1.18.35): turn one never completes while a message is queued (2 of 2 CI attempts, run 52328153011). #2666 runs the L2 step with -skip for it. Tracked in #2679.",
	"pkg/agent/opencode/loopback_integration_test.go:TestLoopbackL2_DirectiveDeliversAtBoundaryWithParts":              "fails on the frozen V1 floor (opencode 1.18.35), same cause as TestLoopbackL2_BusyMessageDeliversAtBoundary. #2666 runs the L2 step with -skip for it. Tracked in #2679.",
}

// pendingSelection: tagged tests whose CI selector is added by an open PR.
// Key as above; value: the PR. Once that PR merges, the entry goes stale
// and the AllowlistIsCurrent test logs it (it does not fail, so the merge
// order of the PRs does not matter). Remove the entry when you see it.
var pendingSelection = map[string]string{
	// #2638 (coverage audit S9): secrets-integration.yml runs ./api/internal/services/keyrewrap/...
	"api/internal/services/keyrewrap/pg_integration_test.go:TestMigration000030_Idempotent":                            "#2638",
	"api/internal/services/keyrewrap/pg_integration_test.go:TestListUserKeysForReconcile_OldestFirst":                  "#2638",
	"api/internal/services/keyrewrap/pg_integration_test.go:TestCompareAndSwapWrappedDEK_ConcurrentRaceExactlyOneWins": "#2638",
	"api/internal/services/keyrewrap/pg_integration_test.go:TestCompareAndSwapWrappedDEK_StaleExpectedLoses":           "#2638",
	"api/internal/services/keyrewrap/pg_integration_test.go:TestServiceHeal_RetainedWrapRoundTrip":                     "#2638",
	"api/internal/services/keyrewrap/pg_integration_test.go:TestDeleteExpiredRetainedWraps_RealRows":                   "#2638",
	// #2666 (coverage audit S6, part 2): origin-plugin-pin runs the real-binary legs.
	"cmd/workspace-agentd/turn_resume_1732_integration_test.go:TestIntegration1732_RollClassifiedLossAutoResumes":             "#2666",
	"cmd/workspace-agentd/turn_resume_1732_integration_test.go:TestIntegration1732_UserAbortStillNeverResumes":                "#2666",
	"cmd/workspace-agentd/turn_resume_v2_integration_test.go:TestIntegrationV2_PersistentSeverance_AutoResumes":               "#2666",
	"cmd/workspace-agentd/turn_resume_v2_integration_test.go:TestIntegrationV2_TransientSeverance_BinaryRetryNonInterference": "#2666",
	"pkg/agent/opencode/integration_harness_ready_test.go:TestWaitForHealthy_Accepts200Info":                                  "#2666",
	"pkg/agent/opencode/integration_harness_ready_test.go:TestWaitForHealthy_AcceptsV1Health":                                 "#2666",
	"pkg/agent/opencode/integration_harness_ready_test.go:TestWaitForHealthy_IgnoresBootWindow503":                            "#2666",
	"pkg/agent/opencode/loopback_integration_test.go:TestLoopbackL2_MessagesContextAndTokens":                                 "#2666",
	"pkg/agent/opencode/loopback_integration_test.go:TestLoopbackL2_ModelInfoCatalog":                                         "#2666",
	"pkg/agent/opencode/loopback_integration_test.go:TestLoopbackL2_SendBareModelRejectedPreCall":                             "#2666",
	"pkg/agent/opencode/loopback_integration_test.go:TestLoopbackL2_SendWithModelAndImage":                                    "#2666",
	"pkg/agent/opencode/loopback_integration_test.go:TestLoopbackL2_SessionLifecycle":                                         "#2666",
	"pkg/agent/opencode/loopback_integration_test.go:TestLoopbackL2_StatusesBusyFlip":                                         "#2666",
	"pkg/agent/opencode/loopback_integration_test.go:TestLoopbackL2_SummarizeCompacts":                                        "#2666",
	"pkg/agent/opencode/opencode_integration_test.go:TestOpencode_ConfigProvidersEndpoint_IncludesLimitContext":               "#2666",
	"pkg/agent/opencode/opencode_integration_test.go:TestOpencode_ProviderEndpoint_IncludesLimitContext":                      "#2666",
	"pkg/agent/opencode/opencode_integration_test.go:TestOpencode_SSEEventEnvelope_HasTypeField":                              "#2666",
	"pkg/agent/opencode/wedge_retry_test.go:TestWaitForPortFree":                                                              "#2666",
	"pkg/agent/opencode/wedge_retry_test.go:TestWedgeRetryCreate_RebootsOnceAndRecovers":                                      "#2666",
	"pkg/agent/opencode/wedge_retry_test.go:TestWedgeRetryCreate_SecondFailureIsAnError":                                      "#2666",
	"pkg/agent/opencode/wedge_retry_test.go:TestWedgeRetryCreate_SuccessDoesNotReboot":                                        "#2666",
	"pkg/mcpserver/e2e_opencode_test.go:TestE2E_FullPipeline_PlatformConfigShapeAcceptedByOpencode":                           "#2666",
	"pkg/mcpserver/e2e_opencode_test.go:TestE2E_OpencodeConnectsToHTTPMCPServer":                                              "#2666",
	"pkg/mcpserver/e2e_opencode_test.go:TestE2E_OpencodeConnectsToSSEMCPServer":                                               "#2666",
	"pkg/mcpserver/e2e_opencode_test.go:TestE2E_OpencodeLocalStdioMCPServer":                                                  "#2666",
	// #2663 (coverage audit S8): envtest.yml runs TestEnvtestPlatformInit|TestEnvtestRecoveryExhausted.
	"controller/internal/workspace/platform_init_envtest_test.go:TestEnvtestPlatformInit_SpecAdmitted":                     "#2663",
	"controller/internal/workspace/platform_init_envtest_test.go:TestEnvtestPlatformInit_BootFailureConditionPersists":     "#2663",
	"controller/internal/workspace/recovery_exhaustion_envtest_test.go:TestEnvtestRecoveryExhausted_ConditionRoundTrip":    "#2663",
	"controller/internal/workspace/recovery_exhaustion_envtest_test.go:TestEnvtestRecoveryExhausted_SafeModePrunedOnWrite": "#2663",
}

// guardTags are the build tags this guard is about: a file is "tagged" if
// it builds with one of them and not without.
var guardTags = []string{"integration", "envtest"}

// goTestInvocation is one `go test` command found in CI.
type goTestInvocation struct {
	Source string          // "ci.yml job/step" or "Makefile:target (via ci.yml ...)"
	Tags   map[string]bool // -tags
	Run    string          // -run value ("" = everything)
	Skip   string          // -skip value ("" = nothing skipped)
	Pkgs   []string        // repo-relative; "x/..." keeps the suffix
}

// taggedTest is one test in a tagged file.
type taggedTest struct {
	Key    string // file:Name or file:Suite.Method
	Pkg    string // repo-relative dir
	Expr   constraint.Expr
	Name   string // top-level test name (the suite runner for suite methods)
	Method string // suite method, "" for top-level tests
	// RunnerExpr is the runner file's constraint (suite methods only).
	RunnerExpr constraint.Expr
}

// --- discovery of CI invocations -------------------------------------------

type ghaWorkflow struct {
	Jobs map[string]struct {
		If    interface{} `yaml:"if"`
		Steps []struct {
			Name             string      `yaml:"name"`
			If               interface{} `yaml:"if"`
			Run              string      `yaml:"run"`
			WorkingDirectory string      `yaml:"working-directory"`
		} `yaml:"steps"`
		Defaults struct {
			Run struct {
				WorkingDirectory string `yaml:"working-directory"`
			} `yaml:"run"`
		} `yaml:"defaults"`
	} `yaml:"jobs"`
}

func isDisabled(cond interface{}) bool {
	switch v := cond.(type) {
	case bool:
		return !v
	case string:
		s := strings.TrimSpace(v)
		return s == "false" || s == "${{ false }}"
	}
	return false
}

// collectInvocations reads every workflow under root/.github/workflows and
// the Makefile targets they call.
func collectInvocations(t *testing.T, root string) []goTestInvocation {
	t.Helper()
	wfs, err := filepath.Glob(filepath.Join(root, ".github/workflows/*.y*ml"))
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(wfs)
	targets := parseMakefile(t, filepath.Join(root, "Makefile"))
	var out []goTestInvocation
	for _, wf := range wfs {
		raw, err := os.ReadFile(wf)
		if err != nil {
			t.Fatal(err)
		}
		var w ghaWorkflow
		if err := yaml.Unmarshal(raw, &w); err != nil {
			t.Fatalf("%s: %v", wf, err)
		}
		base := filepath.Base(wf)
		jobNames := make([]string, 0, len(w.Jobs))
		for name := range w.Jobs {
			jobNames = append(jobNames, name)
		}
		sort.Strings(jobNames)
		for _, jn := range jobNames {
			job := w.Jobs[jn]
			if isDisabled(job.If) {
				continue
			}
			for _, st := range job.Steps {
				if isDisabled(st.If) || st.Run == "" {
					continue
				}
				wd := st.WorkingDirectory
				if wd == "" {
					wd = job.Defaults.Run.WorkingDirectory
				}
				src := fmt.Sprintf("%s %s/%q", base, jn, st.Name)
				for _, words := range shellCommands(st.Run) {
					if inv, ok := parseGoTest(words, wd); ok {
						inv.Source = src
						out = append(out, inv)
						continue
					}
					for _, tgt := range makeTargets(words) {
						for _, inv := range expandMakeTarget(targets, tgt, map[string]bool{}) {
							inv.Source = fmt.Sprintf("Makefile:%s (via %s)", inv.Source, src)
							out = append(out, inv)
						}
					}
				}
			}
		}
	}
	return out
}

type makeTarget struct {
	Prereqs []string
	Recipe  []string
}

func parseMakefile(t *testing.T, path string) map[string]makeTarget {
	t.Helper()
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	text := strings.ReplaceAll(string(raw), "\\\n", " ")
	targets := map[string]makeTarget{}
	ruleRe := regexp.MustCompile(`^([A-Za-z0-9_.-]+)\s*:([^=].*)?$`)
	cur := ""
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "\t") {
			if cur != "" {
				mt := targets[cur]
				mt.Recipe = append(mt.Recipe, strings.TrimSpace(line))
				targets[cur] = mt
			}
			continue
		}
		if m := ruleRe.FindStringSubmatch(line); m != nil {
			cur = m[1]
			mt := targets[cur]
			mt.Prereqs = append(mt.Prereqs, strings.Fields(m[2])...)
			targets[cur] = mt
			continue
		}
		if strings.TrimSpace(line) != "" && !strings.HasPrefix(strings.TrimSpace(line), "#") {
			cur = ""
		}
	}
	return targets
}

func expandMakeTarget(targets map[string]makeTarget, name string, seen map[string]bool) []goTestInvocation {
	if seen[name] {
		return nil
	}
	seen[name] = true
	mt, ok := targets[name]
	if !ok {
		return nil
	}
	var out []goTestInvocation
	for _, p := range mt.Prereqs {
		out = append(out, expandMakeTarget(targets, p, seen)...)
	}
	for _, line := range mt.Recipe {
		line = strings.TrimLeft(line, "@-+")
		line = strings.ReplaceAll(line, "$(GOTEST)", "go test")
		line = strings.ReplaceAll(line, "$(GOCMD)", "go")
		line = strings.ReplaceAll(line, "$$", "$")
		for _, words := range shellCommands(line) {
			if inv, ok := parseGoTest(words, ""); ok {
				inv.Source = name
				out = append(out, inv)
			}
			for _, tgt := range makeTargets(words) {
				out = append(out, expandMakeTarget(targets, tgt, seen)...)
			}
		}
	}
	return out
}

// makeTargets returns the targets of a `make a b` command (no -C/-f).
func makeTargets(words []string) []string {
	for i, w := range words {
		if w != "make" {
			continue
		}
		var out []string
		for _, a := range words[i+1:] {
			if a == "-C" || a == "-f" || strings.HasPrefix(a, "-C") || strings.HasPrefix(a, "-f") {
				return nil // another Makefile; not followed
			}
			if strings.HasPrefix(a, "-") || strings.Contains(a, "=") {
				continue
			}
			out = append(out, a)
		}
		return out
	}
	return nil
}

// shellCommands splits a shell script into simple commands (words with
// quotes removed). It handles line continuations, comments, quotes and the
// separators ; && || | and newlines. It is not a full shell parser; it is
// enough for `go test` lines.
func shellCommands(script string) [][]string {
	script = strings.ReplaceAll(script, "\\\n", " ")
	var cmds [][]string
	var words []string
	var cur strings.Builder
	inWord := false
	flushWord := func() {
		if inWord {
			words = append(words, cur.String())
			cur.Reset()
			inWord = false
		}
	}
	flushCmd := func() {
		flushWord()
		if len(words) > 0 {
			cmds = append(cmds, words)
		}
		words = nil
	}
	rs := []rune(script)
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		switch {
		case c == '\'':
			inWord = true
			j := i + 1
			for j < len(rs) && rs[j] != '\'' {
				cur.WriteRune(rs[j])
				j++
			}
			i = j
		case c == '"':
			inWord = true
			j := i + 1
			for j < len(rs) && rs[j] != '"' {
				if rs[j] == '\\' && j+1 < len(rs) {
					j++
				}
				cur.WriteRune(rs[j])
				j++
			}
			i = j
		case c == '#' && !inWord:
			for i < len(rs) && rs[i] != '\n' {
				i++
			}
			flushCmd()
		case c == '\n' || c == ';' || c == '|' || c == '&' || c == '(' || c == ')':
			flushCmd()
		case c == ' ' || c == '\t':
			flushWord()
		default:
			inWord = true
			cur.WriteRune(c)
		}
	}
	flushCmd()
	return cmds
}

// parseGoTest recognizes `[ENV=v ...] go test <flags> <pkgs>` and returns
// the tags, -run filter and packages. wd is the step's working directory.
func parseGoTest(words []string, wd string) (goTestInvocation, bool) {
	i := 0
	for i < len(words) && regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`).MatchString(words[i]) {
		i++
	}
	if i+1 >= len(words) || words[i] != "go" || words[i+1] != "test" {
		return goTestInvocation{}, false
	}
	inv := goTestInvocation{Tags: map[string]bool{}}
	args := words[i+2:]
	// Flags of go test / the test binary that take a separate value.
	valued := map[string]bool{
		"-tags": true, "-run": true, "-timeout": true, "-count": true, "-parallel": true,
		"-coverpkg": true, "-coverprofile": true, "-covermode": true, "-p": true, "-skip": true,
		"-bench": true, "-cpu": true, "-o": true, "-exec": true, "-json": false, "-ldflags": true,
		"-gcflags": true, "-mod": true, "-benchtime": true, "-shuffle": true, "-memprofile": true,
		"-cpuprofile": true, "-outputdir": true, "-trace": true, "-blockprofile": true,
	}
	for j := 0; j < len(args); j++ {
		a := args[j]
		if a == "--" || a == "-args" {
			break
		}
		if strings.HasPrefix(a, "-") {
			name, val, hasEq := strings.Cut(strings.TrimPrefix(a, "-"), "=")
			name = "-" + strings.TrimPrefix(name, "-")
			if !hasEq && valued[name] && j+1 < len(args) {
				val = args[j+1]
				j++
			}
			switch name {
			case "-tags":
				for _, tg := range strings.FieldsFunc(val, func(r rune) bool { return r == ',' || r == ' ' }) {
					inv.Tags[tg] = true
				}
			case "-run":
				inv.Run = val
			case "-skip":
				inv.Skip = val
			}
			continue
		}
		p := a
		if strings.HasPrefix(p, "github.com/lenaxia/llmsafespaces/") {
			p = strings.TrimPrefix(p, "github.com/lenaxia/llmsafespaces/")
		} else if p == "." || p == "./..." || strings.HasPrefix(p, "./") || strings.HasPrefix(p, "../") {
			p = filepath.ToSlash(filepath.Clean(filepath.Join(wd, p)))
			if strings.HasSuffix(a, "/...") || a == "./..." {
				p = strings.TrimSuffix(p, "/...")
				if p == "..." {
					p = "."
				}
				p += "/..."
			}
		} else {
			continue // not a package of this module (e.g. a stray word)
		}
		inv.Pkgs = append(inv.Pkgs, p)
	}
	if len(inv.Pkgs) == 0 {
		inv.Pkgs = []string{filepath.ToSlash(filepath.Clean(filepath.Join(wd, ".")))}
	}
	return inv, true
}

// --- discovery of tagged tests ---------------------------------------------

func evalTags(expr constraint.Expr, tags map[string]bool) bool {
	if expr == nil {
		return true
	}
	return expr.Eval(func(tag string) bool {
		switch {
		case tag == "linux" || tag == "unix" || tag == "amd64" || tag == "gc" || tag == "cgo":
			return true
		case strings.HasPrefix(tag, "go1."):
			return true
		}
		return tags[tag]
	})
}

func fileConstraint(src []byte) constraint.Expr {
	for _, line := range strings.Split(string(src), "\n") {
		l := strings.TrimSpace(line)
		if strings.HasPrefix(l, "package ") {
			return nil
		}
		if constraint.IsGoBuild(l) {
			if e, err := constraint.Parse(l); err == nil {
				return e
			}
		}
	}
	return nil
}

// isGuardTagged: the file builds under one of guardTags but not without.
func isGuardTagged(expr constraint.Expr) bool {
	if expr == nil || evalTags(expr, map[string]bool{}) {
		return false
	}
	// Try every assignment of the tags the expression names: tagged if
	// some assignment with a guard tag set builds the file (so
	// `integration && extra` counts, `!integration` does not).
	var names []string
	seen := map[string]bool{}
	var walk func(constraint.Expr)
	walk = func(e constraint.Expr) {
		switch x := e.(type) {
		case *constraint.AndExpr:
			walk(x.X)
			walk(x.Y)
		case *constraint.OrExpr:
			walk(x.X)
			walk(x.Y)
		case *constraint.NotExpr:
			walk(x.X)
		case *constraint.TagExpr:
			if !seen[x.Tag] {
				seen[x.Tag] = true
				names = append(names, x.Tag)
			}
		}
	}
	walk(expr)
	if len(names) > 12 {
		names = names[:12]
	}
	for mask := 0; mask < 1<<len(names); mask++ {
		set := map[string]bool{}
		guard := false
		for i, n := range names {
			if mask&(1<<i) != 0 {
				set[n] = true
				for _, g := range guardTags {
					guard = guard || n == g
				}
			}
		}
		if guard && evalTags(expr, set) {
			return true
		}
	}
	return false
}

var skipDirs = map[string]bool{"node_modules": true, "vendor": true, "testdata": true, ".git": true, "sdks": true}

func collectTaggedTests(t *testing.T, root string) []taggedTest {
	t.Helper()
	type pkgFile struct {
		rel  string
		expr constraint.Expr
		file *ast.File
	}
	byPkg := map[string][]pkgFile{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && (skipDirs[d.Name()] || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		f, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
		if err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		dir := filepath.ToSlash(filepath.Dir(rel))
		byPkg[dir] = append(byPkg[dir], pkgFile{rel: rel, expr: fileConstraint(src), file: f})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	isTestFunc := func(fd *ast.FuncDecl) bool {
		n := fd.Name.Name
		if !strings.HasPrefix(n, "Test") || n == "TestMain" {
			return false
		}
		if len(n) > 4 {
			if r := n[4]; r >= 'a' && r <= 'z' {
				return false
			}
		}
		return true
	}
	var out []taggedTest
	for dir, files := range byPkg {
		// Suite runners: top-level tests whose body calls suite.Run; map
		// each suite type that the body names to the runner.
		type runner struct {
			name string
			expr constraint.Expr
			body string
		}
		var runners []runner
		for _, pf := range files {
			for _, d := range pf.file.Decls {
				fd, ok := d.(*ast.FuncDecl)
				if !ok || fd.Recv != nil || fd.Body == nil || !isTestFunc(fd) {
					continue
				}
				start, end := fset.Position(fd.Body.Pos()).Offset, fset.Position(fd.Body.End()).Offset
				src, _ := os.ReadFile(filepath.Join(root, pf.rel))
				body := string(src[start:end])
				if strings.Contains(body, "suite.Run(") {
					runners = append(runners, runner{fd.Name.Name, pf.expr, body})
				}
			}
		}
		for _, pf := range files {
			tagged := isGuardTagged(pf.expr)
			for _, d := range pf.file.Decls {
				fd, ok := d.(*ast.FuncDecl)
				if !ok || !isTestFunc(fd) {
					continue
				}
				if fd.Recv == nil {
					if tagged {
						out = append(out, taggedTest{Key: pf.rel + ":" + fd.Name.Name, Pkg: dir, Expr: pf.expr, Name: fd.Name.Name})
					}
					continue
				}
				if len(fd.Recv.List) != 1 {
					continue
				}
				typ := fd.Recv.List[0].Type
				if st, ok := typ.(*ast.StarExpr); ok {
					typ = st.X
				}
				id, ok := typ.(*ast.Ident)
				if !ok {
					continue
				}
				// A suite method is tagged if its own file or its runner's
				// file is tagged.
				re := regexp.MustCompile(`(\b|new|New)` + regexp.QuoteMeta(id.Name) + `\b`)
				var found []runner
				for _, r := range runners {
					if re.MatchString(r.body) {
						found = append(found, r)
					}
				}
				for _, r := range found {
					if !tagged && !isGuardTagged(r.expr) {
						continue
					}
					out = append(out, taggedTest{
						Key: pf.rel + ":" + id.Name + "." + fd.Name.Name, Pkg: dir, Expr: pf.expr,
						Name: r.name, Method: fd.Name.Name, RunnerExpr: r.expr,
					})
				}
				if len(found) == 0 && tagged {
					// No runner: never runs anywhere. Report it with an
					// empty runner name, which no -run can match.
					out = append(out, taggedTest{Key: pf.rel + ":" + id.Name + "." + fd.Name.Name, Pkg: dir, Expr: pf.expr, Method: fd.Name.Name})
				}
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// --- matching --------------------------------------------------------------

// splitRunPattern splits a -run or -skip value the way the testing package
// does (testing/match.go splitRegexp): into alternatives on '|', and each
// alternative into per-level patterns on '/', both outside of [] and ().
func splitRunPattern(s string) [][]string {
	var alts [][]string
	var cur []string
	cs, cp := 0, 0
	for i := 0; i < len(s); {
		switch s[i] {
		case '[':
			cs++
		case ']':
			if cs--; cs < 0 {
				cs = 0
			}
		case '(':
			if cs == 0 {
				cp++
			}
		case ')':
			if cs == 0 {
				cp--
			}
		case '\\':
			i++
		case '/', '|':
			if cs == 0 && cp == 0 {
				cur = append(cur, s[:i])
				if s[i] == '|' {
					alts = append(alts, cur)
					cur = nil
				}
				s = s[i+1:]
				i = 0
				continue
			}
		}
		i++
	}
	return append(alts, append(cur, s))
}

// patternMatches mirrors testing's filterMatch.matches for the name
// elements elem: ok when some alternative matches every level elem has,
// partial when that alternative has more levels than elem.
func patternMatches(alts [][]string, elem []string) (ok, partial bool, err error) {
	for _, levels := range alts {
		hit := true
		for i, name := range elem {
			if i >= len(levels) {
				break
			}
			re, err := regexp.Compile(levels[i])
			if err != nil {
				return false, false, err
			}
			if !re.MatchString(name) {
				hit = false
				break
			}
		}
		if hit {
			return true, len(elem) < len(levels), nil
		}
	}
	return false, false, nil
}

func pkgCovered(pattern, pkg string) bool {
	if strings.HasSuffix(pattern, "/...") {
		p := strings.TrimSuffix(pattern, "/...")
		return p == "." || pkg == p || strings.HasPrefix(pkg, p+"/")
	}
	return pattern == pkg
}

func selects(inv goTestInvocation, tt taggedTest) (bool, error) {
	if !evalTags(tt.Expr, inv.Tags) {
		return false, nil
	}
	if tt.Method != "" && !evalTags(tt.RunnerExpr, inv.Tags) {
		return false, nil
	}
	covered := false
	for _, p := range inv.Pkgs {
		if pkgCovered(p, tt.Pkg) {
			covered = true
			break
		}
	}
	if !covered {
		return false, nil
	}
	if tt.Name == "" {
		return false, nil
	}
	names := []string{tt.Name}
	if tt.Method != "" {
		names = append(names, tt.Method)
	}
	// A suite method runs only if its runner runs too, so check every
	// prefix of the name: -run must match it, and -skip must not match it
	// fully (a partial -skip match skips only deeper subtests).
	for n := 1; n <= len(names); n++ {
		elem := names[:n]
		if inv.Run != "" {
			ok, _, err := patternMatches(splitRunPattern(inv.Run), elem)
			if err != nil {
				return false, fmt.Errorf("%s: bad -run %q: %w", inv.Source, inv.Run, err)
			}
			if !ok {
				return false, nil
			}
		}
		if inv.Skip != "" {
			skip, partial, err := patternMatches(splitRunPattern(inv.Skip), elem)
			if err != nil {
				return false, fmt.Errorf("%s: bad -skip %q: %w", inv.Source, inv.Skip, err)
			}
			if skip && !partial {
				return false, nil
			}
		}
	}
	return true, nil
}

// unselectedTests returns the tagged tests that no invocation selects, and
// for each selected test the first invocation that selects it. A suite
// method run by more than one runner (e.g. pkg/board's TestBoardSuite and
// TestBoardSuiteConstrainedPool) is collected once per runner; it counts as
// selected if any runner instance is, and all holds one entry per Key.
func unselectedTests(t *testing.T, root string) (unselected []string, selectedBy map[string]string, all []taggedTest) {
	t.Helper()
	invs := collectInvocations(t, root)
	instances := collectTaggedTests(t, root)
	selectedBy = map[string]string{}
	seen := map[string]bool{}
	for _, tt := range instances {
		if !seen[tt.Key] {
			seen[tt.Key] = true
			all = append(all, tt)
		}
		if _, ok := selectedBy[tt.Key]; ok {
			continue
		}
		for _, inv := range invs {
			ok, err := selects(inv, tt)
			if err != nil {
				t.Fatal(err)
			}
			if ok {
				selectedBy[tt.Key] = inv.Source
				break
			}
		}
	}
	for _, tt := range all {
		if _, ok := selectedBy[tt.Key]; !ok {
			unselected = append(unselected, tt.Key)
		}
	}
	return unselected, selectedBy, all
}

// --- the tests -------------------------------------------------------------

func TestIntegrationSelection_EveryTaggedTestHasACILane(t *testing.T) {
	root := repoRoot(t)
	unselected, selectedBy, all := unselectedTests(t, root)
	if len(all) < 500 {
		t.Fatalf("found only %d integration/envtest-tagged tests; the discovery is broken (the audit counted ~900)", len(all))
	}
	var bad []string
	for _, k := range unselected {
		if _, ok := unselectedAllowlist[k]; ok {
			continue
		}
		if _, ok := pendingSelection[k]; ok {
			continue
		}
		bad = append(bad, k)
	}
	t.Logf("%d tagged tests, %d selected by a CI lane, %d allowlisted, %d pending", len(all), len(selectedBy), len(unselectedAllowlist), len(pendingSelection))
	if len(bad) > 0 {
		t.Errorf("%d integration/envtest-tagged tests match no CI lane selector, so they never run in CI:\n  %s\n\n"+
			"Fix: add the test to a workflow step's `go test -tags ... -run` (or a Makefile target a workflow calls), "+
			"or, if it genuinely cannot run in CI, add it to unselectedAllowlist in %s with the reason.",
			len(bad), strings.Join(bad, "\n  "), "tests/ghaworkflows/integration_selection_test.go")
	}
}

func TestIntegrationSelection_AllowlistIsCurrent(t *testing.T) {
	root := repoRoot(t)
	_, selectedBy, all := unselectedTests(t, root)
	exists := map[string]bool{}
	for _, tt := range all {
		exists[tt.Key] = true
	}
	for k, why := range unselectedAllowlist {
		if strings.TrimSpace(why) == "" {
			t.Errorf("unselectedAllowlist[%q] has no reason", k)
		}
		if !exists[k] {
			t.Errorf("unselectedAllowlist[%q]: no such tagged test any more; remove the entry", k)
		} else if src, ok := selectedBy[k]; ok {
			t.Errorf("unselectedAllowlist[%q]: now selected by %s; remove the entry", k, src)
		}
	}
	for k, pr := range pendingSelection {
		if !exists[k] {
			t.Errorf("pendingSelection[%q] (%s): no such tagged test any more; remove the entry", k, pr)
		} else if src, ok := selectedBy[k]; ok {
			t.Logf("pendingSelection[%q]: %s has landed (selected by %s); remove the entry", k, pr, src)
		}
	}
}

// The guard must fail on a tagged test that no lane selects. The fixture
// repo under testdata/integration_selection has one workflow, one Makefile
// target, and tagged tests that are, and are not, selected.
func TestIntegrationSelection_FixtureOrphanIsReported(t *testing.T) {
	root := filepath.Join("testdata", "integration_selection")
	unselected, selectedBy, all := unselectedTests(t, root)
	want := []string{
		"pkg/a/a_integration_test.go:SuiteA.TestNotInRun",
		"pkg/a/a_integration_test.go:TestOrphanNoSelector",
		"pkg/b/b_envtest_test.go:TestEnvtestOnlyInDisabledJob",
		"pkg/c/c2_integration_test.go:TestWrongTagSet",
		"pkg/d/d_integration_test.go:SuiteD.TestDropped",
		"pkg/d/d_integration_test.go:TestSkippedByItsOnlyLane",
		"pkg/e/e_integration_test.go:SuiteF.TestOrphanedTwice",
		"pkg/e/e_integration_test.go:TestSuiteE",
		"pkg/e/e_integration_test.go:TestSuiteF",
		"pkg/e/e_integration_test.go:TestSuiteFAlt",
	}
	if strings.Join(unselected, "\n") != strings.Join(want, "\n") {
		t.Errorf("unselected:\n  got  %q\n  want %q\nselected: %v", unselected, want, selectedBy)
	}
	wantSelected := map[string]string{
		"pkg/a/a_integration_test.go:TestSelectedByRun":     "ci.yml",
		"pkg/a/a_integration_test.go:SuiteA.TestInRun":      "ci.yml",
		"pkg/b/b_envtest_test.go:TestEnvtestSelected":       "Makefile:fixture-envtest",
		"pkg/c/c_integration_test.go:TestWholePackage":      "Makefile:fixture-inner",
		"pkg/c/c2_integration_test.go:TestWrongTagSet":      "",
		"pkg/a/a_untagged_test.go:TestUntaggedNeverCounted": "",
		"pkg/d/d_integration_test.go:TestRunsBesideTheSkip": "ci.yml",
		"pkg/d/d_integration_test.go:SuiteD.TestKept":       "ci.yml",
		"pkg/e/e_integration_test.go:SuiteE.TestShared":     "ci.yml",
	}
	for k, src := range wantSelected {
		got, ok := selectedBy[k]
		switch {
		case src == "" && ok:
			t.Errorf("%s should not be selected, got %s", k, got)
		case src != "" && !strings.HasPrefix(got, src):
			t.Errorf("%s: selected by %q, want prefix %q", k, got, src)
		}
	}
	// pkg/e's suites each have two runners; every key appears once.
	seen := map[string]bool{}
	for _, tt := range all {
		if seen[tt.Key] {
			t.Errorf("%s collected more than once", tt.Key)
		}
		seen[tt.Key] = true
	}
	for _, tt := range all {
		if strings.Contains(tt.Key, "Untagged") || strings.Contains(tt.Key, "NotIntegration") {
			t.Errorf("%s is not integration/envtest-tagged but was collected", tt.Key)
		}
	}
}

func TestIntegrationSelection_SplitRunPattern(t *testing.T) {
	cases := map[string][][]string{
		"TestA":                   {{"TestA"}},
		"TestSuite/(A|B/C)":       {{"TestSuite", "(A|B/C)"}},
		"TestSuite/(TestA|TestB)": {{"TestSuite", "(TestA|TestB)"}},
		"TestX/[a/b]/y":           {{"TestX", "[a/b]", "y"}},
		`TestX\/y`:                {{`TestX\/y`}},
		"TestA|TestS/(M)":         {{"TestA"}, {"TestS", "(M)"}},
		"TestA|[|]|B":             {{"TestA"}, {"[|]"}, {"B"}},
	}
	for in, want := range cases {
		if got := splitRunPattern(in); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("splitRunPattern(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestIntegrationSelection_ParseGoTest(t *testing.T) {
	cmds := shellCommands("OPENCODE_BINARY=\"${X}\" go test -tags=integration -timeout 600s -count=1 \\\n  -run 'TestA|TestB' ./pkg/x/ ./pkg/y/... && echo done\n")
	if len(cmds) != 2 {
		t.Fatalf("commands: %q", cmds)
	}
	inv, ok := parseGoTest(cmds[0], "")
	if !ok || !inv.Tags["integration"] || inv.Run != "TestA|TestB" || strings.Join(inv.Pkgs, ",") != "pkg/x,pkg/y/..." {
		t.Fatalf("parsed %+v ok=%v", inv, ok)
	}
	inv, _ = parseGoTest(shellCommands("go test -tags 'integration envtest' -run=^TestZ$ ./...")[0], "sub")
	if !inv.Tags["envtest"] || !inv.Tags["integration"] || inv.Run != "^TestZ$" || inv.Pkgs[0] != "sub/..." {
		t.Fatalf("parsed %+v", inv)
	}
	inv, _ = parseGoTest(shellCommands("go test -tags integration -skip '^TestS$' -run TestA ./x/")[0], "")
	if inv.Skip != "^TestS$" || inv.Run != "TestA" || inv.Pkgs[0] != "x" {
		t.Fatalf("parsed %+v", inv)
	}
}

// selects mirrors go test's -run/-skip semantics (testing/match.go).
func TestIntegrationSelection_SelectsHonoursSkip(t *testing.T) {
	top := taggedTest{Name: "TestA", Pkg: "."}
	method := taggedTest{Name: "TestS", Method: "TestM", Pkg: "."}
	cases := []struct {
		run, skip string
		tt        taggedTest
		want      bool
	}{
		{"", "", top, true},
		{"", "^TestA$", top, false},
		{"", "TestA/Sub", top, true}, // partial skip: only subtests skipped
		{"TestA|TestB", "TestB", top, true},
		{"", "^TestS$", method, false}, // runner skipped => methods never run
		{"", "TestS/TestM", method, false},
		{"", "TestS/TestOther", method, true},
		{"", "TestX|TestS/TestM", method, false},
		{"TestS/TestM", "", method, true},
		{"TestS/TestOther", "", method, false},
		{"TestA|TestS/TestM", "", method, true},
		{"TestA|TestS/TestM", "", top, true},
	}
	for _, c := range cases {
		got, err := selects(goTestInvocation{Tags: map[string]bool{}, Run: c.run, Skip: c.skip, Pkgs: []string{"."}}, c.tt)
		if err != nil {
			t.Fatal(err)
		}
		if got != c.want {
			t.Errorf("run=%q skip=%q %s/%s: selected=%v, want %v", c.run, c.skip, c.tt.Name, c.tt.Method, got, c.want)
		}
	}
}
