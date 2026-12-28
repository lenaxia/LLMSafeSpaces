// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

// message_integrity_guard_test.go — THE STRUCTURAL GUARD (the pin-gate
// stance, applied to message integrity): reflection walks every field
// on the message/prompt contract types and verifies none carry
// internal markers in text positions.
//
// The class this closes is FUTURE-SHAPED: the ruling (#2273, landed
// as #2278) keeps every internal carrier out of the text positions
// TODAY, by construction (the delivery key rides the DeliveryLedger
// record's own fields; the identity stamps ride the raw record and
// are stripped at the serve boundary). The moment a contract regen
// (contract_gen.go from the ABI schema) or a wire change adds a
// field — or an existing surface starts stuffing internal data into
// a position the walk visits — this guard fails, BEFORE a consumer
// breaks. Two legs:
//
//   - the INVENTORY (reflection over session.Message / session.Part /
//     session.Event and every nested payload): every field is
//     classified as a TEXT POSITION (user-visible content — the
//     marker grammar must never appear) or an INTERNAL CARRIER (the
//     field's JOB is platform plumbing: ids, enums, timestamps,
//     refs). The inventory is exact: a new field fails the guard
//     until it is consciously classified here.
//   - the WALK (behavioral): the full served pipeline — transcript
//     (translateEntry) and event stream (clientEvents/endMessage) —
//     rendered from a transcript carrying every internal-data
//     carrier the platform still writes, then walked field-by-field
//     reflectively. A marker in ANY string position — including a
//     field added tomorrow — fails.
//
// GUARD: the contract's own shape plus the serve boundary's
// stripIdentityStampsJSON (the one internal carrier that still
// reaches a served text position at write time — stripped at serve).
// Mutation: remove the identity-stamp strip and the walk goes red on
// the toolCall's Input; hand the marker into any text position (the
// simulated-future-field arms) and the walk flags it — which is
// exactly what happens to a real future field, because the walk is
// reflection-exhaustive, not enumerated.

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// internalMarkerGrammar is the marker grammar the walk hunts: the
// delivery-key line and the identity-stamp keys (the two internal
// carriers this platform writes into persisted records today). A
// future carrier adds its grammar HERE — one list, every surface.
var internalMarkerGrammar = []string{
	"[lls-delivery-id: ",
	"lsp_injected_session",
}

// fieldClass classifies one contract field.
type fieldClass string

const (
	// textPosition: user-visible CONTENT. The marker grammar must
	// never appear here — the LLM reads it, the optimistic matcher
	// keys on it, the history renderer displays it.
	textPosition fieldClass = "text"
	// internalCarrier: the field's JOB is internal/platform data
	// (ids, enums, timestamps, refs, bookkeeping). Internal data is
	// ALLOWED here — this is the metadata channel.
	internalCarrier fieldClass = "internal"
)

// contractInventory enumerates every field of the served contract
// types with its class. The guard asserts this inventory is EXACT
// against reflection — a field not listed (or listed under a name
// that no longer exists) fails, forcing conscious classification.
//
// The enumeration (all fields that carry internal data, and all the
// text positions):
//
//	session.Message  ID, SessionID, Type, CreatedAt (internal) |
//	                 Text, Command, Parts (text) | Model, Cost,
//	                 ExitCode, FromAgent, ToAgent, FromModel,
//	                 ToModel, Error (internal: refs, bookkeeping —
//	                 Error is the platform's typed error contract)
//	session.Part     ID, Type (internal) | Text, Reasoning, Tool,
//	                 FileChange, Custom (text)
//	session.ToolPart CallID, Name, State (internal: call identity,
//	                 tool vocabulary, lifecycle) | Input, Output
//	                 (text: content payloads the renderer displays)
//	session.FileDiff Additions, Deletions, Status (internal) |
//	                 Path, OldPath, Patch (text: the diff content)
//	session.Custom   Kind, Data (text: extension content)
//	session.ToolState Status, Error, StartedAt, CompletedAt
//	                 (internal: lifecycle)
//	session.Event    Type, Timestamp, SessionID, MessageID, PartID,
//	                 Status, Session, Input, Error,
//	                 InternalSessionID, BoardTurnEnd (internal) |
//	                 Message, Part, Delta (text)
var contractInventory = map[string]fieldClass{
	// session.Message
	"Message.ID":        internalCarrier,
	"Message.SessionID": internalCarrier,
	"Message.Type":      internalCarrier,
	"Message.CreatedAt": internalCarrier,
	"Message.Parts":     textPosition,
	"Message.Model":     internalCarrier,
	"Message.Cost":      internalCarrier,
	"Message.Text":      textPosition,
	"Message.Command":   textPosition,
	"Message.ExitCode":  internalCarrier,
	"Message.FromAgent": internalCarrier,
	"Message.ToAgent":   internalCarrier,
	"Message.FromModel": internalCarrier,
	"Message.ToModel":   internalCarrier,
	"Message.Error":     internalCarrier,

	// session.Part
	"Part.ID":         internalCarrier,
	"Part.Type":       internalCarrier,
	"Part.Text":       textPosition,
	"Part.Reasoning":  textPosition,
	"Part.Tool":       textPosition,
	"Part.FileChange": textPosition,
	"Part.Custom":     textPosition,

	// session.ToolPart
	"ToolPart.CallID": internalCarrier,
	"ToolPart.Name":   internalCarrier,
	"ToolPart.Input":  textPosition,
	"ToolPart.Output": textPosition,
	"ToolPart.State":  internalCarrier,

	// session.ToolState
	"ToolState.Status":      internalCarrier,
	"ToolState.Error":       internalCarrier,
	"ToolState.StartedAt":   internalCarrier,
	"ToolState.CompletedAt": internalCarrier,

	// session.FileDiff
	"FileDiff.Path":      textPosition,
	"FileDiff.OldPath":   textPosition,
	"FileDiff.Status":    internalCarrier,
	"FileDiff.Patch":     textPosition,
	"FileDiff.Additions": internalCarrier,
	"FileDiff.Deletions": internalCarrier,

	// session.CustomPart
	"CustomPart.Kind": textPosition,
	"CustomPart.Data": textPosition,

	// session.Event
	"Event.Type":              internalCarrier,
	"Event.Timestamp":         internalCarrier,
	"Event.SessionID":         internalCarrier,
	"Event.MessageID":         internalCarrier,
	"Event.PartID":            internalCarrier,
	"Event.Status":            internalCarrier,
	"Event.Session":           internalCarrier,
	"Event.Message":           textPosition,
	"Event.Part":              textPosition,
	"Event.Delta":             textPosition,
	"Event.Input":             internalCarrier,
	"Event.Error":             internalCarrier,
	"Event.InternalSessionID": internalCarrier,
	"Event.BoardTurnEnd":      internalCarrier,
	// Design 0081 §3A W2: the folded turn identity (an int ordinal — no text).
	"Event.SessionTurnSeq": internalCarrier,
}

// contractTypes is the type set the inventory covers: the three
// served contract nodes and every nested payload type they reach.
var contractTypes = []any{
	session.Message{},
	session.Part{},
	session.Event{},
	session.ToolPart{},
	session.ToolState{},
	session.FileDiff{},
	session.CustomPart{},
}

// TestMessageTextPositionGuard — the structural check itself.
func TestMessageTextPositionGuard(t *testing.T) {
	// LEG 1 — the inventory is exact: every field of every contract
	// type is classified, and every classified field exists.
	reflected := map[string]fieldClass{}
	for _, v := range contractTypes {
		collectFields(reflect.TypeOf(v), "", reflected)
	}
	if len(reflected) == 0 {
		t.Fatal("the reflection walk found no contract fields — the guard is broken")
	}
	for path, class := range contractInventory {
		if _, ok := reflected[path]; !ok {
			t.Errorf("inventory lists a field the contract no longer carries: %s (update the classification — the contract changed)", path)
		}
		_ = class
	}
	for path := range reflected {
		if _, ok := contractInventory[path]; !ok {
			t.Errorf("UNCLASSIFIED contract field %s — a new field joined the served contract: classify it (text position or internal carrier) in contractInventory, then verify no internal marker can reach it", path)
		}
	}

	// LEG 2 — the behavioral walk: the served pipeline over a
	// transcript carrying EVERY internal-data carrier must carry zero
	// marker grammar in ANY string field.
	msgs, evs := serveMarkerLadenPipeline(t)
	for i := range msgs {
		if bad := findInternalMarkers(reflect.ValueOf(&msgs[i]).Elem()); len(bad) > 0 {
			t.Errorf("served Message carries internal markers in text positions: %s", strings.Join(bad, "; "))
		}
	}
	for i := range evs {
		if bad := findInternalMarkers(reflect.ValueOf(&evs[i]).Elem()); len(bad) > 0 {
			t.Errorf("served Event carries internal markers in text positions: %s", strings.Join(bad, "; "))
		}
	}

	// LEG 3 — the walk has teeth (the future-field simulation): a
	// marker handed into ANY text position of the contract is
	// detected — the reflection walk is exhaustive, so a field added
	// tomorrow is walked exactly like these.
	sentinel := "[lls-delivery-id: msg_future_field]"
	textMsg := session.UserMessage("u1", sentinel, time.Now())
	if bad := findInternalMarkers(reflect.ValueOf(&textMsg).Elem()); len(bad) == 0 {
		t.Fatal("the walk failed to detect a marker in Message.Text — the guard is toothless")
	}
	partMsg := session.AssistantMessage("a1", []session.Part{{Type: session.PartText, ID: "p1", Text: sentinel}}, time.Now())
	if bad := findInternalMarkers(reflect.ValueOf(&partMsg).Elem()); len(bad) == 0 {
		t.Fatal("the walk failed to detect a marker in Part.Text — the guard is toothless")
	}
	ev := session.Event{Type: session.EventMessageEnd, Message: &partMsg, Delta: sentinel}
	if bad := findInternalMarkers(reflect.ValueOf(&ev).Elem()); len(bad) == 0 {
		t.Fatal("the walk failed to detect a marker in Event.Delta — the guard is toothless")
	}
	toolMsg := session.AssistantMessage("a2", []session.Part{{
		Type: session.PartTool, ID: "p2", Tool: &session.ToolPart{
			CallID: "c1", Name: "bash", Input: json.RawMessage(`{"command":"` + sentinel + `"}`),
		},
	}}, time.Now())
	if bad := findInternalMarkers(reflect.ValueOf(&toolMsg).Elem()); len(bad) == 0 {
		t.Fatal("the walk failed to detect a marker in ToolPart.Input — the guard is toothless")
	}
}

// collectFields walks one type's struct fields into out, prefixing
// the struct's short name (the inventory's key form: "Message.Text").
func collectFields(t reflect.Type, prefix string, out map[string]fieldClass) {
	if t == nil || t.Kind() != reflect.Struct {
		return
	}
	name := prefix
	if name == "" {
		name = t.Name()
	}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		key := name + "." + f.Name
		if _, done := out[key]; done {
			continue
		}
		// Classify structurally for the reflection-side set (the
		// inventory is the authority; this value only marks presence).
		out[key] = fieldClass(f.Type.Kind().String())
		// Recurse into nested struct payloads (non-time, non-enum),
		// keyed by the NESTED type's own name (ToolState.Status, not
		// ToolPart.Status — the inventory's key form).
		if f.Type.Kind() == reflect.Struct && f.Type != reflect.TypeOf(time.Time{}) && f.Type.Name() != "" {
			collectFields(f.Type, f.Type.Name(), out)
		}
	}
}

// findInternalMarkers walks every string reachable from v and returns
// the violations: any internal-marker grammar found in a field the
// renderer reads. Exhaustive by reflection — future fields included.
func findInternalMarkers(v reflect.Value) []string {
	var bad []string
	walkGuardStrings(v, "", func(path, s string) {
		for _, marker := range internalMarkerGrammar {
			if strings.Contains(s, marker) {
				bad = append(bad, path+" = "+truncateFor(s, 80))
				return
			}
		}
	})
	return bad
}

func walkGuardStrings(v reflect.Value, path string, fn func(path, s string)) {
	walkGuard(v, path, fn, 0)
}

func walkGuard(v reflect.Value, path string, fn func(path, s string), depth int) {
	if depth > 8 || !v.IsValid() {
		return
	}
	switch v.Kind() {
	case reflect.String:
		fn(path, v.String())
	case reflect.Slice:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			// json.RawMessage (and any []byte payload): a WIRE TEXT
			// position — its content is walked, not its bytes.
			fn(path, string(v.Bytes()))
			return
		}
		for i := 0; i < v.Len(); i++ {
			walkGuard(v.Index(i), fmt.Sprintf("%s[%d]", path, i), fn, depth+1)
		}
	case reflect.Ptr, reflect.Interface:
		if !v.IsNil() {
			walkGuard(v.Elem(), path, fn, depth+1)
		}
	case reflect.Struct:
		t := v.Type()
		for i := 0; i < t.NumField(); i++ {
			if t.Field(i).PkgPath != "" { // unexported: never a wire position
				continue
			}
			walkGuard(v.Field(i), path+"."+t.Field(i).Name, fn, depth+1)
		}
	case reflect.Array:
		for i := 0; i < v.Len(); i++ {
			walkGuard(v.Index(i), fmt.Sprintf("%s[%d]", path, i), fn, depth+1)
		}
	case reflect.Map:
		iter := v.MapRange()
		for iter.Next() {
			walkGuard(iter.Value(), path+"[]", fn, depth+1)
		}
	}
}

func truncateFor(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// serveMarkerLadenPipeline renders the served contract graph from a
// transcript carrying every internal-data carrier the platform still
// writes: a bare user entry, an assistant toolCall with
// identity-stamped args, a toolResult, and a terminal assistant
// message — through BOTH serve surfaces (the transcript and the
// event stream). (The retired delivery marker is NOT seeded as a
// carrier: nothing writes it anymore — its grammar is hunted by the
// walk so a REINTRODUCTION anywhere fails, and the pre-#2273 legacy
// shape is pinned as byte-as-persisted by TestMessageRoundTrip's
// legacy arm instead.)
func serveMarkerLadenPipeline(t *testing.T) ([]session.Message, []session.Event) {
	t.Helper()
	a, ft := newFixtureAdapter(t)

	const bare = "guard: the user's own words"
	ft.appendEntry(fixtureSessionID, map[string]any{
		"type": "message", "id": "g_u1", "timestamp": "2026-12-11T12:00:01.000Z",
		"message": map[string]any{
			"role": "user", "content": bare, "timestamp": int64(1794567601000),
		},
	})
	stamped, _ := json.Marshal(map[string]any{"command": "ls", "lsp_injected_session": "ws/s9", "sessionId": "legacy"})
	ft.appendEntry(fixtureSessionID, map[string]any{
		"type": "message", "id": "g_a1", "timestamp": "2026-12-11T12:00:02.000Z",
		"message": map[string]any{
			"role": "assistant", "timestamp": int64(1794567602000),
			"content": []map[string]any{
				{"type": "text", "text": "the assistant's answer"},
				{"type": "toolCall", "id": "call_g1", "name": "bash", "arguments": json.RawMessage(stamped)},
			},
		},
	})
	ft.appendEntry(fixtureSessionID, map[string]any{
		"type": "message", "id": "g_t1", "timestamp": "2026-12-11T12:00:03.000Z",
		"message": map[string]any{
			"role": "toolResult", "toolCallId": "call_g1", "timestamp": int64(1794567603000),
			"content": []map[string]any{{"type": "text", "text": "file1\nfile2"}},
		},
	})
	ft.appendEntry(fixtureSessionID, map[string]any{
		"type": "message", "id": "g_a2", "timestamp": "2026-12-11T12:00:04.000Z",
		"message": map[string]any{
			"role": "assistant", "timestamp": int64(1794567604000),
			"content": []map[string]any{{"type": "text", "text": "done: 🚀"}},
		},
	})

	msgs, err := a.GetHistory(context.Background(), fUserID, fWorkspaceID, fixtureSessionID)
	if err != nil {
		t.Fatalf("GetHistory: %v", err)
	}
	if len(msgs) < 3 {
		t.Fatalf("the marker-laden transcript must serve (got %d messages)", len(msgs))
	}

	// The event surface: the same transcript's records, translated the
	// way the live stream serves them (the user record carries the
	// user's bare words — no grammar anywhere: LEG 2's walk below hunts
	// the marker grammar in EVERY string of the served graph, so the
	// fixture must carry platform-written content only; the user's own
	// typed grammar line is pinned byte-exact — never stripped, never
	// flagged — by TestOptimisticMatch's event arm and the round-trip
	// corpus, which is the correct contract for user content: the
	// serve boundary must not guess provenance).
	tr := newStreamTranslator()
	now := time.UnixMilli(1794567605000).UTC()
	records := []string{
		`{"type":"message_end","message":{"role":"user","content":` + quoteJSON(bare) + `,"timestamp":1794567601000}}`,
		`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"the assistant's answer"}],"timestamp":1794567602000}}`,
	}
	var evs []session.Event
	for _, raw := range records {
		ev, ok := parseEvent([]byte(raw))
		if !ok {
			t.Fatalf("event did not parse: %s", raw)
		}
		evs = append(evs, clientEvents(ev, fixtureSessionID, now, tr)...)
	}
	return msgs, evs
}
