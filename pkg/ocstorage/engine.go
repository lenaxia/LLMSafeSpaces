// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package ocstorage

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Report categories (stable wire vocabulary — the MCP tool and the
// metric label both use these).
const (
	CatSnapshot   = "snapshot"
	CatDatabase   = "database"     // opencode*.db main files
	CatDatabaseWA = "database_wal" // opencode*.db-wal / -shm
	CatShell      = "shell_output"
	CatToolOutput = "tool_output"
	CatLog        = "log"
	CatOther      = "other"
)

// Categories is the full ordered category list.
var Categories = []string{CatSnapshot, CatDatabase, CatDatabaseWA, CatShell, CatToolOutput, CatLog, CatOther}

// Defaults.
const (
	DefaultOutputMaxAge  = 7 * 24 * time.Hour
	DefaultSnapshotGrace = 10 * time.Minute
	// DefaultIncrementalPages bounds one online incremental_vacuum step
	// (4 KiB pages → 8 MiB per write transaction); DefaultIncrementalSteps
	// bounds the steps per pass.
	DefaultIncrementalPages = 2048
	DefaultIncrementalSteps = 64
	// DefaultOfflineVacuumMinFree is the free-page floor below which the
	// offline conversion is not worth a boot delay.
	DefaultOfflineVacuumMinFree = 32 << 20
	// DefaultOfflineVacuumTimeout bounds the offline VACUUM (it runs in
	// the pre-spawn window, so it delays opencode's start by at most this).
	DefaultOfflineVacuumTimeout = 45 * time.Second
)

// ErrBusy refuses a pass while another is running.
var ErrBusy = errors.New("ocstorage: a storage pass is already running")

// Config configures an Engine.
type Config struct {
	// DataDir is opencode's data dir ($XDG_DATA_HOME/opencode).
	DataDir string
	// OutputMaxAge ages out shell/ and tool-output/ files (<=0: default).
	OutputMaxAge time.Duration
	// SnapshotGrace protects snapshot repos written within it (<=0: default).
	SnapshotGrace time.Duration
	// Now is the clock (tests).
	Now func() time.Time
	// FilesOpen reports whether any process holds one of paths open.
	// nil = the /proc fd scan (ProcHoldsOpen).
	FilesOpen func(paths []string) bool
	// FreeBytes reports free bytes on the filesystem holding path. nil =
	// statfs.
	FreeBytes func(path string) int64
	// IncrementalPages / IncrementalSteps bound one online DB pass.
	IncrementalPages int
	IncrementalSteps int
	// OfflineVacuumMinFree / OfflineVacuumTimeout bound the offline pass.
	OfflineVacuumMinFree int64
	OfflineVacuumTimeout time.Duration
	// OfflineVacuumMaxBytes skips the offline conversion for a db (+wal)
	// larger than this (<=0: DefaultOfflineVacuumMaxBytes).
	OfflineVacuumMaxBytes int64
}

// Engine runs report and GC passes. Safe for concurrent use; passes
// are serialized (a concurrent pass gets ErrBusy).
type Engine struct {
	cfg Config
	mu  sync.Mutex
	// convertFailed remembers db files whose offline conversion VACUUM
	// failed (timeout, I/O) in this process: the pre-spawn window runs
	// before EVERY spawn, and a VACUUM that cannot finish must not
	// delay each restart by its full timeout. Guarded by mu.
	convertFailed map[string]bool
}

// New builds an Engine, filling defaults.
func New(cfg Config) *Engine {
	if cfg.OutputMaxAge <= 0 {
		cfg.OutputMaxAge = DefaultOutputMaxAge
	}
	if cfg.SnapshotGrace <= 0 {
		cfg.SnapshotGrace = DefaultSnapshotGrace
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.FilesOpen == nil {
		cfg.FilesOpen = ProcHoldsOpen
	}
	if cfg.FreeBytes == nil {
		cfg.FreeBytes = statfsFree
	}
	if cfg.IncrementalPages <= 0 {
		cfg.IncrementalPages = DefaultIncrementalPages
	}
	if cfg.IncrementalSteps <= 0 {
		cfg.IncrementalSteps = DefaultIncrementalSteps
	}
	if cfg.OfflineVacuumMinFree <= 0 {
		cfg.OfflineVacuumMinFree = DefaultOfflineVacuumMinFree
	}
	if cfg.OfflineVacuumTimeout <= 0 {
		cfg.OfflineVacuumTimeout = DefaultOfflineVacuumTimeout
	}
	if cfg.OfflineVacuumMaxBytes <= 0 {
		cfg.OfflineVacuumMaxBytes = DefaultOfflineVacuumMaxBytes
	}
	return &Engine{cfg: cfg, convertFailed: map[string]bool{}}
}

// DataDir is the configured data dir.
func (e *Engine) DataDir() string { return e.cfg.DataDir }

// Category is one size bucket.
type Category struct {
	Bytes int64 `json:"bytes"`
	Files int64 `json:"files"`
}

// SnapshotReport summarizes snapshot/.
type SnapshotReport struct {
	Projects int `json:"projects"`
	Repos    int `json:"repos"`
	// Orphan* are only meaningful when SessionsKnown (the DB was read).
	SessionsKnown bool  `json:"sessions_known"`
	OrphanRepos   int   `json:"orphan_repos"`
	OrphanBytes   int64 `json:"orphan_bytes"`
}

// DBReport describes one opencode*.db file. Names and sizes only.
type DBReport struct {
	Name          string `json:"name"`
	Bytes         int64  `json:"bytes"`
	WALBytes      int64  `json:"wal_bytes"`
	SHMBytes      int64  `json:"shm_bytes"`
	PageSize      int64  `json:"page_size,omitempty"`
	PageCount     int64  `json:"page_count,omitempty"`
	FreelistPages int64  `json:"freelist_pages,omitempty"`
	FreelistBytes int64  `json:"freelist_bytes,omitempty"`
	AutoVacuum    string `json:"auto_vacuum,omitempty"` // none | full | incremental
	Sessions      int64  `json:"sessions"`
	Schema        string `json:"schema,omitempty"` // v2 | v1 | unknown
	Error         string `json:"error,omitempty"`
}

// OutputReport summarizes the shell/ + tool-output/ age-out.
type OutputReport struct {
	MaxAgeHours  float64 `json:"max_age_hours"`
	ExpiredFiles int64   `json:"expired_files"`
	ExpiredBytes int64   `json:"expired_bytes"`
}

// Report is a storage report. It never carries file contents.
type Report struct {
	DataDir    string              `json:"data_dir"`
	Present    bool                `json:"present"`
	TotalBytes int64               `json:"total_bytes"`
	Categories map[string]Category `json:"categories"`
	Snapshot   SnapshotReport      `json:"snapshot"`
	Databases  []DBReport          `json:"databases"`
	Outputs    OutputReport        `json:"outputs"`
	Errors     []string            `json:"errors,omitempty"`
}

// GCOptions selects what one pass may do.
type GCOptions struct {
	// Trigger labels the pass (periodic | session_delete | manual | pre_spawn).
	Trigger string
	// Offline: the caller guarantees opencode is not running (the
	// supervisor's pre-spawn window). Enables the one-time conversion
	// VACUUM (still refused when any process holds the DB open).
	Offline bool
	// SkipDB / SkipOutputs restrict the pass (the session-delete hook
	// runs snapshots only).
	SkipDB      bool
	SkipOutputs bool
	// HarnessBusy: the caller observed busy sessions — online DB work
	// is skipped (it takes the write lock).
	HarnessBusy bool
}

// DBGC is the DB outcome of one pass.
type DBGC struct {
	Name       string `json:"name"`
	Action     string `json:"action"` // none | incremental_vacuum | vacuum | deferred_offline | skipped_busy | skipped_open | skipped_disk | skipped_size | skipped_previous_failure | error
	BytesFreed int64  `json:"bytes_freed"`
	Detail     string `json:"detail,omitempty"`
}

// GCResult is one pass's outcome.
type GCResult struct {
	Trigger              string           `json:"trigger"`
	BytesFreed           int64            `json:"bytes_freed"`
	FreedByCategory      map[string]int64 `json:"freed_by_category"`
	SnapshotReposRemoved int              `json:"snapshot_repos_removed"`
	SnapshotSkipped      string           `json:"snapshot_skipped,omitempty"`
	OutputFilesRemoved   int64            `json:"output_files_removed"`
	Databases            []DBGC           `json:"databases"`
	DurationMillis       int64            `json:"duration_ms"`
	Errors               []string         `json:"errors,omitempty"`
}

// Report measures the data dir. Read-only.
func (e *Engine) Report(ctx context.Context) (Report, error) {
	if !e.mu.TryLock() {
		return Report{}, ErrBusy
	}
	defer e.mu.Unlock()
	return e.report(ctx), nil
}

func (e *Engine) report(ctx context.Context) Report {
	r := Report{DataDir: e.cfg.DataDir, Categories: map[string]Category{}, Databases: []DBReport{}}
	r.Outputs.MaxAgeHours = e.cfg.OutputMaxAge.Hours()
	for _, c := range Categories {
		r.Categories[c] = Category{}
	}
	st, err := os.Stat(e.cfg.DataDir)
	if err != nil || !st.IsDir() {
		return r
	}
	r.Present = true
	entries, err := os.ReadDir(e.cfg.DataDir)
	if err != nil {
		r.Errors = append(r.Errors, "read data dir: "+err.Error())
		return r
	}
	for _, ent := range entries {
		if ctx.Err() != nil {
			r.Errors = append(r.Errors, ctx.Err().Error())
			break
		}
		cat := categorize(ent.Name())
		b, n := treeSize(filepath.Join(e.cfg.DataDir, ent.Name()))
		c := r.Categories[cat]
		c.Bytes += b
		c.Files += n
		r.Categories[cat] = c
		r.TotalBytes += b
	}
	ks, kerr := e.keepSet(ctx)
	r.Databases = ks.dbs
	if kerr != nil {
		r.Errors = append(r.Errors, kerr.Error())
	}
	repos := e.snapshotRepos()
	projects := map[string]bool{}
	r.Snapshot.SessionsKnown = kerr == nil
	now := e.cfg.Now()
	for _, rp := range repos {
		projects[rp.project] = true
		r.Snapshot.Repos++
		if kerr == nil && !ks.keeps(rp.worktreeHash) && now.Sub(rp.lastWrite) >= e.cfg.SnapshotGrace {
			r.Snapshot.OrphanRepos++
			b, _ := treeSize(rp.dir)
			r.Snapshot.OrphanBytes += b
		}
	}
	r.Snapshot.Projects = len(projects)
	cutoff := now.Add(-e.cfg.OutputMaxAge)
	for _, d := range outputDirs {
		_ = walkExpired(filepath.Join(e.cfg.DataDir, d), cutoff, func(_ string, size int64) {
			r.Outputs.ExpiredFiles++
			r.Outputs.ExpiredBytes += size
		})
	}
	return r
}

// GC runs one pass.
func (e *Engine) GC(ctx context.Context, opts GCOptions) (GCResult, error) {
	if !e.mu.TryLock() {
		return GCResult{}, ErrBusy
	}
	defer e.mu.Unlock()
	start := time.Now()
	res := GCResult{Trigger: opts.Trigger, FreedByCategory: map[string]int64{}, Databases: []DBGC{}}
	if st, err := os.Stat(e.cfg.DataDir); err != nil || !st.IsDir() {
		res.SnapshotSkipped = "no data dir"
		return res, nil
	}
	e.gcSnapshots(ctx, &res)
	if !opts.SkipOutputs {
		e.gcOutputs(ctx, &res)
	}
	if !opts.SkipDB {
		e.gcDatabases(ctx, opts, &res)
	}
	for _, v := range res.FreedByCategory {
		res.BytesFreed += v
	}
	res.DurationMillis = time.Since(start).Milliseconds()
	return res, nil
}

// categorize maps a top-level data-dir entry name onto a category.
func categorize(name string) string {
	switch {
	case name == "snapshot":
		return CatSnapshot
	case name == "shell":
		return CatShell
	case name == "tool-output":
		return CatToolOutput
	case name == "log":
		return CatLog
	case isDBName(name):
		return CatDatabase
	case isDBSidecarName(name):
		return CatDatabaseWA
	}
	return CatOther
}

// isDBName matches opencode*.db (the 2.x opencode.db, V1's
// opencode-<channel>.db, the 2.x migration source opencode-next.db).
func isDBName(name string) bool {
	return strings.HasPrefix(name, "opencode") && strings.HasSuffix(name, ".db")
}

func isDBSidecarName(name string) bool {
	for _, s := range []string{"-wal", "-shm", "-journal"} {
		if strings.HasSuffix(name, s) && isDBName(strings.TrimSuffix(name, s)) {
			return true
		}
	}
	return false
}

// treeSize sums regular-file sizes under p (symlinks are not followed
// and count zero — auth.json is a symlink into tmpfs).
func treeSize(p string) (bytes, files int64) {
	_ = filepath.WalkDir(p, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil //nolint:nilerr // best-effort measurement
		}
		if d.Type().IsRegular() {
			if info, ierr := d.Info(); ierr == nil {
				bytes += info.Size()
				files++
			}
		}
		return nil
	})
	return bytes, files
}
