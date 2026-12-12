// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

// tool_input_preservation_2287_test.go — the live tool pane's COMMAND
// must survive the execution lifecycle. pi's tool_execution_end event
// does NOT repeat the call's arguments (the event contract carries
// callId/toolName/result/isError/durationMs — extensions.md's
// tool_execution_* table), but the part snapshots the execution
// lifecycle mints are FULL replacements in the live render: without
// the input memo, the execution-end snapshot wipes the command the
// toolcall stream had established — the frontend renders the bash
// pane with output and no command (the reported symptom).
//
// Born-red: remove the toolInputs memo/fallback and both pins go red
// with input == nil on the execution-end snapshot.

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// lastToolPartEnd returns the final tool part_end snapshot's input.
func lastToolPartEnd(t *testing.T, evts []session.Event) (toolInput json.RawMessage, partID string) {
	t.Helper()
	var last *session.Event
	for i := range evts {
		e := &evts[i]
		if e.Type != session.EventPartEnd || e.Part == nil || e.Part.Tool == nil {
			continue
		}
		last = e
	}
	require.NotNil(t, last, "a tool part_end must have fired")
	return last.Part.Tool.Input, last.PartID
}

// TestToolExecutionEndPreservesInput: the canonical flow — the
// toolcall block streams its arguments, the execution lifecycle runs
// (start carries args, end does NOT) — the FINAL snapshot (the one
// the live pane shows after completion) must still carry the input.
func TestToolExecutionEndPreservesInput(t *testing.T) {
	tr := newStreamTranslator()
	now := time.Now()
	const args = `{"command":"echo the-command-text"}`

	// message_start (assistant) → toolcall_end (args) →
	// tool_execution_start (args) → tool_execution_end (NO args).
	evts := clientEvents(piEvent{Type: evMessageStart, Message: json.RawMessage(`{"role":"assistant"}`)}, "ses_2287", now, tr)
	require.NotEmpty(t, evts, "message_start fires")

	evts = clientEvents(piEvent{Type: evMessageUpdate, AssistantMessageEvent: &piAME{
		Type: ameToolcallEnd, ContentIndex: 0,
		ToolCall: &piToolCall{ID: "call_2287a", Name: "bash", Arguments: json.RawMessage(args)},
	}}, "ses_2287", now, tr)
	require.NotEmpty(t, evts, "toolcall_end fires")

	evts = clientEvents(piEvent{Type: evToolExecutionStart, ToolCallID: "call_2287a", ToolName: "bash", Args: json.RawMessage(args)}, "ses_2287", now, tr)
	require.NotEmpty(t, evts, "execution_start fires")

	// The event contract: end carries NO args — only the result.
	end := clientEvents(piEvent{Type: evToolExecutionEnd, ToolCallID: "call_2287a", ToolName: "bash",
		Result: json.RawMessage(`"the-output-text"`)}, "ses_2287", now, tr)
	require.NotEmpty(t, end, "execution_end fires")

	input, _ := lastToolPartEnd(t, end)
	assert.Equal(t, json.RawMessage(args), input,
		"#2287: the execution-end snapshot (a FULL part replacement in the live render) must preserve the toolcall's arguments — pi's tool_execution_end does not repeat them")
}

// TestToolcallEndThenArglessStart: the same wipe through the
// mid-subscription mint path — a subscription that starts mid-turn
// sees tool_execution_start WITH args, then end WITHOUT: the
// start-established input must survive the end.
func TestToolcallEndThenArglessStart(t *testing.T) {
	tr := newStreamTranslator()
	now := time.Now()
	const args = `{"command":"ls -la"}`

	evts := clientEvents(piEvent{Type: evToolExecutionStart, ToolCallID: "call_2287b", ToolName: "bash", Args: json.RawMessage(args)}, "ses_2287", now, tr)
	require.NotEmpty(t, evts, "mid-subscription start fires (the mint path)")

	end := clientEvents(piEvent{Type: evToolExecutionEnd, ToolCallID: "call_2287b", ToolName: "bash",
		Result: json.RawMessage(`"listing…"`)}, "ses_2287", now, tr)
	require.NotEmpty(t, end, "execution_end fires")

	input, _ := lastToolPartEnd(t, end)
	assert.Equal(t, json.RawMessage(args), input,
		"the start-established input survives the argless end snapshot")
}
