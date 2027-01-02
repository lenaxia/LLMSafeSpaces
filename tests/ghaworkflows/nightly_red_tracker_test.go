package ghaworkflows

// nightly_red_tracker_test.go — pins for the S4 "no more silent red"
// contract (coverage audit 01-matrix.md §2.4: e2e-nightly red ×40 over four
// months, us2-kind red ×15, and no issue ever filed). hack/nightly-red-tracker.sh
// is EXECUTED against a fake `gh` that records every call and serves
// canned state, so the open / update / close transitions are observed
// behavior, not grepped text. The workflow pins hold the wiring that
// makes the script fire: the job exists, it runs after the lane even
// when the lane failed (always()), it is fenced to scheduled/main runs,
// and it has the issues:write grant. Without that grant the gh calls
// would 403 and the tracker would be silently inert.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// fakeGh records every call (newlines escaped, one call per line) and
// serves REALISTIC gh JSON. When the script passes --jq, the fake pipes
// that JSON through the real jq binary with the script's own expression,
// as gh does. So the script's JSON→state mappings run for real: the
// open-tracker lookup, the red-comment streak count, and the failed-step
// listing.
//
//	FAKE_ISSUES_JSON    gh issue list --json number   (default [])
//	FAKE_COMMENTS_JSON  gh issue view --json comments (default {"comments":[]})
//	FAKE_JOBS_JSON      gh run view --json jobs       (default: one failed job/step)
//	FAKE_FAIL           space-separated "<verb> <sub>" calls that exit 1
const fakeGh = `#!/usr/bin/env bash
all="$*"; printf '%s\n' "${all//$'\n'/\\n}" >> "$FAKE_GH_LOG"
if [[ " ${FAKE_FAIL:-} " == *" $1-$2 "* ]]; then echo "gh: HTTP 403" >&2; exit 1; fi
jqexpr=""; prev=""
for a in "$@"; do [[ "$prev" == "--jq" ]] && jqexpr="$a"; prev="$a"; done
emit() { if [[ -n "$jqexpr" ]]; then jq -r "$jqexpr" <<<"$1"; else printf '%s' "$1"; fi; }
defcomments='{"comments":[]}'
defjobs='{"jobs":[{"name":"Full system E2E (kind cluster)","conclusion":"failure","steps":[{"name":"Set up job","conclusion":"success"},{"name":"Run e2e test suite","conclusion":"failure"}]}]}'
case "$1 $2" in
  "issue list") emit "${FAKE_ISSUES_JSON:-[]}" ;;
  "issue view") emit "${FAKE_COMMENTS_JSON:-$defcomments}" ;;
  "issue create") echo "https://github.com/o/r/issues/77" ;;
  "run view") emit "${FAKE_JOBS_JSON:-$defjobs}" ;;
esac
exit 0
`

type trackerRun struct {
	calls  []string
	stdout string
	rc     int
}

func runTracker(t *testing.T, result string, env map[string]string) trackerRun {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(fakeGh), 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "gh.log")
	cmd := exec.Command("bash", filepath.Join(repoRoot(t), "hack/nightly-red-tracker.sh"), result)
	cmd.Env = append(os.Environ(),
		"PATH="+dir+":"+os.Getenv("PATH"),
		"FAKE_GH_LOG="+logPath,
		"GITHUB_REPOSITORY=o/r",
		"GITHUB_RUN_ID=12345",
		"GITHUB_SHA=deadbeef",
		"TRACKER_LANE=E2E Nightly (kind)",
		"TRACKER_LABEL=e2e-nightly-red",
	)
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	out, err := cmd.CombinedOutput()
	rc := 0
	if ee, ok := err.(*exec.ExitError); ok {
		rc = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("run tracker: %v", err)
	}
	raw, _ := os.ReadFile(logPath)
	var calls []string
	for _, l := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(l, "issue ") || strings.HasPrefix(l, "label ") || strings.HasPrefix(l, "run ") {
			calls = append(calls, l)
		}
	}
	return trackerRun{calls: calls, stdout: string(out), rc: rc}
}

func (r trackerRun) has(prefix string) (string, bool) {
	for _, c := range r.calls {
		if strings.HasPrefix(c, prefix) {
			return c, true
		}
	}
	return "", false
}

// TestNightlyRedTracker_FirstRedOpensIssue: no open tracker + a red run
// → the label is ensured and ONE issue is opened, naming the run URL and
// the failed step. This is the transition that did not exist for the four-month red.
func TestNightlyRedTracker_FirstRedOpensIssue(t *testing.T) {
	r := runTracker(t, "failure", nil)
	if r.rc != 0 {
		t.Fatalf("rc=%d out=%s", r.rc, r.stdout)
	}
	create, ok := r.has("issue create")
	if !ok {
		t.Fatalf("a first red must OPEN a tracking issue; calls=%v", r.calls)
	}
	for _, want := range []string{
		"--label e2e-nightly-red",
		"E2E Nightly (kind) is red",
		"https://github.com/o/r/actions/runs/12345",
		"Run e2e test suite",
		"Consecutive red runs: **1**",
	} {
		if !strings.Contains(create, want) {
			t.Errorf("issue create must carry %q; got: %s", want, create)
		}
	}
	if _, ok := r.has("label create e2e-nightly-red"); !ok {
		t.Errorf("the label must be ensured before create (a missing label makes gh issue create fail): %v", r.calls)
	}
	if _, ok := r.has("issue comment"); ok {
		t.Errorf("a first red must not comment anywhere: %v", r.calls)
	}
}

// TestNightlyRedTracker_RepeatRedUpdatesSameIssue: an open tracker →
// comment on it with the streak count, never a duplicate issue.
func TestNightlyRedTracker_RepeatRedUpdatesSameIssue(t *testing.T) {
	r := runTracker(t, "failure", map[string]string{
		"FAKE_ISSUES_JSON":   `[{"number":41}]`,
		"FAKE_COMMENTS_JSON": redComments(3, 1),
	})
	if r.rc != 0 {
		t.Fatalf("rc=%d out=%s", r.rc, r.stdout)
	}
	if _, ok := r.has("issue create"); ok {
		t.Fatalf("a repeat red must NOT open a duplicate issue: %v", r.calls)
	}
	c, ok := r.has("issue comment 41")
	if !ok {
		t.Fatalf("a repeat red must comment on the open tracker #41: %v", r.calls)
	}
	// opening body (1) + 3 prior red comments + this run = 5.
	if !strings.Contains(c, "Consecutive red runs: **5**") || !strings.Contains(c, "actions/runs/12345") {
		t.Errorf("update comment must carry the streak (5) and run URL; got: %s", c)
	}
}

// TestNightlyRedTracker_GreenClosesTracker: first green → comment + close.
func TestNightlyRedTracker_GreenClosesTracker(t *testing.T) {
	r := runTracker(t, "success", map[string]string{"FAKE_ISSUES_JSON": `[{"number":41}]`})
	if r.rc != 0 {
		t.Fatalf("rc=%d out=%s", r.rc, r.stdout)
	}
	if c, ok := r.has("issue comment 41"); !ok || !strings.Contains(c, "green again") {
		t.Errorf("green must comment the recovering run on #41: %v", r.calls)
	}
	if _, ok := r.has("issue close 41"); !ok {
		t.Errorf("green must close the tracker: %v", r.calls)
	}
}

// ghResultCanceled is GitHub's literal needs.<job>.result value for a
// canceled run (British spelling). Built by concatenation because the
// repo's misspell auto-fixer would rewrite the literal.
const ghResultCanceled = "cance" + "lled"

// TestNightlyRedTracker_NoVerdictIsNoop: green with no tracker, and
// canceled/skipped runs, touch nothing (a superseded run is not a
// verdict; a green lane with no tracker needs no noise).
func TestNightlyRedTracker_NoVerdictIsNoop(t *testing.T) {
	for _, tc := range []struct {
		result string
		env    map[string]string
	}{
		{"success", nil},
		{ghResultCanceled, map[string]string{"FAKE_ISSUES_JSON": `[{"number":41}]`}},
		{"skipped", nil},
	} {
		r := runTracker(t, tc.result, tc.env)
		if r.rc != 0 {
			t.Fatalf("%s: rc=%d out=%s", tc.result, r.rc, r.stdout)
		}
		for _, c := range r.calls {
			if strings.HasPrefix(c, "issue create") || strings.HasPrefix(c, "issue comment") || strings.HasPrefix(c, "issue close") {
				t.Errorf("%s must not mutate issues; got %q", tc.result, c)
			}
		}
	}
}

// TestNightlyRedTracker_StepListingFailureStillFiles: the issue is the
// point. A failure to list steps (missing actions:read, API blip) must
// not stop the filing.
func TestNightlyRedTracker_StepListingFailureStillFiles(t *testing.T) {
	r := runTracker(t, "failure", map[string]string{"FAKE_FAIL": "run-view"})
	if r.rc != 0 {
		t.Fatalf("rc=%d out=%s", r.rc, r.stdout)
	}
	if c, ok := r.has("issue create"); !ok || !strings.Contains(c, "could not list failed steps") {
		t.Fatalf("the issue must still be filed with the fallback step line: %v", r.calls)
	}
}

// TestNightlyRedTrackerWiredIntoScheduledLanes holds the workflow
// wiring for both long-red lanes.
func TestNightlyRedTrackerWiredIntoScheduledLanes(t *testing.T) {
	for _, lane := range []struct{ file, job, label string }{
		{".github/workflows/e2e-nightly.yml", "e2e-kind", "e2e-nightly-red"},
		{".github/workflows/us2-kind-integration.yml", "us2-kind", "us2-kind-red"},
		{".github/workflows/pi-e2e.yml", "pi-e2e", "pi-e2e-red"},
	} {
		body := readFile(t, filepath.Join(repoRoot(t), lane.file))
		i := strings.Index(body, "\n  track-red:\n")
		if i < 0 {
			t.Errorf("%s: no track-red job — a red scheduled run would be silent again", lane.file)
			continue
		}
		job := body[i:]
		for _, want := range []string{
			"needs: [" + lane.job + "]",
			"always()",
			"github.event_name == 'schedule'",
			"issues: write",
			"actions: read",
			"TRACKER_LABEL: " + lane.label,
			`bash hack/nightly-red-tracker.sh "${{ needs.` + lane.job + `.result }}"`,
		} {
			if !strings.Contains(job, want) {
				t.Errorf("%s track-red job missing %q", lane.file, want)
			}
		}
		if strings.Contains(job, "contents: write") {
			t.Errorf("%s track-red needs no contents:write", lane.file)
		}
	}
}

// redComments builds a realistic gh issue-view comments document: reds
// tracker red reports, greens tracker green notes, plus noise a human
// left (no marker, or a marker-less ❌), which must not count.
func redComments(reds, greens int) string {
	marker := "<!-- nightly-red-tracker:e2e-nightly-red -->"
	var cs []string
	for i := 0; i < reds; i++ {
		cs = append(cs, `{"body":"`+marker+`\n❌ Still red: run `+strconv.Itoa(i)+`"}`)
	}
	for i := 0; i < greens; i++ {
		cs = append(cs, `{"body":"`+marker+`\n✅ green again"}`)
	}
	cs = append(cs, `{"body":"looking into this ❌"}`, `{"body":"<!-- nightly-red-tracker:us2-kind-red -->\n❌ other lane"}`)
	return `{"comments":[` + strings.Join(cs, ",") + `]}`
}

// TestNightlyRedTracker_RealJqOverRealisticState runs the script's own jq
// mappings over realistic gh JSON. Several open trackers resolve to the
// OLDEST and never produce a duplicate. The streak counts only this lane's
// marker+❌ comments: not greens, not human noise, not another lane's
// marker. The failed-step listing names only failed jobs and steps.
func TestNightlyRedTracker_RealJqOverRealisticState(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not available")
	}
	r := runTracker(t, "failure", map[string]string{
		"FAKE_ISSUES_JSON":   `[{"number":58},{"number":41},{"number":63}]`,
		"FAKE_COMMENTS_JSON": redComments(4, 2),
		"FAKE_JOBS_JSON": `{"jobs":[
			{"name":"Full system E2E (kind cluster)","conclusion":"failure","steps":[
				{"name":"Set up job","conclusion":"success"},
				{"name":"Run e2e test suite","conclusion":"failure"},
				{"name":"Run secret-delivery e2e rows","conclusion":"failure"},
				{"name":"Teardown","conclusion":"success"}]},
			{"name":"Nightly red tracker","conclusion":"success","steps":[]}]}`,
	})
	if r.rc != 0 {
		t.Fatalf("rc=%d out=%s", r.rc, r.stdout)
	}
	if _, ok := r.has("issue create"); ok {
		t.Fatalf("open trackers exist: must not open a duplicate: %v", r.calls)
	}
	c, ok := r.has("issue comment 41 ")
	if !ok {
		t.Fatalf("must update the OLDEST open tracker (#41): %v", r.calls)
	}
	// opening body (1) + 4 prior lane reds + this run = 6.
	if !strings.Contains(c, "Consecutive red runs: **6**") {
		t.Errorf("streak must count only this lane's marker+❌ comments (want 6): %s", c)
	}
	if !strings.Contains(c, "Run e2e test suite, Run secret-delivery e2e rows") || strings.Contains(c, "Teardown") || strings.Contains(c, "Nightly red tracker") {
		t.Errorf("failed-step listing must name exactly the failed job's failed steps: %s", c)
	}
}

// TestNightlyRedTracker_IssueViewFailureStillUpdates: a failed comments
// read (permissions, API blip) degrades the streak to prior=0. It must
// never skip the update.
func TestNightlyRedTracker_IssueViewFailureStillUpdates(t *testing.T) {
	r := runTracker(t, "failure", map[string]string{
		"FAKE_ISSUES_JSON": `[{"number":41}]`,
		"FAKE_FAIL":        "issue-view",
	})
	if r.rc != 0 {
		t.Fatalf("rc=%d out=%s", r.rc, r.stdout)
	}
	if c, ok := r.has("issue comment 41 "); !ok || !strings.Contains(c, "Consecutive red runs: **2**") {
		t.Fatalf("issue-view failure must still comment, with the degraded streak 2: %v", r.calls)
	}
}

// TestNightlyRedTracker_IssueListFailureIsLoud: if the tracker lookup
// itself fails, the job must FAIL (a red tracker job is visible on the
// run). A silent exit 0 that files nothing is the class this exists to end.
func TestNightlyRedTracker_IssueListFailureIsLoud(t *testing.T) {
	r := runTracker(t, "failure", map[string]string{"FAKE_FAIL": "issue-list"})
	if r.rc == 0 {
		t.Fatalf("an issue-list failure must fail the tracker job, not exit 0 silently: %s", r.stdout)
	}
}
