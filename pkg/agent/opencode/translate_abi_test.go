// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"encoding/json"
	"testing"
	"time"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func fixedClock() time.Time { return time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC) }

func tx() *ABITranslator { tr := &ABITranslator{}; tr.Now = fixedClock; return tr }

func parse(t *testing.T, raw string) (*abiv1.Event, bool) {
	t.Helper()
	evt, ok, err := tx().Parse([]byte(raw))
	require.NoError(t, err)
	return evt, ok
}

// TestTranslateABI_UnknownEventCustomValve: unknown event types pass
// through the contract's Custom valve with the original payload preserved —
// nothing silently dropped (issue #1137: the 14k-unknown lesson relocated).
func TestTranslateABI_UnknownEventCustomValve(t *testing.T) {
	raw := `{"id":"evt42","type":"session.next.tool.frobnicated","properties":{"sessionID":"ses1","weird":[1,2,{"a":"b"}]}}`
	evt, ok := parse(t, raw)
	require.True(t, ok, "unknown type must NOT be dropped")
	assert.Equal(t, abiv1.EventType_EVENT_TYPE_PART_START, evt.Type)
	require.NotNil(t, evt.Part)
	require.Equal(t, abiv1.PartType_PART_TYPE_CUSTOM, evt.Part.Type)
	custom := evt.Part.GetCustom()
	require.NotNil(t, custom)
	assert.Equal(t, "opencode.event.session.next.tool.frobnicated", custom.Kind)
	assert.Equal(t, "ses1", evt.SessionId)
	var payload map[string]any
	require.NoError(t, json.Unmarshal(custom.Data, &payload))
	assert.Equal(t, "ses1", payload["sessionID"], "original payload preserved verbatim")
}

// TestTranslateABI_IDPreservation: store message/part/session IDs in ==
// contract IDs out (I12 stitch rule; issue #1137: id_preservation_stitch).
func TestTranslateABI_IDPreservation(t *testing.T) {
	evt, ok := parse(t, `{"id":"evt1","type":"message.part.updated","properties":{"sessionID":"sesS","part":{"id":"prtP","messageID":"msgM","sessionID":"sesS2","type":"text","text":"hi"}}}`)
	require.True(t, ok)
	assert.Equal(t, "sesS", evt.SessionId)
	require.NotNil(t, evt.Part)
	assert.Equal(t, "prtP", evt.Part.Id, "part ID preserved")
	assert.Equal(t, "msgM", evt.MessageId, "message ID preserved")

	evt2, ok := parse(t, `{"id":"evt2","type":"message.created","properties":{"sessionID":"sesS","info":{"id":"msgM2","role":"assistant","sessionID":"sesS","time":{"created":1787874778675}}}}`)
	require.True(t, ok)
	require.NotNil(t, evt2.Message)
	assert.Equal(t, "msgM2", evt2.Message.Id, "store message ID preserved through info.id")
	assert.Equal(t, "sesS", evt2.Message.SessionId)
}

// TestTranslateABI_BusyStepBoundaries: busy derives from step boundaries;
// a failed step clears busy (issue #1137: busy_step_boundaries).
func TestTranslateABI_BusyStepBoundaries(t *testing.T) {
	cases := []struct {
		name     string
		raw      string
		wantType abiv1.EventType
		busy     bool
	}{
		{"prompted", `{"id":"e1","type":"session.next.prompted","properties":{"sessionID":"s1","messageID":"m1"}}`, abiv1.EventType_EVENT_TYPE_SESSION_STATUS, true},
		{"step_started", `{"id":"e2","type":"session.next.step.started","properties":{"sessionID":"s1","assistantMessageID":"m2"}}`, abiv1.EventType_EVENT_TYPE_MESSAGE_START, true},
		{"status_busy", `{"id":"e3","type":"session.status","properties":{"sessionID":"s1","status":{"type":"busy"}}}`, abiv1.EventType_EVENT_TYPE_SESSION_STATUS, true},
		{"status_idle", `{"id":"e4","type":"session.status","properties":{"sessionID":"s1","status":{"type":"idle"}}}`, abiv1.EventType_EVENT_TYPE_SESSION_STATUS, false},
		{"session_idle", `{"id":"e5","type":"session.idle","properties":{"sessionID":"s1"}}`, abiv1.EventType_EVENT_TYPE_SESSION_STATUS, false},
		{"step_failed_clears_busy", `{"id":"e6","type":"session.next.step.failed","properties":{"sessionID":"s1","assistantMessageID":"m2","error":{"type":"unknown","message":"boom"}}}`, abiv1.EventType_EVENT_TYPE_ERROR, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			evt, ok := parse(t, tc.raw)
			require.True(t, ok)
			assert.Equal(t, tc.wantType, evt.Type)
			if tc.wantType == abiv1.EventType_EVENT_TYPE_SESSION_STATUS {
				if tc.busy {
					assert.Equal(t, abiv1.SessionStatus_SESSION_STATUS_BUSY, evt.Status)
				} else {
					assert.Equal(t, abiv1.SessionStatus_SESSION_STATUS_IDLE, evt.Status)
				}
			}
		})
	}
}

// TestTranslateABI_BillingFieldsCarried: step.ended tokens and
// message-level cost map to contract Cost (Epic 33 shape).
func TestTranslateABI_BillingFieldsCarried(t *testing.T) {
	// finish:"tool-calls" keeps the mid-turn MESSAGE_END shape; the
	// terminal (non-tool-calls) step maps to IDLE carrying the cost
	// (#1293 r1 inversion — both shapes still carry the cost).
	evt, ok := parse(t, `{"id":"e1","type":"session.next.step.ended","properties":{"sessionID":"s1","assistantMessageID":"m2","finish":"tool-calls","tokens":{"input":100,"output":50,"reasoning":10,"cache":{"read":5,"write":0}}}}`)
	require.True(t, ok)
	assert.Equal(t, abiv1.EventType_EVENT_TYPE_MESSAGE_END, evt.Type)
	require.NotNil(t, evt.Message)
	require.NotNil(t, evt.Message.Cost)
	assert.Equal(t, int64(100), evt.Message.Cost.InputTokens)
	assert.Equal(t, int64(50), evt.Message.Cost.OutputTokens)
	assert.Equal(t, int64(10), evt.Message.Cost.ReasoningTokens)
	assert.Equal(t, int64(5), evt.Message.Cost.CacheReadTokens)

	evt2, ok := parse(t, `{"id":"e2","type":"message.updated","properties":{"sessionID":"s1","info":{"id":"m3","role":"assistant","cost":{"total":0.012},"tokens":{"input":10,"output":5,"reasoning":0,"cache":{"read":0,"write":0}}}}}`)
	require.True(t, ok)
	require.NotNil(t, evt2.Message)
	require.NotNil(t, evt2.Message.Cost)
	assert.InDelta(t, 0.012, evt2.Message.Cost.CostUsd, 1e-9)
}

// TestTranslateABI_PartVariants: opencode part shapes → contract part
// types; unknown part shape → Custom valve.
func TestTranslateABI_PartVariants(t *testing.T) {
	cases := []struct {
		name     string
		part     string
		wantType abiv1.PartType
		check    func(t *testing.T, p *abiv1.Part)
	}{
		{"text", `{"id":"p1","type":"text","text":"hello","messageID":"m1","sessionID":"s1"}`, abiv1.PartType_PART_TYPE_TEXT,
			func(t *testing.T, p *abiv1.Part) { assert.Equal(t, "hello", p.GetText()) }},
		{"reasoning", `{"id":"p2","type":"reasoning","text":"thinking...","messageID":"m1","sessionID":"s1"}`, abiv1.PartType_PART_TYPE_REASONING,
			func(t *testing.T, p *abiv1.Part) { assert.Equal(t, "thinking...", p.GetReasoning()) }},
		{"tool", `{"id":"p3","type":"tool","callID":"call1","tool":"bash","state":{"status":"running"},"input":{"command":"ls"},"output":"ok","messageID":"m1","sessionID":"s1"}`, abiv1.PartType_PART_TYPE_TOOL,
			func(t *testing.T, p *abiv1.Part) {
				tool := p.GetTool()
				require.NotNil(t, tool)
				assert.Equal(t, "call1", tool.CallId)
				assert.Equal(t, "bash", tool.Name)
				assert.Equal(t, abiv1.ToolStatus_TOOL_STATUS_RUNNING, tool.State.Status)
				assert.NotNil(t, tool.Input)
				assert.JSONEq(t, `"ok"`, string(tool.Output), "output preserved as raw JSON")
			}},
		{"tool flat-shape time anchors the elapsed badge (#892)", `{"id":"p5","type":"tool","callID":"call2","tool":"bash","state":{"status":"running","time":{"start":1756684800123,"end":0}},"messageID":"m1","sessionID":"s1"}`, abiv1.PartType_PART_TYPE_TOOL,
			func(t *testing.T, p *abiv1.Part) {
				tool := p.GetTool()
				require.NotNil(t, tool)
				require.NotNil(t, tool.State)
				require.NotNil(t, tool.State.StartedAt, "state.time.start (epoch millis) must populate started_at — the live elapsed badge anchors on it")
				assert.Equal(t, int64(1756684800), tool.State.StartedAt.AsTime().Unix())
				assert.Equal(t, 123000000, tool.State.StartedAt.AsTime().Nanosecond())
			}},
		{"tool legacy nested shape still translates", `{"id":"p6","type":"tool","tool":{"name":"edit","callID":"call3","state":{"status":"completed","startedAt":"2026-08-31T12:00:00Z"}},"messageID":"m1","sessionID":"s1"}`, abiv1.PartType_PART_TYPE_TOOL,
			func(t *testing.T, p *abiv1.Part) {
				tool := p.GetTool()
				require.NotNil(t, tool)
				assert.Equal(t, "edit", tool.Name)
				assert.Equal(t, "call3", tool.CallId)
				require.NotNil(t, tool.State)
				assert.Equal(t, abiv1.ToolStatus_TOOL_STATUS_COMPLETED, tool.State.Status)
				assert.Equal(t, int64(1788177600), tool.State.StartedAt.AsTime().Unix())
			}},
		{"tool unknown status stays UNSPECIFIED, never coerced to pending", `{"id":"p7","type":"tool","callID":"call4","tool":"bash","state":{"status":"half-done"},"messageID":"m1","sessionID":"s1"}`, abiv1.PartType_PART_TYPE_TOOL,
			func(t *testing.T, p *abiv1.Part) {
				tool := p.GetTool()
				require.NotNil(t, tool)
				require.NotNil(t, tool.State)
				assert.Equal(t, abiv1.ToolStatus_TOOL_STATUS_UNSPECIFIED, tool.State.Status,
					"unrecognized native statuses keep the historical UNSPECIFIED default — the vocabulary's strict form must not coerce them to pending")
			}},
		{"unknown_part_custom_valve", `{"id":"p4","type":"sonic-boom","weird":true,"messageID":"m1","sessionID":"s1"}`, abiv1.PartType_PART_TYPE_CUSTOM,
			func(t *testing.T, p *abiv1.Part) {
				c := p.GetCustom()
				require.NotNil(t, c)
				assert.Equal(t, "opencode.part.sonic-boom", c.Kind)
				assert.Contains(t, string(c.Data), "sonic-boom")
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := `{"id":"e1","type":"message.part.updated","properties":{"sessionID":"s1","part":` + tc.part + `}}`
			evt, ok := parse(t, raw)
			require.True(t, ok)
			assert.Equal(t, abiv1.EventType_EVENT_TYPE_PART_END, evt.Type)
			require.NotNil(t, evt.Part)
			assert.Equal(t, tc.wantType, evt.Part.Type)
			if tc.check != nil {
				tc.check(t, evt.Part)
			}
		})
	}
}

// TestTranslateABI_QuestionPermissionLifecycle: question/permission events
// carry the full unified InputRequest shape in / resolved out.
func TestTranslateABI_QuestionPermissionLifecycle(t *testing.T) {
	asked, ok := parse(t, `{"id":"e1","type":"question.asked","properties":{"id":"q1","sessionID":"s1","questions":[{"question":"Proceed?","options":[{"label":"Yes","description":"proceed"},{"label":"No"}],"multiple":false}]}}`)
	require.True(t, ok)
	assert.Equal(t, abiv1.EventType_EVENT_TYPE_INPUT_REQUEST, asked.Type)
	require.NotNil(t, asked.Input)
	assert.Equal(t, abiv1.InputKind_INPUT_KIND_QUESTION, asked.Input.Kind)
	assert.Equal(t, "Proceed?", asked.Input.Question)
	require.Len(t, asked.Input.Options, 2)
	assert.Equal(t, "Yes", asked.Input.Options[0].Label)

	resolved, ok := parse(t, `{"id":"e2","type":"question.replied","properties":{"id":"q1","sessionID":"s1"}}`)
	require.True(t, ok)
	assert.Equal(t, abiv1.EventType_EVENT_TYPE_INPUT_RESOLVED, resolved.Type)
	assert.Equal(t, "q1", resolved.Input.Id)

	perm, ok := parse(t, `{"id":"e3","type":"permission.asked","properties":{"id":"pm1","sessionID":"s1","permission":"bash","patterns":["rm -rf /"],"always":["bash"]}}`)
	require.True(t, ok)
	assert.Equal(t, abiv1.EventType_EVENT_TYPE_INPUT_REQUEST, perm.Type)
	require.NotNil(t, perm.Input)
	assert.Equal(t, abiv1.InputKind_INPUT_KIND_PERMISSION, perm.Input.Kind)
	assert.Equal(t, "bash", perm.Input.Permission)
}

// TestTranslateABI_KnownButNonSession: server/plugin/catalog/file events
// are deliberately ignored (ok=false, counted separately — not the
// unknown-valve path).
func TestTranslateABI_KnownButNonSession(t *testing.T) {
	for _, raw := range []string{
		`{"id":"e1","type":"server.heartbeat","properties":{}}`,
		`{"id":"e2","type":"plugin.added","properties":{"plugin":"x"}}`,
		`{"id":"e3","type":"file.edited","properties":{"file":"/x"}}`,
		`{"id":"e4","type":"catalog.updated","properties":{}}`,
	} {
		_, ok := parse(t, raw)
		assert.False(t, ok, "non-session event should report ok=false: %s", raw)
	}
}

// TestTranslateABI_SessionSetLifecycle: created/updated carry the Session
// payload so the projection can enumerate the session set.
func TestTranslateABI_SessionSetLifecycle(t *testing.T) {
	created, ok := parse(t, `{"id":"e1","type":"session.created","properties":{"sessionID":"ses1","info":{"id":"ses1","title":"T","version":"1.18.15","directory":"/tmp/x","cost":{"total":0},"tokens":{"input":1,"output":2,"reasoning":0,"cache":{"read":0,"write":0}},"time":{"created":1787874778616,"updated":1787874778616}}}}`)
	require.True(t, ok)
	assert.Equal(t, abiv1.EventType_EVENT_TYPE_SESSION_UPDATED, created.Type)
	require.NotNil(t, created.Session)
	assert.Equal(t, "ses1", created.Session.Id)
	assert.Equal(t, "T", created.Session.Title)

	delta, ok := parse(t, `{"id":"e2","type":"message.part.delta","properties":{"sessionID":"s","messageID":"m","partID":"p","delta":"chunk"}}`)
	require.True(t, ok)
	assert.Equal(t, abiv1.EventType_EVENT_TYPE_PART_DELTA, delta.Type)
	assert.Equal(t, "chunk", delta.Delta)
	assert.Equal(t, "p", delta.PartId)
}

// TestTranslateABI_V2ToolLifecycle pins the 2.x tool-call translation
// against the split-identity wire (the #2238 tool-memo-clobber-v2
// regression): session.tool.input.started carries the name alone,
// session.tool.called the input alone (NO name), and the terminal
// session.tool.success/failed frames neither. The callID memo must MERGE
// the frames — the terminal PART_END carries the START's name and the
// called frame's input, the called PART_START keeps the START's name,
// and no tool part may die nameless mid-lifecycle.
func TestTranslateABI_V2ToolLifecycle(t *testing.T) {
	tr := tx()
	const (
		ses = "ses_tooltest_0001"
		msg = "msg_tooltest_0001"
		cal = "call_tooltest_0001"
	)
	frames := []string{
		`{"id":"e1","type":"session.tool.input.started","data":{"sessionID":"` + ses + `","assistantMessageID":"` + msg + `","id":"` + cal + `","name":"bash"}}`,
		`{"id":"e2","type":"session.tool.input.delta","data":{"sessionID":"` + ses + `","assistantMessageID":"` + msg + `","id":"` + cal + `","delta":"{\"comm"}}`,
		`{"id":"e3","type":"session.tool.input.ended","data":{"sessionID":"` + ses + `","assistantMessageID":"` + msg + `","id":"` + cal + `","text":"{\"command\":\"echo port-245-spike\"}"}}`,
		`{"id":"e4","type":"session.tool.called","data":{"sessionID":"` + ses + `","assistantMessageID":"` + msg + `","id":"` + cal + `","input":{"command":"echo port-245-spike"},"executed":false}}`,
		`{"id":"e5","type":"session.tool.progress","data":{"sessionID":"` + ses + `","assistantMessageID":"` + msg + `","id":"` + cal + `","metadata":{"shellID":"sh_0001"}}}`,
		`{"id":"e6","type":"session.tool.success","data":{"sessionID":"` + ses + `","assistantMessageID":"` + msg + `","id":"` + cal + `","content":[{"type":"text","text":"port-245-spike\n"}],"metadata":{"status":"completed","truncated":false,"exit":0},"executed":false}}`,
	}

	var starts int
	for i, raw := range frames {
		evt, ok, err := tr.Parse([]byte(raw))
		require.NoError(t, err, "frame %d (%s)", i, frames[i])

		switch i {
		case 0: // input.started — the name rides this frame alone
			require.True(t, ok, "input.started must project")
			require.Equal(t, abiv1.EventType_EVENT_TYPE_PART_START, evt.Type)
			tool := evt.Part.GetTool()
			require.NotNil(t, tool)
			assert.Equal(t, "bash", tool.GetName(), "START carries the started frame's name")
			assert.Equal(t, cal, tool.GetCallId())
			assert.Equal(t, abiv1.ToolStatus_TOOL_STATUS_RUNNING, tool.GetState().GetStatus())
		case 1, 2, 4: // input.delta / input.ended / progress — deliberately dropped
			assert.False(t, ok, "frame %d (%s) must be dropped", i, frames[i])
		case 3: // called — input arrives WITHOUT the name
			require.True(t, ok, "called must project")
			require.Equal(t, abiv1.EventType_EVENT_TYPE_PART_START, evt.Type)
			tool := evt.Part.GetTool()
			require.NotNil(t, tool)
			assert.Equal(t, "bash", tool.GetName(), "REGRESSION: the nameless called frame must NOT clobber the START's name")
			assert.JSONEq(t, `{"command":"echo port-245-spike"}`, string(tool.GetInput()), "called PART_START carries the called frame's input")
			starts++
		case 5: // success — terminal, carries NEITHER name nor input
			require.True(t, ok, "REGRESSION: the terminal frame must NOT drop on the memo recall")
			require.Equal(t, abiv1.EventType_EVENT_TYPE_PART_END, evt.Type)
			assert.Equal(t, cal, evt.PartId)
			tool := evt.Part.GetTool()
			require.NotNil(t, tool)
			assert.Equal(t, "bash", tool.GetName(), "REGRESSION: PART_END carries the START's name")
			assert.JSONEq(t, `{"command":"echo port-245-spike"}`, string(tool.GetInput()), "REGRESSION: PART_END carries the called frame's input")
			assert.Equal(t, abiv1.ToolStatus_TOOL_STATUS_COMPLETED, tool.GetState().GetStatus())
			assert.Contains(t, string(tool.GetOutput()), "port-245-spike", "PART_END carries the decoded result")
		}
	}

	// The memo is consumed by the terminal frame: a second success for
	// the same callID is a memo miss and must drop (no zombie recall).
	_, ok, err := tr.Parse([]byte(frames[5]))
	require.NoError(t, err)
	assert.False(t, ok, "consumed memo: replayed terminal must drop")

	// A failing tool on a second session: input.started → failed, with
	// the error text in the output.
	const (
		ses2 = "ses_tooltest_0002"
		msg2 = "msg_tooltest_0002"
		cal2 = "call_tooltest_0002"
	)
	for _, raw := range []string{
		`{"id":"f1","type":"session.tool.input.started","data":{"sessionID":"` + ses2 + `","assistantMessageID":"` + msg2 + `","id":"` + cal2 + `","name":"read"}}`,
		`{"id":"f2","type":"session.tool.called","data":{"sessionID":"` + ses2 + `","assistantMessageID":"` + msg2 + `","id":"` + cal2 + `","input":{"filePath":"/nope"},"executed":false}}`,
		`{"id":"f3","type":"session.tool.failed","data":{"sessionID":"` + ses2 + `","assistantMessageID":"` + msg2 + `","id":"` + cal2 + `","error":{"type":"not_found","message":"file not found"}}}`,
	} {
		evt, ok, err := tr.Parse([]byte(raw))
		require.NoError(t, err)
		require.True(t, ok)
		if evt.Type == abiv1.EventType_EVENT_TYPE_PART_END {
			tool := evt.Part.GetTool()
			require.NotNil(t, tool)
			assert.Equal(t, "read", tool.GetName(), "failed PART_END carries the START's name")
			assert.JSONEq(t, `{"filePath":"/nope"}`, string(tool.GetInput()))
			assert.Equal(t, abiv1.ToolStatus_TOOL_STATUS_ERROR, tool.GetState().GetStatus())
			assert.Contains(t, string(tool.GetOutput()), "file not found", "failure output carries the error text")
		}
	}

	// Step boundary purge: a terminal arriving AFTER session.step.ended
	// is a memo miss and drops — the running bubble survives to the next
	// history reconcile (the documented r1 contract).
	const (
		ses3 = "ses_tooltest_0003"
		msg3 = "msg_tooltest_0003"
		cal3 = "call_tooltest_0003"
	)
	projected := 0
	for _, raw := range []string{
		`{"id":"g1","type":"session.tool.input.started","data":{"sessionID":"` + ses3 + `","assistantMessageID":"` + msg3 + `","id":"` + cal3 + `","name":"grep"}}`,
		`{"id":"g2","type":"session.step.ended","data":{"sessionID":"` + ses3 + `","assistantMessageID":"` + msg3 + `","usage":{"input":1,"output":1},"cost":{}}}`,
		`{"id":"g3","type":"session.tool.success","data":{"sessionID":"` + ses3 + `","assistantMessageID":"` + msg3 + `","id":"` + cal3 + `","content":[{"type":"text","text":"late"}]}}`,
	} {
		_, ok, err := tr.Parse([]byte(raw))
		require.NoError(t, err)
		if ok {
			projected++
		}
	}
	// g2 (step.ended) projects its usage event — the step boundary is a
	// lifecycle projection, not a part; g3 (the post-purge terminal)
	// must NOT project — the memo was purged at the step boundary
	assert.Equal(t, 2, projected, "the input.started PART_START and the step.ended usage event project from this trio; the purged late terminal (g3) must not")
	// explicit: the late terminal (g3) dropped
	evt, ok, err := tr.Parse([]byte(`{"id":"g4","type":"session.tool.failed","data":{"sessionID":"` + ses3 + `","assistantMessageID":"` + msg3 + `","id":"` + cal3 + `","error":{"message":"late"}}}`))
	require.NoError(t, err)
	assert.False(t, ok, "post-purge terminal must drop")
	assert.Nil(t, evt)
	_ = starts
}
