// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package flakereport turns repeated `go test -json` runs of the
// real-binary integration legs into per-test failure rates (coverage
// audit 01-matrix.md S10 / gap 9).
//
// Before this, the TestIntegration1722 flake (#2566) failed 4 of 183
// freeze-pin jobs and nothing tracked it. The first signal was a red
// merge gate on an unrelated PR and a misattributed regression hunt.
// The nightly flake lane (.github/workflows/flake-nightly.yml) runs
// every leg -count=N under GOMAXPROCS=1 and a CPU quota. This package
// decides, from those streams plus earlier nights' summaries:
//
//   - each test's pass/fail tally, per leg×profile and in total;
//   - the failure rate over a rolling window of nights;
//   - which tests cross the flake threshold (the workflow opens an
//     issue for each; hack/flake-issues.sh).
//
// The workflow gathers inputs and executes the decision; all of the
// counting lives here so it is unit-tested.
package flakereport

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"sort"
	"strings"
)

// Counts is one test's tally.
type Counts struct {
	Pass int `json:"pass"`
	Fail int `json:"fail"`
	Skip int `json:"skip"`
}

// Runs is the number of executions that produced a verdict (skips are
// not evidence either way).
func (c Counts) Runs() int { return c.Pass + c.Fail }

// Rate is the failure rate over verdict-bearing runs (0 when none).
func (c Counts) Rate() float64 {
	if c.Runs() == 0 {
		return 0
	}
	return float64(c.Fail) / float64(c.Runs())
}

func (c *Counts) add(o Counts) {
	c.Pass += o.Pass
	c.Fail += o.Fail
	c.Skip += o.Skip
}

// PackageKey is the Test name used for a package-level verdict (a build
// failure, or a binary that panicked/timed out outside any test).
const PackageKey = "(package)"

// TestResult is one test's tally within one stream, plus the tail of
// its output from the most recent failing execution.
type TestResult struct {
	Package string `json:"package"`
	Test    string `json:"test"`
	Counts
	FailTail []string `json:"fail_tail,omitempty"`
}

// Key is the stable identity of a test across streams and nights.
func (r TestResult) Key() string { return r.Package + "." + r.Test }

// maxTail bounds the failure excerpt kept per test.
const maxTail = 40

type event struct {
	Action  string `json:"Action"`
	Package string `json:"Package"`
	Test    string `json:"Test"`
	Output  string `json:"Output"`
}

// ParseStream reads one `go test -json` (test2json) stream and tallies
// every pass/fail/skip per test. With -count=N each test reports N
// verdicts. Non-JSON lines (go build noise) are ignored. A package
// whose binary fails with no failing test (build error, timeout panic
// between tests) is tallied under Test == PackageKey, so a dead leg
// is never a silent zero.
func ParseStream(r io.Reader) (map[string]*TestResult, error) {
	out := map[string]*TestResult{}
	// The output of the execution in flight, per test; reset on "run".
	cur := map[string][]string{}
	// Package-level: did any test fail in this package?
	testFailed := map[string]bool{}
	// Executions started but not yet given a verdict.
	running := map[string]bool{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 1<<20), 16<<20)
	get := func(pkg, test string) *TestResult {
		k := pkg + "." + test
		tr, ok := out[k]
		if !ok {
			tr = &TestResult{Package: pkg, Test: test}
			out[k] = tr
		}
		return tr
	}
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var ev event
		if err := json.Unmarshal(line, &ev); err != nil {
			continue
		}
		name := ev.Test
		if name == "" {
			name = PackageKey
		}
		k := ev.Package + "." + name
		switch ev.Action {
		case "run":
			cur[k] = nil
			if ev.Test != "" {
				running[k] = true
				get(ev.Package, name)
			}
		case "output":
			t := cur[k]
			t = append(t, strings.TrimRight(ev.Output, "\n"))
			if len(t) > 4*maxTail {
				t = t[len(t)-maxTail:]
			}
			cur[k] = t
		case "pass", "fail", "skip":
			if ev.Test == "" {
				// The package verdict counts only when no test
				// carried the failure (otherwise it double-counts).
				if ev.Action != "fail" || testFailed[ev.Package] {
					delete(cur, k)
					continue
				}
			}
			delete(running, k)
			tr := get(ev.Package, name)
			switch ev.Action {
			case "pass":
				tr.Pass++
			case "fail":
				tr.Fail++
				if ev.Test != "" {
					testFailed[ev.Package] = true
				}
				t := cur[k]
				if len(t) > maxTail {
					t = t[len(t)-maxTail:]
				}
				tr.FailTail = append([]string(nil), t...)
			case "skip":
				tr.Skip++
			}
			delete(cur, k)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("read test2json stream: %w", err)
	}
	// A test still in flight at end of stream never got a verdict: the
	// binary was killed (job timeout, OOM) or panicked. That is a failed
	// execution, not a missing one.
	for k := range running {
		tr := out[k]
		tr.Fail++
		t := cur[k]
		if len(t) > maxTail {
			t = t[len(t)-maxTail:]
		}
		tr.FailTail = append(append([]string(nil), t...), "flakereport: no verdict before end of stream (binary killed, timed out or panicked)")
	}
	return out, nil
}

// Cell identifies one leg×profile job of a night.
type Cell struct {
	Leg     string `json:"leg"`
	Profile string `json:"profile"`
}

func (c Cell) String() string { return c.Leg + "/" + c.Profile }

// TestSummary is one test's tally for one night, per cell.
type TestSummary struct {
	Package  string            `json:"package"`
	Test     string            `json:"test"`
	Total    Counts            `json:"total"`
	ByCell   map[string]Counts `json:"by_cell"`
	FailTail []string          `json:"fail_tail,omitempty"`
}

// RunSummary is one night's result: the artifact the next nights read
// back as history.
type RunSummary struct {
	RunID string                  `json:"run_id"`
	SHA   string                  `json:"sha"`
	Cells []Cell                  `json:"cells"`
	Tests map[string]*TestSummary `json:"tests"`
}

// AddCell folds one cell's parsed stream into the night's summary.
func (s *RunSummary) AddCell(c Cell, results map[string]*TestResult) {
	if s.Tests == nil {
		s.Tests = map[string]*TestSummary{}
	}
	s.Cells = append(s.Cells, c)
	for k, r := range results {
		ts, ok := s.Tests[k]
		if !ok {
			ts = &TestSummary{Package: r.Package, Test: r.Test, ByCell: map[string]Counts{}}
			s.Tests[k] = ts
		}
		ts.Total.add(r.Counts)
		bc := ts.ByCell[c.String()]
		bc.add(r.Counts)
		ts.ByCell[c.String()] = bc
		if r.Fail > 0 {
			ts.FailTail = r.FailTail
		}
	}
}

// Row is one test's line in the report.
type Row struct {
	Key      string            `json:"key"`
	Package  string            `json:"package"`
	Test     string            `json:"test"`
	Tonight  Counts            `json:"tonight"`
	Window   Counts            `json:"window"`
	Nights   int               `json:"nights"`
	Rate     float64           `json:"rate"`
	Flaky    bool              `json:"flaky"`
	Leaf     bool              `json:"leaf"`
	ByCell   map[string]Counts `json:"by_cell"`
	FailTail []string          `json:"fail_tail,omitempty"`
}

// Report is the night's published verdict.
type Report struct {
	RunID     string  `json:"run_id"`
	SHA       string  `json:"sha"`
	Threshold float64 `json:"threshold"`
	Nights    int     `json:"nights"`
	Cells     []Cell  `json:"cells"`
	Rows      []Row   `json:"rows"`
}

// Build computes the report for tonight over tonight + history (the
// caller bounds history to the window). A test is flaky when its
// window failure rate is strictly above threshold. Rows sort by rate
// (desc), then key, so the worst offender is first.
func Build(tonight RunSummary, history []RunSummary, threshold float64) Report {
	rep := Report{RunID: tonight.RunID, SHA: tonight.SHA, Threshold: threshold, Nights: 1 + len(history), Cells: tonight.Cells}
	rows := map[string]*Row{}
	row := func(k string, ts *TestSummary) *Row {
		r, ok := rows[k]
		if !ok {
			r = &Row{Key: k, Package: ts.Package, Test: ts.Test}
			rows[k] = r
		}
		return r
	}
	for k, ts := range tonight.Tests {
		r := row(k, ts)
		r.Tonight = ts.Total
		r.Window.add(ts.Total)
		r.Nights++
		r.ByCell = ts.ByCell
		r.FailTail = ts.FailTail
	}
	for _, h := range history {
		for k, ts := range h.Tests {
			r := row(k, ts)
			r.Window.add(ts.Total)
			r.Nights++
			if len(r.FailTail) == 0 && ts.Total.Fail > 0 {
				r.FailTail = ts.FailTail
			}
		}
	}
	keys := make([]string, 0, len(rows))
	for k := range rows {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		r := rows[k]
		r.Rate = r.Window.Rate()
		r.Flaky = r.Window.Fail > 0 && r.Rate > threshold
		r.Leaf = true
		for _, o := range keys {
			if strings.HasPrefix(o, k+"/") {
				r.Leaf = false
				break
			}
		}
		rep.Rows = append(rep.Rows, *r)
	}
	sort.SliceStable(rep.Rows, func(i, j int) bool {
		if rep.Rows[i].Rate != rep.Rows[j].Rate {
			return rep.Rows[i].Rate > rep.Rows[j].Rate
		}
		return rep.Rows[i].Key < rep.Rows[j].Key
	})
	return rep
}

// Flaky returns the rows an issue should be filed for: flaky leaf tests
// (a failing subtest implies its parent failed too; one issue, on the
// leaf, is enough). A package-level failure is a leaf.
func (r Report) Flaky() []Row {
	var out []Row
	for _, row := range r.Rows {
		if row.Flaky && row.Leaf {
			out = append(out, row)
		}
	}
	return out
}

func pct(f float64) string {
	if f == 0 {
		return "0%"
	}
	p := f * 100
	if p < 0.1 {
		return "<0.1%"
	}
	return fmt.Sprintf("%.1f%%", math.Round(p*10)/10)
}

func tally(c Counts) string { return fmt.Sprintf("%d/%d", c.Fail, c.Runs()) }

// Markdown renders the report for the step summary and the artifact.
// runURL may be empty.
func (r Report) Markdown(runURL string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## Flake report — real-binary legs\n\n")
	if runURL != "" {
		fmt.Fprintf(&b, "Run: %s · ", runURL)
	}
	fmt.Fprintf(&b, "commit `%s` · window: %d night(s) · threshold: failure rate > %s\n\n", r.SHA, r.Nights, pct(r.Threshold))
	cells := make([]string, 0, len(r.Cells))
	for _, c := range r.Cells {
		cells = append(cells, "`"+c.String()+"`")
	}
	fmt.Fprintf(&b, "Cells tonight (%d): %s\n\n", len(r.Cells), strings.Join(cells, ", "))
	flaky := 0
	failing := 0
	for _, row := range r.Rows {
		if row.Flaky {
			flaky++
		}
		if row.Window.Fail > 0 {
			failing++
		}
	}
	fmt.Fprintf(&b, "**%d test(s)** tallied; **%d** failed at least once in the window; **%d** above the threshold.\n\n", len(r.Rows), failing, flaky)
	if failing > 0 {
		fmt.Fprintf(&b, "### Tests with failures (fails/runs)\n\n")
		fmt.Fprintf(&b, "| Test | Tonight | Window | Rate | Over threshold | Failing cells tonight |\n|---|---|---|---|---|---|\n")
		for _, row := range r.Rows {
			if row.Window.Fail == 0 {
				continue
			}
			var fc []string
			for _, c := range sortedCells(row.ByCell) {
				if cc := row.ByCell[c]; cc.Fail > 0 {
					fc = append(fc, fmt.Sprintf("`%s` %s", c, tally(cc)))
				}
			}
			mark := ""
			if row.Flaky {
				mark = "**yes**"
			}
			fmt.Fprintf(&b, "| `%s` | %s | %s | %s | %s | %s |\n", row.Key, tally(row.Tonight), tally(row.Window), pct(row.Rate), mark, strings.Join(fc, ", "))
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "<details><summary>All tests (fails/runs over the window)</summary>\n\n| Test | Window | Rate | Skips tonight |\n|---|---|---|---|\n")
	for _, row := range r.Rows {
		fmt.Fprintf(&b, "| `%s` | %s | %s | %d |\n", row.Key, tally(row.Window), pct(row.Rate), row.Tonight.Skip)
	}
	b.WriteString("\n</details>\n")
	return b.String()
}

func sortedCells(m map[string]Counts) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
