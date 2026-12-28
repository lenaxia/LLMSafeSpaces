package opencode

// #2585: a provider that accepts the request and never answers. With the
// platform-rendered provider deadlines (providerdeadlines.go) opencode
// 2.5.1 ends the step itself and records a provider.transport failure
// whose message names the bound that expired. The fixtures are the live
// wire (testdata/v2_provider_deadline_errors_2_5_1.json): the transcript
// must carry the typed provider_timeout outcome, never the generic
// provider_error, with the harness's words verbatim.

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/lenaxia/llmsafespaces/pkg/session"
)

func loadDeadlineFixture(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	raw, err := os.ReadFile("testdata/v2_provider_deadline_errors_2_5_1.json")
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var fx map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatalf("decode fixture: %v", err)
	}
	return fx
}

func TestTranslateV2History_ProviderDeadlineIsATypedTimeout(t *testing.T) {
	fx := loadDeadlineFixture(t)
	cases := []struct {
		shape     string
		wantMsg   string
		wantParts bool
	}{
		{"headers", "Timed out waiting for response headers", false},         // first-token deadline
		{"data", "Timed out waiting for response data", true},                // stall deadline: partial kept
		{"complete", "Timed out waiting for the response to complete", true}, // request total
	}
	for _, tc := range cases {
		t.Run(tc.shape, func(t *testing.T) {
			msgs := decodeV2History(t, string(fx[tc.shape]))
			m := lastAssistant(t, msgs)
			if m.Error == nil {
				t.Fatalf("deadline-ended turn carries no error: %+v", m)
			}
			if m.Error.Code != session.ErrCodeProviderTimeout {
				t.Fatalf("code = %q, want %q (a silent provider is a timeout, not a refusal)", m.Error.Code, session.ErrCodeProviderTimeout)
			}
			if m.Error.Message != tc.wantMsg {
				t.Fatalf("message = %q, want the harness's verbatim %q", m.Error.Message, tc.wantMsg)
			}
			if tc.wantParts && len(m.Parts) == 0 {
				t.Fatalf("partial content dropped on a stall timeout: %+v", m)
			}
			if !session.IsTurnOutcomeCode(m.Error.Code) {
				t.Fatalf("code %q outside the closed vocabulary", m.Error.Code)
			}
			// Every attempt of the retry ladder that minted its own
			// message is a timeout too, never a provider_error.
			for _, mm := range msgs {
				if mm.Type == session.MessageAssistant && mm.Error != nil && mm.Error.Code == session.ErrCodeProviderError {
					t.Fatalf("attempt %s labeled provider_error: %+v", mm.ID, mm.Error)
				}
			}
		})
	}
}

// A transport failure that is NOT a deadline (connection refused, TLS)
// stays a provider_error: the provider refused or was unreachable.
func TestTranslateV2MessageError_TransportNonDeadlineStaysProviderError(t *testing.T) {
	for _, e := range []V2MessageError{
		{Type: "provider.transport", Message: "Unable to connect. Is the computer able to access the url?"},
		{Type: "provider.internal", Message: "Timed out waiting for response headers"}, // wrong type: not the harness deadline
		{Type: "provider.internal", Message: "S4-UPSTREAM-503: upstream overloaded"},
	} {
		got := translateV2MessageError(&e)
		if got == nil || got.Code != session.ErrCodeProviderError || got.Message != e.Message {
			t.Fatalf("%+v → %+v, want provider_error verbatim", e, got)
		}
	}
}

// The idle record alone names the deadline (the assistant message lost
// its own record): the zero-part turn still reads provider_timeout, and
// a partial turn keeps its content under the timeout marker.
func TestApplyV2IdleOutcome_DeadlineOnIdleRecordOnly(t *testing.T) {
	idle := &V2MessageError{Type: "provider.transport", Message: "Timed out waiting for response headers"}
	empty := session.AttachTurnFailure(session.Message{Type: session.MessageAssistant}, "")
	got := applyV2IdleOutcome(empty, "failed", idle)
	if got.Error == nil || got.Error.Code != session.ErrCodeProviderTimeout || got.Error.Message != idle.Message {
		t.Fatalf("zero-part: got %+v, want provider_timeout %q", got.Error, idle.Message)
	}
	partial := session.Message{Type: session.MessageAssistant, Parts: []session.Part{{Type: session.PartText, Text: "half"}}}
	got = applyV2IdleOutcome(partial, "failed", &V2MessageError{Type: "provider.transport", Message: "Timed out waiting for response data"})
	if got.Error == nil || got.Error.Code != session.ErrCodeProviderTimeout || len(got.Parts) != 1 {
		t.Fatalf("partial: got %+v parts=%d, want provider_timeout with the part kept", got.Error, len(got.Parts))
	}
}
