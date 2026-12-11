// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// deliverykey_test.go — the #2273 delivery-metadata mechanism's
// pins: the record round-trip (the key rides the entry's FIELDS,
// never any message text), newest-wins re-binding, the defensive
// scan, the degraded shapes (nil ledger, unresolvable dir), and the
// session-id path-safety guard.

func TestDeliveryLedgerRecordLookupRoundTrip(t *testing.T) {
	dir := t.TempDir()
	l := NewDeliveryLedger(dir)
	at := time.UnixMilli(1794554401000).UTC()

	// Absent: a miss, never an error.
	if rec, ok := l.Lookup("pin2273", "msg_entry-a"); ok {
		t.Fatalf("absent key must miss: %+v", rec)
	}
	// Record + lookup round-trips the three fields — the key, the
	// bare text that admission prompted, the admission's start.
	if err := l.Record("pin2273", "msg_entry-a", "hello world", at); err != nil {
		t.Fatalf("record: %v", err)
	}
	rec, ok := l.Lookup("pin2273", "msg_entry-a")
	if !ok {
		t.Fatalf("recorded key must hit")
	}
	if rec.DeliveryKey != "msg_entry-a" || rec.Text != "hello world" || !rec.At.Equal(at) {
		t.Fatalf("round-trip: %+v", rec)
	}
	// The record's text carries the user's bare text — no marker line
	// is ever embedded in it (the channel #2273 closed).
	if strings.Contains(rec.Text, "lls-delivery-id") {
		t.Fatalf("the record's text must never carry a marker: %q", rec.Text)
	}
	// Other keys miss (the scan is keyed, not textual).
	if _, ok := l.Lookup("pin2273", "msg_entry-b"); ok {
		t.Fatalf("a different key must miss")
	}
	// Other sessions miss (one file per session).
	if _, ok := l.Lookup("pinother", "msg_entry-a"); ok {
		t.Fatalf("a different session must miss")
	}
	// Newest-wins: a re-record of the same key re-binds it (the
	// re-drive that legitimately re-prompted — the prior record's
	// own admission never landed).
	at2 := at.Add(time.Minute)
	if err := l.Record("pin2273", "msg_entry-a", "hello world", at2); err != nil {
		t.Fatalf("re-record: %v", err)
	}
	if rec, ok := l.Lookup("pin2273", "msg_entry-a"); !ok || !rec.At.Equal(at2) {
		t.Fatalf("newest record must win: %+v ok=%v", rec, ok)
	}
}

func TestDeliveryLedgerDefensiveScan(t *testing.T) {
	dir := t.TempDir()
	l := NewDeliveryLedger(dir)
	if err := l.Record("pin2273", "msg_good", "text", time.UnixMilli(1794554401000).UTC()); err != nil {
		t.Fatalf("record: %v", err)
	}
	p := filepath.Join(dir, "pi-delivery", "pin2273.jsonl")
	// A torn append (a crash mid-write) and an unknown-shape line sit
	// around the good record: the scan skips them, never errors.
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o600) //nolint:gosec // test fixture file
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	if _, err := f.WriteString(`{"deliveryKey":"msg_torn","te` + "\n" +
		`{"unknown":"shape"}` + "\n"); err != nil {
		t.Fatalf("write: %v", err)
	}
	_ = f.Close()
	if rec, ok := l.Lookup("pin2273", "msg_good"); !ok || rec.Text != "text" {
		t.Fatalf("the good record must survive the defensive scan: %+v ok=%v", rec, ok)
	}
	if _, ok := l.Lookup("pin2273", "msg_torn"); ok {
		t.Fatalf("a torn record must miss, never hit")
	}
}

func TestDeliveryLedgerDegradedShapes(t *testing.T) {
	// nil ledger (the ""-dir construction): every op is a silent
	// no-op — the metadata arm degrades, never blocks an admission.
	var l *DeliveryLedger
	if err := l.Record("s", "k", "t", time.Now()); err != nil {
		t.Fatalf("nil record: %v", err)
	}
	if _, ok := l.Lookup("s", "k"); ok {
		t.Fatalf("nil lookup must miss")
	}
	l.Forget("s") // no-op, no panic

	// An unresolvable dir (a platform dir whose parent is a regular
	// file — MkdirAll cannot create it): the write fails (the caller
	// logs), the read stays a miss, the forget a no-op — the store
	// never turns into an admission error.
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatalf("plant blocker: %v", err)
	}
	l2 := NewDeliveryLedger(filepath.Join(blocker, "sub"))
	if err := l2.Record("s", "k", "t", time.Now()); err == nil {
		t.Logf("record on an odd dir succeeded (tolerated)")
	}
	if _, ok := l2.Lookup("s", "k"); ok {
		t.Fatalf("an unwritten key must miss")
	}
	l2.Forget("s")
}

func TestDeliveryLedgerSessionIDPathSafety(t *testing.T) {
	dir := t.TempDir()
	l := NewDeliveryLedger(dir)
	// The session id becomes a file name: path-unsafe ids are
	// rejected (the Transport id guard's posture — traversal never
	// reaches the filesystem).
	for _, bad := range []string{"", "../escape", "a/b", `a\b`} {
		if err := l.Record(bad, "k", "t", time.Now()); err == nil {
			t.Fatalf("path-unsafe session id %q must be refused", bad)
		}
		if _, ok := l.Lookup(bad, "k"); ok {
			t.Fatalf("path-unsafe session id %q must never hit", bad)
		}
	}
	// Charset-legal ids round-trip (dots are excluded by the
	// platform surface — path-safe on every transport).
	if err := l.Record("safe-id_1", "k", "t", time.Now()); err != nil {
		t.Fatalf("safe id: %v", err)
	}
	if _, ok := l.Lookup("safe-id_1", "k"); !ok {
		t.Fatalf("safe id must hit")
	}
}
