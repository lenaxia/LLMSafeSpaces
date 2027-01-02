// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package ghaworkflows

// race_suite_main_test.go: the race suite (`Test (full suite, race
// detector)`, ci.yml's test-full) is the only Go suite a PR runs
// (docs/ci/workflow-costs.md), so main is where a race that slipped past
// a path filter surfaces. Pinned here: it runs on every push to main and
// nightly, a scheduled run never publishes, and a red run on main files
// a tracking issue (hack/nightly-red-tracker.sh) instead of only a badge.

import (
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const ciWorkflow = ".github/workflows/ci.yml"

func TestRaceSuite_TriggersIncludePushToMainAndSchedule(t *testing.T) {
	wf := loadSimWorkflow(t, ciWorkflow)

	push, ok := wf.on["push"]
	if !ok {
		t.Fatal("ci.yml has no push trigger; the race suite must run on every push to main")
	}
	var pushSpec map[string][]string
	if err := push.Decode(&pushSpec); err != nil {
		t.Fatalf("decode push: %v", err)
	}
	if strings.Join(pushSpec["branches"], ",") != "main" {
		t.Errorf("push.branches = %v, want [main]", pushSpec["branches"])
	}
	for _, k := range []string{"paths", "paths-ignore", "branches-ignore"} {
		if _, has := pushSpec[k]; has {
			t.Errorf("push.%s would let a push to main skip the race suite", k)
		}
	}

	sched, ok := wf.on["schedule"]
	if !ok {
		t.Fatal("ci.yml has no schedule trigger; the race suite must also run nightly")
	}
	var crons []struct {
		Cron string `yaml:"cron"`
	}
	if err := sched.Decode(&crons); err != nil || len(crons) == 0 || strings.Fields(crons[0].Cron)[2] != "*" {
		t.Fatalf("schedule must hold a daily cron, got %v (%v)", crons, err)
	}

	job, ok := wf.jobs["test-full"]
	if !ok || job.Name != "Test (full suite, race detector)" {
		t.Fatalf("ci.yml test-full missing or renamed (%q)", job.Name)
	}
	race := false
	for _, st := range job.Steps {
		race = race || (strings.Contains(st.Run, "go test") && strings.Contains(st.Run, "-race") && strings.Contains(st.Run, "./..."))
	}
	if !race {
		t.Fatal("test-full no longer runs `go test -race ./...`")
	}

	// Whatever the commit touches, both events run the race suite.
	for _, ev := range []string{"push", "schedule"} {
		for _, files := range [][]string{{"docs/only.md"}, {"pkg/board/engine.go"}, nil} {
			if r := simulate(t, wf, ev, files)["test-full"].result; r != "success" {
				t.Errorf("%s %q: test-full resolved to %q, want success", ev, files, r)
			}
		}
	}
}

// A scheduled run builds no image, merges no manifest, and runs no job
// that can write packages.
func TestRaceSuite_ScheduleNeverPublishes(t *testing.T) {
	wf := loadSimWorkflow(t, ciWorkflow)
	var raw struct {
		Jobs map[string]struct {
			Permissions map[string]string `yaml:"permissions"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal([]byte(readFile(t, filepath.Join(repoRoot(t), ciWorkflow))), &raw); err != nil {
		t.Fatal(err)
	}
	sim := simulate(t, wf, "schedule", nil)
	for id, j := range sim {
		if j.result != "success" {
			continue
		}
		if strings.HasPrefix(id, "build-") || strings.HasPrefix(id, "merge-") {
			t.Errorf("schedule: %s runs; a scheduled run must never build or publish images", id)
		}
		if raw.Jobs[id].Permissions["packages"] == "write" {
			t.Errorf("schedule: %s runs with packages: write", id)
		}
	}
	for _, id := range []string{"test-full", "test", "lint", "track-red", "required"} {
		if sim[id].result != "success" {
			t.Errorf("schedule: %s resolved to %q, want success", id, sim[id].result)
		}
	}
}

// The nightly run has its own concurrency group: in main's group a
// pending nightly run would replace a pending push run, which then never
// publishes its images.
func TestRaceSuite_ScheduleDoesNotShareMainsConcurrencyGroup(t *testing.T) {
	var raw struct {
		Concurrency struct {
			Group string `yaml:"group"`
		} `yaml:"concurrency"`
	}
	if err := yaml.Unmarshal([]byte(readFile(t, filepath.Join(repoRoot(t), ciWorkflow))), &raw); err != nil {
		t.Fatal(err)
	}
	group := func(event string) string {
		expr := strings.ReplaceAll(raw.Concurrency.Group, "${{ github.workflow }}", "CI")
		var b strings.Builder
		for {
			i := strings.Index(expr, "${{")
			if i < 0 {
				b.WriteString(expr)
				break
			}
			j := strings.Index(expr[i:], "}}") + i + 2
			v, err := evalExpr(expr[i:j], exprCtx{event: event})
			if err != nil {
				t.Fatalf("concurrency.group: %v", err)
			}
			b.WriteString(expr[:i])
			b.WriteString(v.(string))
			expr = expr[j:]
		}
		return b.String()
	}
	if push, sched := group("push"), group("schedule"); push == sched {
		t.Fatalf("push and schedule share concurrency group %q", push)
	}
	if got := group("push"); got != "CI-refs/heads/main" {
		t.Errorf("push group = %q, want CI-refs/heads/main (main's pending-run replacement)", got)
	}
}

// A red race suite on main (push or nightly) opens or updates the
// ci-race-red tracking issue; a green one closes it. So does a failed
// `changes` job, which would otherwise skip the race suite silently.
func TestRaceSuite_RedOnMainIsTracked(t *testing.T) {
	wf := loadSimWorkflow(t, ciWorkflow)
	job, ok := wf.jobs["track-red"]
	if !ok {
		t.Fatal("ci.yml has no track-red job; a red race suite on main would be silent")
	}
	needs := strings.Join(job.needList(t), ",")
	if needs != "changes,test-full" {
		t.Errorf("track-red needs [%s], want [changes,test-full]", needs)
	}
	if !strings.Contains(job.If, "always()") {
		t.Errorf("track-red if: %q must carry always(), or it is skipped exactly when test-full fails", job.If)
	}
	for _, ev := range []string{"push", "schedule"} {
		if r := simulate(t, wf, ev, nil)["track-red"].result; r != "success" {
			t.Errorf("%s: track-red resolved to %q, want success", ev, r)
		}
	}
	for _, ev := range []string{"pull_request", "merge_group", "workflow_dispatch"} {
		if r := simulate(t, wf, ev, nil)["track-red"].result; r != "skipped" {
			t.Errorf("%s: track-red resolved to %q; it reports main's verdict only", ev, r)
		}
	}

	var raw struct {
		Jobs map[string]struct {
			Permissions map[string]string `yaml:"permissions"`
			Steps       []struct {
				Run string            `yaml:"run"`
				Env map[string]string `yaml:"env"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal([]byte(readFile(t, filepath.Join(repoRoot(t), ciWorkflow))), &raw); err != nil {
		t.Fatal(err)
	}
	spec := raw.Jobs["track-red"]
	if spec.Permissions["issues"] != "write" {
		t.Error("track-red needs issues: write, or every gh call 403s and the tracker is silently inert")
	}
	if spec.Permissions["contents"] == "write" {
		t.Error("track-red needs no contents: write")
	}
	var arg string
	for _, st := range spec.Steps {
		const call = `bash hack/nightly-red-tracker.sh "`
		if i := strings.Index(st.Run, call); i >= 0 {
			arg = strings.TrimSuffix(strings.TrimSpace(st.Run[i+len(call):]), `"`)
			if st.Env["TRACKER_LABEL"] != "ci-race-red" || st.Env["TRACKER_LANE"] == "" {
				t.Errorf("track-red env %v: want TRACKER_LABEL ci-race-red and a TRACKER_LANE", st.Env)
			}
		}
	}
	if arg == "" {
		t.Fatal("track-red does not run hack/nightly-red-tracker.sh")
	}
	for _, c := range []struct{ changes, race, want string }{
		{"success", "success", "success"},
		{"success", "failure", "failure"},
		{"failure", "skipped", "failure"},
		{"success", ghCanceledResult, ghCanceledResult},
	} {
		ctx := exprCtx{event: "push", needs: map[string]simJob{
			"changes":   {result: c.changes},
			"test-full": {result: c.race},
		}}
		v, err := evalExpr(arg, ctx)
		if err != nil {
			t.Fatalf("tracker argument: %v", err)
		}
		if v != c.want {
			t.Errorf("changes=%s test-full=%s: tracker verdict %v, want %s", c.changes, c.race, v, c.want)
		}
	}
}
