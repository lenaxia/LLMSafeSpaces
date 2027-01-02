// Copyright (C) 2027 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package dnsaudit_test

// Hermetic tests for e2e-verify.sh: stub kubectl (a workspace pod, a
// cilium agent whose export file echoes the probe) and aws (the
// CloudWatch record), then check pass/fail on the workspace id. The live
// run is the post-apply step in docs/operator/dns-audit.md#verify.

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const e2eWorkspace = "6f1c2b7e-0d4a-4a52-9b8e-3f0c1d2e4a5b"

func e2eScript(t *testing.T) string {
	t.Helper()
	_, thisFile, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(thisFile), "e2e-verify.sh")
}

// e2eEnv stubs kubectl and aws. exportWS is the workspace label the
// export line carries; cwWS the workspace_id in the CloudWatch record.
func e2eEnv(t *testing.T, exportWS, cwWS string) []string {
	t.Helper()
	for _, bin := range []string{"bash", "jq"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not on PATH", bin)
		}
	}
	dir := t.TempDir()
	pod := e2eWorkspace + "-8c1d2"
	must(t, os.WriteFile(filepath.Join(dir, "kubectl"), []byte(`#!/usr/bin/env bash
args="$*"
case "$args" in
  *"get pods -l app=llmsafespaces,component=workspace"*) printf '%s' "`+pod+`" ;;
  *"get pod `+pod+` -o json"*) echo '{"metadata":{"labels":{"llmsafespaces.dev/workspace":"`+e2eWorkspace+`"}},"spec":{"nodeName":"node-a"}}' ;;
  *"get pods -l k8s-app=cilium"*"spec.nodeName=node-a"*) printf 'cilium-abc' ;;
  *"exec `+pod+` -c workspace"*) : ;;
  *"exec cilium-abc -c cilium-agent"*)
    nonce="$(printf '%s' "$args" | grep -o 'dns-audit-e2e-[0-9]*-[0-9]*' | head -n1)"
    echo "{\"flow\":{\"source\":{\"labels\":[\"k8s:llmsafespaces.dev/workspace=`+exportWS+`\"]},\"l7\":{\"dns\":{\"query\":\"$nonce.example.com.\"}}}}" ;;
  *) echo "unexpected kubectl $args" >&2; exit 9 ;;
esac
`), 0o755))
	must(t, os.WriteFile(filepath.Join(dir, "aws"), []byte(`#!/usr/bin/env bash
name="$(printf '%s' "$*" | grep -o 'dns-audit-e2e-[0-9]*-[0-9]*\.example\.com\.' | head -n1)"
msg="{\"workspace_id\":\"`+cwWS+`\",\"pod\":\"`+pod+`\",\"qname\":\"$name\"}"
jq -n --arg m "$msg" '{events:[{message:$m}]}'
`), 0o755))
	return append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "DNS_AUDIT_POLL_SECS=0")
}

func runE2E(t *testing.T, env []string, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command("bash", append([]string{e2eScript(t)}, args...)...)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if ee, ok := err.(*exec.ExitError); ok {
		return string(out), ee.ExitCode()
	} else if err != nil {
		t.Fatalf("run: %v", err)
	}
	return string(out), 0
}

func TestE2EVerify_PassesWhenBothStagesCarryTheWorkspace(t *testing.T) {
	out, code := runE2E(t, e2eEnv(t, e2eWorkspace, e2eWorkspace), "--timeout", "5")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	for _, want := range []string{"hubble export has", "cloudwatch /llmsafespaces/prod/workspace-dns has", "workspace_id " + e2eWorkspace} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

func TestE2EVerify_FailsOnWrongWorkspaceInExport(t *testing.T) {
	out, code := runE2E(t, e2eEnv(t, "someone-else", e2eWorkspace), "--timeout", "5")
	if code != 1 || !strings.Contains(out, "does not carry workspace") {
		t.Fatalf("want exit 1 on an export line for another workspace, got %d:\n%s", code, out)
	}
}

func TestE2EVerify_FailsOnWrongWorkspaceInCloudWatch(t *testing.T) {
	out, code := runE2E(t, e2eEnv(t, e2eWorkspace, "someone-else"), "--timeout", "5")
	if code != 1 || !strings.Contains(out, "workspace_id=someone-else") {
		t.Fatalf("want exit 1 on a CloudWatch record for another workspace, got %d:\n%s", code, out)
	}
}
