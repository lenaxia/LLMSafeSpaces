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

// The exact shape PR #2341's merged head shipped to main on 2026-12-14:
// the botched post-approval rebase resolved the CHANGELOG conflict by
// stacking BOTH sides' bullets — and re-added version headings that
// already existed, 12097 headings in 20693 lines (189 distinct heading
// texts duplicated) on the corrupted head ae6990ffd.
const stackedHeadingsFixture = `# Changelog

## [Unreleased]

### Fixed — the honest thing

- body one
## [0.44.45] — 2026-12-13

### Fixed

- original bullets
## [0.44.45] — 2026-12-13

### Fixed

- the rebase's SECOND copy of the same release
## [0.44.45] — 2026-12-13

### Fixed

- a third stacked copy
`

func TestChangelogDuplicateVersionHeadingsCheck_DetectsStackedHeadings(t *testing.T) {
	dir := t.TempDir()
	writeLedger(t, dir, "CHANGELOG.md", stackedHeadingsFixture)
	rep, err := ChangelogDuplicateVersionHeadingsCheck(dir)
	require.NoError(t, err)
	assert.False(t, rep.OK(), "stacked duplicate version headings must fail")
	assert.Len(t, rep.Violations, 2, "the 2nd and 3rd copies are the violations; the 1st stands")
	assert.Contains(t, rep.String(), "duplicate version heading")
	assert.Contains(t, rep.String(), "#2341", "report cites the originating incident")
}

func TestChangelogDuplicateVersionHeadingsCheck_CleanChangelog(t *testing.T) {
	dir := t.TempDir()
	writeLedger(t, dir, "CHANGELOG.md", "# Changelog\n\n## [Unreleased]\n\n### Fixed\n- body\n\n## [0.44.45] — 2026-12-13\n\n### Fixed\n- body\n")
	rep, err := ChangelogDuplicateVersionHeadingsCheck(dir)
	require.NoError(t, err)
	assert.True(t, rep.OK(), "one heading per release passes: %s", rep)
}

// placeholderRunFixture is the 2026-12-16 corruption shape: the release
// template's bracket-less `## Placeholder` heading — invisible to the
// original `## [`-only matcher — stacked N-deep after the
// link-reference block, doubling on every squash-merge (2,048 → 4,096 →
// 8,192 across the #2365/#2366 merges) while every lint lane stayed
// green.
const placeholderRunFixture = `# Changelog

## [0.44.50] - 2026-12-15

### Fixed

- body

[0.44.50]: https://example.com/compare
## Placeholder
## Placeholder
## Placeholder
`

// TestChangelogDuplicateHeadingsCheck_DetectsThePlaceholderRun (born-red
// against the shipped guard): the bracket-less template heading is a
// `##` heading like any other — a repeated run fails the BROAD check the
// runner now uses, while the narrow version-only matcher it superseded
// stays blind (the regression's exact posture).
func TestChangelogDuplicateHeadingsCheck_DetectsThePlaceholderRun(t *testing.T) {
	dir := t.TempDir()
	writeLedger(t, dir, "CHANGELOG.md", placeholderRunFixture)

	broad, err := ChangelogDuplicateHeadingsCheck(dir)
	require.NoError(t, err)
	assert.False(t, broad.OK(), "a stacked Placeholder run must fail the broad check")
	assert.Len(t, broad.Violations, 2, "the 2nd and 3rd Placeholder copies are the violations")
	assert.Contains(t, broad.String(), "Placeholder")

	narrow, err := ChangelogDuplicateVersionHeadingsCheck(dir)
	require.NoError(t, err)
	assert.True(t, narrow.OK(), "the superseded `## [`-only matcher stays blind — the regression's exact posture, pinned so the blind spot is documented, never re-armed")
}

// TestChangelogDuplicateHeadingsCheck_SinglePlaceholderPasses: ONE
// Placeholder is the release template's legitimate working state — the
// guard fails on the RUN, never on the template itself.
func TestChangelogDuplicateHeadingsCheck_SinglePlaceholderPasses(t *testing.T) {
	dir := t.TempDir()
	writeLedger(t, dir, "CHANGELOG.md", "# Changelog\n\n## [Unreleased]\n\n### Fixed\n- body\n\n[0.44.45]: https://example.com/compare\n## Placeholder\n")
	rep, err := ChangelogDuplicateHeadingsCheck(dir)
	require.NoError(t, err)
	assert.True(t, rep.OK(), "a single template Placeholder passes: %s", rep)
}

func TestChangelogDuplicateVersionHeadingsCheck_FencedQuotingIsNotAViolation(t *testing.T) {
	// A changelog legitimately QUOTING a heading inside a fenced code
	// block (the documentation of THIS rule will do exactly that) must
	// not trip the scan — fences are quoted text, not live markup.
	dir := t.TempDir()
	writeLedger(t, dir, "CHANGELOG.md", "## [0.44.45] — 2026-12-13\n\nbody\n\n```\n## [0.44.45] — 2026-12-13\n```\n")
	rep, err := ChangelogDuplicateVersionHeadingsCheck(dir)
	require.NoError(t, err)
	assert.True(t, rep.OK(), "fenced heading quotations are not live headings: %s", rep)
}

func TestChangelogDuplicateVersionHeadingsCheck_MissingChangelogIsNotAnError(t *testing.T) {
	dir := t.TempDir() // no CHANGELOG.md
	rep, err := ChangelogDuplicateVersionHeadingsCheck(dir)
	require.NoError(t, err)
	assert.True(t, rep.OK(), "a fresh tree without a changelog is not a violation")
}

// The live-tree guard the PR #2341 post-merge audit asked for by name:
// the repository's own CHANGELOG must carry no duplicated `## [` version
// heading. Green on the post-janitor main (194 headings, 0 duplicated);
// red the moment a rebase stacks a heading block again. Born-red
// verified against the corrupted merged head ae6990ffd's actual
// CHANGELOG (189 duplicated heading texts → 11907 violations — the
// per-line check counts every re-add beyond the first occurrence:
// 12097 headings − 190 distinct texts).
func TestRepolint_ChangelogNoDuplicatedVersionHeadings(t *testing.T) {
	root, err := filepath.Abs("../..")
	require.NoError(t, err)
	rep, err := ChangelogDuplicateVersionHeadingsCheck(root)
	require.NoError(t, err)
	assert.True(t, rep.OK(), "CHANGELOG.md must carry one `## [` heading per release: %s", rep)
}
