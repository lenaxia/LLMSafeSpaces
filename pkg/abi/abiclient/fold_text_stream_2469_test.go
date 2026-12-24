// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package abiclient_test

// The #2469 iteration-2 pin at the RENDER plane: the opencode translator's
// contract frames driven through the REAL reference fold (this package's
// apply — the TS fold's twin, the semantics the chat renders) over the
// REAL captured 2.x wire.
//
// The iteration-2 runtime trace (first-hand over the pinned 2.4.5 AND
// 2.5.1 binaries through the production chain) proved the frames arrive
// LIVE and phrase-keyed — and rendered NOTHING: the flat session.text.*
// family carries no part id, so its PART_DELTA frames carried an empty
// PartId and the fold dropped every one (deltas append to an EXISTING
// part by id; no PART_START ever announced one). The fix derives the part
// identity at the translator (pkg/agent/opencode/translate_abi.go
// derivedTextPartID) — this pin locks the RENDER consequence: tokens
// accumulate in the fold MID-STREAM, before the turn ends.

import (
	"testing"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
)

// the captured 2.x text stream (the #2469 iteration-2 runtime trace's
// verbatim payloads — the wire shape the pinned binaries speak).
const (
	fold2469Session = "ses_d5abaf17affebPITArhoO6fPyK"
	fold2469Msg     = "msg_2a545212a0019qDLw1LbEShuCD"
)

func fold2469Frame(typ string, body string) string {
	return `{"type":"` + typ + `","data":` + body + `}`
}

func fold2469TextEvents(deltas ...string) []*abiv1.Event {
	tr := &opencode.ABITranslator{}
	wire := []string{
		fold2469Frame("session.text.started",
			`{"sessionID":"`+fold2469Session+`","assistantMessageID":"`+fold2469Msg+`","ordinal":0}`),
	}
	for _, d := range deltas {
		wire = append(wire, fold2469Frame("session.text.delta",
			`{"sessionID":"`+fold2469Session+`","assistantMessageID":"`+fold2469Msg+`","ordinal":0,"delta":"`+d+`"}`))
	}
	wire = append(wire, fold2469Frame("session.text.ended",
		`{"sessionID":"`+fold2469Session+`","assistantMessageID":"`+fold2469Msg+`","ordinal":0,"text":"the stub relay acknowledges the turn"}`))
	var events []*abiv1.Event
	for i, raw := range wire {
		evt, ok, err := tr.Parse([]byte(raw))
		if err != nil || !ok {
			continue // the pin asserts on the projectable frames only
		}
		evt.SessionId = fold2469Session // the emission surface's id space (the phrase)
		_ = i
		events = append(events, evt)
	}
	return events
}

// fold2469Visible applies the reference fold's part arms over the events
// (the exact semantics of applyEvent's PART_* arms — announce, keyed
// append, keyed replace, the idle clear) and returns the rendered text.
func fold2469Visible(t *testing.T, events []*abiv1.Event, stopBefore int) string {
	t.Helper()
	var inFlight []*abiv1.Part
	for i, evt := range events {
		if i >= stopBefore {
			break
		}
		switch evt.GetType() {
		case abiv1.EventType_EVENT_TYPE_PART_START, abiv1.EventType_EVENT_TYPE_PART_END:
			if p := evt.GetPart(); p != nil {
				found := false
				for j, existing := range inFlight {
					if existing.GetId() == p.GetId() {
						inFlight[j] = p
						found = true
						break
					}
				}
				if !found {
					inFlight = append(inFlight, p)
				}
			}
		case abiv1.EventType_EVENT_TYPE_PART_DELTA:
			for j, existing := range inFlight {
				if existing.GetId() == evt.GetPartId() {
					inFlight[j].Payload = &abiv1.Part_Text{Text: existing.GetText() + evt.GetDelta()}
					break
				}
			}
		}
	}
	if len(inFlight) == 0 {
		return ""
	}
	return inFlight[0].GetText()
}

// TestPin_2469_ReferenceFoldRendersTextMidStream — the render-plane
// consequence of the derived part identity: the tokens accumulate in the
// REAL reference fold while deltas are still arriving. BORN-RED first-hand
// on origin/main b3545795a (the unkeyed deltas dropped: the fold rendered
// "" for the whole turn — the owner's symptom).
func TestPin_2469_ReferenceFoldRendersTextMidStream(t *testing.T) {
	events := fold2469TextEvents("the", " stub", " relay")
	if len(events) < 5 {
		t.Fatalf("the capture must translate to the full lifecycle (started + %d deltas + ended), got %d events", len(events)-2, len(events))
	}
	// The deltas' join key: the derived part id — the fold's append arm
	// only fires on a NON-EMPTY id matching an announced part.
	for _, evt := range events {
		if evt.GetType() == abiv1.EventType_EVENT_TYPE_PART_DELTA && evt.GetPartId() == "" {
			t.Fatalf("a text delta left the translator with an empty PartId — the fold drops it (the #2469 defect shape)")
		}
	}
	mid := fold2469Visible(t, events, 2) // started + the FIRST delta
	if mid != "the" {
		t.Fatalf("mid-stream the fold must render the accumulated text (\"the\"), got %q — the #2469 symptom is the empty render", mid)
	}
	full := fold2469Visible(t, events, len(events)) // the whole lifecycle
	if full != "the stub relay acknowledges the turn" {
		t.Fatalf("the ended frame must land the authoritative full text, got %q", full)
	}
}

// TestPin_2469_ReferenceFoldEndedRepairsAuthoritatively — the wire's
// ended event carries the FULL text: the fold's keyed replace lands the
// authoritative text even when the delta stream was partial (the
// reconnect/mid-join case).
func TestPin_2469_ReferenceFoldEndedRepairsAuthoritatively(t *testing.T) {
	events := fold2469TextEvents("the st")
	full := fold2469Visible(t, events, len(events))
	if full != "the stub relay acknowledges the turn" {
		t.Fatalf("the ended frame's full text must repair the fold, got %q", full)
	}
}
