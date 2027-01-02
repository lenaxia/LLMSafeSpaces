// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package ghaworkflows

// self_hosted_runners_test.go — the trust boundary for the self-hosted CI
// runners (docs/ci/self-hosted-runners.md). Four properties, over every
// workflow in .github/workflows:
//
//  1. Guard: every job that can land on a self-hosted runner either has
//     runs-on exactly equal to one of the shared trusted expressions
//     (`hack/ci-trusted-actor.sh runs-on` for the large scale set,
//     `runs-on-small` for <CI_RUNNER>-small: the runner variable only for
//     same-repo runs with allowlisted actors, else ubuntu-24.04) or, for a
//     job pinned to a self-hosted label, `if:` exactly equal to the shared
//     trusted predicate (`hack/ci-trusted-actor.sh if`). There is no
//     runner-selector job and nothing reads needs.runner. The allowlist
//     lives in ONE place (hack/ci-trusted-actor.sh). No
//     pull_request_target workflow may carry such a job.
//  2. Publishing jobs (registry / release / signing credentials, or any
//     write grant) run GitHub-hosted, always: a literal hosted label, a
//     matrix whose every value is a hosted label, or a hosted-label
//     expression (hostedLabelExprRe) whose every result is a hosted label.
//  3. Least privilege: every workflow declares a top-level permissions
//     block that is read-only; write grants live on jobs, only for the
//     scopes allowlisted per workflow below, and never on a
//     self-hosted-eligible job.
//  4. Every third-party `uses:` is pinned to a full commit SHA with a
//     `# vX.Y` comment (first-party ./ refs exempt; see aiWorkflowsPinRe
//     for the one owner-repo exemption).

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"

	"gopkg.in/yaml.v3"
)

// trustedActorScript renders the shared trusted expressions from the one
// allowlist; the workflows carry verbatim copies.
const trustedActorScript = "hack/ci-trusted-actor.sh"

type sharedExprs struct {
	runsOn      string // ${{ (<trusted>) && vars.CI_RUNNER || 'ubuntu-24.04' }}
	runsOnSmall string // ${{ (<trusted>) && vars.CI_RUNNER && !startsWith(vars.CI_RUNNER, 'ubuntu-') && format('{0}-small', vars.CI_RUNNER) || 'ubuntu-24.04' }}
	guard       string // ${{ <trusted> }}
}

// isShared reports whether v is one of the shared runs-on expressions.
func (e sharedExprs) isShared(v string) bool { return v == e.runsOn || v == e.runsOnSmall }

var (
	sharedExprsOnce sync.Once
	sharedExprsVal  sharedExprs
	sharedExprsErr  string
)

func runTrustedActorScript(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("bash", append([]string{filepath.Join(repoRoot(t), trustedActorScript)}, args...)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	b, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(b)), err
}

func trustedExprs(t *testing.T) sharedExprs {
	t.Helper()
	sharedExprsOnce.Do(func() {
		ro, err := runTrustedActorScript(t, "runs-on")
		if err != nil {
			sharedExprsErr = "runs-on: " + err.Error() + ": " + ro
			return
		}
		small, err := runTrustedActorScript(t, "runs-on-small")
		if err != nil {
			sharedExprsErr = "runs-on-small: " + err.Error() + ": " + small
			return
		}
		g, err := runTrustedActorScript(t, "if")
		if err != nil {
			sharedExprsErr = "if: " + err.Error() + ": " + g
			return
		}
		sharedExprsVal = sharedExprs{runsOn: ro, runsOnSmall: small, guard: g}
	})
	if sharedExprsErr != "" {
		t.Fatalf("%s %s", trustedActorScript, sharedExprsErr)
	}
	return sharedExprsVal
}

// hostedLabels are the GitHub-hosted images this repo uses. A publishing
// job's runs-on must resolve to one of these.
var hostedLabels = map[string]bool{
	"ubuntu-latest":    true,
	"ubuntu-24.04":     true,
	"ubuntu-22.04":     true,
	"ubuntu-24.04-arm": true,
	"ubuntu-22.04-arm": true,
}

// selfHostedLabels are the self-hosted scale sets: the home sets
// (llmsafespaces-home = the CI_RUNNER value, and its -small sibling) and
// llmsafespaces-ci, the AWS set only ci-runner-canary.yml names literally
// (gated on the trusted output).
var selfHostedLabels = map[string]bool{
	"llmsafespaces-ci":         true,
	"llmsafespaces-home":       true,
	"llmsafespaces-home-small": true,
}

// heavyJobs is the exact set of jobs that take runs-on from the runner
// variable with the large-set expression, smallJobs those with the
// small-set one. A job silently moved back to a literal label, switched
// set, or quietly made eligible reddens this pin. None of them needs
// Docker (TestSelfHosted_DockerJobsNeverRoutable) or root
// (TestSelfHosted_HomeJobsNeedNoRoot).
var heavyJobs = []string{
	"ci.yml/test",
	"ci.yml/test-full",
}

var smallJobs = []string{
	"ci.yml/changes",
	"envtest.yml/envtest",
	"flake-nightly.yml/legs",
	"tla-model-checking.yml/changes",
	"tla-model-checking.yml/tlc",
}

// routableJobs is heavyJobs ∪ smallJobs.
func routableJobs() []string { return append(append([]string{}, heavyJobs...), smallJobs...) }

// publishingWorkflows are publishing end to end: every job in them is
// treated as publishing, whatever its own grants say.
var publishingWorkflows = map[string]bool{
	"base-image.yml":             true,
	"docs.yml":                   true,
	"image-build.yml":            true,
	"publish-relay-binaries.yml": true,
	"release.yml":                true,
}

// publishingActions hold registry, release or signing credentials.
var publishingActions = []string{
	"docker/login-action",
	"helm/chart-releaser-action",
	"pypa/gh-action-pypi-publish",
	"sigstore/cosign-installer",
	"softprops/action-gh-release",
}

// credentialScopes: a job holding write on any of these is publishing.
var credentialScopes = map[string]bool{
	"attestations": true,
	"contents":     true,
	"deployments":  true,
	"id-token":     true,
	"packages":     true,
	"pages":        true,
}

// allowedJobWrites: per workflow, the only scopes a job may be granted
// write on. Adding a write grant is a deliberate edit here.
var allowedJobWrites = map[string][]string{
	"ai-comment.yml":             {"contents", "id-token", "issues", "pull-requests"},
	"base-image.yml":             {"id-token", "packages"},
	"ci-runner-image.yml":        {"packages"},
	"ci.yml":                     {"issues", "packages", "pull-requests"},
	"docs.yml":                   {"contents"},
	"e2e-nightly.yml":            {"issues"},
	"flake-nightly.yml":          {"issues"},
	"issue-opened.yml":           {"id-token", "issues", "pull-requests"},
	"numbering-gate.yml":         {"checks"},
	"opencode-version-bump.yml":  {"actions", "contents", "pull-requests"},
	"pi-e2e.yml":                 {"issues"},
	"pi-version-bump.yml":        {"actions", "contents", "pull-requests"},
	"pr-review.yml":              {"actions", "id-token", "issues", "pull-requests"},
	"publish-relay-binaries.yml": {"contents"},
	"release.yml":                {"contents", "id-token", "packages"},
	"renovate-analysis.yml":      {"contents", "id-token", "issues", "pull-requests"},
	"run-watchdog.yml":           {"actions", "pull-requests"},
	"us2-kind-integration.yml":   {"issues"},
	"worklog-renumber.yml":       {"actions", "contents", "pull-requests"},
}

type shStep struct {
	Uses string `yaml:"uses"`
}

type shJob struct {
	If          string         `yaml:"if"`
	RunsOn      yaml.Node      `yaml:"runs-on"`
	Uses        string         `yaml:"uses"`
	With        map[string]any `yaml:"with"`
	Needs       yaml.Node      `yaml:"needs"`
	Permissions yaml.Node      `yaml:"permissions"`
	Strategy    struct {
		Matrix yaml.Node `yaml:"matrix"`
	} `yaml:"strategy"`
	Steps []shStep `yaml:"steps"`
}

type shWorkflow struct {
	On          yaml.Node        `yaml:"on"`
	Permissions yaml.Node        `yaml:"permissions"`
	Jobs        map[string]shJob `yaml:"jobs"`
}

type loadedWorkflow struct {
	name string
	raw  string
	wf   shWorkflow
}

func loadAllWorkflows(t *testing.T) []loadedWorkflow {
	t.Helper()
	var out []loadedWorkflow
	for _, p := range workflowYAMLs(t) {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		var wf shWorkflow
		if err := yaml.Unmarshal(b, &wf); err != nil {
			t.Fatalf("%s: %v", filepath.Base(p), err)
		}
		out = append(out, loadedWorkflow{name: filepath.Base(p), raw: string(b), wf: wf})
	}
	return out
}

func (w loadedWorkflow) triggers() map[string]bool {
	out := map[string]bool{}
	switch w.wf.On.Kind {
	case yaml.ScalarNode:
		out[w.wf.On.Value] = true
	case yaml.SequenceNode:
		for _, n := range w.wf.On.Content {
			out[n.Value] = true
		}
	case yaml.MappingNode:
		for i := 0; i < len(w.wf.On.Content); i += 2 {
			out[w.wf.On.Content[i].Value] = true
		}
	}
	return out
}

func nodeStrings(n yaml.Node) []string {
	switch n.Kind {
	case yaml.ScalarNode:
		if n.Value == "" {
			return nil
		}
		return []string{n.Value}
	case yaml.SequenceNode:
		var out []string
		for _, c := range n.Content {
			out = append(out, c.Value)
		}
		return out
	}
	return nil
}

// grants decodes a permissions node: "" for absent, the scalar form
// (read-all / write-all / {}), or scope → level.
func grants(n yaml.Node) (scalar string, scopes map[string]string, present bool) {
	switch n.Kind {
	case 0:
		return "", nil, false
	case yaml.ScalarNode:
		return n.Value, nil, true
	case yaml.MappingNode:
		scopes = map[string]string{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			scopes[n.Content[i].Value] = n.Content[i+1].Value
		}
		return "", scopes, true
	}
	return "?", nil, true
}

func writeScopes(n yaml.Node) []string {
	scalar, scopes, _ := grants(n)
	if scalar == "write-all" {
		return []string{"*"}
	}
	var out []string
	for k, v := range scopes {
		if v == "write" {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

var matrixRefRe = regexp.MustCompile(`^\$\{\{\s*matrix\.([A-Za-z0-9_-]+)\s*\}\}$`)

// A hosted-label expression picks a label by comparing matrix values:
//
//	${{ matrix.platform == 'linux/arm64' && 'ubuntu-24.04-arm' || 'ubuntu-latest' }}
//
// i.e. one or more `matrix.<key> ==|!= '<lit>' && '<label>' ||` arms and a
// final '<label>'. Every label it can evaluate to is a string literal, so
// checking each against hostedLabels proves the job stays GitHub-hosted
// whatever the (possibly dynamic) matrix binds. Nothing else is accepted:
// no vars., needs., inputs. or functions, and no key naming a runner.
var (
	hostedLabelExprRe = regexp.MustCompile(`^\$\{\{\s*((?:matrix\.[A-Za-z0-9_-]+\s*[!=]=\s*'[^']*'\s*&&\s*'[^']*'\s*\|\|\s*)+)'([^']*)'\s*\}\}$`)
	hostedLabelArmRe  = regexp.MustCompile(`matrix\.([A-Za-z0-9_-]+)\s*[!=]=\s*'([^']*)'\s*&&\s*'([^']*)'`)
)

// classifyHostedLabelExpr reports whether v is a hosted-label expression,
// and why not when it is not.
func classifyHostedLabelExpr(v string) (bool, string) {
	m := hostedLabelExprRe.FindStringSubmatch(v)
	if m == nil {
		return false, "unrecognized runs-on " + v + " (an expression must be `matrix.<key> == '<x>' && '<hosted>' || '<hosted>'`)"
	}
	labels := []string{m[2]}
	for _, arm := range hostedLabelArmRe.FindAllStringSubmatch(m[1], -1) {
		if strings.Contains(strings.ToLower(arm[1]), "runner") {
			return false, "runs-on expression " + v + " selects on matrix." + arm[1] + "; a runner-valued matrix key is not a provable label"
		}
		if selfHostedLabels[arm[2]] {
			return false, "runs-on expression " + v + " mentions self-hosted label " + arm[2]
		}
		labels = append(labels, arm[3])
	}
	for _, l := range labels {
		if !hostedLabels[l] {
			return false, "runs-on expression " + v + " can evaluate to " + l + ", not a GitHub-hosted label"
		}
	}
	return true, ""
}

// hostedCarveOutRe: a heavy job whose matrix cells with key in a list of
// values stay on a literal GitHub-hosted label, in front of the shared
// trusted expression the other cells follow:
//
//	${{ matrix.<key> == '<v>' && '<hosted>' || (<trusted>) && vars.CI_RUNNER || 'ubuntu-24.04' }}
//	${{ (matrix.<key> == '<v1>' || matrix.<key> == '<v2>') && '<hosted>' || ... }}
var hostedCarveOutRe = regexp.MustCompile(`^\$\{\{ (` + carveEq + `|\(` + carveEq + `(?: \|\| ` + carveEq + `)+\)) && '([^']+)' \|\| (.*\}\})$`)

const carveEq = `matrix\.[A-Za-z0-9_-]+ == '[^']+'`

var carveEqRe = regexp.MustCompile(`matrix\.([A-Za-z0-9_-]+) == '([^']+)'`)

// hostedCarveOuts is the exact set of heavy jobs using hostedCarveOutRe,
// with the matrix cells kept hosted (key=v1,v2 in expression order).
var hostedCarveOuts = map[string]string{
	// netlag: tc netem needs CAP_NET_ADMIN; cpuquota: writes the cgroup
	// tree, read-only in the runner pods.
	"flake-nightly.yml/legs": "profile=netlag,cpuquota",
}

// stripCarveOut returns runs-on without a hosted carve-out prefix (the
// shared expression it falls through to), and the carve-out's parts. A
// carve-out testing more than one matrix key is reported as key "".
func stripCarveOut(v string) (rest, key string, vals []string, label string) {
	v = strings.TrimSpace(v)
	m := hostedCarveOutRe.FindStringSubmatch(v)
	if m == nil {
		return v, "", nil, ""
	}
	for _, eq := range carveEqRe.FindAllStringSubmatch(m[1], -1) {
		if key == "" {
			key = eq[1]
		} else if key != eq[1] {
			return "${{ " + m[3], "", nil, m[2]
		}
		vals = append(vals, eq[2])
	}
	return "${{ " + m[3], key, vals, m[2]
}

// matrixValues returns every value the matrix can bind to key: the key's
// own list plus each include entry's value.
func matrixValues(m yaml.Node, key string) []string {
	var out []string
	if m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		k, v := m.Content[i].Value, m.Content[i+1]
		switch k {
		case key:
			out = append(out, nodeStrings(*v)...)
		case "include":
			for _, entry := range v.Content {
				for j := 0; j+1 < len(entry.Content); j += 2 {
					if entry.Content[j].Value == key {
						out = append(out, entry.Content[j+1].Value)
					}
				}
			}
		}
	}
	return out
}

type runnerClass int

const (
	runnerHosted     runnerClass = iota // literal hosted label or all-hosted matrix
	runnerEligible                      // reads vars.CI_RUNNER (must be the shared expression)
	runnerSelfHosted                    // literal self-hosted label
	runnerUnknown
)

func classifyRunsOn(j shJob) (runnerClass, string) {
	if j.RunsOn.Kind != yaml.ScalarNode {
		return runnerUnknown, "runs-on must be a single scalar label"
	}
	v := strings.TrimSpace(j.RunsOn.Value)
	switch {
	case hostedLabels[v]:
		return runnerHosted, v
	case strings.Contains(v, "vars.CI_RUNNER"):
		if rest, key, vals, label := stripCarveOut(v); rest != v {
			if key == "" {
				return runnerUnknown, "matrix carve-out must test one matrix key"
			}
			if !hostedLabels[label] {
				return runnerUnknown, "matrix carve-out label " + label + " is not a GitHub-hosted label"
			}
			have := map[string]bool{}
			for _, x := range matrixValues(j.Strategy.Matrix, key) {
				have[x] = true
			}
			for _, val := range vals {
				if !have[val] {
					return runnerUnknown, "matrix carve-out " + key + " == " + val + " matches no matrix value"
				}
			}
		}
		return runnerEligible, v
	case selfHostedLabels[v]:
		return runnerSelfHosted, v
	}
	if m := matrixRefRe.FindStringSubmatch(v); m != nil {
		vals := matrixValues(j.Strategy.Matrix, m[1])
		if len(vals) == 0 {
			return runnerUnknown, "matrix runs-on with no resolvable values: " + v
		}
		for _, x := range vals {
			if !hostedLabels[x] {
				return runnerUnknown, "matrix runs-on value " + x + " is not a GitHub-hosted label"
			}
		}
		return runnerHosted, v
	}
	if ok, why := classifyHostedLabelExpr(v); !ok {
		return runnerUnknown, why
	}
	return runnerHosted, v
}

func isPublishing(w loadedWorkflow, j shJob) (bool, string) {
	if publishingWorkflows[w.name] {
		return true, "publishing workflow"
	}
	for _, s := range writeScopes(j.Permissions) {
		if s == "*" || credentialScopes[s] {
			return true, s + ": write"
		}
	}
	for _, st := range j.Steps {
		for _, a := range publishingActions {
			if strings.HasPrefix(st.Uses, a+"@") {
				return true, "uses " + a
			}
		}
	}
	return false, ""
}

func jobNeeds(j shJob, id string) bool {
	if j.Needs.Kind == yaml.ScalarNode {
		return j.Needs.Value == id
	}
	for _, n := range nodeStrings(j.Needs) {
		if n == id {
			return true
		}
	}
	return false
}

func TestSelfHosted_RunnerSelectionAndGuards(t *testing.T) {
	ex := trustedExprs(t)
	gotHeavy := map[string]bool{}
	gotSmall := map[string]bool{}
	gotCarve := map[string]string{}
	for _, w := range loadAllWorkflows(t) {
		trig := w.triggers()
		for id, j := range w.wf.Jobs {
			where := w.name + "/" + id
			if j.Uses != "" {
				if ro, ok := j.With["runs_on"]; ok {
					if s, _ := ro.(string); !hostedLabels[s] {
						t.Errorf("%s: reusable-workflow runs_on %v is not a GitHub-hosted label (credentialed reusable workflows stay hosted)", where, ro)
					}
				}
				continue
			}
			class, detail := classifyRunsOn(j)
			if class == runnerUnknown {
				t.Errorf("%s: %s", where, detail)
				continue
			}
			pub, why := isPublishing(w, j)
			if class == runnerHosted {
				continue
			}
			// Self-hosted-eligible from here on.
			if pub {
				t.Errorf("%s: publishing job (%s) can select a self-hosted runner (%s) — publishing stays GitHub-hosted", where, why, detail)
			}
			if trig["pull_request_target"] {
				t.Errorf("%s: self-hosted-eligible job in a pull_request_target workflow — never", where)
			}
			if w := writeScopes(j.Permissions); len(w) > 0 {
				t.Errorf("%s: self-hosted-eligible job holds write grants %v — self-hosted jobs run read-only", where, w)
			}
			switch class {
			case runnerEligible:
				rest, key, vals, _ := stripCarveOut(j.RunsOn.Value)
				switch rest {
				case ex.runsOn:
					gotHeavy[where] = true
				case ex.runsOnSmall:
					gotSmall[where] = true
				default:
					t.Errorf("%s: runs-on reads vars.CI_RUNNER but is not a shared trusted expression (run `%s sync`)\n got: %s\nwant: %s\n  or: %s", where, trustedActorScript, j.RunsOn.Value, ex.runsOn, ex.runsOnSmall)
				}
				if key != "" {
					gotCarve[where] = key + "=" + strings.Join(vals, ",")
				}
			case runnerSelfHosted:
				if strings.TrimSpace(j.If) != ex.guard {
					t.Errorf("%s: job pinned to self-hosted label %s must gate `if:` on exactly the shared trusted predicate (`%s if`); got %q", where, detail, trustedActorScript, j.If)
				}
			}
		}
	}
	for _, want := range heavyJobs {
		if !gotHeavy[want] {
			t.Errorf("%s: heavy job must take runs-on from the shared large-set trusted expression (`%s runs-on`)", want, trustedActorScript)
		}
		delete(gotHeavy, want)
	}
	for extra := range gotHeavy {
		t.Errorf("%s: takes runs-on from the runner variable (large set) but is not in heavyJobs — add it deliberately", extra)
	}
	for _, want := range smallJobs {
		if !gotSmall[want] {
			t.Errorf("%s: small-set job must take runs-on from the shared small-set trusted expression (`%s runs-on-small`)", want, trustedActorScript)
		}
		delete(gotSmall, want)
	}
	for extra := range gotSmall {
		t.Errorf("%s: takes runs-on from the runner variable (small set) but is not in smallJobs — add it deliberately", extra)
	}
	for where, cell := range hostedCarveOuts {
		if gotCarve[where] != cell {
			t.Errorf("%s: want hosted carve-out %s, got %q", where, cell, gotCarve[where])
		}
	}
	for where, cell := range gotCarve {
		if _, ok := hostedCarveOuts[where]; !ok {
			t.Errorf("%s: hosted carve-out %s is not in hostedCarveOuts — add it deliberately", where, cell)
		}
	}
}

// TestSelfHosted_FlakeNightlyPrivilegedProfilesStayHosted: over the whole
// trust table, the netlag cells (tc netem on lo, CAP_NET_ADMIN) and the
// cpuquota cells (writable cgroupfs) always resolve to GitHub-hosted
// ubuntu-24.04 — never a self-hosted label — and the gomaxprocs1 cells
// resolve exactly as the shared small-set expression does.
func TestSelfHosted_FlakeNightlyPrivilegedProfilesStayHosted(t *testing.T) {
	ex := trustedExprs(t)
	var legs *shJob
	for _, w := range loadAllWorkflows(t) {
		if w.name == "flake-nightly.yml" {
			if j, ok := w.wf.Jobs["legs"]; ok {
				legs = &j
			}
		}
	}
	if legs == nil {
		t.Fatal("flake-nightly.yml has no legs job")
	}
	hosted := map[string]bool{"netlag": true, "cpuquota": true}
	profiles := matrixValues(legs.Strategy.Matrix, "profile")
	seen := map[string]bool{}
	for _, p := range profiles {
		seen[p] = true
		sawSelfHosted := false
		for _, c := range trustTable() {
			ctx := map[string]any{"matrix": map[string]any{"profile": p}}
			for k, v := range c.ctx {
				ctx[k] = v
			}
			got, err := evalGHExpr(legs.RunsOn.Value, ctx)
			if err != nil {
				t.Fatalf("legs runs-on: %v", err)
			}
			want, err := evalGHExpr(ex.runsOnSmall, ctx)
			if err != nil {
				t.Fatal(err)
			}
			if hosted[p] {
				want = "ubuntu-24.04"
			}
			if got != want {
				t.Errorf("profile=%s, %s: runs-on resolves to %v, want %v", p, c.name, got, want)
			}
			s, _ := got.(string)
			sawSelfHosted = sawSelfHosted || selfHostedLabels[s]
			if hosted[p] && selfHostedLabels[s] {
				t.Errorf("profile=%s, %s: resolves to self-hosted %s", p, c.name, s)
			}
		}
		if !hosted[p] && !sawSelfHosted {
			t.Errorf("profile=%s never reaches the self-hosted runner — only netlag and cpuquota are carved out", p)
		}
	}
	for _, p := range []string{"gomaxprocs1", "cpuquota", "netlag"} {
		if !seen[p] {
			t.Errorf("flake-nightly.yml legs: no %s profile", p)
		}
	}
}

// TestSelfHosted_HostedLabelExpression: a publishing job may pick its
// label with an expression only when every label it can evaluate to is a
// GitHub-hosted literal. Anything that could reach the runner variable or
// a self-hosted label classifies as non-hosted, which
// TestSelfHosted_PublishingHostedLiteralOnly reports for a publishing job.
func TestSelfHosted_HostedLabelExpression(t *testing.T) {
	job := func(runsOn string) shJob {
		var j shJob
		src := "runs-on: " + runsOn + "\n" +
			"permissions:\n  contents: read\n  packages: write\n" +
			"strategy:\n  matrix:\n    include: ${{ fromJSON(needs.changes.outputs.build_matrix) }}\n" +
			"steps:\n  - uses: docker/login-action@8aa5831fb8d48d8f76594c7ddde61ae58019f550 # v4.8.0\n"
		if err := yaml.Unmarshal([]byte(src), &j); err != nil {
			t.Fatalf("%s: %v", runsOn, err)
		}
		return j
	}
	w := loadedWorkflow{name: "synthetic.yml"}
	for _, tc := range []struct {
		runsOn string
		hosted bool
	}{
		{`"${{ matrix.platform == 'linux/arm64' && 'ubuntu-24.04-arm' || 'ubuntu-latest' }}"`, true},
		{`"${{ matrix.platform != 'linux/amd64' && 'ubuntu-24.04-arm' || 'ubuntu-24.04' }}"`, true},
		{`"${{ matrix.platform == 'linux/arm64' && 'ubuntu-24.04-arm' || matrix.os == 'x' && 'ubuntu-22.04' || 'ubuntu-24.04' }}"`, true},
		{`"${{ matrix.platform == 'linux/arm64' && 'llmsafespaces-ci' || 'ubuntu-latest' }}"`, false},
		{`"${{ matrix.platform == 'linux/arm64' && 'ubuntu-24.04-arm' || 'llmsafespaces-ci' }}"`, false},
		{`"${{ matrix.platform == 'llmsafespaces-ci' && 'ubuntu-24.04-arm' || 'ubuntu-latest' }}"`, false},
		{`"${{ vars.CI_RUNNER || 'ubuntu-latest' }}"`, false},
		{`"${{ vars.CI_RUNNER != '' && vars.CI_RUNNER || 'ubuntu-latest' }}"`, false},
		{`"${{ matrix.platform == 'linux/arm64' && vars.CI_RUNNER || 'ubuntu-latest' }}"`, false},
		{`"${{ needs.changes.outputs.arm64 == 'true' && 'ubuntu-24.04-arm' || 'ubuntu-latest' }}"`, false},
		{`"${{ github.actor == 'lenaxia' && 'ubuntu-24.04-arm' || 'ubuntu-latest' }}"`, false},
		{`"${{ matrix.runner == 'ubuntu-latest' && 'ubuntu-latest' || 'ubuntu-24.04-arm' }}"`, false},
		{`"${{ matrix.platform == 'linux/arm64' && matrix.runner || 'ubuntu-latest' }}"`, false},
		{`"${{ format('{0}', 'ubuntu-latest') }}"`, false},
		{`"${{ 'ubuntu-latest' }}"`, false},
	} {
		j := job(tc.runsOn)
		if pub, _ := isPublishing(w, j); !pub {
			t.Fatalf("%s: synthetic job is not classified as publishing", tc.runsOn)
		}
		class, detail := classifyRunsOn(j)
		if got := class == runnerHosted; got != tc.hosted {
			t.Errorf("runs-on %s: hosted=%v (%s), want %v", tc.runsOn, got, detail, tc.hosted)
		}
	}
}

// TestSelfHosted_NoRunnerSelectorJob: runner choice costs no job. A
// selector job runs GitHub-hosted in every workflow and every heavy job
// queues behind it in the hosted backlog — the cost #2786's
// ci-runner.yml carried and this layout removes.
func TestSelfHosted_NoRunnerSelectorJob(t *testing.T) {
	if _, err := os.Stat(filepath.Join(repoRoot(t), ".github", "workflows", "ci-runner.yml")); err == nil {
		t.Error(".github/workflows/ci-runner.yml exists — runner selection lives in each job's runs-on, not in a reusable selector")
	}
	for _, w := range loadAllWorkflows(t) {
		body := stripYAMLCommentLines(w.raw)
		if strings.Contains(body, "ci-runner.yml") {
			t.Errorf("%s references ci-runner.yml", w.name)
		}
		if strings.Contains(body, "ci-trusted-actor.sh") {
			t.Errorf("%s runs %s — the script renders the shared expression; workflows carry it inline", w.name, trustedActorScript)
		}
		for id, j := range w.wf.Jobs {
			if id == "runner" {
				t.Errorf("%s: job `runner` — no selector job; decide in runs-on", w.name)
			}
			if strings.Contains(strings.ToLower(j.Uses), "runner") {
				t.Errorf("%s/%s: reusable-workflow call %s looks like a runner selector", w.name, id, j.Uses)
			}
		}
	}
}

// TestSelfHosted_NoNeedsRunner: nothing waits on, or reads, a runner job.
func TestSelfHosted_NoNeedsRunner(t *testing.T) {
	for _, w := range loadAllWorkflows(t) {
		if strings.Contains(stripYAMLCommentLines(w.raw), "needs.runner") {
			t.Errorf("%s reads needs.runner.* — use the shared trusted expression inline", w.name)
		}
		for id, j := range w.wf.Jobs {
			if jobNeeds(j, "runner") {
				t.Errorf("%s/%s: needs `runner`", w.name, id)
			}
		}
	}
}

// TestSelfHosted_RunnerVariableReadInOnePlace: vars.CI_RUNNER appears only
// inside verbatim copies of the shared runs-on expression, and every copy
// matches the script's render (`check` is what `sync` would fix).
func TestSelfHosted_RunnerVariableReadInOnePlace(t *testing.T) {
	ex := trustedExprs(t)
	for _, w := range loadAllWorkflows(t) {
		for i, line := range strings.Split(stripYAMLCommentLines(w.raw), "\n") {
			if !strings.Contains(line, "vars.CI_RUNNER") {
				continue
			}
			ro, isRunsOn := strings.CutPrefix(strings.TrimSpace(line), "runs-on: ")
			if rest, _, _, _ := stripCarveOut(ro); !isRunsOn || !ex.isShared(rest) {
				t.Errorf("%s (non-comment line %d) reads vars.CI_RUNNER outside the shared runs-on expression: %s", w.name, i+1, strings.TrimSpace(line))
			}
		}
	}
	if out, err := runTrustedActorScript(t, "check"); err != nil {
		t.Errorf("%s check: %v\n%s", trustedActorScript, err, out)
	}
}

// TestSelfHosted_PublishingHostedLiteralOnly: a publishing job's runs-on
// never involves the trusted expression, the runner variable or any
// context but matrix — a literal hosted label, an all-hosted matrix, or a
// hosted-label matrix expression (classifyRunsOn).
func TestSelfHosted_PublishingHostedLiteralOnly(t *testing.T) {
	n := 0
	for _, w := range loadAllWorkflows(t) {
		for id, j := range w.wf.Jobs {
			if j.Uses != "" {
				continue
			}
			pub, _ := isPublishing(w, j)
			if !pub {
				continue
			}
			n++
			v := strings.TrimSpace(j.RunsOn.Value)
			if c, detail := classifyRunsOn(j); c != runnerHosted {
				t.Errorf("%s/%s: publishing job runs-on %q is not hosted-literal-only (%s)", w.name, id, v, detail)
			}
			for _, ctx := range []string{"vars.", "needs.", "github.", "inputs.", "env."} {
				if strings.Contains(v, ctx) {
					t.Errorf("%s/%s: publishing job runs-on reads %s — hosted literals only", w.name, id, ctx)
				}
			}
		}
	}
	if n == 0 {
		t.Fatal("no publishing jobs found — isPublishing is broken")
	}
}

// trustCase is one row of the shared expression's truth table.
type trustCase struct {
	name string
	ctx  map[string]any
	// trusted is the guard's value; label is runs-on's.
	trusted bool
	label   string
}

const (
	testRepo   = "lenaxia/LLMSafeSpaces"
	testRunner = "llmsafespaces-home"
)

type trustRun struct {
	event, actor, triggering, author, head, runner string
	noTriggering                                   bool
}

func (r trustRun) ctx() map[string]any {
	gh := map[string]any{
		"event_name": r.event,
		"actor":      r.actor,
		"repository": testRepo,
		"event":      map[string]any{},
	}
	switch {
	case r.noTriggering:
	case r.triggering != "":
		gh["triggering_actor"] = r.triggering
	default:
		gh["triggering_actor"] = r.actor
	}
	if r.event == "pull_request" || r.event == "pull_request_target" {
		pr := map[string]any{"user": map[string]any{"login": r.author}}
		if r.head != "" {
			pr["head"] = map[string]any{"repo": map[string]any{"full_name": r.head}}
		} else {
			pr["head"] = map[string]any{"repo": nil}
		}
		gh["event"] = map[string]any{"pull_request": pr}
	}
	vars := map[string]any{}
	if r.runner != "-" {
		vars["CI_RUNNER"] = r.runner
	}
	return map[string]any{"github": gh, "vars": vars}
}

func trustTable() []trustCase {
	pr := func(author, actor, head string) trustRun {
		return trustRun{event: "pull_request", actor: actor, author: author, head: head, runner: testRunner}
	}
	ev := func(event, actor string) trustRun {
		return trustRun{event: event, actor: actor, runner: testRunner}
	}
	with := func(r trustRun, f func(*trustRun)) trustRun { f(&r); return r }
	row := func(name string, r trustRun, trusted bool, label string) trustCase {
		return trustCase{name: name, ctx: r.ctx(), trusted: trusted, label: label}
	}
	const hosted = "ubuntu-24.04"
	return []trustCase{
		// The five rows the switch is judged on.
		row("fork PR", pr("lenaxia", "lenaxia", "lenaxia/fork"), false, hosted),
		row("untrusted author, same repo", pr("collab", "collab", testRepo), false, hosted),
		row("trusted author, same repo", pr("lenaxia", "lenaxia", testRepo), true, testRunner),
		row("variable unset", with(pr("lenaxia", "lenaxia", testRepo), func(r *trustRun) { r.runner = "-" }), true, hosted),
		row("push to main by the owner", ev("push", "lenaxia"), true, testRunner),
		// #2786's table, carried over.
		row("coder bot same-repo PR", pr("agentic-actor-coder[bot]", "agentic-actor-coder[bot]", testRepo), true, testRunner),
		row("renovate same-repo PR", pr("renovate[bot]", "renovate[bot]", testRepo), true, testRunner),
		row("fork PR by a stranger", pr("mallory", "mallory", "mallory/LLMSafeSpaces"), false, hosted),
		row("fork PR by a stranger, trusted actor", pr("mallory", "lenaxia", "mallory/LLMSafeSpaces"), false, hosted),
		row("same-repo PR by an untrusted author, trusted actor", pr("collab", "lenaxia", testRepo), false, hosted),
		row("trusted author, untrusted pusher", pr("lenaxia", "collab", testRepo), false, hosted),
		row("untrusted re-run of a trusted PR", with(pr("lenaxia", "lenaxia", testRepo), func(r *trustRun) { r.triggering = "collab" }), false, hosted),
		row("trusted re-run of a trusted PR", with(pr("agentic-actor-coder[bot]", "agentic-actor-coder[bot]", testRepo), func(r *trustRun) { r.triggering = "lenaxia" }), true, testRunner),
		row("no triggering actor in context", with(pr("lenaxia", "lenaxia", testRepo), func(r *trustRun) { r.noTriggering = true }), true, testRunner),
		// GitHub logins are case-insensitive (one account), and so is
		// expression equality: a case-folded login is the same login.
		row("case-folded login is the same account", pr("Lenaxia", "Lenaxia", testRepo), true, testRunner),
		row("missing head repo (deleted fork)", pr("lenaxia", "lenaxia", ""), false, hosted),
		row("pull_request_target never", with(pr("lenaxia", "lenaxia", testRepo), func(r *trustRun) { r.event = "pull_request_target" }), false, hosted),
		row("issue_comment never", ev("issue_comment", "lenaxia"), false, hosted),
		row("workflow_run never", ev("workflow_run", "lenaxia"), false, hosted),
		row("push by non-allowlisted collaborator", ev("push", "collab"), false, hosted),
		row("push by owner, re-run by collaborator", with(ev("push", "lenaxia"), func(r *trustRun) { r.triggering = "collab" }), false, hosted),
		row("push by collaborator, re-run by owner", with(ev("push", "collab"), func(r *trustRun) { r.triggering = "lenaxia" }), false, hosted),
		row("trusted author, untrusted pusher, re-run by owner", with(pr("lenaxia", "collab", testRepo), func(r *trustRun) { r.triggering = "lenaxia" }), false, hosted),
		row("dispatch by owner", ev("workflow_dispatch", "lenaxia"), true, testRunner),
		row("dispatch by collaborator", ev("workflow_dispatch", "collab"), false, hosted),
		// merge_group is never trusted: its payload names no PR authors,
		// and an approved fork PR can be queued.
		row("merge queue", ev("merge_group", "github-actions[bot]"), false, hosted),
		row("merge queue, owner", ev("merge_group", "lenaxia"), false, hosted),
		row("merge queue, untrusted actor", ev("merge_group", "collab"), false, hosted),
		row("schedule", ev("schedule", "whoever"), true, testRunner),
		row("schedule, variable unset", with(ev("schedule", "whoever"), func(r *trustRun) { r.runner = "-" }), true, hosted),
		row("rollback: variable empty", with(pr("lenaxia", "lenaxia", testRepo), func(r *trustRun) { r.runner = "" }), true, hosted),
		row("variable set to hosted", with(pr("lenaxia", "lenaxia", testRepo), func(r *trustRun) { r.runner = hosted }), true, hosted),
		row("rollback to hosted, push to main", with(ev("push", "lenaxia"), func(r *trustRun) { r.runner = hosted }), true, hosted),
		row("rollback to hosted, schedule", with(ev("schedule", "whoever"), func(r *trustRun) { r.runner = hosted }), true, hosted),
		row("variable set to ubuntu-latest", with(pr("lenaxia", "lenaxia", testRepo), func(r *trustRun) { r.runner = "ubuntu-latest" }), true, "ubuntu-latest"),
		row("untrusted run ignores the variable", with(pr("collab", "collab", testRepo), func(r *trustRun) { r.runner = "llmsafespaces-home" }), false, hosted),
	}
}

// smallLabel is the small-set label a trust row resolves to: the
// variable's value plus -small wherever the large set gets the variable.
//
// A GitHub-hosted label in the variable (the rollback sentinel) is not a
// scale set: the small set must fall back to ubuntu-24.04, never to
// "<hosted>-small", a label no runner serves.
func smallLabel(c trustCase) string {
	if !c.trusted {
		return c.label
	}
	v, _ := c.ctx["vars"].(map[string]any)["CI_RUNNER"].(string)
	switch {
	case hostedLabels[v]:
		return "ubuntu-24.04"
	case v != "" && c.label == v:
		return v + "-small"
	}
	return c.label
}

// trustTableFailures evaluates both expressions over the table; small
// selects the small-set labels.
func trustTableFailures(runsOn, guard string, small ...bool) ([]string, error) {
	var fails []string
	for _, c := range trustTable() {
		if len(small) > 0 && small[0] {
			c.label = smallLabel(c)
		}
		label, err := evalGHExpr(runsOn, c.ctx)
		if err != nil {
			return nil, err
		}
		g, err := evalGHExpr(guard, c.ctx)
		if err != nil {
			return nil, err
		}
		if label != c.label || exprTruthy(g) != c.trusted {
			fails = append(fails, c.name+": runs-on="+exprString(label)+" trusted="+exprString(exprTruthy(g))+
				", want runs-on="+c.label+" trusted="+exprString(c.trusted))
		}
	}
	return fails, nil
}

// TestSelfHosted_TrustedActorDecisions: the truth table of the exact
// expression text the workflows carry.
func TestSelfHosted_TrustedActorDecisions(t *testing.T) {
	ex := trustedExprs(t)
	fails, err := trustTableFailures(ex.runsOn, ex.guard)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range fails {
		t.Error(f)
	}
	small, err := trustTableFailures(ex.runsOnSmall, ex.guard, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range small {
		t.Error("small set: " + f)
	}
}

// TestSelfHosted_TruthTableCatchesMutations: each clause of the predicate
// is load-bearing — dropping any one of them turns at least one row red.
func TestSelfHosted_TruthTableCatchesMutations(t *testing.T) {
	ex := trustedExprs(t)
	for _, m := range []struct{ name, from, to string }{
		{"drop same-repo check", "github.event.pull_request.head.repo.full_name == github.repository && ", ""},
		{"drop PR-author check", "&& contains(fromJSON('" + trustedActorsJSON(t) + "'), github.event.pull_request.user.login)", ""},
		{"drop actor check", "contains(fromJSON('" + trustedActorsJSON(t) + "'), github.actor) && ", ""},
		{"drop triggering-actor check", "(!github.triggering_actor || contains(fromJSON('" + trustedActorsJSON(t) + "'), github.triggering_actor)) && ", ""},
		{"trust every event", "github.event_name == 'pull_request' && ", "true || "},
		{"drop schedule", "github.event_name == 'schedule' || ", ""},
		{"drop the variable", "&& vars.CI_RUNNER ||", "&& 'llmsafespaces-home' ||"},
		{"hosted default changed", "|| 'ubuntu-24.04' }}", "|| 'ubuntu-latest' }}"},
		{"re-admit merge_group", "github.event_name == 'push' || ", "github.event_name == 'push' || github.event_name == 'merge_group' || "},
		{"trust merge_group unconditionally", "github.event_name == 'schedule' || ", "github.event_name == 'schedule' || github.event_name == 'merge_group' || "},
	} {
		ro, g := strings.Replace(ex.runsOn, m.from, m.to, 1), strings.Replace(ex.guard, m.from, m.to, 1)
		if ro == ex.runsOn && g == ex.guard {
			t.Errorf("%s: mutation does not apply — the expression changed shape; update this test", m.name)
			continue
		}
		fails, err := trustTableFailures(ro, g)
		if err != nil {
			t.Errorf("%s: %v", m.name, err)
			continue
		}
		if len(fails) == 0 {
			t.Errorf("%s: no truth-table row catches this mutation", m.name)
		}
	}
}

func trustedActorsJSON(t *testing.T) string {
	t.Helper()
	var quoted []string
	for _, a := range pinnedTrustedActors {
		quoted = append(quoted, `"`+a+`"`)
	}
	return "[" + strings.Join(quoted, ",") + "]"
}

// TestSelfHosted_SharedExpressionShape: the rendered runs-on is the
// guard's predicate wrapped in the variable/hosted-default ternary, so
// the two can never disagree about who is trusted.
func TestSelfHosted_SharedExpressionShape(t *testing.T) {
	ex := trustedExprs(t)
	pred := strings.TrimSuffix(strings.TrimPrefix(ex.guard, "${{ "), " }}")
	if want := "${{ (" + pred + ") && vars.CI_RUNNER || 'ubuntu-24.04' }}"; ex.runsOn != want {
		t.Errorf("runs-on expression is not (guard) && vars.CI_RUNNER || 'ubuntu-24.04'\n got: %s\nwant: %s", ex.runsOn, want)
	}
	if want := "${{ (" + pred + ") && vars.CI_RUNNER && !startsWith(vars.CI_RUNNER, 'ubuntu-') && format('{0}-small', vars.CI_RUNNER) || 'ubuntu-24.04' }}"; ex.runsOnSmall != want {
		t.Errorf("runs-on-small expression is not (guard) && vars.CI_RUNNER && !startsWith(vars.CI_RUNNER, 'ubuntu-') && format('{0}-small', vars.CI_RUNNER) || 'ubuntu-24.04'\n got: %s\nwant: %s", ex.runsOnSmall, want)
	}
	if n := strings.Count(pred, "fromJSON('"+trustedActorsJSON(t)+"')"); n != 3 {
		t.Errorf("predicate should test the pinned allowlist 3 times (actor, triggering actor, PR author); found %d", n)
	}
}

var pinnedTrustedActors = []string{"lenaxia", "agentic-actor-coder[bot]", "ai-workflows-propagation[bot]", "renovate[bot]", "github-actions[bot]"}

// TestSelfHosted_TrustedActorAllowlistPinned: the allowlist is a trust
// decision — changing it is a deliberate, reviewed edit of both the script
// and this pin (docs/ci/self-hosted-runners.md §Trust boundary).
func TestSelfHosted_TrustedActorAllowlistPinned(t *testing.T) {
	body := readFile(t, filepath.Join(repoRoot(t), "hack", "ci-trusted-actor.sh"))
	m := regexp.MustCompile(`(?s)TRUSTED_ACTORS=\((.*?)\)`).FindStringSubmatch(body)
	if m == nil {
		t.Fatal("TRUSTED_ACTORS array not found in hack/ci-trusted-actor.sh")
	}
	var got []string
	for _, q := range regexp.MustCompile(`"([^"]*)"`).FindAllStringSubmatch(m[1], -1) {
		got = append(got, q[1])
	}
	want := pinnedTrustedActors
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("TRUSTED_ACTORS = %v, want %v", got, want)
	}
}

func TestSelfHosted_LeastPrivilegePermissions(t *testing.T) {
	for _, w := range loadAllWorkflows(t) {
		scalar, scopes, present := grants(w.wf.Permissions)
		if !present {
			t.Errorf("%s: no top-level permissions: block (declare `permissions: contents: read`)", w.name)
			continue
		}
		if scalar != "" && scalar != "read-all" && scalar != "{}" {
			t.Errorf("%s: top-level permissions %q is not read-only", w.name, scalar)
		}
		for k, v := range scopes {
			if v != "read" && v != "none" {
				t.Errorf("%s: top-level permissions grants %s: %s — writes belong on the job that needs them", w.name, k, v)
			}
		}
		allowed := map[string]bool{}
		for _, s := range allowedJobWrites[w.name] {
			allowed[s] = true
		}
		used := map[string]bool{}
		for id, j := range w.wf.Jobs {
			for _, s := range writeScopes(j.Permissions) {
				used[s] = true
				if !allowed[s] {
					t.Errorf("%s/%s: job grants %s: write, not allowlisted for this workflow (allowedJobWrites)", w.name, id, s)
				}
			}
		}
		for s := range allowed {
			if !used[s] {
				t.Errorf("%s: allowedJobWrites lists %s but no job uses it — drop the stale entry", w.name, s)
			}
		}
	}
	for name := range allowedJobWrites {
		if _, err := os.Stat(filepath.Join(repoRoot(t), ".github", "workflows", name)); err != nil {
			t.Errorf("allowedJobWrites lists %s, which does not exist", name)
		}
	}
}

var (
	shaPinnedRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_./-]+@[0-9a-f]{40}$`)
	// lenaxia/ai-workflows is the owner's own reusable-workflow repo. Its
	// propagation bot (propagate.yml) rewrites these refs to the new
	// semver tag on every release and keeps `with: version:` in lockstep
	// (gha_callers_test.go) — a SHA pin would be reverted to a tag by the
	// next propagation PR. Exact semver tags only; no branches.
	aiWorkflowsPinRe = regexp.MustCompile(`^lenaxia/ai-workflows/\.github/workflows/[A-Za-z0-9_-]+\.yml@v[0-9]+\.[0-9]+\.[0-9]+$`)
)

func TestSelfHosted_ActionsPinnedToSHA(t *testing.T) {
	for _, w := range loadAllWorkflows(t) {
		var refs []string
		for _, j := range w.wf.Jobs {
			if j.Uses != "" {
				refs = append(refs, j.Uses)
			}
			for _, s := range j.Steps {
				if s.Uses != "" {
					refs = append(refs, s.Uses)
				}
			}
		}
		for _, ref := range refs {
			switch {
			case strings.HasPrefix(ref, "./"):
				continue
			case aiWorkflowsPinRe.MatchString(ref):
				continue
			case strings.HasPrefix(ref, "docker://"):
				if !regexp.MustCompile(`@sha256:[0-9a-f]{64}$`).MatchString(ref) {
					t.Errorf("%s: %s — docker:// actions must be digest-pinned", w.name, ref)
				}
				continue
			case !shaPinnedRe.MatchString(ref):
				t.Errorf("%s: `uses: %s` is not pinned to a full commit SHA", w.name, ref)
				continue
			}
			line := regexp.MustCompile(`(?m)uses:\s*` + regexp.QuoteMeta(ref) + `\s+#\s*[A-Za-z0-9_-]*v[0-9]`)
			if !line.MatchString(w.raw) {
				t.Errorf("%s: `uses: %s` needs a `# vX.Y` version comment", w.name, ref)
			}
		}
	}
}

// TestSelfHosted_HeavyJobsNeedNoHostedJob: a heavy job that `needs` a
// GitHub-hosted job waits in the hosted queue before it is even created,
// which is the hop #2787 removed for the selector. After #2787, ci.yml's
// and secrets-integration.yml's `changes` jobs still ran hosted and held
// their heavy jobs back 20-46 min (2027-01-01); they now take the shared
// trusted expression too. Every job a heavy job needs must be
// self-hosted-eligible the same way.
func TestSelfHosted_HeavyJobsNeedNoHostedJob(t *testing.T) {
	for _, w := range loadAllWorkflows(t) {
		for id, j := range w.wf.Jobs {
			if c, _ := classifyRunsOn(j); c != runnerEligible {
				continue
			}
			var needs []string
			switch j.Needs.Kind {
			case yaml.ScalarNode:
				needs = []string{j.Needs.Value}
			case yaml.SequenceNode:
				for _, n := range j.Needs.Content {
					needs = append(needs, n.Value)
				}
			}
			for _, n := range needs {
				dep, ok := w.wf.Jobs[n]
				if !ok {
					t.Errorf("%s/%s needs unknown job %q", w.name, id, n)
					continue
				}
				if c, detail := classifyRunsOn(dep); c != runnerEligible {
					t.Errorf("%s/%s needs %s, which runs on %q — a hosted prerequisite puts the hosted queue back in front of a self-hosted job; give it the shared trusted expression", w.name, id, n, detail)
				}
			}
		}
	}
}

// rollbackFailures: with a GitHub-hosted label in CI_RUNNER (the documented
// rollback sets ubuntu-24.04), every trusted event resolves the large set to
// that hosted label and the small set to ubuntu-24.04. It never resolves to
// "<hosted>-small", a label no runner serves, which would leave the job queued
// forever. It doesn't go through smallLabel, so a bug mirrored there can't
// hide one in the expression.
func rollbackFailures(runsOn, runsOnSmall string) ([]string, error) {
	var fails []string
	for _, v := range []string{"ubuntu-24.04", "ubuntu-latest", "ubuntu-22.04"} {
		for _, r := range []trustRun{
			{event: "pull_request", actor: "lenaxia", author: "lenaxia", head: testRepo, runner: v},
			{event: "push", actor: "lenaxia", runner: v},
			{event: "schedule", actor: "whoever", runner: v},
			{event: "workflow_dispatch", actor: "lenaxia", runner: v},
		} {
			large, err := evalGHExpr(runsOn, r.ctx())
			if err != nil {
				return nil, err
			}
			small, err := evalGHExpr(runsOnSmall, r.ctx())
			if err != nil {
				return nil, err
			}
			if large != v {
				fails = append(fails, "CI_RUNNER="+v+" "+r.event+": large set resolves to "+exprString(large)+", want "+v)
			}
			if small != "ubuntu-24.04" {
				fails = append(fails, "CI_RUNNER="+v+" "+r.event+": small set resolves to "+exprString(small)+", want ubuntu-24.04")
			}
		}
	}
	return fails, nil
}

// TestSelfHosted_RollbackSentinelHostedOnBothSets: the rollback documented
// in docs/ci/self-hosted-runners.md (set CI_RUNNER to ubuntu-24.04) sends
// BOTH sets to GitHub-hosted runners.
func TestSelfHosted_RollbackSentinelHostedOnBothSets(t *testing.T) {
	ex := trustedExprs(t)
	fails, err := rollbackFailures(ex.runsOn, ex.runsOnSmall)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range fails {
		t.Error(f)
	}
	// Mutation: the pre-fix small expression (no hosted-label guard) must
	// fail this test.
	unguarded := strings.Replace(ex.runsOnSmall, " && !startsWith(vars.CI_RUNNER, 'ubuntu-')", "", 1)
	if unguarded == ex.runsOnSmall {
		t.Fatal("the small expression lost its hosted-label guard shape; update this test")
	}
	if fails, err := rollbackFailures(ex.runsOn, unguarded); err != nil || len(fails) == 0 {
		t.Errorf("rollback check does not catch the unguarded small expression (err %v)", err)
	}
}
