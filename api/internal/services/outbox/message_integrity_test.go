// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package outbox

// message_integrity_test.go — the API-side arms of the
// message-integrity class guard (the pi seam's suite lives in
// pkg/agent/pi/message_integrity_test.go; this file pins the API's
// own ledgers):
//
//   - TestOptimisticMatch (API arm): the outbox Entry the API accepts
//     for one prompt keeps the caller's body byte-for-byte — the
//     frontend's optimistic render keys on that body (role|text), and
//     the persisted-later transcript must match it. Any API-side
//     mutation between "user sends it" and "the ledger stores it"
//     (marker embedding, normalization) breaks the optimistic match.
//
//   - TestMetadataIsolation (API arm): the dedupe key rides its OWN
//     field (ClientMessageID — the metadata channel), never the Text
//     position; every field that carries internal data is enumerated,
//     and a reflection walk over the persisted entry asserts no
//     internal-marker grammar in any text position.
//
// GUARD: Service.Accept's body handling (outbox.go): the text is
// stored as accepted — mutation: fold the clientMessageID into the
// text (the #2257 shape) or "normalize" it (trim, control-strip) and
// both tests go red.

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// apiIntegrityTexts is the gnarly-text corpus (the same class the pi
// seam's suite runs): special characters, newlines, NUL and control
// bytes, unicode, and the retired delivery-marker grammar in BOTH
// positions a user can type it — quoted mid-text and as the final
// line (the trailing shape is the one every retired strip misread as
// plumbing; the corpus keeps it so a re-invented strip goes red
// here, not in production: the accepted body is the sent body
// byte-for-byte even when the user's last line looks like internal
// plumbing).
var apiIntegrityTexts = []string{
	"plain",
	"line1\nline2\r\nline3",
	"unicode: héllo wörld — 日本語 🚀 你好",
	"combining: e\u0301\u0301 a\u0308 z\u0653",
	"controls: \x00\x01\x1b[31m colored \x07",
	"json-ish: {}[]\":,\\ and `<>&'\"",
	"user quotes the grammar: [lls-delivery-id: not-a-key] mid text",
	"user ends with the grammar\n[lls-delivery-id: msg_user_typed_outbox]",
	"user ends with the grammar, legacy write shape\n\n[lls-delivery-id: msg_user_typed_outbox2]",
	"trailing whitespace   \n",
}

// TestOptimisticMatch — the API arm: the accepted Entry's Text is the
// sent body, byte for byte, so the optimistic render's key (role|text)
// matches whatever the transcript later persists.
func TestOptimisticMatch(t *testing.T) {
	for _, text := range apiIntegrityTexts {
		t.Run(label(text), func(t *testing.T) {
			s, _ := newTestService(t)
			ctx := context.Background()
			entry, err := s.Accept(ctx, "ws-1", "sess-1", "user-1", "client-msg-1", text, nil)
			require.NoError(t, err)
			require.NotNil(t, entry)

			// The persisted-later body the transcript must match: the
			// Entry's Text IS the delivery's text (ledgerPost forwards
			// exactly this to the agentd admitter).
			require.Equal(t, text, entry.Text,
				"the accepted body mutated between send and ledger persist (the optimistic matcher keys on this body)")

			// The frontend's identity key, verbatim shape: role|text.
			identity := func(role, body string) string { return role + "|" + body }
			require.Equal(t, identity("user", text), identity("user", entry.Text),
				"the optimistic identity key diverged from the ledger's body")

			// The stored entry round-trips (List re-serves the same
			// body — the reconnect/requeue reads never mutate it).
			listed, lerr := s.List(ctx, "ws-1", "sess-1")
			require.NoError(t, lerr)
			found := false
			for _, e := range listed {
				if e.ID == entry.ID {
					found = true
					require.Equal(t, text, e.Text, "the listed (reloaded) entry's body mutated")
				}
			}
			require.True(t, found, "the accepted entry must persist (List re-serves it)")
		})
	}
}

// TestMetadataIsolation — the API arm: the dedupe key lives in
// ClientMessageID (its own field — the metadata channel), never in
// the Text position; every Entry field that carries internal data is
// enumerated, and a reflection walk over the stored entry finds no
// internal-marker grammar in any text position.
func TestMetadataIsolation(t *testing.T) {
	s, _ := newTestService(t)
	ctx := context.Background()

	const sent = "the user's words: héllo 🚀"
	const clientKey = "client-msg-iso-1"
	entry, err := s.Accept(ctx, "ws-iso", "sess-iso", "user-iso", clientKey, sent, json.RawMessage(`{"id":"m1"}`))
	require.NoError(t, err)
	require.NotNil(t, entry)

	// The metadata channels (enumeration of the Entry fields that
	// carry internal data):
	require.Equal(t, clientKey, entry.ClientMessageID, "the dedupe key rides ClientMessageID (its own field)")
	require.NotEmpty(t, entry.ID, "the outbox entry id (internal) rides its own field")
	require.NotEmpty(t, entry.AcceptedAt, "the accept timestamp (internal) rides its own field")
	require.Equal(t, StatusPending, entry.Status, "the status enum (internal) rides its own field")

	// The text position stays the user's words — and a reflection walk
	// over the WHOLE entry (future fields included, the enumerated
	// internal carriers excluded) finds no marker grammar anywhere.
	require.Equal(t, sent, entry.Text)
	var violations []string
	walkEntryStrings(reflect.ValueOf(entry).Elem(), func(path, str string) {
		for _, marker := range []string{"[lls-delivery-id: ", clientKey} {
			if strings.Contains(str, marker) {
				violations = append(violations, path+" = "+str)
			}
		}
	})
	require.Empty(t, violations,
		"internal data (dedupe key / marker grammar) leaked into a text position of the outbox entry: %v", violations)

	// The dedupe channel still works off the metadata field: a
	// re-accept of the same ClientMessageID resolves onto the original
	// entry (at-most-once acceptance — the typed Duplicate verdict
	// carrying the accepted id) — the metadata channel is machine-
	// readable, never body-embedded.
	dup, derr := s.Accept(ctx, "ws-iso", "sess-iso", "user-iso", clientKey, sent, nil)
	require.Error(t, derr, "a duplicate clientMessageID is a typed verdict, not a second entry")
	var dupVerdict *Duplicate
	require.ErrorAs(t, derr, &dupVerdict)
	require.Nil(t, dup, "no second entry is minted for a duplicate key")
	require.Equal(t, entry.ID, dupVerdict.AcceptedID, "the dedupe key must resolve the duplicate onto its original entry (via ClientMessageID, not the body)")
}

// entryInternalCarrierFields enumerates the Entry fields whose JOB is
// internal data (the walk skips exactly these top-level fields — a
// FUTURE field is not in the set, so it IS walked and must justify
// itself):
//
//	ID              the outbox entry id (unique per accept)
//	ClientMessageID the caller-supplied dedupe key (THE metadata channel)
//	UserID          the accepting user (metering)
//	Status          the lifecycle enum
//	LastError       the failure bookkeeping
var entryInternalCarrierFields = map[string]bool{
	"ID": true, "ClientMessageID": true, "UserID": true,
	"Status": true, "LastError": true,
}

// walkEntryStrings visits every string reachable from one outbox
// Entry (reflection-exhaustive: future fields are walked).
func walkEntryStrings(v reflect.Value, fn func(path, s string)) {
	walkEntry(v, "", fn, 0)
}

func walkEntry(v reflect.Value, path string, fn func(path, s string), depth int) {
	if depth > 6 || !v.IsValid() {
		return
	}
	switch v.Kind() {
	case reflect.String:
		fn(path, v.String())
	case reflect.Ptr, reflect.Interface:
		if !v.IsNil() {
			walkEntry(v.Elem(), path, fn, depth+1)
		}
	case reflect.Struct:
		t := v.Type()
		isEntryRoot := t.Name() == "Entry" && path == ""
		for i := 0; i < t.NumField(); i++ {
			if t.Field(i).PkgPath != "" {
				continue
			}
			// The enumerated internal carriers carry internal data BY
			// DESIGN — the walk does not visit them (a future field is
			// not in the set, so it IS walked and must justify
			// itself).
			if isEntryRoot && entryInternalCarrierFields[t.Field(i).Name] {
				continue
			}
			walkEntry(v.Field(i), path+"."+t.Field(i).Name, fn, depth+1)
		}
	case reflect.Slice, reflect.Array:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			fn(path, string(v.Bytes()))
			return
		}
		for i := 0; i < v.Len(); i++ {
			walkEntry(v.Index(i), path, fn, depth+1)
		}
	case reflect.Map:
		iter := v.MapRange()
		for iter.Next() {
			walkEntry(iter.Value(), path+"[]", fn, depth+1)
		}
	}
}

func label(text string) string {
	if len(text) > 16 {
		text = text[:16]
	}
	var b strings.Builder
	for _, r := range text {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-':
			b.WriteRune(r)
		case r == ' ':
			b.WriteRune('-')
		default:
			b.WriteByte('x')
		}
	}
	if b.Len() == 0 {
		return "empty"
	}
	return b.String()
}
