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
	"testing"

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
	if msg.Error.Code != session.ErrCodeProviderError {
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
	if sm.Error.Code != session.ErrCodeProviderError {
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
