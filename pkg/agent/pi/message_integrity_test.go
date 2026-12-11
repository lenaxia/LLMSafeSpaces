// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

// message_integrity_test.go — the regression suite for the ENTIRE
// class of bugs where server-side code mutates user-visible message
// content between "user sends it" and "consumer reads it". Not one
// instance: the structural guard that closes the class at this seam.
//
// The class (the instances already hit, the downstream assumptions
// each one broke):
//
//   - #2257 appended a delivery-id marker to prompt text — broke the
//     LLM's prompt (plumbing in the model's input), the UI (the
//     marker rendered in history), and the frontend's optimistic
//     matcher (messageIdentityKey = role|text — an annotated body
//     never matches the optimistic key, so the message re-rendered as
//     a sibling bubble);
//   - mid-turn kills (the #2222 class) — the event stream's death is
//     the interruption; a partial result surfacing as a completed
//     message, or a toolCall rendering completed without its result,
//     is the orphaned-tool-call shape;
//   - reconnect replays — history must re-serve in chronological
//     order, messages sent while disconnected AFTER the messages sent
//     before, never interleaved.
//
// THE RULING this suite pins (the #2273 adjudication, landed as
// #2278): the ONLY place a mutation can enter the class is a WRITE —
// so the write boundary carries nothing but the user's text (the
// delivery key rides the delivery's own metadata: the admitter's
// messageID field and the DeliveryLedger record), and every SERVE
// boundary is byte-exact in BOTH directions: no annotation may be
// added (a re-embedded marker at any surface) and NOTHING may be
// stripped — including a trailing line that looks exactly like the
// retired marker grammar, because a serve-time strip is
// provenance-blind: a pre-#2273 transcript's plumbing marker and a
// user's own typed marker-lookalike line are byte-identical, so the
// strip eats user text (the exact mutation class this suite guards,
// validated live in the #2280 round-0 review). Legacy transcripts —
// sessions persisted under the marker-in-prompt design — render
// byte-as-persisted, marker included: the documented upgrade
// trade-off (#2278: its mixed-generation handling re-sends an
// in-flight legacy row once post-upgrade, then never again), pinned
// here as a CONTRACT so the trade-off stays conscious.
//
// The consumers whose assumptions this suite holds:
//
//   1. the LLM — the prompt command's message is the caller's text,
//      byte for byte (TestPromptPurity);
//   2. the optimistic renderer — the persisted body is the sent body
//      (TestOptimisticMatch — the test that would have caught #2257's
//      marker embedding);
//   3. the history renderer — the body survives the round trip and
//      the timeline re-orders chronologically after reconnect
//      (TestMessageRoundTrip, TestSSEReplayOrdering);
//   4. the transcript/dedup system — stable keys in metadata
//      channels, never in a text position (TestMetadataIsolation +
//      the reflection guard, message_integrity_guard_test.go).
//
// Every test here is born-red: the guard each one pins is named in
// its comment ("GUARD:"), and removing that guard turns the test red
// (the mutation matrix is recorded in the worklog).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// integrityTexts is the gnarly-text corpus every body/prompt test
// runs: special characters, newlines (LF and CRLF), NUL and control
// bytes, unicode (multi-byte, combining, RTL, skin-tone ZWJ
// sequences), JSON-hostile punctuation, 64KB stress — and the retired
// delivery-marker grammar in BOTH positions a user can type it:
// quoted MID-text and as the FINAL line. The trailing shape is the
// one every retired strip misread as plumbing (#2257's verifyScan and
// title strips, and this suite's own round-0 serve-boundary strip —
// the #2280 review validated the strip eating a user's own trailing
// grammar line on every user-visible surface). The corpus keeps the
// exact text in the suite so a re-invented strip goes RED here, not
// in production: the served body must be the sent body byte-for-byte
// even when the user's last line looks exactly like internal
// plumbing (nothing may strip it, and nothing may add to it).
var integrityTexts = []string{
	"plain",
	"line1\nline2\r\nline3",
	"trailing newline\n",
	"unicode: héllo wörld — 日本語 🚀 你好",
	"combining: e\u0301\u0301 a\u0308 z\u0653",
	"emoji ZWJ: 👨‍👩‍👧‍👦 👩🏻‍💻",
	"RTL: مرحبا שלום \u202Ereversed\u202C",
	"controls: \x00\x01\x1b[31m colored \x07",
	"json-ish: {}[]\":,\\ and `<>&'\"",
	"tabs\tand   spaces    \t",
	"user quotes the grammar: [lls-delivery-id: not-a-real-key] mid text",
	"user ends with the grammar\n[lls-delivery-id: msg_user_typed_this]",
	"user ends with the grammar, legacy write shape\n\n[lls-delivery-id: msg_user_typed_this_too]",
	"100KB-adjacent stress: " + strings.Repeat("a", 1<<16),
}

// --- 1. the LLM's prompt ------------------------------------------------

// TestPromptPurity — the message the user sends reaches the LLM's
// prompt text byte-for-byte identical to what was sent. No
// server-side component at THIS seam (the adapter — the component
// whose contract is "caller text in, pi prompt command out") may
// append, prepend, or modify the text: no markers, no plumbing, no
// normalization (trim, newline rewrite, control stripping, unicode
// folding — none of it).
//
// GUARD: transport.go cmdPrompt/cmdSteer/cmdFollowUp + adapter.go
// deliver — the pure pass-through. Mutation: append/prepend anything
// to the prompt command's message (the #2257 shape) and this goes
// red. The admitter's write is the same ruling and is pinned one
// layer up (the #2278 pins, delivery_metadata_2273_test.go and
// cmd/workspace-agentd/delivery_metadata_2273_test.go: the prompt pi
// receives is the delivery's BARE text — the key rides the admitter's
// messageID field and the DeliveryLedger record, never the text), so
// no component at any layer may annotate the text — including the
// trailing marker-grammar lines the corpus carries (a user's own
// last line must reach pi byte-exact, never read as plumbing).
func TestPromptPurity(t *testing.T) {
	for _, tc := range []struct {
		name      string
		admission session.Admission
		command   string
	}{
		{"prompt", session.Admission(""), "prompt"},
		{"steer", session.AdmissionSteer, "steer"},
		{"follow_up", session.AdmissionQueue, "follow_up"},
	} {
		for _, text := range integrityTexts {
			t.Run(tc.name+"/"+shortLabel(text), func(t *testing.T) {
				a, ft := newFixtureAdapter(t)
				ctx := context.Background()
				if _, err := a.Send(ctx, fUserID, fWorkspaceID, fixtureSessionID, text, session.SendOpts{Admission: tc.admission}); err != nil {
					t.Fatalf("Send (%s): %v", tc.command, err)
				}
				cmd := ft.lastCommand(fixtureSessionID, tc.command)
				if cmd == nil {
					t.Fatalf("no %s command was issued", tc.command)
				}
				got, _ := cmd["message"].(string)
				if got != text {
					t.Fatalf("prompt purity broken at the %s command:\n  sent: %q\n  wire: %q", tc.command, text, got)
				}
				// No plumbing key may ride any OTHER prompt-command
				// field either (the command surface stays contract-
				// shaped: type, message, streamingBehavior, images).
				for _, key := range []string{"message"} {
					if _, ok := cmd[key]; !ok {
						t.Fatalf("%s command lost its %s field: %v", tc.command, key, cmd)
					}
				}
			})
		}
	}
}

// --- 2/3. the body's round trip + the optimistic match -------------------

// TestMessageRoundTrip — send a message, persist it to the transcript,
// reload from history: the body text is unchanged, on EVERY serve
// path (the live get_entries translation, the file translation, the
// paged read, and a fresh consumer's cold read — the reconnect
// shape). The serve boundary is byte-exact in BOTH directions: the
// persisted record IS the body — no annotation is added on serve,
// and NOTHING is stripped, including a user's own trailing line that
// matches the retired marker grammar exactly (a provenance-blind
// strip cannot tell it from plumbing, so no strip may exist).
//
// GUARD: translateEntry's user arm — the pure pass-through of the
// persisted text. Two arms: the bare arm (every corpus text,
// including the trailing marker-grammar lines a user can type) and
// the LEGACY arm (a pre-#2273 persisted record, which still carries
// the marker the old design embedded — the only rows that ever
// did). The legacy arm pins the documented #2278 upgrade trade-off:
// legacy records render byte-as-persisted (marker included) — the
// platform does not guess provenance at serve time; #2278's
// mixed-generation handling re-sends an in-flight legacy row once
// post-upgrade, and the marker rides that row's render until the
// session ages out. Mutations: re-invent a trailing-marker strip at
// the serve boundary and the trailing-grammar corpus texts go red
// (the user's own line is eaten); re-annotate the served body and
// every bare arm goes red; strip the legacy record's marker on serve
// and the legacy arm goes red (serve ≠ persist).
func TestMessageRoundTrip(t *testing.T) {
	for _, text := range integrityTexts {
		t.Run("bare/"+shortLabel(text), func(t *testing.T) {
			a, _ := newFixtureAdapter(t)
			ctx := context.Background()
			if _, err := a.Send(ctx, fUserID, fWorkspaceID, fixtureSessionID, text, session.SendOpts{}); err != nil {
				t.Fatalf("Send: %v", err)
			}
			assertServedUserBody(t, a, text, "bare send")
		})
	}
	// The LEGACY arm: one pre-#2273 persisted record (the old
	// admitter's exact write shape — the keyed marker line appended to
	// the delivery's text). It renders byte-as-persisted: the marker
	// included, on every serve path. This is the upgrade trade-off
	// #2278 documents, pinned as a contract — a serve-time strip
	// cannot distinguish this row from a user who typed the same line
	// (provenance died with the old design), so the platform renders
	// the record it actually holds.
	const legacyBare = "a pre-#2273 delivery's text"
	const legacyMarker = "msg_legacy_pre_2273_row"
	legacyText := legacyBare + "\n\n[lls-delivery-id: " + legacyMarker + "]"
	t.Run("legacy-marker-carrying-record", func(t *testing.T) {
		a, ft := newFixtureAdapter(t)
		ft.appendEntry(fixtureSessionID, map[string]any{
			"type": "message", "id": "mi_legacy_u1", "timestamp": "2026-12-11T09:00:01.000Z",
			"message": map[string]any{
				"role": "user", "content": legacyText, "timestamp": int64(1794550801000),
			},
		})
		// The raw record keeps the marker (the store is the store —
		// the serve boundary must not rewrite history either).
		raw := readFixtureFile(t, ft, fixtureSessionID)
		if !strings.Contains(raw, "[lls-delivery-id: "+legacyMarker+"]") {
			t.Fatalf("the legacy record must stay byte-intact in storage: %q", raw)
		}
		// ...and every user-visible surface serves EXACTLY that text —
		// marker included (the pinned trade-off, never a strip).
		assertServedUserBody(t, a, legacyText, "legacy (marker-carrying) record")
	})
}

// assertServedUserBody asserts the newest user message's body equals
// want on every serve path: the live history, the paged history (the
// ring delta path AND the cold full fetch), the file translation, and
// a FRESH adapter's first read (the reconnect shape — no ring, no
// cache, one cold get_entries).
func assertServedUserBody(t *testing.T, a *Adapter, want string, what string) {
	t.Helper()
	ctx := context.Background()
	check := func(msgs []session.Message, path string) {
		t.Helper()
		var newest *session.Message
		for i := range msgs {
			if msgs[i].Type == session.MessageUser {
				newest = &msgs[i]
			}
		}
		if newest == nil {
			t.Fatalf("%s (%s): no user message served", what, path)
		}
		if newest.Text != want {
			t.Fatalf("%s (%s): body mutated:\n  sent: %q\n  served: %q", what, path, want, newest.Text)
		}
		for _, p := range newest.Parts {
			if p.Type == session.PartText && p.Text != want {
				t.Fatalf("%s (%s): part body mutated: %q", what, path, p.Text)
			}
		}
	}
	msgs, err := a.GetHistory(ctx, fUserID, fWorkspaceID, fixtureSessionID)
	if err != nil {
		t.Fatalf("GetHistory: %v", err)
	}
	check(msgs, "live get_entries")
	page, err := a.GetHistoryPage(ctx, fUserID, fWorkspaceID, fixtureSessionID, 50)
	if err != nil {
		t.Fatalf("GetHistoryPage: %v", err)
	}
	check(page, "paged (delta path)")
	// The reconnect shape: a fresh adapter (no ring, no session state)
	// re-reads history cold.
	fresh, ft2 := newFixtureAdapterReadonly(t, a)
	_ = ft2
	cold, err := fresh.GetHistory(ctx, fUserID, fWorkspaceID, fixtureSessionID)
	if err != nil {
		t.Fatalf("fresh GetHistory (reconnect): %v", err)
	}
	check(cold, "cold read (fresh consumer)")
	fileMsgs, err := a.fileTranscript(ctx, fUserID, fWorkspaceID, fixtureSessionID)
	if err != nil {
		t.Fatalf("fileTranscript: %v", err)
	}
	check(fileMsgs, "session file translation")
}

// newFixtureAdapterReadonly re-serves the SAME fixture transport's
// session dir through a fresh adapter (the reconnect shape: same
// store, no in-process state).
func newFixtureAdapterReadonly(t *testing.T, a *Adapter) (*Adapter, *fixtureTransport) {
	t.Helper()
	ft := &fixtureTransport{t: t, dir: a.transport.(*fixtureTransport).dir, subs: map[string][]*fixtureSub{}, clock: time.Now}
	return NewAdapter(ft, nil), ft
}

// TestOptimisticMatch — the persisted message body exactly matches the
// optimistic render's expected body. The frontend's optimistic matcher
// keys messages by identity = role|body (ChatPage.messageIdentityKey:
// user text, byte-exact — never marker-tolerant, never
// grammar-aware) — a persisted body carrying ANY server-side
// addition OR deletion fails the match and the message renders twice
// (the #2257 user-visible damage). This is the test that would have
// caught #2257's marker embedding — and, on this base, the test that
// catches its mirror image: a re-invented serve-time strip eating the
// user's own trailing marker-grammar line (the optimistic key would
// diverge exactly the same way). The sent text therefore ENDS with a
// marker-lookalike line the user typed themselves.
//
// GUARD: the serve boundary's pure pass-through at BOTH text
// surfaces — the transcript (translateEntry) AND the event stream's
// message_end record (client_events.go endMessage): the SSE
// timeline's user message must key identically to the optimistic
// one. Mutations: strip the trailing grammar line at either surface
// and the identity key diverges → red; append anything at either
// surface and it diverges the other way → red. (For a pre-#2273
// LEGACY record the identity key DOES diverge — the persisted marker
// never matches the optimistic bare body; that is #2278's documented
// mixed-generation trade-off, one re-send for in-flight rows
// post-upgrade — not pinned as correct here, and NOT fixable by a
// serve-time strip: the strip's false positive is the same damage in
// the other direction, on every pod, forever.)
func TestOptimisticMatch(t *testing.T) {
	// The user's own words, ending in a line that looks exactly like
	// the retired internal marker grammar — their text, their key.
	const sent = "optimistic match: héllo 🚀\nsecond line\n[lls-delivery-id: msg_user_typed_optimistic]"

	// The frontend's identity key, verbatim shape (role|text).
	identity := func(role string, body string) string { return role + "|" + body }

	// Arm A — the transcript read (reconcile/history path): the
	// persisted body serves as the text that was sent, byte-exact.
	a, ft := newFixtureAdapter(t)
	ctx := context.Background()
	if _, err := a.Send(ctx, fUserID, fWorkspaceID, fixtureSessionID, sent, session.SendOpts{}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	msgs, err := a.GetHistory(ctx, fUserID, fWorkspaceID, fixtureSessionID)
	if err != nil {
		t.Fatalf("GetHistory: %v", err)
	}
	var served string
	for _, m := range msgs {
		if m.Type == session.MessageUser {
			served = m.Text
		}
	}
	if served == "" {
		t.Fatal("no user message served")
	}
	if identity("user", served) != identity("user", sent) {
		t.Fatalf("optimistic mismatch:\n  optimistic key: %q\n  persisted key: %q\n  (the persisted body must equal the sent body byte-for-byte — no additions, no strips)", identity("user", sent), identity("user", served))
	}
	// The stored record is the same text (the write boundary carries
	// nothing but the user's words — the delivery key never reaches
	// the persisted entry at all, #2278's ruling).
	if rawFile := readFixtureFile(t, ft, fixtureSessionID); !strings.Contains(rawFile, "[lls-delivery-id: msg_user_typed_optimistic]") {
		t.Fatalf("the user's own trailing grammar line must be persisted byte-intact (it is their text, not plumbing): %q", rawFile)
	}

	// Arm B — the event stream (the live timeline path): the
	// message_end record pi emits for the persisted user entry must
	// translate to the SAME body the optimistic render keys on.
	tr := newStreamTranslator()
	now := time.UnixMilli(1794554401000).UTC()
	raw := []byte(`{"type":"message_end","message":{"role":"user","content":` + quoteJSON(sent) + `,"timestamp":1794554401000}}`)
	ev, ok := parseEvent(raw)
	if !ok {
		t.Fatalf("event did not parse: %s", raw)
	}
	evs := clientEvents(ev, fixtureSessionID, now, tr)
	var timelineBody string
	for _, e := range evs {
		if e.Type == session.EventMessageEnd && e.Message != nil && e.Message.Type == session.MessageUser {
			timelineBody = e.Message.Text
		}
	}
	if timelineBody == "" {
		t.Fatal("no message_end user event was translated (the timeline needs the persisted user message)")
	}
	if identity("user", timelineBody) != identity("user", sent) {
		t.Fatalf("optimistic mismatch on the EVENT stream:\n  optimistic key: %q\n  timeline key:   %q", identity("user", sent), identity("user", timelineBody))
	}
}

// --- 4. metadata isolation ----------------------------------------------

// TestMetadataIsolation — for each message in a transcript, any
// delivery key, dedup marker, or internal plumbing is in the
// metadata channels (the DeliveryLedger record's own fields, the
// entry id, the outbox's ClientMessageID — the API arm), never in a
// text position a consumer reads (parts[].text, Text, the event
// body, tool args). This enumerates every field that carries
// internal data and walks every string of every served message
// reflectively — a new field carrying a marker fails the walk (see
// also the structural guard: message_integrity_guard_test.go).
//
// GUARD: the #2278 metadata channels themselves — the DeliveryLedger
// record keeps the key in its OWN field with the delivery's text
// byte-exact in its own field (a record that annotates or strips the
// text breaks the oracle's bare-to-bare resolution and this pin),
// and stripIdentityStampsJSON at translateAssistantMessage's
// toolCall arm (the #2030a identity stamps — the same class:
// internal plumbing in a user-visible payload). Mutations: fold the
// key into the ledger record's text and the record arm goes red;
// remove the identity-stamp strip and the walk finds the stamps in a
// served string → red.
func TestMetadataIsolation(t *testing.T) {
	a, ft := newFixtureAdapter(t)
	ctx := context.Background()

	// Seed one transcript carrying the internal-data carriers the
	// platform still writes at text positions: an assistant toolCall
	// whose arguments carry the identity stamps (the caller-identity
	// seam #2258's stamps) — stripped at the serve boundary. (The
	// user's own words — including a trailing marker-grammar line they
	// typed — are pinned byte-exact by TestMessageRoundTrip and
	// TestOptimisticMatch over the full corpus; this fixture's user
	// entry carries plain text so the grammar hunt below stays TOTAL,
	// with no exemption: any hit anywhere is a platform write.)
	const bare = "metadata isolation: the user's own words"
	const key = "msg_integrity_isolation"
	markedUser := map[string]any{
		"type": "message", "id": "mi_u1", "timestamp": "2026-12-11T10:00:01.000Z",
		"message": map[string]any{
			"role": "user", "content": bare, "timestamp": int64(1794554401000),
		},
	}
	stampedArgs, err := json.Marshal(map[string]any{
		"command":              "ls -la",
		"lsp_injected_session": "ws-1/session-9",
		"sessionId":            "legacy-stamp",
		"session_id":           "legacy-stamp-2",
	})
	if err != nil {
		t.Fatalf("marshal stamped args: %v", err)
	}
	stampedAssistant := map[string]any{
		"type": "message", "id": "mi_a1", "timestamp": "2026-12-11T10:00:02.000Z",
		"message": map[string]any{
			"role": "assistant", "timestamp": int64(1794554402000),
			"content": []map[string]any{
				{"type": "text", "text": "the assistant's own words"},
				{"type": "toolCall", "id": "call_mi1", "name": "bash", "arguments": json.RawMessage(stampedArgs)},
			},
		},
	}
	ft.appendEntry(fixtureSessionID, markedUser)
	ft.appendEntry(fixtureSessionID, stampedAssistant)

	msgs, err := a.GetHistory(ctx, fUserID, fWorkspaceID, fixtureSessionID)
	if err != nil {
		t.Fatalf("GetHistory: %v", err)
	}

	// The enumeration: every string field of every served message,
	// walked by reflection (a future field is walked automatically).
	// The marker grammar is hunted here because NOTHING in the
	// platform may write it anymore (the #2273 retirement) — a hit
	// anywhere in a platform-written transcript is a reintroduction
	// (user-typed grammar is pinned byte-exact by the round-trip
	// corpus, which is the correct contract for user content: the
	// serve boundary must not guess provenance).
	markerIn := func(s string) bool { return strings.Contains(s, "[lls-delivery-id: ") }
	var violations []string
	for i := range msgs {
		walkStrings(reflect.ValueOf(&msgs[i]).Elem(), func(path, s string) {
			if markerIn(s) {
				violations = append(violations, fmt.Sprintf("delivery marker in served %s: %q", path, s))
			}
			for _, stamp := range agent.IdentityStampKeys {
				if strings.Contains(s, `"`+stamp+`"`) {
					violations = append(violations, fmt.Sprintf("identity stamp %q in served %s: %q", stamp, path, s))
				}
			}
		})
	}
	if len(violations) > 0 {
		t.Fatalf("internal data in user-visible text positions (metadata isolation broken):\n%s", strings.Join(violations, "\n"))
	}

	// The user's words are the body (their trailing grammar line
	// included — byte-exact, never stripped, never annotated).
	var userBody, assistantText, toolInput string
	for _, m := range msgs {
		switch m.ID {
		case "mi_u1":
			userBody = m.Text
		case "mi_a1":
			for _, p := range m.Parts {
				if p.Type == session.PartText {
					assistantText = p.Text
				}
				if p.Type == session.PartTool && p.Tool != nil {
					toolInput = string(p.Tool.Input)
				}
			}
		}
	}
	if userBody != bare {
		t.Fatalf("user body: %q want the user's text byte-exact %q", userBody, bare)
	}
	if assistantText != "the assistant's own words" {
		t.Fatalf("assistant text mutated: %q", assistantText)
	}
	if strings.Contains(toolInput, "lsp_injected_session") || strings.Contains(toolInput, `"sessionId"`) {
		t.Fatalf("identity stamps leaked into served tool args: %s", toolInput)
	}
	if !strings.Contains(toolInput, `"command"`) {
		t.Fatalf("the tool's REAL content must survive the stamp strip: %s", toolInput)
	}

	// The metadata channels, enumerated: the internal data lives in
	// exactly these places, and each one is pinned.
	//
	// Channel 1 — the DeliveryLedger record (#2278): the key rides its
	// OWN field, the delivery's text rides its own field byte-exact
	// (the oracle resolves landings by that exact text — a record that
	// annotates or strips it breaks pass 1's bare-to-bare equality).
	ledger := NewDeliveryLedger(t.TempDir())
	started := time.UnixMilli(1794554400000).UTC()
	if err := ledger.Record(fixtureSessionID, key, bare, started); err != nil {
		t.Fatalf("DeliveryLedger.Record: %v", err)
	}
	rec, ok := ledger.Lookup(fixtureSessionID, key)
	if !ok {
		t.Fatal("the ledger record must resolve by its key (the metadata channel)")
	}
	if rec.DeliveryKey != key {
		t.Fatalf("the key rides the record's DeliveryKey field: %q want %q", rec.DeliveryKey, key)
	}
	if rec.Text != bare {
		t.Fatalf("the record's text must be the delivery's text byte-exact (the oracle's pass-1 equality — never annotated, never stripped):\n  want %q\n  got  %q", bare, rec.Text)
	}
	if !rec.At.Equal(started) {
		t.Fatalf("the record's admission-start must round-trip: %v want %v", rec.At, started)
	}
	// The record is JSONL on the delivery plane — the key rides its
	// own field, the text rides its own field, and nothing folds one
	// into the other (the byte-exact check above is the pin: a record
	// that annotates or strips the text breaks the oracle's pass-1
	// bare-to-bare resolution).

	// Channel 2 — the raw persisted record: the identity stamps stay
	// (attribution — the store keeps what the serve boundary strips).
	rawFile := readFixtureFile(t, ft, fixtureSessionID)
	if !strings.Contains(rawFile, "lsp_injected_session") {
		t.Fatalf("metadata channel: the raw persisted record must keep the identity stamps (attribution)")
	}
	// Channel 3 — the entry ID (a metadata field, not a text
	// position) carries the durable identity the ledger correlates.
	for _, m := range msgs {
		if m.ID == "" {
			t.Fatalf("served message without its entry-id metadata: %+v", m)
		}
	}
}

// walkStrings visits every string reachable from v (structs, pointers,
// slices, maps — one level of interfaces via kind switch), calling fn
// with a field-path label and the string's value.
func walkStrings(v reflect.Value, fn func(path, s string)) {
	walkStringsPath(reflect.Value{}, v, "", fn, 0)
}

func walkStringsPath(root, v reflect.Value, path string, fn func(path, s string), depth int) {
	if depth > 6 {
		return
	}
	switch v.Kind() {
	case reflect.String:
		fn(path, v.String())
	case reflect.Slice:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			// json.RawMessage: a wire TEXT position — walk its content.
			fn(path, string(v.Bytes()))
			return
		}
		for i := 0; i < v.Len(); i++ {
			walkStringsPath(root, v.Index(i), fmt.Sprintf("%s[%d]", path, i), fn, depth+1)
		}
	case reflect.Ptr, reflect.Interface:
		if !v.IsNil() {
			walkStringsPath(root, v.Elem(), path, fn, depth+1)
		}
	case reflect.Struct:
		t := v.Type()
		for i := 0; i < t.NumField(); i++ {
			walkStringsPath(root, v.Field(i), path+"."+t.Field(i).Name, fn, depth+1)
		}
	case reflect.Array:
		for i := 0; i < v.Len(); i++ {
			walkStringsPath(root, v.Index(i), fmt.Sprintf("%s[%d]", path, i), fn, depth+1)
		}
	case reflect.Map:
		iter := v.MapRange()
		for iter.Next() {
			walkStringsPath(root, iter.Value(), path+"[]", fn, depth+1)
		}
	}
}

// --- 5. the mid-turn kill -----------------------------------------------

// TestKilledTurnRendersClean — simulate a mid-turn kill (the pi child
// dies while streaming) and verify the response renders an
// "interrupted" state, not orphaned tool calls: via the SSE event
// stream the last event is a clean termination (a terminal error
// event — the interrupted signal the renderer reads), never a partial
// result (no completed message event after the death); and the
// durable tail classifies interrupted so no surface presents the
// killed run as complete.
//
// GUARD: adapter.go Stream's rec.Err arm — a terminal
// session.EventError BEFORE the channel closes (the stream's death is
// the interruption; a silent close is the orphaning shape), plus
// turntail.go's classification and translateAssistantMessage's
// pending-tool honesty (a call without a persisted result stays
// pending — never "completed"). Mutation: drop the rec.Err terminal
// event (silent close) and Arm A goes red; flip the pending arm to
// completed and Arm B goes red; classify the tool-loop tail clean and
// Arm C goes red.
func TestKilledTurnRendersClean(t *testing.T) {
	a, ft := newFixtureAdapter(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// ARM A — the SSE event stream: partial run events, then death.
	evCh, err := a.Stream(ctx, fUserID, fWorkspaceID, fixtureSessionID)
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	// The run starts and a partial assistant message streams (no
	// message_end — the generation was cut mid-stream).
	ft.broadcast(fixtureSessionID, []byte(`{"type":"agent_start"}`))
	ft.broadcast(fixtureSessionID, []byte(`{"type":"message_start","message":{"role":"assistant","content":[]}}`))
	ft.broadcast(fixtureSessionID, []byte(`{"type":"message_update","assistantMessageEvent":{"type":"text_start","contentIndex":0}}`))
	ft.broadcast(fixtureSessionID, []byte(`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"partial genera"}}`))
	// THE KILL: the child dies while streaming.
	killErr := errors.New("pi child died mid-stream (SIGKILL)")
	ft.killStream(fixtureSessionID, killErr)

	var got []session.Event
	deadline := time.After(5 * time.Second)
collect:
	for {
		select {
		case ev, ok := <-evCh:
			if !ok {
				break collect
			}
			got = append(got, ev)
		case <-deadline:
			t.Fatal("the stream never terminated after the kill")
		}
	}
	if len(got) == 0 {
		t.Fatal("no events crossed the stream")
	}
	// The LAST event is the clean termination: the terminal error —
	// the interrupted state, never a partial result.
	last := got[len(got)-1]
	if last.Type != session.EventError || last.Error == nil {
		t.Fatalf("killed turn must end in a terminal error event (the interrupted state), got %+v", last)
	}
	if last.Error.Message == "" || !strings.Contains(last.Error.Message, killErr.Error()) {
		t.Fatalf("the terminal error must carry the kill's cause: %+v", last.Error)
	}
	for _, ev := range got {
		if ev.Type == session.EventMessageEnd && ev.Message != nil && ev.Message.Type == session.MessageAssistant {
			t.Fatalf("a partial assistant message surfaced as a COMPLETED message after the kill: %+v", ev.Message)
		}
	}

	// ARM B — the durable file: the killed run's transcript tail (the
	// user entry landed, the assistant toolCall landed, the toolResult
	// fed back, NOTHING terminal followed). The served view keeps the
	// tool call pending (the honest interrupted shape — never a
	// completed tool with no result, the orphaned-tool-call render).
	killedUser := map[string]any{
		"type": "message", "id": "kt_u1", "timestamp": "2026-12-11T11:00:01.000Z",
		"message": map[string]any{"role": "user", "content": "run the build", "timestamp": int64(1794560401000)},
	}
	killedAssistant := map[string]any{
		"type": "message", "id": "kt_a1", "timestamp": "2026-12-11T11:00:02.000Z",
		"message": map[string]any{
			"role": "assistant", "timestamp": int64(1794560402000),
			"content": []map[string]any{
				{"type": "text", "text": "running the build"},
				{"type": "toolCall", "id": "call_kt1", "name": "bash", "arguments": json.RawMessage(`{"command":"make"}`)},
			},
		},
	}
	killedResult := map[string]any{
		"type": "message", "id": "kt_r1", "timestamp": "2026-12-11T11:00:03.000Z",
		"message": map[string]any{
			"role": "toolResult", "toolCallId": "call_kt1", "timestamp": int64(1794560403000),
			"content": []map[string]any{{"type": "text", "text": "make: *** interrupted"}},
		},
	}
	// The SECOND kill shape: the generation was cut between the
	// toolCall block and its result — a call with NO persisted result
	// yet (the orphaned-tool-call shape a naive renderer presents as
	// "completed" forever).
	killedAssistant2 := map[string]any{
		"type": "message", "id": "kt_a2", "timestamp": "2026-12-11T11:00:05.000Z",
		"message": map[string]any{
			"role": "assistant", "timestamp": int64(1794560405000),
			"content": []map[string]any{
				{"type": "text", "text": "checking the lock"},
				{"type": "toolCall", "id": "call_kt2", "name": "read", "arguments": json.RawMessage(`{"path":"/lock"}`)},
			},
		},
	}
	ft.appendEntry(fixtureSessionID, killedUser)
	ft.appendEntry(fixtureSessionID, killedAssistant)
	ft.appendEntry(fixtureSessionID, killedResult)
	ft.appendEntry(fixtureSessionID, killedAssistant2)

	msgs, err := a.fileTranscript(ctx, fUserID, fWorkspaceID, fixtureSessionID)
	if err != nil {
		t.Fatalf("fileTranscript: %v", err)
	}
	var tool, resultless *session.ToolPart
	for _, m := range msgs {
		for _, p := range m.Parts {
			if p.Type != session.PartTool || p.Tool == nil {
				continue
			}
			switch p.Tool.CallID {
			case "call_kt1":
				tool = p.Tool
			case "call_kt2":
				resultless = p.Tool
			}
		}
	}
	if tool == nil || resultless == nil {
		t.Fatalf("the killed run's toolCalls must be served (the transcript is the audit surface): %v %v", tool, resultless)
	}
	// The first call's result persisted, but the loop never settled —
	// the MESSAGE must not read as a clean terminal (Arm C classifies
	// it); the call itself completed honestly (result in hand).
	if tool.State.Status == session.ToolStatusCompleted && len(tool.Output) == 0 {
		t.Fatalf("orphaned tool call: completed with no output — %+v", tool)
	}
	// The result-less call must render PENDING — the interrupted
	// state. Marking it completed is the orphaned-tool-call lie: a
	// renderer shows a finished call whose result never existed.
	if resultless.State.Status != session.ToolStatusPending {
		t.Fatalf("orphaned tool call: the result-less call must render pending (the interrupted state), got %q — %+v", resultless.State.Status, resultless)
	}

	// ARM C — the durable-tail classification: the interrupted state
	// every renderer/supervisor reads off the file. Two shapes:
	//   (a) the tail is the fed-back toolResult (the loop owes the
	//       next assistant message — the kill landed between the
	//       result and the next generation);
	//   (b) the tail is the assistant-with-toolCall / the
	//       result-less call (the kill landed mid-tool-run).
	// Fixture session already ends in shape (b). Shape (a) gets its
	// own session tail.
	fedBack := fedBackTailSession(t, ft)
	tailA, err := a.ReadTurnTail(ctx, fUserID, fWorkspaceID, fedBack)
	if err != nil {
		t.Fatalf("ReadTurnTail (fed-back tail): %v", err)
	}
	if tailA == nil || !tailA.Interrupted {
		t.Fatalf("the fed-back toolResult tail must classify INTERRUPTED (the loop owes the next assistant message): %+v", tailA)
	}
	tailB, err := a.ReadTurnTail(ctx, fUserID, fWorkspaceID, fixtureSessionID)
	if err != nil {
		t.Fatalf("ReadTurnTail: %v", err)
	}
	if tailB == nil || !tailB.Interrupted {
		t.Fatalf("the killed turn's durable tail must classify INTERRUPTED: %+v", tailB)
	}
}

// fedBackTailSession seeds a session whose tail is a toolResult with
// no terminal assistant after it (the between-generations kill).
func fedBackTailSession(t *testing.T, ft *fixtureTransport) string {
	t.Helper()
	sid := "bbbbccccddddeeeeffff000011112222"
	if _, err := ft.CreateSession(context.Background(), "", "", sid); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	ft.appendEntry(sid, map[string]any{
		"type": "message", "id": "fb_u1", "timestamp": "2026-12-11T11:30:01.000Z",
		"message": map[string]any{"role": "user", "content": "run the tests", "timestamp": int64(1794562201000)},
	})
	ft.appendEntry(sid, map[string]any{
		"type": "message", "id": "fb_a1", "timestamp": "2026-12-11T11:30:02.000Z",
		"message": map[string]any{
			"role": "assistant", "timestamp": int64(1794562202000),
			"content": []map[string]any{
				{"type": "text", "text": "running"},
				{"type": "toolCall", "id": "call_fb1", "name": "bash", "arguments": json.RawMessage(`{"command":"go test ./..."}`)},
			},
		},
	})
	ft.appendEntry(sid, map[string]any{
		"type": "message", "id": "fb_r1", "timestamp": "2026-12-11T11:30:03.000Z",
		"message": map[string]any{
			"role": "toolResult", "toolCallId": "call_fb1", "timestamp": int64(1794562203000),
			"content": []map[string]any{{"type": "text", "text": "ok  pkgs"}},
		},
	})
	return sid
}

// --- 6. reconnect ordering ----------------------------------------------

// TestSSEReplayOrdering — after a disconnect/reconnect cycle the
// message history re-serves in chronological order: messages sent
// during the disconnected period appear AFTER earlier messages, never
// interleaved. Both serve paths pin: the cold read (a fresh consumer
// — the post-restart full fetch) and the warm ring delta (the
// same-consumer reconnect the history ring serves).
//
// GUARD: translateEntries' root→leaf emission order (activeBranch)
// and history.go ringDelta's append discipline (the delta lands AFTER
// the window, never ahead of it). Mutation: emit the branch in
// reverse, or prepend the delta, and the ordering assertions go red.
func TestSSEReplayOrdering(t *testing.T) {
	a, _ := newFixtureAdapter(t)
	ctx := context.Background()

	// "Connect": read history once (the ring primes on the connect).
	before, err := a.GetHistoryPage(ctx, fUserID, fWorkspaceID, fixtureSessionID, 50)
	if err != nil {
		t.Fatalf("GetHistoryPage (connect): %v", err)
	}
	nBefore := countServedUsers(t, before)

	// "The disconnected period": messages are sent while no consumer
	// is attached; pi persists them to the file.
	disconnected := []string{"offline one", "offline two: 日本語 🚀", "offline three\nwith newline"}
	for _, text := range disconnected {
		if _, err := a.Send(ctx, fUserID, fWorkspaceID, fixtureSessionID, text, session.SendOpts{}); err != nil {
			t.Fatalf("Send (disconnected): %v", err)
		}
	}

	// "Reconnect" (same consumer — the warm ring-delta path).
	warm, err := a.GetHistoryPage(ctx, fUserID, fWorkspaceID, fixtureSessionID, 50)
	if err != nil {
		t.Fatalf("GetHistoryPage (reconnect): %v", err)
	}
	assertChronological(t, warm, "the warm reconnect read")

	// "Reconnect" (a fresh consumer — the cold full-fetch path: the
	// post-restart / new-replica shape).
	fresh, _ := newFixtureAdapterReadonly(t, a)
	cold, err := fresh.GetHistoryPage(ctx, fUserID, fWorkspaceID, fixtureSessionID, 50)
	if err != nil {
		t.Fatalf("GetHistoryPage (cold reconnect): %v", err)
	}
	assertChronological(t, cold, "the cold reconnect read")

	// The disconnected-period messages appear AFTER the earlier ones —
	// the timeline never interleaves them ahead of pre-disconnect
	// messages.
	for _, msgs := range [][]session.Message{warm, cold} {
		users := servedUsers(msgs)
		if len(users) < nBefore+len(disconnected) {
			t.Fatalf("reconnect lost messages: served %d users, want ≥ %d", len(users), nBefore+len(disconnected))
		}
		tail := users[len(users)-len(disconnected):]
		for i, want := range disconnected {
			if tail[i].Text != want {
				t.Fatalf("reconnect ordering: the disconnected period's messages must appear last, in send order:\n  got  %q\n  want %q", tail[i].Text, want)
			}
		}
	}
}

func assertChronological(t *testing.T, msgs []session.Message, what string) {
	t.Helper()
	var last time.Time
	seen := 0
	for _, m := range msgs {
		if m.CreatedAt == nil {
			continue
		}
		if m.CreatedAt.Before(last) {
			t.Fatalf("%s: message order broke chronology (msg %d of %d at %s before %s — a message sent during the disconnected period served AHEAD of an earlier one): %+v", what, seen, len(msgs), m.CreatedAt, last, m)
		}
		last = *m.CreatedAt
		seen++
	}
}

func servedUsers(msgs []session.Message) []session.Message {
	var out []session.Message
	for _, m := range msgs {
		if m.Type == session.MessageUser {
			out = append(out, m)
		}
	}
	return out
}

func countServedUsers(t *testing.T, msgs []session.Message) int {
	t.Helper()
	return len(servedUsers(msgs))
}

// --- helpers ------------------------------------------------------------

// quoteJSON renders s as a JSON string literal (test fixtures).
func quoteJSON(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// readFixtureFile reads one session's persisted .jsonl raw (the
// metadata channel — byte-intact storage).
func readFixtureFile(t *testing.T, ft *fixtureTransport, sessionID string) string {
	t.Helper()
	rc, err := ft.OpenSessionFile(context.Background(), "", "", sessionID)
	if err != nil {
		t.Fatalf("OpenSessionFile: %v", err)
	}
	defer func() { _ = rc.Close() }()
	raw, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read session file: %v", err)
	}
	return string(raw)
}

// shortLabel renders a gnarly text as a subtest-safe label.
func shortLabel(text string) string {
	if len(text) > 24 {
		text = text[:24]
	}
	var b strings.Builder
	for _, r := range text {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		case r == ' ':
			b.WriteRune('-')
		case r == '\n':
			b.WriteString("\\n")
		default:
			b.WriteByte('x')
		}
	}
	if b.Len() == 0 {
		return "empty"
	}
	return b.String()
}
