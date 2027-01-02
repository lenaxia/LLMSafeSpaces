// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// gate_docs_test.go — pins for the pod-side platform docs tree (owner
// rulings 2026-10-29, 2026-10-30, 2026-12-29):
//
//   - DRIFT PIN: the embedded tree (embedded_docs/) is byte-identical,
//     file for file, to the source of truth at docs/automation/ — the
//     file SETS match too. go:embed cannot reach outside the package
//     dir, so the embed is a checked-in copy; this pin makes silent
//     divergence impossible (edit the source, re-copy, or this test
//     reddens).
//   - LAYOUT PINS: every topic folder carries a README.md; the
//     top-level README.md index names every topic folder and every file
//     in it, carries the version stamp token, and says these docs match
//     this platform version.
//   - PATH PINS: every /sandbox-runtime/docs/ path a tool description
//     (agentd catalog and pkg/mcp projection) or a doc names exists in
//     the embedded tree, and every backticked .md cross-link resolves.
//   - CONTENT PINS: the canonical trigger patterns survive any rewrite.
//   - MATERIALIZATION: ensurePlatformDocs mirrors the tree (idempotent,
//     stale files replaced, dropped files removed), stamps the version
//     into the index, keeps the legacy redirects for one release, and
//     never lets one blocked file cost the rest of the tree.
//
// The end-to-end boot leg (init-fs → $runtimeDir/docs/) is pinned in
// init_fs_test.go's happy-path and idempotent subprocess runs.

import (
	"encoding/json"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	mcp "github.com/lenaxia/llmsafespaces/pkg/mcp"
)

// docsSourceRoot is the source of truth, relative to this package dir
// (tests run with CWD = package dir).
var docsSourceRoot = filepath.Join("..", "..", "docs", "automation")

// embeddedDocFiles returns every embedded doc as slash path (relative
// to the tree root) → bytes.
func embeddedDocFiles(t *testing.T) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	require.NoError(t, fs.WalkDir(platformDocsFS, platformDocsRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := platformDocsFS.ReadFile(p)
		if err != nil {
			return err
		}
		out[strings.TrimPrefix(p, platformDocsRoot+"/")] = b
		return nil
	}))
	require.NotEmpty(t, out)
	return out
}

// topicFolders lists the tree's top-level folders.
func topicFolders(t *testing.T) []string {
	t.Helper()
	entries, err := platformDocsFS.ReadDir(platformDocsRoot)
	require.NoError(t, err)
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	require.NotEmpty(t, out)
	return out
}

func TestPlatformDocs_DriftPin_SourceOfTruth(t *testing.T) {
	embedded := embeddedDocFiles(t)
	source := map[string][]byte{}
	require.NoError(t, filepath.WalkDir(docsSourceRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(docsSourceRoot, p)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		source[filepath.ToSlash(rel)] = b
		return nil
	}), "docs/automation/ (the source of truth) must exist")

	assert.ElementsMatch(t, sortedKeys(source), sortedKeys(embedded),
		"the embedded file set must equal docs/automation/ — re-copy: cp -r docs/automation/. cmd/workspace-agentd/embedded_docs/")
	for rel, want := range source {
		if got, ok := embedded[rel]; ok {
			assert.Equal(t, string(want), string(got),
				"%s has drifted — re-copy docs/automation/%s to cmd/workspace-agentd/embedded_docs/%s", rel, rel, rel)
		}
	}
}

func TestPlatformDocs_EveryTopicFolderHasReadme(t *testing.T) {
	files := embeddedDocFiles(t)
	for _, folder := range topicFolders(t) {
		readme, ok := files[folder+"/README.md"]
		if !assert.True(t, ok, "topic folder %s/ must carry a README.md", folder) {
			continue
		}
		for _, part := range []string{"Purpose", "When to read", "reading order"} {
			assert.Contains(t, string(readme), part, "%s/README.md must state %q", folder, part)
		}
		// The folder README lists every file in its folder.
		for rel := range files {
			if path.Dir(rel) == folder && path.Base(rel) != "README.md" {
				assert.Contains(t, string(readme), "`"+path.Base(rel)+"`",
					"%s/README.md must list %s", folder, path.Base(rel))
			}
		}
	}
}

func TestPlatformDocs_IndexListsEveryTopicFolderAndFile(t *testing.T) {
	files := embeddedDocFiles(t)
	index := string(files[platformDocsIndex])
	require.NotEmpty(t, index, "the top-level README.md index must exist")
	for _, folder := range topicFolders(t) {
		assert.Contains(t, index, "`"+folder+"/`", "the index must name topic folder %s/", folder)
	}
	for rel := range files {
		if rel == platformDocsIndex {
			continue
		}
		assert.Contains(t, index, "`"+path.Base(rel)+"`", "the index must list %s", rel)
	}
	// Version stamp + the match-this-platform statement.
	assert.Contains(t, index, platformVersionToken, "the index carries the build-stamp token")
	assert.Contains(t, index, "match this\nworkspace's platform version")
	assert.Contains(t, index, "may be\nnewer or older")
	assert.Contains(t, index, "prefer these files")
	assert.Contains(t, index, platformDocsPodDir+"/")
}

// podDocsPath matches a pod-side docs path in prose.
var podDocsPath = regexp.MustCompile(`/sandbox-runtime/docs(/[A-Za-z0-9_./-]*)?`)

// assertPodDocPathsResolve checks every /sandbox-runtime/docs/... path
// in text exists in the embedded tree (a file, or a folder for a
// trailing slash).
func assertPodDocPathsResolve(t *testing.T, where, text string, files map[string][]byte) int {
	t.Helper()
	n := 0
	for _, m := range podDocsPath.FindAllString(text, -1) {
		rel := strings.TrimPrefix(strings.TrimRight(m, "."), platformDocsPodDir)
		rel = strings.Trim(rel, "/")
		n++
		if rel == "" || strings.ContainsAny(rel, "*") {
			continue // the docs root itself
		}
		if _, ok := files[rel]; ok {
			continue
		}
		found := false
		for f := range files {
			if strings.HasPrefix(f, rel+"/") {
				found = true
				break
			}
		}
		assert.True(t, found, "%s names %s, which does not exist in the embedded docs", where, m)
	}
	return n
}

// collectSchemaDescriptions walks a JSON-schema-ish map for every
// "description" string.
func collectSchemaDescriptions(v any, out *[]string) {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if s, ok := val.(string); ok && k == "description" {
				*out = append(*out, s)
				continue
			}
			collectSchemaDescriptions(val, out)
		}
	case []any:
		for _, val := range x {
			collectSchemaDescriptions(val, out)
		}
	}
}

// toolTexts returns every description string in a tool (its own
// description and every schema property description), via the tool's
// JSON wire form.
func toolTexts(t *testing.T, tool any) []string {
	t.Helper()
	b, err := json.Marshal(tool)
	require.NoError(t, err)
	var v any
	require.NoError(t, json.Unmarshal(b, &v))
	var out []string
	collectSchemaDescriptions(v, &out)
	return out
}

func TestPlatformDocs_ToolDescriptionPathsExist(t *testing.T) {
	files := embeddedDocFiles(t)
	total := 0
	for _, tool := range mcpToolCatalog() {
		for _, s := range toolTexts(t, tool) {
			total += assertPodDocPathsResolve(t, "agentd tool "+tool.Name, s, files)
		}
	}
	srv := mcp.NewServer(nil, 30*time.Second)
	for name, st := range srv.ListTools() {
		for _, s := range toolTexts(t, st.Tool) {
			total += assertPodDocPathsResolve(t, "pkg/mcp tool "+name, s, files)
		}
	}
	assert.GreaterOrEqual(t, total, 8, "the tool descriptions point at the docs (the scan has teeth)")
	// The trigger_create first-create note's path too.
	assert.Equal(t, 1, assertPodDocPathsResolve(t, "firstTriggerDocsNote", firstTriggerDocsNote, files))
	assert.Contains(t, firstTriggerDocsNote, "/sandbox-runtime/docs/README.md")
}

// docCrossLink matches a backticked doc reference in prose: a sibling
// `name.md`, a `../folder/name.md` hop to another topic folder, or (in
// the index) a `folder/`. Paths like `reports/q3.md` are example
// workspace artifacts, not doc links, and are not matched.
var docCrossLink = regexp.MustCompile("`((?:\\.\\./[a-z0-9-]+/)?[a-z0-9-]+\\.md|[a-z0-9-]+/)`")

func TestPlatformDocs_CrossLinksResolve(t *testing.T) {
	files := embeddedDocFiles(t)
	basenames := map[string]bool{}
	for rel := range files {
		basenames[path.Base(rel)] = true
	}
	for rel, content := range files {
		assertPodDocPathsResolve(t, rel, string(content), files)
		for _, m := range docCrossLink.FindAllStringSubmatch(string(content), -1) {
			link := m[1]
			if strings.HasSuffix(link, "/") {
				if rel == platformDocsIndex {
					_, ok := files[link+"README.md"]
					assert.True(t, ok, "%s names folder %s, which does not exist", rel, link)
				}
				continue
			}
			target := path.Clean(path.Join(path.Dir(rel), link))
			if _, ok := files[target]; ok {
				continue
			}
			// The index lists files under their folder headings.
			if rel == platformDocsIndex && basenames[link] {
				continue
			}
			t.Errorf("%s links `%s`, which resolves to %s — not in the docs tree", rel, link, target)
		}
	}
}

// TestPlatformDocs_ContentPins_Triggers: the canonical trigger patterns
// the 2026-10-29 live-fire validated, plus the 2026-12-29 additions
// (the pattern-4 transient-vs-bug distinction and the operational
// rules), must survive any doc rewrite.
func TestPlatformDocs_ContentPins_Triggers(t *testing.T) {
	files := embeddedDocFiles(t)
	gate := string(files["triggers/gate-script-patterns.md"])
	require.NotEmpty(t, gate)
	for _, want := range []string{
		// Pattern 1 — external polling, normalized; the GitHub-anon contract.
		"review_decision", "/reviews", ".lower()", "submitted_at", "per-IP", "calls-per-fire",
		// Pattern 2 — conditional requests.
		"e.code == 304", "stale", "marker dedup",
		// Pattern 3 — state dedup across fires.
		"NO memory", "signature", "at-most-once",
		// Pattern 4 — failure posture.
		"fail CLOSED", "proceed=false", "fail-open",
		"Catch the external failure, not your own bug", // the 2026-12-29 distinction
		"counts toward auto-disable",
		"urllib.error.URLError, TimeoutError, ConnectionError", // the narrow catch, worked
		// Pattern 5 — self-contained action prompts.
		"FRESH context", "exact relay text",
	} {
		assert.Contains(t, gate, want, "gate-script doc: canonical fragment %q must stay", want)
	}
	assert.NotContains(t, gate, "except Exception as e:\n        # quiet",
		"the catch-all quiet handler (which hides handler bugs) must not come back")

	ops := string(files["triggers/operational-triggers.md"])
	require.NotEmpty(t, ops)
	for _, want := range []string{
		"shorter is easier to reason about",
		"Triggers survive pod restarts; processes a handler starts do not",
		"Do not hard-code platform-internal paths",
		"A trigger should not delete itself",
	} {
		assert.Contains(t, ops, want, "operational-triggers doc: %q must stay", want)
	}
}

// --- materialization ---------------------------------------------------------

func TestEnsurePlatformDocs_MaterializesStampsAndIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	files := embeddedDocFiles(t)
	require.NoError(t, ensurePlatformDocs(dir, "v9.9.9+gabc"))

	mtimes := map[string]time.Time{}
	for rel, want := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		got, err := os.ReadFile(p)
		require.NoError(t, err, "%s must materialize", rel)
		if rel == platformDocsIndex {
			assert.NotContains(t, string(got), platformVersionToken, "the index is stamped")
			assert.Contains(t, string(got), "Platform version: `v9.9.9+gabc`")
		} else {
			assert.Equal(t, string(want), string(got), "%s: embedded bytes verbatim", rel)
		}
		info, err := os.Stat(p)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o644), info.Mode().Perm(), "%s: public documentation", rel)
		mtimes[rel] = info.ModTime()
	}

	// Identical re-run: no rewrite (stable mtimes).
	require.NoError(t, ensurePlatformDocs(dir, "v9.9.9+gabc"))
	for rel, mt := range mtimes {
		info, err := os.Stat(filepath.Join(dir, filepath.FromSlash(rel)))
		require.NoError(t, err)
		assert.Equal(t, mt, info.ModTime(), "%s must not be rewritten", rel)
	}

	// A new binary version restamps the index.
	require.NoError(t, ensurePlatformDocs(dir, "v10.0.0"))
	got, err := os.ReadFile(filepath.Join(dir, platformDocsIndex))
	require.NoError(t, err)
	assert.Contains(t, string(got), "Platform version: `v10.0.0`")

	// An unstamped build says so rather than leaving the token.
	assert.Contains(t, string(renderPlatformDoc(platformDocsIndex, files[platformDocsIndex], "")), "`unknown`")
}

func TestEnsurePlatformDocs_MirrorsTheEmbeddedSet(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, ensurePlatformDocs(dir, "v1"))

	stale := filepath.Join(dir, "triggers", "gate-script-patterns.md")
	require.NoError(t, os.WriteFile(stale, []byte("# an older release's doc\n"), 0o644))
	orphan := filepath.Join(dir, "workflows", "orphaned-example.md")
	require.NoError(t, os.WriteFile(orphan, []byte("# gone from the image\n"), 0o644))
	foreignRoot := filepath.Join(dir, "operator-notes.md")
	require.NoError(t, os.WriteFile(foreignRoot, []byte("mine\n"), 0o644))

	require.NoError(t, ensurePlatformDocs(dir, "v1"))
	got, err := os.ReadFile(stale)
	require.NoError(t, err)
	assert.Equal(t, string(embeddedDocFiles(t)["triggers/gate-script-patterns.md"]), string(got),
		"a stale doc is replaced by the embedded bytes")
	_, err = os.Stat(orphan)
	assert.ErrorIs(t, err, os.ErrNotExist, "a file dropped from the image is removed from its topic folder")
	_, err = os.Stat(foreignRoot)
	assert.NoError(t, err, "the root is never swept")
}

func TestEnsurePlatformDocs_LegacyRedirects(t *testing.T) {
	dir := t.TempDir()
	// An older release's layout: real files and dirs at the old paths.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "gate-script-patterns.md"), []byte("old\n"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "sprint-board-patterns"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "sprint-board-patterns", "code-story.md"), []byte("old\n"), 0o644))

	for i := 0; i < 2; i++ { // the second pass is the idempotent re-run
		require.NoError(t, ensurePlatformDocs(dir, "v1"))
		for old, target := range legacyDocRedirects {
			got, err := os.Readlink(filepath.Join(dir, old))
			require.NoError(t, err, "%s must be a redirect symlink", old)
			assert.Equal(t, target, got)
		}
	}
	b, err := os.ReadFile(filepath.Join(dir, "sprint-board-patterns", "code-story.md"))
	require.NoError(t, err, "old paths keep resolving through the redirect")
	assert.Equal(t, string(embeddedDocFiles(t)["sprint-board/code-story.md"]), string(b))
	b, err = os.ReadFile(filepath.Join(dir, "gate-script-patterns.md"))
	require.NoError(t, err)
	assert.Equal(t, string(embeddedDocFiles(t)["triggers/gate-script-patterns.md"]), string(b))
}

func TestEnsurePlatformDocs_ErrorPaths(t *testing.T) {
	t.Run("dst dir path is an existing file", func(t *testing.T) {
		blocker := filepath.Join(t.TempDir(), "docs")
		require.NoError(t, os.WriteFile(blocker, []byte("a file where the dir belongs"), 0o644))
		err := ensurePlatformDocs(blocker, "v1")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "platform-docs dir", "wrapped with the step's identity")
	})

	t.Run("one blocked file never costs the rest of the tree", func(t *testing.T) {
		dir := t.TempDir()
		blocked := filepath.Join(dir, "sprint-board", "code-story.md")
		require.NoError(t, os.MkdirAll(blocked, 0o755))
		err := ensurePlatformDocs(dir, "v1")
		require.Error(t, err, "rename of the temp file onto a directory must surface an error")
		assert.Contains(t, err.Error(), "platform-docs rename")
		// Every other doc still landed.
		for rel := range embeddedDocFiles(t) {
			if rel == "sprint-board/code-story.md" {
				continue
			}
			_, statErr := os.Stat(filepath.Join(dir, filepath.FromSlash(rel)))
			assert.NoError(t, statErr, "%s must still materialize", rel)
		}
		entries, readErr := os.ReadDir(filepath.Join(dir, "sprint-board"))
		require.NoError(t, readErr)
		for _, e := range entries {
			assert.False(t, strings.HasPrefix(e.Name(), ".platform-docs-"), "no temp strays: %s", e.Name())
		}
	})

	t.Run("a symlinked topic folder is replaced, never followed", func(t *testing.T) {
		dir := t.TempDir()
		victim := t.TempDir()
		require.NoError(t, os.Symlink(victim, filepath.Join(dir, "triggers")))
		require.NoError(t, ensurePlatformDocs(dir, "v1"))
		info, err := os.Lstat(filepath.Join(dir, "triggers"))
		require.NoError(t, err)
		assert.True(t, info.IsDir(), "the link is replaced with a real folder")
		entries, err := os.ReadDir(victim)
		require.NoError(t, err)
		assert.Empty(t, entries, "nothing is written through the planted link")
	})
}

// sanity: the index's folder table and topicFolders agree in order-free terms.
func TestPlatformDocs_TopicFoldersAreTheExpectedSet(t *testing.T) {
	got := topicFolders(t)
	sort.Strings(got)
	assert.Equal(t, []string{"ci", "sprint-board", "triggers", "workflows"}, got,
		"a new topic folder needs its README and an index entry (the index pin enforces both)")
}
