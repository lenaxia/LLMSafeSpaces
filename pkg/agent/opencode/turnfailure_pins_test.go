// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// turnfailure_pins_test.go — the opencode leg's turn-failure pins
// (2026-12-13 provider-exhaustion incident). Born-red on pre-fix code:
// a zero-part assistant message (the empty-completion shape an
// exhausted gateway answers with) translated into a completed-empty
// transcript row. The class-level pin is parametrized over the
// incident's provider failure kinds × both wire generations — no
// failure kind may render as a silent empty turn.

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// v1ZeroPartWire is one ocMessage wire shape with an EMPTY parts array
// (the incident's zero-part assistant record).
func v1ZeroPartWire(errObj string) []byte {
	wire := `{"info":{"role":"assistant","id":"msg_1","sessionID":"s1"},"parts":[],"model":{"modelID":"glm-5.3-flash","providerID":"gateway"}}`
	if errObj != "" {
		wire = `{"info":{"role":"assistant","id":"msg_1","sessionID":"s1"},"parts":[],"error":` + errObj + `}`
	}
	return []byte(wire)
}

func TestTranslateMessage_ZeroPartAssistant_FailsWithReason(t *testing.T) {
	msg, _, err := ParseMessageWire(v1ZeroPartWire(""))
	if err != nil {
		t.Fatalf("wire parse: %v", err)
	}
	if msg.Error == nil {
		t.Fatalf("zero-part assistant translated WITHOUT a failure: %+v", msg)
	}
	if msg.Error.Code != session.ErrCodeEmptyCompletion { // design 0081 §3B
		t.Fatalf("error code: %q", msg.Error.Code)
	}
	if msg.Error.Message != session.ZeroPartTurnReason {
		t.Fatalf("reason: %q", msg.Error.Message)
	}
}

// TestTranslateMessage_TurnFailureKinds is the class-level pin (AC5,
// opencode leg, V1 wire): every failure kind surfaces failed-with-reason;
// the recorded message error rides verbatim.
func TestTranslateMessage_TurnFailureKinds(t *testing.T) {
	const capacity429 = `429 "No deployments available for selected model, Try again in 300 seconds. Passed model=glm-5.3-flash"`
	const freeLimit429 = `429 FreeUsageLimitError: free-tier quota exhausted`
	cases := []struct {
		kind    string
		errObj  string // top-level message error object on the wire
		wantMsg string
	}{
		{"429_capacity_recorded", `{"code":"provider_error","message":` + jsonStr(capacity429) + `}`, capacity429},
		{"429_freelimit_recorded", `{"code":"provider_error","message":` + jsonStr(freeLimit429) + `}`, freeLimit429},
		{"5xx_recorded", `{"code":"provider_error","message":"provider 500"}`, "provider 500"},
		{"silent_empty", "", session.ZeroPartTurnReason},
	}
	for _, tc := range cases {
		t.Run(tc.kind, func(t *testing.T) {
			msg, _, err := ParseMessageWire(v1ZeroPartWire(tc.errObj))
			if err != nil {
				t.Fatalf("wire parse: %v", err)
			}
			if msg.Error == nil {
				t.Fatalf("kind %s rendered as a silent empty turn", tc.kind)
			}
			if msg.Error.Message != tc.wantMsg {
				t.Fatalf("kind %s: reason %q, want %q", tc.kind, msg.Error.Message, tc.wantMsg)
			}
		})
	}
}

func jsonStr(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// TestTranslateMessage_UserZeroParts_NotFailed: only assistant rows
// carry the turn-failure rule.
func TestTranslateMessage_UserZeroParts_NotFailed(t *testing.T) {
	msg, _, err := ParseMessageWire([]byte(`{"info":{"role":"user","id":"u1","sessionID":"s1"},"parts":[]}`))
	if err != nil {
		t.Fatalf("wire parse: %v", err)
	}
	if msg.Error != nil {
		t.Fatalf("user row marked failed: %+v", msg.Error)
	}
}

// TestTranslateV2Message_ZeroPartAssistant_FailsWithReason: the V2
// generation's empty assistant item (content dropped, failed outcome)
// is a failed-with-reason turn.
func TestTranslateV2Message_ZeroPartAssistant_FailsWithReason(t *testing.T) {
	m := V2Message{ID: "m2", Type: "assistant", Outcome: "failed"}
	m.Time.Created = 1787880245324
	sm := translateV2Message(m)
	if sm.Error == nil {
		t.Fatalf("V2 zero-part assistant translated WITHOUT a failure: %+v", sm)
	}
	if sm.Error.Code != session.ErrCodeEmptyCompletion { // design 0081 §3B
		t.Fatalf("error code: %q", sm.Error.Code)
	}
	if sm.Error.Message != session.ZeroPartTurnReason {
		t.Fatalf("reason: %q", sm.Error.Message)
	}
}

// TestTranslateV2Message_TextPartAssistant_NotFailed: a turn with a
// text part is a normal turn — the rule fires only on zero parts.
func TestTranslateV2Message_TextPartAssistant_NotFailed(t *testing.T) {
	m := V2Message{ID: "m3", Type: "assistant", Outcome: "succeeded"}
	m.Content = []V2ContentPart{{Type: "text", ID: "text-0", Text: "done"}}
	sm := translateV2Message(m)
	if sm.Error != nil {
		t.Fatalf("content turn marked failed: %+v", sm.Error)
	}
}

// --- The partial-stream death contract (design review refinement 2) ---------

// TestTranslateV2History_PartialStreamDeath_MarksWithPartsPreserved is
// the born-red pin for the V2 store walk: content was emitted, the
// stream broke mid-turn, and the failure verdict lived ONLY on the
// idle item's outcome ("failed") — the pre-fix walk rendered the
// partial assistant message as a clean turn (silent truncation). The
// transcript must keep the partial content AND gain the structured
// failure marker.
func TestTranslateV2History_PartialStreamDeath_MarksWithPartsPreserved(t *testing.T) {
	raw := []V2Message{
		{ID: "idle_1", Type: "idle", Outcome: "failed", Time: struct {
			Created   int64 `json:"created"`
			Completed int64 `json:"completed,omitempty"`
		}{Created: 300}},
		{ID: "msg_partial", Type: "assistant", Time: struct {
			Created   int64 `json:"created"`
			Completed int64 `json:"completed,omitempty"`
		}{Created: 200}, Content: []V2ContentPart{{Type: "text", ID: "pt_1", Text: "the answer begins…"}}},
		{ID: "msg_user", Type: "user", Time: struct {
			Created   int64 `json:"created"`
			Completed int64 `json:"completed,omitempty"`
		}{Created: 100}, Text: "prompt"},
	}
	msgs := translateV2History(raw)
	if len(msgs) != 3 {
		t.Fatalf("messages: %d", len(msgs))
	}
	partial := msgs[1]
	if len(partial.Parts) != 1 || partial.Parts[0].Text != "the answer begins…" {
		t.Fatalf("partial content lost: %+v", partial.Parts)
	}
	if partial.Error == nil {
		t.Fatalf("partial-stream death rendered as a SILENT clean turn: %+v", partial)
	}
	if partial.Error.Code != session.ErrCodeProviderError {
		t.Fatalf("error code: %q", partial.Error.Code)
	}
	if !strings.Contains(partial.Error.Message, "stream broke mid-turn") {
		t.Fatalf("reason must name the partial shape: %q", partial.Error.Message)
	}
}

// TestTranslateV2History_OutcomeScoping: the fold is per-turn — a
// succeeded turn stays clean, "interrupted" (the user-interrupt
// analog) never marks, and a failed outcome marks only ITS OWN turn's
// assistant message.
func TestTranslateV2History_OutcomeScoping(t *testing.T) {
	idle := func(id string, created int64, outcome string) V2Message {
		return V2Message{ID: id, Type: "idle", Outcome: outcome, Time: struct {
			Created   int64 `json:"created"`
			Completed int64 `json:"completed,omitempty"`
		}{Created: created}}
	}
	assistant := func(id string, created int64, text string) V2Message {
		return V2Message{ID: id, Type: "assistant", Time: struct {
			Created   int64 `json:"created"`
			Completed int64 `json:"completed,omitempty"`
		}{Created: created}, Content: []V2ContentPart{{Type: "text", ID: id + "-pt", Text: text}}}
	}
	raw := []V2Message{
		idle("idle_3", 700, "interrupted"),
		assistant("msg_interrupted", 600, "user cut this turn"),
		idle("idle_2", 500, "succeeded"),
		assistant("msg_ok", 400, "complete answer"),
		idle("idle_1", 300, "failed"),
		assistant("msg_partial", 200, "partial"),
		{ID: "msg_user", Type: "user", Text: "prompt", Time: struct {
			Created   int64 `json:"created"`
			Completed int64 `json:"completed,omitempty"`
		}{Created: 100}},
	}
	msgs := translateV2History(raw)
	if len(msgs) != 7 {
		t.Fatalf("messages: %d", len(msgs))
	}
	byID := map[string]session.Message{}
	for _, m := range msgs {
		byID[m.ID] = m
	}
	if m := byID["msg_partial"]; m.Error == nil {
		t.Fatal("the failed turn's partial assistant rendered clean")
	}
	if m := byID["msg_ok"]; m.Error != nil {
		t.Fatalf("a succeeded turn marked failed: %+v", m.Error)
	}
	if m := byID["msg_interrupted"]; m.Error != nil {
		t.Fatalf("an interrupted turn marked as a provider failure: %+v", m.Error)
	}
}

// TestTranslateV2Message_FinishError_PartialMarked is the born-red pin
// for the message-recorded shape: finish="error" ON an assistant
// message that carried content — pre-fix the finish was dropped and
// the turn rendered clean (silent truncation).
func TestTranslateV2Message_FinishError_PartialMarked(t *testing.T) {
	m := V2Message{ID: "m_fe", Type: "assistant", Finish: "error", Time: struct {
		Created   int64 `json:"created"`
		Completed int64 `json:"completed,omitempty"`
	}{Created: 1}, Content: []V2ContentPart{{Type: "text", ID: "pt_fe", Text: "half an answer"}}}
	sm := translateV2Message(m)
	if sm.Error == nil {
		t.Fatalf("finish=error partial turn rendered as a silent clean turn: %+v", sm)
	}
	if sm.Error.Code != session.ErrCodeProviderError {
		t.Fatalf("error code: %q", sm.Error.Code)
	}
	if len(sm.Parts) != 1 || sm.Parts[0].Text != "half an answer" {
		t.Fatalf("partial content lost: %+v", sm.Parts)
	}
	if !strings.Contains(sm.Error.Message, "stream broke mid-turn") {
		t.Fatalf("reason: %q", sm.Error.Message)
	}
}

// TestApplyV2IdleOutcome_SendSeam: the send seam folds the idle
// outcome onto the terminal assistant message — a failed outcome marks
// the partial turn; succeeded/interrupted never do.
func TestApplyV2IdleOutcome_SendSeam(t *testing.T) {
	partial := session.AssistantMessage("m_send", []session.Part{{Type: session.PartText, Text: "so far"}}, time.Unix(0, 0).UTC())
	got := applyV2IdleOutcome(partial, "failed", nil)
	if got.Error == nil {
		t.Fatal("send seam delivered a failed partial turn as clean")
	}
	if len(got.Parts) != 1 {
		t.Fatalf("partial content lost: %+v", got.Parts)
	}
	clean := session.AssistantMessage("m_send2", []session.Part{{Type: session.PartText, Text: "done"}}, time.Unix(0, 0).UTC())
	if got := applyV2IdleOutcome(clean, "succeeded", nil); got.Error != nil {
		t.Fatalf("succeeded turn marked: %+v", got.Error)
	}
	if got := applyV2IdleOutcome(clean, "interrupted", nil); got.Error != nil {
		t.Fatalf("interrupted turn marked: %+v", got.Error)
	}
}

// TestTranslateMessage_PartialStreamDeath_PartsPreserved is the V1
// preservation pin: a partial assistant message WITH the recorded
// message-level error keeps BOTH the parts and the marker (the
// no-silent-failure contract covers partial turns, not only clean-
// empty ones).
func TestTranslateMessage_PartialStreamDeath_PartsPreserved(t *testing.T) {
	const verbatim = `terminated: stream reset mid-generation`
	wire := []byte(`{"info":{"role":"assistant","id":"msg_p","sessionID":"s1"},"parts":[{"type":"text","text":"the answer begins…"}],"error":{"code":"provider_error","message":` + jsonStr(verbatim) + `}}`)
	msg, _, err := ParseMessageWire(wire)
	if err != nil {
		t.Fatalf("wire parse: %v", err)
	}
	if len(msg.Parts) != 1 || msg.Parts[0].Text != "the answer begins…" {
		t.Fatalf("partial content lost: %+v", msg.Parts)
	}
	if msg.Error == nil || msg.Error.Message != verbatim {
		t.Fatalf("marker lost on a partial turn: %+v", msg.Error)
	}
}
