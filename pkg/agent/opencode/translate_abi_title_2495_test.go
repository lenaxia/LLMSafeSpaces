// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// translate_abi_title_2495_test.go — #2495's born-red pins at the OWNING
// seam: the ABI translator's title-bearing session-record family. The
// defect: the opencode sessions' titles never synced to the platform
// records because the translator dropped the title-bearing frames —
// 2.x fires a title change as session.renamed (the 2.4.5 spec's bus
// taxonomy, {sessionID, title}, never session.updated — no case arm
// existed) and the V1 STORE surface version-suffixes the record pair
// ("session.updated.1", the literal case arm missed it). Every pin here
// was RED on pristine origin/main and is GREEN post-fix (the A/B per
// the #2416 procedure): the stale-title shape (the record's title stays
// stale while the harness renamed the session) and the title-less
// record shape (the store surface's replay never lands a title).

import (
	"encoding/json"
	"testing"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// abiTitleFrame marshals one raw SSE frame for the translator.
func abiTitleFrame(t *testing.T, frame map[string]any) []byte {
	t.Helper()
	raw, err := json.Marshal(frame)
	if err != nil {
		t.Fatalf("marshal frame: %v", err)
	}
	return raw
}

// TestPin_2495_SessionRenamed_TitleReachesTheABIEvent is the STALE-TITLE
// shape's born-red pin: the real 2.x wire's title-change event
// (session.renamed — the 2.4.5 spec: data {sessionID, title}, no info
// wrapper) must become the ABI session-update event with Session.Title
// set. Pre-fix the frame fell through Parse's dispatch and was dropped —
// the harness renamed the session and no platform record ever heard of
// it (the titles "stay stale/placeholder forever").
func TestPin_2495_SessionRenamed_TitleReachesTheABIEvent(t *testing.T) {
	tr := &ABITranslator{}
	evt, ok, err := tr.Parse(abiTitleFrame(t, map[string]any{
		"id":   "evt_r",
		"type": "session.renamed",
		"data": map[string]any{"sessionID": "ses_2x", "title": "Fresh rename"},
	}))
	if err != nil || !ok {
		t.Fatalf("session.renamed dropped: ok=%v err=%v — the title-bearing frame must reach the ABI event", ok, err)
	}
	if evt.GetType() != abiv1.EventType_EVENT_TYPE_SESSION_UPDATED {
		t.Fatalf("type = %s, want EVENT_TYPE_SESSION_UPDATED", evt.GetType())
	}
	if got := evt.GetSessionId(); got != "ses_2x" {
		t.Fatalf("sessionId = %q, want ses_2x", got)
	}
	if got := evt.GetSession().GetTitle(); got != "Fresh rename" {
		t.Fatalf("title = %q, want %q — the stale-title shape (the record never learns the rename)", got, "Fresh rename")
	}
}

// TestPin_2495_StoreSuffixedSessionRecord_TitleReachesTheABIEvent is the
// V1 STORE surface's born-red pin: the durable event store version-
// suffixes the record pair ("session.updated.1" / "session.created.1" —
// the captured 1.18.35 taxonomy, the wire seam's IsSessionUpdated
// tolerance), and the suffixed frames' titles must survive the
// translation. Pre-fix the literal case arms dropped them — a store
// replay could never seed a title.
func TestPin_2495_StoreSuffixedSessionRecord_TitleReachesTheABIEvent(t *testing.T) {
	tr := &ABITranslator{}

	evt, ok, err := tr.Parse(abiTitleFrame(t, map[string]any{
		"id":   "evt_s1",
		"type": "session.updated.1",
		"properties": map[string]any{
			"sessionID": "ses_v1",
			"info":      map[string]any{"id": "ses_v1", "title": "Store-surface title"},
		},
	}))
	if err != nil || !ok {
		t.Fatalf("session.updated.1 dropped: ok=%v err=%v", ok, err)
	}
	if got := evt.GetSession().GetTitle(); got != "Store-surface title" {
		t.Fatalf("updated.1 title = %q, want %q (the title-less record shape)", got, "Store-surface title")
	}

	evt, ok, err = tr.Parse(abiTitleFrame(t, map[string]any{
		"id":   "evt_s2",
		"type": "session.created.1",
		"properties": map[string]any{
			"sessionID": "ses_v1",
			"info":      map[string]any{"id": "ses_v1", "title": "Created title"},
		},
	}))
	if err != nil || !ok {
		t.Fatalf("session.created.1 dropped: ok=%v err=%v", ok, err)
	}
	if got := evt.GetSession().GetTitle(); got != "Created title" {
		t.Fatalf("created.1 title = %q, want %q", got, "Created title")
	}
}

// TestPin_2495_SessionRecordFamily_TitleShapes pins the family's
// generation-neutral shapes end to end: the V1 live info-wrapper, the
// 2.x flat record (created AND updated), and the coherence rule that
// the family maps onto the ONE ABI session-update event.
func TestPin_2495_SessionRecordFamily_TitleShapes(t *testing.T) {
	tr := &ABITranslator{}

	cases := []struct {
		name  string
		frame map[string]any
		title string
	}{
		{
			name: "v1 live info wrapper",
			frame: map[string]any{
				"id":   "evt_l",
				"type": "session.updated",
				"properties": map[string]any{
					"sessionID": "ses_v1",
					"info":      map[string]any{"id": "ses_v1", "title": "Live title", "parentID": "ses_parent"},
				},
			},
			title: "Live title",
		},
		{
			name: "2.x flat created record",
			frame: map[string]any{
				"id":   "evt_c",
				"type": "session.created",
				"data": map[string]any{"sessionID": "ses_2x", "title": "Flat record title"},
			},
			title: "Flat record title",
		},
		{
			name: "2.x flat updated record",
			frame: map[string]any{
				"id":   "evt_u",
				"type": "session.updated",
				"data": map[string]any{"sessionID": "ses_2x", "title": "Flat update title"},
			},
			title: "Flat update title",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			evt, ok, err := tr.Parse(abiTitleFrame(t, tc.frame))
			if err != nil || !ok {
				t.Fatalf("frame dropped: ok=%v err=%v", ok, err)
			}
			if evt.GetType() != abiv1.EventType_EVENT_TYPE_SESSION_UPDATED {
				t.Fatalf("type = %s, want EVENT_TYPE_SESSION_UPDATED", evt.GetType())
			}
			if got := evt.GetSession().GetTitle(); got != tc.title {
				t.Fatalf("title = %q, want %q", got, tc.title)
			}
		})
	}
}
