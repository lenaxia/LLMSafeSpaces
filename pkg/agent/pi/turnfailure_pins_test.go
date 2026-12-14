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
	if m.Error.Code != session.ErrCodeProviderError {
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
		wantText   string // exact verbatim, "" = canonical reason
	}{
		{"429_capacity_error_marker", "error", capacity429, capacity429},
		{"429_capacity_silent_empty", "stop", "", session.ZeroPartTurnReason},
		{"429_freelimit_error_marker", "error", freeLimit429, freeLimit429},
		{"429_freelimit_silent_empty", "stop", "", session.ZeroPartTurnReason},
		{"5xx_error_marker", "error", "provider 500", "provider 500"},
		{"midstream_break_error_marker", "error", "terminated", "terminated"},
	}
	for _, tc := range cases {
		t.Run(tc.kind, func(t *testing.T) {
			e := piZeroPartEntry("t-"+tc.kind, tc.stopReason, tc.errMsg)
			m := translateAssistantMessage(&e, e.Message, map[string]*piAgentMessage{})
			if m.Error == nil {
				t.Fatalf("kind %s rendered as a silent empty turn: %+v", tc.kind, m)
			}
			if m.Error.Code != session.ErrCodeProviderError {
				t.Fatalf("kind %s: error code %q", tc.kind, m.Error.Code)
			}
			if m.Error.Message != tc.wantText {
				t.Fatalf("kind %s: reason %q, want %q", tc.kind, m.Error.Message, tc.wantText)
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
