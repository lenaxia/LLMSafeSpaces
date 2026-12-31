// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// claim_release_scan_test.go — the claim-release fragments' guard pin
// (tsk-solvent-hammer-upholds): every claim-clearing write in pkg/board
// composes claimReleaseSQL / claimReleaseKeepImplementerSQL /
// claimEndSQL (claim_release.go). Before the fragments, 23 inline
// copies cleared drifting column sets — AdoptProject's force-clear left
// the lease, the persona provenance, the nudge ladder and a typed wait
// on an unclaimed backlog row. This source scan fails on a new raw
// spelling, naming file and line.
//
// The allowlist is claim_release.go alone (the fragments' definitions);
// _test.go files are exempt (fixtures seed and assert raw shapes).

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// rawClaimClear matches a raw claim-ending column write — the two
// columns only a claim release clears (a mint SETS them, never NULLs).
var rawClaimClear = regexp.MustCompile(`(?i)\b(claim_token|lease_expires_at)\s*=\s*NULL\b`)

// claimReleaseAllowlist names the files allowed to spell the raw clear.
var claimReleaseAllowlist = map[string]bool{
	"claim_release.go": true,
}

func TestScan_ClaimClearsUseReleaseFragments(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate this test file")
	}
	dir := filepath.Dir(thisFile)
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	scanned := 0
	for _, f := range files {
		base := filepath.Base(f)
		if strings.HasSuffix(base, "_test.go") || claimReleaseAllowlist[base] {
			continue
		}
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		scanned++
		for i, line := range strings.Split(string(raw), "\n") {
			if m := rawClaimClear.FindString(line); m != "" {
				t.Errorf("%s:%d: raw %q — compose claimReleaseSQL / claimReleaseKeepImplementerSQL / claimEndSQL (pkg/board/claim_release.go) instead", base, i+1, m)
			}
		}
	}
	if scanned < 20 {
		t.Fatalf("scanned only %d source files — the scan lost the package", scanned)
	}
}

// TestClaimReleaseFragments_Columns pins each fragment's column set:
// the shared claim-episode columns in all three, the identity columns
// exactly as each variant documents.
func TestClaimReleaseFragments_Columns(t *testing.T) {
	shared := []string{
		"claim_token=NULL", "lease_expires_at=NULL", "claim_persona=NULL",
		"claim_incremented_attempts=false", "nudge_id=NULL", "nudged_at=NULL",
		"last_heartbeat_at=NULL", "busy_renews=0", "no_advance_renews=0",
		"wait_on=NULL", "wait_reason=NULL",
	}
	for name, frag := range map[string]string{
		"claimEndSQL": claimEndSQL, "claimReleaseKeepImplementerSQL": claimReleaseKeepImplementerSQL, "claimReleaseSQL": claimReleaseSQL,
	} {
		for _, col := range shared {
			if !strings.Contains(frag, col) {
				t.Errorf("%s misses %s", name, col)
			}
		}
	}
	cases := []struct {
		name              string
		frag              string
		clearsAssignee    bool
		clearsImplementer bool
	}{
		{"claimEndSQL", claimEndSQL, false, false},
		{"claimReleaseKeepImplementerSQL", claimReleaseKeepImplementerSQL, true, false},
		{"claimReleaseSQL", claimReleaseSQL, true, true},
	}
	for _, c := range cases {
		if got := strings.Contains(c.frag, "assignee_session=NULL"); got != c.clearsAssignee {
			t.Errorf("%s: assignee_session=NULL present=%v, want %v", c.name, got, c.clearsAssignee)
		}
		if got := strings.Contains(c.frag, "implementer_session"); got != c.clearsImplementer {
			t.Errorf("%s: implementer_session present=%v, want %v", c.name, got, c.clearsImplementer)
		}
	}
}
