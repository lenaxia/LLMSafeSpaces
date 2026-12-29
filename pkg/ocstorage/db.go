// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package ocstorage

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"

	_ "modernc.org/sqlite" // pure-Go SQLite (agentd is CGO_ENABLED=0)
)

// DefaultOfflineVacuumMaxBytes skips the offline conversion for DBs a
// bounded VACUUM could not finish (it would retry, and time out, on
// every spawn).
const DefaultOfflineVacuumMaxBytes = 2 << 30

// openDB opens an EXISTING db file (mode=rw never creates). The
// connection sets only busy_timeout; journal_mode=WAL is persistent in
// the file (opencode set it).
func openDB(path string, busyMillis int) (*sql.DB, error) {
	if st, err := os.Stat(path); err != nil || !st.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file")
	}
	db, err := sql.Open("sqlite", "file:"+path+"?mode=rw&_pragma=busy_timeout("+strconv.Itoa(busyMillis)+")")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

func pragmaInt(ctx context.Context, db *sql.DB, name string) (int64, error) {
	var v int64
	err := db.QueryRowContext(ctx, "PRAGMA "+name).Scan(&v)
	return v, err
}

func autoVacuumName(v int64) string {
	switch v {
	case 0:
		return "none"
	case 1:
		return "full"
	case 2:
		return "incremental"
	}
	return "unknown"
}

// fillPageStats reads the page geometry into rep.
func fillPageStats(ctx context.Context, db *sql.DB, rep *DBReport) error {
	var err error
	if rep.PageSize, err = pragmaInt(ctx, db, "page_size"); err != nil {
		return err
	}
	if rep.PageCount, err = pragmaInt(ctx, db, "page_count"); err != nil {
		return err
	}
	if rep.FreelistPages, err = pragmaInt(ctx, db, "freelist_count"); err != nil {
		return err
	}
	av, err := pragmaInt(ctx, db, "auto_vacuum")
	if err != nil {
		return err
	}
	rep.AutoVacuum = autoVacuumName(av)
	rep.FreelistBytes = rep.FreelistPages * rep.PageSize
	return nil
}

func fileSize(p string) int64 {
	if st, err := os.Stat(p); err == nil {
		return st.Size()
	}
	return 0
}

func dbSizes(path string, rep *DBReport) {
	rep.Bytes = fileSize(path)
	rep.WALBytes = fileSize(path + "-wal")
	rep.SHMBytes = fileSize(path + "-shm")
}

// readDB reads one db's geometry and the session-directory keep-paths.
// Only directory/path columns and counts are read — never message or
// credential content.
func readDB(ctx context.Context, path string) (DBReport, []string, error) {
	rep := DBReport{Name: filepath.Base(path)}
	dbSizes(path, &rep)
	db, err := openDB(path, 2000)
	if err != nil {
		return rep, nil, err
	}
	defer func() { _ = db.Close() }()
	if err := fillPageStats(ctx, db, &rep); err != nil {
		return rep, nil, err
	}
	tables, err := tableSet(ctx, db)
	if err != nil {
		return rep, nil, err
	}
	sessionTable := ""
	switch {
	case tables["session_v2"]:
		sessionTable, rep.Schema = "session_v2", "v2"
	case tables["session"]:
		sessionTable, rep.Schema = "session", "v1"
	default:
		rep.Schema = "unknown"
		return rep, nil, fmt.Errorf("no session table (unknown schema)")
	}
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+sessionTable).Scan(&rep.Sessions); err != nil {
		return rep, nil, err
	}
	var paths []string
	collect := func(q string) error {
		rows, err := db.QueryContext(ctx, q)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var s sql.NullString
			if err := rows.Scan(&s); err != nil {
				return err
			}
			if s.Valid && s.String != "" {
				paths = append(paths, s.String)
			}
		}
		return rows.Err()
	}
	if err := collect("SELECT DISTINCT directory FROM " + sessionTable); err != nil {
		return rep, nil, err
	}
	return rep, paths, nil
}

func tableSet(ctx context.Context, db *sql.DB) (map[string]bool, error) {
	rows, err := db.QueryContext(ctx, "SELECT name FROM sqlite_master WHERE type='table'")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]bool{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out[n] = true
	}
	return out, rows.Err()
}

// gcDatabases bounds every opencode*.db (see the package doc for the
// online/offline split).
func (e *Engine) gcDatabases(ctx context.Context, opts GCOptions, res *GCResult) {
	ents, err := os.ReadDir(e.cfg.DataDir)
	if err != nil {
		return
	}
	for _, ent := range ents {
		if !isDBName(ent.Name()) || !ent.Type().IsRegular() {
			continue
		}
		path := filepath.Join(e.cfg.DataDir, ent.Name())
		beforeMain, beforeWAL := fileSize(path), fileSize(path+"-wal")
		out := e.gcOneDB(ctx, path, opts)
		out.Name = ent.Name()
		afterMain, afterWAL := fileSize(path), fileSize(path+"-wal")
		if d := beforeMain - afterMain; d > 0 {
			res.FreedByCategory[CatDatabase] += d
			out.BytesFreed += d
		}
		if d := beforeWAL - afterWAL; d > 0 {
			res.FreedByCategory[CatDatabaseWA] += d
			out.BytesFreed += d
		}
		if out.Action == "error" {
			res.Errors = append(res.Errors, ent.Name()+": "+out.Detail)
		}
		res.Databases = append(res.Databases, out)
	}
}

func (e *Engine) gcOneDB(ctx context.Context, path string, opts GCOptions) DBGC {
	if !opts.Offline && opts.HarnessBusy {
		return DBGC{Action: "skipped_busy", Detail: "sessions busy: online DB work takes the write lock"}
	}
	if opts.Offline && e.cfg.FilesOpen([]string{path, path + "-wal", path + "-shm"}) {
		return DBGC{Action: "skipped_open", Detail: "a process holds the database open: never vacuum a live-written file"}
	}
	busy := 1000
	if opts.Offline {
		busy = 0
	}
	db, err := openDB(path, busy)
	if err != nil {
		return DBGC{Action: "error", Detail: err.Error()}
	}
	defer func() { _ = db.Close() }()
	var rep DBReport
	if err := fillPageStats(ctx, db, &rep); err != nil {
		return DBGC{Action: "error", Detail: err.Error()}
	}
	if rep.AutoVacuum != "incremental" {
		if !opts.Offline {
			return DBGC{Action: "deferred_offline", Detail: fmt.Sprintf(
				"auto_vacuum=%s, %d free bytes: the one-time conversion VACUUM runs only while opencode is stopped", rep.AutoVacuum, rep.FreelistBytes)}
		}
		return e.offlineConvert(ctx, db, path, rep)
	}
	if rep.FreelistPages == 0 {
		if opts.Offline {
			_, _ = db.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)")
		}
		return DBGC{Action: "none"}
	}
	steps := 0
	for steps < e.cfg.IncrementalSteps {
		if ctx.Err() != nil {
			break
		}
		if _, err := db.ExecContext(ctx, "PRAGMA incremental_vacuum("+strconv.Itoa(e.cfg.IncrementalPages)+")"); err != nil {
			return DBGC{Action: "incremental_vacuum", Detail: fmt.Sprintf("stopped after %d steps: %v", steps, err)}
		}
		steps++
		free, err := pragmaInt(ctx, db, "freelist_count")
		if err != nil || free == 0 {
			break
		}
	}
	if opts.Offline {
		_, _ = db.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)")
	}
	return DBGC{Action: "incremental_vacuum", Detail: fmt.Sprintf("%d steps of %d pages", steps, e.cfg.IncrementalPages)}
}

// offlineConvert switches the file to auto_vacuum=INCREMENTAL. The
// change only takes effect through a VACUUM, which rewrites the whole
// file — hence offline only, size- and disk-bounded, time-boxed (an
// interrupted VACUUM rolls back).
func (e *Engine) offlineConvert(ctx context.Context, db *sql.DB, path string, rep DBReport) DBGC {
	if e.convertFailed[path] {
		return DBGC{Action: "skipped_previous_failure", Detail: "the conversion VACUUM already failed in this process; not retried before every spawn"}
	}
	size := fileSize(path) + fileSize(path+"-wal")
	if size > e.cfg.OfflineVacuumMaxBytes {
		return DBGC{Action: "skipped_size", Detail: fmt.Sprintf("%d bytes exceeds the bounded offline VACUUM", size)}
	}
	// VACUUM writes a full copy (temp file + WAL): demand 2x + slack.
	if free := e.cfg.FreeBytes(filepath.Dir(path)); free < offlineVacuumFreeNeeded(size) {
		return DBGC{Action: "skipped_disk", Detail: fmt.Sprintf("free %d bytes < 2x db size %d", free, size)}
	}
	vctx, cancel := context.WithTimeout(ctx, e.cfg.OfflineVacuumTimeout)
	defer cancel()
	if _, err := db.ExecContext(vctx, "PRAGMA auto_vacuum=INCREMENTAL"); err != nil {
		e.convertFailed[path] = true
		return DBGC{Action: "error", Detail: "set auto_vacuum: " + err.Error()}
	}
	if _, err := db.ExecContext(vctx, "VACUUM"); err != nil {
		e.convertFailed[path] = true
		return DBGC{Action: "error", Detail: "vacuum: " + err.Error()}
	}
	_, _ = db.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)")
	return DBGC{Action: "vacuum", Detail: fmt.Sprintf("converted auto_vacuum %s→incremental, reclaimed %d free pages", rep.AutoVacuum, rep.FreelistPages)}
}

// offlineVacuumFreeNeeded is the free space the conversion VACUUM
// demands for a db (+wal) of size bytes: a full copy (temp file + WAL),
// so 2x plus 64 MiB slack.
func offlineVacuumFreeNeeded(size int64) int64 { return 2*size + (64 << 20) }

// ProcHoldsOpen reports whether any process (other than this one) has
// one of paths open, by scanning /proc/*/fd. Fails CLOSED: when /proc
// cannot be read it reports true.
func ProcHoldsOpen(paths []string) bool {
	want := map[string]bool{}
	for _, p := range paths {
		want[p] = true
		if r, err := filepath.EvalSymlinks(p); err == nil {
			want[r] = true
		}
	}
	procs, err := os.ReadDir("/proc")
	if err != nil {
		return true
	}
	self := strconv.Itoa(os.Getpid())
	for _, pe := range procs {
		if _, err := strconv.Atoi(pe.Name()); err != nil || pe.Name() == self {
			continue
		}
		fdDir := filepath.Join("/proc", pe.Name(), "fd")
		fds, err := os.ReadDir(fdDir)
		if err != nil {
			continue // exited, or another uid's process (cannot hold our 0600 files open)
		}
		for _, fd := range fds {
			if target, err := os.Readlink(filepath.Join(fdDir, fd.Name())); err == nil && want[target] {
				return true
			}
		}
	}
	return false
}

func statfsFree(path string) int64 {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0
	}
	return int64(st.Bavail) * int64(st.Bsize) //nolint:gosec // G115: bounded by disk size
}
