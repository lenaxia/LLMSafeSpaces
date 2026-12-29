// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package ocstorage

import (
	"context"
	"crypto/sha1" //nolint:gosec // G505: reproduces opencode's Hash.fast key (sha1 hex), not a security use
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

// snapshotRepo is one snapshot/<project>/<worktree-hash> git dir.
type snapshotRepo struct {
	dir          string
	project      string
	worktreeHash string
	lastWrite    time.Time
}

var worktreeHashRe = regexp.MustCompile(`^[0-9a-f]{40}$`)

// snapshotRepos lists the repos under snapshot/. Entries that do not
// have the <project>/<sha1> shape are ignored (never deleted).
func (e *Engine) snapshotRepos() []snapshotRepo {
	root := filepath.Join(e.cfg.DataDir, "snapshot")
	projects, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var out []snapshotRepo
	for _, p := range projects {
		if !p.IsDir() {
			continue
		}
		pdir := filepath.Join(root, p.Name())
		repos, err := os.ReadDir(pdir)
		if err != nil {
			continue
		}
		for _, r := range repos {
			if !r.IsDir() || !worktreeHashRe.MatchString(r.Name()) {
				continue
			}
			dir := filepath.Join(pdir, r.Name())
			out = append(out, snapshotRepo{dir: dir, project: p.Name(), worktreeHash: r.Name(), lastWrite: repoLastWrite(dir)})
		}
	}
	return out
}

// repoLastWrite is the newest mtime among the paths a snapshot capture
// writes: the dir, its index (update-index on every capture), the
// object dir, its loose-object shards and the pack dir.
func repoLastWrite(dir string) time.Time {
	var newest time.Time
	consider := func(p string) {
		if st, err := os.Lstat(p); err == nil && st.ModTime().After(newest) {
			newest = st.ModTime()
		}
	}
	consider(dir)
	consider(filepath.Join(dir, "index"))
	consider(filepath.Join(dir, "HEAD"))
	objects := filepath.Join(dir, "objects")
	consider(objects)
	if ents, err := os.ReadDir(objects); err == nil {
		for _, ent := range ents {
			consider(filepath.Join(objects, ent.Name()))
		}
	}
	return newest
}

// keepSet is the set of worktree hashes some live session maps to.
type keepSet struct {
	hashes map[string]bool
	dbs    []DBReport
}

func (k keepSet) keeps(hash string) bool { return k.hashes[hash] }

// errNoDatabase: snapshot data with no DB to judge it by — fail closed.
var errNoDatabase = errors.New("no opencode*.db found: sessions unknown, snapshot pruning disabled")

// keepSet reads every opencode*.db in the data dir. Any failure is an
// error: the caller must then remove nothing (fail closed).
func (e *Engine) keepSet(ctx context.Context) (keepSet, error) {
	ks := keepSet{hashes: map[string]bool{}, dbs: []DBReport{}}
	ents, err := os.ReadDir(e.cfg.DataDir)
	if err != nil {
		return ks, err
	}
	var firstErr error
	found := false
	for _, ent := range ents {
		if !isDBName(ent.Name()) || !ent.Type().IsRegular() {
			continue
		}
		found = true
		path := filepath.Join(e.cfg.DataDir, ent.Name())
		rep, paths, rerr := readDB(ctx, path)
		if rerr != nil {
			rep.Error = rerr.Error()
			if firstErr == nil {
				firstErr = fmt.Errorf("read %s: %w", ent.Name(), rerr)
			}
		}
		ks.dbs = append(ks.dbs, rep)
		for _, p := range paths {
			for _, h := range candidateHashes(p) {
				ks.hashes[h] = true
			}
		}
	}
	if firstErr != nil {
		return ks, firstErr
	}
	if !found {
		return ks, errNoDatabase
	}
	return ks, nil
}

// WorktreeHash is opencode's Hash.fast(worktree): sha1 hex of the path.
func WorktreeHash(p string) string {
	sum := sha1.Sum([]byte(p)) //nolint:gosec // G401: opencode's key derivation
	return hex.EncodeToString(sum[:])
}

// candidateHashes is a SUPERSET of the keys opencode could derive for
// a session in directory p: the snapshot repo is keyed by the git
// toplevel's realpath, which is p or one of its ancestors (resolved or
// as stored).
func candidateHashes(p string) []string {
	if p == "" || !filepath.IsAbs(p) {
		return nil
	}
	var out []string
	add := func(q string) {
		q = filepath.Clean(q)
		for {
			out = append(out, WorktreeHash(q))
			parent := filepath.Dir(q)
			if parent == q {
				return
			}
			q = parent
		}
	}
	add(p)
	if real, err := filepath.EvalSymlinks(p); err == nil && real != p {
		add(real)
	}
	return out
}

// gcSnapshots removes orphaned snapshot repos (see the package doc).
func (e *Engine) gcSnapshots(ctx context.Context, res *GCResult) {
	repos := e.snapshotRepos()
	if len(repos) == 0 {
		return
	}
	ks, err := e.keepSet(ctx)
	if err != nil {
		res.SnapshotSkipped = err.Error()
		return
	}
	now := e.cfg.Now()
	var candidates []snapshotRepo
	for _, rp := range repos {
		if !ks.keeps(rp.worktreeHash) && now.Sub(rp.lastWrite) >= e.cfg.SnapshotGrace {
			candidates = append(candidates, rp)
		}
	}
	if len(candidates) == 0 {
		return
	}
	// Re-read the sessions right before deleting: a session created in
	// that worktree between the first read and now keeps its repo.
	ks2, err := e.keepSet(ctx)
	if err != nil {
		res.SnapshotSkipped = err.Error()
		return
	}
	projects := map[string]string{}
	for _, rp := range candidates {
		if ctx.Err() != nil {
			res.Errors = append(res.Errors, ctx.Err().Error())
			return
		}
		if ks2.keeps(rp.worktreeHash) || e.cfg.Now().Sub(repoLastWrite(rp.dir)) < e.cfg.SnapshotGrace {
			continue
		}
		b, _ := treeSize(rp.dir)
		if err := os.RemoveAll(rp.dir); err != nil {
			res.Errors = append(res.Errors, "remove snapshot repo: "+err.Error())
			continue
		}
		res.SnapshotReposRemoved++
		res.FreedByCategory[CatSnapshot] += b
		projects[rp.project] = filepath.Dir(rp.dir)
	}
	for _, pdir := range projects {
		_ = os.Remove(pdir) // only succeeds when empty
	}
}
