// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package covgate

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const mod = "github.com/x/m"

func mustProfile(t *testing.T, lanes ...string) *Profile {
	t.Helper()
	p := NewProfile()
	for i, l := range lanes {
		if err := p.AddProfile(strings.NewReader(l), i); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

func TestAddProfile_UnionAcrossLanesAndDuplicates(t *testing.T) {
	short := "mode: atomic\n" +
		mod + "/a/a.go:1.1,2.2 3 0\n" +
		mod + "/a/a.go:3.1,4.2 2 5\n" +
		// the same block from a second test binary (-coverpkg=./...)
		"mode: atomic\n" +
		mod + "/a/a.go:1.1,2.2 3 0\n"
	integ := "mode: set\n" + mod + "/a/a.go:1.1,2.2 3 1\n" + mod + "/b/b.go:1.1,1.9 4 0\n"
	p := mustProfile(t, short, integ)
	if p.Len() != 3 {
		t.Fatalf("distinct blocks = %d, want 3", p.Len())
	}
	r := BuildReport(p, mod, func(string) ([]string, error) { return nil, os.ErrNotExist })
	if r.Total.Stmts != 9 || r.Total.Covered != 5 || r.Total.ShortCov != 2 {
		t.Fatalf("total = %+v, want stmts 9 covered 5 shortCov 2", r.Total)
	}
	if got := r.Packages["a"]; got.Stmts != 5 || got.Covered != 5 || got.ShortCov != 2 {
		t.Fatalf("pkg a = %+v", got)
	}
	var buf bytes.Buffer
	if err := p.WriteProfile(&buf); err != nil {
		t.Fatal(err)
	}
	// the merged profile reads back to the same tally
	back := mustProfile(t, buf.String())
	if rb := BuildReport(back, mod, func(string) ([]string, error) { return nil, os.ErrNotExist }); rb.Total.Covered != 5 || rb.Total.Stmts != 9 {
		t.Fatalf("round-trip total = %+v", rb.Total)
	}
}

func TestAddProfile_Malformed(t *testing.T) {
	for _, in := range []string{"garbage\n", mod + "/a.go:1.1 2 3\n", mod + "/a.go:x.1,2.1 2 3\n"} {
		if err := NewProfile().AddProfile(strings.NewReader(in), 0); err == nil {
			t.Errorf("AddProfile(%q) = nil, want error", in)
		}
	}
	if err := NewProfile().AddProfile(strings.NewReader(""), MaxLanes); err == nil {
		t.Error("lane index out of range accepted")
	}
}

func TestIsErrorBranch_MatchesErrpathsHeuristic(t *testing.T) {
	cases := map[string]bool{
		"\treturn nil, err":                                 true,
		"\treturn fmt.Errorf(\"x: %w\", err)":               true,
		"\treturn errors.New(\"boom\")":                     true,
		"\treturn ErrNotFound":                              true,
		"\treturn errors.Wrap(e, \"x\")":                    true,
		"\thttp.Error(w, \"bad\", 400)":                     true,
		"\tc.JSON(http.StatusInternalServerError, gin.H{})": true,
		"\tc.JSON(http.StatusForbidden, x)":                 true,
		"\tc.JSON(http.StatusOK, x)":                        false,
		"\treturn nil":                                      false,
		"\treturn result, nil":                              false,
		"\tif err != nil {":                                 false, // the condition line alone is not the branch
		"\treturn strings.TrimSpace(errorless)":             false,
		"\twriteError(c, 500, \"x\")":                       true,
		"\treturn x // err is ignored here":                 true, // heuristic, as in errpaths.py
	}
	for src, want := range cases {
		if got := IsErrorBranch([]string{src}, 1, 1); got != want {
			t.Errorf("IsErrorBranch(%q) = %v, want %v", src, got, want)
		}
	}
	if IsErrorBranch([]string{"return err"}, 5, 6) {
		t.Error("out-of-range block classified as an error branch")
	}
}

func TestBuildReport_ErrorBranchesAndExclusions(t *testing.T) {
	src := map[string][]string{
		"a/a.go":       {"func f() error {", "\tif bad {", "\t\treturn err", "\t}", "\treturn nil", "}"},
		"a/a.pb.go":    {"return err"},
		"mocks/m.go":   {"return err"},
		"a/mocks/m.go": {"return err"},
		"b/b.go":       {"return fmt.Errorf(\"x\")"},
	}
	read := func(rel string) ([]string, error) {
		if l, ok := src[rel]; ok {
			return l, nil
		}
		return nil, os.ErrNotExist
	}
	short := "mode: set\n" +
		mod + "/a/a.go:2.10,4.3 1 0\n" + // the error arm, uncovered by -short
		mod + "/a/a.go:5.2,5.12 1 1\n" +
		mod + "/a/a.pb.go:1.1,1.9 1 0\n" +
		mod + "/mocks/m.go:1.1,1.9 1 0\n" +
		mod + "/a/mocks/m.go:1.1,1.9 1 0\n" +
		mod + "/b/b.go:1.1,1.9 1 1\n" +
		mod + "/c/gone.go:1.1,1.9 1 0\n"
	integ := "mode: set\n" + mod + "/a/a.go:2.10,4.3 1 1\n"
	r := BuildReport(mustProfile(t, short, integ), mod, read)
	a := r.Packages["a"]
	if a.ErrBlocks != 1 || a.ErrCovered != 1 || a.ErrShortCov != 0 {
		t.Fatalf("pkg a err = %+v, want 1 block covered by integration only (pb/mocks excluded)", a)
	}
	if b := r.Packages["b"]; b.ErrBlocks != 1 || b.ErrShortCov != 1 {
		t.Fatalf("pkg b err = %+v", b)
	}
	if r.Total.ErrBlocks != 2 {
		t.Fatalf("total err blocks = %d, want 2", r.Total.ErrBlocks)
	}
	if len(r.MissingSources) != 1 || r.MissingSources[0] != "c/gone.go" {
		t.Fatalf("missing = %v", r.MissingSources)
	}
	if r.Total.Stmts != 7 {
		t.Fatalf("total stmts = %d: statements of every file count (go tool cover parity)", r.Total.Stmts)
	}
}

func testPolicy() *Policy {
	p := &Policy{RatchetSlack: 2, DeltaMaxDrop: 1}
	p.Total.Stmt = 68
	p.Groups = []Group{
		{Name: "pkg/board", Packages: []string{"pkg/board"}, Stmt: 40, Err: 20, TargetStmt: 75, TargetErr: 50},
		{Name: "handlers/mcp*", Files: []string{"api/handlers/mcp*.go"}, Stmt: 60, Err: 30, TargetStmt: 80, TargetErr: 50},
	}
	return p
}

func summary(total Counts, groups map[string]Counts) *Summary {
	return &Summary{Version: SummaryVersion, Total: total, Groups: groups}
}

func TestGroupContains(t *testing.T) {
	g := testPolicy().Groups
	for f, want := range map[string]bool{
		"pkg/board/engine.go":         true,
		"pkg/board/engine_test.go":    true,
		"pkg/board/sub/x.go":          false, // subpackages are separate packages
		"pkg/boardx/x.go":             false,
		"api/handlers/mcp_servers.go": false, // that is group 1's question
	} {
		if got := g[0].Contains(f); got != want {
			t.Errorf("board.Contains(%q) = %v, want %v", f, got, want)
		}
	}
	if !g[1].Contains("api/handlers/mcp_servers_test.go") || g[1].Contains("api/handlers/orgs.go") {
		t.Error("file-glob group membership wrong")
	}
}

func TestCheckFloors(t *testing.T) {
	p := testPolicy()
	ok := summary(Counts{Stmts: 1000, Covered: 680},
		map[string]Counts{
			"pkg/board":     {Stmts: 100, Covered: 40, ErrBlocks: 10, ErrCovered: 2},
			"handlers/mcp*": {Stmts: 100, Covered: 60, ErrBlocks: 0},
		})
	if v := CheckFloors(ok, p); len(v) != 0 {
		t.Fatalf("at-floor summary violates: %v", v)
	}
	bad := summary(Counts{Stmts: 1000, Covered: 679},
		map[string]Counts{
			"pkg/board": {Stmts: 100, Covered: 39, ErrBlocks: 10, ErrCovered: 1},
		})
	v := CheckFloors(bad, p)
	got := map[string]bool{}
	for _, x := range v {
		got[x.Check+":"+x.Name] = true
		if x.String() == "" {
			t.Error("empty violation text")
		}
	}
	for _, want := range []string{"total:total", "stmt:pkg/board", "err:pkg/board", "empty:handlers/mcp*"} {
		if !got[want] {
			t.Errorf("missing violation %s in %v", want, v)
		}
	}
	// float noise at the printed precision never fails a floor
	edge := summary(Counts{Stmts: 3, Covered: 2}, nil)
	pp := &Policy{RatchetSlack: 2, DeltaMaxDrop: 1}
	pp.Total.Stmt = 66.7
	if v := CheckFloors(edge, pp); len(v) != 0 {
		t.Fatalf("66.67%% vs 66.7 floor: %v", v)
	}
}

func TestComputeDelta(t *testing.T) {
	p := testPolicy()
	base := summary(Counts{Stmts: 1000, Covered: 700}, map[string]Counts{
		"pkg/board":     {Stmts: 1000, Covered: 500},
		"handlers/mcp*": {Stmts: 100, Covered: 80},
	})
	pr := summary(Counts{Stmts: 1000, Covered: 690}, map[string]Counts{
		"pkg/board":     {Stmts: 1000, Covered: 489}, // -1.1 pts
		"handlers/mcp*": {Stmts: 100, Covered: 50},   // -30 pts
	})
	// only board touched: board blocks, the untouched mcp drop does not
	rows, v := ComputeDelta(base, pr, p, []string{"pkg/board/engine_test.go"}, nil)
	if len(v) != 1 || v[0].Name != "pkg/board" || !rows[0].Fail || rows[1].Fail {
		t.Fatalf("violations %v rows %+v", v, rows)
	}
	// exactly 1.0 pt is allowed ("more than 1 pt" blocks)
	pr.Groups["pkg/board"] = Counts{Stmts: 1000, Covered: 490}
	if _, v := ComputeDelta(base, pr, p, []string{"pkg/board/engine.go"}, nil); len(v) != 0 {
		t.Fatalf("a 1.0 pt drop blocked: %v", v)
	}
	// an intervening base-side change to the same group is inconclusive
	pr.Groups["pkg/board"] = Counts{Stmts: 1000, Covered: 400}
	rows, v = ComputeDelta(base, pr, p, []string{"pkg/board/engine.go"}, []string{"pkg/board/other.go"})
	if len(v) != 0 || !rows[0].Inconclusive {
		t.Fatalf("intervening change not inconclusive: %v %+v", v, rows[0])
	}
	// a group the base does not know is reported, not enforced
	delete(base.Groups, "pkg/board")
	if _, v := ComputeDelta(base, pr, p, []string{"pkg/board/engine.go"}, nil); len(v) != 0 {
		t.Fatalf("no-base group enforced: %v", v)
	}
	// rendering covers both arms
	if s := RenderDelta(rows, v, base, pr, p, ""); !strings.HasPrefix(s, CommentMarker) {
		t.Fatal("comment lacks its marker")
	}
	if s := RenderDelta(nil, nil, nil, pr, p, "no artifact"); !strings.Contains(s, "no artifact") {
		t.Fatal("degraded comment lacks the reason")
	}
}

func TestRatchet(t *testing.T) {
	p := testPolicy()
	p.Groups[0].Stmt, p.Groups[0].Err = 0, 0
	s := summary(Counts{Stmts: 1000, Covered: 745}, map[string]Counts{
		"pkg/board":     {Stmts: 1000, Covered: 600, ErrBlocks: 100, ErrCovered: 70},
		"handlers/mcp*": {Stmts: 1000, Covered: 500, ErrBlocks: 0},
	})
	// initial: min(target, measured-2) per group; total ratchets normally
	np, ch := Ratchet(p, s, true)
	if np.Groups[0].Stmt != 58 || np.Groups[0].Err != 50 {
		t.Fatalf("initial board floors = %.1f/%.1f, want 58/50 (min(75,58) / min(50,68))", np.Groups[0].Stmt, np.Groups[0].Err)
	}
	if np.Groups[1].Stmt != 48 || np.Groups[1].Err != 30 {
		t.Fatalf("initial mcp floors = %.1f/%.1f, want 48 (lowered to measured-2) / 30 (no err blocks: untouched)", np.Groups[1].Stmt, np.Groups[1].Err)
	}
	if np.Total.Stmt != 72.5 {
		t.Fatalf("total = %.1f, want 72.5", np.Total.Stmt)
	}
	if len(ch) == 0 || p.Groups[0].Stmt != 0 {
		t.Fatal("ratchet mutated its input or reported no change")
	}
	// monthly: only raises
	s.Groups["pkg/board"] = Counts{Stmts: 1000, Covered: 500, ErrBlocks: 100, ErrCovered: 90}
	np2, _ := Ratchet(np, s, false)
	if np2.Groups[0].Stmt != 58 || np2.Groups[0].Err != 88 {
		t.Fatalf("monthly board floors = %.1f/%.1f, want 58 (kept) / 88 (raised)", np2.Groups[0].Stmt, np2.Groups[0].Err)
	}
	if _, ch := Ratchet(np2, s, false); len(ch) != 0 {
		t.Fatalf("idempotent ratchet changed: %v", ch)
	}
	// the written policy re-parses
	b, err := np2.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParsePolicy(b); err != nil {
		t.Fatalf("ratcheted policy does not re-parse: %v\n%s", err, b)
	}
}

func TestParsePolicy_Rejects(t *testing.T) {
	for name, doc := range map[string]string{
		"unknown key": "total: {stmt: 68}\nratchetSlack: 2\ndeltaMaxDrop: 1\nbogus: 1\n",
		"no total":    "ratchetSlack: 2\ndeltaMaxDrop: 1\n",
		"no delta":    "total: {stmt: 68}\nratchetSlack: 2\n",
		"empty group": "total: {stmt: 68}\nratchetSlack: 2\ndeltaMaxDrop: 1\ngroups:\n- name: x\n",
		"dup group":   "total: {stmt: 68}\nratchetSlack: 2\ndeltaMaxDrop: 1\ngroups:\n- {name: x, packages: [a]}\n- {name: x, packages: [b]}\n",
		"bad floor":   "total: {stmt: 68}\nratchetSlack: 2\ndeltaMaxDrop: 1\ngroups:\n- {name: x, packages: [a], stmt: 101}\n",
	} {
		if _, err := ParsePolicy([]byte(doc)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestCoverageCommand(t *testing.T) {
	got, err := CoverageCommand("go test -timeout 300s -race -tags=integration -count=1 -run 'TestA|TestB' ./pkg/board/...", "/tmp/c/pg-01.out")
	if err != nil {
		t.Fatal(err)
	}
	want := "go test -covermode=atomic -coverpkg=./... -coverprofile=/tmp/c/pg-01.out -timeout 300s -tags=integration -count=1 -run 'TestA|TestB' ./pkg/board/..."
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	env, err := CoverageCommand(`OPENCODE_BINARY="${OPENCODE_BINARY}" go test -tags=integration ./x/`, "o.out")
	if err != nil || !strings.HasPrefix(env, `OPENCODE_BINARY="${OPENCODE_BINARY}" go test -covermode=atomic`) {
		t.Fatalf("env-prefixed rewrite = %q, %v", env, err)
	}
	for _, bad := range []string{"go test -cover ./x", "go test ./x && echo hi", "go test ./x; rm -rf /", "echo go testing"} {
		if _, err := CoverageCommand(bad, "o.out"); err == nil {
			t.Errorf("CoverageCommand(%q) accepted", bad)
		}
	}
}

func TestLaneCommands_Shapes(t *testing.T) {
	wf := `
jobs:
  j:
    steps:
      - uses: actions/checkout@v6
      - name: multi
        run: |
          # go test in a comment is ignored
          go test -timeout 1s -race \
            -count=1 \
            ./a/...
          go test ./b/
      - name: other
        run: psql -f x.sql
`
	cmds, err := LaneCommands([]byte(wf), "j")
	if err != nil {
		t.Fatal(err)
	}
	if len(cmds) != 2 || cmds[0].Command != "go test -timeout 1s -race -count=1 ./a/..." || cmds[1].Command != "go test ./b/" {
		t.Fatalf("cmds = %+v", cmds)
	}
	for name, doc := range map[string]string{
		"if":      "jobs:\n  j:\n    steps:\n      - name: s\n        if: env.X == 'y'\n        run: go test ./a\n",
		"env":     "jobs:\n  j:\n    steps:\n      - name: s\n        env: {A: b}\n        run: go test ./a\n",
		"workdir": "jobs:\n  j:\n    steps:\n      - name: s\n        working-directory: x\n        run: go test ./a\n",
		"none":    "jobs:\n  j:\n    steps:\n      - name: s\n        run: echo\n",
		"nojob":   "jobs:\n  k:\n    steps: []\n",
	} {
		if _, err := LaneCommands([]byte(doc), "j"); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func repoRoot(t *testing.T) string {
	t.Helper()
	_, f, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(f), "..", "..")
}

// The coverage lanes in ci.yml re-run these two workflows' go test
// commands. If a future edit gives them a shape the rewrite refuses,
// this fails here (in the -short lane) rather than in the coverage job.
func TestRepoLanes_RewriteCleanly(t *testing.T) {
	for _, lane := range []struct{ wf, job string }{
		{"secrets-integration.yml", "pkg-secrets-integration"},
		{"envtest.yml", "envtest"},
	} {
		b, err := os.ReadFile(filepath.Join(repoRoot(t), ".github", "workflows", lane.wf))
		if err != nil {
			t.Fatal(err)
		}
		cmds, err := LaneCommands(b, lane.job)
		if err != nil {
			t.Fatalf("%s: %v", lane.wf, err)
		}
		for i, c := range cmds {
			if _, err := CoverageCommand(c.Command, fmt.Sprintf("/tmp/%d.out", i)); err != nil {
				t.Errorf("%s step %q: %v", lane.wf, c.Step, err)
			}
		}
	}
}

// Every group in the committed policy must select real code: a renamed
// package would otherwise turn its floor into a permanent "empty" red.
func TestRepoPolicy_GroupsSelectExistingCode(t *testing.T) {
	root := repoRoot(t)
	p, err := LoadPolicy(filepath.Join(root, ".github", "coverage-policy.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if p.Total.Stmt < 68 {
		t.Errorf("total floor %.1f is below the 68%% the coverage audit set (01-matrix §6.1); lowering it needs that decision revisited", p.Total.Stmt)
	}
	for _, g := range p.Groups {
		n := 0
		for _, d := range g.Packages {
			m, _ := filepath.Glob(filepath.Join(root, filepath.FromSlash(d), "*.go"))
			n += len(m)
		}
		for _, pat := range g.Files {
			m, _ := filepath.Glob(filepath.Join(root, filepath.FromSlash(pat)))
			n += len(m)
		}
		if n == 0 {
			t.Errorf("group %q selects no .go files", g.Name)
		}
	}
}
