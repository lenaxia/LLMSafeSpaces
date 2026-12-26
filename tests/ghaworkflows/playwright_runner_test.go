// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package ghaworkflows

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// playwrightRunner is the runner every job that installs Playwright's
// chromium must pin: @playwright/test 1.60.0 cannot install chromium on
// the 26.04 ubuntu-latest image ("Playwright does not support chromium
// on ubuntu26.04-x64"). The origin-plugin-pin job's #2480 D4 step was
// added on ubuntu-latest and reddened CI on main and every PR.
const playwrightRunner = "ubuntu-24.04"

type workflowJob struct {
	RunsOn any `yaml:"runs-on"`
	If     any `yaml:"if"`
	Steps  []struct {
		Run string `yaml:"run"`
	} `yaml:"steps"`
}

type workflowFile struct {
	Jobs map[string]workflowJob `yaml:"jobs"`
}

// playwrightJobs returns "<file>:<job>" → runs-on for every enabled job
// whose steps install Playwright browsers.
func playwrightJobs(t *testing.T, dir string) map[string]any {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]any{}
	for _, e := range entries {
		if e.IsDir() || (!strings.HasSuffix(e.Name(), ".yml") && !strings.HasSuffix(e.Name(), ".yaml")) {
			continue
		}
		blob, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		var wf workflowFile
		if err := yaml.Unmarshal(blob, &wf); err != nil {
			t.Fatalf("%s: %v", e.Name(), err)
		}
		for name, job := range wf.Jobs {
			if b, ok := job.If.(bool); ok && !b {
				continue
			}
			for _, s := range job.Steps {
				if strings.Contains(s.Run, "playwright install") {
					found[e.Name()+":"+name] = job.RunsOn
					break
				}
			}
		}
	}
	return found
}

func TestPlaywrightJobs_PinnedToSupportedRunner(t *testing.T) {
	jobs := playwrightJobs(t, filepath.Join(repoRoot(t), ".github", "workflows"))
	if len(jobs) == 0 {
		t.Fatal("no workflow job installs Playwright — the scan is broken or the pin is obsolete; update this test")
	}
	keys := make([]string, 0, len(jobs))
	for k := range jobs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if jobs[k] != playwrightRunner {
			t.Errorf("%s installs Playwright chromium but runs-on %v; pin it to %s until @playwright/test supports the ubuntu-latest image", k, jobs[k], playwrightRunner)
		}
	}
}

func TestPlaywrightJobs_ScanDetectsUnpinnedJob(t *testing.T) {
	dir := t.TempDir()
	wf := `jobs:
  pinned:
    runs-on: ubuntu-24.04
    steps:
      - run: npx playwright install --with-deps chromium
  unpinned:
    runs-on: ubuntu-latest
    steps:
      - run: |
          npm ci
          npx playwright install --with-deps chromium
  disabled:
    runs-on: ubuntu-latest
    if: false
    steps:
      - run: npx playwright install chromium
  unrelated:
    runs-on: ubuntu-latest
    steps:
      - run: go test ./...
`
	if err := os.WriteFile(filepath.Join(dir, "ci.yml"), []byte(wf), 0o644); err != nil {
		t.Fatal(err)
	}
	jobs := playwrightJobs(t, dir)
	if len(jobs) != 2 {
		t.Fatalf("want the two enabled Playwright jobs, got %v", jobs)
	}
	if jobs["ci.yml:pinned"] != playwrightRunner {
		t.Errorf("pinned job runs-on = %v", jobs["ci.yml:pinned"])
	}
	if jobs["ci.yml:unpinned"] != "ubuntu-latest" {
		t.Errorf("the unpinned job must be detected with its real runner, got %v", jobs["ci.yml:unpinned"])
	}
}
