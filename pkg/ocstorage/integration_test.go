//go:build integration

// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package ocstorage

// The real-binary leg: the pinned opencode boots on a scratch
// XDG_DATA_HOME, runs turns in a git repo and a linked worktree (so it
// writes real snapshot repos and real DB rows), and the engine is
// judged against what opencode itself wrote:
//
//   - the snapshot layout is snapshot/<projectID>/<sha1(worktree)>;
//   - deleting the worktree's only session releases its snapshot repo
//     while the live session's repo survives;
//   - the DB shrinks after deletes via the OFFLINE conversion VACUUM
//     (opencode stopped), opencode reboots on the converted file and
//     keeps serving, and the ONLINE incremental_vacuum runs against a
//     live opencode.
//
// Run: OPENCODE_BINARY=/path/to/opencode go test -tags=integration \
//      -run TestIntegration ./pkg/ocstorage/ -timeout 600s

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const itPassword = "it-password"

// mockProvider answers every chat completion with a one-line text turn.
func mockProvider(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if r.Method != http.MethodPost || !strings.Contains(r.URL.Path, "completions") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		emit := func(v any) {
			b, _ := json.Marshal(v)
			fmt.Fprintf(w, "data: %s\n\n", b)
		}
		emit(map[string]any{"id": "c", "object": "chat.completion.chunk", "created": 1, "model": "mockmodel",
			"choices": []map[string]any{{"index": 0, "finish_reason": nil, "delta": map[string]any{"role": "assistant", "content": "done"}}}})
		emit(map[string]any{"id": "c", "object": "chat.completion.chunk", "created": 1, "model": "mockmodel",
			"choices": []map[string]any{{"index": 0, "finish_reason": "stop", "delta": map[string]any{}}},
			"usage":   map[string]int{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2}})
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	return srv
}

type ocProc struct {
	t    *testing.T
	cmd  *exec.Cmd
	base string
	url  string
}

func freePort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port
}

func bootOpencode(t *testing.T, bin, base, cwd string) *ocProc {
	t.Helper()
	port := freePort(t)
	cmd := exec.Command(bin, "serve", "--hostname", "127.0.0.1", "--port", fmt.Sprint(port)) //nolint:gosec // test harness
	var env []string
	for _, kv := range os.Environ() {
		k := strings.SplitN(kv, "=", 2)[0]
		if strings.HasPrefix(k, "XDG_") || strings.HasPrefix(k, "OPENCODE") || k == "HOME" {
			continue
		}
		env = append(env, kv)
	}
	cmd.Env = append(env,
		"HOME="+base,
		"XDG_DATA_HOME="+filepath.Join(base, "data"),
		"XDG_CONFIG_HOME="+filepath.Join(base, "cfg"),
		"XDG_CACHE_HOME="+filepath.Join(base, "cache"),
		"XDG_STATE_HOME="+filepath.Join(base, "state"),
		"OPENCODE_CONFIG="+filepath.Join(base, "opencode.json"),
		"OPENCODE_SERVER_PASSWORD="+itPassword,
	)
	cmd.Dir = cwd
	logf, err := os.OpenFile(filepath.Join(base, "oc.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	require.NoError(t, cmd.Start())
	p := &ocProc{t: t, cmd: cmd, base: base, url: fmt.Sprintf("http://127.0.0.1:%d", port)}
	t.Cleanup(p.stop)
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if code, _ := p.do(http.MethodGet, "/api/session", "", nil); code == http.StatusOK {
			return p
		}
		time.Sleep(300 * time.Millisecond)
	}
	b, _ := os.ReadFile(filepath.Join(base, "oc.log"))
	t.Fatalf("opencode did not become healthy:\n%s", b)
	return nil
}

func (p *ocProc) stop() {
	if p.cmd == nil || p.cmd.Process == nil {
		return
	}
	_ = p.cmd.Process.Signal(os.Interrupt)
	done := make(chan struct{})
	go func() { _ = p.cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		_ = p.cmd.Process.Kill()
		<-done
	}
	p.cmd = nil
}

func (p *ocProc) do(method, path, dir string, body any) (int, []byte) {
	var rdr io.Reader = http.NoBody
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	}
	if dir != "" {
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		path += sep + "location%5Bdirectory%5D=" + url.QueryEscape(dir)
	}
	req, _ := http.NewRequestWithContext(context.Background(), method, p.url+path, rdr)
	req.SetBasicAuth("opencode", itPassword)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if dir != "" {
		req.Header.Set("x-opencode-directory", url.PathEscape(dir))
	}
	c := &http.Client{Timeout: 30 * time.Second}
	resp, err := c.Do(req)
	if err != nil {
		return 0, nil
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func (p *ocProc) createSession(dir string) string {
	p.t.Helper()
	code, b := p.do(http.MethodPost, "/api/session", dir, map[string]any{"location": map[string]any{"directory": dir}})
	require.Equal(p.t, http.StatusOK, code, string(b))
	var env struct {
		Data struct {
			ID        string `json:"id"`
			Directory string `json:"directory"`
		} `json:"data"`
	}
	require.NoError(p.t, json.Unmarshal(b, &env), string(b))
	require.NotEmpty(p.t, env.Data.ID, string(b))
	p.t.Logf("session %s in %s", env.Data.ID, env.Data.Directory)
	return env.Data.ID
}

// turn prompts and waits (bounded) for the mock's reply to land.
func (p *ocProc) turn(id, dir, text string) {
	p.t.Helper()
	idles := func() int {
		_, m := p.do(http.MethodGet, "/api/session/"+id+"/message", dir, nil)
		return bytes.Count(m, []byte(`"type":"idle"`))
	}
	n0 := idles()
	code, b := p.do(http.MethodPost, "/api/session/"+id+"/prompt", dir, map[string]any{"text": text, "delivery": "queue"})
	require.Less(p.t, code, 300, string(b))
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		_, m := p.do(http.MethodGet, "/api/session/"+id+"/message", dir, nil)
		if bytes.Count(m, []byte(`"type":"idle"`)) > n0 {
			require.NotContains(p.t, string(m[:min(len(m), 600)]), `"outcome":"failed"`, "turn failed")
			// let the step-finish snapshot land
			time.Sleep(500 * time.Millisecond)
			return
		}
		time.Sleep(300 * time.Millisecond)
	}
	_, m := p.do(http.MethodGet, "/api/session/"+id+"/message", dir, nil)
	logb, _ := os.ReadFile(filepath.Join(p.base, "oc.log"))
	p.t.Fatalf("turn did not finish: %.2000s\nlog: %.4000s", m, logb)
}

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.email=it@x", "-c", "user.name=it"}, args...)...) //nolint:gosec // test harness
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
}

func TestIntegration_RealOpencodeStorageGC(t *testing.T) {
	bin := os.Getenv("OPENCODE_BINARY")
	if bin == "" {
		t.Skip("OPENCODE_BINARY unset")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	repo := filepath.Join(base, "repo")
	wt := filepath.Join(base, "repo-wt")
	require.NoError(t, os.MkdirAll(repo, 0o700))
	gitRun(t, repo, "init", "-q")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "a.txt"), []byte("hello\n"), 0o600))
	gitRun(t, repo, "add", "a.txt")
	gitRun(t, repo, "commit", "-qm", "init")
	gitRun(t, repo, "worktree", "add", "-q", wt)

	prov := mockProvider(t)
	cfg := map[string]any{
		"$schema": "https://opencode.ai/config.json",
		"provider": map[string]any{"mock": map[string]any{
			"npm":     "@ai-sdk/openai-compatible",
			"options": map[string]any{"apiKey": "test", "baseURL": prov.URL + "/v1"},
			"models": map[string]any{"mockmodel": map[string]any{
				"name": "Mock", "limit": map[string]int{"context": 100000000, "output": 4096},
			}},
		}},
		"model": "mock/mockmodel",
	}
	cb, _ := json.Marshal(cfg)
	require.NoError(t, os.WriteFile(filepath.Join(base, "opencode.json"), cb, 0o600))
	data := filepath.Join(base, "data", "opencode")

	oc := bootOpencode(t, bin, base, repo)
	live := oc.createSession(repo)
	oc.turn(live, repo, "hi")
	inWT := oc.createSession(wt)
	require.NoError(t, os.WriteFile(filepath.Join(wt, "b.txt"), []byte("wt change\n"), 0o600))
	oc.turn(inWT, wt, "hi from the worktree")
	// Bloat the DB: a session carrying ~12 MiB of prompt text.
	bloat := oc.createSession(repo)
	big := strings.Repeat("lorem ipsum dolor sit amet ", 40000) // ~1 MiB
	for i := 0; i < 12; i++ {
		oc.turn(bloat, repo, fmt.Sprintf("%d %s", i, big))
	}

	// --- layout: snapshot/<projectID>/<sha1(worktree)> ---
	var repoDirs []string
	projects, err := os.ReadDir(filepath.Join(data, "snapshot"))
	require.NoError(t, err, "opencode wrote no snapshot/ dir")
	for _, pr := range projects {
		ents, _ := os.ReadDir(filepath.Join(data, "snapshot", pr.Name()))
		for _, e := range ents {
			repoDirs = append(repoDirs, pr.Name()+"/"+e.Name())
		}
	}
	t.Logf("snapshot repos: %v (sha1(repo)=%s sha1(wt)=%s)", repoDirs, WorktreeHash(repo), WorktreeHash(wt))
	logRows(t, filepath.Join(data, "opencode.db"), "SELECT id||' '||project_id||' '||directory FROM session_v2")
	logRows(t, filepath.Join(data, "opencode.db"), "SELECT id||' '||worktree||' '||sandboxes FROM project")
	logRows(t, filepath.Join(data, "opencode.db"), "SELECT project_id||' '||directory FROM worktree")
	logRows(t, filepath.Join(data, "opencode.db"), "SELECT project_id||' '||directory||' '||coalesce(type,'') FROM project_directory")
	var repoSnap, wtSnap string
	for _, d := range repoDirs {
		switch filepath.Base(d) {
		case WorktreeHash(repo):
			repoSnap = filepath.Join(data, "snapshot", d)
		case WorktreeHash(wt):
			wtSnap = filepath.Join(data, "snapshot", d)
		}
	}
	require.NotEmpty(t, repoSnap, "the main worktree's repo is keyed sha1(realpath)")
	require.NotEmpty(t, wtSnap, "the linked worktree gets its own repo, keyed sha1(realpath)")
	top, _ := os.ReadDir(data)
	var names []string
	for _, e := range top {
		names = append(names, e.Name())
	}
	t.Logf("data dir entries: %v", names)

	eng := New(Config{DataDir: data, SnapshotGrace: time.Millisecond})

	// --- (a) live: nothing of a live session is touched ---
	res, err := eng.GC(context.Background(), GCOptions{Trigger: "it", SkipDB: true})
	require.NoError(t, err)
	require.Empty(t, res.SnapshotSkipped, "the real DB must be readable")
	assert.Zero(t, res.SnapshotReposRemoved)
	assert.DirExists(t, repoSnap)
	assert.DirExists(t, wtSnap)

	// --- (a) delete: the worktree's only session goes, its repo follows ---
	code, b := oc.do(http.MethodDelete, "/api/session/"+inWT, wt, nil)
	require.Less(t, code, 300, string(b))
	time.Sleep(10 * time.Millisecond)
	res, err = eng.GC(context.Background(), GCOptions{Trigger: "session_delete", SkipDB: true, SkipOutputs: true})
	require.NoError(t, err)
	assert.Equal(t, 1, res.SnapshotReposRemoved, "%+v", res)
	assert.NoDirExists(t, wtSnap)
	assert.DirExists(t, repoSnap, "the live session's repo survives")

	// --- (b) online against LIVE opencode: auto_vacuum=none → deferred ---
	code, b = oc.do(http.MethodDelete, "/api/session/"+bloat, repo, nil)
	require.Less(t, code, 300, string(b))
	res, err = eng.GC(context.Background(), GCOptions{Trigger: "it", SkipOutputs: true})
	require.NoError(t, err)
	require.NotEmpty(t, res.Databases)
	dbPath := filepath.Join(data, "opencode.db")
	var mainDB DBGC
	for _, d := range res.Databases {
		if d.Name == "opencode.db" {
			mainDB = d
		}
	}
	assert.Equal(t, "deferred_offline", mainDB.Action, "%+v", res.Databases)

	// The live-holder guard sees the running opencode.
	assert.True(t, ProcHoldsOpen([]string{dbPath, dbPath + "-wal", dbPath + "-shm"}), "opencode holds its db open")
	res, err = eng.GC(context.Background(), GCOptions{Trigger: "it", Offline: true, SkipOutputs: true})
	require.NoError(t, err)
	for _, d := range res.Databases {
		if d.Name == "opencode.db" {
			assert.Equal(t, "skipped_open", d.Action, "never vacuum a live-written file")
		}
	}

	// --- (b) offline: stop opencode, convert, shrink ---
	oc.stop()
	before := fileSize(dbPath) + fileSize(dbPath+"-wal")
	res, err = eng.GC(context.Background(), GCOptions{Trigger: "pre_spawn", Offline: true, SkipOutputs: true})
	require.NoError(t, err)
	for _, d := range res.Databases {
		if d.Name == "opencode.db" {
			assert.Equal(t, "vacuum", d.Action, d.Detail)
		}
	}
	after := fileSize(dbPath) + fileSize(dbPath+"-wal")
	t.Logf("opencode.db (+wal): %d → %d bytes", before, after)
	assert.Less(t, after, before/2, "the DB shrinks after deletes")

	// --- opencode tolerates the converted file: reboot, list, new turn ---
	oc = bootOpencode(t, bin, base, repo)
	code, b = oc.do(http.MethodGet, "/api/session/"+live, repo, nil)
	require.Equal(t, http.StatusOK, code, string(b))
	oc.turn(live, repo, "after the vacuum")
	bloat2 := oc.createSession(repo)
	for i := 0; i < 6; i++ {
		oc.turn(bloat2, repo, fmt.Sprintf("%d %s", i, big))
	}
	code, b = oc.do(http.MethodDelete, "/api/session/"+bloat2, repo, nil)
	require.Less(t, code, 300, string(b))
	grown := fileSize(dbPath) + fileSize(dbPath+"-wal")
	res, err = eng.GC(context.Background(), GCOptions{Trigger: "it", SkipOutputs: true})
	require.NoError(t, err)
	for _, d := range res.Databases {
		if d.Name == "opencode.db" {
			assert.Equal(t, "incremental_vacuum", d.Action, d.Detail)
		}
	}
	// opencode still serves after the online pass.
	oc.turn(live, repo, "after the incremental vacuum")
	oc.stop()
	final := fileSize(dbPath) + fileSize(dbPath+"-wal")
	t.Logf("after online incremental vacuum + opencode checkpoint-on-close: %d → %d bytes", grown, final)
	assert.Less(t, final, grown, "the online incremental pass returns pages")
	rep, err := eng.Report(context.Background())
	require.NoError(t, err)
	rb, _ := json.MarshalIndent(rep, "", " ")
	t.Logf("final report: %s", rb)
}

func logRows(t *testing.T, dbPath, q string) {
	db, err := openDB(dbPath, 2000)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	rows, err := db.Query(q)
	if err != nil {
		t.Logf("%s: %v", q, err)
		return
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		t.Logf("%s → %s", q, s)
	}
}
