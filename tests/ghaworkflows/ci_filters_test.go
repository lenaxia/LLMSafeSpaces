// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package ghaworkflows

// ci_filters_test.go: pins for the per-PR CI cost cut
// (docs/ci/workflow-costs.md, tsk-basic-okra-rockets).
//
// The PR workflows gate their heavy jobs on path filters
// (.github/ci-filters.txt, evaluated by hack/ci-filters.sh in each
// workflow's detect step). Three ways that goes wrong silently:
//
//   - a required check stops reporting on some PR shape (the aggregator
//     is skipped, or a job it needs never resolves);
//   - a job that should run is skipped because a job it needs was
//     filtered out (GitHub skips a dependent of a skipped job unless its
//     `if:` carries a status function), and the aggregator counts that
//     skip as a pass;
//   - the doc and the filters drift apart.
//
// So this file simulates GitHub's job scheduler. For each PR shape it
// runs the workflow's own detect step (with a `git` shim that prints the
// shape's files), evaluates every job's `if:` with a small evaluator of
// GitHub's expression language, and expands the build matrices. The pins
// then read the resulting job sets.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"unicode"

	"gopkg.in/yaml.v3"
)

const (
	ciFiltersFile = ".github/ci-filters.txt"
	ciFiltersHack = "hack/ci-filters.sh"
	costsDoc      = "docs/ci/workflow-costs.md"
)

// ---------------------------------------------------------------------------
// A small evaluator for GitHub Actions expressions: literals, contexts
// (github.event_name, needs.<job>.result, needs.<job>.outputs.<name>),
// ! && || == != and parentheses, the status functions, fromJSON.

type exprCtx struct {
	event    string
	needs    map[string]simJob // direct needs only, as on GitHub
	failure  bool
	canceled bool
}

type simExprParser struct {
	toks []string
	pos  int
	ctx  exprCtx
	err  error
}

var simExprTok = regexp.MustCompile(`\s*(\|\||&&|==|!=|!|\(|\)|,|'(?:[^']|'')*'|[A-Za-z_][A-Za-z0-9_.\-]*|\d+)`)

func tokenizeExpr(s string) ([]string, error) {
	var out []string
	rest := strings.TrimSpace(s)
	for rest != "" {
		m := simExprTok.FindStringSubmatchIndex(rest)
		if m == nil || m[0] != 0 {
			return nil, fmt.Errorf("cannot tokenize %q at %q", s, rest)
		}
		out = append(out, rest[m[2]:m[3]])
		rest = strings.TrimLeftFunc(rest[m[1]:], unicode.IsSpace)
	}
	return out, nil
}

func stripExprWrapper(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "${{") && strings.HasSuffix(s, "}}") {
		s = strings.TrimSpace(s[3 : len(s)-2])
	}
	return s
}

func evalExpr(s string, ctx exprCtx) (any, error) {
	toks, err := tokenizeExpr(stripExprWrapper(s))
	if err != nil {
		return nil, err
	}
	p := &simExprParser{toks: toks, ctx: ctx}
	v := p.or()
	if p.err == nil && p.pos != len(p.toks) {
		p.err = fmt.Errorf("trailing tokens %v", p.toks[p.pos:])
	}
	if p.err != nil {
		return nil, fmt.Errorf("%q: %w", s, p.err)
	}
	return v, nil
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case float64:
		return x != 0
	default:
		return true
	}
}

func (p *simExprParser) peek() string {
	if p.pos < len(p.toks) {
		return p.toks[p.pos]
	}
	return ""
}

func (p *simExprParser) next() string {
	t := p.peek()
	p.pos++
	return t
}

func (p *simExprParser) or() any {
	v := p.and()
	for p.peek() == "||" {
		p.next()
		r := p.and()
		if !truthy(v) {
			v = r
		}
	}
	return v
}

func (p *simExprParser) and() any {
	v := p.cmp()
	for p.peek() == "&&" {
		p.next()
		r := p.cmp()
		if truthy(v) {
			v = r
		}
	}
	return v
}

func looseEqual(a, b any) bool {
	as, aok := a.(string)
	bs, bok := b.(string)
	if aok && bok {
		return strings.EqualFold(as, bs)
	}
	return fmt.Sprint(a) == fmt.Sprint(b)
}

func (p *simExprParser) cmp() any {
	v := p.unary()
	for p.peek() == "==" || p.peek() == "!=" {
		op := p.next()
		r := p.unary()
		eq := looseEqual(v, r)
		if op == "==" {
			v = eq
		} else {
			v = !eq
		}
	}
	return v
}

func (p *simExprParser) unary() any {
	if p.peek() == "!" {
		p.next()
		return !truthy(p.unary())
	}
	return p.primary()
}

func (p *simExprParser) primary() any {
	t := p.next()
	switch {
	case t == "(":
		v := p.or()
		if p.next() != ")" {
			p.err = fmt.Errorf("missing )")
		}
		return v
	case strings.HasPrefix(t, "'"):
		return strings.ReplaceAll(t[1:len(t)-1], "''", "'")
	case t == "true":
		return true
	case t == "false":
		return false
	case t == "null":
		return nil
	case t != "" && t[0] >= '0' && t[0] <= '9':
		f, _ := strconv.ParseFloat(t, 64)
		return f
	}
	if p.peek() == "(" {
		p.next()
		var args []any
		for p.peek() != ")" && p.err == nil && p.peek() != "" {
			args = append(args, p.or())
			if p.peek() == "," {
				p.next()
			}
		}
		if p.next() != ")" {
			p.err = fmt.Errorf("missing ) after %s(", t)
		}
		return p.call(t, args)
	}
	return p.context(t)
}

func (p *simExprParser) call(name string, args []any) any {
	switch name {
	case "always":
		return true
	case ghCanceledResult:
		return p.ctx.canceled
	case "failure":
		return p.ctx.failure
	case "success":
		for _, n := range p.ctx.needs {
			if n.result != "success" {
				return false
			}
		}
		return !p.ctx.failure && !p.ctx.canceled
	case "fromJSON":
		if len(args) != 1 {
			p.err = fmt.Errorf("fromJSON wants 1 arg")
			return nil
		}
		var v any
		if err := json.Unmarshal([]byte(fmt.Sprint(args[0])), &v); err != nil {
			p.err = fmt.Errorf("fromJSON(%q): %w", args[0], err)
		}
		return v
	}
	p.err = fmt.Errorf("unsupported function %s()", name)
	return nil
}

func (p *simExprParser) context(path string) any {
	parts := strings.Split(path, ".")
	switch {
	case path == "github.event_name":
		return p.ctx.event
	case path == "github.ref":
		return simRef(p.ctx.event)
	case parts[0] == "needs" && len(parts) >= 3:
		n, ok := p.ctx.needs[parts[1]]
		if !ok {
			p.err = fmt.Errorf("needs.%s is not a direct need", parts[1])
			return nil
		}
		switch {
		case parts[2] == "result" && len(parts) == 3:
			return n.result
		case parts[2] == "outputs" && len(parts) == 4:
			return n.outputs[parts[3]]
		}
	}
	p.err = fmt.Errorf("unsupported context %q", path)
	return nil
}

// simRef is github.ref for a simulated event: main for the events that
// run on main, a PR merge ref for pull_request, the queue's ref for
// merge_group.
func simRef(event string) string {
	switch event {
	case "pull_request":
		return "refs/pull/1/merge"
	case "merge_group":
		return "refs/heads/gh-readonly-queue/main/pr-1-0000000"
	}
	return "refs/heads/main"
}

var statusFunc = regexp.MustCompile(`\b(always|` + ghCanceledResult + `|failure|success)\(\)`)

// ---------------------------------------------------------------------------
// The scheduler simulation.

type simStep struct {
	ID  string            `yaml:"id"`
	Run string            `yaml:"run"`
	Env map[string]string `yaml:"env"`
}

type simJobSpec struct {
	Name     string            `yaml:"name"`
	If       string            `yaml:"if"`
	Needs    yaml.Node         `yaml:"needs"`
	Outputs  map[string]string `yaml:"outputs"`
	Steps    []simStep         `yaml:"steps"`
	Strategy struct {
		Matrix yaml.Node `yaml:"matrix"`
	} `yaml:"strategy"`
}

type simWorkflow struct {
	file  string
	on    map[string]yaml.Node
	order []string
	jobs  map[string]simJobSpec
}

type simJob struct {
	result    string // success | skipped
	outputs   map[string]string
	instances int // matrix legs (1 without a matrix, 0 when skipped)
	platforms []string
}

func loadSimWorkflow(t *testing.T, rel string) simWorkflow {
	t.Helper()
	var raw struct {
		On   map[string]yaml.Node `yaml:"on"`
		Jobs yaml.Node            `yaml:"jobs"`
	}
	if err := yaml.Unmarshal([]byte(readFile(t, filepath.Join(repoRoot(t), rel))), &raw); err != nil {
		t.Fatalf("parse %s: %v", rel, err)
	}
	wf := simWorkflow{file: rel, on: raw.On, jobs: map[string]simJobSpec{}}
	for i := 0; i+1 < len(raw.Jobs.Content); i += 2 {
		id := raw.Jobs.Content[i].Value
		var j simJobSpec
		if err := raw.Jobs.Content[i+1].Decode(&j); err != nil {
			t.Fatalf("%s: decode job %s: %v", rel, id, err)
		}
		wf.order = append(wf.order, id)
		wf.jobs[id] = j
	}
	return wf
}

func (j simJobSpec) needList(t *testing.T) []string {
	t.Helper()
	switch j.Needs.Kind {
	case 0:
		return nil
	case yaml.ScalarNode:
		return []string{j.Needs.Value}
	}
	var out []string
	if err := j.Needs.Decode(&out); err != nil {
		t.Fatalf("decode needs: %v", err)
	}
	return out
}

// stepOutputRef: a job output that forwards one step output.
var stepOutputRef = regexp.MustCompile(`^\$\{\{\s*steps\.([A-Za-z0-9_-]+)\.outputs\.([A-Za-z0-9_-]+)\s*\}\}$`)

// runDetectStep executes a detect step's own `run:` script the way the
// runner would, with `git` shimmed to print files (one per line).
func runDetectStep(t *testing.T, wf simWorkflow, jobID string, step simStep, event string, files []string) map[string]string {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	tmp := t.TempDir()
	shimDir := filepath.Join(tmp, "bin")
	if err := os.MkdirAll(shimDir, 0o755); err != nil {
		t.Fatal(err)
	}
	list := filepath.Join(tmp, "files")
	body := ""
	if len(files) > 0 {
		body = strings.Join(files, "\n") + "\n"
	}
	if err := os.WriteFile(list, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	shim := "#!/bin/sh\n" +
		"case \"$*\" in\n" +
		"  'diff --name-only origin/main...HEAD') cat \"" + list + "\" ;;\n" +
		"  *) echo \"git shim: unexpected git $*\" >&2; exit 1 ;;\n" +
		"esac\n"
	if err := os.WriteFile(filepath.Join(shimDir, "git"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(tmp, "github_output")
	runnerTemp := filepath.Join(tmp, "runner")
	if err := os.MkdirAll(runnerTemp, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-e", "-c", step.Run)
	cmd.Dir = repoRoot(t)
	cmd.Env = append(os.Environ(),
		"PATH="+shimDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"GITHUB_OUTPUT="+out,
		"RUNNER_TEMP="+runnerTemp,
	)
	for k, v := range step.Env {
		if stripExprWrapper(v) != "github.event_name" {
			t.Fatalf("%s/%s: detect-step env %s=%q: the simulation only substitutes github.event_name", wf.file, jobID, k, v)
		}
		cmd.Env = append(cmd.Env, k+"="+event)
	}
	stdout, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s/%s detect step failed (event %s, files %q): %v\n%s", wf.file, jobID, event, files, err, stdout)
	}
	got := map[string]string{}
	b, _ := os.ReadFile(out)
	for _, line := range strings.Split(string(b), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			got[k] = v
		}
	}
	return got
}

// simulate schedules every job of wf for one event and changed-file set,
// assuming each job that runs succeeds.
func simulate(t *testing.T, wf simWorkflow, event string, files []string) map[string]simJob {
	t.Helper()
	done := map[string]simJob{}
	var visit func(id string, stack []string) simJob
	visit = func(id string, stack []string) simJob {
		if r, ok := done[id]; ok {
			return r
		}
		for _, s := range stack {
			if s == id {
				t.Fatalf("%s: needs cycle through %s", wf.file, id)
			}
		}
		spec, ok := wf.jobs[id]
		if !ok {
			t.Fatalf("%s: unknown job %q", wf.file, id)
		}
		ctx := exprCtx{event: event, needs: map[string]simJob{}}
		for _, n := range spec.needList(t) {
			ctx.needs[n] = visit(n, append(stack, id))
		}
		cond := strings.TrimSpace(spec.If)
		run := true
		if cond != "" || len(ctx.needs) > 0 {
			expr := cond
			if expr == "" {
				expr = "success()"
			} else if !statusFunc.MatchString(expr) {
				expr = "success() && (" + stripExprWrapper(expr) + ")"
			}
			v, err := evalExpr(expr, ctx)
			if err != nil {
				t.Fatalf("%s: job %s if: %v", wf.file, id, err)
			}
			run = truthy(v)
		}
		res := simJob{result: "skipped", outputs: map[string]string{}}
		if run {
			res.result = "success"
			res.instances = 1
			stepOut := map[string]map[string]string{}
			for name, ref := range spec.Outputs {
				m := stepOutputRef.FindStringSubmatch(strings.TrimSpace(ref))
				if m == nil {
					t.Fatalf("%s/%s: output %s=%q is not a plain steps.<id>.outputs.<name> reference", wf.file, id, name, ref)
				}
				if _, ok := stepOut[m[1]]; !ok {
					stepOut[m[1]] = map[string]string{}
					var step *simStep
					for i := range spec.Steps {
						if spec.Steps[i].ID == m[1] {
							step = &spec.Steps[i]
						}
					}
					if step == nil {
						t.Fatalf("%s/%s: output %s reads missing step %q", wf.file, id, name, m[1])
					}
					// Only path-filter steps feed gates; other outputs
					// (build metadata) stay empty.
					if strings.Contains(step.Run, "git diff --name-only") {
						stepOut[m[1]] = runDetectStep(t, wf, id, *step, event, files)
					}
				}
				res.outputs[name] = stepOut[m[1]][m[2]]
			}
			if spec.Strategy.Matrix.Kind == yaml.MappingNode {
				var mx map[string]yaml.Node
				if err := spec.Strategy.Matrix.Decode(&mx); err != nil {
					t.Fatalf("%s/%s: matrix: %v", wf.file, id, err)
				}
				inc, ok := mx["include"]
				if !ok || len(mx) != 1 {
					t.Fatalf("%s/%s: the simulation only models include-only matrices", wf.file, id)
				}
				var legs []any
				if inc.Kind == yaml.ScalarNode {
					v, err := evalExpr(inc.Value, ctx)
					if err != nil {
						t.Fatalf("%s/%s: matrix include: %v", wf.file, id, err)
					}
					l, ok := v.([]any)
					if !ok {
						t.Fatalf("%s/%s: matrix include evaluated to %T, want a list", wf.file, id, v)
					}
					legs = l
				} else if err := inc.Decode(&legs); err != nil {
					t.Fatalf("%s/%s: matrix include: %v", wf.file, id, err)
				}
				res.instances = len(legs)
				for _, l := range legs {
					if m, ok := l.(map[string]any); ok {
						res.platforms = append(res.platforms, fmt.Sprint(m["platform"]))
					}
				}
				sort.Strings(res.platforms)
			}
		}
		done[id] = res
		return res
	}
	for _, id := range wf.order {
		visit(id, nil)
	}
	return done
}

func ranJobs(sim map[string]simJob) []string {
	var out []string
	for id, j := range sim {
		if j.result == "success" {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// ---------------------------------------------------------------------------
// PR shapes. Each is a real-looking changed-file list; `ciRuns` is the set
// of ci.yml jobs that must run for it (the inventory's "after" column).

type prShape struct {
	name   string
	files  []string
	ciRuns []string
}

var goImageBuilds = []string{"build-api", "build-controller", "build-relay-router", "build-relay-proxy", "build-runtime", "build-agentd", "build-opencode", "build-pi"}

func withJobs(base []string, more ...[]string) []string {
	out := append([]string{}, base...)
	for _, m := range more {
		out = append(out, m...)
	}
	sort.Strings(out)
	return out
}

var (
	ciAlways  = []string{"changes", "lint", "pin-bump-gate", "required"}
	ciGoSuite = []string{"test-full", "test-root-seams", "coverage-delta", "board-generation-suite", "origin-plugin-pin", "prepare"}
	ciSDK     = []string{"sdk-contract", "sdk-canary"}
)

var prShapes = []prShape{
	{"docs only", []string{"docs/guide/install.md", "design/0090-x.md", "worklogs/NNNN_2027-01-01_x.md", "README.md", "reports/audits/a.md"}, withJobs(ciAlways)},
	{"doc a Go test reads", []string{"docs/api/mcp.md"}, withJobs(ciAlways, ciGoSuite)},
	{"tests only", []string{"pkg/board/engine_test.go", "controller/internal/workspace/testdata/x.yaml"}, withJobs(ciAlways, ciGoSuite)},
	{"frontend only", []string{"frontend/src/App.tsx"}, withJobs(ciAlways, ciGoSuite, []string{"frontend-test", "build-frontend"})},
	{"api Go code", []string{"api/internal/handlers/workspaces.go"}, withJobs(ciAlways, ciGoSuite, ciSDK, goImageBuilds)},
	{"controller Go code", []string{"controller/internal/workspace/pod.go"}, withJobs(ciAlways, ciGoSuite, goImageBuilds)},
	{"abi schema", []string{"pkg/abi/llmsafespaces/v1/harness.proto"}, withJobs(ciAlways, ciGoSuite, ciSDK, goImageBuilds, []string{"abi-schema"})},
	{"a Dockerfile", []string{"runtimes/pi/Dockerfile"}, withJobs(ciAlways, ciGoSuite, goImageBuilds)},
	{"helm chart", []string{"helm/templates/api-deployment.yaml"}, withJobs(ciAlways, ciGoSuite)},
	{"TLA spec", []string{"spec/tla/SprintBoard.tla"}, withJobs(ciAlways, ciGoSuite)},
	{"the TLA README", []string{"spec/tla/README.md"}, withJobs(ciAlways, ciGoSuite)},
	{"empty diff (fail-safe)", nil, nil}, // nil: everything but the off-PR jobs
}

// offPRJobs are the ci.yml jobs that never run on a pull_request event.
var offPRJobs = []string{"test", "track-red", "merge-api", "merge-controller", "merge-relay-router", "merge-relay-proxy", "merge-agentd", "merge-opencode", "merge-pi", "merge-frontend"}

func requiredWorkflowFiles(t *testing.T) []string {
	var out []string
	for _, row := range parseRequiredChecks(t) {
		out = append(out, row.file)
	}
	return out
}

// ---------------------------------------------------------------------------
// Pins.

// Every required check reports on every PR, whatever the PR touches:
// the aggregator runs, and every job it needs resolved to success or
// skipped. And a filtered-out lane is really skipped, not silently run.
func TestCIFilters_EveryRequiredCheckReportsOnEveryPR(t *testing.T) {
	for _, rel := range requiredWorkflowFiles(t) {
		wf := loadSimWorkflow(t, rel)
		if _, ok := wf.on["pull_request"]; !ok {
			t.Fatalf("%s: a required workflow must trigger on pull_request", rel)
		}
		for _, shape := range prShapes {
			t.Run(rel+"/"+shape.name, func(t *testing.T) {
				sim := simulate(t, wf, "pull_request", shape.files)
				req := sim["required"]
				if req.result != "success" {
					t.Fatalf("%s: the required aggregator does not run for a %s PR; its check would never report", rel, shape.name)
				}
				for _, n := range wf.jobs["required"].needList(t) {
					if r := sim[n].result; r != "success" && r != "skipped" {
						t.Fatalf("%s: required needs %s, which resolved to %q", rel, n, r)
					}
				}
			})
		}
	}
}

// The ci.yml job set for each PR shape is exactly the inventory's.
func TestCIFilters_CIJobSetPerPRShape(t *testing.T) {
	wf := loadSimWorkflow(t, ".github/workflows/ci.yml")
	for _, shape := range prShapes {
		t.Run(shape.name, func(t *testing.T) {
			want := shape.ciRuns
			if want == nil {
				for _, id := range wf.order {
					off := false
					for _, o := range offPRJobs {
						off = off || o == id
					}
					if !off {
						want = append(want, id)
					}
				}
				sort.Strings(want)
			}
			got := ranJobs(simulate(t, wf, "pull_request", shape.files))
			if strings.Join(got, " ") != strings.Join(want, " ") {
				t.Fatalf("files %q:\n got  %v\n want %v", shape.files, got, want)
			}
		})
	}
}

// One Go suite per PR: the race suite runs, the coverage suite doesn't,
// and the race suite then owns the coverage profile that the floor and
// coverage-delta read. Off PRs the coverage suite runs again.
func TestCIFilters_OneGoSuitePerPR(t *testing.T) {
	wf := loadSimWorkflow(t, ".github/workflows/ci.yml")
	for _, shape := range prShapes {
		sim := simulate(t, wf, "pull_request", shape.files)
		if sim["test"].result != "skipped" {
			t.Errorf("%s: the coverage suite (test) runs on a PR; a PR runs one Go suite", shape.name)
		}
		if sim["test-full"].result == "success" && sim["coverage-delta"].result != "success" {
			t.Errorf("%s: test-full ran but coverage-delta did not; the delta must keep working on PRs", shape.name)
		}
	}
	for _, ev := range []string{"push", "merge_group", "workflow_dispatch"} {
		sim := simulate(t, wf, ev, []string{"docs/x.md"})
		if sim["test"].result != "success" || sim["test-full"].result != "success" {
			t.Errorf("%s: both Go suites must run off PRs (test=%s test-full=%s)", ev, sim["test"].result, sim["test-full"].result)
		}
	}

	var coverageFrom string
	for _, s := range wf.jobs["coverage-delta"].needList(t) {
		coverageFrom = s
	}
	if coverageFrom != "test-full" {
		t.Fatalf("coverage-delta needs %q; on a PR the profile comes from test-full", coverageFrom)
	}
	emits := false
	for _, st := range wf.jobs["test-full"].Steps {
		if strings.Contains(st.Run, "-race") && strings.Contains(st.Run, "-coverprofile=coverage.out") && strings.Contains(st.Run, "-coverpkg=./...") {
			emits = true
		}
	}
	if !emits {
		t.Error("test-full must run `go test -race -coverprofile=coverage.out -coverpkg=./...` on PRs")
	}
	raw := readFile(t, filepath.Join(repoRoot(t), ".github/workflows/ci.yml"))
	block := raw[strings.Index(raw, "\n  test-full:\n"):]
	block = block[:strings.Index(block[1:], "\n  # ")+1]
	for _, want := range []string{"name: coverage-profile", "Enforce coverage floor (50%)"} {
		if !strings.Contains(block, want) {
			t.Errorf("test-full lacks %q (the coverage profile artifact and the floor move with the PR's one Go suite)", want)
		}
	}
}

// Single-arch image builds on PRs: linux/amd64 only, unless the arm64
// filter hits. Main and merge groups build both and merge the manifests.
func TestCIFilters_SingleArchBuildsOnPRs(t *testing.T) {
	wf := loadSimWorkflow(t, ".github/workflows/ci.yml")
	builds := append([]string{"build-frontend"}, goImageBuilds...)
	check := func(t *testing.T, event string, files []string, want []string) {
		sim := simulate(t, wf, event, files)
		for _, b := range builds {
			j := sim[b]
			if j.result != "success" {
				continue
			}
			if strings.Join(j.platforms, ",") != strings.Join(want, ",") {
				t.Errorf("%s %q: %s builds %v, want %v", event, files, b, j.platforms, want)
			}
		}
	}
	amd := []string{"linux/amd64"}
	both := []string{"linux/amd64", "linux/arm64"}
	check(t, "pull_request", []string{"api/main.go", "frontend/src/App.tsx"}, amd)
	check(t, "pull_request", []string{"runtimes/pi/Dockerfile"}, both)
	check(t, "pull_request", []string{"go.mod"}, both)
	check(t, "push", []string{"docs/x.md"}, both)
	check(t, "merge_group", []string{"docs/x.md"}, both)

	for _, ev := range []string{"pull_request", "merge_group"} {
		sim := simulate(t, wf, ev, []string{"api/main.go"})
		for id, j := range sim {
			if strings.HasPrefix(id, "merge-") && j.result != "skipped" {
				t.Errorf("%s: %s runs; manifests merge (and publish) only on main", ev, id)
			}
		}
	}
	sim := simulate(t, wf, "push", nil)
	for id, j := range sim {
		if strings.HasPrefix(id, "merge-") && j.result != "success" {
			t.Errorf("push: %s does not run", id)
		}
	}
}

// merge_group (and push) run the full set: no filter can skip a job.
func TestCIFilters_NonPREventsRunTheFullSet(t *testing.T) {
	for _, rel := range requiredWorkflowFiles(t) {
		wf := loadSimWorkflow(t, rel)
		for _, ev := range []string{"merge_group", "push"} {
			if _, ok := wf.on[ev]; !ok {
				continue
			}
			sim := simulate(t, wf, ev, []string{"docs/only.md"})
			for _, id := range wf.order {
				spec := wf.jobs[id]
				if sim[id].result == "success" {
					continue
				}
				// Skipped off PRs only by an explicit event guard (publish,
				// full-history scans, PR-only comments), never by a filter.
				c := spec.If
				if strings.Contains(c, "github.event_name") || id == "e2e-fullstack" {
					continue
				}
				isDownstream := false
				for _, n := range spec.needList(t) {
					if sim[n].result == "skipped" && strings.Contains(wf.jobs[n].If, "github.event_name") {
						isDownstream = true
					}
				}
				if !isDownstream {
					t.Errorf("%s on %s: job %s is skipped (if: %q); merge_group and push run the full set", rel, ev, id, c)
				}
			}
		}
	}
}

// A job that `needs` a path-filtered job is skipped with it unless its
// `if:` carries a status function. That is right for a consumer of the
// filtered job's output (coverage-delta, sdk-canary) and wrong for a job
// with its own filter (an image build behind a skipped coverage suite
// would silently never run on PRs, and the aggregator would count the
// skip as a pass). Pinned: a job with its own filter gate that needs any
// conditional job uses the "not canceled, not failed" status guard.
func TestCIFilters_FilteredDependentsDoNotInheritSkips(t *testing.T) {
	gate := regexp.MustCompile(`needs\.[A-Za-z0-9_-]+\.outputs\.`)
	for _, rel := range requiredWorkflowFiles(t) {
		wf := loadSimWorkflow(t, rel)
		for _, id := range wf.order {
			spec := wf.jobs[id]
			if id == "required" || !gate.MatchString(spec.If) {
				continue
			}
			conditionalNeed := ""
			for _, n := range spec.needList(t) {
				if strings.TrimSpace(wf.jobs[n].If) != "" {
					conditionalNeed = n
				}
			}
			if conditionalNeed == "" {
				continue
			}
			if !strings.Contains(spec.If, "!"+ghCanceledResult+"()") || !strings.Contains(spec.If, "!failure()") {
				t.Errorf("%s: job %s has its own filter gate but needs conditional job %s without the !%s() && !failure() guard; it is skipped whenever %s is", rel, id, conditionalNeed, ghCanceledResult, conditionalNeed)
			}
		}
	}
}

// ---------------------------------------------------------------------------
// The filters file, its doc, and the workflows agree.

type filterLine struct{ filter, pattern string }

func parseFilterLines(t *testing.T, text, where string) []filterLine {
	t.Helper()
	var out []filterLine
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 2 {
			t.Fatalf("%s: line %q must be `<filter> <pattern>`", where, line)
		}
		out = append(out, filterLine{f[0], f[1]})
	}
	return out
}

func TestCIFilters_DocListsExactlyTheFilters(t *testing.T) {
	root := repoRoot(t)
	file := parseFilterLines(t, readFile(t, filepath.Join(root, ciFiltersFile)), ciFiltersFile)
	doc := readFile(t, filepath.Join(root, costsDoc))
	begin := strings.Index(doc, "<!-- ci-filters:begin -->")
	end := strings.Index(doc, "<!-- ci-filters:end -->")
	if begin < 0 || end < begin {
		t.Fatalf("%s must delimit the filter list with ci-filters:begin/end markers", costsDoc)
	}
	block := doc[begin+len("<!-- ci-filters:begin -->") : end]
	block = strings.ReplaceAll(block, "```text", "")
	block = strings.ReplaceAll(block, "```", "")
	inDoc := parseFilterLines(t, block, costsDoc)
	if fmt.Sprint(inDoc) != fmt.Sprint(file) {
		t.Fatalf("%s lists filters\n%v\nbut %s has\n%v\n(same lines, same order: order decides a match)", costsDoc, inDoc, ciFiltersFile, file)
	}
}

// Every filter is read by some workflow's gate, every gate reads a
// defined filter, and the doc's gated-jobs table is the exact set of
// (workflow, job, filter) gates.
func TestCIFilters_GatedJobsMatchTheInventory(t *testing.T) {
	root := repoRoot(t)
	defined := map[string]bool{}
	for _, l := range parseFilterLines(t, readFile(t, filepath.Join(root, ciFiltersFile)), ciFiltersFile) {
		defined[l.filter] = true
	}

	// Detect-step outputs are named after their filter, except the three
	// legacy names below (and coverage_suite, which is "not a PR").
	alias := map[string]string{"run": "tla", "frontend_changed": "frontend", "secrets_changed": "secrets-integration-paths.sh"}

	type gateRow struct{ file, job, filter string }
	var got []gateRow
	used := map[string]bool{}
	gateRef := regexp.MustCompile(`needs\.([A-Za-z0-9_-]+)\.outputs\.([A-Za-z0-9_]+)`)
	files, _ := filepath.Glob(filepath.Join(root, ".github/workflows/*.yml"))
	for _, f := range files {
		rel, _ := filepath.Rel(root, f)
		wf := loadSimWorkflow(t, rel)
		for _, id := range wf.order {
			spec := wf.jobs[id]
			for _, m := range gateRef.FindAllStringSubmatch(spec.If, -1) {
				name := m[2]
				if name == "coverage_suite" {
					name = "(not a PR)"
				} else if a, ok := alias[name]; ok {
					name = a
				} else if !defined[name] {
					t.Errorf("%s: job %s gates on needs.%s.outputs.%s, which is no filter in %s", rel, id, m[1], m[2], ciFiltersFile)
				}
				used[name] = true
				got = append(got, gateRow{rel, id, name})
			}
		}
		raw := readFile(t, f)
		if strings.Contains(raw, "build_matrix") {
			used["arm64"] = true
		}
	}
	for name := range defined {
		if !used[name] {
			t.Errorf("filter %q is defined in %s but no workflow gates on it", name, ciFiltersFile)
		}
	}

	doc := readFile(t, filepath.Join(root, costsDoc))
	begin := strings.Index(doc, "<!-- gated-jobs:begin -->")
	end := strings.Index(doc, "<!-- gated-jobs:end -->")
	if begin < 0 || end < begin {
		t.Fatalf("%s must delimit the gated-jobs table with gated-jobs:begin/end markers", costsDoc)
	}
	var want []gateRow
	for _, line := range strings.Split(doc[begin:end], "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "|") || strings.HasPrefix(line, "|---") || strings.HasPrefix(line, "| Workflow") {
			continue
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		if len(cells) < 3 {
			t.Fatalf("%s: gated-jobs row %q needs workflow, job, filter", costsDoc, line)
		}
		var vals []string
		for _, c := range cells[:3] {
			m := backticked.FindStringSubmatch(c)
			if m == nil {
				t.Fatalf("%s: gated-jobs cell %q must hold one `code` value", costsDoc, c)
			}
			vals = append(vals, m[1])
		}
		want = append(want, gateRow{vals[0], vals[1], vals[2]})
	}
	key := func(r []gateRow) string {
		var s []string
		for _, x := range r {
			s = append(s, x.file+" "+x.job+" "+x.filter)
		}
		sort.Strings(s)
		return strings.Join(s, "\n")
	}
	if key(got) != key(want) {
		t.Fatalf("%s gated-jobs table\n%s\n\nbut the workflows gate\n%s", costsDoc, key(want), key(got))
	}
}

// ---------------------------------------------------------------------------
// hack/ci-filters.sh itself.

func runFilters(t *testing.T, filters string, files []string, args ...string) (map[string]string, string, int) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "filters.txt")
	if err := os.WriteFile(path, []byte(filters), 0o600); err != nil {
		t.Fatal(err)
	}
	out, code := runHack(t, strings.Join(files, "\n"), nil, ciFiltersHack, append([]string{"--filters", path}, args...)...)
	got := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			got[k] = v
		}
	}
	return got, out, code
}

func TestCIFilters_GlobSemantics(t *testing.T) {
	cases := []struct {
		name    string
		files   []string
		pattern string
		want    string
	}{
		{"double star crosses dirs", []string{"spec/tla/sub/MC_X.cfg"}, "spec/tla/**", "true"},
		{"double star slash matches top level", []string{"go.mod"}, "**/go.mod", "true"},
		{"double star slash matches nested", []string{"sdks/go/go.mod"}, "**/go.mod", "true"},
		{"exact file", []string{".github/workflows/tla-model-checking.yml"}, ".github/workflows/tla-model-checking.yml", "true"},
		{"dot is literal", []string{".github/workflows/tla-model-checkingXyml"}, ".github/workflows/tla-model-checking.yml", "false"},
		{"single star stays in segment", []string{"cmd/workspace-agentd/sub/pi_x.go"}, "cmd/workspace-agentd/pi_*", "false"},
		{"single star matches in segment", []string{"cmd/workspace-agentd/pi_x.go"}, "cmd/workspace-agentd/pi_*", "true"},
		{"top-level star", []string{"docs/a.md"}, "*.md", "false"},
		{"untouched", []string{"docs/README.md", "api/main.go"}, "spec/tla/**", "false"},
		{"one hit in a mixed list", []string{"docs/README.md", "spec/tla/A.tla"}, "spec/tla/**", "true"},
		{"empty diff fails safe", nil, "spec/tla/**", "true"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, out, code := runFilters(t, "f "+tc.pattern+"\n", tc.files)
			if code != 0 || got["f"] != tc.want {
				t.Fatalf("files %q pattern %q: got %q (exit %d), want %q", tc.files, tc.pattern, out, code, tc.want)
			}
		})
	}
}

func TestCIFilters_LastMatchWinsAndAll(t *testing.T) {
	filters := "# comment\ncode **\ncode !docs/**\ncode docs/ci/**\nweb frontend/**\n"
	cases := []struct {
		files     []string
		code, web string
	}{
		{[]string{"docs/a.md"}, "false", "false"},
		{[]string{"docs/ci/x.md"}, "true", "false"},
		{[]string{"docs/a.md", "frontend/a.ts"}, "true", "true"},
		{[]string{"api/x.go"}, "true", "false"},
	}
	for _, tc := range cases {
		got, out, code := runFilters(t, filters, tc.files)
		if code != 0 || got["code"] != tc.code || got["web"] != tc.web {
			t.Errorf("files %q: got %q (exit %d), want code=%s web=%s", tc.files, out, code, tc.code, tc.web)
		}
	}
	got, out, code := runFilters(t, filters, []string{"docs/a.md"}, "--all")
	if code != 0 || got["code"] != "true" || got["web"] != "true" {
		t.Errorf("--all: got %q (exit %d), want every filter true", out, code)
	}
	if _, out, code := runFilters(t, "code\n", nil); code == 0 {
		t.Errorf("a line without a pattern must fail the script, got %q", out)
	}
}

// The docs a Go test reads stay out of the docs fast lane, so editing
// one still runs the test that pins it.
func TestCIFilters_DocsReadByGoTestsAreNotFastLane(t *testing.T) {
	for _, doc := range []string{
		"docs/ci/required-checks.md",                      // tests/ghaworkflows/required_checks_test.go
		"docs/ci/workflow-costs.md",                       // this file
		"docs/automation/gate-script-patterns.md",         // cmd/workspace-agentd/gate_docs_test.go
		"docs/automation/sprint-board-patterns/README.md", // pattern_docs_test.go (the directory)
		"docs/api/mcp.md",                                 // pkg/repolint/canary_mcp_tools_parity_test.go
		"docs/harness-behavior-contract.md",               // the harness-behavior coverage check
		"CHANGELOG.md",                                    // helm/appversion_drift_test.go
		"spec/tla/README.md",                              // providertest TestCaseNames_MatchTLAReadme
	} {
		out, code := runHack(t, doc, nil, ciFiltersHack)
		if code != 0 || !strings.Contains(out, "code=true") {
			t.Errorf("%s is read by a Go test but takes the docs fast lane (code filter: %q)", doc, out)
		}
	}
}

// goSuiteInputs: one PR per path class that the Go suites must never be
// filtered off for, with files placed where the fast lanes are: a Go file
// or module file under docs/, design/, worklogs/ or reports/ is still Go,
// and a README under hack/ or scripts/ is still a change to code the Go
// tests execute.
var goSuiteInputs = []struct {
	class string
	files []string
}{
	{"**/*.go", []string{"main.go", "pkg/board/engine.go", "api/internal/handlers/x_test.go", "cmd/workspace-agentd/main.go", "sdks/go/client.go", "docs/examples/snippet.go", "design/poc/x.go", "worklogs/tools/x.go", "reports/gen/x.go", "frontend/tools/gen.go", "pkg/x/testdata/fixture.go"}},
	{"go.mod / go.sum", []string{"go.mod", "go.sum", "sdks/canary/go/go.mod", "sdks/go/go.sum", "docs/examples/go.mod", "design/poc/go.sum"}},
	{".github/workflows/**", []string{".github/workflows/ci.yml", ".github/workflows/e2e-pr.yml", ".github/workflows/new-lane.yml", ".github/workflows/README.md"}},
	{".github/ci-filters.txt", []string{".github/ci-filters.txt"}},
	{"hack/**", []string{"hack/ci-filters.sh", "hack/ci-required-gate.sh", "hack/README.md", "hack/sub/tool.py"}},
	{"scripts/**", []string{"scripts/pin-bump-gate.sh", "scripts/README.md", "scripts/sub/x.txt"}},
}

// No PR that touches a Go file, a module file, a workflow, the filter
// machinery, hack/ or scripts/ can skip the Go suite. Each file goes alone
// (and next to docs, which must not dilute it) through ci.yml's real
// detect step, so through hack/ci-filters.sh and .github/ci-filters.txt,
// and the scheduler simulation must run test-full (the one Go suite of a
// PR) and the required aggregator.
func TestCIFilters_GoSuiteRunsForGoAndCIInputs(t *testing.T) {
	wf := loadSimWorkflow(t, ".github/workflows/ci.yml")
	filters := readFile(t, filepath.Join(repoRoot(t), ciFiltersFile))
	for _, in := range goSuiteInputs {
		for _, f := range in.files {
			t.Run(f, func(t *testing.T) {
				t.Parallel()
				for _, files := range [][]string{{f}, {"docs/guide/install.md", f, "worklogs/NNNN_x.md"}} {
					got, _, rc := runFilters(t, filters, files)
					if rc != 0 || got["code"] != "true" {
						t.Errorf("%s: hack/ci-filters.sh on %q gives code=%q (rc %d), want true", in.class, files, got["code"], rc)
					}
					sim := simulate(t, wf, "pull_request", files)
					if sim["test-full"].result != "success" {
						t.Errorf("%s: a PR changing %q skips the Go suite (test-full %s)", in.class, files, sim["test-full"].result)
					}
					if sim["required"].result != "success" {
						t.Errorf("%s: a PR changing %q does not run the required aggregator", in.class, files)
					}
				}
			})
		}
	}
}

// synthPath returns a file path that the (positive) filter pattern
// matches: each `**/` becomes a directory, `**` a two-level path, `*` and
// `?` a letter.
func synthPath(pattern string) string {
	p := strings.ReplaceAll(pattern, "**/", "syn/")
	p = strings.ReplaceAll(p, "**", "syn/file.go")
	p = strings.ReplaceAll(p, "*", "x")
	return strings.ReplaceAll(p, "?", "x")
}

// Required checks report on PRs beyond the hand-picked shapes: for every
// positive pattern of every filter, a PR touching one file it matches
// (and, separately, the Go and CI inputs above) must run each required
// aggregator, with every job it needs resolved to success or skipped.
func TestCIFilters_RequiredChecksReportForEveryFilterPattern(t *testing.T) {
	root := repoRoot(t)
	var shapes [][]string
	for _, l := range parseFilterLines(t, readFile(t, filepath.Join(root, ciFiltersFile)), ciFiltersFile) {
		if !strings.HasPrefix(l.pattern, "!") {
			shapes = append(shapes, []string{synthPath(l.pattern)})
		}
	}
	for _, in := range goSuiteInputs {
		shapes = append(shapes, in.files)
	}
	for _, rel := range requiredWorkflowFiles(t) {
		wf := loadSimWorkflow(t, rel)
		for _, files := range shapes {
			t.Run(rel+"/"+files[0], func(t *testing.T) {
				t.Parallel()
				sim := simulate(t, wf, "pull_request", files)
				if sim["required"].result != "success" {
					t.Fatalf("%s: %q: the required aggregator does not run", rel, files)
				}
				for _, n := range wf.jobs["required"].needList(t) {
					if r := sim[n].result; r != "success" && r != "skipped" {
						t.Errorf("%s: %q: required needs %s, which resolved to %q", rel, files, n, r)
					}
				}
			})
		}
	}
}

// A required aggregator can only report if it gets a runner and its
// check name is the ruleset's literal context: it runs on a GitHub-hosted
// literal label (a self-hosted pool that is down or a mistyped variable
// would leave the check pending forever), its name carries no expression,
// and it has no job-level concurrency that could cancel it.
func TestCIFilters_RequiredAggregatorsAlwaysGetARunner(t *testing.T) {
	for _, rel := range requiredWorkflowFiles(t) {
		var raw struct {
			Jobs map[string]struct {
				Name        string    `yaml:"name"`
				RunsOn      string    `yaml:"runs-on"`
				Concurrency yaml.Node `yaml:"concurrency"`
			} `yaml:"jobs"`
		}
		if err := yaml.Unmarshal([]byte(readFile(t, filepath.Join(repoRoot(t), rel))), &raw); err != nil {
			t.Fatalf("parse %s: %v", rel, err)
		}
		req := raw.Jobs["required"]
		if !hostedLabels[req.RunsOn] {
			t.Errorf("%s: required runs-on %q, want a GitHub-hosted literal label", rel, req.RunsOn)
		}
		if strings.Contains(req.Name, "${{") {
			t.Errorf("%s: required name %q carries an expression; the ruleset context is a literal", rel, req.Name)
		}
		if req.Concurrency.Kind != 0 {
			t.Errorf("%s: required has job-level concurrency; an aggregator that is canceled never reports", rel)
		}
	}
}
