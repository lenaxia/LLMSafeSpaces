// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package flakereport

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ev builds one test2json line.
func ev(action, pkg, test, output string) string {
	b, _ := json.Marshal(map[string]string{"Action": action, "Package": pkg, "Test": test, "Output": output})
	return string(b)
}

const pkgA = "github.com/x/agentd"

// A -count=5 stream: TestFlaky fails once, its subtest carries the
// failure, TestSolid passes five times, TestSkipped skips.
func count5Stream() string {
	var l []string
	for i := 0; i < 5; i++ {
		l = append(l, ev("run", pkgA, "TestSolid", ""), ev("pass", pkgA, "TestSolid", ""))
		l = append(l, ev("run", pkgA, "TestFlaky", ""), ev("run", pkgA, "TestFlaky/sub", ""))
		if i == 3 {
			l = append(l,
				ev("output", pkgA, "TestFlaky/sub", "    abort_test.go:421: expected: 2\n"),
				ev("output", pkgA, "TestFlaky/sub", "    actual  : 3\n"),
				ev("fail", pkgA, "TestFlaky/sub", ""), ev("fail", pkgA, "TestFlaky", ""))
		} else {
			l = append(l, ev("output", pkgA, "TestFlaky/sub", "noise\n"),
				ev("pass", pkgA, "TestFlaky/sub", ""), ev("pass", pkgA, "TestFlaky", ""))
		}
		l = append(l, ev("run", pkgA, "TestSkipped", ""), ev("skip", pkgA, "TestSkipped", ""))
	}
	l = append(l, "not json: go: downloading something", ev("fail", pkgA, "", ""))
	return strings.Join(l, "\n") + "\n"
}

func TestParseStream_CountsEveryRepetition(t *testing.T) {
	res, err := ParseStream(strings.NewReader(count5Stream()))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Counts{
		pkgA + ".TestSolid":     {Pass: 5},
		pkgA + ".TestFlaky":     {Pass: 4, Fail: 1},
		pkgA + ".TestFlaky/sub": {Pass: 4, Fail: 1},
		pkgA + ".TestSkipped":   {Skip: 5},
	}
	if len(res) != len(want) {
		t.Fatalf("got %d tests, want %d (package-level fail must not double-count a test failure): %v", len(res), len(want), keys(res))
	}
	for k, w := range want {
		if got := res[k]; got == nil || got.Counts != w {
			t.Errorf("%s: got %+v, want %+v", k, got, w)
		}
	}
	tail := res[pkgA+".TestFlaky/sub"].FailTail
	if len(tail) != 2 || !strings.Contains(tail[0], "abort_test.go:421") {
		t.Errorf("failure tail = %q, want the failing execution's output only", tail)
	}
}

// A binary that dies outside any test (timeout panic, build failure)
// must surface as a package-level failure, not as zero tests.
func TestParseStream_PackageFailureWithoutTestFailure(t *testing.T) {
	s := strings.Join([]string{
		ev("output", pkgA, "", "# build failed\n"),
		ev("fail", pkgA, "", ""),
	}, "\n")
	res, err := ParseStream(strings.NewReader(s))
	if err != nil {
		t.Fatal(err)
	}
	r := res[pkgA+"."+PackageKey]
	if r == nil || r.Fail != 1 {
		t.Fatalf("package-level failure not tallied: %+v", res)
	}
	// A test with no verdict at end of stream (job killed mid-run).
	res, _ = ParseStream(strings.NewReader(strings.Join([]string{
		ev("run", pkgA, "TestHang", ""), ev("pass", pkgA, "TestHang", ""),
		ev("run", pkgA, "TestHang", ""), ev("output", pkgA, "TestHang", "waiting\n"),
	}, "\n")))
	if r := res[pkgA+".TestHang"]; r == nil || r.Counts != (Counts{Pass: 1, Fail: 1}) || len(r.FailTail) != 2 {
		t.Fatalf("in-flight test at EOF must count as a failed execution: %+v", r)
	}
	// And a package pass is not a test.
	res, _ = ParseStream(strings.NewReader(ev("pass", pkgA, "", "")))
	if len(res) != 0 {
		t.Fatalf("package pass tallied as a test: %v", keys(res))
	}
}

func keys(m map[string]*TestResult) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func summary(runID string, cell Cell, stream string) RunSummary {
	res, err := ParseStream(strings.NewReader(stream))
	if err != nil {
		panic(err)
	}
	s := RunSummary{RunID: runID, SHA: "abc"}
	s.AddCell(cell, res)
	return s
}

func passes(test string, n int) string {
	var l []string
	for i := 0; i < n; i++ {
		l = append(l, ev("run", pkgA, test, ""), ev("pass", pkgA, test, ""))
	}
	return strings.Join(l, "\n")
}

func TestBuild_ThresholdIsStrictAndOverTheWindow(t *testing.T) {
	cell := Cell{Leg: "abort-1722", Profile: "gomaxprocs1"}
	// Tonight: 1 fail in 5. Alone that is 20% (> 1%).
	tonight := summary("100", cell, count5Stream())
	rep := Build(tonight, nil, 0.01)
	fl := rep.Flaky()
	if len(fl) != 1 || fl[0].Key != pkgA+".TestFlaky/sub" {
		t.Fatalf("flaky = %+v, want only the failing leaf TestFlaky/sub", fl)
	}
	if rep.Rows[0].Rate != 0.2 {
		t.Errorf("worst row first: got %s rate %v", rep.Rows[0].Key, rep.Rows[0].Rate)
	}
	// With 99 clean prior runs the window is 1/100 = exactly 1%: NOT above.
	var hist []RunSummary
	clean := summary("90", cell, passes("TestFlaky/sub", 95))
	hist = append(hist, clean)
	rep = Build(tonight, hist, 0.01)
	var sub Row
	for _, r := range rep.Rows {
		if r.Key == pkgA+".TestFlaky/sub" {
			sub = r
		}
	}
	if sub.Window != (Counts{Pass: 99, Fail: 1}) || sub.Flaky {
		t.Fatalf("1/100 must be exactly the threshold and not flaky: %+v", sub)
	}
	if sub.Nights != 2 || rep.Nights != 2 {
		t.Errorf("nights: row %d report %d, want 2", sub.Nights, rep.Nights)
	}
	// A failure only in history keeps the test flaky tonight.
	old := summary("80", cell, count5Stream())
	rep = Build(summary("101", cell, passes("TestFlaky/sub", 5)), []RunSummary{old}, 0.01)
	if fl := rep.Flaky(); len(fl) != 1 || fl[0].Tonight.Fail != 0 || len(fl[0].FailTail) == 0 {
		t.Fatalf("a window failure must stay flaky with the historical tail: %+v", fl)
	}
}

func TestMarkdownAndIssueBody(t *testing.T) {
	tonight := summary("100", Cell{Leg: "abort-1722", Profile: "cpuquota"}, count5Stream())
	rep := Build(tonight, nil, 0.01)
	md := rep.Markdown("https://example/run/100")
	for _, want := range []string{
		"threshold: failure rate > 1.0%",
		"| `" + pkgA + ".TestFlaky/sub` | 1/5 | 1/5 | 20.0% | **yes** | `abort-1722/cpuquota` 1/5 |",
		"| `" + pkgA + ".TestSolid` | 0/5 | 0% | 0 |",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown missing %q\n%s", want, md)
		}
	}
	body := IssueBody(rep, rep.Flaky()[0], "https://example/run/100")
	for _, want := range []string{"<!-- flake-tracker:" + pkgA + ".TestFlaky/sub -->", "20.0%", "abort_test.go:421", "`abort-1722/cpuquota` 1/5"} {
		if !strings.Contains(body, want) {
			t.Errorf("issue body missing %q\n%s", want, body)
		}
	}
}

func TestLoadCellsHistoryAndOutputs(t *testing.T) {
	dir := t.TempDir()
	cells := filepath.Join(dir, "cells")
	mk := func(name, leg, profile, stream string) {
		d := filepath.Join(cells, name)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		m, _ := json.Marshal(CellMeta{Leg: leg, Profile: profile})
		_ = os.WriteFile(filepath.Join(d, "meta.json"), m, 0o644)
		if stream != "" {
			_ = os.WriteFile(filepath.Join(d, "results.jsonl"), []byte(stream), 0o644)
		}
	}
	mk("flake-results-abort-1722-gomaxprocs1", "abort-1722", "gomaxprocs1", count5Stream())
	mk("flake-results-abort-1722-cpuquota", "abort-1722", "cpuquota", passes("TestFlaky/sub", 5))
	mk("flake-results-origin-e2e-cpuquota", "origin-e2e", "cpuquota", "") // died: no stream
	tonight, err := LoadCells(cells, "300", "sha")
	if err != nil {
		t.Fatal(err)
	}
	if len(tonight.Cells) != 3 {
		t.Fatalf("cells = %v", tonight.Cells)
	}
	if got := tonight.Tests[pkgA+".TestFlaky/sub"].Total; got != (Counts{Pass: 9, Fail: 1}) {
		t.Errorf("cross-cell total = %+v", got)
	}
	if got := tonight.Tests["(leg).origin-e2e"]; got == nil || got.Total.Fail != 1 {
		t.Errorf("a leg with no stream must tally as a failure: %+v", got)
	}

	// History: two earlier nights plus tonight's own (excluded) and junk.
	hd := filepath.Join(dir, "hist")
	for _, id := range []string{"100", "200", "300"} {
		s := summary(id, Cell{Leg: "abort-1722", Profile: "gomaxprocs1"}, passes("TestFlaky/sub", 5))
		b, _ := json.Marshal(s)
		_ = os.MkdirAll(filepath.Join(hd, id), 0o755)
		_ = os.WriteFile(filepath.Join(hd, id, "flake-summary.json"), b, 0o644)
	}
	_ = os.WriteFile(filepath.Join(hd, "flake-summary.json"), []byte("{not json"), 0o644)
	h := LoadHistory(hd, 1, "300")
	if len(h) != 1 || h[0].RunID != "200" {
		t.Fatalf("history = %+v, want only the newest other night (200)", h)
	}

	out := filepath.Join(dir, "out")
	rep := Build(tonight, h, 0.01)
	if err := WriteOutputs(out, tonight, rep, "u"); err != nil {
		t.Fatal(err)
	}
	tsv, _ := os.ReadFile(filepath.Join(out, "flaky.tsv"))
	lines := strings.Split(strings.TrimSpace(string(tsv)), "\n")
	if len(lines) != 2 {
		t.Fatalf("flaky.tsv = %q, want TestFlaky/sub and the dead leg", tsv)
	}
	for _, l := range lines {
		parts := strings.Split(l, "\t")
		if len(parts) != 2 || !strings.HasPrefix(parts[0], "Flaky test: ") {
			t.Fatalf("bad tsv line %q", l)
		}
		if _, err := os.Stat(filepath.Join(out, parts[1])); err != nil {
			t.Errorf("body file %s: %v", parts[1], err)
		}
	}
	var back RunSummary
	b, _ := os.ReadFile(filepath.Join(out, "flake-summary.json"))
	if err := json.Unmarshal(b, &back); err != nil || back.RunID != "300" || len(back.Tests) != len(tonight.Tests) {
		t.Fatalf("flake-summary.json does not round-trip: %v %+v", err, back.RunID)
	}
}

// Review round 0 (#2601): tee creates results.jsonl before the binary
// runs, so a binary that dies before its first event leaves an EMPTY
// stream; a -run regex that matches nothing leaves a stream with only a
// package pass. Both must tally as a dead leg, and one such night must
// stay above the threshold.
func TestLoadCells_EmptyStreamIsAPackageFailure(t *testing.T) {
	for name, stream := range map[string]string{
		"empty":         "",
		"no test match": ev("output", pkgA, "", "testing: warning: no tests to run\n") + "\n" + ev("pass", pkgA, "", "") + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			d := filepath.Join(t.TempDir(), "cells", "flake-results-abort-1722-cpuquota")
			if err := os.MkdirAll(d, 0o750); err != nil {
				t.Fatal(err)
			}
			m, _ := json.Marshal(CellMeta{Leg: "abort-1722", Profile: "cpuquota"})
			_ = os.WriteFile(filepath.Join(d, "meta.json"), m, 0o600)
			_ = os.WriteFile(filepath.Join(d, "results.jsonl"), []byte(stream), 0o600)
			s, err := LoadCells(filepath.Dir(d), "1", "sha")
			if err != nil {
				t.Fatal(err)
			}
			got := s.Tests["(leg).abort-1722"]
			if got == nil || got.Total != (Counts{Fail: 1}) {
				t.Fatalf("a cell with no verdict must tally (leg).abort-1722 Fail=1, got %+v", s.Tests)
			}
			if fl := Build(s, nil, 0.01).Flaky(); len(fl) != 1 || fl[0].Key != "(leg).abort-1722" {
				t.Fatalf("the dead leg must be above the threshold: %+v", fl)
			}
		})
	}
}
