// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package ocstorage

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var old = time.Now().Add(-48 * time.Hour)

// fixture is a scratch opencode data dir.
type fixture struct {
	t    *testing.T
	data string
	db   *sql.DB
}

func newFixture(t *testing.T, schema string) *fixture {
	t.Helper()
	data := filepath.Join(t.TempDir(), "opencode")
	require.NoError(t, os.MkdirAll(data, 0o700))
	f := &fixture{t: t, data: data}
	if schema == "" {
		return f
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(data, "opencode.db"))
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	stmts := []string{"PRAGMA journal_mode=WAL"}
	switch schema {
	case "v2":
		stmts = append(stmts,
			"CREATE TABLE project (id text PRIMARY KEY, worktree text NOT NULL, sandboxes text NOT NULL)",
			"CREATE TABLE session_v2 (id text PRIMARY KEY, project_id text NOT NULL, directory text NOT NULL, title text)",
			"CREATE TABLE worktree (project_id text NOT NULL, directory text NOT NULL)",
			"CREATE TABLE credential (id text PRIMARY KEY, secret text)")
	case "v1":
		stmts = append(stmts,
			"CREATE TABLE project (id text PRIMARY KEY, worktree text NOT NULL, sandboxes text NOT NULL)",
			"CREATE TABLE session (id text PRIMARY KEY, project_id text NOT NULL, directory text NOT NULL, title text)")
	case "unknown":
		stmts = append(stmts, "CREATE TABLE kv (k text, v text)")
	}
	for _, s := range stmts {
		_, err := db.Exec(s)
		require.NoError(t, err, s)
	}
	f.db = db
	return f
}

func (f *fixture) exec(q string, args ...any) {
	f.t.Helper()
	_, err := f.db.Exec(q, args...)
	require.NoError(f.t, err, q)
}

// repo creates snapshot/<project>/<sha1(worktree)> with an index, aged.
func (f *fixture) repo(project, worktree string, mtime time.Time) string {
	f.t.Helper()
	dir := filepath.Join(f.data, "snapshot", project, WorktreeHash(worktree))
	require.NoError(f.t, os.MkdirAll(filepath.Join(dir, "objects", "pack"), 0o700))
	require.NoError(f.t, os.WriteFile(filepath.Join(dir, "objects", "pack", "pack-1.pack"), make([]byte, 4096), 0o600))
	require.NoError(f.t, os.WriteFile(filepath.Join(dir, "index"), []byte("idx"), 0o600))
	require.NoError(f.t, os.WriteFile(filepath.Join(dir, "HEAD"), []byte("ref"), 0o600))
	for _, p := range []string{filepath.Join(dir, "objects", "pack", "pack-1.pack"), filepath.Join(dir, "objects", "pack"),
		filepath.Join(dir, "index"), filepath.Join(dir, "HEAD"), filepath.Join(dir, "objects"), dir} {
		require.NoError(f.t, os.Chtimes(p, mtime, mtime))
	}
	return dir
}

func (f *fixture) engine() *Engine {
	return New(Config{DataDir: f.data, FilesOpen: func([]string) bool { return false }})
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func TestGC_PrunesOrphanSnapshotsKeepsLive(t *testing.T) {
	f := newFixture(t, "v2")
	ws := t.TempDir()
	liveRepo := filepath.Join(ws, "repo")
	require.NoError(t, os.MkdirAll(filepath.Join(liveRepo, "pkg"), 0o700))
	f.exec("INSERT INTO project VALUES ('p1', ?, '[]')", liveRepo)
	// A live session in a SUBDIRECTORY of the worktree: the repo is keyed
	// by the git toplevel, an ancestor of the session directory.
	f.exec("INSERT INTO session_v2 VALUES ('ses_live', 'p1', ?, 't')", filepath.Join(liveRepo, "pkg"))

	keep := f.repo("p1", liveRepo, old)
	gone := f.repo("p1", filepath.Join(ws, "removed-worktree"), old)
	goneProject := f.repo("p2", filepath.Join(ws, "other"), old)
	foreign := filepath.Join(f.data, "snapshot", "p1", "not-a-hash")
	require.NoError(t, os.MkdirAll(foreign, 0o700))

	rep, err := f.engine().Report(context.Background())
	require.NoError(t, err)
	assert.True(t, rep.Snapshot.SessionsKnown)
	assert.Equal(t, 3, rep.Snapshot.Repos)
	assert.Equal(t, 2, rep.Snapshot.OrphanRepos)

	res, err := f.engine().GC(context.Background(), GCOptions{Trigger: "test"})
	require.NoError(t, err)
	assert.Empty(t, res.SnapshotSkipped)
	assert.Equal(t, 2, res.SnapshotReposRemoved)
	assert.True(t, exists(keep), "the live session's snapshot repo must survive")
	assert.False(t, exists(gone))
	assert.False(t, exists(goneProject))
	assert.False(t, exists(filepath.Dir(goneProject)), "an emptied project dir is removed")
	assert.True(t, exists(foreign), "entries without the <project>/<sha1> shape are never touched")
	assert.Positive(t, res.FreedByCategory[CatSnapshot])
	assert.Equal(t, res.FreedByCategory[CatSnapshot], res.BytesFreed)
}

func TestGC_SessionDeleteReleasesItsSnapshot(t *testing.T) {
	f := newFixture(t, "v2")
	wt := filepath.Join(t.TempDir(), "wt")
	f.exec("INSERT INTO project VALUES ('p1', '/elsewhere/main', '[]')")
	f.exec("INSERT INTO session_v2 VALUES ('ses_a', 'p1', ?, 't')", wt)
	f.exec("INSERT INTO session_v2 VALUES ('ses_b', 'p1', ?, 't')", wt)
	dir := f.repo("p1", wt, old)

	res, err := f.engine().GC(context.Background(), GCOptions{Trigger: "session_delete", SkipDB: true, SkipOutputs: true})
	require.NoError(t, err)
	assert.Zero(t, res.SnapshotReposRemoved)
	assert.True(t, exists(dir))

	f.exec("DELETE FROM session_v2 WHERE id='ses_a'")
	_, err = f.engine().GC(context.Background(), GCOptions{Trigger: "session_delete"})
	require.NoError(t, err)
	assert.True(t, exists(dir), "ses_b still lives in that worktree")

	f.exec("DELETE FROM session_v2 WHERE id='ses_b'")
	res, err = f.engine().GC(context.Background(), GCOptions{Trigger: "session_delete"})
	require.NoError(t, err)
	assert.Equal(t, 1, res.SnapshotReposRemoved)
	assert.False(t, exists(dir), "the last session's delete releases the worktree's snapshot")
}

// The snapshot key is the SESSION's git toplevel (proven against the
// real binary: a linked worktree's session gets its own repo). Project
// rows (worktree, sandboxes, the worktree table) are NOT keep-roots: a
// project that lives on in one worktree must not pin the repos of its
// removed worktrees forever.
func TestGC_ProjectRowsDoNotPinRemovedWorktrees(t *testing.T) {
	f := newFixture(t, "v2")
	f.exec("INSERT INTO project VALUES ('p1', '/main', '[\"/sandbox-a\"]')")
	f.exec("INSERT INTO worktree VALUES ('p1', '/linked')")
	f.exec("INSERT INTO session_v2 VALUES ('s', 'p1', '/main/sub', 't')")
	main := f.repo("p1", "/main", old)
	linked := f.repo("p1", "/linked", old)
	res, err := f.engine().GC(context.Background(), GCOptions{})
	require.NoError(t, err)
	assert.Equal(t, 1, res.SnapshotReposRemoved)
	assert.True(t, exists(main))
	assert.False(t, exists(linked))
}

func TestGC_GraceKeepsRecentlyWrittenOrphan(t *testing.T) {
	f := newFixture(t, "v2")
	fresh := f.repo("p1", "/gone", time.Now())
	res, err := f.engine().GC(context.Background(), GCOptions{})
	require.NoError(t, err)
	assert.Zero(t, res.SnapshotReposRemoved)
	assert.True(t, exists(fresh))
}

func TestGC_FailsClosedWithoutReadableSessions(t *testing.T) {
	for _, tc := range []struct{ name, schema string }{
		{"no db", ""}, {"unknown schema", "unknown"}, {"corrupt db", "corrupt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			schema := tc.schema
			if schema == "corrupt" {
				schema = ""
			}
			f := newFixture(t, schema)
			if tc.schema == "corrupt" {
				require.NoError(t, os.WriteFile(filepath.Join(f.data, "opencode.db"), []byte("not a database at all, just bytes padding padding padding padding padding padding padding"), 0o600))
			}
			dir := f.repo("p1", "/gone", old)
			res, err := f.engine().GC(context.Background(), GCOptions{SkipDB: true})
			require.NoError(t, err)
			assert.NotEmpty(t, res.SnapshotSkipped)
			assert.True(t, exists(dir), "unknown sessions: nothing is removed")
		})
	}
}

func TestGC_V1SchemaSupported(t *testing.T) {
	f := newFixture(t, "v1")
	f.exec("INSERT INTO project VALUES ('p1', '/main', '[]')")
	f.exec("INSERT INTO session VALUES ('s', 'p1', '/main', 't')")
	live := f.repo("p1", "/main", old)
	gone := f.repo("p1", "/gone", old)
	res, err := f.engine().GC(context.Background(), GCOptions{SkipDB: true})
	require.NoError(t, err)
	assert.Equal(t, 1, res.SnapshotReposRemoved)
	assert.True(t, exists(live))
	assert.False(t, exists(gone))
}

func TestGC_AgesOutShellAndToolOutput(t *testing.T) {
	f := newFixture(t, "v2")
	write := func(rel string, mt time.Time) string {
		p := filepath.Join(f.data, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o700))
		require.NoError(t, os.WriteFile(p, []byte("output"), 0o600))
		require.NoError(t, os.Chtimes(p, mt, mt))
		return p
	}
	oldShell := write("shell/proj/sh_1.out", time.Now().Add(-8*24*time.Hour))
	newShell := write("shell/proj/sh_2.out", time.Now().Add(-time.Hour))
	oldTool := write("tool-output/tool_0123456789abXYZ", time.Now().Add(-30*24*time.Hour))
	newTool := write("tool-output/tool_0123456789abNEW", time.Now())
	oldLog := write("log/opencode.log", time.Now().Add(-30*24*time.Hour))
	target := write("elsewhere.txt", time.Now().Add(-30*24*time.Hour))
	link := filepath.Join(f.data, "tool-output", "link")
	require.NoError(t, os.Symlink(target, link))

	res, err := f.engine().GC(context.Background(), GCOptions{SkipDB: true})
	require.NoError(t, err)
	assert.EqualValues(t, 2, res.OutputFilesRemoved)
	assert.False(t, exists(oldShell))
	assert.False(t, exists(oldTool))
	assert.True(t, exists(newShell) && exists(newTool))
	assert.True(t, exists(oldLog), "log/ is outside the age-out")
	assert.True(t, exists(target), "symlinks are never followed")
	assert.True(t, exists(filepath.Join(f.data, "shell", "proj")), "directories are never removed")
	assert.EqualValues(t, 6, res.FreedByCategory[CatShell])
	assert.EqualValues(t, 6, res.FreedByCategory[CatToolOutput])

	// configurable age
	short := New(Config{DataDir: f.data, OutputMaxAge: time.Minute, FilesOpen: func([]string) bool { return false }})
	res, err = short.GC(context.Background(), GCOptions{SkipDB: true})
	require.NoError(t, err)
	assert.EqualValues(t, 1, res.OutputFilesRemoved, "the hour-old shell file ages out under a 1m bound")
}

// bloat inserts n rows of ~4 KiB and deletes them, leaving free pages.
func bloat(t *testing.T, f *fixture, n int) {
	t.Helper()
	pad := strings.Repeat("x", 4000)
	for i := 0; i < n; i++ {
		f.exec("INSERT INTO session_v2 VALUES (?, 'p', '/d', ?)", fmt.Sprintf("ses_bloat_%d", i), pad)
	}
	f.exec("DELETE FROM session_v2 WHERE id LIKE 'ses_bloat_%'")
	f.exec("PRAGMA wal_checkpoint(TRUNCATE)")
}

func TestGC_DatabaseOnlineDefersOfflineConverts(t *testing.T) {
	f := newFixture(t, "v2")
	f.exec("INSERT INTO session_v2 VALUES ('keep', 'p', '/d', 't')")
	bloat(t, f, 2000)
	dbPath := filepath.Join(f.data, "opencode.db")
	before := fileSize(dbPath)
	require.Greater(t, before, int64(4<<20))

	eng := f.engine()
	// Online on auto_vacuum=none: never VACUUM, defer to the offline window.
	res, err := eng.GC(context.Background(), GCOptions{SkipOutputs: true})
	require.NoError(t, err)
	require.Len(t, res.Databases, 1)
	assert.Equal(t, "deferred_offline", res.Databases[0].Action)
	assert.Equal(t, before, fileSize(dbPath))

	// Busy harness: no online DB work at all.
	res, err = eng.GC(context.Background(), GCOptions{HarnessBusy: true})
	require.NoError(t, err)
	assert.Equal(t, "skipped_busy", res.Databases[0].Action)

	// Offline but a process holds the file open: refused.
	held := New(Config{DataDir: f.data, FilesOpen: func([]string) bool { return true }})
	res, err = held.GC(context.Background(), GCOptions{Offline: true})
	require.NoError(t, err)
	assert.Equal(t, "skipped_open", res.Databases[0].Action)
	assert.Equal(t, before, fileSize(dbPath))

	// Offline and unheld: the one-time conversion.
	require.NoError(t, f.db.Close())
	res, err = eng.GC(context.Background(), GCOptions{Offline: true})
	require.NoError(t, err)
	assert.Equal(t, "vacuum", res.Databases[0].Action, res.Databases[0].Detail)
	after := fileSize(dbPath)
	assert.Less(t, after, before/4, "the DB shrinks after deletes (before %d after %d)", before, after)
	assert.Positive(t, res.BytesFreed)

	// The row that was not deleted survives; auto_vacuum is now incremental.
	db, err := sql.Open("sqlite", "file:"+dbPath)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	var n int
	require.NoError(t, db.QueryRow("SELECT COUNT(*) FROM session_v2 WHERE id='keep'").Scan(&n))
	assert.Equal(t, 1, n)
	var av int
	require.NoError(t, db.QueryRow("PRAGMA auto_vacuum").Scan(&av))
	assert.Equal(t, 2, av)
	f.db = db

	// Subsequent deletes are reclaimed ONLINE by incremental_vacuum.
	bloat(t, f, 2000)
	grown := fileSize(dbPath)
	res, err = eng.GC(context.Background(), GCOptions{SkipOutputs: true})
	require.NoError(t, err)
	assert.Equal(t, "incremental_vacuum", res.Databases[0].Action, res.Databases[0].Detail)
	_, _ = db.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
	assert.Less(t, fileSize(dbPath), grown/4, "online incremental vacuum returns the freed pages")
}

// The offline conversion's resource guards (review r0
// offline-vacuum-guard-untested): a VACUUM writes a full copy of the
// file, so it is refused on a db (+wal) above the size bound and on a
// filesystem without 2x + 64 MiB free — and neither refusal touches the
// file. The exact boundaries pass, pinning the comparisons' direction.
func TestGC_OfflineConvertResourceGuards(t *testing.T) {
	f := newFixture(t, "v2")
	f.exec("INSERT INTO session_v2 VALUES ('keep', 'p', '/d', 't')")
	bloat(t, f, 2000)
	require.NoError(t, f.db.Close())
	dbPath := filepath.Join(f.data, "opencode.db")
	size := fileSize(dbPath) + fileSize(dbPath+"-wal")
	require.Greater(t, size, int64(4<<20))
	need := offlineVacuumFreeNeeded(size)
	assert.Equal(t, 2*size+(64<<20), need)

	notHeld := func([]string) bool { return false }
	engine := func(maxBytes, free int64) *Engine {
		return New(Config{
			DataDir:               f.data,
			FilesOpen:             notHeld,
			OfflineVacuumMaxBytes: maxBytes,
			FreeBytes: func(p string) int64 {
				assert.Equal(t, f.data, p, "free space is measured on the db's filesystem")
				return free
			},
		})
	}
	autoVacuum := func() int {
		db, err := sql.Open("sqlite", "file:"+dbPath)
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		var av int
		require.NoError(t, db.QueryRow("PRAGMA auto_vacuum").Scan(&av))
		return av
	}

	for _, tc := range []struct {
		name     string
		maxBytes int64
		free     int64
		want     string
	}{
		{"full disk", 1 << 40, 0, "skipped_disk"},
		{"one byte short of 2x+slack", 1 << 40, need - 1, "skipped_disk"},
		{"db one byte over the size bound", size - 1, 1 << 50, "skipped_size"},
		{"size bound checked before disk", size - 1, 0, "skipped_size"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := engine(tc.maxBytes, tc.free).GC(context.Background(), GCOptions{Offline: true, SkipOutputs: true})
			require.NoError(t, err)
			require.Len(t, res.Databases, 1)
			assert.Equal(t, tc.want, res.Databases[0].Action, res.Databases[0].Detail)
			assert.Equal(t, size, fileSize(dbPath)+fileSize(dbPath+"-wal"), "a refused conversion leaves the file untouched")
			assert.Equal(t, 0, autoVacuum(), "a refused conversion never switches auto_vacuum")
		})
	}

	// The defaults fill an unset bound (the zero Config is not "no limit").
	assert.EqualValues(t, DefaultOfflineVacuumMaxBytes, New(Config{DataDir: f.data}).cfg.OfflineVacuumMaxBytes)

	// Exactly at both bounds: the conversion runs.
	res, err := engine(size, need).GC(context.Background(), GCOptions{Offline: true, SkipOutputs: true})
	require.NoError(t, err)
	assert.Equal(t, "vacuum", res.Databases[0].Action, res.Databases[0].Detail)
	assert.Less(t, fileSize(dbPath), size/4)
	assert.Equal(t, 2, autoVacuum())
}

func TestReport_ShapeHasSizesNoContents(t *testing.T) {
	f := newFixture(t, "v2")
	f.exec("INSERT INTO credential VALUES ('c1', 'sk-live-SECRET-VALUE')")
	f.exec("INSERT INTO session_v2 VALUES ('s', 'p', '/d', 'my private title')")
	require.NoError(t, os.MkdirAll(filepath.Join(f.data, "shell", "x"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(f.data, "shell", "x", "sh_1.out"), []byte("SHELL-CONTENT"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(f.data, "repos.bin"), []byte("zz"), 0o600))
	require.NoError(t, os.Symlink("/nonexistent/auth.json", filepath.Join(f.data, "auth.json")))

	rep, err := f.engine().Report(context.Background())
	require.NoError(t, err)
	raw, err := json.Marshal(rep)
	require.NoError(t, err)
	s := string(raw)
	for _, c := range Categories {
		assert.Contains(t, rep.Categories, c)
	}
	assert.EqualValues(t, 13, rep.Categories[CatShell].Bytes)
	assert.EqualValues(t, 2, rep.Categories[CatOther].Bytes)
	assert.Positive(t, rep.Categories[CatDatabase].Bytes)
	require.Len(t, rep.Databases, 1)
	assert.Equal(t, "opencode.db", rep.Databases[0].Name)
	assert.Equal(t, "v2", rep.Databases[0].Schema)
	assert.EqualValues(t, 1, rep.Databases[0].Sessions)
	assert.Equal(t, "none", rep.Databases[0].AutoVacuum)
	for _, leak := range []string{"SECRET", "private title", "SHELL-CONTENT", "/d"} {
		assert.NotContains(t, s, leak, "the report must carry no contents")
	}
}

func TestEngine_SerializesPasses(t *testing.T) {
	f := newFixture(t, "v2")
	eng := f.engine()
	eng.mu.Lock()
	_, err := eng.GC(context.Background(), GCOptions{})
	assert.ErrorIs(t, err, ErrBusy)
	_, err = eng.Report(context.Background())
	assert.ErrorIs(t, err, ErrBusy)
	eng.mu.Unlock()
}

func TestGC_MissingDataDirIsNoop(t *testing.T) {
	eng := New(Config{DataDir: filepath.Join(t.TempDir(), "nope")})
	res, err := eng.GC(context.Background(), GCOptions{})
	require.NoError(t, err)
	assert.Zero(t, res.BytesFreed)
	rep, err := eng.Report(context.Background())
	require.NoError(t, err)
	assert.False(t, rep.Present)
}

func TestProcHoldsOpen(t *testing.T) {
	p := filepath.Join(t.TempDir(), "opencode.db")
	require.NoError(t, os.WriteFile(p, []byte("x"), 0o600))
	assert.False(t, ProcHoldsOpen([]string{p, p + "-wal"}))
	cmd := exec.Command("sh", "-c", "exec 3<\"$1\"; echo ready; sleep 30", "sh", p)
	out, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	buf := make([]byte, 6)
	_, err = out.Read(buf)
	require.NoError(t, err)
	assert.True(t, ProcHoldsOpen([]string{p}), "a child holding the db open is detected")
}

// A conversion VACUUM that fails (here: an expired context) is not
// retried by later offline passes in the same process — the pre-spawn
// window must not pay its timeout before every restart.
func TestGC_FailedOfflineConversionNotRetried(t *testing.T) {
	f := newFixture(t, "v2")
	bloat(t, f, 200)
	require.NoError(t, f.db.Close())
	eng := New(Config{DataDir: f.data, FilesOpen: func([]string) bool { return false }, OfflineVacuumTimeout: time.Nanosecond})
	res, err := eng.GC(context.Background(), GCOptions{Offline: true, SkipOutputs: true})
	require.NoError(t, err)
	require.Len(t, res.Databases, 1)
	require.Equal(t, "error", res.Databases[0].Action, res.Databases[0].Detail)
	res, err = eng.GC(context.Background(), GCOptions{Offline: true, SkipOutputs: true})
	require.NoError(t, err)
	assert.Equal(t, "skipped_previous_failure", res.Databases[0].Action)
}
