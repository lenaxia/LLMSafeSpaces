// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

// turnfailure_pins_test.go — the pi leg's turn-failure pins (2026-12-13
// provider-exhaustion incident). Born-red on pre-fix code: the
// incident's zero-part assistant entries (empty completions from an
// exhausted gateway, clean stop reasons, no error attached) translated
// into completed-empty transcript rows. The class-level pin is
// parametrized over the incident's failure kinds — no failure kind may
// render as a silent empty turn.

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// piZeroPartEntry builds one persisted assistant entry the incident's
// transcripts carried: an assistant message with an EMPTY content
// array. stopReason selects the observed persistence shapes.
func piZeroPartEntry(id, stopReason, errorMessage string) piEntry {
	ts := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	e := piEntry{
		ID:        id,
		Timestamp: ts.Format(time.RFC3339Nano),
		Message: &piAgentMessage{
			Role:       "assistant",
			Content:    json.RawMessage("[]"),
			Model:      "glm-5.3-flash",
			Provider:   "fixture",
			StopReason: stopReason,
		},
	}
	if errorMessage != "" {
		e.Message.ErrorMessage = errorMessage
	}
	return e
}

// piPartialEntry builds one persisted assistant entry the partial-
// stream-death shapes carry: content WAS emitted (a text block rode
// the stream deltas) and then the stream broke — pi's durable failure
// marker (stopReason=error + errorMessage) lands on the PARTIAL
// message.
func piPartialEntry(id, stopReason, errorMessage string) piEntry {
	ts := time.Date(2026, 12, 13, 9, 0, 30, 0, time.UTC)
	e := piEntry{
		ID:        id,
		Timestamp: ts.Format(time.RFC3339Nano),
		Message: &piAgentMessage{
			Role:       "assistant",
			Content:    json.RawMessage(`[{"type":"text","text":"partial answer so far"}]`),
			Model:      "glm-5.3-flash",
			Provider:   "fixture",
			StopReason: stopReason,
		},
	}
	if errorMessage != "" {
		e.Message.ErrorMessage = errorMessage
	}
	return e
}

// TestTranslateAssistant_ZeroPartCleanStop_FailsWithReason is the
// incident's born-red pin: the gateway answered an exhausted backend
// with an empty completion, pi persisted content=[] stopReason=stop,
// and the transcript rendered a completed-empty turn.
func TestTranslateAssistant_ZeroPartCleanStop_FailsWithReason(t *testing.T) {
	e := piZeroPartEntry("t1", "stop", "")
	m := translateAssistantMessage(&e, e.Message, map[string]*piAgentMessage{})
	if m.Error == nil {
		t.Fatalf("zero-part assistant turn translated WITHOUT a failure: %+v", m)
	}
	if m.Error.Code != session.ErrCodeEmptyCompletion { // design 0081 §3B
		t.Fatalf("error code: %q", m.Error.Code)
	}
	if m.Error.Message != session.ZeroPartTurnReason {
		t.Fatalf("reason: %q", m.Error.Message)
	}
	if len(m.Parts) != 0 {
		t.Fatalf("parts on the failure turn: %+v", m.Parts)
	}
}

// TestTranslateAssistant_TurnFailureKinds is the class-level pin
// (AC5, pi leg): parametrized over the incident's provider failure
// kinds — every kind must surface FAILED-WITH-REASON, and the verbatim
// provider text rides wherever pi persisted it.
func TestTranslateAssistant_TurnFailureKinds(t *testing.T) {
	const capacity429 = `429 "No deployments available for selected model, Try again in 300 seconds. Passed model=glm-5.3-flash"`
	const freeLimit429 = `429 FreeUsageLimitError: free-tier quota exhausted`
	cases := []struct {
		kind       string
		stopReason string
		errMsg     string
		partial    bool   // the partial-stream-death shape: content WAS emitted
		wantText   string // exact verbatim, "" = canonical reason
	}{
		{"429_capacity_error_marker", "error", capacity429, false, capacity429},
		{"429_capacity_silent_empty", "stop", "", false, session.ZeroPartTurnReason},
		{"429_freelimit_error_marker", "error", freeLimit429, false, freeLimit429},
		{"429_freelimit_silent_empty", "stop", "", false, session.ZeroPartTurnReason},
		{"5xx_error_marker", "error", "provider 500", false, "provider 500"},
		{"midstream_break_error_marker", "error", "terminated", false, "terminated"},
		// The partial-stream-death kind (design review refinement 2):
		// content emitted, then the stream died — pi's durable failure
		// marker (stopReason=error + the verbatim) rides ON the partial
		// message; the transcript keeps the parts AND the failure.
		{"partial_stream_death", "error", capacity429, true, capacity429},
	}
	for _, tc := range cases {
		t.Run(tc.kind, func(t *testing.T) {
			var e piEntry
			if tc.partial {
				e = piPartialEntry("t-"+tc.kind, tc.stopReason, tc.errMsg)
			} else {
				e = piZeroPartEntry("t-"+tc.kind, tc.stopReason, tc.errMsg)
			}
			m := translateAssistantMessage(&e, e.Message, map[string]*piAgentMessage{})
			if m.Error == nil {
				t.Fatalf("kind %s rendered as a silent empty turn: %+v", tc.kind, m)
			}
			wantCode := session.ErrCodeProviderError
			if tc.wantText == session.ZeroPartTurnReason {
				wantCode = session.ErrCodeEmptyCompletion // design 0081 §3B: nothing observed
			}
			if m.Error.Code != wantCode {
				t.Fatalf("kind %s: error code %q, want %q", tc.kind, m.Error.Code, wantCode)
			}
			if m.Error.Message != tc.wantText {
				t.Fatalf("kind %s: reason %q, want %q", tc.kind, m.Error.Message, tc.wantText)
			}
			if tc.partial && len(m.Parts) == 0 {
				t.Fatalf("kind %s: the partial content must be PRESERVED, not dropped", tc.kind)
			}
		})
	}
}

// TestTranslateAssistant_AbortedZeroPart_StaysAborted: the user-abort
// marker is not a provider failure — the repair must never overwrite it.
func TestTranslateAssistant_AbortedZeroPart_StaysAborted(t *testing.T) {
	e := piZeroPartEntry("t2", "aborted", "")
	m := translateAssistantMessage(&e, e.Message, map[string]*piAgentMessage{})
	if m.Error == nil || m.Error.Code != session.ErrCodeAborted {
		t.Fatalf("abort marker clobbered: %+v", m.Error)
	}
}

// TestTranslateAssistant_ToolCallTurn_NotZeroPart: a toolCall-only
// assistant message HAS parts — the loop continued; never marked failed.
func TestTranslateAssistant_ToolCallTurn_NotZeroPart(t *testing.T) {
	e := piEntry{
		ID: "t3",
		Message: &piAgentMessage{
			Role:       "assistant",
			Content:    json.RawMessage(`[{"type":"toolCall","id":"c1","name":"bash","arguments":{}}]`),
			StopReason: "toolUse",
		},
	}
	m := translateAssistantMessage(&e, e.Message, map[string]*piAgentMessage{})
	if m.Error != nil {
		t.Fatalf("tool-call turn marked failed: %+v", m.Error)
	}
	if len(m.Parts) != 1 {
		t.Fatalf("parts: %+v", m.Parts)
	}
}

// TestTranslateEntries_ZeroPartTailSurfacesFailure end-to-end through
// the transcript builder: user prompt, then the incident's empty
// assistant completion — the served transcript's tail carries the
// failure, never a clean completed turn.
func TestTranslateEntries_ZeroPartTailSurfacesFailure(t *testing.T) {
	user := piEntry{
		ID: "u1",
		Message: &piAgentMessage{
			Role:    "user",
			Content: json.RawMessage(`[{"type":"text","text":"nudge"}]`),
		},
	}
	empty := piZeroPartEntry("a1", "stop", "")
	parent := "u1"
	empty.ParentID = &parent
	msgs := translateEntries([]piEntry{user, empty}, "a1")
	if len(msgs) != 2 {
		t.Fatalf("messages: %d", len(msgs))
	}
	last := msgs[len(msgs)-1]
	if last.Error == nil || !strings.Contains(last.Error.Message, "empty assistant turn") {
		t.Fatalf("tail rendered completed-empty: %+v", last)
	}
}

// TestTranslateAssistant_PartialStreamDeath_PartsPreservedWithVerbatim
// pins the AC's partial-stream contract on the pi leg: content emitted,
// stream death mid-turn — the turn carries the partial content PLUS the
// failure marker with the verbatim reason (pi's durable stopReason=error
// marker rides the partial message; the repair never overwrites it and
// the parts are never dropped).
func TestTranslateAssistant_PartialStreamDeath_PartsPreservedWithVerbatim(t *testing.T) {
	const midStream = `429 "No deployments available for selected model, Try again in 300 seconds. Passed model=glm-5.3-flash"`
	e := piPartialEntry("p1", "error", midStream)
	m := translateAssistantMessage(&e, e.Message, map[string]*piAgentMessage{})
	if len(m.Parts) != 1 || !strings.Contains(m.Parts[0].Text, "partial answer so far") {
		t.Fatalf("partial content lost: %+v", m.Parts)
	}
	if m.Error == nil || m.Error.Code != session.ErrCodeProviderError {
		t.Fatalf("partial-stream death rendered WITHOUT a failure marker: %+v", m.Error)
	}
	if m.Error.Message != midStream {
		t.Fatalf("verbatim lost: %q", m.Error.Message)
	}
}

// TestTranslateEntries_DeadTurnTranscript_ModelSwitchAndErrorSurvive pins
// the #2385 third-surface agreement on the store layer: the agent-store
// MCP session_read surface serves the persisted transcript RAW
// (SeamBridgeClient.SessionMessagesRaw marshals translateEntries' rows
// verbatim — no transform, no filter), so whether a turn failed must be
// readable from the store itself. The dead-turn neighborhood — user →
// tool-call assistant (the last thing that renders) → zero-part error
// assistant → model_change — must record ALL FOUR rows, the failure
// marker and the model_switch included, and the raw marshal (the body
// session_read serves) must carry them verbatim. The frontend
// transformHistory fix (#2385) restores the same verdict on the history
// surfaces; this pin holds the store's half of the three-surface
// agreement (store = raw truth, live SSE and history = two views).
func TestTranslateEntries_DeadTurnTranscript_ModelSwitchAndErrorSurvive(t *testing.T) {
	const verbatim = `429: {"message":"No deployments available for selected model, Try again in 300 seconds. Passed model=glm-5.3-flash. ...","type":"None","param":"None","code":"429"}`

	link := func(id string) *string {
		p := id
		return &p
	}

	user := piEntry{
		ID:       "u1",
		ParentID: nil,
		Message: &piAgentMessage{
			Role:    "user",
			Content: json.RawMessage(`[{"type":"text","text":"continue the refactor"}]`),
		},
	}
	tool := piEntry{
		ID:       "a0",
		ParentID: link("u1"),
		Message: &piAgentMessage{
			Role:       "assistant",
			Content:    json.RawMessage(`[{"type":"toolCall","id":"c1","name":"codemode","arguments":{}}]`),
			Model:      "glm-5.3-flash",
			Provider:   "fixture",
			StopReason: "toolUse",
		},
	}
	dead := piZeroPartEntry("a1", "error", verbatim)
	dead.ParentID = link("a0")
	swp := piEntry{
		Type:      "model_change",
		ID:        "sw1",
		ParentID:  link("a1"),
		Provider:  "fixture",
		ModelID:   "glm-5.3",
		Timestamp: time.Date(2026, 12, 16, 21, 19, 4, 0, time.UTC).Format(time.RFC3339Nano),
	}

	msgs := translateEntries([]piEntry{user, tool, dead, swp}, "sw1")
	if len(msgs) != 4 {
		t.Fatalf("store transcript lost rows: %d of 4 — %+v", len(msgs), msgs)
	}

	// The error-bearing assistant row (the #2385 incident shape: EMPTY
	// parts BECAUSE the turn died, the failure marker the whole issue is
	// about) survives with the verbatim provider payload.
	deadMsg := msgs[2]
	if deadMsg.Type != session.MessageAssistant {
		t.Fatalf("row 2 type: %s", deadMsg.Type)
	}
	if len(deadMsg.Parts) != 0 {
		t.Fatalf("dead turn unexpectedly carries parts: %+v", deadMsg.Parts)
	}
	if deadMsg.Error == nil || deadMsg.Error.Code != session.ErrCodeProviderError || deadMsg.Error.Message != verbatim {
		t.Fatalf("dead turn lost the verbatim failure marker: %+v", deadMsg.Error)
	}

	// The model_switch row survives with its endpoint (pi records only
	// the to-side — fromModel is nil there; the opencode leg records
	// both. The frontend divider handles all endpoint shapes).
	swMsg := msgs[3]
	if swMsg.Type != session.MessageModelSwitch {
		t.Fatalf("row 3 type: %s", swMsg.Type)
	}
	if swMsg.ToModel == nil || swMsg.ToModel.ID != "glm-5.3" {
		t.Fatalf("model_switch lost its endpoint: %+v", swMsg.ToModel)
	}

	// The raw marshal — the body the session_read surface serves —
	// carries both verbatim: the error object and the model_switch
	// type tag. Nothing between the store and the surface drops them.
	raw, err := json.Marshal(msgs)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	body := string(raw)
	if !strings.Contains(body, `"code":"provider_error"`) {
		t.Fatalf("raw session_read body lost the error code: %s", body)
	}
	if !strings.Contains(body, `"type":"model_switch"`) {
		t.Fatalf("raw session_read body lost the model_switch: %s", body)
	}
}
