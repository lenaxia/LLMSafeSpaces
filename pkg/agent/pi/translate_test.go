// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

// translate_test.go — the rich doc-derived session's translation pins:
// tool fusion (call + result → one ToolPart), error results, orphan
// results, compaction/model-switch/custom/shell surfaces, and the
// unknown-role tolerance.

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/lenaxia/llmsafespaces/pkg/session"
)

func richTranscript(t *testing.T) []session.Message {
	t.Helper()
	f, err := os.Open("testdata/rich_session.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sum, err := scanSessionFile(f)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	return sum.transcriptMessages()
}

func TestTranslate_RichSession_TypesAndOrder(t *testing.T) {
	msgs := richTranscript(t)
	wantTypes := []session.MessageType{
		session.MessageModelSwitch, // m1000001
		session.MessageUser,        // e1000003
		session.MessageAssistant,   // e1000004 (fused tools)
		session.MessageAssistant,   // e1000007
		session.MessageShell,       // e1000008
		session.MessageCompaction,  // c1000009
		session.MessageModelSwitch, // m1000010
		session.MessageSystem,      // e1000012 (custom, display)
		session.MessageUser,        // e1000013
		session.MessageAssistant,   // e1000014 (stopReason error)
	}
	if len(msgs) != len(wantTypes) {
		t.Fatalf("transcript length %d != %d: %+v", len(msgs), len(wantTypes), msgs)
	}
	for i, want := range wantTypes {
		if msgs[i].Type != want {
			t.Fatalf("msg[%d] type %q != %q", i, msgs[i].Type, want)
		}
	}
}

func TestTranslate_ToolFusion(t *testing.T) {
	msgs := richTranscript(t)
	asst := msgs[2] // e1000004
	if len(asst.Parts) != 3 {
		t.Fatalf("parts: %+v", asst.Parts)
	}
	// thinking → reasoning part
	if asst.Parts[0].Type != session.PartReasoning || asst.Parts[0].Reasoning != "listing first" {
		t.Fatalf("reasoning part: %+v", asst.Parts[0])
	}
	// bash call + successful result → completed with output
	bash := asst.Parts[1].Tool
	if bash == nil || bash.CallID != "call_bash1" || bash.Name != "bash" || bash.State.Status != session.ToolStatusCompleted {
		t.Fatalf("bash tool: %+v", bash)
	}
	var in map[string]any
	if err := json.Unmarshal(bash.Input, &in); err != nil || in["command"] != "ls" {
		t.Fatalf("bash input: %s (%v)", bash.Input, err)
	}
	// Text-only results join into ONE string (the opencode
	// translateV2Tool parity — the frontend renders only string
	// outputs; the array shape rendered header-only bubbles).
	var out string
	if err := json.Unmarshal(bash.Output, &out); err != nil || out != "main.go" {
		t.Fatalf("bash output: %s (%v)", bash.Output, err)
	}
	// edit call + error result → error status carrying the result
	edit := asst.Parts[2].Tool
	if edit == nil || edit.State.Status != session.ToolStatusError {
		t.Fatalf("edit tool: %+v", edit)
	}
	// Cost from recorded usage (reasoning separate, inside output).
	if asst.Cost == nil || asst.Cost.InputTokens != 500 || asst.Cost.CacheReadTokens != 100 || asst.Cost.ReasoningTokens != 5 || asst.Cost.CostUSD != 0.012 {
		t.Fatalf("cost: %+v", asst.Cost)
	}
}

func TestTranslate_ErrorAssistantAndOrphanResult(t *testing.T) {
	msgs := richTranscript(t)
	last := msgs[len(msgs)-1] // e1000014 stopReason=error
	if last.Error == nil || last.Error.Code != "provider_error" || last.Error.Message != "provider 500" {
		t.Fatalf("error message: %+v", last.Error)
	}
	// The orphan toolResult (call_orphan, no matching call) fuses into
	// nothing — no phantom message.
	for _, m := range msgs {
		for _, p := range m.Parts {
			if p.Tool != nil && p.Tool.CallID == "call_orphan" {
				t.Fatal("orphan toolResult leaked a part")
			}
		}
	}
}

func TestTranslate_ShellCompactionModelSwitchCustom(t *testing.T) {
	msgs := richTranscript(t)
	shell := msgs[4]
	if shell.Command != "make test" || shell.ExitCode == nil || *shell.ExitCode != 0 {
		t.Fatalf("shell: %+v", shell)
	}
	comp := msgs[5]
	if !strings.Contains(comp.Text, "make test passed") {
		t.Fatalf("compaction summary: %q", comp.Text)
	}
	sw := msgs[6]
	if sw.ToModel == nil || sw.ToModel.ID != "fixture-model-2" || sw.ToModel.Provider != "fixture" {
		t.Fatalf("model switch: %+v", sw.ToModel)
	}
	sys := msgs[7]
	if sys.Text != "extension note" {
		t.Fatalf("custom display message: %q", sys.Text)
	}
}

func TestTranslate_UnknownRoleTolerated(t *testing.T) {
	e := &piEntry{ID: "x1", Type: "message", Message: &piAgentMessage{Role: "from_the_future", Content: []byte(`"hi"`)}}
	if _, ok := translateEntry(e, e.Message, nil); ok {
		t.Fatal("unknown role must not translate")
	}
}

// TestTranslate_ToolResultImageStripped pins the #1307 wire rule at the
// arm boundary: a toolResult's pi image blocks (mimeType+data keys —
// the shape the opencode read-surface stripper cannot see) lose their
// bytes at translate time and gain the omission marker, metadata
// survives, sibling content is untouched, and nesting is walked.
func TestTranslate_ToolResultImageStripped(t *testing.T) {
	e := &piEntry{ID: "r1", Type: "message", Timestamp: "2026-11-13T10:00:03.000Z", Message: &piAgentMessage{
		Role: "toolResult", ToolCallID: "call_img1", ToolName: "vision_probe",
		Content: []byte(`[{"type":"text","text":"vision probe complete"},` +
			`{"type":"image","data":"cGluSW1hZ2VCeXRlcw==","mimeType":"image/png"},` +
			`{"type":"image","data":"aGVsbG8="},` +
			`{"type":"text","text":"wrap","nested":{"shot":{"type":"image","data":"bmVzdGVk","mimeType":"image/jpeg"}}}]`),
	}}
	out := e.Message.toolResultOutput()
	var blocks []map[string]any
	if err := json.Unmarshal(out, &blocks); err != nil {
		t.Fatalf("decode: %v (%s)", err, out)
	}
	if len(blocks) != 4 {
		t.Fatalf("block count %d != 4: %s", len(blocks), out)
	}
	// Sibling text survives byte-identical semantics.
	if blocks[0]["text"] != "vision probe complete" {
		t.Fatalf("text block rewritten: %s", out)
	}
	// mimeType-keyed image block: bytes gone, marker + metadata kept.
	img := blocks[1]
	if _, has := img["data"]; has {
		t.Fatalf("image data must not cross: %s", out)
	}
	if img["mimeType"] != "image/png" || img["imageOmitted"] != true {
		t.Fatalf("image block must keep metadata + carry the omission marker: %s", out)
	}
	// type-keyed image block (no mimeType): stripped too.
	img2 := blocks[2]
	if _, has := img2["data"]; has || img2["imageOmitted"] != true {
		t.Fatalf("type-only image block must be stripped + marked: %s", out)
	}
	// Nested image block: the walk recurses.
	wrap := blocks[3]["nested"].(map[string]any)["shot"].(map[string]any)
	if _, has := wrap["data"]; has || wrap["imageOmitted"] != true {
		t.Fatalf("nested image block must be stripped + marked: %s", out)
	}
	// Text-only content joins into the parity STRING (opencode's
	// joined-texts discipline); arrays survive only for image carriers.
	plain := &piAgentMessage{Role: "toolResult", ToolCallID: "c2", ToolName: "bash",
		Content: []byte(`[{"type":"text","text":"main.go"}]`)}
	var plainOut string
	if err := json.Unmarshal(plain.toolResultOutput(), &plainOut); err != nil || plainOut != "main.go" {
		t.Fatalf("text-only content must join into a string, got %s (%v)", plain.toolResultOutput(), err)
	}
}

// TestTranslate_UserMessagesCarryTextParts pins the harness-parity
// contract the frontend's history renderer requires (the 2026-12-07
// claret-persimmon finding: ZERO user bubbles rendered — the frontend's
// transformHistory drops parts-less rows, and the opencode arm
// materializes user text as a text part while the pi arm emitted Text
// with NO parts). Every user message must carry its text as a text
// part, exactly like opencode's translateV2Message.
func TestTranslate_UserMessagesCarryTextParts(t *testing.T) {
	msgs := richTranscript(t)
	users := 0
	for _, m := range msgs {
		if m.Type != session.MessageUser {
			continue
		}
		users++
		if m.Text == "" {
			t.Fatalf("user message %s lost its Text field", m.ID)
		}
		if len(m.Parts) != 1 || m.Parts[0].Type != session.PartText || m.Parts[0].Text != m.Text {
			t.Fatalf("user message %s must carry its text as a text part (got %d parts: %+v) — the frontend drops parts-less rows",
				m.ID, len(m.Parts), m.Parts)
		}
	}
	if users == 0 {
		t.Fatal("the fixture must contain user messages for this pin")
	}
}

// TestTranslate_ToolOutputTextIsAString pins the tool-body parity: the
// frontend renders tool output only when it is a JSON string
// (opencode's translateV2Tool joins content texts into one string);
// the pi arm's text-only toolResults must match — the array shape
// rendered header-only bubbles (✓ name, no body) in the live DOM.
func TestTranslate_ToolOutputTextIsAString(t *testing.T) {
	msgs := richTranscript(t)
	for _, m := range msgs {
		for _, p := range m.Parts {
			if p.Type != session.PartTool || p.Tool == nil || len(p.Tool.Output) == 0 {
				continue
			}
			var s string
			if err := json.Unmarshal(p.Tool.Output, &s); err != nil {
				// Non-string outputs are allowed ONLY for image-carrying
				// results (the #1307 stripped metadata shape).
				var arr []map[string]any
				if jsonErr := json.Unmarshal(p.Tool.Output, &arr); jsonErr != nil {
					t.Fatalf("tool %s output is neither string nor array: %s", p.Tool.Name, p.Tool.Output)
				}
				hasImage := false
				for _, blk := range arr {
					if blk["type"] == "image" {
						hasImage = true
					}
				}
				if !hasImage {
					t.Fatalf("tool %s output must be a joined text STRING for text-only results (got %s) — the frontend renders only string outputs",
						p.Tool.Name, p.Tool.Output)
				}
			}
		}
	}
}
