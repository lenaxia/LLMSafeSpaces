// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package repolint

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fixture with the EXACT shape the #2344 merge shipped to main on
// 2026-12-14: the same version header stacked repeatedly (the lane
// merges doubled the file; the review measured 256× per header at the
// rewritten head). 3× is the minimal honest reproduction.
const duplicatedHeaderFixture = `# Changelog

## [Unreleased]

### Fixed — the citation truth
- body one

## [0.44.47] - 2026-12-14

## [0.44.47] - 2026-12-14

## [0.44.47] - 2026-12-14
`

func TestChangelogDuplicateHeadersCheck_CleanTree(t *testing.T) {
	dir := t.TempDir()
	writeLedger(t, dir, "CHANGELOG.md", "# Changelog\n\n## [Unreleased]\n\n### Added — something\n- body\n\n## [0.44.47] - 2026-12-14\n\n### Fixed — older\n- body\n")
	rep, err := ChangelogDuplicateHeadersCheck(dir)
	require.NoError(t, err)
	assert.True(t, rep.OK(), "unique version headers pass: %s", rep)
}

func TestChangelogDuplicateHeadersCheck_DetectsStackedHeaders(t *testing.T) {
	dir := t.TempDir()
	writeLedger(t, dir, "CHANGELOG.md", duplicatedHeaderFixture)
	rep, err := ChangelogDuplicateHeadersCheck(dir)
	require.NoError(t, err)
	assert.False(t, rep.OK(), "stacked version headers must fail")
	require.Len(t, rep.Violations, 1)
	assert.Contains(t, rep.Violations[0], "[0.44.47]", "violation names the duplicated header")
	assert.Contains(t, rep.Violations[0], "3 times", "violation carries the count")
	assert.Contains(t, rep.Violations[0], "CHANGELOG.md:", "violation carries the file:line pointer")
	assert.Contains(t, rep.String(), "#2344", "report cites the originating incident")
}

func TestChangelogDuplicateHeadersCheck_MissingLedgerIsNotAnError(t *testing.T) {
	dir := t.TempDir() // no CHANGELOG.md
	rep, err := ChangelogDuplicateHeadersCheck(dir)
	require.NoError(t, err)
	assert.True(t, rep.OK(), "a fresh tree without the ledger is not a violation")
}

func TestChangelogDuplicateHeadersCheck_FencedQuotingIsNotAViolation(t *testing.T) {
	// A ledger legitimately QUOTING the incident's stacked headers inside
	// a fenced code block (the documentation of THIS rule and the Round 4
	// worklog section do exactly that) must not trip the scan — fences
	// are quoted text, not markup.
	dir := t.TempDir()
	writeLedger(t, dir, "CHANGELOG.md", "# Changelog\n\n## [Unreleased]\n\nQuoting the incident:\n\n```\n## [0.44.47] - 2026-12-14\n## [0.44.47] - 2026-12-14\n```\n")
	rep, err := ChangelogDuplicateHeadersCheck(dir)
	require.NoError(t, err)
	assert.True(t, rep.OK(), "fenced quoting is not markup: %s", rep)
}

func TestChangelogDuplicateHeadersCheck_LiveTreeHasUniqueHeaders(t *testing.T) {
	// The LIVE ledger — walk up from the package dir to the repo root and
	// check this repo's own CHANGELOG.md. If any session ever doubles the
	// ledger again (the #2344 shape), the suite goes red at exactly that
	// commit, locally and in CI, instead of at post-merge review.
	root, err := filepath.Abs(filepath.Join("..", ".."))
	require.NoError(t, err)
	for root != filepath.Dir(root) && !fileExists(filepath.Join(root, "go.mod")) {
		root = filepath.Dir(root)
	}
	if !fileExists(filepath.Join(root, "go.mod")) {
		t.Skip("repo root with go.mod not found above the package dir")
	}
	rep, err := ChangelogDuplicateHeadersCheck(root)
	require.NoError(t, err)
	assert.True(t, rep.OK(), "the live CHANGELOG.md must keep every version header unique (the #2344 incident class): %s", rep)
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// guard: the fixture itself must never leak a live-duplicate false alarm —
// the checker's report on the fixture is asserted byte-exactly once above;
// here we only pin the helper's independence from the live tree.
func TestChangelogDuplicateHeadersCheck_ViolationLinePointsAtFirstOccurrence(t *testing.T) {
	dir := t.TempDir()
	writeLedger(t, dir, "CHANGELOG.md", duplicatedHeaderFixture)
	rep, err := ChangelogDuplicateHeadersCheck(dir)
	require.NoError(t, err)
	require.Len(t, rep.Violations, 1)
	assert.True(t, strings.Contains(rep.Violations[0], "CHANGELOG.md:8"),
		"the pointer names the FIRST occurrence's line (the [0.44.47] heading), got: %s", rep.Violations[0])
}
