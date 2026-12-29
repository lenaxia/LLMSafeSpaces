// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package covgate

import (
	"fmt"
	"math"
	"os"
	"path"
	"strings"

	"sigs.k8s.io/yaml"
)

// Group is a critical package (or a file subset of one) with its floors.
// A file belongs to the group when its directory is one of Packages
// (exact match — subpackages are separate packages) or it matches one of
// the Files globs (path.Match over the repo-relative path).
type Group struct {
	Name     string   `json:"name"`
	Packages []string `json:"packages,omitempty"`
	Files    []string `json:"files,omitempty"`
	// Stmt and Err are the ENFORCED floors (percent) on the combined
	// profile. Err is skipped for a group with no error branches.
	Stmt float64 `json:"stmt"`
	Err  float64 `json:"err"`
	// TargetStmt / TargetErr are the audit's proposed floors (01-matrix
	// §6.3). Informational: the enforced floor starts at
	// min(target, measured - slack) and the ratchet only raises it.
	TargetStmt float64 `json:"targetStmt,omitempty"`
	TargetErr  float64 `json:"targetErr,omitempty"`
}

// Contains reports whether the repo-relative file belongs to g.
func (g Group) Contains(rel string) bool {
	d := path.Dir(rel)
	for _, p := range g.Packages {
		if d == strings.TrimSuffix(p, "/") {
			return true
		}
	}
	for _, pat := range g.Files {
		if ok, _ := path.Match(pat, rel); ok {
			return true
		}
	}
	return false
}

// Policy is the coverage policy file (.github/coverage-policy.yaml).
type Policy struct {
	Total struct {
		// Stmt is the enforced total statement floor on the combined
		// profile.
		Stmt float64 `json:"stmt"`
	} `json:"total"`
	// RatchetSlack: the ratchet sets floor = max(floor, measured - slack).
	RatchetSlack float64 `json:"ratchetSlack"`
	// DeltaMaxDrop: coverage-delta fails a PR that lowers a touched
	// critical group's combined statement coverage by more than this
	// many points versus the base commit.
	DeltaMaxDrop float64 `json:"deltaMaxDrop"`
	Groups       []Group `json:"groups"`
}

// PolicyHeader is re-emitted verbatim at the top of the policy file by
// every ratchet write, so the documentation survives regeneration.
const PolicyHeader = `# Coverage policy — enforced by the "Coverage gate" job in
# .github/workflows/ci.yml (cmd/covgate; logic and tests in pkg/covgate).
#
# All numbers are percent of the COMBINED profile: the -short unit lane
# merged with the PG integration, envtest, board-suite and real-binary
# lanes (a block is covered when any lane executed it). Error-branch
# coverage is the coverage audit's errpaths.py heuristic (blocks that
# return/construct an error or write a 4xx/5xx), ported to Go.
#
# - total.stmt: total statement floor.
# - groups[].stmt / .err: per-critical-package floors (01-matrix.md §6.3).
#   targetStmt/targetErr are the audit's proposed floors; the enforced
#   floor started at min(target, measured - ratchetSlack).
# - ratchetSlack: .github/workflows/coverage-ratchet.yml (monthly bot PR)
#   raises every floor to max(floor, main - ratchetSlack). Floors never
#   go down automatically; lowering one is a reviewed edit to this file.
# - deltaMaxDrop: the "Coverage delta" job fails a PR that lowers a
#   TOUCHED group's combined statement coverage by more than this.
#
# This file is rewritten by "covgate ratchet"; comments below this
# header are not preserved.
`

// LoadPolicy reads and validates the policy file.
func LoadPolicy(file string) (*Policy, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	return ParsePolicy(b)
}

// ParsePolicy parses and validates a policy document.
func ParsePolicy(b []byte) (*Policy, error) {
	var p Policy
	if err := yaml.UnmarshalStrict(b, &p); err != nil {
		return nil, fmt.Errorf("parse coverage policy: %w", err)
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return &p, nil
}

// Validate rejects a policy that would gate nothing or gate ambiguously.
func (p *Policy) Validate() error {
	if p.Total.Stmt <= 0 || p.Total.Stmt > 100 {
		return fmt.Errorf("coverage policy: total.stmt %.1f out of (0,100]", p.Total.Stmt)
	}
	if p.RatchetSlack < 0 || p.DeltaMaxDrop <= 0 {
		return fmt.Errorf("coverage policy: ratchetSlack must be >= 0 and deltaMaxDrop > 0")
	}
	seen := map[string]bool{}
	for _, g := range p.Groups {
		if g.Name == "" {
			return fmt.Errorf("coverage policy: a group has no name")
		}
		if seen[g.Name] {
			return fmt.Errorf("coverage policy: duplicate group %q", g.Name)
		}
		seen[g.Name] = true
		if len(g.Packages) == 0 && len(g.Files) == 0 {
			return fmt.Errorf("coverage policy: group %q selects nothing", g.Name)
		}
		for _, pat := range g.Files {
			if _, err := path.Match(pat, ""); err != nil {
				return fmt.Errorf("coverage policy: group %q: bad glob %q: %w", g.Name, pat, err)
			}
		}
		for _, v := range []float64{g.Stmt, g.Err, g.TargetStmt, g.TargetErr} {
			if v < 0 || v > 100 {
				return fmt.Errorf("coverage policy: group %q: floor %.1f out of [0,100]", g.Name, v)
			}
		}
	}
	return nil
}

// Marshal renders the policy with PolicyHeader.
func (p *Policy) Marshal() ([]byte, error) {
	b, err := yaml.Marshal(p)
	if err != nil {
		return nil, err
	}
	return append([]byte(PolicyHeader), b...), nil
}

// floor1 rounds down to one decimal place.
func floor1(x float64) float64 { return math.Floor(x*10+1e-9) / 10 }
