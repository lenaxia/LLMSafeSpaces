// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_quiet_wake_compose_test.go — the quiet-threshold wake's
// sentinel composition pins (the 2026-12-16 starvation leg): the
// continue/resume prose keyed on the payload's Reason, the lease-nudge
// prose unchanged, and the grammar's forward compatibility (the same
// lease-nudge mode carries both arms — the harness-side sentinel
// parses both; unknown Reason values degrade to the surgical prose).

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
	"github.com/lenaxia/llmsafespaces/pkg/eventbus"
	"github.com/lenaxia/llmsafespaces/pkg/session/agentmessage"
)

// TestQuietWakeReasonCrossesTheBusPayload: the bus-first nudger leg
// carries p.Reason through eventbus.LeaseNudgePayload's "reason" key —
// the pod-side consumer (cmd/workspace-agentd's composeLeaseNudge)
// keys the SAME arm keying off that key, so the literal must match
// across the api/agentd split (the reviewer's correctness finding: a
// reason-less bus payload rendered the heartbeat prose for a quiet
// wake, teaching a turn-idle holder to heartbeat-orbit).
func TestQuietWakeReasonCrossesTheBusPayload(t *testing.T) {
	require.Equal(t, string(board.NudgeReasonQuietWake), eventbus.QuietWakeReason)
	payload := eventbus.LeaseNudgePayload("task-uuid", "tsk-idle-worker", "nudge-qw-1", "ses_w", string(board.NudgeReasonQuietWake))
	require.Equal(t, string(board.NudgeReasonQuietWake), payload["reason"],
		"the arm attribution survives the api→agentd hop")
}

func TestQuietWakeText_ContinueProseAndSentinel(t *testing.T) {
	p := board.NudgePayload{NudgeID: "nudge-qw-1", TaskID: "task-uuid", TaskShortID: "tsk-idle-worker", Reason: board.NudgeReasonQuietWake}
	text := leaseNudgeText(p.TaskShortID, p)

	lines := strings.SplitN(text, "\n", 2)
	require.Len(t, lines, 2, "sentinel line + prose")
	require.True(t, strings.HasPrefix(lines[0], "<!-- lsp:agent-message-v2 {"), "v2 prefix")
	env, found, _ := agentmessage.ParseEnvelope(text)
	require.True(t, found)
	assert.Equal(t, agentmessage.OriginBoardNudge, env.Origin)
	assert.Equal(t, "lease-nudge", env.Mode, "the quiet wake rides the SAME lease-nudge mode (additive Reason, the grammar's forward compatibility)")
	payload := strings.TrimSuffix(strings.TrimPrefix(lines[0], "<!-- lsp:agent-message-v2 "), " -->")
	var sent leaseNudgeSentinel
	require.NoError(t, json.Unmarshal([]byte(payload), &sent))
	assert.Equal(t, "tsk-idle-worker", sent.TaskID)
	assert.Equal(t, "nudge-qw-1", sent.NudgeID)

	assert.Contains(t, text, "BOARD QUIET WAKE", "the continue wake names itself")
	assert.Contains(t, text, "CONTINUE", "the wake IS the continue instruction")
	assert.Contains(t, text, "your own transcript carries your context", "the resume contract: the session's context carries")
	assert.Contains(t, text, "never restart", "the no-restart discipline holds on the quiet arm too")
	assert.Contains(t, text, "board_move_stage", "the advance leg is present")
	assert.Contains(t, text, "board_wait", "the wait leg parks the row instead of a wake loop")
	assert.NotContains(t, text, "board_heartbeat", "the quiet wake asks for WORK, not a heartbeat — the between-turns wake is not the wedge choreography")
}

func TestLeaseNudgeText_DefaultReasonProseUnchanged(t *testing.T) {
	p := board.NudgePayload{NudgeID: "nudge-1234", TaskID: "task-uuid", TaskShortID: "tsk-quiet-worker"}
	text := leaseNudgeText(p.TaskShortID, p)
	assert.Contains(t, text, "BOARD LEASE NUDGE", "the heartbeat-lapse arm's prose is unchanged")
	assert.Contains(t, text, "board_heartbeat", "the respond-first choreography is unchanged")
	assert.NotContains(t, text, "BOARD QUIET WAKE", "the default arm never renders the quiet prose")

	// An unknown future Reason degrades to the surgical prose (the
	// vocabulary is a convention — unknown arms are not the quiet arm).
	p2 := board.NudgePayload{NudgeID: "n-2", TaskID: "t-2", TaskShortID: "tsk-x", Reason: "some_future_arm"}
	assert.Contains(t, leaseNudgeText(p2.TaskShortID, p2), "BOARD LEASE NUDGE")
}
