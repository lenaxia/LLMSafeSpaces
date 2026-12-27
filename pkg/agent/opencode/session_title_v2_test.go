// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// session_title_v2_test.go — tsk-spurious-wagon-types: the 2.x create
// wire and row mapping behind the "every top-level session is New chat"
// and "subagent children render as top-level rows" sidebar defects.
//
//   - The pinned 2.x binary's runner generates a title after the first
//     exchange only while the stored title is undefined or the
//     "New session - <ISO>" default (SessionRunner: `!session.parentID &&
//     (title === undefined || title === default)`). The seam's untitled
//     create used to send {"title":""}, which the binary stores verbatim
//     and which disarms generation forever. The untitled create must
//     OMIT the key (the live-binary proof is
//     session_title_integration_test.go).
//   - The 2.x Session.Info row carries parentID (openapi-2.4.5.json
//     Session.Info.parentID); the row mapping dropped it, so the
//     platform's session_index.parent_session_id was never written on a
//     2.x pod and the sidebar's buildSessionTree saw every subagent child
//     as a root.

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAdapterV2Arms_CreateSession_UntitledOmitsTitleKey(t *testing.T) {
	f := newV2WireFake(t, true)
	a := adapterAt(t, f)
	_, err := a.CreateSession(context.Background(), "u-1", "ws-1", "")
	require.NoError(t, err)
	assert.Equal(t, []wireRecord{
		probeRecord,
		mcpWaitRecordV2,
		{http.MethodPost, "/api/session", `{}`},
	}, f.wire(), "an untitled 2.x create must omit the title key — an explicit \"\" disarms the binary's auto-title")
}

func TestClientV2_SessionCreate_UntitledOmitsTitleKey(t *testing.T) {
	f := newV2WireFake(t, true)
	c := NewClient(f.URL, testPassword, nil, WithServerGeneration(true))
	_, err := c.SessionCreate(context.Background(), "")
	require.NoError(t, err)
	_, err = c.SessionCreate(context.Background(), "tsk-alpha Story title")
	require.NoError(t, err)
	var creates []string
	for _, r := range f.wire() {
		if r.method == http.MethodPost && r.uri == "/api/session" {
			creates = append(creates, r.body)
		}
	}
	assert.Equal(t, []string{`{}`, `{"title":"tsk-alpha Story title"}`}, creates)
}

const childRowV2 = `{"id":"ses_child","parentID":"ses_v2","title":"Audit settings-like dialogs","time":{"created":1700000000000,"updated":1700000001000}}`

func TestAdapterV2Arms_ParentIDMapped(t *testing.T) {
	f := newV2WireFake(t, true)
	f.respond["GET /api/session"] = func(w http.ResponseWriter, _ string) {
		writeJSON(w, http.StatusOK, `{"data":[{"id":"ses_v2","title":"parent","time":{"created":1700000000000,"updated":1700000001000}},`+childRowV2+`],"cursor":{"next":null}}`)
	}
	f.respond["GET /api/session/ses_child"] = func(w http.ResponseWriter, _ string) {
		writeJSON(w, http.StatusOK, `{"data":`+childRowV2+`}`)
	}
	a := adapterAt(t, f)

	list, err := a.ListSessions(context.Background(), "u-1", "ws-1")
	require.NoError(t, err)
	require.Len(t, list, 2)
	byID := map[string]string{}
	for _, s := range list {
		byID[s.ID] = s.ParentID
	}
	assert.Equal(t, "", byID["ses_v2"], "a top-level row has no parent")
	assert.Equal(t, "ses_v2", byID["ses_child"], "the 2.x list row's parentID must reach session.Session.ParentID")

	got, err := a.GetSession(context.Background(), "u-1", "ws-1", "ses_child")
	require.NoError(t, err)
	assert.Equal(t, "ses_v2", got.ParentID, "the 2.x by-ID row's parentID must reach session.Session.ParentID")
}

// TestABITranslator_SessionRecord_ParentRidesTheABIEvent: the live
// parent link. A subagent child's created record carries parentID on
// both generations (2.x flat data — the 2.4.5 spec's session.created
// data.parentID; V1 info.parentID — the captured 1.18.x store frames);
// the ABI session must carry it so the API bridge writes the session
// index's parent link the moment the child exists.
func TestABITranslator_SessionRecord_ParentRidesTheABIEvent(t *testing.T) {
	tr := &ABITranslator{}
	evt, ok, err := tr.Parse(abiTitleFrame(t, map[string]any{
		"id":   "evt_c",
		"type": "session.created",
		"data": map[string]any{"sessionID": "ses_child", "parentID": "ses_parent", "title": "Audit settings-like dialogs"},
	}))
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "ses_parent", evt.GetSession().GetParentId(), "2.x flat created record")

	evt, ok, err = tr.Parse(abiTitleFrame(t, map[string]any{
		"id":   "evt_c1",
		"type": "session.created.1",
		"properties": map[string]any{
			"sessionID": "ses_child",
			"info":      map[string]any{"id": "ses_child", "parentID": "ses_parent", "title": "Child"},
		},
	}))
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "ses_parent", evt.GetSession().GetParentId(), "V1 info-wrapped created record")
}
