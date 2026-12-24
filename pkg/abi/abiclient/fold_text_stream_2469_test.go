// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package abiclient

// The #2469 iteration-2 pin at the RENDER plane: the opencode translator's
// contract frames driven through the REAL reference fold — THIS package's
// applyEvent (client.go, production code: the usagestream/canary/lane_tear
// consumers ride it) — over the REAL captured 2.x wire.
//
// The iteration-2 runtime trace (first-hand over the pinned 2.4.5 AND
// 2.5.1 binaries through the production chain) proved the frames arrive
// LIVE and phrase-keyed — and rendered NOTHING: the flat session.text.*
// family carries no part id, so its PART_DELTA frames carried an empty
// PartId and the real fold dropped every one (its PART_DELTA arm appends
// to an EXISTING part by id; no PART_START ever announced one). The fix
// derives the part identity at the translator (pkg/agent/opencode/
// translate_abi.go derivedTextPartID) — these pins lock the RENDER
// consequence ON THE REAL FOLD: tokens accumulate mid-stream, the ended
// frame repairs authoritatively, and a keyed delta for a never-announced
// part still drops (the fold does NOT self-heal — unlike the server
// projection's keyed-delta arm).

import (
	"testing"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
)

// the captured 2.x text stream (the #2469 iteration-2 runtime trace's
// verbatim payload shapes — the wire the pinned binaries speak).
const (
	fold2469Session = "ses_d5abaf17affebPITArhoO6fPyK"
	fold2469Msg     = "msg_2a545212a0019qDLw1LbEShuCD"
)

func fold2469Frame(typ string, body string) string {
	return `{"type":"` + typ + `","data":` + body + `}`
}

// fold2469Translate runs the captured wire frames through the production
// translator (the opencode.ABITranslator the tracker feeds) and returns
// the projectable events in wire order.
func fold2469Translate(t *testing.T, frames []string) []*abiv1.Event {
	t.Helper()
	tr := &opencode.ABITranslator{}
	var events []*abiv1.Event
	for _, raw := range frames {
		evt, ok, err := tr.Parse([]byte(raw))
		if err != nil {
			t.Fatalf("the captured wire frame must parse clean: %v (%s)", err, raw)
		}
		if !ok {
			continue
		}
		events = append(events, evt)
	}
	return events
}

func fold2469Lifecycle(t *testing.T, deltas ...string) []*abiv1.Event {
	t.Helper()
	frames := []string{
		fold2469Frame("session.text.started",
			`{"sessionID":"`+fold2469Session+`","assistantMessageID":"`+fold2469Msg+`","ordinal":0}`),
	}
	for _, d := range deltas {
		frames = append(frames, fold2469Frame("session.text.delta",
			`{"sessionID":"`+fold2469Session+`","assistantMessageID":"`+fold2469Msg+`","ordinal":0,"delta":"`+d+`"}`))
	}
	frames = append(frames, fold2469Frame("session.text.ended",
		`{"sessionID":"`+fold2469Session+`","assistantMessageID":"`+fold2469Msg+`","ordinal":0,"text":"the stub relay acknowledges the turn"}`))
	return fold2469Translate(t, frames)
}

// fold2469Apply drives the REAL reference fold (applyEvent — the
// discard-rule fold the wire clients run) over the events, up to
// stopBefore of them.
func fold2469Apply(t *testing.T, events []*abiv1.Event, stopBefore int) *SessionState {
	t.Helper()
	st := &SessionState{Sessions: map[string]*abiv1.SessionSnapshot{}}
	for i, evt := range events {
		if i >= stopBefore {
			break
		}
		applyEvent(st, &abiv1.SequencedEvent{Seq: uint64(i + 1), Event: evt})
	}
	return st
}

func fold2469Visible(st *SessionState) string {
	snap := st.Sessions[fold2469Session]
	if snap == nil {
		return ""
	}
	out := ""
	for _, p := range snap.InFlightParts {
		out += p.GetText()
	}
	return out
}

// TestPin_2469_ReferenceFoldRendersTextMidStream — the render-plane
// consequence of the derived part identity, ON THE REAL FOLD: the tokens
// accumulate while deltas are still arriving. BORN-RED first-hand on
// origin/main b3545795a (the unkeyed deltas dropped: the fold rendered
// "" for the whole turn — the owner's symptom).
func TestPin_2469_ReferenceFoldRendersTextMidStream(t *testing.T) {
	events := fold2469Lifecycle(t, "the", " stub", " relay")
	if len(events) < 5 {
		t.Fatalf("the capture must translate to the full lifecycle (started + %d deltas + ended), got %d events", len(events)-2, len(events))
	}
	// The deltas' join key: the derived part id — the real fold's append
	// arm only fires on a NON-EMPTY id matching an announced part.
	for _, evt := range events {
		if evt.GetType() == abiv1.EventType_EVENT_TYPE_PART_DELTA && evt.GetPartId() == "" {
			t.Fatalf("a text delta left the translator with an empty PartId — the real fold drops it (the #2469 defect shape)")
		}
	}
	mid := fold2469Visible(fold2469Apply(t, events, 2)) // started + the FIRST delta
	if mid != "the" {
		t.Fatalf("mid-stream the real fold must render the accumulated text (\"the\"), got %q — the #2469 symptom is the empty render", mid)
	}
	full := fold2469Visible(fold2469Apply(t, events, len(events)))
	if full != "the stub relay acknowledges the turn" {
		t.Fatalf("the ended frame must land the authoritative full text on the real fold, got %q", full)
	}
}

// TestPin_2469_ReferenceFoldEndedRepairsAuthoritatively — the wire's
// ended event carries the FULL text: the real fold's keyed replace lands
// the authoritative text even when the delta stream was partial (the
// reconnect/mid-join case).
func TestPin_2469_ReferenceFoldEndedRepairsAuthoritatively(t *testing.T) {
	events := fold2469Lifecycle(t, "the st")
	full := fold2469Visible(fold2469Apply(t, events, len(events)))
	if full != "the stub relay acknowledges the turn" {
		t.Fatalf("the ended frame's full text must repair the real fold, got %q", full)
	}
}

// TestPin_2469_ReferenceFoldNoSelfHealOnUnannouncedPart — the fold does
// NOT self-heal (unlike the server projection's keyed-delta arm): a keyed
// delta for a part no PART_START announced stays invisible — the
// documented drop, never a part invented from a delta.
func TestPin_2469_ReferenceFoldNoSelfHealOnUnannouncedPart(t *testing.T) {
	events := fold2469Translate(t, []string{
		fold2469Frame("session.text.delta",
			`{"sessionID":"`+fold2469Session+`","assistantMessageID":"`+fold2469Msg+`","ordinal":0,"delta":"orphan"}`),
	})
	if len(events) != 1 {
		t.Fatalf("the orphan delta must translate to exactly one event, got %d", len(events))
	}
	st := fold2469Apply(t, events, 1)
	if vis := fold2469Visible(st); vis != "" {
		t.Fatalf("a keyed delta for a never-announced part must stay invisible on the real fold, got %q", vis)
	}
}
