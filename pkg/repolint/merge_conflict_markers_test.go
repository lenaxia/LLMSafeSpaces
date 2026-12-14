// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package repolint

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fixture with the EXACT shape the #2320 merge shipped to main on
// 2026-12-14: an unresolved conflict around two ledger entries, both
// sides' text present, markers flush-left.
const conflictFixture = `# Changelog

## [Unreleased]

<<<<<<< HEAD
### Fixed — pi sessions duplicated user messages
- body one
=======
### Added — the make-demo front door
- body two
>>>>>>> dc76861ba (feat(local): make demo)
`

func writeLedger(t *testing.T, root, rel, content string) {
	t.Helper()
	full := filepath.Join(root, rel)
	require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
	require.NoError(t, os.WriteFile(full, []byte(content), 0o644))
}

func TestMergeConflictMarkersCheck_CleanTree(t *testing.T) {
	dir := t.TempDir()
	writeLedger(t, dir, "CHANGELOG.md", "# Changelog\n\n## [Unreleased]\n\n### Added — something\n- body\n")
	writeLedger(t, dir, "COORDINATE.md", "| row | status |\n|-----|--------|\n")
	writeLedger(t, dir, "worklogs/0001_2026-01-01_example.md", "# Worklog\n\ntext\n")
	rep, err := MergeConflictMarkersCheck(dir)
	require.NoError(t, err)
	assert.True(t, rep.OK(), "clean ledgers pass: %s", rep)
}

func TestMergeConflictMarkersCheck_DetectsCommittedMarkers(t *testing.T) {
	dir := t.TempDir()
	writeLedger(t, dir, "CHANGELOG.md", conflictFixture)
	writeLedger(t, dir, "COORDINATE.md", conflictFixture)
	rep, err := MergeConflictMarkersCheck(dir)
	require.NoError(t, err)
	assert.False(t, rep.OK(), "committed conflict markers must fail")
	assert.Len(t, rep.Violations, 6, "open + separator + close per ledger file")
	assert.Contains(t, rep.String(), "dc76861ba", "report names the incident shape")
	assert.Contains(t, rep.String(), "#2320", "report cites the originating incident")
}

func TestMergeConflictMarkersCheck_MissingLedgersAreNotAnError(t *testing.T) {
	dir := t.TempDir() // no CHANGELOG, no COORDINATE, no worklogs/
	rep, err := MergeConflictMarkersCheck(dir)
	require.NoError(t, err)
	assert.True(t, rep.OK(), "a fresh tree without ledgers is not a violation")
}

func TestMergeConflictMarkersCheck_FencedQuotingIsNotAViolation(t *testing.T) {
	// A worklog legitimately QUOTING the incident's markers inside a
	// fenced code block (the documentation of THIS rule will do exactly
	// that) must not trip the scan — fences are quoted text, not markup.
	dir := t.TempDir()
	writeLedger(t, dir, "worklogs/0002_2026-01-01_incident.md", "# Worklog\n\nThe merge shipped literal markers:\n\n"+
		"```\n"+
		"<<<<<<< HEAD\n"+
		"=======\n"+
		">>>>>>> other-branch\n"+
		"```\n\nDone.\n")
	rep, err := MergeConflictMarkersCheck(dir)
	require.NoError(t, err)
	assert.True(t, rep.OK(), "fenced conflict-marker quotations are not live markers: %s", rep)
}

func TestMergeConflictMarkersCheck_SetextUnderlineIsNotAViolation(t *testing.T) {
	// A flush-left run of 7 equals OUTSIDE a conflict region is a legal
	// markdown setext H1 underline — the separator pattern is only
	// flagged between a live OPEN and CLOSE.
	dir := t.TempDir()
	writeLedger(t, dir, "CHANGELOG.md", "Title\n=======\n\nbody\n")
	rep, err := MergeConflictMarkersCheck(dir)
	require.NoError(t, err)
	assert.True(t, rep.OK(), "setext underline without a conflict region passes: %s", rep)
}

func TestMergeConflictMarkersCheck_OrphanCloseStillFlagged(t *testing.T) {
	dir := t.TempDir()
	writeLedger(t, dir, "COORDINATE.md", "| row |\n>>>>>>> dc76861ba\n")
	rep, err := MergeConflictMarkersCheck(dir)
	require.NoError(t, err)
	assert.False(t, rep.OK(), "a close marker without its open is still a committed marker")
	assert.Len(t, rep.Violations, 1)
}

// The live-tree guard: the repository's own ledgers must stay clean.
// Green at birth (verified on the recovery branch for the #2320 reland);
// red the moment any rebase ships markers again.
func TestMergeConflictMarkersCheck_RepoTree(t *testing.T) {
	root, err := filepath.Abs("../..")
	require.NoError(t, err)
	rep, err := MergeConflictMarkersCheck(root)
	require.NoError(t, err)
	assert.True(t, rep.OK(), "shared ledgers must carry no unresolved conflict markers: %s", rep)
}
