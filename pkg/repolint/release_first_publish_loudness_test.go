// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package repolint_test

// The 2026-12-14 v0.44.47 release (run 49390556829) died LATE — after the
// images and the chart had already published — on two bare registry errors:
// the npm SDK publish PUT 404'd with
// `'@llmsafespaces/sdk@0.44.47' is not in this registry`, and the GitHub
// Release creation 422'd (Validation Failed) after the tag was deleted and
// re-pushed for a lint re-run. This file pins the npm leg of that contract;
// the release-creation leg lives in release_retag_idempotent_test.go.
//
// npm answers a publish PUT the token cannot exercise with E404 — NOT
// E401/E403 — and the message ("is not in this registry") reads like a
// missing package. Two distinct token defects produce that identical bare
// error:
//   1. the token cannot SEE/WRITE an EXISTING @llmsafespaces/sdk (mis-scope),
//   2. the package is ABSENT from the registry — the FIRST-PUBLISH path —
//      and the token lacks package-creation rights on the @llmsafespaces
//      scope (a scope-level grant on the granular token, or a pre-created
//      package, is required; npm exposes no introspection endpoint that
//      proves creation rights, so the PUT itself is the only true test).
// The contract: neither defect may surface as a bare 404. The publish step
// must classify (registry presence via `npm view`, the PUT's E404
// signature) and fail LOUDLY with the matching remediation text. Born-red
// against the pre-fix one-liner (`cd sdks/typescript && npm publish`),
// which exits with the stub's raw registry output and no remediation.
//
// Same discipline as release_npm_preflight_script_test.go: this EXECUTES
// the real publish step's run block from release.yml against a stubbed
// npm — the stub pins the exact `npm publish --access public` and
// `npm view @llmsafespaces/sdk version` invocation shapes, so a respelled
// registry probe or a dropped classification branch is caught here, not
// mid-release.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// publish404Out is the VERBATIM evidence signature from v0.44.47 run
// 49390556829 — the stub replays it so the classification branches must
// match the real registry's spelling, not a paraphrase.
const publish404Out = `npm notice
npm notice Initial fill of package.json — not published
npm error code E404
npm error 404 Not Found - PUT https://registry.npmjs.org/@llmsafespaces/sdk - '@llmsafespaces/sdk@0.44.47' is not in this registry
npm error 404 Not Found - PUT https://registry.npmjs.org/@llmsafespaces/sdk - '@llmsafespaces/sdk@0.44.47' is not in this registry
npm error A complete log of this run can be found in: /root/.npm/_logs/2026-12-14T00_00_00_000Z-debug-0.log`

func TestReleaseWorkflow_NpmPublishLoudRemediation(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not on PATH; skipping npm publish behavior check")
	}
	wf := parseReleaseWorkflow(t)
	job, ok := wf.Jobs["publish-typescript-sdk"]
	if !ok {
		t.Fatalf("release.yml has no publish-typescript-sdk job — renamed? extend the pin, do not skip it")
	}
	script := ""
	for _, s := range job.Steps {
		if strings.Contains(s.Name, "Publish to npm") {
			script = s.Run
		}
	}
	if script == "" {
		t.Fatalf("publish-typescript-sdk has no 'Publish to npm' step — the publish moved? extend the pin, do not skip it")
	}
	// Structural leg: the wrapper must classify with the same registry
	// probe the preflight uses (npm view of the package), or the
	// first-publish vs mis-scope split is guesswork.
	if !strings.Contains(script, "npm view @llmsafespaces/sdk") {
		t.Errorf("publish step does not probe registry presence with `npm view @llmsafespaces/sdk` — without the probe the E404 classification (first-publish vs token-cannot-see) cannot be made and the error stays bare (v0.44.47 run 49390556829)")
	}

	stubNpm := `#!/usr/bin/env bash
# Test stub: pins the invocation shape, plays the registry per $NPM_CASE.
set -u
case "$1" in
  publish)
    [ "$2 $3" = "--access public" ] || { echo "stub npm: unexpected publish argv: $*" >&2; exit 64; }
    case "${NPM_CASE:-}" in
      first-publish-404|invisible-404)
        printf '%s\n' "$PUBLISH404"
        exit 1 ;;
      ok)
        echo "+ @llmsafespaces/sdk@0.44.47"
        exit 0 ;;
      non-registry-fail)
        echo "npm error code ECONNREFUSED" >&2
        exit 1 ;;
      *) echo "stub npm: unknown NPM_CASE '$NPM_CASE'" >&2; exit 64 ;;
    esac ;;
  view)
    [ "$2" = "@llmsafespaces/sdk" ] && [ "$3" = "version" ] || { echo "stub npm: unexpected view argv: $*" >&2; exit 64; }
    case "${NPM_CASE:-}" in
      first-publish-404) echo "npm error code E404" >&2; exit 1 ;;
      invisible-404|ok|non-registry-fail) echo "0.40.1" ;;
      *) echo "stub npm: unknown NPM_CASE '$NPM_CASE'" >&2; exit 64 ;;
    esac ;;
  *) echo "stub npm: unexpected argv: $*" >&2; exit 64 ;;
esac
`

	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "sdks", "typescript"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "npm"), []byte(stubNpm), 0o755); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name       string
		caseEnv    string
		wantExit   int // 0 or any non-zero
		wantOut    []string
		notWantOut []string
	}{
		{
			// THE evidence case: simulated first-publish 404 → the error
			// must be LOUD, naming package-creation rights, BOTH fix paths
			// (scope-level granular grant, or pre-create), NPM_TOKEN, and
			// the re-run. Pre-fix this case exits 1 with the raw registry
			// output and none of the remediation markers.
			name:     "first-publish 404 fails loudly with package-creation remediation",
			caseEnv:  "first-publish-404",
			wantExit: -1,
			wantOut: []string{
				"::error::",
				"package-creation",
				"@llmsafespaces",
				"NPM_TOKEN",
				"pre-create",
				"is not in this registry", // the raw registry output must still surface
			},
		},
		{
			// The other producer of the identical bare 404: the package
			// EXISTS (0.40.1 on the registry) but the token cannot see or
			// write it. Same loudness contract, different fix text.
			name:     "existing-package invisible-token 404 fails loudly with mis-scope remediation",
			caseEnv:  "invisible-404",
			wantExit: -1,
			wantOut: []string{
				"::error::",
				"NPM_TOKEN",
				"Read-and-write",
				"is not in this registry",
			},
		},
		{
			name:       "clean publish stays silent-green",
			caseEnv:    "ok",
			wantExit:   0,
			wantOut:    []string{"npm publish OK"},
			notWantOut: []string{"::error::"},
		},
		{
			// Non-registry failures must also be loud (never a silent or
			// bare red) but must NOT claim the E404 classification.
			name:     "non-registry publish failure is loud without a false E404 diagnosis",
			caseEnv:  "non-registry-fail",
			wantExit: -1,
			wantOut: []string{
				"::error::",
				"npm publish failed",
			},
			notWantOut: []string{"package-creation"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command("bash", "-c", script)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(),
				"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
				"NPM_CASE="+tc.caseEnv,
				"PUBLISH404="+publish404Out,
			)
			out, err := cmd.CombinedOutput()
			got := string(out)
			exit := 0
			if ee, ok := err.(*exec.ExitError); ok {
				exit = ee.ExitCode()
			} else if err != nil {
				t.Fatalf("bash failed to run: %v", err)
			}
			if tc.wantExit == 0 && exit != 0 {
				t.Errorf("case %s: exit %d, want 0\noutput:\n%s", tc.caseEnv, exit, got)
			}
			if tc.wantExit != 0 && exit == 0 {
				t.Errorf("case %s: exit 0, want non-zero (the publish must fail LOUDLY, not succeed)\noutput:\n%s", tc.caseEnv, got)
			}
			for _, w := range tc.wantOut {
				if !strings.Contains(got, w) {
					t.Errorf("case %s: output missing %q — the remediation text is the contract (v0.44.47 bare-404 class)\noutput:\n%s", tc.caseEnv, w, got)
				}
			}
			for _, w := range tc.notWantOut {
				if strings.Contains(got, w) {
					t.Errorf("case %s: output must not contain %q\noutput:\n%s", tc.caseEnv, w, got)
				}
			}
		})
	}
}
