// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstate

// projection_title_2495_test.go — #2495's born-red pins at the sync's
// seam: the platform session records' Title assignment. The defect's
// two shapes, per the #2416 procedure:
//
//   - the TITLE-LESS RECORD shape: the reseed's store read carried the
//     title (both legs' lists read it) and the seed dropped it — every
//     reseeded record was title-less while the harness knew the title.
//   - the STALE-TITLE shape: the title-bearing event (2.x's
//     session.renamed) never reached the record, and a title-less
//     session update would have wiped a known title — the record's
//     title stayed stale/placeholder.
//
// Both RED on pristine origin/main, GREEN post-fix (the A/B).

import (
	"testing"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
)

// TestPin_2495_SeedTitleLandsOnTheRecord is the TITLE-LESS RECORD
// shape's pin: a store-truth seed carrying the harness's own title
// builds the projection record WITH that title (seedLocked — the pi's
// ListSessions title assignment mirrored at the sync's seam). Pre-fix
// SessionSeed had no Title field: the record was title-less.
func TestPin_2495_SeedTitleLandsOnTheRecord(t *testing.T) {
	rec := seedLocked(SessionSeed{
		Status: abiv1.SessionStatus_SESSION_STATUS_IDLE,
		Title:  "Harness's own title",
	})
	if rec.title != "Harness's own title" {
		t.Fatalf("seeded record title = %q, want %q — the title-less record shape (the seed dropped the store read's title)", rec.title, "Harness's own title")
	}

	// Honest absence seeds nothing: an empty title seeds an empty one
	// (the live title-bearing events own the update from there).
	empty := seedLocked(SessionSeed{Status: abiv1.SessionStatus_SESSION_STATUS_IDLE})
	if empty.title != "" {
		t.Fatalf("empty-seed record title = %q, want \"\" (honest absence)", empty.title)
	}
}

// TestPin_2495_Fold_TitleSurvivesTitlelessSessionUpdate is the
// STALE-TITLE shape's survival rule: a SESSION_UPDATED event WITHOUT a
// title never wipes the record's known one. The record family
// legitimately fires for status/cost/time-only updates; an
// unconditional assignment blanked the title on every such frame
// (pre-fix shape).
func TestPin_2495_Fold_TitleSurvivesTitlelessSessionUpdate(t *testing.T) {
	auth, err := New(Config{Parser: &opencode.ABITranslator{}, Passwords: []string{"pw"}, PlatformDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	sid := "ses_stale"
	auth.sessions[sid] = &sessionRecord{status: abiv1.SessionStatus_SESSION_STATUS_IDLE, title: "Known title"}

	auth.IngestForTest(&abiv1.Event{
		SessionId: sid,
		Type:      abiv1.EventType_EVENT_TYPE_SESSION_UPDATED,
		Session:   &abiv1.Session{Id: sid}, // no title
	})
	if rec := auth.sessions[sid]; rec.title != "Known title" {
		t.Fatalf("record title = %q after a title-less update, want %q — the update must not wipe the known title", rec.title, "Known title")
	}
}

// TestPin_2495_Ingest_RenamedFrameUpdatesTheRecordTitle is the STALE-TITLE
// shape's end-to-end pin: the real 2.x wire's title-change frame
// (session.renamed) through the REAL translator into the authority's
// fold lands the new title on the record. Pre-fix the translator
// dropped the frame — the record's title stayed stale forever (the
// headline defect: the titles never synced).
func TestPin_2495_Ingest_RenamedFrameUpdatesTheRecordTitle(t *testing.T) {
	auth, err := New(Config{Parser: &opencode.ABITranslator{}, Passwords: []string{"pw"}, PlatformDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	sid := "ses_2x"
	auth.sessions[sid] = &sessionRecord{status: abiv1.SessionStatus_SESSION_STATUS_IDLE, title: "Stale title"}

	auth.Ingest([]byte(`{"id":"evt_r","type":"session.renamed","data":{"sessionID":"ses_2x","title":"Fresh rename"}}`))

	rec := auth.sessions[sid]
	if rec == nil {
		t.Fatal("the renamed frame produced no record")
	}
	if rec.title != "Fresh rename" {
		t.Fatalf("record title = %q, want %q — the stale-title shape (the title-bearing frame never reached the record)", rec.title, "Fresh rename")
	}
}

// TestPin_2495_Ingest_ReseededTitleSurvivesTheLiveUpdate composes both
// shapes: a reseeded record's seeded title survives a title-less live
// update and updates on the renamed one — the record's title tracks the
// harness's own truth in both directions.
func TestPin_2495_Ingest_ReseededTitleSurvivesTheLiveUpdate(t *testing.T) {
	auth, err := New(Config{Parser: &opencode.ABITranslator{}, Passwords: []string{"pw"}, PlatformDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	sid := "ses_seed"
	auth.sessions[sid] = seedLocked(SessionSeed{
		Status: abiv1.SessionStatus_SESSION_STATUS_IDLE,
		Title:  "Seeded title",
	})

	// A usage/status-shaped update carries no title — the seeded one survives.
	auth.IngestForTest(&abiv1.Event{
		SessionId: sid,
		Type:      abiv1.EventType_EVENT_TYPE_SESSION_UPDATED,
		Session:   &abiv1.Session{Id: sid},
	})
	if rec := auth.sessions[sid]; rec.title != "Seeded title" {
		t.Fatalf("post-titleless-update title = %q, want %q", rec.title, "Seeded title")
	}

	// The rename lands over the seed.
	auth.Ingest([]byte(`{"id":"evt_r","type":"session.renamed","data":{"sessionID":"ses_seed","title":"Renamed over seed"}}`))
	if rec := auth.sessions[sid]; rec.title != "Renamed over seed" {
		t.Fatalf("post-rename title = %q, want %q", rec.title, "Renamed over seed")
	}
}
