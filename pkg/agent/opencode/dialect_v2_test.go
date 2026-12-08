// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// DialectV2 tests, pinned to the verbatim spike captures
// (sse_events_2_4_5_asks_live.jsonl).

func TestDialectV2_RoutePaths(t *testing.T) {
	d := &DialectV2{}
	require.Equal(t, "/api/session", d.SessionCreatePath())
	require.Equal(t, "/api/session", d.SessionListPath())
	require.Equal(t, "/api/session/ses_x/message", d.SessionMessagePath("ses_x"))
	require.Equal(t, "/api/session/ses_x/prompt", d.SessionPromptPath("ses_x"))
	require.Equal(t, "/api/session/ses_x/interrupt", d.SessionInterruptPath("ses_x"))
	require.Equal(t, "/api/session/ses_x/compact", d.SessionCompactPath("ses_x"))
	require.Equal(t, "/api/session/ses_x/model", d.SessionModelPath("ses_x"))
	require.Equal(t, "/api/session/ses_x", d.SessionGetPath("ses_x"))
	require.Equal(t, "/api/session/active", d.SessionActivePath())
	require.Equal(t, "/api/event", d.EventStreamPath())
	require.Equal(t, "/api/info", d.InfoPath())
	require.Equal(t, "/api/form", d.FormListPath())
	require.Equal(t, "/api/session/ses_x/form", d.SessionFormListPath("ses_x"))
	require.Equal(t, "/api/session/ses_x/form/frm_y/reply", d.FormReplyPath("ses_x", "frm_y"))
	require.Equal(t, "/api/session/ses_x/form/frm_y", d.FormCancelPath("ses_x", "frm_y"))
	require.Equal(t, "/api/permission/request", d.PermissionListPath())
	require.Equal(t, "/api/session/ses_x/permission", d.SessionPermissionListPath("ses_x"))
	require.Equal(t, "/api/session/ses_x/permission/per_y/reply", d.PermissionReplyPath("ses_x", "per_y"))
}

func TestDialectV2_KindByPrefix(t *testing.T) {
	d := &DialectV2{}
	require.Equal(t, "question", d.KindByPrefix("frm_123"))
	require.Equal(t, "permission", d.KindByPrefix("per_123"))
	require.Equal(t, "", d.KindByPrefix("que_123"), "the V1 que_ prefix is gone on 2.x — que_ ids must NOT classify as questions")
	require.Equal(t, "", d.KindByPrefix("anything"))
}

// Verbatim form.created data payload from the spike capture (the
// question-tool round: read .env → permission, ASKFORM → form).
const formCreatedData = `{"form":{"id":"frm_2532ffce3001E1LOlLXjhEC2aB","sessionID":"ses_dacd004edffelRbq9zSygb7ka0","title":"Questions","metadata":{"kind":"question","tool":{"messageID":"msg_2532ffc27001m381rwKkRqsIXd","id":"call_mock_1"}},"fields":[{"key":"q0","title":"Flavor","description":"Pick a flavor for the port","type":"string","options":[{"value":"Dual-stack first (Recommended)","label":"Dual-stack first (Recommended)","description":"Keep 1.18.35 alive behind a version check"},{"value":"Hard cut","label":"Hard cut","description":"Port everything, flip at the soak"}],"custom":true}]}}`

func TestDialectV2_ParseQuestionRequest(t *testing.T) {
	d := &DialectV2{}
	req, err := d.ParseQuestionRequest("form.created", json.RawMessage(formCreatedData))
	require.NoError(t, err)
	require.Equal(t, "frm_2532ffce3001E1LOlLXjhEC2aB", req.ID)
	require.Equal(t, "ses_dacd004edffelRbq9zSygb7ka0", req.SessionID)
	require.Len(t, req.Questions, 1)
	q := req.Questions[0]
	require.Equal(t, "Pick a flavor for the port", q.Question, "the field description carries the question text")
	require.Equal(t, "Flavor", q.Header)
	require.True(t, q.Custom)
	require.Len(t, q.Options, 2)
	require.Equal(t, "Dual-stack first (Recommended)", q.Options[0].Label)
	require.Equal(t, "Keep 1.18.35 alive behind a version check", q.Options[0].Description)
	require.NotNil(t, req.Tool)
	require.Equal(t, "msg_2532ffc27001m381rwKkRqsIXd", req.Tool.MessageID)
	require.Equal(t, "call_mock_1", req.Tool.CallID)

	// The classification discriminators.
	require.True(t, d.IsQuestionAsked("form.created"))
	require.True(t, d.IsQuestionResolved("form.replied"))
	require.True(t, d.IsQuestionResolved("form.cancelled"))
	require.False(t, d.IsQuestionAsked("question.asked"))

	// Wrong type is an error, not a parse.
	_, err = d.ParseQuestionRequest("question.asked", json.RawMessage(formCreatedData))
	require.Error(t, err)
}

func TestDialectV2_ParseQuestionListItem(t *testing.T) {
	d := &DialectV2{}
	// The /api/form list entries are BARE Form.Info objects (no
	// {form: …} wrapper — that wrapper is the event payload's).
	bare := json.RawMessage(`{"id":"frm_2532ffce3001E1LOlLXjhEC2aB","sessionID":"ses_s","title":"Questions","fields":[{"key":"q0","title":"Flavor","description":"Pick one","type":"string","custom":true}]}`)
	req, err := d.ParseQuestionListItem(bare)
	require.NoError(t, err)
	require.Equal(t, "frm_2532ffce3001E1LOlLXjhEC2aB", req.ID)
	require.Equal(t, "Pick one", req.Questions[0].Question)
}

// Verbatim permission.asked data payload from the spike capture.
const permissionAskedData = `{"id":"per_2532ff321001TruZYxPvkbPYDw","sessionID":"ses_dacd00e64ffeKWhCqVIrZciZZp","action":"read","resources":[".env"],"save":["*"],"source":{"type":"tool","messageID":"msg_2532ff2770013QGfvnxWTA6qsF","id":"call_mock_1"}}`

func TestDialectV2_ParsePermissionRequest(t *testing.T) {
	d := &DialectV2{}
	req, err := d.ParsePermissionRequest("permission.asked", json.RawMessage(permissionAskedData))
	require.NoError(t, err)
	require.Equal(t, "per_2532ff321001TruZYxPvkbPYDw", req.ID)
	require.Equal(t, "ses_dacd00e64ffeKWhCqVIrZciZZp", req.SessionID)
	require.Equal(t, "read", req.Permission, "action → Permission (the internal V1 field name)")
	require.Equal(t, []string{".env"}, req.Patterns, "resources → Patterns")
	require.Equal(t, []string{"*"}, req.Always, "save → Always")
	require.NotNil(t, req.Tool)
	require.Equal(t, "msg_2532ff2770013QGfvnxWTA6qsF", req.Tool.MessageID)
	require.Equal(t, "call_mock_1", req.Tool.CallID)

	require.True(t, d.IsPermissionAsked("permission.asked"))
	require.True(t, d.IsPermissionResolved("permission.replied"))
	require.False(t, d.IsPermissionResolved("permission.asked"))
}

func TestDialectV2_SessionStatusBridge(t *testing.T) {
	d := &DialectV2{}
	// execution.started → busy (the V1-shaped bridge).
	sid, status, err := d.ParseSessionStatus("session.execution.started", json.RawMessage(`{"sessionID":"ses_b"}`))
	require.NoError(t, err)
	require.Equal(t, "ses_b", sid)
	require.Equal(t, "busy", status)
	require.True(t, d.IsSessionBusy("session.execution.started", nil))
	require.False(t, d.IsSessionIdle("session.execution.started", nil))

	// Terminal outcomes → idle (all three).
	for _, ty := range []string{"session.execution.succeeded", "session.execution.failed", "session.execution.interrupted"} {
		sid, status, err := d.ParseSessionStatus(ty, json.RawMessage(`{"sessionID":"ses_i"}`))
		require.NoError(t, err)
		require.Equal(t, "ses_i", sid)
		require.Equal(t, "idle", status)
		require.True(t, d.IsSessionIdle(ty, nil))
	}

	// Non-lifecycle events: no classification, no error.
	sid, status, err = d.ParseSessionStatus("session.step.started", json.RawMessage(`{"sessionID":"ses_x"}`))
	require.NoError(t, err)
	require.Equal(t, "", sid)
	require.Equal(t, "", status)

	// The V1 session.status shape does NOT classify on the V2 dialect
	// (the compat name is in the spec enum but never observed on the
	// server stream — relying on it would be drift).
	require.False(t, d.IsSessionBusy("session.status", json.RawMessage(`{"status":{"type":"busy"}}`)))
}
