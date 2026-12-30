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
	if got.Error == nil || got.Error.Code != ErrCodeEmptyCompletion {
		t.Fatalf("zero-part assistant turn with no observed error must be marked empty_completion (design 0081 §3B), got %+v", got.Error)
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
			wantCode := ErrCodeProviderError
			if k.verbatim == "" {
				wantCode = ErrCodeEmptyCompletion // design 0081 §3B: nothing observed
			}
			if got.Error.Code != wantCode {
				t.Fatalf("code: got %q, want %q", got.Error.Code, wantCode)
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

// --- The partial-stream death contract (design review refinement 2) ---------

// TestAttachPartialTurnFailure_PreservesPartsAddsMarker: content was
// emitted, then the stream broke mid-turn — the turn keeps the partial
// content AND gains the structured failure marker. Never a silent
// truncation.
func TestAttachPartialTurnFailure_PreservesPartsAddsMarker(t *testing.T) {
	m := AssistantMessage("p1", []Part{{Type: PartText, Text: "partial answer so far"}}, testTime())
	got := AttachPartialTurnFailure(m, "")
	if len(got.Parts) != 1 || got.Parts[0].Text != "partial answer so far" {
		t.Fatalf("partial content lost: %+v", got.Parts)
	}
	if got.Error == nil {
		t.Fatal("partial-stream death rendered WITHOUT a failure marker")
	}
	if got.Error.Code != ErrCodeProviderError {
		t.Fatalf("code: %q", got.Error.Code)
	}
	if got.Error.Message != PartialTurnReason {
		t.Fatalf("reason: %q", got.Error.Message)
	}
}

// TestAttachPartialTurnFailure_VerbatimRides: the observed provider
// error text rides verbatim on a partial turn.
func TestAttachPartialTurnFailure_VerbatimRides(t *testing.T) {
	const midStream = `429 "No deployments available for selected model, Try again in 300 seconds. Passed model=glm-5.3-flash"`
	m := AssistantMessage("p2", []Part{{Type: PartText, Text: "so"}}, testTime())
	got := AttachPartialTurnFailure(m, midStream)
	if got.Error == nil || got.Error.Message != midStream {
		t.Fatalf("verbatim lost on the partial turn: %+v", got.Error)
	}
}

// TestAttachPartialTurnFailure_NeverLies: no marker on a zero-part
// message (that shape is AttachTurnFailure's contract), none on a
// non-assistant message, and an existing error (the abort marker) is
// never overwritten.
func TestAttachPartialTurnFailure_NeverLies(t *testing.T) {
	empty := AssistantMessage("p3", nil, testTime())
	if got := AttachPartialTurnFailure(empty, ""); got.Error != nil {
		t.Fatalf("zero-part turn marked by the PARTIAL rule: %+v", got.Error)
	}
	user := UserMessage("p4", "hi", testTime())
	if got := AttachPartialTurnFailure(user, ""); got.Error != nil {
		t.Fatalf("user message marked: %+v", got.Error)
	}
	aborted := AssistantMessage("p5", []Part{{Type: PartText, Text: "x"}}, testTime())
	aborted.Error = &Error{Code: ErrCodeAborted, Message: "assistant turn aborted"}
	if got := AttachPartialTurnFailure(aborted, ""); got.Error.Code != ErrCodeAborted {
		t.Fatalf("abort marker clobbered: %+v", got.Error)
	}
}

// TestPartialTurnReason_IsDiagnosable.
func TestPartialTurnReason_IsDiagnosable(t *testing.T) {
	if !strings.Contains(PartialTurnReason, "partial content preserved") {
		t.Fatalf("canonical partial reason must name the shape: %q", PartialTurnReason)
	}
}

// TestAttachInterruptedTurn_2596 pins the three shapes of the #2596
// read-time interrupted-turn end.
func TestAttachInterruptedTurn_2596(t *testing.T) {
	user := Message{ID: "msg_u", SessionID: "ses", Type: MessageUser, Parts: []Part{{Type: PartText, Text: "q"}}}

	t.Run("no assistant record: one is appended", func(t *testing.T) {
		out := AttachInterruptedTurn([]Message{user})
		if len(out) != 2 {
			t.Fatalf("want 2 messages, got %d", len(out))
		}
		got := out[1]
		if got.Type != MessageAssistant || got.ID != "msg_u_interrupted" || got.SessionID != "ses" {
			t.Fatalf("appended record = %+v", got)
		}
		if got.Error == nil || got.Error.Code != ErrCodeAbortedSystem || got.Error.Message != InterruptedTurnReason {
			t.Fatalf("appended error = %+v", got.Error)
		}
	})

	t.Run("partial assistant: marked, content kept", func(t *testing.T) {
		partial := Message{ID: "msg_a", Type: MessageAssistant, Parts: []Part{{Type: PartText, Text: "half"}}}
		out := AttachInterruptedTurn([]Message{user, partial})
		if len(out) != 2 || out[1].Error == nil || out[1].Error.Code != ErrCodeAbortedSystem || len(out[1].Parts) != 1 {
			t.Fatalf("partial = %+v", out[1])
		}
	})

	t.Run("empty_completion heuristic is replaced", func(t *testing.T) {
		empty := AttachTurnFailure(Message{ID: "msg_a", Type: MessageAssistant}, "")
		out := AttachInterruptedTurn([]Message{user, empty})
		if out[1].Error.Code != ErrCodeAbortedSystem {
			t.Fatalf("want aborted_system over empty_completion, got %+v", out[1].Error)
		}
	})

	t.Run("a typed harness error is kept", func(t *testing.T) {
		failed := Message{ID: "msg_a", Type: MessageAssistant, Error: &Error{Code: ErrCodeProviderError, Message: "429"}}
		out := AttachInterruptedTurn([]Message{user, failed})
		if out[1].Error.Code != ErrCodeProviderError || out[1].Error.Message != "429" {
			t.Fatalf("the harness's own error must survive, got %+v", out[1].Error)
		}
	})

	t.Run("empty transcript", func(t *testing.T) {
		if out := AttachInterruptedTurn(nil); len(out) != 0 {
			t.Fatalf("got %+v", out)
		}
	})
}
