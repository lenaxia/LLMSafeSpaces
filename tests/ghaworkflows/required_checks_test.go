// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package ghaworkflows

// required_checks_test.go: pins for the merge-queue contract in
// docs/ci/required-checks.md. GitHub's merge queue waits for every required
// check on the merge_group commit. A required workflow that doesn't trigger
// on merge_group (or that hides its check behind a workflow-level paths
// filter) stalls the queue until its timeout. One that reads
// github.event.pull_request.* on a merge group sees an empty payload. One
// whose publish steps key only on `event_name != 'pull_request'` would push
// images from a queue commit. The doc's table is the source of truth that
// an admin copies into the ruleset, so it is parsed here, not duplicated.

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const requiredChecksDoc = "docs/ci/required-checks.md"

type requiredRow struct {
	workflow string
	file     string
	check    string
	advisory []string
}

var backticked = regexp.MustCompile("`([^`]+)`")

func parseRequiredChecks(t *testing.T) []requiredRow {
	t.Helper()
	doc := readFile(t, filepath.Join(repoRoot(t), requiredChecksDoc))
	begin := strings.Index(doc, "<!-- required-checks:begin -->")
	end := strings.Index(doc, "<!-- required-checks:end -->")
	if begin < 0 || end < begin {
		t.Fatalf("%s must delimit the required-set table with required-checks:begin/end markers", requiredChecksDoc)
	}
	var rows []requiredRow
	for _, line := range strings.Split(doc[begin:end], "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "|") || strings.HasPrefix(line, "|---") || strings.HasPrefix(line, "| Workflow |") {
			continue
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		if len(cells) != 4 {
			t.Fatalf("%s: row %q must have 4 cells (workflow, file, check, advisory)", requiredChecksDoc, line)
		}
		one := func(cell string) string {
			m := backticked.FindAllStringSubmatch(cell, -1)
			if len(m) != 1 {
				t.Fatalf("%s: cell %q must hold exactly one `code` value", requiredChecksDoc, cell)
			}
			return m[0][1]
		}
		row := requiredRow{
			workflow: strings.TrimSpace(cells[0]),
			file:     one(cells[1]),
			check:    one(cells[2]),
		}
		for _, m := range backticked.FindAllStringSubmatch(cells[3], -1) {
			row.advisory = append(row.advisory, m[1])
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		t.Fatalf("%s: the required-set table is empty", requiredChecksDoc)
	}
	return rows
}

type rcStep struct {
	Run string            `yaml:"run"`
	Env map[string]string `yaml:"env"`
}

type rcJob struct {
	Name  string    `yaml:"name"`
	If    string    `yaml:"if"`
	Needs yaml.Node `yaml:"needs"`
	Steps []rcStep  `yaml:"steps"`
}

func (j rcJob) needs(t *testing.T) []string {
	t.Helper()
	switch j.Needs.Kind {
	case 0:
		return nil
	case yaml.ScalarNode:
		return []string{j.Needs.Value}
	default:
		var out []string
		if err := j.Needs.Decode(&out); err != nil {
			t.Fatalf("decode needs: %v", err)
		}
		return out
	}
}

type rcWorkflow struct {
	Name string               `yaml:"name"`
	On   map[string]yaml.Node `yaml:"on"`
	Jobs map[string]yaml.Node `yaml:"jobs"`
}

func loadRequiredWorkflow(t *testing.T, rel string) (rcWorkflow, string) {
	t.Helper()
	raw := readFile(t, filepath.Join(repoRoot(t), rel))
	var wf rcWorkflow
	if err := yaml.Unmarshal([]byte(raw), &wf); err != nil {
		t.Fatalf("parse %s: %v", rel, err)
	}
	return wf, raw
}

func TestRequiredChecks_EveryRequiredWorkflowRunsOnMergeGroup(t *testing.T) {
	rows := parseRequiredChecks(t)
	seenChecks := map[string]string{}
	for _, row := range rows {
		t.Run(row.workflow, func(t *testing.T) {
			if prev, dup := seenChecks[row.check]; dup {
				t.Fatalf("required check %q is listed for both %s and %s; ruleset contexts must be unique", row.check, prev, row.file)
			}
			seenChecks[row.check] = row.file

			wf, _ := loadRequiredWorkflow(t, row.file)
			if wf.Name != row.workflow {
				t.Fatalf("%s: name %q, the doc says %q", row.file, wf.Name, row.workflow)
			}

			mg, ok := wf.On["merge_group"]
			if !ok {
				t.Fatalf("%s must trigger on merge_group, or the merge queue waits for %q until it times out", row.file, row.check)
			}
			var mgSpec struct {
				Types []string `yaml:"types"`
			}
			if err := mg.Decode(&mgSpec); err != nil {
				t.Fatalf("%s: decode merge_group: %v", row.file, err)
			}
			if len(mgSpec.Types) != 1 || mgSpec.Types[0] != "checks_requested" {
				t.Fatalf("%s: merge_group must be `types: [checks_requested]`, got %v", row.file, mgSpec.Types)
			}

			if pr, ok := wf.On["pull_request"]; ok && pr.Kind == yaml.MappingNode {
				var prSpec map[string]any
				if err := pr.Decode(&prSpec); err != nil {
					t.Fatalf("%s: decode pull_request: %v", row.file, err)
				}
				for _, k := range []string{"paths", "paths-ignore"} {
					if _, has := prSpec[k]; has {
						t.Fatalf("%s: pull_request.%s hides the required check from untouched PRs (and merge_group has no paths support); gate at job level with hack/ci-paths-changed.sh", row.file, k)
					}
				}
			}

			jobs := map[string]rcJob{}
			for id, node := range wf.Jobs {
				var j rcJob
				if err := node.Decode(&j); err != nil {
					t.Fatalf("%s: decode job %s: %v", row.file, id, err)
				}
				jobs[id] = j
			}
			req, ok := jobs["required"]
			if !ok {
				t.Fatalf("%s must have a `required` aggregator job", row.file)
			}
			if req.Name != row.check {
				t.Fatalf("%s: the required job is named %q, the doc (and so the ruleset) says %q", row.file, req.Name, row.check)
			}
			if strings.TrimSpace(req.If) != "always()" {
				t.Fatalf("%s: the required job must be `if: always()`; a skipped aggregator satisfies the ruleset vacuously, got %q", row.file, req.If)
			}
			gate := false
			for _, s := range req.Steps {
				if strings.Contains(s.Run, "hack/ci-required-gate.sh") && strings.Contains(s.Env["NEEDS_JSON"], "toJSON(needs)") {
					gate = true
				}
			}
			if !gate {
				t.Fatalf("%s: the required job must run hack/ci-required-gate.sh with NEEDS_JSON: ${{ toJSON(needs) }}", row.file)
			}

			advisory := map[string]bool{}
			for _, a := range row.advisory {
				if _, ok := jobs[a]; !ok {
					t.Fatalf("%s: advisory job %q (from the doc) does not exist", row.file, a)
				}
				advisory[a] = true
			}
			needed := map[string]bool{}
			for _, n := range req.needs(t) {
				if advisory[n] {
					t.Fatalf("%s: %q is listed as advisory but the required job needs it", row.file, n)
				}
				needed[n] = true
			}
			var missing []string
			for id := range jobs {
				if id != "required" && !advisory[id] && !needed[id] {
					missing = append(missing, id)
				}
			}
			sort.Strings(missing)
			if len(missing) > 0 {
				t.Fatalf("%s: jobs %v are neither needed by %q nor listed as advisory in %s; a new job must gate merges or be declared advisory", row.file, missing, row.check, requiredChecksDoc)
			}
		})
	}
}

// TestRequiredChecks_NoPullRequestPayloadOnMergeGroup: a merge_group event
// carries github.event.merge_group.*, not github.event.pull_request.*. A job
// in a merge_group workflow may read the PR payload only behind an `if:`
// that restricts it to pull_request events. Workflow-level keys (the
// concurrency group, env) can't be restricted, so they must not read it.
// Exempt: verbatim copies of the shared trusted runs-on / if expressions
// (hack/ci-trusted-actor.sh), whose PR-payload reads sit behind
// `github.event_name == 'pull_request' &&` and whose merge_group rows are
// pinned by TestSelfHosted_TrustedActorDecisions.
func TestRequiredChecks_NoPullRequestPayloadOnMergeGroup(t *testing.T) {
	shared := trustedExprs(t)
	for _, row := range parseRequiredChecks(t) {
		wf, raw := loadRequiredWorkflow(t, row.file)
		var top map[string]yaml.Node
		if err := yaml.Unmarshal([]byte(raw), &top); err != nil {
			t.Fatalf("parse %s: %v", row.file, err)
		}
		for key, node := range top {
			if key == "jobs" || key == "on" {
				continue
			}
			out, _ := yaml.Marshal(&node)
			if strings.Contains(string(out), "github.event.pull_request") {
				t.Errorf("%s: workflow-level %q reads github.event.pull_request.*, which is empty on merge_group", row.file, key)
			}
		}
		for id, node := range wf.Jobs {
			scan := node
			if node.Kind == yaml.MappingNode {
				scan.Content = nil
				for i := 0; i+1 < len(node.Content); i += 2 {
					k, v := node.Content[i].Value, strings.TrimSpace(node.Content[i+1].Value)
					if (k == "runs-on" && v == shared.runsOn) || (k == "if" && v == shared.guard) {
						continue
					}
					scan.Content = append(scan.Content, node.Content[i], node.Content[i+1])
				}
			}
			out, _ := yaml.Marshal(&scan)
			if !strings.Contains(string(out), "github.event.pull_request") {
				continue
			}
			var j rcJob
			if err := node.Decode(&j); err != nil {
				t.Fatalf("%s: decode job %s: %v", row.file, id, err)
			}
			if strings.TrimSpace(j.If) != "github.event_name == 'pull_request'" {
				t.Errorf("%s: job %q reads github.event.pull_request.* but its if: (%q) does not restrict it to pull_request events", row.file, id, j.If)
			}
		}
	}
}

// TestRequiredChecks_MergeGroupNeverPublishes: in a merge_group workflow a
// guard of the form `event_name != 'pull_request'` means "publish / do
// push-only work". On its own it is TRUE on a merge group, so a queue commit
// would push images (or run the full-history scan). Every such guard must
// also exclude merge_group.
func TestRequiredChecks_MergeGroupNeverPublishes(t *testing.T) {
	for _, row := range parseRequiredChecks(t) {
		_, raw := loadRequiredWorkflow(t, row.file)
		for i, line := range strings.Split(raw, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "#") {
				continue
			}
			if strings.Contains(line, "github.event_name != 'pull_request'") &&
				!strings.Contains(line, "github.event_name != 'merge_group'") {
				t.Errorf("%s:%d: `github.event_name != 'pull_request'` is true on merge_group; add `&& github.event_name != 'merge_group'`:\n%s", row.file, i+1, line)
			}
		}
	}
}

// TestRequiredChecks_RulesetMatchesDoc: docs/ci/merge-queue-ruleset.json is
// the payload an admin POSTs to create the ruleset. Its required contexts
// must be exactly the doc's required checks, each pinned to the GitHub
// Actions app (15368) so no other app can satisfy one, and the queue must
// squash-merge.
func TestRequiredChecks_RulesetMatchesDoc(t *testing.T) {
	var rs struct {
		Rules []struct {
			Type       string `json:"type"`
			Parameters struct {
				MergeMethod          string   `json:"merge_method"`
				AllowedMergeMethods  []string `json:"allowed_merge_methods"`
				RequiredStatusChecks []struct {
					Context       string `json:"context"`
					IntegrationID int    `json:"integration_id"`
				} `json:"required_status_checks"`
			} `json:"parameters"`
		} `json:"rules"`
	}
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(repoRoot(t), "docs/ci/merge-queue-ruleset.json"))), &rs); err != nil {
		t.Fatalf("parse ruleset: %v", err)
	}
	var want, got []string
	for _, row := range parseRequiredChecks(t) {
		want = append(want, row.check)
	}
	seen := map[string]bool{}
	for _, r := range rs.Rules {
		seen[r.Type] = true
		switch r.Type {
		case "required_status_checks":
			for _, c := range r.Parameters.RequiredStatusChecks {
				if c.IntegrationID != 15368 {
					t.Errorf("required check %q must be pinned to the GitHub Actions app (integration_id 15368), got %d", c.Context, c.IntegrationID)
				}
				got = append(got, c.Context)
			}
		case "merge_queue":
			if r.Parameters.MergeMethod != "SQUASH" {
				t.Errorf("merge_queue.merge_method = %q, want SQUASH", r.Parameters.MergeMethod)
			}
		case "pull_request":
			if len(r.Parameters.AllowedMergeMethods) != 1 || r.Parameters.AllowedMergeMethods[0] != "squash" {
				t.Errorf("pull_request.allowed_merge_methods = %v, want [squash]", r.Parameters.AllowedMergeMethods)
			}
		}
	}
	for _, typ := range []string{"pull_request", "required_status_checks", "merge_queue"} {
		if !seen[typ] {
			t.Errorf("ruleset is missing the %s rule", typ)
		}
	}
	sort.Strings(want)
	sort.Strings(got)
	if strings.Join(want, "\n") != strings.Join(got, "\n") {
		t.Fatalf("ruleset required contexts %q != %s required checks %q", got, requiredChecksDoc, want)
	}
}

func runHack(t *testing.T, stdin string, env []string, script string, args ...string) (string, int) {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	root := repoRoot(t)
	cmd := exec.Command("bash", append([]string{filepath.Join(root, script)}, args...)...)
	cmd.Dir = root
	cmd.Env = append(cmd.Environ(), env...)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("%s: %v", script, err)
	}
	return strings.TrimSpace(string(out)), code
}

func TestCIPathsChanged_GlobSemantics(t *testing.T) {
	cases := []struct {
		name     string
		files    []string
		patterns []string
		want     string
	}{
		{"double star crosses dirs", []string{"spec/tla/sub/MC_X.cfg"}, []string{"spec/tla/**"}, "true"},
		{"exact file", []string{".github/workflows/tla-model-checking.yml"}, []string{"spec/tla/**", ".github/workflows/tla-model-checking.yml"}, "true"},
		{"dot is literal", []string{".github/workflows/tla-model-checkingXyml"}, []string{".github/workflows/tla-model-checking.yml"}, "false"},
		{"single star stays in segment", []string{"cmd/workspace-agentd/sub/pi_x.go"}, []string{"cmd/workspace-agentd/pi_*"}, "false"},
		{"single star matches in segment", []string{"cmd/workspace-agentd/pi_x.go"}, []string{"cmd/workspace-agentd/pi_*"}, "true"},
		{"untouched", []string{"docs/README.md", "api/main.go"}, []string{"spec/tla/**"}, "false"},
		{"one hit in a mixed list", []string{"docs/README.md", "spec/tla/A.tla"}, []string{"spec/tla/**"}, "true"},
		{"empty diff fails safe", nil, []string{"spec/tla/**"}, "true"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, code := runHack(t, strings.Join(tc.files, "\n"), nil, "hack/ci-paths-changed.sh", tc.patterns...)
			if code != 0 || got != tc.want {
				t.Fatalf("files %q patterns %q: got %q (exit %d), want %q", tc.files, tc.patterns, got, code, tc.want)
			}
		})
	}
}

// ghCanceledResult is GitHub's literal job result for a canceled job. It is
// split so `make pre-commit-fix` (misspell -w) can't rewrite it to the
// American spelling, which GitHub never emits.
const ghCanceledResult = "cancel" + "led"

func TestCIRequiredGate_Results(t *testing.T) {
	cases := []struct {
		name  string
		needs string
		pass  bool
	}{
		{"success and skipped pass", `{"a":{"result":"success","outputs":{}},"b":{"result":"skipped","outputs":{}}}`, true},
		{"failure fails", `{"a":{"result":"success"},"b":{"result":"failure"}}`, false},
		{"canceled fails", `{"a":{"result":"` + ghCanceledResult + `"}}`, false},
		{"missing result fails", `{"a":{}}`, false},
		{"no needs fails", `{}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := exec.LookPath("jq"); err != nil {
				t.Skip("jq not available")
			}
			out, code := runHack(t, "", []string{"NEEDS_JSON=" + tc.needs}, "hack/ci-required-gate.sh")
			if (code == 0) != tc.pass {
				t.Fatalf("NEEDS_JSON=%s: exit %d, want pass=%v\n%s", tc.needs, code, tc.pass, out)
			}
		})
	}
}
