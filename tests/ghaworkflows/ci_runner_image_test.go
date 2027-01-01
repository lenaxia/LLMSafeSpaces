// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package ghaworkflows

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// The self-hosted runner image (.github/ci-runner-image/Dockerfile) fails its
// build if a required tool is missing, and ci-runner-canary.yml re-checks the
// same list on a live runner. The two lists must stay identical, or the
// canary stops proving what the image promises (docs/ci/self-hosted-runners.md).

// toolLoopRe matches the `for t in <tools>; do` loop in both files; line
// continuations are folded before matching.
var toolLoopRe = regexp.MustCompile(`for t in ([^;]+); do`)

func requiredTools(t *testing.T, rel string) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(repoRoot(t), rel))
	if err != nil {
		t.Fatal(err)
	}
	folded := regexp.MustCompile(`\\\n\s*`).ReplaceAllString(string(raw), " ")
	m := toolLoopRe.FindAllStringSubmatch(folded, -1)
	if len(m) != 1 {
		t.Fatalf("%s: want exactly one `for t in ...; do` toolset loop, found %d", rel, len(m))
	}
	tools := strings.Fields(m[0][1])
	if len(tools) == 0 {
		t.Fatalf("%s: toolset loop lists no tools", rel)
	}
	sort.Strings(tools)
	return tools
}

func TestCIRunnerImage_ToolsetMatchesCanary(t *testing.T) {
	image := requiredTools(t, ".github/ci-runner-image/Dockerfile")
	canary := requiredTools(t, ".github/workflows/ci-runner-canary.yml")
	if strings.Join(image, " ") != strings.Join(canary, " ") {
		t.Errorf("toolset drift between the runner image and the canary:\n  Dockerfile: %v\n  canary:     %v", image, canary)
	}
	for _, must := range []string{"kubectl", "make", "gcc", "psql", "node", "docker-compose"} {
		i := sort.SearchStrings(image, must)
		if i >= len(image) || image[i] != must {
			t.Errorf("required tool %q missing from the runner image toolset (it caused the 2027-01-01 self-hosted failures)", must)
		}
	}
}

func TestCIRunnerImage_PinnedAndAmd64(t *testing.T) {
	root := repoRoot(t)
	df, err := os.ReadFile(filepath.Join(root, ".github/ci-runner-image/Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^FROM ghcr\.io/actions/actions-runner:[0-9.]+@sha256:[0-9a-f]{64}$`).Match(df) {
		t.Error("Dockerfile: base must be ghcr.io/actions/actions-runner:<version>@sha256:<digest>")
	}
	users := regexp.MustCompile(`(?m)^USER\s+(\S+)\s*$`).FindAllSubmatch(df, -1)
	if len(users) == 0 || string(users[len(users)-1][1]) != "runner" {
		t.Error("Dockerfile: the last USER directive must be the non-root runner user")
	}
	// Every downloaded artifact version has a sha256 next to it.
	for _, m := range regexp.MustCompile(`(?m)^ARG ([A-Z_]+)_VERSION=`).FindAllStringSubmatch(string(df), -1) {
		if !regexp.MustCompile(`(?m)^ARG ` + m[1] + `_SHA256=[0-9a-f]{64}$`).Match(df) {
			t.Errorf("Dockerfile: %s_VERSION has no %s_SHA256 pin", m[1], m[1])
		}
	}
	wf, err := os.ReadFile(filepath.Join(root, ".github/workflows/ci-runner-image.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^\s+platforms: linux/amd64$`).Match(wf) {
		t.Error("ci-runner-image.yml: must build linux/amd64 only (the ci-runners NodePool is amd64)")
	}
	runsOn := regexp.MustCompile(`(?m)^\s+runs-on:\s*(.+?)\s*$`).FindAllSubmatch(wf, -1)
	if len(runsOn) == 0 {
		t.Error("ci-runner-image.yml: no runs-on found")
	}
	for _, r := range runsOn {
		if string(r[1]) != "ubuntu-24.04" {
			t.Errorf("ci-runner-image.yml: runs-on %q — every job publishes, so every job stays GitHub-hosted (ubuntu-24.04)", r[1])
		}
	}
}
