// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

// seamclient_sendresult_pins_test.go — the F2 born-red pins (the
// 2026-12-19 rev-2 real-LLM verification): SessionSend's settle verdict
// was typed against the WRONG carrier. pi's assistant replies carry
// their text in Parts (translateAssistantMessage builds
// session.AssistantMessage(id, parts, …) — Message.Text stays empty by
// construction), but the seam read was `Text: last.Text` with no parts
// fallback, so EVERY pi reply settled as an empty SendResult — the B5
// compaction suite's "fill turn settled EMPTY" red
// (compaction/w2-c3.bin is the decisive get_entries capture: the
// assistant entry holds the text block, the seam returned ""). The
// latent half: the two no-assistant-response paths (stream ended
// without agent_settled + empty transcript; settled + empty
// transcript) returned &agent.SendResult{}, nil — a silent empty that
// every consumer (the settle witness, the model-call tools) renders as
// a completed-empty answer. B2's fidelity: never silence.
//
// Pin surface: pins 1-3 drive the full SessionSend wire over the
// recorded-fixture transport; pin 4 drives seamSettleVerdict's decision
// table directly (the table's empty-page arms have no fixture route —
// the fixture's started-disposition prompt always persists a
// branch-visible user entry, so a full-path empty-page pin would need a
// fixture that lies; the table is the single call site, and pin 3 gives
// the stream-end path its full-wire behavioral red).

import (
	"context"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/session"
	"github.com/stretchr/testify/require"
)

// TestSeamClient_SessionSend_ReplyTextRidesPartsJoin is the born-red
// empty-settle pin: the fixture's settled reply ("persisted reply")
// rides the assistant entry's text PART; Message.Text is empty by the
// adapter's construction. The seam's settle verdict must surface the
// reply text — pre-fix it surfaced "" (the w2-c3 capture's shape).
func TestSeamClient_SessionSend_ReplyTextRidesPartsJoin(t *testing.T) {
	c, _ := newSeamFixtureClient(t)
	res, err := c.SessionSend(context.Background(), fixtureSessionID, "remember the number 42", "", nil)
	require.NoError(t, err)
	require.NotNil(t, res)
	require.Equal(t, "persisted reply", res.Text,
		"the settle verdict's text must fall back to joining the text PARTS (pi's assistant replies carry their text in Parts; Message.Text is empty by the adapter's construction) — the pre-fix bare last.Text read settled every pi reply empty (the B5 'fill turn settled EMPTY' red)")
	require.NotEmpty(t, res.MessageID, "the settle verdict keeps the entry correlation")
}

// TestSeamClient_SessionSend_PartsFallback_MultiTextJoin pins the
// fallback's SHAPE: text parts join "\n" in wire order (the opencode
// SendResult's rule — non-empty text parts only), thinking/tool parts
// contribute nothing. The scripted reply mirrors the live pi shape
// (the w2-c3 capture: thinking block + text block, thinkingSignature
// riding).
func TestSeamClient_SessionSend_PartsFallback_MultiTextJoin(t *testing.T) {
	c, ft := newSeamFixtureClient(t)
	ft.mu.Lock()
	ft.assistantReply = func(int) map[string]any {
		return map[string]any{
			"role": "assistant",
			"content": []any{
				map[string]any{"type": "thinking", "thinking": "the reasoning block contributes no reply text", "thinkingSignature": "reasoning_content"},
				map[string]any{"type": "text", "text": "alpha line"},
				map[string]any{"type": "text", "text": "beta line"},
			},
			"api": "openai-completions", "provider": "fixture", "model": "fixture-model",
			"stopReason": "stop",
		}
	}
	ft.mu.Unlock()

	res, err := c.SessionSend(context.Background(), fixtureSessionID, "multi-part turn", "", nil)
	require.NoError(t, err)
	require.Equal(t, "alpha line\nbeta line", res.Text,
		"the parts fallback joins the text parts \\n-joined in wire order (the opencode SendResult's shape) — thinking blocks never leak into the reply text")
}

// TestSeamClient_SessionSend_StreamEndWithoutSettle_AuthoritativeRead
// pins the stream-end posture on the full wire: the event stream DIES
// before agent_settled (killStream's benign close — the bridge-hiccup
// shape) but the transcript holds the COMPLETE reply — the verdict is
// the authoritative read, never a failed send (a lost settle frame
// never fails a turn whose reply landed), and the reply text is the
// parts join. Born-red on the text: the pre-fix read returned "".
func TestSeamClient_SessionSend_StreamEndWithoutSettle_AuthoritativeRead(t *testing.T) {
	c, ft := newSeamFixtureClient(t)
	// The scripted stream carries NO agent_settled: the send's settle
	// wait only ends when the stream closes under it.
	ft.mu.Lock()
	ft.eventsScript = []byte(`{"type":"agent_start"}` + "\n" + `{"type":"turn_start"}` + "\n")
	ft.mu.Unlock()
	// Close the stream mid-wait (the benign end-of-stream shape — no
	// error record, just the close): waitForSettle answers
	// (settled=false, err=nil) and the post-settle read runs.
	go func() {
		time.Sleep(100 * time.Millisecond)
		ft.killStream(fixtureSessionID, nil)
	}()

	res, err := c.SessionSend(context.Background(), fixtureSessionID, "stream-end turn", "", nil)
	require.NoError(t, err,
		"a stream that ended without agent_settled over a COMPLETE reply is the authoritative-read posture — the lost settle frame never fails the landed turn")
	require.NotNil(t, res)
	require.Equal(t, "persisted reply", res.Text,
		"the authoritative read's text is the parts join (born-red: the pre-fix bare last.Text read returned \"\" on this very path — the stream-end shape the F2 finding named)")
}

// TestSeamClient_SessionSend_HandledVerdictNeverSilent pins the handled
// disposition's typed verdict (the 2026-12-20 review round 1): a
// prompt consumed by an extension/input handler starts NO run
// (rpc.md), but the pre-fix arm returned a bare &agent.SendResult{},
// nil — the surviving silent-empty this file's head (and
// seamSettleVerdict's own comment) declare retired. Consumers read
// SendResult.Text and cannot distinguish a handled prompt from an
// empty reply: the F2 failure signature. The verdict rides the
// adapter's handledMessage posture — the pi-handled marker text
// surfaces, never a bare empty.
func TestSeamClient_SessionSend_HandledVerdictNeverSilent(t *testing.T) {
	c, ft := newSeamFixtureClient(t)
	ft.armDisposition("handled")
	res, err := c.SessionSend(context.Background(), fixtureSessionID, "handled turn", "", nil)
	require.NoError(t, err,
		"a handled prompt is a success — the handler consumed it; the verdict is typed, never an error")
	require.NotNil(t, res, "the verdict rides — a bare empty result is the F2 silent-empty signature")
	m := handledMessage()
	require.Equal(t, m.Text, res.Text,
		"the handled verdict carries the adapter's pi-handled marker text — never a bare empty (born-red: the pre-fix arm returned &agent.SendResult{}, nil)")
	require.Equal(t, m.ID, res.MessageID,
		"the handled verdict carries the pi-handled id — the consumer can key the shape, a handled prompt is never indistinguishable from a real reply")
}

// TestSeamSettleVerdict_TypedArms pins the decision table's arms
// (helper-level — see the file head for why the empty-page arms have no
// fixture route). The two typed arms are born-red: the pre-fix code
// returned (&agent.SendResult{}, nil) on exactly these arms.
func TestSeamSettleVerdict_TypedArms(t *testing.T) {
	reply := session.Message{ID: "entry-1", Type: session.MessageAssistant}
	reply.Parts = []session.Part{{Type: session.PartText, Text: "persisted reply"}}

	// The aborted arm (pre-existing, pinned so the table holds it).
	res, err := seamSettleVerdict(nil, false, true)
	require.Error(t, err)
	require.Contains(t, err.Error(), "aborted before any assistant response")
	require.Nil(t, res)

	// Arm 1 — stream ended without agent_settled, no response: the
	// outcome is UNKNOWN, typed (pre-fix: silent empty).
	res, err = seamSettleVerdict(nil, false, false)
	require.Error(t, err, "the stream-end-without-settle arm is typed (never a silent empty settle)")
	require.Nil(t, res, "no result rides a typed failure")
	require.Contains(t, err.Error(), "without agent_settled", "the failure names the stream-end shape")

	// Arm 2 — settled, no response: the completed-empty class, typed
	// (pre-fix: silent empty).
	res, err = seamSettleVerdict(nil, true, false)
	require.Error(t, err, "a settled turn with no assistant response is the completed-empty class — never a silent empty settle")
	require.Nil(t, res, "no result rides a typed failure")
	require.Contains(t, err.Error(), "completed-empty", "the failure names the completed-empty class")

	// The authoritative read: the reply rides with the parts-joined text.
	res, err = seamSettleVerdict([]session.Message{reply}, true, false)
	require.NoError(t, err)
	require.NotNil(t, res)
	require.Equal(t, "persisted reply", res.Text)
	require.Equal(t, "entry-1", res.MessageID)

	// The failed-turn arm keeps its envelope shape: the result rides,
	// the typed error carries the code verbatim.
	failed := reply
	failed.Error = &session.Error{Code: "aborted", Message: "assistant turn aborted"}
	res, err = seamSettleVerdict([]session.Message{failed}, true, false)
	require.Error(t, err)
	require.Contains(t, err.Error(), "aborted: assistant turn aborted")
	require.NotNil(t, res, "the failed turn's identity rides back (the adapter Send's envelope shape)")
}
