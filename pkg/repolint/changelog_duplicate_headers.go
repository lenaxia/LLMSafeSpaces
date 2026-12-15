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

// ChangelogDuplicateHeadersReport lists the CHANGELOG.md version headers
// that appear more than once in the live ledger.
type ChangelogDuplicateHeadersReport struct {
	Violations []string
}

func (r ChangelogDuplicateHeadersReport) OK() bool { return len(r.Violations) == 0 }

func (r ChangelogDuplicateHeadersReport) String() string {
	if r.OK() {
		return "ok: every CHANGELOG.md version header appears exactly once"
	}
	var b strings.Builder
	b.WriteString("duplicate version headers in CHANGELOG.md (the release machinery sweeps [Unreleased] into a versioned section and the merge-queue collapses stacked lanes; a doubled header means the file's history was doubled — release notes minted from it are corrupted):\n")
	for _, v := range r.Violations {
		fmt.Fprintf(&b, "  - %s\n", v)
	}
	b.WriteString("restore the single-header history (git show <last-good>:CHANGELOG.md) and re-apply only the intended entries; never merge a doubled file.\n")
	b.WriteString("Originating incident: 2026-12-14 — PR #2344's post-approval branch rewrite shipped CHANGELOG.md with every version header 256× (+37,059 duplicate lines) into main; review round 2 caught it post-merge and main was repaired by 45017cd48's header collapse. This check makes that class a pre-merge/CI failure instead of a post-merge archeology dig.\n")
	return b.String()
}

// versionHeader matches a CHANGELOG version heading — `## [Unreleased]`,
// `## [0.44.47] - 2026-12-14` — flush-left, exactly the release-ledger
// shape. Sub-sections (`###`) and prose mentions don't match; only a
// genuine flush-left `## [ … ]` heading is counted.
var versionHeader = regexp.MustCompile(`^## \[([^\]]+)\]`)

// ChangelogDuplicateHeadersCheck fails when any CHANGELOG.md version
// heading appears more than once outside a fenced code block. This is
// the mechanical guard for the failure mode the #2344 merge proved
// real: a branch rewrite that doubles the changelog passes every code
// test (the duplication lives in docs) and ships corrupted release
// notes to main. Scoped to CHANGELOG.md deliberately — worklogs and
// design docs legitimately QUOTE the incident's stacked headers inside
// fenced blocks (the documentation of this rule does exactly that), and
// the COORDINATE ledger carries no version headings at all.
func ChangelogDuplicateHeadersCheck(root string) (ChangelogDuplicateHeadersReport, error) {
	data, err := os.ReadFile(filepath.Join(root, "CHANGELOG.md"))
	if err != nil {
		if os.IsNotExist(err) {
			return ChangelogDuplicateHeadersReport{}, nil // a fresh tree may not have the ledger yet
		}
		return ChangelogDuplicateHeadersReport{}, fmt.Errorf("read CHANGELOG.md: %w", err)
	}
	counts := map[string]int{}
	firstLine := map[string]int{}
	inFence := false
	for i, line := range strings.Split(string(data), "\n") {
		line = strings.TrimRight(line, "\r")
		if isFenceToggle(line) {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if m := versionHeader.FindStringSubmatch(line); m != nil {
			if _, seen := counts[m[1]]; !seen {
				firstLine[m[1]] = i + 1
			}
			counts[m[1]]++
		}
	}
	var dupes []string
	for header, n := range counts {
		if n > 1 {
			dupes = append(dupes, header)
		}
	}
	sort.Strings(dupes)
	var violations []string
	for _, header := range dupes {
		violations = append(violations, fmt.Sprintf(
			"CHANGELOG.md:%d: version header [%s] appears %d times", firstLine[header], header, counts[header]))
	}
	return ChangelogDuplicateHeadersReport{Violations: violations}, nil
}
