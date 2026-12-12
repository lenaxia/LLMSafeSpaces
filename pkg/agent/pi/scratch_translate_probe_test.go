package pi

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// Scratch probe (operator investigation, not a pin): run the production
// translation on a live transcript copy and report every tool part's
// input presence — the frontend's "command missing" reproduction.
func TestScratchTranslateProbe(t *testing.T) {
	raw, err := os.ReadFile("/tmp/my-transcript.jsonl")
	if err != nil {
		t.Skip("no transcript copy")
	}
	var entries []piEntry
	for _, line := range strings.Split(string(raw), "\n") {
		if line == "" {
			continue
		}
		var e piEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			continue
		}
		entries = append(entries, e)
	}
	if len(entries) == 0 {
		t.Fatal("no entries decoded")
	}
	leaf := entries[len(entries)-1].ID
	msgs := translateEntries(entries, leaf)
	t.Logf("translated messages: %d", len(msgs))
	missing, total := 0, 0
	for _, m := range msgs {
		for _, p := range m.Parts {
			if p.Type != session.PartTool {
				continue
			}
			total++
			tool := p.Tool
			if tool == nil {
				t.Logf("NIL ToolPart (part %s)", p.ID)
				missing++
				continue
			}
			if len(tool.Input) == 0 {
				missing++
				t.Logf("EMPTY INPUT: name=%s callId=%s part=%s outputLen=%d", tool.Name, tool.CallID, p.ID, len(tool.Output))
			}
		}
	}
	t.Logf("tool parts: %d, empty-input: %d", total, missing)
}
