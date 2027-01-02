// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// turnfailure_pins_test.go — the opencode leg's turn-failure pins
// (2026-12-13 provider-exhaustion incident). Born-red on pre-fix code:
// a zero-part assistant message (the empty-completion shape an
// exhausted gateway answers with) translated into a completed-empty
// transcript row. The class-level pin is parametrized over the
// incident's provider failure kinds — no failure kind may render as a
// silent empty turn.

import (
	"strings"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/session"
)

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
