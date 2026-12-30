// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package covgate

import (
	"fmt"
	"strings"
)

func fmtErr(c Counts, f func(Counts) float64) string {
	if c.ErrBlocks == 0 {
		return "n/a"
	}
	return fmt.Sprintf("%.1f%%", f(c))
}

// RenderSummary renders the gate's step-summary markdown: lanes, the
// total, the critical groups against their floors, and every package.
func RenderSummary(s *Summary, p *Policy, violations []Violation) string {
	var b strings.Builder
	status := ":white_check_mark: all floors met"
	if len(violations) > 0 {
		status = fmt.Sprintf(":x: %d floor violation(s)", len(violations))
	}
	fmt.Fprintf(&b, "## Coverage gate (combined profile) — %s\n\n", status)
	fmt.Fprintf(&b, "| | combined | -short lane only | floor |\n|---|---:|---:|---:|\n")
	fmt.Fprintf(&b, "| total statements (%d) | **%.1f%%** | %.1f%% | %.1f%% |\n", s.Total.Stmts, s.Total.StmtPct(), s.Total.ShortPct(), p.Total.Stmt)
	fmt.Fprintf(&b, "| total error branches (%d) | **%.1f%%** | %.1f%% | — |\n\n", s.Total.ErrBlocks, s.Total.ErrPct(), s.Total.ErrShortPct())

	b.WriteString("Lanes merged: ")
	for i, l := range s.Lanes {
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(&b, "`%s` (%d profile(s)", l.Name, l.Profiles)
		if len(l.Failures) > 0 {
			fmt.Fprintf(&b, ", :warning: %d failed command(s)", len(l.Failures))
		}
		b.WriteString(")")
	}
	b.WriteString("\n\n")
	for _, l := range s.Lanes {
		for _, f := range l.Failures {
			fmt.Fprintf(&b, "- :warning: lane `%s` command failed (its profile may be partial; the lane's own job gates the failure): `%s`\n", l.Name, f)
		}
	}

	if len(violations) > 0 {
		b.WriteString("\n**Violations**\n\n")
		for _, v := range violations {
			fmt.Fprintf(&b, "- %s\n", v)
		}
		b.WriteString("\n")
	}

	b.WriteString("\n### Critical packages (01-matrix.md §6.3)\n\n")
	b.WriteString("| group | stmts | stmt combined | stmt -short | floor / target | err blocks | err combined | err -short | floor / target |\n")
	b.WriteString("|---|---:|---:|---:|---:|---:|---:|---:|---:|\n")
	for _, g := range p.Groups {
		c := s.Groups[g.Name]
		mark := func(ok bool) string {
			if ok {
				return ""
			}
			return " :x:"
		}
		stmtOK := c.Stmts > 0 && round1(c.StmtPct()) >= g.Stmt
		errOK := c.ErrBlocks == 0 || round1(c.ErrPct()) >= g.Err
		fmt.Fprintf(&b, "| `%s` | %d | **%.1f%%**%s | %.1f%% | %.1f / %.0f | %d | **%s**%s | %s | %.1f / %.0f |\n",
			g.Name, c.Stmts, c.StmtPct(), mark(stmtOK), c.ShortPct(), g.Stmt, g.TargetStmt,
			c.ErrBlocks, fmtErr(c, Counts.ErrPct), mark(errOK), fmtErr(c, Counts.ErrShortPct), g.Err, g.TargetErr)
	}

	b.WriteString("\n<details><summary>All packages (combined stmt / error-branch coverage)</summary>\n\n")
	b.WriteString("| package | stmts | stmt combined | stmt -short | err blocks | err combined | err -short |\n")
	b.WriteString("|---|---:|---:|---:|---:|---:|---:|\n")
	for _, k := range s.SortedPackages() {
		c := s.Packages[k]
		fmt.Fprintf(&b, "| `%s` | %d | %.1f%% | %.1f%% | %d | %s | %s |\n",
			k, c.Stmts, c.StmtPct(), c.ShortPct(), c.ErrBlocks, fmtErr(c, Counts.ErrPct), fmtErr(c, Counts.ErrShortPct))
	}
	b.WriteString("\n</details>\n")
	return b.String()
}

// RenderDelta renders the coverage-delta PR comment body. CommentMarker
// starts it so the job can find and update its own comment.
func RenderDelta(rows []DeltaRow, violations []Violation, base, pr *Summary, p *Policy, baseNote string) string {
	var b strings.Builder
	b.WriteString(CommentMarker + "\n")
	if len(violations) > 0 {
		b.WriteString("## :x: Coverage report\n\n")
	} else {
		b.WriteString("## :white_check_mark: Coverage report\n\n")
	}
	if base == nil {
		fmt.Fprintf(&b, "| | combined |\n|---|---:|\n| this PR | %.1f%% (floor %.1f%%) |\n\n", pr.Total.StmtPct(), p.Total.Stmt)
		fmt.Fprintf(&b, "_Base coverage unavailable: %s. The per-package delta is not enforced on this run; the floors still are (Coverage gate job)._\n", baseNote)
		return b.String()
	}
	fmt.Fprintf(&b, "| | combined total |\n|---|---:|\n| base `%.10s` | %.2f%% |\n| this PR | %.2f%% |\n| delta | %+.2f |\n\n",
		base.Commit, base.Total.StmtPct(), pr.Total.StmtPct(), pr.Total.StmtPct()-base.Total.StmtPct())
	if baseNote != "" {
		fmt.Fprintf(&b, "_%s_\n\n", baseNote)
	}
	fmt.Fprintf(&b, "Critical packages (blocking when **touched** and the drop exceeds %.1f pt):\n\n", p.DeltaMaxDrop)
	b.WriteString("| group | touched | base stmt | PR stmt | delta | base err | PR err | |\n|---|:-:|---:|---:|---:|---:|---:|---|\n")
	for _, r := range rows {
		t := ""
		if r.Touched {
			t = "yes"
		}
		verdict := ""
		switch {
		case r.Fail:
			verdict = ":x: blocking"
		case r.Inconclusive:
			verdict = ":grey_question: inconclusive (an intervening main commit also touched it)"
		case !r.HasBase:
			verdict = "no base"
		}
		baseStmt := "—"
		if r.HasBase {
			baseStmt = fmt.Sprintf("%.2f%%", r.Base.StmtPct())
		}
		fmt.Fprintf(&b, "| `%s` | %s | %s | %.2f%% | %+.2f | %s | %s | %s |\n",
			r.Group, t, baseStmt, r.PR.StmtPct(), r.Delta, fmtErr(r.Base, Counts.ErrPct), fmtErr(r.PR, Counts.ErrPct), verdict)
	}
	if len(violations) > 0 {
		b.WriteString("\n")
		for _, v := range violations {
			fmt.Fprintf(&b, "- :x: %s\n", v)
		}
	}
	b.WriteString("\n_Policy: .github/coverage-policy.yaml. Numbers are the combined profile (-short + PG integration + envtest + board suite + real-binary lanes)._\n")
	return b.String()
}

// CommentMarker identifies the coverage-delta comment.
const CommentMarker = "<!-- covgate:coverage-delta -->"
