// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package local

// gh_fetch_behavior_test.go — observable-level pin for the e2e-nightly
// Class-A bootstrap fix (runs 50875779497/51114720536: GitHub's
// release-asset CDN 403'd the gh-CLI tarball fetch for longer than the
// old fixed ~15s retry window). TestRuntimeDockerfiles_ReleaseFetchesRetry
// pins the helper's SOURCE TEXT; this test extracts the gh_fetch shell
// function from runtimes/base/Dockerfile and EXECUTES it under /bin/sh
// (the RUN layer's shell — the Dockerfile sets no SHELL) against local
// servers, so a loop/arithmetic regression that keeps the strings
// intact still goes red:
//
//   - a permanently refusing upstream → rc 1, FATAL, exactly 8 attempts,
//     the backoff sequence 1 2 4 8 16 32 60 60 (capped at 60s);
//   - a refuse-twice-then-serve upstream → rc 0, the body written,
//     exactly 3 requests.
//
// `sleep` is shadowed by a recording shell function so the test runs in
// milliseconds while still observing the delays the helper asks for.

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
)

func extractGhFetch(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("../runtimes/base/Dockerfile")
	if err != nil {
		t.Fatalf("read runtimes/base/Dockerfile: %v", err)
	}
	m := regexp.MustCompile(`(?s)\n\s*(gh_fetch\(\) \{ \\\n.*?\n\s*\}; \\)\n`).FindStringSubmatch(string(raw))
	if m == nil {
		t.Fatalf("gh_fetch() helper not found in runtimes/base/Dockerfile — the Class-A backoff fix vanished")
	}
	// Join the Dockerfile line continuations exactly as the builder does
	// (backslash-newline removed; the helper is one `;`-joined statement
	// list, so the continued curl arguments stay on one logical line).
	return strings.ReplaceAll(m[1], "\\\n", " ")
}

func runGhFetch(t *testing.T, url, out string) (rc int, stderr string, sleeps []string) {
	t.Helper()
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not available")
	}
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl not available")
	}
	sleepLog := filepath.Join(t.TempDir(), "sleeps")
	script := "sleep() { echo \"$1\" >> '" + sleepLog + "'; }\n" +
		extractGhFetch(t) + "\n" +
		"gh_fetch '" + url + "' '" + out + "'\n"
	cmd := exec.Command(sh, "-c", script)
	var se strings.Builder
	cmd.Stderr = &se
	err = cmd.Run()
	rc = 0
	if ee, ok := err.(*exec.ExitError); ok {
		rc = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("run gh_fetch: %v", err)
	}
	if b, rerr := os.ReadFile(sleepLog); rerr == nil {
		sleeps = strings.Fields(string(b))
	}
	return rc, se.String(), sleeps
}

func TestGhFetch_ExhaustsAfterEightAttemptsWithCappedBackoff(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		http.Error(w, "rate limited", http.StatusForbidden)
	}))
	defer srv.Close()

	out := filepath.Join(t.TempDir(), "gh.tar.gz")
	rc, stderr, sleeps := runGhFetch(t, srv.URL+"/gh.tar.gz", out)
	if rc != 1 {
		t.Fatalf("a permanently refusing upstream must make gh_fetch return 1 (got rc=%d); stderr:\n%s", rc, stderr)
	}
	if !strings.Contains(stderr, "FATAL: gh download exhausted 8 attempts") {
		t.Fatalf("exhaustion must log the FATAL verdict; stderr:\n%s", stderr)
	}
	if got := hits.Load(); got != 8 {
		t.Fatalf("gh_fetch must make exactly 8 attempts (got %d requests)", got)
	}
	want := []string{"1", "2", "4", "8", "16", "32", "60", "60"}
	if strings.Join(sleeps, " ") != strings.Join(want, " ") {
		t.Fatalf("backoff sequence = %v, want %v (doubling, capped at 60s — ~3.5 min ceiling that outlasts the CDN 403 incidents)", sleeps, want)
	}
}

func TestGhFetch_RecoversWhenUpstreamHeals(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if hits.Add(1) <= 2 {
			http.Error(w, "cdn 403", http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte("TARBALL-BYTES"))
	}))
	defer srv.Close()

	out := filepath.Join(t.TempDir(), "gh.tar.gz")
	rc, stderr, sleeps := runGhFetch(t, srv.URL+"/gh.tar.gz", out)
	if rc != 0 {
		t.Fatalf("gh_fetch must succeed once the upstream heals (rc=%d); stderr:\n%s", rc, stderr)
	}
	if got := hits.Load(); got != 3 {
		t.Fatalf("gh_fetch must stop at the first success (got %d requests, want 3)", got)
	}
	if strings.Join(sleeps, " ") != "1 2" {
		t.Fatalf("two failures must back off 1s then 2s, got %v", sleeps)
	}
	body, err := os.ReadFile(out)
	if err != nil || string(body) != "TARBALL-BYTES" {
		t.Fatalf("the served body must be written to the output path (err=%v, body=%q)", err, body)
	}
}
