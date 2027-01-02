package ghaworkflows

// pi_e2e_lane_test.go — drift pin for the pi end-to-end lane
// (.github/workflows/pi-e2e.yml, tsk-crimson-tanker-endures). The lane's
// setup is e2e-nightly's own setup prefix (kind + local registry + the
// same image builds incl. pi + the same agentd-sidecar helm install). If
// the two drift, a PR can pass on a stack the nightly no longer builds.
// Every shared step must equal the nightly step of the same name
// (uses/with/env/if/run/id), in nightly order, and the workflow env must
// match. It also pins the lane's shape: PR path triggers on pi + harness
// delivery, the nightly schedule, a per-PR concurrency group distinct
// from the nightly's, a read-only token, the sidecar install, and
// local/pi-restart-e2e.sh as the payload.

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type piLaneStep struct {
	Name string            `yaml:"name"`
	Uses string            `yaml:"uses"`
	With map[string]any    `yaml:"with"`
	Env  map[string]string `yaml:"env"`
	If   string            `yaml:"if"`
	Run  string            `yaml:"run"`
	ID   string            `yaml:"id"`
}

type piLaneWorkflow struct {
	On          map[string]any    `yaml:"on"`
	Concurrency map[string]any    `yaml:"concurrency"`
	Permissions map[string]string `yaml:"permissions"`
	Env         map[string]string `yaml:"env"`
	Jobs        map[string]struct {
		Steps []piLaneStep `yaml:"steps"`
	} `yaml:"jobs"`
}

func loadPiLaneWorkflow(t *testing.T, rel string) piLaneWorkflow {
	t.Helper()
	var wf piLaneWorkflow
	if err := yaml.Unmarshal([]byte(readFile(t, filepath.Join(repoRoot(t), rel))), &wf); err != nil {
		t.Fatalf("parse %s: %v", rel, err)
	}
	return wf
}

func piLaneStepKey(s piLaneStep) string {
	if s.Name != "" {
		return s.Name
	}
	return s.Uses
}

const piLaneFile = ".github/workflows/pi-e2e.yml"

var piLaneOwnSteps = map[string]bool{
	"Run the pi restart-survival e2e": true,
	"Dump cluster state on failure":   true,
	"Teardown":                        true,
}

func TestPiE2ELane_SetupIsTheNightlysSetup(t *testing.T) {
	lane := loadPiLaneWorkflow(t, piLaneFile)
	nightly := loadPiLaneWorkflow(t, ".github/workflows/e2e-nightly.yml")
	kindJob, ok := nightly.Jobs["e2e-kind"]
	if !ok {
		t.Fatalf("e2e-nightly.yml has no e2e-kind job")
	}
	var want []piLaneStep
	for _, s := range kindJob.Steps {
		want = append(want, s)
		if piLaneStepKey(s) == "Wait for rollout" {
			break
		}
	}
	if len(want) == 0 || piLaneStepKey(want[len(want)-1]) != "Wait for rollout" {
		t.Fatalf("could not derive the nightly's setup prefix")
	}
	job, ok := lane.Jobs["pi-e2e"]
	if !ok {
		t.Fatalf("%s must define the pi-e2e job", piLaneFile)
	}
	var got []piLaneStep
	for _, s := range job.Steps {
		if !piLaneOwnSteps[piLaneStepKey(s)] {
			got = append(got, s)
		}
	}
	if len(got) != len(want) {
		var gk, wk []string
		for _, s := range got {
			gk = append(gk, piLaneStepKey(s))
		}
		for _, s := range want {
			wk = append(wk, piLaneStepKey(s))
		}
		t.Fatalf("pi-e2e shared steps must be exactly the nightly's setup prefix.\nlane:    %q\nnightly: %q", gk, wk)
	}
	for i := range want {
		if piLaneStepKey(got[i]) != piLaneStepKey(want[i]) {
			t.Errorf("step %d: lane has %q where the nightly has %q", i, piLaneStepKey(got[i]), piLaneStepKey(want[i]))
			continue
		}
		if !reflect.DeepEqual(got[i], want[i]) {
			t.Errorf("lane step %q drifted from e2e-nightly.yml — copy the nightly step verbatim.\nlane:    %+v\nnightly: %+v",
				piLaneStepKey(got[i]), got[i], want[i])
		}
	}
	for k := range piLaneOwnSteps {
		found := false
		for _, s := range job.Steps {
			found = found || piLaneStepKey(s) == k
		}
		if !found {
			t.Errorf("pi-e2e must keep its own %q step", k)
		}
	}
	if !reflect.DeepEqual(lane.Env, nightly.Env) {
		t.Errorf("lane env %v must equal the nightly's %v (step bodies reference it)", lane.Env, nightly.Env)
	}
}

func TestPiE2ELane_Shape(t *testing.T) {
	lane := loadPiLaneWorkflow(t, piLaneFile)

	pr, ok := lane.On["pull_request"].(map[string]any)
	if !ok {
		t.Fatalf("the pi lane must trigger on pull_request")
	}
	var paths []string
	for _, p := range pr["paths"].([]any) {
		paths = append(paths, p.(string))
	}
	joined := " " + strings.Join(paths, " ") + " "
	for _, want := range []string{
		"runtimes/pi/**", "pkg/agent/pi/**", "cmd/workspace-agentd/pi_*",
		"controller/internal/workspace/pi_*", "controller/internal/workspace/harness_*",
		"controller/internal/workspace/agentd_sidecar*", "api/internal/services/workspace/harness_*",
		"helm/templates/controller-deployment.yaml", "helm/templates/configmap-api.yaml",
		"local/pi-restart-e2e.sh", piLaneFile, ".github/workflows/e2e-nightly.yml",
	} {
		if !strings.Contains(joined, " "+want+" ") {
			t.Errorf("pi lane paths must include %q (a pi/harness-delivery change that skips the lane is the offered-but-unbuildable class)", want)
		}
	}
	if _, ok := lane.On["schedule"]; !ok {
		t.Errorf("the pi lane must also run nightly (on.schedule)")
	}
	if _, ok := lane.On["workflow_dispatch"]; !ok {
		t.Errorf("the pi lane must be dispatchable")
	}

	group, _ := lane.Concurrency["group"].(string)
	if group == "" || group == "e2e-nightly" || !strings.Contains(group, "pull_request.number") {
		t.Errorf("concurrency group %q must be per-PR and distinct from e2e-nightly's", group)
	}
	if lane.Permissions["contents"] != "read" || len(lane.Permissions) != 1 {
		t.Errorf("lane token must be contents: read only, got %v", lane.Permissions)
	}

	var run, helm string
	for _, s := range lane.Jobs["pi-e2e"].Steps {
		switch piLaneStepKey(s) {
		case "Run the pi restart-survival e2e":
			run = s.Run
		case "Helm install LLMSafeSpaces":
			helm = s.Run
		}
	}
	if strings.TrimSpace(run) != "bash local/pi-restart-e2e.sh" {
		t.Errorf("the lane's payload must be local/pi-restart-e2e.sh, got %q", run)
	}
	for _, want := range []string{"controller.agentdSidecar.enabled=true", "controller.piDelivery.image="} {
		if !strings.Contains(helm, want) {
			t.Errorf("the lane's helm install must carry %q (pi is delivered only on the sidecar topology)", want)
		}
	}
	if strings.Contains(helm, "harness.enabled") {
		t.Errorf("the lane must not seed harness.enabled: the default must offer pi by itself")
	}
}
