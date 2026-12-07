// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package scripts_test

// soak_review_script_test.go — design 0073 lane 4's review-instrument pins
// (scripts/soak-review.sh review; story tsk-pristine-mosaic-puzzles).
//
// Review round r2's finding: review() did naive fleet-total delta
// subtraction — but Prometheus counters reset to zero on every api pod
// restart, and the flip release itself restarts both api pods between the
// pre-flip baseline and the window start, so day-one soak numbers rendered
// silently corrupted (negative deltas, garbage M1/M2/M3) with no signal —
// exactly the evidence the v1-retirement owner gate would read as real.
//
// These pins execute the REAL script over fixture snapshots:
//   - leg 1 (regression guard): both pods monotonic — no loud lines, the
//     plain arithmetic unchanged;
//   - leg 2 (the finding's shape): one pod's counters DECREASE mid-window
//     (its process restarted) — the reset is reported LOUD per pod+metric,
//     the pod's delta is clamped at the post-reset value (fleet deltas stay
//     the clamped floor, never negative), and the M2 hard-gate caveat fires
//     (resets touched wedge-class counters);
//   - leg 3 (day one of the flip): both pods replaced by the rollout — new
//     pods counted from their post-start values, loudly, M2 caveat fires;
//   - leg 4 (the SOAK_EVID_DIR knob): the override dir is BOTH the read and
//     the write surface — the review renders from fixtures planted under the
//     override dir and the default dir is never created under the run's CWD
//     (the first soak's recorded history stays untouched; the #2203 re-soak
//     runs its window on the override).
//
// Leg 2 redds on the pre-fix script: naive subtraction renders
// "M1  event|presence share: -52/-56 = 92.9%" (negative numerator and
// denominator) and prints no "!!" line anywhere; the clamped-exact strings
// below fail character-for-character against that output. Leg 4 redds on a
// script that drops or misnames the knob: the fixtures exist nowhere the
// default path can find, so the review fails outright.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The counter blocks follow scrape()'s output shape exactly: raw board_*
// exposition lines under a `## api pod <ip>` section header (stamped by
// pod()). The pre-window shape (both replicas), the monotonic-growth
// shape, the mid-window-restart shape (every carried counter decreased;
// the 0->0 wedge counters stay equal — not resets), and the rollout's
// fresh post-start shape.
const (
	countersA = `board_due_marks_total{trigger="event"} 100
board_due_marks_total{trigger="presence"} 50
board_due_marks_total{trigger="sweep_lapse"} 10
board_ladder_nudges_total 40
board_ladder_wedges_total 0
board_ladder_v3_wedges_total 0
board_ladder_v3_escalations_total{origin="stuck_turn"} 2
board_ladder_v3_escalations_total{origin="stale_presence"} 1
board_ladder_v3_defers_total{source="busy_belt"} 5
board_ladder_v3_defers_total{source="mid_turn"} 3
board_lease_renewals_total{source="heartbeat_response"} 20
board_turn_advances_total 30
`
	countersB = `board_due_marks_total{trigger="event"} 160
board_due_marks_total{trigger="presence"} 80
board_due_marks_total{trigger="sweep_lapse"} 15
board_ladder_nudges_total 55
board_ladder_wedges_total 0
board_ladder_v3_wedges_total 0
board_ladder_v3_escalations_total{origin="stuck_turn"} 5
board_ladder_v3_escalations_total{origin="stale_presence"} 1
board_ladder_v3_defers_total{source="busy_belt"} 7
board_ladder_v3_defers_total{source="mid_turn"} 4
board_lease_renewals_total{source="heartbeat_response"} 24
board_turn_advances_total 40
`
	countersRestarted = `board_due_marks_total{trigger="event"} 5
board_due_marks_total{trigger="presence"} 3
board_due_marks_total{trigger="sweep_lapse"} 1
board_ladder_nudges_total 2
board_ladder_wedges_total 0
board_ladder_v3_wedges_total 0
board_ladder_v3_escalations_total{origin="stuck_turn"} 0
board_ladder_v3_escalations_total{origin="stale_presence"} 0
board_ladder_v3_defers_total{source="busy_belt"} 0
board_ladder_v3_defers_total{source="mid_turn"} 0
board_lease_renewals_total{source="heartbeat_response"} 1
board_turn_advances_total 1
`
	countersFresh = `board_due_marks_total{trigger="event"} 12
board_due_marks_total{trigger="presence"} 6
board_due_marks_total{trigger="sweep_lapse"} 2
board_ladder_nudges_total 4
board_ladder_wedges_total 0
board_ladder_v3_wedges_total 0
board_ladder_v3_escalations_total{origin="stuck_turn"} 0
board_ladder_v3_escalations_total{origin="stale_presence"} 0
board_ladder_v3_defers_total{source="busy_belt"} 1
board_lease_renewals_total{source="heartbeat_response"} 2
board_turn_advances_total 3
`
)

func pod(ip, counters string) string {
	return "## api pod " + ip + "\n" + counters
}

// runReview plants the from/to fixture snapshots in a scratch tree (the
// script resolves its snapshot dir relative to the CWD) and executes the
// REAL script's review subcommand over them.
func runReview(t *testing.T, from, to string) string {
	t.Helper()
	wd := t.TempDir()
	snapDir := filepath.Join(wd, "reports", "evidence", "tsk-pristine-mosaic-puzzles", "snapshots")
	if err := os.MkdirAll(snapDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for label, body := range map[string]string{"from": from, "to": to} {
		if err := os.WriteFile(filepath.Join(snapDir, label+".txt"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return execReview(t, wd)
}

// execReview executes the REAL script's review subcommand with cwd as the
// child's working directory and env appended to the child's environment
// (any inherited SOAK_EVID_DIR dropped first so the leg's override is
// authoritative). Where the from/to fixtures are planted is the CALLER's
// concern — the EVID_DIR leg plants them under the override dir, so what
// the script reads and where it writes is exactly the thing under test.
func execReview(t *testing.T, cwd string, env ...string) string {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	script, err := filepath.Abs("soak-review.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bash, script, "review", "from", "to")
	cmd.Dir = cwd
	childEnv := make([]string, 0, len(os.Environ())+len(env))
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "SOAK_EVID_DIR=") {
			continue
		}
		childEnv = append(childEnv, kv)
	}
	cmd.Env = append(childEnv, env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("soak-review.sh review failed: %v\n%s", err, out)
	}
	return string(out)
}

func TestSoakReview_CleanMonotonicWindow_NoLoudLines(t *testing.T) {
	out := runReview(t,
		"# snapshot from @ 2026-12-06T00:00:00Z\n"+pod("10.0.0.1", countersA)+pod("10.0.0.2", countersA),
		"# snapshot to @ 2026-12-06T01:00:00Z\n"+pod("10.0.0.1", countersB)+pod("10.0.0.2", countersB))
	if strings.Contains(out, "!!") {
		t.Errorf("clean monotonic window must print no loud lines; got:\n%s", out)
	}
	// Plain arithmetic, unchanged: event +120, presence +60, sweep +10
	// across both pods; nudges +30; stuck +6; advances +20.
	for _, want := range []string{
		"due_marks deltas: event=120 presence=60 sweep_lapse=10",
		"M1  event|presence share: 180/190 = 94.7%",
		"M3  stuck_turn escalation rate: 6/30 nudges = 20.0%",
		"claim activity: 20 board-advancing turn-ends => 30.0% per advance",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("clean window: missing %q; got:\n%s", want, out)
		}
	}
}

func TestSoakReview_PerPodCounterDecrease_LoudClampedHardGateCaveat(t *testing.T) {
	out := runReview(t,
		"# snapshot from @ 2026-12-06T00:00:00Z\n"+pod("10.0.0.1", countersA)+pod("10.0.0.2", countersA),
		"# snapshot to @ 2026-12-06T01:00:00Z\n"+pod("10.0.0.1", countersB)+pod("10.0.0.2", countersRestarted))
	// The loud block: every decrease named per pod+metric with its
	// pre -> post values (leg 2: 10 decreases on 10.0.0.2; the two
	// 0->0 wedge counters are NOT resets).
	for _, want := range []string{
		"!! counter reset detected for pod 10.0.0.2: board_due_marks_total{trigger=\"event\"} 100 -> 5",
		"!! counter reset detected for pod 10.0.0.2: board_ladder_v3_escalations_total{origin=\"stuck_turn\"} 2 -> 0",
		"!! counter reset detected for pod 10.0.0.2: board_turn_advances_total 30 -> 1",
		"!! 10 counter reset(s), 0 vanished, 0 new pod(s)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("reset window: missing %q; got:\n%s", want, out)
		}
	}
	// The clamped arithmetic (never negative): pod 10.0.0.2 contributes its
	// post-reset values — event 60+5=65, presence 30+3=33, sweep 5+1=6;
	// nudges 15+2=17; stuck 3+0=3; advances 10+1=11.
	for _, want := range []string{
		"due_marks deltas: event=65 presence=33 sweep_lapse=6",
		"M1  event|presence share: 98/104 = 94.2%",
		"M3  stuck_turn escalation rate: 3/17 nudges = 17.6%",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("clamped deltas: missing %q (the pre-fix script renders the negative garbage instead); got:\n%s", want, out)
		}
	}
	// The hard-gate caveat: resets touched wedge-class counters (the v3
	// escalation family), so a zero wedge delta is not a clean verdict.
	if !strings.Contains(out, "COUNTER RESETS TOUCHED WEDGE-CLASS COUNTERS") {
		t.Errorf("reset window: the M2 hard-gate caveat must fire; got:\n%s", out)
	}
}

func TestSoakReview_RolloutReplacedPods_CountFromPostStartLoudly(t *testing.T) {
	out := runReview(t,
		"# snapshot from @ 2026-12-06T00:00:00Z\n"+pod("10.0.0.1", countersA)+pod("10.0.0.2", countersA),
		"# snapshot to @ 2026-12-06T01:00:00Z\n"+pod("10.0.1.1", countersFresh)+pod("10.0.1.2", countersFresh))
	for _, want := range []string{
		"!! pod 10.0.0.1 left the window",
		"!! pod 10.0.1.1 is new in this window",
		"!! 0 counter reset(s), 2 vanished, 2 new pod(s)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("rollout window: missing %q; got:\n%s", want, out)
		}
	}
	// New pods count from their post-start values: event 12+12=24,
	// presence 6+6=12, sweep 2+2=4; nudges 8; advances 3+3=6.
	for _, want := range []string{
		"due_marks deltas: event=24 presence=12 sweep_lapse=4",
		"M1  event|presence share: 36/40 = 90.0%",
		"claim activity: 6 board-advancing turn-ends",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("rollout window: missing %q; got:\n%s", want, out)
		}
	}
	// Day one's M2 carries the caveat too (new pods reset everything).
	if !strings.Contains(out, "COUNTER RESETS TOUCHED WEDGE-CLASS COUNTERS") {
		t.Errorf("rollout window: the M2 hard-gate caveat must fire for new pods; got:\n%s", out)
	}
}

// Leg 4 — the SOAK_EVID_DIR knob the re-soak runs on: the override dir is
// BOTH the read surface (the from/to fixtures exist only there — a script
// that drops or misnames the knob cannot find them and fails outright) and
// the write surface (mkdir lands in the override, never the default dir
// under the run's CWD — the first soak's recorded history is never touched,
// the PR's own claim, pinned).
func TestSoakReview_EvidDirOverride_LandsInOverriddenDir(t *testing.T) {
	wd := t.TempDir()
	evidDir := filepath.Join(t.TempDir(), "re-soak")
	snapDir := filepath.Join(evidDir, "snapshots")
	if err := os.MkdirAll(snapDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for label, body := range map[string]string{
		"from": "# snapshot from @ 2026-12-07T00:00:00Z\n" + pod("10.0.0.1", countersA) + pod("10.0.0.2", countersA),
		"to":   "# snapshot to @ 2026-12-07T01:00:00Z\n" + pod("10.0.0.1", countersB) + pod("10.0.0.2", countersRestarted),
	} {
		if err := os.WriteFile(filepath.Join(snapDir, label+".txt"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out := execReview(t, wd, "SOAK_EVID_DIR="+evidDir)
	// The READ side: the review renders the override dir's fixtures (the
	// reset-window shape — loud lines and the clamped arithmetic).
	for _, want := range []string{
		"!! counter reset detected for pod 10.0.0.2: board_due_marks_total{trigger=\"event\"} 100 -> 5",
		"!! 10 counter reset(s), 0 vanished, 0 new pod(s)",
		"due_marks deltas: event=65 presence=33 sweep_lapse=6",
		"M1  event|presence share: 98/104 = 94.2%",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("EVID_DIR override: missing %q (the review must render from the override dir's fixtures); got:\n%s", want, out)
		}
	}
	// The WRITE side: the default evidence dir is never created under the
	// run's CWD — the knob redirects mkdir just as it redirects the reads.
	if _, err := os.Stat(filepath.Join(wd, "reports")); !os.IsNotExist(err) {
		t.Errorf("EVID_DIR override: the default evidence dir must stay untouched under the run CWD (Stat err=%v); got:\n%s", err, out)
	}
}
