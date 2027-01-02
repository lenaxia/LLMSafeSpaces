// Copyright (C) 2027 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package local_test

// Companion pins for the workspace gVisor spike kit (local/gvisor-spike/,
// tsk-slick-rosemary-picnics, design NNNN_2027-01-01_workspace-gvisor):
//
//   - bash syntax for the three scripts and a clean parse of probe.py,
//   - netpath.sh's probe leg records a never-Ready client as an R line
//     and keeps going (a pod runsc cannot start is a finding, not a red
//     job: the workflow's stated contract),
//   - workspace.sh's opt-out workspace carries BOTH the admin annotation
//     and the empty spec.runtimeClass (the webhook denies either alone),
//     and the gVisor workspaces carry neither,
//   - probe.py dispatches on the PROBE name, not the label (the round-1
//     bug: every probe whose label differed from its name was silently
//     skipped),
//   - the workflow stays on a hosted runner and fires on its own paths.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const gvisorSpikeDir = "gvisor-spike"

func TestGvisorSpike_SyntaxAndParse(t *testing.T) {
	bash := requireBash(t)
	for _, s := range []string{"netpath.sh", "workspace.sh", "probe.sh"} {
		out, err := exec.Command(bash, "-n", filepath.Join(gvisorSpikeDir, s)).CombinedOutput()
		if err != nil {
			t.Errorf("bash -n %s: %v: %s", s, err, out)
		}
	}
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available")
	}
	out, err := exec.Command(py, "-c", "import ast,sys; ast.parse(open(sys.argv[1]).read())",
		filepath.Join(gvisorSpikeDir, "probe.py")).CombinedOutput()
	if err != nil {
		t.Errorf("probe.py does not parse: %v: %s", err, out)
	}
}

// writeStub writes an executable kubectl stub into dir and returns dir.
func writeKubectlStub(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "kubectl")
	if err := os.WriteFile(p, []byte("#!/bin/bash\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestGvisorSpike_NetpathRecordsNotReadyAndContinues(t *testing.T) {
	bash := requireBash(t)
	// Every `wait` fails (no client pod ever goes Ready); jsonpath gets
	// answer a plausible IP; apply/delete succeed (apply drains stdin).
	stub := writeKubectlStub(t, `
for a in "$@"; do
  case "$a" in
    wait) exit 1 ;;
    apply) cat >/dev/null; exit 0 ;;
    jsonpath=*) echo 10.217.0.10; exit 0 ;;
  esac
done
exit 0
`)
	cmd := exec.Command(bash, filepath.Join(gvisorSpikeDir, "netpath.sh"), "probe", "leg")
	cmd.Env = append(os.Environ(), "PATH="+stub+":"+os.Getenv("PATH"), "ROUNDS=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("probe leg must not exit on a never-Ready client: %v: %s", err, out)
	}
	for _, rt := range []string{"runc", "gvisor"} {
		want := "R leg." + rt + ".ready fail:not-ready-3m"
		if !strings.Contains(string(out), want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

// createWsManifest runs workspace.sh's create_ws with main() stripped and
// kubectl stubbed; returns the manifest piped to `kubectl apply`.
func createWsManifest(t *testing.T, optout string) string {
	t.Helper()
	bash := requireBash(t)
	capture := filepath.Join(t.TempDir(), "applied.yaml")
	stub := writeKubectlStub(t, `
for a in "$@"; do
  case "$a" in
    apply) cat > `+shQuote(capture)+`; exit 0 ;;
    jsonpath=*) echo eA==; exit 0 ;;
  esac
done
exit 0
`)
	src, err := os.ReadFile(filepath.Join(gvisorSpikeDir, "workspace.sh"))
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Replace(string(src), "\nmain \"$@\"\n", "\n", 1)
	if body == string(src) {
		t.Fatal("workspace.sh no longer ends with the main \"$@\" entry point this pin strips")
	}
	script := body + "\ncreate_ws 9a0e5c1e-0002-4a00-8000-00000000a002 opencode " + optout + "\n"
	cmd := exec.Command(bash, "-c", script)
	cmd.Env = append(os.Environ(), "PATH="+stub+":"+os.Getenv("PATH"), "CLUSTER_NAME=t")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("create_ws: %v: %s", err, out)
	}
	m, err := os.ReadFile(capture)
	if err != nil {
		t.Fatalf("no manifest applied: %v", err)
	}
	return string(m)
}

func TestGvisorSpike_OptOutCarriesAnnotationAndEmptyRuntimeClass(t *testing.T) {
	const ann = "    llmsafespaces.dev/allow-runtime-class-override: \"true\"\n"
	const rc = "\n  runtimeClass: \"\"\n"
	opt := createWsManifest(t, "1")
	if !strings.Contains(opt, "  annotations:\n"+ann) {
		t.Errorf("opt-out manifest lacks the admin annotation under metadata:\n%s", opt)
	}
	if !strings.Contains(opt, rc) {
		t.Errorf("opt-out manifest lacks spec.runtimeClass \"\":\n%s", opt)
	}
	def := createWsManifest(t, "0")
	if strings.Contains(def, "allow-runtime-class-override") || strings.Contains(def, "runtimeClass:") {
		t.Errorf("a default (gVisor) workspace must carry neither the annotation nor spec.runtimeClass:\n%s", def)
	}
}

func TestGvisorSpike_ProbeDispatchesOnProbeName(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available")
	}
	probe := filepath.Join(gvisorSpikeDir, "probe.py")
	out, err := exec.Command(py, probe, "some_label", "spawn", "3").CombinedOutput()
	if err != nil {
		t.Fatalf("label != probe name must dispatch: %v: %s", err, out)
	}
	if !strings.Contains(string(out), "R some_label.p50_ms ") {
		t.Errorf("want an R line keyed by the label, got: %s", out)
	}
	if out, err := exec.Command(py, probe, "spawn", "no_such_probe").CombinedOutput(); err == nil {
		t.Errorf("an unknown probe name must fail, got success: %s", out)
	}
}

func TestGvisorSpike_BatteryLinesAreLabelled(t *testing.T) {
	src, err := os.ReadFile(filepath.Join(gvisorSpikeDir, "workspace.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), `sed -n "s/^R /R $(label "$1")./p"`) {
		t.Error("battery output must be re-keyed per workspace (R <label>.<key>) — the summary table depends on it")
	}
}

func TestGvisorSpike_WorkflowShape(t *testing.T) {
	src, err := os.ReadFile("../.github/workflows/workspace-gvisor-spike.yml")
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	if strings.Count(s, "    runs-on: ubuntu-24.04\n") != 2 {
		t.Error("both spike jobs must stay on the hosted ubuntu-24.04 runner (runsc in kind + Cilium BPF need a VM kernel)")
	}
	for _, want := range []string{"      - local/gvisor-spike/**\n", "bash local/lib/gvisor.sh install", "--set gvisor.enabled=true"} {
		if !strings.Contains(s, want) {
			t.Errorf("workflow lost %q", want)
		}
	}
}

// A refused apply (the webhook denying the admin opt-out is the case the
// leg exists to detect) or a failed DB seed must be recorded per
// workspace and must not abort the leg: launch_ws is the record-and-
// continue wrapper main() uses for all three workspaces.
func TestGvisorSpike_LaunchWsRecordsApplyFailureAndContinues(t *testing.T) {
	bash := requireBash(t)
	src, err := os.ReadFile(filepath.Join(gvisorSpikeDir, "workspace.sh"))
	if err != nil {
		t.Fatal(err)
	}
	m := string(src)[strings.Index(string(src), "\nmain() {"):]
	if strings.Count(m, "    launch_ws \"$") != 3 || strings.Contains(m, "    create_ws ") {
		t.Error("main() must launch all three workspaces through launch_ws (record-and-continue), never bare create_ws")
	}
	body := strings.Replace(string(src), "\nmain \"$@\"\n", "\n", 1)
	for _, tc := range []struct{ name, stub, want string }{
		{"apply denied", `
for a in "$@"; do
  case "$a" in
    apply) cat >/dev/null; echo 'admission webhook denied: spec.runtimeClass is admin-gated' >&2; exit 1 ;;
    jsonpath=*) echo eA==; exit 0 ;;
  esac
done
exit 0
`, "R rc-oc.apply fail:"},
		{"seed failed", `
for a in "$@"; do
  case "$a" in
    psql) exit 2 ;;
    apply) cat >/dev/null; exit 0 ;;
    jsonpath=*) echo eA==; exit 0 ;;
  esac
done
exit 0
`, "R rc-oc.apply fail:db_seed_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := writeKubectlStub(t, tc.stub)
			script := "set -Eeuo pipefail\n" + body +
				"\nlaunch_ws \"$RC_OC\" opencode 1\necho after-launch\n"
			cmd := exec.Command(bash, "-c", script)
			cmd.Env = append(os.Environ(), "PATH="+stub+":"+os.Getenv("PATH"), "CLUSTER_NAME=t")
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("launch_ws must not abort the leg: %v: %s", err, out)
			}
			if !strings.Contains(string(out), tc.want) {
				t.Errorf("want %q, got:\n%s", tc.want, out)
			}
			if !strings.Contains(string(out), "after-launch") {
				t.Errorf("the leg must continue past a failed launch:\n%s", out)
			}
		})
	}
}
