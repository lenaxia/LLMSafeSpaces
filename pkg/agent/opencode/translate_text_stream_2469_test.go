// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// The #2469 iteration-2 pins — the 2.x flat text stream's contract
// lifecycle, born-red per #2416 over the REAL captured wire.
//
// The deciding evidence (the iteration-2 runtime trace, first-hand over
// the pinned opencode 2.4.5 AND 2.5.1 binaries through the production
// chain — tracker loop → authority → Events → contractstream → the
// reference fold): the real 2.x wire's text stream is the FLAT
// session.text.started/delta/ended family (no session.next.* events, no
// message.part.* events — neither exists on either pinned binary), and
// it carries NO part id. The pre-fix translator emitted the deltas as
// contract PART_DELTA frames with an EMPTY PartId and translated neither
// started nor ended — every delta arrived LIVE (the transport is
// healthy; the trace counted 12 PART_DELTAs mid-turn through the
// /contract-events proxy) and rendered NOTHING: the server projection
// and the frontend fold can only append a delta to an ANNOUNCED part by
// id, so an unkeyed delta from an unannounced part is dropped at both.
// The response appeared only once completed — the owner's symptom.
//
// These pins drive the CAPTURED payloads (verbatim, the tmpdir location
// and durable noise included — the real wire, not a summarized shape)
// through ABITranslator.Parse and pin the lifecycle both folds render
// natively: the part announced on started, the deltas keyed to it, the
// authoritative full text landed on ended, distinct parts per section
// ordinal.

import (
	"fmt"
	"testing"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// The verbatim capture (the iteration-2 runtime trace, opencode 2.5.1 —
// byte-identical shapes verified on 2.4.5; only the ids/deltas vary per
// turn). The location/durable fields are the wire's own noise: they ride
// every frame and Parse must ignore them.
const (
	pin2469SessionID = "ses_d5abaf17affebPITArhoO6fPyK"
	pin2469MsgID     = "msg_2a545212a0019qDLw1LbEShuCD"
	pin2469Location  = `"location":{"directory":"/sandbox-cache/gotmp/TestScratch2469B_RuntimeTrace1897677940/001"}`
	pin2469FullText  = "the stub relay acknowledges the turn"
)

func pin2469TextStarted(ordinal int) []byte {
	return []byte(fmt.Sprintf(`{"id":"evt_2a545236a001ZqN51Ot0PCeN9G","created":1798069101418,"type":"session.text.started",%s,"data":{"sessionID":%q,"assistantMessageID":%q,"ordinal":%d},"durable":{"aggregateID":%q,"seq":7,"version":1}}`,
		pin2469Location, pin2469SessionID, pin2469MsgID, ordinal, pin2469SessionID))
}

func pin2469TextDelta(ordinal int, delta string) []byte {
	return []byte(fmt.Sprintf(`{"id":"evt_2a54523d0001yJpDMLkFsx7aWD","created":1798069101520,"type":"session.text.delta",%s,"data":{"sessionID":%q,"assistantMessageID":%q,"ordinal":%d,"delta":%q},"durable":{"aggregateID":%q,"seq":8,"version":1}}`,
		pin2469Location, pin2469SessionID, pin2469MsgID, ordinal, delta, pin2469SessionID))
}

func pin2469TextEnded(ordinal int, text string) []byte {
	return []byte(fmt.Sprintf(`{"id":"evt_2a5452464001hW5mRrW7zGFMBn","created":1798069101888,"type":"session.text.ended",%s,"data":{"sessionID":%q,"assistantMessageID":%q,"ordinal":%d,"text":%q},"durable":{"aggregateID":%q,"seq":9,"version":1}}`,
		pin2469Location, pin2469SessionID, pin2469MsgID, ordinal, text, pin2469SessionID))
}

// foldJoin mirrors the two folds' part arms (the server projection's
// PART_DELTA/PART_START/PART_END and the reference fold's identical
// semantics): a part is announced by PART_START/END payloads, a delta
// appends to the announced part BY ID, an unkeyed delta from an
// unannounced part is DROPPED — the documented join, the thing the
// pre-fix emission silently violated. Returns the visible text of the
// named part and whether it exists.
func foldJoin(events []*abiv1.Event) map[string]string {
	parts := map[string]string{}
	for _, evt := range events {
		switch evt.GetType() {
		case abiv1.EventType_EVENT_TYPE_PART_START, abiv1.EventType_EVENT_TYPE_PART_END:
			if p := evt.GetPart(); p != nil {
				if t := p.GetText(); t != "" || p.GetId() != "" {
					parts[p.GetId()] = t
				}
			}
		case abiv1.EventType_EVENT_TYPE_PART_DELTA:
			if pid := evt.GetPartId(); pid != "" {
				parts[pid] += evt.GetDelta()
			}
		}
	}
	return parts
}

// TestPin_2469_TextStreamDeltasJoinTheAnnouncedPart: the lifecycle pin —
// started announces the part, every delta keys to it, ended lands the
// authoritative text. The fold-shaped assertion accumulates the visible
// text MID-STREAM (after the first delta), which is the render the
// owner lacks. BORN-RED pre-fix: no PART_START is emitted, the deltas
// leave with PartId == "" (dropped at both folds), the visible text
// stays empty until the turn is over.
func TestPin_2469_TextStreamDeltasJoinTheAnnouncedPart(t *testing.T) {
	tr := &ABITranslator{}
	frames := [][]byte{
		pin2469TextStarted(0),
		pin2469TextDelta(0, "the"),
		pin2469TextDelta(0, " stub "),
		pin2469TextDelta(0, "relay "),
		pin2469TextEnded(0, pin2469FullText),
	}
	var events []*abiv1.Event
	for i, raw := range frames {
		evt, ok, err := tr.Parse(raw)
		if err != nil {
			t.Fatalf("frame %d: parse: %v", i, err)
		}
		if !ok {
			t.Fatalf("frame %d: the text-stream family must project (ok=false drops the frame at the authority)", i)
		}
		events = append(events, evt)
	}

	if events[0].GetType() != abiv1.EventType_EVENT_TYPE_PART_START {
		t.Fatalf("started must announce the part as PART_START, got %s", events[0].GetType())
	}
	if events[0].GetPartId() == "" {
		t.Fatal("started must carry the derived part id — an unannounced part leaves the deltas nowhere to land")
	}
	if got := events[0].GetPart().GetText(); got != "" {
		t.Fatalf("started announces an EMPTY text part (the deltas carry the content), got %q", got)
	}
	wantID := fmt.Sprintf("txt_%s_0", pin2469MsgID)
	if events[0].GetPartId() != wantID {
		t.Fatalf("the derived id must be stable across the family: started %q != %q", events[0].GetPartId(), wantID)
	}
	for i := 1; i <= 3; i++ {
		if events[i].GetType() != abiv1.EventType_EVENT_TYPE_PART_DELTA {
			t.Fatalf("delta %d must be PART_DELTA, got %s", i, events[i].GetType())
		}
		if events[i].GetPartId() != wantID {
			t.Fatalf("delta %d must key to the announced part (%q), got %q — an unkeyed delta is dropped at both folds", i, wantID, events[i].GetPartId())
		}
	}
	if events[4].GetType() != abiv1.EventType_EVENT_TYPE_PART_END {
		t.Fatalf("ended must land the authoritative text as PART_END, got %s", events[4].GetType())
	}
	if events[4].GetPartId() != wantID || events[4].GetPart().GetText() != pin2469FullText {
		t.Fatalf("ended must carry the derived id + the full captured text, got %q / %q", events[4].GetPartId(), events[4].GetPart().GetText())
	}

	// The fold-shaped truth: the visible text accumulates MID-STREAM —
	// after the FIRST delta (started + delta1), before the rest arrive.
	mid := foldJoin(events[:2])
	if mid[wantID] != "the" {
		t.Fatalf("mid-stream the chat must render the accumulated text (%q), got %q — the #2469 symptom is the empty render", "the", mid[wantID])
	}
	final := foldJoin(events)
	if final[wantID] != pin2469FullText {
		t.Fatalf("after ended the chat renders the authoritative text (%q), got %q", pin2469FullText, final[wantID])
	}
}

// TestPin_2469_TextSectionsAreDistinctParts: the ordinal distinguishes
// text sections within one message (a text→tool→text turn), so each
// section derives its OWN part id — the second section's deltas must
// not append to the first section's part. BORN-RED pre-fix: every
// section's deltas are unkeyed (dropped) or would collide.
func TestPin_2469_TextSectionsAreDistinctParts(t *testing.T) {
	tr := &ABITranslator{}
	frames := [][]byte{
		pin2469TextStarted(0),
		pin2469TextDelta(0, "section one "),
		pin2469TextEnded(0, "section one"),
		pin2469TextStarted(1),
		pin2469TextDelta(1, "section two "),
		pin2469TextEnded(1, "section two"),
	}
	var events []*abiv1.Event
	for i, raw := range frames {
		evt, ok, err := tr.Parse(raw)
		if err != nil {
			t.Fatalf("frame %d: parse: %v", i, err)
		}
		if !ok {
			t.Fatalf("frame %d: the text-stream family must project", i)
		}
		events = append(events, evt)
	}
	id0 := fmt.Sprintf("txt_%s_0", pin2469MsgID)
	id1 := fmt.Sprintf("txt_%s_1", pin2469MsgID)
	if id0 == id1 {
		t.Fatal("distinct ordinals must derive distinct part ids — sections share a message id")
	}
	for i, want := range []string{id0, id0, id0, id1, id1, id1} {
		if got := events[i].GetPartId(); got != want {
			t.Fatalf("frame %d: part id %q, want %q (ordinal-keyed identity)", i, got, want)
		}
	}
	parts := foldJoin(events)
	if parts[id0] != "section one" || parts[id1] != "section two" {
		t.Fatalf("each section renders its own text, got %q / %q", parts[id0], parts[id1])
	}
}

// TestPin_2469_TextEndedRepairsTheFold: ended's full text REPLACES the
// accumulated deltas (upsert semantics — the reference fold's PART_END
// arm). A consumer that missed deltas (reconnect, a dropped frame) still
// renders the completed text. The 2.4.x session.next.text.ended arm
// carried the same shape; this is its flat-family twin.
func TestPin_2469_TextEndedRepairsTheFold(t *testing.T) {
	tr := &ABITranslator{}
	var events []*abiv1.Event
	for _, raw := range [][]byte{
		pin2469TextStarted(0),
		pin2469TextDelta(0, "partial dr"),
		pin2469TextDelta(0, "ift"), // the consumer misses nothing here, but...
		pin2469TextEnded(0, pin2469FullText),
	} {
		evt, ok, err := tr.Parse(raw)
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		if !ok {
			t.Fatalf("the text-stream family must project")
		}
		events = append(events, evt)
	}
	parts := foldJoin(events)
	wantID := fmt.Sprintf("txt_%s_0", pin2469MsgID)
	if parts[wantID] != pin2469FullText {
		t.Fatalf("ended repairs the fold to the authoritative text (%q), got %q (a delta-accumulation leak)", pin2469FullText, parts[wantID])
	}
}

// TestPin_2469_TextStreamDegradedShapesDropLoudly — the arm's designed
// degrade shapes (the Parse contract: (nil, true, err) governs over ok;
// a frame missing either identity key cannot derive a stable id and MUST
// drop, counted — never degenerate): each id missing alone → ok=false;
// a malformed Properties payload → the error path (the authority counts
// it as a parser failure, never fatal).
func TestPin_2469_TextStreamDegradedShapesDropLoudly(t *testing.T) {
	tr := &ABITranslator{}

	// A missing sessionID: the family's frames address one session — a
	// frame without it cannot join anything.
	_, ok, err := tr.Parse([]byte(`{"type":"session.text.delta","data":{"assistantMessageID":"` + pin2469MsgID + `","ordinal":0,"delta":"orphan"}}`))
	if err != nil {
		t.Fatalf("a missing sessionID takes the DROP path, not the error path: %v", err)
	}
	if ok {
		t.Fatal("a session.text.* frame without sessionID must drop (ok=false) — the projection cannot key it")
	}

	// A missing assistantMessageID: the derived identity's other half —
	// same verdict.
	_, ok, err = tr.Parse([]byte(`{"type":"session.text.delta","data":{"sessionID":"` + pin2469SessionID + `","ordinal":0,"delta":"orphan"}}`))
	if err != nil {
		t.Fatalf("a missing assistantMessageID takes the DROP path, not the error path: %v", err)
	}
	if ok {
		t.Fatal("a session.text.* frame without assistantMessageID must drop (ok=false) — no identity, no join")
	}

	// A malformed Properties payload: the (nil, true, err) contract — the
	// authority treats err as governing (counted, never fatal).
	_, ok, err = tr.Parse([]byte(`{"type":"session.text.delta","data":{"sessionID":123,"ordinal":"not-an-int"}}`))
	if err == nil {
		t.Fatal("a malformed session.text.* payload must take the error path (nil, true, err) — a silent drop would hide wire drift")
	}
	if !ok {
		t.Fatal("the malformed payload must claim projectability in its error contract (ok=true with err — the authority's recover wall owns it)")
	}
}
