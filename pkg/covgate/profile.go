// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package covgate merges Go cover profiles from several CI lanes (the
// -short unit lane, the PG integration lane, the envtest lane, the board
// suite and the real-binary lane), computes per-package statement and
// error-branch coverage over the union, and enforces the coverage policy:
// a total floor, per-critical-package floors, and a blocking per-package
// delta against the base commit.
//
// The error-branch metric is a port of the coverage audit's errpaths.py
// (test-audit 01-matrix.md §1): a basic block counts as an error branch
// when its source text returns or constructs an error or writes a 4xx/5xx
// response. It is a heuristic over cover blocks, not a parser.
package covgate

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"strconv"
)

// Block is one cover block after the union merge across lanes.
type Block struct {
	File    string // import-path form, as written in the profile
	Start   int    // first source line
	End     int    // last source line
	NumStmt int
	// Lanes is a bitmask of the lane indices (AddProfile's lane
	// argument) whose profiles recorded a non-zero count for the block.
	Lanes uint64
}

// Covered reports whether any lane executed the block.
func (b *Block) Covered() bool { return b.Lanes != 0 }

// CoveredBy reports whether lane executed the block.
func (b *Block) CoveredBy(lane int) bool { return b.Lanes&(1<<uint(lane)) != 0 }

// MaxLanes bounds the lane index (the bitmask width).
const MaxLanes = 64

// Profile is the union of any number of Go cover profiles. Duplicate
// blocks (the same file:range from several test binaries — the norm
// under -coverpkg=./..., where every binary reports every block) are
// merged: a block is covered when any input covered it. This is what
// `go tool cover -func` does for a single concatenated profile, so the
// total matches CI's number exactly.
type Profile struct {
	blocks map[string]*Block
	order  []string
}

// NewProfile returns an empty profile.
func NewProfile() *Profile { return &Profile{blocks: map[string]*Block{}} }

// Len is the number of distinct blocks.
func (p *Profile) Len() int { return len(p.order) }

// Blocks returns the distinct blocks in first-seen order.
func (p *Profile) Blocks() []*Block {
	out := make([]*Block, 0, len(p.order))
	for _, k := range p.order {
		out = append(out, p.blocks[k])
	}
	return out
}

// AddProfile merges one cover profile (text format, any mode; mode lines
// may repeat, as in concatenated profiles) into p, attributing covered
// blocks to lane.
func (p *Profile) AddProfile(r io.Reader, lane int) error {
	if lane < 0 || lane >= MaxLanes {
		return fmt.Errorf("lane index %d out of range [0,%d)", lane, MaxLanes)
	}
	bit := uint64(1) << uint(lane)
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	n := 0
	for sc.Scan() {
		n++
		line := sc.Bytes()
		if len(line) == 0 || bytes.HasPrefix(line, []byte("mode:")) {
			continue
		}
		// file:sl.sc,el.ec numStmt count
		sp2 := bytes.LastIndexByte(line, ' ')
		if sp2 < 0 {
			return fmt.Errorf("line %d: malformed cover line %q", n, line)
		}
		sp1 := bytes.LastIndexByte(line[:sp2], ' ')
		if sp1 < 0 {
			return fmt.Errorf("line %d: malformed cover line %q", n, line)
		}
		key := line[:sp1]
		count := line[sp2+1:]
		covered := len(count) != 1 || count[0] != '0'
		if b, ok := p.blocks[string(key)]; ok { // no alloc on lookup
			if covered {
				b.Lanes |= bit
			}
			continue
		}
		b, err := parseBlock(key, line[sp1+1:sp2])
		if err != nil {
			return fmt.Errorf("line %d: %w", n, err)
		}
		if covered {
			b.Lanes = bit
		}
		k := string(key)
		p.blocks[k] = b
		p.order = append(p.order, k)
	}
	return sc.Err()
}

func parseBlock(key, numStmt []byte) (*Block, error) {
	colon := bytes.LastIndexByte(key, ':')
	if colon < 0 {
		return nil, fmt.Errorf("malformed block key %q", key)
	}
	rng := key[colon+1:]
	comma := bytes.IndexByte(rng, ',')
	if comma < 0 {
		return nil, fmt.Errorf("malformed block range %q", key)
	}
	start, err := lineOf(rng[:comma])
	if err != nil {
		return nil, fmt.Errorf("block %q: %w", key, err)
	}
	end, err := lineOf(rng[comma+1:])
	if err != nil {
		return nil, fmt.Errorf("block %q: %w", key, err)
	}
	ns, err := strconv.Atoi(string(numStmt))
	if err != nil {
		return nil, fmt.Errorf("block %q: numStmt: %w", key, err)
	}
	return &Block{File: string(key[:colon]), Start: start, End: end, NumStmt: ns}, nil
}

func lineOf(pos []byte) (int, error) {
	if dot := bytes.IndexByte(pos, '.'); dot >= 0 {
		pos = pos[:dot]
	}
	return strconv.Atoi(string(pos))
}

// WriteProfile writes the merged profile in `mode: set` form (count 1 =
// covered by some lane), so `go tool cover -func/-html` can read the
// combined result.
func (p *Profile) WriteProfile(w io.Writer) error {
	bw := bufio.NewWriter(w)
	if _, err := bw.WriteString("mode: set\n"); err != nil {
		return err
	}
	for _, k := range p.order {
		b := p.blocks[k]
		c := 0
		if b.Covered() {
			c = 1
		}
		if _, err := fmt.Fprintf(bw, "%s %d %d\n", k, b.NumStmt, c); err != nil {
			return err
		}
	}
	return bw.Flush()
}
