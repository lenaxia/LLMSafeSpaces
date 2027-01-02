// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The claim_token-writer lint (design 0082 §4.2, story S2): the seat
// class rides the claim. Every SQL literal in pkg/board that ASSIGNS
// claim_token (a mint or a clear) must also write claim_admission in the
// same statement text — a mint stamps its class, a clear drops it (NULL
// reads as admitted, so a missed writer fails safe, but the lint keeps
// the pairing total). The shape follows #2577's txacquire lint: a source
// walk, no runtime cost.
//
// The second rule is §4.7's: every in_progress ∧ claim_token UPDATE that
// is not an admission gains the effective-pause and queued terms. Those
// terms are story S2b's; until it lands, the writers that lack them are
// pinned below as a RATCHET — a new offender fails, and an entry that no
// longer offends must be deleted.

var claimTokenAssign = regexp.MustCompile(`claim_token\s*=\s*(NULL|\$\d+|gen_random_uuid\(\))`)

type sqlLit struct {
	file, fn string
	text     string
	line     int
}

func boardSQLLiterals(t *testing.T) []sqlLit {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var out []sqlLit
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		fset := token.NewFileSet()
		af, err := parser.ParseFile(fset, f, src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range af.Decls {
			name := "<decl>"
			switch x := d.(type) {
			case *ast.FuncDecl:
				name = x.Name.Name
			case *ast.GenDecl:
				for _, sp := range x.Specs {
					if vs, ok := sp.(*ast.ValueSpec); ok && len(vs.Names) > 0 {
						name = vs.Names[0].Name
					}
				}
			}
			ast.Inspect(d, func(n ast.Node) bool {
				bl, ok := n.(*ast.BasicLit)
				if !ok || bl.Kind != token.STRING {
					return true
				}
				v, err := strconv.Unquote(bl.Value)
				if err != nil {
					return true
				}
				out = append(out, sqlLit{file: f, fn: name, text: v, line: fset.Position(bl.Pos()).Line})
				return true
			})
		}
	}
	return out
}

// isAssignment reports whether the match at idx is a SET assignment, not
// a predicate (a WHERE/AND/OR context earlier in the same literal).
func isAssignment(text string, idx int) bool {
	if !strings.Contains(text, ",") && !strings.Contains(strings.ToUpper(text), "SET") {
		return false // a bare predicate fragment (claimPredicate = "claim_token=$2")
	}
	before := text[:idx]
	if strings.Contains(strings.ToUpper(before), "WHERE") {
		return false
	}
	fields := strings.Fields(before)
	if len(fields) > 0 {
		last := strings.ToUpper(fields[len(fields)-1])
		if last == "AND" || last == "OR" {
			return false
		}
	}
	return true
}

func TestLint_ClaimTokenWritersSetClaimAdmission(t *testing.T) {
	writers := 0
	for _, l := range boardSQLLiterals(t) {
		for _, m := range claimTokenAssign.FindAllStringIndex(l.text, -1) {
			if !isAssignment(l.text, m[0]) {
				continue
			}
			writers++
			if !strings.Contains(l.text, "claim_admission") {
				t.Errorf("%s:%d (%s) writes claim_token without claim_admission — every mint stamps its seat class and every clear drops it (design 0082 §4.2)", l.file, l.line, l.fn)
			}
			break
		}
	}
	if writers < 20 {
		t.Fatalf("the lint saw only %d claim_token writers — the walk is incomplete", writers)
	}
}

// pauseQueuedTermRatchet lists the in_progress ∧ claim_token UPDATEs that
// still lack the effective-pause and queued terms (file:declaration).
// S2b adds the terms and empties this list.
var pauseQueuedTermRatchet = map[string]bool{
	"due_mark.go:ConsumeTurnEnd":                     true,
	"generation_health.go:RecordGenerationUnhealthy": true,
	"ladder_v3.go:presenceDueMarkScan":               true,
	"quiet_wake.go:stampQuietWakeTx":                 true,
	"reconciler.go:rc1Reclaims":                      true,
	"service.go:AdoptProject":                        true,
	"session_hung.go:RecordSessionHung":              true,
	"stage.go:ReportThrottle":                        true,
}

var inProgressPred = regexp.MustCompile(`stage\s*=\s*'in_progress'`)

func TestLint_InProgressClaimWritersCarryPauseAndQueuedTerms(t *testing.T) {
	offenders := map[string]bool{}
	for _, l := range boardSQLLiterals(t) {
		up := strings.ToUpper(l.text)
		if !strings.Contains(up, "UPDATE") {
			continue
		}
		w := strings.Index(up, "WHERE")
		if w < 0 {
			continue
		}
		where := l.text[w:]
		if !inProgressPred.MatchString(where) || !strings.Contains(where, "claim_token") {
			continue
		}
		if strings.Contains(where, "paused") && strings.Contains(where, "queued") {
			continue
		}
		offenders[l.file+":"+l.fn] = true
	}
	var fresh, stale []string
	for k := range offenders {
		if !pauseQueuedTermRatchet[k] {
			fresh = append(fresh, k)
		}
	}
	for k := range pauseQueuedTermRatchet {
		if !offenders[k] {
			stale = append(stale, k)
		}
	}
	sort.Strings(fresh)
	sort.Strings(stale)
	for _, k := range fresh {
		t.Errorf("%s: an in_progress ∧ claim_token UPDATE without the effective-pause and queued terms (design 0082 §4.7) — add them, or (pre-S2b only) pin it in pauseQueuedTermRatchet", k)
	}
	for _, k := range stale {
		t.Errorf("%s: pinned in pauseQueuedTermRatchet but no longer offends — delete the entry", k)
	}
}
