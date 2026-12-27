package ghaworkflows

// e2e_pr_smoke_test.go — drift pin for the slim PR-time kind smoke
// (coverage audit S4: "re-enable e2e-pr.yml or a slim PR-time smoke").
// The smoke's setup is the nightly's own setup. If the two drift, a PR
// can pass on a stack the nightly no longer builds, or fail on one it
// does. This pin holds every smoke step except the smoke's own
// diagnostics and teardown identical to the nightly step of the same
// name (uses/with/env/if/run), in nightly order. It also holds the
// lane's shape: PR-triggered and path-gated, a per-PR concurrency group
// distinct from the nightly's global one, read-only token, and
// local/test.sh as the payload.

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type ghStep struct {
	Name string            `yaml:"name"`
	Uses string            `yaml:"uses"`
	With map[string]any    `yaml:"with"`
	Env  map[string]string `yaml:"env"`
	If   string            `yaml:"if"`
	Run  string            `yaml:"run"`
	ID   string            `yaml:"id"`
}

type ghWorkflow struct {
	On          map[string]any    `yaml:"on"`
	Concurrency map[string]any    `yaml:"concurrency"`
	Permissions map[string]string `yaml:"permissions"`
	Env         map[string]string `yaml:"env"`
	Jobs        map[string]struct {
		Steps []ghStep `yaml:"steps"`
	} `yaml:"jobs"`
}

func loadWorkflow(t *testing.T, rel string) ghWorkflow {
	t.Helper()
	var wf ghWorkflow
	if err := yaml.Unmarshal([]byte(readFile(t, filepath.Join(repoRoot(t), rel))), &wf); err != nil {
		t.Fatalf("parse %s: %v", rel, err)
	}
	return wf
}

func stepKey(s ghStep) string {
	if s.Name != "" {
		return s.Name
	}
	return s.Uses
}

func TestE2EPRSmoke_SetupIsTheNightlysSetup(t *testing.T) {
	smoke := loadWorkflow(t, ".github/workflows/e2e-pr-smoke.yml")
	nightly := loadWorkflow(t, ".github/workflows/e2e-nightly.yml")

	nightSteps := map[string]ghStep{}
	nightOrder := map[string]int{}
	for _, j := range nightly.Jobs {
		for i, s := range j.Steps {
			nightSteps[stepKey(s)] = s
			nightOrder[stepKey(s)] = i
		}
	}
	smokeOnly := map[string]bool{"Dump cluster state on failure": true, "Teardown": true}

	job, ok := smoke.Jobs["smoke"]
	if !ok {
		t.Fatalf("e2e-pr-smoke.yml must define the smoke job")
	}
	last := -1
	var names []string
	for _, s := range job.Steps {
		k := stepKey(s)
		names = append(names, k)
		if smokeOnly[k] {
			continue
		}
		n, ok := nightSteps[k]
		if !ok {
			t.Errorf("smoke step %q has no nightly counterpart: the smoke must reuse the nightly's setup, not invent its own", k)
			continue
		}
		if !reflect.DeepEqual(s, n) {
			t.Errorf("smoke step %q drifted from e2e-nightly.yml. Copy the nightly step verbatim.\nsmoke:   %+v\nnightly: %+v", k, s, n)
		}
		if nightOrder[k] < last {
			t.Errorf("smoke step %q is out of the nightly's order", k)
		}
		last = nightOrder[k]
	}
	for _, must := range []string{"Create kind cluster", "Build and load images", "Helm install LLMSafeSpaces", "Wait for rollout", "Run e2e test suite"} {
		found := false
		for _, n := range names {
			found = found || n == must
		}
		if !found {
			t.Errorf("smoke must run %q", must)
		}
	}
	if !reflect.DeepEqual(smoke.Env, nightly.Env) {
		t.Errorf("smoke workflow env %v must equal the nightly's %v (step bodies reference it)", smoke.Env, nightly.Env)
	}
}

func TestE2EPRSmoke_LaneShape(t *testing.T) {
	smoke := loadWorkflow(t, ".github/workflows/e2e-pr-smoke.yml")
	pr, ok := smoke.On["pull_request"].(map[string]any)
	if !ok {
		t.Fatalf("the smoke must trigger on pull_request")
	}
	paths, _ := pr["paths"].([]any)
	joined := ""
	for _, p := range paths {
		joined += p.(string) + " "
	}
	for _, want := range []string{"api/**", "controller/**", "cmd/workspace-agentd/**", "pkg/**", "helm/**", "local/test.sh", ".github/workflows/e2e-pr-smoke.yml"} {
		if !strings.Contains(joined, want) {
			t.Errorf("smoke paths must include %q (a stack change that skips the smoke is the four-month-red class)", want)
		}
	}
	group, _ := smoke.Concurrency["group"].(string)
	if group == "" || group == "e2e-nightly" || !strings.Contains(group, "pull_request.number") {
		t.Errorf("concurrency group %q must be per-PR and distinct from e2e-nightly's global group (cancel-in-progress there would cancel the scheduled run)", group)
	}
	if smoke.Permissions["contents"] != "read" || len(smoke.Permissions) != 1 {
		t.Errorf("smoke token must be contents: read only, got %v", smoke.Permissions)
	}
}
