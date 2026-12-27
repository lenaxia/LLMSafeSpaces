// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Command flakereport is the thin caller for pkg/flakereport, used by
// .github/workflows/flake-nightly.yml's report job. It reads tonight's
// leg×profile test2json streams and earlier nights' summaries, then
// writes the per-test failure-rate report and the list of issues to
// file. All counting lives in the package; the workflow gathers the
// inputs and runs hack/flake-issues.sh on flaky.tsv.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/lenaxia/llmsafespaces/pkg/flakereport"
)

func main() {
	cells := flag.String("cells", "", "directory of <cell>/{meta.json,results.jsonl}")
	history := flag.String("history", "", "directory searched for earlier nights' flake-summary.json (optional)")
	window := flag.Int("window", 14, "nights in the rolling window, tonight included")
	threshold := flag.Float64("threshold", 0.01, "flaky when the window failure rate is strictly above this")
	runID := flag.String("run-id", "", "tonight's run id")
	sha := flag.String("sha", "", "tonight's commit")
	runURL := flag.String("run-url", "", "tonight's run URL (rendered into the report)")
	out := flag.String("out", "flake-out", "output directory")
	flag.Parse()
	if *cells == "" {
		fatal("-cells is required")
	}
	if *window < 1 {
		fatal("-window must be >= 1")
	}
	tonight, err := flakereport.LoadCells(*cells, *runID, *sha)
	if err != nil {
		fatal("load cells: %v", err)
	}
	if len(tonight.Cells) == 0 {
		fatal("no cells under %s (no leg produced a meta.json)", *cells)
	}
	hist := flakereport.LoadHistory(*history, *window-1, *runID)
	rep := flakereport.Build(tonight, hist, *threshold)
	if err := flakereport.WriteOutputs(*out, tonight, rep, *runURL); err != nil {
		fatal("write outputs: %v", err)
	}
	fmt.Printf("flakereport: %d cell(s), %d test(s), %d night(s) in window, %d flaky\n",
		len(tonight.Cells), len(rep.Rows), rep.Nights, len(rep.Flaky()))
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "flakereport: "+format+"\n", args...)
	os.Exit(1)
}
