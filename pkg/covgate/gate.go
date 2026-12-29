// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package covgate

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"sort"
	"strings"
)

// LaneInfo records what one lane contributed.
type LaneInfo struct {
	Name     string `json:"name"`
	Profiles int    `json:"profiles"`
	// Failures are the lane's own record of commands that exited
	// non-zero (failures.txt next to its profiles). A failed command's
	// profile can be partial, so floors may read low for its packages.
	Failures []string `json:"failures,omitempty"`
}

// Summary is the machine-readable result of one gate run. The
// coverage-summary artifact of a main run is the base for the next PR's
// coverage delta, and the input to the monthly ratchet.
type Summary struct {
	Version  int               `json:"version"`
	Commit   string            `json:"commit,omitempty"`
	Lanes    []LaneInfo        `json:"lanes"`
	Total    Counts            `json:"total"`
	Groups   map[string]Counts `json:"groups"`
	Packages map[string]Counts `json:"packages"`
}

// SummaryVersion is bumped when Summary's meaning changes incompatibly.
const SummaryVersion = 1

// Summarize builds the Summary for r under policy p.
func Summarize(r *Report, p *Policy, lanes []LaneInfo, commit string) *Summary {
	s := &Summary{
		Version:  SummaryVersion,
		Commit:   commit,
		Lanes:    lanes,
		Total:    r.Total,
		Groups:   map[string]Counts{},
		Packages: r.Packages,
	}
	for _, g := range p.Groups {
		s.Groups[g.Name] = r.GroupCounts(g)
	}
	return s
}

// LoadSummary reads a Summary JSON file.
func LoadSummary(file string) (*Summary, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var s Summary
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, fmt.Errorf("parse %s: %w", file, err)
	}
	if s.Version != SummaryVersion {
		return nil, fmt.Errorf("%s: summary version %d, want %d", file, s.Version, SummaryVersion)
	}
	return &s, nil
}

// Violation is one failed floor or delta check.
type Violation struct {
	Check string  `json:"check"` // "total" | "stmt" | "err" | "empty" | "delta"
	Name  string  `json:"name"`
	Got   float64 `json:"got"`
	Want  float64 `json:"want"`
}

func (v Violation) String() string {
	switch v.Check {
	case "total":
		return fmt.Sprintf("total statement coverage %.1f%% is below the %.1f%% floor", v.Got, v.Want)
	case "stmt":
		return fmt.Sprintf("%s: statement coverage %.1f%% is below its %.1f%% floor", v.Name, v.Got, v.Want)
	case "err":
		return fmt.Sprintf("%s: error-branch coverage %.1f%% is below its %.1f%% floor", v.Name, v.Got, v.Want)
	case "empty":
		return fmt.Sprintf("%s: the group matches no statements in the profile (renamed or deleted package? fix .github/coverage-policy.yaml)", v.Name)
	case "delta":
		return fmt.Sprintf("%s: statement coverage dropped %.2f pts (limit %.1f) — this PR touches the package", v.Name, v.Got, v.Want)
	}
	return fmt.Sprintf("%s %s: got %.2f want %.2f", v.Check, v.Name, v.Got, v.Want)
}

// round1 compares at the precision the summary prints, so a value shown
// as "68.0%" never fails a 68.0 floor on float noise.
func round1(x float64) float64 { return math.Round(x*10) / 10 }

// CheckFloors enforces the total and per-group floors.
func CheckFloors(s *Summary, p *Policy) []Violation {
	var out []Violation
	if t := round1(s.Total.StmtPct()); t < p.Total.Stmt {
		out = append(out, Violation{Check: "total", Name: "total", Got: t, Want: p.Total.Stmt})
	}
	for _, g := range p.Groups {
		c, ok := s.Groups[g.Name]
		if !ok || c.Stmts == 0 {
			out = append(out, Violation{Check: "empty", Name: g.Name})
			continue
		}
		if v := round1(c.StmtPct()); v < g.Stmt {
			out = append(out, Violation{Check: "stmt", Name: g.Name, Got: v, Want: g.Stmt})
		}
		if c.ErrBlocks > 0 {
			if v := round1(c.ErrPct()); v < g.Err {
				out = append(out, Violation{Check: "err", Name: g.Name, Got: v, Want: g.Err})
			}
		}
	}
	return out
}

// DeltaRow is one critical group's PR-vs-base comparison.
type DeltaRow struct {
	Group   string
	Touched bool
	// Inconclusive: the base summary is from an older ancestor and a
	// commit between it and the true base also touched the group, so a
	// drop cannot be attributed to this PR. Reported, never blocking.
	Inconclusive bool
	HasBase      bool
	Base, PR     Counts
	Delta        float64 // PR - base, statement pts
	Fail         bool
}

// ComputeDelta compares pr to base for every policy group. changed are
// the PR's changed files (repo-relative); intervening are files changed
// between the base summary's commit and the PR's true base (empty when
// the summary is for the true base).
func ComputeDelta(base, pr *Summary, p *Policy, changed, intervening []string) ([]DeltaRow, []Violation) {
	touches := func(g Group, files []string) bool {
		for _, f := range files {
			if g.Contains(strings.TrimSpace(f)) {
				return true
			}
		}
		return false
	}
	var rows []DeltaRow
	var out []Violation
	for _, g := range p.Groups {
		row := DeltaRow{Group: g.Name, Touched: touches(g, changed), PR: pr.Groups[g.Name]}
		if bc, ok := base.Groups[g.Name]; ok && bc.Stmts > 0 {
			row.HasBase = true
			row.Base = bc
			row.Delta = row.PR.StmtPct() - bc.StmtPct()
		}
		row.Inconclusive = row.Touched && touches(g, intervening)
		drop := -row.Delta
		if row.Touched && row.HasBase && !row.Inconclusive && round2(drop) > p.DeltaMaxDrop {
			row.Fail = true
			out = append(out, Violation{Check: "delta", Name: g.Name, Got: round2(drop), Want: p.DeltaMaxDrop})
		}
		rows = append(rows, row)
	}
	return rows, out
}

func round2(x float64) float64 { return math.Round(x*100) / 100 }

// Ratchet returns a copy of p with every floor raised to
// floor1(measured - slack) where that is higher. With initial set, a
// group floor is instead set to min(target, floor1(measured - slack))
// (the audit's first-run rule, 01-matrix.md §6.3). It returns the
// human-readable changes.
func Ratchet(p *Policy, s *Summary, initial bool) (*Policy, []string) {
	np := *p
	np.Groups = append([]Group(nil), p.Groups...)
	var changes []string
	raise := func(name string, cur *float64, measured, target float64) {
		cand := floor1(measured - p.RatchetSlack)
		if cand < 0 {
			cand = 0
		}
		next := *cur
		if initial && target > 0 {
			next = math.Min(target, cand)
		} else if cand > next {
			next = cand
		}
		if next != *cur {
			changes = append(changes, fmt.Sprintf("%s: %.1f -> %.1f (measured %.1f)", name, *cur, next, measured))
			*cur = next
		}
	}
	raise("total.stmt", &np.Total.Stmt, s.Total.StmtPct(), 0)
	for i := range np.Groups {
		g := &np.Groups[i]
		c, ok := s.Groups[g.Name]
		if !ok || c.Stmts == 0 {
			continue
		}
		raise(g.Name+" stmt", &g.Stmt, c.StmtPct(), g.TargetStmt)
		if c.ErrBlocks > 0 {
			raise(g.Name+" err", &g.Err, c.ErrPct(), g.TargetErr)
		}
	}
	return &np, changes
}

// SortedPackages returns the package keys in path order.
func (s *Summary) SortedPackages() []string {
	ks := make([]string, 0, len(s.Packages))
	for k := range s.Packages {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}
