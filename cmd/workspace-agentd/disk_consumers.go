// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// disk_consumers.go — the top space consumers on the workspace volume
// (2027-01-02, cluster thread 149: a 96% disk gate deferred every board
// claim mint for ~5h; the notice must say WHERE the space went, not just
// that it is gone).
//
// CHEAP BY CONSTRUCTION. The reporter already samples disk utilization
// every push (boardDiskUtilizationRate); the consumer walk runs only
// while that rate is at/above the disk exit mark (the band in which the
// gate is, or is about to be, deferring), at most once per
// diskConsumersTTL, in ONE background goroutine (the push never waits
// on it), bounded by an entry budget and a wall-clock budget. A walk
// that hits either budget reports partial=true — its sizes are lower
// bounds, still the right ordering signal.
//
// WHAT IS MEASURED. The entries directly under each root (/workspace,
// /tmp) — each child's allocated bytes (st_blocks × 512, so sparse
// files count what they occupy), never following symlinks and never
// crossing onto another filesystem: only what lives ON THE WORKSPACE
// VOLUME counts toward the percentage the gate reads (a /tmp on a
// separate emptyDir/tmpfs is skipped whole). The top diskConsumersTopN
// ride the sample (the engine clamps again — the wire is pod-reported).

import (
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"syscall"
	"time"
)

const (
	diskConsumersTopN        = 5
	diskConsumersEntryBudget = 500_000
	diskConsumersTimeBudget  = 20 * time.Second
	diskConsumersTTL         = 10 * time.Minute
)

// diskConsumer is one top-level entry and its allocated bytes.
type diskConsumer struct {
	Path  string `json:"path"`
	Bytes int64  `json:"bytes"`
}

// diskConsumersResult is one finished measurement.
type diskConsumersResult struct {
	top     []diskConsumer
	partial bool
	at      time.Time
}

// diskConsumersCache runs at most one walk at a time and keeps the
// latest result.
type diskConsumersCache struct {
	mu      sync.Mutex
	last    diskConsumersResult
	running bool
	// roots / volume are the measurement's inputs (package defaults;
	// tests substitute a temp tree). measure is the walk seam.
	roots   []string
	volume  string
	measure func(volume string, roots []string, topN, budget int, deadline time.Time) ([]diskConsumer, bool)
}

var boardDiskConsumers = &diskConsumersCache{
	roots:   []string{workspacePath, "/tmp"},
	volume:  workspacePath,
	measure: measureDiskConsumers,
}

// refreshIfDue starts a background walk when disk usage is at/above
// the threshold, no walk is running, and the last result is older than
// the TTL. Never blocks.
func (c *diskConsumersCache) refreshIfDue(rate, threshold float64, now time.Time) {
	if rate < threshold {
		return
	}
	c.mu.Lock()
	if c.running || (!c.last.at.IsZero() && now.Sub(c.last.at) < diskConsumersTTL) {
		c.mu.Unlock()
		return
	}
	c.running = true
	volume, roots, measure := c.volume, append([]string(nil), c.roots...), c.measure
	c.mu.Unlock()
	go func() {
		top, partial := measure(volume, roots, diskConsumersTopN, diskConsumersEntryBudget, time.Now().Add(diskConsumersTimeBudget))
		c.mu.Lock()
		c.last = diskConsumersResult{top: top, partial: partial, at: time.Now().UTC()}
		c.running = false
		c.mu.Unlock()
	}()
}

// snapshot returns the latest result when it is recent enough to still
// describe the volume (3 × TTL); zero otherwise.
func (c *diskConsumersCache) snapshot(now time.Time) diskConsumersResult {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.last.at.IsZero() || now.Sub(c.last.at) > 3*diskConsumersTTL {
		return diskConsumersResult{}
	}
	out := c.last
	out.top = append([]diskConsumer(nil), c.last.top...)
	return out
}

// deviceOf returns the filesystem device of a path (ok=false when it
// cannot be stat'ed).
func deviceOf(path string) (uint64, bool) {
	var st syscall.Stat_t
	if err := syscall.Lstat(path, &st); err != nil {
		return 0, false
	}
	return uint64(st.Dev), true //nolint:unconvert // Dev's width differs across GOARCH
}

// allocatedBytes is an entry's on-disk footprint.
func allocatedBytes(info fs.FileInfo) int64 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return int64(st.Blocks) * 512 //nolint:gosec // G115: bounded by the filesystem size
	}
	return info.Size()
}

// measureDiskConsumers sizes each entry directly under the roots that
// live on the volume's filesystem and returns the topN largest. budget
// bounds the total entries visited and deadline the wall clock; hitting
// either returns partial=true with the sizes accumulated so far.
func measureDiskConsumers(volume string, roots []string, topN, budget int, deadline time.Time) ([]diskConsumer, bool) {
	volDev, ok := deviceOf(volume)
	if !ok {
		return nil, false
	}
	visited := 0
	partial := false
	var all []diskConsumer
	seen := map[string]bool{}
	for _, root := range roots {
		root = filepath.Clean(root)
		if seen[root] {
			continue
		}
		seen[root] = true
		if dev, ok := deviceOf(root); !ok || dev != volDev {
			continue // not on the workspace volume — it cannot move the gate
		}
		children, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, child := range children {
			p := filepath.Join(root, child.Name())
			if seen[p] {
				continue // a root nested under another root is counted once
			}
			var size int64
			_ = filepath.WalkDir(p, func(path string, d fs.DirEntry, err error) error {
				if err != nil {
					return nil //nolint:nilerr // unreadable entries are skipped, never fatal
				}
				if partial {
					return filepath.SkipAll
				}
				visited++
				if visited > budget || (visited%1024 == 0 && time.Now().After(deadline)) {
					partial = true
					return filepath.SkipAll
				}
				info, err := d.Info()
				if err != nil {
					return nil //nolint:nilerr // raced deletion — skip
				}
				if d.IsDir() {
					if st, ok := info.Sys().(*syscall.Stat_t); ok && uint64(st.Dev) != volDev { //nolint:unconvert // Dev's width differs across GOARCH
						return filepath.SkipDir // a mount point: another filesystem
					}
				}
				size += allocatedBytes(info)
				return nil
			})
			if partial && size == 0 {
				continue // never reached — not a measurement
			}
			all = append(all, diskConsumer{Path: p, Bytes: size})
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].Bytes > all[j].Bytes })
	if topN > 0 && len(all) > topN {
		all = all[:topN]
	}
	return all, partial
}
