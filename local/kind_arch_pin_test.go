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
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

const fakeKubectl = `#!/usr/bin/env bash
printf '%s\n' "$*" >> "$FAKE_LOG"
args=" $* "
if [[ "$args" == *" get nodes "* ]]; then printf '%s' "$FAKE_NODE_ARCH"; exit 0; fi
if [[ "$args" == *" patch crd "* ]]; then
  # apply the replace to the state file so the post-patch read sees it
  jq --arg v "$FAKE_NODE_ARCH" '.spec.versions |= map(if .name=="v1" then .schema.openAPIV3Schema.properties.spec.properties.architecture.default=$v else . end)' "$FAKE_CRD" > "$FAKE_CRD.new" && mv "$FAKE_CRD.new" "$FAKE_CRD"
  exit 0
fi
if [[ "$args" == *" get crd "* ]]; then cat "$FAKE_CRD"; exit 0; fi
exit 1
`

func runArchPin(t *testing.T, nodeArch string, crdJSON []byte) (rc int, out string, calls []string) {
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
	for _, want := range []string{"--context kind-x", `"op":"replace"`, `/schema/openAPIV3Schema/properties/spec/properties/architecture/default`, `"value":"amd64"`} {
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
	raw, err := os.ReadFile("bootstrap.sh")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `hack/kind-pin-workspace-arch.sh" "kind-${CLUSTER_NAME}"`) {
		t.Errorf("local/bootstrap.sh (make demo / dev kind) must run the arch pin after its helm install")
	}
}
