// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// US-65.3 translate.go — pin every translation rule with table-driven
// tests so the adapter implementation cannot drift from the contract.
// These tests cover the pure translation layer; HTTP wiring lands in
// adapter.go + adapter_test.go.

func TestTranslatePart_TextReasoningTool(t *testing.T) {
	startedAt := time.Date(2026, 8, 10, 12, 0, 0, 0, time.UTC)
	completedAt := startedAt.Add(2 * time.Second)

	text, files := translatePart(ocPart{Type: "text", ID: "p1", Text: "thinking..."})
	assert.Equal(t, session.PartText, text.Type)
	assert.Equal(t, "thinking...", text.Text)
	assert.Empty(t, files)

	reasoning, _ := translatePart(ocPart{Type: "reasoning", ID: "p2", Reasoning: "step by step"})
	assert.Equal(t, session.PartReasoning, reasoning.Type)
	assert.Equal(t, "step by step", reasoning.Reasoning)

	tool, _ := translatePart(ocPart{Type: "tool", ID: "p3", Tool: &ocTool{
		CallID: "call_1",
		Name:   "bash",
		Input:  json.RawMessage(`{"cmd":"ls"}`),
		Output: json.RawMessage(`{"stdout":"file.go"}`),
		State: &ocToolState{
			Status:      "completed",
			StartedAt:   &startedAt,
			CompletedAt: &completedAt,
		},
	}})
	require.Equal(t, session.PartTool, tool.Type)
	require.NotNil(t, tool.Tool)
	assert.Equal(t, "bash", tool.Tool.Name)
	assert.Equal(t, "call_1", tool.Tool.CallID)
	assert.Equal(t, session.ToolStatusCompleted, tool.Tool.State.Status)
	assert.Equal(t, &completedAt, tool.Tool.State.CompletedAt)
}

func TestTranslatePart_StepStartFinish_Dropped(t *testing.T) {
	// step-start and step-finish are turn-boundary markers that carry
	// no renderable content. The contract has no equivalent — they
	// must be dropped, NOT added as new PartType constants.
	for _, typ := range []string{"step-start", "step-finish"} {
		sp, files := translatePart(ocPart{Type: typ, ID: "p1"})
		assert.Empty(t, sp.Type, "%s must be dropped", typ)
		assert.Empty(t, files)
	}
}

func TestTranslatePart_PatchPart_ReturnsChangedFiles(t *testing.T) {
	// opencode's `patch` part carries only file paths — no diff hunks.
	// The paths come back to the caller (filediff produces the
	// FileChange parts); the part itself renders nothing.
	sp, files := translatePart(ocPart{Type: "patch", ID: "p2", Files: []string{"/workspace/foo.go", "/workspace/bar.go"}})
	assert.Empty(t, sp.Type, "patch part must not produce a Part")
	assert.Equal(t, []string{"/workspace/foo.go", "/workspace/bar.go"}, files)
}

func TestTranslatePart_CustomPart_PreservesKind(t *testing.T) {
	// Custom is the pressure-relief valve for extension-defined
	// semantics. Kind is required; if absent, drop the part.
	sp, _ := translatePart(ocPart{Type: "custom", ID: "p1", Custom: &session.CustomPart{
		Kind: "doomSummary",
		Data: json.RawMessage(`{"confidence":0.9}`),
	}})
	assert.Equal(t, session.PartCustom, sp.Type)
	require.NotNil(t, sp.Custom)
	assert.Equal(t, "doomSummary", sp.Custom.Kind)
	assert.JSONEq(t, `{"confidence":0.9}`, string(sp.Custom.Data))

	dropped, _ := translatePart(ocPart{Type: "custom", ID: "p2", Custom: &session.CustomPart{Kind: ""}})
	assert.Empty(t, dropped.Type, "custom with empty Kind must be dropped")
}

func TestTranslatePart_UnknownPartType_PreservedAsCustom(t *testing.T) {
	// Unknown part types must NOT be silently dropped. Preserving as
	// Custom with the opencode type string as Kind surfaces future
	// extensions in the UI without adapter changes. This is design
	// 0049 §4.3's pressure-relief-valve rule.
	sp, _ := translatePart(ocPart{Type: "future_part_v2", ID: "p1", Text: "unknown content"})
	assert.Equal(t, session.PartCustom, sp.Type)
	require.NotNil(t, sp.Custom)
	assert.Equal(t, "future_part_v2", sp.Custom.Kind,
		"unknown opencode part type becomes the Custom Kind discriminator")
}

func TestTranslateTool_Nil(t *testing.T) {
	assert.Nil(t, translateTool(nil))
}

func TestTranslateTool_NoState(t *testing.T) {
	tp := translateTool(&ocTool{Name: "bash"})
	require.NotNil(t, tp)
	assert.Equal(t, "bash", tp.Name)
	// Missing state → zero-value ToolState with pending status.
	assert.Equal(t, session.ToolStatusPending, tp.State.Status,
		"missing state must default to pending, not zero-value \"\"")
}

func TestParseSessionListWire_BareArray(t *testing.T) {
	body := []byte(`[
		{"id":"ses_1","title":"first","status":{"type":"idle"}},
		{"id":"ses_2","title":"second","status":{"type":"busy"}}
	]`)
	sessions, err := ParseSessionListWire(body, "ws-1")
	require.NoError(t, err)
	require.Len(t, sessions, 2)
	assert.Equal(t, "ses_1", sessions[0].ID)
	assert.Equal(t, "ws-1", sessions[0].WorkspaceID)
	assert.Equal(t, session.StatusIdle, sessions[0].Status)
	assert.Equal(t, session.StatusBusy, sessions[1].Status)
}

func TestParseSessionListWire_WrappedData(t *testing.T) {
	// Some opencode versions wrap in {data: [...]}.
	body := []byte(`{"data":[
		{"id":"ses_1","status":{"type":"idle"}}
	]}`)
	sessions, err := ParseSessionListWire(body, "ws-1")
	require.NoError(t, err)
	require.Len(t, sessions, 1)
	assert.Equal(t, "ses_1", sessions[0].ID)
}

func TestParseSessionListWire_MalformedJSON(t *testing.T) {
	_, err := ParseSessionListWire([]byte(`not json`), "ws-1")
	require.Error(t, err)
}

// TestParseSessionListWire_CorruptBody (leg-10, epic-71 / leg10-pins,
// #1312): the four canonical corruption shapes riding a 200 (the
// #1308 class, mirroring pkg/abi/abitest.CorruptMode) must error
// loudly — never a silent empty session list.
func TestParseSessionListWire_CorruptBody(t *testing.T) {
	corrupt := map[string][]byte{
		"invalid_json":     []byte(`[{"id":"ses_1","ti`),
		"trailing_garbage": []byte(`[{"id":"ses_1"}]garbage`),
		"empty_body":       []byte(``),
		"html_error_page":  []byte(`<html><body>502 Bad Gateway</body></html>`),
	}
	for name, body := range corrupt {
		t.Run(name, func(t *testing.T) {
			_, err := ParseSessionListWire(body, "ws-1")
			require.Error(t, err, "a corrupted 200 body must never parse as a session list")
		})
	}
}

func TestTranslateStatus_AllVariants(t *testing.T) {
	cases := []struct {
		in  string
		out session.Status
	}{
		{"idle", session.StatusIdle},
		{"busy", session.StatusBusy},
		{"retry", session.StatusBusy}, // retry treated as busy
		{"error", session.StatusError},
		{"compacting", session.StatusCompacting},
		{"archived", session.StatusArchived},
		{"unknown_future_status", session.StatusUnknown},
		{"", session.StatusUnknown},
	}
	for _, c := range cases {
		t.Run(c.in, func(t *testing.T) {
			assert.Equal(t, c.out, translateStatus(c.in))
		})
	}
}

func TestTranslateToolStatus_AllVariants(t *testing.T) {
	cases := []struct {
		in  string
		out session.ToolStatus
	}{
		{"pending", session.ToolStatusPending},
		{"running", session.ToolStatusRunning},
		{"completed", session.ToolStatusCompleted},
		{"error", session.ToolStatusError},
		{"future_status", session.ToolStatusPending}, // unknown → pending (safe default)
		{"", session.ToolStatusPending},
	}
	for _, c := range cases {
		t.Run(c.in, func(t *testing.T) {
			assert.Equal(t, c.out, translateToolStatus(c.in))
		})
	}
}

// ---------------------------------------------------------------------------
// Issue #730 regression tests: opencode 1.18.10 flat-string tool shape.
//
// The Epic 65 parser declared ocPart.tool as *ocTool (object), but opencode
// 1.18.10 emits "tool" as a bare string (the tool name) with callID/state/
// input/output hoisted onto the part itself. The whole history 502'd.
//
// Golden fixtures in testdata/ are the schema pins: any future opencode
// wire-shape change will fail these tests loudly instead of becoming a Sev1.
// ---------------------------------------------------------------------------

// Compile-time check that the wire shapes don't accidentally carry
// agent-specific identifiers into the contract vocabulary. The
// session package's source scan in contract_test.go already pins
// this for pkg/session itself; this test pins it for the translator.
func TestTranslatePart_OutputHasNoForbiddenIdentifiers(t *testing.T) {
	// Per design 0049 §4.1 rule 1, opencode-specific part types
	// (step-start, step-finish, patch) must not appear in the output.
	// The translator drops them or converts them to Custom; it must
	// never produce a session.Part with one of those types.
	for _, in := range []ocPart{
		{Type: "step-start"},
		{Type: "text", Text: "x"},
		{Type: "step-finish"},
		{Type: "patch", Files: []string{"/x"}},
	} {
		p, _ := translatePart(in)
		assert.NotContains(t, []string{"step-start", "step-finish", "patch"}, string(p.Type),
			"opencode-specific part type leaked into contract output")
	}
}

// --- V2 store translation (design 0052) ---

func TestTranslateV2Message_User(t *testing.T) {
	m := V2Message{ID: "m1", Type: "user", Text: "hello v2"}
	m.Time.Created = 1787880243128
	sm := translateV2Message(m)
	assert.Equal(t, session.MessageUser, sm.Type)
	assert.Equal(t, "m1", sm.ID)
	require.Len(t, sm.Parts, 1)
	assert.Equal(t, session.PartText, sm.Parts[0].Type)
	assert.Equal(t, "hello v2", sm.Parts[0].Text)
	require.NotNil(t, sm.CreatedAt)
	assert.Equal(t, int64(1787880243128), sm.CreatedAt.UnixMilli())
}

func TestTranslateV2Message_AssistantContent(t *testing.T) {
	m := V2Message{ID: "m2", Type: "assistant"}
	m.Time.Created = 1787880245324
	m.Time.Completed = 1787880245433
	m.Model = &V2ModelInMessage{ID: "mock-1", ProviderID: "mockprov"}
	m.Tokens = &V2Tokens{}
	m.Tokens.Input = 126
	m.Tokens.Output = 36
	m.Cost = 0.0025

	toolState := &V2ToolState{Status: "completed", Input: json.RawMessage(`{"command":"echo hi"}`)}
	toolState.Content = []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}{{Type: "text", Text: "hi\n"}, {Type: "text", Text: "Command exited with code 0."}}
	toolState.Time = &V2PartTime{Created: 1787880245342, Ran: 1787880245353, Completed: 1787880245428}
	m.Content = []V2ContentPart{
		{Type: "text", ID: "text-0", Text: "checking"},
		{Type: "tool", ID: "call_7", Name: "bash", State: toolState},
		{Type: "step-start"},
		{Type: "future-thing", ID: "x1", Raw: json.RawMessage(`{"type":"future-thing"}`)},
	}

	sm := translateV2Message(m)
	assert.Equal(t, session.MessageAssistant, sm.Type)
	require.Len(t, sm.Parts, 3, "step-start dropped, unknown preserved as Custom")

	assert.Equal(t, session.PartText, sm.Parts[0].Type)
	assert.Equal(t, "checking", sm.Parts[0].Text)

	tp := sm.Parts[1].Tool
	require.NotNil(t, tp)
	assert.Equal(t, "call_7", tp.CallID)
	assert.Equal(t, "bash", tp.Name)
	assert.Equal(t, string(session.ToolStatusCompleted), string(tp.State.Status))
	assert.JSONEq(t, `{"command":"echo hi"}`, string(tp.Input))
	assert.JSONEq(t, `"hi\nCommand exited with code 0."`, string(tp.Output))
	require.NotNil(t, tp.State.StartedAt)
	assert.Equal(t, int64(1787880245353), tp.State.StartedAt.UnixMilli())

	assert.Equal(t, session.PartCustom, sm.Parts[2].Type)
	assert.Equal(t, "future-thing", sm.Parts[2].Custom.Kind)

	require.NotNil(t, sm.Model)
	assert.Equal(t, "mock-1", sm.Model.ID)
	assert.Equal(t, "mockprov", sm.Model.Provider)
	require.NotNil(t, sm.Cost)
	assert.InDelta(t, 0.0025, sm.Cost.CostUSD, 1e-9)
	assert.Equal(t, int64(126), sm.Cost.InputTokens)
}

func TestTranslateV2Message_System(t *testing.T) {
	sm := translateV2Message(V2Message{ID: "m3", Type: "system"})
	assert.Equal(t, session.MessageSystem, sm.Type)
}
