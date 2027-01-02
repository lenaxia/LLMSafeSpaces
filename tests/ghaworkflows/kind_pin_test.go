// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package ghaworkflows

// kind_pin_test.go: workflows that download the kind binary take the
// version and sha256 from the runner image's pin
// (KIND_VERSION/KIND_SHA256 in .github/ci-runner-image/Dockerfile) and
// verify the checksum before running it. The two canaries (ci.yml
// sdk-canary, ci-runner-canary.yml) were the GuardDuty registry's
// new-binaries gap; the heavy kind legs still download kind v0.32.0
// without a checksum and are listed in kindUnverifiedDownloads until they
// move to the same pin. A new download must be verified.

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// kindUnverifiedDownloads: workflows still downloading kind without the
// runner-image pin. Shrink only.
var kindUnverifiedDownloads = map[string]bool{
	"e2e-attachments-single-container.yml": true,
	"e2e-nightly.yml":                      true,
	"pi-e2e.yml":                           true,
	"posture-gate.yml":                     true,
	"s5-overlay-validation.yml":            true,
	"shared-folder-spike.yml":              true,
	"us-70-delivery-pool.yml":              true,
	"us2-kind-integration.yml":             true,
	"workspace-lifecycle-integration.yml":  true,
	"workspace-egress-sandbox-e2e.yml":     true,
}

var (
	kindDownload = regexp.MustCompile(`kind-linux-amd64`)
	kindCheck    = regexp.MustCompile(`echo "\$\{KIND_SHA256\}  \.?/?kind" \| sha256sum --check`)
	// The first use of the downloaded binary: making it executable,
	// running it, or moving it onto PATH.
	kindUse = regexp.MustCompile(`chmod \+x \.?/?kind\b|\./kind\b[^-]|\bmv \.?/?kind\b|(^|[\s;&|])kind (create|load|delete|get|export|version)\b`)
)

func dockerfileKindPin(t *testing.T) (version, sha string) {
	t.Helper()
	df := readFile(t, filepath.Join(repoRoot(t), ".github/ci-runner-image/Dockerfile"))
	v := regexp.MustCompile(`(?m)^ARG KIND_VERSION=(v[0-9.]+)$`).FindStringSubmatch(df)
	s := regexp.MustCompile(`(?m)^ARG KIND_SHA256=([0-9a-f]{64})$`).FindStringSubmatch(df)
	if v == nil || s == nil {
		t.Fatal("runner image Dockerfile must pin ARG KIND_VERSION and ARG KIND_SHA256")
	}
	return v[1], s[1]
}

// checkKindPin reports why src's kind download is not the verified pin,
// or "" when it is.
func checkKindPin(src, version, sha string) string {
	switch {
	case !regexp.MustCompile(`(?m)^\s+KIND_VERSION: ` + regexp.QuoteMeta(version) + `\s*$`).MatchString(src):
		return "KIND_VERSION is not " + version + " (the runner image pin)"
	case !regexp.MustCompile(`(?m)^\s+KIND_SHA256: ` + sha + `\s*$`).MatchString(src):
		return "KIND_SHA256 is not the runner image's " + sha
	case !strings.Contains(src, `releases/download/${KIND_VERSION}/kind-linux-amd64`):
		return "the download URL does not use ${KIND_VERSION}"
	case !kindCheck.MatchString(src):
		return "the downloaded kind is not checked with sha256sum --check against ${KIND_SHA256}"
	case regexp.MustCompile(`kind\.sigs\.k8s\.io/dl/`).MatchString(src):
		return "a kind.sigs.k8s.io/dl/ download bypasses the pin"
	}
	// Every download is followed by its check before the binary is used.
	for _, dl := range kindDownload.FindAllStringIndex(src, -1) {
		rest := src[dl[1]:]
		chk := kindCheck.FindStringIndex(rest)
		use := kindUse.FindStringIndex(rest)
		if chk == nil || (use != nil && use[0] < chk[0]) {
			return "kind is made executable or run before sha256sum --check verifies it"
		}
	}
	return ""
}

func TestKindPin_DownloadsUseRunnerImagePin(t *testing.T) {
	version, sha := dockerfileKindPin(t)
	dir := filepath.Join(repoRoot(t), ".github/workflows")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var verified []string
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".yml") && !strings.HasSuffix(name, ".yaml") {
			continue
		}
		src := readFile(t, filepath.Join(dir, name))
		if !kindDownload.MatchString(src) {
			if kindUnverifiedDownloads[name] {
				t.Errorf("%s no longer downloads kind: drop it from kindUnverifiedDownloads", name)
			}
			continue
		}
		why := checkKindPin(src, version, sha)
		if kindUnverifiedDownloads[name] {
			if why == "" {
				t.Errorf("%s now uses the verified kind pin: drop it from kindUnverifiedDownloads", name)
			}
			continue
		}
		if why != "" {
			t.Errorf("%s downloads kind: %s", name, why)
			continue
		}
		verified = append(verified, name)
	}
	sort.Strings(verified)
	for _, want := range []string{"ci-runner-canary.yml", "ci.yml"} {
		if i := sort.SearchStrings(verified, want); i >= len(verified) || verified[i] != want {
			t.Errorf("%s must download kind with the verified runner-image pin", want)
		}
	}
}

// TestKindPin_CheckerRejectsUnverified: the checker fails the shapes the
// canaries had before, and a pin that drifts from the Dockerfile.
func TestKindPin_CheckerRejectsUnverified(t *testing.T) {
	const v, sha = "v0.33.0", "aee6151561422756b764a4ae28e7f44cda5af5a9eead3cc9985112b1de8d8e0d"
	good := `        env:
          KIND_VERSION: v0.33.0
          KIND_SHA256: aee6151561422756b764a4ae28e7f44cda5af5a9eead3cc9985112b1de8d8e0d
        run: |
          curl -fsSLo kind "https://github.com/kubernetes-sigs/kind/releases/download/${KIND_VERSION}/kind-linux-amd64"
          echo "${KIND_SHA256}  kind" | sha256sum --check
`
	if why := checkKindPin(good, v, sha); why != "" {
		t.Fatalf("good shape rejected: %s", why)
	}
	for name, src := range map[string]string{
		"old unverified": "          curl -sLo kind https://kind.sigs.k8s.io/dl/v0.32.0/kind-linux-amd64 && chmod +x kind\n",
		"no check":       strings.Replace(good, `echo "${KIND_SHA256}  kind" | sha256sum --check`, "", 1),
		"version drift":  strings.Replace(good, "KIND_VERSION: v0.33.0", "KIND_VERSION: v0.32.0", 1),
		"sha drift":      strings.Replace(good, "KIND_SHA256: aee6", "KIND_SHA256: 0000", 1),
		"literal URL":    strings.Replace(good, "${KIND_VERSION}/kind-linux-amd64", "v0.33.0/kind-linux-amd64", 1),
		"extra dl":       good + "          curl -sLo kind2 https://kind.sigs.k8s.io/dl/v0.32.0/kind-linux-amd64\n",
		"check after run": strings.Replace(good, `          echo "${KIND_SHA256}  kind" | sha256sum --check
`, `          chmod +x kind
          ./kind create cluster --name canary
          echo "${KIND_SHA256}  kind" | sha256sum --check
`, 1),
		"check after chmod": strings.Replace(good, `          echo "${KIND_SHA256}  kind" | sha256sum --check
`, `          chmod +x ./kind
          echo "${KIND_SHA256}  kind" | sha256sum --check
`, 1),
		"second download unchecked": good + `          curl -fsSLo kind "https://github.com/kubernetes-sigs/kind/releases/download/${KIND_VERSION}/kind-linux-amd64"
          chmod +x kind && ./kind version
`,
	} {
		if checkKindPin(src, v, sha) == "" {
			t.Errorf("%s: checker accepted an unverified kind download", name)
		}
	}
}
