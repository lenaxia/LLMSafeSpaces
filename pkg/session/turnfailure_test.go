// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package session

import (
	"strings"
	"testing"
	"time"
)

// turnfailure_test.go — the turn-failure contract's pins (2026-12-13
// provider-exhaustion incident). Born-red class: every failure kind
// must surface as a failed-with-reason turn, never a completed-empty
// one; the silent zero-part shape is the pinned defect.

func testTime() time.Time { return time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC) }

func TestTurnFailureReason_CarriesVerbatim(t *testing.T) {
	const verbatim = `429 "No deployments available for selected model, Try again in 300 seconds. Passed model=glm-5.3-flash"`
	if got := TurnFailureReason(verbatim); got != verbatim {
		t.Fatalf("verbatim must ride unmodified, got %q", got)
	}
	if got := TurnFailureReason("\n  \t"); got != ZeroPartTurnReason {
		t.Fatalf("whitespace-only verbatim must fall back to the canonical reason, got %q", got)
	}
	if got := TurnFailureReason(""); got != ZeroPartTurnReason {
		t.Fatalf("empty verbatim must fall back, got %q", got)
	}
}

func TestIsZeroPartAssistant(t *testing.T) {
	if !IsZeroPartAssistant(AssistantMessage("a1", nil, testTime())) {
		t.Fatal("assistant with no parts is zero-part")
	}
	if IsZeroPartAssistant(UserMessage("u1", "hi", testTime())) {
		t.Fatal("user messages are never zero-part assistant turns")
	}
	toolPart := Message{ID: "a2", Type: MessageAssistant, Parts: []Part{{Type: PartText, Text: "x"}}}
	if IsZeroPartAssistant(toolPart) {
		t.Fatal("an assistant message with parts is not zero-part")
	}
	failed := Message{ID: "a3", Type: MessageAssistant, Error: &Error{Code: ErrCodeAborted, Message: "aborted"}}
	if IsZeroPartAssistant(failed) {
		t.Fatal("a turn already carrying an error is not the silent shape (it must be preserved, not re-marked)")
	}
}

func TestAttachTurnFailure_NeverOverwritesAnExistingError(t *testing.T) {
	aborted := Message{ID: "a1", Type: MessageAssistant, Error: &Error{Code: ErrCodeAborted, Message: "assistant turn aborted"}}
	got := AttachTurnFailure(aborted, "429")
	if got.Error == nil || got.Error.Code != ErrCodeAborted {
		t.Fatalf("existing error must survive verbatim, got %+v", got.Error)
	}
}

func TestAttachTurnFailure_MarksTheSilentShape(t *testing.T) {
	m := AssistantMessage("a1", nil, testTime())
	got := AttachTurnFailure(m, "")
	if got.Error == nil || got.Error.Code != ErrCodeProviderError {
		t.Fatalf("zero-part assistant turn must be marked provider_error, got %+v", got.Error)
	}
	if got.Error.Message != ZeroPartTurnReason {
		t.Fatalf("no verbatim observed: canonical reason expected, got %q", got.Error.Message)
	}
}

// TestTurnFailure_ClassEveryFailureKind is the class-level pin's
// shared kernel: every provider failure kind (429 capacity, 429
// free-limit, 5xx, mid-stream break) renders a FAILED turn with the
// provider error verbatim when the wire carried one — never a silent
// empty turn. The harnesses' parametrized pins build on this shape.
func TestTurnFailure_ClassEveryFailureKind(t *testing.T) {
	kinds := []struct {
		name     string
		verbatim string // "" = the wire carried no error text (empty completion)
	}{
		{"429-capacity", `429 "No deployments available for selected model, Try again in 300 seconds. Passed model=glm-5.3-flash"`},
		{"429-free-limit", `429 FreeUsageLimitError`},
		{"5xx", "500 Internal Server Error from provider"},
		{"mid-stream-break", "terminated"},
		{"empty-completion", ""},
	}
	for _, k := range kinds {
		t.Run(k.name, func(t *testing.T) {
			m := AssistantMessage("a-"+k.name, nil, testTime())
			got := AttachTurnFailure(m, k.verbatim)
			if got.Error == nil {
				t.Fatal("no failure kind may render as a silent empty turn")
			}
			if got.Error.Code != ErrCodeProviderError {
				t.Fatalf("code: got %q", got.Error.Code)
			}
			want := k.verbatim
			if want == "" {
				want = ZeroPartTurnReason
			}
			if got.Error.Message != want {
				t.Fatalf("reason: got %q, want %q", got.Error.Message, want)
			}
		})
	}
}

func TestZeroPartTurnReason_IsDiagnosable(t *testing.T) {
	// The canonical reason must name the failure class, not look like
	// prose a reader would mistake for a completed turn's text.
	if !strings.Contains(ZeroPartTurnReason, "no content") {
		t.Fatalf("canonical reason must name the empty-generation shape: %q", ZeroPartTurnReason)
	}
}
