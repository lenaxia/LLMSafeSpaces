// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/ocstorage"
)

// fakeOCStorage records every GC call.
type fakeOCStorage struct {
	mu     sync.Mutex
	calls  []ocstorage.GCOptions
	rep    ocstorage.Report
	res    ocstorage.GCResult
	err    error
	called chan ocstorage.GCOptions
}

func (f *fakeOCStorage) Report(context.Context) (ocstorage.Report, error) { return f.rep, f.err }
func (f *fakeOCStorage) GC(_ context.Context, o ocstorage.GCOptions) (ocstorage.GCResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, o)
	f.mu.Unlock()
	if f.called != nil {
		f.called <- o
	}
	return f.res, f.err
}

func withOCStorage(t *testing.T, e opencodeStorageEngine) {
	t.Helper()
	prev := opencodeStorage()
	setOpencodeStorageEngine(e)
	t.Cleanup(func() {
		if prev != nil {
			setOpencodeStorageEngine(prev)
		} else {
			liveOpencodeStorage.Store((*opencodeStorageEngine)(nil))
		}
	})
}

// scratchDataDir builds an opencode data dir with a v2 DB holding one
// live session (in liveDir), a live and an orphan snapshot repo, and
// an expired tool-output file.
func scratchDataDir(t *testing.T) (data, liveRepo, orphanRepo string) {
	t.Helper()
	base := t.TempDir()
	data = filepath.Join(base, "opencode")
	require.NoError(t, os.MkdirAll(filepath.Join(data, "tool-output"), 0o700))
	db, err := sql.Open("sqlite", "file:"+filepath.Join(data, "opencode.db"))
	require.NoError(t, err)
	for _, s := range []string{
		"PRAGMA journal_mode=WAL",
		"CREATE TABLE session_v2 (id text PRIMARY KEY, project_id text NOT NULL, directory text NOT NULL)",
		"INSERT INTO session_v2 VALUES ('ses_live', 'p', '/work/live')",
	} {
		_, err := db.Exec(s)
		require.NoError(t, err)
	}
	require.NoError(t, db.Close())
	old := time.Now().Add(-30 * 24 * time.Hour)
	mk := func(wt string) string {
		d := filepath.Join(data, "snapshot", "p", ocstorage.WorktreeHash(wt))
		require.NoError(t, os.MkdirAll(filepath.Join(d, "objects"), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(d, "index"), make([]byte, 1000), 0o600))
		for _, p := range []string{filepath.Join(d, "index"), filepath.Join(d, "objects"), d} {
			require.NoError(t, os.Chtimes(p, old, old))
		}
		return d
	}
	liveRepo, orphanRepo = mk("/work/live"), mk("/work/deleted-worktree")
	f := filepath.Join(data, "tool-output", "tool_0123456789abOLD")
	require.NoError(t, os.WriteFile(f, []byte("x"), 0o600))
	require.NoError(t, os.Chtimes(f, old, old))
	return data, liveRepo, orphanRepo
}

// The MCP tools: catalog shape (names, annotations, empty-object
// schemas) and dispatch through callMCPTool.
func TestMCPWorkspaceStorageTools_CatalogShape(t *testing.T) {
	report, gc := mcpToolByName("workspace_storage_report"), mcpToolByName("workspace_storage_gc")
	require.NotNil(t, report)
	require.NotNil(t, gc)
	require.NotNil(t, report.Annotations)
	assert.True(t, *report.Annotations.ReadOnlyHint, "the report is read-only")
	require.NotNil(t, gc.Annotations)
	assert.False(t, *gc.Annotations.ReadOnlyHint)
	assert.True(t, *gc.Annotations.DestructiveHint, "the GC deletes orphaned data")
	for _, tool := range []*mcpTool{report, gc} {
		schema, ok := tool.InputSchema.(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "object", schema["type"])
		assert.Empty(t, schema["properties"], "%s takes no arguments", tool.Name)
		assert.Contains(t, strings.ToLower(tool.Description), "never", "%s states its no-contents / never-touch guarantee", tool.Name)
	}
}

func TestMCPWorkspaceStorageTools_RealEngineEndToEnd(t *testing.T) {
	data, live, orphan := scratchDataDir(t)
	withOCStorage(t, ocstorage.New(ocstorage.Config{DataDir: data, FilesOpen: func([]string) bool { return false }}))

	out, err := callMCPTool(context.Background(), "pw", "workspace_storage_report", map[string]any{})
	require.NoError(t, err)
	var rep map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &rep))
	assert.Equal(t, true, rep["present"])
	cats, ok := rep["categories"].(map[string]any)
	require.True(t, ok)
	for _, c := range ocstorage.Categories {
		entry, ok := cats[c].(map[string]any)
		require.True(t, ok, "category %s", c)
		assert.Contains(t, entry, "bytes")
		assert.Contains(t, entry, "files")
	}
	snap := rep["snapshot"].(map[string]any)
	assert.EqualValues(t, 2, snap["repos"])
	assert.EqualValues(t, 1, snap["orphan_repos"])
	assert.NotContains(t, out, "/work/live", "the report carries no session paths")

	out, err = callMCPTool(context.Background(), "pw", "workspace_storage_gc", map[string]any{})
	require.NoError(t, err)
	var res map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &res))
	assert.Equal(t, "manual", res["trigger"])
	assert.Positive(t, res["bytes_freed"].(float64))
	assert.EqualValues(t, 1, res["snapshot_repos_removed"])
	assert.EqualValues(t, 1, res["output_files_removed"])
	assert.Contains(t, res, "freed_by_category")
	assert.Contains(t, res, "databases")
	assert.DirExists(t, live)
	assert.NoDirExists(t, orphan)

	// The metric reflects the pass and the post-pass report.
	assert.Positive(t, testutil.ToFloat64(opencodeStorageFreed.WithLabelValues(ocstorage.CatSnapshot)))
	assert.Positive(t, testutil.ToFloat64(opencodeStoragePasses.WithLabelValues("manual", "ok")))
	assert.Positive(t, testutil.ToFloat64(opencodeStorageBytes.WithLabelValues(ocstorage.CatDatabase)))
}

func TestMCPWorkspaceStorageTools_Unwired(t *testing.T) {
	withOCStorage(t, nil)
	liveOpencodeStorage.Store((*opencodeStorageEngine)(nil))
	for _, name := range []string{"workspace_storage_report", "workspace_storage_gc"} {
		_, err := callMCPTool(context.Background(), "pw", name, map[string]any{})
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "unavailable")
	}
}

func TestMCPWorkspaceStorageGC_BusyIsATypedRetry(t *testing.T) {
	withOCStorage(t, &fakeOCStorage{err: ocstorage.ErrBusy})
	_, err := callMCPTool(context.Background(), "pw", "workspace_storage_gc", map[string]any{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "already running")
}

// The socket round trip (sidecar → supervisor): options cross snake_case,
// results survive the map round trip, and an Offline pass can NEVER be
// requested over the wire.
func TestControlSocket_StorageRoundTrip(t *testing.T) {
	srv := newControlSocketServerForTest(t, "127.0.0.1:0")
	go srv.serve()
	fake := &fakeOCStorage{
		rep: ocstorage.Report{DataDir: "/d", Present: true, TotalBytes: 42, Categories: map[string]ocstorage.Category{"snapshot": {Bytes: 40, Files: 2}}, Databases: []ocstorage.DBReport{}},
		res: ocstorage.GCResult{Trigger: "session_delete", BytesFreed: 40, FreedByCategory: map[string]int64{"snapshot": 40}, SnapshotReposRemoved: 1, Databases: []ocstorage.DBGC{{Name: "opencode.db", Action: "deferred_offline"}}},
	}
	srv.ocStorage = fake
	eng := socketOpencodeStorage{client: newControlClient(srv.addr())}

	rep, err := eng.Report(context.Background())
	require.NoError(t, err)
	assert.Equal(t, fake.rep, rep)

	res, err := eng.GC(context.Background(), ocstorage.GCOptions{Trigger: "session_delete", SkipDB: true, SkipOutputs: true, HarnessBusy: true, Offline: true})
	require.NoError(t, err)
	assert.Equal(t, fake.res, res)
	require.Len(t, fake.calls, 1)
	got := fake.calls[0]
	assert.Equal(t, "session_delete", got.Trigger)
	assert.True(t, got.SkipDB && got.SkipOutputs && got.HarnessBusy)
	assert.False(t, got.Offline, "an offline pass is never expressible over the socket")

	// Raw wire: even a hand-written offline param is ignored.
	resp := mustDial(t, srv.addr(), `{"v":1,"id":3,"method":"storage_gc","params":{"trigger":"x","offline":true}}`)
	require.Nil(t, resp["error"])
	assert.False(t, fake.calls[1].Offline)

	// Busy maps onto the typed sentinel.
	fake.err = ocstorage.ErrBusy
	_, err = eng.GC(context.Background(), ocstorage.GCOptions{})
	assert.ErrorIs(t, err, ocstorage.ErrBusy)
}

func TestControlSocket_StorageUnwiredAndBadParams(t *testing.T) {
	srv := newControlSocketServerForTest(t, "127.0.0.1:0")
	go srv.serve()
	for _, m := range []string{"storage_report", "storage_gc"} {
		resp := mustDial(t, srv.addr(), `{"v":1,"id":1,"method":"`+m+`","params":{}}`)
		errObj, ok := resp["error"].(map[string]any)
		require.True(t, ok, m)
		assert.Equal(t, "internal", errObj["code"])
	}
	srv.ocStorage = &fakeOCStorage{}
	resp := mustDial(t, srv.addr(), `{"v":1,"id":1,"method":"storage_gc","params":{"skip_db":"yes"}}`)
	errObj, ok := resp["error"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "bad_request", errObj["code"])
}

// The loop: the periodic pass defers while sessions are busy and runs
// once idle; a session delete triggers a debounced snapshot-only pass;
// a delete burst coalesces.
func TestOpencodeStorageLoop_IdleGateAndDeleteHook(t *testing.T) {
	// drain any stale notification from other tests
	select {
	case <-opencodeSessionDeleted:
	default:
	}
	fake := &fakeOCStorage{called: make(chan ocstorage.GCOptions, 16)}
	var busyMu sync.Mutex
	busy := true
	isBusy := func() bool { busyMu.Lock(); defer busyMu.Unlock(); return busy }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		runOpencodeStorageLoopTimed(ctx, fake, isBusy, 20*time.Millisecond, time.Hour, 20*time.Millisecond, 50*time.Millisecond)
		close(done)
	}()
	t.Cleanup(func() { cancel(); <-done })

	select {
	case o := <-fake.called:
		t.Fatalf("no periodic pass while busy, got %+v", o)
	case <-time.After(150 * time.Millisecond):
	}
	busyMu.Lock()
	busy = false
	busyMu.Unlock()
	select {
	case o := <-fake.called:
		assert.Equal(t, "periodic", o.Trigger)
		assert.False(t, o.SkipDB)
		assert.False(t, o.Offline, "the loop never runs offline passes")
	case <-time.After(2 * time.Second):
		t.Fatal("periodic pass must run once idle")
	}

	busyMu.Lock()
	busy = true // the delete pass is snapshot-only: it does not wait for idle
	busyMu.Unlock()
	for i := 0; i < 5; i++ {
		notifyOpencodeSessionDeleted()
	}
	select {
	case o := <-fake.called:
		assert.Equal(t, "session_delete", o.Trigger)
		assert.True(t, o.SkipDB, "no DB write lock from the delete hook")
		assert.True(t, o.SkipOutputs)
	case <-time.After(2 * time.Second):
		t.Fatal("a session delete must trigger a snapshot pass")
	}
	select {
	case o := <-fake.called:
		t.Fatalf("a delete burst coalesces into one pass, got a second: %+v", o)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestOpencodeStorageLoop_NilEngineReturns(t *testing.T) {
	done := make(chan struct{})
	go func() { runOpencodeStorageLoop(context.Background(), nil, nil); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("no engine: the loop returns at once")
	}
}

// The pre-spawn hook is the ONLY offline pass: it runs the conversion
// VACUUM on an unheld db (opencode stopped) and shrinks it.
func TestOpencodeStoragePreSpawn_OfflineVacuum(t *testing.T) {
	data, _, _ := scratchDataDir(t)
	dbPath := filepath.Join(data, "opencode.db")
	db, err := sql.Open("sqlite", "file:"+dbPath)
	require.NoError(t, err)
	pad := strings.Repeat("y", 4000)
	for i := 0; i < 1500; i++ {
		_, err := db.Exec("INSERT INTO session_v2 VALUES (?, 'p', ?)", "bloat"+strconv.Itoa(i), pad)
		require.NoError(t, err)
	}
	_, err = db.Exec("DELETE FROM session_v2 WHERE id LIKE 'bloat%'")
	require.NoError(t, err)
	_, err = db.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
	require.NoError(t, err)
	require.NoError(t, db.Close())
	before, _ := os.Stat(dbPath)

	prevEnabled, prevEngine := opencodeStoragePreSpawnEnabled, localOpencodeStorage
	t.Cleanup(func() { opencodeStoragePreSpawnEnabled, localOpencodeStorage = prevEnabled, prevEngine })
	opencodeStoragePreSpawnEnabled = true
	eng := ocstorage.New(ocstorage.Config{DataDir: data, FilesOpen: func([]string) bool { return false }})
	localOpencodeStorage = func() *ocstorage.Engine { return eng }

	opencodeStoragePreSpawn()
	after, _ := os.Stat(dbPath)
	assert.Less(t, after.Size(), before.Size()/4, "pre-spawn conversion shrinks the db (%d → %d)", before.Size(), after.Size())

	// Disabled (the TestMain default): a no-op.
	opencodeStoragePreSpawnEnabled = false
	localOpencodeStorage = func() *ocstorage.Engine { t.Fatal("disabled hook must not build an engine"); return nil }
	opencodeStoragePreSpawn()
}

func TestOpencodeStorage_EnvKnobs(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", "/x/data")
	assert.Equal(t, "/x/data/opencode", opencodeDataDir())
	t.Setenv("XDG_DATA_HOME", "")
	assert.Equal(t, "/workspace/.local/opencode", opencodeDataDir())
	t.Setenv(envOpencodeOutputMaxAgeDays, "3")
	assert.Equal(t, 3*24*time.Hour, opencodeOutputMaxAge())
	for _, bad := range []string{"", "0", "-1", "x"} {
		t.Setenv(envOpencodeOutputMaxAgeDays, bad)
		assert.Equal(t, ocstorage.DefaultOutputMaxAge, opencodeOutputMaxAge(), bad)
	}
}

func TestOpencodeStorage_PassRecordsErrorOutcome(t *testing.T) {
	_, err := runOpencodeStoragePass(context.Background(), &fakeOCStorage{err: errors.New("boom")}, ocstorage.GCOptions{Trigger: "t_err"})
	require.Error(t, err)
	assert.EqualValues(t, 1, testutil.ToFloat64(opencodeStoragePasses.WithLabelValues("t_err", "error")))
	_, err = runOpencodeStoragePass(context.Background(), nil, ocstorage.GCOptions{Trigger: "t_unwired"})
	require.Error(t, err)
	assert.EqualValues(t, 1, testutil.ToFloat64(opencodeStoragePasses.WithLabelValues("t_unwired", "unwired")))
}
