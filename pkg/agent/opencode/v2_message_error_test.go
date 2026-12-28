package opencode

// The V2 store message's own failure record (2026-12-27
// rational-abbey-wiggles incident). opencode 2.5.1 writes
// {"error":{"type":"aborted","message":"Step interrupted"}} on an aborted
// step; V2Message did not model the field, so the record was dropped and
// the zero-part repair labeled every aborted empty step "generation
// produced no content (empty assistant turn)" — the "Turn failed" text a
// user saw right after a client abort. The fixtures below are the live
// wire shapes, newest-first as the store serves them.

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/lenaxia/llmsafespaces/pkg/session"
)

func decodeV2History(t *testing.T, body string) []session.Message {
	t.Helper()
	var wire struct {
		Data []V2Message `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &wire); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return translateV2History(wire.Data)
}

func lastAssistant(t *testing.T, msgs []session.Message) session.Message {
	t.Helper()
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Type == session.MessageAssistant {
			return msgs[i]
		}
	}
	t.Fatalf("no assistant message in %+v", msgs)
	return session.Message{}
}

func TestTranslateV2History_AbortedZeroPartStepIsAnAbortNotAProviderFailure(t *testing.T) {
	msgs := decodeV2History(t, `{"data":[
		{"id":"msg_idle","time":{"created":1798346946149},"type":"idle","outcome":"interrupted"},
		{"id":"msg_step","time":{"created":1798346944258,"completed":1798346946076},"type":"assistant","agent":"build",
		 "model":{"id":"global.anthropic.claude-opus-5-5","providerID":"amazon-bedrock","variant":"default"},
		 "content":[],"finish":"error","error":{"type":"aborted","message":"Step interrupted"}}
	]}`)
	m := lastAssistant(t, msgs)
	if m.Error == nil {
		t.Fatalf("aborted step carries no error: %+v", m)
	}
	if m.Error.Code != session.ErrCodeAborted {
		t.Fatalf("code = %q, want %q (an abort is never a provider failure)", m.Error.Code, session.ErrCodeAborted)
	}
	if m.Error.Message == session.ZeroPartTurnReason {
		t.Fatalf("aborted step mislabeled with the zero-part reason %q", m.Error.Message)
	}
	if m.Error.Message != "Step interrupted" {
		t.Fatalf("message = %q, want the harness's verbatim %q", m.Error.Message, "Step interrupted")
	}
}

func TestTranslateV2History_AbortedStepWithPartsKeepsPartsAndAbortMarker(t *testing.T) {
	msgs := decodeV2History(t, `{"data":[
		{"id":"msg_idle","time":{"created":3},"type":"idle","outcome":"interrupted"},
		{"id":"msg_step","time":{"created":2,"completed":3},"type":"assistant",
		 "content":[{"type":"text","id":"p1","text":"partial"}],
		 "finish":"error","error":{"type":"aborted","message":"Step interrupted"}}
	]}`)
	m := lastAssistant(t, msgs)
	if len(m.Parts) != 1 || m.Parts[0].Text != "partial" {
		t.Fatalf("parts lost: %+v", m.Parts)
	}
	if m.Error == nil || m.Error.Code != session.ErrCodeAborted {
		t.Fatalf("want abort marker, got %+v (the partial-stream repair must not relabel an abort)", m.Error)
	}
	if m.Error.Message == session.PartialTurnReason {
		t.Fatalf("aborted step mislabeled with the partial-stream reason")
	}
}

func TestTranslateV2History_ProviderErrorRidesVerbatim(t *testing.T) {
	msgs := decodeV2History(t, `{"data":[
		{"id":"msg_idle","time":{"created":2},"type":"idle","outcome":"failed"},
		{"id":"msg_step","time":{"created":1,"completed":1},"type":"assistant","content":[],
		 "finish":"error","error":{"type":"provider.auth","message":"Missing auth credential: value"}}
	]}`)
	m := lastAssistant(t, msgs)
	if m.Error == nil || m.Error.Code != session.ErrCodeProviderError {
		t.Fatalf("want provider_error, got %+v", m.Error)
	}
	if m.Error.Message != "Missing auth credential: value" {
		t.Fatalf("message = %q, want the verbatim provider error", m.Error.Message)
	}
}

func TestTranslateV2History_NoErrorRecordKeepsCanonicalZeroPartReason(t *testing.T) {
	msgs := decodeV2History(t, `{"data":[
		{"id":"msg_step","time":{"created":1,"completed":1},"type":"assistant","content":[],"finish":"stop"}
	]}`)
	m := lastAssistant(t, msgs)
	if m.Error == nil || m.Error.Code != session.ErrCodeEmptyCompletion || m.Error.Message != session.ZeroPartTurnReason {
		t.Fatalf("silent empty turn must keep the canonical zero-part failure, got %+v", m.Error)
	}
}

func TestTranslateV2MessageError_Shapes(t *testing.T) {
	cases := []struct {
		name     string
		in       *V2MessageError
		wantNil  bool
		wantCode string
		wantMsg  string
	}{
		{name: "nil", in: nil, wantNil: true},
		{name: "empty", in: &V2MessageError{}, wantNil: true},
		{name: "aborted blank message", in: &V2MessageError{Type: "aborted"}, wantCode: session.ErrCodeAborted, wantMsg: "turn aborted"},
		{name: "provider blank message uses type", in: &V2MessageError{Type: "provider.throttled"}, wantCode: session.ErrCodeProviderError, wantMsg: "provider.throttled"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := translateV2MessageError(tc.in)
			if tc.wantNil {
				if got != nil {
					t.Fatalf("want nil, got %+v", got)
				}
				return
			}
			if got == nil || got.Code != tc.wantCode || got.Message != tc.wantMsg {
				t.Fatalf("got %+v, want {%s %s}", got, tc.wantCode, tc.wantMsg)
			}
		})
	}
}

// The idle record's own reason (design 0081 §3B): on 2.5.1 a "failed"
// idle record carries the provider's error, e.g. the #2534 incident's
// {"type":"provider.auth","message":"Missing auth credential: value"}.
// A zero-part step with no record of its own must surface THAT reason
// as provider_error, never empty_completion (the provider did not
// return nothing — the turn failed with a reason).
func TestTranslateV2History_IdleFailureReasonRidesTheEmptyStep(t *testing.T) {
	msgs := decodeV2History(t, `{"data":[
		{"id":"msg_idle","time":{"created":2},"type":"idle","outcome":"failed","error":{"type":"provider.auth","message":"Missing auth credential: value"}},
		{"id":"msg_step","time":{"created":1,"completed":1},"type":"assistant","content":[],"finish":"stop"}
	]}`)
	m := lastAssistant(t, msgs)
	if m.Error == nil || m.Error.Code != session.ErrCodeProviderError || m.Error.Message != "Missing auth credential: value" {
		t.Fatalf("want provider_error with the idle record's verbatim reason, got %+v", m.Error)
	}
}

func TestTranslateV2History_IdleFailureReasonRidesThePartialStep(t *testing.T) {
	msgs := decodeV2History(t, `{"data":[
		{"id":"msg_idle","time":{"created":2},"type":"idle","outcome":"failed","error":{"type":"provider.stream","message":"stream reset by peer"}},
		{"id":"msg_step","time":{"created":1,"completed":1},"type":"assistant","content":[{"type":"text","id":"p1","text":"half"}],"finish":"stop"}
	]}`)
	m := lastAssistant(t, msgs)
	if len(m.Parts) != 1 {
		t.Fatalf("partial content lost: %+v", m.Parts)
	}
	if m.Error == nil || m.Error.Code != session.ErrCodeProviderError || m.Error.Message != "stream reset by peer" {
		t.Fatalf("want the idle record's verbatim reason on the partial turn, got %+v", m.Error)
	}
}

// The LIVE send seam carries the idle record's reason too (design 0081
// §3B): awaitTurnEndV2 captures the failed idle item's error and the
// adapter's send folds it — the send and the history must agree (the
// #2534 "Missing auth credential" turn read empty_completion on the send
// while the history would say provider_error).
func TestAdapterSendV2_IdleErrorRidesTheSend(t *testing.T) {
	f := newV2WireFake(t, true)
	f.respond["POST /api/session/ses_v2/prompt"] = func(w http.ResponseWriter, _ string) {
		writeJSON(w, http.StatusOK, `{"data":{"id":"msg_u","sessionID":"ses_v2"}}`)
	}
	f.respond["GET /api/session/ses_v2/message"] = func(w http.ResponseWriter, _ string) {
		writeJSON(w, http.StatusOK, `{"data":[
			{"type":"idle","id":"i1","outcome":"failed","error":{"type":"provider.auth","message":"Missing auth credential: value"}},
			{"type":"assistant","id":"a1","finish":"stop","content":[]}
		]}`)
	}
	policy, _ := ocFake429Policy(1)
	a := ocAdapter429(t, f, policy, nil)
	msg, err := a.Send(context.Background(), "", "ws", "ses_v2", "hi", session.SendOpts{})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if msg.Error == nil || msg.Error.Code != session.ErrCodeProviderError || msg.Error.Message != "Missing auth credential: value" {
		t.Fatalf("the send must carry the idle record's verbatim reason as provider_error, got %+v", msg.Error)
	}
}

// 2026-12-27 aacdc929: a provider POLICY refusal translates to the
// non-retryable provider_policy_refusal code with the provider's text
// verbatim — on the step's own error record and on the idle verdict.
func TestTranslateV2History_PolicyRefusalCarriesTheNonRetryableCode(t *testing.T) {
	const refusal = "validationException: cyber_policy: This request has been flagged for potentially high-risk cyber activity"
	for name, history := range map[string]string{
		"step error record": `{"data":[
		{"id":"msg_idle","time":{"created":2},"type":"idle","outcome":"failed"},
		{"id":"msg_step","time":{"created":1,"completed":1},"type":"assistant","content":[],
		 "finish":"error","error":{"type":"provider.invalid-request","message":"` + refusal + `"}}
	]}`,
		"idle verdict only": `{"data":[
		{"id":"msg_idle","time":{"created":2},"type":"idle","outcome":"failed","error":{"type":"provider.invalid-request","message":"` + refusal + `"}},
		{"id":"msg_step","time":{"created":1,"completed":1},"type":"assistant","content":[],"finish":"stop"}
	]}`,
	} {
		t.Run(name, func(t *testing.T) {
			m := lastAssistant(t, decodeV2History(t, history))
			if m.Error == nil || m.Error.Code != session.ErrCodeProviderPolicyRefusal || m.Error.Message != refusal {
				t.Fatalf("want {%s, the provider text verbatim}, got %+v", session.ErrCodeProviderPolicyRefusal, m.Error)
			}
		})
	}
}
