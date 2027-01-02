// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package flakereport

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// CellMeta is the meta.json each leg job writes next to its stream.
type CellMeta struct {
	Leg     string `json:"leg"`
	Profile string `json:"profile"`
}

// LoadCells reads every <dir>/<cell>/{meta.json,results.jsonl} pair into
// one night's summary. A cell directory with a meta.json but no stream,
// an empty stream, or a stream with no test verdict (the binary died at
// startup, or -run matched nothing) is tallied as a failure of
// "(leg).<id>", so a dead leg is visible in the report.
func LoadCells(dir, runID, sha string) (RunSummary, error) {
	s := RunSummary{RunID: runID, SHA: sha, Tests: map[string]*TestSummary{}}
	metas, err := filepath.Glob(filepath.Join(dir, "*", "meta.json"))
	if err != nil {
		return s, err
	}
	sort.Strings(metas)
	for _, mp := range metas {
		b, err := os.ReadFile(mp)
		if err != nil {
			return s, err
		}
		var m CellMeta
		if err := json.Unmarshal(b, &m); err != nil {
			return s, fmt.Errorf("%s: %w", mp, err)
		}
		cell := Cell(m)
		f, err := os.Open(filepath.Join(filepath.Dir(mp), "results.jsonl"))
		if err != nil {
			s.AddCell(cell, deadLeg(cell, "the leg produced no test2json stream: "+err.Error()))
			continue
		}
		res, err := ParseStream(f)
		_ = f.Close()
		if err != nil {
			return s, fmt.Errorf("%s: %w", mp, err)
		}
		if len(res) == 0 {
			// tee creates the file before the binary runs, so a binary
			// that died before its first event leaves an EMPTY stream; a
			// stale -run regex matching nothing leaves one with no test.
			// Either way the cell tested nothing: a failure, not a zero.
			res = deadLeg(cell, "the leg's test2json stream carries no test verdict (binary died at startup, or -run matched no test)")
		}
		s.AddCell(cell, res)
	}
	return s, nil
}

// deadLeg is the tally of a cell that produced no test verdict.
func deadLeg(c Cell, why string) map[string]*TestResult {
	return map[string]*TestResult{
		"(leg)." + c.Leg: {Package: "(leg)", Test: c.Leg, Counts: Counts{Fail: 1}, FailTail: []string{why}},
	}
}

// LoadHistory reads every flake-summary.json under dir (one per earlier
// night), newest RunID first, and keeps at most max of them. Unreadable
// files are skipped (a missing night must not stop tonight's report).
func LoadHistory(dir string, maxNights int, excludeRunID string) []RunSummary {
	var out []RunSummary
	if dir == "" {
		return out
	}
	// Layout: <dir>/<run-id>/flake-summary.json (one gh run download -D
	// per night), or a single <dir>/flake-summary.json.
	paths, _ := filepath.Glob(filepath.Join(dir, "*", "flake-summary.json"))
	paths = append(paths, filepath.Join(dir, "flake-summary.json"))
	for _, p := range paths {
		b, err := os.ReadFile(p) //nolint:gosec // CI-local artifact paths
		if err != nil {
			continue
		}
		var s RunSummary
		if json.Unmarshal(b, &s) != nil || s.RunID == "" || s.RunID == excludeRunID {
			continue
		}
		out = append(out, s)
	}
	sort.SliceStable(out, func(i, j int) bool { return runIDLess(out[j].RunID, out[i].RunID) })
	if maxNights >= 0 && len(out) > maxNights {
		out = out[:maxNights]
	}
	return out
}

// runIDLess orders GitHub run ids numerically (they are monotonic).
func runIDLess(a, b string) bool {
	if len(a) != len(b) {
		return len(a) < len(b)
	}
	return a < b
}

// IssueTitle is the title the tracker files (and dedups on) for a test.
func IssueTitle(key string) string { return "Flaky test: " + key }

// IssueBody renders the body of a flaky-test issue (also used as the
// comment when an open issue already exists).
func IssueBody(rep Report, row Row, runURL string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<!-- flake-tracker:%s -->\n", row.Key)
	fmt.Fprintf(&b, "`%s` failed **%s** of its runs in the nightly flake lane (window: %d night(s), %s fails/runs). The threshold is %s.\n\n",
		row.Key, pct(row.Rate), row.Nights, tally(row.Window), pct(rep.Threshold))
	if runURL != "" {
		fmt.Fprintf(&b, "Run: %s (commit `%s`)\n\n", runURL, rep.SHA)
	}
	fmt.Fprintf(&b, "Tonight: %s fails/runs.", tally(row.Tonight))
	var fc []string
	for _, c := range sortedCells(row.ByCell) {
		if cc := row.ByCell[c]; cc.Fail > 0 {
			fc = append(fc, fmt.Sprintf("`%s` %s", c, tally(cc)))
		}
	}
	if len(fc) > 0 {
		fmt.Fprintf(&b, " Failing cells (leg/profile): %s.", strings.Join(fc, ", "))
	}
	b.WriteString("\n\n")
	if len(row.FailTail) > 0 {
		b.WriteString("Last failure output (tail):\n\n```\n")
		for _, l := range row.FailTail {
			b.WriteString(strings.ReplaceAll(l, "```", "'''"))
			b.WriteString("\n")
		}
		b.WriteString("```\n\n")
	}
	b.WriteString("Filed by the nightly flake lane (`.github/workflows/flake-nightly.yml`, `hack/flake-issues.sh`). Later nights comment here while the test stays above the threshold. Profiles (all GOMAXPROCS=1): `gomaxprocs1` alone; `cpuquota` adds a cgroup CPU quota on the test and its opencode child; `netlag` adds loopback latency (tc netem). See `hack/flake-leg.sh`.\n")
	return b.String()
}

// WriteOutputs writes the night's artifacts into dir:
//
//	flake-summary.json  tonight's tallies (next nights' history)
//	flake-report.json   the report rows
//	flake-report.md     the rendered report
//	flaky.tsv           one line per issue to file: title<TAB>body-file
//	issues/N.md         the issue bodies flaky.tsv points at
func WriteOutputs(dir string, tonight RunSummary, rep Report, runURL string) error {
	if err := os.MkdirAll(filepath.Join(dir, "issues"), 0o750); err != nil {
		return err
	}
	put := func(name string, v any) error {
		b, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dir, name), b, 0o644)
	}
	if err := put("flake-summary.json", tonight); err != nil {
		return err
	}
	if err := put("flake-report.json", rep); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "flake-report.md"), []byte(rep.Markdown(runURL)), 0o644); err != nil {
		return err
	}
	var tsv strings.Builder
	for i, row := range rep.Flaky() {
		bodyPath := filepath.Join("issues", fmt.Sprintf("%d.md", i+1))
		if err := os.WriteFile(filepath.Join(dir, bodyPath), []byte(IssueBody(rep, row, runURL)), 0o644); err != nil {
			return err
		}
		fmt.Fprintf(&tsv, "%s\t%s\n", IssueTitle(row.Key), bodyPath)
	}
	return os.WriteFile(filepath.Join(dir, "flaky.tsv"), []byte(tsv.String()), 0o644)
}
