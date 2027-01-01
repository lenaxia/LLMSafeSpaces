// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package ghaworkflows

// self_hosted_runners_test.go — the trust boundary for the self-hosted CI
// runners (docs/ci/self-hosted-runners.md). Four properties, over every
// workflow in .github/workflows:
//
//  1. Guard: every job that can land on a self-hosted runner either takes
//     runs-on from needs.runner.outputs.label (the reusable
//     ci-runner.yml, which resolves vars.CI_RUNNER only for same-repo
//     runs with allowlisted actors) or, for a job pinned to a self-hosted
//     label, gates on needs.runner.outputs.trusted == 'true'. The
//     allowlist lives in ONE place (hack/ci-trusted-actor.sh). No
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
	"testing"

	"gopkg.in/yaml.v3"
)

const (
	runnerSelectWorkflow = "./.github/workflows/ci-runner.yml"
	runnerLabelExpr      = "${{ needs.runner.outputs.label }}"
	trustedGuard         = "needs.runner.outputs.trusted == 'true'"
)

// hostedLabels are the GitHub-hosted images this repo uses. A publishing
// job's runs-on must resolve to one of these.
var hostedLabels = map[string]bool{
	"ubuntu-latest":    true,
	"ubuntu-24.04":     true,
	"ubuntu-22.04":     true,
	"ubuntu-24.04-arm": true,
	"ubuntu-22.04-arm": true,
}

// selfHostedLabels are the self-hosted scale sets a job may name
// literally (gated on the trusted output).
var selfHostedLabels = map[string]bool{
	"llmsafespaces-ci":    true,
	"lenaxia-dind-runner": true,
}

// heavyJobs is the exact set of jobs that take runs-on from the runner
// variable. A heavy job silently moved back to a literal label (or a new
// job quietly made eligible) reddens this pin.
var heavyJobs = []string{
	"ci.yml/board-generation-suite",
	"ci.yml/test",
	"ci.yml/test-full",
	"e2e-attachments-single-container.yml/e2e-kind",
	"e2e-nightly.yml/e2e-kind",
	"envtest.yml/envtest",
	"flake-nightly.yml/legs",
	"pi-e2e.yml/pi-e2e",
	"posture-gate.yml/posture-gate",
	"s5-overlay-validation.yml/s5-overlay",
	"secrets-integration.yml/pkg-secrets-integration",
	"tla-model-checking.yml/tlc",
	"us2-kind-integration.yml/us2-kind",
	"workspace-lifecycle-integration.yml/ws-lifecycle-kind",
}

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
	"ci.yml":                     {"packages", "pull-requests"},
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
	runnerEligible                      // needs.runner.outputs.label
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
	case v == runnerLabelExpr:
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

func TestSelfHosted_RunnerSelectionAndGuards(t *testing.T) {
	gotHeavy := map[string]bool{}
	for _, w := range loadAllWorkflows(t) {
		trig := w.triggers()
		runnerJob, hasRunnerJob := w.wf.Jobs["runner"]
		if hasRunnerJob && runnerJob.Uses != runnerSelectWorkflow {
			t.Errorf("%s: job id `runner` is reserved for `uses: %s`", w.name, runnerSelectWorkflow)
		}
		for id, j := range w.wf.Jobs {
			where := w.name + "/" + id
			if j.Uses != "" {
				if j.Uses == runnerSelectWorkflow && id != "runner" {
					t.Errorf("%s: call the runner-selection workflow as job id `runner`", where)
				}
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
			if !hasRunnerJob || runnerJob.Uses != runnerSelectWorkflow {
				t.Errorf("%s: self-hosted-eligible job but the workflow has no `runner: uses: %s` job", where, runnerSelectWorkflow)
			}
			needsRunner := false
			for _, n := range nodeStrings(j.Needs) {
				needsRunner = needsRunner || n == "runner"
			}
			if !needsRunner {
				t.Errorf("%s: self-hosted-eligible job must list `runner` in needs", where)
			}
			if w := writeScopes(j.Permissions); len(w) > 0 {
				t.Errorf("%s: self-hosted-eligible job holds write grants %v — self-hosted jobs run read-only", where, w)
			}
			switch class {
			case runnerEligible:
				gotHeavy[where] = true
			case runnerSelfHosted:
				cond := strings.TrimSpace(j.If)
				cond = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(cond, "${{"), "}}"))
				rest := strings.TrimSpace(strings.TrimPrefix(cond, trustedGuard))
				if !strings.HasPrefix(cond, trustedGuard) || (rest != "" && !strings.HasPrefix(rest, "&&")) {
					t.Errorf("%s: job pinned to self-hosted label %s must gate `if: %s && (...)`; got %q", where, detail, trustedGuard, j.If)
				}
			}
		}
	}
	for _, want := range heavyJobs {
		if !gotHeavy[want] {
			t.Errorf("%s: heavy job must take runs-on from %s", want, runnerLabelExpr)
		}
		delete(gotHeavy, want)
	}
	for extra := range gotHeavy {
		t.Errorf("%s: takes runs-on from the runner variable but is not in heavyJobs — add it deliberately", extra)
	}
}

// TestSelfHosted_HostedLabelExpression: a publishing job may pick its
// label with an expression only when every label it can evaluate to is a
// GitHub-hosted literal. Anything that could reach the runner variable or
// a self-hosted label is unclassifiable, which the guard test reports.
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
		{`"${{ needs.runner.outputs.trusted == 'true' && 'ubuntu-24.04-arm' || 'ubuntu-latest' }}"`, false},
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
		if !tc.hosted && class != runnerUnknown {
			t.Errorf("runs-on %s: class %v, want unknown (reported by the guard test)", tc.runsOn, class)
		}
	}
}

func TestSelfHosted_RunnerVariableReadInOnePlace(t *testing.T) {
	for _, w := range loadAllWorkflows(t) {
		body := stripYAMLCommentLines(w.raw)
		if w.name != "ci-runner.yml" && strings.Contains(body, "vars.CI_RUNNER") {
			t.Errorf("%s reads vars.CI_RUNNER directly — runner selection goes through %s only", w.name, runnerSelectWorkflow)
		}
		if strings.Contains(body, "ci-trusted-actor.sh") && w.name != "ci-runner.yml" {
			t.Errorf("%s runs hack/ci-trusted-actor.sh — call %s instead", w.name, runnerSelectWorkflow)
		}
	}
}

func TestSelfHosted_RunnerSelectWorkflowContract(t *testing.T) {
	var w loadedWorkflow
	for _, x := range loadAllWorkflows(t) {
		if x.name == "ci-runner.yml" {
			w = x
		}
	}
	if w.name == "" {
		t.Fatal(".github/workflows/ci-runner.yml missing")
	}
	if trig := w.triggers(); len(trig) != 1 || !trig["workflow_call"] {
		t.Errorf("ci-runner.yml must be workflow_call only; got %v", trig)
	}
	sel, ok := w.wf.Jobs["select"]
	if !ok || len(w.wf.Jobs) != 1 {
		t.Fatalf("ci-runner.yml must have exactly one job `select`")
	}
	if c, _ := classifyRunsOn(sel); c != runnerHosted || sel.RunsOn.Value == runnerLabelExpr {
		t.Errorf("ci-runner.yml select must run GitHub-hosted; got %q", sel.RunsOn.Value)
	}
	for _, want := range []string{
		"EVENT_NAME: ${{ github.event_name }}",
		"ACTOR: ${{ github.actor }}",
		"TRIGGERING_ACTOR: ${{ github.triggering_actor }}",
		"PR_AUTHOR: ${{ github.event.pull_request.user.login }}",
		"PR_HEAD_REPO: ${{ github.event.pull_request.head.repo.full_name }}",
		"REPOSITORY: ${{ github.repository }}",
		"CI_RUNNER: ${{ vars.CI_RUNNER }}",
		"run: bash hack/ci-trusted-actor.sh",
		"label: ${{ steps.pick.outputs.label }}",
		"trusted: ${{ steps.pick.outputs.trusted }}",
	} {
		if !strings.Contains(w.raw, want) {
			t.Errorf("ci-runner.yml missing %q", want)
		}
	}
}

func runTrustedActor(t *testing.T, env map[string]string) map[string]string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "out")
	cmd := exec.Command("bash", filepath.Join(repoRoot(t), "hack", "ci-trusted-actor.sh"))
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GITHUB_OUTPUT=" + out}
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ci-trusted-actor.sh: %v\n%s", err, b)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	res := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		k, v, _ := strings.Cut(line, "=")
		res[k] = v
	}
	return res
}

func TestSelfHosted_TrustedActorDecisions(t *testing.T) {
	const repo = "lenaxia/LLMSafeSpaces"
	pr := func(author, actor, head string) map[string]string {
		return map[string]string{
			"EVENT_NAME": "pull_request", "ACTOR": actor, "PR_AUTHOR": author,
			"PR_HEAD_REPO": head, "REPOSITORY": repo, "CI_RUNNER": "llmsafespaces-ci",
		}
	}
	with := func(m map[string]string, k, v string) map[string]string {
		c := map[string]string{}
		for a, b := range m {
			c[a] = b
		}
		c[k] = v
		return c
	}
	cases := []struct {
		name    string
		env     map[string]string
		trusted string
		label   string
	}{
		{"owner same-repo PR", pr("lenaxia", "lenaxia", repo), "true", "llmsafespaces-ci"},
		{"coder bot same-repo PR", pr("agentic-actor-coder[bot]", "agentic-actor-coder[bot]", repo), "true", "llmsafespaces-ci"},
		{"renovate same-repo PR", pr("renovate[bot]", "renovate[bot]", repo), "true", "llmsafespaces-ci"},
		{"fork PR by the owner", pr("lenaxia", "lenaxia", "lenaxia/fork"), "false", "ubuntu-24.04"},
		{"fork PR by a stranger", pr("mallory", "mallory", "mallory/LLMSafeSpaces"), "false", "ubuntu-24.04"},
		{"same-repo PR by a non-allowlisted author", pr("collab", "collab", repo), "false", "ubuntu-24.04"},
		{"trusted author, untrusted pusher", pr("lenaxia", "collab", repo), "false", "ubuntu-24.04"},
		{"untrusted re-run of a trusted PR", with(pr("lenaxia", "lenaxia", repo), "TRIGGERING_ACTOR", "collab"), "false", "ubuntu-24.04"},
		{"trusted re-run of a trusted PR", with(pr("agentic-actor-coder[bot]", "agentic-actor-coder[bot]", repo), "TRIGGERING_ACTOR", "lenaxia"), "true", "llmsafespaces-ci"},
		{"case-folded login is not the login", pr("Lenaxia", "Lenaxia", repo), "false", "ubuntu-24.04"},
		{"missing head repo", pr("lenaxia", "lenaxia", ""), "false", "ubuntu-24.04"},
		{"pull_request_target never", with(pr("lenaxia", "lenaxia", repo), "EVENT_NAME", "pull_request_target"), "false", "ubuntu-24.04"},
		{"issue_comment never", map[string]string{"EVENT_NAME": "issue_comment", "ACTOR": "lenaxia", "REPOSITORY": repo, "CI_RUNNER": "llmsafespaces-ci"}, "false", "ubuntu-24.04"},
		{"push by owner", map[string]string{"EVENT_NAME": "push", "ACTOR": "lenaxia", "REPOSITORY": repo, "CI_RUNNER": "llmsafespaces-ci"}, "true", "llmsafespaces-ci"},
		{"push by non-allowlisted collaborator", map[string]string{"EVENT_NAME": "push", "ACTOR": "collab", "REPOSITORY": repo, "CI_RUNNER": "llmsafespaces-ci"}, "false", "ubuntu-24.04"},
		{"dispatch by owner", map[string]string{"EVENT_NAME": "workflow_dispatch", "ACTOR": "lenaxia", "REPOSITORY": repo, "CI_RUNNER": "llmsafespaces-ci"}, "true", "llmsafespaces-ci"},
		{"merge queue", map[string]string{"EVENT_NAME": "merge_group", "ACTOR": "github-actions[bot]", "REPOSITORY": repo, "CI_RUNNER": "llmsafespaces-ci"}, "true", "llmsafespaces-ci"},
		{"schedule", map[string]string{"EVENT_NAME": "schedule", "ACTOR": "whoever", "REPOSITORY": repo, "CI_RUNNER": "llmsafespaces-ci"}, "true", "llmsafespaces-ci"},
		{"rollback: variable unset", with(pr("lenaxia", "lenaxia", repo), "CI_RUNNER", ""), "true", "ubuntu-24.04"},
		{"variable set to hosted", with(pr("lenaxia", "lenaxia", repo), "CI_RUNNER", "ubuntu-24.04"), "true", "ubuntu-24.04"},
		{"malformed variable falls back", with(pr("lenaxia", "lenaxia", repo), "CI_RUNNER", `["self-hosted", "x"]`), "true", "ubuntu-24.04"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := runTrustedActor(t, c.env)
			if got["trusted"] != c.trusted || got["label"] != c.label {
				t.Errorf("got trusted=%s label=%s, want trusted=%s label=%s", got["trusted"], got["label"], c.trusted, c.label)
			}
		})
	}
}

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
	want := []string{"lenaxia", "agentic-actor-coder[bot]", "ai-workflows-propagation[bot]", "renovate[bot]", "github-actions[bot]"}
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
