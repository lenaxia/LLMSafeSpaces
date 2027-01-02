// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package local_test

// kind_arch_pin_test.go — pins for hack/kind-pin-workspace-arch.sh.
// #2538 moved the shipped Workspace CRD's spec.architecture default to
// arm64. On amd64 kind nodes every default workspace then stays Pending
// with no node, which is how e2e-nightly 52136024791 failed. The script
// re-points the INSTALLED CRD's default at the node arch. It is executed
// here against a fake kubectl serving the real shipped CRD, so the
// patch path is the one the real schema has. The kind lanes' wiring is
// pinned too.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// fakeKubectl serves the CRD from a state file. On "patch crd" it PARSES
// the JSON-patch body and applies each op's path and value to the state
// with jq, so a wrong version index or path lands on the wrong node and
// the script's own verify read catches it. FAKE_PATCH_NOOP=1 models an
// apiserver that accepts the patch but does not apply it, to exercise the
// verify branch.
const fakeKubectl = `#!/usr/bin/env bash
printf '%s\n' "$*" >> "$FAKE_LOG"
args=" $* "
if [[ "$args" == *" get nodes "* ]]; then printf '%s' "$FAKE_NODE_ARCH"; exit 0; fi
if [[ "$args" == *" patch crd "* ]]; then
  [[ -n "${FAKE_PATCH_NOOP:-}" ]] && exit 0
  body=""; prev=""
  for a in "$@"; do [[ "$prev" == "-p" ]] && body="$a"; prev="$a"; done
  jq --argjson ops "$body" '
    reduce $ops[] as $op (.;
      ($op.path | ltrimstr("/") | split("/") | map(if test("^[0-9]+$") then tonumber else . end)) as $p
      | if $op.op == "replace" and (getpath($p) != null) then setpath($p; $op.value)
        else error("patch path does not exist: \($op.path)") end)' "$FAKE_CRD" > "$FAKE_CRD.new" || exit 1
  mv "$FAKE_CRD.new" "$FAKE_CRD"
  exit 0
fi
if [[ "$args" == *" get crd "* ]]; then cat "$FAKE_CRD"; exit 0; fi
exit 1
`

func runArchPin(t *testing.T, nodeArch string, crdJSON []byte, extraEnv ...string) (rc int, out string, calls []string) {
	t.Helper()
	for _, bin := range []string{"bash", "jq"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " not available")
		}
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(fakeKubectl), 0o755); err != nil {
		t.Fatal(err)
	}
	crdPath := filepath.Join(dir, "crd.json")
	if err := os.WriteFile(crdPath, crdJSON, 0o644); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "log")
	cmd := exec.Command("bash", "../hack/kind-pin-workspace-arch.sh", "kind-x")
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"),
		"FAKE_LOG="+logPath, "FAKE_CRD="+crdPath, "FAKE_NODE_ARCH="+nodeArch)
	cmd.Env = append(cmd.Env, extraEnv...)
	b, err := cmd.CombinedOutput()
	if ee, ok := err.(*exec.ExitError); ok {
		rc = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(logPath)
	return rc, string(b), strings.Split(strings.TrimSpace(string(raw)), "\n")
}

// shippedCRDJSON is the chart's real Workspace CRD, as the apiserver serves it.
func shippedCRDJSON(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile("../helm/crds/workspace.yaml")
	if err != nil {
		t.Fatal(err)
	}
	j, err := yaml.YAMLToJSON(raw)
	if err != nil {
		t.Fatalf("helm/crds/workspace.yaml → json: %v", err)
	}
	return j
}

func TestKindArchPin_PatchesTheShippedDefaultToTheNodeArch(t *testing.T) {
	crd := shippedCRDJSON(t)
	if !strings.Contains(string(crd), `"default":"arm64"`) {
		t.Skip("the shipped CRD default is no longer arm64; the pin's premise changed (keep the script, update this test)")
	}
	rc, out, calls := runArchPin(t, "amd64", crd)
	if rc != 0 {
		t.Fatalf("rc=%d out=%s", rc, out)
	}
	var patch string
	for _, c := range calls {
		if strings.Contains(c, "patch crd workspaces.llmsafespaces.dev") {
			patch = c
		}
	}
	if patch == "" {
		t.Fatalf("amd64 nodes + arm64 default must patch the CRD; calls=%v", calls)
	}
	for _, want := range []string{"--context kind-x", `"op":"replace"`, `"path":"/spec/versions/0/schema/openAPIV3Schema/properties/spec/properties/architecture/default"`, `"value":"amd64"`} {
		if !strings.Contains(patch, want) {
			t.Errorf("patch must carry %q: %s", want, patch)
		}
	}
	if !strings.Contains(out, "arm64 → amd64") {
		t.Errorf("the script must say what it changed: %s", out)
	}
}

func TestKindArchPin_IdempotentWhenAlreadyMatching(t *testing.T) {
	crd := strings.Replace(string(shippedCRDJSON(t)), `"default":"arm64"`, `"default":"amd64"`, 1)
	rc, out, calls := runArchPin(t, "amd64", []byte(crd))
	if rc != 0 {
		t.Fatalf("rc=%d out=%s", rc, out)
	}
	for _, c := range calls {
		if strings.Contains(c, "patch crd") {
			t.Fatalf("a matching default must not be patched: %v", calls)
		}
	}
}

func TestKindArchPin_LoudWhenTheSchemaMoved(t *testing.T) {
	crd := strings.Replace(string(shippedCRDJSON(t)), `"default":"arm64",`, ``, 1)
	if rc, out, _ := runArchPin(t, "amd64", []byte(crd)); rc == 0 || !strings.Contains(out, "schema moved") {
		t.Fatalf("a CRD with no architecture default must fail loudly (rc=%d): %s", rc, out)
	}
}

// TestKindArchPin_TargetsTheV1IndexNotSlotZero: with v1 at index 1 (behind
// a served v1alpha1), the patch must target /spec/versions/1/… and the
// v1 default must change. The fake applies the patch body literally, so
// a hard-coded 0 lands on v1alpha1 and the verify read fails.
func TestKindArchPin_TargetsTheV1IndexNotSlotZero(t *testing.T) {
	var crd map[string]any
	if err := json.Unmarshal(shippedCRDJSON(t), &crd); err != nil {
		t.Fatal(err)
	}
	spec := crd["spec"].(map[string]any)
	versions := spec["versions"].([]any)
	alpha, _ := json.Marshal(versions[0])
	var alphaV map[string]any
	_ = json.Unmarshal(alpha, &alphaV)
	alphaV["name"] = "v1alpha1"
	spec["versions"] = append([]any{alphaV}, versions...)
	raw, _ := json.Marshal(crd)
	rc, out, calls := runArchPin(t, "amd64", raw)
	if rc != 0 {
		t.Fatalf("rc=%d out=%s calls=%v", rc, out, calls)
	}
	joined := strings.Join(calls, "\n")
	if !strings.Contains(joined, `"path":"/spec/versions/1/schema/`) {
		t.Fatalf("the patch must target v1's index (1), got: %s", joined)
	}
}

func TestKindArchPin_GuardBranchesAreLoud(t *testing.T) {
	crd := shippedCRDJSON(t)
	if rc, out, _ := runArchPin(t, "ppc64le", crd); rc == 0 || !strings.Contains(out, "unsupported node architecture 'ppc64le'") {
		t.Errorf("an unsupported node arch must fail loudly (rc=%d): %s", rc, out)
	}
	noV1 := strings.Replace(string(crd), `"name":"v1"`, `"name":"v2"`, 1)
	if rc, out, _ := runArchPin(t, "amd64", []byte(noV1)); rc == 0 || !strings.Contains(out, "has no v1 version") {
		t.Errorf("a CRD with no v1 version must fail loudly (rc=%d): %s", rc, out)
	}
	if rc, out, _ := runArchPin(t, "amd64", crd, "FAKE_PATCH_NOOP=1"); rc == 0 || !strings.Contains(out, "patch did not take") {
		t.Errorf("a patch the apiserver did not apply must fail the verify (rc=%d): %s", rc, out)
	}
}

// TestKindArchPin_WiredIntoTheKindLanes: every kind lane that installs
// the chart and creates default workspaces runs the pin after the helm
// install and before the first workspace.
func TestKindArchPin_WiredIntoTheKindLanes(t *testing.T) {
	for _, wf := range []string{
		"../.github/workflows/e2e-nightly.yml",
		"../.github/workflows/e2e-attachments-single-container.yml",
		"../.github/workflows/us-70-delivery-pool.yml",
	} {
		raw, err := os.ReadFile(wf)
		if err != nil {
			t.Fatal(err)
		}
		s := string(raw)
		pin := strings.Index(s, "run: bash hack/kind-pin-workspace-arch.sh")
		install := strings.Index(s, "helm upgrade --install llmsafespaces helm")
		rollout := strings.Index(s, "      - name: Wait for rollout")
		if pin < 0 || install < 0 || rollout < 0 || pin < install || pin > rollout {
			t.Errorf("%s: the arch pin must run after the helm install and before 'Wait for rollout' (pin=%d install=%d rollout=%d)", wf, pin, install, rollout)
		}
	}
	// Script-driven kind lanes: the pin must follow the chart install and
	// precede the first workspace apply.
	for _, sc := range []struct{ path, install, firstWorkspace string }{
		{"bootstrap.sh", `upgrade --install "${RELEASE_NAME}"`, `ok "LLMSafeSpaces installed"`},
		{"s5-overlay-validation.sh", `helm upgrade --install "$RELEASE" helm`, "apply_workspace() {"},
		{"../scripts/us2-kind-integration.sh", `helm upgrade --install "$RELEASE" helm`, "kind: Workspace"},
	} {
		raw, err := os.ReadFile(sc.path)
		if err != nil {
			t.Fatal(err)
		}
		s := string(raw)
		pin := strings.Index(s, "hack/kind-pin-workspace-arch.sh")
		install := strings.Index(s, sc.install)
		first := strings.Index(s, sc.firstWorkspace)
		if pin < 0 || install < 0 || first < 0 || pin < install || pin > first {
			t.Errorf("%s: the arch pin must run after the chart install and before the first workspace (pin=%d install=%d first=%d)", sc.path, pin, install, first)
		}
	}
	// workspace-lifecycle-skew-e2e.sh is deliberately NOT wired. It
	// installs the LEGACY Workspace CRD, whose default is amd64, and LC-K4
	// applies the current CRD only to an already-created workspace. Pin
	// that premise, so a future switch to the current CRD forces the
	// wiring.
	legacy, err := os.ReadFile("../controller/internal/workspace/testdata/legacycrd/workspaces.llmsafespaces.dev.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(legacy), `default: "amd64"`) {
		t.Errorf("the lifecycle lane's legacy CRD no longer defaults amd64 — wire hack/kind-pin-workspace-arch.sh into scripts/workspace-lifecycle-skew-e2e.sh")
	}
}
