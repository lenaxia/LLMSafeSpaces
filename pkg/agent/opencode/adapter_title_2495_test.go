// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// adapter_title_2495_test.go — #2495's born-red pins on the adapter
// surfaces: the session.updated translation's title extraction → the
// session record's Title (the pi's pattern — pkg/agent/pi/client_events.go's
// EventSessionUpdated{Title} and pkg/agent/pi/adapter.go:254's
// s.Title = sum.title() — mirrored on the opencode leg). Pre-fix the
// opencode adapters carried ZERO title handling in their event
// translations: the contract EventSessionUpdated frames rode bare
// (no Session), so whatever consumed them could never sync the
// platform records' titles. Every pin RED on pristine origin/main,
// GREEN post-fix (the #2416 A/B).

import (
	"encoding/json"
	"testing"

	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// TestPin_2495_V1SSETranslate_TitleRidesTheContractEvent pins the V1
// adapter's session.updated translation: the info payload's title (and
// the child-session parent link) rides the contract event's Session —
// pre-fix evt.Session was nil on every session.updated frame.
func TestPin_2495_V1SSETranslate_TitleRidesTheContractEvent(t *testing.T) {
	frame, err := json.Marshal(map[string]any{
		"id":   "evt_l",
		"type": "session.updated",
		"properties": map[string]any{
			"sessionID": "ses_v1",
			"info":      map[string]any{"id": "ses_v1", "title": "Live title", "parentID": "ses_parent"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	evt, ok := translateSSEEvent(frame)
	if !ok {
		t.Fatal("session.updated dropped")
	}
	if evt.Type != session.EventSessionUpdated {
		t.Fatalf("type = %q, want %q", evt.Type, session.EventSessionUpdated)
	}
	if evt.Session == nil {
		t.Fatal("evt.Session is nil — the title-less contract shape (pre-fix)")
	}
	if evt.Session.Title != "Live title" {
		t.Fatalf("title = %q, want %q", evt.Session.Title, "Live title")
	}
	if evt.Session.ParentID != "ses_parent" {
		t.Fatalf("parentID = %q, want ses_parent", evt.Session.ParentID)
	}

	// The store surface's suffixed form maps onto the same contract
	// output (the wire seam's tolerance mirrored at the event-type
	// translation).
	if got := translateEventType("session.updated.1"); got != session.EventSessionUpdated {
		t.Fatalf("translateEventType(session.updated.1) = %q, want %q — the suffixed store frame's title must not drop", got, session.EventSessionUpdated)
	}
}

// TestPin_2495_V2SSETranslate_TitleRidesTheContractEvent pins the 2.x
// adapter's session.updated translation: the flat record's title AND the
// session.renamed pair ride the contract event's Session. Pre-fix the V2
// translation extracted status/error/compaction and never the title —
// the 2.x fleet's contract frames rode title-less.
func TestPin_2495_V2SSETranslate_TitleRidesTheContractEvent(t *testing.T) {
	if got := translateEventTypeV2("session.renamed"); got != session.EventSessionUpdated {
		t.Fatalf("translateEventTypeV2(session.renamed) = %q, want %q — 2.x fires the title change as renamed", got, session.EventSessionUpdated)
	}

	flat, err := json.Marshal(map[string]any{
		"id":   "evt_u",
		"type": "session.updated",
		"data": map[string]any{"sessionID": "ses_2x", "title": "Flat record title"},
	})
	if err != nil {
		t.Fatal(err)
	}
	evt, ok := translateSSEEventV2(flat)
	if !ok {
		t.Fatal("2.x session.updated dropped")
	}
	if evt.Type != session.EventSessionUpdated {
		t.Fatalf("type = %q, want %q", evt.Type, session.EventSessionUpdated)
	}
	if evt.Session == nil || evt.Session.Title != "Flat record title" {
		t.Fatalf("evt.Session = %+v — the flat record's title must ride the contract event", evt.Session)
	}

	renamed, err := json.Marshal(map[string]any{
		"id":   "evt_r",
		"type": "session.renamed",
		"data": map[string]any{"sessionID": "ses_2x", "title": "Renamed title"},
	})
	if err != nil {
		t.Fatal(err)
	}
	evt, ok = translateSSEEventV2(renamed)
	if !ok {
		t.Fatal("2.x session.renamed dropped — the stale-title shape")
	}
	if evt.Type != session.EventSessionUpdated {
		t.Fatalf("renamed type = %q, want %q", evt.Type, session.EventSessionUpdated)
	}
	if evt.Session == nil || evt.Session.Title != "Renamed title" {
		t.Fatalf("renamed evt.Session = %+v — the rename's title must ride the contract event", evt.Session)
	}
	if evt.SessionID != "ses_2x" {
		t.Fatalf("renamed sessionId = %q, want ses_2x", evt.SessionID)
	}
}

// TestPin_2495_ClientEvents_SessionRecordFamily pins the client-facing
// translation (the US-65.8 seam, the pi's twin): the title-bearing
// family — session.created / session.updated (suffix-tolerant, both
// envelope shapes) and session.renamed — maps onto the ONE contract
// EventSessionUpdated carrying Session.Title. Pre-fix the 2.x data
// envelope and session.renamed were unroutable here.
func TestPin_2495_ClientEvents_SessionRecordFamily(t *testing.T) {
	a := &Adapter{logger: nil}

	// 2.x renamed via the data envelope.
	renamed, err := json.Marshal(map[string]any{
		"id":   "evt_r",
		"type": "session.renamed",
		"data": map[string]any{"sessionID": "ses_2x", "title": "Renamed title"},
	})
	if err != nil {
		t.Fatal(err)
	}
	evts := a.ClientEventsFromEvent("session.renamed", string(renamed))
	if len(evts) != 1 || evts[0].Session == nil || evts[0].Session.Title != "Renamed title" {
		t.Fatalf("renamed events = %+v — the title must ride the contract event", evts)
	}

	// The store surface's suffixed V1 frame via the properties envelope.
	suffixed, err := json.Marshal(map[string]any{
		"id":   "evt_s",
		"type": "session.updated.1",
		"properties": map[string]any{
			"sessionID": "ses_v1",
			"info":      map[string]any{"id": "ses_v1", "title": "Store title"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	evts = a.ClientEventsFromEvent("session.updated.1", string(suffixed))
	if len(evts) != 1 || evts[0].Session == nil || evts[0].Session.Title != "Store title" {
		t.Fatalf("suffixed events = %+v — the store surface's title must ride the contract event", evts)
	}

	// The V1 live frame via the properties envelope (the pre-fix green
	// shape, kept pinned).
	live, err := json.Marshal(map[string]any{
		"id":   "evt_l",
		"type": "session.updated",
		"properties": map[string]any{
			"sessionID": "ses_v1",
			"info":      map[string]any{"id": "ses_v1", "title": "Live title"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	evts = a.ClientEventsFromEvent("session.updated", string(live))
	if len(evts) != 1 || evts[0].Session == nil || evts[0].Session.Title != "Live title" {
		t.Fatalf("live events = %+v", evts)
	}
}
