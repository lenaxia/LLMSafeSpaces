// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// delivery_metadata_2273_test.go — the #2273 born-red pin: the
// delivery key never rides the text. One delivery through the
// production wiring (the authority, the ledger ladder, the admitter
// seam, the fake child), then the three surfaces the #2257 marker
// polluted are asserted BYTE-EXACT against the delivery's bare text:
//
//   1. the persisted user entry — the text pi replays into model
//      context on every subsequent turn (the token-cost bug: ~30
//      tokens of internal plumbing per message, forever);
//   2. the served transcript's user message — the body the frontend
//      identity-keys ((role, text)) against its optimistic bubble
//      (the duplicate-render bug: the mutated body never matched, so
//      the optimistic bubble and the annotated persisted one rendered
//      side by side);
//   3. the prompt the child received — pi persists the prompt text
//      verbatim as the user entry, so this is the LLM-visible prompt
//      (the model-confusion bug: it processed the marker as part of
//      the conversation).
//
// Pre-fix (the #2257 marker): all three carried the trailing
// "[lls-delivery-id: msg_…]" line — RED. Post-fix: the key rides the
// delivery's own metadata (the admitter's messageID field, the ledger
// row), and nothing is embedded, so there is nothing to strip.
//
// Mutation: re-embed a marker at the admitter (or re-add a strip at
// any read surface) and the byte-exact assertions go red.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/stretchr/testify/require"
)

// piAuthFirstUserEntryText reads the first USER entry's text out of
// the session's get_entries transcript — the persisted truth the
// oracle and the served history both read.
func piAuthFirstUserEntryText(t *testing.T, fixture, sid string) (string, bool) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(fixture, "entries", sid+".entries.json"))
	if os.IsNotExist(err) {
		return "", false
	}
	require.NoError(t, err)
	var doc struct {
		Entries []struct {
			Message struct {
				Role    string `json:"role"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"message"`
		} `json:"entries"`
	}
	require.NoError(t, json.Unmarshal(raw, &doc))
	for _, e := range doc.Entries {
		if e.Message.Role != "user" {
			continue
		}
		require.NotEmpty(t, e.Message.Content, "a user entry carries content blocks")
		text := ""
		for _, b := range e.Message.Content {
			text += b.Text
		}
		return text, true
	}
	return "", false
}

// TestPiAdmissionTextSurfacesAreBare is the #2273 pin: every surface
// that carries the delivery's message — the prompt, the persisted
// entry, the served transcript — shows the delivery's bare text, with
// no delivery-key marker anywhere. The delivery key rides the
// delivery's metadata (the admitter's messageID field and the ledger
// row it keys), never the body.
func TestPiAdmissionTextSurfacesAreBare(t *testing.T) {
	authority, seam, fixture, _ := piAuthorityFixture(t)
	base := piAuthServe(t, authority, nil)

	sid := "pin2273a"
	entry := "entry-2273a"
	pw := "pi-auth-pin-pw"
	piAuthSessionFile(t, fixture, sid)
	// The any-id script settles every prompt (the fixture default) —
	// the admission completes normally; the pin asserts the TEXT
	// surfaces, not the lost-ack window (#2257's pin owns that).

	// 1. THE SEND: one Deliver, attempt 1. The prompt lands, the turn
	// settles, the row admits.
	code, state := piAuthDeliver(t, base, pw, sid, entry, 1)
	require.Equal(t, 200, code)
	require.Equal(t, "LEDGER_STATE_LEDGERED", state)
	require.Eventually(t, func() bool {
		return piAuthCountPrompts(t, fixture, sid) == 1
	}, 10*time.Second, 100*time.Millisecond, "attempt 1's prompt must land (the send)")
	require.Eventually(t, func() bool {
		_, st := piAuthLedgerStatus(t, base, pw, entry, 1)
		return st == "LEDGER_STATE_ADMITTED" || st == "LEDGER_STATE_PROMOTED" || st == "LEDGER_STATE_TURN_ENDED"
	}, 30*time.Second, 200*time.Millisecond, "the settled admission must resolve the row")

	// 2. THE CONTRACT: every text surface is the delivery's bare text,
	// byte-exact. The delivery's text is "Hi" (piAuthDeliver's part);
	// the admitter's withDiskNotice prefix is the one legitimate
	// text-level decoration (a user-visible disk-pressure notice both
	// harness legs apply — never internal plumbing).
	want := withDiskNotice("Hi")

	persisted, ok := piAuthFirstUserEntryText(t, fixture, sid)
	require.True(t, ok, "the prompt must have persisted the user entry")
	require.Equal(t, want, persisted,
		"#2273: the persisted user entry (the text pi replays to the model) must be the bare delivery text — no delivery-key marker")

	msgs, err := seam.adapter.GetHistory(context.Background(), "", "", sid)
	require.NoError(t, err)
	var served *string
	for i := range msgs {
		if msgs[i].Type == "user" {
			s := msgs[i].Text
			served = &s
		}
	}
	require.NotNil(t, served, "the served transcript must carry the user message")
	require.Equal(t, want, *served,
		"#2273: the served user message (the body the frontend identity-keys against its optimistic bubble) must be the bare delivery text — no delivery-key marker")

	// 3. THE METADATA CHANNEL: the delivery key rides the delivery
	// metadata record (the JSONL entry's fields — deliveryKey, text,
	// at — never parts[].text), and the oracle resolves the row by
	// that key: the record for msg_entry-2273a exists, carries the
	// bare delivery text, and resolves onto the persisted entry (the
	// FIRST user entry at/after the record's admission start).
	rec, ok := seam.deliveries.Lookup(sid, "msg_"+entry)
	require.True(t, ok, "the admission must have written the keyed delivery-metadata record")
	require.Equal(t, want, rec.Text,
		"the record's text field is the delivery's bare text — the key and the text ride separate fields of the metadata entry")
	require.False(t, rec.At.IsZero(), "the record carries the admission's start stamp")
	resolved, rerr := piResolveAdmittedEntry(context.Background(), seam.adapter, seam.deliveries, sid, "msg_"+entry, want, time.Now().UTC().Add(-time.Hour))
	require.NoError(t, rerr)
	require.NotEmpty(t, resolved, "the keyed metadata record must resolve the entry (a redelivery of this key no-ops on it)")
	// …and the resolution is the persisted landing itself (the first
	// user entry — the send's own, the same entry the surfaces above
	// asserted).
	firstID, _ := piAuthFirstUserEntryID(t, fixture, sid)
	require.Equal(t, firstID, resolved, "the keyed resolution lands on the persisted user entry")
}

// piAuthFirstUserEntryID reads the first USER entry's durable id out
// of the session's get_entries transcript (the fake's persisted
// truth — the same id the admitter's oracle resolves and the ledger
// promotes on).
func piAuthFirstUserEntryID(t *testing.T, fixture, sid string) (string, bool) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(fixture, "entries", sid+".entries.json"))
	if os.IsNotExist(err) {
		return "", false
	}
	require.NoError(t, err)
	var doc struct {
		Entries []struct {
			ID      string `json:"id"`
			Message struct {
				Role string `json:"role"`
			} `json:"message"`
		} `json:"entries"`
	}
	require.NoError(t, json.Unmarshal(raw, &doc))
	for _, e := range doc.Entries {
		if e.Message.Role == "user" {
			return e.ID, true
		}
	}
	return "", false
}

// piAuthPlantUserEntry appends one user entry with a FIXED id and
// timestamp to the session's get_entries transcript (the oracle's
// scan surface — the same file the fake child persists prompts
// into, planted directly so the timestamps are controllable).
func piAuthPlantUserEntry(t *testing.T, fixture, sid, id, text string, at time.Time) {
	t.Helper()
	path := filepath.Join(fixture, "entries", sid+".entries.json")
	var doc struct {
		Entries []json.RawMessage `json:"entries"`
		LeafID  *string           `json:"leafId"`
	}
	if raw, err := os.ReadFile(path); err == nil && len(raw) > 0 {
		require.NoError(t, json.Unmarshal(raw, &doc))
	}
	parent := "null"
	if doc.LeafID != nil && *doc.LeafID != "" {
		parent = strconv.Quote(*doc.LeafID)
	}
	entry := fmt.Sprintf(
		`{"type":"message","id":%q,"parentId":%s,"timestamp":%q,"message":{"role":"user","content":[{"type":"text","text":%q}]}}`,
		id, parent, at.UTC().Format(time.RFC3339Nano), text)
	doc.Entries = append(doc.Entries, json.RawMessage(entry))
	doc.LeafID = &id
	out, err := json.Marshal(&doc)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, append(out, '\n'), 0o644))
}

// TestPiRedeliveryResolvesByDeliveryKeyMetadata is the #2273 keyed
// no-op pin: a redelivery resolves onto ITS OWN prior landing by the
// metadata key — exact, unwindowed, collision-free — where the
// windowed text scan alone would mis-correlate onto a sibling's
// newer same-text write. The transcript holds two same-text user
// entries (this entry's landing fp1, then another delivery's fp2);
// the record for THIS entry's key resolves fp1. Mutation (pass 1
// disabled): the newest-first window scan returns fp2 — the wrong
// correlation, the exact red line this pin exists to hold.
func TestPiRedeliveryResolvesByDeliveryKeyMetadata(t *testing.T) {
	authority, seam, fixture, _ := piAuthorityFixture(t)
	_ = authority

	sid := "pin2273b"
	piAuthSessionFile(t, fixture, sid)

	// The transcript: entry-2273b's own landing (fp1, T1), then
	// ANOTHER delivery's same-text landing (fp2, T2 > T1). The entry's
	// first ledger stamp (since) is T0 < T1 — every write is inside
	// pass 2's window, so ONLY the keyed metadata discriminates.
	t0 := time.Now().UTC().Add(-2 * time.Second)
	t1 := t0.Add(1 * time.Second)
	t2 := t0.Add(2 * time.Second)
	piAuthPlantUserEntry(t, fixture, sid, "fp1", "dup text", t1)
	piAuthPlantUserEntry(t, fixture, sid, "fp2", "dup text", t2)

	// The metadata record entry-2273b's own admission wrote (the
	// lost-ack shape: the prompt landed, the ack never returned).
	key := "msg_entry-2273b"
	require.NoError(t, seam.deliveries.Record(sid, key, "dup text", t0))

	ctx := context.Background()
	// THIS entry's redelivery resolves its OWN landing (fp1) by the
	// key — not the sibling's newer same-text write (fp2).
	resolved, rerr := piResolveAdmittedEntry(ctx, seam.adapter, seam.deliveries, sid, key, "dup text", t0)
	require.NoError(t, rerr)
	require.Equal(t, "fp1", resolved,
		"the keyed metadata resolution must land on THIS entry's own prior write, never the newest same-text sibling")

	// A key with NO record (a first admission, or the degraded
	// no-ledger shape) falls to the windowed text scan — the newest
	// in-window same-text write (fp2): the fallback discipline, the
	// pre-#2273-write floor.
	resolved, rerr = piResolveAdmittedEntry(ctx, seam.adapter, seam.deliveries, sid, "msg_entry-2273c", "dup text", t0)
	require.NoError(t, rerr)
	require.Equal(t, "fp2", resolved,
		"a keyless redelivery resolves via the windowed text scan (the fallback arm)")

	// A record whose prompt never landed is honest absence: the key
	// exists, the landing does not, the admission must PROMPT (the
	// record alone never suppresses a re-prompt — the landing
	// evidence does).
	require.NoError(t, seam.deliveries.Record(sid, "msg_entry-2273d", "never landed", t0))
	resolved, rerr = piResolveAdmittedEntry(ctx, seam.adapter, seam.deliveries, sid, "msg_entry-2273d", "never landed", t0)
	require.NoError(t, rerr)
	require.Equal(t, "", resolved,
		"a keyed record whose landing is absent must read as absence (the re-drive prompts)")
}

// TestPiDeleteSessionForgetsDeliveryLedger pins the DeleteSession arm's
// #2273 metadata cleanup (the review's test-integrity finding: the
// Forget call was unpinned at every level — deleting it went silent and
// every deleted pi session would leave its pi-delivery/<sid>.jsonl on
// the platform PVC forever, unbounded dead-weight growth). One delivery
// through the production wiring writes the keyed record; the pi actor's
// DeleteSession must then remove BOTH the session and its metadata
// file, and the keyed Lookup must miss.
func TestPiDeleteSessionForgetsDeliveryLedger(t *testing.T) {
	authority, seam, fixture, _ := piAuthorityFixture(t)
	base := piAuthServe(t, authority, nil)

	sid := "pin2273del"
	entry := "entry-2273del"
	pw := "pi-auth-pin-pw"
	piAuthSessionFile(t, fixture, sid)

	// 1. One delivery settles and admits — the keyed metadata record
	// lands on the platform dir's pi-delivery/<sid>.jsonl.
	code, state := piAuthDeliver(t, base, pw, sid, entry, 1)
	require.Equal(t, 200, code)
	require.Equal(t, "LEDGER_STATE_LEDGERED", state)
	require.Eventually(t, func() bool {
		_, st := piAuthLedgerStatus(t, base, pw, entry, 1)
		return st == "LEDGER_STATE_ADMITTED" || st == "LEDGER_STATE_PROMOTED" || st == "LEDGER_STATE_TURN_ENDED"
	}, 30*time.Second, 200*time.Millisecond, "the settled admission must resolve the row")
	rec, ok := seam.deliveries.Lookup(sid, "msg_"+entry)
	require.True(t, ok, "the admission must have written the keyed delivery-metadata record")
	require.NotEmpty(t, rec.Text)
	ledgerPath := filepath.Join(fixture, "platform", "pi-delivery", sid+".jsonl")
	require.FileExists(t, ledgerPath, "the record's durable file (the same platform dir the WAL rides)")

	// 2. THE DELETE: the pi actor's DeleteSession arm forgets the
	// session's delivery metadata with the session. Mutations red:
	// deleting the Forget call leaves the file (assert below); making
	// Forget corrupt other sessions' files fails the Lookup pins of
	// the OTHER tests here.
	actor := piActor{seam: seam}
	_, err := actor.Act(context.Background(), sid, &abiv1.ActionRequest{Action: &abiv1.ActionRequest_DeleteSession{}})
	require.NoError(t, err, "the pi actor's DeleteSession arm must succeed")

	require.NoFileExists(t, ledgerPath,
		"#2273: the deleted session's delivery-metadata records go with it — not unbounded dead weight on the PVC")
	_, ok = seam.deliveries.Lookup(sid, "msg_"+entry)
	require.False(t, ok, "the keyed record is gone from the ledger's view after the delete")
}
