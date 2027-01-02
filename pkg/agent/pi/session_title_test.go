// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

// session_title_test.go — tsk-spurious-wagon-types: pi's title
// behavior, verified at both read surfaces the platform consumes.
//
//   - ListSessions (the file scan): the session_info name, else the
//     first user message (sum.title()) — already correct.
//   - GetSession (the by-ID read the API's post-send title fetch rides —
//     proxy_handlers.go's fetchAndPersistTitle → persistSessionMeta):
//     answered get_state's sessionName ONLY, so an interactive pi
//     session nobody explicitly named (the "new chat" path) synced NO
//     title to the platform record — the sidebar row stayed "New chat"
//     while pi's own /resume listing showed the first message. The
//     by-ID read must fall back the way the list does.

import (
	"context"
	"io"
	"strings"
	"testing"
)

func TestPiSessionTitle_ListAndGetAgree_FirstUserFallback(t *testing.T) {
	a, _ := newFixtureAdapter(t)
	ctx := context.Background()

	list, err := a.ListSessions(ctx, fUserID, fWorkspaceID)
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	var listed string
	for _, s := range list {
		if s.ID == fixtureSessionID {
			listed = s.Title
		}
	}
	if listed != "remember the number 42" {
		t.Fatalf("list title = %q, want the first user message (no session_info name in the fixture)", listed)
	}

	got, err := a.GetSession(ctx, fUserID, fWorkspaceID, fixtureSessionID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if got.Title != listed {
		t.Fatalf("GetSession title = %q, want %q — the by-ID read (the API's post-send title fetch) must fall back to the first user message like the list", got.Title, listed)
	}
}

func TestPiSessionTitle_CreateTitleIsTheName(t *testing.T) {
	a, ft := newFixtureAdapter(t)
	ctx := context.Background()
	s, err := a.CreateSession(ctx, fUserID, fWorkspaceID, "tsk-alpha Fix missing session titles")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if s.Title != "tsk-alpha Fix missing session titles" {
		t.Fatalf("created session title = %q", s.Title)
	}
	if got := ft.lastCommand(s.ID, "set_session_name"); got == nil || got["name"] != "tsk-alpha Fix missing session titles" {
		t.Fatalf("a titled create (the board worker's) must set pi's session name: %v", got)
	}
}

// TestPiSessionTitle_SeamCreateNamesTheBoardWorker pins the board
// worker's pi leg at the surface agentd actually calls: on a pi pod
// execAgentNode's createOpencodeSession(ctx, password, spec.title) is
// seamClientWithPassword → SeamBridgeClient.SessionCreate. The worker's
// "<short id> <story title>" must reach set_session_name there and be
// readable back by ID (the platform's title sync read). A regression
// pin (the seam already forwarded the title), not born-red.
func TestPiSessionTitle_SeamCreateNamesTheBoardWorker(t *testing.T) {
	c, ft := newSeamFixtureClient(t)
	ctx := context.Background()
	const title = "tsk-alpha Fix missing session titles"
	id, err := c.SessionCreate(ctx, title)
	if err != nil {
		t.Fatalf("SessionCreate: %v", err)
	}
	if got := ft.lastCommand(id, "set_session_name"); got == nil || got["name"] != title {
		t.Fatalf("the seam create (agentd's board-worker path on a pi pod) must set pi's session name: %v", got)
	}

	// Untitled (an interactive top-level create through the seam): no
	// name is set — the title comes from the first-user-message fallback.
	id2, err := c.SessionCreate(ctx, "")
	if err != nil {
		t.Fatalf("SessionCreate untitled: %v", err)
	}
	if got := ft.lastCommand(id2, "set_session_name"); got != nil {
		t.Fatalf("an untitled seam create must not set a name: %v", got)
	}
}

// tripwireReader fails the test if the scan reads past the first prompt.
type tripwireReader struct{ t *testing.T }

func (r tripwireReader) Read([]byte) (int, error) {
	r.t.Fatal("scanFirstUserText read past the first user message (review r0: the per-send fallback must early-exit, not full-scan the file)")
	return 0, io.EOF
}

func TestPiSessionTitle_FallbackScanStopsAtFirstPrompt(t *testing.T) {
	head := `{"type":"session","version":3,"id":"s1","timestamp":"2026-12-27T00:00:00Z","cwd":"/w"}` + "\n" +
		`{"type":"model_change","id":"e0","parentId":null,"provider":"p","modelId":"m"}` + "\n" +
		`{"type":"message","id":"e1","parentId":"e0","message":{"role":"user","content":[{"type":"text","text":"debug the 500 errors"}]}}` + "\n"
	got := scanFirstUserText(io.MultiReader(strings.NewReader(head), tripwireReader{t}))
	if got != "debug the 500 errors" {
		t.Fatalf("scanFirstUserText = %q", got)
	}
	if got := scanFirstUserText(strings.NewReader(`{"type":"session","id":"s1"}` + "\n")); got != "" {
		t.Fatalf("no prompt yet: %q, want empty", got)
	}
}
