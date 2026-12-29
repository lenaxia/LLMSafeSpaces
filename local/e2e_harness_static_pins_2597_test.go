package local

// Repo-wide static pins for the harness-rot classes the #2597 all-steps
// probe (52152397089) found hiding behind the 4-month-red nightly. Each
// class killed a row before it asserted anything, and each is cheap to
// catch statically:
//
//   - a WS_BASE that is not UUID-shaped (#1812: "e2e1812gat-…" — the
//     workspaces.id column is uuid, so the metadata seed died on
//     "invalid input syntax for type uuid");
//   - a wait_phase on a phase the Workspace CRD does not have (#1417
//     waited 600s for "Ready"; the serving phase is Active);
//   - a jq `.id` read of a WEBHOOK trigger create, whose response is
//     wrapped {trigger:{…},webhookUrl} (#1452 read "null" and 500'd on
//     /me/triggers/null/rotate-secret).

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func harnessScripts(t *testing.T) map[string]string {
	t.Helper()
	paths, err := filepath.Glob("*.sh")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		out[p] = string(raw)
	}
	if len(out) == 0 {
		t.Fatal("no local/*.sh scripts found — wrong working directory?")
	}
	return out
}

// ws_id keeps WS_BASE's first 32 chars and appends 4 digits, so the
// 32-char prefix must be the first 32 chars of a canonical UUID.
var (
	wsBaseAssign = regexp.MustCompile(`(?m)^\s*WS_BASE="(?:\$\{WS_BASE:-)?([^"}]+)\}?"`)
	uuidShape    = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

func TestHarnessWSBaseIsUUIDShaped_2597(t *testing.T) {
	seen := 0
	for path, src := range harnessScripts(t) {
		for _, m := range wsBaseAssign.FindAllStringSubmatch(src, -1) {
			seen++
			if !uuidShape.MatchString(m[1]) {
				t.Errorf("%s: WS_BASE %q is not a canonical lowercase UUID — workspaces.id is a uuid column and ws_id() keeps the first 32 chars (#1812's \"e2e1812gat-…\" died on the metadata seed)", path, m[1])
			}
		}
	}
	if seen == 0 {
		t.Fatal("matched no WS_BASE assignments — the pin's regexp drifted from the scripts")
	}
}

var (
	waitPhaseCall = regexp.MustCompile(`wait_phase\s+"[^"]+"\s+([A-Za-z]+)\b`)
	// pkg/apis/llmsafespaces/v1/workspace_types.go WorkspacePhase*.
	workspacePhases = map[string]bool{
		"Pending": true, "Creating": true, "Active": true, "Suspending": true,
		"Suspended": true, "Resuming": true, "Terminating": true,
		"Terminated": true, "Failed": true,
	}
)

func TestHarnessWaitPhaseNamesARealPhase_2597(t *testing.T) {
	// The CRD list is pinned against the Go source so this map cannot
	// silently drift from the type.
	raw, err := os.ReadFile("../pkg/apis/llmsafespaces/v1/workspace_types.go")
	if err != nil {
		t.Fatal(err)
	}
	decl := regexp.MustCompile(`WorkspacePhase[A-Za-z]+\s+WorkspacePhase = "([A-Za-z]+)"`)
	got := map[string]bool{}
	for _, m := range decl.FindAllStringSubmatch(string(raw), -1) {
		got[m[1]] = true
	}
	for p := range workspacePhases {
		if !got[p] {
			t.Errorf("phase %q pinned here is not declared in workspace_types.go — update the pin", p)
		}
	}
	for p := range got {
		if !workspacePhases[p] {
			t.Errorf("workspace_types.go declares phase %q this pin does not know — update the pin", p)
		}
	}

	for path, src := range harnessScripts(t) {
		for _, m := range waitPhaseCall.FindAllStringSubmatch(src, -1) {
			if !workspacePhases[m[1]] {
				t.Errorf("%s: wait_phase on %q, which is not a Workspace phase — the wait can only time out (#1417 waited for \"Ready\")", path, m[1])
			}
		}
	}
}

// A webhook trigger create followed (within the same statement window)
// by a bare `.id` read. Heuristic but exact for the harness idiom:
// every webhook create in local/*.sh is a one-statement jq -nc body.
func TestHarnessWebhookCreateReadsWrappedID_2597(t *testing.T) {
	bareID := regexp.MustCompile(`jq -r '\.id( // empty)?'`)
	for path, src := range harnessScripts(t) {
		lines := strings.Split(src, "\n")
		for i, l := range lines {
			if !strings.Contains(l, `sourceType:"webhook"`) {
				continue
			}
			end := i + 12
			if end > len(lines) {
				end = len(lines)
			}
			for j := i; j < end; j++ {
				if strings.Contains(lines[j], "sourceType:") && j != i {
					break // next create — out of this one's window
				}
				if bareID.MatchString(lines[j]) {
					t.Errorf("%s:%d: webhook trigger create read with a bare `.id` — the create answers {trigger:{…},webhookUrl}; use .trigger.id (the #1452 \"failed to fetch trigger\" on /me/triggers/null)", path, j+1)
				}
			}
		}
	}
}
