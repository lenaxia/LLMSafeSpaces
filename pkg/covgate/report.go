// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package covgate

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// errBranchRE is errpaths.py's ERR pattern, verbatim (test-audit
// raw/errpaths.py). A block whose source lines match it is an error
// branch: a return that propagates or constructs an error, or a 4xx/5xx
// response writer.
var errBranchRE = regexp.MustCompile(`\breturn\b[^\n]*(\berr\b|Errorf|errors\.New|Err[A-Z]\w*|\.Wrap)|http\.Error\(|WriteError|writeError|respondError|c\.JSON\(http\.Status(4|5)|StatusInternalServerError|StatusBadRequest|StatusForbidden`)

// IsErrorBranch reports whether lines [start,end] (1-based, inclusive)
// of src form an error branch.
func IsErrorBranch(src []string, start, end int) bool {
	if start < 1 || start > len(src) {
		return false
	}
	if end > len(src) {
		end = len(src)
	}
	return errBranchRE.MatchString(strings.Join(src[start-1:end], "\n"))
}

// errBranchExcluded mirrors errpaths.py's exclusions: generated protobuf
// code and mocks never count toward the error-branch metric.
func errBranchExcluded(rel string) bool {
	return strings.HasSuffix(rel, ".pb.go") || strings.Contains(rel, "/mocks/") || strings.HasPrefix(rel, "mocks/")
}

// Counts is the coverage tally for a file, package, group or the total.
// "Short" fields count only blocks lane 0 (the -short unit lane)
// covered, so the summary can show what the integration lanes add.
type Counts struct {
	Stmts       int `json:"stmts"`
	Covered     int `json:"covered"`
	ShortCov    int `json:"shortCovered"`
	ErrBlocks   int `json:"errBlocks"`
	ErrCovered  int `json:"errCovered"`
	ErrShortCov int `json:"errShortCovered"`
}

func (c *Counts) add(o Counts) {
	c.Stmts += o.Stmts
	c.Covered += o.Covered
	c.ShortCov += o.ShortCov
	c.ErrBlocks += o.ErrBlocks
	c.ErrCovered += o.ErrCovered
	c.ErrShortCov += o.ErrShortCov
}

func pct(n, d int) float64 {
	if d == 0 {
		return 0
	}
	return 100 * float64(n) / float64(d)
}

// StmtPct is statement coverage over all lanes.
func (c Counts) StmtPct() float64 { return pct(c.Covered, c.Stmts) }

// ShortPct is statement coverage from the -short lane alone.
func (c Counts) ShortPct() float64 { return pct(c.ShortCov, c.Stmts) }

// ErrPct is error-branch coverage over all lanes (0 when there are no
// error blocks; check ErrBlocks).
func (c Counts) ErrPct() float64 { return pct(c.ErrCovered, c.ErrBlocks) }

// ErrShortPct is error-branch coverage from the -short lane alone.
func (c Counts) ErrShortPct() float64 { return pct(c.ErrShortCov, c.ErrBlocks) }

// Report is the per-file / per-package tally of a merged profile.
type Report struct {
	Total    Counts
	Files    map[string]Counts // repo-relative file path
	Packages map[string]Counts // repo-relative directory
	// MissingSources lists files whose source could not be read; their
	// statements still count, their error branches cannot be classified.
	MissingSources []string
}

// SourceReader returns the lines of a repo-relative file.
type SourceReader func(rel string) ([]string, error)

// DirSource reads sources from a checkout rooted at root.
func DirSource(root string) SourceReader {
	return func(rel string) ([]string, error) {
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			return nil, err
		}
		return strings.Split(string(b), "\n"), nil
	}
}

// BuildReport tallies p. module is the Go module path (go.mod); profile
// file names are module-path-prefixed and are reported repo-relative.
func BuildReport(p *Profile, module string, src SourceReader) *Report {
	prefix := strings.TrimSuffix(module, "/") + "/"
	r := &Report{Files: map[string]Counts{}, Packages: map[string]Counts{}}
	cache := map[string][]string{}
	missing := map[string]bool{}
	for _, b := range p.Blocks() {
		rel := strings.TrimPrefix(b.File, prefix)
		c := r.Files[rel]
		c.Stmts += b.NumStmt
		if b.Covered() {
			c.Covered += b.NumStmt
		}
		if b.CoveredBy(0) {
			c.ShortCov += b.NumStmt
		}
		if !errBranchExcluded(rel) {
			lines, ok := cache[rel]
			if !ok && !missing[rel] {
				var err error
				lines, err = src(rel)
				if err != nil {
					missing[rel] = true
				} else {
					cache[rel] = lines
				}
			}
			if lines != nil && IsErrorBranch(lines, b.Start, b.End) {
				c.ErrBlocks++
				if b.Covered() {
					c.ErrCovered++
				}
				if b.CoveredBy(0) {
					c.ErrShortCov++
				}
			}
		}
		r.Files[rel] = c
	}
	for f, c := range r.Files {
		d := path.Dir(f)
		pc := r.Packages[d]
		pc.add(c)
		r.Packages[d] = pc
		r.Total.add(c)
	}
	for f := range missing {
		r.MissingSources = append(r.MissingSources, f)
	}
	sort.Strings(r.MissingSources)
	return r
}

// GroupCounts tallies the files that belong to g.
func (r *Report) GroupCounts(g Group) Counts {
	var c Counts
	for f, fc := range r.Files {
		if g.Contains(f) {
			c.add(fc)
		}
	}
	return c
}
