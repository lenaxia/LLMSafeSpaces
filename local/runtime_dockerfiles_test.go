package local

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestRuntimeDockerfiles_ReleaseFetchesRetry: every curl release-asset
// fetch in the runtime images must carry bounded retry semantics — the
// delivery pool died on a transient GitHub 500 serving mise (2026-09-16,
// run 35159837345); curl --fail alone is fatal on a single 5xx, and the
// same CI step builds BOTH images (opencode's tarball fetch is the same
// failure class one file over).
//
// 2026-12-25 amendment (e2e-nightly bootstrap red 12-21/12-22, runs
// 50875779497/51114720536): the gh-CLI fetch in runtimes/base/Dockerfile
// exhausted its FIXED --retry 5 --retry-delay 3 window (~15s) while
// GitHub's release-asset CDN kept answering 403 (four December nights);
// the fetch now walks a bounded exponential-backoff helper (gh_fetch:
// 8 attempts, ~3.5 min ceiling, still --fail + --retry-all-errors per
// attempt, checksums.txt still gating the install). A fetch complies
// either via the numeric --retry or by being a call to that helper.
func TestRuntimeDockerfiles_ReleaseFetchesRetry(t *testing.T) {
	totalHits := 0
	for _, f := range []string{"../runtimes/base/Dockerfile", "../runtimes/opencode/Dockerfile"} {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Skipf("dockerfile not present in this checkout: %v", err)
		}
		// The backoff-helper contract must be present whenever a fetch
		// leans on it: bounded attempt loop + per-attempt retry-all-errors
		// + a loud exhaustion FATAL (no silent zero-retry path).
		doc := string(raw)
		hasBackoffHelper := strings.Contains(doc, "gh_fetch() {") &&
			strings.Contains(doc, "for gh_attempt in 1 2 3 4 5 6 7 8") &&
			strings.Contains(doc, "--retry-all-errors") &&
			strings.Contains(doc, "FATAL: gh download exhausted 8 attempts")
		lines := strings.Split(doc, "\n")
		// Lines inside the gh_fetch body ride the loop's bounded retries;
		// the per-line numeric --retry rule applies OUTSIDE it.
		helperStart, helperEnd := -1, -1
		for i, ln := range lines {
			if strings.Contains(ln, "gh_fetch() {") {
				helperStart = i
			}
			if helperStart >= 0 && helperEnd < 0 && i > helperStart && strings.HasPrefix(strings.TrimSpace(ln), "};") {
				helperEnd = i
			}
		}
		// gh_fetch CALL sites are pinned fetches too: compliant iff the
		// bounded backoff helper is fully present (they carry no curl line
		// of their own — the retries live in the helper's loop).
		ghCallHits := 0
		for _, ln := range lines {
			if strings.Contains(ln, "gh_fetch ") && !strings.Contains(ln, "gh_fetch() {") {
				if !hasBackoffHelper {
					t.Fatalf("%s: a fetch calls gh_fetch but the bounded backoff contract is incomplete (loop over 8 attempts, --retry-all-errors per attempt, exhaustion FATAL)", f)
				}
				ghCallHits++
			}
		}
		hits := 0
		for i, ln := range lines {
			if !strings.Contains(ln, "curl --fail") {
				continue
			}
			if i > helperStart && i < helperEnd {
				continue // the helper's own single-attempt curl — bounded by the loop
			}
			window := ln
			if i+1 < len(lines) {
				window += "\n" + lines[i+1]
			}
			if !strings.Contains(window, "--retry ") && (!strings.Contains(ln, "gh_fetch") || !hasBackoffHelper) {
				t.Fatalf("%s:%d: fetch lacks bounded retry semantics (numeric --retry N, or a call to the gh_fetch backoff helper): %s", f, i+1, ln)
			}
			if !strings.Contains(window, "--retry-all-errors") {
				t.Fatalf("%s:%d: fetch lacks --retry-all-errors (5xx and the release-flip 404 window are not retried): %s", f, i+1, ln)
			}
			hits++
		}
		if hits == 0 && ghCallHits == 0 {
			t.Fatalf("%s: no curl --fail fetches found — pin is vacuous, update it", f)
		}
		if strings.Contains(doc, "gh_fetch") && !hasBackoffHelper && ghCallHits == 0 {
			t.Fatalf("%s: a fetch leans on gh_fetch but the bounded backoff contract is incomplete (loop over 8 attempts, --retry-all-errors per attempt, exhaustion FATAL)", f)
		}
		totalHits += hits + ghCallHits
	}
	// Floor: base carries 5 fetches, opencode 1 — a fetch added without
	// retries still trips above; silent shrinkage below six trips here.
	if totalHits < 6 {
		t.Fatalf("expected at least 6 pinned fetch sites across the runtime images, found %d", totalHits)
	}
}

// dockerInstructions splits a Dockerfile into logical instructions:
// backslash continuations joined, comment lines dropped.
func dockerInstructions(doc string) []string {
	var out []string
	var cur strings.Builder
	for _, ln := range strings.Split(doc, "\n") {
		s := strings.TrimSpace(ln)
		if strings.HasPrefix(s, "#") || (s == "" && cur.Len() == 0) {
			continue
		}
		if strings.HasSuffix(s, "\\") {
			cur.WriteString(strings.TrimSuffix(s, "\\") + " ")
			continue
		}
		cur.WriteString(s)
		out = append(out, cur.String())
		cur.Reset()
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

// TestRuntimeDockerfiles_GitHubTokenOnlyViaSecretMount: mise calls the
// GitHub API (release lookup + attestation verification) and the
// self-hosted runners' shared NAT egress exhausts the unauthenticated
// 60/h quota, so CI hands the build the workflow GITHUB_TOKEN. It may
// reach the build ONLY as the BuildKit secret `github_token`, mounted on
// the mise step itself — an ARG or ENV would bake it into the image
// config/history. The mount is required=false so local builds without the
// secret stay unauthenticated, as before. The CI side (every build passes
// the secret) is pinned by tests/ghaworkflows/mise_github_token_test.go.
func TestRuntimeDockerfiles_GitHubTokenOnlyViaSecretMount(t *testing.T) {
	const mount = "--mount=type=secret,id=github_token,env=GITHUB_TOKEN,required=false"
	tokenRe := regexp.MustCompile(`(?i)token`)
	files, err := filepath.Glob("../runtimes/*/Dockerfile*")
	if err != nil || len(files) == 0 {
		t.Fatalf("no runtime Dockerfiles found (%v)", err)
	}
	miseSteps := 0
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, ins := range dockerInstructions(string(raw)) {
			kw := strings.ToUpper(strings.SplitN(ins, " ", 2)[0])
			switch kw {
			case "ARG", "ENV", "LABEL":
				if tokenRe.MatchString(ins) {
					t.Errorf("%s: %s carries a token — it would persist in the image config/history; use the github_token secret mount: %s", f, kw, ins)
				}
			case "RUN":
				usesMise := strings.Contains(ins, "mise install")
				readsToken := strings.Contains(ins, "github_token") || strings.Contains(ins, "GITHUB_TOKEN")
				if usesMise {
					miseSteps++
					if !strings.Contains(ins, mount) {
						t.Errorf("%s: a `mise install` RUN lacks %s — mise's GitHub API calls go unauthenticated on shared-NAT runners: %.120s…", f, mount, ins)
					}
					// Attestation verification must stay on while authenticated.
					if regexp.MustCompile(`MISE_[A-Z_]*GITHUB_ATTESTATIONS=(0|false)`).MatchString(ins) {
						t.Errorf("%s: a `mise install` RUN disables GitHub attestation verification", f)
					}
				}
				if readsToken && !strings.Contains(ins, mount) {
					t.Errorf("%s: a RUN references the GitHub token without the github_token secret mount: %.120s…", f, ins)
				}
				// Shell tracing would print the token into the build log.
				if readsToken && regexp.MustCompile(`set -[a-z]*x`).MatchString(ins) {
					t.Errorf("%s: a RUN holding the GitHub token enables shell tracing (set -x) — the token would land in the build log", f)
				}
				if readsToken && regexp.MustCompile(`echo[^;&|]*(\$\{?(MISE_GITHUB_TOKEN|GITHUB_TOKEN)|/run/secrets/github_token)`).MatchString(ins) {
					t.Errorf("%s: a RUN echoes the GitHub token into the build log", f)
				}
			}
		}
	}
	if miseSteps == 0 {
		t.Fatal("no `mise install` RUN found in runtimes/*/Dockerfile* — pin is vacuous, update it")
	}
}
