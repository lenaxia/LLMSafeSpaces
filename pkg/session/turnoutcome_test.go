package session

import (
	"encoding/json"
	"os"
	"sort"
	"strings"
	"testing"
)

type outcomeFixture struct {
	Outcomes []struct {
		Code  string `json:"code"`
		Label string `json:"label"`
		Hint  string `json:"hint"`
	} `json:"outcomes"`
}

// TestTurnOutcomeCodes_MatchSharedFixture pins the closed vocabulary to
// the shared fixture the frontend render pins read: a code added on one
// side without the other reddens here or there (design 0081 §3B).
func TestTurnOutcomeCodes_MatchSharedFixture(t *testing.T) {
	raw, err := os.ReadFile("testdata/turn_outcomes.json")
	if err != nil {
		t.Fatal(err)
	}
	var fx outcomeFixture
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatal(err)
	}
	var fixtureCodes []string
	for _, o := range fx.Outcomes {
		if o.Label == "" || o.Hint == "" {
			t.Fatalf("outcome %q needs a label and a recovery hint", o.Code)
		}
		fixtureCodes = append(fixtureCodes, o.Code)
	}
	got := append([]string{}, TurnOutcomeCodes...)
	sort.Strings(got)
	sort.Strings(fixtureCodes)
	if len(got) != len(fixtureCodes) {
		t.Fatalf("vocabulary %v != fixture %v", got, fixtureCodes)
	}
	for i := range got {
		if got[i] != fixtureCodes[i] {
			t.Fatalf("vocabulary %v != fixture %v", got, fixtureCodes)
		}
	}
}

// TestAttachTurnFailure_OutcomeTable is the classifier's table: which
// shape gets which outcome. "empty_completion" ONLY when the provider
// returned nothing and nothing else is on record.
func TestAttachTurnFailure_OutcomeTable(t *testing.T) {
	cases := []struct {
		name     string
		in       Message
		verbatim string
		wantCode string
		wantMsg  string
	}{
		{"silent empty → empty_completion", Message{Type: MessageAssistant}, "", ErrCodeEmptyCompletion, ZeroPartTurnReason},
		{"whitespace verbatim → empty_completion", Message{Type: MessageAssistant}, " \n", ErrCodeEmptyCompletion, ZeroPartTurnReason},
		{"observed provider error → provider_error verbatim", Message{Type: MessageAssistant}, "429 capacity", ErrCodeProviderError, "429 capacity"},
		{"user abort kept", Message{Type: MessageAssistant, Error: &Error{Code: ErrCodeAborted, Message: "Step interrupted"}}, "", ErrCodeAborted, "Step interrupted"},
		{"system abort kept", Message{Type: MessageAssistant, Error: &Error{Code: ErrCodeAbortedSystem, Message: "harness_restart"}}, "", ErrCodeAbortedSystem, "harness_restart"},
		{"provider timeout kept (#2585)", Message{Type: MessageAssistant, Error: &Error{Code: ErrCodeProviderTimeout, Message: "Timed out waiting for response headers"}}, "", ErrCodeProviderTimeout, "Timed out waiting for response headers"},
		{"awaiting input kept", Message{Type: MessageAssistant, Error: &Error{Code: ErrCodeInterruptedAwaitingInput, Message: "q"}}, "", ErrCodeInterruptedAwaitingInput, "q"},
		{"reaper-recovered turn kept as awaiting input", Message{Type: MessageAssistant, Error: &Error{Code: ErrCodeInterruptedAwaitingInput, Message: DetailLostInputRecovered}}, "", ErrCodeInterruptedAwaitingInput, DetailLostInputRecovered},
		{"content → untouched", Message{Type: MessageAssistant, Parts: []Part{{Type: PartText, Text: "hi"}}}, "", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := AttachTurnFailure(tc.in, tc.verbatim)
			if tc.wantCode == "" {
				if got.Error != nil {
					t.Fatalf("want no error, got %+v", got.Error)
				}
				return
			}
			if got.Error == nil || got.Error.Code != tc.wantCode || got.Error.Message != tc.wantMsg {
				t.Fatalf("got %+v, want {%s %s}", got.Error, tc.wantCode, tc.wantMsg)
			}
			if !IsTurnOutcomeCode(got.Error.Code) {
				t.Fatalf("code %q outside the closed vocabulary", got.Error.Code)
			}
		})
	}
}

// The 2026-12-27 ruling: a turn the lost-input reaper ended is
// INTERRUPTED_AWAITING_INPUT — its recovery is answering the question,
// never a retry (which ABORTED_SYSTEM / PROVIDER_ERROR would advise).
func TestTurnOutcome_AwaitingInputRecoveryIsAnswerNotRetry(t *testing.T) {
	raw, err := os.ReadFile("testdata/turn_outcomes.json")
	if err != nil {
		t.Fatal(err)
	}
	var fx outcomeFixture
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatal(err)
	}
	for _, o := range fx.Outcomes {
		if o.Code != ErrCodeInterruptedAwaitingInput {
			continue
		}
		h := strings.ToLower(o.Hint)
		if !strings.Contains(h, "answer") || strings.Contains(h, "retry") {
			t.Fatalf("interrupted_awaiting_input must direct the user to answer the question, never to retry: %q", o.Hint)
		}
		return
	}
	t.Fatal("interrupted_awaiting_input missing from the fixture")
}
