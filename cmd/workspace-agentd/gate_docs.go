// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// gate_docs.go — the pod-side platform docs (the #1812 gate-script doc,
// 2026-10-29 owner ruling; the Sprint Board and workflow pattern
// directories, 2026-10-30 owner ruling; the topic-folder layout with a
// version-stamped README index, 2026-12-29 owner decisions).
//
// The canonical sources live under docs/automation/ — the source of
// truth: a README.md index plus one topic folder per subject
// (sprint-board/, workflows/, triggers/, ci/), each with its own
// README.md. This package embeds a byte-identical mirror of that tree
// (embedded_docs/ — drift-pinned equal by gate_docs_test.go; `go:embed`
// cannot reach outside the package dir) so the agentd BINARY — one
// release unit, already in every pod, carrying the MCP tools whose
// descriptions point at the docs — ships them versioned with those
// tools. The init-fs boot phase materializes the tree under
// $runtimeDir/docs/ (idempotent copies), the stable pod paths the tool
// descriptions name, and stamps the binary's version into README.md.
// Boot-time copy on purpose: init-fs runs before any app container, so
// the docs are present before the first agent session.

import (
	"bytes"
	// embed: the //go:embed directive below consumes it.
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// The whole docs tree, one embed: adding a doc or a topic folder is a
// doc-only change (copy it into both trees; the drift pin keeps them
// equal).
//
//go:embed embedded_docs
var platformDocsFS embed.FS

const (
	// platformDocsRoot is the tree's root inside platformDocsFS.
	platformDocsRoot = "embedded_docs"
	// platformDocsIndex is the top-level index, materialized as
	// /sandbox-runtime/docs/README.md.
	platformDocsIndex = "README.md"
	// platformVersionToken is replaced in the index with this binary's
	// build version at materialization: the index states which platform
	// release its docs match.
	platformVersionToken = "@@PLATFORM_VERSION@@"
	// platformDocsPodDir is the pod path the tree materializes to (the
	// path tool descriptions and the trigger_create first-create note
	// name).
	platformDocsPodDir = "/sandbox-runtime/docs"
)

// legacyDocRedirects maps each pre-topic-folder pod path to its new
// home (relative to $runtimeDir/docs). init-fs keeps them as symlinks
// for one release so scripts and saved workflows that name the old
// paths keep resolving; drop this map in the release after.
var legacyDocRedirects = map[string]string{
	"gate-script-patterns.md": "triggers/gate-script-patterns.md",
	"sprint-board-patterns":   "sprint-board",
	"workflow-patterns":       "workflows",
}

// renderPlatformDoc returns the bytes a doc materializes as: the index
// carries the build version in place of platformVersionToken; every
// other doc is the embedded bytes verbatim.
func renderPlatformDoc(rel string, data []byte, buildVersion string) []byte {
	if rel != platformDocsIndex {
		return data
	}
	if strings.TrimSpace(buildVersion) == "" {
		buildVersion = "unknown"
	}
	return bytes.ReplaceAll(data, []byte(platformVersionToken), []byte(buildVersion))
}

// writeDocAtomic writes data to dst (inside dstDir) via temp + rename,
// 0644 — public documentation, zero secrets.
func writeDocAtomic(dstDir, dst string, data []byte) error {
	tmp, err := os.CreateTemp(dstDir, ".platform-docs-*")
	if err != nil {
		return fmt.Errorf("platform-docs temp in %s: %w", dstDir, err)
	}
	tmpName := tmp.Name()
	//nolint:gosec // G703: paths are the init-fs runtime dir joined with names from the embedded tree (package constants), never user input
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("platform-docs write: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("platform-docs close: %w", err)
	}
	//nolint:gosec // G306: 0644 — public documentation, zero secrets (CreateTemp starts 0600)
	if err := os.Chmod(tmpName, 0o644); err != nil {
		return fmt.Errorf("platform-docs chmod: %w", err)
	}
	//nolint:gosec // G703: paths are the init-fs runtime dir joined with names from the embedded tree (package constants), never user input
	if err := os.Rename(tmpName, dst); err != nil {
		return fmt.Errorf("platform-docs rename to %s: %w", dst, err)
	}
	return nil
}

// embeddedPlatformDocs lists the embedded tree: directory (slash path
// relative to the root, "" = root) → file name → bytes.
func embeddedPlatformDocs() (map[string]map[string][]byte, error) {
	out := map[string]map[string][]byte{}
	err := fs.WalkDir(platformDocsFS, platformDocsRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := strings.TrimPrefix(strings.TrimPrefix(p, platformDocsRoot), "/")
		if d.IsDir() {
			if out[rel] == nil {
				out[rel] = map[string][]byte{}
			}
			return nil
		}
		b, err := platformDocsFS.ReadFile(p)
		if err != nil {
			return err
		}
		dir := path.Dir(rel)
		if dir == "." {
			dir = ""
		}
		if out[dir] == nil {
			out[dir] = map[string][]byte{}
		}
		out[dir][path.Base(rel)] = b
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("platform-docs embed read: %w", err)
	}
	if len(out[""]) == 0 {
		return nil, errors.New("platform-docs embed: the tree carries no index (README.md)")
	}
	return out, nil
}

// ensurePlatformDocs materializes the embedded docs tree into dstDir so
// the pod tree MIRRORS the embedded one: identical files untouched
// (stable mtimes), stale or absent files (re)written atomically, files
// no longer embedded REMOVED from the folders the tree owns (an agentd
// upgrade that drops a doc leaves no orphan a grep could still find),
// and the legacy-path redirects (re)pointed. buildVersion is stamped
// into the index. Every folder is attempted even when another fails —
// one blocked file never costs the rest of the tree — and the failures
// come back joined. Advisory content: the caller owns the failure
// posture (init-fs logs loudly and never blocks boot on it).
func ensurePlatformDocs(dstDir, buildVersion string) error {
	tree, err := embeddedPlatformDocs()
	if err != nil {
		return err
	}
	// 0750: dir traversable by the pod's group (gid 1000), no world
	// write — the same posture the runtime dir's other children carry.
	//nolint:gosec // G703: paths are the init-fs runtime dir joined with names from the embedded tree (package constants), never user input
	if err := os.MkdirAll(dstDir, 0o750); err != nil {
		return fmt.Errorf("platform-docs dir %s: %w", dstDir, err)
	}
	dirs := make([]string, 0, len(tree))
	for d := range tree {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs) // parents before children
	var errs []error
	for _, rel := range dirs {
		if err := mirrorPlatformDocsDir(dstDir, rel, tree[rel], buildVersion); err != nil {
			errs = append(errs, err)
		}
	}
	for _, old := range sortedKeys(legacyDocRedirects) {
		if err := ensureLegacyDocRedirect(dstDir, old, legacyDocRedirects[old]); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// mirrorPlatformDocsDir mirrors one embedded folder (rel, "" = root)
// into dstDir/rel.
func mirrorPlatformDocsDir(dstDir, rel string, files map[string][]byte, buildVersion string) error {
	dir := filepath.Join(dstDir, filepath.FromSlash(rel))
	if rel != "" {
		// A symlink where a topic folder belongs is replaced, never
		// followed (a write through it would land wherever it points).
		//nolint:gosec // G703: paths are the init-fs runtime dir joined with names from the embedded tree (package constants), never user input
		if info, err := os.Lstat(dir); err == nil && info.Mode()&os.ModeSymlink != 0 {
			//nolint:gosec // G703: paths are the init-fs runtime dir joined with names from the embedded tree (package constants), never user input
			if err := os.Remove(dir); err != nil {
				return fmt.Errorf("platform-docs replace link %s: %w", dir, err)
			}
		}
		//nolint:gosec // G703: paths are the init-fs runtime dir joined with names from the embedded tree (package constants), never user input
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return fmt.Errorf("platform-docs dir %s: %w", dir, err)
		}
	}
	var errs []error
	for _, name := range sortedKeys(files) {
		relFile := path.Join(rel, name)
		data := renderPlatformDoc(relFile, files[name], buildVersion)
		dst := filepath.Join(dir, name)
		//nolint:gosec // G703: paths are the init-fs runtime dir joined with names from the embedded tree (package constants), never user input
		if cur, err := os.ReadFile(dst); err == nil && bytes.Equal(cur, data) {
			continue // already current — idempotent no-op
		}
		if err := writeDocAtomic(dir, dst, data); err != nil {
			errs = append(errs, err)
		}
	}
	existing, err := os.ReadDir(dir)
	if err != nil {
		return errors.Join(append(errs, fmt.Errorf("platform-docs dir read %s: %w", dir, err))...)
	}
	for _, e := range existing {
		// Only stale regular files go: subdirectories (topic folders, or
		// anything an operator owns) and symlinks (the legacy redirects)
		// are left alone.
		if !e.Type().IsRegular() {
			continue
		}
		if _, ok := files[e.Name()]; ok || rel == "" {
			// The root is shared with the legacy redirects (which replace
			// their own old files) — nothing else there is ours to remove.
			continue
		}
		//nolint:gosec // G703: paths are the init-fs runtime dir joined with names from the embedded tree (package constants), never user input
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
			errs = append(errs, fmt.Errorf("platform-docs remove stale %s: %w", e.Name(), err))
		}
	}
	return errors.Join(errs...)
}

// ensureLegacyDocRedirect points dstDir/old at target (relative) with a
// symlink. An older release's real file or directory at the old path
// is replaced.
func ensureLegacyDocRedirect(dstDir, old, target string) error {
	link := filepath.Join(dstDir, old)
	if cur, err := os.Readlink(link); err == nil && cur == target {
		return nil
	}
	//nolint:gosec // G703: paths are the init-fs runtime dir joined with names from the embedded tree (package constants), never user input
	if err := os.RemoveAll(link); err != nil {
		return fmt.Errorf("platform-docs legacy %s: %w", old, err)
	}
	if err := os.Symlink(target, link); err != nil {
		return fmt.Errorf("platform-docs legacy %s: %w", old, err)
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
