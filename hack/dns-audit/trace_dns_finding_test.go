// Copyright (C) 2027 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package dnsaudit_test

// Hermetic tests for trace-dns-finding.sh (tsk-olive-teapot-generates):
// stub `aws` and `psql` on PATH, run the script, and check the query it
// sends (window, group, name regex) and the workspace attribution it
// prints. No network, no AWS, no database.

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const insightsResult = `{"status":"Complete","results":[
 [{"field":"@timestamp","value":"2027-01-02 20:41:07.123"},{"field":"kind","value":"query"},{"field":"workspace_id","value":"6f1c2b7e-0d4a-4a52-9b8e-3f0c1d2e4a5b"},{"field":"owner_user","value":"u-123"},{"field":"pod","value":"6f1c2b7e-0d4a-4a52-9b8e-3f0c1d2e4a5b-8c1d2"},{"field":"pod_ip","value":"10.42.7.19"},{"field":"node","value":"ip-10-42-7-5"},{"field":"qname","value":"manhwahub.to."},{"field":"qtypes.0","value":"A"}],
 [{"field":"@timestamp","value":"2027-01-02 20:41:07.125"},{"field":"kind","value":"answer"},{"field":"workspace_id","value":"6f1c2b7e-0d4a-4a52-9b8e-3f0c1d2e4a5b"},{"field":"owner_user","value":"u-123"},{"field":"pod","value":"6f1c2b7e-0d4a-4a52-9b8e-3f0c1d2e4a5b-8c1d2"},{"field":"qname","value":"manhwahub.to."},{"field":"rcode","value":"0"},{"field":"answers.0","value":"104.21.1.1"}],
 [{"field":"@timestamp","value":"2027-01-02 20:42:00.000"},{"field":"kind","value":"query"},{"field":"workspace_id","value":"0b9a8c7d-1111-2222-3333-444455556666"},{"field":"pod","value":"0b9a8c7d-1111-2222-3333-444455556666-aa"},{"field":"qname","value":"www.manhwahub.to."},{"field":"qtypes.0","value":"AAAA"}]
]}`

func scriptPath(t *testing.T) string {
	t.Helper()
	_, thisFile, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(thisFile), "trace-dns-finding.sh")
}

// stubEnv writes stub aws/psql binaries into a temp dir and returns the
// env plus the paths where the stubs log their invocations.
func stubEnv(t *testing.T, result string) ([]string, string, string) {
	t.Helper()
	for _, bin := range []string{"bash", "jq", "date"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not on PATH", bin)
		}
	}
	dir := t.TempDir()
	awsLog := filepath.Join(dir, "aws.log")
	psqlLog := filepath.Join(dir, "psql.log")
	resultFile := filepath.Join(dir, "result.json")
	must(t, os.WriteFile(resultFile, []byte(result), 0o600))
	must(t, os.WriteFile(filepath.Join(dir, "aws"), []byte(`#!/usr/bin/env bash
printf '%s\n' "$@" >> "`+awsLog+`"
echo '---' >> "`+awsLog+`"
case "$2" in
  start-query) echo '{"queryId":"q-1"}' ;;
  get-query-results) cat "`+resultFile+`" ;;
esac
`), 0o755))
	must(t, os.WriteFile(filepath.Join(dir, "psql"), []byte(`#!/usr/bin/env bash
printf '%s\n' "$@" >> "`+psqlLog+`"
cat >> "`+psqlLog+`"
echo "session	ses_abc	-	2027-01-02 20:30:00+00	2027-01-02 20:41:30+00	live	fix the build"
`), 0o755))
	env := append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "DNS_AUDIT_POLL_SECS=0", "DATABASE_URL=postgres://stub")
	return env, awsLog, psqlLog
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func run(t *testing.T, env []string, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command("bash", append([]string{scriptPath(t)}, args...)...)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("run: %v", err)
	}
	return string(out), code
}

func TestTrace_QueryWindowGroupAndName(t *testing.T) {
	env, awsLog, _ := stubEnv(t, insightsResult)
	out, code := run(t, env, "--name", "Manhwahub.to.", "--time", "2027-01-02T20:41:07Z", "--before", "15m", "--after", "2m")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	b, err := os.ReadFile(awsLog)
	must(t, err)
	log := string(b)
	// 2027-01-02T20:41:07Z = 1798922467; window = [-15m, +2m].
	for _, want := range []string{
		"start-query",
		"--log-group-name\n/llmsafespaces/prod/workspace-dns\n",
		"--start-time\n1798921567\n",
		"--end-time\n1798922587\n",
		`filter qname like /(?i)(^|\.)manhwahub\.to\.?$/`,
		"get-query-results",
		"--query-id\nq-1\n",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("aws invocation missing %q\n--- log ---\n%s", want, log)
		}
	}
}

func TestTrace_AttributesEachWorkspace(t *testing.T) {
	env, _, _ := stubEnv(t, insightsResult)
	out, code := run(t, env, "--name", "manhwahub.to", "--time", "2027-01-02T20:41:07Z")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	for _, want := range []string{
		"6f1c2b7e-0d4a-4a52-9b8e-3f0c1d2e4a5b\tu-123\t2027-01-02 20:41:07.123\t2027-01-02 20:41:07.125\t1",
		"0b9a8c7d-1111-2222-3333-444455556666\t-\t2027-01-02 20:42:00.000\t2027-01-02 20:42:00.000\t1",
		"query\t6f1c2b7e-0d4a-4a52-9b8e-3f0c1d2e4a5b\t6f1c2b7e-0d4a-4a52-9b8e-3f0c1d2e4a5b-8c1d2\t10.42.7.19",
		"answer\t6f1c2b7e-0d4a-4a52-9b8e-3f0c1d2e4a5b",
		"104.21.1.1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q\n--- output ---\n%s", want, out)
		}
	}
}

func TestTrace_SessionsQueriesEachWorkspaceInWindow(t *testing.T) {
	env, _, psqlLog := stubEnv(t, insightsResult)
	out, code := run(t, env, "--name", "manhwahub.to", "--time", "2027-01-02T20:41:07Z", "--sessions")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	b, err := os.ReadFile(psqlLog)
	must(t, err)
	log := string(b)
	for _, want := range []string{
		"ws=6f1c2b7e-0d4a-4a52-9b8e-3f0c1d2e4a5b",
		"ws=0b9a8c7d-1111-2222-3333-444455556666",
		"t0=2027-01-02T20:26:07Z",
		"t1=2027-01-02T20:43:07Z",
		"FROM session_index s",
		"FROM session_tombstones t",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("psql invocation missing %q\n--- log ---\n%s", want, log)
		}
	}
	if !strings.Contains(out, "ses_abc") {
		t.Errorf("candidate session not printed:\n%s", out)
	}
}

func TestTrace_NoRecordExitsOne(t *testing.T) {
	env, _, _ := stubEnv(t, `{"status":"Complete","results":[]}`)
	out, code := run(t, env, "--name", "manhwahub.to", "--time", "2027-01-02T20:41:07Z")
	if code != 1 || !strings.Contains(out, "no workspace DNS record") {
		t.Fatalf("want exit 1 + no-record message, got %d:\n%s", code, out)
	}
}

func TestTrace_RejectsNonDNSName(t *testing.T) {
	env, awsLog, _ := stubEnv(t, insightsResult)
	out, code := run(t, env, "--name", `x/ | filter 1=1`, "--time", "2027-01-02T20:41:07Z")
	if code != 2 {
		t.Fatalf("want exit 2 for an injected name, got %d:\n%s", code, out)
	}
	if _, err := os.Stat(awsLog); err == nil {
		t.Fatal("aws must not be called for a rejected name")
	}
}

// Composite durations widen the window exactly; a malformed one is a
// usage error (exit 2), never the no-record signal (exit 1).
func TestTrace_Durations(t *testing.T) {
	env, awsLog, _ := stubEnv(t, insightsResult)
	out, code := run(t, env, "--name", "manhwahub.to", "--time", "2027-01-02T20:41:07Z", "--before", "1h30m", "--after", "90")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	b, err := os.ReadFile(awsLog)
	must(t, err)
	// 1798922467 - 5400 and + 90.
	for _, want := range []string{"--start-time\n1798917067\n", "--end-time\n1798922557\n"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("aws invocation missing %q\n%s", want, b)
		}
	}

	for _, bad := range []string{"1h30", "15x", "m", "", "-5m", "1.5h"} {
		env, awsLog, _ := stubEnv(t, insightsResult)
		out, code := run(t, env, "--name", "manhwahub.to", "--time", "2027-01-02T20:41:07Z", "--before", bad)
		if code != 2 || !strings.Contains(out, "bad --before duration") {
			t.Errorf("--before %q: want exit 2 + usage message, got %d:\n%s", bad, code, out)
		}
		if _, err := os.Stat(awsLog); err == nil {
			t.Errorf("--before %q: aws must not be called", bad)
		}
	}
}
