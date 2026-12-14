// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package repolint

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// MergeConflictMarkersReport lists the ledger lines still carrying
// unresolved git merge-conflict markers.
type MergeConflictMarkersReport struct {
	Violations []string
}

func (r MergeConflictMarkersReport) OK() bool { return len(r.Violations) == 0 }

func (r MergeConflictMarkersReport) String() string {
	if r.OK() {
		return "ok: no unresolved merge-conflict markers in the shared ledgers"
	}
	var b strings.Builder
	b.WriteString("unresolved git merge-conflict markers committed into the shared ledgers (the release and merge-queue machinery parses these files — a tree in this state is not mergeable-clean):\n")
	for _, v := range r.Violations {
		fmt.Fprintf(&b, "  - %s\n", v)
	}
	b.WriteString("resolve the conflict keeping BOTH sides' entries (the ledgers are append-shared, never winner-take-all), and never commit the marker lines themselves.\n")
	b.WriteString("Originating incident: 2026-12-14 — the botched single-commit rewrite of PR #2320 shipped literal markers into CHANGELOG.md and COORDINATE.md (review flagged at 03:54Z, one minute after the 03:48Z merge); this check makes that class a pre-commit/CI failure instead of a post-merge archeology dig.\n")
	return b.String()
}

// conflictMarkerOpen / conflictMarkerClose match git's annotated conflict
// pair (`<<<<<<< HEAD`, `>>>>>>> branch-or-commit`) — every unresolved
// conflict carries both, flush-left. conflictMarkerSep is the bare
// `=======` separator, flagged ONLY inside a region an open marker
// already opened: flush-left 7-equals alone is a legal markdown setext
// underline elsewhere, so a context-free flag would false-positive.
var (
	conflictMarkerOpen  = regexp.MustCompile(`^<{7}(?: |$)`)
	conflictMarkerClose = regexp.MustCompile(`^>{7}(?: |$)`)
	conflictMarkerSep   = regexp.MustCompile(`^={7}$`)
)

// describeMarker renders the violation with the offending line's own
// annotation (the branch/commit the rebase could not resolve) so the
// report tells the human WHICH rewrite left the markers, capped to keep
// ledger lines from flooding the output.
func describeMarker(rel string, lineNo int, line string) string {
	text := strings.TrimSpace(line)
	if len(text) > 96 {
		text = text[:93] + "..."
	}
	return fmt.Sprintf("%s:%d: unresolved conflict marker — %q", rel, lineNo, text)
}

// mergeConflictMarkerTargets are the SHARED LEDGERS — the files the
// release verification and the merge-queue machinery parse. Deliberately
// scoped, not repo-wide: design docs, worklogs quoting incidents, and
// test fixtures legitimately EMBED conflict-marker text inside fenced
// code blocks (fenced regions are skipped below), and a whole-tree scan
// would trade a real guard for noise. The ledgers are where marker
// corruption does silent damage (release notes minted from a marked-up
// CHANGELOG; the coordination ledger read by every worker).
func mergeConflictMarkerTargets(root string) ([]string, error) {
	targets := []string{"CHANGELOG.md", "COORDINATE.md"}
	entries, err := os.ReadDir(filepath.Join(root, "worklogs"))
	if err != nil {
		if os.IsNotExist(err) {
			return targets, nil
		}
		return nil, err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		targets = append(targets, filepath.Join("worklogs", e.Name()))
	}
	sort.Strings(targets)
	return targets, nil
}

// isFenceToggle reports whether the line opens/closes a fenced code
// block (``` or ~~~, up to three spaces of indent — the CommonMark
// fence forms). Content inside fences is QUOTED text, not live markup.
func isFenceToggle(line string) bool {
	trimmed := strings.TrimLeft(line, " ")
	if len(line)-len(trimmed) > 3 {
		return false
	}
	return strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~")
}

// MergeConflictMarkersCheck fails when any shared ledger still carries
// an unresolved merge-conflict marker outside a fenced code block. This
// is the mechanical guard for the failure mode the #2320 merge proved
// real: a branch rewritten with an unresolved rebase passes every code
// test (the markers live in docs) and corrupts the ledgers on merge.
func MergeConflictMarkersCheck(root string) (MergeConflictMarkersReport, error) {
	targets, err := mergeConflictMarkerTargets(root)
	if err != nil {
		return MergeConflictMarkersReport{}, err
	}
	var violations []string
	for _, rel := range targets {
		data, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			if os.IsNotExist(err) {
				continue // a ledger file may legitimately not exist yet (fresh trees)
			}
			return MergeConflictMarkersReport{}, fmt.Errorf("read %s: %w", rel, err)
		}
		inFence := false
		inConflict := false
		for i, line := range strings.Split(string(data), "\n") {
			line = strings.TrimRight(line, "\r")
			if isFenceToggle(line) {
				inFence = !inFence
				continue
			}
			if inFence {
				continue
			}
			switch {
			case conflictMarkerOpen.MatchString(line):
				violations = append(violations, describeMarker(rel, i+1, line))
				inConflict = true
			case conflictMarkerClose.MatchString(line):
				violations = append(violations, describeMarker(rel, i+1, line))
				inConflict = false
			case inConflict && conflictMarkerSep.MatchString(line):
				violations = append(violations, describeMarker(rel, i+1, line))
			}
		}
	}
	return MergeConflictMarkersReport{Violations: violations}, nil
}
