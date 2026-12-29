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

	// The smoke's shared steps must be EXACTLY the nightly's setup prefix
	// (every step through "Wait for rollout", in order) followed by the
	// nightly's "Run e2e test suite". A deleted, added or reordered setup
	// step goes red, as well as a drifted one.
	// Only the nightly's kind job: e2e-nightly also carries the
	// track-red job (#2578), whose steps are not setup.
	kindJob, ok := nightly.Jobs["e2e-kind"]
	if !ok {
		t.Fatalf("e2e-nightly.yml has no e2e-kind job")
	}
	var want []ghStep
	for _, s := range kindJob.Steps {
		want = append(want, s)
		if stepKey(s) == "Wait for rollout" {
			break
		}
	}
	for _, s := range kindJob.Steps {
		if stepKey(s) == "Run e2e test suite" {
			want = append(want, s)
		}
	}
	if len(want) < 2 || stepKey(want[len(want)-2]) != "Wait for rollout" || stepKey(want[len(want)-1]) != "Run e2e test suite" {
		t.Fatalf("could not derive the nightly's setup prefix + test step (got %d steps)", len(want))
	}
	smokeOnly := map[string]bool{"Dump cluster state on failure": true, "Teardown": true}
	job, ok := smoke.Jobs["smoke"]
	if !ok {
		t.Fatalf("e2e-pr-smoke.yml must define the smoke job")
	}
	var got []ghStep
	for _, s := range job.Steps {
		if !smokeOnly[stepKey(s)] {
			got = append(got, s)
		}
	}
	if len(got) != len(want) {
		var gk, wk []string
		for _, s := range got {
			gk = append(gk, stepKey(s))
		}
		for _, s := range want {
			wk = append(wk, stepKey(s))
		}
		t.Fatalf("smoke steps must be exactly the nightly's setup prefix + its test step.\nsmoke:   %q\nnightly: %q", gk, wk)
	}
	for i := range want {
		if stepKey(got[i]) != stepKey(want[i]) {
			t.Errorf("step %d: smoke has %q where the nightly has %q (order or membership drift)", i, stepKey(got[i]), stepKey(want[i]))
			continue
		}
		if !reflect.DeepEqual(got[i], want[i]) {
			t.Errorf("smoke step %q drifted from e2e-nightly.yml. Copy the nightly step verbatim.\nsmoke:   %+v\nnightly: %+v", stepKey(got[i]), got[i], want[i])
		}
	}
	for _, k := range []string{"Dump cluster state on failure", "Teardown"} {
		found := false
		for _, s := range job.Steps {
			found = found || stepKey(s) == k
		}
		if !found {
			t.Errorf("smoke must keep its own %q step", k)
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
	for _, want := range []string{"api/**", "controller/**", "cmd/workspace-agentd/**", "pkg/**", "helm/**", "runtimes/**",
		"local/test.sh", "local/lib/**", "local/kind-cluster-nightly.yaml", "local/postgres-redis.yaml", ".github/workflows/e2e-pr-smoke.yml"} {
		if !strings.Contains(joined, want) {
			t.Errorf("smoke paths must include %q (a stack change that skips the smoke is the four-month-red class)", want)
		}
	}
	group, _ := smoke.Concurrency["group"].(string)
	if group == "" || group == "e2e-nightly" || !strings.Contains(group, "pull_request.number") {
		t.Errorf("concurrency group %q must be per-PR and distinct from e2e-nightly's global group (cancel-in-progress there would cancel the scheduled run)", group)
	}
	if cip, _ := smoke.Concurrency["cancel-in-progress"].(bool); !cip {
		t.Errorf("smoke concurrency must cancel-in-progress (a superseded push's smoke is waste on a congested runner pool)")
	}
	if smoke.Permissions["contents"] != "read" || len(smoke.Permissions) != 1 {
		t.Errorf("smoke token must be contents: read only, got %v", smoke.Permissions)
	}
}

// TestE2EPRSmoke_HealthProbeIsTestShs pins that the smoke has no opencode
// health probe of its own. Its verdict is local/test.sh's dual-stack
// probe, the one #2521 fixed for opencode 2.x (GET /api/info JSON, V1
// /global/health fallback). A second copy in the workflow could drift
// back to "any 200", and 2.x answers a dead route with its SPA's 200.
func TestE2EPRSmoke_HealthProbeIsTestShs(t *testing.T) {
	raw := readFile(t, filepath.Join(repoRoot(t), ".github/workflows/e2e-pr-smoke.yml"))
	for _, route := range []string{"/global/health", "/api/info", ":4096"} {
		if strings.Contains(raw, route) {
			t.Errorf("e2e-pr-smoke.yml mentions %q: the smoke must not probe opencode itself; local/test.sh's shared probe is the verdict", route)
		}
	}
	smoke := loadWorkflow(t, ".github/workflows/e2e-pr-smoke.yml")
	found := false
	for _, job := range smoke.Jobs {
		for _, s := range job.Steps {
			if strings.TrimSpace(s.Run) == "bash local/test.sh" {
				found = true
			}
		}
	}
	if !found {
		t.Errorf("the smoke must run `bash local/test.sh` verbatim (its health probe is the shared one)")
	}
}
