package main

import (
	"context"
	"net/http"
	"testing"
	"time"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// Review r4: the REAL AskToolFinished closure, driven through a fake
// harness store. An ask's ToolRef carries the tool CALL id (the part's own
// id differs on V1: prt_… vs the call id), so the lookup must match the
// call id — matching the part id never found the part, and every answered
// ask was resurrected as a recovered card.
func TestAskToolFinished_ReadsTheAskingToolPartByCallID(t *testing.T) {
	f := newFakeZombieHarness(t)
	f.sessions = []string{"ses_a"}
	started := time.Now().Add(-time.Minute)
	mid := f.addRunningToolPart("ses_a", "prt_q", started, 0)
	client := &OpenCodeClient{password: "pw", client: &http.Client{Timeout: 5 * time.Second}}
	finished := askToolFinishedFrom(client)
	ctx := context.Background()
	ref := &abiv1.ToolRef{MessageId: mid, CallId: "call_prt_q"}

	setStatus := func(status string) {
		f.mu.Lock()
		defer f.mu.Unlock()
		for i := range f.messages["ses_a"] {
			for _, p := range f.messages["ses_a"][i].Parts {
				if p["id"] == "prt_q" {
					p["state"].(map[string]any)["status"] = status
				}
			}
		}
	}

	cases := []struct {
		status string
		want   bool
	}{{"completed", true}, {"running", false}, {"error", false}}
	for _, tc := range cases {
		setStatus(tc.status)
		got, err := finished(ctx, "ses_a", ref)
		if err != nil {
			t.Fatalf("%s: unexpected error %v", tc.status, err)
		}
		if got != tc.want {
			t.Fatalf("status %q: finished = %v, want %v", tc.status, got, tc.want)
		}
	}
	if got, err := finished(ctx, "ses_a", &abiv1.ToolRef{MessageId: mid}); got || err != nil {
		t.Fatalf("an empty call id is no evidence: got %v, %v", got, err)
	}
	if got, err := finished(ctx, "ses_a", &abiv1.ToolRef{MessageId: "msg_missing", CallId: "call_x"}); got {
		t.Fatalf("a missing message must never read as answered: got %v, %v", got, err)
	}
}
