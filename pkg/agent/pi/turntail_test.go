// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

// turntail_test.go — #2222 gap 4 pins for the durable-tail turn
// classifier: the interrupted-turn shapes a mid-turn pod restart
// leaves in the session file (the detection input), the
// abort/error markers that must NEVER classify as interrupted (the
// #1732 amendment's hard rule, carried by pi's durable stopReason),
// and the real recorded fixtures (the pinned-binary session shapes).

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// scanTail runs the real file scan + classification over one JSONL
// body (the bridge's GET /sessions/{id}/file stream shape).
func scanTail(t *testing.T, body string) *TurnTail {
	t.Helper()
	sum, err := scanSessionFile(strings.NewReader(body))
	require.NoError(t, err)
	return classifyTurnTail("tailtest", sum)
}

// entry helpers: real session-format.md shapes (id/parentId chains so
// activeBranch resolves; timestamps so the staleness clock reads).
func tailUser(id, parent string, at time.Time) string {
	return `{"type":"message","id":"` + id + `","parentId":` + parentJSON(parent) + `,"timestamp":"` + at.Format(time.RFC3339Nano) + `","message":{"role":"user","content":[{"type":"text","text":"please continue"}]}}` + "\n"
}

func tailAssistant(id, parent, stop string, blocks string, at time.Time) string {
	return `{"type":"message","id":"` + id + `","parentId":` + parentJSON(parent) + `,"timestamp":"` + at.Format(time.RFC3339Nano) + `","message":{"role":"assistant","content":[` + blocks + `]` + stopJSON(stop) + `}}` + "\n"
}

func tailToolResult(id, parent string, at time.Time) string {
	return `{"type":"message","id":"` + id + `","parentId":` + parentJSON(parent) + `,"timestamp":"` + at.Format(time.RFC3339Nano) + `,"message":{"role":"toolResult","toolCallId":"call_1","toolName":"read","content":[{"type":"text","text":"file body"}]}}` + "\n"
}

func tailBash(id, parent string, at time.Time) string {
	return `{"type":"message","id":"` + id + `","parentId":` + parentJSON(parent) + `,"timestamp":"` + at.Format(time.RFC3339Nano) + `,"message":{"role":"bashExecution","command":"go build ./...","output":"ok","exitCode":0}}` + "\n"
}

func parentJSON(parent string) string {
	if parent == "" {
		return "null"
	}
	return `"` + parent + `"`
}

func stopJSON(stop string) string {
	if stop == "" {
		return ""
	}
	return `,"stopReason":"` + stop + `"`
}

const textBlock = `{"type":"text","text":"all done"}`
const toolCallBlock = `{"type":"toolCall","id":"call_1","name":"read","arguments":{"path":"main.go"}}`

// TestClassifyTurnTail_InterruptedShapes pins every durable tail a
// mid-turn kill leaves: the user prompt persisted with no assistant
// response (cut before the first message completed), the toolResult
// tail (results fed back, the next assistant message owed), the
// bash-execution sideband tail, and the assistant-with-toolCall tail
// (the loop continued past it — the run only settles on a tool-less
// terminal message). These are the born-red shapes: pre-#2222 nothing
// re-drove them.
func TestClassifyTurnTail_InterruptedShapes(t *testing.T) {
	at := time.Date(2026, 12, 7, 19, 0, 0, 0, time.UTC)

	t.Run("user tail — the generation was cut", func(t *testing.T) {
		tail := scanTail(t, tailUser("u1", "", at))
		assert.True(t, tail.Interrupted, "a persisted prompt with no assistant response is an interrupted turn")
		assert.Equal(t, TurnTailUser, tail.Kind)
		assert.Equal(t, at, tail.LastAt)
	})

	t.Run("toolResult tail — the loop owes the next assistant message", func(t *testing.T) {
		body := tailUser("u1", "", at) + tailAssistant("a1", "u1", "toolUse", toolCallBlock, at) + tailToolResult("r1", "a1", at)
		tail := scanTail(t, body)
		assert.True(t, tail.Interrupted)
		assert.Equal(t, TurnTailToolLoop, tail.Kind)
	})

	t.Run("assistant with toolCall, result never persisted", func(t *testing.T) {
		body := tailUser("u1", "", at) + tailAssistant("a1", "u1", "toolUse", toolCallBlock, at)
		tail := scanTail(t, body)
		assert.True(t, tail.Interrupted, "a tool-using assistant message is never terminal — the run was cut mid-tool-run")
		assert.Equal(t, TurnTailToolLoop, tail.Kind)
	})

	t.Run("bashExecution sideband tail", func(t *testing.T) {
		body := tailUser("u1", "", at) + tailAssistant("a1", "u1", "toolUse", toolCallBlock, at) + tailBash("b1", "a1", at)
		tail := scanTail(t, body)
		assert.True(t, tail.Interrupted)
		assert.Equal(t, TurnTailToolLoop, tail.Kind)
	})

	t.Run("user tail after maintenance entries", func(t *testing.T) {
		body := tailUser("u1", "", at) +
			tailAssistant("a1", "u1", "", textBlock, at) +
			`{"type":"session_info","id":"si1","parentId":"a1","name":"renamed"}` + "\n" +
			tailUser("u2", "si1", at)
		tail := scanTail(t, body)
		assert.True(t, tail.Interrupted, "renames after the new prompt do not mask the interrupted tail")
		assert.Equal(t, TurnTailUser, tail.Kind)
	})
}

// TestClassifyTurnTail_NonInterruptedShapes pins the other half: the
// tails a supervisor must leave alone — the clean terminal assistant
// message (the settled run's durable shape), the USER-ABORT marker
// (stopReason "aborted" — the #1732 amendment's hard rule: user aborts
// never auto-resume), the provider-error marker, and the empty file.
func TestClassifyTurnTail_NonInterruptedShapes(t *testing.T) {
	at := time.Date(2026, 12, 7, 19, 0, 0, 0, time.UTC)

	t.Run("clean terminal assistant message", func(t *testing.T) {
		body := tailUser("u1", "", at) + tailAssistant("a1", "u1", "end_turn", textBlock, at)
		tail := scanTail(t, body)
		assert.False(t, tail.Interrupted)
		assert.Equal(t, TurnTailClean, tail.Kind)
	})

	t.Run("clean tail under trailing maintenance entries", func(t *testing.T) {
		body := tailUser("u1", "", at) +
			tailAssistant("a1", "u1", "", textBlock, at) +
			`{"type":"session_info","id":"si1","parentId":"a1","name":"settled then renamed"}` + "\n" +
			`{"type":"model_change","id":"m1","parentId":"si1","provider":"p","modelId":"m"}` + "\n"
		tail := scanTail(t, body)
		assert.False(t, tail.Interrupted, "renames and model switches after the terminal message keep the clean verdict")
		assert.Equal(t, TurnTailClean, tail.Kind)
	})

	t.Run("user-abort marker never resumes", func(t *testing.T) {
		body := tailUser("u1", "", at) + tailAssistant("a1", "u1", "aborted", textBlock, at)
		tail := scanTail(t, body)
		assert.False(t, tail.Interrupted, "stopReason=aborted is the durable user-abort marker — never an auto-resume")
		assert.Equal(t, TurnTailAborted, tail.Kind)
	})

	t.Run("aborted assistant with a tool call still never resumes", func(t *testing.T) {
		body := tailUser("u1", "", at) + tailAssistant("a1", "u1", "aborted", toolCallBlock, at)
		tail := scanTail(t, body)
		assert.False(t, tail.Interrupted, "the abort marker outranks the tool-loop shape")
		assert.Equal(t, TurnTailAborted, tail.Kind)
	})

	t.Run("provider-error marker never resumes", func(t *testing.T) {
		body := tailUser("u1", "", at) + tailAssistant("a1", "u1", "error", textBlock, at)
		tail := scanTail(t, body)
		assert.False(t, tail.Interrupted)
		assert.Equal(t, TurnTailErrored, tail.Kind)
	})

	t.Run("empty file", func(t *testing.T) {
		tail := scanTail(t, `{"type":"session","id":"s1","timestamp":"2026-12-07T19:00:00Z"}`+"\n")
		assert.False(t, tail.Interrupted)
		assert.Equal(t, TurnTailEmpty, tail.Kind)
		assert.True(t, tail.LastAt.IsZero())
	})
}

// TestClassifyTurnTail_RecordedFixtures pins the classifier against
// the REAL pinned-binary session files (the drift-gate regime's
// shapes — session-format.md v3 as the pinned pi writes it):
// fixture_session.jsonl ends on the terminal assistant message
// (stopReason "stop", no tool blocks — the settled run's shape), and
// rich_session.jsonl ends on a toolResult (the loop owed the next
// assistant message — the recorded file honestly reads interrupted).
func TestClassifyTurnTail_RecordedFixtures(t *testing.T) {
	for _, tc := range []struct {
		name        string
		file        string
		want        TurnTailKind
		interrupted bool
	}{
		{"fixture session", "testdata/fixture_session.jsonl", TurnTailClean, false},
		{"rich session", "testdata/rich_session.jsonl", TurnTailToolLoop, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := os.ReadFile(tc.file)
			require.NoError(t, err)
			sum, err := scanSessionFile(strings.NewReader(string(raw)))
			require.NoError(t, err)
			tail := classifyTurnTail("fixture", sum)
			assert.Equal(t, tc.want, tail.Kind)
			assert.Equal(t, tc.interrupted, tail.Interrupted)
			if tc.interrupted {
				assert.False(t, tail.LastAt.IsZero(), "the recorded tail carries a timestamp")
			}
		})
	}
}

// TestReadTurnTailOverTransport pins the adapter surface the
// supervisor consumes: ReadTurnTail reads through the Transport's
// file open (no child attach — the fixture transport serves the
// recorded file with no RPC), surfaces the typed gone sentinel for an
// absent file, and classifies the body it read.
func TestReadTurnTailOverTransport(t *testing.T) {
	ft := newFixtureTransport(t)
	a := NewAdapter(ft, nil)
	ctx := context.Background()

	// Plant one persisted session file in the fixture transport's dir
	// (the <timestamp>_<id>.jsonl name shape the dir scan resolves).
	sid := "tailread"
	body := tailUser("u1", "", time.Date(2026, 12, 7, 19, 0, 0, 0, time.UTC))
	require.NoError(t, os.WriteFile(filepath.Join(ft.dir, "20261207T190000_"+sid+".jsonl"), []byte(body), 0o644))

	tail, err := a.ReadTurnTail(ctx, "", "", sid)
	require.NoError(t, err)
	assert.True(t, tail.Interrupted)
	assert.Equal(t, TurnTailUser, tail.Kind)
	assert.Equal(t, sid, tail.SessionID)

	// Absent file: the typed gone sentinel (the caller skips).
	_, err = a.ReadTurnTail(ctx, "", "", "nosuchsession")
	assert.Error(t, err)
	assert.ErrorIs(t, err, agent.ErrSessionNotFound)
}
